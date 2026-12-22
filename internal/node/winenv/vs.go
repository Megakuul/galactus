package winenv

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// Workload and component IDs look like
// Microsoft.VisualStudio.Component.VC.Tools.x86.x64.
var componentRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,199}$`)

// parseVSConfig reads the component list of a .vsconfig
// (https://learn.microsoft.com/visualstudio/install/import-export-installation-configurations):
// {"version": "1.0", "components": ["<id>", ...]}. Newer files may carry an
// "extensions" list, which says nothing about the build tools and is ignored.
// The result is never nil, so that "has a .vsconfig" and "lists nothing" stay
// distinguishable.
func parseVSConfig(data []byte) ([]string, error) {
	text, err := decodeText(data)
	if err != nil {
		return nil, fmt.Errorf("winenv: %s: %v", vsconfigName, err)
	}
	var raw struct {
		Components []string `json:"components"`
	}
	if err := json.Unmarshal(text, &raw); err != nil {
		return nil, fmt.Errorf("winenv: %s: not valid JSON in Visual Studio's installation configuration format: %v", vsconfigName, err)
	}
	if len(raw.Components) > maxEntries {
		return nil, fmt.Errorf("winenv: %s: more than %d components", vsconfigName, maxEntries)
	}
	out := []string{}
	for _, c := range raw.Components {
		if !componentRe.MatchString(c) {
			return nil, fmt.Errorf("winenv: %s: component %q is not allowed (letters, digits, '.', '_' and '-' only)", vsconfigName, c)
		}
		out = append(out, c)
	}
	return out, nil
}

func vsDevCmd(installPath string) string {
	return winJoin(installPath, "Common7", "Tools", "VsDevCmd.bat")
}

func (e *ensurer) noteVS(installPath string) {
	e.o.Note(fmt.Sprintf("Visual Studio build tools found in %s. The compiler environment is not set up for the job: call \"%s\" (or \"%s\") in the build script first. Its path is in %%%s%%.",
		installPath, vsDevCmd(installPath), winJoin(installPath, "VC", "Auxiliary", "Build", "vcvarsall.bat"), VsDevCmdVar))
}

// ensureVS finds a Visual Studio installation that has every component of the
// .vsconfig and returns its path. It never installs anything.
//
// The Visual Studio bootstrapper needs administrator rights, and Build Tools
// need a Visual Studio licence unless only open source dependencies are
// built. The helper runs as a normal user; a silent attempt would either
// raise a UAC prompt nobody sees or fail half way, and accepting a licence on
// the owner's behalf is not the helper's call. A missing installation is an
// error and not a note: the project declared that it needs the compiler, and
// "cl is not recognized" twenty minutes into the job helps nobody.
func (e *ensurer) ensureVS(ctx context.Context) (string, error) {
	missing := func(detail string) (string, error) {
		return "", fmt.Errorf("winenv: %w: %s. Installing them needs administrator rights (and, unless only open source dependencies are built, a Visual Studio licence), so the node helper does not attempt it. The owner of this node has to run once, in an elevated command prompt, with vs_buildtools.exe from https://visualstudio.microsoft.com/downloads/ (Build Tools for Visual Studio): vs_buildtools.exe --quiet --wait --norestart --config \"%s\"",
			ErrBuildToolsMissing, detail, winJoin(e.o.Tree, vsconfigName))
	}

	// The Visual Studio Installer puts vswhere at this fixed place since
	// VS 2017 15.2 (https://github.com/microsoft/vswhere#readme). On 32-bit
	// Windows there is no ProgramFiles(x86).
	programFiles := e.env.get("ProgramFiles(x86)")
	if programFiles == "" {
		programFiles = e.env.get("ProgramFiles")
	}
	if programFiles == "" {
		return "", fmt.Errorf("winenv: cannot locate vswhere.exe: neither ProgramFiles(x86) nor ProgramFiles is set in the helper's environment")
	}
	vswhere := winJoin(programFiles, "Microsoft Visual Studio", "Installer", "vswhere.exe")
	if !e.exists(vswhere) {
		return missing("the workspace has a " + vsconfigName + ", but no Visual Studio product is installed on this node (" + vswhere + " does not exist)")
	}

	// `-products *` because the default product list leaves out Build
	// Tools; -requires takes workload and component IDs and matches only
	// instances that have all of them
	// (https://github.com/microsoft/vswhere/wiki/Find-VC).
	argv := []string{vswhere, "-nologo", "-utf8", "-latest", "-products", "*"}
	if len(e.components) > 0 {
		argv = append(append(argv, "-requires"), e.components...)
	}
	argv = append(argv, "-property", "installationPath")
	var out bytes.Buffer
	err := e.run(ctx, "looking for Visual Studio with vswhere", Command{
		Argv:   argv,
		Env:    e.o.Env,
		Stdout: &out,
		Stderr: e.o.Output,
	})
	if err != nil {
		return "", err
	}
	installPath := ""
	for _, line := range strings.Split(out.String(), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			installPath = trimSeparators(line)
			break
		}
	}
	if installPath == "" {
		return missing("the workspace has a " + vsconfigName + ", but no Visual Studio installation on this node has all the components it lists")
	}
	e.noteVS(installPath)
	return installPath, nil
}
