package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

// seeded is what fillProject made: words that lead to the project.
type seeded struct {
	project core.Project
	words   []string
}

// fillProject gives an app a project with something of every kind.
func fillProject(t *testing.T, a *App, name, account string) seeded {
	t.Helper()
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	p, err := a.Projects.Create(ctx, core.CreateProject{Name: name})
	must(err)
	secret := "secret-of-" + name
	now := time.Now()
	s := core.Session{ID: core.NewID(), ProjectID: p.ID, Agent: core.AgentAntigravity, AccountID: "agy", AgentRef: core.NewID(), Title: secret, State: core.SessionIdle, CreatedAt: now, UpdatedAt: now}
	must(a.Store.PutSession(ctx, s))
	if _, _, err := a.Projects.Checkout(ctx, p.ID, s.ID); err != nil {
		t.Fatal(err)
	}
	for range 50 {
		data, _ := json.Marshal(map[string]string{"text": secret})
		_, err := a.Store.AppendEvent(ctx, core.Event{SessionID: s.ID, Time: now, Kind: core.EventAssistant, Data: data})
		must(err)
	}
	job := core.Job{ID: core.NewID(), ProjectID: p.ID, SessionID: s.ID, Argv: []string{secret}, State: core.JobDone, CreatedAt: now, Exit: &proto.JobExit{}}
	must(a.Store.PutJob(ctx, job))
	question := core.NewID()
	must(a.Store.PutQuestion(ctx, core.Question{ID: question, ProjectID: p.ID, SessionID: s.ID, Text: secret, AskedAt: now}))
	idea := core.Idea{ID: core.NewID(), ProjectID: p.ID, Text: secret, CreatedAt: now}
	must(a.Store.PutIdea(ctx, idea))
	for _, kv := range [][3]string{
		{"session", "meta/" + s.ID, `{"prompter":"` + secret + `"}`},
		{"chat", p.ID + "/installation", `{"messages":[{"text":"` + secret + `"}]}`},
		{"discord.thread_session", "th-" + name, s.ID},
		{"discord.question", core.NewID(), `{"session":"` + s.ID + `"}`},
		{"deploy.audit", core.NewID(), `{"project_id":"` + p.ID + `","detail":"` + secret + `"}`},
		{"deploy.deployments", s.ID, `{"id":"` + s.ID + `","project_id":"` + p.ID + `","state":"live"}`},
		{"guard", "g-" + name, `{"id":"g-` + name + `","project_id":"` + p.ID + `","session_id":"` + s.ID + `","text":"` + secret + `"}`},
		{"project", "delivery/" + p.ID + "/c0", `{"title":"` + secret + `"}`},
	} {
		must(a.Store.KVPut(ctx, kv[0], kv[1], []byte(kv[2])))
	}
	must(a.Access.SetSessionUser(ctx, s.ID, "u1"))
	data := a.cfg.DataDir
	for _, f := range []string{
		filepath.Join(a.cfg.SessionsDir(), s.ID, "config", "projects", "x.jsonl"),
		filepath.Join(a.cfg.SessionsDir(), "chat-"+p.ID+"-installation", "config", "x.jsonl"),
		filepath.Join(a.cfg.CachesDir(), p.ID, "go-build", "x"),
		filepath.Join(a.cfg.JobLogsDir(), job.ID+".0"),
		filepath.Join(data, "artifacts", s.ID, "files", "report"),
		filepath.Join(data, "attachments", "ideas", idea.ID, "photo"),
		filepath.Join(data, "attachments", "questions", question, "look"),
		filepath.Join(data, "attachments", "staged", "session-"+s.ID, "upload", "look"),
		filepath.Join(data, "deploy", "logs", s.ID+".log"),
		filepath.Join(account, ".gemini", "antigravity-cli", "conversations", s.AgentRef+".db"),
		filepath.Join(account, ".gemini", "antigravity-cli", "log", "cli-"+name+".log"),
	} {
		must(os.MkdirAll(filepath.Dir(f), 0o700))
		must(os.WriteFile(f, []byte(secret+" in "+a.Projects.Dir(p)+"/sessions/"+s.ID), 0o600))
	}
	return seeded{p, []string{p.ID, s.ID, s.AgentRef, job.ID, idea.ID, question, secret}}
}

// traces lists the files that contain or are named after one of the words.
func traces(t *testing.T, dir string, words []string) map[string]string {
	t.Helper()
	found := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		var content []byte
		if d.Type().IsRegular() {
			if content, err = os.ReadFile(path); err != nil {
				return err
			}
		}
		for _, w := range words {
			if bytes.Contains(content, []byte(w)) || bytes.Contains([]byte(d.Name()), []byte(w)) {
				found[path] = w
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func TestDeleteProjectLeavesNoTraces(t *testing.T) {
	cfg := testConfig(t)
	a, _ := startApp(t, cfg, nil)
	ctx := context.Background()
	account := filepath.Join(cfg.DataDir, "accounts", "agy")
	if err := a.Store.PutAccount(ctx, core.Account{ID: "agy", Provider: core.AgentAntigravity, ConfigDir: account}); err != nil {
		t.Fatal(err)
	}
	gone, stays := fillProject(t, a, "gone", account), fillProject(t, a, "gone-not", account)
	if len(traces(t, cfg.DataDir, gone.words)) < 10 {
		t.Fatal("the project left too little to look for")
	}
	msgs, stop := a.Bus.Subscribe(core.TopicProjectRemoved)
	defer stop()

	if _, err := a.DeleteProject(ctx, gone.project.ID); err != nil {
		t.Fatal(err)
	}
	// "secret-of-gone" is also the start of the other project's.
	for path, w := range traces(t, cfg.DataDir, gone.words[:len(gone.words)-1]) {
		t.Errorf("%s still has %q", path, w)
	}
	for path := range traces(t, cfg.DataDir, []string{"secret-of-gone\"", "secret-of-gone "}) {
		t.Errorf("%s still has the project's text", path)
	}
	select {
	case m := <-msgs:
		if m.Payload != gone.project.ID {
			t.Errorf("announced %v", m.Payload)
		}
	case <-time.After(5 * time.Second):
		t.Error("nobody was told")
	}
	if _, err := a.DeleteProject(ctx, gone.project.ID); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("again: %v", err)
	}

	// Nothing of the other project is touched.
	for _, w := range stays.words {
		if len(traces(t, cfg.DataDir, []string{w})) == 0 {
			t.Errorf("the other project lost %q", w)
		}
	}
	if _, err := os.Stat(filepath.Join(account, ".gemini", "antigravity-cli", "conversations", stays.words[2]+".db")); err != nil {
		t.Error(err)
	}
	if s, err := a.Store.GetSession(ctx, stays.words[1]); err != nil || s.State != core.SessionIdle {
		t.Errorf("%+v %v", s, err)
	}
	// The name can be used again.
	if p, err := a.Projects.Create(ctx, core.CreateProject{Name: "gone"}); err != nil || p.Slug != gone.project.Slug {
		t.Errorf("%+v %v", p, err)
	}
}

// What a stop of galactusd cut off is finished later.
func TestDeletionResumes(t *testing.T) {
	cfg := testConfig(t)
	a, _ := startApp(t, cfg, nil)
	ctx := context.Background()
	p := fillProject(t, a, "half", filepath.Join(cfg.DataDir, "accounts", "agy")).project
	// A service in a cluster is in the way, and nothing is touched.
	service := core.NewID()
	if err := a.Store.KVPut(ctx, "deploy.cluster.services", service, []byte(`{"id":"`+service+`","project_id":"`+p.ID+`","name":"web"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := a.DeleteProject(ctx, p.ID); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	if got, err := a.Projects.Get(ctx, p.ID); err != nil || got.Archived {
		t.Fatalf("%+v %v", got, err)
	}
	if err := a.Store.KVDelete(ctx, "deploy.cluster.services", service); err != nil {
		t.Fatal(err)
	}
	if err := a.Store.KVPut(ctx, nsDeleting, p.ID, []byte("then")); err != nil {
		t.Fatal(err)
	}
	if _, err := a.resumeDeletions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Projects.Get(ctx, p.ID); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("still there: %v", err)
	}
	if left, _ := a.Store.KVList(ctx, nsDeleting); len(left) != 0 {
		t.Errorf("marked: %v", left)
	}
}

// Galactus stops in the middle of a deletion: the page is told to ask again,
// and the next galactusd says that it is done.
func TestDeletionOverRestart(t *testing.T) {
	cut := 0
	for _, after := range []time.Duration{0, time.Millisecond, 3 * time.Millisecond, 8 * time.Millisecond, 20 * time.Millisecond} {
		cfg := testConfig(t)
		a, _ := startApp(t, cfg, nil)
		ctx := context.Background()
		p := fillProject(t, a, "half", filepath.Join(cfg.DataDir, "accounts", "agy")).project
		ended := make(chan error, 1)
		go func() { _, err := a.DeleteProject(ctx, p.ID); ended <- err }()
		time.Sleep(after)
		a.Close(ctx)
		if err := <-ended; err != nil {
			if cut++; !errors.Is(err, core.ErrRestarting) {
				t.Errorf("after %v: %v", after, err)
			}
		}
		a, _ = startApp(t, cfg, nil)
		// By itself and asked for, at the same time.
		go a.resumeDeletions(ctx)
		if _, err := a.DeleteProject(ctx, p.ID); err != nil && !errors.Is(err, core.ErrNotFound) {
			t.Errorf("again: %v", err)
		}
		if _, err := a.Projects.Get(ctx, p.ID); !errors.Is(err, core.ErrNotFound) {
			t.Errorf("still there: %v", err)
		}
		a.Close(ctx)
	}
	if cut == 0 {
		t.Error("no deletion was cut off")
	}
}
