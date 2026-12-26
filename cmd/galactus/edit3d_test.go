package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/agentapi"
	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/model3d"
)

func TestEdit3D(t *testing.T) {
	make3dPause = time.Millisecond
	s := &sculptor{file: glb(strings.Replace(tankDoc, `{`, `{"nodes":[{"name":"hull","mesh":0},{"name":"turret","mesh":0},{"name":"root"}],"skins":[{"joints":[0,2]}],"animations":[{"name":"walk"},{"name":"raises a hand","samplers":[7]}],`, 1))}
	h := newHarnessWith(t, func(_ *harness, d *agentapi.Deps) {
		d.Models3D = &model3d.Service{Maker: s, Settings: &account3D{in: true}, KV: memKV{}, Poll: time.Millisecond}
	})
	os.WriteFile(filepath.Join(h.dir, "in.glb"), glb(tankDoc), 0o644)
	os.WriteFile(filepath.Join(h.dir, "no.glb"), []byte("not a model"), 0o644)
	run := func(args ...string) (int, string, string) { return h.run(t, append([]string{"edit3d"}, args...)...) }

	code, out, errOut := run("--out", "out.glb", "--rig", "biped", "--move", "walk", "--move", "wave 2.5s: raises a hand", "in.glb")
	// import, skeleton, walk, the words, and their movement
	if code != 0 || out != "out.glb\n" || !strings.Contains(errOut, "2 parts: hull, turret") || !strings.Contains(errOut, "2 bones, 2 movements: walk, wave") || !strings.HasSuffix(strings.Join(s.edits, ";"), " 5") {
		t.Fatalf("%d %q %s %v", code, out, errOut, s.edits)
	}
	if b, err := os.ReadFile(filepath.Join(h.dir, "out.glb")); err != nil || !strings.Contains(string(b), `"samplers":[7]`) || strings.Contains(string(b), "raises a hand") {
		t.Errorf("the file: %q %v", b, err)
	}
	if code, out, _ := run("--moves", "biped"); code != 0 || !strings.Contains(out, "preset:biped:walk\tWalk") {
		t.Errorf("moves: %d %s", code, out)
	}
	for want, args := range map[int][]string{
		wire.ExitConflict: {"--out", "out.glb", "--parts", "simple", "in.glb"},
		wire.ExitNotFound: {"--out", "b.glb", "--parts", "simple", "gone.glb"},
	} {
		if code, _, errOut := run(args...); code != want {
			t.Errorf("%v: %d %s", args, code, errOut)
		}
	}
	for _, args := range [][]string{{"in.glb"}, {"--out", "b.glb", "in.glb"}, {"--out", "b.glb", "--parts", "tiny", "in.glb"}, {"--out", "b.glb", "--parts", "simple", "no.glb"},
		{"--out", "b.glb", "--rig", "biped", "--move", "wave: no time", "in.glb"}, {"--out", "b.glb", "--parts", "simple", "--rig", "biped", "in.glb"}} {
		if code, _, _ := run(args...); code != wire.ExitUsage {
			t.Errorf("%v: %d", args, code)
		}
	}
	if len(s.edits) != 1 {
		t.Errorf("ordered %v", s.edits)
	}
}
