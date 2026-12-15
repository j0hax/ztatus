// Package status computes the desired Zulip status from calendar events.
//
// The engine is a pure function of (now, events, config), which makes it
// easy to test with a frozen clock.
package status

import (
	"fmt"
	"sort"
	"strings"
	"text/template"
	"time"

	"github.com/j0hax/ztatus/internal/calendar"
	"github.com/j0hax/ztatus/internal/zulip"
)

// MaxZulipStatusText is Zulip's server-side limit for status_text, counted
// in Unicode code points.
const MaxZulipStatusText = 60

// Pick strategies for overlapping events.
const (
	PickLongest = "longest" // the event that keeps you busy the longest wins
	PickFirst   = "first"   // the event that starts earliest wins
)

// Input is the data available to the busy status template.
type Input struct {
	Summary  string
	Location string
	Feed     string
	Start    time.Time
	End      time.Time
}

// Config holds the engine's behaviour. It is the YAML-independent counterpart
// of config.Status.
type Config struct {
	// BusyTemplate is a Go text/template rendered while busy.
	BusyTemplate string
	// BusyEmoji is the Zulip emoji name shown next to the busy status.
	BusyEmoji string
	// FreeText is the status text while no event is active ("": clear).
	FreeText string
	// FreeEmoji is the emoji while free ("": clear).
	FreeEmoji string
	// Lead marks the user busy this long before an event starts.
	Lead time.Duration
	// Tail keeps the busy status this long after an event ends.
	Tail time.Duration
	// Pick selects the event shown when several overlap.
	Pick string
	// MaxLength caps the rendered status length in Unicode code points.
	MaxLength int
}

// Desired is a status to be applied to Zulip. It is the same shape as the
// client's Status so results can be compared and sent directly.
type Desired = zulip.Status

// Result is the outcome of one evaluation.
type Result struct {
	Status Desired
	// Busy is true when at least one event is active.
	Busy bool
	// Event is the event that produced the busy status, nil when free.
	Event *calendar.Event
}

// Engine renders statuses according to a Config.
type Engine struct {
	cfg  Config
	tmpl *template.Template
}

// NewEngine validates the configuration and compiles the busy template.
func NewEngine(cfg Config) (*Engine, error) {
	t, err := template.New("busy").Parse(cfg.BusyTemplate)
	if err != nil {
		return nil, fmt.Errorf("parse busyTemplate: %w", err)
	}
	return &Engine{cfg: cfg, tmpl: t}, nil
}

// Active returns the events that cover now, taking lead and tail time into
// account.
func (e *Engine) Active(now time.Time, events []calendar.Event) []calendar.Event {
	lead, tail := e.cfg.Lead, e.cfg.Tail
	var active []calendar.Event
	for _, ev := range events {
		// Half-open [start-lead, end+tail): at exactly end+tail the event
		// no longer counts.
		if !now.Before(ev.Start.Add(-lead)) && now.Before(ev.End.Add(tail)) {
			active = append(active, ev)
		}
	}
	return active
}

// Desired computes the status that should be shown at now.
func (e *Engine) Desired(now time.Time, events []calendar.Event) Result {
	active := e.Active(now, events)
	if len(active) == 0 {
		return Result{Status: Desired{Text: e.cfg.FreeText, Emoji: e.cfg.FreeEmoji}}
	}
	picked := pick(active, e.cfg.Pick)
	text, err := e.render(picked)
	if err != nil {
		// A template bug should never stop the sync; fall back to a
		// generic status.
		text = "In a meeting"
	}
	ev := picked
	return Result{
		Status: Desired{Text: text, Emoji: e.cfg.BusyEmoji},
		Busy:   true,
		Event:  &ev,
	}
}

// render renders and truncates the busy status for one event.
func (e *Engine) render(ev calendar.Event) (string, error) {
	data := Input{
		Summary:  ev.Summary,
		Location: ev.Location,
		Feed:     ev.Feed,
		Start:    ev.Start,
		End:      ev.End,
	}
	if ev.Redact != "" {
		data.Summary = ev.Redact
	}
	var sb strings.Builder
	if err := e.tmpl.Execute(&sb, data); err != nil {
		return "", err
	}
	return Truncate(clean(sb.String()), e.cfg.MaxLength), nil
}

// clean collapses newlines (summaries are sometimes multi-line) and trims
// surrounding whitespace.
func clean(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	return strings.TrimSpace(s)
}

// Truncate shortens s to at most max Unicode code points (runes), appending
// an ellipsis when characters had to be dropped. Zulip counts code points,
// not bytes, so runes are the right unit here.
func Truncate(s string, max int) string {
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	if max == 1 {
		return "…"
	}
	return string(r[:max-1]) + "…"
}

// pick selects the event whose status is shown when several overlap.
func pick(events []calendar.Event, strategy string) calendar.Event {
	best := events[0]
	for _, ev := range events[1:] {
		switch strategy {
		case PickFirst:
			if ev.Start.Before(best.Start) {
				best = ev
			}
		default: // PickLongest
			bestDur := best.End.Sub(best.Start)
			dur := ev.End.Sub(ev.Start)
			if dur > bestDur || (dur == bestDur && ev.Start.Before(best.Start)) {
				best = ev
			}
		}
	}
	return best
}

// SortByStart orders events by start time, earliest first.
func SortByStart(events []calendar.Event) {
	sort.Slice(events, func(i, j int) bool { return events[i].Start.Before(events[j].Start) })
}
