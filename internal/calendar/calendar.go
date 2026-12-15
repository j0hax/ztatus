// Package calendar fetches and parses iCalendar feeds into concrete event
// occurrences.
//
// It supports remote feeds (HTTP) and local files, filters events by summary
// (include/exclude regular expressions), and expands recurring events
// (RRULE/RDATE/EXDATE) including overridden or cancelled instances
// (RECURRENCE-ID).
package calendar

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	ics "github.com/arran4/golang-ical"
)

// Version is stamped at build time via
// -ldflags -X github.com/j0hax/ztatus/internal/calendar.Version=….
var Version = "dev"

// maxBodyBytes bounds how much of a feed response is read.
const maxBodyBytes = 16 << 20

// Event is a single concrete occurrence of a calendar event.
type Event struct {
	UID      string
	Feed     string
	Summary  string
	Location string
	Start    time.Time
	End      time.Time
	AllDay   bool
	// Redact, when set, replaces the summary in rendered statuses. This
	// keeps event titles from feeds marked as private out of Zulip.
	Redact string
}

// Source produces events from one configured feed.
type Source interface {
	Name() string
	// Fetch returns the events for this feed. Implementations must honour
	// the context and treat now as the reference time for recurrence
	// expansion.
	Fetch(ctx context.Context, now time.Time) ([]Event, error)
}

// Options configures a feed Source.
type Options struct {
	// Name identifies the feed in logs.
	Name string
	// URL of a remote .ics feed. Mutually exclusive with Path.
	URL string
	// Path of a local .ics file. Mutually exclusive with URL.
	Path string
	// Headers are extra HTTP headers sent with every request.
	Headers map[string]string
	// Include restricts the feed to events whose summary matches at least
	// one of these regular expressions (empty means: match everything).
	Include []*regexp.Regexp
	// Exclude drops events whose summary matches any of these regular
	// expressions. Excludes win over includes.
	Exclude []*regexp.Regexp
	// Redact replaces event summaries in rendered statuses when set.
	Redact string
	// Client is the HTTP client used for URL feeds. Nil selects a client
	// with a 30-second timeout.
	Client *http.Client
}

// NewSource builds a Source for one feed.
func NewSource(o Options) (Source, error) {
	switch {
	case o.URL != "" && o.Path != "":
		return nil, fmt.Errorf("feed %q: url and path are mutually exclusive", o.Name)
	case o.URL != "":
		if o.Client == nil {
			o.Client = &http.Client{Timeout: 30 * time.Second}
		}
		return &httpSource{opts: o}, nil
	case o.Path != "":
		return &fileSource{opts: o}, nil
	default:
		return nil, fmt.Errorf("feed %q: either url or path is required", o.Name)
	}
}

// filter applies include/exclude regular expressions to event summaries.
type filter struct {
	include []*regexp.Regexp
	exclude []*regexp.Regexp
}

// match reports whether an event with the given summary passes the filter.
func (f *filter) match(summary string) bool {
	if f == nil {
		return true
	}
	if len(f.include) > 0 {
		matched := false
		for _, re := range f.include {
			if re.MatchString(summary) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	for _, re := range f.exclude {
		if re.MatchString(summary) {
			return false
		}
	}
	return true
}

// CompileRegexes compiles patterns, wrapping errors with their index.
func CompileRegexes(patterns []string) ([]*regexp.Regexp, error) {
	out := make([]*regexp.Regexp, 0, len(patterns))
	for i, p := range patterns {
		re, err := regexp.Compile(p)
		if err != nil {
			return nil, fmt.Errorf("invalid regex %d (%q): %w", i, p, err)
		}
		out = append(out, re)
	}
	return out, nil
}

type httpSource struct {
	opts Options
}

func (s *httpSource) Name() string { return s.opts.Name }

func (s *httpSource) Fetch(ctx context.Context, now time.Time) ([]Event, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.opts.URL, nil)
	if err != nil {
		return nil, fmt.Errorf("feed %s: %w", s.opts.Name, err)
	}
	req.Header.Set("User-Agent", "ztatus/"+Version)
	req.Header.Set("Accept", "text/calendar, text/plain;q=0.9, */*;q=0.5")
	for k, v := range s.opts.Headers {
		req.Header.Set(k, v)
	}
	resp, err := s.opts.Client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("feed %s: fetch: %w", s.opts.Name, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("feed %s: unexpected HTTP status %s", s.opts.Name, resp.Status)
	}
	return finishParse(io.LimitReader(resp.Body, maxBodyBytes), s.opts, now)
}

type fileSource struct {
	opts Options
}

func (s *fileSource) Name() string { return s.opts.Name }

func (s *fileSource) Fetch(_ context.Context, now time.Time) ([]Event, error) {
	f, err := os.Open(s.opts.Path)
	if err != nil {
		return nil, fmt.Errorf("feed %s: %w", s.opts.Name, err)
	}
	defer func() { _ = f.Close() }()
	return finishParse(io.LimitReader(f, maxBodyBytes), s.opts, now)
}

// finishParse runs parseICS and folds per-event warnings into a single error
// without discarding the successfully parsed events.
func finishParse(r io.Reader, o Options, now time.Time) ([]Event, error) {
	events, warnings := parseICS(r, o, now)
	if len(warnings) == 0 {
		return events, nil
	}
	return events, errors.Join(warnings...)
}

// propValue returns the first value of a property, or "".
func propValue(ev *ics.VEvent, prop ics.ComponentProperty) string {
	p := ev.GetProperty(prop)
	if p == nil {
		return ""
	}
	return strings.TrimSpace(p.Value)
}
