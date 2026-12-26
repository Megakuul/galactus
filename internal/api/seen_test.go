package api

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/access"
	"github.com/megakuul/galactus/internal/core"
)

func TestSeenPerPerson(t *testing.T) {
	e := newEnv(t)
	get := func() string { t.Helper(); return wantStatus(t, e.do("GET", "/api/v1/me/seen", ""), 200) }
	put := func(name, at string) {
		t.Helper()
		wantStatus(t, e.do("PUT", "/api/v1/me/seen", fmt.Sprintf(`{"marks":{%q:%q}}`, name, at)), 200)
	}
	admin := e.admin()
	e.loginAs(admin)
	if got := get(); !strings.Contains(got, `"marks":{}`) {
		t.Fatal(got)
	}
	ch, cancel := e.bus.Subscribe(core.TopicSeen)
	defer cancel()
	put("s1", "2020-01-02T00:00:00.5Z")
	m := <-ch
	if v := m.Payload.(core.Seen); v.UserID != admin.ID || v.Marks["s1"] == "" {
		t.Fatalf("%+v", v)
	}
	// Late, senseless and unchanged marks are taken without a word.
	put("s1", "2020-01-01T00:00:00Z")
	put("s1", "yesterday")
	if got := get(); !strings.Contains(got, "2020-01-02T00:00:00.5Z") {
		t.Fatal(got)
	}
	select {
	case m := <-ch:
		t.Fatalf("published %+v", m)
	default:
	}
	// Nobody else gets them, administrators neither.
	other := access.User{ID: "other", Role: access.RoleAdmin}
	if e.srv.visible(t.Context(), other, m.Topic, m.Payload) || !e.srv.visible(t.Context(), admin, m.Topic, m.Payload) {
		t.Error("the marks reach the wrong person")
	}
}

func TestMergeSeen(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	at := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339Nano) }
	marks := map[string]string{"rests": at(-9000 * time.Hour)}
	// A fast clock must not hide what is still to come.
	mergeSeen(marks, map[string]string{"n:q": at(time.Hour), strings.Repeat("x", maxSeenName+1): at(0)}, now)
	if marks["n:q"] != at(0) || len(marks) != 2 {
		t.Fatal(marks)
	}
	add := map[string]string{}
	for i := range maxSeen {
		add[fmt.Sprintf("n:%d", i)] = at(-time.Duration(i) * time.Second)
	}
	mergeSeen(marks, add, now)
	if len(marks) != maxSeen || marks["rests"] == "" || marks["n:0"] == "" || marks[fmt.Sprintf("n:%d", maxSeen-1)] != "" {
		t.Fatalf("%d, %q", len(marks), marks["rests"])
	}
}
