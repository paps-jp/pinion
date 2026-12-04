// SPDX-License-Identifier: MIT OR Apache-2.0

//go:build !purego

#include "textflag.h"

// Multiplication by a constant c in GF(2^8), 64 bytes per round: tbl holds
// c times each low nibble (16 bytes) and c times each high nibble (16
// bytes); VPSHUFB looks both up for 32 bytes at once and their XOR is the
// product.

// func mulAddAVX2(tbl *[32]byte, in, out []byte)
TEXT ·mulAddAVX2(SB), NOSPLIT, $0-56
	MOVQ tbl+0(FP), AX
	MOVQ in_base+8(FP), SI
	MOVQ in_len+16(FP), CX
	MOVQ out_base+32(FP), DI
	SHRQ $6, CX
	JZ   addDone
	VBROADCASTI128 (AX), Y6   // c * low nibble
	VBROADCASTI128 16(AX), Y7 // c * high nibble
	MOVQ $15, BX
	MOVQ BX, X8
	VPBROADCASTB X8, Y8       // 0x0f in every byte

addLoop:
	VMOVDQU (SI), Y0
	VMOVDQU 32(SI), Y1
	VPSRLQ  $4, Y0, Y2
	VPSRLQ  $4, Y1, Y3
	VPAND   Y8, Y0, Y0
	VPAND   Y8, Y1, Y1
	VPAND   Y8, Y2, Y2
	VPAND   Y8, Y3, Y3
	VPSHUFB Y0, Y6, Y0
	VPSHUFB Y1, Y6, Y1
	VPSHUFB Y2, Y7, Y2
	VPSHUFB Y3, Y7, Y3
	VPXOR   Y2, Y0, Y0
	VPXOR   Y3, Y1, Y1
	VPXOR   (DI), Y0, Y0
	VPXOR   32(DI), Y1, Y1
	VMOVDQU Y0, (DI)
	VMOVDQU Y1, 32(DI)
	ADDQ    $64, SI
	ADDQ    $64, DI
	DECQ    CX
	JNZ     addLoop
	VZEROUPPER

addDone:
	RET

// func mulSetAVX2(tbl *[32]byte, in, out []byte)
TEXT ·mulSetAVX2(SB), NOSPLIT, $0-56
	MOVQ tbl+0(FP), AX
	MOVQ in_base+8(FP), SI
	MOVQ in_len+16(FP), CX
	MOVQ out_base+32(FP), DI
	SHRQ $6, CX
	JZ   setDone
	VBROADCASTI128 (AX), Y6
	VBROADCASTI128 16(AX), Y7
	MOVQ $15, BX
	MOVQ BX, X8
	VPBROADCASTB X8, Y8

setLoop:
	VMOVDQU (SI), Y0
	VMOVDQU 32(SI), Y1
	VPSRLQ  $4, Y0, Y2
	VPSRLQ  $4, Y1, Y3
	VPAND   Y8, Y0, Y0
	VPAND   Y8, Y1, Y1
	VPAND   Y8, Y2, Y2
	VPAND   Y8, Y3, Y3
	VPSHUFB Y0, Y6, Y0
	VPSHUFB Y1, Y6, Y1
	VPSHUFB Y2, Y7, Y2
	VPSHUFB Y3, Y7, Y3
	VPXOR   Y2, Y0, Y0
	VPXOR   Y3, Y1, Y1
	VMOVDQU Y0, (DI)
	VMOVDQU Y1, 32(DI)
	ADDQ    $64, SI
	ADDQ    $64, DI
	DECQ    CX
	JNZ     setLoop
	VZEROUPPER

setDone:
	RET

// func xorAVX2(in, out []byte)
TEXT ·xorAVX2(SB), NOSPLIT, $0-48
	MOVQ in_base+0(FP), SI
	MOVQ in_len+8(FP), CX
	MOVQ out_base+24(FP), DI
	SHRQ $6, CX
	JZ   xorDone

xorLoop:
	VMOVDQU (SI), Y0
	VMOVDQU 32(SI), Y1
	VPXOR   (DI), Y0, Y0
	VPXOR   32(DI), Y1, Y1
	VMOVDQU Y0, (DI)
	VMOVDQU Y1, 32(DI)
	ADDQ    $64, SI
	ADDQ    $64, DI
	DECQ    CX
	JNZ     xorLoop
	VZEROUPPER

xorDone:
	RET

// func cpuid(eaxArg, ecxArg uint32) (eax, ebx, ecx, edx uint32)
TEXT ·cpuid(SB), NOSPLIT, $0-24
	MOVL eaxArg+0(FP), AX
	MOVL ecxArg+4(FP), CX
	CPUID
	MOVL AX, eax+8(FP)
	MOVL BX, ebx+12(FP)
	MOVL CX, ecx+16(FP)
	MOVL DX, edx+20(FP)
	RET

// func xgetbv() (eax, edx uint32)
TEXT ·xgetbv(SB), NOSPLIT, $0-8
	MOVL $0, CX
	XGETBV
	MOVL AX, eax+0(FP)
	MOVL DX, edx+4(FP)
	RET
