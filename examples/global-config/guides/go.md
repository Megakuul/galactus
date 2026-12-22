# Go (projects with a go.mod)

- Layout: `go.mod` at the root. One binary: `main` at the root; several: `cmd/<name>/`. Shared non-public code in `internal/`. No `pkg/`.
- devShell: `go`, `gopls`, `golangci-lint`; `env.CGO_ENABLED = "0"`.
- Commands, all must pass:
  - `gofmt -l .` prints nothing (`gofmt -w .` fixes)
  - `go vet ./...`
  - `golangci-lint run`
  - `go test ./...`; for concurrent code also `CGO_ENABLED=1 go test -race ./...`
- Package: `buildGoModule` with `env.CGO_ENABLED = "0"` and `ldflags = [ "-s" "-w" "-X main.version=${version}" ]`. `go test` runs in its `checkPhase`.
- After changing `go.mod`: `go mod tidy`, set `vendorHash = lib.fakeHash`, `nix build`, copy the `got:` hash.
- The `go` line in `go.mod` must not exceed the devShell's Go version, and there is no `toolchain` line: the Nix build cannot download a toolchain.
- Standard library first: `net/http` routing patterns (`GET /items/{id}`), `log/slog`, `database/sql`, `testing` with `httptest`. A router, logging or assertion library needs a reason.
- SQLite: `modernc.org/sqlite` (pure Go, keeps `CGO_ENABLED=0`), not `mattn/go-sqlite3`.
- Tests use `t.TempDir()`, `t.Context()` and no network. Do not mock what can run for real in-process (SQLite, `httptest.Server`).
- Services handle SIGTERM with `signal.NotifyContext` and `http.Server.Shutdown`.
