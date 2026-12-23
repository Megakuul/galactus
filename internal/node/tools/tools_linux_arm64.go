package tools

import _ "embed"

var (
	//go:embed bwrap-arm64.gz
	bwrapGz []byte
	//go:embed pasta-arm64.gz
	pastaGz []byte
)
