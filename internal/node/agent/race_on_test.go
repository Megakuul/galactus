//go:build race

package agent

// The race detector slows the output path by more than an order of
// magnitude, so under it the artifact test checks integrity on a smaller
// file and leaves speed to the plain run.
const raceDetector = true
