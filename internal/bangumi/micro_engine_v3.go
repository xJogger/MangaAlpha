package bangumi

// INVARIANT(§5.10)

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/xJogger/fake-komga-115/internal/cjk"
)

const (
	masmVersionV3    = 3
	masmV3HeaderSize = 208
	masmV3BiEncDim   = 64

	masmV3FlagGateScan  uint32 = 1 << 2
	masmV3FlagBiEncoder uint32 = 1 << 3
	masmV3FlagConformal uint32 = 1 << 4

	masmV3AllKnownFlags = masmV2FlagGlobalCtx | masmV2FlagCrossEncoder |
		masmV3FlagGateScan | masmV3FlagBiEncoder | masmV3FlagConformal
)

type microV3GateScan struct {
	fwdProjWQ   []int8    // [2*C * cStride]
	fwdProjWS   []float32 // [2*C]
	fwdProjB    []float32 // [2*C]
	bwdProjWQ   []int8    // [2*C * cStride]
	bwdProjWS   []float32 // [2*C]
	bwdProjB    []float32 // [2*C]
	mergeStride int       // roundUp16(2*C)
	mergeWQ     []int8    // [C * mergeStride]
	mergeWS     []float32 // [C]
	mergeB      []float32 // [C]
}

type microV3BiEncoder struct {
	dim      int       // 64
	inDim    int       // charC + phonC
	l1Stride int       // roundUp16(inDim)
	l1WQ     []int8    // [dim * l1Stride]
	l1WS     []float32 // [dim]
	l1B      []float32 // [dim]
	l2Stride int       // roundUp16(dim)
	l2WQ     []int8    // [dim * l2Stride]
	l2WS     []float32 // [dim]
	l2B      []float32 // [dim]
}

// BiEncoderSig holds a compact 64-bit sign fingerprint paired with its
// 64-dim symmetric int8 [-127, 127] cosine vector for dynamic in-memory retrieval.
type BiEncoderSig struct {
	Sig64 uint64
	Vec64 [masmV3BiEncDim]int8
}

// HasGateScan reports whether the loaded engine enables Head A v3 Micro-GateScan.
func (e *MicroEngine) HasGateScan() bool {
	return e != nil && e.version >= masmVersionV3 && e.v3GateScan != nil
}

// HasBiEncoder reports whether the loaded engine enables the Matryoshka 64d bi-encoder head.
func (e *MicroEngine) HasBiEncoder() bool {
	return e != nil && e.version >= masmVersionV3 && e.v3BiEnc != nil && e.v2CE != nil
}

// hardSigmoid32 computes piecewise-linear clamp((g + 3) / 6, 0, 1) with zero math.Exp calls.
func hardSigmoid32(g float32) float32 {
	v := (g + 3.0) / 6.0
	if v <= 0 {
		return 0
	}
	if v >= 1 {
		return 1
	}
	return v
}

func loadMicroEngineV3(data []byte, actualCRC uint32) (*MicroEngine, error) {
	if len(data) < masmV3HeaderSize+4 {
		return nil, fmt.Errorf("masm v3: payload too short (%d bytes)", len(data))
	}
	readU32At := func(off int) uint32 {
		return binary.LittleEndian.Uint32(data[off : off+4])
	}
	readF32At := func(off int) float32 {
		return math.Float32frombits(readU32At(off))
	}

	channels := readU32At(8)
	ceCharC := readU32At(64)
	cePhonC := readU32At(68)
	flags := readU32At(92)
	if flags&^masmV3AllKnownFlags != 0 {
		return nil, fmt.Errorf("masm v3: unsupported flags 0x%x", flags)
	}
	hasCE := (flags & masmV2FlagCrossEncoder) != 0
	hasGateScan := (flags & masmV3FlagGateScan) != 0
	hasBiEncoder := (flags & masmV3FlagBiEncoder) != 0
	hasConformal := (flags & masmV3FlagConformal) != 0

	biEncDim := readU32At(96)
	conformalBeta := readF32At(100)
	var conformalMatchQ [ConformalNumBuckets]float32
	var conformalAmbigQ [ConformalNumBuckets]float32
	for i := 0; i < ConformalNumBuckets; i++ {
		conformalMatchQ[i] = readF32At(104 + i*4)
		conformalAmbigQ[i] = readF32At(152 + i*4)
	}
	if readU32At(200) != 0 || readU32At(204) != 0 {
		return nil, errors.New("masm v3: reserved header bytes must be zero")
	}

	if hasBiEncoder {
		if !hasCE {
			return nil, errors.New("masm v3: bi-encoder flag requires cross-encoder stream weights")
		}
		if biEncDim != masmV3BiEncDim {
			return nil, fmt.Errorf("masm v3: invalid biEncDim %d (want %d)", biEncDim, masmV3BiEncDim)
		}
	} else if biEncDim != 0 {
		return nil, fmt.Errorf("masm v3: non-zero biEncDim %d without bi-encoder flag", biEncDim)
	}

	var conf *microV3Conformal
	if hasConformal {
		if math.IsNaN(float64(conformalBeta)) || math.IsInf(float64(conformalBeta), 0) || conformalBeta < 0 {
			return nil, fmt.Errorf("masm v3: invalid conformal_beta %v", conformalBeta)
		}
		for i := 0; i < ConformalNumBuckets; i++ {
			mq := conformalMatchQ[i]
			aq := conformalAmbigQ[i]
			if math.IsNaN(float64(mq)) || math.IsInf(float64(mq), 0) || mq < 0 ||
				math.IsNaN(float64(aq)) || math.IsInf(float64(aq), 0) || aq < mq {
				return nil, fmt.Errorf("masm v3: invalid conformal quantiles[%d] match=%v ambig=%v", i, mq, aq)
			}
		}
		conf = &microV3Conformal{
			beta:   conformalBeta,
			matchQ: conformalMatchQ,
			ambigQ: conformalAmbigQ,
		}
	}

	var extraBytes int64
	if hasGateScan {
		c64 := int64(channels)
		// fwdProj [2C,C] + bwdProj [2C,C] + merge [C,2C]
		extraBytes += 2*(2*c64*c64+2*c64*4+2*c64*4) + (c64*(2*c64) + c64*4 + c64*4)
	}
	if hasBiEncoder {
		d64 := int64(biEncDim)
		in64 := int64(ceCharC) + int64(cePhonC)
		// biL1 [64, inDim] + biL2 [64, 64]
		extraBytes += (d64*in64 + d64*4 + d64*4) + (d64*d64 + d64*4 + d64*4)
	}

	// Enforce strict symmetric [-127, 127] weight validation across all v2+v3 INT8 tensors.
	eng, off, err := loadMicroEngineV2Core(data, masmVersionV3, masmV3HeaderSize, extraBytes, true, actualCRC)
	if err != nil {
		return nil, err
	}

	var tensorErr error
	readI8PaddedStrict := func(name string, rows, cols int) ([]int8, int) {
		if tensorErr != nil {
			return nil, 0
		}
		stride := roundUp16(cols)
		out := make([]int8, rows*stride)
		for r := 0; r < rows; r++ {
			dst := out[r*stride : r*stride+cols]
			for c := 0; c < cols; c++ {
				v := int8(data[off])
				if v == -128 {
					tensorErr = fmt.Errorf("masm v3: forbidden int8(-128) weight in %s[%d,%d]", name, r, c)
					return nil, 0
				}
				dst[c] = v
				off++
			}
		}
		return out, stride
	}
	readF32Strict := func(name string, n int, nonNegative bool) []float32 {
		if tensorErr != nil {
			return nil
		}
		out := make([]float32, n)
		for i := 0; i < n; i++ {
			v := math.Float32frombits(binary.LittleEndian.Uint32(data[off : off+4]))
			if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
				tensorErr = fmt.Errorf("masm v3: non-finite f32 value in %s[%d]", name, i)
				return nil
			}
			if nonNegative && v < 0 {
				tensorErr = fmt.Errorf("masm v3: negative scale in %s[%d]: %v", name, i, v)
				return nil
			}
			out[i] = v
			off += 4
		}
		return out
	}

	if hasGateScan {
		c := eng.channels
		gs := &microV3GateScan{}
		gs.fwdProjWQ, _ = readI8PaddedStrict("gs.fwdProjWQ", 2*c, c)
		gs.fwdProjWS = readF32Strict("gs.fwdProjWS", 2*c, true)
		gs.fwdProjB = readF32Strict("gs.fwdProjB", 2*c, false)
		gs.bwdProjWQ, _ = readI8PaddedStrict("gs.bwdProjWQ", 2*c, c)
		gs.bwdProjWS = readF32Strict("gs.bwdProjWS", 2*c, true)
		gs.bwdProjB = readF32Strict("gs.bwdProjB", 2*c, false)
		gs.mergeWQ, gs.mergeStride = readI8PaddedStrict("gs.mergeWQ", c, 2*c)
		gs.mergeWS = readF32Strict("gs.mergeWS", c, true)
		gs.mergeB = readF32Strict("gs.mergeB", c, false)
		eng.v3GateScan = gs
	}

	if hasBiEncoder {
		dim := int(biEncDim)
		inDim := eng.v2CE.charC + eng.v2CE.phonC
		bi := &microV3BiEncoder{
			dim:   dim,
			inDim: inDim,
		}
		bi.l1WQ, bi.l1Stride = readI8PaddedStrict("bi.l1WQ", dim, inDim)
		bi.l1WS = readF32Strict("bi.l1WS", dim, true)
		bi.l1B = readF32Strict("bi.l1B", dim, false)
		bi.l2WQ, bi.l2Stride = readI8PaddedStrict("bi.l2WQ", dim, dim)
		bi.l2WS = readF32Strict("bi.l2WS", dim, true)
		bi.l2B = readF32Strict("bi.l2B", dim, false)
		eng.v3BiEnc = bi
	}

	if tensorErr != nil {
		return nil, tensorErr
	}
	if off != len(data)-4 {
		return nil, errors.New("masm v3: internal parser offset mismatch")
	}
	eng.v3Conf = conf
	return eng, nil
}

func (e *MicroEngine) applyGateScanV3(xCur []float32, L int, sc *microScratch) {
	gs := e.v3GateScan
	if gs == nil || L <= 0 {
		return
	}
	c := e.channels
	c2 := 2 * c
	sc.gsBi = ensureFloat32Slice(sc.gsBi, L*c2)
	sc.gsState = ensureFloat32Slice(sc.gsState, c)
	sc.gsMerge = ensureFloat32Slice(sc.gsMerge, c)

	qC := sc.qRow[:e.v2CStride]
	projOut := sc.pwOut[:c2]
	hState := sc.gsState[:c]
	hBi := sc.gsBi[:L*c2]

	// Forward diagonal gated recurrence: t = 0..L-1
	clear(hState)
	for t := 0; t < L; t++ {
		xScale := QuantizeRowInt8(xCur[t*c:(t+1)*c], qC)
		LinearInt8Row(qC, xScale, gs.fwdProjWQ, gs.fwdProjWS, gs.fwdProjB, projOut, c2, e.v2CStride)
		dst := hBi[t*c2 : t*c2+c]
		_ = hState[c-1]
		_ = dst[c-1]
		_ = projOut[c2-1]
		for ch := 0; ch < c; ch++ {
			r := hardSigmoid32(projOut[c+ch])
			v := r*hState[ch] + (1.0-r)*projOut[ch]
			hState[ch] = v
			dst[ch] = v
		}
	}

	// Backward diagonal gated recurrence: t = L-1..0
	clear(hState)
	for t := L - 1; t >= 0; t-- {
		xScale := QuantizeRowInt8(xCur[t*c:(t+1)*c], qC)
		LinearInt8Row(qC, xScale, gs.bwdProjWQ, gs.bwdProjWS, gs.bwdProjB, projOut, c2, e.v2CStride)
		dst := hBi[t*c2+c : (t+1)*c2]
		_ = hState[c-1]
		_ = dst[c-1]
		_ = projOut[c2-1]
		for ch := 0; ch < c; ch++ {
			r := hardSigmoid32(projOut[c+ch])
			v := r*hState[ch] + (1.0-r)*projOut[ch]
			hState[ch] = v
			dst[ch] = v
		}
	}

	// Residual merge: X_out[t] = X[t] + Linear([hFwd[t] || hBwd[t]])
	q2C := sc.qRow[:gs.mergeStride]
	mergeOut := sc.gsMerge[:c]
	for t := 0; t < L; t++ {
		hScale := QuantizeRowInt8(hBi[t*c2:(t+1)*c2], q2C)
		LinearInt8Row(q2C, hScale, gs.mergeWQ, gs.mergeWS, gs.mergeB, mergeOut, c, gs.mergeStride)
		xRow := xCur[t*c : (t+1)*c]
		_ = xRow[c-1]
		_ = mergeOut[c-1]
		for ch := 0; ch < c; ch++ {
			xRow[ch] += mergeOut[ch]
		}
	}
}

func (e *MicroEngine) encodeCECharMeanOnly(raw string, maxLen int) ([]float32, int) {
	ce := e.v2CE
	s := strings.ToLower(ToSimplified(foldUnicodeConfusables(strings.TrimSpace(raw))))
	runes := []rune(s)
	if len(runes) > maxLen {
		runes = runes[:maxLen]
	}
	L := len(runes)
	c1 := ce.charC
	meanPool := make([]float32, c1)
	if L == 0 {
		return meanPool, 0
	}
	dc := e.dChar
	inEmb := make([]float32, L*dc)
	for t, r := range runes {
		e.lookupV2CharEmb(r, inEmb[t*dc:(t+1)*dc])
	}
	h1 := runCEConv1DK3(inEmb, L, dc, c1, ce.s1L1WQ, ce.s1L1WS, ce.s1L1B, ce.s1L1Stride, false)
	h2 := runCEConv1DK3(h1, L, c1, c1, ce.s1L2WQ, ce.s1L2WS, ce.s1L2B, ce.s1L2Stride, true)
	for t := 0; t < L; t++ {
		row := h2[t*c1 : (t+1)*c1]
		l2NormalizeInPlace(row)
		for ch := 0; ch < c1; ch++ {
			meanPool[ch] += row[ch]
		}
	}
	l2NormalizeInPlace(meanPool)
	return meanPool, L
}

func (e *MicroEngine) encodeBiEncoderPhonMean(title string) ([]float32, bool) {
	c2 := e.v2CE.phonC
	var tokLists [4][]uint8
	nToks := 0
	appendToks := func(toks []uint8) {
		if len(toks) == 0 || nToks >= len(tokLists) {
			return
		}
		for i := 0; i < nToks; i++ {
			if equalUint8Slices(tokLists[i], toks) {
				return
			}
		}
		tokLists[nToks] = toks
		nToks++
	}
	appendToks(EncodePhoneticTokens(title, masmV2CEMaxPhonLen, false))
	appendToks(EncodePhoneticTokens(title, masmV2CEMaxPhonLen, true))
	if hasCJKPhoneticV3() && hasHanRune(title) {
		appendToks(EncodePhoneticTokensJP(title, masmV2CEMaxPhonLen, false))
		appendToks(EncodePhoneticTokensJP(title, masmV2CEMaxPhonLen, true))
	}
	if nToks == 0 {
		return make([]float32, c2), false
	}
	if nToks == 1 {
		_, pMean, _ := e.encodeCEPhonSeq(tokLists[0])
		return pMean, true
	}
	acc := make([]float32, c2)
	for i := 0; i < nToks; i++ {
		_, pMean, _ := e.encodeCEPhonSeq(tokLists[i])
		for ch := 0; ch < c2; ch++ {
			acc[ch] += pMean[ch]
		}
	}
	inv := float32(1.0) / float32(nToks)
	for ch := 0; ch < c2; ch++ {
		acc[ch] *= inv
	}
	l2NormalizeInPlace(acc)
	return acc, true
}

// EncodeBiEncoderTitle projects a title's pooled Stream-1 character and Stream-2
// phonetic embeddings through the 2-layer Matryoshka bi-encoder head into a
// 64-bit sign fingerprint and a symmetric [-127, 127] 64d int8 cosine vector.
func (e *MicroEngine) EncodeBiEncoderTitle(title string) (sig64 uint64, vec64 [masmV3BiEncDim]int8, ok bool) {
	if !e.HasBiEncoder() {
		return 0, vec64, false
	}
	title = cjk.CanonicalizeUnicode(strings.TrimSpace(title))
	if title == "" {
		return 0, vec64, false
	}
	bi := e.v3BiEnc
	ce := e.v2CE

	charMean, charLen := e.encodeCECharMeanOnly(title, masmV2CEMaxCLen)
	phonMean, hasPhon := e.encodeBiEncoderPhonMean(title)
	if charLen == 0 && !hasPhon {
		return 0, vec64, false
	}

	inVec := make([]float32, bi.inDim)
	copy(inVec[:ce.charC], charMean)
	copy(inVec[ce.charC:], phonMean)

	q1 := make([]int8, bi.l1Stride)
	s1 := QuantizeRowInt8(inVec, q1)
	var h1 [masmV3BiEncDim]float32
	LinearInt8Row(q1, s1, bi.l1WQ, bi.l1WS, bi.l1B, h1[:], bi.dim, bi.l1Stride)
	for i := 0; i < bi.dim; i++ {
		h1[i] = silu32(h1[i])
	}

	var q2 [masmV3BiEncDim]int8
	s2 := QuantizeRowInt8(h1[:], q2[:])
	var out [masmV3BiEncDim]float32
	LinearInt8Row(q2[:], s2, bi.l2WQ, bi.l2WS, bi.l2B, out[:], bi.dim, bi.l2Stride)

	var sumSq float64
	for i := 0; i < masmV3BiEncDim; i++ {
		v := float64(out[i])
		sumSq += v * v
	}
	if sumSq < 1e-12 || math.IsNaN(sumSq) || math.IsInf(sumSq, 0) {
		return 0, vec64, false
	}
	invNorm := float32(1.0 / math.Sqrt(sumSq))
	for i := 0; i < masmV3BiEncDim; i++ {
		out[i] *= invNorm
		if out[i] >= 0 {
			sig64 |= uint64(1) << uint(i)
		}
	}
	QuantizeRowInt8(out[:], vec64[:])
	return sig64, vec64, true
}

// EncodeBiEncoderMultiTitle encodes up to 3 distinct surface titles (e.g. primary,
// JP/CN, and top alias) into deduplicated BiEncoderSig entries.
func (e *MicroEngine) EncodeBiEncoderMultiTitle(titles []string) ([]BiEncoderSig, bool) {
	if !e.HasBiEncoder() || len(titles) == 0 {
		return nil, false
	}
	const maxSigs = 3
	out := make([]BiEncoderSig, 0, min(maxSigs, len(titles)))
	seenTitle := make(map[string]struct{}, maxSigs)
	for _, raw := range titles {
		if len(out) >= maxSigs {
			break
		}
		t := strings.TrimSpace(cjk.CanonicalizeUnicode(raw))
		if t == "" {
			continue
		}
		if _, dup := seenTitle[t]; dup {
			continue
		}
		seenTitle[t] = struct{}{}
		sig64, vec64, ok := e.EncodeBiEncoderTitle(t)
		if !ok {
			continue
		}
		dupSig := false
		for i := range out {
			if out[i].Sig64 == sig64 && out[i].Vec64 == vec64 {
				dupSig = true
				break
			}
		}
		if dupSig {
			continue
		}
		out = append(out, BiEncoderSig{Sig64: sig64, Vec64: vec64})
	}
	return out, len(out) > 0
}
