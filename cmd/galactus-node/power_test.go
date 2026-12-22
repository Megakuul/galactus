package main

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type planValue struct {
	plan, setting string
	onBattery     bool
}

type fakePlans struct {
	names     []string
	values    map[planValue]uint32
	refuse    string // a setting that cannot be written
	policy    string
	hibernate bool
	activated int
}

func (f *fakePlans) plans() ([]string, error) { return f.names, nil }
func (f *fakePlans) read(plan string, s powerSetting, b bool) (uint32, error) {
	v, ok := f.values[planValue{plan, s.guid, b}]
	if !ok {
		return 0, errNoPowerSetting
	}
	return v, nil
}
func (f *fakePlans) write(plan string, s powerSetting, b bool, v uint32) error {
	if s.guid == f.refuse {
		return errors.New("access denied")
	}
	f.values[planValue{plan, s.guid, b}] = v
	return nil
}
func (f *fakePlans) activate() error                            { f.activated++; return nil }
func (f *fakePlans) policyForces(s powerSetting, onB bool) bool { return s.guid == f.policy && !onB }
func (f *fakePlans) hibernation() (bool, error)                 { return f.hibernate, nil }
func (f *fakePlans) setHibernation(on bool) error               { f.hibernate = on; return nil }

func newFakePlans() *fakePlans {
	f := &fakePlans{names: []string{"balanced", "vendor"}, values: map[planValue]uint32{}, hibernate: true}
	for _, p := range f.names {
		for i, s := range awakeSettings {
			f.values[planValue{p, s.guid, false}] = uint32(i + 1)
			f.values[planValue{p, s.guid, true}] = uint32(i + 11)
		}
	}
	return f
}

// TestKeepAwake: every plan loses its sleep and lid actions, a second run
// keeps the first record, and restoring gives back exactly what was there.
func TestKeepAwake(t *testing.T) {
	f := newFakePlans()
	lid := awakeSettings[0].guid
	// The second plan lacks one setting, as plans on some machines do.
	delete(f.values, planValue{"vendor", lid, true})
	was := maps.Clone(f.values)
	file := filepath.Join(t.TempDir(), "sub", "before.json")
	for range 2 {
		if problems, err := keepAwake(f, file); err != nil || len(problems) != 0 {
			t.Fatal(problems, err)
		}
		for k, v := range f.values {
			if v != 0 {
				t.Errorf("%+v is still %d", k, v)
			}
		}
		if _, added := f.values[planValue{"vendor", lid, true}]; added || f.hibernate {
			t.Error("wrote a setting the plan does not have, or left hibernation on")
		}
	}
	if f.activated == 0 {
		t.Error("the plan was not activated")
	}
	// What somebody sets after the installation is theirs.
	was[planValue{"balanced", lid, false}] = 3
	f.values[planValue{"balanced", lid, false}] = 3
	if problems, err := restorePower(f, file); err != nil || len(problems) != 0 {
		t.Fatal(problems, err)
	}
	if !maps.Equal(f.values, was) || !f.hibernate {
		t.Errorf("restored %v, want %v", f.values, was)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Error("the record is still there")
	}
	if problems, err := restorePower(f, file); err != nil || len(problems) != 0 {
		t.Error("nothing to restore:", problems, err)
	}
}

func TestKeepAwakeProblems(t *testing.T) {
	f := newFakePlans()
	f.refuse, f.policy = awakeSettings[2].guid, awakeSettings[0].guid
	file := filepath.Join(t.TempDir(), "before.json")
	problems, err := keepAwake(f, file)
	all := strings.Join(problems, "\n")
	// Two plans, two power sources, and the policy for one of them.
	if err != nil || len(problems) != 5 || !strings.Contains(all, "sleep when idle (on battery, plan vendor) could not be switched off: access denied") || !strings.Contains(all, "a group policy decides closing the lid (plugged in)") {
		t.Fatalf("%v\n%s", err, all)
	}
	if f.values[planValue{"balanced", awakeSettings[0].guid, true}] != 0 {
		t.Error("one refused setting stopped the others")
	}
	// A record that cannot be read is not overwritten.
	os.WriteFile(file, []byte("{broken"), 0o644)
	if _, err := keepAwake(f, file); err == nil {
		t.Error("overwrote an unreadable record")
	}
}
