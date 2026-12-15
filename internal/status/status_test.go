package status

import (
	"strings"
	"testing"
	"time"

	"github.com/j0hax/ztatus/internal/calendar"
)

var berlin = mustBerlin()

func mustBerlin() *time.Location {
	loc, _ := time.LoadLocation("Europe/Berlin")
	return loc
}

func ev(start, end string, mods ...func(*calendar.Event)) calendar.Event {
	s, _ := time.ParseInLocation("2006-01-02 15:04", start, berlin)
	e, _ := time.ParseInLocation("2006-01-02 15:04", end, berlin)
	e2 := calendar.Event{UID: "u", Feed: "test", Summary: "Meeting", Start: s, End: e}
	for _, m := range mods {
		m(&e2)
	}
	return e2
}

func engine(t *testing.T, cfg Config) *Engine {
	t.Helper()
	e, err := NewEngine(cfg)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	return e
}

func testConfig() Config {
	return Config{
		BusyTemplate: "{{.Summary}}",
		BusyEmoji:    "calendar",
		MaxLength:    MaxZulipStatusText,
	}
}

func TestBusyAndFree(t *testing.T) {
	e := engine(t, testConfig())
	now, _ := time.ParseInLocation("2006-01-02 15:04", "2026-03-10 10:30", berlin)
	events := []calendar.Event{ev("2026-03-10 10:00", "2026-03-10 11:00")}

	res := e.Desired(now, events)
	if !res.Busy || res.Status.Text != "Meeting" || res.Status.Emoji != "calendar" {
		t.Errorf("busy result = %+v", res)
	}

	res = e.Desired(now.Add(2*time.Hour), events)
	if res.Busy || res.Status.Text != "" || res.Status.Emoji != "" {
		t.Errorf("free result = %+v", res)
	}
}

func TestLeadAndTailBoundaries(t *testing.T) {
	cfg := testConfig()
	cfg.Lead = 5 * time.Minute
	cfg.Tail = 10 * time.Minute
	e := engine(t, cfg)
	events := []calendar.Event{ev("2026-03-10 10:00", "2026-03-10 11:00")}

	cases := []struct {
		at   string
		busy bool
	}{
		{"2026-03-10 09:54", false}, // before start-lead
		{"2026-03-10 09:55", true},  // exactly start-lead
		{"2026-03-10 10:59", true},  // during
		{"2026-03-10 11:09", true},  // within tail
		{"2026-03-10 11:10", false}, // exactly end+tail: released
	}
	for _, tc := range cases {
		now, _ := time.ParseInLocation("2006-01-02 15:04", tc.at, berlin)
		if got := e.Desired(now, events).Busy; got != tc.busy {
			t.Errorf("at %s busy = %v, want %v", tc.at, got, tc.busy)
		}
	}
}

func TestPickStrategies(t *testing.T) {
	// Both events are active at "now"; they differ in start and length.
	morning := ev("2026-03-10 09:00", "2026-03-10 10:30", func(e *calendar.Event) { e.Summary = "Morning sync" })
	long := ev("2026-03-10 10:00", "2026-03-10 12:00", func(e *calendar.Event) { e.Summary = "Long workshop" })
	now, _ := time.ParseInLocation("2006-01-02 15:04", "2026-03-10 10:15", berlin)
	all := []calendar.Event{long, morning}

	cfg := testConfig() // default pick: longest
	res := engine(t, cfg).Desired(now, all)
	if res.Event.Summary != "Long workshop" {
		t.Errorf("longest picked %q", res.Event.Summary)
	}

	cfg.Pick = PickFirst
	res = engine(t, cfg).Desired(now, all)
	if res.Event.Summary != "Morning sync" {
		t.Errorf("first picked %q", res.Event.Summary)
	}
}

func TestTemplateFields(t *testing.T) {
	cfg := testConfig()
	cfg.BusyTemplate = "{{.Summary}} @ {{.Location}} ({{.Feed}}) until {{.End.Format \"15:04\"}}"
	e := engine(t, cfg)
	now, _ := time.ParseInLocation("2006-01-02 15:04", "2026-03-10 10:30", berlin)
	events := []calendar.Event{ev("2026-03-10 10:00", "2026-03-10 11:00",
		func(x *calendar.Event) { x.Location = "Room 2" },
	)}
	res := e.Desired(now, events)
	want := "Meeting @ Room 2 (test) until 11:00"
	if res.Status.Text != want {
		t.Errorf("text = %q, want %q", res.Status.Text, want)
	}
}

func TestRedaction(t *testing.T) {
	cfg := testConfig()
	e := engine(t, cfg)
	now, _ := time.ParseInLocation("2006-01-02 15:04", "2026-03-10 10:30", berlin)
	events := []calendar.Event{ev("2026-03-10 10:00", "2026-03-10 11:00",
		func(x *calendar.Event) { x.Summary = "Secret project review"; x.Redact = "In a meeting" },
	)}
	res := e.Desired(now, events)
	if res.Status.Text != "In a meeting" {
		t.Errorf("text = %q, want redacted", res.Status.Text)
	}
}

func TestTruncation(t *testing.T) {
	cases := []struct {
		in   string
		max  int
		want string
	}{
		{"hello", 60, "hello"},
		{"hello", 3, "he…"},
		{"hello", 1, "…"},
		{"", 60, ""},
	}
	for _, tc := range cases {
		if got := Truncate(tc.in, tc.max); got != tc.want {
			t.Errorf("Truncate(%q, %d) = %q, want %q", tc.in, tc.max, got, tc.want)
		}
	}
	// 60 code points exactly is kept, 61 is truncated.
	long := strings.Repeat("a", 61)
	if got := Truncate(long, 60); len([]rune(got)) != 60 {
		t.Errorf("truncated length = %d", len([]rune(got)))
	}
	// CJK characters count as one code point each, not three bytes.
	cjk := strings.Repeat("会", 70)
	if got := Truncate(cjk, 60); len([]rune(got)) != 60 {
		t.Errorf("cjk truncated length = %d", len([]rune(got)))
	}
}

func TestNewlinesCollapsed(t *testing.T) {
	cfg := testConfig()
	e := engine(t, cfg)
	now, _ := time.ParseInLocation("2006-01-02 15:04", "2026-03-10 10:30", berlin)
	events := []calendar.Event{ev("2026-03-10 10:00", "2026-03-10 11:00",
		func(x *calendar.Event) { x.Summary = "Multi\nline\r\ntitle" },
	)}
	res := e.Desired(now, events)
	if res.Status.Text != "Multi line title" {
		t.Errorf("text = %q", res.Status.Text)
	}
}

func TestTemplateExecErrorFallsBack(t *testing.T) {
	cfg := testConfig()
	cfg.BusyTemplate = "{{.DoesNotExist}}" // compiles, fails at exec time
	e := engine(t, cfg)
	now, _ := time.ParseInLocation("2006-01-02 15:04", "2026-03-10 10:30", berlin)
	events := []calendar.Event{ev("2026-03-10 10:00", "2026-03-10 11:00")}
	res := e.Desired(now, events)
	if res.Status.Text != "In a meeting" {
		t.Errorf("text = %q, want fallback", res.Status.Text)
	}
}

func TestTemplateParseError(t *testing.T) {
	cfg := testConfig()
	cfg.BusyTemplate = "{{.Summary"
	if _, err := NewEngine(cfg); err == nil {
		t.Error("invalid template should error at construction")
	}
}

func TestFreeStatusConfigured(t *testing.T) {
	cfg := testConfig()
	cfg.FreeText = "available for chats"
	cfg.FreeEmoji = "coffee"
	e := engine(t, cfg)
	now, _ := time.ParseInLocation("2006-01-02 15:04", "2026-03-10 18:00", berlin)
	res := e.Desired(now, nil)
	if res.Busy || res.Status.Text != "available for chats" || res.Status.Emoji != "coffee" {
		t.Errorf("free result = %+v", res)
	}
}
