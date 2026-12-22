package wire

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"strconv"
	"strings"
	"testing"
)

// countingReader reports how much of the input a decoder consumed.
type countingReader struct {
	r io.Reader
	n int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

func FuzzReadFrame(f *testing.F) {
	var b bytes.Buffer
	WriteFrame(&b, FrameStdout, []byte("hello\n"))
	WriteFrame(&b, FrameExit, []byte(`{"code":0}`))
	f.Add(b.Bytes())
	f.Add([]byte{})
	f.Add([]byte{'o'})
	f.Add([]byte{'o', 0, 0, 0, 5, 'a'})
	f.Add([]byte{'o', 0xff, 0xff, 0xff, 0xff})
	f.Add([]byte{'o', 0, 0x10, 0, 0})
	f.Add([]byte{'o', 0, 0x10, 0, 1})
	f.Add([]byte{'I', 0, 0, 0, 0, 'c', 0, 0, 0, 0})
	f.Fuzz(func(t *testing.T, data []byte) {
		cr := &countingReader{r: bytes.NewReader(data)}
		off := 0
		for {
			typ, p, err := ReadFrame(cr)
			if err != nil {
				if errors.Is(err, io.EOF) && off != len(data) {
					t.Fatalf("clean EOF reported in the middle of a frame at %d/%d", off, len(data))
				}
				if !errors.Is(err, io.EOF) && off == len(data) {
					t.Fatalf("error %v at a clean frame boundary at the end", err)
				}
				return
			}
			if len(p) > MaxFrame {
				t.Fatalf("payload of %d bytes", len(p))
			}
			// The frame is exactly header + payload of what was read.
			if data[off] != typ || int(binary.BigEndian.Uint32(data[off+1:off+5])) != len(p) || !bytes.Equal(data[off+5:off+5+len(p)], p) {
				t.Fatalf("frame at %d decoded wrongly", off)
			}
			off += 5 + len(p)
			if cr.n != off {
				t.Fatalf("decoder consumed %d bytes, frames account for %d", cr.n, off)
			}
			// Re-encoding gives back the same bytes.
			var w bytes.Buffer
			if err := WriteFrame(&w, typ, p); err != nil || !bytes.Equal(w.Bytes(), data[off-5-len(p):off]) {
				t.Fatalf("re-encoding differs: %v", err)
			}
		}
	})
}

func FuzzFrameRoundTrip(f *testing.F) {
	f.Add(byte('o'), []byte("x"), 1)
	f.Add(byte('E'), []byte{}, 0)
	f.Add(byte(0), []byte{0, 0, 0, 0, 0}, 3)
	f.Fuzz(func(t *testing.T, typ byte, payload []byte, copies int) {
		copies = 1 + abs(copies)%4
		var w bytes.Buffer
		for range copies {
			if err := WriteFrame(&w, typ, payload); err != nil {
				t.Fatal(err)
			}
		}
		for range copies {
			gt, gp, err := ReadFrame(&w)
			if err != nil || gt != typ || !bytes.Equal(gp, payload) {
				t.Fatalf("round trip: %v %q %q", err, gt, gp)
			}
		}
		if _, _, err := ReadFrame(&w); err != io.EOF {
			t.Fatalf("after the last frame: %v, want io.EOF", err)
		}
	})
}

func abs(n int) int {
	if n < 0 {
		if n == math.MinInt {
			return 0
		}
		return -n
	}
	return n
}

func TestWriteFrameLimitProp(t *testing.T) {
	var w bytes.Buffer
	if err := WriteFrame(&w, 'o', make([]byte, MaxFrame)); err != nil {
		t.Fatalf("a frame of exactly MaxFrame: %v", err)
	}
	if err := WriteFrame(&w, 'o', make([]byte, MaxFrame+1)); err == nil {
		t.Fatal("WriteFrame accepted MaxFrame+1")
	}
	// A header that announces MaxFrame+1 is refused before allocating.
	if _, _, err := ReadFrame(bytes.NewReader([]byte{'o', 0, 0x10, 0, 1})); err == nil || errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("oversized header: %v", err)
	}
}

// parseRef is ParseBytes's documented grammar, computed exactly: a
// non-negative decimal number, an optional K/M/G/T, optional "i" and "B".
func FuzzParseBytes(f *testing.F) {
	for _, s := range []string{"16G", "512M", "1.5GiB", "16gb", "0", "1024", " 8G ", "-1G", "-0", "1e3", "1e30", "18446744073709551615",
		"18446744073709551616", "16777216T", "NaN", "inf", "+Inf", "0x10", "0x1p4", "١٦G", "１６G", "16 G", "G", "B", "iB", "5i", "1_0", ".5K", "1.", "16E"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		v, err := ParseBytes(s)
		if err != nil {
			return
		}
		// Non-numbers, hex floats and overflow are accepted today; that is
		// TestFindingParseBytesOverflowAndNonNumbers. Everything else must
		// be a decimal number times a binary unit.
		up := strings.ToUpper(strings.TrimSpace(s))
		if strings.Contains(up, "NAN") || strings.Contains(up, "INF") || strings.Contains(up, "X") || v >= 1<<63 {
			return
		}
		num := strings.TrimSuffix(strings.TrimSuffix(up, "B"), "I")
		mult := 1.0
		if n := len(num); n > 0 {
			if i := strings.IndexByte("KMGT", num[n-1]); i >= 0 {
				mult = math.Pow(1024, float64(i+1))
				num = num[:n-1]
			}
		}
		for _, c := range num {
			if !(c >= '0' && c <= '9' || c == '.' || c == 'E' || c == '+' || c == '-' || c == '_') {
				t.Fatalf("ParseBytes(%q) = %d accepted %q", s, v, c)
			}
		}
		if strings.HasPrefix(num, "-") && v != 0 {
			t.Fatalf("ParseBytes(%q) = %d for a negative size", s, v)
		}
		fv, _ := strconv.ParseFloat(num, 64)
		if want := fv * mult; math.Abs(float64(v)-want) > 1+want*1e-12 {
			t.Fatalf("ParseBytes(%q) = %d, want about %.0f", s, v, want)
		}
	})
}

// Finding: ParseBytes converts the parsed float to uint64 without a range
// check and accepts what strconv.ParseFloat accepts, so "inf", "NaN" and
// sizes beyond 2^64 are taken as 2^63 (amd64's result of an out-of-range
// conversion; it differs on other architectures), and hex floats like
// "0x1p4" parse as sizes.
func TestFindingParseBytesOverflowAndNonNumbers(t *testing.T) {
	for _, s := range []string{"inf", "NaN", "1e30", "16777216T", "0x1p4G"} {
		if v, err := ParseBytes(s); err == nil {
			t.Errorf("ParseBytes(%q) = %d, want an error", s, v)
		}
	}
}

// FormatBytes output parses back to within the rounding it applies.
func FuzzFormatBytesRoundTrip(f *testing.F) {
	for _, v := range []uint64{0, 1, 1023, 1024, 1536, 10 << 30, 1<<63 - 1, math.MaxUint64} {
		f.Add(v)
	}
	f.Fuzz(func(t *testing.T, v uint64) {
		s := FormatBytes(v)
		got, err := ParseBytes(s)
		if strings.HasSuffix(s, "P") {
			// P is printed but not parsed: TestFindingFormatBytesPetabytesDoNotParse.
			return
		}
		if err != nil {
			t.Fatalf("FormatBytes(%d) = %q does not parse: %v", v, s, err)
		}
		lo, hi := float64(v)*0.94, float64(v)*1.06
		if float64(got) < lo-1 || float64(got) > hi+1 {
			t.Fatalf("FormatBytes(%d) = %q parses back as %d", v, s, got)
		}
	})
}

// Finding: FormatBytes prints sizes of 1024T and more with the unit P, which
// ParseBytes rejects, so a size the CLI printed cannot be passed back to it.
func TestFindingFormatBytesPetabytesDoNotParse(t *testing.T) {
	s := FormatBytes(1 << 50)
	if _, err := ParseBytes(s); err != nil {
		t.Fatalf("FormatBytes(1<<50) = %q does not parse: %v", s, err)
	}
}
