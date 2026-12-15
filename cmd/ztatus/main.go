// Command ztatus keeps a Zulip user status in sync with iCalendar feeds.
//
// While an event is active the busy status (rendered from a template) is
// applied; while no event is active the free status (or no status at all) is
// restored. See the README for configuration and NixOS / Home Manager setup.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
	_ "time/tzdata" // embed the timezone database for TZID handling

	"github.com/j0hax/ztatus/internal/calendar"
	"github.com/j0hax/ztatus/internal/config"
	"github.com/j0hax/ztatus/internal/daemon"
	"github.com/j0hax/ztatus/internal/zulip"
)

// version is stamped at build time via -ldflags -X main.version=….
var version = "dev"

const defaultConfigPath = "/etc/ztatus/config.yaml"

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "ztatus:", err)
		os.Exit(1)
	}
}

func run() error {
	var (
		configPath = flag.String("config", "", "path to the config file (default: $ZTATUS_CONFIG, then "+defaultConfigPath+")")
		once       = flag.Bool("once", false, "sync once and exit")
		dryRun     = flag.Bool("dry-run", false, "compute and print the status without contacting Zulip")
		verbose    = flag.Bool("v", false, "enable debug logging")
		showVer    = flag.Bool("version", false, "print version and exit")
	)
	flag.Parse()

	if *showVer {
		fmt.Println("ztatus " + version)
		return nil
	}

	level := slog.LevelInfo
	if *verbose {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))

	path := *configPath
	if path == "" {
		path = os.Getenv("ZTATUS_CONFIG")
	}
	if path == "" {
		path = defaultConfigPath
	}

	cfg, err := config.Load(path)
	if err != nil {
		return err
	}
	apiKey, err := cfg.ResolveAPIKey()
	if err != nil {
		return err
	}

	httpClient := &http.Client{Timeout: 30 * time.Second}
	feeds := make([]calendar.Source, 0, len(cfg.Calendar.Feeds))
	for _, f := range cfg.Calendar.Feeds {
		include, err := calendar.CompileRegexes(f.Include)
		if err != nil {
			return fmt.Errorf("feed %s: %w", f.Name, err)
		}
		exclude, err := calendar.CompileRegexes(f.Exclude)
		if err != nil {
			return fmt.Errorf("feed %s: %w", f.Name, err)
		}
		src, err := calendar.NewSource(calendar.Options{
			Name:    f.Name,
			URL:     f.URL,
			Path:    f.Path,
			Headers: f.Headers,
			Include: include,
			Exclude: exclude,
			Redact:  f.RedactText,
			Client:  httpClient,
		})
		if err != nil {
			return err
		}
		feeds = append(feeds, src)
	}

	zc, err := zulip.New(cfg.Zulip.Site, cfg.Zulip.Email, apiKey, httpClient)
	if err != nil {
		return err
	}

	d, err := daemon.New(daemon.Options{
		Cfg:   cfg,
		Feeds: feeds,
		Zulip: zc,
		Log:   log,
	})
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	switch {
	case *dryRun:
		return d.Describe(ctx)
	case *once:
		if err := d.Sync(ctx); err != nil {
			return err
		}
		log.Info("sync complete")
		return nil
	default:
		log.Info("starting ztatus",
			"version", version,
			"config", path,
			"poll_interval", cfg.Calendar.PollInterval.Std(),
		)
		if err := d.Run(ctx); err != nil && ctx.Err() == nil {
			return err
		}
		return nil
	}
}
