package probe

import (
	"runtime"

	"golang.org/x/sys/cpu"
)

// goCPUFlags lists instruction set extensions as detected by CPUID (x86) or
// the OS (arm64), named like Linux names them. It is the source on platforms
// without /proc/cpuinfo.
func goCPUFlags() []string {
	var out []string
	add := func(ok bool, name string) {
		if ok {
			out = append(out, name)
		}
	}
	switch runtime.GOARCH {
	case "amd64", "386":
		x := cpu.X86
		add(x.HasAES, "aes")
		add(x.HasADX, "adx")
		add(x.HasAVX, "avx")
		add(x.HasAVX2, "avx2")
		add(x.HasAVX512F, "avx512f")
		add(x.HasAVX512CD, "avx512cd")
		add(x.HasAVX512DQ, "avx512dq")
		add(x.HasAVX512BW, "avx512bw")
		add(x.HasAVX512VL, "avx512vl")
		add(x.HasAVX512IFMA, "avx512ifma")
		add(x.HasAVX512VBMI, "avx512vbmi")
		add(x.HasAVX512VBMI2, "avx512_vbmi2")
		add(x.HasAVX512VNNI, "avx512_vnni")
		add(x.HasAVX512BITALG, "avx512_bitalg")
		add(x.HasAVX512VPOPCNTDQ, "avx512_vpopcntdq")
		add(x.HasAVX512BF16, "avx512_bf16")
		add(x.HasAVX512GFNI, "gfni")
		add(x.HasAVX512VAES, "vaes")
		add(x.HasAVX512VPCLMULQDQ, "vpclmulqdq")
		add(x.HasAMXTile, "amx_tile")
		add(x.HasAMXInt8, "amx_int8")
		add(x.HasAMXBF16, "amx_bf16")
		add(x.HasBMI1, "bmi1")
		add(x.HasBMI2, "bmi2")
		add(x.HasCX16, "cx16")
		add(x.HasERMS, "erms")
		add(x.HasFMA, "fma")
		add(x.HasOSXSAVE, "osxsave")
		add(x.HasPCLMULQDQ, "pclmulqdq")
		add(x.HasPOPCNT, "popcnt")
		add(x.HasRDRAND, "rdrand")
		add(x.HasRDSEED, "rdseed")
		add(x.HasSSE2, "sse2")
		add(x.HasSSE3, "pni")
		add(x.HasSSSE3, "ssse3")
		add(x.HasSSE41, "sse4_1")
		add(x.HasSSE42, "sse4_2")
	case "arm64":
		a := cpu.ARM64
		// Advanced SIMD is mandatory on every arm64 system Go supports.
		out = append(out, "fp", "asimd", "neon")
		add(a.HasAES, "aes")
		add(a.HasPMULL, "pmull")
		add(a.HasSHA1, "sha1")
		add(a.HasSHA2, "sha2")
		add(a.HasSHA3, "sha3")
		add(a.HasSHA512, "sha512")
		add(a.HasCRC32, "crc32")
		add(a.HasATOMICS, "atomics")
		add(a.HasASIMDDP, "asimddp")
		add(a.HasSVE, "sve")
		add(a.HasSVE2, "sve2")
	}
	return out
}
