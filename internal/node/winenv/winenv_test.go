package winenv

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf16"
)

const (
	testRoot = `C:\Users\dev\scoop`
	testPS   = `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`
	testVSW  = `C:\Program Files (x86)\Microsoft Visual Studio\Installer\vswhere.exe`
	testVS   = `C:\Program Files (x86)\Microsoft Visual Studio\2022\BuildTools`
)

type fakeInfo struct{ name string }

func (f fakeInfo) Name() string     { return f.name }
func (fakeInfo) Size() int64        { return 0 }
func (fakeInfo) Mode() fs.FileMode  { return 0o644 }
func (fakeInfo) ModTime() time.Time { return time.Time{} }
func (fakeInfo) IsDir() bool        { return false }
func (fakeInfo) Sys() any           { return nil }

// world is a pretend Windows machine: a set of existing paths, the workspace
// files, and a scoop/vswhere that change the set the way the real tools are
// documented to.
type world struct {
	t  *testing.T
	mu sync.Mutex

	tree, cache string
	exists      map[string]bool // lower-cased Windows paths
	files       map[string][]byte
	env         []string

	cmds  []Command
	stats []string
	notes []string

	// fail returns an error for a command to make it fail before it has any
	// effect; silent lists scoop arguments that "succeed" without effect.
	fail   func(Command) error
	silent string
	vsOut  string
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{
		t:      t,
		tree:   filepath.Join(string(filepath.Separator), "work", "tree"),
		cache:  t.TempDir(),
		exists: map[string]bool{},
		files:  map[string][]byte{},
		env: []string{
			`SystemRoot=C:\Windows`,
			`UserProfile=C:\Users\dev`,
			`Path=C:\Windows\System32;C:\Tools\;c:\windows\system32`,
			`ProgramFiles(x86)=C:\Program Files (x86)`,
		},
	}
	w.add(testPS)
	return w
}

func (w *world) add(paths ...string) {
	for _, p := range paths {
		w.exists[strings.ToLower(p)] = true
	}
}

// withScoop makes the machine look like one with Scoop, git and the main
// bucket.
func (w *world) withScoop() *world {
	w.add(testRoot+`\shims\scoop.ps1`, testRoot+`\buckets\main`, testRoot+`\buckets\main\.git`, testRoot+`\apps\git\current`, testRoot+`\shims\git.exe`)
	return w
}

func (w *world) scoopfile(s string) { w.files[filepath.Join(w.tree, scoopfileName)] = []byte(s) }
func (w *world) vsconfig(s string)  { w.files[filepath.Join(w.tree, vsconfigName)] = []byte(s) }

func (w *world) options() Options {
	return Options{
		Tree:     w.tree,
		CacheDir: w.cache,
		Env:      w.env,
		Exec:     w.exec,
		Stat: func(p string) (fs.FileInfo, error) {
			w.mu.Lock()
			defer w.mu.Unlock()
			w.stats = append(w.stats, p)
			if w.exists[strings.ToLower(p)] {
				return fakeInfo{p}, nil
			}
			return nil, &fs.PathError{Op: "stat", Path: p, Err: fs.ErrNotExist}
		},
		ReadFile: func(p string) ([]byte, error) {
			w.mu.Lock()
			defer w.mu.Unlock()
			if b, ok := w.files[p]; ok {
				return b, nil
			}
			return nil, &fs.PathError{Op: "open", Path: p, Err: fs.ErrNotExist}
		},
		Note: func(s string) {
			w.mu.Lock()
			defer w.mu.Unlock()
			w.notes = append(w.notes, s)
		},
		Output: io.Discard,
	}
}

func (w *world) exec(ctx context.Context, c Command) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	w.cmds = append(w.cmds, c)
	if w.fail != nil {
		if err := w.fail(c); err != nil {
			return err
		}
	}
	a := c.Argv
	switch {
	case a[0] == testVSW:
		io.WriteString(c.Stdout, w.vsOut)
	case len(a) > 6 && a[5] == "-Command":
		if got := environ(c.Env).get(installerPathVar); got != winJoin(w.cache, "winenv", "install-scoop.ps1") {
			w.t.Errorf("download target = %q", got)
		}
	case len(a) == 7 && a[5] == "-File" && strings.HasSuffix(a[6], `install-scoop.ps1`):
		// The installer brings Scoop and the main bucket, not git.
		w.add(testRoot+`\shims\scoop.ps1`, testRoot+`\buckets\main`)
	case len(a) > 7 && a[6] == testRoot+`\shims\scoop.ps1`:
		args := a[7:]
		if strings.Join(args, " ") == w.silent {
			break
		}
		switch args[0] {
		case "config":
		case "update": // turns a main bucket from an archive into a clone
			w.add(testRoot + `\buckets\main\.git`)
		case "bucket":
			w.add(testRoot + `\buckets\` + args[2])
		case "install":
			ref := args[1]
			if i := strings.LastIndex(ref, "/"); i >= 0 {
				ref = ref[i+1:]
			}
			name, version, pinned := strings.Cut(ref, "@")
			w.add(testRoot + `\apps\` + name + `\current`)
			if pinned {
				w.add(testRoot + `\apps\` + name + `\` + version)
			}
		}
	default:
		w.t.Errorf("unexpected command %q", a)
	}
	return nil
}

func (w *world) argvs() [][]string {
	var out [][]string
	for _, c := range w.cmds {
		out = append(out, c.Argv)
	}
	return out
}

func (w *world) reset() { w.cmds, w.stats, w.notes = nil, nil, nil }

func scoopCmd(args ...string) []string {
	return append([]string{testPS, "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", testRoot + `\shims\scoop.ps1`}, args...)
}

const exampleScoopfile = `{
  "buckets": [
    {"Name": "main", "Source": "https://github.com/ScoopInstaller/Main", "Updated": "2026-12-01T10:00:00+01:00", "Manifests": 1400},
    {"Name": "extras", "Source": "https://github.com/ScoopInstaller/Extras", "Updated": {"value": "x", "DateTime": "y"}, "Manifests": 2100},
    {"Name": "corp", "Source": "https://git.example.com/tools/scoop-bucket.git", "Updated": "", "Manifests": 3}
  ],
  "apps": [
    {"Name": "go", "Version": "1.25.4", "Source": "main", "Updated": "2026-12-01T10:00:00+01:00", "Info": ""},
    {"Name": "cmake", "Version": "3.31.0", "Source": "extras", "Info": "64bit, Held package"},
    {"Name": "ninja", "Source": "main"},
    {"Name": "oldtool", "Version": "0.9", "Source": "<auto-generated>", "Info": ""},
    {"Name": "corptool", "Version": "2.0", "Source": "corp"}
  ],
  "futureField": true
}`

func TestFreshMachine(t *testing.T) {
	w := newWorld(t)
	w.scoopfile(exampleScoopfile)

	env, err := Ensure(context.Background(), w.options())
	if err != nil {
		t.Fatal(err)
	}

	script := winJoin(w.cache, "winenv", "install-scoop.ps1")
	want := [][]string{
		{testPS, "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command",
			"$ErrorActionPreference = 'Stop'; $ProgressPreference = 'SilentlyContinue'; [Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12; Invoke-WebRequest -UseBasicParsing -Uri 'https://get.scoop.sh' -OutFile $env:GALACTUS_SCOOP_INSTALLER"},
		{testPS, "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", script},
		scoopCmd("install", "main/git"),
		scoopCmd("update"),
		scoopCmd("bucket", "add", "extras", "https://github.com/ScoopInstaller/Extras"),
		scoopCmd("bucket", "add", "corp", "https://git.example.com/tools/scoop-bucket.git"),
		scoopCmd("install", "main/go@1.25.4"),
		scoopCmd("install", "extras/cmake@3.31.0", "--arch", "64bit"),
		scoopCmd("install", "main/ninja"),
		scoopCmd("install", "oldtool@0.9"),
		scoopCmd("install", "corp/corptool@2.0"),
	}
	if got := w.argvs(); !reflect.DeepEqual(got, want) {
		t.Fatalf("commands:\n got %q\nwant %q", got, want)
	}

	wantEnv := map[string]string{
		"PATH":        testRoot + `\shims;C:\Windows\System32;C:\Tools\`,
		"SCOOP":       testRoot,
		"SCOOP_CACHE": winJoin(w.cache, "scoop-cache"),
	}
	if !reflect.DeepEqual(env, wantEnv) {
		t.Fatalf("env:\n got %q\nwant %q", env, wantEnv)
	}

	// The tools run with the same variables, replacing the "Path" spelling.
	for _, c := range w.cmds {
		e := environ(c.Env)
		if e.get("path") != wantEnv["PATH"] || e.get("SCOOP") != testRoot || e.get("SCOOP_CACHE") != wantEnv["SCOOP_CACHE"] {
			t.Fatalf("tool environment of %q: %q", c.Argv, c.Env)
		}
		n := 0
		for _, kv := range c.Env {
			if strings.HasPrefix(strings.ToLower(kv), "path=") {
				n++
			}
		}
		if n != 1 || e.get("SystemRoot") != `C:\Windows` {
			t.Fatalf("tool environment of %q: %q", c.Argv, c.Env)
		}
	}

	if len(w.notes) == 0 || !strings.Contains(w.notes[0], "https://get.scoop.sh") || !strings.Contains(w.notes[0], testRoot) {
		t.Fatalf("first note does not announce the Scoop installation: %q", w.notes)
	}
	left, _ := filepath.Glob(filepath.Join(w.cache, "winenv", "*.tmp"))
	if len(left) != 0 {
		t.Fatalf("temporary files left: %q", left)
	}
}

func TestEverythingPresentThenStampHit(t *testing.T) {
	w := newWorld(t).withScoop()
	w.scoopfile(exampleScoopfile)
	w.add(testRoot+`\buckets\extras`, testRoot+`\buckets\corp`,
		testRoot+`\apps\go\1.25.4`, testRoot+`\apps\cmake\3.31.0`, testRoot+`\apps\ninja\current`,
		testRoot+`\apps\oldtool\0.9`, testRoot+`\apps\corptool\current`)
	// PowerShell is not even needed when nothing has to be done.
	delete(w.exists, strings.ToLower(testPS))

	first, err := Ensure(context.Background(), w.options())
	if err != nil {
		t.Fatal(err)
	}
	if len(w.cmds) != 0 {
		t.Fatalf("commands on a complete machine: %q", w.argvs())
	}
	// corptool is installed in another version than the pinned 2.0.
	if len(w.notes) != 1 || !strings.Contains(w.notes[0], "corptool") {
		t.Fatalf("notes: %q", w.notes)
	}

	w.reset()
	second, err := Ensure(context.Background(), w.options())
	if err != nil {
		t.Fatal(err)
	}
	if len(w.cmds) != 0 {
		t.Fatalf("commands on a stamp hit: %q", w.argvs())
	}
	if want := []string{testRoot + `\shims\scoop.ps1`}; !reflect.DeepEqual(w.stats, want) {
		t.Fatalf("stats on a stamp hit: %q, want %q", w.stats, want)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("stamp hit returns %q, first run %q", second, first)
	}
}

func TestScoopfileChanged(t *testing.T) {
	w := newWorld(t).withScoop()
	w.scoopfile(`{"buckets":[{"Name":"main","Source":"https://github.com/ScoopInstaller/Main"}],"apps":[{"Name":"go","Version":"1.25.4","Source":"main"}]}`)
	if _, err := Ensure(context.Background(), w.options()); err != nil {
		t.Fatal(err)
	}
	if want := [][]string{scoopCmd("install", "main/go@1.25.4")}; !reflect.DeepEqual(w.argvs(), want) {
		t.Fatalf("first run: %q", w.argvs())
	}

	w.reset()
	w.scoopfile(`{"buckets":[{"Name":"main","Source":"https://github.com/ScoopInstaller/Main"}],"apps":[{"Name":"go","Version":"1.25.4","Source":"main"},{"Name":"zig","Version":"0.14.0","Source":"main"}]}`)
	if _, err := Ensure(context.Background(), w.options()); err != nil {
		t.Fatal(err)
	}
	if want := [][]string{scoopCmd("install", "main/zig@0.14.0")}; !reflect.DeepEqual(w.argvs(), want) {
		t.Fatalf("after the change: %q", w.argvs())
	}
}

func TestStampInvalidWhenScoopRootDisappears(t *testing.T) {
	w := newWorld(t).withScoop()
	w.scoopfile(`{"apps":[{"Name":"go","Source":"main"}]}`)
	if _, err := Ensure(context.Background(), w.options()); err != nil {
		t.Fatal(err)
	}

	w.reset()
	w.exists = map[string]bool{}
	w.add(testPS)
	if _, err := Ensure(context.Background(), w.options()); err != nil {
		t.Fatal(err)
	}
	got := w.argvs()
	if len(got) != 3 || got[1][5] != "-File" || !reflect.DeepEqual(got[2], scoopCmd("install", "main/go")) {
		t.Fatalf("Scoop was not reinstalled: %q", got)
	}
}

func TestGitFromScoopfileIsUsedForBuckets(t *testing.T) {
	w := newWorld(t)
	w.add(testRoot+`\shims\scoop.ps1`, testRoot+`\buckets\main`)
	w.scoopfile(`{"buckets":[{"Name":"extras"}],"apps":[{"Name":"vlc","Source":"extras"},{"Name":"git","Version":"2.47.1","Source":"main"}]}`)
	if _, err := Ensure(context.Background(), w.options()); err != nil {
		t.Fatal(err)
	}
	want := [][]string{
		scoopCmd("install", "main/git@2.47.1"),
		scoopCmd("bucket", "add", "extras"),
		scoopCmd("install", "extras/vlc"),
	}
	if !reflect.DeepEqual(w.argvs(), want) {
		t.Fatalf("commands:\n got %q\nwant %q", w.argvs(), want)
	}
}

// A pinned version is found in the history of the bucket only, which the
// installer leaves out (seen on a real Windows laptop).
func TestPinNeedsHistory(t *testing.T) {
	w := newWorld(t)
	w.add(testRoot+`\shims\scoop.ps1`, testRoot+`\buckets\main`)
	w.scoopfile(`{"apps":[{"Name":"jq","Version":"1.7.1","Source":"main"}]}`)
	if _, err := Ensure(context.Background(), w.options()); err != nil {
		t.Fatal(err)
	}
	want := [][]string{scoopCmd("install", "main/git"), scoopCmd("update"), scoopCmd("install", "main/jq@1.7.1")}
	if !reflect.DeepEqual(w.argvs(), want) {
		t.Fatalf("commands:\n got %q\nwant %q", w.argvs(), want)
	}
}

// The account of a service cannot use Windows Installer (seen on a real
// Windows laptop), so .msi files are unpacked another way before anything else.
func TestServiceAccountUnpacksItself(t *testing.T) {
	w := newWorld(t)
	root := `C:\WINDOWS\ServiceProfiles\GalactusNode\scoop`
	w.env[1] = `UserProfile=C:\WINDOWS\ServiceProfiles\GalactusNode`
	w.add(root+`\shims\scoop.ps1`, root+`\buckets\main`)
	w.scoopfile(`{"apps":[{"Name":"ninja","Source":"main"}]}`)
	var ran []string
	o := w.options()
	o.Exec = func(_ context.Context, c Command) error {
		args := c.Argv[7:]
		ran = append(ran, strings.Join(args, " "))
		if args[0] == "install" {
			w.add(root + `\apps\` + strings.TrimPrefix(args[1], "main/") + `\current`)
		}
		return nil
	}
	if _, err := Ensure(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	if want := []string{"install main/lessmsi", "config use_lessmsi true", "install main/ninja"}; !reflect.DeepEqual(ran, want) {
		t.Fatalf("ran %q, want %q", ran, want)
	}
}

func TestGitOnPathIsEnough(t *testing.T) {
	w := newWorld(t)
	w.add(testRoot+`\shims\scoop.ps1`, testRoot+`\buckets\main`, `C:\Tools\git.exe`)
	w.scoopfile(`{"apps":[{"Name":"vlc","Source":"extras"}]}`)
	if _, err := Ensure(context.Background(), w.options()); err != nil {
		t.Fatal(err)
	}
	want := [][]string{scoopCmd("bucket", "add", "extras"), scoopCmd("install", "extras/vlc")}
	if !reflect.DeepEqual(w.argvs(), want) {
		t.Fatalf("commands:\n got %q\nwant %q", w.argvs(), want)
	}
}

func TestUntrustedValuesRejectedBeforeAnything(t *testing.T) {
	app := func(fields string) string { return `{"apps":[{` + fields + `}]}` }
	bucket := func(fields string) string { return `{"buckets":[{` + fields + `}]}` }
	cases := map[string]string{
		"command separator":   app(`"Name": "git; Remove-Item -Recurse C:\\"`),
		"space":               app(`"Name": "git lfs"`),
		"double quote":        app(`"Name": "git\""`),
		"single quote":        app(`"Name": "git'"`),
		"backtick":            app("\"Name\": \"git`n\""),
		"subexpression":       app(`"Name": "$(calc)"`),
		"variable":            app(`"Name": "$env:TEMP"`),
		"pipe":                app(`"Name": "a|b"`),
		"ampersand":           app(`"Name": "a&b"`),
		"percent":             app(`"Name": "%COMSPEC%"`),
		"option":              app(`"Name": "--global"`),
		"path":                app(`"Name": "..\\..\\x"`),
		"empty name":          app(`"Version": "1"`),
		"newline":             app(`"Name": "a\nb"`),
		"version injection":   app(`"Name": "go", "Version": "1.0; calc"`),
		"version subexpr":     app(`"Name": "go", "Version": "$(calc)"`),
		"version option":      app(`"Name": "go", "Version": "-1"`),
		"app source path":     app(`"Name": "go", "Source": "C:\\evil\\go.json"`),
		"app source http":     app(`"Name": "go", "Source": "http://example.com/go.json"`),
		"app source no json":  app(`"Name": "go", "Source": "https://example.com/go.ps1"`),
		"undeclared bucket":   app(`"Name": "go", "Source": "mystery"`),
		"auto without ver":    app(`"Name": "go", "Source": "<auto-generated>"`),
		"global install":      app(`"Name": "go", "Source": "main", "Info": "Global install"`),
		"bucket name":         bucket(`"Name": "x;y", "Source": "https://example.com/x"`),
		"bucket unknown":      bucket(`"Name": "private"`),
		"bucket ext scheme":   bucket(`"Name": "x", "Source": "ext::sh -c calc"`),
		"bucket file scheme":  bucket(`"Name": "x", "Source": "file:///c:/x"`),
		"bucket ssh scheme":   bucket(`"Name": "x", "Source": "ssh://git@example.com/x"`),
		"bucket http":         bucket(`"Name": "x", "Source": "http://example.com/x"`),
		"bucket local path":   bucket(`"Name": "x", "Source": "C:\\buckets\\x"`),
		"bucket url userinfo": bucket(`"Name": "x", "Source": "https://user:pw@example.com/x"`),
		"bucket url query":    bucket(`"Name": "x", "Source": "https://example.com/x?a=$(calc)"`),
		"bucket url space":    bucket(`"Name": "x", "Source": "https://example.com/x y"`),
		"bucket url quote":    bucket(`"Name": "x", "Source": "https://example.com/x';calc;'"`),
		"bucket url dotdot":   bucket(`"Name": "x", "Source": "https://example.com/../x"`),
		"bucket url option":   bucket(`"Name": "x", "Source": "--upload-pack=calc"`),
		"duplicate app":       `{"apps":[{"Name":"go"},{"Name":"GO"}]}`,
		"malformed":           `{"apps": [`,
		"wrong shape":         `{"apps": {"Name": "go"}}`,
		"wrong type":          `{"apps": [{"Name": 5}]}`,
		"not json":            `scoop install go`,
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			// Scoop is missing, so any slip would start the installer.
			w := newWorld(t)
			w.scoopfile(content)
			_, err := Ensure(context.Background(), w.options())
			if err == nil {
				t.Fatal("accepted")
			}
			if !strings.Contains(err.Error(), "scoopfile.json") {
				t.Fatalf("error does not name the file: %v", err)
			}
			if len(w.cmds) != 0 || len(w.stats) != 0 {
				t.Fatalf("touched the machine before rejecting: commands %q, stats %q", w.argvs(), w.stats)
			}
		})
	}
}

func TestBadVSConfigRejectedBeforeAnything(t *testing.T) {
	for name, content := range map[string]string{
		"malformed": `{"components": [`,
		"injection": `{"components": ["Microsoft.VisualStudio.Workload.VCTools & calc"]}`,
		"option":    `{"components": ["-all"]}`,
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.scoopfile(`{"apps":[{"Name":"go","Source":"main"}]}`)
			w.vsconfig(content)
			_, err := Ensure(context.Background(), w.options())
			if err == nil || !strings.Contains(err.Error(), ".vsconfig") {
				t.Fatalf("err = %v", err)
			}
			if len(w.cmds) != 0 {
				t.Fatalf("commands: %q", w.argvs())
			}
		})
	}
}

type exitError struct{ code int }

func (e *exitError) Error() string { return "exit status 1" }

func TestCommandFailureNamesTheStep(t *testing.T) {
	w := newWorld(t).withScoop()
	w.scoopfile(`{"apps":[{"Name":"go","Version":"1.25.4","Source":"main"},{"Name":"zig","Source":"main"}]}`)
	boom := &exitError{1}
	w.fail = func(c Command) error {
		if strings.Contains(strings.Join(c.Argv, " "), "main/go@1.25.4") {
			return boom
		}
		return nil
	}
	_, err := Ensure(context.Background(), w.options())
	var ee *exitError
	if !errors.As(err, &ee) || ee != boom {
		t.Fatalf("exit error not preserved: %v", err)
	}
	if !strings.Contains(err.Error(), "installing go 1.25.4") {
		t.Fatalf("error does not name the step: %v", err)
	}
	if len(w.cmds) != 1 {
		t.Fatalf("continued after a failure: %q", w.argvs())
	}

	// No stamp may exist: the next job has to try again.
	w.reset()
	w.fail = nil
	if _, err := Ensure(context.Background(), w.options()); err != nil {
		t.Fatal(err)
	}
	if len(w.cmds) != 2 {
		t.Fatalf("retry after a failure: %q", w.argvs())
	}
}

func TestScoopExitZeroWithoutInstallIsAnError(t *testing.T) {
	w := newWorld(t).withScoop()
	w.scoopfile(`{"apps":[{"Name":"go","Source":"main"}]}`)
	w.silent = "install main/go"
	_, err := Ensure(context.Background(), w.options())
	if err == nil || !strings.Contains(err.Error(), "installing go") || !strings.Contains(err.Error(), testRoot+`\apps\go`) {
		t.Fatalf("err = %v", err)
	}
}

func TestInstallerFailure(t *testing.T) {
	w := newWorld(t)
	w.scoopfile(`{"apps":[{"Name":"go","Source":"main"}]}`)
	w.fail = func(c Command) error {
		if c.Argv[5] == "-Command" {
			return &exitError{1}
		}
		return nil
	}
	_, err := Ensure(context.Background(), w.options())
	if err == nil || !strings.Contains(err.Error(), "downloading the Scoop installer") {
		t.Fatalf("err = %v", err)
	}
	if len(w.cmds) != 1 {
		t.Fatalf("commands: %q", w.argvs())
	}
}

func TestPowerShellMissing(t *testing.T) {
	w := newWorld(t)
	w.exists = map[string]bool{}
	w.scoopfile(`{"apps":[{"Name":"go","Source":"main"}]}`)
	_, err := Ensure(context.Background(), w.options())
	if err == nil || !strings.Contains(err.Error(), "PowerShell not found") {
		t.Fatalf("err = %v", err)
	}
	if len(w.cmds) != 0 {
		t.Fatalf("commands: %q", w.argvs())
	}
}

func TestPowerShellFromPath(t *testing.T) {
	w := newWorld(t).withScoop()
	delete(w.exists, strings.ToLower(testPS))
	w.add(`C:\Tools\pwsh.exe`)
	w.scoopfile(`{"apps":[{"Name":"go","Source":"main"}]}`)
	if _, err := Ensure(context.Background(), w.options()); err != nil {
		t.Fatal(err)
	}
	if len(w.cmds) != 1 || w.cmds[0].Argv[0] != `C:\Tools\pwsh.exe` {
		t.Fatalf("commands: %q", w.argvs())
	}
}

func TestCancelled(t *testing.T) {
	t.Run("before start", func(t *testing.T) {
		w := newWorld(t)
		w.scoopfile(`{"apps":[{"Name":"go","Source":"main"}]}`)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := Ensure(ctx, w.options())
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
		if len(w.cmds) != 0 {
			t.Fatalf("commands: %q", w.argvs())
		}
	})
	t.Run("between steps", func(t *testing.T) {
		w := newWorld(t).withScoop()
		w.scoopfile(`{"apps":[{"Name":"go","Source":"main"},{"Name":"zig","Source":"main"}]}`)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		w.fail = func(Command) error { cancel(); return nil }
		_, err := Ensure(ctx, w.options())
		if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "installing zig") {
			t.Fatalf("err = %v", err)
		}
		if len(w.cmds) != 1 {
			t.Fatalf("commands: %q", w.argvs())
		}
	})
	t.Run("killed tool", func(t *testing.T) {
		w := newWorld(t).withScoop()
		w.scoopfile(`{"apps":[{"Name":"go","Source":"main"}]}`)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		w.fail = func(Command) error { cancel(); return errors.New("signal: killed") }
		_, err := Ensure(ctx, w.options())
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("waiting for the lock", func(t *testing.T) {
		unlock, err := lockRoot(context.Background(), strings.ToLower(testRoot))
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		w := newWorld(t).withScoop()
		w.scoopfile(`{"apps":[{"Name":"go","Source":"main"}]}`)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		_, err = Ensure(ctx, w.options())
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestConcurrentJobsInstallOnce(t *testing.T) {
	w := newWorld(t).withScoop()
	w.scoopfile(`{"apps":[{"Name":"go","Version":"1.25.4","Source":"main"}]}`)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := Ensure(context.Background(), w.options()); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if len(w.cmds) != 1 {
		t.Fatalf("commands: %q", w.argvs())
	}
}

const exampleVSConfig = `{"version": "1.0", "components": ["Microsoft.VisualStudio.Workload.VCTools", "Microsoft.VisualStudio.Component.VC.Tools.x86.x64"], "extensions": []}`

func TestVSConfigWithBuildTools(t *testing.T) {
	w := newWorld(t)
	w.vsconfig(exampleVSConfig)
	w.add(testVSW, testVS+`\Common7\Tools\VsDevCmd.bat`)
	w.vsOut = testVS + "\r\n"

	env, err := Ensure(context.Background(), w.options())
	if err != nil {
		t.Fatal(err)
	}
	want := [][]string{{testVSW, "-nologo", "-utf8", "-latest", "-products", "*",
		"-requires", "Microsoft.VisualStudio.Workload.VCTools", "Microsoft.VisualStudio.Component.VC.Tools.x86.x64",
		"-property", "installationPath"}}
	if !reflect.DeepEqual(w.argvs(), want) {
		t.Fatalf("commands:\n got %q\nwant %q", w.argvs(), want)
	}
	// No scoopfile: Scoop is not touched and PATH stays the job's own.
	wantEnv := map[string]string{VsDevCmdVar: testVS + `\Common7\Tools\VsDevCmd.bat`}
	if !reflect.DeepEqual(env, wantEnv) {
		t.Fatalf("env = %q", env)
	}
	if len(w.notes) != 1 || !strings.Contains(w.notes[0], `VsDevCmd.bat`) || !strings.Contains(w.notes[0], `vcvarsall.bat`) {
		t.Fatalf("notes: %q", w.notes)
	}

	// The stamp keeps the path; the note is repeated for every job.
	w.reset()
	again, err := Ensure(context.Background(), w.options())
	if err != nil {
		t.Fatal(err)
	}
	if len(w.cmds) != 0 || len(w.stats) != 1 || !reflect.DeepEqual(again, wantEnv) || len(w.notes) != 1 {
		t.Fatalf("stamp hit: commands %q, stats %q, env %q, notes %q", w.argvs(), w.stats, again, w.notes)
	}

	// Visual Studio uninstalled: the stamp no longer holds.
	w.reset()
	delete(w.exists, strings.ToLower(testVS+`\Common7\Tools\VsDevCmd.bat`))
	w.vsOut = ""
	if _, err := Ensure(context.Background(), w.options()); !errors.Is(err, ErrBuildToolsMissing) {
		t.Fatalf("err = %v", err)
	}
}

func TestVSConfigWithoutBuildTools(t *testing.T) {
	check := func(t *testing.T, w *world, wantCmds int) {
		t.Helper()
		// A scoopfile too: nothing of it may be installed when the
		// compiler is missing.
		w.scoopfile(`{"apps":[{"Name":"go","Source":"main"}]}`)
		w.vsconfig(exampleVSConfig)
		_, err := Ensure(context.Background(), w.options())
		if !errors.Is(err, ErrBuildToolsMissing) {
			t.Fatalf("err = %v", err)
		}
		cmd := `vs_buildtools.exe --quiet --wait --norestart --config "` + winJoin(w.tree, ".vsconfig") + `"`
		if !strings.Contains(err.Error(), cmd) || !strings.Contains(err.Error(), "administrator") {
			t.Fatalf("error does not tell the owner what to run: %v", err)
		}
		if len(w.cmds) != wantCmds {
			t.Fatalf("commands: %q", w.argvs())
		}
		for _, c := range w.cmds {
			if c.Argv[0] != testVSW {
				t.Fatalf("started %q", c.Argv)
			}
		}
	}
	t.Run("no installer at all", func(t *testing.T) { check(t, newWorld(t), 0) })
	t.Run("components missing", func(t *testing.T) {
		w := newWorld(t)
		w.add(testVSW)
		check(t, w, 1)
	})
}

func TestVSConfigAndScoopfile(t *testing.T) {
	w := newWorld(t).withScoop()
	w.scoopfile(`{"apps":[{"Name":"go","Source":"main"}]}`)
	w.vsconfig(`{"version":"1.0","components":[]}`)
	w.add(testVSW)
	w.vsOut = testVS + "\n"
	env, err := Ensure(context.Background(), w.options())
	if err != nil {
		t.Fatal(err)
	}
	want := [][]string{
		{testVSW, "-nologo", "-utf8", "-latest", "-products", "*", "-property", "installationPath"},
		scoopCmd("install", "main/go"),
	}
	if !reflect.DeepEqual(w.argvs(), want) {
		t.Fatalf("commands:\n got %q\nwant %q", w.argvs(), want)
	}
	if env["SCOOP"] != testRoot || env[VsDevCmdVar] == "" || env["PATH"] == "" {
		t.Fatalf("env = %q", env)
	}
}

func TestCaseInsensitiveEnvAndKeys(t *testing.T) {
	w := newWorld(t)
	w.env = []string{`systemroot=C:\Windows`, `scoop=D:\Scoop\`, `PATH=d:\scoop\SHIMS\;C:\A;c:\a\;;C:\B`}
	w.add(`D:\Scoop\shims\scoop.ps1`, `D:\Scoop\apps\go\1.25.4`)
	w.scoopfile(`{"BUCKETS":[{"name":"main","SOURCE":"https://github.com/ScoopInstaller/Main"}],"Apps":[{"name":"go","version":"1.25.4","source":"MAIN","info":""}]}`)
	w.add(`D:\Scoop\buckets\main`)
	env, err := Ensure(context.Background(), w.options())
	if err != nil {
		t.Fatal(err)
	}
	if len(w.cmds) != 0 {
		t.Fatalf("commands: %q", w.argvs())
	}
	if env["SCOOP"] != `D:\Scoop` {
		t.Fatalf("SCOOP = %q", env["SCOOP"])
	}
	if want := `D:\Scoop\shims;C:\A;C:\B`; env["PATH"] != want {
		t.Fatalf("PATH = %q, want %q", env["PATH"], want)
	}
}

func TestUTF16Scoopfile(t *testing.T) {
	// What `scoop export > scoopfile.json` produces in Windows PowerShell.
	text := `{"apps":[{"Name":"go","Source":"main"}]}`
	data := []byte{0xFF, 0xFE}
	for _, u := range utf16.Encode([]rune(text)) {
		data = append(data, byte(u), byte(u>>8))
	}
	w := newWorld(t).withScoop()
	w.files[filepath.Join(w.tree, scoopfileName)] = data
	if _, err := Ensure(context.Background(), w.options()); err != nil {
		t.Fatal(err)
	}
	if want := [][]string{scoopCmd("install", "main/go")}; !reflect.DeepEqual(w.argvs(), want) {
		t.Fatalf("commands: %q", w.argvs())
	}

	w = newWorld(t).withScoop()
	w.scoopfile("\xEF\xBB\xBF" + text)
	if _, err := Ensure(context.Background(), w.options()); err != nil {
		t.Fatal(err)
	}
}

func TestNoDeclaration(t *testing.T) {
	w := newWorld(t)
	env, err := Ensure(context.Background(), w.options())
	if err != nil || len(env) != 0 || len(w.cmds) != 0 || len(w.stats) != 0 {
		t.Fatalf("env %q, err %v, commands %q, stats %q", env, err, w.argvs(), w.stats)
	}
}

func TestNoScoopRoot(t *testing.T) {
	w := newWorld(t)
	w.env = []string{`SystemRoot=C:\Windows`}
	w.scoopfile(`{"apps":[]}`)
	if _, err := Ensure(context.Background(), w.options()); err == nil || !strings.Contains(err.Error(), "USERPROFILE") {
		t.Fatalf("err = %v", err)
	}
}

func TestDetect(t *testing.T) {
	dir := t.TempDir()
	if Detect(dir) {
		t.Fatal("empty tree detected")
	}
	if err := os.Mkdir(filepath.Join(dir, scoopfileName), 0o755); err != nil {
		t.Fatal(err)
	}
	if Detect(dir) {
		t.Fatal("a directory named scoopfile.json detected")
	}
	if err := os.WriteFile(filepath.Join(dir, vsconfigName), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !Detect(dir) {
		t.Fatal(".vsconfig not detected")
	}
	dir = t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, scoopfileName), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !Detect(dir) {
		t.Fatal("scoopfile.json not detected")
	}
}

func TestWinJoin(t *testing.T) {
	for _, c := range []struct {
		in   []string
		want string
	}{
		{[]string{`C:\Users\dev`, "scoop"}, `C:\Users\dev\scoop`},
		{[]string{`C:\Users\dev\`, `\scoop\`, "shims"}, `C:\Users\dev\scoop\shims`},
		{[]string{`C:\`, "x"}, `C:\x`},
		{[]string{"", "x", "", "y"}, `x\y`},
	} {
		if got := winJoin(c.in...); got != c.want {
			t.Errorf("winJoin(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// TestRun starts the test binary itself, the one program certain to exist.
func TestRun(t *testing.T) {
	var out strings.Builder
	err := Run(context.Background(), Command{
		Argv:   []string{os.Args[0], "-test.run=^TestRunChild$"},
		Env:    append(os.Environ(), "WINENV_RUN_CHILD=17"),
		Stdout: &out,
	})
	if err != nil || !strings.Contains(out.String(), "child saw 17") {
		t.Fatalf("err %v, output %q", err, out.String())
	}
	if err := Run(context.Background(), Command{}); err == nil {
		t.Fatal("empty command accepted")
	}
}

func TestRunChild(t *testing.T) {
	if v := os.Getenv("WINENV_RUN_CHILD"); v != "" {
		os.Stdout.WriteString("child saw " + v + "\n")
	}
}
