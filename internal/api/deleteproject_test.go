package api

import (
	"strings"
	"testing"
	"time"
)

func TestDeleteProjectNeedsConfirmation(t *testing.T) {
	e := newEnv(t)
	register(t, e)
	for _, body := range []string{`{}`, `{"confirm":""}`, `{"confirm":"Proj p1"}`} {
		wantStatus(t, e.do("POST", "/api/v1/projects/p1/delete", body), 400)
	}
	e.confirmAgo(reauthWindow + time.Minute)
	wantStatus(t, e.do("POST", "/api/v1/projects/p1/delete", `{"confirm":"slug-p1"}`), 403)
	e.confirmAgo(time.Second)
	if got := wantStatus(t, e.do("POST", "/api/v1/projects/p1/delete", `{"confirm":"slug-p1"}`), 200); !strings.Contains(got, "laptop") {
		t.Error(got)
	}
}
