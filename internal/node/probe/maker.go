package probe

import (
	"strings"

	"github.com/megakuul/galactus/internal/proto"
)

// What firmware says when whoever built the computer left the fields alone.
var saysNothing = map[string]bool{
	"": true, "none": true, "n/a": true, "unknown": true, "standard": true, "not specified": true, "not applicable": true, "invalid": true,
	"default string": true, "o.e.m.": true, "oem": true, "empty": true, "0": true, "xxxxxx": true,
	"system manufacturer": true, "system product name": true, "system name": true, "system version": true, "undefined": true,
}

func firmwareWord(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	l := strings.ToLower(s)
	if saysNothing[l] || strings.Contains(l, "to be filled") || strings.Contains(l, "o.e.m") {
		return ""
	}
	return s
}

// setComputer fills in who made the computer. One that somebody put together
// has no maker; then its mainboard says what it is.
func setComputer(c *proto.Capabilities, maker, model, family, boardMaker, board string) {
	maker, model, family = firmwareWord(maker), firmwareWord(model), firmwareWord(family)
	if maker == "" {
		maker, model, family = firmwareWord(boardMaker), firmwareWord(board), ""
	}
	if strings.EqualFold(maker, "LENOVO") && family != "" {
		model = family // its models are numbers ("20XW004EGE"), the family is the name
	}
	if maker == "" {
		model = ""
	}
	c.Maker, c.Model = maker, model
}
