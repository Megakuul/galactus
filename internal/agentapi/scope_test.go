package agentapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/model3d"
)

type scopeNodes struct{ core.Nodes }

func (scopeNodes) List(context.Context) ([]core.Node, error) {
	return []core.Node{{ID: "n1", Name: "mine"}, {ID: "n2", Name: "theirs"}}, nil
}
func (scopeNodes) Get(_ context.Context, idOrName string) (core.Node, error) {
	switch idOrName {
	case "n1", "mine":
		return core.Node{ID: "n1", Name: "mine"}, nil
	case "n2", "theirs":
		return core.Node{ID: "n2", Name: "theirs"}, nil
	}
	return core.Node{}, core.ErrNotFound
}
func (scopeNodes) Screenshot(context.Context, string) ([]byte, error) { return []byte("png"), nil }

type scopeAccess struct{ actor, writer string }

func (a scopeAccess) MayUse(_ context.Context, userID, kind, id string) bool {
	return userID == "" || userID == "admin" || (kind == core.KindNode && id == "n1")
}
func (a scopeAccess) SessionActor(context.Context, string) string     { return a.actor }
func (a scopeAccess) SessionWriters(context.Context, string) []string { return []string{a.writer} }
func (scopeAccess) WroteTo(context.Context, string, []string) error   { return nil }
func (scopeAccess) BindSession(context.Context, string, string) error { return nil }
func (scopeAccess) Own(context.Context, string, string, string) error { return nil }

// A session sees the fleet of the user it works for: other nodes are not
// listed, not found by name and not photographed.
func TestSessionSeesItsUsersNodes(t *testing.T) {
	ctx := context.Background()
	view := func(actor string) core.Nodes {
		srv := &Server{deps: Deps{Nodes: scopeNodes{}, Access: scopeAccess{actor: actor}}}
		return (&session{srv: srv, s: core.Session{ID: "s1"}}).nodes()
	}
	bob := view("bob")
	if list, _ := bob.List(ctx); len(list) != 1 || list[0].ID != "n1" {
		t.Fatalf("list = %+v", list)
	}
	if _, err := bob.Get(ctx, "theirs"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("a node of somebody else, by name: %v", err)
	}
	if _, err := bob.Screenshot(ctx, "n2"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("screenshot of somebody else's node: %v", err)
	}
	if _, err := bob.Screenshot(ctx, "n1"); err != nil {
		t.Fatal(err)
	}
	// No user: everything, as before there were users.
	if list, _ := view("").List(ctx); len(list) != 2 {
		t.Fatalf("unrestricted list = %+v", list)
	}
}

// A session whose user may not deploy in the console gets nowhere near a
// cluster; one that works for nobody in particular is not restricted.
func TestDeployingTakesTheRight(t *testing.T) {
	calls := map[string]func(*session, http.ResponseWriter, *http.Request){
		"clusters": (*session).handleClusters, "deploy": (*session).handleDeploy, "rollback": (*session).handleRollback,
		"deployments": (*session).handleDeployments, "deployment": (*session).handleDeployment, "logs": (*session).handleDeploymentLogs,
		"backups": (*session).handleBackups, "backup": (*session).handleBackup,
	}
	run := func(actor, writer, name string) *httptest.ResponseRecorder {
		ss := &session{srv: &Server{deps: Deps{Deployments: noClusters{}, Access: scopeAccess{actor: actor, writer: writer}}}, s: core.Session{ID: "s1", ProjectID: "p1"}}
		w := httptest.NewRecorder()
		calls[name](ss, w, httptest.NewRequest("POST", "/", strings.NewReader(`{"cluster":"prod"}`)))
		return w
	}
	for name := range calls {
		// Bob's own session, and what Bob wrote into another one.
		for _, whose := range []string{"bob", "admin", ""} {
			if w := run(whose, "bob", name); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "ask an administrator or maintainer") {
				t.Errorf("%s in the session of %q: %d %s", name, whose, w.Code, w.Body)
			}
		}
		if w := run("bob", "admin", name); w.Code != http.StatusForbidden {
			t.Errorf("%s in bob's session: %d %s", name, w.Code, w.Body)
		}
	}
	for _, whose := range []string{"", "admin"} {
		if w := run(whose, whose, "clusters"); w.Code != http.StatusOK {
			t.Errorf("for %q: %d %s", whose, w.Code, w.Body)
		}
	}
}

type noClusters struct{ core.Deployments }

func (noClusters) Clusters(context.Context) ([]core.ClusterView, error) { return nil, nil }

// The credit for 3D models is spent only for users who may.
func TestModels3DTakeTheRight(t *testing.T) {
	calls := map[string]func(*session, http.ResponseWriter, *http.Request){
		"start": (*session).handleModel3DStart, "state": (*session).handleModel3D, "file": (*session).handleModel3DFile, "tools": (*session).handleModel3DTools,
	}
	for name, call := range calls {
		for actor, want := range map[string]int{"bob": http.StatusForbidden, "": http.StatusNotImplemented} {
			deps := Deps{Access: scopeAccess{actor: actor}}
			if actor != "" {
				deps.Models3D = &model3d.Service{}
			}
			w := httptest.NewRecorder()
			call(&session{srv: &Server{deps: deps}, s: core.Session{ID: "s1", ProjectID: "p1"}}, w, httptest.NewRequest("POST", "/", nil))
			if w.Code != want {
				t.Errorf("%s for %q: %d %s", name, actor, w.Code, w.Body)
			}
		}
	}
}
