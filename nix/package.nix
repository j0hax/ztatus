{
  lib,
  buildGoModule,
  version ? "0.1.0",
}:

buildGoModule {
  pname = "ztatus";
  inherit version;

  src = ../.;

  # Dependency sources are fetched by a hash-verified fetcher derivation;
  # update vendorHash on every change to go.mod/go.sum (nix prints the
  # expected hash on mismatch).
  vendorHash = "sha256-Hd+pdMmj5Brmx/1yOt976QZuqRe/iVyMo83rj+7shzM=";

  ldflags = [
    "-s"
    "-w"
    "-X main.version=${version}"
    "-X github.com/j0hax/ztatus/internal/zulip.Version=${version}"
    "-X github.com/j0hax/ztatus/internal/calendar.Version=${version}"
  ];

  doCheck = true;

  meta = with lib; {
    description = "Keep your Zulip status in sync with your calendars";
    longDescription = ''
      ztatus is a small daemon that watches one or more iCalendar feeds and
      updates your Zulip user status accordingly: busy while an event is
      running (rendered from a Go template), free status or no status
      otherwise. It respects manual status changes and ships with NixOS and
      Home Manager modules.
    '';
    homepage = "https://github.com/j0hax/ztatus";
    license = licenses.mit;
    mainProgram = "ztatus";
    platforms = platforms.unix;
  };
}
