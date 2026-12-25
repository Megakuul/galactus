package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/node/nodetest"
	"github.com/megakuul/galactus/internal/node/update"
	"github.com/megakuul/galactus/internal/proto"
)

// The key pair of the tests. Only programs built by buildForUpdates trust it.
var updateTestKey = ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, ed25519.SeedSize))

// updateBuild is a helper as a release would have it, or one that is broken.
type updateBuild struct {
	name     string
	released int64
	fault    string
}

var updateBuilds = []updateBuild{{"v1", 100, ""}, {"v2", 200, ""}, {"v3-crash", 300, "crash"}, {"v4-mute", 400, "mute"}, {"v5", 500, ""}}

func (b updateBuild) commit() string {
	return strings.Repeat("0", 37) + strconv.FormatInt(b.released, 10)
}

func (b updateBuild) file(goos string) string {
	if goos == "windows" {
		return b.name + ".exe"
	}
	return b.name
}

func buildForUpdates(t *testing.T, dir, goos, goarch string) {
	t.Helper()
	pub := base64.StdEncoding.EncodeToString(updateTestKey.Public().(ed25519.PublicKey))
	for _, b := range updateBuilds {
		pkg, flags := ".", "-s -w -X main.updatePace=fast -X main.version="+b.name+" -X main.commit="+b.commit()+" -X main.released="+strconv.FormatInt(b.released, 10)+
			" -X github.com/megakuul/galactus/internal/node/update.testKey="+pub
		if b.fault != "" {
			pkg, flags = "./testdata/badhelper", "-s -w -X main.fault="+b.fault
		}
		cmd := exec.Command("go", "build", "-trimpath", "-ldflags", flags, "-o", filepath.Join(dir, b.file(goos)), pkg)
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS="+goos, "GOARCH="+goarch)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", b.name, err, out)
		}
	}
}

// TestUpdateBuildFor makes the programs TestUpdate needs for a machine without
// Go: GALACTUS_TEST_UPDATE_BUILD_FOR=windows/amd64 here, then
// GALACTUS_TEST_UPDATE_BUILDS with the same directory there.
func TestUpdateBuildFor(t *testing.T) {
	platform, dir := os.Getenv("GALACTUS_TEST_UPDATE_BUILD_FOR"), os.Getenv("GALACTUS_TEST_UPDATE_BUILDS")
	if platform == "" || dir == "" {
		t.Skip("only on request")
	}
	goos, goarch, _ := strings.Cut(platform, "/")
	buildForUpdates(t, dir, goos, goarch)
}

// releases is the place releases are fetched from.
type releases struct {
	t    *testing.T
	dir  string // of the builds
	srv  *httptest.Server
	mu   sync.Mutex
	list []byte
	prog []byte
	// fetched is called when the program was asked for.
	fetched   func()
	downloads int
}

func newReleases(t *testing.T, dir string) *releases {
	r := &releases{t: t, dir: dir}
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		r.mu.Lock()
		list, prog, fetched := r.list, r.prog, r.fetched
		switch {
		case list == nil:
			r.mu.Unlock()
			http.NotFound(w, q)
			return
		case q.URL.Path == "/"+update.ManifestName:
			r.mu.Unlock()
			w.Write(list)
			return
		case q.URL.Path != "/"+update.FileName(runtime.GOOS, runtime.GOARCH):
			r.mu.Unlock()
			http.NotFound(w, q)
			return
		}
		r.downloads++
		r.mu.Unlock()
		if fetched != nil {
			fetched()
		}
		w.Write(prog)
	}))
	t.Cleanup(r.srv.Close)
	return r
}

func (r *releases) publish(name string, key ed25519.PrivateKey, tamper bool) {
	r.t.Helper()
	for _, b := range updateBuilds {
		if b.name != name {
			continue
		}
		prog, err := os.ReadFile(filepath.Join(r.dir, b.file(runtime.GOOS)))
		if err != nil {
			r.t.Fatal(err)
		}
		sum := sha256.Sum256(prog)
		list, err := update.Sign(update.Manifest{Version: b.name, Commit: b.commit(), Released: b.released,
			Files: map[string]update.File{update.FileName(runtime.GOOS, runtime.GOARCH): {SHA256: hex.EncodeToString(sum[:]), Size: int64(len(prog))}}}, key)
		if err != nil {
			r.t.Fatal(err)
		}
		if tamper {
			prog = bytes.Clone(prog)
			prog[len(prog)/2] ^= 1
		}
		r.mu.Lock()
		r.list, r.prog = list, prog
		r.mu.Unlock()
		return
	}
	r.t.Fatalf("no build %s", name)
}

func (r *releases) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.downloads
}

// TestUpdate is the life of a node over several releases, with real programs:
// one with a wrong signature, one that was changed on the way, a good one, one
// that crashes, one that does not connect, one that is blameless because the
// control plane was away; and an owner who wants none.
func TestUpdate(t *testing.T) {
	if testing.Short() {
		t.Skip("takes a minute")
	}
	dir := os.Getenv("GALACTUS_TEST_UPDATE_BUILDS")
	if dir == "" {
		if _, err := exec.LookPath("go"); err != nil {
			t.Skip("no go to build versions with")
		}
		dir = t.TempDir()
		buildForUpdates(t, dir, runtime.GOOS, runtime.GOARCH)
	}
	installed := filepath.Join(dir, updateBuilds[0].file(runtime.GOOS))
	rel := newReleases(t, dir)
	t.Setenv(envReleases, rel.srv.URL)
	cp := nodetest.New(t)
	cp.Limits = proto.Limits{Cores: 2, MemoryBytes: 1 << 30}
	os.MkdirAll(filepath.Join(cp.Src, "ws"), 0o755)
	state := t.TempDir()

	cli := func(args ...string) string {
		t.Helper()
		out, err := exec.Command(installed, append(args, "--state-dir", state)...).CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	cli("enrol", "--url", cp.Srv.URL, "--token", cp.NewToken(), "--max-cores", "1.5")

	var log syncBuffer
	var helper *exec.Cmd
	start := func() {
		t.Helper()
		helper = exec.Command(installed, "run", "--state-dir", state, "--mode", "native", "--limiter", "soft")
		helper.Stdout, helper.Stderr = &log, &log
		if err := helper.Start(); err != nil {
			t.Fatal(err)
		}
	}
	start()
	t.Cleanup(func() {
		helper.Process.Kill()
		helper.Wait()
		// The build it ran ends by itself, and the state directory with it.
		time.Sleep(3 * time.Second)
		if t.Failed() {
			t.Logf("helper log:\n%s", log.String())
		}
	})
	connected := func(version string, d time.Duration) *nodetest.Conn {
		t.Helper()
		for end := time.Now().Add(d); ; {
			c := cp.Conn(t, time.Until(end))
			if c.Hello.HelperVer == version {
				if m := c.Hello.Capabilities.Owner.MaxCores; m != 1.5 {
					t.Fatalf("%s forgot the owner's settings: %v cores at most", version, m)
				}
				return c
			}
			t.Logf("connected: %s", c.Hello.HelperVer)
		}
	}
	reported := func(c *nodetest.Conn, what string, ok func(proto.HelperUpdate) bool) proto.HelperUpdate {
		t.Helper()
		var u proto.HelperUpdate
		if c.Hello.Capabilities.Update != nil && ok(*c.Hello.Capabilities.Update) {
			return *c.Hello.Capabilities.Update
		}
		c.Next(t, 40*time.Second, what, func(e proto.Envelope) bool {
			var caps proto.Capabilities
			if e.Type != proto.MsgCapabilities || json.Unmarshal(e.Payload, &caps) != nil || caps.Update == nil {
				return false
			}
			u = *caps.Update
			return ok(u)
		})
		return u
	}
	sleeper := func(id string, seconds int) proto.JobSpec {
		s := proto.JobSpec{JobID: id, WorkspaceID: "ws", Toolchain: proto.ToolchainNone, Argv: []string{"sh", "-c", "sleep " + strconv.Itoa(seconds) + "; echo done"}}
		if runtime.GOOS == "windows" {
			s.Argv = []string{"cmd", "/c", "ping -n " + strconv.Itoa(seconds+1) + " 127.0.0.1 >nul & echo done"}
		}
		return s
	}
	running := func(c *nodetest.Conn) {
		t.Helper()
		c.Next(t, 20*time.Second, "the job", func(e proto.Envelope) bool {
			if e.Type == proto.MsgJobExit {
				t.Fatalf("the job ended: %s", e.Payload)
			}
			var u proto.JobStateUpdate
			return e.Type == proto.MsgJobState && json.Unmarshal(e.Payload, &u) == nil && u.Phase == proto.PhaseRunning
		})
	}
	step := stepper(t)
	c := connected("v1", 30*time.Second)

	step("a release signed with another key")
	rel.publish("v2", ed25519.NewKeyFromSeed(bytes.Repeat([]byte{8}, ed25519.SeedSize)), false)
	reported(c, "the bad signature", func(u proto.HelperUpdate) bool { return strings.Contains(u.Error, "not signed with a key") })
	if n := rel.count(); n != 0 {
		t.Fatalf("the program of an untrusted release was fetched %d times", n)
	}
	if out, err := exec.Command(installed, "update", "--state-dir", state).CombinedOutput(); err == nil || !strings.Contains(string(out), "not signed with a key") {
		t.Fatalf("update: %v %s", err, out)
	}

	step("a good signature over another program")
	rel.publish("v2", updateTestKey, true)
	reported(c, "the wrong checksum", func(u proto.HelperUpdate) bool {
		return strings.Contains(u.Error, "does not match its signed checksum")
	})

	step("a good release while a job runs")
	// Wine has no job objects with a limit on cores, so no jobs either.
	jobs := os.Getenv("GALACTUS_TEST_NO_JOBS") == ""
	if jobs {
		c.Send(proto.MsgJobStart, "j1", sleeper("j1", 18))
		running(c)
	}
	rel.publish("v2", updateTestKey, false)
	if jobs {
		reported(c, "the waiting update", func(u proto.HelperUpdate) bool { return u.Waiting && u.Available == "v2" && u.Error == "" })
		// It stops taking jobs only after its patience has run out, and not
		// for ever.
		for _, updating := range []bool{true, false} {
			c.Next(t, 20*time.Second, fmt.Sprintf("no new jobs: %v", updating), func(e proto.Envelope) bool {
				var l proto.Load
				return e.Type == proto.MsgLoad && json.Unmarshal(e.Payload, &l) == nil && l.Updating == updating
			})
		}
		if r := c.Job(t, "j1", 30*time.Second); r.Exit.ExitCode != 0 || !strings.Contains(r.Stdout, "done") {
			t.Fatalf("the running job was not left alone: %+v", r)
		}
	}
	c = connected("v2", 30*time.Second)
	if jobs {
		c.Send(proto.MsgJobStart, "j2", sleeper("j2", 0))
		if r := c.Job(t, "j2", 30*time.Second); r.Exit.ExitCode != 0 {
			t.Fatalf("a job of the new version: %+v", r)
		}
	}
	waitFor(t, "v2 to be kept", 20*time.Second, func() bool { return strings.Contains(log.String(), "version v2 is connected and stays") })
	if out := cli("status", "--mode", "native"); !strings.Contains(out, "v2") || !strings.Contains(out, "automatic, signed builds only") {
		t.Errorf("status:\n%s", out)
	}

	step("a restart of the installed program")
	helper.Process.Kill()
	helper.Wait()
	start()
	c = connected("v2", 60*time.Second)

	step("a release that crashes")
	rel.publish("v3-crash", updateTestKey, false)
	c = connected("v2", 60*time.Second)
	reported(c, "the rollback", func(u proto.HelperUpdate) bool { return u.Reverted == "v3-crash" })

	step("a release that does not connect")
	n := rel.count()
	rel.publish("v4-mute", updateTestKey, false)
	c = connected("v2", 60*time.Second)
	reported(c, "the rollback", func(u proto.HelperUpdate) bool { return u.Reverted == "v4-mute" })
	time.Sleep(6 * time.Second) // several looks
	if got := rel.count() - n; got != 1 {
		t.Errorf("the version that did not work was fetched %d times", got)
	}

	step("a good release while the control plane is away")
	rel.mu.Lock()
	rel.fetched = func() { cp.Refuse.Store(true) }
	rel.mu.Unlock()
	rel.publish("v5", updateTestKey, false)
	waitFor(t, "v5 to be taken back", 60*time.Second, func() bool { return strings.Contains(log.String(), "version v5 does not connect; going back") })
	waitFor(t, "v5 to be cleared", 60*time.Second, func() bool { return strings.Contains(log.String(), "the network was at fault") })
	rel.mu.Lock()
	rel.fetched = nil
	rel.mu.Unlock()
	cp.Refuse.Store(false)
	c = connected("v5", 90*time.Second)
	waitFor(t, "v5 to be kept", 20*time.Second, func() bool { return strings.Contains(log.String(), "version v5 is connected and stays") })

	step("an owner who does not want updates")
	cli("config", "--auto-update=false")
	reported(c, "updates off", func(u proto.HelperUpdate) bool { return u.Mode == proto.UpdateOff })
	if out := cli("config"); !strings.Contains(out, "auto-update:     off") || !strings.Contains(out, "1.5") {
		t.Errorf("config:\n%s", out)
	}

	if runtime.GOOS != "windows" {
		step("stopping")
		c.Send(proto.MsgJobStart, "j3", sleeper("j3", 100))
		running(c)
		helper.Process.Signal(os.Interrupt)
		if r := c.Job(t, "j3", 30*time.Second); r.Exit.Reason != "shutdown" {
			t.Errorf("the job at the end: %+v", r.Exit)
		}
		if err := helper.Wait(); err != nil {
			t.Errorf("the helper's end: %v", err)
		}
	}
}
