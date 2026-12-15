{
  config,
  lib,
  pkgs,
  ...
}:

let
  inherit (lib)
    mkEnableOption
    mkOption
    mkIf
    optionalAttrs
    ;
  cfg = config.services.ztatus;
  settingsFormat = pkgs.formats.yaml { };
  configFile = settingsFormat.generate "ztatus.yaml" cfg.settings;
in
{
  options.services.ztatus = {
    enable = mkEnableOption "ztatus, the calendar-driven Zulip status daemon (systemd user service)";

    package = mkOption {
      type = lib.types.package;
      default = pkgs.callPackage ./package.nix { };
      defaultText = lib.literalExpression "pkgs.ztatus";
      description = "The ztatus package to use.";
    };

    settings = mkOption {
      type = settingsFormat.type;
      default = { };
      description = ''
        ztatus configuration, rendered to YAML. See
        {file}`config.example.yaml` in the repository for a full annotated
        example. Secrets should be referenced through environment variables
        (`''${VAR}`) that are provided via
        {option}`services.ztatus.environmentFile`.
      '';
      example = lib.literalExpression ''
        {
          zulip = {
            site = "https://chat.example.com";
            email = "j0hax@example.com";
            apiKey = "\''${ZTATUS_ZULIP_API_KEY}";
          };
          calendar = {
            pollInterval = "5m";
            feeds = [
              { name = "personal"; url = "https://calendar.google.com/calendar/ical/.../basic.ics"; }
              { name = "local"; path = "\''${config.xdg.configHome}/ztatus/personal.ics"; }
            ];
          };
          status.busyTemplate = "{{.Summary}}";
        }
      '';
    };

    environmentFile = mkOption {
      type = lib.types.nullOr (lib.types.oneOf [ lib.types.path lib.types.str ]);
      default = null;
      description = ''
        Environment file loaded by the systemd user service, e.g. a secret
        managed by sops-nix. Must contain at least

        ```
        ZTATUS_ZULIP_API_KEY=<your api key>
        ```
      '';
    };
  };

  config = mkIf cfg.enable {
    assertions = [
      {
        assertion =
          cfg.environmentFile != null
          || ((cfg.settings.zulip.apiKey or null) != null)
          || ((cfg.settings.zulip.apiKeyFile or null) != null);
        message = "services.ztatus: provide the Zulip API key via services.ztatus.environmentFile, settings.zulip.apiKeyFile or settings.zulip.apiKey.";
      }
    ];
    warnings = lib.optional ((cfg.settings.zulip.apiKey or null) != null) ''
      services.ztatus.settings.zulip.apiKey is rendered into a world-readable
      file in the Nix store. Prefer services.ztatus.environmentFile or
      settings.zulip.apiKeyFile instead.
    '';

    systemd.user.services.ztatus = {
      Unit = {
        Description = "ztatus: Zulip status from calendar feeds";
        Documentation = [ "https://github.com/j0hax/ztatus" ];
      };
      Install = {
        WantedBy = [ "default.target" ];
      };
      Service = {
        ExecStart = "${cfg.package}/bin/ztatus -config ${configFile}";
        Restart = "on-failure";
        RestartSec = "10s";
      } // optionalAttrs (cfg.environmentFile != null) {
        EnvironmentFile = toString cfg.environmentFile;
      };
    };
  };
}
