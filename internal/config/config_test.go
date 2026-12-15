package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeTemp(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadFull(t *testing.T) {
	path := writeTemp(t, `
zulip:
  site: https://chat.example.com
  email: me@example.com
  apiKey: secret

calendar:
  pollInterval: 2m
  feeds:
    - name: private
      url: https://example.com/calendar.ics
    - name: work
      path: /tmp/work.ics
      headers:
        Authorization: Bearer tok
      exclude: ["^Lunch"]
      redactText: "In a meeting"

status:
  busyTemplate: "{{.Summary}}"
  busyEmoji: "calendar"
  freeText: "available"
  leadTime: 2m
  tailTime: 90s
  pick: first
  maxLength: 40

respectManualStatus: true
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Zulip.Site != "https://chat.example.com" {
		t.Errorf("site = %q", cfg.Zulip.Site)
	}
	if cfg.Calendar.PollInterval.Std() != 2*time.Minute {
		t.Errorf("pollInterval = %s", cfg.Calendar.PollInterval.Std())
	}
	if len(cfg.Calendar.Feeds) != 2 {
		t.Fatalf("feeds = %d", len(cfg.Calendar.Feeds))
	}
	if cfg.Calendar.Feeds[1].Headers["Authorization"] != "Bearer tok" {
		t.Errorf("headers not parsed")
	}
	if cfg.Status.LeadTime.Std() != 2*time.Minute || cfg.Status.TailTime.Std() != 90*time.Second {
		t.Errorf("lead/tail not parsed: %s %s", cfg.Status.LeadTime.Std(), cfg.Status.TailTime.Std())
	}
	if cfg.Status.Pick != "first" || cfg.Status.MaxLength != 40 {
		t.Errorf("pick/maxLength not parsed")
	}
}

func TestDefaults(t *testing.T) {
	path := writeTemp(t, `
zulip:
  site: chat.example.com
  email: me@example.com
  apiKey: k
calendar:
  feeds:
    - url: https://example.com/x.ics
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Calendar.PollInterval.Std() != 5*time.Minute {
		t.Errorf("pollInterval default = %s", cfg.Calendar.PollInterval.Std())
	}
	if cfg.Status.BusyTemplate != "{{.Summary}}" {
		t.Errorf("busyTemplate default = %q", cfg.Status.BusyTemplate)
	}
	if cfg.Status.Pick != "longest" {
		t.Errorf("pick default = %q", cfg.Status.Pick)
	}
	if cfg.Status.MaxLength != 60 {
		t.Errorf("maxLength default = %d", cfg.Status.MaxLength)
	}
	if cfg.Calendar.Feeds[0].Name != "feed-1" {
		t.Errorf("feed name default = %q", cfg.Calendar.Feeds[0].Name)
	}
}

func TestExpandEnv(t *testing.T) {
	t.Setenv("ZS_TOKEN", "abc")
	t.Setenv("ZS_EMPTY", "")
	cases := []struct{ in, want, wantErr string }{
		{"${ZS_TOKEN}", "abc", ""},
		{"$ZS_TOKEN", "abc", ""},
		{"${ZS_UNSET:-fallback}", "fallback", ""},
		{"$${literal}", "${literal}", ""}, // $$ escapes the dollar
		{"$$VAR", "$VAR", ""},             // $$ prevents expansion
		{"${ZS_EMPTY:-def}", "", ""},
		{"${ZS_UNSET}", "", "environment variable ZS_UNSET is not set"},
		{"$ZS_UNSET", "", "environment variable ZS_UNSET is not set"},
	}
	for _, tc := range cases {
		got, err := ExpandEnv(tc.in)
		if tc.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("ExpandEnv(%q) error = %v, want containing %q", tc.in, err, tc.wantErr)
			}
			continue
		}
		if err != nil {
			t.Errorf("ExpandEnv(%q): %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("ExpandEnv(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestExpandEnvDoesNotTouchPlainDollars(t *testing.T) {
	// Regex patterns like ^Lunch$ must survive expansion.
	got, err := ExpandEnv(`exclude: ["^Lunch$", "^Break$"]`)
	if err != nil {
		t.Fatal(err)
	}
	if got != `exclude: ["^Lunch$", "^Break$"]` {
		t.Errorf("got %q", got)
	}
}

func TestValidationErrors(t *testing.T) {
	cases := []struct {
		name string
		yaml string
		want string
	}{
		{"missing site", "zulip: {email: a@b.c, apiKey: k}\ncalendar: {feeds: [{url: https://x/y.ics}]}", "zulip.site is required"},
		{"no feeds", "zulip: {site: https://x.example, email: a@b.c, apiKey: k}\ncalendar: {feeds: []}", "at least one feed"},
		{"url and path", "zulip: {site: https://x.example, email: a@b.c, apiKey: k}\ncalendar: {feeds: [{url: https://x/y.ics, path: /x}]}", "mutually exclusive"},
		{"no source", "zulip: {site: https://x.example, email: a@b.c, apiKey: k}\ncalendar: {feeds: [{name: a}]}", "either url or path is required"},
		{"bad regex", "zulip: {site: https://x.example, email: a@b.c, apiKey: k}\ncalendar: {feeds: [{url: https://x/y.ics, exclude: ['^[']}]}", "invalid regex"},
		{"bad pick", "zulip: {site: https://x.example, email: a@b.c, apiKey: k}\ncalendar: {feeds: [{url: https://x/y.ics}]}\nstatus: {pick: newest}", "status.pick"},
		{"no key", "zulip: {site: https://x.example, email: a@b.c}\ncalendar: {feeds: [{url: https://x/y.ics}]}", "API key missing"},
		{"unknown key", "zulip: {site: https://x.example, email: a@b.c, apiKey: k}\nkalender: {}", "field kalender not found"}, //nolint:lll // field name intentionally misspelled
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := writeTemp(t, tc.yaml)
			_, err := Load(path)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Load error = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestResolveAPIKeyPrecedence(t *testing.T) {
	keyFile := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(keyFile, []byte("file-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := &Config{Zulip: Zulip{APIKey: "inline"}}
	if got, _ := cfg.ResolveAPIKey(); got != "inline" {
		t.Errorf("inline: got %q", got)
	}

	t.Setenv(EnvAPIKey, "env-key")
	if got, _ := cfg.ResolveAPIKey(); got != "env-key" {
		t.Errorf("env: got %q", got)
	}

	cfg.Zulip.APIKeyFile = keyFile
	if got, _ := cfg.ResolveAPIKey(); got != "file-key" {
		t.Errorf("file: got %q", got)
	}

	cfg.Zulip.APIKeyFile = filepath.Join(t.TempDir(), "missing")
	if _, err := cfg.ResolveAPIKey(); err == nil {
		t.Error("missing key file should error")
	}
}
