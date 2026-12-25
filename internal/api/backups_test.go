package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/access"
	"github.com/megakuul/galactus/internal/core"
)

type fakeBackups struct {
	calls   []string
	got     core.BackupChange
	summary map[core.BackupKind]core.BackupSummary
	testErr error
}

func (f *fakeBackups) call(format string, a ...any) {
	f.calls = append(f.calls, fmt.Sprintf(format, a...))
}

func (f *fakeBackups) List(context.Context) ([]core.BackupSetting, error) {
	return []core.BackupSetting{{Kind: core.BackupOfState, PasswordSet: f.got.Password != "", Keys: []string{}}}, nil
}

func (f *fakeBackups) Configure(_ context.Context, k core.BackupKind, c core.BackupChange) (string, []string, error) {
	f.call("configure %s", k)
	f.got = c
	if c.Repository == "taken" {
		return "", nil, fmt.Errorf("%w: used by the other backup", core.ErrConflict)
	}
	if c.Password == "" {
		return "made-up-once", nil, nil
	}
	return "", nil, nil
}
func (f *fakeBackups) Confirm(context.Context) error { f.call("confirm"); return nil }
func (f *fakeBackups) Remove(_ context.Context, k core.BackupKind) error {
	f.call("remove %s", k)
	return nil
}
func (f *fakeBackups) Test(_ context.Context, k core.BackupKind) (string, error) {
	f.call("test %s", k)
	return "fine", f.testErr
}
func (f *fakeBackups) TryRestore(_ context.Context, password string) error {
	f.call("try %q", password)
	return nil
}
func (f *fakeBackups) Run(_ context.Context, k core.BackupKind) error {
	f.call("run %s", k)
	return nil
}
func (f *fakeBackups) Summary(context.Context) map[core.BackupKind]core.BackupSummary {
	return f.summary
}

func TestBackupSettings(t *testing.T) {
	const path, body = "/api/v1/settings/backups", `{"enabled":true,"repository":"s3:https://h/b","password":"hunter22","env":{"AWS_SECRET_ACCESS_KEY":"topsecret"}}`
	f := &fakeBackups{}
	e := newEnv(t, func(s *envSetup) { s.deps.Backups = f })
	wantStatus(t, e.do("GET", path, ""), 401)
	e.login()

	res := e.do("PUT", path+"/state", body)
	if got := wantStatus(t, res, 200); strings.Contains(got, "hunter22") || strings.Contains(got, "topsecret") {
		t.Errorf("the answer has a secret: %s", got)
	}
	if res.Header.Get("Cache-Control") != "no-store" {
		t.Error("the answer may be stored")
	}
	if f.got.Password != "hunter22" || f.got.Env["AWS_SECRET_ACCESS_KEY"] != "topsecret" {
		t.Error("the secrets did not arrive")
	}
	if got := wantStatus(t, e.do("PUT", path+"/state", `{"repository":"s3:https://h/b"}`), 200); !strings.Contains(got, "made-up-once") {
		t.Errorf("the new password is not told: %s", got)
	}
	if got := wantStatus(t, e.do("GET", path, ""), 200); strings.Contains(got, "made-up-once") {
		t.Error("the password is told twice")
	}
	wantStatus(t, e.do("PUT", path+"/state", `{"repository":"taken"}`), 409)
	wantStatus(t, e.do("POST", path+"/nope/run", ""), 404)
	f.testErr = errors.New("no such host")
	if got := wantStatus(t, e.do("POST", path+"/projects/test", ""), 200); !strings.Contains(got, `"ok":false`) || !strings.Contains(got, "no such host") {
		t.Error(got)
	}

	// Changes need the passkey, and are refused before they are looked at.
	e.confirmAgo(reauthWindow + time.Minute)
	f.calls = nil
	for _, rt := range []route{{method: "PUT", path: "/state", body: body}, {method: "PUT", path: "/state", body: "{"}, {method: "DELETE", path: "/state"}, {method: "POST", path: "/state/confirm"}} {
		wantReauth(t, e.do(rt.method, path+rt.path, rt.body))
	}
	if len(f.calls) != 0 {
		t.Errorf("done without confirmation: %v", f.calls)
	}
	wantStatus(t, e.do("POST", path+"/state/run", ""), 200)
	e.confirmAgo(time.Second)
	wantStatus(t, e.do("POST", path+"/state/confirm", ""), 200)
	wantStatus(t, e.do("DELETE", path+"/projects", ""), 200)
	wantStatus(t, e.do("POST", path+"/state/try", ""), 200)
	wantStatus(t, e.do("POST", path+"/state/try", `{"password":"typed"}`), 200)
	if got := strings.Join(f.calls, ","); got != `run state,confirm,remove projects,try "",try "typed"` {
		t.Error(got)
	}
}

func TestBackupSettingsAreForAdministrators(t *testing.T) {
	f := &fakeBackups{}
	e := newEnv(t, func(s *envSetup) { s.deps.Backups = f })
	e.loginAs(e.user("Bob", access.RoleMember))
	for _, rt := range []route{{method: "GET"}, {method: "PUT", path: "/state", body: "{}"}, {method: "DELETE", path: "/state"}, {method: "POST", path: "/state/confirm"}, {method: "POST", path: "/state/test"}, {method: "POST", path: "/state/run"}, {method: "POST", path: "/state/try"}} {
		wantStatus(t, e.do(rt.method, "/api/v1/settings/backups"+rt.path, rt.body), 403)
	}
	if len(f.calls) != 0 {
		t.Errorf("%v", f.calls)
	}
}

// backup_configured used to look at one backup only.
func TestMetaKnowsEveryBackup(t *testing.T) {
	f := &fakeBackups{}
	e := newEnv(t, func(s *envSetup) { s.deps.Backups = f }).login()
	for _, c := range []struct{ state, projects bool }{{true, true}, {true, false}, {false, true}, {false, false}} {
		f.summary = map[core.BackupKind]core.BackupSummary{core.BackupOfState: {On: c.state}, core.BackupOfProjects: {On: c.projects, Attention: true}}
		var m struct {
			All     bool `json:"backup_configured"`
			Backups map[string]core.BackupSummary
		}
		if err := json.Unmarshal([]byte(wantStatus(t, e.do("GET", "/api/v1/meta", ""), 200)), &m); err != nil {
			t.Fatal(err)
		}
		if m.All != (c.state && c.projects) || m.Backups["state"].On != c.state || !m.Backups["projects"].Attention {
			t.Errorf("%+v: %+v", c, m)
		}
	}
}
