// Package daemon wires the calendar feeds, the status engine and the Zulip
// client together into a periodic sync loop.
//
// The loop is deliberately simple: every pollInterval it recomputes the
// desired status from the feeds and compares it with what the server
// currently has. It only writes when the desired status differs, and (unless
// disabled) it respects manual status changes: if the remote status was
// changed by something other than ztatus, it holds off until the calendar
// state (busy <-> free) changes again.
package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/j0hax/ztatus/internal/calendar"
	"github.com/j0hax/ztatus/internal/config"
	"github.com/j0hax/ztatus/internal/status"
	"github.com/j0hax/ztatus/internal/zulip"
)

// feedTimeout bounds a single feed fetch.
const feedTimeout = 30 * time.Second

// staleCacheAfter is how long the last successful feed result may be reused
// when the feed keeps failing.
const staleCacheAfter = time.Hour

// Clock provides the current time; replaced in tests.
type Clock interface {
	Now() time.Time
}

type systemClock struct{}

func (systemClock) Now() time.Time { return time.Now() }

// Zulip is the part of the Zulip client the daemon depends on; replaced in
// tests.
type Zulip interface {
	GetStatus(ctx context.Context) (zulip.Status, error)
	SetStatus(ctx context.Context, s zulip.Status) error
}

// Options configures a Daemon.
type Options struct {
	Cfg   *config.Config
	Feeds []calendar.Source
	Zulip Zulip
	Log   *slog.Logger
	Clock Clock // optional, defaults to the system clock
}

type cacheEntry struct {
	events    []calendar.Event
	fetchedAt time.Time
}

// Daemon periodically syncs the Zulip status with the calendar.
type Daemon struct {
	cfg    *config.Config
	feeds  []calendar.Source
	zulip  Zulip
	engine *status.Engine
	log    *slog.Logger
	clock  Clock

	mu        sync.Mutex
	cache     map[string]cacheEntry
	synced    bool         // true after the first successful remote observation
	known     zulip.Status // last remote status known to be authoritative
	lastState statusValue  // busy/free state the daemon last acted on
}

// stateValue distinguishes free/busy/unknown for transition detection.
type statusValue int

const (
	stateUnknown statusValue = iota
	stateFree
	stateBusy
)

// New builds a Daemon.
func New(o Options) (*Daemon, error) {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	engine, err := status.NewEngine(engineConfig(o.Cfg))
	if err != nil {
		return nil, err
	}
	clock := o.Clock
	if clock == nil {
		clock = systemClock{}
	}
	return &Daemon{
		cfg:    o.Cfg,
		feeds:  o.Feeds,
		zulip:  o.Zulip,
		engine: engine,
		log:    o.Log,
		clock:  clock,
		cache:  map[string]cacheEntry{},
	}, nil
}

func engineConfig(cfg *config.Config) status.Config {
	return status.Config{
		BusyTemplate: cfg.Status.BusyTemplate,
		BusyEmoji:    cfg.Status.BusyEmoji,
		FreeText:     cfg.Status.FreeText,
		FreeEmoji:    cfg.Status.FreeEmoji,
		Lead:         cfg.Status.LeadTime.Std(),
		Tail:         cfg.Status.TailTime.Std(),
		Pick:         cfg.Status.Pick,
		MaxLength:    cfg.Status.MaxLength,
	}
}

// Run syncs once immediately, then on every poll tick until ctx is done.
func (d *Daemon) Run(ctx context.Context) error {
	ticker := time.NewTicker(d.cfg.Calendar.PollInterval.Std())
	defer ticker.Stop()

	if err := d.Sync(ctx); err != nil {
		d.log.Error("initial sync failed", "err", err)
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if err := d.Sync(ctx); err != nil {
				d.log.Error("sync failed", "err", err)
			}
		}
	}
}

// Sync performs one fetch-compare-apply cycle.
func (d *Daemon) Sync(ctx context.Context) error {
	now := d.clock.Now()
	events := d.fetchFeeds(ctx, now)
	res := d.engine.Desired(now, events)

	cur, err := d.zulip.GetStatus(ctx)
	if err != nil {
		return fmt.Errorf("get current status: %w", err)
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	switch {
	case cur == res.Status:
		// Remote already matches what we want; adopt it as authoritative.
		d.known = cur
		d.synced = true
		d.lastState = d.stateOf(res.Busy)
		d.log.Debug("status up to date", "busy", res.Busy, "text", res.Status.Text)
		return nil
	case d.shouldApply(cur, res):
		if err := d.zulip.SetStatus(ctx, res.Status); err != nil {
			var rl *zulip.RateLimitError
			if errors.As(err, &rl) {
				d.log.Warn("rate limited by Zulip, will retry next tick", "retry_after", rl.RetryAfter)
				return nil
			}
			return fmt.Errorf("set status: %w", err)
		}
		d.known = res.Status
		d.synced = true
		d.lastState = d.stateOf(res.Busy)
		d.log.Info("status updated",
			"busy", res.Busy,
			"text", res.Status.Text,
			"emoji", res.Status.Emoji,
			"event", eventSummary(res.Event),
		)
	default:
		// Manual change while the calendar state has not changed: hold off
		// until the next free <-> busy transition. known is deliberately
		// not updated so the divergence keeps being detected.
		d.synced = true
		d.lastState = d.stateOf(res.Busy)
		d.log.Info("holding off: status was changed manually",
			"current", cur.Text,
			"desired", res.Status.Text,
		)
	}
	return nil
}

// shouldApply decides whether the desired status may be written, assuming
// cur != desired. d.mu must be held.
func (d *Daemon) shouldApply(cur zulip.Status, res status.Result) bool {
	if !d.cfg.RespectManualStatus {
		return true
	}
	if !d.synced {
		// First observation ever: the calendar wins while busy, but an
		// existing status is left alone while free (it may be intentional,
		// e.g. "on vacation").
		return res.Busy
	}
	manualChange := cur != d.known
	transition := d.lastState != d.stateOf(res.Busy)
	if manualChange && !transition {
		return false
	}
	return true
}

func (d *Daemon) stateOf(busy bool) statusValue {
	if busy {
		return stateBusy
	}
	return stateFree
}

// fetchFeeds fetches all feeds concurrently. A failing feed falls back to
// its last successful result while that result is fresh enough.
func (d *Daemon) fetchFeeds(ctx context.Context, now time.Time) []calendar.Event {
	var (
		wg  sync.WaitGroup
		mu  sync.Mutex
		out []calendar.Event
	)
	for _, src := range d.feeds {
		wg.Add(1)
		go func() {
			defer wg.Done()
			fctx, cancel := context.WithTimeout(ctx, feedTimeout)
			defer cancel()
			events, err := src.Fetch(fctx, now)

			mu.Lock()
			defer mu.Unlock()
			switch {
			case err != nil && len(events) == 0:
				// The feed could not be read at all: fall back to the last
				// successful result while it is fresh enough.
				if cached, ok := d.cache[src.Name()]; ok && now.Sub(cached.fetchedAt) < staleCacheAfter {
					d.log.Warn("feed fetch failed, using cached events", "feed", src.Name(), "err", err)
					out = append(out, cached.events...)
				} else {
					d.log.Warn("feed fetch failed", "feed", src.Name(), "err", err)
				}
			case err != nil:
				// Some events parsed fine but others had problems.
				d.log.Warn("feed fetched with warnings", "feed", src.Name(), "err", err)
				d.cache[src.Name()] = cacheEntry{events: events, fetchedAt: now}
				out = append(out, events...)
			default:
				d.cache[src.Name()] = cacheEntry{events: events, fetchedAt: now}
				out = append(out, events...)
			}
		}()
	}
	wg.Wait()
	return out
}

// Describe computes and prints what would be synced right now, without
// contacting Zulip. Used by -dry-run.
func (d *Daemon) Describe(ctx context.Context) error {
	now := d.clock.Now()
	events := d.fetchFeeds(ctx, now)
	res := d.engine.Desired(now, events)

	fmt.Printf("now:    %s\n", now.Format(time.RFC3339))
	fmt.Printf("events: %d considered, %d active\n", len(events), len(d.engine.Active(now, events)))
	if res.Busy {
		ev := res.Event
		fmt.Printf("busy:   %s (%s - %s, feed %s)\n", ev.Summary, ev.Start.Format("15:04"), ev.End.Format("15:04"), ev.Feed)
	} else {
		fmt.Println("busy:   no")
	}
	fmt.Printf("status: text=%q emoji=%q\n", res.Status.Text, res.Status.Emoji)
	return nil
}

func eventSummary(ev *calendar.Event) string {
	if ev == nil {
		return ""
	}
	return ev.Summary
}
