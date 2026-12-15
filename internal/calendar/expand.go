package calendar

import (
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	ics "github.com/arran4/golang-ical"
	"github.com/teambition/rrule-go"
)

const (
	// windowBack is how far back occurrences are expanded. It exists so
	// that a multi-day occurrence of a recurring event (e.g. a conference
	// that started last week) is still found as active now.
	windowBack = 31 * 24 * time.Hour
	// windowForward is how far ahead occurrences are expanded.
	windowForward = 7 * 24 * time.Hour
)

// overrideIndex maps the original occurrence instant (Unix seconds) of a
// RECURRENCE-ID to the overriding event.
type overrideIndex map[int64]*ics.VEvent

// parseICS parses an iCalendar stream into concrete event occurrences that
// could be active around now. Non-fatal problems (individual malformed
// events) are returned as warnings instead of failing the whole feed.
func parseICS(r io.Reader, o Options, now time.Time) ([]Event, []error) {
	cal, err := ics.ParseCalendar(r)
	if err != nil {
		return nil, []error{fmt.Errorf("feed %s: parse ics: %w", o.Name, err)}
	}

	filt := &filter{include: o.Include, exclude: o.Exclude}
	windowStart := now.Add(-windowBack)
	windowEnd := now.Add(windowForward)

	// Split events into recurrence masters and per-instance overrides
	// (events carrying a RECURRENCE-ID).
	var masters []*ics.VEvent
	overrideEvents := map[string][]*ics.VEvent{}
	for _, ev := range cal.Events() {
		uid := propValue(ev, ics.ComponentPropertyUniqueId)
		if _, err := ev.GetRecurrenceID(); err == nil {
			overrideEvents[uid] = append(overrideEvents[uid], ev)
			continue
		}
		masters = append(masters, ev)
	}

	// Index overrides by UID and original occurrence instant.
	byUID := map[string]overrideIndex{}
	for uid, list := range overrideEvents {
		idx := overrideIndex{}
		for _, ov := range list {
			if recID, err := ov.GetRecurrenceID(); err == nil {
				idx[recID.Unix()] = ov
			}
		}
		byUID[uid] = idx
	}

	var (
		out      []Event
		warnings []error
	)
	masterUIDs := map[string]bool{}
	for _, ev := range masters {
		uid := propValue(ev, ics.ComponentPropertyUniqueId)
		masterUIDs[uid] = true

		if cancelled(ev) || transparent(ev) {
			continue
		}
		start, err := ev.GetStartAt()
		if err != nil {
			warnings = append(warnings, fmt.Errorf("feed %s: event %q: DTSTART: %w", o.Name, uid, err))
			continue
		}
		allDay := isAllDay(ev)
		_, dur, err := eventEnd(ev, start, allDay)
		if err != nil {
			warnings = append(warnings, fmt.Errorf("feed %s: event %q (%s): %v", o.Name, propValue(ev, ics.ComponentPropertySummary), start, err))
			continue
		}

		base := Event{
			UID:      uid,
			Feed:     o.Name,
			Summary:  propValue(ev, ics.ComponentPropertySummary),
			Location: propValue(ev, ics.ComponentPropertyLocation),
			AllDay:   allDay,
			Redact:   o.Redact,
		}

		starts, err := occurrences(ev, start, dur, windowStart, windowEnd)
		if err != nil {
			warnings = append(warnings, fmt.Errorf("feed %s: event %q: %v", o.Name, base.Summary, err))
			continue
		}
		for _, oc := range starts {
			ev2, ok := materialize(base, oc, dur, byUID[uid])
			if !ok {
				continue // occurrence was cancelled by an override
			}
			if !filt.match(ev2.Summary) {
				continue
			}
			out = append(out, ev2)
		}
	}

	// Overrides whose master event is not present in this feed are treated
	// as standalone events.
	for uid, idx := range byUID {
		if masterUIDs[uid] {
			continue
		}
		for _, ov := range idx {
			if cancelled(ov) || transparent(ov) {
				continue
			}
			start, err := ov.GetStartAt()
			if err != nil {
				warnings = append(warnings, fmt.Errorf("feed %s: override event %q: DTSTART: %w", o.Name, uid, err))
				continue
			}
			allDay := isAllDay(ov)
			end, _, err := eventEnd(ov, start, allDay)
			if err != nil {
				warnings = append(warnings, fmt.Errorf("feed %s: override event %q: %v", o.Name, uid, err))
				continue
			}
			ev := Event{
				UID:      uid,
				Feed:     o.Name,
				Summary:  propValue(ov, ics.ComponentPropertySummary),
				Location: propValue(ov, ics.ComponentPropertyLocation),
				Start:    start,
				End:      end,
				AllDay:   allDay,
				Redact:   o.Redact,
			}
			if !filt.match(ev.Summary) {
				continue
			}
			out = append(out, ev)
		}
	}

	return out, warnings
}

// occurrences expands one master event into concrete occurrence start times
// inside the window. Multiple RRULEs are expanded independently (rrule-go
// sets hold only a single rule) and merged.
func occurrences(ev *ics.VEvent, start time.Time, dur time.Duration, windowStart, windowEnd time.Time) ([]time.Time, error) {
	rules, err := ev.GetRRules()
	if err != nil {
		return nil, fmt.Errorf("parse RRULE: %w", err)
	}
	rdates, err := ev.GetRDates()
	if err != nil {
		return nil, fmt.Errorf("parse RDATE: %w", err)
	}
	exdates, err := ev.GetExDates()
	if err != nil {
		return nil, fmt.Errorf("parse EXDATE: %w", err)
	}

	exSet := map[int64]bool{}
	for _, ex := range exdates {
		exSet[ex.Unix()] = true
	}

	seen := map[int64]bool{}
	var starts []time.Time
	add := func(t time.Time) {
		if exSet[t.Unix()] || seen[t.Unix()] {
			return
		}
		seen[t.Unix()] = true
		starts = append(starts, t)
	}

	if len(rules) == 0 {
		// The base occurrence plus any RDATE instances, minus EXDATEs.
		// No window filtering: there is nothing to expand, and long
		// (e.g. multi-week) events may have started long before the
		// window yet still be active.
		add(start)
		for _, rd := range rdates {
			add(rd)
		}
	} else {
		for _, rule := range rules {
			rr, err := rrule.StrToRRule(rule.String())
			if err != nil {
				return nil, fmt.Errorf("parse RRULE %q: %w", rule.String(), err)
			}
			rr.DTStart(start)
			set := &rrule.Set{}
			set.RRule(rr)
			for _, rd := range rdates {
				set.RDate(rd)
			}
			for _, ex := range exdates {
				set.ExDate(ex)
			}
			for _, s := range set.Between(windowStart, windowEnd, true) {
				add(s)
			}
		}
	}

	sort.Slice(starts, func(i, j int) bool { return starts[i].Before(starts[j]) })
	return starts, nil
}

// materialize turns one occurrence start into an Event, applying any
// override for that occurrence. The second return value is false when the
// occurrence was cancelled via an override.
func materialize(base Event, start time.Time, dur time.Duration, ovs overrideIndex) (Event, bool) {
	ev := base
	ev.Start = start
	ev.End = start.Add(dur)
	if ovs == nil {
		return ev, true
	}
	ov, ok := ovs[ev.Start.Unix()]
	if !ok {
		return ev, true
	}
	if cancelled(ov) {
		return ev, false
	}
	if ns, err := ov.GetStartAt(); err == nil {
		ev.Start = ns
	}
	if end, _, err := eventEnd(ov, ev.Start, isAllDay(ov)); err == nil {
		ev.End = end
	} else {
		// Fall back to the master's duration.
		ev.End = ev.Start.Add(dur)
	}
	ev.AllDay = isAllDay(ov)
	if s := propValue(ov, ics.ComponentPropertySummary); s != "" {
		ev.Summary = s
	}
	if l := propValue(ov, ics.ComponentPropertyLocation); l != "" {
		ev.Location = l
	}
	return ev, true
}

// eventEnd determines when an event ends, handling DTEND, DURATION and
// all-day events without an explicit end.
func eventEnd(ev *ics.VEvent, start time.Time, allDay bool) (end time.Time, dur time.Duration, err error) {
	if ev.GetProperty(ics.ComponentPropertyDtEnd) != nil {
		end, err = ev.GetEndAt()
		if err != nil {
			return time.Time{}, 0, fmt.Errorf("parse DTEND: %w", err)
		}
		if !end.After(start) {
			return time.Time{}, 0, fmt.Errorf("DTEND %s is not after DTSTART %s", end, start)
		}
		return end, end.Sub(start), nil
	}
	if p := ev.GetProperty(ics.ComponentPropertyDuration); p != nil {
		d, err := ics.ParseDurationAsTimeDuration(p.Value)
		if err != nil {
			return time.Time{}, 0, fmt.Errorf("parse DURATION %q: %w", p.Value, err)
		}
		if d <= 0 {
			return time.Time{}, 0, fmt.Errorf("non-positive DURATION %q", p.Value)
		}
		return start.Add(d), d, nil
	}
	if allDay {
		// RFC 5545: a DATE-valued DTSTART spans one day when neither DTEND
		// nor DURATION is given.
		return start.Add(24 * time.Hour), 24 * time.Hour, nil
	}
	return time.Time{}, 0, errors.New("event has neither DTEND nor DURATION")
}

// isAllDay reports whether the event's DTSTART is a DATE (all-day) value.
func isAllDay(ev *ics.VEvent) bool {
	p := ev.GetProperty(ics.ComponentPropertyDtStart)
	if p == nil {
		return false
	}
	for _, v := range p.ICalParameters["VALUE"] {
		if strings.EqualFold(v, "DATE") {
			return true
		}
	}
	return false
}

func cancelled(ev *ics.VEvent) bool {
	return strings.EqualFold(propValue(ev, ics.ComponentPropertyStatus), "CANCELLED")
}

func transparent(ev *ics.VEvent) bool {
	return strings.EqualFold(propValue(ev, ics.ComponentPropertyTransp), "TRANSPARENT")
}
