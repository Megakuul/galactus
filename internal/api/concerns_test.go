package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/access"
	"github.com/megakuul/galactus/internal/core"
)

// Two administrators with a phone each: only the one something is for is told.
func TestPushOnlyToWhomItConcerns(t *testing.T) {
	e, mine := closingEnv(t)
	ctx := context.Background()
	me := e.srv.access.Operator(ctx)
	anna := e.user("Anna", access.RoleAdmin)
	e.loginAs(anna)
	hers := newBrowser(t)
	// One client for both fake push services.
	e.srv.push.client = mine.ts.Client()
	wantStatus(t, e.do("POST", "/api/v1/push/subscribe", strings.Replace(hers.subscription(), `{`, `{"close":true,`, 1)), 200)

	q := core.Question{ID: "q1", ProjectID: "p1", Text: "Which database?", For: me}
	e.bus.Publish(core.TopicQuestion, q)
	mine.next("my question")
	hers.none("my question")

	q.For, q.PassedBy, q.PassNote = anna.ID, me, "you know the schema"
	e.bus.Publish(core.TopicQuestion, q)
	if p, _ := hers.next("passed on"); !strings.Contains(p.Title, "Question from ") || !strings.Contains(p.Body, "you know the schema") {
		t.Errorf("passed on: %+v", p)
	}
	mine.closes("question-q1")

	// I take it back: hers goes, and I am not told what I just did.
	q.For, q.PassedBy, q.PassNote = me, me, ""
	e.bus.Publish(core.TopicQuestion, q)
	hers.closes("question-q1")
	mine.none("taken over by myself")

	if err := e.srv.access.SetSessionUser(ctx, "s1", anna.ID); err != nil {
		t.Fatal(err)
	}
	s := core.Session{ID: "s1", ProjectID: "p1", State: core.SessionFailed}
	e.bus.Publish(core.TopicSessionState, s)
	hers.next("her session")
	mine.none("her session")
	if err := e.srv.access.SetOwner(ctx, access.Account, "a1", me); err != nil {
		t.Fatal(err)
	}
	e.bus.Publish(core.TopicAccountLogin, core.Account{ID: "a1", NeedsLogin: true})
	mine.next("my account")
	hers.none("my account")

	// Anna's session wrote the commit. An update that fails is hers; what I
	// start by hand is mine.
	e.srv.deps.Deliveries = func(context.Context, string, int) ([]core.Delivered, error) {
		return []core.Delivered{{Commit: "c1", SessionID: "s1"}}, nil
	}
	failed := core.Deployment{ID: "d1", ProjectID: "p1", ClusterID: "c", Commit: "c1", State: core.DeployFailed, Automatic: true}
	e.bus.Publish(core.TopicDeployment, failed)
	hers.next("her update")
	mine.none("her update")
	failed.ID, failed.Automatic, failed.StartedBy = "d2", false, me
	e.bus.Publish(core.TopicDeployment, failed)
	mine.next("my deployment")
	hers.none("my deployment")

	var people []struct{ ID string }
	if err := json.Unmarshal([]byte(readBody(t, e.do("GET", "/api/v1/questions/q1/people", ""))), &people); err != nil || len(people) != 2 {
		t.Errorf("who could answer: %v, %v", people, err)
	}
}
