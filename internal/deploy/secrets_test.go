package deploy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

const secretsDecl = `{"version":1,"cluster":{"services":{
  "web": {"public": true, "secrets": ["STRIPE_KEY"]},
  "mail": {"secrets": ["SMTP", "STRIPE_KEY"]},
  "db": {"secrets": []},
  "free": {}
}}}`

func (w *clusterWorld) enter(project string, values map[string]string) {
	w.t.Helper()
	if err := w.svc.SetSecrets(context.Background(), w.id, project, values); err != nil {
		w.t.Fatal(err)
	}
}

// given is the environment file of a service on its machine.
func (w *clusterWorld) given(name string) string {
	v, host := w.at(name)
	w.rem.cluster.mu.Lock()
	defer w.rem.cluster.mu.Unlock()
	return w.rem.cluster.specs[host].Secrets[v.ID]
}

func (w *clusterWorld) until(what string, ok func() bool) {
	w.t.Helper()
	for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			w.t.Fatalf("not yet: %s", what)
		}
	}
}

func TestSecretsOfAProject(t *testing.T) {
	w := newClusterWorld(t, 0, "one", "two")
	ctx := context.Background()
	w.commit(map[string]string{DeclarationFile: secretsDecl}, "needs keys")

	// Refused before anything happens, with the names.
	_, err := w.svc.Deploy(ctx, core.DeployRequest{ProjectID: "proj1", Cluster: "main"})
	var missing *core.MissingSecretsError
	if !errors.As(err, &missing) || !slices.Equal(missing.Names, []string{"SMTP", "STRIPE_KEY"}) || !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("a missing secret: %v", err)
	}
	if l := w.view().Secrets; len(l) != 2 || !l[0].Missing || l[0].Name != "SMTP" || len(w.view().Services) != 0 {
		t.Errorf("the console cannot ask for them: %+v", l)
	}
	const key, smtp = "sk_live_\"$x`y`\\z", "first line\nsecond line of it\n"
	w.enter("proj1", map[string]string{"STRIPE_KEY": key, "SMTP": smtp})
	w.enter("proj2", map[string]string{"OTHER": "of another project"})
	if d := w.up("proj1"); d.State != core.DeployLive {
		t.Fatalf("%+v\n%s", d, w.log(d.ID))
	}
	for name, want := range map[string][]string{"web": {"STRIPE_KEY"}, "mail": {"SMTP", "STRIPE_KEY"}, "db": nil, "free": {"SMTP", "STRIPE_KEY"}} {
		got := w.given(name)
		for _, n := range []string{"SMTP", "STRIPE_KEY", "OTHER"} {
			if strings.Contains("\n"+got, "\n"+n+`="`) != slices.Contains(want, n) {
				t.Errorf("%s has %q, want %v", name, got, want)
			}
		}
		v, host := w.at(name)
		unit := w.rem.cluster.specs[host].Units[v.ID]
		if strings.Contains(unit, "sk_live") || strings.Contains(unit, "EnvironmentFile=/var/lib/galactus-cluster/secrets/"+v.ID+".env\n") != (want != nil) {
			t.Errorf("the unit of %s:\n%s", name, unit)
		}
	}

	// Nothing that can be read has a value.
	all, _ := json.Marshal(w.view())
	audit, _ := w.svc.Audit(ctx, w.id, 100)
	said, _ := json.Marshal(audit)
	kv, _ := json.Marshal(w.kv)
	for what, text := range map[string]string{"view": string(all), "audit": string(said), "store": string(kv)} {
		if strings.Contains(text, "sk_live") || strings.Contains(text, "second line") {
			t.Errorf("the %s has a value: %s", what, text)
		}
	}
	if !strings.Contains(string(said), "SMTP, STRIPE_KEY") {
		t.Errorf("not in the audit log: %s", said)
	}
	files, _ := filepath.Glob(filepath.Join(w.svc.secretsDir(), "*"))
	if len(files) != 2 {
		t.Errorf("files: %v", files)
	}
	for _, f := range files {
		if fi, err := os.Stat(f); err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v", f, fi.Mode())
		}
	}

	// A service may print its secrets; nobody reads them there.
	v, _ := w.at("mail")
	var out bytes.Buffer
	if err := w.svc.ServiceLogs(ctx, v.ID, 10, &out); err != nil || strings.Contains(out.String(), "second line") || !strings.Contains(out.String(), "[secret SMTP]") {
		t.Errorf("%v: %s", err, out.String())
	}

	// They survive a restart of galactusd, and a new value a deployment later.
	w.svc.Close()
	w.start()
	w.enter("proj1", map[string]string{"STRIPE_KEY": "sk_live_new"})
	w.until("the new value reaches the service", func() bool { return strings.Contains(w.given("web"), "sk_live_new") })
	if strings.Contains(w.given("db"), "STRIPE") {
		t.Error("a service with an empty list gets one")
	}

	// One that fails its check says so without them, and goes back.
	c := w.commit(map[string]string{DeclarationFile: secretsDecl, "x": "1"}, "broken")
	w.set(func(f *fakeCluster) { f.sick[fakePackage("web", c)] = true })
	d := w.up("proj1")
	if log := w.log(d.ID); d.State != core.DeployFailed || !strings.Contains(log, "panic: broken") || !strings.Contains(log, "[secret STRIPE_KEY]") || strings.Contains(log, "sk_live_new") {
		t.Errorf("%+v\n%s", d, log)
	}
	if !strings.Contains(w.given("web"), "sk_live_new") {
		t.Error("what runs again lost its secret")
	}

	// Moved, it takes them along.
	v, from := w.at("web")
	if err := w.svc.moveNow(v.ID, core.MoveRequest{}, "test"); err != nil {
		t.Fatal(err)
	}
	if _, now := w.at("web"); now == from || !strings.Contains(w.given("web"), "sk_live_new") {
		t.Errorf("on %s: %q", now, w.given("web"))
	}
	if w.rem.cluster.specs[from].Secrets[v.ID] != "" {
		t.Error("they stay where it was")
	}

	// Deleted, it is gone at once, and the next deployment asks for it.
	if err := w.svc.DeleteSecret(ctx, w.id, "proj1", "STRIPE_KEY"); err != nil {
		t.Fatal(err)
	}
	w.until("it is taken away", func() bool { return w.given("web") == "" })
	if err := w.svc.DeleteSecret(ctx, w.id, "proj1", "STRIPE_KEY"); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("deleted twice: %v", err)
	}
	if _, err := w.svc.Deploy(ctx, core.DeployRequest{ProjectID: "proj1", Cluster: "main"}); !errors.As(err, &missing) || !slices.Equal(missing.Names, []string{"STRIPE_KEY"}) {
		t.Errorf("deployed without: %v", err)
	}
	// A version that needs none does not wait for what another wanted.
	w.commit(map[string]string{DeclarationFile: `{"version":1,"cluster":{"services":{"web":{"public":true,"secrets":[]}}}}`}, "no keys")
	if d := w.up("proj1"); d.State != core.DeployLive {
		t.Fatalf("%+v", d)
	}
	if slices.ContainsFunc(w.view().Secrets, func(x core.ProjectSecret) bool { return x.Missing }) {
		t.Errorf("still asked for: %+v", w.view().Secrets)
	}
	// Back to the version that needs it: refused as well.
	if _, err := w.svc.Rollback(ctx, "proj1", "main", ""); !errors.As(err, &missing) {
		t.Errorf("rolled back without: %v", err)
	}

	// They go with the project, and with the cluster.
	for _, v := range w.view().Services {
		if err := w.svc.RemoveService(ctx, v.ID); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.svc.DropProject(ctx, "proj1"); err != nil {
		t.Fatal(err)
	}
	if l := w.view().Secrets; len(l) != 1 || l[0].Name != "OTHER" {
		t.Errorf("left: %+v", l)
	}
	for _, m := range w.view().Machines {
		if err := w.svc.RemoveMachine(ctx, m.ID); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.svc.DeleteCluster(ctx, w.id); err != nil {
		t.Fatal(err)
	}
	if files, _ := filepath.Glob(filepath.Join(w.svc.secretsDir(), "*")); len(files) != 0 {
		t.Errorf("files left: %v", files)
	}
}

func TestSecretsRefused(t *testing.T) {
	w := newClusterWorld(t, 0)
	ctx := context.Background()
	for _, c := range []struct {
		name, value string
	}{{"", "x"}, {"A-B", "x"}, {"1A", "x"}, {"PORT", "x"}, {"GALACTUS_X", "x"}, {"A", ""}, {"A", " \n"}, {"A", "secret\x00value"}, {"A", strings.Repeat("secret", maxSecret)}} {
		err := w.svc.SetSecrets(ctx, w.id, "proj1", map[string]string{c.name: c.value})
		if !errors.Is(err, core.ErrInvalid) || strings.Contains(err.Error(), "secret\x00") || len(err.Error()) > 200 {
			t.Errorf("%q: %v", c.name, err)
		}
	}
	if err := w.svc.SetSecrets(ctx, w.id, "proj1", nil); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("none: %v", err)
	}
	if err := w.svc.SetSecrets(ctx, "nope", "proj1", map[string]string{"A": "x"}); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("no cluster: %v", err)
	}
	if err := w.svc.SetSecrets(ctx, w.id, "nope", map[string]string{"A": "x"}); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("no project: %v", err)
	}
	for decl, want := range map[string]string{
		`{"web":{"secrets":["A B"]}}`:                  "names of environment variables",
		`{"web":{"secrets":["PORT"]}}`:                 "set by Galactus",
		`{"web":{"secrets":["A"],"env":{"A":"x"}}}`:    "leave it out there",
		`{"web":{"secrets":{"A":"sk_live_leaked"}}}`:   "must be a list",
		`{"web":{"secrets":["sk-live-leaked value"]}}`: "never values",
	} {
		_, err := ParseDeclaration([]byte(`{"version":1,"cluster":{"services":` + decl + `}}`))
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "leaked") {
			t.Errorf("%s: %v", decl, err)
		}
	}
}

func TestSecretsMasked(t *testing.T) {
	w := newClusterWorld(t, 0)
	pem := "-----BEGIN PRIVATE KEY-----\nMIIEvQIBADANBgkq\nhkiG9w0BAQEFAASC\n-----END PRIVATE KEY-----\n"
	w.enter("proj1", map[string]string{"PEM": pem, "PW": `p"w/&1234`, "LONG": `p"w/&1234-and-more`, "SHORT": "abc"})
	h := hold{w.id, "proj1"}
	for in, want := range map[string]string{
		"key " + pem + "end": "key [secret PEM]end",
		"web[1]: MIIEvQIBADANBgkq\nweb[1]: hkiG9w0BAQEFAASC": "web[1]: [secret PEM]\nweb[1]: [secret PEM]",
		`u:p"w/&1234@h`:          "u:[secret PW]@h",
		`{"a":"p\"w/&1234"}`:     `{"a":"[secret PW]"}`,
		"x?p=p%22w%2F%261234&b":  "x?p=[secret PW]&b",
		`p"w/&1234-and-more`:     "[secret LONG]",
		"abc -----BEGIN CERT---": "abc -----BEGIN CERT---",
	} {
		if got := w.svc.mask(h, in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	// A log gets the output in pieces.
	path := filepath.Join(t.TempDir(), "log")
	lg, err := openLogFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lg.mask = func() *strings.Replacer { return w.svc.masker(h) }
	for _, p := range []string{"one MIIEvQ", "IBADANBgkq\ntwo ", "hkiG9w0B", "AQEFAASC"} {
		io.WriteString(lg, p)
	}
	lg.Close()
	if b, _ := os.ReadFile(path); string(b) != "one [secret PEM]\ntwo [secret PEM]" {
		t.Errorf("%q", b)
	}
}

// The script that brings them to a machine, in a real shell.
func TestSecretsOnAMachine(t *testing.T) {
	dir := t.TempDir()
	run := func(secrets map[string]string) string {
		t.Helper()
		var b strings.Builder
		b.WriteString("set -u; umask 022\nB='" + dir + "'; D=\"$B/dirty\"; mkdir -p \"$D\"\n" + `put() {
  cat > "$1.new" || exit 1
  if cmp -s "$1.new" "$1"; then rm -f "$1.new"; return; fi
  : > "$D/$2"; mv "$1.new" "$1" || exit 1
}
taken() { false; }
`)
		if err := putSecrets(&b, dir, secrets); err != nil {
			t.Fatal(err)
		}
		b.WriteString(tidySecrets(secrets) + "ls \"$D\"; rm -f \"$D\"/*\n")
		c := exec.Command("bash", "-s")
		c.Stdin = strings.NewReader(b.String())
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return strings.Join(strings.Fields(string(out)), " ")
	}
	one := "A=\"\\$HOME \\`id\\`\nGALACTUS_EOF\n\"\n"
	if got := run(map[string]string{"one": one, "two": "B=\"b\"\n"}); got != "one two" {
		t.Errorf("restarted: %q", got)
	}
	if b, _ := os.ReadFile(secretFile(dir, "one")); string(b) != one {
		t.Errorf("written: %q", b)
	}
	for p, want := range map[string]os.FileMode{secretFile(dir, "one"): 0o600, dir + "/secrets": 0o700} {
		if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != want {
			t.Errorf("%s: %v %v", p, fi.Mode(), err)
		}
	}
	if got := run(map[string]string{"one": one, "two": "B=\"c\"\n"}); got != "two" {
		t.Errorf("restarted by a new value: %q", got)
	}
	if got := run(map[string]string{"two": "B=\"c\"\n"}); got != "" {
		t.Errorf("restarted: %q", got)
	}
	run(nil)
	if left, _ := filepath.Glob(dir + "/secrets/*"); len(left) != 0 {
		t.Errorf("left: %v", left)
	}
	if err := putSecrets(&strings.Builder{}, dir, map[string]string{"../x": "A"}); err == nil {
		t.Error("a path as an ID")
	}
}
