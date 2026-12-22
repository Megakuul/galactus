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
	// Run and Service are what follows the enrolment ("&&"): the helper in
	// the foreground, or installed as a background service.
	Run     string `json:"run"`
	Service string `json:"service"`
	// Setup is the whole command for a Windows server, for the downloaded
	// program: it enrols, installs the service and keeps the machine awake.
	// It takes PermissionFlags too, but not IsolationFlag: Windows nodes
	// have no containers and would refuse every job.
	Setup string `json:"setup"`
}

// NewEnrolCommand builds the commands for a helper invoked as helper
// ("galactus-node", or "nix run <flake>#galactus-node --").
func NewEnrolCommand(helper, nodeURL, token string) EnrolCommand {
	enrol := helper + " enrol --url " + nodeURL + " --token " + token
	return EnrolCommand{
		Token:           token,
		Command:         enrol + " && " + helper + " run",
		Enrol:           enrol,
		PermissionFlags: []string{"--allow-screenshots=false", "--allow-local-tunnels=false", "--allow-display=false"},
		IsolationFlag:   "--require-isolation",
		Run:             helper + " run",
		Service:         helper + " service install",
		Setup:           `.\galactus-node-windows-amd64.exe setup --url ` + nodeURL + " --token " + token,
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
