package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

const gib = uint64(1) << 30

// loopSessions produce events for as long as the server runs; their history
// is capped. The value is the pause between two turns.
var loopSessions = map[string]time.Duration{"live": 8 * time.Second, "running-codex": 25 * time.Second}

// seed fills the world. All times are relative to now, so the data always
// looks recent.
func (s *server) seed() {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	const day = 24 * time.Hour
	s.integ = seedIntegrations()

	if s.opt.demo {
		used := ago(3 * time.Hour)
		s.passkeys = []passkey{
			{ID: b64(randBytes(20)), Name: "Pixel 9", CreatedAt: ago(41 * day), LastUsedAt: &used},
			{ID: b64(randBytes(20)), Name: "YubiKey", CreatedAt: ago(40 * day)},
		}
	}

	// ---------------------------------------------------------- projects
	for _, p := range []*core.Project{
		{ID: "galactus", Name: "Galactus", GitHubRepo: "megakuul/galactus", DefaultAgent: core.AgentClaude, AITraces: tracesVisible, Audience: "agents", Delivery: core.DeliveryPullRequest, CreatedAt: ago(63 * day)},
		{ID: "orbit-notes", Name: "Orbit Notes", GitHubRepo: "megakuul/orbit-notes", DefaultAgent: core.AgentClaude, AccountID: "acc-claude-max", AITraces: tracesHidden, Audience: "production", Delivery: core.DeliveryPullRequest, CreatedAt: ago(34 * day)},
		{ID: "pathtracer", Name: "Pathtracer", GitHubRepo: "megakuul/pathtracer", DefaultAgent: core.AgentAntigravity, AITraces: tracesHidden, Audience: "developers", Delivery: core.DeliveryPush, CreatedAt: ago(21 * day)},
		{ID: "homelab-infra", Name: "Homelab Infra", GitHubRepo: "megakuul/homelab", DefaultAgent: core.AgentCodex, AITraces: tracesHidden, Audience: "balanced", Delivery: core.DeliveryPush, CreatedAt: ago(12 * day)},
		{ID: "birdsong", Name: "Birdsong", DefaultAgent: core.AgentClaude, AITraces: tracesVisible, Audience: "prototype", Delivery: core.DeliveryPush, CreatedAt: ago(50 * time.Minute)},
	} {
		p.Slug, p.DefaultBranch, p.AutoPush = p.ID, "main", core.AutoPushOn
		s.projects[p.ID] = p
		s.memory[p.ID] = projectMemory[p.ID]
	}

	// ---------------------------------------------------------- accounts
	for _, a := range []*core.Account{
		{ID: "acc-claude-max", Provider: core.AgentClaude, Label: "Claude Max (personal)", Usage: core.Usage{WindowPercent: 37, WeeklyPercent: 42,
			WindowResets: now.Add(3*time.Hour + 4*time.Minute), WeeklyResets: now.Add(3*day + 2*time.Hour), UpdatedAt: ago(40 * time.Second)}},
		{ID: "acc-claude-team", Provider: core.AgentClaude, Label: "Claude Team (work)", Usage: core.Usage{WindowPercent: 100, WeeklyPercent: 77,
			WindowResets: now.Add(110 * time.Minute), WeeklyResets: now.Add(5 * day), LimitedUntil: now.Add(110 * time.Minute), UpdatedAt: ago(14 * time.Minute)}},
		{ID: "acc-codex", Provider: core.AgentCodex, Label: "ChatGPT Pro", Usage: core.Usage{WindowPercent: 64, WeeklyPercent: -1, NoWeekly: true,
			WindowResets: now.Add(72 * time.Minute), UpdatedAt: ago(2 * time.Minute)}},
		{ID: "acc-agy", Provider: core.AgentAntigravity, Label: "Google AI Ultra", Usage: core.Usage{WindowPercent: -1, WeeklyPercent: -1}},
		{ID: "acc-codex-old", Provider: core.AgentCodex, Label: "ChatGPT Plus (old)", Disabled: true, Usage: core.Usage{WindowPercent: 8, WeeklyPercent: 100,
			WeeklyResets: now.Add(6 * day), UpdatedAt: ago(9 * day)}},
	} {
		a.ConfigDir = "/var/lib/galactus/accounts/" + a.ID
		// The Antigravity account was added and never logged in.
		if plan, ok := map[string]string{"acc-claude-max": "Claude Max", "acc-claude-team": "Claude Team", "acc-codex": "pro", "acc-codex-old": "plus"}[a.ID]; ok {
			a.Info = seedInfo(a.Provider, plan, ago(40*time.Minute))
		} else {
			a.Info = core.AgentInfo{CheckedAt: ago(40 * time.Minute), Error: "not signed in"}
		}
		s.accounts[a.ID] = a
	}

	s.seedNodes(now)

	// ---------------------------------------------------------- sessions
	mk := func(id, project, account string, agent core.AgentKind, title string, st core.SessionState, age, idle time.Duration) *core.Session {
		ss := &core.Session{ID: id, ProjectID: project, AccountID: account, Agent: agent, Title: title, State: st,
			Branch: "galactus/" + slug(title), AgentRef: fakeRef(s.rng), CreatedAt: ago(age), UpdatedAt: ago(idle)}
		s.sess[id] = ss
		if st != core.SessionClosed {
			s.accounts[account].Usage.ActiveSessions++
		}
		return ss
	}
	h := time.Hour
	m := time.Minute

	sc := mk("showcase-claude", "orbit-notes", "acc-claude-max", core.AgentClaude, "Offline sync for notes", core.SessionIdle, 2*h, 6*m)
	sc.Model, sc.Effort = "opus", "high"
	s.load(sc.ID, showcaseClaude(now), sc.UpdatedAt)

	sx := mk("showcase-codex", "galactus", "acc-codex", core.AgentCodex, "Queue metrics endpoint for the scheduler", core.SessionIdle, 3*h, 48*m)
	sx.Model, sx.Effort = "gpt-5.2-codex", "medium"
	s.load(sx.ID, showcaseCodex(), sx.UpdatedAt)

	sa := mk("showcase-agy", "pathtracer", "acc-agy", core.AgentAntigravity, "NaN pixels in the wide BVH", core.SessionIdle, 4*h, 2*h)
	s.load(sa.ID, showcaseAgy(), sa.UpdatedAt)

	live := mk("live", "galactus", "acc-claude-max", core.AgentClaude, "Passkey login and session cookies", core.SessionRunning, 26*m, 0)
	live.Model = "sonnet"
	s.load(live.ID, liveHistory(), now)

	big := mk("big", "galactus", "acc-claude-max", core.AgentClaude, "Migrate the store to SQLite (long session)", core.SessionIdle, 30*h, 5*h)
	s.seedBig(big, s.opt.big)

	wait := mk("waiting", "orbit-notes", "acc-claude-max", core.AgentClaude, "Full-text search over notes", core.SessionWaiting, 70*m, 25*m)
	s.load(wait.ID, waitingScript(), wait.UpdatedAt)

	lim := mk("limited", "pathtracer", "acc-claude-team", core.AgentClaude, "Port the denoiser to compute shaders", core.SessionLimited, 95*m, 14*m)
	lim.LimitedUntil = s.accounts["acc-claude-team"].Usage.LimitedUntil
	lim.Effort = "max"
	s.load(lim.ID, limitedScript(lim.LimitedUntil), lim.UpdatedAt)

	fl := mk("failed", "homelab-infra", "acc-codex", core.AgentCodex, "Renew the wildcard certificate automatically", core.SessionFailed, 4*h, 3*h)
	s.load(fl.ID, failedScript(), fl.UpdatedAt)

	mk("fresh", "orbit-notes", "acc-claude-max", core.AgentClaude, "Dark mode for the editor", core.SessionIdle, 90*time.Second, 90*time.Second)

	qd := mk("queued", "pathtracer", "acc-claude-max", core.AgentClaude, "Vulkan ray query backend", core.SessionRunning, 50*m, 0)
	qd.Model = "opus"
	qs, split, waiting := queuedScript(now)
	s.load(qd.ID, &script{steps: qs.steps[:split]}, now)
	s.resume[qd.ID] = qs.steps[split:]
	s.queue[qd.ID] = waiting
	qd.QueuedMessages = len(waiting)

	rc := mk("running-codex", "homelab-infra", "acc-codex", core.AgentCodex, "Move monitoring to VictoriaMetrics", core.SessionRunning, 18*m, 0)
	s.load(rc.ID, codexHistory(), now)

	old := mk("handoff-old", "galactus", "acc-claude-team", core.AgentClaude, "Node enrolment over mTLS", core.SessionClosed, 28*h, 23*h)
	s.load(old.ID, handoffOldScript(), old.UpdatedAt)
	nw := mk("handoff-new", "galactus", "acc-codex", core.AgentCodex, "Node enrolment over mTLS", core.SessionIdle, 23*h, 20*h)
	nw.HandoffFrom, nw.CheckoutID, nw.Branch = old.ID, old.ID, old.Branch
	s.load(nw.ID, handoffNewScript(), nw.UpdatedAt)

	cl := mk("closed", "orbit-notes", "acc-claude-max", core.AgentClaude, "Initial scaffold", core.SessionClosed, 33*day, 32*day)
	s.load(cl.ID, closedScript(), cl.UpdatedAt)

	// The scripts created the jobs, previews and pull requests their tool
	// calls mention. What follows is everything else.

	// -------------------------------------------------------------- jobs
	job := func(id, node, session string, argv []string, st core.JobState, created, dur time.Duration, exit *proto.JobExit, out string) {
		ss := s.sess[session]
		j := &core.Job{ID: id, NodeID: node, ProjectID: ss.ProjectID, SessionID: session, Argv: argv, State: st, CreatedAt: ago(created), Exit: exit}
		if jobEnded(st) {
			j.EndedAt = j.CreatedAt.Add(dur)
			if exit != nil && exit.WallSeconds == 0 {
				exit.WallSeconds = dur.Seconds()
			}
		}
		s.jobs[id] = j
		s.logs[id] = &logBuf{data: []byte(out), done: jobEnded(st)}
	}
	job("job-orbit-e2e-win", "io-win", "showcase-claude", []string{"npm", "run", "test:e2e", "--", "--browser=edge"}, core.JobQueued, 31*m, 0, nil, "")
	job("job-orbit-race", "atlas", "showcase-claude", []string{"go", "test", "-race", "-count=50", "./internal/sync/"}, core.JobCanceled, 55*m, 48*time.Second,
		&proto.JobExit{ExitCode: -1, Reason: "cancelled", CPUSeconds: 301, PeakMemoryBytes: 912 << 20}, "ok  \torbit/notes/internal/sync\t12.201s\n")
	job("job-orbit-lost", "callisto", "closed", []string{"go", "build", "./..."}, core.JobFailed, 32*day, 4*time.Second,
		&proto.JobExit{ExitCode: -1, Error: "the node went offline before the job started", Reason: "node_lost"}, "")
	job("job-orbit-lint", "titan", "showcase-claude", []string{"npx", "eslint", "web/src", "--max-warnings=0"}, core.JobDone, 85*m, 9*time.Second,
		&proto.JobExit{ExitCode: 1, CPUSeconds: 11.4, PeakMemoryBytes: 402 << 20}, t(lintOutput))
	job("job-pt-build", "atlas", "queued", []string{"cmake", "--build", "build", "-j", "24"}, core.JobRunning, 95*time.Second, 0, nil, t(cmakeHead))
	s.chatty["job-pt-build"] = func(n int) string {
		files := []string{"vk/ray_query.cpp", "vk/device.cpp", "vk/swapchain.cpp", "vk/pipeline.cpp", "bvh/build.cpp", "bvh/refit.cpp", "scene/gltf.cpp", "denoise/atrous.cpp", "film/tonemap.cpp"}
		pct := 14 + n%84
		if n%11 == 7 {
			return fmt.Sprintf("\x1b[1m/work/src/%s:%d:%d: \x1b[35mwarning: \x1b[0m\x1b[1munused variable 'extent' [-Wunused-variable]\x1b[0m\n", files[n%len(files)], 40+n%300, 9+n%20)
		}
		return fmt.Sprintf("[%3d%%] \x1b[32mBuilding CXX object CMakeFiles/pathtracer.dir/src/%s.o\x1b[0m\n", pct, files[n%len(files)])
	}
	job("job-pt-shaders", "atlas", "queued", []string{"./scripts/compile-shaders.sh"}, core.JobDone, 6*m, 14*time.Second,
		&proto.JobExit{ExitCode: 0, CPUSeconds: 31, PeakMemoryBytes: 220 << 20}, "glslc shaders/rayquery.rgen -> build/spv/rayquery.rgen.spv\nglslc shaders/shade.comp -> build/spv/shade.comp.spv\nglslc shaders/atrous.comp -> build/spv/atrous.comp.spv\n3 shaders compiled\n")
	job("job-pt-mac", "europa", "limited", []string{"xcodebuild", "-scheme", "pathtracer", "test"}, core.JobDone, 40*m, 3*m,
		&proto.JobExit{ExitCode: 65, CPUSeconds: 612, PeakMemoryBytes: 5 * (1 << 30)}, t(xcodeOutput))
	job("job-home-eval", "titan", "running-codex", []string{"nix", "flake", "check"}, core.JobDone, 12*m, 71*time.Second,
		&proto.JobExit{ExitCode: 0, CPUSeconds: 160, PeakMemoryBytes: 2 * (1 << 30)}, "evaluating flake...\nchecking flake output 'nixosConfigurations'...\nchecking NixOS configuration 'nixosConfigurations.monitor'...\nchecking NixOS configuration 'nixosConfigurations.gateway'...\nall checks passed!\n")

	// ---------------------------------------------------------- previews
	s.previews["m7q2galactusui4x"] = &core.Preview{ID: "m7q2galactusui4x", ProjectID: "galactus", SessionID: "live", NodeID: "atlas",
		Port: 8080, URL: "https://m7q2galactusui4x." + previewDomain, CreatedAt: ago(19 * m)}
	s.previews["t1r8grafanahome9"] = &core.Preview{ID: "t1r8grafanahome9", ProjectID: "homelab-infra", SessionID: "running-codex", NodeID: "titan",
		Port: 3000, URL: "https://t1r8grafanahome9." + previewDomain, CreatedAt: ago(9 * m)}

	// --------------------------------------------------------- artifacts
	art := func(session, name string, body []byte, age time.Duration) {
		s.addArtifact(session, name, body, ago(age))
	}
	art("showcase-claude", "test-logs-2026-12-21.txt", []byte(t(lintOutput)+"\n--- go test ---\nok  \torbit/notes/internal/api\t0.398s\nok  \torbit/notes/internal/sync\t0.029s\nok  \torbit/notes/internal/store\t0.291s\n"), 50*m)
	art("showcase-agy", "cornell-1024spp.png", fakeScreenshot(5), 2*h+5*m)
	art("showcase-agy", "render-reference.log", []byte("device: NVIDIA GeForce RTX 4090 (Vulkan 1.3.296)\nscene: cornell, 36 triangles, wide BVH (8), 1024 spp\nwrote renders/cornell.exr\ncompare: 0 non-finite pixels, RMSE vs. reference 0.0031 (limit 0.0050)\n"), 2*h+4*m)
	art("live", "galactusd-linux-amd64", fakeTarball(640<<10), 17*m)
	art("live", "login-screen.png", fakeScreenshot(1), 15*m)
	art("running-codex", "monitor-logs.tar.gz", fakeTarball(200<<10), 8*m)

	// --------------------------------------------------------- questions
	// The one of the waiting session comes from its script.
	s.questions["q-rp-id"] = &core.Question{ID: "q-rp-id", ProjectID: "galactus", SessionID: "live", AskedAt: ago(7 * m),
		Text:    "Which domain should be the WebAuthn relying party ID? Passkeys are bound to it, so changing it later invalidates every registered passkey.",
		Options: []string{"galactus.example.org (the UI's host)", "example.org (works on every subdomain)"}}
	s.questions["q-vk-fallback"] = &core.Question{ID: "q-vk-fallback", ProjectID: "pathtracer", SessionID: "queued", AskedAt: ago(11 * m),
		Text: t(questionLong)}
	s.questions["q-retention"] = &core.Question{ID: "q-retention", ProjectID: "homelab-infra", SessionID: "running-codex", AskedAt: ago(4 * m),
		Text: "How long should VictoriaMetrics keep the data? Prometheus was set to 15 days; the disk on `titan` has room for about 14 months at the current rate."}

	// ------------------------------------------------------------- ideas
	for _, i := range []*core.Idea{
		{ID: "idea-voice", Text: "voice notes: record on the phone, transcribe, file as idea. maybe whisper on atlas?", Source: "discord", CreatedAt: ago(52 * m)},
		{ID: "idea-cost", Text: "Show what each session cost (tokens and node hours) on the project page.", Source: "web", CreatedAt: ago(5 * h)},
		{ID: "idea-rss", Text: "Tiny RSS reader that mails me a digest on Sunday morning.\n\nNo web UI at all, just a config file with feeds. Should run on titan.", Source: "web", CreatedAt: ago(2 * day)},
		{ID: "idea-share", ProjectID: "orbit-notes", Text: "Share a single note read-only via a link that expires.", Source: "web", CreatedAt: ago(26 * h)},
		{ID: "idea-restir", ProjectID: "pathtracer", Text: "try ReSTIR DI for the many-lights scene, the bistro render is still noisy after 4k spp", Source: "discord", CreatedAt: ago(3 * day)},
		{ID: "idea-wol", ProjectID: "galactus", Text: "Wake-on-LAN for offline nodes: if a job only fits callisto, wake it instead of waiting.", Source: "web", CreatedAt: ago(4 * day)},
		{ID: "idea-scaffold", ProjectID: "orbit-notes", Text: "A notes app I actually control. Go backend, plain TypeScript frontend, SQLite. Start with the scaffold and a CI build.", Source: "web", CreatedAt: ago(33*day + h), SessionID: "closed"},
	} {
		s.ideas[i.ID] = i
	}

	// ----------------------------------------------------- pull requests
	// #58 (orbit-notes) and #131 (galactus) come from the showcase scripts.
	pr := func(project, session string, n int, title string, age time.Duration) {
		branch := "galactus/" + slug(title)
		if ss := s.sess[session]; ss != nil {
			branch = ss.Branch
		}
		s.prs = append(s.prs, core.PullRequestOpened{ProjectID: project, SessionID: session, OpenedAt: ago(age),
			PR: core.PullRequest{Number: n, URL: fmt.Sprintf("https://github.com/%s/pull/%d", s.projects[project].GitHubRepo, n), Branch: branch, Title: title}})
	}
	pr("galactus", "handoff-new", 128, "Node enrolment over mTLS", 20*h)
	pr("galactus", "big", 124, "Store: move from BoltDB to SQLite", 5*h+10*m)
	pr("orbit-notes", "closed", 1, "Scaffold: Go server, Vite frontend, CI", 32*day)
	pr("pathtracer", "showcase-agy", 23, "Wide BVH: drop NaNs from the slab test", 2*h)
	pr("homelab-infra", "", 9, "gateway: pin the kernel to 6.18", 6*day)

	s.seedDeploy(now)
	s.seedAccess(now)
}

func (s *server) seedNodes(now time.Time) {
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	const day = 24 * time.Hour
	nodes := []*core.Node{
		{ID: "atlas", Online: true, LastSeen: now, EnrolledAt: ago(58 * day), HelperVersion: "0.9.0",
			Capabilities: proto.Capabilities{Hostname: "atlas", OS: "linux", OSVersion: "NixOS 26.11 (Yarara)", Kernel: "6.18.2", Arch: "amd64",
				CPU: proto.CPU{Model: "AMD Ryzen 9 7950X 16-Core Processor", Vendor: "AuthenticAMD", Sockets: 1, Cores: 16, Threads: 32, MaxMHz: 5759, Speed: 1.7, SpeedAll: 24.6,
					Flags: []string{"sse4_2", "avx", "avx2", "fma", "bmi2", "aes", "sha_ni", "avx512f", "avx512bw", "avx512vl", "avx512_bf16", "avx_vnni", "svm", "popcnt"}},
				MemoryBytes: 128 * gib, SwapBytes: 32 * gib,
				Disks: []proto.Disk{{Mount: "/", FS: "btrfs", TotalBytes: 1863 * gib, FreeBytes: 1104 * gib},
					{Mount: "/var/lib/galactus-node", FS: "xfs", TotalBytes: 3726 * gib, FreeBytes: 2950 * gib},
					{Mount: "/mnt/archive", FS: "ext4", TotalBytes: 14901 * gib, FreeBytes: 6120 * gib, Rotational: true}},
				GPUs: []proto.GPU{{Vendor: "nvidia", Model: "NVIDIA GeForce RTX 4090", VRAMBytes: 24 * gib, Driver: "nvidia 565.77",
					APIs: map[string]string{"vulkan": "1.3.296", "cuda": "12.7", "opengl": "4.6", "opencl": "3.0"}, RenderNode: "/dev/dri/renderD128"}},
				Isolation: "container", HardLimits: true, KVM: true, ContainerRT: "podman 5.4.0", CgroupV2: true, Nix: "2.31.2",
				Update:   &proto.HelperUpdate{Mode: proto.UpdateNixOS, Available: "0.9.1"},
				Displays: []string{"x11"},
				Tools:    map[string]string{"git": "2.51.0", "go": "1.27.4", "cargo": "1.92.0", "node": "24.21.0", "cmake": "4.1.2", "docker": "", "qemu-system-x86_64": "10.1.0", "xvfb-run": "21.1.18"},
				Notes:    []string{"display :0 is a real X11 session; jobs that need a display run on it", "the Windows VM io-win is split off this machine (8 threads, 16 GiB)"},
				// A dedicated build machine: its owner lets the agents see and use its screen.
				Screenshots: "on", Owner: &proto.OwnerSettings{AllowScreenshots: true, AllowDisplay: true, Isolation: proto.IsolationStandard, RequireIsolation: true}},
			Limits: proto.Limits{Cores: 24, MemoryBytes: 96 * gib},
			Load: proto.Load{Time: now, CPUPercent: 34, MemoryUsedBytes: 41 * gib, JobCores: 6.5, JobMemoryBytes: 11 * gib, RunningJobs: 2,
				GPUs: []proto.GPULoad{{UtilPercent: 38, VRAMUsedBytes: 7 * gib}}}},
		{ID: "europa", Online: true, LastSeen: now, EnrolledAt: ago(30 * day), HelperVersion: "0.9.0",
			Capabilities: proto.Capabilities{Hostname: "europa.local", OS: "darwin", OSVersion: "macOS 16.2", Kernel: "Darwin 25.2.0", Arch: "arm64",
				CPU:         proto.CPU{Model: "Apple M4 Pro", Vendor: "Apple", Sockets: 1, Cores: 14, Threads: 14, MaxMHz: 4512, Speed: 2.2, SpeedAll: 17.8, Flags: []string{"neon", "asimd", "aes", "sha2", "sha3", "fp16", "sme"}},
				MemoryBytes: 48 * gib,
				Disks:       []proto.Disk{{Mount: "/", FS: "apfs", TotalBytes: 994 * gib, FreeBytes: 388 * gib}},
				GPUs:        []proto.GPU{{Vendor: "apple", Model: "Apple M4 Pro GPU (20 cores)", VRAMBytes: 48 * gib, Integrated: true, APIs: map[string]string{"metal": "4.0"}}},
				Update:      &proto.HelperUpdate{Mode: proto.UpdateAuto},
				Isolation:   "none", HasBattery: true, Displays: []string{"quartz"}, Nix: "2.31.2",
				Tools: map[string]string{"git": "2.50.1", "xcodebuild": "17.2", "go": "1.27.4", "node": "24.21.0"},
				Notes: []string{"jobs run natively as this user, without isolation",
					"core and memory limits are best effort (no cgroups on macOS)",
					"screenshots need the Screen Recording permission for galactus-node, which is not granted"},
				// A laptop someone works at: nothing extra allowed, but nobody chose to isolate its jobs either.
				Screenshots: "off", Owner: &proto.OwnerSettings{MaxCores: 8, MaxMemoryBytes: 24 * gib}},
			Load: proto.Load{Time: now, CPUPercent: 9, MemoryUsedBytes: 19 * gib, OnBattery: true, GPUs: []proto.GPULoad{{UtilPercent: 2, VRAMUsedBytes: 3 * gib}}}},
		{ID: "io-win", Online: true, LastSeen: now, EnrolledAt: ago(16 * day), HelperVersion: "0.8.4",
			Capabilities: proto.Capabilities{Hostname: "IO-WIN", OS: "windows", OSVersion: "Windows 11 24H2", Kernel: "10.0.26100", Arch: "amd64",
				CPU:         proto.CPU{Model: "AMD Ryzen 9 7950X (virtual)", Vendor: "AuthenticAMD", Sockets: 1, Cores: 8, Threads: 8, MaxMHz: 4500, Flags: []string{"sse4_2", "avx", "avx2", "fma", "aes"}},
				MemoryBytes: 16 * gib, SwapBytes: 4 * gib,
				Disks:     []proto.Disk{{Mount: "C:\\", FS: "ntfs", TotalBytes: 256 * gib, FreeBytes: 141 * gib}},
				GPUs:      []proto.GPU{},
				Isolation: "none", HardLimits: true, IsVM: true, Displays: []string{"win32"},
				Tools: map[string]string{"git": "2.51.0.windows.1", "msbuild": "17.14", "node": "24.21.0", "pwsh": "7.5.4"},
				Notes: []string{"runs as a VM on atlas (KVM); no GPU is passed through", "limits are enforced with a job object", "helper 0.8.4 is older than the control plane (0.9.0)"}},
			Limits: proto.Limits{Cores: 4, MemoryBytes: 8 * gib, Paused: true},
			Load:   proto.Load{Time: now, CPUPercent: 3, MemoryUsedBytes: 5 * gib}},
		{ID: "titan", Online: true, LastSeen: now, EnrolledAt: ago(44 * day), HelperVersion: "0.9.0",
			Capabilities: proto.Capabilities{Hostname: "titan", OS: "linux", OSVersion: "Ubuntu 26.04 LTS", Kernel: "6.18.2", Arch: "arm64",
				CPU:         proto.CPU{Model: "Ampere Altra (Neoverse-N1)", Vendor: "ARM", Sockets: 1, Cores: 4, Threads: 4, MaxMHz: 3000, Flags: []string{"neon", "asimd", "aes", "sha2", "crc32", "atomics"}},
				MemoryBytes: 8 * gib,
				Disks:       []proto.Disk{{Mount: "/", FS: "ext4", TotalBytes: 80 * gib, FreeBytes: 52 * gib}},
				GPUs:        []proto.GPU{},
				// No podman there: the helper's own bubblewrap does it.
				Isolation: "container", HardLimits: true, ContainerRT: "bubblewrap 0.13.1", CgroupV2: true, Nix: "2.31.2",
				Update:      &proto.HelperUpdate{Mode: proto.UpdateAuto, Available: "0.9.1", Waiting: true},
				Displays:    []string{},
				Tools:       map[string]string{"git": "2.51.0", "go": "1.27.4"},
				Screenshots: "off", Owner: &proto.OwnerSettings{Isolation: proto.IsolationStandard, RequireIsolation: true}},
			Limits: proto.Limits{Cores: 4, MemoryBytes: 7 * gib},
			Load:   proto.Load{Time: now, CPUPercent: 6, MemoryUsedBytes: 2 * gib}},
		{ID: "callisto", Online: false, LastSeen: ago(3*day + 2*time.Hour), EnrolledAt: ago(51 * day), HelperVersion: "0.8.4",
			Capabilities: proto.Capabilities{Hostname: "callisto", OS: "linux", OSVersion: "Debian 13", Kernel: "6.12.9", Arch: "amd64",
				CPU:         proto.CPU{Model: "Intel(R) Core(TM) i5-8500 CPU @ 3.00GHz", Vendor: "GenuineIntel", Sockets: 1, Cores: 6, Threads: 6, MaxMHz: 4100, Flags: []string{"sse4_2", "avx", "avx2", "fma", "aes", "vmx"}},
				MemoryBytes: 16 * gib, SwapBytes: 2 * gib,
				Disks:     []proto.Disk{{Mount: "/", FS: "ext4", TotalBytes: 468 * gib, FreeBytes: 97 * gib}},
				GPUs:      []proto.GPU{{Vendor: "intel", Model: "Intel UHD Graphics 630", Integrated: true, Driver: "i915", APIs: map[string]string{"opengl": "4.6", "vulkan": "1.3.255"}, RenderNode: "/dev/dri/renderD128"}},
				Isolation: "container", HardLimits: false, KVM: true, ContainerRT: "podman 4.9.3", CgroupV2: true,
				Displays: []string{},
				Notes:    []string{"cgroup delegation is not set up for the helper's user: limits are best effort"}},
			Limits: proto.Limits{Cores: 3, MemoryBytes: 8 * gib}},
	}
	for _, n := range nodes {
		n.Name = n.ID
		if n.HelperVersion == "0.9.0" { // older helpers know no levels
			s.applyIsolation(n)
		}
		s.nodes[n.ID] = n
		s.nodeBase[n.ID] = n.Load.CPUPercent
	}
}

// applyIsolation does what a helper does when the level changes.
func (s *server) applyIsolation(n *core.Node) {
	c := &n.Capabilities
	if c.Owner == nil {
		return
	}
	level := c.Owner.Isolation.Norm()
	if n.Limits.Isolation != "" {
		level = proto.StricterIsolation(level, n.Limits.Isolation)
	}
	c.IsolationLevel, c.JobsRefused, c.IsolationUnavailable = level, "", nil
	how := map[proto.Isolation]string{proto.IsolationNone: "none", proto.IsolationAuto: "container", proto.IsolationStandard: "container", proto.IsolationStrong: "container"}
	if strings.HasPrefix(c.ContainerRT, "bubblewrap") {
		how[proto.IsolationStrong] = "none"
		why := "strong isolation needs podman, and that does not work here: not installed (to change that: install podman so that it runs rootless for the helper's user and restart the helper)"
		c.IsolationUnavailable = map[proto.Isolation]string{proto.IsolationStrong: why}
		if level == proto.IsolationStrong {
			c.JobsRefused = "this node only runs isolated jobs (isolation level \"strong\"), and that does not work here: " + why
		}
	}
	if c.OS == "darwin" {
		how[proto.IsolationAuto], how[proto.IsolationStandard], how[proto.IsolationStrong] = "none", "sandbox", "none"
		why := "strong isolation needs Linux containers; on macOS \"standard\" is the most there is"
		c.IsolationUnavailable = map[proto.Isolation]string{proto.IsolationStrong: why}
		if level == proto.IsolationStrong {
			c.JobsRefused = "this node only runs isolated jobs (isolation level \"strong\"), and that does not work here: " + why
		}
	}
	c.Isolation = how[level]
}

// enrolGanymede adds a node, as if owner ran the enrol command: locked.
func (s *server) enrolGanymede(owner string) {
	name := "ganymede"
	for i := 2; s.nodes[name] != nil; i++ {
		name = fmt.Sprintf("ganymede-%d", i)
	}
	now := time.Now().UTC()
	n := &core.Node{ID: name, Name: name, Online: true, LastSeen: now, EnrolledAt: now, HelperVersion: "0.9.0",
		Capabilities: proto.Capabilities{Hostname: name, OS: "linux", OSVersion: "Fedora Linux 43", Kernel: "6.17.9", Arch: "amd64",
			CPU:         proto.CPU{Model: "Intel(R) Core(TM) Ultra 7 265K", Vendor: "GenuineIntel", Sockets: 1, Cores: 20, Threads: 20, MaxMHz: 5500, Flags: []string{"sse4_2", "avx", "avx2", "fma", "aes", "sha_ni", "avx_vnni", "vmx"}},
			MemoryBytes: 64 * gib, SwapBytes: 8 * gib,
			Disks:     []proto.Disk{{Mount: "/", FS: "btrfs", TotalBytes: 931 * gib, FreeBytes: 702 * gib}},
			GPUs:      []proto.GPU{{Vendor: "amd", Model: "AMD Radeon RX 9070 XT", VRAMBytes: 16 * gib, Driver: "amdgpu", APIs: map[string]string{"vulkan": "1.4.305", "opengl": "4.6", "opencl": "3.0"}, RenderNode: "/dev/dri/renderD128"}},
			Isolation: "container", HardLimits: true, KVM: true, ContainerRT: "podman 5.6.1", CgroupV2: true,
			Displays: []string{"wayland"},
			Tools:    map[string]string{"git": "2.51.0"},
			Notes:    []string{"nix is not installed: jobs run on the bare environment"},
			// Enrolled with the dialog's defaults.
			Screenshots: "off", Owner: &proto.OwnerSettings{Isolation: proto.IsolationStandard, RequireIsolation: true}},
		Load: proto.Load{Time: now, CPUPercent: 4, MemoryUsedBytes: 6 * gib, GPUs: []proto.GPULoad{{UtilPercent: 1, VRAMUsedBytes: gib}}}}
	s.applyIsolation(n)
	s.nodes[name] = n
	s.nodeBase[name] = 5
	s.shares[kindNode+"/"+name] = &share{Owner: owner, Grants: map[string]level{}}
	s.publish(core.TopicNode, n)
}

func (s *server) seedDeploy(now time.Time) {
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	const day = 24 * time.Hour
	h, m := time.Hour, time.Minute

	s.keys["key-deploy"] = &core.SSHKey{ID: "key-deploy", Name: "deploy", PublicKey: fakePublicKey("deploy"), CreatedAt: ago(40 * day)}
	s.keys["key-hetzner"] = &core.SSHKey{ID: "key-hetzner", Name: "hetzner-rescue", PublicKey: fakePublicKey("hetzner-rescue"), CreatedAt: ago(12 * day)}

	s.targets["tgt-staging"] = &core.DeployTarget{ID: "tgt-staging", Name: "staging", Kind: core.TargetTest, Host: "staging.notes.example.org", User: "root",
		KeyID: "key-deploy", HostKey: fakeHostKey(), AllowExec: true, BuildOn: "target", CreatedAt: ago(39 * day)}
	s.targets["tgt-prod"] = &core.DeployTarget{ID: "tgt-prod", Name: "prod", Kind: core.TargetProduction, Host: "notes.example.org", User: "deploy",
		KeyID: "key-deploy", HostKey: fakeHostKey(), AllowExec: false, BuildOn: "target", CreatedAt: ago(38 * day)}
	s.targets["tgt-edge"] = &core.DeployTarget{ID: "tgt-edge", Name: "edge", Kind: core.TargetTest, Host: "203.0.113.40", Port: 2222, User: "root",
		KeyID: "key-deploy", AllowExec: true, BuildOn: "target", CreatedAt: ago(2 * h)}

	s.seedCluster(ago)

	// Per project and target the deployments form a chain: each one's
	// previous system is the system of the live one before it.
	prev := map[string]string{}
	dep := func(id, project, target, session, commit string, st core.DeploymentState, age, dur time.Duration, errText string) {
		t := s.targets[target]
		key := project + "|" + target
		d := &core.Deployment{ID: id, ProjectID: project, TargetID: target, SessionID: session, Commit: commit, FlakeAttr: t.Name,
			State: st, PreviousSystem: prev[key], Error: errText, StartedAt: ago(age), EndedAt: ago(age - dur)}
		switch st {
		case core.DeployLive:
			d.System = storePath(t.Name + "-26.11." + commit[:7])
			prev[key] = d.System
		case core.DeployRolledBack:
			// A rollback activates the system before the latest live one.
			d.System, d.PreviousSystem = storePath(t.Name+"-26.11.rollback"), prev[key]
			prev[key] = d.System
		}
		s.deployments[id] = d
		s.logs["dep:"+id] = &logBuf{done: true, data: []byte(seedDeployLog(commit, t.Name, project, errText))}
		action, result := "deploy", string(st)
		if st == core.DeployRolledBack {
			action, result = "rollback", "rolled back"
		} else if st == core.DeployFailed {
			result = "failed: " + errText
		}
		s.addAudit(target, project, session, action, t.Name+" @ "+commit, result, d.EndedAt)
	}
	dep("dep-orbit-staging-08", "orbit-notes", "tgt-staging", "", "5c0e91ab7730", core.DeployLive, 9*day, 41*time.Second, "")
	dep("dep-orbit-staging-09", "orbit-notes", "tgt-staging", "closed", "77d0b3a4c1e2", core.DeployLive, 6*day, 37*time.Second, "")
	dep("dep-orbit-prod-03", "orbit-notes", "tgt-prod", "", "77d0b3a4c1e2", core.DeployLive, 6*day-2*h, 58*time.Second, "")
	dep("dep-orbit-staging-10", "orbit-notes", "tgt-staging", "showcase-claude", "e19f4420d7aa", core.DeployFailed, 26*h, 22*time.Second,
		"activation failed: orbit-notes.service entered the failed state (exit code 1): migrate: no such column: revision")
	dep("dep-orbit-staging-11", "orbit-notes", "tgt-staging", "", "e19f4420d7aa", core.DeployRolledBack, 26*h-3*m, 9*time.Second, "")
	dep("dep-galactus-prod-02", "galactus", "tgt-prod", "", "3f9a2c1b88d0", core.DeployLive, 4*day, 63*time.Second, "")
	dep("dep-home-staging-01", "homelab-infra", "tgt-staging", "failed", "b27710ce4f19", core.DeployFailed, 3*h+5*m, 14*time.Second,
		"build failed: error: attribute 'acme-dns01' missing\n       at /nix/store/…-source/hosts/gateway/tls.nix:14:23")
	dep("dep-orbit-prod-04", "orbit-notes", "tgt-prod", "", "9d1b55e03c6f", core.DeployLive, 2*day, 55*time.Second, "")
	dep("dep-pt-staging-01", "pathtracer", "tgt-staging", "showcase-agy", "c8e2f1a09b34", core.DeployLive, 100*m, 33*time.Second, "")
	dep("dep-orbit-cluster-01", "orbit-notes", core.ClusterTarget, "", "77d0b3a4c1e2", core.DeployLive, 5*day, 48*time.Second, "")
	dep("dep-orbit-cluster-02", "orbit-notes", core.ClusterTarget, "", "9d1b55e03c6f", core.DeployLive, 2*day, 44*time.Second, "")
	dep("dep-home-cluster-01", "homelab-infra", core.ClusterTarget, "", "b27710ce4f19", core.DeployLive, 30*h, 29*time.Second, "")
	// dep-orbit-staging-12 (live, a few minutes ago) comes from the showcase.

	// One deployment is on its way. With simulation it advances from here
	// and a new one follows later; with -quiet it stays as it is.
	t := s.targets["tgt-prod"]
	cur := &core.Deployment{ID: "dep-orbit-prod-05", ProjectID: "orbit-notes", TargetID: t.ID, Commit: "a41c9e7d02b6", FlakeAttr: "prod",
		State: core.DeployPending, System: storePath("prod-26.11.a41c9e7"), PreviousSystem: prev["orbit-notes|tgt-prod"], StartedAt: now}
	s.deployments[cur.ID] = cur
	s.logs["dep:"+cur.ID] = &logBuf{}
	if s.opt.quiet {
		cur.State, cur.StartedAt = core.DeployBuilding, ago(14*time.Second)
		for _, st := range deploySteps(cur, t, true)[:5] {
			s.logAppend("dep:"+cur.ID, st.log)
		}
	} else {
		s.advance(cur.ID, deploySteps(cur, t, true))
	}

	// ----------------------------------------------------------- backups
	snaps := func(project, target string, lastErr string, commits ...string) {
		b := &backupSet{status: core.BackupStatus{ProjectID: project, TargetID: target, Configured: true, LastError: lastErr}}
		for i, c := range commits {
			at := ago(time.Duration(i)*day + 3*h + time.Duration(i*7)*m)
			if lastErr != "" {
				at = at.Add(-2 * day)
			}
			b.snapshots = append(b.snapshots, core.BackupSnapshot{ID: fmt.Sprintf("%08x", 0x5b2e9d41+uint32(i)*0x1f3a77c1+uint32(len(project))*0x9e3779b1),
				Time: at, SizeBytes: 2_480_000_000 - uint64(i)*37_500_000, Commit: c})
		}
		b.status.LastSuccess, b.status.Snapshots = b.snapshots[0].Time, len(b.snapshots)
		s.backups[project+"|"+target] = b
		for i, sn := range b.snapshots {
			session := ""
			if i == 2 {
				session = "showcase-claude"
			}
			if i < 4 {
				s.addAudit(target, project, session, "backup", "snapshot "+sn.ID, "ok", sn.Time)
			}
		}
	}
	snaps("orbit-notes", "tgt-prod", "", "9d1b55e03c6f", "9d1b55e03c6f", "77d0b3a4c1e2", "77d0b3a4c1e2", "77d0b3a4c1e2", "77d0b3a4c1e2")
	snaps("orbit-notes", "tgt-staging", "", "a41c9e7d02b6", "77d0b3a4c1e2", "77d0b3a4c1e2", "77d0b3a4c1e2", "5c0e91ab7730", "5c0e91ab7730")
	snaps("galactus", "tgt-prod", "restic: unable to create lock in backend: repository is already locked by PID 4411 on prod by root (UID 0, GID 0)",
		"3f9a2c1b88d0", "3f9a2c1b88d0", "3f9a2c1b88d0", "1c77e0a92b5d", "1c77e0a92b5d", "1c77e0a92b5d")

	// ------------------------------------------------------------- audit
	// Deployments and backups are in already; these are the commands.
	for _, a := range []struct {
		target, project, session, action, detail, result string
		age                                              time.Duration
	}{
		{"tgt-staging", "orbit-notes", "showcase-claude", "exec", "journalctl -u orbit-notes -n 50 --no-pager", "exit 0", 26*h - 1*m},
		{"tgt-staging", "orbit-notes", "showcase-claude", "exec", "sqlite3 /var/lib/orbit-notes/notes.db 'PRAGMA table_info(notes)'", "exit 0", 26*h - 2*m},
		{"tgt-staging", "orbit-notes", "showcase-claude", "exec", "systemctl status orbit-notes --no-pager", "exit 3", 26*h - 150*time.Second},
		{"tgt-staging", "homelab-infra", "failed", "exec", "nixos-version", "exit 0", 3*h + 6*m},
		{"tgt-staging", "orbit-notes", "", "exec", "df -h /var/lib", "exit 0", 5 * day},
		{"tgt-staging", "pathtracer", "showcase-agy", "exec", "nvidia-smi --query-gpu=name --format=csv", "exit 127", 99 * m},
		{"tgt-prod", "orbit-notes", "waiting", "exec", "journalctl -u orbit-notes --since -1h", "refused: prod does not allow commands from sessions", 40 * m},
		{"tgt-prod", "orbit-notes", "", "exec", "systemctl is-active orbit-notes nginx", "exit 0", 2*day - 4*m},
		{"tgt-prod", "orbit-notes", "", "restore", "snapshot 5b2e9d41 from " + ago(8*day).Format("2006-01-02 15:04"), "ok", 7 * day},
		{"tgt-prod", "galactus", "", "exec", "restic -r /srv/backup unlock", "exit 0", 30 * h},
	} {
		s.addAudit(a.target, a.project, a.session, a.action, a.detail, a.result, ago(a.age))
	}
}

// seedDeployLog is the stored output of a deployment that ended.
func seedDeployLog(commit, target, project, errText string) string {
	out := fmt.Sprintf("galactus: deploying %s to %s, flake attribute %s\ngalactus: connecting, host key matches the pinned key\ngalactus: building .#nixosConfigurations.%s.config.system.build.toplevel\nevaluating derivation 'git+file:///var/lib/galactus/deploy/%s#nixosConfigurations.%s.config.system.build.toplevel'...\n",
		commit, target, target, target, project, target)
	if errText != "" && len(errText) > 5 && errText[:5] == "build" {
		return out + "error:\n       … while calling the 'head' builtin\n         at /nix/store/…-source/lib/attrsets.nix:1534:13\n\n       … while evaluating the module argument `config'\n\n       " + errText + "\ngalactus: failed\n"
	}
	out += fmt.Sprintf("these 4 derivations will be built:\n  /nix/store/4h2m9s7d0v6c1x3z8b5n2k7q0w4r6y1f-%s-0.9.2.drv\n  /nix/store/7c5v1b9n3m6x2z8l4k0j7h5g3f1d9s6a-unit-%s.service.drv\n  /nix/store/9z3x7c1v5b8n2m6l0k4j8h2g6f0d4s8a-system-units.drv\n  /nix/store/d0s6a2p8o4i0u6y2t8r4e0w6q2l8k4j0-nixos-system-%s-26.11.drv\nbuilding '/nix/store/4h2m9s7d0v6c1x3z8b5n2k7q0w4r6y1f-%s-0.9.2.drv'...\nbuilding '/nix/store/d0s6a2p8o4i0u6y2t8r4e0w6q2l8k4j0-nixos-system-%s-26.11.drv'...\ngalactus: activating\nstopping the following units: %s.service\nactivating the configuration...\nsetting up /etc...\nstarting the following units: %s.service\n",
		project, project, target, project, target, project, project)
	if errText != "" {
		return out + fmt.Sprintf("warning: the following units failed: %s.service\n\n\x1b[1;31m×\x1b[0m %s.service - %s\n     Active: \x1b[1;31mfailed\x1b[0m (Result: exit-code)\n    Process: ExecStart=/nix/store/…/bin/notesd (code=exited, status=1/FAILURE)\n\ngalactus: %s\ngalactus: failed\n", project, project, project, errText)
	}
	return out + "galactus: health check http://127.0.0.1:8080/healthz: 200 OK after 1.1s\ngalactus: live\n"
}
