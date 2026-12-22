package screencast

// openSource: Windows is captured by ffmpeg's gdigrab device, which works
// in every session including a VM without a GPU. (ddagrab, the Desktop
// Duplication API, is cheaper where a GPU exists; not used yet.)
//
// UNTESTED: written without a Windows machine to try it on. The helper
// must run in the interactive session, not as a service in session 0,
// which has no desktop. Input injection is not implemented.
func openSource(o Options) (*source, error) {
	if err := grabDeviceError(o, "gdigrab", ""); err != nil {
		return nil, err
	}
	return &source{
		name:     "gdigrab",
		untested: true,
		grab: func(fps int) []string {
			return []string{"-f", "gdigrab", "-framerate", itoa(fps), "-draw_mouse", "1", "-i", "desktop"}
		},
		inputProbe: noInput("input injection is not implemented on Windows"),
	}, nil
}
