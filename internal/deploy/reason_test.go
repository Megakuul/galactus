package deploy

import (
	"os/exec"
	"strings"
	"testing"
)

// What only the user can put right says how.
func TestStorageRefusal(t *testing.T) {
	for said, want := range map[string]bool{
		"Fatal: unable to open config file: Stat: Access Denied.":                                                         true,
		"Fatal: create repository failed: The Access Key Id you provided does not exist in our records.":                  true,
		"Fatal: unable to open config file: dial tcp 192.0.2.1:443: connect: connection refused":                          false,
		"Fatal: unable to save snapshot: mkdir /data/x: permission denied, which is about a file and not about S3 at all": false,
	} {
		out, err := exec.Command("bash", "-c", resticLib+"\nSAID=\"$1\"\nreason", "bash", said).CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		if got := string(out); strings.Contains(got, "s3:PutObject") != want || strings.Count(got, "\n") != 1 || !strings.HasPrefix(got, strings.TrimPrefix(said, "Fatal: ")) {
			t.Errorf("%s\n-> %s", said, got)
		}
	}
}
