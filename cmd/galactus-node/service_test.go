package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/node/nodetest"
)

// directives are the settings of a unit file in order, without comments.
func directives(unit string) []string {
	var out []string
	for _, l := range strings.Split(unit, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		// What differs by machine is compared separately.
		for _, k := range []string{"ExecStart=", "Environment=PATH="} {
			if strings.HasPrefix(l, k) {
				l = k
			}
		}
		out = append(out, l)
	}
	return out
}

// TestUnitMatchesPackaging: the unit `service install` writes is the
// packaged one, setting for setting; only the program and the PATH are this
// machine's. Whoever changes one file is told to change the other.
func TestUnitMatchesPackaging(t *testing.T) {
	packaged, err := os.ReadFile("../../packaging/linux/galactus-node.service")
	if err != nil {
		t.Fatal(err)
	}
	ours := renderUnit("/usr/local/bin/galactus-node", "/home/u/.local/state/galactus-node", "/usr/bin:/bin")
	want, got := directives(string(packaged)), directives(ours)
	if strings.Join(want, "\n") != strings.Join(got, "\n") {
		t.Errorf("unitTemplate in service.go and packaging/linux/galactus-node.service differ.\npackaged:\n  %s\nservice install:\n  %s", strings.Join(want, "\n  "), strings.Join(got, "\n  "))
	}
	if !strings.Contains(string(packaged), "\nExecStart=/usr/local/bin/galactus-node run\n") || !strings.Contains(ours, "\nExecStart=/usr/local/bin/galactus-node run --state-dir /home/u/.local/state/galactus-node\n") {
		t.Errorf("ExecStart:\n%s", ours)
	}
	if !strings.Contains(ours, "\nEnvironment=PATH=/usr/bin:/bin\n") {
		t.Errorf("PATH:\n%s", ours)
	}
}

func TestUnitQuoting(t *testing.T) {
	exe := `/home/a user/50% "odd"/$bin/galactus-node`
	unit := renderUnit(exe, "/state dir", "/a b:/c")
	if !strings.Contains(unit, `ExecStart="/home/a user/50%% \"odd\"/$$bin/galactus-node" run --state-dir "/state dir"`+"\n") {
		t.Errorf("ExecStart is not quoted for systemd:\n%s", unit)
	}
	if !strings.Contains(unit, `Environment="PATH=/a b:/c"`+"\n") {
		t.Errorf("Environment is not quoted:\n%s", unit)
	}
	if got := unitExec(unit); got != exe {
		t.Errorf("unitExec read %q back, want %q", got, exe)
	}
	if got := unitExec(renderUnit("/nix/store/abc-galactus-node/bin/galactus-node", "/s", "/bin")); got != "/nix/store/abc-galactus-node/bin/galactus-node" {
		t.Errorf("unitExec: %q", got)
	}
}

var xmlComment = regexp.MustCompile(`(?s)<!--.*?-->`)

func plistBody(s string) string {
	var out []string
	for _, l := range strings.Split(xmlComment.ReplaceAllString(s, ""), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

// TestPlistMatchesPackaging: the same for the LaunchAgent; `service
// install` only adds the state directory to the arguments.
func TestPlistMatchesPackaging(t *testing.T) {
	packaged, err := os.ReadFile("../../packaging/macos/org.galactus.node.plist")
	if err != nil {
		t.Fatal(err)
	}
	ours := strings.Replace(plistBody(plistTemplate), "<string>--state-dir</string>\n<string>__STATE__</string>\n", "", 1)
	if want := plistBody(string(packaged)); want != ours {
		t.Errorf("plistTemplate in service.go and packaging/macos/org.galactus.node.plist differ.\npackaged:\n%s\nservice install:\n%s", want, ours)
	}
	p := renderPlist("/Users/a&b/bin/galactus-node", "/Users/a&b/Library/Application Support/galactus-node", "/Users/a&b", "a&b")
	if strings.Contains(p, "__") || !strings.Contains(p, "<string>/Users/a&amp;b/bin/galactus-node</string>") || !strings.Contains(p, "<string>/Users/a&amp;b/Library/Application Support/galactus-node</string>") || strings.Contains(p, "a&b") {
		t.Errorf("plist:\n%s", p)
	}
}

func TestNixStorePath(t *testing.T) {
	for in, want := range map[string]string{
		"/nix/store/abc123-galactus-node-0.9.0/bin/galactus-node": "/nix/store/abc123-galactus-node-0.9.0",
		"/nix/store/abc123-galactus-node-0.9.0":                   "/nix/store/abc123-galactus-node-0.9.0",
		"/usr/local/bin/galactus-node":                            "",
		"/nix/store/":                                             "",
		"/home/u/nix/store/x/bin/galactus-node":                   "",
	} {
		if got := nixStorePath(in); got != want {
			t.Errorf("nixStorePath(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestServiceCommandErrors drives the real binary only as far as it goes
// before it would touch a service manager, with a home of its own and an
// empty PATH in case it went further.
func TestServiceCommandErrors(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("there it would install a service for real; see TestWindowsSetup")
	}
	home, empty := t.TempDir(), t.TempDir()
	svc := func(args ...string) (string, string, int) {
		cmd := exec.Command(binary, append([]string{"service"}, args...)...)
		cmd.Env = []string{"HOME=" + home, "USERPROFILE=" + home, "LOCALAPPDATA=" + home, "XDG_CONFIG_HOME=" + filepath.Join(home, ".config"), "PATH=" + empty}
		var so, se bytes.Buffer
		cmd.Stdout, cmd.Stderr = &so, &se
		code := 0
		if err := cmd.Run(); err != nil {
			ee, ok := err.(*exec.ExitError)
			if !ok {
				t.Fatal(err)
			}
			code = ee.ExitCode()
		}
		return so.String(), se.String(), code
	}
	if _, errOut, code := svc(); code != 2 || !strings.Contains(errOut, "service install") || !strings.Contains(errOut, "service uninstall") || !strings.Contains(errOut, "service status") {
		t.Errorf("bare `service`: %d %q", code, errOut)
	}
	if _, errOut, code := svc("restart"); code != 1 || !strings.Contains(errOut, `unknown service command "restart"`) {
		t.Errorf("unknown sub-command: %d %q", code, errOut)
	}
	state := t.TempDir()
	_, errOut, code := svc("install", "--state-dir", state, "--require-isolation")
	if code != 1 || !strings.Contains(errOut, "not enrolled yet") {
		t.Errorf("install before enrolling: %d %q", code, errOut)
	}
	// A refused install stores nothing and installs nothing.
	if _, err := os.Stat(filepath.Join(state, configFile)); err == nil {
		t.Error("a refused install stored settings")
	}
	if _, err := os.Stat(filepath.Join(home, ".config")); err == nil {
		t.Error("a refused install wrote into the home directory")
	}
	if _, errOut, code := svc("status", "--allow-screenshots"); code == 0 || !strings.Contains(errOut, "flag provided but not defined") {
		t.Errorf("status takes no owner settings: %d %q", code, errOut)
	}
	out, errOut, code := svc("status", "--state-dir", state)
	if code != 0 || !strings.Contains(out, "service:") || !strings.Contains(out, "not enrolled") || !strings.Contains(out, "screenshots:     off") || !strings.Contains(out, "isolation:       auto") {
		t.Errorf("status on a fresh machine: %d %q %q", code, out, errOut)
	}
}

// TestEnrolKeepsOwnerSettings: enrolling writes every decision down, takes
// the consent flags, and enrolling again with --force changes only what its
// flags name.
func TestEnrolKeepsOwnerSettings(t *testing.T) {
	cp := nodetest.New(t)
	state := t.TempDir()
	read := func() string {
		b, err := os.ReadFile(filepath.Join(state, configFile))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	out, errOut, code := run(t, "enrol", "--state-dir", state, "--url", cp.Srv.URL, "--token", cp.NewToken(), "--name", "strict",
		"--allow-screenshots=false", "--allow-local-tunnels=false", "--allow-display=false", "--require-isolation")
	if code != 0 || !strings.Contains(out, "isolation:       standard") || !strings.Contains(out, "screenshots:     off") {
		t.Fatalf("enrol: %d %q %q", code, out, errOut)
	}
	if c := read(); !strings.Contains(c, `"require_isolation": true`) || !strings.Contains(c, `"allow_screenshots": false`) {
		t.Fatalf("config.json:\n%s", c)
	}
	if _, _, code := run(t, "config", "--state-dir", state, "--allow-display", "--max-cores", "2"); code != 0 {
		t.Fatal("config failed")
	}
	// Again, without flags: the decisions stay.
	if out, errOut, code := run(t, "enrol", "--force", "--state-dir", state, "--url", cp.Srv.URL, "--token", cp.NewToken(), "--name", "strict-2"); code != 0 || !strings.Contains(out, "isolation:       standard") || !strings.Contains(out, "real display:    on") {
		t.Fatalf("enrol --force: %d %q %q", code, out, errOut)
	}
	if c := read(); !strings.Contains(c, `"require_isolation": true`) || !strings.Contains(c, `"allow_display": true`) || !strings.Contains(c, `"max_cores": 2`) {
		t.Fatalf("enrol --force without flags changed the owner's settings:\n%s", c)
	}
	// Again, with one flag: that one changes.
	if out, _, code := run(t, "enrol", "--force", "--state-dir", state, "--url", cp.Srv.URL, "--token", cp.NewToken(), "--name", "strict-3", "--allow-display=false"); code != 0 || !strings.Contains(out, "real display:    off") {
		t.Fatalf("enrol --force --allow-display=false: %q", out)
	}
	if c := read(); !strings.Contains(c, `"require_isolation": true`) || !strings.Contains(c, `"allow_display": false`) {
		t.Fatalf("config.json:\n%s", c)
	}
	// A bad setting is found before the token is spent.
	tok := cp.NewToken()
	if _, errOut, code := run(t, "enrol", "--state-dir", t.TempDir(), "--url", cp.Srv.URL, "--token", tok, "--max-memory", "lots"); code != 1 || !cp.TokenValid(tok) {
		t.Fatalf("bad --max-memory at enrol: %d %q, token still valid: %v", code, errOut, cp.TokenValid(tok))
	}
}
