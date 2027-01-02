package app

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/megakuul/galactus/internal/access"
	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

// Nobody becomes the owner of a project, or logs in as them, without them
// (internal/access/owner.go). An owner who cannot log in any more is helped on
// the server itself: whoever can write into the data directory has everything
// anyway. `galactusd -passkey-link` and `-project-owner` put a request there,
// the galactusd that runs answers it, and nothing of this is on the network.

const (
	serverRequestDir = "server-requests"
	serverRequestMax = time.Minute // an older one is not answered any more
)

// ServerRequest is what the command asks for, one of the two.
type ServerRequest struct {
	PasskeyLink  string    `json:"passkey_link,omitempty"`  // a user's name or ID
	ProjectOwner string    `json:"project_owner,omitempty"` // PROJECT=USER
	At           time.Time `json:"at"`
}

type serverAnswer struct {
	Text  string `json:"text,omitempty"`
	Error string `json:"error,omitempty"`
}

// AskServer hands r to the running galactusd and returns what it answers.
func AskServer(cfg config.Config, r ServerRequest, wait time.Duration) (string, error) {
	dir := filepath.Join(cfg.DataDir, serverRequestDir)
	fi, err := os.Stat(dir)
	if err != nil {
		return "", fmt.Errorf("galactusd has to run, with the same configuration and as of this version: %w", err)
	}
	r.At = time.Now().UTC()
	b, err := json.Marshal(r)
	if err != nil {
		return "", err
	}
	name := filepath.Join(dir, core.NewID())
	tmp, req, answer := name+".tmp", name+".json", name+".answer"
	defer func() { _, _, _ = os.Remove(tmp), os.Remove(req), os.Remove(answer) }()
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return "", err
	}
	// Root writes it, galactusd reads it.
	if err := chownLike(tmp, fi); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, req); err != nil {
		return "", err
	}
	for end := time.Now().Add(wait); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		b, err := os.ReadFile(answer)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		var a serverAnswer
		if err := json.Unmarshal(b, &a); err != nil {
			return "", err
		}
		if a.Error != "" {
			return "", errors.New(a.Error)
		}
		return a.Text, nil
	}
	return "", errors.New("the running galactusd did not answer. Does it run (systemctl status galactus)?")
}

// chownLike gives a file the owner of fi, which takes root where that is
// somebody else.
func chownLike(file string, fi os.FileInfo) error {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return os.Chown(file, int(st.Uid), int(st.Gid))
	}
	return nil
}

// serverRequests answers them until ctx ends.
func (a *App) serverRequests(ctx context.Context) {
	dir := filepath.Join(a.cfg.DataDir, serverRequestDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		a.log.Error("requests made on the server itself are not answered", "err", err)
		return
	}
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		files, err := filepath.Glob(filepath.Join(dir, "*.json"))
		if err != nil {
			continue
		}
		for _, f := range files {
			b, err := os.ReadFile(f)
			if rerr := os.Remove(f); err != nil || rerr != nil {
				a.log.Error("a request made on the server itself", "err", errors.Join(err, rerr))
				continue
			}
			var out serverAnswer
			if out.Text, err = a.serverRequest(ctx, b); err != nil {
				out.Error = err.Error()
			}
			b, _ = json.Marshal(out)
			name := strings.TrimSuffix(f, ".json")
			if err := errors.Join(os.WriteFile(name+".part", b, 0o600), os.Rename(name+".part", name+".answer")); err != nil {
				a.log.Error("a request made on the server itself", "err", err)
			}
		}
	}
}

func (a *App) serverRequest(ctx context.Context, raw []byte) (string, error) {
	var r ServerRequest
	if err := json.Unmarshal(raw, &r); err != nil {
		return "", err
	}
	if time.Since(r.At).Abs() > serverRequestMax {
		return "", errors.New("the request is too old")
	}
	if r.PasskeyLink != "" {
		u, err := a.userNamed(ctx, r.PasskeyLink)
		if err != nil {
			return "", err
		}
		inv, token, err := a.Access.ServerPasskey(ctx, u.ID)
		if err != nil {
			return "", err
		}
		a.log.Warn("link for a new passkey made on the server itself", "user", u.ID)
		return fmt.Sprintf("%s/#/invite/%s\n\nIt works once, until %s. Whoever opens it can log in as %s.", strings.TrimRight(cmp.Or(a.cfg.PublicURL, "http://"+a.WebAddr()), "/"), token, inv.Expires.Local().Format(time.DateTime), u.Name), nil
	}
	project, user, ok := strings.Cut(r.ProjectOwner, "=")
	if !ok {
		return "", errors.New("say PROJECT=USER")
	}
	u, err := a.userNamed(ctx, user)
	if err != nil {
		return "", err
	}
	if !u.Active() {
		return "", fmt.Errorf("%s is disabled or blocked", u.Name)
	}
	all, err := a.Projects.List(ctx)
	if err != nil {
		return "", err
	}
	var p core.Project
	for _, x := range all {
		if x.ID == project || x.Slug == project || strings.EqualFold(x.Name, project) {
			if p.ID != "" {
				return "", fmt.Errorf("more than one project is called %q: give its ID (%s, %s)", project, p.ID, x.ID)
			}
			p = x
		}
	}
	if p.ID == "" {
		return "", fmt.Errorf("no project %q", project)
	}
	if err := a.Access.SetShare(ctx, access.Project, p.ID, &u.ID, nil); err != nil {
		return "", err
	}
	a.log.Warn("owner of a project changed on the server itself", "project", p.ID, "owner", u.ID)
	return fmt.Sprintf("%s owns %s now. Nobody is trusted in it until they say so.", u.Name, p.Name), nil
}

func (a *App) userNamed(ctx context.Context, name string) (access.User, error) {
	all, err := a.Access.Users(ctx)
	if err != nil {
		return access.User{}, err
	}
	var found access.User
	var names []string
	for _, u := range all {
		names = append(names, u.Name)
		if u.ID == name || strings.EqualFold(u.Name, strings.TrimSpace(name)) {
			if found.ID != "" {
				return access.User{}, fmt.Errorf("more than one user is called %q: give the ID (%s, %s)", name, found.ID, u.ID)
			}
			found = u
		}
	}
	if found.ID == "" {
		return access.User{}, fmt.Errorf("no user %q; there are: %s", name, strings.Join(names, ", "))
	}
	return found, nil
}

// settleOwners gives every project its owner for good: one without is the
// operator's, whoever that is when it is first asked.
func (a *App) settleOwners(ctx context.Context) error {
	all, err := a.Projects.List(ctx)
	if err != nil {
		return err
	}
	for _, p := range all {
		if _, err := a.Access.Keeper(ctx, p.ID); err != nil {
			return err
		}
	}
	return nil
}
