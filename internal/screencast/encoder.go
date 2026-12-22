package screencast

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// h264Encoder is one way of making ffmpeg encode H.264.
type h264Encoder struct {
	// Name as reported in the status, e.g. "h264_vaapi".
	Name     string
	Hardware bool
	// global options go before the input; args select and tune the codec.
	// filter is the end of the filter chain: it brings a picture into the
	// form the codec takes. An encoder that can scale on the GPU sets
	// gpuScale and gets the target size, or zeros for "as it is".
	global   []string
	gpuScale bool
	filter   func(w, h int) string
	args     func(o Options) []string
}

func rateArgs(o Options) []string {
	kb := strconv.Itoa(o.BitrateKbps) + "k"
	return []string{"-b:v", kb, "-maxrate", kb, "-bufsize", strconv.Itoa(o.BitrateKbps/2) + "k"}
}

// encoderCandidates lists what may work on this OS, best first. Which one
// does is found out by trying (probeEncoder).
func encoderCandidates(o Options) []h264Encoder {
	x264 := h264Encoder{
		Name:   "libx264",
		filter: fixed("format=yuv420p"),
		args: func(o Options) []string {
			// zerolatency: no lookahead and no frame threads, so a frame
			// leaves the encoder when it enters.
			return append([]string{"-c:v", "libx264", "-preset", o.Preset, "-tune", "zerolatency"}, rateArgs(o)...)
		},
	}
	nvenc := h264Encoder{
		Name: "h264_nvenc", Hardware: true, filter: fixed("format=yuv420p"),
		args: func(o Options) []string {
			return append([]string{"-c:v", "h264_nvenc", "-preset", "p1", "-tune", "ull", "-zerolatency", "1", "-bf", "0", "-rc", "cbr"}, rateArgs(o)...)
		},
	}
	var list []h264Encoder
	switch runtime.GOOS {
	case "linux":
		vaapiArgs := func(o Options) []string {
			return append([]string{"-c:v", "h264_vaapi", "-bf", "0", "-async_depth", "1", "-rc_mode", "VBR"}, rateArgs(o)...)
		}
		for _, node := range renderNodes(o.RenderNode) {
			list = append(list, h264Encoder{
				Name: "h264_vaapi", Hardware: true,
				global: []string{"-vaapi_device", node},
				// The picture goes to the GPU as it is and is converted (and
				// scaled) there: converting 1080p30 to NV12 on the CPU costs
				// 40 % of a core, this next to nothing.
				gpuScale: true,
				filter: func(w, h int) string {
					if w > 0 {
						return fmt.Sprintf("format=bgr0,hwupload,scale_vaapi=w=%d:h=%d:format=nv12", w, h)
					}
					return "format=bgr0,hwupload,scale_vaapi=format=nv12"
				},
				args: vaapiArgs,
			}, h264Encoder{
				// For drivers that cannot take BGR pictures.
				Name: "h264_vaapi", Hardware: true,
				global: []string{"-vaapi_device", node},
				filter: fixed("format=nv12,hwupload"),
				args:   vaapiArgs,
			})
		}
		list = append(list, nvenc)
	case "darwin":
		list = append(list, h264Encoder{
			Name: "h264_videotoolbox", Hardware: true, filter: fixed("format=nv12"),
			args: func(o Options) []string {
				return append([]string{"-c:v", "h264_videotoolbox", "-realtime", "1", "-bf", "0"}, rateArgs(o)...)
			},
		})
	case "windows":
		list = append(list, nvenc,
			h264Encoder{Name: "h264_amf", Hardware: true, filter: fixed("format=nv12"), args: func(o Options) []string {
				return append([]string{"-c:v", "h264_amf", "-usage", "ultralowlatency", "-bf", "0"}, rateArgs(o)...)
			}},
			h264Encoder{Name: "h264_qsv", Hardware: true, filter: fixed("format=nv12"), args: func(o Options) []string {
				return append([]string{"-c:v", "h264_qsv", "-preset", "veryfast", "-bf", "0", "-low_power", "1"}, rateArgs(o)...)
			}},
		)
	}
	list = append(list, x264)
	switch o.Encoder {
	case "", "auto":
		return list
	case "software":
		return []h264Encoder{x264}
	}
	var chosen []h264Encoder
	for _, e := range list {
		if e.Name == o.Encoder {
			chosen = append(chosen, e)
		}
	}
	return chosen
}

func fixed(filter string) func(int, int) string {
	return func(int, int) string { return filter }
}

func renderNodes(preferred string) []string {
	if preferred != "" {
		return []string{preferred}
	}
	nodes, _ := filepath.Glob("/dev/dri/renderD*")
	return nodes
}

// outputArgs are the encoder's arguments after the input: filters, codec
// and the FLV muxer writing every packet to stdout as it is made.
func (e h264Encoder) outputArgs(o Options, srcW, srcH int) []string {
	return append(e.codecArgs(o, srcW, srcH),
		"-f", "flv", "-flvflags", "no_duration_filesize", "-flush_packets", "1", "pipe:1")
}

func (e h264Encoder) codecArgs(o Options, srcW, srcH int) []string {
	var filters []string
	gw, gh := 0, 0
	if w, h := o.fit(srcW, srcH); srcW > 0 && (w != srcW || h != srcH) {
		if e.gpuScale {
			gw, gh = w, h
		} else {
			filters = append(filters, fmt.Sprintf("scale=%d:%d:flags=fast_bilinear", w, h))
		}
	} else if srcW == 0 {
		filters = append(filters, capFilter(o))
	}
	filters = append(filters, e.filter(gw, gh))
	args := []string{"-an", "-vf", strings.Join(filters, ",")}
	args = append(args, e.args(o)...)
	return append(args, "-g", strconv.Itoa(o.gop()), "-fps_mode", "passthrough")
}

// capFilter scales down to the size caps when ffmpeg only learns the size
// of the screen on opening it. force_original_aspect_ratio keeps the
// proportions; the sizes are rounded to even numbers.
func capFilter(o Options) string {
	return fmt.Sprintf("scale='min(iw,%d)':'min(ih,%d)':force_original_aspect_ratio=decrease:force_divisible_by=2:flags=fast_bilinear", o.MaxWidth, o.MaxHeight)
}

func ffmpegBase(o Options, e *h264Encoder) []string {
	args := []string{"-hide_banner", "-loglevel", "error", "-nostdin"}
	if e != nil {
		args = append(args, e.global...)
	}
	return args
}

// probeEncoder finds the first encoder that produces a frame here. The
// second return value says why H.264 is not available, if it is not.
func probeEncoder(ctx context.Context, o Options) (*h264Encoder, string) {
	if o.ffmpeg == "" {
		return nil, "ffmpeg is not installed on this node"
	}
	var failures []string
	for _, e := range encoderCandidates(o) {
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		args := ffmpegBase(o, &e)
		args = append(args, "-f", "lavfi", "-i", "color=c=gray:s=320x240:r=10", "-frames:v", "3")
		// Encode for real, into nothing.
		out := append(e.codecArgs(o, 320, 240), "-f", "null", "-")
		cmd := exec.CommandContext(ctx, o.ffmpeg, append(args, out...)...)
		hideWindow(cmd)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		err := cmd.Run()
		cancel()
		if err == nil {
			return &e, ""
		}
		msg := lastLine(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		failures = append(failures, e.Name+": "+msg)
	}
	if len(failures) == 0 {
		return nil, fmt.Sprintf("no H.264 encoder named %q", o.Encoder)
	}
	return nil, "no working H.264 encoder: " + strings.Join(failures, "; ")
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		s = s[i+1:]
	}
	if len(s) > 300 {
		s = s[:300]
	}
	return s
}

// encoderProc is a running ffmpeg. Its stdout is read by the caller.
type encoderProc struct {
	cmd    *exec.Cmd
	stdin  *os.File // nil when ffmpeg captures by itself
	stdout *os.File
	stderr *tailBuffer
	done   chan struct{}
}

func startFFmpeg(o Options, args []string, withStdin bool) (*encoderProc, error) {
	return startProcess(append([]string{o.ffmpeg}, args...), nil, withStdin)
}

// startProcess runs a program whose stdout is the encoded stream. env is
// added to the environment.
func startProcess(argv, env []string, withStdin bool) (*encoderProc, error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	if env != nil {
		cmd.Env = append(os.Environ(), env...)
	}
	hideWindow(cmd)
	p := &encoderProc{cmd: cmd, stderr: &tailBuffer{}, done: make(chan struct{})}
	cmd.Stderr = p.stderr
	outR, outW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd.Stdout = outW
	var inR *os.File
	if withStdin {
		var inW *os.File
		inR, inW, err = os.Pipe()
		if err != nil {
			outR.Close()
			outW.Close()
			return nil, err
		}
		// A frame is megabytes; the default pipe takes 64 KiB at a time.
		growPipe(inW)
		cmd.Stdin = inR
		p.stdin = inW
	}
	err = cmd.Start()
	outW.Close()
	if inR != nil {
		inR.Close()
	}
	if err != nil {
		outR.Close()
		if p.stdin != nil {
			p.stdin.Close()
		}
		return nil, fmt.Errorf("start %s: %w", filepath.Base(argv[0]), err)
	}
	p.stdout = outR
	go func() {
		_ = cmd.Wait()
		close(p.done)
	}()
	return p, nil
}

// stop ends the process and waits for it, so that none is left behind.
func (p *encoderProc) stop() {
	if p == nil {
		return
	}
	if p.stdin != nil {
		p.stdin.Close() // end of input: ffmpeg finishes by itself
	} else {
		_ = p.cmd.Process.Kill() // a capture has no end of its own
	}
	select {
	case <-p.done:
	case <-time.After(500 * time.Millisecond):
		_ = p.cmd.Process.Kill()
		<-p.done
	}
	p.stdout.Close()
}

func (p *encoderProc) failure() error {
	msg := lastLine(p.stderr.String())
	if msg == "" {
		msg = filepath.Base(p.cmd.Path) + " ended"
	}
	return errors.New(msg)
}

// tailBuffer keeps the end of what a process wrote to stderr.
type tailBuffer struct {
	mu sync.Mutex
	b  []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	t.b = append(t.b, p...)
	if len(t.b) > 4096 {
		t.b = t.b[len(t.b)-4096:]
	}
	t.mu.Unlock()
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.b)
}

// grabDeviceError says why ffmpeg cannot capture with the given input
// device, or nil when it can. Distributions build ffmpeg without the
// devices they consider optional.
func grabDeviceError(o Options, device, hint string) error {
	if o.ffmpeg == "" {
		return fmt.Errorf("%s capture needs ffmpeg, which is not installed on this node", device)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, o.ffmpeg, "-hide_banner", "-devices")
	hideWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("ffmpeg -devices: %w", err)
	}
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 && strings.HasPrefix(f[0], "D") && f[1] == device {
			return nil
		}
	}
	return fmt.Errorf("the ffmpeg on this node was built without the %s input device%s", device, hint)
}
