package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The jobs as GitHub listed them for run 51777080450 (2026-12-25), for which
// it had no macOS machine, shortened.
const unstartedJobs = `{"jobs":[
 {"name":"build","conclusion":"success","steps":[{"name":"Set up job","conclusion":"success"}]},
 {"name":"test (macos-15, galactus-node-darwin-arm64)","conclusion":"cancelled","steps":[]},
 {"name":"test (windows-2025, galactus-node-windows-amd64.exe)","conclusion":"success","steps":[{"name":"Set up job","conclusion":"success"}]},
 {"name":"publish","conclusion":"skipped","steps":[]}]}`

const failedJobs = `{"jobs":[
 {"name":"build","conclusion":"success","steps":[{"name":"Set up job","conclusion":"success"}]},
 {"name":"test (ubuntu-24.04, galactus-node-linux-amd64)","conclusion":"failure","steps":[{"name":"updating","conclusion":"failure"}]},
 {"name":"test (macos-15, galactus-node-darwin-arm64)","conclusion":"cancelled","steps":[{"name":"updating","conclusion":"cancelled"}]},
 {"name":"publish","conclusion":"skipped","steps":[]}]}`

// gh stands in for GitHub's CLI: "gh api [--method POST] PATH [--jq F]".
const fakeGH = `#!/bin/sh
shift
if [ "$1" = --method ]; then echo "$3" >>"$DIR/posted"; exit; fi
case $1 in
*/jobs) jq -r "$3" "$DIR/jobs.json" ;;
*/runs\?*) jq -r "$3" "$DIR/runs.json" ;;
*) exit 9 ;;
esac
`

func TestRerunUnstarted(t *testing.T) {
	for _, tool := range []string{"bash", "jq"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("no %s", tool)
		}
	}
	for _, tc := range []struct {
		name, jobs, newest, attempt string
		again, fails                bool
	}{
		{name: "no machine", jobs: unstartedJobs, newest: "7", attempt: "1", again: true},
		{name: "a test failed", jobs: failedJobs, newest: "7", attempt: "1"},
		{name: "a newer release", jobs: unstartedJobs, newest: "8", attempt: "1"},
		{name: "for hours", jobs: unstartedJobs, newest: "7", attempt: "8", fails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, text := range map[string]string{
				"gh": fakeGH, "jobs.json": tc.jobs, "runs.json": `{"workflow_runs":[{"id":` + tc.newest + `}]}`,
			} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command("bash", "rerun-unstarted.sh", "7", tc.attempt)
			cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "DIR="+dir, "GH_REPO=o/r")
			out, err := cmd.CombinedOutput()
			if (err != nil) != tc.fails {
				t.Fatalf("%v\n%s", err, out)
			}
			posted, _ := os.ReadFile(filepath.Join(dir, "posted"))
			if want := "repos/o/r/actions/runs/7/rerun"; tc.again != (strings.TrimSpace(string(posted)) == want) {
				t.Errorf("posted %q\n%s", posted, out)
			}
		})
	}
}
