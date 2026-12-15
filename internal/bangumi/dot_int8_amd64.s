//go:build amd64

#include "textflag.h"

DATA ones16<>+0(SB)/8, $0x0001000100010001
DATA ones16<>+8(SB)/8, $0x0001000100010001
DATA ones16<>+16(SB)/8, $0x0001000100010001
DATA ones16<>+24(SB)/8, $0x0001000100010001
GLOBL ones16<>(SB), RODATA|NOPTR, $32

// func dotInt8SSSE3Asm(a, b *int8, n int) int32
// Requires n > 0, n % 16 == 0, and values in [-127, 127].
// Uses PABSB + PSIGNB + PMADDUBSW + PMADDWD + PADDD (16 int8 MACs per iteration).
TEXT ·dotInt8SSSE3Asm(SB), NOSPLIT, $0-28
	MOVQ    a+0(FP), SI
	MOVQ    b+8(FP), DI
	MOVQ    n+16(FP), CX
	PXOR    X4, X4                  // 4 x int32 accumulator
	MOVOU   ones16<>(SB), X5        // 8 x int16(1) for horizontal widen to int32

loop16:
	MOVOU   (SI), X0                // X0 = a[0..15]
	MOVOU   (DI), X1                // X1 = b[0..15]
	PABSB   X0, X2                  // X2 = |a| in [0, 127] (unsigned)
	PSIGNB  X0, X1                  // X1 = sign(a) * b in [-127, 127] (signed)
	PMADDUBSW X1, X2                // X2 = 8 x int16 pairwise products (max 32258, no saturation)
	PMADDWL X5, X2                  // X2 = 4 x int32 sums
	PADDL   X2, X4
	ADDQ    $16, SI
	ADDQ    $16, DI
	SUBQ    $16, CX
	JG      loop16

	// Horizontal sum of 4 x int32 in X4
	MOVO    X4, X0
	PSRLDQ  $8, X0
	PADDL   X0, X4
	MOVO    X4, X0
	PSRLDQ  $4, X0
	PADDL   X0, X4
	MOVL    X4, ret+24(FP)
	RET

// func dotInt8AVX2Asm(a, b *int8, n int) int32
// Requires n > 0, n % 32 == 0, and values in [-127, 127].
// Uses VPABSB + VPSIGNB + VPMADDUBSW + VPMADDWL + VPADDL (32 int8 MACs per iteration).
TEXT ·dotInt8AVX2Asm(SB), NOSPLIT, $0-28
	MOVQ    a+0(FP), SI
	MOVQ    b+8(FP), DI
	MOVQ    n+16(FP), CX
	VPXOR   Y4, Y4, Y4              // 8 x int32 accumulator
	VMOVDQU ones16<>(SB), Y5        // 16 x int16(1)

loop32:
	VMOVDQU     (SI), Y0            // Y0 = a[0..31]
	VMOVDQU     (DI), Y1            // Y1 = b[0..31]
	VPABSB      Y0, Y2              // Y2 = |a| in [0, 127]
	VPSIGNB     Y0, Y1, Y1          // Y1 = sign(a) * b in [-127, 127]
	VPMADDUBSW  Y1, Y2, Y2          // Y2 = 16 x int16 pairwise sums
	VPMADDWD    Y5, Y2, Y2          // Y2 = 8 x int32 sums
	VPADDD      Y2, Y4, Y4
	ADDQ        $32, SI
	ADDQ        $32, DI
	SUBQ        $32, CX
	JG          loop32

	// Horizontal sum of 8 x int32 in Y4
	VEXTRACTI128 $1, Y4, X0
	VPADDD       X0, X4, X4
	VPSRLDQ      $8, X4, X0
	VPADDD       X0, X4, X4
	VPSRLDQ      $4, X4, X0
	VPADDD       X0, X4, X4
	VMOVD        X4, AX
	VZEROUPPER
	MOVL         AX, ret+24(FP)
	RET
