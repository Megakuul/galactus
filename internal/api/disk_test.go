package api

import (
	"context"
	"encoding/json"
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
