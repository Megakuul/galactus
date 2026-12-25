package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

// An idea is built and shipped without the user, and its session closes by
// itself and gives its disk space back, a read-only Nix store included. One
// that leaves work behind stays and says why.
func TestFinishedSessionsClose(t *testing.T) {
	// Two disks: where a session is must make no difference to anything.
	disk := filepath.Join(t.TempDir(), "one", "galactus")
	if err := os.MkdirAll(disk, 0o700); err != nil {
		t.Fatal(err)
	}
	s := newStack(t, Opts{Sandbox: haveBwrap, Config: func(c *config.Config) { c.DisksDir = filepath.Dir(filepath.Dir(disk)) }})
	c := s.login()
	c.addAccount(core.AgentClaude, "one")
	p := c.createProject(core.CreateProject{Name: "Clean", CreateRemote: true})
	store := `
P=$HOME/.local/share/nix/root/nix/store/abc-pkg
mkdir -p $P && head -c 5000000 /dev/zero > $P/bin && chmod 444 $P/bin && chmod 555 $P $P/..
`
	// The checks of sessions at rest come before closing them.
	c.call("PUT", "/sessions/follow-ups", map[string]any{"enabled": false}, nil)
	add := func(script string) core.Idea {
		var i core.Idea
		c.call("POST", "/ideas", map[string]string{"project_id": p.ID, "text": shPrompt(store + script)}, &i)
		return i
	}
	shipped := add(`
galactus brief --small one > /dev/null && echo one > one.txt && echo one >> docs/STATUS.md && git add -A && git commit -q -m "Add one" && galactus ship
`)
	forgotten := add(`
galactus brief --small two > /dev/null; echo two > two.txt && echo two >> docs/DECISIONS.md && git add -A && git commit -q -m "Add two"
`)
	c.call("PUT", "/ideas/auto", map[string]any{"enabled": true, "wait_minutes": 0}, nil)
	c.await("both ideas to get a session", 2*turnTimeout, func() (bool, string) {
		var ideas []core.Idea
		c.call("GET", "/ideas?project="+p.ID, nil, &ideas)
		for _, i := range ideas {
			switch i.ID {
			case shipped.ID:
				shipped = i
			case forgotten.ID:
				forgotten = i
			}
		}
		if shipped.SessionID != "" && forgotten.SessionID == "" {
			// The next one starts at the next look; ask for it now.
			c.call("PUT", "/ideas/auto", map[string]any{"wait_minutes": 0}, nil)
		}
		return shipped.SessionID != "" && forgotten.SessionID != "", mustJSON(ideas)
	})
	for _, id := range []string{shipped.SessionID, forgotten.SessionID} {
		c.waitSettled(id, 0, turnTimeout)
	}
	base := func(id string) string { return filepath.Join(s.dir, "data", "sessions", id) }
	tree := func(id string) string {
		m, _ := filepath.Glob(filepath.Join(s.dir, "data", "projects", "*", "sessions", id))
		return strings.Join(m, " ")
	}
	if _, err := os.Stat(filepath.Join(base(shipped.SessionID), "home", ".local", "share", "nix", "root", "nix", "store", "abc-pkg", "bin")); err != nil {
		t.Fatalf("the store the session should leave: %v", err)
	}
	// Home directory and working tree of both, and the caches they share.
	if on, _ := os.ReadDir(disk); len(on) != 5 {
		t.Fatalf("on the second disk: %v", on)
	}

	c.call("PUT", "/sessions/cleanup", map[string]any{"idea_minutes": 0, "intervened_minutes": 0, "other_minutes": 0}, nil)
	c.await("the shipped session to close and its caches to go", turnTimeout, func() (bool, string) {
		_, err := os.Lstat(filepath.Join(base(shipped.SessionID), "home", ".local", "share", "nix"))
		return os.IsNotExist(err) && c.session(shipped.SessionID).State == core.SessionClosed, mustJSON(c.session(shipped.SessionID))
	})
	if _, err := os.Stat(filepath.Join(base(shipped.SessionID), "uploads")); err != nil || tree(shipped.SessionID) == "" {
		t.Errorf("more than its caches is gone: %v", err)
	}
	c.call("PUT", "/sessions/cleanup", map[string]any{"folder_days": 0}, nil)
	c.await("its other files to go when their time is over", turnTimeout, func() (bool, string) {
		_, err := os.Lstat(base(shipped.SessionID))
		se := c.session(shipped.SessionID)
		left, _ := filepath.Glob(filepath.Join(s.dir, "data", "sessions", ".removing-*"))
		return os.IsNotExist(err) && len(left) == 0 && se.State == core.SessionClosed && tree(shipped.SessionID) == "", mustJSON(se) + " " + strings.Join(left, " ")
	})
	evs := c.events(shipped.SessionID, 0)
	var last struct {
		Auto   bool   `json:"auto_closed"`
		Detail string `json:"detail"`
	}
	_ = json.Unmarshal(evs[len(evs)-1].Data, &last)
	if !last.Auto || !strings.Contains(last.Detail, "the idea is implemented and delivered") {
		t.Errorf("the closing event: %s", evs[len(evs)-1].Data)
	}
	if out, ok := shOutput(evs); !ok || !strings.Contains(out, "main") {
		t.Errorf("what the session did can no longer be read: %q", out)
	}

	var st core.CleanupStatus
	c.await("the reason why the other one stays", turnTimeout, func() (bool, string) {
		c.call("GET", "/sessions/cleanup", nil, &st)
		return len(st.Sessions) == 1 && st.Sessions[0].State == core.CleanupKept, mustJSON(st)
	})
	if k := st.Sessions[0]; k.SessionID != forgotten.SessionID || !strings.Contains(k.Reason, "commit") {
		t.Errorf("kept: %+v", k)
	}
	if _, err := os.Stat(filepath.Join(tree(forgotten.SessionID), "two.txt")); err != nil {
		t.Errorf("undelivered work is gone: %v", err)
	}
	// Once it is delivered, it goes too; the user did that, so it counts as
	// the user's session from the message on.
	c.agentSh(forgotten.SessionID, "galactus brief --small note > /dev/null; galactus sync > /dev/null; git rebase -q origin/main && echo shipped >> docs/DECISIONS.md && git commit -q -a -m \"Note it\" && galactus ship")
	c.call("PUT", "/sessions/cleanup", map[string]any{"other_minutes": 0}, nil)
	c.await("the other session to close", turnTimeout, func() (bool, string) {
		_, err := os.Lstat(base(forgotten.SessionID))
		return os.IsNotExist(err) && c.session(forgotten.SessionID).State == core.SessionClosed, mustJSON(c.session(forgotten.SessionID))
	})
	if _, err := s.gh.show(p.GitHubRepo, "main", "two.txt"); err != nil {
		t.Errorf("the second idea did not arrive: %v", err)
	}
	// Its working tree and the shared caches go at the next look, a minute later; ask for it now.
	c.call("PUT", "/sessions/cleanup", map[string]any{"other_minutes": 0}, nil)
	c.await("the second disk to be empty", turnTimeout, func() (bool, string) {
		on, err := os.ReadDir(disk)
		return err == nil && len(on) == 0 && tree(forgotten.SessionID) == "", fmt.Sprint(on, err)
	})
}
