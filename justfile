# Galactus task runner. `just` lists the recipes; `just check` is the
# full check before shipping (CI only compiles, vets and runs a few
# quick tests). Every tool comes from the flake: inside `nix develop` (or direnv)
# recipes use the dev shell directly, outside it they enter it themselves.
# Tools the dev shell does not carry yet (golangci-lint, govulncheck, node,
# jq) come from the flake's locked nixpkgs through tools/nixtool.

set shell := ["bash", "-euo", "pipefail", "-c"]
set positional-arguments

# Unix socket paths are limited to about 100 bytes, and a job's own temporary
# directory on a node is longer than that.
export TMPDIR := "/tmp"

dev := if env("IN_NIX_SHELL", "") != "" { "" } else { "nix develop --quiet -c" }
# For multi-line recipes: re-run the whole recipe inside the dev shell once.
reenter := if env("IN_NIX_SHELL", "") != "" { "true" } else { "exec nix develop --quiet -c " + just_executable() }
system := arch() + "-" + replace(os(), "macos", "darwin")

# The three shipped binaries. cmd/galactus-winvm is a debug driver, built by
# the flake only (packages.x86_64-linux.galactus-winvm).
bins := "./cmd/galactusd ./cmd/galactus ./cmd/galactus-node"

# List the recipes
[group('meta')]
help:
    @{{just_executable()}} --list --unsorted

# Build galactusd, galactus and galactus-node into bin/
[group('build')]
build:
    {{dev}} env CGO_ENABLED=0 go build -trimpath -o bin/ {{bins}}
    @ls -l bin/

# Build the three binaries through the flake, exactly as they ship
[group('build')]
build-nix:
    nix build -L --no-link --print-out-paths .#galactusd .#galactus .#galactus-node

# CGO_ENABLED=0 builds of galactus-node and galactus for linux/darwin/windows x amd64/arm64 into bin/cross/
[group('build')]
cross:
    #!/usr/bin/env bash
    set -euo pipefail
    {{reenter}} cross
    fail=0
    for os in linux darwin windows; do
      for arch in amd64 arm64; do
        ext=; [ "$os" = windows ] && ext=.exe
        for cmd in galactus-node galactus; do
          out=bin/cross/$cmd-$os-$arch$ext
          if env CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -o "$out" ./cmd/$cmd; then
            echo "ok    $out"
          else
            echo "FAIL  $cmd $os/$arch" >&2; fail=1
          fi
        done
      done
    done
    exit $fail

# Unit tests, -short, without the e2e suite (args go to `go test`, e.g. -run X)
[group('test')]
test *args:
    {{dev}} bash -c 'go test -short "$@" $(go list -e ./... | grep -v /internal/e2e)' _ "$@"

# Unit tests with the race detector (needs cgo for the race runtime only)
[group('test')]
test-race *args:
    {{dev}} bash -c 'CGO_ENABLED=1 go test -race -short "$@" $(go list -e ./... | grep -v /internal/e2e)' _ "$@"

# End-to-end suite in internal/e2e (builds the binaries, runs everything together)
[group('test')]
test-e2e *args:
    #!/usr/bin/env bash
    set -euo pipefail
    if ! compgen -G 'internal/e2e/*_test.go' >/dev/null; then
      echo "test-e2e: internal/e2e has no tests yet; nothing to run"; exit 0
    fi
    {{dev}} go test -count=1 -timeout 30m ./internal/e2e/... "$@"

# Web UI: the Node unit tests in internal/web/test and the Go tests of internal/web
[group('test')]
test-ui:
    {{dev}} tools/nixtool nodejs -- node --test internal/web/test/*.test.mjs
    {{dev}} go test ./internal/web/...

# List the NixOS VM checks of the flake (--json for scripts)
[group('test')]
vm-list *args:
    #!/usr/bin/env bash
    set -euo pipefail
    names=$(nix eval --json .#checks.{{system}} --apply 'cs: builtins.filter (n: cs.${n} ? driver) (builtins.attrNames cs)')
    if [ "${1:-}" = --json ]; then echo "$names"; else echo "$names" | tr -d '[]"' | tr , '\n'; fi

# Run NixOS VM checks: all of them, or the named ones (needs KVM)
[group('test')]
test-vm *names:
    #!/usr/bin/env bash
    set -euo pipefail
    [ -w /dev/kvm ] || echo "warning: /dev/kvm is not writable; VM tests will be very slow or fail" >&2
    names=("$@")
    [ ${#names[@]} -gt 0 ] || mapfile -t names < <({{just_executable()}} vm-list)
    for n in "${names[@]}"; do
      echo "=== checks.{{system}}.$n"
      nix build -L --no-link ".#checks.{{system}}.$n"
    done

# Install a fleet machine and a cluster machine into virtual machines over SSH, update, break it (needs KVM, 8 GB of memory, 10 GB of disk)
[group('test')]
test-rollout:
    {{dev}} nix --extra-experimental-features "nix-command flakes" shell --inputs-from . nixpkgs#qemu_kvm -c env TMPDIR=/var/tmp GALACTUS_TEST_ROLLOUT=1 go test -count=1 -v -timeout 90m -run 'TestRollout|TestClusterInstall|TestServerInstall|TestUpdateSetup' ./cmd/galactus-node

# Start an installation on another Linux (a cloud image, qcow2, e.g. Debian's), have its login rejected, and get the old system back
[group('test')]
test-install-other image:
    {{dev}} nix --extra-experimental-features "nix-command flakes" shell --inputs-from . nixpkgs#qemu_kvm -c env TMPDIR=/var/tmp GALACTUS_TEST_ROLLOUT=1 GALACTUS_TEST_CLOUD_IMAGE={{absolute_path(image)}} go test -count=1 -v -timeout 30m -run TestServerInstallOtherLinux ./cmd/galactus-node

# The console's command for Linux in a fresh virtual machine made from a cloud image (qcow2, e.g. Debian's)
[group('test')]
test-get-script image:
    {{dev}} nix --extra-experimental-features "nix-command flakes" shell --inputs-from . nixpkgs#qemu_kvm -c env TMPDIR=/var/tmp GALACTUS_TEST_CLOUD_IMAGE={{absolute_path(image)}} go test -count=1 -v -timeout 30m -run TestGetScript ./cmd/galactus-node


# Evaluate the whole flake and build its non-VM checks (sandboxed go vet/go test, Caddyfile)
[group('test')]
flake-check:
    #!/usr/bin/env bash
    set -euo pipefail
    nix flake check --no-build
    mapfile -t checks < <(nix eval --json .#checks.{{system}} --apply 'cs: builtins.filter (n: !(cs.${n} ? driver)) (builtins.attrNames cs)' | tr -d '[]"' | tr , '\n')
    nix build -L --keep-going --no-link "${checks[@]/#/.#checks.{{system}}.}"

# go vet over the module
[group('lint')]
vet:
    {{dev}} go vet ./...

# golangci-lint (.golangci.yml); packages that do not compile are listed, not hidden
[group('lint')]
lint *args:
    {{dev}} tools/nixtool golangci-lint jq -- tools/lint.sh "$@"

# Mechanical contract checks (imports, go.mod, cgo, gofmt, exits, constants, TODOs)
[group('lint')]
contracts *files:
    {{dev}} go run ./tools/check-contracts "$@"

# Format the given files or directories (Go: gofmt, Nix: nix fmt); no args = whole tree, including other people's files
[group('lint')]
fmt *paths:
    #!/usr/bin/env bash
    set -euo pipefail
    mapfile -d '' go < <(git ls-files -co --exclude-standard -z -- "$@" | grep -z '\.go$' || true)
    [ ${#go[@]} -eq 0 ] || {{dev}} gofmt -w "${go[@]}"
    nix fmt -- "$@"

# Fail if any Go or Nix file is not formatted (read-only: formats a copy and compares)
[group('lint')]
fmt-check:
    #!/usr/bin/env bash
    set -euo pipefail
    fail=0
    bad=$({{dev}} bash -c 'git ls-files -co --exclude-standard -z "*.go" | xargs -0 -r gofmt -l')
    if [ -n "$bad" ]; then printf 'not gofmt-ed:\n%s\n' "$bad" | sed '2,$s/^/  /' >&2; fail=1; fi
    # `nix fmt -- --ci` would rewrite files before failing; in a shared tree
    # that edits other people's work. Format a copy instead.
    tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
    git ls-files -co --exclude-standard -z '*.nix' | while IFS= read -r -d '' f; do
      [ -f "$f" ] && mkdir -p "$tmp/$(dirname "$f")" && cp "$f" "$tmp/$f"
    done
    fmt=$(nix build --quiet --no-link --print-out-paths .#formatter.{{system}})
    (cd "$tmp" && "$fmt/bin/treefmt" --tree-root "$tmp" --walk filesystem --no-cache --quiet) || true
    badnix=$(cd "$tmp" && find . -name '*.nix' -printf '%P\n' | sort | while read -r f; do cmp -s "$f" "$OLDPWD/$f" || echo "$f"; done)
    if [ -n "$badnix" ]; then printf 'not nixfmt-ed:\n%s\n' "$badnix" | sed '2,$s/^/  /' >&2; fail=1; fi
    [ $fail -eq 0 ] || echo 'fix with: just fmt <paths>' >&2
    exit $fail

# govulncheck over the module (needs network for the vulnerability database)
[group('lint')]
vuln *args:
    {{dev}} tools/nixtool govulncheck -- govulncheck "$@" ./...

# Lint the GitHub workflows and the shell scripts
[group('lint')]
lint-ci:
    tools/nixtool actionlint shellcheck -- actionlint
    tools/nixtool shellcheck -- shellcheck tools/*.sh tools/nixtool tools/pre-commit

# Rewrite gobuild-nix.lock after go.mod/go.sum or the imports between packages changed
[group('build')]
go-lock:
    nix run path:.#update-go-lock

# Renew the programs the Linux helper carries (bubblewrap, pasta) after nixpkgs was updated
[group('build')]
node-tools:
    tools/update-node-tools.sh

# Make the key that node helper releases are signed with: the private half goes straight into the
# repository's GitHub secret, the public one into internal/node/update/keys.txt (commit that)
[group('meta')]
node-signing-key:
    #!/usr/bin/env bash
    set -euo pipefail
    {{reenter}} node-signing-key
    tools/nixtool gh -- gh auth status
    # Only the "node-release" environment gets it: jobs of other workflows,
    # and of other branches than main, cannot read it.
    repo=$(tools/nixtool gh -- gh repo view --json nameWithOwner --jq .nameWithOwner)
    tools/nixtool gh -- gh api --silent -X PUT "repos/$repo/environments/node-release" --input - \
      <<<'{"deployment_branch_policy":{"protected_branches":false,"custom_branch_policies":true}}'
    tools/nixtool gh -- gh api "repos/$repo/environments/node-release/deployment-branch-policies" --jq '.branch_policies[].name' | grep -qx main ||
      tools/nixtool gh -- gh api --silent -X POST "repos/$repo/environments/node-release/deployment-branch-policies" -f name=main
    go build -o bin/node-release ./tools/node-release
    pub=$(mktemp); trap 'rm -f "$pub"' EXIT
    bin/node-release keygen 2>"$pub" | tools/nixtool gh -- gh secret set NODE_SIGNING_KEY --env node-release
    echo "$(cat "$pub") $(date +%F)" >>internal/node/update/keys.txt
    echo "Done. The private key is only in GitHub. Now commit internal/node/update/keys.txt and push it to main."

# Time what a one-file change costs to rebuild through the flake
[group('build')]
measure-rebuild *args:
    tools/measure-rebuild.sh "$@"

# Web UI demo server with fake data, no login (args go to devserver: -addr, -quiet, -strict, -latency, ...)
[group('run')]
demo *args:
    {{dev}} go run ./internal/web/devserver -demo "$@"

# Start galactusd with a throwaway data dir; prints URL and setup token (arg: port)
[group('run')]
run port="8420":
    {{dev}} tools/run-galactusd.sh "$@"

# Everything except the VM and e2e tests, in order, stopping at the first failure
[group('meta')]
check: fmt-check contracts vet lint test test-ui cross build-nix flake-check
