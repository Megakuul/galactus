# Nix (every project)

- Format with `nix fmt` (the flake's `formatter` is `nixfmt`). `nix flake check` must pass as is, without impure evaluation.
- Systems via `lib.genAttrs systems`; no flake-utils. Every extra input gets `inputs.<name>.inputs.nixpkgs.follows = "nixpkgs"`.
- Use `pkgs.stdenv.hostPlatform.system` and `.isLinux`, not `pkgs.system` or `stdenv.isLinux` (deprecated, warns).
- `src = lib.fileset.toSource { root = ./.; fileset = ...; }` with only the build's inputs; never `src = ./.` for packages.
- Fixed-output hashes: set `lib.fakeHash`, build, copy the `got:` hash. Never fetch without a hash; no import-from-derivation.
- Version: `"<version>+" + (self.shortRev or self.dirtyShortRev or "dirty")`.
- NixOS modules: `options.services.<name>`, `config = lib.mkIf cfg.enable { ... }`, the package option defaulting to the flake's package.
- Deploy targets import `galactus.nixosModules.deploy-target` (input `github:megakuul/galactus`) and set `services.galactus-deploy-target.enable` and `authorizedKeys`. Each host also enables flakes (`nix.settings.experimental-features`), because Galactus builds on the target.
- VM tests: `pkgs.testers.runNixOSTest` under `checks.<system>.vm`. A test node that imports the deploy-target module needs `system.switch.enable = true` (test VMs turn it off and the module asserts it).
- Unfree packages: only through `config.allowUnfreePredicate` naming each package, after asking the owner.
