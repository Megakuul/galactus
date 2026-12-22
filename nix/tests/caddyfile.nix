# The Caddyfile services.galactus generates (UI site, preview wildcard site
# with on-demand TLS) is accepted by the Caddy in nixpkgs: adapted to JSON and
# provisioned, without starting anything. Cheap and needs no Go code; the VM
# test (galactus.nix) then exercises it for real.
{
  pkgs,
  modules,
  nixosSystem,
}:

let
  fake = name: pkgs.writeShellScriptBin name "exit 1";
  system = nixosSystem {
    modules = [
      modules.galactus
      {
        nixpkgs.hostPlatform = pkgs.stdenv.hostPlatform.system;
        services.galactus = {
          enable = true;
          package = fake "galactusd";
          cliPackage = fake "galactus";
          domain = "galactus.example.org";
          previewDomain = "preview.example.org";
          acmeEmail = "admin@example.org";
          github.owner = "example";
          agents = { };
        };
      }
    ];
  };
  inherit (system) config;
  inherit (config.services.caddy) configFile package;
in
pkgs.runCommand "galactus-caddyfile"
  {
    nativeBuildInputs = [
      package
      pkgs.jq
    ];
  }
  ''
    export HOME=$TMPDIR XDG_DATA_HOME=$TMPDIR/data XDG_CONFIG_HOME=$TMPDIR/config
    # Provisioning opens the access logs; point them somewhere writable.
    sed "s|${config.services.caddy.logDir}|$TMPDIR/log|g" ${configFile} > Caddyfile
    cat Caddyfile
    caddy adapt --adapter caddyfile --config Caddyfile --validate > caddy.json
    jq . caddy.json
    # The ask endpoint and on-demand issuance for the preview site only.
    jq -e '.apps.tls.automation.on_demand.permission.endpoint == "http://127.0.0.1:8420/internal/tls-check"
        or .apps.tls.automation.on_demand.ask == "http://127.0.0.1:8420/internal/tls-check"' caddy.json
    # The admin API is a unix socket only caddy can open, never TCP 2019.
    jq -e '.admin.listen == "unix//run/caddy/admin.sock|0600"' caddy.json
    jq -e '[.apps.tls.automation.policies[] | select(.on_demand == true) | .subjects[]?] == ["*.preview.example.org"]' caddy.json
    cp caddy.json $out
  ''
