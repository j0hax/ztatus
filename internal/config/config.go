// Package config loads and validates the ztatus YAML configuration.
//
// The raw YAML text is scanned for environment variable references before
// parsing, so secrets (such as the Zulip API key or feed tokens) can be kept
// out of the configuration file itself:
//
//	${VAR}       substituted with the value of VAR; error if unset
//	${VAR:-def}  substituted with the value of VAR, or "def" if unset
//	$VAR         same as ${VAR}
//	$$           a literal dollar sign
package config

import (
	"bytes"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// EnvAPIKey is the environment variable that, when set, overrides the
// configured Zulip API key. It is the recommended way to provide the key from
// a NixOS EnvironmentFile.
const EnvAPIKey = "ZTATUS_ZULIP_API_KEY"

// Duration is a time.Duration that unmarshals from YAML strings such as
// "5m", "90s" or "1h30m".
type Duration time.Duration

// UnmarshalYAML implements yaml.Unmarshaler.
func (d *Duration) UnmarshalYAML(node *yaml.Node) error {
	var s string
	if err := node.Decode(&s); err != nil {
		return fmt.Errorf("duration must be a string like \"5m\": %w", err)
	}
	parsed, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", s, err)
	}
	*d = Duration(parsed)
	return nil
}

// Std returns the underlying time.Duration.
func (d Duration) Std() time.Duration { return time.Duration(d) }

// Zulip holds the connection settings for the Zulip server.
type Zulip struct {
	// Site is the base URL of the Zulip server, e.g. https://chat.example.com.
	Site string `yaml:"site"`
	// Email of the (bot or personal) account used to set the status.
	Email string `yaml:"email"`
	// APIKey for that account. Prefer providing it via the EnvAPIKey
	// environment variable or APIKeyFile instead.
	APIKey string `yaml:"apiKey"`
	// APIKeyFile is a path to a file containing the API key.
	APIKeyFile string `yaml:"apiKeyFile"`
}

// Feed describes a single iCalendar source.
type Feed struct {
	// Name identifies the feed in logs. Defaults to feed-N.
	Name string `yaml:"name"`
	// URL of a remote .ics feed. Mutually exclusive with Path.
	URL string `yaml:"url"`
	// Path of a local .ics file. Mutually exclusive with URL.
	Path string `yaml:"path"`
	// Headers are extra HTTP headers sent with every request, e.g.
	// Authorization: Bearer ${FEED_TOKEN}.
	Headers map[string]string `yaml:"headers"`
	// Include optionally restricts the feed to events whose summary matches
	// at least one of these regular expressions.
	Include []string `yaml:"include"`
	// Exclude drops events whose summary matches any of these regular
	// expressions. Excludes win over includes.
	Exclude []string `yaml:"exclude"`
	// RedactText, when set, replaces the event summary in rendered statuses
	// for this feed, e.g. "In a meeting".
	RedactText string `yaml:"redactText"`
}

// Calendar groups the feed configuration.
type Calendar struct {
	// PollInterval is how often all feeds are re-fetched and the status
	// re-evaluated.
	PollInterval Duration `yaml:"pollInterval"`
	// Feeds is the list of iCal sources. At least one is required.
	Feeds []Feed `yaml:"feeds"`
}

// Status describes what the Zulip status should look like while busy and
// while free.
type Status struct {
	// BusyTemplate is a Go text/template rendered while an event is active.
	// Available fields: .Summary, .Location, .Feed, .Start, .End.
	BusyTemplate string `yaml:"busyTemplate"`
	// BusyEmoji is the Zulip emoji name shown next to the busy status.
	BusyEmoji string `yaml:"busyEmoji"`
	// FreeText is the status text set when no event is active. The empty
	// string clears the status.
	FreeText string `yaml:"freeText"`
	// FreeEmoji is the emoji set while free. The empty string clears it.
	FreeEmoji string `yaml:"freeEmoji"`
	// LeadTime marks the user busy this long before an event starts.
	LeadTime Duration `yaml:"leadTime"`
	// TailTime keeps the busy status this long after an event ends.
	TailTime Duration `yaml:"tailTime"`
	// Pick selects which event wins when several overlap:
	// "longest" (default) or "first" (earliest start).
	Pick string `yaml:"pick"`
	// MaxLength is the maximum rendered status length in Unicode code
	// points. Zulip rejects anything above 60.
	MaxLength int `yaml:"maxLength"`
}

// Config is the top-level configuration file.
type Config struct {
	Zulip    Zulip    `yaml:"zulip"`
	Calendar Calendar `yaml:"calendar"`
	Status   Status   `yaml:"status"`
	// RespectManualStatus makes the daemon hold off when the remote status
	// was changed by something other than ztatus, until the calendar state
	// (busy <-> free) changes again.
	RespectManualStatus bool `yaml:"respectManualStatus"`
}

var envRe = regexp.MustCompile(`\$\$|\$\{([A-Za-z_][A-Za-z0-9_]*)(?::-([^}]*))?\}|\$([A-Za-z_][A-Za-z0-9_]*)`)

// ExpandEnv substitutes environment variable references in s as described in
// the package documentation.
func ExpandEnv(s string) (string, error) {
	var firstErr error
	out := envRe.ReplaceAllStringFunc(s, func(m string) string {
		switch {
		case m == "$$":
			return "$"
		case strings.HasPrefix(m, "${"):
			inner := m[2 : len(m)-1]
			name, def := inner, ""
			hasDef := false
			if i := strings.Index(inner, ":-"); i >= 0 {
				name, def, hasDef = inner[:i], inner[i+2:], true
			}
			if v, ok := os.LookupEnv(name); ok {
				return v
			}
			if hasDef {
				return def
			}
			if firstErr == nil {
				firstErr = fmt.Errorf("environment variable %s is not set (referenced as %s)", name, m)
			}
			return m
		default:
			name := m[1:]
			if v, ok := os.LookupEnv(name); ok {
				return v
			}
			if firstErr == nil {
				firstErr = fmt.Errorf("environment variable %s is not set (referenced as %s)", name, m)
			}
			return m
		}
	})
	if firstErr != nil {
		return "", firstErr
	}
	return out, nil
}

// Load reads, expands, parses and validates the configuration file at path.
func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config %s: %w", path, err)
	}
	expanded, err := ExpandEnv(string(raw))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	var cfg Config
	dec := yaml.NewDecoder(bytes.NewReader([]byte(expanded)))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	cfg.applyDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &cfg, nil
}

func (c *Config) applyDefaults() {
	if c.Calendar.PollInterval == 0 {
		c.Calendar.PollInterval = Duration(5 * time.Minute)
	}
	if c.Status.BusyTemplate == "" {
		c.Status.BusyTemplate = "{{.Summary}}"
	}
	if c.Status.Pick == "" {
		c.Status.Pick = "longest"
	}
	if c.Status.MaxLength == 0 {
		c.Status.MaxLength = 60
	}
	for i := range c.Calendar.Feeds {
		if c.Calendar.Feeds[i].Name == "" {
			c.Calendar.Feeds[i].Name = fmt.Sprintf("feed-%d", i+1)
		}
	}
}

// Validate checks the configuration for consistency. It does not read
// APIKeyFile; use ResolveAPIKey for that.
func (c *Config) Validate() error {
	var errs []string
	add := func(format string, args ...any) { errs = append(errs, fmt.Sprintf(format, args...)) }

	if c.Zulip.Site == "" {
		add("zulip.site is required")
	} else if _, err := parseSite(c.Zulip.Site); err != nil {
		add("zulip.site: %v", err)
	}
	if c.Zulip.Email == "" {
		add("zulip.email is required")
	}
	if c.Zulip.APIKey == "" && c.Zulip.APIKeyFile == "" && os.Getenv(EnvAPIKey) == "" {
		add("zulip API key missing: set %s, zulip.apiKeyFile or zulip.apiKey", EnvAPIKey)
	}
	if len(c.Calendar.Feeds) == 0 {
		add("calendar.feeds must contain at least one feed")
	}
	for i, f := range c.Calendar.Feeds {
		if f.URL == "" && f.Path == "" {
			add("calendar.feeds[%d] (%s): either url or path is required", i, f.Name)
		}
		if f.URL != "" && f.Path != "" {
			add("calendar.feeds[%d] (%s): url and path are mutually exclusive", i, f.Name)
		}
		for _, field := range []struct {
			name string
			pats []string
		}{
			{"include", f.Include},
			{"exclude", f.Exclude},
		} {
			for _, p := range field.pats {
				if _, err := regexp.Compile(p); err != nil {
					add("calendar.feeds[%d] (%s): %s: invalid regex %q: %v", i, f.Name, field.name, p, err)
				}
			}
		}
	}
	if c.Calendar.PollInterval <= 0 {
		add("calendar.pollInterval must be positive")
	}
	switch c.Status.Pick {
	case "longest", "first":
	default:
		add("status.pick must be \"longest\" or \"first\"")
	}
	if c.Status.MaxLength <= 0 {
		add("status.maxLength must be positive")
	}
	if len(errs) > 0 {
		return fmt.Errorf("invalid config:\n  %s", strings.Join(errs, "\n  "))
	}
	return nil
}

func parseSite(site string) (*url.URL, error) {
	s := strings.TrimSpace(site)
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("unsupported scheme %q", u.Scheme)
	}
	if u.Host == "" {
		return nil, fmt.Errorf("missing host")
	}
	return u, nil
}

// ResolveAPIKey returns the Zulip API key. Precedence: APIKeyFile, then the
// EnvAPIKey environment variable, then the inline APIKey.
func (c *Config) ResolveAPIKey() (string, error) {
	if c.Zulip.APIKeyFile != "" {
		raw, err := os.ReadFile(c.Zulip.APIKeyFile)
		if err != nil {
			return "", fmt.Errorf("read zulip.apiKeyFile: %w", err)
		}
		return strings.TrimSpace(string(raw)), nil
	}
	if v := os.Getenv(EnvAPIKey); v != "" {
		return v, nil
	}
	return c.Zulip.APIKey, nil
}
