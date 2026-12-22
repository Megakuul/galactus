package screenshot

import (
	"bytes"
	"context"
	"testing"
	"time"
)

// Capture depends on the session the tests run in, so the test only pins
// the contract: within its time limit it returns either a PNG or an error
// that says why not.
func TestCaptureReturnsPNGOrReason(t *testing.T) {
	start := time.Now()
	png, err := Capture(context.Background())
	if d := time.Since(start); d > 25*time.Second {
		t.Fatalf("capture took %v", d)
	}
	switch {
	case err != nil && len(png) == 0 && err.Error() != "":
		t.Logf("no screenshot here: %v", err)
	case err == nil && bytes.HasPrefix(png, pngMagic):
		t.Logf("captured a PNG of %d bytes", len(png))
	default:
		t.Fatalf("neither an image nor a reason: %d bytes, err %v", len(png), err)
	}
}

func TestTryReportsWhatFailed(t *testing.T) {
	_, err := try(context.Background(), []attempt{{tool: "galactus-no-such-tool"}}, "nothing installed")
	if err == nil || err.Error() != "nothing installed" {
		t.Fatalf("err = %v", err)
	}
	_, err = try(context.Background(), []attempt{{tool: "go", args: []string{"version"}}}, "nothing installed")
	if err == nil || !bytes.Contains([]byte(err.Error()), []byte("go:")) {
		t.Fatalf("err = %v", err)
	}
}
