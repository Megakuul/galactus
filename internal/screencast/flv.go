package screencast

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
)

// The encoder process writes FLV. Of the containers ffmpeg can write to a
// pipe it is the one that hands out every frame the moment it is encoded,
// with its length in front: a raw H.264 stream only shows that a frame is
// complete when the next one starts, and fragmented MP4 holds each frame
// back until the next arrives. Both would add a frame of latency, and on a
// screen that only changes now and then the last change would not be shown
// at all.

// flvUnit is one thing of interest read from the stream.
type flvUnit struct {
	// Config is an AVCDecoderConfigurationRecord; Frame an access unit.
	Config []byte
	Frame  []byte
	Key    bool
	// Width and Height are set once, from the stream's metadata.
	Width, Height int
}

type flvReader struct {
	r   *bufio.Reader
	buf []byte
}

const flvMaxTag = 64 << 20

func newFLVReader(r io.Reader) *flvReader {
	return &flvReader{r: bufio.NewReaderSize(r, 256<<10)}
}

// next returns the next unit. The slices are only valid until the
// following call.
func (f *flvReader) next() (flvUnit, error) {
	if f.buf == nil {
		var head [9]byte
		if _, err := io.ReadFull(f.r, head[:]); err != nil {
			return flvUnit{}, err
		}
		if string(head[:3]) != "FLV" {
			return flvUnit{}, errors.New("encoder output is not FLV")
		}
		if off := binary.BigEndian.Uint32(head[5:]); off > 9 {
			if _, err := f.r.Discard(int(off) - 9); err != nil {
				return flvUnit{}, err
			}
		}
		f.buf = make([]byte, 0, 256<<10)
	}
	for {
		// PreviousTagSize, then the tag header.
		var head [4 + 11]byte
		if _, err := io.ReadFull(f.r, head[:]); err != nil {
			return flvUnit{}, err
		}
		kind := head[4] & 0x1f
		size := int(head[5])<<16 | int(head[6])<<8 | int(head[7])
		if size > flvMaxTag {
			return flvUnit{}, fmt.Errorf("encoder output: tag of %d bytes", size)
		}
		if cap(f.buf) < size {
			f.buf = make([]byte, size)
		}
		body := f.buf[:size]
		if _, err := io.ReadFull(f.r, body); err != nil {
			return flvUnit{}, err
		}
		switch kind {
		case 18: // script data: onMetaData
			w, h := flvMetaNumber(body, "width"), flvMetaNumber(body, "height")
			if w > 0 && h > 0 {
				return flvUnit{Width: w, Height: h}, nil
			}
		case 9: // video
			// FrameType/CodecID, AVCPacketType, 3 bytes composition time.
			if size < 5 || body[0]&0x0f != 7 {
				continue
			}
			switch body[1] {
			case 0:
				return flvUnit{Config: body[5:]}, nil
			case 1:
				if size == 5 {
					continue
				}
				return flvUnit{Frame: body[5:], Key: body[0]>>4 == 1}, nil
			}
		}
	}
}

// flvMetaNumber finds a numeric property in an AMF0 object: the name with
// its 16 bit length in front, the number marker, a big endian double.
func flvMetaNumber(body []byte, name string) int {
	key := append([]byte{byte(len(name) >> 8), byte(len(name))}, name...)
	key = append(key, 0)
	i := bytes.Index(body, key)
	if i < 0 || len(body) < i+len(key)+8 {
		return 0
	}
	v := math.Float64frombits(binary.BigEndian.Uint64(body[i+len(key):]))
	if !(v > 0 && v < 1<<16) {
		return 0
	}
	return int(v)
}

// avcCodecString is the WebCodecs codec name for a configuration record.
func avcCodecString(avcC []byte) string {
	if len(avcC) < 4 {
		return ""
	}
	return fmt.Sprintf("avc1.%02x%02x%02x", avcC[1], avcC[2], avcC[3])
}

// jpegSplitter cuts a stream of concatenated JPEG images (ffmpeg's
// image2pipe) into images. Inside a JPEG, 0xFF in the data is always
// followed by 0x00 or a restart marker, so the end marker is unambiguous.
type jpegSplitter struct {
	r   *bufio.Reader
	buf []byte
}

func newJPEGSplitter(r io.Reader) *jpegSplitter {
	return &jpegSplitter{r: bufio.NewReaderSize(r, 256<<10)}
}

// next returns the next image; the slice is valid until the following call.
func (s *jpegSplitter) next() ([]byte, error) {
	s.buf = s.buf[:0]
	// Find the start marker.
	prev := byte(0)
	for {
		b, err := s.r.ReadByte()
		if err != nil {
			return nil, err
		}
		if prev == 0xff && b == 0xd8 {
			break
		}
		prev = b
	}
	s.buf = append(s.buf, 0xff, 0xd8)
	for {
		chunk, err := s.r.ReadSlice(0xff)
		s.buf = append(s.buf, chunk...)
		if err == bufio.ErrBufferFull {
			continue
		}
		if err != nil {
			return nil, err
		}
		b, err := s.r.ReadByte()
		if err != nil {
			return nil, err
		}
		if b == 0xff {
			// A fill byte: the marker, if any, follows it.
			_ = s.r.UnreadByte()
			continue
		}
		s.buf = append(s.buf, b)
		if b == 0xd9 {
			return s.buf, nil
		}
		if len(s.buf) > flvMaxTag {
			return nil, errors.New("encoder output: JPEG image too large")
		}
	}
}
