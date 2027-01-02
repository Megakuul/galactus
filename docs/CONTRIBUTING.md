# Working on Galactus

Read `docs/IDEA.md`, `docs/REQUIREMENTS.md`, `docs/ARCHITECTURE.md`,
`docs/DECISIONS.md` and `docs/STATUS.md` first. The cross-package contracts
are code:

- `internal/core/core.go` and `internal/core/deploy.go`: domain types and
  the interfaces between packages.
- `internal/proto/proto.go`: wire protocol between control plane and nodes.
- `internal/config/config.go`: configuration of galactusd.
- `internal/agentapi/wire`: protocol between the `galactus` CLI and the
  agent API. Its JSON field names are what `galactus --json` prints: add
  fields, never rename them.
- `docs/API.md`: HTTP API between server and web UI, owned by
  `internal/api`.

## Rules

- Packages under `internal/` import `core`, `proto`, `config`, the standard
  library and third-party modules. They do not import each other, unless a
  package's owner brief says so. `internal/app` wires everything;
  `cmd/galactusd` is a thin main around it.
- Every tool comes from the flake. Run Go as `nix develop -c go ...` from the
  repository root. Nothing is installed globally.
- Add a dependency with `nix develop -c go get module@version`, then run
  `just go-lock` (`nix run path:.#update-go-lock`): the Nix build takes the
  module versions and hashes from `gobuild-nix.lock` and refuses one that does
  not match `go.mod`. Run it as well after adding a package or an import
  between two packages, or every binary compiles them again; `go test
  ./tools/golock` (part of `go test ./...`) compares them. Never run `go mod
  tidy` while several people work in the tree: it removes modules whose
  importing code is not written yet.
- No cgo. All binaries must cross-compile with `CGO_ENABLED=0`.
- Code that is OS-specific uses build tags and has a working or clearly
  failing stub for the other platforms, so `GOOS=darwin` and `GOOS=windows`
  builds of `cmd/galactus-node` and `cmd/galactus` succeed.
- The contract files above have one owner each. If a contract is wrong or
  incomplete, do not edit it: work around it locally and say so in your
  report with the exact change you need. When a contract changes, the
  owners of the packages that implement or call it update their code and
  the test fakes of core interfaces that live in their packages.
- Tests live next to the code and must pass with
  `nix develop -c go test ./internal/<pkg>/...`. Tests may not need network,
  root, or an installed agent CLI; fake those, or skip with a message when a
  real tool is missing (the Nix check runs without bubblewrap, podman and
  `$HOME`).
- New files must be staged (`git add`) because Nix flakes only see tracked
  files. Do not commit.
- Comments explain why, not what. No placeholder code that pretends to work:
  if something is not implemented, return an error that says so.
- "Done" is what somebody saw working for real, with the date and what was seen;
  everything else is "built, not tried for real". The marks are in
  `docs/REQUESTS.md`, the list in `docs/REAL.md`, and `go test ./tools/realcheck`
  checks both. Report to the user in the same words.
- Statements about behaviour that was not observed say so, in code comments
  and in documents (see the "[RUN]/[CODE]/[DOCS]" tags of
  `docs/spikes/agent-clis.md`).

## Running the tests

GitHub Actions does one small job per push (`.github/workflows/ci.yml`):
gofmt, `go vet` of everything, the tests of a few pure packages, and
cross-compiling the node helper. `node-release.yml` publishes the helper when
it changed. All other tests run on our own machines, with the commands below
or `just check`, before shipping.

All commands run from the repository root.

| Tier | Command | Needs |
|---|---|---|
| Build everything | `nix develop -c go build ./...` | |
| Cross-builds | `GOOS=windows nix develop -c go build ./cmd/galactus-node ./cmd/galactus` (likewise `GOOS=darwin`) | |
| Unit tests, one package | `nix develop -c go test ./internal/<pkg>/...` | |
| Unit tests, all | `nix develop -c go test ./...` (add `-race` for concurrency work) | |
| End to end | `nix develop -c go test ./internal/e2e/...` | builds `galactus` and `galactus-node` itself; git |
| Vet and test in the Nix sandbox | `nix build -L .#checks.x86_64-linux.go-vet .#checks.x86_64-linux.go-test` | |
| Real Claude Code | `nix develop -c go test -tags realcli -run TestRealClaude -v ./internal/session/` | the dev shell's `claude`; bubblewrap; no login (a mock API) |
| Real Antigravity | `GALACTUS_AGY_BIN=$(command -v agy) GALACTUS_AGY_GEMINI_URL=<stand-in> nix develop -c go test -run TestAntigravityRealCLI -v ./internal/agent/` | `agy` and a stand-in for the Gemini API, see `docs/spikes/agent-clis.md` |
| Side questions with a real account | `GALACTUS_REAL_KIND=codex GALACTUS_REAL_HOME=$CODEX_HOME GALACTUS_REAL_PICTURE=<PNG of a red circle> go test -tags realcli -run TestRealAside -v ./internal/session/`; for Antigravity `antigravity` and `$HOME`; `GALACTUS_REAL_MODEL` picks a small model. `TestRealStandIn` takes a stopped session over the same way (Claude or Codex, no picture); `TestRealPicture` has Codex change the picture, on a paid ChatGPT plan. In a `galactus delegate` put `bwrap` on `PATH` and set `GALACTUS_SANDBOX_EGRESS=shared` | a signed-in CLI; costs a few requests |
| "Go on your own" with the real model | `bwrap --dev-bind / / --tmpfs /var/lib/galactus/sock nix develop -c env -u GALACTUS_SOCKET GALACTUS_ONWARD_CLI=claude GALACTUS_ONWARD_OUT=/tmp/out go test ./internal/e2e -run TestOnwardWithTheModel -v -timeout 2h`; what happened is in the directory | a signed-in Claude Code; costs usage and up to an hour |
| Its presets with the real model | the same with `-run TestPresetsWithTheModel -timeout 4h`; `GALACTUS_ONWARD_ONLY=build` or `=polish` tries one, `GALACTUS_ONWARD_WISH` another wish. One at a time on a small machine | the same; takes one to several hours |
| Push through a real push service | `nix shell --inputs-from . nixpkgs#firefox -c nix develop -c go test -tags realpush -run TestRealPush -v ./internal/api/` | the internet |
| The real cluster | `tools/trial/cluster.sh`, see `docs/REAL.md` | a session of this project, and the word of the cluster's owner |
| Deployments with restic | `nix develop -c go test -race ./internal/deploy/...` | `ssh` and `restic` (both in the dev shell) |
| Web UI scripts | `nix shell nixpkgs#nodejs -c node --test internal/web/test/*.mjs` | |
| `galactus shrink3d` and `galactus blender` in Blender | `galactus run --os linux -- nix shell nixpkgs#blender nixpkgs#go -c env CGO_ENABLED=0 TMPDIR=/tmp go test ./cmd/galactus -run InBlender -v` | |
| Web UI server and demo | `nix develop -c go test ./internal/web/...` | |
| Look at the UI | `nix develop -c go run ./internal/web/devserver -demo`, then open <http://127.0.0.1:8080> | |
| Updates of fleet and cluster machines, with stand-ins | `nix build -L .#checks.x86_64-linux.machine-update` | |
| NixOS VM tests | `nix build -L .#checks.x86_64-linux.vm-sandbox-probe`, `.#checks.x86_64-linux.vm-galactus`, `.#checks.x86_64-linux.vm-nix-store`, `.#checks.x86_64-linux.vm-isolation`, `.#checks.x86_64-linux.vm-lid`, `.#checks.x86_64-linux.vm-backup`, `.#checks.x86_64-linux.cluster`, `.#checks.x86_64-linux.caddyfile` | KVM; `cluster` takes about ten minutes |
| Installing a fleet and a cluster machine | `just test-rollout` | QEMU, Nix with network, 8 GB of memory, 10 GB of disk, KVM (without it the machines are emulated, which takes hours instead of minutes); installs virtual machines over SSH |
| Installing over another Linux | `just test-install-other IMAGE` | the same, and a cloud image (qcow2) with cloud-init, e.g. Debian's. `GALACTUS_TEST_UEFI=OVMF.fd` gives the machines of all these tests UEFI instead of a BIOS |
| The script for Linux | `just test-get-script IMAGE` | the same, and a cloud image (qcow2) with cloud-init, e.g. Debian's |
| Everything Nix checks | `nix flake check` | KVM |
| Windows service setup | start the *Windows* workflow by hand on GitHub (Actions tab) | nothing; it runs `TestWindowsSetup` on a throwaway Windows Server |
| Known vulnerabilities | `just vuln` | network |

Tests that need a real tool skip when it is missing. A few read environment
variables: `GALACTUS_TEST_CLI` names a prebuilt `galactus` for
`internal/project` while the tree does not build.
`TestDelegatedCgroup` in `internal/sandbox` re-runs itself in a delegated
`systemd-run --user --scope` and needs a user manager. Read the test file
before relying on one.
