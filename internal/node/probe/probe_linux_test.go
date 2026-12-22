package probe

import (
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/proto"
)

func TestParseCPUInfo(t *testing.T) {
	x86 := `processor	: 0
vendor_id	: GenuineIntel
model name	: Intel(R) Xeon(R) Gold 6130 CPU @ 2.10GHz
cpu MHz		: 2100.000
physical id	: 0
core id		: 0
flags		: fpu vme avx avx2 avx512f

processor	: 1
vendor_id	: GenuineIntel
model name	: Intel(R) Xeon(R) Gold 6130 CPU @ 2.10GHz
cpu MHz		: 3700.000
physical id	: 0
core id		: 0
flags		: fpu vme avx avx2 avx512f

processor	: 2
physical id	: 1
core id		: 0

processor	: 3
physical id	: 1
core id		: 0
`
	var c proto.CPU
	parseCPUInfo(x86, &c)
	if c.Threads != 4 || c.Cores != 2 || c.Sockets != 2 || c.Vendor != "GenuineIntel" || !strings.Contains(c.Model, "6130") || len(c.Flags) != 5 || c.MaxMHz != 3700 {
		t.Fatalf("%+v", c)
	}
	arm := `processor	: 0
BogoMIPS	: 108.00
Features	: fp asimd evtstrm aes pmull sha1 sha2 crc32
CPU implementer	: 0x41
CPU part	: 0xd0b

processor	: 1
Features	: fp asimd evtstrm aes pmull sha1 sha2 crc32
CPU implementer	: 0x41
`
	c = proto.CPU{}
	parseCPUInfo(arm, &c)
	if c.Threads != 2 || c.Vendor != "ARM" || len(c.Flags) != 8 || c.Sockets != 0 {
		t.Fatalf("%+v", c)
	}
}

func TestMountinfo(t *testing.T) {
	s := `41 1 259:2 / / rw,relatime shared:1 - ext4 /dev/nvme0n1p2 rw
55 41 8:1 / /disk rw,relatime shared:160 - ext4 /dev/sda1 rw
56 41 0:40 / /mnt/with\040space rw - btrfs /dev/sdb1 rw
57 41 8:17 / /disk/nested rw - xfs /dev/sdb1 rw
`
	m := parseMountinfo(s)
	if len(m) != 4 || m[2].point != "/mnt/with space" || m[0].major != 259 || m[0].minor != 2 {
		t.Fatalf("%+v", m)
	}
	for path, want := range map[string]string{"/home/x": "/", "/disk": "/disk", "/disk/a/b": "/disk", "/disk/nested/x": "/disk/nested", "/diskette": "/", "/mnt/with space/x": "/mnt/with space"} {
		got, ok := mountFor(m, path)
		if !ok || got.point != want {
			t.Errorf("%s -> %s, want %s", path, got.point, want)
		}
	}
}

func TestLookupPCI(t *testing.T) {
	db := `# comment
1002  Advanced Micro Devices, Inc. [AMD/ATI]
	747e  Navi 32 [Radeon RX 7700 XT / 7800 XT]
		1da2 475d  PULSE RX 7800 XT
	7480  Navi 33
10de  NVIDIA Corporation
	2206  GA102 [GeForce RTX 3080]
	747e  Not this one
C 03  Display controller
	00  VGA compatible controller
`
	want := map[[2]uint32]string{{0x1002, 0x747e}: "", {0x10de, 0x2206}: "", {0x8086, 0x1}: ""}
	lookupPCI(strings.NewReader(db), want)
	if want[[2]uint32{0x1002, 0x747e}] != "Navi 32 [Radeon RX 7700 XT / 7800 XT]" || want[[2]uint32{0x10de, 0x2206}] != "GA102 [GeForce RTX 3080]" || want[[2]uint32{0x8086, 0x1}] != "" {
		t.Fatalf("%v", want)
	}
}
