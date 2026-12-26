package probe

import (
	"testing"

	"github.com/megakuul/galactus/internal/proto"
)

func TestSetComputer(t *testing.T) {
	for _, tc := range [][7]string{ // maker, model, family, board maker, board: maker, model
		{"HP", "ProLiant ML350p  Gen8", "ProLiant", "", "", "HP", "ProLiant ML350p Gen8"},
		{"LENOVO", "20XW004EGE", "ThinkPad X1 Carbon Gen 9", "LENOVO", "20XW004EGE", "LENOVO", "ThinkPad X1 Carbon Gen 9"},
		{"To Be Filled By O.E.M.", "To Be Filled By O.E.M.", "", "ASRock", "X570 Taichi", "ASRock", "X570 Taichi"},
		{"System manufacturer", "System Product Name", "SKU", "ASUSTeK COMPUTER INC.", "PRIME X570-P", "ASUSTeK COMPUTER INC.", "PRIME X570-P"},
		{"AiStone", "X5KK4NAG", "STX\\KRK", "AiStone", "X5KK4NAG", "AiStone", "X5KK4NAG"},
		{"Default string", "Default string", "", "Default string", "Default string", "", ""},
		{"", "", "", "", "", "", ""},
		{"Gigabyte Technology Co., Ltd.", "Default string", "", "", "", "Gigabyte Technology Co., Ltd.", ""},
	} {
		var c proto.Capabilities
		setComputer(&c, tc[0], tc[1], tc[2], tc[3], tc[4])
		if c.Maker != tc[5] || c.Model != tc[6] {
			t.Errorf("%q: %q %q", tc, c.Maker, c.Model)
		}
	}
}
