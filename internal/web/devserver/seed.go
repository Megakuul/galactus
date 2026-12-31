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
	s.backupConf = seedBackupSettings()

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
		p.Slug, p.DefaultBranch, p.AutoPush, p.StandIn = p.ID, "main", core.AutoPushOn, core.StandInAuto
		s.projects[p.ID] = p
		s.memory[p.ID] = projectMemory[p.ID]
	}

	// ---------------------------------------------------------- accounts
	for _, a := range []*core.Account{
		{ID: "acc-claude-max", Provider: core.AgentClaude, Label: "Claude Max (personal)", Usage: core.Usage{WindowPercent: 37, WeeklyPercent: 42,
			WindowResets: now.Add(3*time.Hour + 4*time.Minute), WeeklyResets: now.Add(3*day + 2*time.Hour), UpdatedAt: ago(40 * time.Second), WindowStarted: ago(116 * time.Minute),
			Models: []core.ModelLimit{{Name: "Fable", Models: []string{"fable"}, WindowPercent: -1, NoWindow: true, WeeklyPercent: 100, WeeklyResets: now.Add(3*day + 2*time.Hour)}}}},
		{ID: "acc-claude-team", Provider: core.AgentClaude, Label: "Claude Team (work)", Usage: core.Usage{WindowPercent: 100, WeeklyPercent: 77,
			WindowResets: now.Add(110 * time.Minute), WeeklyResets: now.Add(5 * day), LimitedUntil: now.Add(110 * time.Minute), UpdatedAt: ago(14 * time.Minute)}},
		{ID: "acc-codex", Provider: core.AgentCodex, Label: "ChatGPT Pro", Usage: core.Usage{WindowPercent: 64, WeeklyPercent: -1, NoWeekly: true,
			WindowResets: now.Add(72 * time.Minute), UpdatedAt: ago(2 * time.Minute)}},
		{ID: "acc-agy", Provider: core.AgentAntigravity, Label: "Google AI Ultra", Usage: core.Usage{WindowPercent: -1, WeeklyPercent: -1, PicturesUntil: now.Add(5 * day)}},
		{ID: "acc-codex-old", Provider: core.AgentCodex, Label: "ChatGPT Plus (old)", Disabled: true, Usage: core.Usage{WindowPercent: 8, WeeklyPercent: 100,
			WeeklyResets: now.Add(6 * day), UpdatedAt: ago(9 * day)}},
		{ID: "acc-claude-spare", Provider: core.AgentClaude, Label: "Claude Pro (spare)", NeedsLogin: true, Usage: core.Usage{WindowPercent: 12, WeeklyPercent: 30,
			WindowResets: now.Add(2 * time.Hour), WeeklyResets: now.Add(4 * day), UpdatedAt: ago(3 * time.Hour)}},
	} {
		a.ConfigDir = "/var/lib/galactus/accounts/" + a.ID
		a.KeepWindow = a.Provider == core.AgentClaude || a.Provider == core.AgentCodex
		// The Antigravity account was added and never logged in.
		if plan, ok := map[string]string{"acc-claude-max": "Claude Max", "acc-claude-team": "Claude Team", "acc-codex": "pro", "acc-codex-old": "plus", "acc-claude-spare": "Claude Pro"}[a.ID]; ok {
			a.Info = seedInfo(a.Provider, plan, ago(40*time.Minute))
			a.Info.LoggedIn = !a.NeedsLogin
		} else {
			a.Info = core.AgentInfo{CheckedAt: ago(40 * time.Minute), Error: "not signed in"}
		}
		a.Size = a.KnownSize()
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
		Port: proto.ScreenPort, URL: "https://m7q2galactusui4x." + previewDomain, CreatedAt: ago(19 * m)}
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
		Text:        "What should the ray query backend do on machines without ray tracing?",
		Options:     []string{"Fail with a message", "Fall back to the CPU", "Trace in software"},
		OptionNotes: []string{"tells you to use --backend cpu; least code", "always renders, but up to 40 times slower without a word", "runs everywhere, much more code to maintain"},
		Recommended: "Fail with a message", Details: t(questionDetails)}
	s.questions["q-retention"] = &core.Question{ID: "q-retention", ProjectID: "homelab-infra", SessionID: "running-codex", AskedAt: ago(4 * m),
		Text: "How long should VictoriaMetrics keep the data? Prometheus was set to 15 days; the disk on `titan` has room for about 14 months at the current rate."}

	look := &core.Question{ID: "q-look", ProjectID: "pathtracer", SessionID: "queued", AskedAt: ago(2 * m),
		Text:        "Which look should the tank scene have?",
		Options:     []string{"Desert at noon", "Winter forest at dusk", "Muddy field, overcast"},
		OptionNotes: []string{"", "hides the simple ground best", ""}, Recommended: "Winter forest at dusk"}
	s.demoPictures(look)
	s.questions[look.ID] = look

	// ------------------------------------------------------------- ideas
	for _, i := range []*core.Idea{
		{ID: "idea-voice", Text: "voice notes: record on the phone, transcribe, file as idea. maybe whisper on atlas?", Source: "discord", CreatedAt: ago(52 * m)},
		{ID: "idea-cost", Text: "Show what each session cost (tokens and node hours) on the project page.", Source: "web", CreatedAt: ago(5 * h)},
		{ID: "idea-rss", Text: "Tiny RSS reader that mails me a digest on Sunday morning.\n\nNo web UI at all, just a config file with feeds. Should run on titan.", Source: "web", CreatedAt: ago(2 * day)},
		{ID: "idea-share", ProjectID: "orbit-notes", Text: "Share a single note read-only via a link that expires.", Source: "web", CreatedAt: ago(26 * h)},
		{ID: "idea-comments", ProjectID: "orbit-notes", Text: "Comments on a shared note, without an account.", Source: "web", CreatedAt: ago(25 * h), After: []string{"idea-share", "idea-import"}},
		{ID: "idea-restir", ProjectID: "pathtracer", Text: "try ReSTIR DI for the many-lights scene, the bistro render is still noisy after 4k spp", Source: "discord", CreatedAt: ago(3 * day)},
		{ID: "idea-wol", ProjectID: "galactus", Text: "Wake-on-LAN for offline nodes: if a job only fits callisto, wake it instead of waiting.", Source: "web", CreatedAt: ago(4 * day)},
		{ID: "idea-scaffold", ProjectID: "orbit-notes", Text: "A notes app I actually control. Go backend, plain TypeScript frontend, SQLite. Start with the scaffold and a CI build.", Source: "web", CreatedAt: ago(33*day + h), SessionID: "closed", Done: core.IdeaDonePast},
		// Its session was closed, but nobody knows whether its pull request was merged.
		{ID: "idea-ci", ProjectID: "orbit-notes", Text: "Run the CI on every push, not only on main.", Source: "web", CreatedAt: ago(32 * day), SessionID: "closed"},
		// Its session was closed and deleted before anything came of it.
		{ID: "idea-import", ProjectID: "orbit-notes", Text: "Import my old notes: a folder of Markdown files and one Evernote export.", Source: "web", CreatedAt: ago(9 * day), SessionID: "deleted-import"},
		{ID: "idea-nan", ProjectID: "pathtracer", Text: "black dots in the cornell box since the wide BVH landed, find out why", Source: "web", CreatedAt: ago(5 * h), SessionID: "showcase-agy", Auto: true},
	} {
		s.ideas[i.ID] = i
	}
	s.seedOnward()
	// Shipped, and its session is still open: a fixed idea.
	s.deliveries = append(s.deliveries, core.Delivered{ProjectID: "pathtracer", SessionID: "showcase-agy", Mode: core.DeliveryPush,
		Commit: "5e1f0c7a92b4d6e83f10a7c95b2d4e6f8091a3b5", Branch: "main", Title: "Fix NaN pixels in the wide BVH", DeliveredAt: ago(2 * h)})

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
			Capabilities: proto.Capabilities{Hostname: "atlas", Maker: "ASUSTeK COMPUTER INC.", Model: "ProArt X670E-CREATOR", OS: "linux", OSVersion: "NixOS 26.11 (Yarara)", Kernel: "6.18.2", Arch: "amd64",
				CPU: proto.CPU{Model: "AMD Ryzen 9 7950X 16-Core Processor", Vendor: "AuthenticAMD", Sockets: 1, Cores: 16, Threads: 32, MaxMHz: 5759, Speed: 1.7, SpeedAll: 24.6,
					Flags: []string{"sse4_2", "avx", "avx2", "fma", "bmi2", "aes", "sha_ni", "avx512f", "avx512bw", "avx512vl", "avx512_bf16", "avx_vnni", "svm", "popcnt"}},
				MemoryBytes: 128 * gib, SwapBytes: 32 * gib,
				Disks: []proto.Disk{{Mount: "/", FS: "btrfs", TotalBytes: 1863 * gib, FreeBytes: 1104 * gib},
					{Mount: "/var/lib/galactus-node", FS: "xfs", TotalBytes: 3726 * gib, FreeBytes: 2950 * gib},
					{Mount: "/mnt/archive", FS: "ext4", TotalBytes: 14901 * gib, FreeBytes: 6120 * gib, Rotational: true}},
				GPUs: []proto.GPU{{Vendor: "nvidia", Model: "NVIDIA GeForce RTX 4090", VRAMBytes: 24 * gib, Driver: "nvidia 565.77",
					APIs: map[string]string{"vulkan": "1.3.296", "cuda": "12.7", "opengl": "4.6", "opencl": "3.0"}, RenderNode: "/dev/dri/renderD128"}},
				Isolation: "container", HardLimits: true, KVM: true, KVMJobs: true, ContainerRT: "podman 5.4.0", CgroupV2: true, Nix: "2.31.2",
				Update:   &proto.HelperUpdate{Mode: proto.UpdateNixOS, Available: "0.9.1"},
				Displays: []string{"x11"},
				Tools:    map[string]string{"git": "2.51.0", "go": "1.27.4", "cargo": "1.92.0", "node": "24.21.0", "cmake": "4.1.2", "docker": "", "qemu-system-x86_64": "10.1.0", "xvfb-run": "21.1.18"},
				Notes:    []string{"display :0 is a real X11 session; jobs that need a display run on it"},
				// A dedicated build machine: its owner lets the agents see and use its screen.
				Screenshots: "on", VirtualDisplay: true, LiveScreen: proto.LiveScreenControl, Owner: &proto.OwnerSettings{AllowScreenshots: true, AllowDisplay: true, LiveScreen: proto.LiveScreenControl, Isolation: proto.IsolationStandard, RequireIsolation: true}},
			Limits: proto.Limits{Cores: 24, MemoryBytes: 96 * gib},
			Load: proto.Load{Time: now, CPUPercent: 34, MemoryUsedBytes: 41 * gib, JobCores: 6.5, JobMemoryBytes: 11 * gib, RunningJobs: 2,
				GPUs: []proto.GPULoad{{UtilPercent: 38, VRAMUsedBytes: 7 * gib}}}},
		{ID: "europa", Online: true, LastSeen: now, EnrolledAt: ago(30 * day), HelperVersion: "0.9.0",
			Capabilities: proto.Capabilities{Hostname: "europa.local", Maker: "Apple", Model: "Mac16,7", OS: "darwin", OSVersion: "macOS 16.2", Kernel: "Darwin 25.2.0", Arch: "arm64",
				CPU:         proto.CPU{Model: "Apple M4 Pro", Vendor: "Apple", Sockets: 1, Cores: 14, Threads: 14, MaxMHz: 4512, Speed: 2.2, SpeedAll: 17.8, Flags: []string{"neon", "asimd", "aes", "sha2", "sha3", "fp16", "sme"}},
				MemoryBytes: 48 * gib,
				Disks:       []proto.Disk{{Mount: "/", FS: "apfs", TotalBytes: 994 * gib, FreeBytes: 388 * gib}},
				GPUs:        []proto.GPU{{Vendor: "apple", Model: "Apple M4 Pro GPU (20 cores)", VRAMBytes: 48 * gib, Integrated: true, APIs: map[string]string{"metal": "4.0"}}},
				Update:      &proto.HelperUpdate{Mode: proto.UpdateAuto},
				Isolation:   "none", EndsAtMemoryLimit: true, HasBattery: true, Displays: []string{"quartz"}, Nix: "2.31.2",
				Tools: map[string]string{"git": "2.50.1", "xcodebuild": "17.2", "go": "1.27.4", "node": "24.21.0"},
				Notes: []string{"jobs run natively as this user, without isolation",
					"this system enforces no limits itself: the helper ends a job that holds more memory than it may, and cores are best effort",
					"screenshots need the Screen Recording permission for galactus-node, which is not granted"},
				// A laptop someone works at: nothing extra allowed, but nobody chose to isolate its jobs either.
				Screenshots: "off", LiveScreen: proto.LiveScreenOff, Owner: &proto.OwnerSettings{LiveScreen: proto.LiveScreenOff, MaxCores: 8, MaxMemoryBytes: 24 * gib}},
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
				Update:   &proto.HelperUpdate{Mode: proto.UpdateAuto, Available: "0.9.1", Waiting: true},
				Displays: []string{}, VirtualDisplay: true, LiveScreen: proto.LiveScreenOff,
				Tools:       map[string]string{"git": "2.51.0", "go": "1.27.4"},
				Screenshots: "off", Owner: &proto.OwnerSettings{Isolation: proto.IsolationStandard, RequireIsolation: true}},
			Limits: proto.Limits{Cores: 4, MemoryBytes: 7 * gib},
			Load:   proto.Load{Time: now, CPUPercent: 6, MemoryUsedBytes: 2 * gib}},
		{ID: "callisto", Online: false, LastSeen: ago(3*day + 2*time.Hour), EnrolledAt: ago(51 * day), HelperVersion: "0.8.4",
			Capabilities: proto.Capabilities{Hostname: "callisto", Maker: "Dell Inc.", Model: "OptiPlex 7060", OS: "linux", OSVersion: "Debian 13", Kernel: "6.12.9", Arch: "amd64",
				CPU:         proto.CPU{Model: "Intel(R) Core(TM) i5-8500 CPU @ 3.00GHz", Vendor: "GenuineIntel", Sockets: 1, Cores: 6, Threads: 6, MaxMHz: 4100, Flags: []string{"sse4_2", "avx", "avx2", "fma", "aes", "vmx"}},
				MemoryBytes: 16 * gib, SwapBytes: 2 * gib,
				Disks:     []proto.Disk{{Mount: "/", FS: "ext4", TotalBytes: 468 * gib, FreeBytes: 97 * gib}},
				GPUs:      []proto.GPU{{Vendor: "intel", Model: "Intel UHD Graphics 630", Integrated: true, Driver: "i915", APIs: map[string]string{"opengl": "4.6", "vulkan": "1.3.255"}, RenderNode: "/dev/dri/renderD128"}},
				Isolation: "container", HardLimits: false, KVM: true, KVMJobs: true, ContainerRT: "podman 4.9.3", CgroupV2: true,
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
			Isolation: "container", HardLimits: true, KVM: true, KVMJobs: true, ContainerRT: "podman 5.6.1", CgroupV2: true,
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

	s.seedClusters(ago)

	dep := func(id, project, cluster, session, commit string, st core.DeploymentState, age, dur time.Duration, errText string) {
		d := &core.Deployment{ID: id, ProjectID: project, ClusterID: cluster, SessionID: session, Commit: commit,
			State: st, Rollback: st == core.DeployRolledBack, Error: errText, StartedAt: ago(age), EndedAt: ago(age - dur)}
		s.deployments[id] = d
		s.logs["dep:"+id] = &logBuf{done: true, data: []byte(seedDeployLog(commit, s.clusters[cluster].Name, project, errText))}
		action, result := "deploy", string(st)
		if st == core.DeployRolledBack {
			action, result = "rollback", "rolled back"
		} else if st == core.DeployFailed {
			result = "failed: " + errText
			d.Outcome = "unchanged"
		}
		s.addAudit(cluster, project, session, action, commit, result, d.EndedAt)
	}
	dep("dep-orbit-staging-08", "orbit-notes", staging, "", "5c0e91ab7730", core.DeployLive, 9*day, 41*time.Second, "")
	dep("dep-orbit-staging-09", "orbit-notes", staging, "closed", "77d0b3a4c1e2", core.DeployLive, 6*day, 37*time.Second, "")
	dep("dep-orbit-prod-03", "orbit-notes", hetzer, "", "77d0b3a4c1e2", core.DeployLive, 6*day-2*h, 58*time.Second, "")
	dep("dep-orbit-staging-10", "orbit-notes", staging, "showcase-claude", "e19f4420d7aa", core.DeployFailed, 26*h, 22*time.Second,
		"web does not work on stage-1: it ended with exit code 1: migrate: no such column: revision")
	dep("dep-orbit-staging-11", "orbit-notes", staging, "", "5c0e91ab7730", core.DeployRolledBack, 26*h-3*m, 9*time.Second, "")
	dep("dep-galactus-prod-02", "galactus", hetzer, "", "3f9a2c1b88d0", core.DeployLive, 4*day, 63*time.Second, "")
	dep("dep-home-staging-01", "homelab-infra", staging, "failed", "b27710ce4f19", core.DeployFailed, 3*h+5*m, 14*time.Second,
		"build failed: error: attribute 'acme-dns01' missing\n       at /nix/store/…-source/hosts/gateway/tls.nix:14:23")
	dep("dep-orbit-prod-04", "orbit-notes", hetzer, "", "9d1b55e03c6f", core.DeployLive, 2*day, 55*time.Second, "")
	dep("dep-pt-staging-01", "pathtracer", staging, "showcase-agy", "c8e2f1a09b34", core.DeployLive, 100*m, 33*time.Second, "")
	dep("dep-home-prod-01", "homelab-infra", hetzer, "", "b27710ce4f19", core.DeployLive, 30*h, 29*time.Second, "")
	// dep-orbit-staging-12 (live, a few minutes ago) comes from the showcase.

	// One deployment is on its way. With simulation it advances from here
	// and a new one follows later; with -quiet it stays as it is.
	cur := &core.Deployment{ID: "dep-orbit-prod-05", ProjectID: "orbit-notes", ClusterID: hetzer, Commit: "a41c9e7d02b6",
		State: core.DeployPending, StartedAt: now}
	s.deployments[cur.ID] = cur
	s.logs["dep:"+cur.ID] = &logBuf{}
	steps := deploySteps(cur, s.clusters[hetzer], true)
	if s.opt.quiet {
		cur.State, cur.StartedAt = core.DeployBuilding, ago(14*time.Second)
		for _, st := range steps[:5] {
			s.logAppend("dep:"+cur.ID, st.log)
		}
	} else {
		s.advance(cur.ID, steps)
	}

	// ----------------------------------------------------------- backups
	snaps := func(project, cluster string, lastErr string, commits ...string) {
		b := &backupSet{status: core.BackupStatus{ProjectID: project, ClusterID: cluster, Configured: true, LastError: lastErr}}
		for i, c := range commits {
			at := ago(time.Duration(i)*day + 3*h + time.Duration(i*7)*m)
			if lastErr != "" {
				at = at.Add(-2 * day)
			}
			b.snapshots = append(b.snapshots, core.BackupSnapshot{ID: fmt.Sprintf("%08x", 0x5b2e9d41+uint32(i)*0x1f3a77c1+uint32(len(project))*0x9e3779b1),
				Time: at, SizeBytes: 2_480_000_000 - uint64(i)*37_500_000, Commit: c})
		}
		b.status.LastSuccess = b.snapshots[0].Time
		s.backups[project+"|"+cluster] = b
		for i, sn := range b.snapshots {
			session := ""
			if i == 2 {
				session = "showcase-claude"
			}
			if i < 4 {
				s.addAudit(cluster, project, session, "backup", "snapshot "+sn.ID, "ok", sn.Time)
			}
		}
	}
	snaps("orbit-notes", hetzer, "", "9d1b55e03c6f", "9d1b55e03c6f", "77d0b3a4c1e2", "77d0b3a4c1e2", "77d0b3a4c1e2", "77d0b3a4c1e2")
	snaps("orbit-notes", staging, "", "a41c9e7d02b6", "77d0b3a4c1e2", "77d0b3a4c1e2", "77d0b3a4c1e2", "5c0e91ab7730", "5c0e91ab7730")
	snaps("galactus", hetzer, "nothing was saved: the backup storage is still locked after waiting 2100 seconds (PID 4411 on node-2-5d0c1e7a, since 2026-12-24 03:00:12). If that is a backup or a cleanup at work, try again when it is done. If it was interrupted, its lock expires 30 minutes later and the next backup removes it; nothing has to be unlocked by hand",
		"3f9a2c1b88d0", "3f9a2c1b88d0", "3f9a2c1b88d0", "1c77e0a92b5d", "1c77e0a92b5d", "1c77e0a92b5d")

	// ------------------------------------------------------------- audit
	// Deployments and backups are in already.
	for _, a := range []struct {
		cluster, project, action, detail, result string
		age                                      time.Duration
	}{
		{hetzer, "", "create cluster", "hetzer", "created", 20 * day},
		{hetzer, "", "join", "node-1 (198.51.100.11)", "joined", 20 * day},
		{hetzer, "", "join", "node-2 (198.51.100.12)", "joined", 20 * day},
		{hetzer, "", "join", "node-3 (198.51.100.13)", "joined", 20 * day},
		{hetzer, "orbit-notes", "restore", "sync, snapshot 5b2e9d41 from " + ago(8*day).Format("2006-01-02 15:04"), "ok", 7 * day},
		{hetzer, "orbit-notes", "move", "sync from node-1 to node-3", "ok", 3 * day},
		{hetzer, "galactus", "move", "docs from node-3 to node-1", "failed: node-1 has 64 MB left, docs reserves 128 MB", 30 * h},
		{staging, "", "create cluster", "staging", "created", 10 * day},
		{staging, "", "join", "stage-1 (198.51.100.40)", "joined", 10 * day},
	} {
		s.addAudit(a.cluster, a.project, "", a.action, a.detail, a.result, ago(a.age))
	}
}

// seedDeployLog is the stored output of a deployment that ended.
func seedDeployLog(commit, cluster, project, errText string) string {
	out := fmt.Sprintf("galactus: deploying %s to %s\ngalactus: building .#web\nevaluating derivation 'git+file:///var/lib/galactus/deploy/%s#web'...\n", commit, cluster, project)
	if strings.HasPrefix(errText, "build") {
		return out + "error:\n       … while calling the 'head' builtin\n         at /nix/store/…-source/lib/attrsets.nix:1534:13\n\n       " + errText + "\ngalactus: failed\n"
	}
	out += fmt.Sprintf("this derivation will be built:\n  /nix/store/4h2m9s7d0v6c1x3z8b5n2k7q0w4r6y1f-%s-web-0.9.2.drv\nbuilding '/nix/store/4h2m9s7d0v6c1x3z8b5n2k7q0w4r6y1f-%s-web-0.9.2.drv'...\ngalactus: copying the services\ngalactus: starting web on port 20000\n", project, project)
	if errText != "" {
		return out + fmt.Sprintf("\x1b[1;31m×\x1b[0m %s-web.service\n     Active: \x1b[1;31mfailed\x1b[0m (Result: exit-code)\n    Process: ExecStart=/nix/store/…/bin/web (code=exited, status=1/FAILURE)\n\ngalactus: %s\ngalactus: the version from before keeps running\ngalactus: failed\n", project, errText)
	}
	return out + "web: GET /healthz: 200 OK after 1.1s\ngalactus: live\n"
}
