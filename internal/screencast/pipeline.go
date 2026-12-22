package screencast

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"time"
)

// runFrames is the pipeline for sources that hand out raw pictures. One
// loop takes a picture when the screen changed and gives it to whatever
// the consumers need: an ffmpeg that encodes H.264, the JPEG encoder, a
// request for a still.
func (h *hub) runFrames() error {
	src, err := h.src.frames()
	if err != nil {
		return err
	}
	defer src.close()
	var (
		enc        *encoderProc
		encW, encH int
		encFmt     string
		stamps     chan time.Time
		encDone    chan error
		idleSince  time.Time
		due        time.Time // when the next picture may be taken
		lastJPEG   time.Time
		scratch    image.YCbCr
		needFresh  bool
		jpegBuf    bytes.Buffer
	)
	stopEnc := func() {
		if enc == nil {
			return
		}
		enc.stop()
		<-encDone
		enc = nil
		h.mu.Lock()
		h.resetVideo()
		h.mu.Unlock()
	}
	defer stopEnc()
	for {
		wantH264, wantJPEG, wantStill, fresh := h.demand()
		if h.ctx.Err() != nil {
			return nil
		}
		// Kept until a picture was taken: a wake-up in between must not
		// lose the request.
		needFresh = needFresh || fresh || wantStill
		if !wantH264 {
			stopEnc()
		}
		if !wantH264 && !wantJPEG && !wantStill {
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
		h.setEncoding(wantH264 || wantJPEG)
		ownH264 := wantH264
		// The frame rate cap. A picture that was asked for explicitly is
		// not held back.
		fps := h.opts.FPS
		if !ownH264 {
			fps = h.opts.MJPEGFPS
		}
		interval := time.Second / time.Duration(fps)
		if wait := time.Until(due); wait > 0 && !needFresh {
			t := time.NewTimer(wait)
			select {
			case <-t.C:
			case <-h.ctx.Done():
				t.Stop()
				return nil
			}
		}
		// A new encoder starts with the screen as it is.
		f, err := src.next(h.ctx, needFresh || (ownH264 && enc == nil), h.wake)
		if errors.Is(err, errWoken) {
			continue
		}
		if err != nil {
			if h.ctx.Err() != nil {
				return nil
			}
			return err
		}
		// Pictures arrive when the compositor repaints, a little after
		// they were due. Counting from when one was due, not from when it
		// came, keeps the average rate at the cap instead of below it.
		now := time.Now()
		if due = due.Add(interval); due.Before(now.Add(-interval)) || due.After(now.Add(interval)) {
			due = now.Add(interval)
		}
		needFresh = false
		if ownH264 {
			if enc != nil && (encW != f.width || encH != f.height || encFmt != f.pixFmt) {
				stopEnc() // the screen was resized
			}
			if enc == nil {
				enc, stamps, encDone, err = h.startEncoder(f)
				if err != nil {
					h.fail(err, subH264)
					continue
				}
				encW, encH, encFmt = f.width, f.height, f.pixFmt
			}
			select {
			case stamps <- f.at:
			default: // the encoder is far behind; the reader copes
			}
			if err := writeFrame(enc.stdin, f); err != nil {
				werr := enc.failure()
				stopEnc()
				if h.fallBack(werr) {
					h.kick()
					continue
				}
				h.fail(fmt.Errorf("the encoder failed: %w", werr), subH264)
				continue
			}
		}
		if wantStill {
			h.deliverStill(toRGBA(f))
		}
		if wantJPEG && time.Since(lastJPEG) >= time.Second/time.Duration(h.opts.MJPEGFPS)-2*time.Millisecond {
			lastJPEG = time.Now()
			w, ht := h.opts.fit(f.width, f.height)
			toYCbCr(f, w, ht, &scratch)
			jpegBuf.Reset()
			if err := jpeg.Encode(&jpegBuf, &scratch, &jpeg.Options{Quality: h.opts.JPEGQuality}); err != nil {
				return err
			}
			h.broadcastJPEG(bytes.Clone(jpegBuf.Bytes()), w, ht)
		}
	}
}
