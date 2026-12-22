package screencast

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"strconv"
	"sync"
	"time"
)

type subKind int

const (
	subH264 subKind = iota
	subJPEG
	subStill
)

// sub is one consumer of the stream: a viewer's connection or a request
// for a still image.
type sub struct {
	kind subKind
	// ch carries wire messages (H.264) or JPEG images. It is closed when
	// the stream ends; err then says why.
	ch    chan []byte
	still chan *image.RGBA
	// lagging: the consumer did not keep up and frames were dropped; it
	// continues at the next key frame.
	lagging bool
	err     error
}

// hub owns capture and encoding of one screen and shares them among all
// viewers. It runs only while there is a consumer.
type hub struct {
	ctx  context.Context
	opts Options
	src  *source

	mu        sync.Mutex
	enc       *h264Encoder
	encReason string // why H.264 is not available
	fellBack  bool   // the hardware encoder failed once; software is used
	subs      map[*sub]struct{}
	running   bool
	fresh     bool // a consumer needs the current picture, not the next change
	wake      chan struct{}
	finished  chan struct{} // closed when the run loop has ended

	config   []byte   // wire message with the decoder configuration
	codec    string   // WebCodecs codec string
	gop      [][]byte // wire messages since the last key frame, inclusive
	seq      uint32
	vw, vh   int // size of the video
	lastErr  string
	sent     []sample // what was sent in the last seconds
	encoding bool
}

type sample struct {
	at    time.Time
	bytes int
}

const statWindow = 3 * time.Second

func newHub(ctx context.Context, o Options, src *source, enc *h264Encoder, reason string) *hub {
	return &hub{
		ctx: ctx, opts: o, src: src, enc: enc, encReason: reason,
		subs: map[*sub]struct{}{}, wake: make(chan struct{}, 1),
	}
}

func (h *hub) fill(st *Status) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.src.err != nil {
		st.Error = h.src.err.Error()
	} else if h.lastErr != "" {
		st.Error = h.lastErr
	}
	if h.src.size != nil {
		st.Width, st.Height = h.src.size()
	}
	if st.Width == 0 {
		st.Width, st.Height = h.vw, h.vh
	}
	st.Viewers = 0
	for s := range h.subs {
		if s.kind != subStill {
			st.Viewers++
		}
	}
	st.Encoding = h.encoding
	h.trim(time.Now())
	if len(h.sent) > 1 {
		span := time.Since(h.sent[0].at).Seconds()
		total := 0
		for _, s := range h.sent {
			total += s.bytes
		}
		if span > 0.2 {
			st.FPS = float64(int(float64(len(h.sent))/span*10)) / 10
			st.BitrateKbps = int(float64(total) * 8 / span / 1000)
		}
	}
	ok := h.src.err == nil
	st.H264 = CodecStatus{Available: ok && h.enc != nil, Reason: h.encReason, Codec: h.codec}
	if h.enc != nil {
		st.H264.Encoder, st.H264.Hardware = h.enc.Name, h.enc.Hardware
	}
	st.MJPEG = CodecStatus{Available: ok, Encoder: "go"}
	if h.src.frames == nil {
		st.MJPEG.Encoder = "mjpeg"
	}
	if !ok {
		st.MJPEG.Encoder, st.MJPEG.Reason = "", st.Error
	}
}

// trim is called with h.mu held.
func (h *hub) trim(now time.Time) {
	i := 0
	for i < len(h.sent) && now.Sub(h.sent[i].at) > statWindow {
		i++
	}
	h.sent = h.sent[i:]
}

// subscribe adds a consumer and starts the pipeline if it is not running.
func (h *hub) subscribe(kind subKind) (*sub, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.ctx.Err(); err != nil {
		return nil, errors.New("the stream is closed")
	}
	if h.src.err != nil {
		return nil, h.src.err
	}
	s := &sub{kind: kind}
	switch kind {
	case subH264:
		if h.enc == nil {
			return nil, errors.New("H.264 is not available: " + h.encReason)
		}
		s.ch = make(chan []byte, h.opts.gop()+64)
		if h.config != nil && len(h.gop) > 0 {
			s.ch <- h.config
			for _, m := range h.gop {
				s.ch <- m
			}
		}
	case subJPEG:
		s.ch = make(chan []byte, 1)
	case subStill:
		s.still = make(chan *image.RGBA, 1)
		s.ch = make(chan []byte) // only ever closed
	}
	h.subs[s] = struct{}{}
	h.fresh = true
	h.lastErr = ""
	if !h.running {
		h.running = true
		h.finished = make(chan struct{})
		go h.run(h.finished)
	}
	h.kick()
	return s, nil
}

func (h *hub) unsubscribe(s *sub) {
	h.mu.Lock()
	delete(h.subs, s)
	h.mu.Unlock()
	h.kick()
}

func (h *hub) kick() {
	select {
	case h.wake <- struct{}{}:
	default:
	}
}

// wait returns when the pipeline has stopped; the context must be done.
func (h *hub) wait() {
	h.mu.Lock()
	fin := h.finished
	h.mu.Unlock()
	h.kick()
	if fin != nil {
		<-fin
	}
}

// demand reports what the consumers need right now.
func (h *hub) demand() (h264, jpg, still, fresh bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for s := range h.subs {
		switch s.kind {
		case subH264:
			h264 = true
		case subJPEG:
			jpg = true
		case subStill:
			still = true
		}
	}
	fresh, h.fresh = h.fresh, false
	return
}

// fail ends the stream for consumers of the given kinds.
func (h *hub) fail(err error, kinds ...subKind) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.lastErr = err.Error()
	for s := range h.subs {
		for _, k := range kinds {
			if s.kind == k {
				s.err = err
				close(s.ch)
				delete(h.subs, s)
			}
		}
	}
}

func (h *hub) run(finished chan struct{}) {
	defer close(finished)
	for {
		var err error
		if h.src.frames != nil {
			err = h.runFrames()
		} else {
			err = h.runGrab()
		}
		h.mu.Lock()
		h.encoding = false
		h.resetVideo()
		if err == nil && h.ctx.Err() == nil && len(h.subs) > 0 {
			// A consumer arrived while the pipeline was shutting down.
			h.mu.Unlock()
			continue
		}
		h.running = false
		if err == nil {
			err = errors.New("the stream is closed")
		} else if h.ctx.Err() == nil {
			h.lastErr = err.Error()
			h.opts.Log.Warn("screencast: stream ended", "backend", h.src.name, "error", err)
		}
		for s := range h.subs {
			s.err = err
			close(s.ch)
			delete(h.subs, s)
		}
		h.mu.Unlock()
		return
	}
}

// resetVideo forgets the H.264 stream; called with h.mu held.
func (h *hub) resetVideo() {
	h.config, h.gop, h.codec = nil, nil, ""
}

// idle waits for demand. It reports false when the pipeline should stop:
// the context ended, or nobody came back within the linger time.
func (h *hub) idle(since time.Time) bool {
	left := h.opts.Linger - time.Since(since)
	if left <= 0 {
		h.mu.Lock()
		defer h.mu.Unlock()
		return len(h.subs) > 0
	}
	t := time.NewTimer(left)
	defer t.Stop()
	select {
	case <-h.ctx.Done():
		return false
	case <-h.wake:
	case <-t.C:
	}
	return h.ctx.Err() == nil
}

func (h *hub) setEncoding(on bool) {
	h.mu.Lock()
	h.encoding = on
	h.mu.Unlock()
}

// fallBack switches to the software encoder after the hardware encoder
// failed on real input (the probe only shows that it can be opened).
func (h *hub) fallBack(cause error) bool {
	h.mu.Lock()
	if h.fellBack || h.enc == nil || !h.enc.Hardware {
		h.mu.Unlock()
		return false
	}
	h.fellBack = true
	name := h.enc.Name
	h.mu.Unlock()
	o := h.opts
	o.Encoder = "software"
	enc, reason := probeEncoder(h.ctx, o)
	h.mu.Lock()
	defer h.mu.Unlock()
	if enc == nil {
		h.enc, h.encReason = nil, fmt.Sprintf("%s failed (%v) and so did the software encoder: %s", name, cause, reason)
		return false
	}
	h.enc, h.encReason = enc, fmt.Sprintf("%s failed (%v); using the software encoder", name, cause)
	h.opts.Log.Warn("screencast: hardware encoder failed, using software", "encoder", name, "error", cause)
	return true
}

func writeFrame(w io.Writer, f rawFrame) error {
	if f.stride == f.width*4 {
		_, err := w.Write(f.data[:f.stride*f.height])
		return err
	}
	for y := 0; y < f.height; y++ {
		if _, err := w.Write(f.data[y*f.stride : y*f.stride+f.width*4]); err != nil {
			return err
		}
	}
	return nil
}

// startEncoder runs ffmpeg for pictures like f and a goroutine that turns
// its output into wire messages. Capture times travel beside the pictures
// through stamps: the encoder emits one frame per picture, in order.
func (h *hub) startEncoder(f rawFrame) (*encoderProc, chan time.Time, chan error, error) {
	h.mu.Lock()
	e := h.enc
	h.mu.Unlock()
	if e == nil {
		return nil, nil, nil, errors.New("H.264 is not available")
	}
	args := ffmpegBase(h.opts, e)
	args = append(args,
		"-f", "rawvideo", "-pixel_format", f.pixFmt,
		"-video_size", fmt.Sprintf("%dx%d", f.width, f.height),
		"-framerate", strconv.Itoa(h.opts.FPS), "-i", "pipe:0")
	args = append(args, e.outputArgs(h.opts, f.width, f.height)...)
	p, err := startFFmpeg(h.opts, args, true)
	if err != nil {
		return nil, nil, nil, err
	}
	h.guard(p)
	stamps := make(chan time.Time, 64)
	done := make(chan error, 1)
	go func() {
		done <- h.readH264(p, stamps)
	}()
	return p, stamps, done, nil
}

// readH264 reads the encoder's FLV output until it ends.
func (h *hub) readH264(p *encoderProc, stamps <-chan time.Time) error {
	r := newFLVReader(p.stdout)
	w, ht := 0, 0
	for {
		u, err := r.next()
		if err != nil {
			return err
		}
		switch {
		case u.Width > 0:
			w, ht = u.Width, u.Height
		case u.Config != nil:
			h.mu.Lock()
			h.vw, h.vh = w, ht
			h.codec = avcCodecString(u.Config)
			h.config = videoFrame{Kind: frameConfig, Width: w, Height: ht, Payload: u.Config}.marshal()
			h.gop = nil
			for s := range h.subs {
				if s.kind == subH264 {
					h.push(s, h.config)
				}
			}
			h.mu.Unlock()
		case u.Frame != nil:
			at := time.Now()
			if stamps != nil {
				select {
				case at = <-stamps:
				default:
				}
			}
			h.broadcastH264(u.Frame, u.Key, at, w, ht)
		}
	}
}

// push queues a message for a consumer without ever blocking the pipeline;
// called with h.mu held.
func (h *hub) push(s *sub, msg []byte) {
	select {
	case s.ch <- msg:
	default:
		s.lagging = true
	}
}

func (h *hub) broadcastH264(payload []byte, key bool, at time.Time, w, ht int) {
	kind := frameDelta
	if key {
		kind = frameKey
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.seq++
	msg := videoFrame{Kind: kind, Seq: h.seq, Captured: at, Width: w, Height: ht, Payload: payload}.marshal()
	if key {
		h.gop = h.gop[:0]
	}
	if len(h.gop) < h.opts.gop()+8 {
		h.gop = append(h.gop, msg)
	}
	now := time.Now()
	h.sent = append(h.sent, sample{at: now, bytes: len(msg)})
	h.trim(now)
	for s := range h.subs {
		if s.kind != subH264 {
			continue
		}
		if s.lagging {
			if !key {
				continue
			}
			// Start over at this key frame: drop what the consumer has
			// not taken yet and repeat the configuration.
			for len(s.ch) > 0 {
				<-s.ch
			}
			s.lagging = false
			if h.config != nil {
				h.push(s, h.config)
			}
		}
		h.push(s, msg)
	}
}

func (h *hub) broadcastJPEG(img []byte, w, ht int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.vw == 0 || h.config == nil {
		h.vw, h.vh = w, ht
	}
	anyH264 := false
	for s := range h.subs {
		if s.kind == subH264 {
			anyH264 = true
		}
	}
	if !anyH264 {
		// The statistics describe the main stream; JPEG only counts when
		// it is the only one.
		now := time.Now()
		h.sent = append(h.sent, sample{at: now, bytes: len(img)})
		h.trim(now)
	}
	for s := range h.subs {
		if s.kind != subJPEG {
			continue
		}
		// Only the newest picture matters.
		select {
		case <-s.ch:
		default:
		}
		select {
		case s.ch <- img:
		default:
		}
	}
}

func (h *hub) deliverStill(img *image.RGBA) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for s := range h.subs {
		if s.kind == subStill {
			s.still <- img
			delete(h.subs, s)
		}
	}
}

// runGrab is the pipeline for sources that ffmpeg captures by itself: one
// ffmpeg per codec in demand, each capturing and encoding.
func (h *hub) runGrab() error {
	type proc struct {
		p    *encoderProc
		done chan struct{} // closed when the reader has ended
	}
	var procs [2]*proc // by subKind
	stop := func(k subKind) {
		if procs[k] == nil {
			return
		}
		procs[k].p.stop()
		<-procs[k].done
		procs[k] = nil
		if k == subH264 {
			h.mu.Lock()
			h.resetVideo()
			h.mu.Unlock()
		}
	}
	defer stop(subH264)
	defer stop(subJPEG)
	var idleSince time.Time
	for {
		wantH264, wantJPEG, _, _ := h.demand()
		if h.ctx.Err() != nil {
			return nil
		}
		for k, want := range []bool{wantH264, wantJPEG} {
			k := subKind(k)
			if !want {
				stop(k)
				continue
			}
			if procs[k] != nil {
				select {
				case <-procs[k].done:
					// ffmpeg ended by itself: the screen went away or the
					// encoder failed.
					err := procs[k].p.failure()
					stop(k)
					if k == subH264 && h.fallBack(err) {
						h.kick()
						continue
					}
					h.fail(fmt.Errorf("%s capture ended: %w", h.src.name, err), k)
				default:
				}
				continue
			}
			p, err := h.startGrab(k)
			if err != nil {
				h.fail(err, k)
				continue
			}
			pr := &proc{p: p, done: make(chan struct{})}
			procs[k] = pr
			go func() {
				if k == subH264 {
					_ = h.readH264(p, nil)
				} else {
					_ = h.readJPEG(p)
				}
				close(pr.done)
				h.kick()
			}()
		}
		if !wantH264 && !wantJPEG {
			h.setEncoding(false)
			if idleSince.IsZero() {
				idleSince = time.Now()
			}
			if !h.idle(idleSince) {
				return nil
			}
			continue
		}
		idleSince = time.Time{}
		h.setEncoding(true)
		select {
		case <-h.ctx.Done():
			return nil
		case <-h.wake:
		}
	}
}

func (h *hub) startGrab(k subKind) (*encoderProc, error) {
	h.mu.Lock()
	e := h.enc
	h.mu.Unlock()
	var args []string
	if k == subH264 {
		if e == nil {
			return nil, errors.New("H.264 is not available")
		}
		args = append(ffmpegBase(h.opts, e), h.src.grab(h.opts.FPS)...)
		args = append(args, e.outputArgs(h.opts, 0, 0)...)
	} else {
		args = append(ffmpegBase(h.opts, nil), h.src.grab(h.opts.MJPEGFPS)...)
		args = append(args, "-an", "-vf", capFilter(h.opts), "-c:v", "mjpeg", "-q:v", jpegQScale(h.opts.JPEGQuality),
			"-f", "image2pipe", "-flush_packets", "1", "pipe:1")
	}
	p, err := startFFmpeg(h.opts, args, false)
	if err == nil {
		h.guard(p)
	}
	return p, err
}

// guard kills the process when the stream is closed, which also unblocks
// a write to it.
func (h *hub) guard(p *encoderProc) {
	go func() {
		select {
		case <-h.ctx.Done():
			_ = p.cmd.Process.Kill()
		case <-p.done:
		}
	}()
}

func (h *hub) readJPEG(p *encoderProc) error {
	s := newJPEGSplitter(p.stdout)
	for {
		img, err := s.next()
		if err != nil {
			return err
		}
		w, ht := 0, 0
		if cfg, err := jpeg.DecodeConfig(bytes.NewReader(img)); err == nil {
			w, ht = cfg.Width, cfg.Height
		}
		h.broadcastJPEG(bytes.Clone(img), w, ht)
	}
}

// jpegQScale maps a JPEG quality of 1..100 to ffmpeg's 31..2 scale.
func jpegQScale(q int) string {
	return strconv.Itoa(max(2, min(31, 2+(100-q)*29/99)))
}

// grabStill takes one picture with ffmpeg, as PNG or JPEG.
func (h *hub) grabStill(ctx context.Context, png bool) ([]byte, error) {
	args := append(ffmpegBase(h.opts, nil), h.src.grab(h.opts.MJPEGFPS)...)
	codec := []string{"-c:v", "mjpeg", "-q:v", "3"}
	if png {
		codec = []string{"-c:v", "png"}
	}
	args = append(args, "-an", "-frames:v", "1")
	args = append(args, codec...)
	args = append(args, "-f", "image2pipe", "pipe:1")
	p, err := startFFmpeg(h.opts, args, false)
	if err != nil {
		return nil, err
	}
	defer p.stop()
	type result struct {
		b   []byte
		err error
	}
	ch := make(chan result, 1)
	go func() {
		b, err := io.ReadAll(io.LimitReader(p.stdout, flvMaxTag))
		ch <- result{b, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil || len(r.b) == 0 {
			return nil, fmt.Errorf("%s capture: %w", h.src.name, p.failure())
		}
		return r.b, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
