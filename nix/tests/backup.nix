# NixOS VM test of the backup of Galactus' own state (internal/backup) under
# the real units (nix/module.nix), against a restic repository on this machine.
# Changing it in the console takes a passkey, so the test writes the requests
# galactusd would; that half is TestStateBackupAndRestore and the tests of
# internal/api.
#
#   server      nothing about it in its configuration: set up at run time
#   configured  services.galactus.stateBackup, which stays in charge
{
  pkgs,
  modules,
  galactusd,
  galactus,
}:

let
  lib = pkgs.lib;
  common = {
    imports = [ modules.galactus ];
    virtualisation.memorySize = 1536;
    virtualisation.diskSize = 4096; # the test of the backup leaves a GiB free
    # Without KVM one core takes longer to boot than the driver waits.
    virtualisation.cores = 4;
    environment.systemPackages = [
      pkgs.sqlite
      pkgs.jq
    ];
    services.restic.server = {
      enable = true;
      listenAddress = "8000";
      extraFlags = [ "--no-auth" ];
    };
    services.galactus = {
      enable = true;
      package = galactusd;
      cliPackage = galactus;
      machineInstaller = lib.mkForce null;
      clusterInstaller = lib.mkForce null;
      domain = "galactus.localhost";
      reverseProxy = "none";
      github.owner = "example";
      agents = lib.mkForce { };
    };
  };
in
pkgs.testers.runNixOSTest {
  name = "galactus-backup";

  nodes.server = common;
  nodes.configured = {
    imports = [ common ];
    environment.etc."restic-password".text = "from-the-configuration";
    services.galactus.stateBackup = {
      enable = true;
      repository = "rest:http://localhost:8000/configured";
      passwordFile = "/etc/restic-password";
    };
  };

  testScript = ''
    import json

    base = "/var/lib/galactus"
    own = "/var/lib/galactus-backup"
    password = "recovery-password-of-the-test"
    count = 0

    def status(m):
        # As galactusd's user: this is all it gets to see.
        return json.loads(m.succeed(f"runuser -u galactus -- cat {own}/status.json"))

    def ask(m, **request):
        global count
        count += 1
        r = f"{base}/backup/requests"
        m.succeed(f"runuser -u galactus -- sh -c 'umask 077; cat > {r}/t{count}.new && mv {r}/t{count}.new {r}/t{count}.json' <<'END'\n{json.dumps(request)}\nEND")
        m.wait_until_succeeds(f"jq -e '.results.t{count}' {own}/status.json", timeout=90)
        m.succeed(f"test ! -e {r}/t{count}.json")
        return status(m)["results"][f"t{count}"]

    def finished(m):
        m.wait_until_succeeds(f"jq -e '(.running | startswith(\"0001\")) and (.last_attempt | startswith(\"0001\") | not)' {own}/status.json", timeout=120)
        return status(m)

    start_all()
    for m in (server, configured):
        m.wait_for_unit("galactus.service")
        m.wait_for_unit("galactus-state-backup.path")
        m.wait_for_unit("restic-rest-server.service")

    with subtest("it is set up at run time, and waits for the confirmation"):
        server.succeed(f"runuser -u galactus -- sh -c 'mkdir -p {base}/deploy/keys && echo ssh-key > {base}/deploy/keys/test'")
        r = ask(server, op="configure", enabled=True, repository="rest:http://localhost:8000/state", schedule="daily", password=password)
        assert "error" not in r, r
        r = ask(server, op="test")
        assert "error" not in r, r
        r = ask(server, op="run")
        assert "recovery password" in r.get("error", ""), r
        assert "error" not in ask(server, op="confirm")

    with subtest("the password is for root only"):
        server.succeed(f"grep -q {password} {own}/secret.json")
        server.fail(f"runuser -u galactus -- cat {own}/secret.json")
        server.fail(f"grep -rq {password} {base} {own}/status.json")
        server.fail(f"journalctl | grep -q {password}")

    with subtest("a backup"):
        assert "error" not in ask(server, op="run")
        st = finished(server)
        print(st)
        assert not st["last_error"] and not st["warning"], st
        server.fail(f"test -e {base}/backup/dump")
        print(server.succeed("systemd-analyze security --no-pager galactus-state-backup.service | tail -1"))

    with subtest("what galactusd may not ask for"):
        r = ask(server, op="configure", repository="sftp:-oProxyCommand=touch /tmp/pwned:/x", password="x")
        assert r["error"], r
        r = ask(server, op="configure", repository="s3:https://h/b", replace_env=True, env={"RESTIC_PASSWORD_COMMAND": "id"})
        assert r["error"], r
        assert status(server)["repository"].endswith("/state")

    with subtest("the backup is tried without restoring it"):
        def tried(**request):
            r = ask(server, op="try", **request)
            assert "error" not in r, r
            server.wait_until_succeeds(f"jq -e '.trial.ended_at | startswith(\"0001\") | not' {own}/status.json", timeout=90)
            print(status(server)["trial"])
            return status(server)["trial"]

        t = tried()
        assert not t.get("error") and t["files"] > 0 and t["read_bytes"] > 0, t
        t = tried(password="not-the-password")
        assert t["own_password"] and "password" in t["error"], t
        t = tried(password=password)
        assert t["own_password"] and not t.get("error"), t
        server.fail(f"test -e {base}/backup/trial")
        server.fail(f"grep -rq {password} {base} {own}/status.json")
        server.succeed("systemctl is-active galactus.service")

    with subtest("the state comes back"):
        server.succeed(f"sqlite3 {base}/galactus.db \"insert into kv values ('test', 'k', 'kept')\"")
        before = status(server)["last_success"]
        assert "error" not in ask(server, op="run")
        server.wait_until_succeeds(f"jq -e '.last_success != \"{before}\"' {own}/status.json", timeout=60)
        # The same settings by hand, as docs/deploy.md has it.
        server.succeed("galactus-state-restic snapshots --json | jq -e 'length >= 1'")
        server.succeed("systemctl stop galactus.service")
        server.succeed(f"rm -r {base}/galactus.db* {base}/deploy")
        # On a new server there is only the address and the password.
        server.succeed(f"rm {own}/secret.json")
        env = f"RESTIC_REPOSITORY=rest:http://localhost:8000/state RESTIC_PASSWORD={password}"
        server.succeed(f"{env} ${pkgs.restic}/bin/restic restore latest --tag galactus-state --target / >&2")
        server.succeed(f"mv {base}/backup/dump/galactus.db {base}/galactus.db")
        server.succeed("systemctl start galactus.service")
        server.wait_for_unit("galactus.service")
        assert server.succeed(f"sqlite3 {base}/galactus.db \"select value from kv where ns='test'\"").strip() == "kept"
        assert server.succeed(f"cat {base}/deploy/keys/test").strip() == "ssh-key"
        assert server.succeed(f"stat -c %U {base}/galactus.db {base}/deploy/keys/test").split() == ["galactus", "galactus"]

    with subtest("what the configuration sets stays in charge"):
        r = ask(configured, op="configure", enabled=True, repository="rest:http://localhost:8000/other", password="x")
        assert r["error"], r
        r = ask(configured, op="test")
        assert "error" not in r, r
        r = ask(configured, op="run")
        assert "error" not in r, r
        configured.wait_until_succeeds(f"jq -e '.last_success | startswith(\"0001\") | not' {own}/status.json", timeout=120)
        assert not status(configured)["last_error"], status(configured)
        configured.succeed("galactus-state-restic snapshots --json | jq -e 'length == 1'")
        # One that was killed left its lock, which keeps old backups from
        # being removed.
        locks = "galactus-state-restic list locks --no-lock --quiet | wc -l"
        configured.succeed("systemd-run --unit=locker --setenv=PATH=$PATH bash -c 'sleep infinity | galactus-state-restic backup --stdin'")
        configured.wait_until_succeeds(f"test $({locks}) = 1", timeout=180)
        configured.succeed("systemctl kill -s KILL locker")
        configured.wait_until_fails("systemctl is-active locker")
        configured.succeed("systemctl start restic-backups-galactus-state.service")
        assert configured.succeed(locks).strip() == "0"
        # A failure that shows at once; a storage that is down is retried for
        # a quarter of an hour.
        configured.succeed("rm /etc/restic-password && echo wrong > /etc/restic-password")
        configured.fail("systemctl start restic-backups-galactus-state.service")
        configured.wait_until_succeeds(f"jq -e '.last_error != \"\"' {own}/status.json", timeout=60)
  '';
}
