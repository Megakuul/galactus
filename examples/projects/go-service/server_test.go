package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func newTestServer(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "notes.sqlite")
	store, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	ts := httptest.NewServer(NewServer(store).Routes())
	t.Cleanup(ts.Close)
	return ts, path
}

func do(t *testing.T, method, url, body string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func TestHealth(t *testing.T) {
	ts, _ := newTestServer(t)
	if resp := do(t, "GET", ts.URL+"/health", ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("health: %d", resp.StatusCode)
	}
}

func TestNotesCRUD(t *testing.T) {
	ts, _ := newTestServer(t)

	resp := do(t, "POST", ts.URL+"/notes", `{"text":"  buy milk  "}`)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create: %d", resp.StatusCode)
	}
	var n Note
	if err := json.NewDecoder(resp.Body).Decode(&n); err != nil {
		t.Fatal(err)
	}
	if n.ID == 0 || n.Text != "buy milk" {
		t.Fatalf("created %+v", n)
	}
	if loc := resp.Header.Get("Location"); loc != "/notes/1" {
		t.Errorf("Location %q", loc)
	}

	resp = do(t, "GET", ts.URL+"/notes", "")
	var list []Note
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Text != "buy milk" {
		t.Fatalf("list %+v", list)
	}

	if resp := do(t, "DELETE", ts.URL+"/notes/1", ""); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete: %d", resp.StatusCode)
	}
	if resp := do(t, "GET", ts.URL+"/notes/1", ""); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("get after delete: %d", resp.StatusCode)
	}
}

func TestCreateRejectsBadInput(t *testing.T) {
	ts, _ := newTestServer(t)
	for _, body := range []string{``, `{}`, `{"text":"   "}`, `{"text":"x","extra":1}`, `{"text":"` + strings.Repeat("a", 5000) + `"}`} {
		if resp := do(t, "POST", ts.URL+"/notes", body); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("body %.20q: status %d, want 400", body, resp.StatusCode)
		}
	}
	if resp := do(t, "GET", ts.URL+"/notes/abc", ""); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("bad id: %d", resp.StatusCode)
	}
}

func TestNotesSurviveReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "notes.sqlite")
	s, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create(t.Context(), "persisted"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	n, err := s.Get(t.Context(), 1)
	if err != nil || n.Text != "persisted" {
		t.Fatalf("after reopen: %+v, %v", n, err)
	}
}
