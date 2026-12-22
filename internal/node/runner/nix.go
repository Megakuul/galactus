package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/megakuul/galactus/internal/proto"
)

// helperInJob is where a job finds the helper binary. Containers get it
// mounted at a fixed path; native jobs use the real one.
const helperInContainer = "/.galactus-helper"

// wantNix decides whether the job's command runs inside the project's flake
// devShell (requirement R8.1) and returns the directory of the flake.
func (r *Runner) wantNix(spec proto.JobSpec, tree, dir string) (bool, string, error) {
	if spec.Toolchain == proto.ToolchainNone {
		return false, "", nil
	}
	if spec.Toolchain != proto.ToolchainAuto && spec.Toolchain != proto.ToolchainNix {
		return false, "", fmt.Errorf("unknown toolchain %q", spec.Toolchain)
	}
	// The nearest flake.nix at or above the working directory, inside the tree.
	flake := ""
	for d := dir; ; d = filepath.Dir(d) {
		if fi, err := os.Stat(filepath.Join(d, "flake.nix")); err == nil && fi.Mode().IsRegular() {
			flake = d
			break
		}
		if d == tree || len(d) <= len(tree) {
			break
		}
	}
	switch {
	case flake != "" && r.nix != "":
		return true, flake, nil
	case spec.Toolchain == proto.ToolchainNix && r.nix == "":
		return false, "", errors.New("the job requires the nix toolchain but nix is not installed on this node")
	case spec.Toolchain == proto.ToolchainNix:
		return false, "", errors.New("the job requires the nix toolchain but the workspace has no flake.nix")
	}
	return false, "", nil
}

// EnvNixFresh, set to "1" in a job's environment, makes the job evaluate
// the flake again instead of using the cached dev environment.
const EnvNixFresh = "GALACTUS_NIX_FRESH"

// nixArgv wraps argv in the flake's dev environment (see nixEnvMain). The
// wrapper creates the ready file the moment the environment exists, which
// is how the runner knows when "preparing" ends.
func (r *Runner) nixArgv(cacheDir, key, flakeDir, ready string, argv []string) []string {
	helper := r.cfg.HelperPath
	if r.launcher.info().Isolation == "container" {
		helper = helperInContainer
	}
	return append([]string{helper, helperNixEnv, cacheDir, key, ready, r.nix, flakeDir, "--"}, argv...)
}

// nixEnvKey identifies the dev environment of a flake: a hash of flake.nix,
// flake.lock and every other .nix file of the flake directory the manifest
// lists, plus the pinned-toolchain files flakes commonly read. Hashing the
// whole source instead would be exact, but then every edit of the project
// would evaluate the flake again, which is the cost this cache removes. A
// devShell that depends on some other file is refreshed with EnvNixFresh.
func nixEnvKey(nix, tree, flakeDir string, files []string) string {
	rel, _ := filepath.Rel(tree, flakeDir)
	rel = filepath.ToSlash(rel)
	names := map[string]bool{"flake.nix": true, "flake.lock": true, "rust-toolchain": true, "rust-toolchain.toml": true}
	prefix := ""
	if rel != "." {
		prefix = rel + "/"
	}
	for _, f := range files {
		if in, ok := strings.CutPrefix(f, prefix); ok && strings.HasSuffix(in, ".nix") {
			names[in] = true
		}
	}
	sorted := make([]string, 0, len(names))
	for n := range names {
		sorted = append(sorted, n)
	}
	sort.Strings(sorted)
	h := sha256.New()
	fmt.Fprintf(h, "v1\x00%s\x00%s/%s\x00%s\x00", nix, runtime.GOOS, runtime.GOARCH, rel)
	for _, n := range sorted {
		b, err := os.ReadFile(filepath.Join(flakeDir, filepath.FromSlash(n)))
		if err != nil {
			continue
		}
		fmt.Fprintf(h, "%s\x00%d\x00", n, len(b))
		h.Write(b)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// prepareFlakeSource returns the directory nix should read the flake from.
//
// The working tree on a node holds build outputs next to the sources, and
// nix copies a flake directory that is not a git repository into the store
// wholesale, target/ and node_modules/ included, every time anything
// changes. So nix is pointed at a shadow directory that hard-links exactly
// the files the manifest lists. (Making the tree a git repository instead
// would have the same effect for nix but would change what `go build`,
// `cargo` and friends see.) When the file list is unknown the tree itself
// is used.
func (r *Runner) flakeShadow(tree string, files []string) (string, error) {
	if files == nil {
		return tree, nil
	}
	shadow := filepath.Join(filepath.Dir(tree), "flake-src")
	if err := os.MkdirAll(shadow, 0o700); err != nil {
		return "", err
	}
	want := make(map[string]struct{}, len(files))
	for _, f := range files {
		want[filepath.FromSlash(f)] = struct{}{}
	}
	// Drop what the manifest no longer lists.
	var dirs []string
	err := filepath.WalkDir(shadow, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(shadow, p)
		if rel == "." {
			return nil
		}
		if d.IsDir() {
			dirs = append(dirs, p)
			return nil
		}
		if _, ok := want[rel]; !ok {
			return os.Remove(p)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		os.Remove(dirs[i]) // fails, as intended, when not empty
	}
	for rel := range want {
		src, dst := filepath.Join(tree, rel), filepath.Join(shadow, rel)
		sfi, err := os.Lstat(src)
		if err != nil {
			continue
		}
		dfi, derr := os.Lstat(dst)
		if sfi.Mode()&fs.ModeSymlink != 0 {
			target, err := os.Readlink(src)
			if err != nil {
				continue
			}
			if derr == nil {
				if cur, err := os.Readlink(dst); err == nil && cur == target {
					continue
				}
				os.RemoveAll(dst)
			}
			if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
				return "", err
			}
			if err := os.Symlink(target, dst); err != nil {
				return "", err
			}
			continue
		}
		if !sfi.Mode().IsRegular() {
			continue
		}
		if derr == nil {
			if os.SameFile(sfi, dfi) {
				continue
			}
			os.RemoveAll(dst)
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return "", err
		}
		if err := os.Link(src, dst); err != nil {
			return "", err
		}
	}
	return shadow, nil
}

// shadowFlakeDir maps the flake directory inside the tree to the shadow.
func shadowFlakeDir(tree, shadow, flakeDir string) string {
	rel, err := filepath.Rel(tree, flakeDir)
	if err != nil || strings.HasPrefix(rel, "..") {
		return flakeDir
	}
	return filepath.Join(shadow, rel)
}

// nixLimits is the NIX_CONFIG of a job: what it had before, and its share of
// the cores. Builds do not run in the job but in the nix daemon, outside of
// the job's cgroup, and the daemon's defaults are every core for each of many
// builds at once. It takes these two settings from every client. They bound
// what a build is told to use: a program that ignores it (a virtual machine),
// and memory, are only bounded by limits on the daemon itself, which take root
// (services.galactus-node.nixDaemon in nix/node-module.nix).
func nixLimits(config string, cores float64) string {
	total := max(1, int(cores))
	builds := 1
	if total >= 4 {
		builds = 2
	}
	if config != "" && !strings.HasSuffix(config, "\n") {
		config += "\n"
	}
	return config + fmt.Sprintf("max-jobs = %d\ncores = %d\n", builds, total/builds)
}
