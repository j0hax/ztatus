package daemon

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/j0hax/ztatus/internal/calendar"
	"github.com/j0hax/ztatus/internal/config"
	"github.com/j0hax/ztatus/internal/zulip"
)

var berlin = mustBerlin()

func mustBerlin() *time.Location {
	loc, _ := time.LoadLocation("Europe/Berlin")
	return loc
}

type fakeClock struct{ t time.Time }

func (c *fakeClock) Now() time.Time { return c.t }

type fakeZulip struct {
	mu     sync.Mutex
	cur    zulip.Status
	getErr error
	setErr error
	gets   int
	sets   int
}

func (f *fakeZulip) GetStatus(_ context.Context) (zulip.Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gets++
	return f.cur, f.getErr
}

func (f *fakeZulip) SetStatus(_ context.Context, s zulip.Status) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sets++
	if f.setErr != nil {
		return f.setErr
	}
	f.cur = s
	return nil
}

type fakeSource struct {
	name   string
	events []calendar.Event
	err    error
}

func (f *fakeSource) Name() string { return f.name }

func (f *fakeSource) Fetch(_ context.Context, _ time.Time) ([]calendar.Event, error) {
	return f.events, f.err
}

func eventAt(day string, start, end string, summary string) calendar.Event {
	s, _ := time.ParseInLocation("2006-01-02 15:04", day+" "+start, berlin)
	e, _ := time.ParseInLocation("2006-01-02 15:04", day+" "+end, berlin)
	return calendar.Event{UID: summary, Feed: "test", Summary: summary, Start: s, End: e}
}

func testConfig(respect bool) *config.Config {
	return &config.Config{
		Zulip:    config.Zulip{Site: "https://chat.example.com", Email: "a@b.c", APIKey: "k"},
		Calendar: config.Calendar{Feeds: []config.Feed{{Name: "test", URL: "https://feed/x.ics"}}},
		Status: config.Status{
			BusyTemplate: "{{.Summary}}",
			BusyEmoji:    "calendar",
			Pick:         "longest",
			MaxLength:    60,
		},
		RespectManualStatus: respect,
	}
}

func newDaemon(t *testing.T, cfg *config.Config, src calendar.Source, z *fakeZulip, clock *fakeClock) *Daemon {
	t.Helper()
	d, err := New(Options{
		Cfg:   cfg,
		Feeds: []calendar.Source{src},
		Zulip: z,
		Log:   slog.New(slog.DiscardHandler),
		Clock: clock,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return d
}

// duringMeeting returns a clock inside the daily meeting
// 2026-03-10 10:00 - 11:00 (Berlin).
func duringMeeting() *fakeClock {
	t, _ := time.ParseInLocation("2006-01-02 15:04", "2026-03-10 10:30", berlin)
	return &fakeClock{t: t}
}

func afterMeeting() *fakeClock {
	t, _ := time.ParseInLocation("2006-01-02 15:04", "2026-03-10 12:00", berlin)
	return &fakeClock{t: t}
}

func TestBootDuringEventAppliesBusy(t *testing.T) {
	z := &fakeZulip{cur: zulip.Status{Text: "on vacation"}}
	clock := duringMeeting()
	src := &fakeSource{name: "test", events: []calendar.Event{
		eventAt("2026-03-10", "10:00", "11:00", "Standup"),
	}}
	d := newDaemon(t, testConfig(true), src, z, clock)
	if err := d.Sync(context.Background()); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if z.cur.Text != "Standup" || z.cur.Emoji != "calendar" {
		t.Errorf("status = %+v", z.cur)
	}
}

func TestBootWhileFreeRespectsManualStatus(t *testing.T) {
	z := &fakeZulip{cur: zulip.Status{Text: "on vacation"}}
	clock := afterMeeting()
	src := &fakeSource{name: "test"} // no events: free
	d := newDaemon(t, testConfig(true), src, z, clock)
	if err := d.Sync(context.Background()); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if z.sets != 0 {
		t.Errorf("sets = %d, want 0 (manual status must be left alone)", z.sets)
	}
}

func TestBootWhileFreeWithoutRespectClears(t *testing.T) {
	z := &fakeZulip{cur: zulip.Status{Text: "on vacation"}}
	clock := afterMeeting()
	src := &fakeSource{name: "test"}
	d := newDaemon(t, testConfig(false), src, z, clock)
	if err := d.Sync(context.Background()); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if z.cur != (zulip.Status{}) {
		t.Errorf("status = %+v, want cleared", z.cur)
	}
}

func TestManualChangeDuringEventHoldsUntilTransition(t *testing.T) {
	z := &fakeZulip{}
	clock := duringMeeting()
	src := &fakeSource{name: "test", events: []calendar.Event{
		eventAt("2026-03-10", "10:00", "11:00", "Standup"),
	}}
	d := newDaemon(t, testConfig(true), src, z, clock)

	// First sync applies the busy status.
	if err := d.Sync(context.Background()); err != nil {
		t.Fatalf("Sync 1: %v", err)
	}
	if z.cur.Text != "Standup" {
		t.Fatalf("after first sync status = %+v", z.cur)
	}

	// The user changes their status manually while still busy.
	z.cur = zulip.Status{Text: "Lunch with team"}
	if err := d.Sync(context.Background()); err != nil {
		t.Fatalf("Sync 2: %v", err)
	}
	if z.cur.Text != "Lunch with team" {
		t.Errorf("manual status was overwritten: %+v", z.cur)
	}

	// The event ends: the daemon takes over again and applies the free
	// status.
	clock.t = *afterMeetingTime()
	src.events = nil
	if err := d.Sync(context.Background()); err != nil {
		t.Fatalf("Sync 3: %v", err)
	}
	if z.cur != (zulip.Status{}) {
		t.Errorf("after transition status = %+v, want cleared", z.cur)
	}
}

func afterMeetingTime() *time.Time {
	tm, _ := time.ParseInLocation("2006-01-02 15:04", "2026-03-10 12:00", berlin)
	return &tm
}

func TestNextEventAppliesAfterFreePeriod(t *testing.T) {
	z := &fakeZulip{}
	clock := afterMeeting()
	src := &fakeSource{name: "test", events: []calendar.Event{
		eventAt("2026-03-10", "14:00", "15:00", "Design review"),
	}}
	d := newDaemon(t, testConfig(true), src, z, clock)

	if err := d.Sync(context.Background()); err != nil {
		t.Fatalf("Sync 1: %v", err)
	}
	if z.sets != 0 {
		t.Errorf("sets = %d, want 0 while free with no prior status", z.sets)
	}

	// Event starts.
	clock.t, _ = time.ParseInLocation("2006-01-02 15:04", "2026-03-10 14:05", berlin)
	if err := d.Sync(context.Background()); err != nil {
		t.Fatalf("Sync 2: %v", err)
	}
	if z.cur.Text != "Design review" {
		t.Errorf("status = %+v", z.cur)
	}
}

func TestFeedFailureUsesCachedEvents(t *testing.T) {
	z := &fakeZulip{}
	clock := duringMeeting()
	src := &fakeSource{name: "test", events: []calendar.Event{
		eventAt("2026-03-10", "10:00", "11:00", "Standup"),
	}}
	d := newDaemon(t, testConfig(true), src, z, clock)

	if err := d.Sync(context.Background()); err != nil {
		t.Fatalf("Sync 1: %v", err)
	}

	// Feed starts failing; cached events must keep the status correct.
	src.err = errors.New("network down")
	src.events = nil
	if err := d.Sync(context.Background()); err != nil {
		t.Fatalf("Sync 2: %v", err)
	}
	if z.cur.Text != "Standup" {
		t.Errorf("status = %+v, want busy from cache", z.cur)
	}
}

func TestGetStatusFailureAbortsSync(t *testing.T) {
	z := &fakeZulip{getErr: errors.New("server down")}
	clock := duringMeeting()
	src := &fakeSource{name: "test", events: []calendar.Event{
		eventAt("2026-03-10", "10:00", "11:00", "Standup"),
	}}
	d := newDaemon(t, testConfig(true), src, z, clock)
	if err := d.Sync(context.Background()); err == nil {
		t.Fatal("want error when GetStatus fails")
	}
	if z.sets != 0 {
		t.Errorf("sets = %d, want 0", z.sets)
	}
}

func TestRemoteAlreadyMatches(t *testing.T) {
	z := &fakeZulip{cur: zulip.Status{Text: "Standup", Emoji: "calendar"}}
	clock := duringMeeting()
	src := &fakeSource{name: "test", events: []calendar.Event{
		eventAt("2026-03-10", "10:00", "11:00", "Standup"),
	}}
	d := newDaemon(t, testConfig(true), src, z, clock)
	if err := d.Sync(context.Background()); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if z.sets != 0 {
		t.Errorf("sets = %d, want 0", z.sets)
	}
}

func TestRateLimitIsNotAnError(t *testing.T) {
	z := &fakeZulip{setErr: &zulip.RateLimitError{RetryAfter: time.Minute, Msg: "slow down"}}
	clock := duringMeeting()
	src := &fakeSource{name: "test", events: []calendar.Event{
		eventAt("2026-03-10", "10:00", "11:00", "Standup"),
	}}
	d := newDaemon(t, testConfig(true), src, z, clock)
	if err := d.Sync(context.Background()); err != nil {
		t.Fatalf("Sync: %v", err)
	}
}
