package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The scripts of `galactus blender` in Blender itself, the way the command runs
// them: node materials are baked, and faults are found. Needs Blender, see
// TestShrinkInBlender.
func TestLookInBlender(t *testing.T) {
	if _, err := exec.LookPath("blender"); err != nil {
		t.Skip("no Blender here")
	}
	out, look := t.TempDir(), t.TempDir()
	script := filepath.Join(t.TempDir(), "build.py")
	if err := os.WriteFile(script, []byte(`
import bpy, os, sys
sys.path.insert(0, os.environ["SCRIPTS"])
from galactus_blender import bake
bpy.ops.wm.read_factory_settings(use_empty=True)
mat = bpy.data.materials.new("noisy")
if not mat.node_tree:
    mat.use_nodes = True
t = mat.node_tree
p = next(n for n in t.nodes if n.type == "BSDF_PRINCIPLED")
noise = t.nodes.new("ShaderNodeTexNoise")
t.links.new(noise.outputs["Color"], p.inputs["Base Color"])
t.links.new(noise.outputs[0], p.inputs["Roughness"])
objs = []
for i, at in enumerate([(0, 0, 0.5), (0.9, 0.02, 0.52), (0, 0, 9)]):
    bpy.ops.mesh.primitive_cube_add(size=1, location=at)
    o = bpy.context.object
    o.name = ["body", "arm", "lost"][i]
    o.data.materials.append(mat)
    objs.append(o)
objs[0].modifiers.new("bevel", "BEVEL").width = 0.05
bake(objs[:2], "box", size=256, samples=4)
bpy.ops.export_scene.gltf(filepath=os.environ["OUT"] + "/box.glb", export_apply=True)
`), 0o644); err != nil {
		t.Fatal(err)
	}
	scripts, err := filepath.Abs("blender")
	if err != nil {
		t.Fatal(err)
	}
	blender := func(args ...string) {
		t.Helper()
		c := exec.Command("blender", append([]string{"-b", "-noaudio", "--factory-startup", "--python-exit-code", "3", "-P"}, args...)...)
		c.Env = append(os.Environ(), "OUT="+out, "SCRIPTS="+scripts, "LOOK_NEAR=arm,wing")
		if b, err := c.CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, b[max(0, len(b)-3000):])
		}
	}
	blender(script)
	blender(filepath.Join(scripts, "look.py"), "--", look, filepath.Join(out, "box.glb"))
	var rs []lookReport
	b, err := os.ReadFile(filepath.Join(look, "report.json"))
	if err == nil {
		err = json.Unmarshal(b, &rs)
	}
	if err != nil || len(rs) != 1 {
		t.Fatalf("%s: %v", b, err)
	}
	r, notes := rs[0], strings.Join(rs[0].Notes, "\n")
	if r.Objects != 3 || r.Textures < 3 || r.Largest != 256 || len(r.Pictures) != 4 {
		t.Errorf("%+v", r)
	}
	if !strings.Contains(notes, "not touching the rest: lost") || !strings.Contains(notes, "1 of 2 materials have no texture") || !strings.Contains(notes, "no object is called: wing") || strings.Contains(notes, "backs of faces") {
		t.Errorf("notes: %s", notes)
	}
	for _, p := range r.Pictures {
		if m, err := readImage(filepath.Join(look, p)); err != nil || m.Bounds().Dx() < 600 {
			t.Errorf("%s: %v", p, err)
		}
	}
}
