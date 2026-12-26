package runner

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// lookPathIn resolves argv[0] the way a shell started in dir with the job's
// environment would: relative names with a separator against dir, bare names
// against the job's PATH if it sets one.
func lookPathIn(name, dir string, env map[string]string) (string, error) {
	if filepath.IsAbs(name) {
		return name, nil
	}
	if strings.ContainsAny(name, `/\`) {
		return filepath.Join(dir, name), nil
	}
	if p, ok := env["PATH"]; ok {
		for _, d := range filepath.SplitList(p) {
			if d == "" {
				d = "."
			}
			if !filepath.IsAbs(d) {
				d = filepath.Join(dir, d)
			}
			if runtime.GOOS == "windows" {
				// Knows which endings make a program there: cmd is cmd.exe.
				if cand, err := exec.LookPath(filepath.Join(d, name)); err == nil {
					return cand, nil
				}
				continue
			}
			cand := filepath.Join(d, name)
			if fi, err := os.Stat(cand); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
				return cand, nil
			}
		}
		return "", fmt.Errorf("%s: not found in the job's PATH", name)
	}
	p, err := exec.LookPath(name)
	if err != nil {
		return "", fmt.Errorf("%s: command not found on this node", name)
	}
	return p, nil
}
