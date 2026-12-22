package wire

import (
	"bytes"
	"io"
	"testing"
)

func TestSizes(t *testing.T) {
	for in, want := range map[string]uint64{"8G": 8 << 30, "512M": 512 << 20, "1.5GiB": 3 << 29, "16gb": 16 << 30, "4096": 4096, "2T": 2 << 40} {
		got, err := ParseBytes(in)
		if err != nil || got != want {
			t.Errorf("ParseBytes(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "lots", "-1G", "G"} {
		if _, err := ParseBytes(bad); err == nil {
			t.Errorf("ParseBytes(%q) accepted", bad)
		}
	}
	for in, want := range map[uint64]string{512: "512B", 512 << 20: "512M", 15 << 29: "7.5G", 64 << 30: "64G", 8 << 30: "8G"} {
		if got := FormatBytes(in); got != want {
			t.Errorf("FormatBytes(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestFrames(t *testing.T) {
	var b bytes.Buffer
	WriteFrame(&b, FrameStdout, []byte("hi"))
	WriteFrame(&b, FrameStdinEOF, nil)
	if err := WriteFrame(&b, FrameStdout, make([]byte, MaxFrame+1)); err == nil {
		t.Fatal("oversized frame accepted")
	}
	typ, p, err := ReadFrame(&b)
	if err != nil || typ != FrameStdout || string(p) != "hi" {
		t.Fatalf("%c %q %v", typ, p, err)
	}
	typ, p, err = ReadFrame(&b)
	if err != nil || typ != FrameStdinEOF || len(p) != 0 {
		t.Fatalf("%c %q %v", typ, p, err)
	}
	if _, _, err := ReadFrame(&b); err != io.EOF {
		t.Fatalf("clean end: %v", err)
	}
	if _, _, err := ReadFrame(bytes.NewReader([]byte{'o', 0, 0, 0, 5, 'a'})); err != io.ErrUnexpectedEOF {
		t.Fatalf("truncated: %v", err)
	}
}
