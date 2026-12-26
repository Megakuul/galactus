package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestContainerSecretsAndControl(t *testing.T) { inContainers(t, containerSecretsAndControl) }

// The environment of a job arrives whole and is on no command line of the
// machine, and a job cannot tell the helper which process is its container.
func containerSecretsAndControl(t *testing.T, r *Runner) {
	rec := newRecorder()
	secret := "s3cr3t-" + randSuffix()
	value := "first " + secret + "\n#second=\"x\"\n"
	spec := sh("sec", `printf '%s' "$VALUE"; echo 1 > ../run/sec/conmon.pid; ls -a ../run ../run/sec >&2; echo up >&2; read x`)
	spec.Env = map[string]string{"VALUE": value}
	if err := r.Start(spec, rec); err != nil {
		t.Fatal(err)
	}
	defer r.Cancel("sec")
	waitFor(t, 60*time.Second, "the job to run", func() bool { return strings.Contains(rec.output("sec", "stderr"), "up") })
	if got := rec.output("sec", "stdout"); got != value {
		t.Errorf("the value arrived as %q, want %q", got, value)
	}
	if said := rec.output("sec", "stderr"); strings.Contains(said, ".control-") || strings.Contains(said, envFileName) {
		t.Errorf("the job sees what is the helper's:\n%s", said)
	}
	lines, _ := filepath.Glob("/proc/[0-9]*/cmdline")
	for _, p := range lines {
		if b, err := os.ReadFile(p); err == nil && strings.Contains(string(b), secret) {
			t.Errorf("%s holds the secret: %.200q", p, b)
		}
	}
	// The limits still find the container.
	if cg := cgroupFile(t, r, "sec", "cpu.max"); cg == "" || strings.HasPrefix(cg, "max") {
		t.Errorf("cpu.max is %q", cg)
	}
	r.Cancel("sec")
	rec.wait(t, "sec", 60*time.Second)
	tree, _ := r.WorkspaceDir(spec.WorkspaceID)
	if ents, _ := os.ReadDir(filepath.Join(filepath.Dir(tree), "run")); len(ents) != 0 {
		t.Errorf("left behind: %v", ents)
	}
}
