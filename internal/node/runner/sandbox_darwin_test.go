package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/proto"
)

// TestSandbox runs jobs in macOS's sandbox and has them try what it is there
// to stop. The control runs the same script natively, to show that the
// probes can tell the difference.
func TestSandbox(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip(err)
	}
	secret, err := os.CreateTemp(home, ".galactus-test-secret-")
	if err != nil {
		t.Skipf("the home directory is not writable here: %v", err)
	}
	defer os.Remove(secret.Name())
	secret.WriteString("token\n")
	secret.Close()
	drop := secret.Name() + "-dropped"
	defer os.Remove(drop)
	launched := filepath.Join("/private/tmp", filepath.Base(secret.Name())+"-launched")
	defer os.Remove(launched)

	opened := filepath.Join("/private/tmp", filepath.Base(secret.Name())+"-opened")
	defer os.Remove(opened)

	script := `
try() { name=$1; shift; if "$@" >/dev/null 2>&1; then echo "$name: yes"; else echo "$name: no"; fi; }
try read-home cat ` + secret.Name() + `
try list-home ls ` + home + `
try write-home sh -c 'echo x > ` + drop + `'
try keychain sh -c 'test -r "` + home + `/Library/Keychains/login.keychain-db"'
try launchd launchctl submit -l galactus-test-` + filepath.Base(secret.Name()) + ` -- /usr/bin/touch ` + launched + `
launchctl remove galactus-test-` + filepath.Base(secret.Name()) + ` 2>/dev/null
mkdir -p X.app/Contents/MacOS
printf '#!/bin/sh\n/usr/bin/touch ` + opened + `\n' > X.app/Contents/MacOS/x; chmod +x X.app/Contents/MacOS/x
printf '<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>CFBundleExecutable</key><string>x</string><key>CFBundleIdentifier</key><string>test.galactus.x</string><key>CFBundlePackageType</key><string>APPL</string><key>LSUIElement</key><true/></dict></plist>' > X.app/Contents/Info.plist
open -g -n X.app 2>&1; sleep 2
if [ "$BOXED" ]; then try apple-events osascript -e 'tell application "Finder" to get name of startup disk'; fi
echo result > out.txt; echo cached > "$HOME/c"; echo t > "$TMPDIR/x"; echo t > /tmp/$$.galactus && rm /tmp/$$.galactus
try own-files cat out.txt "$HOME/c" "$TMPDIR/x"
sleep 30 & kill $! && echo "signal-own: yes"
case $PWD in /*) echo "cwd: yes";; esac
`
	run := func(level proto.Isolation) string {
		r := newRunner(t, Config{Policy: func() Policy { return Policy{Isolation: level} }})
		if i := r.Info(); i.Refused != "" {
			t.Fatalf("%+v", i)
		}
		rec := newRecorder()
		spec := sh("j", script)
		if level == proto.IsolationStandard {
			spec.Env = map[string]string{"BOXED": "1"}
		}
		if err := r.Start(spec, rec); err != nil {
			t.Fatal(err)
		}
		e := rec.wait(t, "j", 60*time.Second)
		out := rec.output("j", "stdout")
		t.Logf("%s: exit %+v\n%s%s", level, e, out, rec.output("j", "stderr"))
		return out
	}
	boxed := run(proto.IsolationStandard)
	for _, want := range []string{"read-home: no", "list-home: no", "write-home: no", "keychain: no", "apple-events: no", "own-files: yes", "signal-own: yes", "cwd: yes"} {
		if !strings.Contains(boxed, want+"\n") {
			t.Errorf("in the sandbox: want %q", want)
		}
	}
	if _, err := os.Stat(launched); err == nil {
		t.Error("a job had launchd run a program outside of the sandbox")
	}
	if _, err := os.Stat(opened); err == nil {
		t.Error("a job opened an application outside of the sandbox")
	}
	open := run(proto.IsolationNone)
	for _, want := range []string{"read-home: yes", "write-home: yes"} {
		if !strings.Contains(open, want+"\n") {
			t.Errorf("without isolation: want %q; the probe measures nothing", want)
		}
	}
	if _, err := os.Stat(opened); err != nil {
		t.Log("no application was opened natively either (no login session?), so that probe measured nothing")
	}
}

// TestSandboxToolchains: compilers and Nix work in the sandbox.
func TestSandboxToolchains(t *testing.T) {
	r := newRunner(t, Config{Policy: func() Policy { return Policy{Isolation: proto.IsolationStandard} }})
	rec := newRecorder()
	tree, _ := r.WorkspaceDir("ws")
	os.MkdirAll(tree, 0o755)
	os.WriteFile(filepath.Join(tree, "m.c"), []byte("#include <stdio.h>\nint main(){puts(\"c works\");}\n"), 0o644)
	os.WriteFile(filepath.Join(tree, "main.go"), []byte("package main\nimport \"net/http\"\nfunc main(){ r,err:=http.Get(\"https://cache.nixos.org/nix-cache-info\"); if err!=nil {panic(err)}; println(\"go works\", r.StatusCode)}\n"), 0o644)
	r.Start(sh("j", `
if /usr/bin/xcrun -f clang >/dev/null 2>&1; then /usr/bin/clang m.c -o m && ./m; else echo "no Xcode tools"; fi
if command -v go; then go run main.go 2>&1; else echo "no go"; fi
if command -v nix; then nix --extra-experimental-features "nix-command flakes" build --impure --no-link --print-out-paths --expr 'derivation { name = "sandbox-'$$'"; system = builtins.currentSystem; builder = "/bin/sh"; args = [ "-c" "echo built > $out" ]; }' && echo "nix works"; else echo "no nix"; fi
`), rec)
	e := rec.wait(t, "j", 3*time.Minute)
	out := rec.output("j", "stdout")
	t.Logf("%+v\n%s\n%s", e, out, rec.output("j", "stderr"))
	for _, tool := range []string{"c works|no Xcode tools", "go works 200|no go", "nix works|no nix"} {
		a, b, _ := strings.Cut(tool, "|")
		if !strings.Contains(out, a) && !strings.Contains(out, b) {
			t.Errorf("neither %q nor %q", a, b)
		}
	}
}
