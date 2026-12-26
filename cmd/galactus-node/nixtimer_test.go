//go:build linux

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestNixUpdateTimer runs nix/node-update.sh with stand-ins for nix, systemd
// and the helper: what it switches to, when it leaves the machine alone, and
// the way back.
func TestNixUpdateTimer(t *testing.T) {
	for _, tool := range []string{"bash", "jq", "flock"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("no %s", tool)
		}
	}
	script, err := filepath.Abs("../../nix/node-update.sh")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(script); err != nil {
		t.Skip("not in a checkout")
	}
	commit := strings.Repeat("ab", 20)
	type machine struct {
		release   string
		jobs      int
		current   string // the system that runs: base, old or other
		applied   bool   // "old" is what the timer made of base before
		failed    bool
		connects  string // the systems with which the node connects
		breaks    bool   // switching to the new system fails
		wantRuns  string // the system that runs in the end
		wantSays  string
		wantFail  bool
		wantKnown bool // the version is not tried again
	}
	news := fmt.Sprintf(`{"version":"v2","commit":%q,"released":2,"newer":true}`, commit)
	for name, m := range map[string]machine{
		"nothing newer":           {release: `{"version":"v1","commit":"` + commit + `","newer":false}`, current: "base", connects: "base new", wantRuns: "base"},
		"bad signature":           {release: "", current: "base", connects: "base new", wantRuns: "base", wantFail: true},
		"odd revision":            {release: `{"version":"v2","commit":"main; true","newer":true}`, current: "base", connects: "base new", wantRuns: "base", wantFail: true, wantSays: "names no revision"},
		"update":                  {release: news, current: "base", connects: "base new", wantRuns: "new", wantSays: "updated"},
		"update after an update":  {release: news, current: "old", applied: true, connects: "old new", wantRuns: "new", wantSays: "updated"},
		"unused changes":          {release: news, current: "other", connects: "other new", wantRuns: "other", wantFail: true, wantSays: "nixos-rebuild switch first"},
		"jobs are running":        {release: news, jobs: 1, current: "base", connects: "base new", wantRuns: "base", wantSays: "waits for the running jobs"},
		"does not connect":        {release: news, current: "base", connects: "base", wantRuns: "base", wantFail: true, wantSays: "going back", wantKnown: true},
		"does not switch":         {release: news, current: "base", connects: "base new", breaks: true, wantRuns: "base", wantFail: true, wantSays: "going back", wantKnown: true},
		"nobody connects anymore": {release: news, current: "base", connects: "", wantRuns: "base", wantFail: true, wantSays: "trying again later"},
		"known not to work":       {release: news, current: "base", failed: true, connects: "base new", wantRuns: "base", wantSays: "did not work here before", wantKnown: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			write := func(name, text string) string {
				p := filepath.Join(dir, name)
				os.MkdirAll(filepath.Dir(p), 0o755)
				if err := os.WriteFile(p, []byte(text), 0o755); err != nil {
					t.Fatal(err)
				}
				return p
			}
			status := func(connected bool) string {
				return fmt.Sprintf(`{"pid":%d,"connected":%v,"running_jobs":%d}`, os.Getpid(), connected, m.jobs)
			}
			for _, s := range []string{"base", "old", "other", "new"} {
				fail := ""
				if s == "new" && m.breaks {
					fail = "exit 1\n"
				}
				write(s+"/bin/switch-to-configuration", "#!/bin/sh\nln -sfn "+filepath.Join(dir, s)+" "+filepath.Join(dir, "current")+"\n"+fail)
			}
			os.Symlink(filepath.Join(dir, m.current), filepath.Join(dir, "current"))
			write("status.json", status(true))
			if m.applied {
				write("state/applied", filepath.Join(dir, "base")+" "+filepath.Join(dir, m.current)+"\n")
			}
			if m.failed {
				write("state/failed", commit+"\n")
			}
			helper := write("helper", "#!/bin/sh\n[ -n '"+m.release+"' ] || { echo not signed >&2; exit 1; }\necho '"+m.release+"'\n")
			write("tools/nix", `#!/bin/sh
case "$*" in
*"--override-input galactus github:x/y/`+commit+` "*) echo `+filepath.Join(dir, "new")+` ;;
*--override-input*) exit 1 ;;
*) echo `+filepath.Join(dir, "base")+` ;;
esac
`)
			write("tools/nix-env", "#!/bin/sh\n")
			write("tools/runuser", "#!/bin/sh\n[ \"$2\" = checker ] || { echo \"runs as $2\" >&2; exit 1; }\nshift 3\nexec \"$@\"\n")
			// The helper starts with the system that is current.
			write("tools/systemctl", `#!/bin/sh
case "$*" in *restart*) ;; *) exit 0 ;; esac
case " `+m.connects+` " in
*" $(basename "$(readlink `+filepath.Join(dir, "current")+`)") "*) echo '`+status(true)+`' ;;
*) echo '`+status(false)+`' ;;
esac >`+filepath.Join(dir, "status.json")+"\n")
			write("tools/sleep", "#!/bin/sh\n")
			cmd := exec.Command("bash", "-euo", "pipefail", script)
			cmd.Env = append(os.Environ(), "PATH="+filepath.Join(dir, "tools")+":"+os.Getenv("PATH"),
				"FLAKE=/etc/nixos", "ATTRIBUTE=host", "INPUT=galactus", "REPOSITORY=github:x/y", "NODE_USER=alice", "CHECK_USER=checker", "HELPER="+helper,
				"STATUS="+filepath.Join(dir, "status.json"), "STATE="+filepath.Join(dir, "state"), "CURRENT_SYSTEM="+filepath.Join(dir, "current"),
				"POSTPONE_MINUTES=60", "HEALTH_SECONDS=3")
			b, err := cmd.CombinedOutput()
			out := string(b)
			if (err != nil) != m.wantFail || !strings.Contains(out, m.wantSays) {
				t.Errorf("%v\n%s", err, out)
			}
			if l, _ := os.Readlink(filepath.Join(dir, "current")); filepath.Base(l) != m.wantRuns {
				t.Errorf("runs %s, want %s\n%s", filepath.Base(l), m.wantRuns, out)
			}
			known, _ := os.ReadFile(filepath.Join(dir, "state/failed"))
			if (strings.TrimSpace(string(known)) == commit) != m.wantKnown {
				t.Errorf("remembered as failed: %q", known)
			}
		})
	}
}
