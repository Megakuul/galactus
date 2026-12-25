package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

// ------------------------------------------------------------ live session

// liveItem is one turn of the session that never stops working.
type liveItem struct {
	think, intro string
	plan         string // states of livePlan after this item started
	bash         [3]string
	edit         obj
	read         [2]string
	task         [2]string // description, prompt
	run          runSpec
	outro        string
}

var livePlan = [][2]string{
	{"Registration ceremony", "Implementing the registration ceremony"},
	{"Login ceremony and session cookie", "Implementing login and the session cookie"},
	{"Rate limits on the auth routes", "Adding rate limits to the auth routes"},
	{"Passkey management (list, remove)", "Adding passkey management"},
}

var liveItems = []liveItem{
	{
		think: "The login ceremony is next. The challenge must be bound to the browser that asked for it, otherwise a second tab can finish someone else's ceremony. A short-lived cookie holding the ceremony ID does that without server-side sessions for anonymous visitors.",
		intro: t("Next is the **login ceremony**. The plan for this item:\n\n1. §POST /auth/login/begin§ stores the challenge under a ceremony ID\n2. the ID travels in a short-lived, §HttpOnly§ cookie\n3. §POST /auth/login/finish§ looks it up, verifies and deletes it\n\n§§§go\ntype ceremony struct {\n\tdata    webauthn.SessionData\n\texpires time.Time\n}\n§§§\n\nA ceremony can be finished *once*; a replay answers §400§."),
		plan:  "cipp",
		bash:  [3]string{"go doc github.com/go-webauthn/webauthn/webauthn.WebAuthn.FinishDiscoverableLogin", "Look up the signature in the library", "package webauthn // import \"github.com/go-webauthn/webauthn/webauthn\"\n\nfunc (webauthn *WebAuthn) FinishDiscoverableLogin(handler DiscoverableUserHandler, session SessionData, response *http.Request) (credential *Credential, err error)\n    FinishDiscoverableLogin takes the response from the client and validate it\n    against the handler and stored session data.\n"},
		edit: obj{"file_path": "/work/internal/api/auth.go",
			"old_string": "func (a *auth) handleLoginFinish(w http.ResponseWriter, r *http.Request) {\n\thttpError(w, http.StatusNotImplemented, \"not implemented\")\n}",
			"new_string": "func (a *auth) handleLoginFinish(w http.ResponseWriter, r *http.Request) {\n\tc, ok := a.takeCeremony(r)\n\tif !ok {\n\t\thttpError(w, http.StatusBadRequest, \"the login expired or was already used; start again\")\n\t\treturn\n\t}\n\tcred, err := a.wa.FinishDiscoverableLogin(a.userByHandle, c.data, r)\n\tif err != nil {\n\t\thttpError(w, http.StatusUnauthorized, \"the passkey was not accepted\")\n\t\treturn\n\t}\n\ta.touch(cred.ID)\n\ta.setSessionCookie(w, r)\n\twriteJSON(w, http.StatusOK, struct{}{})\n}"},
		read: [2]string{"/work/internal/api/auth_test.go", "func TestLoginReplay(t *testing.T) {\n\th := newAuthHarness(t)\n\th.register(t, \"laptop\")\n\tbegin := h.post(t, \"/api/v1/auth/login/begin\", nil)\n\tassertion := h.authenticator.assert(t, begin)\n\tif res := h.post(t, \"/api/v1/auth/login/finish\", assertion); res.Code != 200 {\n\t\tt.Fatalf(\"first finish: %d\", res.Code)\n\t}\n\tif res := h.post(t, \"/api/v1/auth/login/finish\", assertion); res.Code != 400 {\n\t\tt.Fatalf(\"replay: got %d, want 400\", res.Code)\n\t}\n}"},
		task: [2]string{"Check cookie attributes", "List every http.SetCookie call in /work/internal and report the attributes each sets (HttpOnly, Secure, SameSite, Path, MaxAge). Flag any that is missing HttpOnly or SameSite."},
		run: runSpec{command: "galactus run --os linux -- go test -race ./internal/api/...", desc: "Run the API tests with the race detector on a node",
			argv: []string{"go", "test", "-race", "./internal/api/..."}, node: "atlas", wall: 9 * time.Second,
			output: "=== RUN   TestRegisterNeedsSetupToken\n--- PASS: TestRegisterNeedsSetupToken (0.01s)\n=== RUN   TestLoginBeginWithoutPasskey\n--- PASS: TestLoginBeginWithoutPasskey (0.00s)\n=== RUN   TestLoginReplay\n--- PASS: TestLoginReplay (0.04s)\n=== RUN   TestCookieAttributes\n--- PASS: TestCookieAttributes (0.00s)\nPASS\nok  \tgithub.com/megakuul/galactus/internal/api\t2.418s\n"},
		outro: t("The login ceremony works and a replayed assertion is refused.\n\n- §handleLoginFinish§ takes the ceremony out of the store before verifying, so it cannot be used twice\n- the session cookie is §HttpOnly§, §Secure§ and §SameSite=Strict§\n- 4 tests pass with §-race§ on §atlas§\n\nNext item: **rate limits on the auth routes**."),
	},
	{
		think: "Rate limiting: the auth routes are the only ones reachable without a login, so they are what an attacker can hammer. A token bucket per client IP is enough; behind the reverse proxy the IP comes from X-Forwarded-For only if the proxy is trusted. Keep the limiter in memory, it does not need to survive a restart.",
		intro: t("Now the **rate limits**. Only the §/auth/*§ routes are reachable without a login, so they get a token bucket per client address:\n\n- 10 requests per minute, burst 5\n- §429§ with a §Retry-After§ header\n- the bucket map is swept every minute so it cannot grow without bound\n\n§§§go\ntype limiter struct {\n\tmu      sync.Mutex\n\tbuckets map[netip.Addr]*bucket\n\trate    float64 // tokens per second\n\tburst   float64\n}\n§§§"),
		plan:  "ccip",
		bash:  [3]string{"rg -n 'X-Forwarded-For|RemoteAddr' internal/", "Where is the client address read today", "internal/api/server.go:142:\t\tlog.Printf(\"%s %s %s\", r.RemoteAddr, r.Method, r.URL.Path)\ninternal/config/config.go:61:\t// TrustProxy makes the server read the client address from X-Forwarded-For.\n"},
		edit: obj{"file_path": "/work/internal/api/ratelimit.go",
			"old_string": "func (l *limiter) allow(addr netip.Addr) bool {\n\treturn true\n}",
			"new_string": "// allow takes one token from the bucket of addr. It reports how long to\n// wait when the bucket is empty.\nfunc (l *limiter) allow(addr netip.Addr, now time.Time) (bool, time.Duration) {\n\tl.mu.Lock()\n\tdefer l.mu.Unlock()\n\tb := l.buckets[addr]\n\tif b == nil {\n\t\tb = &bucket{tokens: l.burst, seen: now}\n\t\tl.buckets[addr] = b\n\t}\n\tb.tokens = min(l.burst, b.tokens+now.Sub(b.seen).Seconds()*l.rate)\n\tb.seen = now\n\tif b.tokens < 1 {\n\t\treturn false, time.Duration((1 - b.tokens) / l.rate * float64(time.Second))\n\t}\n\tb.tokens--\n\treturn true, 0\n}"},
		read: [2]string{"/work/internal/config/config.go", "\t// TrustProxy makes the server read the client address from X-Forwarded-For.\n\t// Set it only when a reverse proxy that overwrites the header is in front.\n\tTrustProxy bool `toml:\"trust_proxy\"`\n\n\t// PublicURL is the origin the UI is served on; the WebAuthn relying\n\t// party ID is its host.\n\tPublicURL string `toml:\"public_url\"`"},
		task: [2]string{"Find unauthenticated routes", "List every route in /work/internal/api/routes.go that is registered on the mux without the login middleware. Report method, path and handler name."},
		run: runSpec{command: "galactus run --os linux -- go test -race -run 'RateLimit|Auth' ./internal/api/...", desc: "Run the auth and rate limit tests on a node",
			argv: []string{"go", "test", "-race", "-run", "RateLimit|Auth", "./internal/api/..."}, node: "atlas", wall: 8 * time.Second, exit: 1,
			output: "=== RUN   TestRateLimitBurst\n--- PASS: TestRateLimitBurst (0.00s)\n=== RUN   TestRateLimitRefill\n    ratelimit_test.go:44: after 6s: allowed = false, want true\n--- FAIL: TestRateLimitRefill (0.00s)\n=== RUN   TestRateLimitRetryAfter\n--- PASS: TestRateLimitRetryAfter (0.00s)\nFAIL\nFAIL\tgithub.com/megakuul/galactus/internal/api\t1.932s\nFAIL\n"},
		outro: t("The limiter is in, but **one test fails**: §TestRateLimitRefill§ expects a token after 6 s and gets none.\n\n> rate is configured per *minute* and I divide by 60 twice.\n\nThat is a one-line fix in §newLimiter§; I'll do it with the next item, where the limiter is wired into the routes anyway.\n\n| test | result |\n|---|---|\n| burst | pass |\n| refill | **fail** |\n| Retry-After | pass |"),
	},
	{
		think: "Passkey management. Listing is trivial; removal needs one rule: the last passkey cannot be removed, or the owner locks themselves out and has to use the setup token again. Return 409 for that. Also record last_used_at on login, the UI shows it.",
		intro: t("Last item: **passkey management**.\n\n- §GET /auth/passkeys§ lists them with §created_at§ and §last_used_at§\n- §DELETE /auth/passkeys/{id}§ removes one, but never the last: that answers §409§\n\n§§§go\nif len(keys) == 1 {\n\treturn fmt.Errorf(\"%w: this is the last passkey\", core.ErrConflict)\n}\n§§§\n\nWhile I am there I fix the refill rate from the previous item."),
		plan:  "ccci",
		bash:  [3]string{"go test -run TestRateLimitRefill ./internal/api/ 2>&1 | tail -n 5", "Confirm the failing test before fixing it", "    ratelimit_test.go:44: after 6s: allowed = false, want true\n--- FAIL: TestRateLimitRefill (0.00s)\nFAIL\nFAIL\tgithub.com/megakuul/galactus/internal/api\t0.412s\nFAIL\n"},
		edit: obj{"file_path": "/work/internal/api/ratelimit.go",
			"old_string": "\treturn &limiter{buckets: map[netip.Addr]*bucket{}, rate: float64(perMinute) / 60 / 60, burst: float64(burst)}",
			"new_string": "\treturn &limiter{buckets: map[netip.Addr]*bucket{}, rate: float64(perMinute) / 60, burst: float64(burst)}"},
		read: [2]string{"/work/internal/api/auth.go", "// passkey is what the UI shows of a credential. The public key stays in the\n// store.\ntype passkey struct {\n\tID         string    `json:\"id\"`\n\tName       string    `json:\"name\"`\n\tCreatedAt  time.Time `json:\"created_at\"`\n\tLastUsedAt time.Time `json:\"last_used_at\"`\n}"},
		task: [2]string{"Check the docs against the routes", "Compare the Auth sections of /work/docs/API.md with the routes registered in /work/internal/api/routes.go. Report routes that are documented but missing, or implemented but undocumented."},
		run: runSpec{command: "galactus run --os linux -- go test -race ./internal/api/...", desc: "Run all API tests on a node",
			argv: []string{"go", "test", "-race", "./internal/api/..."}, node: "atlas", wall: 10 * time.Second,
			output: "=== RUN   TestRateLimitRefill\n--- PASS: TestRateLimitRefill (0.00s)\n=== RUN   TestPasskeyList\n--- PASS: TestPasskeyList (0.01s)\n=== RUN   TestPasskeyRemoveLast\n--- PASS: TestPasskeyRemoveLast (0.01s)\n=== RUN   TestPasskeyRemove\n--- PASS: TestPasskeyRemove (0.02s)\nPASS\nok  \tgithub.com/megakuul/galactus/internal/api\t2.730s\n"},
		outro: t("All four items of the plan are done.\n\n1. registration and login ceremonies, single use\n2. session cookie: §HttpOnly§, §Secure§, §SameSite=Strict§\n3. rate limits on §/auth/*§ (the refill bug is fixed)\n4. passkeys can be listed and removed, except the last one\n\nThe whole package passes with §-race§. I'll go over the plan again from the top and tighten what is left."),
	},
}

// liveScript is turn n of the live session, in the order a real turn has.
func (s *server) liveScript(n int) *script {
	s.gen++
	it := liveItems[n%len(liveItems)]
	b := newScript(core.AgentClaude, fmt.Sprintf("live-%d", s.gen))
	b.Wait(800 * time.Millisecond).Think(it.think)
	b.Wait(300 * time.Millisecond).Say(it.intro)
	b.Call("TodoWrite", todos(it.plan, livePlan...), todoResult)
	id := b.Shell(it.bash[0], it.bash[1])
	b.Wait(time.Duration(3000+s.rng.IntN(3000))*time.Millisecond).Result(id, it.bash[2])
	b.Call("Edit", it.edit, "The file "+it.edit["file_path"].(string)+" has been updated.")
	b.Call("Read", obj{"file_path": it.read[0], "offset": 40 + n%7*10, "limit": 14}, numbered(40+n%7*10, it.read[1]))
	task := b.Use("Task", obj{"description": it.task[0], "prompt": it.task[1], "subagent_type": "Explore"})
	b.Sub(task, func() {
		b.Wait(1200 * time.Millisecond).Say("I'll search the package first.")
		g := b.Use("Grep", obj{"pattern": "http\\.SetCookie|HandleFunc\\(", "path": "/work/internal", "glob": "*.go", "output_mode": "content", "-n": true})
		b.Wait(1800*time.Millisecond).Result(g, "/work/internal/api/auth.go:212:\thttp.SetCookie(w, &http.Cookie{\n/work/internal/api/auth.go:231:\thttp.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: \"\", Path: \"/\", MaxAge: -1})\n/work/internal/api/routes.go:21:\tam.HandleFunc(\"GET \"+apiPrefix+\"/auth/state\", s.auth.handleState)\n/work/internal/api/routes.go:22:\tam.HandleFunc(\"POST \"+apiPrefix+\"/auth/register/begin\", s.auth.handleRegisterBegin)")
		r := b.Use("Read", obj{"file_path": "/work/internal/api/auth.go", "offset": 208, "limit": 10})
		b.Wait(1500*time.Millisecond).Result(r, claudeText(numbered(208, "func (a *auth) setSessionCookie(w http.ResponseWriter, r *http.Request) {\n\ttoken := a.newSession()\n\t// Strict: the cookie is never sent on a request another site started.\n\thttp.SetCookie(w, &http.Cookie{\n\t\tName: sessionCookie, Value: token, Path: \"/\",\n\t\tHttpOnly: true, Secure: a.secure, SameSite: http.SameSiteStrictMode,\n\t\tMaxAge: int(sessionTTL.Seconds()),\n\t})\n}")))
		sh := b.Shell("rg -c 'HandleFunc' internal/api/routes.go", "Count the routes")
		b.Wait(1300*time.Millisecond).Result(sh, "64")
	})
	b.Wait(2*time.Second).Result(task, claudeText("Looked at "+it.task[0]+": nothing to flag. Both `http.SetCookie` calls set HttpOnly and SameSite=Strict (`internal/api/auth.go:212`, `:231`), and the six `/auth/*` routes are the only ones registered without the login middleware (`internal/api/routes.go:21-26`)."))
	b.Run(it.run)
	b.Wait(700 * time.Millisecond).Say(it.outro)
	b.Usage(claudeRateUsage(0.37+float64(s.gen%20)/100, 0.42, time.Now().Add(3*time.Hour)))
	b.Usage(claudeResultUsage(61000+s.rng.IntN(20000), 9, 0.21+float64(s.rng.IntN(30))/100, 5200+s.rng.IntN(900), 1400+s.rng.IntN(500)))
	return b
}

// liveHistory is what the live session did before the server started. It
// ends inside a turn; the first live script continues it.
func liveHistory() *script {
	b := newScript(core.AgentClaude, "live-history")
	b.Turn("Implement passkey login as docs/API.md describes it: registration with the setup token, login, logout, and the session cookie. Use go-webauthn. Work through it item by item and run the tests on a node after each.")
	b.Raw(obj{"type": "system", "subtype": "init", "session_id": "0c9d4a1e-51f2-4f0e-a7d0-93b1f7b6a2de", "cwd": "/work", "model": "claude-sonnet-4-7"})
	b.Think("Read the contract first, then check what the config offers for the public URL: the relying party ID must be derived from it.")
	b.Say(t("I'll read the API contract and the config, then start with the **registration ceremony**."))
	b.Call("Read", obj{"file_path": "/work/docs/API.md", "limit": 24}, numbered(1, "# Galactus: HTTP API\n\nContract between `internal/api` (server) and `internal/web` (browser UI).\nJSON types are the Go structs in `internal/core` and `internal/proto` with\ntheir JSON tags. Errors are `{\"error\": \"message\"}` with a fitting status code.\n\nAll paths below are under `/api/v1` and need a login cookie, except `/auth/*`.\n\n## Auth (passkeys)\n\n| Method | Path | Body -> Response |\n|---|---|---|\n| GET | `/auth/state` | -> `{\"setup_needed\": bool, \"logged_in\": bool}` |\n| POST | `/auth/register/begin` | `{\"setup_token\": \"...\"}` -> WebAuthn creation options |"))
	b.Call("TodoWrite", todos("ippp", livePlan...), todoResult)
	b.ShFail("go get github.com/go-webauthn/webauthn@v0.18.2", "Add the WebAuthn library", "go: github.com/go-webauthn/webauthn@v0.18.2: Get \"https://proxy.golang.org/github.com/go-webauthn/webauthn/@v/v0.18.2.mod\": dial tcp: lookup proxy.golang.org: no such host\n\nExit status 1")
	b.Say(t("The sandbox has no route to the module proxy. The library is already in the Nix devShell's vendor set, so I'll build through §nix develop§ instead."))
	b.Sh("nix develop -c go build ./internal/api/", "Build inside the devShell", "")
	b.Call("Write", obj{"file_path": "/work/internal/api/auth.go", "content": "package api\n\nimport (\n\t\"net/http\"\n\n\t\"github.com/go-webauthn/webauthn/webauthn\"\n)\n\n// auth serves the passkey ceremonies. Passkeys are the only login: there\n// is no password to fall back to.\ntype auth struct {\n\twa     *webauthn.WebAuthn\n\tsecure bool\n}\n\nfunc (a *auth) handleLoginFinish(w http.ResponseWriter, r *http.Request) {\n\thttpError(w, http.StatusNotImplemented, \"not implemented\")\n}\n"},
		"File created successfully at: /work/internal/api/auth.go")
	b.Say("Registration is in place and tested. Continuing with the next item of the plan.")
	b.Usage(claudeResultUsage(88000, 11, 0.3312, 7430, 2090))
	b.State(core.SessionIdle, "")
	b.Wait(40 * time.Second).Turn("Continue with the next item.")
	return b
}

// ---------------------------------------------------------- other sessions

func waitingScript() *script {
	b := newScript(core.AgentClaude, "waiting")
	b.Turn("Searching notes is a substring match on the title. I want real full-text search over title and body, with highlighting of the hits.")
	b.Think("Options: SQLite FTS5 (already there, no new service), an external engine like Meilisearch (better ranking and typo tolerance, but a second process), or moving to Postgres. The project's decisions say single binary, so FTS5 is the natural fit, but the user asked for \"real\" search; typo tolerance may matter to them. Ask rather than guess.")
	b.Say(t("I'll check what the database offers before proposing anything."))
	b.Sh("sqlite3 :memory: \"select sqlite_version(); pragma compile_options;\" | grep -iE '^3|fts'", "Does the bundled SQLite have FTS5", "3.50.4\nENABLE_FTS3\nENABLE_FTS3_PARENTHESIS\nENABLE_FTS5\n")
	b.Call("Grep", obj{"pattern": "LIKE \\?", "path": "/work/internal/store", "output_mode": "content", "-n": true}, "/work/internal/store/notes.go:88:\t\t`SELECT id, title FROM notes WHERE owner = ? AND title LIKE ? ORDER BY updated_at DESC`, owner, \"%\"+q+\"%\")")
	b.Say(t("FTS5 is compiled in, so search can stay inside the single binary. It ranks with BM25 and can highlight hits (§snippet()§), but it has **no typo tolerance**: §grocries§ will not find *Groceries*.\n\nThat is a product decision, so I am asking."))
	ask := b.Shell(`galactus ask --option "SQLite FTS5" --option "Meilisearch" --option "Postgres tsvector" "Which search backend should Orbit Notes use?"`, "Ask the user which search backend to build on")
	b.Hook(func(s *server, sid string, at time.Time) {
		s.questions["q-search"] = &core.Question{ID: "q-search", ProjectID: "orbit-notes", SessionID: sid,
			Text: "Which search backend should Orbit Notes use?", Options: []string{"SQLite FTS5", "Meilisearch", "Postgres tsvector"},
			OptionNotes: []string{"no second service, no typo tolerance", "best results, one more service to run", "needs a move to Postgres"}, Recommended: "SQLite FTS5", AskedAt: at.UTC()}
		s.askTool["q-search"] = ask
	})
	b.State(core.SessionWaiting, "the agent asked a question and waits for the answer")
	return b
}

func limitedScript(until time.Time) *script {
	b := newScript(core.AgentClaude, "limited")
	b.Turn("The À-trous denoiser runs on the CPU and takes 180 ms per frame at 1080p. Port it to a compute shader; it has to give the same image.")
	b.Think("Five wavelet iterations with edge-stopping on normal, depth and luminance. Each iteration reads the previous one: ping-pong between two images. Check the CPU implementation for the exact weights first.")
	b.Call("Read", obj{"file_path": "/work/src/denoise/atrous.cpp", "offset": 30, "limit": 16}, numbered(30, "// One À-trous iteration with a 5x5 B3 spline kernel, holes of `step`.\nvoid atrous_pass(const Film& in, Film& out, const GBuffer& g, int step, const Params& p) {\n  static const float kernel[5] = {1 / 16.f, 1 / 4.f, 3 / 8.f, 1 / 4.f, 1 / 16.f};\n  parallel_for(in.height(), [&](int y) {\n    for (int x = 0; x < in.width(); ++x) {\n      vec3 sum{0};\n      float wsum = 0;"))
	b.Call("Write", obj{"file_path": "/work/shaders/atrous.comp", "content": "#version 460\nlayout(local_size_x = 8, local_size_y = 8) in;\n\nlayout(set = 0, binding = 0) uniform sampler2D u_color;\nlayout(set = 0, binding = 1) uniform sampler2D u_normal_depth;\nlayout(set = 0, binding = 2, rgba16f) uniform writeonly image2D u_out;\n\nlayout(push_constant) uniform Params {\n  int step;\n  float sigma_l, sigma_n, sigma_z;\n} pc;\n\nconst float kernel[5] = float[](1.0 / 16.0, 1.0 / 4.0, 3.0 / 8.0, 1.0 / 4.0, 1.0 / 16.0);\n\nvoid main() {\n  ivec2 p = ivec2(gl_GlobalInvocationID.xy);\n  // ...\n}\n"},
		"File created successfully at: /work/shaders/atrous.comp")
	b.Sh("glslc shaders/atrous.comp -o build/spv/atrous.comp.spv && spirv-val build/spv/atrous.comp.spv && echo ok", "Compile and validate the shader", "ok\n")
	b.Usage(obj{"status": "rejected", "resetsAt": until.Unix(), "rateLimitType": "five_hour", "overageStatus": "rejected", "overageDisabledReason": "org_level_disabled", "isUsingOverage": false,
		"unifiedWindows": obj{"five_hour": obj{"utilization": 1, "resetsAt": until.Unix(), "status": "rejected"},
			"seven_day": obj{"utilization": 0.77, "resetsAt": until.Add(100 * time.Hour).Unix(), "status": "allowed"}}})
	msg := "You've hit your 5-hour limit · resets " + until.Local().Format("3:04pm") + " (" + until.Local().Location().String() + ")"
	b.Err(msg)
	b.Usage(obj{"duration_ms": 310, "num_turns": 1, "total_cost_usd": 0, "usage": obj{"input_tokens": 0, "output_tokens": 0}})
	b.add(core.EventState, obj{"state": "limited", "detail": msg, "until": until.UTC().Format(time.RFC3339)})
	return b
}

func failedScript() *script {
	b := newScript(core.AgentCodex, "failed")
	b.Turn("The wildcard certificate for *.home.example.org expires in 9 days and I renew it by hand. Automate it with ACME DNS-01 against the deSEC API, on the gateway host.")
	b.Raw(obj{"type": "thread.started", "thread_id": "01a2b1f0-7e16-7c11-9f3d-11c80a09cb42"})
	b.Think("**Looking at the current TLS setup**")
	b.n++
	b.Sh("sed -n '1,30p' hosts/gateway/tls.nix", "", "{ config, ... }:\n{\n  # Renewed by hand: certbot certonly --manual --preferred-challenges dns\n  services.nginx.virtualHosts.\"*.home.example.org\" = {\n    sslCertificate = \"/var/lib/tls/home.crt\";\n    sslCertificateKey = \"/var/lib/tls/home.key\";\n  };\n}\n")
	fc := b.Use("file_change", obj{"changes": []obj{{"path": "/work/hosts/gateway/tls.nix", "kind": "update"}, {"path": "/work/secrets/desec-token.age", "kind": "add"}}})
	b.Result(fc, "completed")
	b.ShFail("nix eval .#nixosConfigurations.gateway.config.security.acme.certs --apply builtins.attrNames", "", "error:\n       … while evaluating the option `security.acme.certs.\"home.example.org\".dnsProvider'\n\n       error: attribute 'acme-dns01' missing\n       at /nix/store/x1c…-source/hosts/gateway/tls.nix:14:23:\n           13|       dnsProvider = \"desec\";\n           14|       credentialFiles = config.age.secrets.acme-dns01.path;\n             |                       ^\n")
	b.Err("Reconnecting... 2/5 (unexpected status 401 Unauthorized: Missing bearer or basic authentication in header, url: wss://api.openai.com/v1/responses, cf-ray: 9a1b2c3d4e5f-ZRH)")
	b.Warn("Falling back from WebSockets to HTTPS transport. unexpected status 401 Unauthorized: Missing bearer or basic authentication in header")
	b.Err("unexpected status 401 Unauthorized: Missing bearer or basic authentication in header, url: https://api.openai.com/v1/responses, cf-ray: 9a1b2c3d4e60-ZRH, request id: req_abc")
	b.State(core.SessionFailed, "unexpected status 401 Unauthorized: Missing bearer or basic authentication in header, url: https://api.openai.com/v1/responses, cf-ray: 9a1b2c3d4e60-ZRH, request id: req_abc")
	return b
}

// queuedScript is a running Claude turn. The first return value's steps up
// to the second are history: they end with a Bash command that has not
// returned and the two messages the user sent meanwhile, which wait in the
// queue (third return value). The rest is played when the server starts.
func queuedScript(now time.Time) (*script, int, []queued) {
	b := newScript(core.AgentClaude, "queued")
	plan := [][2]string{
		{"Device selection with VK_KHR_ray_query", "Selecting a device with ray query support"},
		{"Build BLAS and TLAS from the scene", "Building the acceleration structures"},
		{"Trace primary rays in a compute shader", "Tracing primary rays"},
		{"Compare against the CPU backend", "Comparing against the CPU backend"},
	}
	b.Turn("Add a second backend that traces with Vulkan ray queries instead of our own BVH. Same scenes, same output, selectable with --backend vk. Start with primary rays only.")
	b.Think("The device needs VK_KHR_acceleration_structure and VK_KHR_ray_query. Build one BLAS per mesh, one TLAS for the scene, then a compute shader with rayQueryEXT for the primary rays.")
	b.Call("TodoWrite", todos("ippp", plan...), todoResult)
	b.Sh("galactus nodes --json | jq -r '.[] | select(.online) | [.name, (.capabilities.gpus[0].model // \"-\"), (.capabilities.gpus[0].apis.vulkan // \"-\")] | @tsv'", "Which nodes have Vulkan",
		"atlas\tNVIDIA GeForce RTX 4090\t1.3.296\neuropa\tApple M4 Pro GPU (20 cores)\t-\nio-win\t-\t-\ntitan\t-\t-\n")
	b.Call("Write", obj{"file_path": "/work/src/vk/ray_query.cpp", "content": "#include \"vk/ray_query.hpp\"\n\n#include <volk.h>\n\nnamespace pt::vk {\n\n// The extensions the backend cannot work without. Device selection skips\n// GPUs that lack any of them instead of failing later.\nstatic constexpr const char* kRequired[] = {\n    VK_KHR_ACCELERATION_STRUCTURE_EXTENSION_NAME,\n    VK_KHR_RAY_QUERY_EXTENSION_NAME,\n    VK_KHR_DEFERRED_HOST_OPERATIONS_EXTENSION_NAME,\n};\n\n}  // namespace pt::vk\n"},
		"File created successfully at: /work/src/vk/ray_query.cpp")
	b.Call("Edit", obj{"file_path": "/work/CMakeLists.txt", "old_string": "  src/vk/device.cpp\n  src/vk/swapchain.cpp", "new_string": "  src/vk/device.cpp\n  src/vk/ray_query.cpp\n  src/vk/swapchain.cpp"}, "The file /work/CMakeLists.txt has been updated.")
	b.Call("TodoWrite", todos("cipp", plan...), todoResult)
	b.Say(t("Device selection is done: the backend picks the first GPU with §VK_KHR_ray_query§ and says which extension a skipped GPU lacks. Building now on §atlas§; the full build takes a few minutes."))
	build := b.Shell("galactus logs job-pt-build -f", "Follow the build on atlas")
	// What the user typed while the build ran. The session manager records
	// each as a state event; the UI rebuilds the queue from them.
	waiting := []queued{
		{ID: "queue-1", Time: now.Add(-3 * time.Minute), Text: "When the build is through, also run the validation layers once with VK_LAYER_KHRONOS_validation and tell me if anything is reported."},
		{ID: "queue-2", Time: now.Add(-70 * time.Second), Text: "And don't touch the CPU backend, Mara is working on it."},
	}
	b.Wait(25*time.Second).Note(core.SessionRunning, "message queued; it is delivered when the current turn ends", obj{"queued": waiting[0]})
	b.Wait(110*time.Second).Note(core.SessionRunning, "message queued behind 1 others; it is delivered when the current turn ends", obj{"queued": waiting[1]})
	b.Pause(70*time.Second, nil)
	split := len(b.steps)
	b.Wait(70*time.Second).Result(build, "[ 97%] Building CXX object CMakeFiles/pathtracer.dir/src/vk/ray_query.cpp.o\n[ 98%] Building CXX object CMakeFiles/pathtracer.dir/src/film/tonemap.cpp.o\n[100%] Linking CXX executable pathtracer\n[100%] Built target pathtracer\n")
	b.Hook(func(s *server, _ string, at time.Time) {
		s.logAppend("job-pt-build", "[100%] Linking CXX executable pathtracer\n[100%] Built target pathtracer\n")
		s.endJob("job-pt-build", core.JobDone, &proto.JobExit{CPUSeconds: 1890, PeakMemoryBytes: 6 << 30}, at)
	})
	b.Say(t("The build is through. Next: the acceleration structures (§BLAS§ per mesh, one §TLAS§)."))
	b.Call("TodoWrite", todos("ccip", plan...), todoResult)
	b.Usage(claudeResultUsage(402000, 17, 0.9120, 12110, 3980))
	return b, split, waiting
}

// codexLoopScript is turn n of the Codex session that keeps working.
func (s *server) codexLoopScript(n int) *script {
	s.gen++
	b := newScript(core.AgentCodex, fmt.Sprintf("codex-loop-%d", s.gen))
	hosts := []string{"monitor", "gateway", "nas"}
	host := hosts[n%len(hosts)]
	b.Think("**Migrating " + host + "**\n\nReplace the Prometheus scrape config of this host with vmagent, keep the job names so the Grafana dashboards keep working.")
	b.n++
	todoID := b.nextID("todo_list")
	item := func(done int) obj {
		items := []obj{}
		for i, h := range hosts {
			items = append(items, obj{"text": "Move " + h + " to vmagent", "completed": i < done})
		}
		return obj{"id": todoID, "type": "todo_list", "items": items}
	}
	b.UseID(todoID, "todo_list", item(n%len(hosts)))
	id := b.Shell("rg -n 'scrape_configs|job_name' hosts/"+host+"/", "")
	b.Wait(2*time.Second).Result(id, "hosts/"+host+"/monitoring.nix:12:    scrapeConfigs = [\nhosts/"+host+"/monitoring.nix:14:        job_name = \"node\";\nhosts/"+host+"/monitoring.nix:21:        job_name = \"nginx\";\n")
	fc := b.Use("file_change", obj{"changes": []obj{{"path": "/work/hosts/" + host + "/monitoring.nix", "kind": "update"}, {"path": "/work/modules/vmagent.nix", "kind": "update"}}})
	b.Wait(2500*time.Millisecond).Result(fc, "completed")
	b.Run(runSpec{command: "galactus run --on titan -- nix build .#nixosConfigurations." + host + ".config.system.build.toplevel --dry-run",
		argv: []string{"nix", "build", ".#nixosConfigurations." + host + ".config.system.build.toplevel", "--dry-run"}, node: "titan", wall: 7 * time.Second,
		output: "evaluating derivation 'git+file:///work#nixosConfigurations." + host + ".config.system.build.toplevel'...\nthese 3 derivations will be built:\n  /nix/store/2k9…-vmagent.yml.drv\n  /nix/store/8d1…-unit-vmagent.service.drv\n  /nix/store/q4z…-nixos-system-" + host + "-26.11.drv\n"})
	b.UseID(todoID, "todo_list", item(n%len(hosts)+1))
	b.Result(todoID, item(n%len(hosts)+1))
	b.Say("`" + host + "` now scrapes with vmagent and remote-writes to VictoriaMetrics. The job names are unchanged (`node`, `nginx`), so the dashboards need no edit.\n\nThe dry-run build on `titan` evaluates. Next host follows.")
	b.Usage(obj{"input_tokens": 41200 + n*311, "cached_input_tokens": 38912, "cache_write_input_tokens": 0, "output_tokens": 902, "reasoning_output_tokens": 256})
	return b
}

func codexHistory() *script {
	b := newScript(core.AgentCodex, "codex-history")
	b.Turn("Prometheus on the monitor host eats 6 GB of RAM. Move the monitoring stack to VictoriaMetrics, host by host, without losing the dashboards.")
	b.Raw(obj{"type": "thread.started", "thread_id": "01a2c7d3-9b20-7aa4-8e51-6f0b2d9c1e77"})
	b.Think("**Taking stock**\n\nThree hosts scrape: monitor, gateway, nas. Grafana reads from Prometheus on monitor. VictoriaMetrics speaks the Prometheus query API, so the data source only needs a new URL.")
	b.n++
	b.Sh("ls hosts/ modules/ && rg -l prometheus", "", "hosts/:\ngateway\nmonitor\nnas\n\nmodules/:\nbackup.nix\ngrafana.nix\nprometheus.nix\n\nhosts/gateway/monitoring.nix\nhosts/monitor/monitoring.nix\nhosts/nas/monitoring.nix\nmodules/grafana.nix\nmodules/prometheus.nix\n")
	ws := b.nextID("web_search")
	wsItem := obj{"id": ws, "type": "web_search", "query": "nixos services.victoriametrics vmagent remoteWrite module options", "action": obj{"type": "search"}}
	b.UseID(ws, "web_search", wsItem)
	b.Result(ws, wsItem)
	fc := b.Use("file_change", obj{"changes": []obj{{"path": "/work/modules/victoriametrics.nix", "kind": "add"}, {"path": "/work/modules/vmagent.nix", "kind": "add"}, {"path": "/work/modules/grafana.nix", "kind": "update"}}})
	b.Result(fc, "completed")
	b.Say("The modules are written: `modules/victoriametrics.nix` (single node, retention still to decide, I asked in the inbox) and `modules/vmagent.nix`. Grafana's data source points at VictoriaMetrics.\n\nNow the hosts, one at a time.")
	b.Usage(obj{"input_tokens": 61240, "cached_input_tokens": 52224, "cache_write_input_tokens": 0, "output_tokens": 1840, "reasoning_output_tokens": 512})
	b.State(core.SessionIdle, "")
	b.Wait(30 * time.Second).Turn("Continue with the next item.")
	return b
}

func handoffOldScript() *script {
	b := newScript(core.AgentClaude, "handoff-old")
	b.Turn("Nodes should enrol with a one-time token and then authenticate with a client certificate. Design and implement the enrolment.")
	b.Think("The token must also pin the control plane: a node that enrols against an impostor would hand over a CSR and then trust the impostor's CA. Put the CA fingerprint into the token.")
	b.Say(t("Plan: the token is §<secret>.<fingerprint of the CA>§. The helper checks the server's chain against the fingerprint *before* it sends anything, then posts a CSR and gets its certificate."))
	b.Call("Write", obj{"file_path": "/work/internal/nodes/enrol.go", "content": "package nodes\n\n// Enrol signs the node's CSR after checking the one-time token.\nfunc (s *Service) Enrol(ctx context.Context, req proto.EnrolRequest) (proto.EnrolResponse, error) {\n\tsecret, _, ok := strings.Cut(req.Token, \".\")\n\tif !ok || !s.tokens.take(secret) {\n\t\treturn proto.EnrolResponse{}, errBadToken\n\t}\n\t// ...\n}\n"}, "File created successfully at: /work/internal/nodes/enrol.go")
	b.Sh("go test ./internal/nodes/ -run Enrol", "Run the enrolment tests", "ok  \tgithub.com/megakuul/galactus/internal/nodes\t0.611s\n")
	b.Say("Enrolment works end to end in the tests. The helper side (`galactus-node enrol`) is next.")
	b.Usage(claudeRateUsage(0.96, 0.71, time.Now().Add(-20*time.Hour)))
	b.Usage(claudeResultUsage(512000, 23, 1.4410, 18220, 6240))
	b.State(core.SessionIdle, "")
	b.Wait(25 * time.Minute)
	b.Synthetic("This session is being handed off to another account. Update docs/STATUS.md and docs/DECISIONS.md so that a new session can continue from them alone, then stop.")
	b.State(core.SessionRunning, "")
	b.Call("Edit", obj{"file_path": "/work/docs/STATUS.md", "old_string": "- [ ] node enrolment", "new_string": "- [x] node enrolment: control plane side (`internal/nodes/enrol.go`), tested\n- [ ] node enrolment: helper side (`galactus-node enrol`), not started"},
		"The file /work/docs/STATUS.md has been updated.")
	b.Say(t("The memory files are up to date for the handoff:\n\n- §docs/STATUS.md§: the control plane side of enrolment is done and tested; the helper side is not started\n- §docs/DECISIONS.md§: **D14**, the enrol token carries the CA fingerprint so a node cannot be tricked into trusting another server\n\nThe work continues in a new session on **ChatGPT Pro**, on the same branch."))
	b.State(core.SessionClosed, "handed off to ChatGPT Pro")
	return b
}

func handoffNewScript() *script {
	b := newScript(core.AgentCodex, "handoff-new")
	b.Note(core.SessionIdle, "continues session handoff-old (claude) after a handoff, on the same branch and working tree. ", obj{"handoff_from": "handoff-old"})
	b.Turn("You continue the work of an earlier session on this branch. Read docs/IDEA.md, docs/REQUIREMENTS.md, docs/STATUS.md and docs/DECISIONS.md, then say what you understand and what you will do next.")
	b.Think("**Rebuilding context from the memory files**")
	b.n++
	b.Sh("cat docs/STATUS.md | sed -n '1,40p'", "", "# Status\n\n**Phase:** M3 first node.\n\n- [x] node enrolment: control plane side (`internal/nodes/enrol.go`), tested\n- [ ] node enrolment: helper side (`galactus-node enrol`), not started\n- [ ] job protocol over the node WebSocket\n")
	b.Sh("git log --oneline -5 && git status --short", "", "8a1f0c2 nodes: enrol with a one-time token\n51d77be nodes: CA and token store\n0f3e9aa docs: D14 enrol token carries the CA fingerprint\n")
	b.Say("I have the context:\n\n- The control plane signs a node's CSR after checking a one-time token (`internal/nodes/enrol.go`), tested.\n- **D14**: the token is `<secret>.<CA fingerprint>`; the helper must verify the server against the fingerprint before sending the CSR.\n- Open: the helper side, `galactus-node enrol`.\n\nI'll implement the helper side next, starting with the fingerprint check.")
	fc := b.Use("file_change", obj{"changes": []obj{{"path": "/work/cmd/galactus-node/enrol.go", "kind": "add"}, {"path": "/work/cmd/galactus-node/main.go", "kind": "update"}}})
	b.Result(fc, "completed")
	b.Sh("go test ./cmd/galactus-node/", "", "ok  \tgithub.com/megakuul/galactus/cmd/galactus-node\t0.894s\n")
	pr := b.Shell(`galactus pr --title "Node enrolment over mTLS" --body "One-time token with the CA fingerprint; the helper verifies the server before sending its CSR."`, "")
	b.Result(pr, "https://github.com/megakuul/galactus/pull/128\n")
	b.Say("The helper side is done and the pull request is open: https://github.com/megakuul/galactus/pull/128")
	b.Usage(obj{"input_tokens": 92110, "cached_input_tokens": 80384, "cache_write_input_tokens": 0, "output_tokens": 2210, "reasoning_output_tokens": 640})
	b.State(core.SessionIdle, "")
	return b
}

func closedScript() *script {
	b := newScript(core.AgentClaude, "closed")
	b.Turn("A notes app I actually control. Go backend, plain TypeScript frontend, SQLite. Start with the scaffold and a CI build.")
	b.Say("I'll set up the module, a minimal server, the Vite frontend and a CI workflow.")
	b.Sh("go mod init orbit/notes && mkdir -p cmd/notesd internal/store web/src", "Create the layout", "go: creating new go.mod: module orbit/notes\n")
	b.Call("Write", obj{"file_path": "/work/cmd/notesd/main.go", "content": "package main\n\nimport (\n\t\"log\"\n\t\"net/http\"\n)\n\nfunc main() {\n\tlog.Fatal(http.ListenAndServe(\"127.0.0.1:8080\", routes()))\n}\n"}, "File created successfully at: /work/cmd/notesd/main.go")
	b.Sh("go build ./... && (cd web && npm create vite@latest . -- --template vanilla-ts >/dev/null && npm install --silent && npm run build)", "Build both halves",
		"\n> orbit-notes-web@0.0.0 build\n> tsc && vite build\n\nvite v7.3.1 building for production...\n✓ 7 modules transformed.\ndist/index.html                0.46 kB │ gzip: 0.30 kB\ndist/assets/index-BfBx1d0K.js  2.91 kB │ gzip: 1.42 kB\n✓ built in 211ms\n")
	b.Sh(`galactus pr --title "Scaffold: Go server, Vite frontend, CI" --body "Layout, a server that starts, a frontend that builds, and a workflow that does both."`, "Open the pull request", "https://github.com/megakuul/orbit-notes/pull/1\n")
	b.Say("The scaffold is up and the pull request is open: [#1](https://github.com/megakuul/orbit-notes/pull/1).")
	b.Usage(claudeResultUsage(96000, 8, 0.2104, 4110, 1320))
	b.State(core.SessionIdle, "")
	b.Wait(20*time.Hour).State(core.SessionClosed, "closed by the user")
	return b
}

// ------------------------------------------------------------- big session

// seedBig fills a session with exactly n events, generated from templates
// with a fixed seed: many turns of mixed content for scrolling tests.
func (s *server) seedBig(ss *core.Session, n int) {
	r := s.rng
	type ev struct {
		kind core.EventKind
		data obj
	}
	evs := make([]ev, 0, n)
	left := func() int { return n - len(evs) }
	add := func(kind core.EventKind, data obj) { evs = append(evs, ev{kind, data}) }
	pick := func(list []string) string { return list[r.IntN(len(list))] }
	tools := 0
	id := func() string { tools++; return fmt.Sprintf("toolu_01Big%06d", tools) }

	tables := []string{"projects", "accounts", "sessions", "events", "nodes", "jobs", "questions", "ideas", "kv"}
	files := []string{"internal/store/sqlite.go", "internal/store/migrate.go", "internal/store/events.go", "internal/store/jobs.go", "internal/store/kv.go", "internal/store/store_test.go", "internal/store/bolt_import.go"}
	prompts := []string{
		"Go on with the next table.", "Looks right. Continue.", "Before you continue: how do you handle a crash in the middle of the import?",
		"Run the benchmarks again, I changed the disk.", "ok", "Do the %s table next and keep the old bucket readable until the import is verified.",
		"Why is ListEvents slower than before? Find out, don't guess.\n\nI see 40 ms for a session with 20k events; it was 6 ms on BoltDB.", "continue",
	}
	says := []string{
		"The `%s` table is migrated. Row counts match the bucket.",
		"Moving on to `%s`.\n\n- schema: one row per record, JSON in a `data` column where the shape varies\n- index on the columns the API filters by\n- import in one transaction",
		"## `%s`\n\nThe import of this table is the first one that is not a plain copy:\n\n1. keys in the bucket are big-endian sequence numbers, the table gets an `INTEGER PRIMARY KEY`\n2. the session ID moves from the key prefix into a column\n3. `time` is stored as unix nanoseconds, not as RFC 3339 text, so range scans use the index\n\n```sql\nCREATE TABLE %[1]s (\n  session_id TEXT NOT NULL,\n  seq        INTEGER NOT NULL,\n  time       INTEGER NOT NULL,\n  kind       TEXT NOT NULL,\n  data       BLOB NOT NULL,\n  PRIMARY KEY (session_id, seq)\n) WITHOUT ROWID;\n```\n\n> `WITHOUT ROWID` keeps the rows of one session physically together, which is what `ListEvents` reads.\n\nI measured both layouts before choosing:\n\n| layout | tail 200 of 20k | append |\n|---|---:|---:|\n| rowid + index | 41 ms | 0.08 ms |\n| without rowid | 5.2 ms | 0.09 ms |",
		"That failed because the import ran outside a transaction. Fixed; running it again.",
		"Short answer: the import is **idempotent**. Each table is imported in one transaction together with a marker row in `kv`; after a crash the marker is missing and the table is imported again from scratch.",
		"Done with `%s`. *Nothing else changed.*",
	}
	thinks := []string{
		"The %s bucket has nested buckets per project; flatten them into a project_id column.",
		"Check the row count against the bucket before dropping anything. If they differ, stop and report instead of guessing which side is right.",
		"ListEvents with tail needs ORDER BY seq DESC LIMIT n and then a reverse in Go; doing the reverse in SQL with a subquery is slower on the planner I tested.",
	}
	plan := func(done int) obj {
		list := make([]obj, len(tables))
		for i, tb := range tables {
			st := "pending"
			if i < done {
				st = "completed"
			} else if i == done {
				st = "in_progress"
			}
			list[i] = obj{"content": "Migrate " + tb, "activeForm": "Migrating " + tb, "status": st}
		}
		return obj{"todos": list}
	}
	// unit adds one or two events and reports how many.
	unit := func(room, turn int) {
		tb := tables[turn%len(tables)]
		if room < 2 {
			add(core.EventAssistant, obj{"text": fmt.Sprintf(pick(says[:1]), tb)})
			return
		}
		tid := id()
		switch k := r.IntN(20); {
		case k < 2:
			add(core.EventThinking, obj{"text": fmt.Sprintf(pick(thinks), tb)})
		case k < 6:
			text := pick(says)
			if strings.Contains(text, "%") {
				text = fmt.Sprintf(text, tb)
			}
			add(core.EventAssistant, obj{"text": text})
		case k < 10:
			add(core.EventToolUse, obj{"id": tid, "name": "Bash", "input": obj{"command": fmt.Sprintf("sqlite3 galactus.db '.schema %s' && sqlite3 galactus.db 'select count(*) from %s'", tb, tb), "description": "Check the " + tb + " table"}})
			add(core.EventToolResult, obj{"id": tid, "is_error": false, "output": fmt.Sprintf("CREATE TABLE %s (id TEXT PRIMARY KEY, data BLOB NOT NULL, updated_at INTEGER NOT NULL);\nCREATE INDEX %s_updated ON %s(updated_at);\n%d\n", tb, tb, tb, 12+r.IntN(90000))})
		case k < 13:
			f := pick(files)
			first := 1 + r.IntN(200)
			var body strings.Builder
			for i := 0; i < 8+r.IntN(40); i++ {
				fmt.Fprintf(&body, "\t// line %d of %s\n\tif err := tx.QueryRowContext(ctx, q, id).Scan(&data); err != nil {\n", first+i, f)
			}
			add(core.EventToolUse, obj{"id": tid, "name": "Read", "input": obj{"file_path": "/work/" + f, "offset": first, "limit": 60}})
			add(core.EventToolResult, obj{"id": tid, "is_error": false, "output": numbered(first, body.String())})
		case k < 15:
			add(core.EventToolUse, obj{"id": tid, "name": "Edit", "input": obj{"file_path": "/work/" + pick(files),
				"old_string": fmt.Sprintf("\treturn s.bolt.View(func(tx *bbolt.Tx) error {\n\t\treturn tx.Bucket(bucket%s).ForEach(fn)\n\t})", tb),
				"new_string": fmt.Sprintf("\trows, err := s.db.QueryContext(ctx, `SELECT id, data FROM %s ORDER BY id`)\n\tif err != nil {\n\t\treturn fmt.Errorf(\"list %s: %%w\", err)\n\t}\n\tdefer rows.Close()", tb, tb)}})
			add(core.EventToolResult, obj{"id": tid, "is_error": false, "output": "The file has been updated."})
		case k < 17:
			add(core.EventToolUse, obj{"id": tid, "name": "Grep", "input": obj{"pattern": "bucket" + tb, "path": "/work/internal", "output_mode": "content", "-n": true}})
			var out strings.Builder
			for i := 0; i < 1+r.IntN(12); i++ {
				fmt.Fprintf(&out, "/work/%s:%d:\tb := tx.Bucket(bucket%s)\n", pick(files), 20+r.IntN(400), tb)
			}
			add(core.EventToolResult, obj{"id": tid, "is_error": false, "output": strings.TrimSuffix(out.String(), "\n")})
		case k < 18:
			add(core.EventToolUse, obj{"id": tid, "name": "Bash", "input": obj{"command": "go test ./internal/store/ -run " + strings.ToUpper(tb[:1]) + tb[1:], "description": "Test the " + tb + " store"}})
			add(core.EventToolResult, obj{"id": tid, "is_error": true, "output": fmt.Sprintf("--- FAIL: Test%s%s (0.01s)\n    store_test.go:%d: count = %d, want %d\n\x1b[31mFAIL\x1b[0m\nFAIL\tgithub.com/megakuul/galactus/internal/store\t0.214s\n\nExit status 1", strings.ToUpper(tb[:1]), tb[1:], 40+r.IntN(300), r.IntN(900), r.IntN(900))})
		case k < 19:
			add(core.EventToolUse, obj{"id": tid, "name": "TodoWrite", "input": plan(turn % (len(tables) + 1))})
			add(core.EventToolResult, obj{"id": tid, "is_error": false, "output": todoResult})
		default:
			add(core.EventRaw, obj{"type": "system", "subtype": "status", "n": len(evs)})
		}
	}
	for turn := 0; left() > 0; turn++ {
		if left() < 5 {
			// Too little room for a whole turn.
			add(core.EventAssistant, obj{"text": "Noted."})
			continue
		}
		p := pick(prompts)
		if strings.Contains(p, "%s") {
			p = fmt.Sprintf(p, tables[turn%len(tables)])
		}
		add(core.EventUser, obj{"text": p})
		add(core.EventState, obj{"state": "running", "detail": ""})
		// The turn ends when its quota is used up, unless what would remain
		// after it is too little for another turn.
		for quota := 6 + r.IntN(40); left() > 2 && (quota > 0 || left()-2 < 5); quota-- {
			unit(left()-2, turn)
		}
		add(core.EventUsage, claudeResultUsage(20000+r.IntN(400000), 3+r.IntN(30), float64(r.IntN(300))/100, 2000+r.IntN(30000), 300+r.IntN(9000)))
		add(core.EventState, obj{"state": "idle", "detail": ""})
	}
	// Spread over the session's life, a little irregular.
	span := ss.UpdatedAt.Sub(ss.CreatedAt)
	for i, e := range evs {
		at := ss.CreatedAt.Add(time.Duration(float64(span) * float64(i+1) / float64(len(evs))))
		s.appendEventAt(ss.ID, e.kind, e.data, at)
	}
}
