//go:build !linux || (!amd64 && !arm64)

package tools

var bwrapGz, pastaGz []byte
