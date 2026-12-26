package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func put(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func there(path string) bool { _, err := os.Lstat(path); return err == nil }

const (
	refA = "2b600a96-78e1-4ed1-92bc-1b9abebe4ebd"
	refB = "07dfd1a8-4146-4557-8a47-755ba871bf46"
	refC = "113acdff-0b57-4824-909b-7c746cd726e4"
)

func agyBase(account string) string {
	base, _ := Antigravity{}.ConversationDirs()
	return filepath.Join(account, base)
}

func TestAdoptPrivateDirs(t *testing.T) {
	session := t.TempDir()
	config, old := filepath.Join(session, "config"), filepath.Join(session, "private")
	put(t, filepath.Join(old, "conversations", refA+".db"), "a")
	put(t, filepath.Join(old, "brain", refA, "logs", "transcript.jsonl"), "a")
	put(t, filepath.Join(agyBase(config), "settings.json"), "{}")
	for range 2 { // the second time there is nothing to do
		if err := AdoptPrivateDirs(Antigravity{}, session); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"conversations/" + refA + ".db", "brain/" + refA + "/logs/transcript.jsonl", "settings.json"} {
		if !there(filepath.Join(agyBase(config), name)) {
			t.Errorf("%s is missing", name)
		}
	}
	if there(old) {
		t.Error("the old directory is still there")
	}
}

// For a few hours a session had a copy of the settings there as well, which
// its agent could change as it liked.
func TestAdoptPrivateSettings(t *testing.T) {
	session, outside := t.TempDir(), t.TempDir()
	config, old := filepath.Join(session, "config"), filepath.Join(session, "private")
	put(t, filepath.Join(agyBase(config), "settings.json"), "the account's")
	put(t, filepath.Join(old, "settings", "antigravity-cli", "settings.json"), "its own")
	put(t, filepath.Join(old, "settings", "config", "hooks.json"), "its own")
	put(t, filepath.Join(old, "settings", "antigravity-cli", "log", "x"), "below the mount")
	put(t, filepath.Join(old, "log", "a.log"), "a")
	put(t, filepath.Join(old, "settings.from"), "account")
	if err := AdoptPrivateDirs(Antigravity{}, session); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"antigravity-cli/settings.json", "config/hooks.json"} {
		if b, _ := os.ReadFile(filepath.Join(config, ".gemini", name)); string(b) != "its own" {
			t.Errorf("%s: %q", name, b)
		}
	}
	if !there(filepath.Join(agyBase(config), "log", "a.log")) || there(old) {
		t.Error("the directories did not move")
	}

	for _, link := range []string{"settings", "settings/antigravity-cli", "log"} {
		session := t.TempDir()
		old := filepath.Join(session, "private")
		put(t, filepath.Join(outside, "antigravity-cli", "log", "x"), "theirs")
		put(t, filepath.Join(outside, "log", "x"), "theirs")
		put(t, filepath.Join(old, "brain", "x"), "a")
		at := filepath.Join(old, link)
		if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, at); err != nil {
			t.Fatal(err)
		}
		before := listing(t, outside)
		if err := AdoptPrivateDirs(Antigravity{}, session); err != nil {
			t.Errorf("%s: %v", link, err)
		}
		if after := listing(t, outside); after != before {
			t.Errorf("%s: changed behind the link:\n%s\nwas\n%s", link, after, before)
		}
		if !there(filepath.Join(agyBase(filepath.Join(session, "config")), "brain", "x")) {
			t.Errorf("%s: its conversations did not come along", link)
		}
	}
}

func TestAdoptConversation(t *testing.T) {
	account, config := t.TempDir(), t.TempDir()
	put(t, filepath.Join(agyBase(account), "conversations", refA+".db"), "a")
	put(t, filepath.Join(agyBase(account), "conversations", refB+".db"), "b")
	if err := AdoptConversation(Antigravity{}, account, config, refA); err != nil {
		t.Fatal(err)
	}
	if !there(filepath.Join(agyBase(config), "conversations", refA+".db")) || there(filepath.Join(agyBase(config), "conversations", refB+".db")) {
		t.Error("not the session's conversation alone")
	}
}

// An agent could write to the account's directory: it replaces a directory by
// a link to one it cannot reach itself and waits for Galactus to follow.
func TestAccountDirectoryLinks(t *testing.T) {
	const project = "/data/projects/secret/"
	for _, link := range []string{".gemini", ".gemini/antigravity-cli", ".gemini/antigravity-cli/conversations", ".gemini/antigravity-cli/log", ".gemini/antigravity-cli/brain", ".gemini/antigravity-cli/log/x", ".gemini/config"} {
		for _, inside := range []bool{false, true} {
			dir := t.TempDir()
			account, victim := filepath.Join(dir, "account"), filepath.Join(dir, "victim")
			if inside {
				victim = filepath.Join(account, "victim")
			}
			// Whatever level the link stands for, the names below it exist.
			for _, name := range []string{"", "antigravity-cli", ".."} {
				for _, f := range []string{"conversations/" + refA + ".db", "brain/" + refA + "/t", "log/a.log", "settings.json", "hooks.json", refA + ".db", refA + "/t"} {
					if name != ".." {
						put(t, filepath.Join(victim, name, f), "THEIRS "+project)
					}
				}
			}
			before := listing(t, victim)
			at := filepath.Join(account, link)
			if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(victim, at); err != nil {
				t.Fatal(err)
			}
			_ = ForgetConversations(Antigravity{}, account, []string{refA}, []string{project})
			if after := listing(t, victim); after != before {
				t.Errorf("%s (inside %v): deleted behind the link:\n%s\nwas\n%s", link, inside, after, before)
			}
			private := filepath.Join(dir, "session")
			_ = Antigravity{}.SeedConfig(account, private)
			_ = AdoptConversation(Antigravity{}, account, private, refA)
			filepath.WalkDir(private, func(p string, d os.DirEntry, err error) error {
				if err == nil && d.Type().IsRegular() && !inside {
					t.Errorf("%s: %s came from outside of the account", link, p)
				}
				return nil
			})
			if after := listing(t, victim); after != before {
				t.Errorf("%s: seeding changed what is behind the link", link)
			}
		}
	}
}

func listing(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	if err := filepath.WalkDir(dir, func(p string, _ os.DirEntry, err error) error {
		b.WriteString(p + "\n")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestAntigravityCredential(t *testing.T) {
	a := Antigravity{}
	for _, none := range []string{"", " \n", "{}", "null"} {
		if a.ValidCredential([]byte(none)) {
			t.Errorf("%q counts as a login", none)
		}
	}
	one := []byte(`{"token":{"access_token":"a1","refresh_token":"r1"}}`)
	renewed := []byte(`{"token":{"access_token":"a2","refresh_token":"r1"}}`)
	other := []byte(`{"token":{"access_token":"a3","refresh_token":"r2"}}`)
	if a.ReadCredential(one) != a.ReadCredential(renewed) || a.ReadCredential(one) == a.ReadCredential(other) {
		t.Error("a renewed login is the same one, another is not")
	}
	if got := a.SessionCredential(one, renewed); string(got) != string(renewed) {
		t.Errorf("what the session renewed is lost: %s", got)
	}
	for _, own := range [][]byte{nil, other, []byte("opaque 1")} {
		if got := a.SessionCredential(one, own); string(got) != string(one) {
			t.Errorf("the account's login does not reach a session that has %q", own)
		}
	}
	if x, y := a.ReadCredential([]byte("opaque 1")), a.ReadCredential([]byte("opaque 2")); x == y || x.Access == "" || x.Refresh == "" {
		t.Errorf("%+v %+v", x, y)
	}
}

func TestForgetConversations(t *testing.T) {
	account := t.TempDir()
	base := agyBase(account)
	at := func(name string) string { return filepath.Join(base, name) }
	put(t, at("conversations/"+refA+".db"), "nothing to see")
	// Across the border of two reads.
	put(t, at("conversations/"+refB+".db"), strings.Repeat("x", 256<<10-5)+"/data/projects/secret/sessions/1")
	put(t, at("brain/"+refB+"/logs/transcript.jsonl"), "the plan")
	put(t, at("conversations/"+refC+".db"), "/data/projects/secret-other/sessions/1")
	put(t, at("log/cli-1.log"), "started in /data/projects/secret/look")
	put(t, at("log/cli-2.log"), "started elsewhere")
	put(t, at("settings.json"), "/data/projects/secret/")

	if err := ForgetConversations(Antigravity{}, account, []string{refA, "../../x"}, []string{"/data/projects/secret/"}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"conversations/" + refA + ".db", "conversations/" + refB + ".db", "brain/" + refB, "log/cli-1.log"} {
		if there(at(name)) {
			t.Errorf("%s is still there", name)
		}
	}
	for _, name := range []string{"conversations/" + refC + ".db", "log/cli-2.log", "settings.json"} {
		if !there(at(name)) {
			t.Errorf("%s is gone", name)
		}
	}
}
