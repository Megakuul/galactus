package agent

import (
	"bufio"
	"encoding/json"
	"io"
	"unicode/utf8"

	"github.com/megakuul/galactus/internal/core"
)

// MaxLine bounds one line of CLI output held in memory. Tool results carry
// whole files and images, so the bound is generous; several sessions at this
// size still fit the control plane.
const MaxLine = 16 << 20

// ReadLines calls fn for every line of r, without the line ending. A line
// longer than max is cut: fn gets its first max bytes and truncated=true, the
// rest is discarded. The slice is only valid during the call. ReadLines
// returns nil at end of input.
func ReadLines(r io.Reader, max int, fn func(line []byte, truncated bool)) error {
	br := bufio.NewReaderSize(r, 64<<10)
	var buf []byte
	truncated := false
	for {
		chunk, err := br.ReadSlice('\n')
		if room := max - len(buf); len(chunk) > room {
			buf = append(buf, chunk[:room]...)
			truncated = truncated || len(trimEOL(chunk[room:])) > 0
		} else {
			buf = append(buf, chunk...)
		}
		switch err {
		case bufio.ErrBufferFull:
			continue // same line goes on
		case nil:
			fn(trimEOL(buf), truncated)
		default:
			if len(buf) > 0 {
				fn(trimEOL(buf), truncated)
			}
			if err == io.EOF {
				return nil
			}
			return err
		}
		if cap(buf) > 1<<20 {
			buf = nil // do not pin a huge line's memory for the session's life
		}
		buf, truncated = buf[:0], false
	}
}

func trimEOL(b []byte) []byte {
	for len(b) > 0 && (b[len(b)-1] == '\n' || b[len(b)-1] == '\r') {
		b = b[:len(b)-1]
	}
	return b
}

// RawEvent wraps one line of CLI output as a core.EventRaw. A line that is a
// JSON value is kept byte for byte; anything else (plain text, a line cut at
// MaxLine) is recorded inside a small JSON object, because event data must
// be JSON.
func RawEvent(line []byte, truncated bool) core.Event {
	if !truncated && json.Valid(line) {
		return core.Event{Kind: core.EventRaw, Data: append(json.RawMessage(nil), line...)}
	}
	text := line
	const keep = 64 << 10
	cut := truncated
	if len(text) > keep {
		text, cut = text[:keep], true
		for len(text) > 0 && !utf8.Valid(text) {
			text = text[:len(text)-1]
		}
	}
	data := map[string]any{"text": string(text)}
	if cut {
		data["truncated"] = true
		data["bytes"] = len(line)
	}
	b, _ := json.Marshal(data)
	return core.Event{Kind: core.EventRaw, Data: b}
}

// StderrEvent records a line the CLI wrote to stderr.
func StderrEvent(line []byte) core.Event {
	const keep = 16 << 10
	if len(line) > keep {
		line = line[:keep]
	}
	b, _ := json.Marshal(map[string]string{"stderr": string(line)})
	return core.Event{Kind: core.EventRaw, Data: b}
}
