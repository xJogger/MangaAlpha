//go:build amd64

package bangumi

import "golang.org/x/sys/cpu"

//go:noescape
func dotInt8SSSE3Asm(a, b *int8, n int) int32

//go:noescape
func dotInt8AVX2Asm(a, b *int8, n int) int32

func dotInt8SSSE3(a, b []int8) int32 {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	if n < 16 {
		return DotInt8Scalar(a[:n], b[:n])
	}
	vecLen := n &^ 15
	sum := dotInt8SSSE3Asm(&a[0], &b[0], vecLen)
	for i := vecLen; i < n; i++ {
		sum += int32(a[i]) * int32(b[i])
	}
	return sum
}

func dotInt8AVX2(a, b []int8) int32 {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	if n < 32 {
		if n >= 16 {
			return dotInt8SSSE3(a[:n], b[:n])
		}
		return DotInt8Scalar(a[:n], b[:n])
	}
	vecLen := n &^ 31
	sum := dotInt8AVX2Asm(&a[0], &b[0], vecLen)
	for i := vecLen; i < n; i++ {
		sum += int32(a[i]) * int32(b[i])
	}
	return sum
}

func linearInt8RowSSSE3(xQ []int8, xScale float32, wQ []int8, wScales, bias, out []float32, outDim, stride int) bool {
	if stride < 16 || stride&15 != 0 || len(xQ) < stride || len(wQ) < outDim*stride {
		return false
	}
	xp := &xQ[0]
	_ = bias[outDim-1]
	_ = wScales[outDim-1]
	_ = out[outDim-1]
	for o := 0; o < outDim; o++ {
		d := dotInt8SSSE3Asm(xp, &wQ[o*stride], stride)
		out[o] = bias[o] + float32(d)*(xScale*wScales[o])
	}
	return true
}

func linearInt8RowAVX2(xQ []int8, xScale float32, wQ []int8, wScales, bias, out []float32, outDim, stride int) bool {
	if stride < 32 || stride&31 != 0 || len(xQ) < stride || len(wQ) < outDim*stride {
		return linearInt8RowSSSE3(xQ, xScale, wQ, wScales, bias, out, outDim, stride)
	}
	xp := &xQ[0]
	_ = bias[outDim-1]
	_ = wScales[outDim-1]
	_ = out[outDim-1]
	for o := 0; o < outDim; o++ {
		d := dotInt8AVX2Asm(xp, &wQ[o*stride], stride)
		out[o] = bias[o] + float32(d)*(xScale*wScales[o])
	}
	return true
}

func init() {
	// Runtime CPUID feature detection prevents SIGILL on non-AVX2 x86_64 CPUs
	// (e.g. Intel Celeron N5095 Jasper Lake which supports SSSE3/SSE4.2 but not AVX2).
	switch {
	case cpu.X86.HasAVX2 && cpu.X86.HasSSSE3:
		dotInt8Kernel = dotInt8AVX2
		linearInt8RowFast = linearInt8RowAVX2
	case cpu.X86.HasSSSE3:
		dotInt8Kernel = dotInt8SSSE3
		linearInt8RowFast = linearInt8RowSSSE3
	default:
		dotInt8Kernel = DotInt8Scalar
	}
}
