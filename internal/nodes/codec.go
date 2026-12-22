package nodes

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"strconv"

	"github.com/megakuul/galactus/internal/proto"
)

// Encoding and decoding of envelopes.
//
// The wire format is proto's: one JSON Envelope per text frame, []byte as
// base64. encoding/json alone handles a frame correctly but slowly: it scans
// the payload once to validate the envelope, copies it into a RawMessage and
// scans it again to decode, and on the way out it marshals the payload and
// then re-scans it to embed it. For job output and tunnel data, which are
// megabytes of base64, that scanning was the largest single cost of the hub.
//
// So the messages that carry bulk data are written directly, and read
// directly when they arrive in exactly the form encoding/json (and this
// file) writes them. Anything else, including every frame that deviates from
// that form in the slightest (other field order, whitespace, escapes, null),
// goes through encoding/json as before. The fast paths accept a strict
// subset of what the general path accepts and produce the same values, so
// they change nothing about the protocol.

// plainString reports whether s can be put between JSON quotes as it is, and
// is written like that by encoding/json too (which escapes <, > and &).
func plainString(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 || c > 0x7e || c == '"' || c == '\\' || c == '<' || c == '>' || c == '&' {
			return false
		}
	}
	return true
}

func encodeEnvelopeJSON(t proto.MsgType, id string, payload any) ([]byte, error) {
	env := proto.Envelope{Type: t, ID: id}
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		env.Payload = raw
	}
	return json.Marshal(env)
}

func appendHead(dst []byte, t proto.MsgType, id string) []byte {
	dst = append(dst, `{"type":"`...)
	dst = append(dst, t...)
	dst = append(dst, '"')
	if id != "" {
		dst = append(dst, `,"id":"`...)
		dst = append(dst, id...)
		dst = append(dst, '"')
	}
	return dst
}

// appendBytes appends b the way encoding/json writes a []byte.
func appendBytes(dst, b []byte) []byte {
	if b == nil {
		return append(dst, "null"...)
	}
	dst = append(dst, '"')
	dst = base64.StdEncoding.AppendEncode(dst, b)
	return append(dst, '"')
}

func encodeEnvelope(t proto.MsgType, id string, payload any) ([]byte, error) {
	if !plainString(string(t)) || !plainString(id) {
		return encodeEnvelopeJSON(t, id, payload)
	}
	head := len(t) + len(id) + 64
	switch p := payload.(type) {
	case nil:
		return append(appendHead(make([]byte, 0, head), t, id), '}'), nil
	case proto.TunnelData:
		dst := appendHead(make([]byte, 0, head+base64.StdEncoding.EncodedLen(len(p.Data))), t, id)
		dst = append(dst, `,"payload":{"data":`...)
		dst = appendBytes(dst, p.Data)
		return append(dst, "}}"...), nil
	case proto.JobOutput:
		if !plainString(p.Stream) {
			break
		}
		dst := appendHead(make([]byte, 0, head+len(p.Stream)+base64.StdEncoding.EncodedLen(len(p.Data))), t, id)
		dst = append(dst, `,"payload":{"stream":"`...)
		dst = append(dst, p.Stream...)
		dst = append(dst, `","seq":`...)
		dst = strconv.AppendUint(dst, p.Seq, 10)
		dst = append(dst, `,"data":`...)
		dst = appendBytes(dst, p.Data)
		return append(dst, "}}"...), nil
	case proto.JobInput:
		dst := appendHead(make([]byte, 0, head+base64.StdEncoding.EncodedLen(len(p.Data))), t, id)
		dst = append(dst, `,"payload":{"data":`...)
		dst = appendBytes(dst, p.Data)
		if p.EOF {
			dst = append(dst, `,"eof":true`...)
		}
		return append(dst, "}}"...), nil
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	dst := appendHead(make([]byte, 0, head+len(raw)), t, id)
	dst = append(dst, `,"payload":`...)
	dst = append(dst, raw...)
	return append(dst, '}'), nil
}

var (
	outputPrefix = []byte(`{"type":"job.output","id":"`)
	tunnelPrefix = []byte(`{"type":"tunnel.data","id":"`)
	streamKey    = []byte(`,"payload":{"stream":"`)
	seqKey       = []byte(`","seq":`)
	dataKey      = []byte(`,"data":"`)
	tunnelKey    = []byte(`,"payload":{"data":"`)
	frameEnd     = []byte(`"}}`)
)

// cutID reads an ID up to its closing quote. Only IDs made of the characters
// this package's own IDs consist of are taken.
func cutID(b []byte) (id string, rest []byte, ok bool) {
	end := bytes.IndexByte(b[:min(len(b), 66)], '"')
	if end <= 0 || !validJobID(string(b[:end])) {
		return "", nil, false
	}
	return string(b[:end]), b[end+1:], true
}

// cutData decodes a base64 string that runs to the end of the frame. The
// result is a new slice.
func cutData(b []byte) ([]byte, bool) {
	if !bytes.HasSuffix(b, frameEnd) {
		return nil, false
	}
	b = b[:len(b)-len(frameEnd)]
	if len(b)%4 != 0 {
		return nil, false
	}
	if len(b) == 0 {
		return []byte{}, true
	}
	want := len(b) / 4 * 3
	if b[len(b)-1] == '=' {
		want--
		if b[len(b)-2] == '=' {
			want--
		}
	}
	// Exactly the decoded size: one byte more would put a 32 KiB chunk
	// into the next allocation size class, a quarter larger.
	dst := make([]byte, want)
	n, err := base64.StdEncoding.Decode(dst, b)
	// The length check rejects input with line breaks, which the decoder
	// skips but which are not valid inside a JSON string.
	if err != nil || n != want {
		return nil, false
	}
	return dst[:n], true
}

// parseOutputFrame recognises a job.output frame in its usual form. ok is
// false for everything else, which only means: use the general decoder.
func parseOutputFrame(b []byte) (id string, o proto.JobOutput, ok bool) {
	if !bytes.HasPrefix(b, outputPrefix) {
		return "", o, false
	}
	id, b, ok = cutID(b[len(outputPrefix):])
	if !ok || !bytes.HasPrefix(b, streamKey) {
		return "", o, false
	}
	b = b[len(streamKey):]
	switch {
	case bytes.HasPrefix(b, []byte("stdout")):
		o.Stream = "stdout"
	case bytes.HasPrefix(b, []byte("stderr")):
		o.Stream = "stderr"
	default:
		return "", o, false
	}
	b = b[len("stdout"):]
	if !bytes.HasPrefix(b, seqKey) {
		return "", o, false
	}
	b = b[len(seqKey):]
	digits := 0
	for digits < len(b) && b[digits] >= '0' && b[digits] <= '9' {
		digits++
	}
	// At most 19 digits cannot overflow; a leading zero is not JSON.
	if digits == 0 || digits > 19 || (digits > 1 && b[0] == '0') {
		return "", o, false
	}
	for _, c := range b[:digits] {
		o.Seq = o.Seq*10 + uint64(c-'0')
	}
	b = b[digits:]
	if !bytes.HasPrefix(b, dataKey) {
		return "", o, false
	}
	o.Data, ok = cutData(b[len(dataKey):])
	return id, o, ok
}

// parseTunnelFrame is parseOutputFrame for tunnel.data.
func parseTunnelFrame(b []byte) (id string, data []byte, ok bool) {
	if !bytes.HasPrefix(b, tunnelPrefix) {
		return "", nil, false
	}
	id, b, ok = cutID(b[len(tunnelPrefix):])
	if !ok || !bytes.HasPrefix(b, tunnelKey) {
		return "", nil, false
	}
	data, ok = cutData(b[len(tunnelKey):])
	return id, data, ok
}
