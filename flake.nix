{
  description = "ztatus — keep your Zulip status in sync with your calendars";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
    # Only needed to evaluate the Home Manager module in `nix flake check`.
    home-manager = {
      url = "github:nix-community/home-manager";
      inputs.nixpkgs.follows = "nixpkgs";
    };
  };

  outputs =
    { self, nixpkgs, home-manager }:
    let
      systems = [
        "x86_64-linux"
        "aarch64-linux"
        "x86_64-darwin"
        "aarch64-darwin"
      ];
      forAllSystems = f: nixpkgs.lib.genAttrs systems (system: f nixpkgs.legacyPackages.${system});

      version = self.rev or self.dirtyShortRev or self.lastModifiedDate or "unknown";

      # Minimal settings used to evaluate both modules in `nix flake check`.
      evalSettings = {
        zulip = {
          site = "https://chat.example.com";
          email = "user@example.com";
          apiKey = "not-a-real-key";
        };
        calendar.feeds = [
          {
            name = "example";
            url = "https://example.com/calendar.ics";
          }
        ];
      };
    in
    {
      packages = forAllSystems (pkgs: rec {
        ztatus = pkgs.callPackage ./nix/package.nix { inherit version; };
        default = ztatus;
      });

      overlays.default = final: _prev: {
        ztatus = final.callPackage ./nix/package.nix { inherit version; };
      };

      devShells = forAllSystems (pkgs: {
        default = pkgs.mkShell {
          packages = with pkgs; [
            go
            gopls
            golangci-lint
          ];
        };
      });

      nixosModules = {
        ztatus = ./nix/module.nix;
        default = self.nixosModules.ztatus;
      };

      homeManagerModules = {
        ztatus = ./nix/hm-module.nix;
        default = self.homeManagerModules.ztatus;
      };

      checks = forAllSystems (pkgs: {
        ztatus = self.packages.${pkgs.system}.ztatus;

        nixos-module = (nixpkgs.lib.nixosSystem {
          inherit (pkgs) system;
          modules = [
            self.nixosModules.ztatus
            {
              # Minimal machine definition so the evaluation succeeds; this
              # only checks that the module evaluates and its assertions
              # pass, nothing is built.
              boot.loader.grub.devices = [ "/dev/null" ];
              fileSystems."/" = {
                device = "/dev/disk/by-label/nixos";
                fsType = "ext4";
              };
              system.stateVersion = "25.11";
              services.ztatus = {
                enable = true;
                settings = evalSettings;
              };
            }
          ];
        }).config.system.build.toplevel;

        home-manager-module = (home-manager.lib.homeManagerConfiguration {
          inherit pkgs;
          modules = [
            self.homeManagerModules.ztatus
            {
              home.username = "user";
              home.homeDirectory = "/home/user";
              home.stateVersion = "25.05";
              services.ztatus = {
                enable = true;
                settings = evalSettings;
              };
            }
          ];
        }).activationPackage;
      });
    };
}
