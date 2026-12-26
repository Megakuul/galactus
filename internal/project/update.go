package project

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// withDefaults writes the defaults of the settings out, so readers of
// a project never have to know what an empty value means. Projects stored
// before the settings existed have empty values.
func withDefaults(p core.Project) core.Project {
	p.AITraces = effectiveTraces(p.AITraces)
	p.AutoPush = effectiveAutoPush(p.AutoPush)
	p.StandIn = effectiveStandIn(p.StandIn)
	if p.Audience == "" {
		p.Audience = DefaultAudience
	}
	p.Delivery = effectiveDelivery(p.Delivery)
	if p.Accounts == nil {
		p.Accounts = []string{}
	}
	return p
}

// Update changes settings of a project and publishes core.TopicProject.
// All given fields are validated before anything is stored. AI traces and
// audience apply to new sessions and new commits: nothing in the repository
// or on GitHub is rewritten, and a checkout keeps its branch name.
func (s *Service) Update(ctx context.Context, id string, in core.UpdateProject) (core.Project, error) {
	unlock := s.lock(id)
	defer unlock()
	p, err := s.store.GetProject(ctx, id)
	if err != nil {
		return core.Project{}, err
	}
	p = withDefaults(p)
	if in.Name != nil {
		// One from before names had a limit may stay.
		if name := strings.TrimSpace(*in.Name); name != p.Name {
			if p.Name, err = core.ProjectName(name); err != nil {
				return core.Project{}, err
			}
		}
	}
	if in.DefaultAgent != nil {
		if _, err := instructionFile(*in.DefaultAgent); err != nil {
			return core.Project{}, invalid("%v", err)
		}
		p.DefaultAgent = *in.DefaultAgent
	}
	if in.AccountID != nil {
		p.AccountID = *in.AccountID
	}
	// Checked whenever agent or account changes: a pin to an account of
	// another provider would make every session start fail.
	if p.AccountID != "" && (in.AccountID != nil || in.DefaultAgent != nil) {
		acc, err := s.store.GetAccount(ctx, p.AccountID)
		if errors.Is(err, core.ErrNotFound) {
			return core.Project{}, invalid("account %q does not exist", p.AccountID)
		}
		if err != nil {
			return core.Project{}, err
		}
		if acc.Provider != p.DefaultAgent {
			return core.Project{}, invalid("account %q is a %s account, but the project's default agent is %s; change default_agent and account_id together, or set account_id to \"\"",
				p.AccountID, acc.Provider, p.DefaultAgent)
		}
	}
	if in.AITraces != nil {
		if p.AITraces, err = checkTracesValue(*in.AITraces); err != nil {
			return core.Project{}, err
		}
	}
	if in.Audience != nil {
		if p.Audience, err = s.checkAudience(ctx, *in.Audience); err != nil {
			return core.Project{}, err
		}
	}
	if in.Delivery != nil {
		if p.Delivery, err = checkDeliveryValue(*in.Delivery); err != nil {
			return core.Project{}, err
		}
	}
	if in.AutoPush != nil {
		if p.AutoPush, err = checkAutoPushValue(*in.AutoPush); err != nil {
			return core.Project{}, err
		}
	}
	if in.StandIn != nil {
		if p.StandIn, err = checkStandInValue(*in.StandIn); err != nil {
			return core.Project{}, err
		}
	}
	before := p.Accounts
	if in.Isolated != nil {
		p.Isolated = *in.Isolated
	}
	if in.Accounts != nil {
		p.Accounts = *in.Accounts
	}
	if in.Isolated != nil || in.Accounts != nil || (p.Isolated && (in.AccountID != nil || in.DefaultAgent != nil)) {
		if err := s.checkIsolation(ctx, &p, before); err != nil {
			return core.Project{}, err
		}
	}
	if err := s.store.PutProject(ctx, p); err != nil {
		return core.Project{}, err
	}
	s.publish(core.TopicProject, p)
	return p, nil
}

// cloneError turns git's answer to a failed first clone into something the
// user can act on. GitHub answers "not found" both for a repository that
// does not exist and for one the token may not see.
func cloneError(repo string, err error) error {
	msg := strings.ToLower(err.Error())
	for _, hint := range []string{
		"repository not found", "not found", "does not exist", "does not appear to be a git repository",
		"authentication failed", "could not read username", "terminal prompts disabled", "403", "permission denied",
	} {
		if strings.Contains(msg, hint) {
			return invalid("the GitHub repository %s does not exist or the configured GitHub token or app cannot read it (check the name and its repository access)", repo)
		}
	}
	return fmt.Errorf("clone %s: %w", repo, err)
}

// flakeLockNote is added to a new project's docs/STATUS.md when no
// flake.lock could be generated.
const flakeLockNote = "- `flake.lock` is missing (%s), so the toolchain versions are not pinned. " +
	"Run `nix flake lock` in the project root and commit the file.\n"

// flakeLock generates the lock file for a new project's flake.nix, so the
// project's toolchain is pinned from its first commit. It runs `nix flake
// lock` on a copy in a temporary directory, with a scrubbed environment and
// its own home, and needs the network (the flake's inputs are resolved).
func (s *Service) flakeLock(ctx context.Context, flake []byte) ([]byte, error) {
	if s.nixBin == "" || s.FlakeLockTimeout <= 0 {
		return nil, errors.New("nix was not available when the project was created")
	}
	tmp, err := os.MkdirTemp("", "galactus-flake-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	work, home := filepath.Join(tmp, "flake"), filepath.Join(tmp, "home")
	for _, d := range []string{work, home} {
		if err := os.Mkdir(d, 0o700); err != nil {
			return nil, err
		}
	}
	if err := os.WriteFile(filepath.Join(work, "flake.nix"), flake, 0o644); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, s.FlakeLockTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.nixBin, "--extra-experimental-features", "nix-command flakes", "flake", "lock", "path:"+work)
	cmd.Dir = work
	cmd.Env = []string{"HOME=" + home, "XDG_CACHE_HOME=" + filepath.Join(home, ".cache"), "LC_ALL=C"}
	for _, k := range append([]string{"NIX_REMOTE"}, passEnv...) {
		if v, ok := os.LookupEnv(k); ok {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	cmd.WaitDelay = 5 * time.Second
	if out, err := cmd.CombinedOutput(); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("`nix flake lock` did not finish within %s", s.FlakeLockTimeout)
		}
		s.warn("project: nix flake lock failed", "err", err, "output", strings.TrimSpace(string(out)))
		return nil, errors.New("`nix flake lock` failed when the project was created")
	}
	return os.ReadFile(filepath.Join(work, "flake.lock"))
}
