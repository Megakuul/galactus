package tools

import _ "embed"

var (
	//go:embed bwrap-amd64.gz
	bwrapGz []byte
	//go:embed pasta-amd64.gz
	pastaGz []byte
)
