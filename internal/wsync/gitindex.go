package wsync

import (
	"bytes"
	"encoding/binary"
)

// parseGitIndex returns the paths a git index file (versions 2 to 4) lists,
// or ok=false when the bytes are not an index this parser fully understands.
//
// The file is written by the agent, so it is treated as untrusted data: every
// offset is bounds-checked, nothing in it is followed (a split index names a
// second file; that makes the index unusable here instead of being read), and
// the only thing the result is used for is to keep a file in the manifest
// that an ignore pattern would otherwise drop. Claiming a file is tracked
// gains the agent nothing it could not have by not ignoring the file.
//
// The index does not say whether object names are SHA-1 or SHA-256 (that is
// in the repository configuration, which is not read), so both widths are
// tried; only the right one makes entries, extensions and trailer line up.
func parseGitIndex(b []byte) (paths []string, ok bool) {
	for _, oidLen := range []int{20, 32} {
		if paths, ok := parseGitIndexWith(b, oidLen); ok {
			return paths, true
		}
	}
	return nil, false
}

func parseGitIndexWith(b []byte, oidLen int) ([]string, bool) {
	const header = 12
	if len(b) < header+oidLen || string(b[:4]) != "DIRC" {
		return nil, false
	}
	version := binary.BigEndian.Uint32(b[4:])
	count := int64(binary.BigEndian.Uint32(b[8:]))
	if version < 2 || version > 4 {
		return nil, false
	}
	end := len(b) - oidLen // the trailer is a checksum, not verified
	fixed := 40 + oidLen + 2
	if count*int64(fixed+2) > int64(end) {
		return nil, false
	}
	paths := make([]string, 0, count)
	pos := header
	prev := ""
	for range count {
		if pos+fixed > end {
			return nil, false
		}
		mode := binary.BigEndian.Uint32(b[pos+24:])
		flags := binary.BigEndian.Uint16(b[pos+40+oidLen:])
		p := pos + fixed
		if flags&0x4000 != 0 { // extended flags
			if version < 3 || p+2 > end {
				return nil, false
			}
			p += 2
		}
		var name string
		if version == 4 {
			// The path is the previous one minus its last strip bytes,
			// plus a NUL-terminated suffix.
			strip, n, ok := offsetVarint(b[p:end])
			if !ok || strip > uint64(len(prev)) {
				return nil, false
			}
			p += n
			k := bytes.IndexByte(b[p:end], 0)
			if k < 0 {
				return nil, false
			}
			name = prev[:len(prev)-int(strip)] + string(b[p:p+k])
			pos = p + k + 1
		} else {
			n := int(flags & 0xfff)
			if n == 0xfff {
				if n = bytes.IndexByte(b[p:end], 0); n < 0 {
					return nil, false
				}
			}
			if p+n >= end || b[p+n] != 0 {
				return nil, false
			}
			name = string(b[p : p+n])
			// Entries are NUL-padded to a multiple of eight bytes, with
			// at least one NUL.
			pos += (p - pos + n + 8) &^ 7
		}
		// Entries are sorted; several stages of one path are equal.
		if name == "" || name < prev {
			return nil, false
		}
		prev = name
		if mode>>12 == 0o04 || name[len(name)-1] == '/' {
			// A sparse-index directory entry: its files are not in the
			// working tree.
			continue
		}
		paths = append(paths, name)
	}
	for pos < end {
		if pos+8 > end {
			return nil, false
		}
		sig := string(b[pos : pos+4])
		size := int64(binary.BigEndian.Uint32(b[pos+4:]))
		if int64(pos)+8+size > int64(end) {
			return nil, false
		}
		if sig == "link" {
			// Split index: most entries live in a shared file next to
			// this one, so this list is incomplete in a way that cannot
			// be told from here.
			return nil, false
		}
		pos += 8 + int(size)
	}
	return paths, pos == end
}

// offsetVarint decodes the variable-width integer of index version 4 (the
// encoding of pack OFS_DELTA offsets).
func offsetVarint(b []byte) (v uint64, n int, ok bool) {
	for {
		if n >= len(b) || n >= 9 {
			return 0, 0, false
		}
		c := b[n]
		n++
		if n > 1 {
			v++
		}
		v = v<<7 | uint64(c&0x7f)
		if c&0x80 == 0 {
			return v, n, true
		}
	}
}
