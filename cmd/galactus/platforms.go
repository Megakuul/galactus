package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/megakuul/galactus/internal/agentapi/wire"
)

// platforms is what a project's files say about where its toolchain works.
// It is read from the text, without evaluating anything (that would take nix
// and seconds), so it only claims what is plain to see.
type platforms struct {
	flake bool
	// systems are the platforms flake.nix names, as GOOS/GOARCH; nil when it
	// names none or takes them from a library.
	systems []string
	// windows: the project lists its Windows tools (scoopfile.json).
	windows bool
}

var nixSystems = map[string]string{
	"x86_64-linux": "linux/amd64", "aarch64-linux": "linux/arm64",
	"x86_64-darwin": "darwin/amd64", "aarch64-darwin": "darwin/arm64",
}

var (
	nixSystemRe = regexp.MustCompile(`\b(x86_64|aarch64)-(linux|darwin)\b`)
	// Ways to get the list of systems from elsewhere.
	nixSystemsLibRe = regexp.MustCompile(`eachDefaultSystem|flakeExposed|nix-systems|defaultSystems|allSystems|lib\.platforms|lib\.systems|import +systems|inputs\.systems`)
	nixCommentRe    = regexp.MustCompile(`(?m)(^|\s)#.*$`)
)

// projectPlatforms looks at the nearest flake.nix at or above dir inside the
// working tree, the one a job in dir would use.
func projectPlatforms(dir string) platforms {
	var p platforms
	root := gitRoot(dir)
	if root == "" {
		return p
	}
	exists := func(name string) bool {
		fi, err := os.Stat(filepath.Join(root, name))
		return err == nil && fi.Mode().IsRegular()
	}
	p.windows = exists("scoopfile.json") || exists(".vsconfig")
	for d := dir; ; d = filepath.Dir(d) {
		if b, err := os.ReadFile(filepath.Join(d, "flake.nix")); err == nil {
			p.flake = true
			text := nixCommentRe.ReplaceAllString(string(b), "")
			if nixSystemsLibRe.MatchString(text) {
				return p
			}
			for _, s := range nixSystemRe.FindAllString(text, -1) {
				if g := nixSystems[s]; !slices.Contains(p.systems, g) {
					p.systems = append(p.systems, g)
				}
			}
			return p
		}
		if d == root || d == filepath.Dir(d) {
			return p
		}
	}
}

// unprepared lists the platforms a job would find no toolchain on.
func (p platforms) unprepared() []string {
	var out []string
	if len(p.systems) > 0 {
		for _, g := range nixSystems {
			if !slices.Contains(p.systems, g) {
				out = append(out, g)
			}
		}
	}
	if p.flake && !p.windows {
		out = append(out, "windows/amd64", "windows/arm64")
	}
	slices.Sort(out)
	return out
}

// writeProjectFit says under the table what this project lacks to run on
// each machine, and what would change that.
func writeProjectFit(w io.Writer, nodes []wire.NodeView, p platforms) {
	if !p.flake {
		return
	}
	missing := p.unprepared()
	var lines []string
	for _, n := range nodes {
		c := n.Capabilities
		g := platform(n.Capabilities)
		g = strings.TrimSuffix(g, " vm")
		switch {
		case c.OS == "":
		case c.OS == "windows" && slices.Contains(missing, g):
			lines = append(lines, fmt.Sprintf("%s: no Nix on Windows, and the project has no scoopfile.json that lists its tools there", n.Name))
		case c.OS != "windows" && c.Nix == "":
			lines = append(lines, n.Name+": Nix is not installed there, so jobs get no tools from flake.nix")
		case slices.Contains(missing, g):
			for sys, name := range nixSystems {
				if name == g {
					lines = append(lines, fmt.Sprintf("%s: flake.nix does not name %q; add it to the systems of the devShell to use this machine", n.Name, sys))
				}
			}
		}
	}
	if len(lines) == 0 {
		return
	}
	fmt.Fprintln(w, "\nThis project's toolchain is not set up for:")
	for _, l := range lines {
		fmt.Fprintln(w, "  "+l)
	}
}
