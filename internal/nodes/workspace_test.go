package nodes

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

func sha(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func TestWorkspaceEndpoints(t *testing.T) {
	var builds atomic.Int32
	r := newRig(t, func(s *Service) {
		real := s.buildManifest
		s.buildManifest = func(ctx context.Context, dir, ws string) (proto.Manifest, error) {
			builds.Add(1)
			return real(ctx, dir, ws)
		}
	})
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "src"), 0o755)
	os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "src", "lib.go"), []byte("package src\n"), 0o644)
	// A file next to the tree that no manifest lists.
	secret := filepath.Join(filepath.Dir(dir), "secret-"+filepath.Base(dir))
	os.WriteFile(secret, []byte("other project"), 0o600)
	t.Cleanup(func() { os.Remove(secret) })

	a := r.enrol("a")
	b := r.enrol("b")
	a.connect(testCaps())
	b.connect(testCaps())

	req := core.JobRequest{ProjectID: "p", SessionID: "s", Dir: dir, Argv: []string{"go", "build"}, Needs: core.JobNeeds{Node: "a"}}
	h := r.run(req)
	spec := a.expectStart()
	base := proto.PathWorkspaces + spec.WorkspaceID

	manifest := base + "/manifest?job=" + spec.JobID
	// The job parameter is required.
	if status, body := a.get(base + "/manifest"); status != http.StatusBadRequest || !strings.Contains(string(body), "job") {
		t.Fatalf("manifest without job: %d %s", status, body)
	}
	status, body := a.get(manifest)
	if status != http.StatusOK {
		t.Fatalf("manifest: %d %s", status, body)
	}
	var m proto.Manifest
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatal(err)
	}
	if m.WorkspaceID != spec.WorkspaceID || len(m.Files) != 2 {
		t.Fatalf("manifest %+v", m)
	}
	hashes := map[string]string{}
	for _, f := range m.Files {
		hashes[f.Path] = f.SHA256
	}
	if hashes["main.go"] != sha("package main\n") || hashes["src/lib.go"] != sha("package src\n") {
		t.Fatalf("manifest entries %+v", m.Files)
	}

	status, body = a.get(base + "/blob/" + hashes["src/lib.go"])
	if status != http.StatusOK || string(body) != "package src\n" {
		t.Fatalf("blob: %d %q", status, body)
	}

	// The manifest is built once per job.
	a.get(manifest)
	if n := builds.Load(); n != 1 {
		t.Fatalf("manifest built %d times for one job", n)
	}

	cases := []struct {
		name string
		node *fakeNode
		path string
		want int
	}{
		{"other node, manifest", b, manifest, http.StatusNotFound},
		{"unknown job", a, base + "/manifest?job=nope", http.StatusNotFound},
		{"other node, blob", b, base + "/blob/" + hashes["main.go"], http.StatusNotFound},
		{"unknown workspace", a, proto.PathWorkspaces + "ws-other/manifest?job=" + spec.JobID, http.StatusNotFound},
		{"hash not in manifest", a, base + "/blob/" + sha("other project"), http.StatusNotFound},
		{"not a hash", a, base + "/blob/main.go", http.StatusBadRequest},
		{"uppercase hash", a, base + "/blob/" + strings.ToUpper(hashes["main.go"]), http.StatusBadRequest},
		{"path traversal", a, base + "/blob/..%2f..%2fetc%2fpasswd", http.StatusBadRequest},
		{"unknown endpoint", a, base + "/files/main.go", http.StatusNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if status, body := tc.node.get(tc.path); status != tc.want {
				t.Fatalf("got %d %q, want %d", status, body, tc.want)
			}
		})
	}

	// A file edited after the manifest was built is refused, and the next
	// manifest request sees the new content.
	os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main // edited\n"), 0o644)
	if status, body := a.get(base + "/blob/" + hashes["main.go"]); status == http.StatusOK {
		t.Fatalf("stale blob served: %q", body)
	}
	status, body = a.get(manifest)
	json.Unmarshal(body, &m)
	fresh := ""
	for _, f := range m.Files {
		if f.Path == "main.go" {
			fresh = f.SHA256
		}
	}
	if status != http.StatusOK || fresh != sha("package main // edited\n") {
		t.Fatalf("manifest after edit: %d %+v", status, m.Files)
	}
	if status, body := a.get(base + "/blob/" + fresh); status != http.StatusOK || string(body) != "package main // edited\n" {
		t.Fatalf("fresh blob: %d %q", status, body)
	}

	// When the job is over, so is the access.
	a.send(proto.MsgJobExit, spec.JobID, proto.JobExit{})
	waitExit(t, h)
	if status, _ := a.get(manifest); status != http.StatusNotFound {
		t.Fatalf("manifest after job end: %d", status)
	}
	if status, _ := a.get(base + "/blob/" + fresh); status != http.StatusNotFound {
		t.Fatalf("blob after job end: %d", status)
	}

	// A later job of the same session reuses the workspace ID and gets a new manifest.
	before := builds.Load()
	h2 := r.run(req)
	spec2 := a.expectStart()
	if spec2.WorkspaceID != spec.WorkspaceID {
		t.Fatal("workspace ID changed between jobs of one session")
	}
	// The first job's ID no longer opens the workspace, the new one's does.
	if status, _ := a.get(manifest); status != http.StatusNotFound {
		t.Fatalf("manifest for the ended job while another is open: %d", status)
	}
	if status, _ := a.get(base + "/manifest?job=" + spec2.JobID); status != http.StatusOK || builds.Load() != before+1 {
		t.Fatalf("second job manifest: %d, builds %d", status, builds.Load()-before)
	}
	a.send(proto.MsgJobExit, spec2.JobID, proto.JobExit{})
	waitExit(t, h2)
}
