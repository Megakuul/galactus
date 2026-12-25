package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// What jobs left in the Nix store
//
// The dev environment of a project is often larger than its workspace, and it
// stays in the store when the workspace goes. The store also belongs to the
// machine's user, whose own paths need not be protected by a root (everything
// `nix shell` ever fetched, for one), so a plain `nix store gc` is out of the
// question. The runner therefore writes down which environments it made, and
// when the disk runs short it deletes those no workspace uses any more, as
// much as is missing and nothing else: only what such an environment consists
// of, only what Nix itself calls dead (no root, no running program), and not
// what any other path in the store refers to.
//
// What the user fetched as well, has no root for and nothing refers to cannot
// be told apart. It goes too, and Nix fetches it again when it is asked for.

// shellsName is the list of environments, the longest unused first.
const shellsName = ".nix-shells"

// The link it is read from is writable for jobs, hence the check.
var shellPathRe = regexp.MustCompile(`^/nix/store/[0-9a-z]{32}-[A-Za-z0-9+._?=-]*-env$`)

func nixEnvDir(wsRoot string) string {
	return filepath.Join(wsRoot, "home", ".cache", "galactus-nix-env")
}

// shellOf is the store path of a workspace's dev environment, or "".
func shellOf(wsRoot string) string {
	dir := nixEnvDir(wsRoot)
	p := filepath.Join(dir, "profile")
	for range 2 { // profile -> profile-1-link -> the store
		t, err := os.Readlink(p)
		if err != nil {
			return ""
		}
		if shellPathRe.MatchString(t) {
			return t
		}
		p = filepath.Join(dir, filepath.Base(t))
	}
	return ""
}

// noteShells puts the environments of these workspaces at the end of the list
// and returns it.
func (r *Runner) noteShells(wsRoots ...string) []string {
	r.shellsMu.Lock()
	defer r.shellsMu.Unlock()
	old := r.readShells()
	list := slices.Clone(old)
	for _, ws := range wsRoots {
		if s := shellOf(ws); s != "" {
			list = append(slices.DeleteFunc(list, func(x string) bool { return x == s }), s)
		}
	}
	if !slices.Equal(old, list) {
		r.writeShells(list)
	}
	return list
}

func (r *Runner) forgetShells(gone map[string]bool) {
	r.shellsMu.Lock()
	defer r.shellsMu.Unlock()
	r.writeShells(slices.DeleteFunc(r.readShells(), func(s string) bool { return gone[s] }))
}

func (r *Runner) readShells() []string {
	b, _ := os.ReadFile(filepath.Join(r.cfg.WorkRoot, shellsName))
	return slices.DeleteFunc(strings.Fields(string(b)), func(s string) bool { return !shellPathRe.MatchString(s) })
}

func (r *Runner) writeShells(list []string) {
	p := filepath.Join(r.cfg.WorkRoot, shellsName)
	err := os.WriteFile(p+".tmp", []byte(strings.Join(list, "\n")+"\n"), 0o600)
	if err == nil {
		err = os.Rename(p+".tmp", p)
	}
	if err != nil {
		r.cfg.Logf("list of dev environments: %v", err)
	}
}

// FreeShells deletes dev environments no workspace uses any more until about
// missing bytes are free, and returns how much that was.
func (r *Runner) FreeShells(ctx context.Context, missing uint64) (uint64, error) {
	_, work, ok1 := diskSpace(r.cfg.WorkRoot)
	_, store, ok2 := diskSpace("/nix/store")
	if r.nix == "" || !ok1 || !ok2 || work != store {
		return 0, nil // the store is on another disk
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	return r.freeShells(ctx, missing)
}

func (r *Runner) freeShells(ctx context.Context, missing uint64) (uint64, error) {
	var workspaces, used []string
	ents, err := os.ReadDir(r.cfg.WorkRoot)
	if err != nil {
		return 0, err
	}
	for _, e := range ents {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			workspaces = append(workspaces, filepath.Join(r.cfg.WorkRoot, e.Name()))
		}
	}
	list := r.noteShells(workspaces...)
	for _, ws := range workspaces {
		if s := shellOf(ws); s != "" {
			used = append(used, s)
		}
	}
	unused := slices.DeleteFunc(list, func(s string) bool { return slices.Contains(used, s) })
	if len(unused) == 0 || missing == 0 {
		return 0, nil
	}

	keep := map[string]bool{}
	for _, s := range used {
		if _, err := os.Lstat(r.storeFile(s)); err != nil {
			continue // the store was cleaned behind it
		}
		paths, err := r.nixStore(ctx, []string{"--query", "--requisites"}, s)
		if err != nil {
			return 0, err // without knowing what is in use nothing goes
		}
		add(keep, paths)
	}
	list, err = r.nixStore(ctx, []string{"--gc", "--print-dead"})
	if err != nil {
		return 0, err
	}
	dead := map[string]bool{}
	add(dead, list)

	var victims []string // each after what it refers to
	chosen, gone := map[string]bool{}, map[string]bool{}
	var size uint64
	for _, s := range unused {
		if size >= missing {
			break
		}
		gone[s] = true
		if _, err := os.Lstat(r.storeFile(s)); err != nil {
			continue
		}
		paths, err := r.nixStore(ctx, []string{"--query", "--requisites"}, s)
		if err != nil {
			return 0, err
		}
		paths = slices.DeleteFunc(paths, func(p string) bool { return keep[p] || !dead[p] || chosen[p] })
		if len(paths) == 0 {
			continue
		}
		sizes, err := r.nixStore(ctx, []string{"--query", "--size"}, paths...)
		if err != nil {
			return 0, err
		}
		for _, n := range sizes {
			b, _ := strconv.ParseUint(n, 10, 64)
			size += b
		}
		add(chosen, paths)
		victims = append(victims, paths...)
	}
	if len(victims) > 0 {
		// Something else in the store may refer to them, dead as it is.
		others, err := r.nixStore(ctx, []string{"--query", "--referrers"}, victims...)
		if err != nil {
			return 0, err
		}
		others = slices.DeleteFunc(others, func(p string) bool { return chosen[p] })
		if len(others) > 0 {
			needed, err := r.nixStore(ctx, []string{"--query", "--requisites"}, others...)
			if err != nil {
				return 0, err
			}
			add(keep, needed)
			victims = slices.DeleteFunc(victims, func(p string) bool { return keep[p] })
		}
	}
	free := uint64(0)
	if len(victims) > 0 {
		sizes, err := r.nixStore(ctx, []string{"--query", "--size"}, victims...)
		if err != nil {
			return 0, err
		}
		for _, n := range sizes {
			b, _ := strconv.ParseUint(n, 10, 64)
			free += b
		}
		slices.Reverse(victims)
		// Nix looks once more whether each is dead.
		if _, err := r.nixStore(ctx, []string{"--delete"}, victims...); err != nil {
			if ctx.Err() == nil {
				r.forgetShells(gone) // it would fail again and again
			}
			return 0, err
		}
	}
	r.forgetShells(gone)
	return free, nil
}

func add(set map[string]bool, paths []string) {
	for _, p := range paths {
		set[p] = true
	}
}

// storeFile is where a store path really is: elsewhere in the tests.
func (r *Runner) storeFile(p string) string { return filepath.Join(r.storeRoot, p) }

// nixStore runs nix-store and returns the lines it prints. Without paths it
// is called once, otherwise for a part of them at a time: a command line has
// a limit.
func (r *Runner) nixStore(ctx context.Context, args []string, paths ...string) ([]string, error) {
	const most = 4000
	var out []string
	for {
		n := min(len(paths), most)
		cmd := exec.CommandContext(ctx, filepath.Join(filepath.Dir(r.nix), "nix-store"), append(slices.Clone(args), paths[:n]...)...)
		cmd.WaitDelay = time.Second
		b, err := cmd.Output()
		if err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				said := strings.TrimSpace(string(ee.Stderr))
				err = fmt.Errorf("%v: %s", err, said[max(0, len(said)-400):])
			}
			return nil, fmt.Errorf("nix-store %s: %w", strings.Join(args, " "), err)
		}
		for l := range strings.Lines(string(b)) {
			if l = strings.TrimSpace(l); l != "" {
				out = append(out, l)
			}
		}
		if paths = paths[n:]; len(paths) == 0 {
			return out, nil
		}
	}
}
