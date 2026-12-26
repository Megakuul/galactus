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

func TestPreparePrivateDirs(t *testing.T) {
	account, private := t.TempDir(), filepath.Join(t.TempDir(), "private")
	base, dirs, links := Antigravity{}.PrivateDirs(account)
	put(t, filepath.Join(base, "conversations", refA+".db"), "a")
	put(t, filepath.Join(base, "brain", refA, "logs", "transcript.jsonl"), "a")
	put(t, filepath.Join(base, "conversations", refB+".db"), "b")
	put(t, filepath.Join(base, "conversation_summaries.db"), "index")
	put(t, filepath.Join(base, "settings.json"), "{}")
	put(t, filepath.Join(account, ".gemini", "config", "mcp_config.json"), "mcp")
	put(t, filepath.Join(base, "antigravity-oauth-token"), "login")

	for range 2 { // the second time changes nothing
		mounts, err := PreparePrivateDirs(Antigravity{}, account, private, refA)
		if err != nil {
			t.Fatal(err)
		}
		if len(mounts) != len(dirs)+1 {
			t.Fatalf("%d mounts for %d directories", len(mounts), len(dirs))
		}
		for _, m := range mounts {
			if !there(m[0]) || !there(m[1]) {
				t.Errorf("mount %v is missing", m)
			}
		}
	}
	for _, name := range []string{"conversations/" + refA + ".db", "brain/" + refA} {
		if !there(filepath.Join(private, name)) || there(filepath.Join(base, name)) {
			t.Errorf("%s did not move to the session", name)
		}
	}
	if !there(filepath.Join(base, "conversations", refB+".db")) || !there(filepath.Join(base, "settings.json")) {
		t.Error("files of others were touched")
	}
	for name, target := range links {
		if got, _ := os.Readlink(filepath.Join(base, name)); got != target {
			t.Errorf("%s links to %q", name, got)
		}
	}
}

// A session's settings are a copy, and its login follows the account's while
// what the session's CLI renewed itself stays.
func TestPrivateSettings(t *testing.T) {
	account, private := t.TempDir(), filepath.Join(t.TempDir(), "private")
	pd := Antigravity{}
	config, token := filepath.Join(account, ".gemini", "config", "config.json"), filepath.Join(account, ".gemini", "antigravity-cli", "antigravity-oauth-token")
	put(t, config, "owner")
	put(t, token, "login 1")
	prepare := func(account string) string {
		t.Helper()
		mounts, err := PreparePrivateDirs(pd, account, private, "")
		if err != nil {
			t.Fatal(err)
		}
		if mounts[0][1] != filepath.Join(account, ".gemini") {
			t.Fatalf("the settings are mounted on %s", mounts[0][1])
		}
		if err := SyncPrivateLogin(pd, account, private); err != nil {
			t.Fatal(err)
		}
		return mounts[0][0]
	}
	want := func(path, text string) {
		t.Helper()
		if b, _ := os.ReadFile(path); string(b) != text {
			t.Errorf("%s: %q, want %q", path, b, text)
		}
	}
	own := prepare(account)
	ownConfig, ownToken := filepath.Join(own, "config", "config.json"), filepath.Join(own, "antigravity-cli", "antigravity-oauth-token")
	want(ownConfig, "owner")
	want(ownToken, "login 1")

	put(t, ownConfig, "session")
	put(t, ownToken, "renewed by the session")
	prepare(account)
	want(ownConfig, "session")
	want(ownToken, "renewed by the session")
	want(config, "owner")
	want(token, "login 1")

	put(t, ownToken, "") // damaged
	prepare(account)
	want(ownToken, "login 1")
	put(t, ownToken, "renewed by the session")
	for _, changed := range []bool{true, false} {
		if got, err := ResetPrivateLogin(pd, account, private); err != nil || got != changed {
			t.Errorf("reset: %v %v, want %v", got, err, changed)
		}
		want(ownToken, "login 1")
	}

	put(t, token, "login 2") // the owner signed in again
	prepare(account)
	want(ownToken, "login 2")
	if err := os.Remove(token); err != nil {
		t.Fatal(err)
	}
	prepare(account)
	want(ownToken, "")

	// Another account: nothing of the first comes along, wherever a link of
	// the agent points.
	other, outside := t.TempDir(), filepath.Join(t.TempDir(), "outside")
	put(t, filepath.Join(other, ".gemini", "antigravity-cli", "antigravity-oauth-token"), "other")
	put(t, outside, "untouched")
	if err := os.Symlink(outside, ownToken); err != nil {
		t.Fatal(err)
	}
	prepare(other)
	want(ownConfig, "")
	want(ownToken, "other")
	want(outside, "untouched")
}

func TestForgetConversations(t *testing.T) {
	account := t.TempDir()
	base, _, _ := Antigravity{}.PrivateDirs(account)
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
