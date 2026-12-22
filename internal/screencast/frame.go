package screencast

import (
	"encoding/binary"
	"errors"
	"time"
)

// The video WebSocket carries one binary message per unit:
//
//	offset  size  field
//	0       1     kind: 1 decoder configuration, 2 key frame, 3 delta frame
//	1       1     version of this layout (1)
//	2       2     reserved, zero
//	4       4     sequence number, big endian; a gap means frames were dropped
//	8       8     capture time, Unix microseconds, big endian
//	16      2     width of the picture
//	18      2     height of the picture
//	20      -     payload
//
// The payload of a configuration is the AVCDecoderConfigurationRecord
// ("avcC"), which is what WebCodecs takes as `description`; the payload of
// a frame is one access unit with length-prefixed NAL units (AVCC), which
// is what WebCodecs takes as a chunk. A viewer starts decoding at a key
// frame and, after a gap, waits for the next one.
const (
	frameConfig byte = 1
	frameKey    byte = 2
	frameDelta  byte = 3

	frameVersion   = 1
	frameHeaderLen = 20
)

// videoFrame is one message of the video WebSocket.
type videoFrame struct {
	Kind          byte
	Seq           uint32
	Captured      time.Time
	Width, Height int
	Payload       []byte
}

func (f videoFrame) marshal() []byte {
	b := make([]byte, frameHeaderLen, frameHeaderLen+len(f.Payload))
	b[0] = f.Kind
	b[1] = frameVersion
	binary.BigEndian.PutUint32(b[4:], f.Seq)
	if !f.Captured.IsZero() {
		binary.BigEndian.PutUint64(b[8:], uint64(f.Captured.UnixMicro()))
	}
	binary.BigEndian.PutUint16(b[16:], uint16(f.Width))
	binary.BigEndian.PutUint16(b[18:], uint16(f.Height))
	return append(b, f.Payload...)
}

func unmarshalVideoFrame(b []byte) (videoFrame, error) {
	if len(b) < frameHeaderLen {
		return videoFrame{}, errors.New("video frame: shorter than its header")
	}
	if b[1] != frameVersion {
		return videoFrame{}, errors.New("video frame: unknown version")
	}
	if b[0] < frameConfig || b[0] > frameDelta {
		return videoFrame{}, errors.New("video frame: unknown kind")
	}
	f := videoFrame{
		Kind:    b[0],
		Seq:     binary.BigEndian.Uint32(b[4:]),
		Width:   int(binary.BigEndian.Uint16(b[16:])),
		Height:  int(binary.BigEndian.Uint16(b[18:])),
		Payload: b[frameHeaderLen:],
	}
	if us := binary.BigEndian.Uint64(b[8:]); us != 0 {
		f.Captured = time.UnixMicro(int64(us))
	}
	return f, nil
}
