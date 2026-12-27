package bangumi

// INVARIANT(§5.10)

import "math"

// dotInt8Kernel dispatches to the fastest verified SIMD kernel for the current CPU
// (AVX2 -> SSSE3 -> pure-Go scalar) initialized via golang.org/x/sys/cpu.
// Inputs MUST be symmetrically quantized into [-127, 127] so PABSB + PSIGNB +
// PMADDUBSW never saturates int16 (max pairwise sum = 2 * 127 * 127 = 32,258 < 32,767). INVARIANT(§5.10)
var dotInt8Kernel func(a, b []int8) int32 = DotInt8Scalar
var linearInt8RowFast func(xQ []int8, xScale float32, wQ []int8, wScales, bias, out []float32, outDim, stride int) bool

// DotInt8 computes the exact int32 dot product of two int8 vectors.
// Fast SIMD kernels require symmetric inputs in [-127, 127]; if any element
// equals -128 (which would overflow PABSB+PMADDUBSW), it falls back to
// DotInt8Scalar to preserve bit-exact int32 arithmetic.
func DotInt8(a, b []int8) int32 {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	if n == 0 {
		return 0
	}
	a = a[:n]
	b = b[:n]
	for i := 0; i < n; i++ {
		if a[i] == -128 || b[i] == -128 {
			return DotInt8Scalar(a, b)
		}
	}
	return dotInt8Kernel(a, b)
}

// DotInt8Scalar is the portable, CGO_ENABLED=0 pure-Go 8-way unrolled + BCE reference
// implementation of int8 dot product. Matches SIMD kernels bit-for-bit on [-127, 127].
func DotInt8Scalar(a, b []int8) int32 {
	n := len(a)
	if n == 0 {
		return 0
	}
	if len(b) < n {
		n = len(b)
	}
	_ = a[n-1]
	_ = b[n-1]
	var s0, s1, s2, s3 int32
	i := 0
	for ; i+7 < n; i += 8 {
		s0 += int32(a[i])*int32(b[i]) + int32(a[i+4])*int32(b[i+4])
		s1 += int32(a[i+1])*int32(b[i+1]) + int32(a[i+5])*int32(b[i+5])
		s2 += int32(a[i+2])*int32(b[i+2]) + int32(a[i+6])*int32(b[i+6])
		s3 += int32(a[i+3])*int32(b[i+3]) + int32(a[i+7])*int32(b[i+7])
	}
	sum := (s0 + s1) + (s2 + s3)
	for ; i < n; i++ {
		sum += int32(a[i]) * int32(b[i])
	}
	return sum
}

// QuantizeRowInt8 symmetrically quantizes a float32 activation vector into [-127, 127]
// (writing zero-padding up to len(dst)) and returns the dequantization scale (maxAbs / 127).
func QuantizeRowInt8(src []float32, dst []int8) float32 {
	n := len(src)
	if len(dst) < n {
		panic("bangumi: QuantizeRowInt8 dst shorter than src")
	}
	if n == 0 {
		clear(dst)
		return 0
	}
	maxAbs := float32(0)
	for i := 0; i < n; i++ {
		v := src[i]
		if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
			clear(dst)
			return 0
		}
		if v < 0 {
			v = -v
		}
		if v > maxAbs {
			maxAbs = v
		}
	}
	if maxAbs < 1e-12 || math.IsNaN(float64(maxAbs)) || math.IsInf(float64(maxAbs), 0) {
		clear(dst)
		return 0
	}
	invScale := float32(127.0) / maxAbs
	_ = src[n-1]
	_ = dst[n-1]
	for i := 0; i < n; i++ {
		q := int(math.Round(float64(src[i] * invScale)))
		if q > 127 {
			q = 127
		} else if q < -127 {
			q = -127
		}
		dst[i] = int8(q)
	}
	for i := n; i < len(dst); i++ {
		dst[i] = 0
	}
	return maxAbs / float32(127.0)
}

// LinearInt8Row computes out[o] = bias[o] + (xScale * wScales[o]) * DotInt8(xQ, wQ[o*stride:(o+1)*stride])
// using 4-row unrolling for better cache locality and register reuse.
func LinearInt8Row(xQ []int8, xScale float32, wQ []int8, wScales, bias []float32, out []float32, outDim, stride int) {
	if xScale == 0 {
		copy(out[:outDim], bias[:outDim])
		return
	}
	if linearInt8RowFast != nil && linearInt8RowFast(xQ, xScale, wQ, wScales, bias, out, outDim, stride) {
		return
	}
	// Direct SIMD dotInt8Kernel calls rely on symmetric [-127, 127] weights and QuantizeRowInt8 activations (zero -128).
	o := 0
	for ; o+3 < outDim; o += 4 {
		r0 := o * stride
		r1 := (o + 1) * stride
		r2 := (o + 2) * stride
		r3 := (o + 3) * stride
		d0 := dotInt8Kernel(xQ, wQ[r0:r0+stride])
		d1 := dotInt8Kernel(xQ, wQ[r1:r1+stride])
		d2 := dotInt8Kernel(xQ, wQ[r2:r2+stride])
		d3 := dotInt8Kernel(xQ, wQ[r3:r3+stride])
		out[o] = bias[o] + float32(d0)*(xScale*wScales[o])
		out[o+1] = bias[o+1] + float32(d1)*(xScale*wScales[o+1])
		out[o+2] = bias[o+2] + float32(d2)*(xScale*wScales[o+2])
		out[o+3] = bias[o+3] + float32(d3)*(xScale*wScales[o+3])
	}
	for ; o < outDim; o++ {
		r := o * stride
		d := dotInt8Kernel(xQ, wQ[r:r+stride])
		out[o] = bias[o] + float32(d)*(xScale*wScales[o])
	}
}
