{
  description = "Galactus: self-hosted control plane for coding agents";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
  # The agent CLIs move faster than the rest of the system: they come from
  # their own pin of nixpkgs, updated on its own (`nix flake update
  # nixpkgs-agents`), so a newer Claude Code or Codex does not rebuild the
  # whole server.
  inputs.nixpkgs-agents.url = "github:NixOS/nixpkgs/master";
  # Partitions the disks of the machines in dataplane/.
  inputs.disko = {
    url = "github:nix-community/disko";
    inputs.nixpkgs.follows = "nixpkgs";
  };

  # One derivation per Go package and module (nix/go.nix).
  inputs.gobuild-nix = {
    url = "github:adisbladis/gobuild.nix";
    flake = false;
  };

  outputs = {
    self,
    nixpkgs,
    gobuild-nix,
    nixpkgs-agents,
    disko,
  }: let
    lib = nixpkgs.lib;

    linux = [
      "x86_64-linux"
      "aarch64-linux"
    ];
    # x86_64-darwin is gone from nixpkgs (26.11). Intel Macs still get a
    # node helper: packages.*.galactus-node-darwin-amd64 is cross-built.
    darwin = ["aarch64-darwin"];
    systems = linux ++ darwin;
    forAll = f: lib.genAttrs systems (system: f system nixpkgs.legacyPackages.${system});
    forLinux = f: lib.genAttrs linux (system: f system nixpkgs.legacyPackages.${system});

    # Version from the flake's git revision; "dirty" for uncommitted trees.
    version = "0.1.0-" + (self.shortRev or self.dirtyShortRev or "dirty");

    mkGalactus = pkgs: args:
      pkgs.callPackage ./nix/package.nix (
        {
          inherit version;
          # What a helper compares releases with (internal/node/update).
          # Nothing for a tree with changes: it is not any revision.
          commit = self.rev or "";
          released =
            if self ? rev
            then toString self.lastModified
            else "";
          gobuild-nix = import gobuild-nix {};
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
    pkgsWithAgents = system:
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

    nodePackage = {pkgs, ...}: {
      services.galactus-node.package =
        lib.mkDefault
        self.packages.${pkgs.stdenv.hostPlatform.system}.galactus-node;
    };
  in {
    packages = forAll (
      system: pkgs: let
        isLinux = pkgs.stdenv.hostPlatform.isLinux;
        native =
          {
            galactus-node = mkGalactus pkgs {
              cmd = "galactus-node";
              # `nix run` on a machine without podman isolates jobs too.
              ldflags = lib.optional isLinux "-X main.bundledPodman=${lib.getExe pkgs.podman}";
            };
            galactus = mkGalactus pkgs {cmd = "galactus";};
          }
          // lib.optionalAttrs isLinux {
            galactusd = mkGalactus pkgs {cmd = "galactusd";};
          };
        # What galactusd brings to the servers of clusters. Its version is not
        # the flake's, so that the agents there restart only when it changed.
        clusterAgents = lib.listToAttrs (
          map (goarch: {
            name = "galactus-cluster-agent-linux-${goarch}";
            value = mkGalactus pkgs {
              cmd = "galactus-cluster-agent";
              goos = "linux";
              inherit goarch;
              version = "1";
            };
          }) ["amd64" "arm64"]
        );
        cross = lib.listToAttrs (
          map (t: {
            name = "galactus-node-${t.goos}-${t.goarch}";
            value = mkGalactus pkgs (t // {cmd = "galactus-node";});
          })
          crossTargets
        );
      in
        native
        // cross
        // clusterAgents
        // {
          update-go-lock = pkgs.callPackage ./nix/update-go-lock.nix {
            gobuild-nix = import gobuild-nix {};
          };
        }
        # QEMU, firmware and drivers for the Windows VM node (R7.6), and
        # galactus-winvm, the manual/debug driver for such a VM, wrapped with
        # that runtime.
        // lib.optionalAttrs (system == "x86_64-linux") (
          let
            runtime = pkgs.callPackage ./nix/winvm.nix {};
          in {
            # What the Linux helper carries along (internal/node/tools).
            galactus-node-tools = import ./nix/node-tools.nix {inherit lib pkgs;};
            galactus-winvm-runtime = runtime;
            galactus-winvm = (mkGalactus pkgs {cmd = "galactus-winvm";}).overrideAttrs (old: {
              nativeBuildInputs = old.nativeBuildInputs ++ [pkgs.makeWrapper];
              postFixup = ''
                wrapProgram $out/bin/galactus-winvm ${lib.escapeShellArgs runtime.wrapperArgs}
              '';
            });
          }
        )
        // {
          default =
            if isLinux
            then native.galactusd
            else native.galactus-node;
          # Turn a machine reachable over SSH into one of dataplane/.
          install-fleet-machine = pkgs.callPackage ./nix/install-machine.nix {role = "fleet";};
          install-cluster-machine = pkgs.callPackage ./nix/install-machine.nix {role = "cluster";};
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
      system: pkgs: let
        agentPkgs = pkgsWithAgents system;
        available = p: lib.meta.availableOn pkgs.stdenv.hostPlatform p;
      in {
        default = pkgs.mkShell {
          packages =
            (with pkgs; [
              go
              gopls
              gotools
              git
              sqlite
              jq
              nixos-anywhere
              nixos-rebuild-ng
              nixfmt
              just
              # internal/deploy tests use the real ssh client and restic.
              openssh
              restic
              # The guard reads PDF files and archives with them.
              poppler-utils
              libarchive
            ])
            ++ lib.optionals pkgs.stdenv.hostPlatform.isLinux (
              with pkgs; [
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
      system: pkgs: let
        p = self.packages.${system};
        vm = probe:
          import ./nix/tests/galactus.nix {
            inherit pkgs modules probe;
            inherit (p) galactusd galactus galactus-node;
          };
      in
        import ./nix/checks.nix {
          inherit (p) galactusd;
          inherit
            (pkgs)
            git
            jq
            lib
            nix
            openssh
            runCommand
            shellcheck-minimal
            stdenv
            util-linux
            writeText
            ;
        }
        // {
          # Runs without any Go main: module, hardening, Caddy (UI and
          # on-demand preview TLS, SSE, WebSockets) and node setup.
          vm-sandbox-probe = vm true;
          # Needs cmd/galactusd, cmd/galactus, cmd/galactus-node and
          # internal/sandbox.
          vm-galactus = vm false;
          # The installation of a machine outlives galactusd.
          vm-install = import ./nix/tests/install.nix {
            inherit pkgs modules;
            inherit (p) galactusd galactus;
          };
          # The backup of Galactus' own state and its root service.
          vm-backup = import ./nix/tests/backup.nix {
            inherit pkgs modules;
            inherit (p) galactusd galactus;
          };
          # Which disks Galactus takes, and which it leaves alone.
          vm-disks = import ./nix/tests/disks.nix {
            inherit pkgs modules;
            inherit (p) galactusd galactus;
          };
          # Jobs in containers with standard and strong isolation, and the
          # podman that comes with the helper.
          vm-isolation = import ./nix/tests/isolation.nix {
            inherit pkgs modules;
            inherit (p) galactus-node;
          };
          # A closed lid while the helper restarts.
          vm-lid = import ./nix/tests/lid.nix {
            inherit pkgs modules;
            inherit (p) galactus-node;
          };
          # The same level where podman cannot work, with what the helper
          # for download brings along.
          vm-bubblewrap = import ./nix/tests/bubblewrap.nix {
            inherit pkgs;
            inherit (p) galactus-node;
            download = p."galactus-node-linux-${pkgs.stdenv.hostPlatform.go.GOARCH}";
          };
          # The Nix store sessions share, with the real nix.
          vm-nix-store = import ./nix/tests/nix-store.nix {
            inherit pkgs;
            inherit (p) galactus-node;
          };
          # The generated Caddyfile parses and provisions with this Caddy.
          caddyfile = import ./nix/tests/caddyfile.nix {
            inherit pkgs modules;
            inherit (nixpkgs.lib) nixosSystem;
          };
        }
        // lib.optionalAttrs (system == "x86_64-linux") {
          # The programs in internal/node/tools are those of this nixpkgs.
          node-tools = pkgs.runCommand "node-tools" {} ''
            mkdir -p internal/node
            cp -r ${./internal/node/tools} internal/node/tools
            cp -r ${./tools} tools
            bash tools/update-node-tools.sh --check ${p.galactus-node-tools}
            touch $out
          '';
        }
        // {
          # The machines of dataplane/ evaluate, without building them. The
          # update script is built: that lints it.
          dataplane = let
            machine = make: extra:
              (make [
                {
                  nixpkgs.hostPlatform = system;
                  networking.hostName = "check";
                  galactus.machine = {
                    disk = "/dev/vda";
                    authorizedKeys = ["ssh-ed25519 AAAA check"];
                  };
                  system.stateVersion = "27.05";
                }
                extra
              ]).config;
            fleet = machine self.lib.fleetMachine {
              services.galactus-node.enrolment.url = "https://check:8421";
            };
            cluster = machine self.lib.clusterMachine {};
            drv = config: builtins.unsafeDiscardStringContext config.system.build.toplevel.drvPath;
          in
            pkgs.writeText "dataplane" ''
              ${drv fleet}
              ${drv cluster}
              ${cluster.systemd.services.galactus-machine-update.serviceConfig.ExecStart}
              ${fleet.systemd.services.galactus-machine-update.serviceConfig.ExecStart}
            '';
        }
        // lib.optionalAttrs (system == "x86_64-linux") {
          # A cluster on three machines (docs/cluster.md).
          cluster = import ./nix/tests/cluster.nix {
            inherit pkgs;
            driver = mkGalactus pkgs {
              cmd = "deploy-vmtest";
              subPackage = "internal/deploy/cmd/deploy-vmtest";
            };
          };
          # Its servers take over from each other while Galactus is away.
          failover = import ./nix/tests/failover.nix {
            inherit pkgs;
            driver = mkGalactus pkgs {
              cmd = "deploy-vmtest";
              subPackage = "internal/deploy/cmd/deploy-vmtest";
            };
            agent = "${p.galactus-cluster-agent-linux-amd64}/bin/galactus-cluster-agent";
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
          ];
        }
    );

    # A machine of dataplane/ from its own modules, with the nixpkgs this
    # repository is locked to.
    lib = {
      fleetMachine = modules: nixpkgs.lib.nixosSystem {modules = [self.nixosModules.fleet-machine] ++ modules;};
      clusterMachine = modules: nixpkgs.lib.nixosSystem {modules = [self.nixosModules.cluster-machine] ++ modules;};
    };

    templates = {
      fleet-machine = {
        path = ./dataplane/fleet;
        description = "A machine that is only a Galactus node";
      };
      cluster-machine = {
        path = ./dataplane/cluster;
        description = "A machine of a cluster";
      };
    };

    nixosModules = {
      galactus = {pkgs, ...}: {
        imports = [
          ./nix/module.nix
          ./nix/self-update.nix
        ];
        services.galactus = {
          package = lib.mkDefault self.packages.${pkgs.stdenv.hostPlatform.system}.galactusd;
          cliPackage = lib.mkDefault self.packages.${pkgs.stdenv.hostPlatform.system}.galactus;
          machineInstaller =
            lib.mkDefault
            self.packages.${pkgs.stdenv.hostPlatform.system}.install-fleet-machine;
          clusterInstaller =
            lib.mkDefault
            self.packages.${pkgs.stdenv.hostPlatform.system}.install-cluster-machine;
          clusterAgents = lib.mkDefault (
            let
              agent = goarch: "${
                self.packages.${pkgs.stdenv.hostPlatform.system}."galactus-cluster-agent-linux-${goarch}"
              }/bin/galactus-cluster-agent";
            in {
              x86_64-linux = agent "amd64";
              aarch64-linux = agent "arm64";
            }
          );
          # Agent CLIs from their own, newer pin of nixpkgs (see inputs).
          agents = lib.mkDefault (
            let
              ap = import nixpkgs-agents {
                system = pkgs.stdenv.hostPlatform.system;
                config.allowUnfreePredicate = p: builtins.elem (lib.getName p) unfreeAgents;
              };
            in {
              claude = ap.claude-code;
              codex = ap.codex;
              antigravity = ap.antigravity-cli;
            }
          );
        };
      };
      galactus-node.imports = [
        ./nix/node-module.nix
        nodePackage
      ];
      # The kinds of machine in dataplane/, complete systems with disk
      # layout and login.
      fleet-machine.imports = [
        disko.nixosModules.disko
        ./nix/fleet-machine.nix
        nodePackage
      ];
      cluster-machine.imports = [
        disko.nixosModules.disko
        ./nix/cluster-machine.nix
      ];
      # For a NixOS server of your own that joins a cluster:
      # services.galactus-cluster-machine.
      cluster-base = ./nix/cluster-base.nix;
      default = self.nixosModules.galactus;
    };
  };
}
