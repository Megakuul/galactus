package probe

import (
	"os"
	"os/exec"
	"path/filepath"
)

// hostFS is the machine as the probe sees it: a file tree, an environment
// and a PATH. The probe reads the real ones through the package variable
// host; tests build a fixture tree in a temporary directory instead, which
// is the only way to exercise NVIDIA, Intel and SoC code paths on a machine
// that has none of that hardware.
type hostFS struct {
	// root is prepended to every absolute path, including paths that come
	// from environment variables and from manifest files.
	root     string
	getenv   func(string) string
	lookPath func(string) (string, error)
}

var host = hostFS{getenv: os.Getenv, lookPath: exec.LookPath}

func (h hostFS) p(path string) string {
	if h.root == "" {
		return path
	}
	return filepath.Join(h.root, path)
}

func (h hostFS) env(key string) string {
	if h.getenv == nil {
		return ""
	}
	return h.getenv(key)
}

func (h hostFS) hasTool(name string) bool {
	if h.lookPath == nil {
		return false
	}
	_, err := h.lookPath(name)
	return err == nil
}

func (h hostFS) exists(path string) bool {
	_, err := os.Stat(h.p(path))
	return err == nil
}
