// Package golock holds a test only: gobuild-nix.lock must name the packages of
// this repository and the imports between them. The Nix build gives a package
// nothing but what the lock names, so a missing one stops the build, and with
// it the update of the server, while `go build` and `go vet` see nothing.
package golock

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const module = "github.com/megakuul/galactus/"

var (
	header = regexp.MustCompile(`^\[package\."?([^"\]]+)"?\]$`)
	quoted = regexp.MustCompile(`"([^"]+)"`)
)

func TestLockNamesEveryImport(t *testing.T) {
	data, err := os.ReadFile("../../gobuild-nix.lock")
	if errors.Is(err, fs.ErrNotExist) {
		t.Skip("no lock here; the Nix checks compare it themselves (go-lock)")
	}
	if err != nil {
		t.Fatal(err)
	}
	have := map[string][]string{}
	current := ""
	for line := range strings.Lines(string(data)) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			current = ""
			if m := header.FindStringSubmatch(line); m != nil {
				current = m[1]
				have[current] = nil
			}
		} else if current != "" && strings.HasPrefix(line, "require") {
			for _, m := range quoted.FindAllStringSubmatch(line, -1) {
				have[current] = append(have[current], m[1])
			}
		}
	}
	if len(have) == 0 {
		t.Fatal("no packages found in gobuild-nix.lock; has its format changed?")
	}

	var missing []string
	for _, goos := range []string{"linux", "darwin", "windows"} {
		cmd := exec.Command("go", "list", "-e", "-json=ImportPath,Imports", "./cmd/...", "./internal/...")
		cmd.Dir = "../.."
		cmd.Env = append(os.Environ(), "GOOS="+goos, "GOARCH=amd64", "CGO_ENABLED=0")
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("go list for %s: %v", goos, err)
		}
		for dec := json.NewDecoder(strings.NewReader(string(out))); dec.More(); {
			var p struct {
				ImportPath string
				Imports    []string
			}
			if err := dec.Decode(&p); err != nil {
				t.Fatal(err)
			}
			require, ok := have[p.ImportPath]
			if !ok {
				missing = append(missing, p.ImportPath)
			}
			for _, i := range p.Imports {
				if strings.HasPrefix(i, module) && !slices.Contains(require, i) {
					missing = append(missing, p.ImportPath+" -> "+i)
				}
			}
		}
	}
	slices.Sort(missing)
	if missing = slices.Compact(missing); len(missing) > 0 {
		t.Fatalf("gobuild-nix.lock is out of date, the Nix build would fail; run: nix run path:.#update-go-lock\nmissing:\n  %s",
			strings.Join(missing, "\n  "))
	}
}
