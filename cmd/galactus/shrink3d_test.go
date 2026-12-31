package main

import (
	"encoding/binary"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/agentapi/wire"
)

func TestModelsList(t *testing.T) {
	list := withModel("", "Iron Golem", "| Iron Golem | `assets/models/iron-golem.glb` | 50000 | 5M | x | d |")
	if !strings.HasPrefix(list, "# 3D models") || modelAt(list, "assets/models/iron-golem.glb") != "Iron Golem" {
		t.Fatalf("%s", list)
	}
	list = withModel(list, "Hase", "| Hase | `assets/models/hase.glb` | 9 | 1M | x | d |")
	list = withModel(list, "iron golem", "| iron golem | `assets/models/iron-golem.glb` | 70000 | 7M | x | d |")
	if strings.Count(list, "olem.glb") != 1 || !strings.Contains(list, "70000") || modelAt(list, "assets/models/hase.glb") != "Hase" {
		t.Errorf("a second version is not in the place of the first:\n%s", list)
	}
	if !strings.HasSuffix(list, "| Hase | `assets/models/hase.glb` | 9 | 1M | x | d |\n") {
		t.Errorf("the table is broken:\n%s", list)
	}
	// What people wrote around the table stays.
	own := withModel("# Our models\n\nBig ones.\n", "A", "| A | `a.glb` | 1 | 1 | x | d |")
	if !strings.HasPrefix(own, "# Our models\n\nBig ones.\n\n| Name |") || modelAt(own, "a.glb") != "A" {
		t.Errorf("%s", own)
	}
}

func TestModelFileName(t *testing.T) {
	for name, want := range map[string]string{"Iron Golem": "iron-golem", "Kleiner Döner | König": "kleiner-doener-koenig", "Do\u0308ner": "doener", "Café №7": "cafe-7", "龍": "龍", "...": ""} {
		if got := fileName(name); got != want {
			t.Errorf("%q: %q, want %q", name, got, want)
		}
	}
}

func TestShrink3DRefuses(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	put := func(name, text string) string {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	whole := put("whole.glb", string(glb(tankDoc)))
	put("cut.glb", string(glb(tankDoc))[:40])
	put("model.zip", "PK")
	put(modelsFile, withModel("", "Hase", "| Hase | `assets/models/golem.glb` | 9 | 1M | x | d |"))
	for want, all := range map[int][][]string{
		wire.ExitUsage: {
			{"whole.glb"}, {"--name", "...", "whole.glb"}, {"--name", "Golem"}, {"--name", "Golem", "model.zip"},
			{"--name", "Golem", "--texture", "1000", "whole.glb"}, {"--name", "Golem", "--faces", "3", "whole.glb"},
			{"--name", "Golem", "--out", "x.fbx", "whole.glb"}, {"--name", "Golem", "--out", "../x.glb", "whole.glb"},
			{"--name", "Golem", "--out", whole, "whole.glb"},
		},
		wire.ExitNotFound: {{"--name", "Golem", "none.glb"}, {"--name", "Golem", "cut.glb"}},
		wire.ExitConflict: {{"--name", "Golem", "whole.glb"}}, // that file is the Hase
	} {
		for _, args := range all {
			var errs strings.Builder
			a := &app{stdout: &strings.Builder{}, stderr: &errs, getwd: func() (string, error) { return dir, nil }}
			if code := a.cmdShrink3D(args); code != want {
				t.Errorf("%q: exit %d, want %d: %s", args, code, want, errs.String())
			}
		}
	}
}

// The script itself, with models built in ways that once came out black or
// not at all. Needs Blender:
//
//	galactus run --os linux -- nix shell nixpkgs#blender nixpkgs#go -c env CGO_ENABLED=0 TMPDIR=/tmp go test ./cmd/galactus -run InBlender -v
func TestShrinkInBlender(t *testing.T) {
	if _, err := exec.LookPath("blender"); err != nil {
		t.Skip("no Blender here")
	}
	script, err := filepath.Abs("shrink/shrink.py")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	blender := func(t *testing.T, args ...string) {
		t.Helper()
		c := exec.Command("blender", append([]string{"-b", "-noaudio", "--factory-startup", "-t", "4", "--python-exit-code", "3", "-P"}, args...)...)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out[max(0, len(out)-2000):])
		}
	}
	blender(t, "shrink/models.py", "--", dir)
	for name, parts := range map[string]int{"plain": 1, "large": 1, "tiny": 1, "mirrored": 1, "beating": 1, "wheels": 5} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			out := t.TempDir()
			blender(t, script, "--", filepath.Join(dir, name+".glb"), out, `{"faces":4000,"texture":512,"webp":false,"draco":false}`)
			var r shrinkReport
			b, err := os.ReadFile(filepath.Join(out, "report.json"))
			if err == nil {
				err = json.Unmarshal(b, &r)
			}
			if err != nil {
				t.Fatal(err)
			}
			if r.Before.Triangles < 30000 || r.After.Triangles > 4100 || r.Before.Parts != parts || r.After.Parts != parts {
				t.Errorf("before %+v, after %+v", r.Before, r.After)
			}
			for view, d := range r.Difference {
				if d[0] > 4 || d[1] > 1.5 {
					t.Errorf("%s: %.1f %% in colour, %.1f %% of the outline", view, d[0], d[1])
				}
			}
		})
	}
}

func glb(doc string) []byte {
	for len(doc)%4 != 0 {
		doc += " "
	}
	b := []byte("glTF")
	b = binary.LittleEndian.AppendUint32(b, 2)
	b = binary.LittleEndian.AppendUint32(b, uint32(20+len(doc)))
	b = binary.LittleEndian.AppendUint32(b, uint32(len(doc)))
	return append(append(b, "JSON"...), doc...)
}

const tankDoc = `{"meshes":[{"primitives":[{"attributes":{"POSITION":0},"indices":1}]}],"accessors":[{"count":9},{"count":36}],"materials":[{}],"images":[{},{}]}`
