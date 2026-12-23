package api

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/megakuul/galactus/internal/access"
	"github.com/megakuul/galactus/internal/core"
)

type fakeDisk struct {
	st        core.DiskStatus
	refreshed bool
}

func (f *fakeDisk) Status(context.Context) (core.DiskStatus, error) { return f.st, nil }
func (f *fakeDisk) Configure(_ context.Context, set core.DiskSettings) error {
	if err := set.Validate(); err != nil {
		return err
	}
	f.st.Settings = set
	return nil
}

func (f *fakeDisk) Usage(_ context.Context, refresh bool) (core.DiskUsage, error) {
	f.refreshed = refresh
	return core.DiskUsage{Kinds: []core.DiskKindUsage{{Kind: core.DiskCaches, Bytes: 7}}}, nil
}

// What uses the disk, and deleting caches, are for administrators.
func TestDiskUsage(t *testing.T) {
	f := &fakeDisk{}
	e := newEnv(t, func(s *envSetup) { s.deps.Disk = f })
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
