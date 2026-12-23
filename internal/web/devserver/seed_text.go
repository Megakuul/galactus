package main

import (
	"hash/fnv"

	"github.com/megakuul/galactus/internal/core"
)

// Canned texts. § stands for a backtick and ␛ for ESC, see t.

const lintOutput = `
/work/web/src/editor.ts
  ␛[2m57:7␛[22m   ␛[31merror␛[39m    Empty block statement                        ␛[2mno-empty␛[22m
  ␛[2m61:11␛[22m  ␛[33mwarning␛[39m  Unexpected any. Specify a different type      ␛[2m@typescript-eslint/no-explicit-any␛[22m

/work/web/src/list.ts
  ␛[2m102:5␛[22m  ␛[33mwarning␛[39m  'renderEmpty' is assigned a value but never used  ␛[2m@typescript-eslint/no-unused-vars␛[22m

␛[31m␛[1m✖ 3 problems (1 error, 2 warnings)␛[22m␛[39m
`

const cmakeHead = `-- The CXX compiler identification is Clang 21.1.2
-- Found Vulkan: /nix/store/7f3…-vulkan-loader-1.4.321/lib/libvulkan.so (found version "1.4.321")
-- Configuring done (1.8s)
-- Generating done (0.1s)
-- Build files have been written to: /work/build
[  2%] ␛[32mBuilding CXX object CMakeFiles/pathtracer.dir/src/main.cpp.o␛[0m
[  5%] ␛[32mBuilding CXX object CMakeFiles/pathtracer.dir/src/scene/scene.cpp.o␛[0m
[  9%] ␛[32mBuilding CXX object CMakeFiles/pathtracer.dir/src/bvh/binary.cpp.o␛[0m
[ 12%] ␛[32mBuilding CXX object CMakeFiles/pathtracer.dir/src/bvh/wide.cpp.o␛[0m
`

const xcodeOutput = `Command line invocation:
    /Applications/Xcode.app/Contents/Developer/usr/bin/xcodebuild -scheme pathtracer test

Test Suite 'All tests' started at 2026-12-21 09:12:44.101.
Test Suite 'DenoiseTests' started at 2026-12-21 09:12:44.102.
Test Case '-[DenoiseTests testAtrousMatchesCPU]' started.
/Users/agent/work/tests/DenoiseTests.mm:48: error: -[DenoiseTests testAtrousMatchesCPU] : ((rmse) < (0.002)) failed: ("0.0131") is not less than ("0.002")
Test Case '-[DenoiseTests testAtrousMatchesCPU]' failed (2.412 seconds).
Test Case '-[DenoiseTests testEmptyFrame]' passed (0.003 seconds).
Test Suite 'DenoiseTests' failed at 2026-12-21 09:12:46.520.
	 Executed 2 tests, with 1 failure (0 unexpected) in 2.415 (2.418) seconds
** TEST FAILED **
`

const questionLong = `The ray query backend needs §VK_KHR_ray_query§. On machines without it there are three things I can do, and they differ in how much code stays to maintain.

**What I found**

| Machine | GPU | ray query |
|---|---|---|
| atlas | RTX 4090 | yes |
| europa | M4 Pro (MoltenVK) | no |
| callisto | UHD 630 | no |

**Options**

1. *Fail with a clear message* and tell the user to use §--backend cpu§. Least code.
2. *Fall back to the CPU backend automatically.* Convenient, but a render that silently takes 40 times longer is a surprise.
3. *Software traversal in the compute shader* using our own BVH uploaded as a buffer. Works everywhere, but it is a second traversal to keep correct:

§§§glsl
// would have to mirror src/bvh/traverse_wide.cpp
bool intersect_bvh(in Ray ray, out Hit hit) {
  uint stack[32];
  int sp = 0;
  stack[sp++] = 0u;
  while (sp > 0) { /* ... */ }
}
§§§

I recommend **1** for now and **3** only if rendering on the MacBook matters to you. Which one?`

var projectMemory = map[string]core.Memory{
	"galactus": {
		Idea: t(`# Galactus: idea

Galactus is a self-hosted control plane for coding agents. It runs on one cheap, always-on server and borrows the heavy machines only when a job needs them.

## The problem

Coding agents are good enough to work for an hour without supervision, but they are tied to the machine and the terminal they were started in. Close the laptop and the work stops. Start three of them and you are a full-time babysitter.

## The idea

- **Decouple the time.** You spend a short window writing ideas and answering questions. The agents work in between, also at night.
- **Decouple the compute.** The agent itself runs on the small server. Builds, tests and GPU work run as *jobs* on whatever machine fits: the workstation, the MacBook, a Windows VM.
- **Keep the agent whole.** Claude Code, Codex and Antigravity are used *unmodified*, with your subscription, not an API key.

## What it is not

- not a hosted service: one user, one server
- not a new agent: no prompt engineering beyond a short set of rules
- not a CI system, although jobs look similar

> If the control plane is down, nothing is lost: every session is a git branch and four Markdown files.

See [REQUIREMENTS](REQUIREMENTS.md) for what "done" means.
`),
		Requirements: t(`# Requirements

## R1 Projects

1. A project is a git repository with four memory files in §docs/§.
2. Projects can be created empty, cloned from GitHub, or created together with a private repository.

## R2 Sessions

1. A session is one agent working on one branch of one project.
2. Sessions survive a restart of the control plane.
3. A session can be handed off to another subscription when its account hits a limit; the new session rebuilds its context from the memory files.

## R7 Nodes

| # | Requirement | State |
|---|---|:-:|
| R7.1 | Nodes enrol with a one-time token | done |
| R7.2 | A node reports exactly what it can do | done |
| R7.3 | The user limits cores and memory per node | done |
| R7.6 | A Windows VM can be split off a Linux node | open |

## R9 Interface

1. A responsive web app, installable on a phone, with push notifications.
2. A Discord bot for ideas and answers.
3. Testing support:
   - preview URLs for dev servers
   - logs and built binaries as artifacts
   - screenshots of a node's display

### Checklist for the first release

- [x] passkey login
- [x] session view with live updates
- [x] job logs
- [ ] screen streaming
- [ ] voice dictation in the message box

## R10 Deployments

Projects declare services, which run in *clusters* of NixOS servers. SSH keys never enter a session sandbox:

§§§sh
galactus deploy staging        # the agent asks, the control plane acts
galactus rollback staging      # back to the version before
§§§
`),
		Status: t(`# Status

**Phase:** M4, deployments. **Last updated:** today.

| Milestone | State |
|:--|:-:|
| M1 One session | done |
| M2 GitHub | done |
| M3 First node | done |
| M4 Deployments | in progress |
| M5 Second user | not planned |

## In progress

- passkey login and session cookies (session *Passkey login and session cookies*)
- queue metrics endpoint, [#131](https://github.com/megakuul/galactus/pull/131)

## Next

1. rate limits on the auth routes
2. backup status in the UI
3. Wake-on-LAN for offline nodes (idea, not decided)

## Known problems

- §callisto§ has been offline for days; jobs pinned to it wait forever
- the helper on §io-win§ is one version behind

Run the tests with:

§§§sh
nix develop -c go test ./...
§§§
`),
		Decisions: t(`# Decisions

| # | Decision | Reason |
|---|---|---|
| D1 | The agent runs on the control plane, not on a node | Work continues when the nodes are offline |
| D2 | Subscriptions, not API keys | Cost is flat and known |
| D9 | Go | Single static binaries for server, helper and CLI |
| D11 | No frontend build step | The UI is embedded as plain files; nothing to break |
| D14 | The enrol token carries the CA fingerprint | A node cannot be tricked into trusting another server |

## D14 in detail

The token is §<secret>.<fp>§ where §fp§ is the SHA-256 of the CA certificate. The helper verifies the server's chain against it *before* sending anything:

§§§go
if !bytes.Equal(sha256sum(ca.Raw), want) {
	return errors.New("the server's CA does not match the token")
}
§§§

> Rejected: Firecracker for sandboxes, because it has no GPU passthrough. See <https://github.com/firecracker-microvm/firecracker/issues/1179>.

> Rejected: a message queue between control plane and nodes. One WebSocket per node is enough for one user.
`),
	},
	"orbit-notes": {
		Idea: t(`# Orbit Notes

A notes app I actually control: my notes on my server, readable in twenty years.

## Why

Every notes app I used either shut down, changed its pricing, or made export an afterthought. Notes are plain text; they should outlive the app.

## Shape

- one Go binary with an embedded web UI
- SQLite for storage, one file to back up
- Markdown in, Markdown out: §GET /api/notes/{id}.md§ returns the note as a file
- works on the phone as an installed web app, **also offline**

## Not in scope

- collaboration in real time
- rich text
- plugins
`),
		Requirements: t(`# Requirements

## Notes

1. Create, edit, delete, search.
2. A note has a title and a Markdown body. Nothing else.
3. Edits made offline are kept and sent later.
4. Two devices editing the same note must not silently overwrite each other.

## Operations

- single binary, no second service to run
- backup is "copy one file"
- deploys to NixOS with the module in §deploy/module.nix§

## API compatibility

The mobile app is a separate code base and updates slowly.

| Route | Since | May change |
|---|---|:-:|
| §GET /api/notes§ | 0.1 | no |
| §PUT /api/notes/{id}§ | 0.1 | additive only |
| §POST /api/sync§ | 0.9 | yes |

## Open

- [x] offline edits
- [x] conflict detection
- [ ] conflict *resolution* in the UI (side by side)
- [ ] full-text search
- [ ] sharing a note by link
`),
		Status: t(`# Status

**Version:** 0.9.2 on prod, 0.9.3-dev on staging.

## Done recently

- offline sync with per-note revisions, [#58](https://github.com/megakuul/orbit-notes/pull/58), on staging
- migration 4 (§revision§ column)

## In progress

- full-text search: waiting for a decision on the backend

## How to run

§§§sh
go run ./cmd/notesd &
(cd web && npm run dev)
§§§

## Numbers

| | |
|---|---:|
| notes on prod | 1,842 |
| database size | 38 MB |
| p95 save | 11 ms |
`),
		Decisions: t(`# Decisions

| # | Decision | Reason |
|---|---|---|
| D1 | SQLite | One file, one binary |
| D3 | Markdown is the storage format | Notes must be readable without the app |
| D6 | Vite, no framework | The UI is three screens |
| D7 | SQLite stays; conflicts by per-note revision | Single binary; client clocks cannot order edits |

## D7

A §PUT§ carries the revision the client edited. The server writes only if it is still current:

§§§sql
UPDATE notes SET body = ?, revision = revision + 1
 WHERE id = ? AND revision = ?;
§§§

Zero rows changed means someone else was faster; the answer is §409§ with the stored note.

> Rejected: last-write-wins by timestamp. A phone with a wrong clock would win every conflict.
`),
	},
	"pathtracer": {
		Idea: t(`# Pathtracer

A physically based path tracer in C++ with two backends: our own wide BVH on the CPU, and Vulkan on the GPU.

It exists to learn, so *clarity beats speed* wherever the two disagree, and every optimisation needs a measurement.

- scenes: glTF 2.0
- output: OpenEXR, plus a tonemapped PNG
- reference images are part of the repository; a change that moves a pixel must say why
`),
		Requirements: t(`# Requirements

1. Both backends render the same scene to the same image within an RMSE of **0.005**.
2. No non-finite pixel, ever. A NaN is a bug, not noise.
3. The test suite runs without a GPU; GPU tests are tagged and run on a node that has one.

## Backends

| Backend | Needs | Status |
|---|---|:-:|
| cpu | AVX2 | done |
| vk (ray query) | §VK_KHR_ray_query§ | in progress |
| metal | Apple GPU | not planned |

- [x] wide BVH (8)
- [x] À-trous denoiser on the CPU
- [ ] denoiser as a compute shader
- [ ] ReSTIR DI
`),
		Status: t(`# Status

- [x] NaN pixels with the wide BVH (0 * inf in the slab test; fixed by operand order)
- [ ] Vulkan ray query backend: device selection done, acceleration structures next
- [ ] compute denoiser: shader compiles, not wired in; **blocked** by the usage limit of the work account

§§§sh
cmake -B build -G Ninja && cmake --build build
./build/pathtracer --scene scenes/cornell.gltf --spp 1024 --backend cpu
§§§

| Scene | CPU (7950X) | GPU (4090) |
|---|---:|---:|
| cornell | 3.1 Mrays/s | 41.4 Mrays/s |
| bistro | 1.2 Mrays/s | 18.9 Mrays/s |
`),
		Decisions: t(`# Decisions

| # | Decision | Reason |
|---|---|---|
| D1 | C++23, no exceptions in the hot path | Predictable code generation |
| D2 | volk instead of the Vulkan loader's static functions | One indirection less per call |
| D4 | Reference images in git LFS | A render change must show up in review |

> D3 was withdrawn: SYCL looked attractive but the toolchain was not reproducible in Nix.
`),
	},
	"homelab-infra": {
		Idea: t(`# Homelab Infra

The NixOS configuration of the machines at home, as one flake.

| Host | Role |
|---|---|
| gateway | router, reverse proxy, TLS |
| monitor | metrics and dashboards |
| nas | storage and backups |

Everything that can be declared is declared; a host can be rebuilt from this repository and its secrets alone.
`),
		Requirements: t(`# Requirements

## Rules

1. §nix flake check§ passes before anything is deployed.
2. Secrets are encrypted with age; no plaintext secret in the store.
3. A broken deploy can be rolled back from the boot menu.
4. Certificates renew themselves. **Currently violated**: the wildcard certificate is renewed by hand.

- [x] gateway
- [x] nas
- [ ] monitor on VictoriaMetrics
- [ ] ACME DNS-01
`),
		Status: t(`# Status

- monitoring: moving from Prometheus (6 GB RAM) to VictoriaMetrics, host by host
- TLS: the automatic renewal **failed** to evaluate (§attribute 'acme-dns01' missing§) and the session ended with a login error; the certificate expires in 9 days

§§§sh
nixos-rebuild switch --flake .#gateway --target-host root@gateway
§§§
`),
		Decisions: t(`# Decisions

| # | Decision | Reason |
|---|---|---|
| D1 | One flake for all hosts | Shared modules, one lock file |
| D2 | agenix | Secrets as files, decrypted at activation |
| D5 | VictoriaMetrics over Prometheus | A tenth of the memory for the same data |
`),
	},
	"birdsong": {},
}

// changedFiles is how many files the session's branch changed against the
// default branch: none before the first event, else four to nine, the same
// number every time for a given checkout: locked.
func (s *server) changedFiles(ss *core.Session) int {
	if len(s.events[ss.ID]) == 0 {
		return 0
	}
	h := fnv.New32a()
	h.Write([]byte(ss.Checkout()))
	return 4 + int(h.Sum32()%6)
}
