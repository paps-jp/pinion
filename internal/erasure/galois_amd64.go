// SPDX-License-Identifier: MIT OR Apache-2.0

//go:build !purego

package erasure

// The AVX2 kernels (galois_amd64.s). Each takes len(in) bytes, a multiple of
// simdBlock; out has at least as many.

//go:noescape
func mulAddAVX2(tbl *[32]byte, in, out []byte)

//go:noescape
func mulSetAVX2(tbl *[32]byte, in, out []byte)

//go:noescape
func xorAVX2(in, out []byte)

func cpuid(eaxArg, ecxArg uint32) (eax, ebx, ecx, edx uint32)

func xgetbv() (eax, edx uint32)

// useSIMD says whether the kernels run (a variable for tests).
var useSIMD = hasAVX2()

// hasAVX2 reports whether the CPU has AVX2 and the operating system saves
// the YMM registers.
func hasAVX2() bool {
	if top, _, _, _ := cpuid(0, 0); top < 7 {
		return false
	}
	const (
		osxsave = 1 << 27
		avx     = 1 << 28
	)
	if _, _, ecx, _ := cpuid(1, 0); ecx&osxsave == 0 || ecx&avx == 0 {
		return false
	}
	if xcr0, _ := xgetbv(); xcr0&6 != 6 { // XMM and YMM state
		return false
	}
	_, ebx, _, _ := cpuid(7, 0)
	return ebx&(1<<5) != 0
}

func mulAddSIMD(tbl *[32]byte, in, out []byte) { mulAddAVX2(tbl, in, out) }
func mulSetSIMD(tbl *[32]byte, in, out []byte) { mulSetAVX2(tbl, in, out) }
func xorSIMD(in, out []byte)                   { xorAVX2(in, out) }
