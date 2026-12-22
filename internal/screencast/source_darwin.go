package screencast

// openSource: macOS is captured by ffmpeg's avfoundation device.
//
// UNTESTED: written without a Mac to try it on. What is known: the first
// capture makes macOS ask for the Screen Recording permission for the
// process that runs ffmpeg (the helper), which a person at the machine has
// to grant once in System Settings; until then ffmpeg delivers black frames
// or fails. Input injection is not implemented.
func openSource(o Options) (*source, error) {
	if err := grabDeviceError(o, "avfoundation", ""); err != nil {
		return nil, err
	}
	return &source{
		name:     "avfoundation",
		untested: true,
		grab: func(fps int) []string {
			return []string{"-f", "avfoundation", "-capture_cursor", "1", "-framerate", itoa(fps), "-i", "Capture screen 0:none"}
		},
		inputProbe: noInput("input injection is not implemented on macOS"),
	}, nil
}
