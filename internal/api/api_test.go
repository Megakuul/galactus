package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

type route struct {
	method, path, body string
	// call is the core call the route must make; want is a fragment of the
	// response body.
	call, want string
	// core is false for routes that never reach a core interface that the
	// recorder can fail.
	core bool
}

const validSubscription = `{"endpoint":"https://push.example/abc","keys":{"p256dh":"BNcRdreALRFXTkOOUHK1EtK2wtaz5Ry4YfYCA_0QTpQtUbVlUls0VJXg7A8u-Ts1XbjhazAkj7I99e8QcYP7DkM","auth":"tBHItJI5svbpez7KI4CCXg"}}`

// routes is every JSON endpoint of docs/API.md outside /auth.
var routes = []route{
	{"GET", "/meta", "", "", `"providers":["claude","codex","antigravity"]`, false},
	{"GET", "/overview", "", "Inbox.Open ", `"questions":[{"id":"q1"`, false},

	{"GET", "/projects", "", "Projects.List", `"id":"p1"`, true},
	{"POST", "/projects", `{"name":"New"}`, "Projects.Create New", `"id":"p-new"`, true},
	{"GET", "/projects/p1", "", "Projects.Get p1", `"id":"p1"`, true},
	{"DELETE", "/projects/p1", "", "Projects.Archive p1", `{}`, true},
	{"POST", "/projects/p1/delete", `{"confirm":"slug-p1"}`, "DeleteProject p1", `{"offline_nodes":["laptop"]}`, true},
	{"GET", "/projects/p1/memory", "", "Projects.Memory p1", `"idea":"the idea"`, true},
	{"GET", "/pull-requests?project=p1&limit=5", "", "Projects.PullRequests p1 5", `"number":7`, true},

	{"GET", "/sessions?project=p1", "", "Sessions.List p1", `"id":"s1"`, true},
	{"GET", "/sessions", "", "Sessions.List ", `"id":"s1"`, true},
	{"POST", "/sessions", `{"project_id":"p1","prompt":"go","model":"opus","effort":"high"}`, `Sessions.Start p1 "go"`, `"id":"s-new"`, true},
	{"GET", "/sessions/s1", "", "Sessions.Get s1", `"id":"s1"`, true},
	{"DELETE", "/sessions/s-closed", "", "Store.DeleteSession s-closed", `{}`, true},
	{"GET", "/sessions/s1/events?after=4&limit=2", "", "Sessions.Events s1 4 2", `"seq":5`, true},
	{"GET", "/sessions/s1/events?tail=3&before=10", "", "Store.TailEvents s1 10 3", `"seq":41`, true},
	{"GET", "/sessions/s1/events?tail=3", "", "Store.TailEvents s1 0 3", `"seq":41`, true},
	{"POST", "/sessions/s1/messages", `{"text":"hello"}`, "Sessions.Send s1 hello", `{}`, true},
	{"POST", "/sessions/s1/messages", `{"text":"stop that","now":true}`, "Sessions.SendNow s1 stop that", `{}`, true},
	{"DELETE", "/sessions/s1/queue/m1", "", "Sessions.CancelQueued s1 m1", `{}`, true},
	{"POST", "/sessions/s1/interrupt", "", "Sessions.Interrupt s1", `{}`, true},
	{"GET", "/sessions/s1/auto-resume", "", "Sessions.AutoResume s1", `{"on":true}`, true},
	{"PUT", "/sessions/s1/auto-resume", `{"on":false}`, "Sessions.SetAutoResume s1 false", `{}`, true},
	{"POST", "/sessions/s1/pause", "", "Sessions.Pause s1", `{}`, true},
	{"POST", "/sessions/s1/resume", "", "Sessions.Resume s1", `{}`, true},
	{"POST", "/sessions/s1/close", "", "Sessions.Close s1", `{}`, true},
	{"POST", "/sessions/s1/handoff", `{"account_id":"a2"}`, "Sessions.Handoff s1 a2", `"id":"s-handoff"`, true},
	{"POST", "/sessions/s1/handoff", `{"account_id":"a2","model":"m1","effort":"high"}`, "Sessions.Handoff s1 a2 m1 high", `"id":"s-handoff"`, true},
	{"POST", "/sessions/s1/pr", `{"title":"T","body":"B"}`, "Projects.Deliver p1 s1 s1 T B", `"number":7`, true},
	{"POST", "/sessions/s1/ship", `{}`, "Projects.Deliver p1 s1 s1  ", `"mode":"push","commit":"c0ffee","branch":"main"`, true},
	{"GET", "/deliveries?project=p1&limit=5", "", "Projects.Deliveries p1 5", `"commit":"c0ffee"`, true},
	{"GET", "/sessions/s1/jobs", "", "Nodes.Jobs s1", `"id":"j1"`, true},
	{"GET", "/sessions/s1/checkout", "", "Projects.CheckoutStatus p1 s1", `"branch":"galactus/s1"`, true},
	{"POST", "/sessions/s1/sync", "", "Projects.SyncCheckout p1 s1", `{}`, true},
	{"GET", "/sessions/s1/artifacts", "", "Agent.Artifacts s1", `"name":"app.bin"`, true},

	{"GET", "/questions?project=p1", "", "Inbox.Open p1", `"id":"q1"`, true},
	{"POST", "/questions/q1/answer", `{"answer":"yes"}`, "Inbox.Answer q1 yes", `{}`, true},
	{"GET", "/ideas?project=p1&unassigned=1", "", "Inbox.Ideas p1 true", `"id":"i1"`, true},
	{"POST", "/ideas", `{"project_id":"p1","text":"an idea"}`, "Inbox.AddIdea p1 an idea web", `"id":"i-new"`, true},
	{"POST", "/ideas/i1/start", `{"project_id":"p1"}`, "Inbox.AssignIdea i1 s-new", `"id":"s-new"`, true},
	{"PUT", "/ideas/i1", `{"text":"better"}`, `Inbox.EditIdea i1 "better" []`, `"text":"better"`, true},
	{"DELETE", "/ideas/i1", "", "Inbox.RemoveIdea i1", `{}`, true},
	{"POST", "/ideas/i1/editing", `{"editing":true}`, "Inbox.EditingIdea i1 true", `{}`, true},
	{"PUT", "/ideas/i1/priority", `{"priority":"high"}`, "Inbox.PrioritizeIdea i1 high", `"id":"i1"`, true},
	{"POST", "/ideas/i1/move", `{"project_id":"p2"}`, "Inbox.MoveIdea i1 p2", `"project_id":"p2"`, true},

	{"GET", "/accounts", "", "Accounts.List", `"id":"a1"`, true},
	{"POST", "/accounts", `{"provider":"claude","label":"main"}`, "Accounts.Add claude main", `"id":"a-new"`, true},
	{"POST", "/accounts", `{"provider":"antigravity","label":"g"}`, "Accounts.Add antigravity g", `"id":"a-new"`, true},
	{"DELETE", "/accounts/a1", "", "Accounts.Remove a1", `{}`, true},
	{"POST", "/accounts/a1/disabled", `{"disabled":true}`, "Accounts.SetDisabled a1 true", `{}`, true},
	{"GET", "/projects/p1/chat", "", "Sessions.Chat p1", `"text":"how is it going?"`, true},
	{"DELETE", "/projects/p1/chat", "", "Sessions.ClearChat p1", `{}`, true},
	{"DELETE", "/projects/p1/chat/answer", "", "Sessions.StopChat p1", `{}`, true},
	{"DELETE", "/sessions/s1/asides/b1", "", "Sessions.CloseAside s1 b1", `{}`, true},
	{"POST", "/accounts/a1/size", `{"size":2.5}`, "Accounts.SetSize a1 2.5", `{}`, true},
	{"POST", "/accounts/a1/headroom", `{"percent":20}`, "Accounts.SetHeadroom a1 20", `{}`, true},
	{"POST", "/accounts/a1/keep-window", `{"on":true}`, "Sessions.SetKeepWindow a1 true", `{}`, true},
	{"POST", "/accounts/a1/check", "", "Sessions.CheckAccount a1", `"plan":"Max"`, true},
	{"GET", "/agents", "", "Accounts.List", `"id":"claude-fable-5-2"`, true},

	{"GET", "/nodes", "", "Nodes.List", `"id":"n1"`, true},
	{"GET", "/nodes/n1", "", "Nodes.Get n1", `"id":"n1"`, true},
	{"DELETE", "/nodes/n1", "", "Nodes.Remove n1", `{}`, true},
	{"PUT", "/nodes/n1/name", `{"name":"mac-mini"}`, "Nodes.Rename n1 mac-mini", `{}`, true},
	{"PUT", "/nodes/n1/limits", `{"cores":2.5,"memory_bytes":1024}`, "Nodes.SetLimits n1 2.5", `{}`, true},
	{"POST", "/nodes/enrol-token", `{"ttl_minutes":5}`, "Nodes.NewEnrolToken 5m0s", `"token":"enrol-tok"`, true},
	{"GET", "/nodes/n1/screenshot", "", "Nodes.Screenshot n1", "PNG", true},
	{"GET", "/jobs/j1", "", "Nodes.GetJob j1", `"id":"j1"`, true},
	{"POST", "/jobs/j1/cancel", "", "Nodes.CancelJob j1", `{}`, true},

	{"GET", "/previews?session=s1", "", "Previews.List s1", `"id":"` + fakePreviewID + `"`, true},
	{"DELETE", "/previews/" + fakePreviewID, "", "Previews.Delete " + fakePreviewID, `{}`, true},

	{"POST", "/machines/look", `{"host":"192.0.2.7","key_id":"k1"}`, "Machines.Look 192.0.2.7 k1", `"disks":[]`, true},
	// The token is the server's: one in the request is ignored.
	{"POST", "/machines", `{"host":"192.0.2.7","key_id":"k1","name":"box","disk":"/dev/sda","host_key":"SHA256:x","EnrolToken":"mine"}`, "Machines.Install 192.0.2.7 box /dev/sda ", `"id":"m1"`, true},

	{"GET", "/deploy/keys", "", "Deploy.ListKeys", `"id":"k1"`, true},
	{"POST", "/deploy/keys", `{"name":"main"}`, "Deploy.GenerateKey main", `"public_key":"ssh-ed25519 AAAA"`, true},
	{"POST", "/deploy/keys/import", `{"name":"old","private_key":"-----BEGIN OPENSSH PRIVATE KEY-----"}`, "Deploy.ImportKey old 35", `"id":"k-imp"`, true},
	{"DELETE", "/deploy/keys/k1", "", "Deploy.DeleteKey k1", `{}`, true},
	{"DELETE", "/machines/m1", "", "Machines.Remove m1", "{}", true},
	{"POST", "/machines", `{"host":"192.0.2.7","key_id":"k1","name":"box","disk":"/dev/sda","host_key":"SHA256:x","role":"cluster"}`, "Machines.Install 192.0.2.7 box /dev/sda ", `"id":"m1"`, true},
	{"GET", "/clusters", "", "Cluster.List", `"services":[]`, true},
	{"POST", "/clusters", `{"name":" spare "}`, `Cluster.Create "spare"`, `"id":"c-new"`, true},
	{"PUT", "/clusters/c1", `{"name":"other"}`, `Cluster.Rename c1 "other"`, `"name":"other"`, true},
	{"PUT", "/clusters/c1/domain", `{"domain":"apps.example"}`, `Cluster.SetDomain c1 "apps.example"`, `"domain":"apps.example"`, true},
	{"DELETE", "/clusters/c1", "", "Cluster.Delete c1", "{}", true},
	{"GET", "/clusters/c1/dns", "", "Cluster.DNS c1", `"state":"missing","records":[],"others":[]`, true},
	{"GET", "/clusters/c1/audit?limit=20", "", "Deploy.Audit c1 20", `"action":"deploy"`, true},
	{"POST", "/clusters/c1/machines", `{"name":"two","host":"192.0.2.8","key_id":"k1"}`, "Cluster.Join c1 two 192.0.2.8 k1", `"id":"cm2"`, true},
	{"POST", "/clusters/machines/cm1/drain", `{"drain":true}`, "Cluster.Drain cm1 true", "{}", true},
	{"POST", "/clusters/machines/cm1/updates", "", "Cluster.SetUpUpdates cm1", "{}", true},
	{"DELETE", "/clusters/machines/cm1", "", "Cluster.RemoveMachine cm1", "{}", true},
	{"DELETE", "/clusters/services/cs1", "", "Cluster.RemoveService cs1", "{}", true},
	{"DELETE", "/clusters/leftovers/cs1", "", "Cluster.DeleteLeftover cs1", "{}", true},
	{"POST", "/clusters/services/cs1/move", `{"machine_id":"cm2"}`, "Cluster.Move cs1 cm2 false", "{}", true},
	{"PUT", "/clusters/services/cs1/failover", `{"minutes":15}`, "Cluster.Failover cs1 15 0", "{}", true},
	{"PUT", "/clusters/services/cs1/failover", `{"loss_minutes":1}`, "Cluster.Failover cs1 0 1", "{}", true},
	{"PUT", "/clusters/c1/dns", `{"provider":"hetzner","token":"secret"}`, `Cluster.SetDNS c1 "hetzner"`, "{}", true},
	{"PUT", "/clusters/c1/projects/p1/secrets", `{"values":{"STRIPE_KEY":"sk 1"}}`, "Cluster.SetSecrets c1 p1 map[STRIPE_KEY:sk 1]", "{}", true},
	{"DELETE", "/clusters/c1/projects/p1/secrets/STRIPE_KEY", "", "Cluster.DeleteSecret c1 p1 STRIPE_KEY", "{}", true},
	{"POST", "/clusters/services/cs1/publish", `{"public":true}`, "Cluster.Publish cs1 true", "{}", true},
	{"POST", "/clusters/services/cs1/check", `{"domain":"shop.apps.example"}`, "Cluster.Check cs1 shop.apps.example", `"steps":[],"addresses":[]`, true},
	{"POST", "/clusters/services/cs1/certificate", "", `Cluster.Reissue cs1 ""`, "{}", true},
	{"POST", "/clusters/services/cs1/certificate", `{"domain":"shop.example.org"}`, `Cluster.Reissue cs1 "shop.example.org"`, "{}", true},
	{"GET", "/clusters/services/cs1/snapshots", "", "Cluster.Snapshots cs1", `"id":"snap1"`, true},
	{"POST", "/clusters/services/cs1/restore", `{"snapshot_id":"snap1"}`, "Cluster.Restore cs1 snap1", "{}", true},
	{"GET", "/deployments?project=p1&cluster=c1&limit=3", "", `Deploy.List "p1" "c1" 3`, `"id":"d1"`, true},
	{"POST", "/deployments", `{"project_id":"p1","cluster":"main","ref":"abc"}`, `Deploy.Deploy p1 main "abc"`, `"id":"d-new"`, true},
	{"GET", "/deployments/d1", "", "Deploy.Get d1", `"id":"d1"`, true},
	{"POST", "/deployments/d1/cancel", "", "Deploy.Cancel d1", `"canceling":true`, true},
	{"POST", "/deployments/rollback", `{"project_id":"p1","cluster_id":"c1"}`, `Deploy.Rollback p1 c1 ""`, `"id":"d-rb"`, true},
	{"GET", "/backups?project=p1&cluster=c1", "", "Deploy.Snapshots p1 c1", `"snapshots":[{"id":"snap1"`, true},
	{"POST", "/backups", `{"project_id":"p1","cluster_id":"c1"}`, `Deploy.Backup p1 c1 ""`, `"id":"snap-new"`, true},

	{"GET", "/push/key", "", "", `"public_key":"`, false},
	{"POST", "/push/subscribe", validSubscription, "", `{}`, false},
	{"POST", "/push/unsubscribe", `{"endpoint":"https://push.example/abc"}`, "", `{}`, false},
}

// streams are the endpoints that do not answer with one JSON document.
var streams = []string{
	"/api/v1/events",
	"/api/v1/sessions/s1/terminal",
	"/api/v1/accounts/a1/login",
	"/api/v1/jobs/j1/logs",
	"/api/v1/jobs/j1/logs?follow=1",
	"/api/v1/deployments/d1/logs",
	"/api/v1/clusters/services/cs1/logs?lines=50",
	"/api/v1/sessions/s1/artifacts/app.bin",
	"/api/v1/sessions/s1/files?name=a.txt",
}

// loggedInAuthRoutes are under /auth, which is reachable without a login,
// but need one themselves.
var loggedInAuthRoutes = []route{
	{method: "GET", path: "/auth/passkeys"},
	{method: "DELETE", path: "/auth/passkeys/abc"},
	{method: "POST", path: "/auth/reauth/begin"},
	{method: "POST", path: "/auth/reauth/finish", body: `{}`},
}

func TestRoutesHappyPath(t *testing.T) {
	e := newEnv(t).login()
	for _, rt := range routes {
		t.Run(rt.method+" "+rt.path, func(t *testing.T) {
			res := e.do(rt.method, "/api/v1"+rt.path, rt.body)
			body := wantStatus(t, res, 200)
			if !strings.Contains(body, rt.want) {
				t.Errorf("body %q does not contain %q", body, rt.want)
			}
			if rt.call != "" && !e.rec.has(rt.call) {
				t.Errorf("core call %q not made; calls:\n%s", rt.call, e.rec.all())
			}
			wantType := "application/json"
			if strings.HasSuffix(rt.path, "/screenshot") {
				wantType = "image/png"
			}
			if got := res.Header.Get("Content-Type"); got != wantType {
				t.Errorf("content type %q, want %q", got, wantType)
			}
			if res.Header.Get("Cache-Control") != "no-store" {
				t.Errorf("API response is cacheable: %q", res.Header.Get("Cache-Control"))
			}
		})
	}
}

func TestIdeaStart(t *testing.T) {
	e := newEnv(t).login()

	// The session gets the idea text as prompt and the idea is assigned.
	wantStatus(t, e.do("POST", "/api/v1/ideas/i1/start", `{"project_id":"p1"}`), 200)
	if !e.rec.has(`Sessions.Start p1 "build a thing\nwith details"`) || !e.rec.has("Inbox.AssignIdea i1 s-new") {
		t.Fatalf("calls:\n%s", e.rec.all())
	}
	// Without a body the idea's own project is used.
	wantStatus(t, e.do("POST", "/api/v1/ideas/i1/start", ""), 200)
	// An unsorted idea needs a project, and takes the one given.
	wantStatus(t, e.do("POST", "/api/v1/ideas/i-unsorted/start", ""), 400)
	wantStatus(t, e.do("POST", "/api/v1/ideas/i-unsorted/start", `{"project_id":"p9"}`), 200)
	if !e.rec.has(`Sessions.Start p9 "loose"`) {
		t.Fatalf("calls:\n%s", e.rec.all())
	}
	wantStatus(t, e.do("POST", "/api/v1/ideas/i-taken/start", `{"project_id":"p1"}`), 409)
	wantStatus(t, e.do("POST", "/api/v1/ideas/nope/start", `{"project_id":"p1"}`), 404)

	// One that waits for another is started early only on purpose.
	e.inbox.after = []string{"i-first"}
	e.inbox.ahead = map[string][]core.IdeaAhead{"i1": {{Idea: core.Idea{ID: "i-first", ProjectID: "p1", Text: "the login page"}, Stage: core.IdeaWorking}}}
	if body := wantStatus(t, e.do("POST", "/api/v1/ideas/i1/start", ""), 409); !strings.Contains(body, "“the login page” comes first and is being worked on") {
		t.Errorf("refused with %s", body)
	}
	wantStatus(t, e.do("POST", "/api/v1/ideas/i1/start", `{"early":true}`), 200)
	wantStatus(t, e.do("PUT", "/api/v1/ideas/i1", `{"text":"x","after":["i-first"]}`), 200)
	if !e.rec.has("Inbox.OrderIdea i1 [i-first]") {
		t.Fatalf("calls:\n%s", e.rec.all())
	}

	// Moving: to a project, back to unsorted, and not without saying where.
	wantStatus(t, e.do("POST", "/api/v1/ideas/i1/move", `{"project_id":""}`), 200)
	if !e.rec.has("Inbox.MoveIdea i1 ") {
		t.Fatalf("calls:\n%s", e.rec.all())
	}
	wantStatus(t, e.do("POST", "/api/v1/ideas/i1/move", `{}`), 400)
}

// The installer is offered once a release has it, and not before.
func TestEnrolTokenMSI(t *testing.T) {
	e := newEnv(t).login()
	code := http.StatusNotFound
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(code) }))
	defer gh.Close()
	e.srv.msi.url = gh.URL
	ask := func() (out core.EnrolCommand) {
		body := wantStatus(t, e.do("POST", "/api/v1/nodes/enrol-token", ""), 200)
		if err := json.Unmarshal([]byte(body), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if out := ask(); out.MSI != "" || out.NodeURL != "https://nodes.example:8421" {
		t.Errorf("before the release: %q, %q", out.MSI, out.NodeURL)
	}
	code = http.StatusOK
	e.srv.msi.asked = time.Time{}
	out := ask()
	if want := "msiexec /i galactus-node-windows-amd64.msi URL=https://nodes.example:8421 TOKEN=" + out.Token; out.MSI != want {
		t.Errorf("%q, want %q", out.MSI, want)
	}
	gh.Close() // GitHub is away: known is known
	if ask().MSI == "" {
		t.Error("forgotten")
	}
}

func TestEnrolTokenCommand(t *testing.T) {
	e := newEnv(t).login()
	var out core.EnrolCommand
	body := wantStatus(t, e.do("POST", "/api/v1/nodes/enrol-token", ""), 200)
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}
	if !e.rec.has("Nodes.NewEnrolToken 30m0s") {
		t.Errorf("default ttl not 30 minutes:\n%s", e.rec.all())
	}
	if !strings.Contains(out.Command, "galactus-node -- enrol ") || !strings.Contains(out.Command, "https://nodes.example:8421") || !strings.Contains(out.Command, out.Token) {
		t.Errorf("command %q", out.Command)
	}
	// The old field is unchanged: enrol, then run, no owner settings named.
	helper := "nix run " + config.Default().NodeHelperFlake + "#galactus-node --"
	if want := helper + " enrol --url https://nodes.example:8421 --token " + out.Token + " && " + helper + " run"; out.Command != want {
		t.Errorf("command %q, want %q", out.Command, want)
	}
	// The parts: both variants name every permission, and containers-only
	// is one flag more.
	flags := " --allow-screenshots=false --allow-local-tunnels=false --allow-display=false"
	where := " --url https://nodes.example:8421 --token " + out.Token
	if out.Install != helper+" setup"+where || !strings.HasSuffix(out.Setup, ".exe setup"+where) {
		t.Errorf("setup commands: %q, %q", out.Install, out.Setup)
	}
	if !strings.HasPrefix(out.Script, "curl -fsSL https://raw.githubusercontent.com/") || !strings.HasSuffix(out.Script, "/main/packaging/get.sh | sh -s --"+where) {
		t.Errorf("script: %q", out.Script)
	}
	if !strings.Contains(out.Machine, "#install-fleet-machine -- root@ADDRESS --ssh-key ") || !strings.HasSuffix(out.Machine, where) {
		t.Errorf("machine: %q", out.Machine)
	}
	enrol := helper + " enrol --url https://nodes.example:8421 --token " + out.Token
	for _, c := range []struct {
		service, strict bool
		want            string
	}{
		{false, true, enrol + flags + " --require-isolation && " + helper + " run"},
		{true, true, enrol + flags + " --require-isolation && " + helper + " service install"},
		{false, false, enrol + flags + " && " + helper + " run"},
		{true, false, enrol + flags + " && " + helper + " service install"},
	} {
		if got := out.Line(c.service, c.strict); got != c.want {
			t.Errorf("service %v, containers only %v:\n got %q\nwant %q", c.service, c.strict, got, c.want)
		}
	}
	if !strings.Contains(body, `"permission_flags":["--allow-screenshots=false","--allow-local-tunnels=false","--allow-display=false"]`) || !strings.Contains(body, `"isolation_flag":"--require-isolation"`) {
		t.Errorf("body %s", body)
	}
	wantStatus(t, e.do("POST", "/api/v1/nodes/enrol-token", `{"ttl_minutes":100000}`), 400)
}

func TestErrorMapping(t *testing.T) {
	e := newEnv(t).login()
	until := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	cases := []struct {
		err  error
		want int
	}{
		{core.ErrNotFound, 404},
		{fmt.Errorf("project p1: %w", core.ErrNotFound), 404},
		{core.ErrConflict, 409},
		{fmt.Errorf("%w: name must be lower case", core.ErrInvalid), 400},
		{fmt.Errorf("%w: a rule says no", core.ErrForbidden), 403},
		{core.ErrNoCapacity, 503},
		{&core.NoCapacityError{Needs: "gpu", Excluded: map[string][]string{"laptop": {"no gpu"}}}, 503},
		{core.ErrNoAccount, 503},
		{fmt.Errorf("start: %w", &core.NoAccountError{Provider: core.AgentClaude, Until: until}), 503},
		{errors.New("disk on fire"), 500},
	}
	for _, c := range cases {
		e.rec.setErr(c.err)
		for _, rt := range routes {
			if !rt.core {
				continue
			}
			res := e.do(rt.method, "/api/v1"+rt.path, rt.body)
			body := wantStatus(t, res, c.want)
			var eb errorBody
			if err := json.Unmarshal([]byte(body), &eb); err != nil || eb.Error != c.err.Error() {
				t.Errorf("%s %s with %v: body %q", rt.method, rt.path, c.err, body)
			}
		}
		// The terminals fail before the upgrade, as plain HTTP errors, and
		// the streams before their first byte.
		for _, p := range []string{"/api/v1/sessions/s1/terminal", "/api/v1/accounts/a1/login"} {
			res := e.do("GET", p, "", wsHeaders(e)...)
			wantStatus(t, res, c.want)
		}
		for _, p := range []string{"/api/v1/jobs/j1/logs", "/api/v1/deployments/d1/logs?follow=1", "/api/v1/sessions/s1/artifacts/app.bin"} {
			wantStatus(t, e.do("GET", p, ""), c.want)
		}
		wantStatus(t, e.do("POST", "/api/v1/sessions/s1/files?name=a.txt", "data", header("Content-Type", "application/octet-stream")), c.want)
	}
}

// The 503 for "no account" tells the UI when to try again.
func TestNoAccountUntil(t *testing.T) {
	e := newEnv(t).login()
	until := time.Date(2027, 1, 2, 3, 4, 5, 0, time.FixedZone("x", 3600))
	start := func() map[string]any {
		body := wantStatus(t, e.do("POST", "/api/v1/sessions", `{"project_id":"p1"}`), 503)
		var out map[string]any
		if err := json.Unmarshal([]byte(body), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	e.rec.setErr(fmt.Errorf("sessions: %w", &core.NoAccountError{Provider: core.AgentClaude, Until: until}))
	if out := start(); out["until"] != "2027-01-02T02:04:05Z" || !strings.Contains(out["error"].(string), "no claude account available until") {
		t.Fatalf("body %v", out)
	}
	// Unknown: the field is there and null.
	for _, err := range []error{&core.NoAccountError{Provider: core.AgentCodex}, core.ErrNoAccount} {
		e.rec.setErr(err)
		out := start()
		if v, present := out["until"]; !present || v != nil {
			t.Fatalf("until for %v: %v (present %v)", err, v, present)
		}
	}
	// Other 503s do not carry it.
	e.rec.setErr(core.ErrNoCapacity)
	if _, present := start()["until"]; present {
		t.Fatal("until on a no-capacity error")
	}
}

func wsHeaders(e *env) []reqOpt {
	return []reqOpt{
		header("Connection", "Upgrade"), header("Upgrade", "websocket"),
		header("Sec-WebSocket-Version", "13"), header("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ=="),
		header("Origin", e.origin),
	}
}

func TestBadInput(t *testing.T) {
	e := newEnv(t).login()
	for _, c := range []struct {
		method, path, body string
		want               int
	}{
		{"POST", "/projects", `{"name":" "}`, 400},
		{"POST", "/projects", `{"name":"x","default_agent":"gpt"}`, 400},
		{"POST", "/projects", `{not json`, 400},
		{"POST", "/projects", ``, 400},
		{"POST", "/sessions", `{"prompt":"x"}`, 400},
		{"POST", "/sessions", `{"project_id":"p1","agent":"gpt"}`, 400},
		{"POST", "/sessions", `{"project_id":"p1","model":"--dangerously-skip-permissions"}`, 400},
		{"POST", "/sessions", `{"project_id":"p1","effort":"high\nlow"}`, 400},
		{"POST", "/sessions", `{"project_id":"p1","model":"` + strings.Repeat("m", 101) + `"}`, 400},
		{"POST", "/sessions/s1/messages", `{"text":""}`, 400},
		{"POST", "/sessions/s1/messages", `{"text":"","now":true}`, 400},
		{"POST", "/sessions/s1/handoff", `{}`, 400},
		{"POST", "/sessions/s1/handoff", `{"model":"--evil"}`, 400},
		{"POST", "/sessions/s1/pr", `{"body":"b"}`, 400},
		{"GET", "/sessions/s1/events?after=x", ``, 400},
		{"GET", "/sessions/s1/events?limit=0", ``, 400},
		{"GET", "/sessions/s1/events?tail=0", ``, 400},
		{"GET", "/sessions/s1/events?tail=x", ``, 400},
		{"GET", "/sessions/s1/events?tail=5&after=3", ``, 400},
		{"GET", "/sessions/s1/events?tail=5&limit=3", ``, 400},
		{"GET", "/sessions/s1/events?tail=5&before=0", ``, 400},
		{"GET", "/sessions/s1/events?before=9", ``, 400},
		{"POST", "/questions/q1/answer", `{}`, 400},
		{"POST", "/ideas", `{"project_id":"p1"}`, 400},
		{"POST", "/accounts", `{"provider":"gpt"}`, 400},
		{"POST", "/accounts/a1/disabled", `{}`, 400},
		{"POST", "/accounts/a1/keep-window", `{}`, 400},
		{"POST", "/accounts/a1/headroom", `{}`, 400},
		{"POST", "/accounts/a1/size", `{}`, 400},
		{"PUT", "/sessions/s1/auto-resume", `{}`, 400},
		{"PUT", "/nodes/n1/limits", `{"cores":-1}`, 400},
		{"GET", "/pull-requests?limit=0", ``, 400},
		{"GET", "/pull-requests?limit=x", ``, 400},
		{"POST", "/deploy/keys", `{"name":" "}`, 400},
		{"POST", "/deploy/keys/import", `{"name":"x"}`, 400},
		{"GET", "/clusters/c1/audit?limit=-1", ``, 400},
		{"GET", "/deployments?limit=0", ``, 400},
		{"POST", "/deployments", `{"project_id":"p1"}`, 400},
		{"POST", "/deployments", `{"cluster":"main"}`, 400},
		{"POST", "/deployments/rollback", `{"project_id":"p1"}`, 400},
		{"GET", "/backups?project=p1", ``, 400},
		{"GET", "/backups?cluster=c1", ``, 400},
		{"POST", "/backups", `{"cluster_id":"c1"}`, 400},
		{"POST", "/push/subscribe", `{"endpoint":"http://push.example/x","keys":{}}`, 400},
		{"POST", "/push/subscribe", `{"endpoint":"https://push.example/x","keys":{"p256dh":"AAAA","auth":"AAAA"}}`, 400},
		{"GET", "/events?topics=session.state,bogus", ``, 400},
		{"GET", "/sessions/s1/terminal", ``, 426},
		{"GET", "/sessions/s1/artifacts/a%2Fb", ``, 400},
		{"GET", "/sessions/s1/artifacts/a%5Cb", ``, 400},
		{"GET", "/sessions/s1/artifacts/a%00b", ``, 400},
		{"GET", "/nope", ``, 404},
		{"PATCH", "/projects", ``, 405},
	} {
		res := e.do(c.method, "/api/v1"+c.path, c.body)
		body := wantStatus(t, res, c.want)
		var eb errorBody
		if err := json.Unmarshal([]byte(body), &eb); err != nil || eb.Error == "" {
			t.Errorf("%s %s: error body %q is not {\"error\": ...}", c.method, c.path, body)
		}
	}
	if calls := e.rec.all(); calls != "" {
		t.Errorf("invalid requests reached the core:\n%s", calls)
	}
}

func TestBodyLimitsAndContentType(t *testing.T) {
	e := newEnv(t).login()
	big := `{"text":"` + strings.Repeat("a", maxJSONBody+1) + `"}`
	wantStatus(t, e.do("POST", "/api/v1/sessions/s1/messages", big), 413)
	wantStatus(t, e.do("POST", "/api/v1/auth/login/finish", `{"id":"`+strings.Repeat("a", maxAuthBody+1)+`"}`), 413)

	// A body that is not declared as JSON is refused: that is what a
	// cross-site form could send.
	for _, ct := range []string{"text/plain", "application/x-www-form-urlencoded", "multipart/form-data; boundary=x", ""} {
		opt := header("Content-Type", ct)
		if ct == "" {
			opt = noHeader("Content-Type")
		}
		wantStatus(t, e.do("POST", "/api/v1/sessions/s1/messages", `{"text":"hi"}`, opt), 415)
	}
	if e.rec.has("Sessions.Send s1 hi") {
		t.Fatal("message accepted without JSON content type")
	}
}

func TestEverythingNeedsLogin(t *testing.T) {
	e := newEnv(t)
	stale := &http.Cookie{Name: e.srv.auth.cookieName, Value: strings.Repeat("A", 43)}
	for _, withCookie := range []bool{false, true} {
		var opts []reqOpt
		if withCookie {
			opts = append(opts, func(r *http.Request) { r.AddCookie(stale) })
		}
		for _, rt := range append(append([]route{}, routes...), loggedInAuthRoutes...) {
			res := e.do(rt.method, "/api/v1"+rt.path, rt.body, opts...)
			wantStatus(t, res, 401)
		}
		for _, p := range streams {
			wantStatus(t, e.do("GET", p, "", opts...), 401)
			wantStatus(t, e.do("GET", p, "", append(wsHeaders(e), opts...)...), 401)
			wantStatus(t, e.do("POST", p, "{}", opts...), 401)
			wantStatus(t, e.do("POST", p, "raw", append(opts, header("Content-Type", "application/octet-stream"))...), 401)
		}
		// Unknown routes look the same as existing ones to an anonymous client.
		wantStatus(t, e.do("GET", "/api/v1/nope", "", opts...), 401)
		wantStatus(t, e.do("GET", "/api/v2/projects", "", opts...), 401)
		wantStatus(t, e.do("GET", "/api", "", opts...), 401)
		// The old same-origin preview proxy is gone: its paths are plain UI
		// paths now and reach nothing on a node.
		if body := wantStatus(t, e.do("GET", "/preview/n1/3000/", "", opts...), 200); !strings.Contains(body, "ui") {
			t.Errorf("/preview/ is still special: %q", body)
		}
	}
	if calls := e.rec.all(); calls != "" {
		t.Fatalf("anonymous requests reached the core:\n%s", calls)
	}
	if n := e.bus.subscribers(); n != 1 { // the push notifier
		t.Fatalf("%d bus subscribers, want 1", n)
	}

	// Public: the auth endpoints and the UI itself.
	wantStatus(t, e.do("GET", "/api/v1/auth/state", ""), 200)
	for _, p := range []string{"/", "/sessions/s1", "/static/app.js", "/sw.js"} {
		if body := wantStatus(t, e.do("GET", p, ""), 200); !strings.Contains(body, "ui") {
			t.Errorf("GET %s did not reach the static handler", p)
		}
	}
	wantStatus(t, e.do("POST", "/", "{}"), 405)
}

func TestCSRF(t *testing.T) {
	e := newEnv(t).login()
	post := func(opts ...reqOpt) int {
		res := e.do("POST", "/api/v1/sessions/s1/close", "", opts...)
		readBody(t, res)
		return res.StatusCode
	}
	if got := post(); got != 200 {
		t.Fatalf("same-origin POST: %d", got)
	}
	wantStatus(t, e.do("GET", "/api/v1/projects", "", header("Sec-Fetch-Site", "same-origin"), header("Sec-Fetch-Dest", "empty")), 200)
	e.rec.calls = nil

	refused := map[string][]reqOpt{
		"no Origin header":       {noHeader("Origin"), noHeader("Sec-Fetch-Site")},
		"foreign Origin":         {header("Origin", "https://evil.example"), noHeader("Sec-Fetch-Site")},
		"null Origin":            {header("Origin", "null"), noHeader("Sec-Fetch-Site")},
		"same host, other port":  {header("Origin", "http://localhost:1"), noHeader("Sec-Fetch-Site")},
		"same host, https":       {header("Origin", strings.Replace(e.origin, "http://", "https://", 1)), noHeader("Sec-Fetch-Site")},
		"origin as prefix":       {header("Origin", e.origin+".evil.example"), noHeader("Sec-Fetch-Site")},
		"Sec-Fetch-Site cross":   {header("Sec-Fetch-Site", "cross-site")},
		"Sec-Fetch-Site sibling": {header("Sec-Fetch-Site", "same-site")},
		"Sec-Fetch-Site none":    {header("Sec-Fetch-Site", "none")},
		"form navigation":        {header("Sec-Fetch-Mode", "navigate"), header("Sec-Fetch-Dest", "document")},
	}
	for name, opts := range refused {
		if got := post(opts...); got != 403 {
			t.Errorf("%s: status %d, want 403", name, got)
		}
	}
	// Every state-changing route, not just one. A previewed page is the
	// attacker to think of: where the preview domain shares a registrable
	// domain with the UI its requests are "same-site" and carry the cookie.
	sibling := "https://" + fakePreviewID + ".preview.test"
	all := append(append([]route{}, routes...), loggedInAuthRoutes...)
	all = append(all, route{method: "POST", path: "/sessions/s1/files?name=a.txt", body: "x"})
	for _, rt := range all {
		if !isUnsafeMethod(rt.method) {
			continue
		}
		wantStatus(t, e.do(rt.method, "/api/v1"+rt.path, rt.body, header("Origin", "https://evil.example")), 403)
		wantStatus(t, e.do(rt.method, "/api/v1"+rt.path, rt.body, noHeader("Origin")), 403)
		wantStatus(t, e.do(rt.method, "/api/v1"+rt.path, rt.body, header("Origin", sibling), header("Sec-Fetch-Site", "same-site")), 403)
	}
	for _, p := range []string{"/api/v1/auth/logout", "/api/v1/auth/login/begin", "/api/v1/auth/register/begin"} {
		wantStatus(t, e.do("POST", p, "", header("Origin", "https://evil.example")), 403)
	}

	// Reads are refused too when the browser says the request is not the
	// UI's own fetch: cross-site, same-site (a previewed page), or an
	// <img>/<iframe>/<script> anywhere.
	for name, opts := range map[string][]reqOpt{
		"cross-site GET": {header("Sec-Fetch-Site", "cross-site")},
		"sibling GET":    {header("Sec-Fetch-Site", "same-site"), header("Sec-Fetch-Dest", "empty")},
		"image":          {header("Sec-Fetch-Site", "same-origin"), header("Sec-Fetch-Dest", "image")},
		"iframe":         {header("Sec-Fetch-Site", "same-origin"), header("Sec-Fetch-Dest", "iframe")},
		"document":       {header("Sec-Fetch-Site", "none"), header("Sec-Fetch-Dest", "document")},
		"own document":   {header("Sec-Fetch-Site", "same-origin"), header("Sec-Fetch-Dest", "document"), header("Sec-Fetch-Mode", "navigate")},
		"script":         {header("Sec-Fetch-Site", "same-origin"), header("Sec-Fetch-Dest", "script")},
	} {
		for _, p := range []string{"/api/v1/nodes/n1/screenshot", "/api/v1/projects", "/api/v1/jobs/j1/logs", "/api/v1/deploy/keys", "/api/v1/sessions/s1/artifacts", "/api/v1/events"} {
			if res := e.do("GET", p, "", opts...); res.StatusCode != 403 {
				t.Errorf("%s %s: status %d, want 403", name, p, res.StatusCode)
			}
		}
	}

	// WebSocket handshakes are GETs, so they get the Origin rule explicitly.
	for _, p := range []string{"/api/v1/sessions/s1/terminal", "/api/v1/accounts/a1/login"} {
		wantStatus(t, e.do("GET", p, "", append(wsHeaders(e), header("Origin", "https://evil.example"))...), 403)
		wantStatus(t, e.do("GET", p, "", append(wsHeaders(e), header("Origin", sibling))...), 403)
		wantStatus(t, e.do("GET", p, "", append(wsHeaders(e), noHeader("Origin"))...), 403)
	}

	if calls := e.rec.all(); calls != "" {
		t.Fatalf("refused requests reached the core:\n%s", calls)
	}
}

func TestSecurityHeaders(t *testing.T) {
	e := newEnv(t).login()
	for _, p := range []string{"/", "/api/v1/projects", "/api/v1/auth/state", "/api/v1/nope", "/internal/tls-check", "/api/v1/previews/" + fakePreviewID + "/open", "/api/v1/jobs/j1/logs", "/api/v1/overview"} {
		res := e.do("GET", p, "")
		h := res.Header
		csp := h.Get("Content-Security-Policy")
		for _, want := range []string{"default-src 'none'", "frame-ancestors 'none'", "base-uri 'none'"} {
			if !strings.Contains(csp, want) {
				t.Errorf("%s: CSP %q lacks %q", p, csp, want)
			}
		}
		for _, bad := range []string{"unsafe-eval", "script-src 'unsafe-inline'", "http:", "https:", "*"} {
			if strings.Contains(csp, bad) {
				t.Errorf("%s: CSP %q contains %q", p, csp, bad)
			}
		}
		for k, want := range map[string]string{
			"X-Content-Type-Options":       "nosniff",
			"X-Frame-Options":              "DENY",
			"Cross-Origin-Opener-Policy":   "same-origin",
			"Cross-Origin-Resource-Policy": "same-origin",
		} {
			if h.Get(k) != want {
				t.Errorf("%s: %s = %q, want %q", p, k, h.Get(k), want)
			}
		}
		wantReferrer := "same-origin"
		if strings.HasSuffix(p, "/open") {
			wantReferrer = "no-referrer"
		}
		if h.Get("Referrer-Policy") != wantReferrer {
			t.Errorf("%s: Referrer-Policy = %q, want %q", p, h.Get("Referrer-Policy"), wantReferrer)
		}
		if h.Get("Permissions-Policy") == "" {
			t.Errorf("%s: no Permissions-Policy", p)
		}
		if h.Get("Access-Control-Allow-Origin") != "" {
			t.Errorf("%s: CORS header present", p)
		}
		if h.Get("Strict-Transport-Security") != "" {
			t.Errorf("%s: HSTS on plain http", p)
		}
	}
	csp := e.do("GET", "/", "").Header.Get("Content-Security-Policy")
	for _, want := range []string{"script-src 'self'", "style-src 'self'", "connect-src 'self' ws://localhost:", "frame-src 'none'", "object-src 'none'", "form-action 'self'"} {
		if !strings.Contains(csp, want) {
			t.Errorf("UI CSP %q lacks %q", csp, want)
		}
	}
}

// The answer to a side question is streamed as one JSON object per line.
func TestAsideStream(t *testing.T) {
	e := newEnv(t).login()
	res := e.do("POST", "/api/v1/sessions/s1/asides", `{"text":"and?","aside":"b1"}`)
	body := wantStatus(t, res, 200)
	want := `{"aside":"b1"}` + "\n" + `{"delta":"It "}` + "\n" + `{"text":"It builds."}` + "\n" + `{"done":true}` + "\n"
	if body != want {
		t.Errorf("body %q, want %q", body, want)
	}
	if !e.rec.has(`Sessions.Aside s1 "b1" and?`) {
		t.Errorf("calls:\n%s", e.rec.all())
	}
	if cc := res.Header.Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Errorf("Cache-Control %q", cc)
	}
	wantStatus(t, e.do("POST", "/api/v1/sessions/s1/asides", `{"text":" "}`), 400)

	// The project chat answers in the same form.
	want = `{"text":"Fine."}` + "\n" + `{"done":true}` + "\n"
	if body := wantStatus(t, e.do("POST", "/api/v1/projects/p1/chat", `{"text":"status?"}`), 200); body != want {
		t.Errorf("chat: %q, want %q", body, want)
	}
	if body := wantStatus(t, e.do("GET", "/api/v1/projects/p1/chat/answer", ""), 200); body != `{"done":true}`+"\n" {
		t.Errorf("following the chat: %q", body)
	}
	wantStatus(t, e.do("POST", "/api/v1/projects/p1/chat", `{"text":""}`), 400)
}
