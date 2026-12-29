package api

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/access"
	"github.com/megakuul/galactus/internal/core"
)

type fakeDisk struct{ st core.DiskStatus }

func (f *fakeDisk) Status(context.Context) (core.DiskStatus, error) { return f.st, nil }
func (f *fakeDisk) Configure(_ context.Context, set core.DiskSettings) error {
	if err := set.Validate(); err != nil {
		return err
	}
	f.st.Settings = set
	return nil
}

// fakeRoom moves and frees nothing, and keeps what it was asked for.
type fakeRoom struct {
	DiskRoom
	refreshed bool
	asked     []string
}

func (f *fakeRoom) Usage(_ context.Context, refresh bool) (core.DiskUsage, error) {
	f.refreshed = refresh
	return core.DiskUsage{Kinds: []core.DiskKindUsage{{Kind: core.DiskCaches, Bytes: 7}}}, nil
}

func (f *fakeRoom) Work() []core.DiskWork {
	return []core.DiskWork{{Kind: core.DiskWorkMove, State: core.DiskWorkRunning}}
}
func (f *fakeRoom) Move(_ context.Context, m core.DiskMove) error {
	f.asked = append(f.asked, "move "+m.SessionID+" to "+m.To)
	return nil
}
func (f *fakeRoom) Free(_ context.Context, disk string) error {
	f.asked = append(f.asked, "free "+disk)
	return nil
}
func (f *fakeRoom) Files(_ context.Context, id string) (core.DiskFiles, error) {
	return core.DiskFiles{SessionID: id, Lost: "2 commits"}, nil
}
func (f *fakeRoom) Remove(_ context.Context, id string, discard bool) error {
	if !discard {
		return fmt.Errorf("%w: 2 commits exist nowhere else", core.ErrConflict)
	}
	f.asked = append(f.asked, "remove "+id)
	return nil
}

// Making room is for administrators, and unsaved work needs an extra yes.
func TestDiskRoom(t *testing.T) {
	f := &fakeRoom{}
	e := newEnv(t, func(s *envSetup) { s.deps.DiskRoom = f })
	e.loginAs(e.user("Eve", access.RoleGuest))
	for _, r := range [][3]string{{"GET", "work", ""}, {"POST", "move", `{}`}, {"POST", "free", `{}`}, {"GET", "sessions/s1", ""}, {"POST", "sessions/s1/remove", `{}`}} {
		wantStatus(t, e.do(r[0], "/api/v1/disk/"+r[1], r[2]), 403)
	}
	e.loginAs(e.admin())
	if body := wantStatus(t, e.do("GET", "/api/v1/disk/sessions/s1", ""), 200); !strings.Contains(body, "2 commits") {
		t.Error(body)
	}
	wantStatus(t, e.do("POST", "/api/v1/disk/sessions/s1/remove", `{}`), 409)
	wantStatus(t, e.do("POST", "/api/v1/disk/sessions/s1/remove", `{"discard":true}`), 200)
	wantStatus(t, e.do("POST", "/api/v1/disk/free", `{"disk":"main"}`), 200)
	body := wantStatus(t, e.do("POST", "/api/v1/disk/move", `{"session_id":"s1","to":"two"}`), 200)
	if !strings.Contains(body, "running") || strings.Join(f.asked, ", ") != "remove s1, free main, move s1 to two" {
		t.Error(body, f.asked)
	}
}

// What uses the disk, and deleting caches, are for administrators.
func TestDiskUsage(t *testing.T) {
	f := &fakeRoom{}
	e := newEnv(t, func(s *envSetup) { s.deps.DiskRoom = f })
	e.loginAs(e.admin())
	var u core.DiskUsage
	body := wantStatus(t, e.do("GET", "/api/v1/disk/usage", ""), 200)
	if err := json.Unmarshal([]byte(body), &u); err != nil || len(u.Kinds) != 1 || u.Kinds[0].Bytes != 7 || f.refreshed {
		t.Errorf("%s: %v", body, err)
	}
	wantStatus(t, e.do("GET", "/api/v1/disk/usage?refresh=1", ""), 200)
	if !f.refreshed {
		t.Error("refresh was not passed on")
	}
	e.loginAs(e.user("Eve", access.RoleGuest))
	wantStatus(t, e.do("GET", "/api/v1/disk/usage", ""), 403)
	wantStatus(t, e.do("POST", "/api/v1/disk/clean", ""), 403)
}

func TestDisk(t *testing.T) {
	f := &fakeDisk{st: core.DiskStatus{Settings: core.DefaultDiskSettings, Level: core.DiskLow, FreeBytes: 5}}
	e := newEnv(t, func(s *envSetup) { s.deps.Disk = f })
	e.loginAs(e.admin())
	body := wantStatus(t, e.do("PUT", "/api/v1/disk", `{"warn_gb":20}`), 200)
	var st core.DiskStatus
	if err := json.Unmarshal([]byte(body), &st); err != nil || st.Settings != (core.DiskSettings{WarnGB: 20, StopGB: core.DefaultDiskSettings.StopGB}) || st.Level != core.DiskLow {
		t.Errorf("%s: %v", body, err)
	}
	wantStatus(t, e.do("PUT", "/api/v1/disk", `{"warn_gb":1}`), 400)

	// Everybody is warned; only administrators set the limits.
	e.loginAs(e.user("Eve", access.RoleGuest))
	wantStatus(t, e.do("GET", "/api/v1/disk", ""), 200)
	wantStatus(t, e.do("PUT", "/api/v1/disk", `{"warn_gb":9}`), 403)
}
