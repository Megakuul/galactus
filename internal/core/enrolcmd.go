package core

import "strings"

// EnrolCommand is the answer to "create an enrolment token": the token and
// what to run with it on the new machine. Command is the whole line in its
// oldest form and stays for clients that show only that; the other fields
// are its parts, from which the UI builds the variants it offers (run in
// the foreground or install the service, with or without containers only).
type EnrolCommand struct {
	Token string `json:"token"`
	// Command enrols and then runs the helper in the foreground, without
	// naming any owner setting: it works with every helper version.
	Command string `json:"command"`
	// Enrol is the enrolment alone: "<helper> enrol --url U --token T".
	Enrol string `json:"enrol"`
	// PermissionFlags spell out the helper's defaults, so that whoever
	// pastes the command sees what they are not allowing. Appended to Enrol.
	PermissionFlags []string `json:"permission_flags"`
	// IsolationFlag, appended to Enrol, makes the node refuse jobs it cannot
	// run in a container.
	IsolationFlag string `json:"isolation_flag"`
	// IsolationOption is the flag that takes a level: IsolationOption + "=" +
	// one of proto.IsolationLevels.
	IsolationOption string `json:"isolation_option"`
	// Run and Service are what follows the enrolment ("&&"): the helper in
	// the foreground, or installed as a background service.
	Run     string `json:"run"`
	Service string `json:"service"`
	// Setup is the whole command for a Windows server, for the downloaded
	// program: it enrols, installs the service and keeps the machine awake.
	// It takes PermissionFlags too, but not IsolationFlag: Windows nodes
	// have no isolation and would refuse every job.
	Setup string `json:"setup"`
	// MSI is the same with the installer package, which also asks for NodeURL
	// and Token when it is opened by hand. Empty until a release carries it
	// (HelperMSI). It takes no flags.
	MSI     string `json:"msi,omitempty"`
	NodeURL string `json:"node_url"`
	// Install and Script do the same on Linux and macOS, for the user who
	// runs them: enrol, background service, no sleep, tray icon. Install
	// needs Nix; Script downloads the program instead, and is empty when the
	// helper does not come from GitHub. Both take all flags above.
	Install string `json:"install"`
	Script  string `json:"script,omitempty"`
	// Machine replaces the system of a whole machine, reached over SSH, with
	// NixOS as a node that updates itself. ADDRESS and the key are for the
	// user to fill in. Takes no flags: such a node always isolates its jobs.
	Machine string `json:"machine"`
}

// defaultHelperFlake is where the helper comes from when the configuration
// names no flake and only a flake will do.
const defaultHelperFlake = "github:megakuul/galactus"

// HelperMSI is the installer package for Windows in the rolling release of the
// helper. It is published only after it was tried (node-release.yml), so there
// may be none yet.
const HelperMSI = "https://github.com/megakuul/galactus/releases/download/node/galactus-node-windows-amd64.msi"

// NewEnrolCommand builds the commands for a helper run from flake
// (`nix run <flake>#galactus-node`), or, when that is empty, for one that is
// installed.
func NewEnrolCommand(flake, nodeURL, token string) EnrolCommand {
	helper := "galactus-node"
	if flake != "" {
		helper = "nix run " + flake + "#galactus-node --"
	} else {
		flake = defaultHelperFlake
	}
	where := " --url " + nodeURL + " --token " + token
	script := ""
	if repo, ok := strings.CutPrefix(flake, "github:"); ok && strings.Count(repo, "/") == 1 {
		script = "curl -fsSL https://raw.githubusercontent.com/" + repo + "/main/packaging/get.sh | sh -s --" + where
	}
	enrol := helper + " enrol" + where
	return EnrolCommand{
		Token:           token,
		Command:         enrol + " && " + helper + " run",
		Enrol:           enrol,
		PermissionFlags: []string{"--allow-screenshots=false", "--allow-local-tunnels=false", "--allow-display=false"},
		IsolationFlag:   "--require-isolation",
		IsolationOption: "--isolation",
		Run:             helper + " run",
		Service:         helper + " service install",
		Setup:           `.\galactus-node-windows-amd64.exe setup` + where,
		MSI:             `msiexec /i galactus-node-windows-amd64.msi URL=` + nodeURL + " TOKEN=" + token,
		NodeURL:         nodeURL,
		Install:         helper + " setup" + where,
		Script:          script,
		Machine:         "nix run " + flake + "#install-fleet-machine -- root@ADDRESS --ssh-key ~/.ssh/id_ed25519" + where,
	}
}

// Line is the full command for one variant, as the UI composes it.
func (c EnrolCommand) Line(service, requireIsolation bool) string {
	parts := append([]string{c.Enrol}, c.PermissionFlags...)
	if requireIsolation {
		parts = append(parts, c.IsolationFlag)
	}
	next := c.Run
	if service {
		next = c.Service
	}
	return strings.Join(parts, " ") + " && " + next
}
