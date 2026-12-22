package main

import (
	le "encoding/binary"
	"errors"
)

// guiProgram marks a console program as one without a console, in place.
// Windows opens a console window for every console program it starts at
// logon; the helper itself has to stay one, for its commands.
func guiProgram(pe []byte) error {
	const subsystemGUI, subsystemConsole = 2, 3
	bad := errors.New("not a Windows console program")
	if len(pe) < 0x40 || string(pe[:2]) != "MZ" {
		return bad
	}
	head := int(le.LittleEndian.Uint32(pe[0x3c:]))
	field := head + 4 + 20 + 68 // signature, file header, offset in the optional header
	if head < 0 || field+2 > len(pe) || string(pe[head:head+4]) != "PE\x00\x00" || le.LittleEndian.Uint16(pe[field:]) != subsystemConsole {
		return bad
	}
	le.LittleEndian.PutUint16(pe[field:], subsystemGUI)
	return nil
}
