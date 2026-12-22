package screencast

import (
	"context"
	"errors"
	"time"
)

// rawFrame is one picture of the screen, four bytes per pixel.
type rawFrame struct {
	data          []byte
	width, height int
	stride        int
	// pixFmt is the ffmpeg name of the byte order: bgra, bgr0, rgba, rgb0.
	pixFmt string
	at     time.Time
}

// errWoken is returned by frameSource.next when it was interrupted because
// the demand changed.
var errWoken = errors.New("woken")

// frameSource hands out pictures of a screen as they change.
type frameSource interface {
	// next blocks until the screen has changed, wake fires (errWoken) or
	// ctx ends. With fresh it returns the current picture at once. The
	// frame's data is only valid until the following call.
	next(ctx context.Context, fresh bool, wake <-chan struct{}) (rawFrame, error)
	close()
}

// injector delivers input to a screen. Positions are fractions of the
// screen's width and height.
type injector interface {
	move(x, y float64)
	// button: 0 left, 1 middle, 2 right, as in the DOM.
	button(b int, down bool)
	// wheel takes CSS pixels; positive is down and right.
	wheel(dx, dy float64)
	// key: phys is KeyboardEvent.code and pairs a release with its press.
	key(sym uint32, phys string, down bool)
	text(s string)
	releaseAll()
	err() error
	close()
}

// source is a screen that can be streamed, found by openSource. There are
// two kinds: one that hands out raw pictures (frames), which this package
// then feeds to an encoder, and one that ffmpeg captures by itself (grab).
type source struct {
	name     string
	untested bool
	// err is why this source cannot stream.
	err error

	frames func() (frameSource, error)
	// grab returns ffmpeg's input arguments for capturing at fps.
	grab func(fps int) []string
	// size is the best knowledge of the screen's size; zeros if unknown.
	size func() (int, int)

	// inputProbe says, without touching the session, whether input could
	// be injected: the injector's name, or the reason why not.
	inputProbe func() (name, reason string)
	// input creates the injector.
	input func() (injector, error)

	close func()
}

func noInput(reason string) func() (string, string) {
	return func() (string, string) { return "", reason }
}
