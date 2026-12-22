{
  description = "Galactus: self-hosted control plane for coding agents";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
  # The agent CLIs move faster than the rest of the system: they come from
  # their own pin of nixpkgs, updated on its own (`nix flake update
  # nixpkgs-agents`), so a newer Claude Code or Codex does not rebuild the
  # whole server.
  inputs.nixpkgs-agents.url = "github:NixOS/nixpkgs/master";

  outputs =
    {
      self,
      nixpkgs,
      nixpkgs-agents,
    }:
    let
      lib = nixpkgs.lib;

      linux = [
        "x86_64-linux"
        "aarch64-linux"
      ];
      # x86_64-darwin is gone from nixpkgs (26.11). Intel Macs still get a
      # node helper: packages.*.galactus-node-darwin-amd64 is cross-built.
      darwin = [ "aarch64-darwin" ];
      systems = linux ++ darwin;
      forAll = f: lib.genAttrs systems (system: f system nixpkgs.legacyPackages.${system});
      forLinux = f: lib.genAttrs linux (system: f system nixpkgs.legacyPackages.${system});

      # Version from the flake's git revision; "dirty" for uncommitted trees.
      version = "0.1.0-" + (self.shortRev or self.dirtyShortRev or "dirty");

      mkGalactus =
        pkgs: args:
        pkgs.callPackage ./nix/package.nix (
          {
            inherit version;
          }
          // args
        );

      # Node helpers for machines without Nix or with another OS (R7.1).
      crossTargets = [
        {
          goos = "windows";
          goarch = "amd64";
        }
        {
          goos = "windows";
          goarch = "arm64";
        }
        {
          goos = "darwin";
          goarch = "arm64";
        }
        {
          goos = "darwin";
          goarch = "amd64";
        }
        {
          goos = "linux";
          goarch = "amd64";
        }
        {
          goos = "linux";
          goarch = "arm64";
        }
      ];

      # claude-code and antigravity-cli are unfree; allow exactly the agent
      # CLIs, nothing else. deploy/configuration.nix does the same.
      unfreeAgents = [
        "claude-code"
        "antigravity-cli"
      ];
      pkgsWithAgents =
        system:
        import nixpkgs {
          inherit system;
          config.allowUnfreePredicate = p: builtins.elem (lib.getName p) unfreeAgents;
          # nixpkgs marks gemini-cli for removal (Google moved free and
          # AI Pro/Ultra users to antigravity-cli); it still works for paid
          # API/Workspace tiers. Silence the warning on every `nix develop`.
          config.problems.handlers.gemini-cli.removal = "ignore";
        };

      modules = {
        galactus = self.nixosModules.galactus;
        galactus-node = self.nixosModules.galactus-node;
      };

      # Owned by the deployments work; exported when present so this flake
      # evaluates with or without it.
      hasDeployTarget = builtins.pathExists ./nix/deploy-target.nix;
      hasDeployTest =
        builtins.pathExists ./nix/tests/deploy.nix
        && builtins.pathExists ./internal/deploy/cmd/deploy-vmtest;
    in
    {
      packages = forAll (
        system: pkgs:
        let
          isLinux = pkgs.stdenv.hostPlatform.isLinux;
          native = {
            galactus-node = mkGalactus pkgs { cmd = "galactus-node"; };
            galactus = mkGalactus pkgs { cmd = "galactus"; };
          }
          // lib.optionalAttrs isLinux {
            galactusd = mkGalactus pkgs { cmd = "galactusd"; };
          };
          cross = lib.listToAttrs (
            map (t: {
              name = "galactus-node-${t.goos}-${t.goarch}";
              value = mkGalactus pkgs (t // { cmd = "galactus-node"; });
            }) crossTargets
          );
        in
        native
        // cross
        # QEMU, firmware and drivers for the Windows VM node (R7.6), and
        # galactus-winvm, the manual/debug driver for such a VM, wrapped with
        # that runtime.
        // lib.optionalAttrs (system == "x86_64-linux") (
          let
            runtime = pkgs.callPackage ./nix/winvm.nix { };
          in
          {
            galactus-winvm-runtime = runtime;
            galactus-winvm = (mkGalactus pkgs { cmd = "galactus-winvm"; }).overrideAttrs (old: {
              nativeBuildInputs = old.nativeBuildInputs ++ [ pkgs.makeWrapper ];
              postFixup = ''
                wrapProgram $out/bin/galactus-winvm ${lib.escapeShellArgs runtime.wrapperArgs}
              '';
            });
          }
        )
        // {
          default = if isLinux then native.galactusd else native.galactus-node;
        }
      );

      apps = forAll (
        system: pkgs: {
          galactus-node = {
            type = "app";
            program = lib.getExe self.packages.${system}.galactus-node;
            meta.description = "Galactus node helper";
          };
        }
      );

      devShells = forAll (
        system: pkgs:
        let
          agentPkgs = pkgsWithAgents system;
          available = p: lib.meta.availableOn pkgs.stdenv.hostPlatform p;
        in
        {
          default = pkgs.mkShell {
            packages =
              (with pkgs; [
                go
                gopls
                gotools
                git
                sqlite
                nixos-anywhere
                nixos-rebuild-ng
                nixfmt
                # internal/deploy tests use the real ssh client and restic.
                openssh
                restic
              ])
              ++ lib.optionals pkgs.stdenv.hostPlatform.isLinux (
                with pkgs;
                [
                  bubblewrap
                  podman
                ]
              )
              # The agent CLIs galactusd drives, for manual and adapter tests.
              ++ lib.filter available (
                with agentPkgs;
                [
                  claude-code
                  codex
                  gemini-cli
                ]
                ++ lib.optional (agentPkgs ? antigravity-cli) antigravity-cli
              );
          };
        }
      );

      checks = forLinux (
        system: pkgs:
        let
          p = self.packages.${system};
          vm =
            probe:
            import ./nix/tests/galactus.nix {
              inherit pkgs modules probe;
              inherit (p) galactusd galactus galactus-node;
            };
        in
        import ./nix/checks.nix {
          inherit (p) galactusd;
          inherit (pkgs) git stdenv;
        }
        // {
          # Runs without any Go main: module, hardening, Caddy (UI and
          # on-demand preview TLS, SSE, WebSockets) and node setup.
          vm-sandbox-probe = vm true;
          # Needs cmd/galactusd, cmd/galactus, cmd/galactus-node and
          # internal/sandbox.
          vm-galactus = vm false;
          # The generated Caddyfile parses and provisions with this Caddy.
          caddyfile = import ./nix/tests/caddyfile.nix {
            inherit pkgs modules;
            inherit (nixpkgs.lib) nixosSystem;
          };
        }
        // lib.optionalAttrs (hasDeployTest && system == "x86_64-linux") {
          # Deployments end to end against a NixOS target (docs/deployments.md).
          deploy = import ./nix/tests/deploy.nix {
            inherit pkgs nixpkgs;
            driver = mkGalactus pkgs {
              cmd = "deploy-vmtest";
              subPackage = "internal/deploy/cmd/deploy-vmtest";
            };
          };
        }
      );

      # `nix fmt`: nixfmt over the packaging files. Templates and other
      # files under internal/ belong to their package owners and are left alone.
      formatter = forAll (
        system: pkgs:
        pkgs.nixfmt-tree.override {
          settings.formatter.nixfmt.excludes = [
            "internal/**"
            "nix/winvm.nix" # owned by the winvm package owner
            "nix/deploy-target.nix" # owned by the deployments owner
            "nix/tests/deploy.nix" # owned by the deployments owner
          ];
        }
      );

      nixosModules = {
        galactus =
          { pkgs, ... }:
          {
            imports = [
              ./nix/module.nix
              ./nix/self-update.nix
            ];
            services.galactus = {
              package = lib.mkDefault self.packages.${pkgs.stdenv.hostPlatform.system}.galactusd;
              cliPackage = lib.mkDefault self.packages.${pkgs.stdenv.hostPlatform.system}.galactus;
              # Agent CLIs from their own, newer pin of nixpkgs (see inputs).
              agents = lib.mkDefault (
                let
                  ap = import nixpkgs-agents {
                    system = pkgs.stdenv.hostPlatform.system;
                    config.allowUnfreePredicate = p: builtins.elem (lib.getName p) unfreeAgents;
                  };
                in
                {
                  claude = ap.claude-code;
                  codex = ap.codex;
                  antigravity = ap.antigravity-cli;
                }
              );
            };
          };
        galactus-node =
          { pkgs, ... }:
          {
            imports = [ ./nix/node-module.nix ];
            services.galactus-node.package =
              lib.mkDefault
                self.packages.${pkgs.stdenv.hostPlatform.system}.galactus-node;
          };
        default = self.nixosModules.galactus;
      }
      // lib.optionalAttrs hasDeployTarget {
        # For servers Galactus deploys projects to (scheduled backups, the
        # control plane's login): services.galactus-deploy-target.
        deploy-target = ./nix/deploy-target.nix;
      };
    };
}
