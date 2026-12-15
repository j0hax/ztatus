# ztatus

A small daemon that keeps your **Zulip status** in sync with your **calendars**.

While an event from any of your iCalendar feeds is running, ztatus sets your
status to a rendered summary (e.g. the event title) with an emoji; when no
event is active it restores a configured "free" status — or clears it. It is
written in Go, packaged as a Nix flake, and comes with NixOS and Home Manager
modules.

```text
time=... level=INFO msg="status updated" busy=true text="Standup" emoji="calendar" event="Standup"
time=... level=INFO msg="holding off: status was changed manually" current="on vacation" desired=""
```

## Features

- **Multiple feeds**: remote `https://…ics` URLs (with custom headers, e.g.
  Bearer tokens) and local files (e.g. synced by vdirsyncer).
- **Recurrence**: `RRULE`, `RDATE`, `EXDATE` expansion and
  `RECURRENCE-ID` overrides (moved and cancelled instances) via
  [rrule-go](https://github.com/teambition/rrule-go).
- **Timezones**: `TZID` handling with an embedded timezone database; all-day
  events work correctly.
- **Privacy**: per-feed regular-expression include/exclude filters and a
  per-feed `redactText` so titles from sensitive feeds never reach Zulip.
  Status text is truncated to Zulip's 60-code-point limit.
- **Politeness**: only writes when the status actually changes; respects
  manual status changes until the calendar state changes again; backs off on
  rate limits (`429` + `Retry-After`).
- **Optional lead/tail time**: appear busy a little before a meeting starts
  and stay busy briefly after it ends.

## Usage

### NixOS module (system service)

```nix
# flake.nix of your machine
{
  inputs.ztatus.url = "github:j0hax/ztatus";

  outputs = { self, nixpkgs, ztatus, ... }: {
    nixosConfigurations.my-laptop = nixpkgs.lib.nixosSystem {
      system = "x86_64-linux";
      modules = [
        ztatus.nixosModules.ztatus
        {
          services.ztatus = {
            enable = true;
            environmentFile = "/run/secrets/ztatus-env"; # or sops-nix/agenix
            settings = {
              zulip = {
                site = "https://chat.example.com";
                email = "j0hax@example.com";
                apiKey = "\${ZTATUS_ZULIP_API_KEY}";
              };
              calendar = {
                pollInterval = "5m";
                feeds = [
                  { name = "personal"; url = "https://calendar.google.com/calendar/ical/…/basic.ics"; }
                  { name = "work"; url = "https://outlook.office.com/owa/calendar/…/calendar.ics"; redactText = "In a meeting"; }
                ];
              };
              status.busyTemplate = "{{.Summary}}";
            };
          };
        }
      ];
    };
  };
}
```

The service runs as a hardened dynamic system user. If your feeds are local
files under `/home`, set `services.ztatus.user = "johannes";` so the service
runs as that user instead (files are then read-only accessible).

### Home Manager module (systemd user service)

```nix
{
  imports = [ ztatus.homeManagerModules.ztatus ];

  services.ztatus = {
    enable = true;
    # e.g. a sops-nix secret path
    environmentFile = config.sops.secrets."ztatus-env".path;
    settings = {
      zulip = {
        site = "https://chat.example.com";
        email = "j0hax@example.com";
      };
      calendar.feeds = [
        { name = "local"; path = "${config.xdg.configHome}/ztatus/personal.ics"; }
      ];
      status.busyTemplate = "{{.Summary}}";
    };
  };
}
```

The API key is picked up from the `ZTATUS_ZULIP_API_KEY` environment
variable loaded by the systemd `EnvironmentFile`:

```
# content of the environment file (0600)
ZTATUS_ZULIP_API_KEY=your-api-key
```

Alternatively store the key in a file and point `zulip.apiKeyFile` at it.

### Without Nix

`ztatus.packages.<system>.default` is a normal package; on other systems
`nix run github:j0hax/ztatus -- -config ./ztatus.yaml` works too.

### CLI

```
ztatus -config /etc/ztatus/config.yaml   # run as a daemon (default)
ztatus -config ... -once                  # one sync, then exit
ztatus -config ... -dry-run               # print what would happen, don't touch Zulip
ztatus -config ... -v                     # debug logging
```

## Configuration

See [`config.example.yaml`](config.example.yaml) for an annotated example.

| Option | Default | Description |
| --- | --- | --- |
| `zulip.site` | — | Base URL of the Zulip server. |
| `zulip.email` | — | Account (user or bot) whose status is set. |
| `zulip.apiKey` | — | API key. Prefer `ZTATUS_ZULIP_API_KEY` or `apiKeyFile`. |
| `zulip.apiKeyFile` | — | File containing the API key. |
| `calendar.pollInterval` | `5m` | How often feeds are fetched and evaluated. |
| `calendar.feeds[].url` / `.path` | — | Remote feed or local file (mutually exclusive). |
| `calendar.feeds[].headers` | — | Extra HTTP headers, supports `''${ENV}`. |
| `calendar.feeds[].include` / `.exclude` | — | Summary regular-expression filters; excludes win. |
| `calendar.feeds[].redactText` | — | Replace summaries from this feed in rendered statuses. |
| `status.busyTemplate` | `{{.Summary}}` | Go template; fields `.Summary` `.Location` `.Feed` `.Start` `.End`. |
| `status.busyEmoji` | `calendar` | Zulip emoji name shown while busy. |
| `status.freeText` / `status.freeEmoji` | empty (clear) | Status while no event is active. |
| `status.leadTime` | `0` | Become busy this long before an event starts. |
| `status.tailTime` | `0` | Stay busy this long after an event ends. |
| `status.pick` | `longest` | Which overlapping event wins: `longest` or `first`. |
| `status.maxLength` | `60` | Truncate rendered status to this many code points. |
| `respectManualStatus` | `true` | Hold off when the status was changed by hand. |

### Manual status changes

With `respectManualStatus: true`, the daemon compares the remote status with
the last status it set itself. If they differ, someone (you, or another tool)
changed the status manually: ztatus then **holds off** until the calendar
state changes again (an event starts or ends) and only then takes over. On a
fresh start, a busy event takes over immediately; while free, an existing
status is left alone.

Set `respectManualStatus: false` if you want the calendar to win on every
poll.

## Development

```sh
nix develop            # Go toolchain, gopls, golangci-lint
go test ./...          # unit tests (ICS fixtures, fake clock, httptest)
go run ./cmd/ztatus -config ./config.example.yaml -dry-run
nix build              # build the package
nix flake check        # build + module evaluation checks
```

## Notes and limitations

- Only status text and emoji are managed; Zulip presence/away is untouched
  (Zulip deprecated client-set away in favour of presence settings).
- Recurring occurrences are expanded in a window of 31 days before and 7
  days after "now". A recurring event whose current occurrence started more
  than 31 days ago is not detected (multi-month recurring blocks are rare).
- Calendars are read over plain ICS URLs/files; CalDAV negotiation is out of
  scope (most servers expose a direct ICS URL, and vdirsyncer can bridge the
  rest).

## License

[MIT](LICENSE)
