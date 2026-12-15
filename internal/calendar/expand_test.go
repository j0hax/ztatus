package calendar

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	_ "time/tzdata" // embedded timezone database for TZID handling
)

func mustLoc(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}
	return loc
}

// at builds a time in loc from "2006-01-02 15:04".
func at(t *testing.T, loc *time.Location, s string) time.Time {
	t.Helper()
	ts, err := time.ParseInLocation("2006-01-02 15:04", s, loc)
	if err != nil {
		t.Fatalf("at(%q): %v", s, err)
	}
	return ts
}

func icsDoc(events ...string) string {
	return "BEGIN:VCALENDAR\r\n" +
		"VERSION:2.0\r\n" +
		"PRODID:-//ztatus//test//EN\r\n" +
		strings.Join(events, "") +
		"END:VCALENDAR\r\n"
}

func vevent(fields ...string) string {
	body := "BEGIN:VEVENT\r\nUID:test-uid\r\nDTSTAMP:20260101T000000Z\r\n"
	for _, f := range fields {
		body += f + "\r\n"
	}
	return body + "END:VEVENT\r\n"
}

// parse parses doc and fails the test on any warnings.
func parse(t *testing.T, o Options, now time.Time, doc string) []Event {
	t.Helper()
	events, warnings := parseICS(strings.NewReader(doc), o, now)
	if len(warnings) > 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}
	return events
}

func opts(name string) Options {
	return Options{Name: name}
}

func TestSimpleTimedEvent(t *testing.T) {
	berlin := mustLoc(t, "Europe/Berlin")
	doc := icsDoc(vevent(
		"DTSTART;TZID=Europe/Berlin:20260310T100000",
		"DTEND;TZID=Europe/Berlin:20260310T110000",
		"SUMMARY:Standup",
		"LOCATION:Room 1",
	))
	events := parse(t, opts("test"), at(t, berlin, "2026-03-10 10:30"), doc)
	if len(events) != 1 {
		t.Fatalf("events = %d, want 1", len(events))
	}
	ev := events[0]
	if ev.Summary != "Standup" || ev.Location != "Room 1" || ev.Feed != "test" {
		t.Errorf("event = %+v", ev)
	}
	if !ev.Start.Equal(at(t, berlin, "2026-03-10 10:00")) {
		t.Errorf("start = %s", ev.Start)
	}
	if !ev.End.Equal(at(t, berlin, "2026-03-10 11:00")) {
		t.Errorf("end = %s", ev.End)
	}
	if ev.AllDay {
		t.Error("event should not be all-day")
	}
}

func TestSingleEventIgnoresExpansionWindow(t *testing.T) {
	berlin := mustLoc(t, "Europe/Berlin")
	doc := icsDoc(vevent(
		"DTSTART;TZID=Europe/Berlin:20260310T100000",
		"DTEND;TZID=Europe/Berlin:20260310T110000",
		"SUMMARY:Standup",
	))
	// Single (non-recurring) events are always returned — even long past
	// or future ones — because there is nothing to expand and the status
	// engine filters by active-ness anyway. This also keeps very long
	// events (e.g. multi-week blocks) working.
	if events := parse(t, opts("test"), at(t, berlin, "2026-06-01 10:30"), doc); len(events) != 1 {
		t.Fatalf("events = %d, want 1", len(events))
	}
	if events := parse(t, opts("test"), at(t, berlin, "2026-03-10 12:00"), doc); len(events) != 1 {
		t.Fatalf("events = %d, want 1", len(events))
	}
}

func TestAllDayEvent(t *testing.T) {
	doc := icsDoc(vevent(
		"DTSTART;VALUE=DATE:20260310",
		"SUMMARY:Company Offsite",
	))
	now := time.Date(2026, 3, 10, 12, 0, 0, 0, time.Local)
	events := parse(t, opts("test"), now, doc)
	if len(events) != 1 {
		t.Fatalf("events = %d, want 1", len(events))
	}
	ev := events[0]
	if !ev.AllDay {
		t.Error("event should be all-day")
	}
	wantStart := time.Date(2026, 3, 10, 0, 0, 0, 0, time.Local)
	if !ev.Start.Equal(wantStart) {
		t.Errorf("start = %s, want %s", ev.Start, wantStart)
	}
	if !ev.End.Equal(wantStart.Add(24 * time.Hour)) {
		t.Errorf("end = %s, want %s", ev.End, wantStart.Add(24*time.Hour))
	}
}

func TestAllDayEventWithExplicitEnd(t *testing.T) {
	// Two-day all-day event: DTEND is exclusive.
	doc := icsDoc(vevent(
		"DTSTART;VALUE=DATE:20260310",
		"DTEND;VALUE=DATE:20260312",
		"SUMMARY:Conference",
	))
	now := time.Date(2026, 3, 11, 9, 0, 0, 0, time.Local)
	events := parse(t, opts("test"), now, doc)
	if len(events) != 1 {
		t.Fatalf("events = %d, want 1", len(events))
	}
	wantEnd := time.Date(2026, 3, 12, 0, 0, 0, 0, time.Local)
	if !events[0].End.Equal(wantEnd) {
		t.Errorf("end = %s, want %s", events[0].End, wantEnd)
	}
}

func TestTransparentAndCancelledSkipped(t *testing.T) {
	berlin := mustLoc(t, "Europe/Berlin")
	doc := icsDoc(
		vevent(
			"DTSTART;TZID=Europe/Berlin:20260310T100000",
			"DTEND;TZID=Europe/Berlin:20260310T110000",
			"SUMMARY:Gym",
			"TRANSP:TRANSPARENT",
		),
		vevent(
			"DTSTART;TZID=Europe/Berlin:20260310T120000",
			"DTEND;TZID=Europe/Berlin:20260310T130000",
			"SUMMARY:Cancelled meeting",
			"STATUS:CANCELLED",
		),
	)
	if events := parse(t, opts("test"), at(t, berlin, "2026-03-10 10:30"), doc); len(events) != 0 {
		t.Fatalf("events = %d, want 0", len(events))
	}
}

func TestRecurringDailyWithExdate(t *testing.T) {
	berlin := mustLoc(t, "Europe/Berlin")
	doc := icsDoc(vevent(
		"DTSTART;TZID=Europe/Berlin:20260309T100000", // Monday
		"DTEND;TZID=Europe/Berlin:20260309T103000",
		"RRULE:FREQ=DAILY;COUNT=5",
		"EXDATE;TZID=Europe/Berlin:20260311T100000",
		"SUMMARY:Daily sync",
	))
	// The whole series minus the excluded day (the status engine decides
	// active-ness; the calendar layer expands the window around "now").
	all := parse(t, opts("test"), at(t, berlin, "2026-03-13 12:00"), doc)
	if len(all) != 4 {
		t.Fatalf("series: events = %d, want 4", len(all))
	}
	want := []string{"2026-03-09 10:00", "2026-03-10 10:00", "2026-03-12 10:00", "2026-03-13 10:00"}
	for i, ev := range all {
		if got := ev.Start.In(berlin).Format("2006-01-02 15:04"); got != want[i] {
			t.Errorf("occurrence %d = %s, want %s", i, got, want[i])
		}
	}
}

func TestRRuleWithRdate(t *testing.T) {
	berlin := mustLoc(t, "Europe/Berlin")
	doc := icsDoc(vevent(
		"DTSTART;TZID=Europe/Berlin:20260302T100000", // Monday
		"DTEND;TZID=Europe/Berlin:20260302T110000",
		"RRULE:FREQ=WEEKLY;COUNT=2",
		"RDATE;TZID=Europe/Berlin:20260313T100000", // extra Friday instance
		"SUMMARY:Sprint review",
	))
	events := parse(t, opts("test"), at(t, berlin, "2026-03-13 10:30"), doc)
	if len(events) != 3 {
		t.Fatalf("events = %d, want 3 (two rule occurrences + RDATE)", len(events))
	}
	if got := events[2].Start.In(berlin).Format("2006-01-02 15:04"); got != "2026-03-13 10:00" {
		t.Errorf("rdate occurrence = %s", got)
	}
}

func TestOverrideReplacesOccurrence(t *testing.T) {
	berlin := mustLoc(t, "Europe/Berlin")
	doc := icsDoc(
		vevent(
			"DTSTART;TZID=Europe/Berlin:20260302T100000",
			"DTEND;TZID=Europe/Berlin:20260302T110000",
			"RRULE:FREQ=WEEKLY;COUNT=3",
			"SUMMARY:Weekly Sync",
		),
		vevent(
			"RECURRENCE-ID;TZID=Europe/Berlin:20260309T100000",
			"DTSTART;TZID=Europe/Berlin:20260310T140000",
			"DTEND;TZID=Europe/Berlin:20260310T150000",
			"SUMMARY:Weekly Sync (moved)",
		),
	)
	events := parse(t, opts("test"), at(t, berlin, "2026-03-10 14:30"), doc)
	if len(events) != 3 {
		t.Fatalf("events = %d, want 3", len(events))
	}
	var moved *Event
	for i := range events {
		if events[i].Summary == "Weekly Sync (moved)" {
			moved = &events[i]
		}
	}
	if moved == nil {
		t.Fatal("moved occurrence not found")
	}
	if !moved.Start.Equal(at(t, berlin, "2026-03-10 14:00")) {
		t.Errorf("moved start = %s", moved.Start)
	}
	// The original Monday slot must not exist anymore.
	for _, ev := range events {
		if ev.Summary == "Weekly Sync" && ev.Start.In(berlin).Format("2006-01-02 15:04") == "2026-03-09 10:00" {
			t.Error("original occurrence still present alongside override")
		}
	}
}

func TestOverrideCancelsOccurrence(t *testing.T) {
	berlin := mustLoc(t, "Europe/Berlin")
	doc := icsDoc(
		vevent(
			"DTSTART;TZID=Europe/Berlin:20260302T100000",
			"DTEND;TZID=Europe/Berlin:20260302T110000",
			"RRULE:FREQ=WEEKLY;COUNT=3",
			"SUMMARY:Weekly Sync",
		),
		vevent(
			"RECURRENCE-ID;TZID=Europe/Berlin:20260309T100000",
			"DTSTART;TZID=Europe/Berlin:20260309T100000",
			"DTEND;TZID=Europe/Berlin:20260309T110000",
			"STATUS:CANCELLED",
		),
	)
	all := parse(t, opts("test"), at(t, berlin, "2026-03-09 10:30"), doc)
	if len(all) != 2 {
		t.Fatalf("events = %d, want 2 (cancelled instance dropped)", len(all))
	}
	for _, ev := range all {
		if ev.Start.In(berlin).Format("2006-01-02") == "2026-03-09" {
			t.Errorf("cancelled occurrence present: %s", ev.Start)
		}
	}
}

func TestStandaloneOverride(t *testing.T) {
	berlin := mustLoc(t, "Europe/Berlin")
	doc := icsDoc(vevent(
		"RECURRENCE-ID;TZID=Europe/Berlin:20260309T100000",
		"DTSTART;TZID=Europe/Berlin:20260309T100000",
		"DTEND;TZID=Europe/Berlin:20260309T110000",
		"SUMMARY:Orphan instance",
	))
	events := parse(t, opts("test"), at(t, berlin, "2026-03-09 10:30"), doc)
	if len(events) != 1 || events[0].Summary != "Orphan instance" {
		t.Fatalf("events = %+v", events)
	}
}

func TestDurationOnlyEvent(t *testing.T) {
	berlin := mustLoc(t, "Europe/Berlin")
	doc := icsDoc(vevent(
		"DTSTART;TZID=Europe/Berlin:20260310T100000",
		"DURATION:PT1H30M",
		"SUMMARY:Workshop",
	))
	events := parse(t, opts("test"), at(t, berlin, "2026-03-10 11:00"), doc)
	if len(events) != 1 {
		t.Fatalf("events = %d, want 1", len(events))
	}
	if !events[0].End.Equal(at(t, berlin, "2026-03-10 11:30")) {
		t.Errorf("end = %s", events[0].End)
	}
}

func TestEventWithoutEndWarns(t *testing.T) {
	berlin := mustLoc(t, "Europe/Berlin")
	doc := icsDoc(vevent(
		"DTSTART;TZID=Europe/Berlin:20260310T100000",
		"SUMMARY:Broken",
	))
	events, warnings := parseICS(strings.NewReader(doc), opts("test"), at(t, berlin, "2026-03-10 10:30"))
	if len(events) != 0 {
		t.Fatalf("events = %d, want 0", len(events))
	}
	if len(warnings) == 0 {
		t.Fatal("want a warning for the event without end")
	}
}

func TestFilters(t *testing.T) {
	berlin := mustLoc(t, "Europe/Berlin")
	doc := icsDoc(
		vevent(
			"DTSTART;TZID=Europe/Berlin:20260310T100000",
			"DTEND;TZID=Europe/Berlin:20260310T110000",
			"SUMMARY:Standup",
		),
		vevent(
			"DTSTART;TZID=Europe/Berlin:20260310T140000",
			"DTEND;TZID=Europe/Berlin:20260310T150000",
			"SUMMARY:Private dentists appointment",
		),
	)
	// Exclude wins over include: only "Standup" survives.
	o := opts("test")
	var err error
	o.Exclude, err = CompileRegexes([]string{"(?i)private"})
	if err != nil {
		t.Fatal(err)
	}
	events := parse(t, o, at(t, berlin, "2026-03-10 14:30"), doc)
	if len(events) != 1 || events[0].Summary != "Standup" {
		t.Fatalf("exclude: events = %+v, want only Standup", events)
	}

	o2 := opts("test")
	o2.Include, _ = CompileRegexes([]string{"^Standup$"})
	o2.Exclude, _ = CompileRegexes([]string{"nothing-matches"})
	events = parse(t, o2, at(t, berlin, "2026-03-10 14:30"), doc)
	if len(events) != 1 || events[0].Summary != "Standup" {
		t.Fatalf("include: events = %+v", events)
	}
}

func TestRedactOption(t *testing.T) {
	berlin := mustLoc(t, "Europe/Berlin")
	doc := icsDoc(vevent(
		"DTSTART;TZID=Europe/Berlin:20260310T100000",
		"DTEND;TZID=Europe/Berlin:20260310T110000",
		"SUMMARY:Secret project review",
	))
	o := opts("test")
	o.Redact = "In a meeting"
	events := parse(t, o, at(t, berlin, "2026-03-10 10:30"), doc)
	if len(events) != 1 || events[0].Redact != "In a meeting" {
		t.Fatalf("events = %+v", events)
	}
	if events[0].Summary != "Secret project review" {
		t.Errorf("summary should be preserved on the event, redaction happens at render time")
	}
}

func TestHTTPSource(t *testing.T) {
	berlin := mustLoc(t, "Europe/Berlin")
	doc := icsDoc(vevent(
		"DTSTART;TZID=Europe/Berlin:20260310T100000",
		"DTEND;TZID=Europe/Berlin:20260310T110000",
		"SUMMARY:Standup",
	))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer tok" {
			t.Errorf("Authorization = %q", got)
		}
		_, _ = w.Write([]byte(doc))
	}))
	t.Cleanup(srv.Close)

	o := Options{Name: "remote", URL: srv.URL, Headers: map[string]string{"Authorization": "Bearer tok"}, Client: srv.Client()}
	src, err := NewSource(o)
	if err != nil {
		t.Fatal(err)
	}
	events, err := src.Fetch(context.Background(), at(t, berlin, "2026-03-10 10:30"))
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if len(events) != 1 || events[0].Summary != "Standup" {
		t.Fatalf("events = %+v", events)
	}
}

func TestNewSourceValidation(t *testing.T) {
	if _, err := NewSource(Options{Name: "a"}); err == nil {
		t.Error("neither url nor path should error")
	}
	if _, err := NewSource(Options{Name: "a", URL: "https://x", Path: "/y"}); err == nil {
		t.Error("both url and path should error")
	}
}
