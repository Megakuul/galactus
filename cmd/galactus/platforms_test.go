package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

func TestProjectPlatforms(t *testing.T) {
	win := []string{"windows/amd64", "windows/arm64"}
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{"no flake", map[string]string{"go.mod": "module x"}, nil},
		{"linux only", map[string]string{"flake.nix": `systems = [ "x86_64-linux" ]; # not "aarch64-darwin" yet`},
			append([]string{"darwin/amd64", "darwin/arm64", "linux/arm64"}, win...)},
		{"attribute path", map[string]string{"flake.nix": `devShells.x86_64-linux.default = a; devShells.aarch64-darwin.default = b;`},
			append([]string{"darwin/amd64", "linux/arm64"}, win...)},
		{"from a library", map[string]string{"flake.nix": `flake-utils.lib.eachDefaultSystem (system: if system == "x86_64-linux" then a else b)`}, win},
		{"says nothing", map[string]string{"flake.nix": `outputs = import ./nix;`}, win},
		{"windows tools", map[string]string{"flake.nix": `eachDefaultSystem`, "scoopfile.json": "{}"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			sub := filepath.Join(root, "a", "b")
			for _, d := range []string{filepath.Join(root, ".git"), sub} {
				if err := os.MkdirAll(d, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			for name, text := range tc.files {
				if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if got := projectPlatforms(sub).unprepared(); !slices.Equal(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestProjectFit(t *testing.T) {
	node := func(name, os, arch, nix string) wire.NodeView {
		return wire.NodeView{Node: core.Node{Name: name, Capabilities: proto.Capabilities{OS: os, Arch: arch, Nix: nix}}}
	}
	nodes := []wire.NodeView{node("box", "linux", "amd64", "2.31"), node("mini", "darwin", "arm64", "2.31"), node("bare", "linux", "amd64", ""), node("pc", "windows", "amd64", "")}
	var b strings.Builder
	writeProjectFit(&b, nodes, platforms{flake: true, systems: []string{"linux/amd64"}})
	out := b.String()
	for _, want := range []string{`mini: flake.nix does not name "aarch64-darwin"`, "bare: Nix is not installed", "pc: no Nix on Windows"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "box") {
		t.Errorf("box fits:\n%s", out)
	}
	b.Reset()
	writeProjectFit(&b, nodes, platforms{})
	if b.Len() > 0 {
		t.Errorf("a project without a flake: %s", b.String())
	}
}
