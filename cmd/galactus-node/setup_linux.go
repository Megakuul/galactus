package main

import (
	"os"
	"path/filepath"
	"strings"
)

// What logind does when the lid closes, and whether anything (a desktop's
// power settings, the login screen's idle timer) may suspend the machine,
// belongs to the administrator. Two drop-ins decide both; removing them
// undoes it.
var sleepDropIns = []struct{ path, text string }{
	{"systemd/logind.conf.d/50-galactus-node.conf", `# Written by galactus-node setup: this machine is a Galactus node and
# keeps running with its lid closed. galactus-node service uninstall
# removes this file.
[Login]
HandleLidSwitch=ignore
HandleLidSwitchExternalPower=ignore
HandleLidSwitchDocked=ignore
`},
	{"systemd/sleep.conf.d/50-galactus-node.conf", `# Written by galactus-node setup: this machine is a Galactus node and does
# not sleep. galactus-node service uninstall removes this file.
[Sleep]
AllowSuspend=no
AllowHibernation=no
AllowSuspendThenHibernate=no
AllowHybridSleep=no
`},
}

const reloadLogind = "systemctl kill --signal=HUP systemd-logind"

func preventSleep(e *svcEnv) {
	if e.nixOS {
		e.say("The helper keeps this machine awake as far as your user may. For the closed lid, and while nobody is logged in, add to the NixOS configuration:")
		e.say(`    services.logind.settings.Login.HandleLidSwitch = "ignore";`)
		e.say(`    systemd.targets.sleep.enable = false;`)
		return
	}
	var script []string
	for _, d := range sleepDropIns {
		path := filepath.Join(e.etc, d.path)
		if b, err := os.ReadFile(path); err == nil && string(b) == d.text {
			continue
		}
		// The texts contain no quotes: they would end the words here.
		lines := strings.Split(strings.TrimSuffix(d.text, "\n"), "\n")
		script = append(script, "mkdir -p "+filepath.Dir(path), `printf "%s\n" "`+strings.Join(lines, `" "`)+`" > `+path)
	}
	if len(script) > 0 && !e.asRoot("Keeping this machine awake with its lid closed, and while nobody is logged in.", strings.Join(append(script, reloadLogind), " && ")) {
		return
	}
	e.say("This machine now stays awake, also with its lid closed. `galactus-node service uninstall` restores its sleep settings.")
}

func restoreSleep(e *svcEnv) {
	var rm []string
	for _, d := range sleepDropIns {
		path := filepath.Join(e.etc, d.path)
		if _, err := os.Stat(path); err == nil {
			rm = append(rm, path)
		}
	}
	if len(rm) > 0 && e.asRoot("Letting this machine sleep again.", "rm -f "+strings.Join(rm, " ")+" && "+reloadLogind) {
		e.say("Restored the sleep settings.")
	}
}
