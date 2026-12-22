package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// A Windows node installed as a service has to stay awake: a laptop used as
// a server suspends when its lid closes, and a desktop edition suspends when
// nobody touches it, whatever the helper is doing. `setup` switches that off
// in the machine's power plans and remembers what was set, so that `service
// uninstall` can put it back. The decisions are here, apart from the calls
// into Windows, so that they are tested on every system.

// powerSetting is one setting of a Windows power plan. In all of them 0 is
// "do nothing" or "never".
type powerSetting struct {
	name     string
	subgroup string
	guid     string
}

const (
	subgroupSleep   = "{238C9FA8-0AAD-41ED-83F4-97BE242C8F20}"
	subgroupButtons = "{4F971E89-EEBD-4455-A8DE-9E59040E7347}"
)

// The power button is not here: pressing it is a decision, and it shuts the
// machine down properly. Neither is the action at a critically low battery,
// which protects the disk.
var awakeSettings = []powerSetting{
	{"closing the lid", subgroupButtons, "{5CA83367-6E45-459F-A27B-476B1D01C936}"},
	{"the sleep button", subgroupButtons, "{96996BC0-AD50-47EC-923B-6F41874DD9EB}"},
	{"sleep when idle", subgroupSleep, "{29F6C1DB-86DA-48C5-9FDB-F2B67B1F44DA}"},
	{"sleep after an unattended wake-up", subgroupSleep, "{7BC4A2F9-D8FC-4469-B07B-33EB785AACA0}"},
	{"hibernate when idle", subgroupSleep, "{9D7815A6-7EE4-497E-8888-515A05F02364}"},
	{"hybrid sleep", subgroupSleep, "{94AC6D29-73CE-41A6-809F-6363BA21B47E}"},
}

// errNoPowerSetting: this machine does not have the setting.
var errNoPowerSetting = errors.New("no such power setting")

// powerPlans is what Windows offers for the power plans. onBattery selects
// between the two values every setting has.
type powerPlans interface {
	plans() ([]string, error)
	read(plan string, s powerSetting, onBattery bool) (uint32, error)
	write(plan string, s powerSetting, onBattery bool, value uint32) error
	// activate makes changed values of the active plan take effect.
	activate() error
	// policyForces reports that a group policy decides the setting, so that
	// the plan's value has no effect.
	policyForces(s powerSetting, onBattery bool) bool
	hibernation() (on bool, err error)
	setHibernation(on bool) error
}

// powerBefore is what the machine had before `setup` changed it.
type powerBefore struct {
	Hibernation bool               `json:"hibernation"`
	Settings    []powerBeforeValue `json:"settings"`
}

type powerBeforeValue struct {
	Plan      string `json:"plan"`
	Setting   string `json:"setting"`
	OnBattery bool   `json:"on_battery"`
	Value     uint32 `json:"value"`
}

func (b *powerBefore) has(plan, setting string, onBattery bool) bool {
	for _, v := range b.Settings {
		if v.Plan == plan && v.Setting == setting && v.OnBattery == onBattery {
			return true
		}
	}
	return false
}

func powerSource(onBattery bool) string {
	if onBattery {
		return "on battery"
	}
	return "plugged in"
}

// keepAwake switches sleep, hibernation and the lid off in every power plan,
// not only the active one: vendor tools and users switch plans. What it
// replaces is written to file before anything is changed; values already
// recorded there by an earlier run are the original ones and stay. It
// changes what it can and returns what it could not.
func keepAwake(p powerPlans, file string) (problems []string, err error) {
	var before powerBefore
	if err := readJSON(file, &before); err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	hibernation, err := p.hibernation()
	if err != nil {
		return nil, fmt.Errorf("cannot tell whether hibernation is on: %w", err)
	}
	before.Hibernation = before.Hibernation || hibernation
	plans, err := p.plans()
	if err != nil {
		return nil, fmt.Errorf("cannot list the power plans: %w", err)
	}

	var change []powerBeforeValue
	for _, plan := range plans {
		for _, s := range awakeSettings {
			for _, onBattery := range []bool{false, true} {
				v, err := p.read(plan, s, onBattery)
				if errors.Is(err, errNoPowerSetting) {
					continue
				}
				if err != nil {
					problems = append(problems, fmt.Sprintf("%s (%s, plan %s) could not be read: %v", s.name, powerSource(onBattery), plan, err))
					continue
				}
				if v == 0 {
					continue
				}
				c := powerBeforeValue{plan, s.guid, onBattery, v}
				change = append(change, c)
				if !before.has(plan, s.guid, onBattery) {
					before.Settings = append(before.Settings, c)
				}
			}
		}
	}
	b, _ := json.MarshalIndent(before, "", "  ")
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(file, append(b, '\n'), 0o644); err != nil {
		return nil, err
	}

	for _, c := range change {
		s, _ := awakeSetting(c.Setting)
		if err := p.write(c.Plan, s, c.OnBattery, 0); err != nil {
			problems = append(problems, fmt.Sprintf("%s (%s, plan %s) could not be switched off: %v", s.name, powerSource(c.OnBattery), c.Plan, err))
		}
	}
	if err := p.activate(); err != nil {
		problems = append(problems, fmt.Sprintf("the changed power plan could not be activated; it applies after a reboot: %v", err))
	}
	if hibernation {
		if err := p.setHibernation(false); err != nil {
			problems = append(problems, fmt.Sprintf("hibernation could not be switched off: %v", err))
		}
	}
	for _, s := range awakeSettings {
		for _, onBattery := range []bool{false, true} {
			if p.policyForces(s, onBattery) {
				problems = append(problems, fmt.Sprintf("a group policy decides %s (%s); have it changed where the policy is managed", s.name, powerSource(onBattery)))
			}
		}
	}
	return problems, nil
}

// restorePower puts back what keepAwake recorded, except where somebody has
// changed the setting since.
func restorePower(p powerPlans, file string) (problems []string, err error) {
	var before powerBefore
	if err := readJSON(file, &before); err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	// Hibernation first: without it Windows may refuse the settings that
	// need it.
	if before.Hibernation {
		if err := p.setHibernation(true); err != nil {
			problems = append(problems, fmt.Sprintf("hibernation could not be switched on again: %v", err))
		}
	}
	for _, c := range before.Settings {
		s, ok := awakeSetting(c.Setting)
		if !ok {
			continue
		}
		if v, err := p.read(c.Plan, s, c.OnBattery); err != nil || v != 0 {
			continue // the plan is gone, or somebody decided otherwise
		}
		if err := p.write(c.Plan, s, c.OnBattery, c.Value); err != nil {
			problems = append(problems, fmt.Sprintf("%s (%s, plan %s) could not be restored to %d: %v", s.name, powerSource(c.OnBattery), c.Plan, c.Value, err))
		}
	}
	if err := p.activate(); err != nil {
		problems = append(problems, fmt.Sprintf("the restored power plan could not be activated; it applies after a reboot: %v", err))
	}
	if len(problems) > 0 {
		return problems, nil
	}
	return nil, os.Remove(file)
}

func awakeSetting(guid string) (powerSetting, bool) {
	for _, s := range awakeSettings {
		if s.guid == guid {
			return s, true
		}
	}
	return powerSetting{}, false
}

func readJSON(file string, v any) error {
	b, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	return nil
}
