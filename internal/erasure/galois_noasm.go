// SPDX-License-Identifier: MIT OR Apache-2.0

//go:build !amd64 || purego

package erasure

// No SIMD kernels: the table code does everything.
var useSIMD = false

func mulAddSIMD(tbl *[32]byte, in, out []byte) { panic("erasure: no SIMD kernels") }
func mulSetSIMD(tbl *[32]byte, in, out []byte) { panic("erasure: no SIMD kernels") }
func xorSIMD(in, out []byte)                   { panic("erasure: no SIMD kernels") }
