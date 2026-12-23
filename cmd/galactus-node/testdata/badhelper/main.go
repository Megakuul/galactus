// badhelper takes the place of a new version of the helper that does not work,
// in the tests of updates.
package main

import (
	"fmt"
	"io"
	"os"
)

// fault is set when it is linked: "crash" ends at once, "mute" runs but never
// connects.
var fault = ""

func main() {
	fmt.Fprintln(os.Stderr, "badhelper:", fault)
	if fault == "mute" {
		io.Copy(io.Discard, os.Stdin) // until it is told to stop
		return
	}
	os.Exit(3)
}
