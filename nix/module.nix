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
    mkMerge
    optionalAttrs
    ;
  cfg = config.services.ztatus;
  settingsFormat = pkgs.formats.yaml { };
  configFile = settingsFormat.generate "ztatus.yaml" cfg.settings;
in
{
  options.services.ztatus = {
    enable = mkEnableOption "ztatus, the calendar-driven Zulip status daemon";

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
              { name = "work"; url = "https://outlook.office.com/owa/calendar/.../calendar.ics"; redactText = "In a meeting"; }
            ];
          };
          status.busyTemplate = "{{.Summary}}";
        }
      '';
    };

    environmentFile = mkOption {
      type = lib.types.nullOr lib.types.path;
      default = null;
      description = ''
        Environment file loaded by the systemd service, e.g. produced by
        sops-nix or agenix. Must contain at least

        ```
        ZTATUS_ZULIP_API_KEY=<your api key>
        ```
      '';
    };

    user = mkOption {
      type = lib.types.nullOr lib.types.str;
      default = null;
      description = ''
        Run the daemon as this user instead of a dynamic system user. Only
        needed when reading local calendar files from that user's home
        directory; HTTP feeds work fine with the default dynamic user.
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

    systemd.services.ztatus = {
      description = "ztatus: Zulip status from calendar feeds";
      documentation = [ "https://github.com/j0hax/ztatus" ];
      after = [ "network-online.target" ];
      wants = [ "network-online.target" ];
      wantedBy = [ "multi-user.target" ];

      serviceConfig = mkMerge [
        {
          ExecStart = "${cfg.package}/bin/ztatus -config ${configFile}";
          Restart = "on-failure";
          RestartSec = "10s";

          # Hardening
          NoNewPrivileges = true;
          PrivateTmp = true;
          ProtectSystem = "strict";
          ProtectKernelTunables = true;
          ProtectKernelModules = true;
          ProtectControlGroups = true;
          RestrictAddressFamilies = [
            "AF_UNIX"
            "AF_INET"
            "AF_INET6"
          ];
          LockPersonality = true;
          MemoryDenyWriteExecute = true;
          RestrictRealtime = true;
          SystemCallArchitectures = "native";
        }
        (mkIf (cfg.user == null) {
          DynamicUser = true;
          ProtectHome = true;
        })
        (mkIf (cfg.user != null) {
          User = cfg.user;
          Group = config.users.users.${cfg.user}.group or "users";
          ProtectHome = "read-only";
        })
        (optionalAttrs (cfg.environmentFile != null) {
          EnvironmentFile = cfg.environmentFile;
        })
      ];
    };
  };
}
