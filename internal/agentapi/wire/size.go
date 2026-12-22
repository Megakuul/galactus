package wire

import (
	"fmt"
	"strconv"
	"strings"
)

// FormatBytes renders binary sizes compactly: 512M, 7.5G, 64G.
func FormatBytes(b uint64) string {
	units := []string{"B", "K", "M", "G", "T", "P"}
	v := float64(b)
	i := 0
	for v >= 1024 && i < len(units)-1 {
		v /= 1024
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%dB", b)
	}
	if v < 10 {
		return strings.TrimSuffix(fmt.Sprintf("%.1f", v), ".0") + units[i]
	}
	return fmt.Sprintf("%.0f%s", v, units[i])
}

// ParseBytes accepts sizes like 8G, 512M, 1.5GiB, 16gb or a plain byte count.
// Units are binary (G = 2^30) because that is how memory and VRAM are sold
// and reported. The number is plain decimal: no sign, exponent, hex float,
// "inf" or "NaN", and the size must fit in 64 bits.
func ParseBytes(s string) (uint64, error) {
	t := strings.ToUpper(strings.TrimSpace(s))
	t = strings.TrimSuffix(t, "B")
	t = strings.TrimSuffix(t, "I")
	mult := uint64(1)
	if n := len(t); n > 0 {
		switch t[n-1] {
		case 'K':
			mult = 1 << 10
		case 'M':
			mult = 1 << 20
		case 'G':
			mult = 1 << 30
		case 'T':
			mult = 1 << 40
		case 'P': // FormatBytes prints it
			mult = 1 << 50
		}
		if mult > 1 {
			t = t[:n-1]
		}
	}
	v, err := strconv.ParseFloat(t, 64)
	// 1<<64 as a float: converting anything from there on to uint64 gives
	// whatever the CPU makes of it.
	if err != nil || strings.Trim(t, "0123456789.") != "" || v*float64(mult) >= 1<<64 {
		return 0, fmt.Errorf("invalid size %q (examples: 512M, 8G, 1.5T)", s)
	}
	return uint64(v * float64(mult)), nil
}
