package inbox

import (
	"context"
	"errors"
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

func TestPassQuestion(t *testing.T) {
	ib, st, _ := newInbox()
	gone := map[string]bool{}
	ib.Concerns = func(context.Context, string, string) string { return "linus" }
	ib.MayAnswer = func(_ context.Context, id, _ string) bool { return (id == "linus" || id == "anna") && !gone[id] }
	ctx := core.WithActor(context.Background(), "linus")
	is := func(what, id, who, by, note string) {
		t.Helper()
		q, err := ib.Get(ctx, id)
		if err != nil || q.For != who || q.PassedBy != by || q.PassNote != note {
			t.Errorf("%s: for %q by %q %q, %v", what, q.For, q.PassedBy, q.PassNote, err)
		}
	}
	q := ask(t, ib)
	is("asked", q.ID, "linus", "", "")
	if _, err := ib.Pass(ctx, q.ID, "guest", ""); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("passed to somebody who cannot answer: %v", err)
	}
	if _, err := ib.Pass(ctx, q.ID, "anna", " you know the schema "); err != nil {
		t.Fatal(err)
	}
	is("passed on", q.ID, "anna", "linus", "you know the schema")

	// Anna leaves: it goes back instead of waiting for nobody.
	gone["anna"] = true
	is("before anybody noticed", q.ID, "linus", "", "")
	if err := ib.Readdress(ctx); err != nil {
		t.Fatal(err)
	}
	if kept, _ := st.GetQuestion(ctx, q.ID); kept.For != "linus" {
		t.Errorf("stored for %q", kept.For)
	}
	if _, err := ib.Pass(ctx, q.ID, core.Everyone, ""); err != nil {
		t.Fatal(err)
	}
	is("for everyone", q.ID, core.Everyone, "linus", "")
	if err := ib.Answer(ctx, q.ID, "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := ib.Pass(ctx, q.ID, "linus", ""); !errors.Is(err, core.ErrConflict) {
		t.Errorf("an answered question was passed on: %v", err)
	}

	// One from before questions were addressed.
	if err := st.PutQuestion(ctx, core.Question{ID: "old", ProjectID: "p", SessionID: "s", Text: "?"}); err != nil {
		t.Fatal(err)
	}
	if open, err := ib.Open(ctx, ""); err != nil || len(open) != 1 || open[0].For != "linus" {
		t.Errorf("open: %+v, %v", open, err)
	}
}
