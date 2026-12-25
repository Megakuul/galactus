// Package screencast streams a screen of the machine it runs on to a
// browser and takes pointer and keyboard input back. It is an HTTP handler
// and nothing more: the existing preview mechanism (core.Preview, the TCP
// tunnel) carries it to the logged in owner on its own host name, with the
// node helper answering the tunnel from Server.Dial instead of a port. No
// message of the node protocol knows about it.
//
// Two subjects can be streamed. The node's own display session, which
// belongs to whoever sits at the machine: it is shown only when the owner
// has allowed captures on the node (Options.AllowSession) and takes input
// only when the owner has allowed that too (Options.AllowSessionInput).
// And a virtual display (VirtualDisplay): a headless compositor that a job
// runs its GUI in, which nobody else looks at and which always takes input.
//
// Video is H.264 from one shared ffmpeg process, decoded in the browser
// with WebCodecs, or JPEG images over multipart HTTP where that is not
// possible. Nothing is captured or encoded while nobody watches. The
// reasons and the measurements are in docs/spikes/screen-streaming.md.
package screencast

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime"
	"sync"
	"time"
)

// Origin says who asked for a stream.
type Origin string

const (
	// OriginOwner: the logged in owner asked for it (UI, or the node's own
	// configuration).
	OriginOwner Origin = "owner"
	// OriginJob: an agent's job asked for it (`galactus screen`,
	// `galactus run --display`).
	OriginJob Origin = "job"
)

// Options configure a Server. The zero value streams nothing: either
// Display is set, or AllowSession says that the owner lets the node's own
// session be shown. Video is capped at 1920x1080 and 30 frames per second
// unless set otherwise.
type Options struct {
	// Display is the virtual display to stream. Nil streams the node's own
	// display session.
	Display *Display

	// WaylandDisplay and X11Display name the session to stream when Display
	// is nil and the helper's environment does not have it (a helper running
	// as a service): a socket name or path, and ":0". Empty: look for one.
	WaylandDisplay string
	X11Display     string

	// AllowSession lets the node's own display session be streamed at all.
	// Like AllowSessionInput it is consent of the person whose machine it
	// is: the helper sets it from the owner's local configuration
	// (--live-screen), never from a request. Without
	// it a Server for the session exists but shows nothing. A virtual
	// display needs no such consent: it shows only what a job drew.
	AllowSession bool

	// StartedBy is recorded in the status. It never widens what is
	// allowed: input to the node's own session depends on
	// AllowSessionInput alone, whoever started the stream.
	StartedBy Origin

	// AllowSessionInput lets viewers move the pointer and type in the
	// node's own display session. It is consent of the person whose
	// machine it is and must come from the node's own configuration, never
	// from the control plane or from a job. A virtual display takes input
	// regardless.
	AllowSessionInput bool

	// FPS caps the frame rate of the H.264 stream (default 30, at most 60);
	// MJPEGFPS that of the JPEG fallback (default 10).
	FPS      int
	MJPEGFPS int
	// MaxWidth and MaxHeight cap the size of the video (default 1920x1080).
	// A larger screen is scaled down, keeping its proportions.
	MaxWidth, MaxHeight int
	// BitrateKbps caps the H.264 stream (default 4000).
	BitrateKbps int
	// JPEGQuality of the fallback stream, 1 to 100 (default 70).
	JPEGQuality int
	// Encoder is "auto" (hardware if it works, else software), "software",
	// or the name of an ffmpeg encoder such as "h264_vaapi".
	Encoder string
	// Preset is the x264 preset of the software encoder (default
	// "ultrafast", the cheapest).
	Preset string
	// RenderNode is the DRM render node for hardware encoding, e.g.
	// /dev/dri/renderD128. Empty: the first one.
	RenderNode string
	// Linger is how long capture and encoder keep running after the last
	// viewer left, so that a page reload does not restart them (default 3s).
	Linger time.Duration

	Log *slog.Logger

	ffmpeg string // resolved path, "" when not installed
}

func (o Options) withDefaults() Options {
	if o.StartedBy == "" {
		o.StartedBy = OriginOwner
	}
	if o.FPS <= 0 {
		o.FPS = 30
	}
	o.FPS = min(o.FPS, 60)
	if o.MJPEGFPS <= 0 {
		o.MJPEGFPS = 10
	}
	o.MJPEGFPS = min(o.MJPEGFPS, o.FPS)
	if o.MaxWidth <= 0 {
		o.MaxWidth = 1920
	}
	if o.MaxHeight <= 0 {
		o.MaxHeight = 1080
	}
	if o.BitrateKbps <= 0 {
		o.BitrateKbps = 4000
	}
	if o.JPEGQuality <= 0 || o.JPEGQuality > 100 {
		o.JPEGQuality = 70
	}
	if o.Preset == "" {
		o.Preset = "ultrafast"
	}
	if o.Linger <= 0 {
		o.Linger = 3 * time.Second
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if p, err := lookPath("ffmpeg"); err == nil {
		o.ffmpeg = p
	}
	return o
}

// fit returns the size a w x h screen is streamed at: within the caps,
// same proportions, even numbers (4:2:0 video needs them).
func (o Options) fit(w, h int) (int, int) {
	if w <= 0 || h <= 0 {
		return w, h
	}
	fw, fh := float64(w), float64(h)
	if s := float64(o.MaxWidth) / fw; s < 1 {
		fw, fh = fw*s, fh*s
	}
	if s := float64(o.MaxHeight) / fh; s < 1 {
		fw, fh = fw*s, fh*s
	}
	return max(int(fw)&^1, 2), max(int(fh)&^1, 2)
}

// gop is the distance between key frames: two seconds at full rate. It
// bounds what a viewer that fell behind has to wait for, and what a viewer
// that joins is sent to catch up.
func (o Options) gop() int { return o.FPS * 2 }

// Status is what GET /status returns.
type Status struct {
	// Subject is "display" for a virtual display and "session" for the
	// node's own.
	Subject   string `json:"subject"`
	StartedBy Origin `json:"started_by"`
	// Backend names the capture method, e.g. "wlr-screencopy".
	Backend string `json:"backend"`
	// Untested marks a backend that was written without a machine to try
	// it on.
	Untested bool `json:"untested,omitempty"`
	// Error says why nothing can be streamed; empty when it can.
	Error string `json:"error,omitempty"`
	// Width and Height of the screen; zero while not known.
	Width  int `json:"width"`
	Height int `json:"height"`
	// FPSCap is the configured limit, FPS and BitrateKbps what was sent in
	// the last seconds.
	FPSCap      int     `json:"fps_cap"`
	FPS         float64 `json:"fps"`
	BitrateKbps int     `json:"bitrate_kbps"`
	Viewers     int     `json:"viewers"`
	// Encoding is false while nobody watches.
	Encoding bool `json:"encoding"`
	// NowMs is the node's clock, Unix milliseconds: frames carry their
	// capture time, and a viewer needs the offset to its own clock to
	// tell how old a frame is.
	NowMs int64       `json:"now_ms"`
	H264  CodecStatus `json:"h264"`
	MJPEG CodecStatus `json:"mjpeg"`
	Input InputStatus `json:"input"`
}

type CodecStatus struct {
	Available bool `json:"available"`
	// Encoder is the ffmpeg encoder or "go" for the built-in JPEG encoder.
	Encoder  string `json:"encoder,omitempty"`
	Hardware bool   `json:"hardware,omitempty"`
	// Codec is the WebCodecs codec string once a stream has started.
	Codec  string `json:"codec,omitempty"`
	Reason string `json:"reason,omitempty"`
}

type InputStatus struct {
	Available bool   `json:"available"`
	Backend   string `json:"backend,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

// Server streams one screen. Create it with New, mount Handler on a
// localhost listener, Close it when the stream is no longer wanted.
type Server struct {
	opts Options
	src  *source
	hub  *hub

	ctx    context.Context
	cancel context.CancelFunc

	imu         sync.Mutex
	injector    injector
	inputReason string // why input is not available; "" when it is
	inputName   string

	dialOnce sync.Once
	mem      *memListener
	memSrv   *http.Server

	closeOnce sync.Once
}

// New prepares a stream. It does not fail because of what the machine
// lacks (no display, no ffmpeg, no capture protocol): the Server then
// exists and its status says what is missing, so that the person looking
// at the page learns why. It fails for options that contradict each other.
func New(opts Options) (*Server, error) {
	if opts.Display != nil && opts.Display.closed() {
		return nil, errors.New("screencast: the virtual display is closed")
	}
	if opts.StartedBy != "" && opts.StartedBy != OriginOwner && opts.StartedBy != OriginJob {
		return nil, fmt.Errorf("screencast: unknown origin %q", opts.StartedBy)
	}
	o := opts.withDefaults()
	ctx, cancel := context.WithCancel(context.Background())
	s := &Server{opts: o, ctx: ctx, cancel: cancel}
	var src *source
	var err error
	if o.Display == nil && !o.AllowSession {
		err = errors.New(sessionRefused)
	} else {
		src, err = openSource(o)
	}
	if err != nil {
		src = &source{name: "none", err: err}
	}
	s.src = src
	var enc *h264Encoder
	reason := ""
	if src.err == nil {
		enc, reason = probeEncoder(ctx, o)
	} else {
		reason = src.err.Error()
	}
	s.hub = newHub(ctx, o, src, enc, reason)
	s.inputReason = sessionInputRefusal(o)
	switch {
	case s.inputReason != "":
	case src.inputProbe == nil:
		s.inputReason = "there is no screen to send input to"
	default:
		s.inputName, s.inputReason = src.inputProbe()
	}
	return s, nil
}

// sessionRefused is what a viewer is told when the owner has not allowed
// the node's own screen to be shown.
var sessionRefused = "The owner of this machine has not allowed its own screen to be shown. They allow it on the machine itself: galactus-node config --live-screen=view" + orControl()

// orControl adds the wider permission where there is input to allow.
func orControl() string {
	if runtime.GOOS != "linux" {
		return "."
	}
	return " (or =control, to operate it too)."
}

// sessionInputRefusal is the consent rule: it returns why viewers may not
// send input, or "" when they may.
func sessionInputRefusal(o Options) string {
	if o.Display != nil || o.AllowSessionInput {
		return ""
	}
	if runtime.GOOS != "linux" {
		return "View only: a screen cannot be operated from afar on this system yet"
	}
	msg := "View only: this is the machine's own screen, and its owner has not allowed to operate it from here (on the machine: galactus-node config --live-screen=control)"
	if o.StartedBy == OriginJob {
		msg += " (the stream was started by an agent's job, which cannot allow it)"
	}
	return msg
}

// Status reports what is streamed and how.
func (s *Server) Status() Status {
	st := Status{
		Subject:   "session",
		StartedBy: s.opts.StartedBy,
		Backend:   s.src.name,
		Untested:  s.src.untested,
		FPSCap:    s.opts.FPS,
	}
	if s.opts.Display != nil {
		st.Subject = "display"
	}
	s.hub.fill(&st)
	st.NowMs = time.Now().UnixMilli()
	s.imu.Lock()
	st.Input = InputStatus{Available: s.inputReason == "", Reason: s.inputReason}
	if st.Input.Available {
		st.Input.Backend = s.inputName
	}
	s.imu.Unlock()
	return st
}

// Close stops capture and encoder, disconnects the viewers and releases
// every key and button a viewer left pressed. It waits until the processes
// it started are gone.
func (s *Server) Close() {
	s.closeOnce.Do(func() {
		s.cancel()
		// Dial after cancel sets nothing up any more, so this sees the
		// final state.
		s.dialOnce.Do(func() {})
		if s.memSrv != nil {
			_ = s.memSrv.Close()
		}
		s.hub.wait()
		s.imu.Lock()
		if s.injector != nil {
			s.injector.close()
			s.injector = nil
		}
		s.inputReason = "the stream is closed"
		s.imu.Unlock()
		if s.src.close != nil {
			s.src.close()
		}
	})
}
