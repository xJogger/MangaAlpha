package einkimg

import (
	"context"
	"image"
	"math"
)

const (
	// Strict per-stage extra scratch ceiling (< 1 MiB) for narrow-container OOM defense.
	maxStreamingScratchBytes = 900 * 1024

	maxResampleTaps   = 24
	maxResampleWindow = maxResampleTaps * 2 // 48
	maxDescreenRadius = 10
	maxDescreenWindow = maxDescreenRadius*2 + 1 // 21
	maxUSMRadius      = 6
	maxUSMWindow      = maxUSMRadius*2 + 1 // 13
)

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func clamp01(v float64) float64 {
	if !(v > 0) {
		return 0
	}
	if v >= 1 {
		return 1
	}
	return v
}

func roundClampU8(v float64) uint8 {
	if !(v > 0) {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return uint8(v + 0.5)
}

func roundClampU8F(v float32) uint8 {
	if !(v > 0) {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return uint8(v + 0.5)
}

func roundClampU16F(v float32) uint16 {
	if !(v > 0) {
		return 0
	}
	if v >= 65535 {
		return 65535
	}
	return uint16(v + 0.5)
}

func selectPreDownsampleFactor(srcW, srcH, dstW, dstH int) int {
	if dstW <= 0 || dstH <= 0 || srcW <= 0 || srcH <= 0 {
		return 1
	}
	scaleX := float64(dstW) / float64(srcW)
	scaleY := float64(dstH) / float64(srcH)
	if scaleX < 0.065 && scaleY < 0.065 && srcW >= 4 && srcH >= 4 {
		return 4
	}
	if scaleX < 0.13 && scaleY < 0.13 && srcW >= 2 && srcH >= 2 {
		return 2
	}
	return 1
}

// ResolveScaleAdaptiveSpatial computes the unified cross-platform effective source-space
// descreen Gaussian sigma and target-space USM amount from the dominant downscale ratio
// r = min(dstW/srcW, dstH/srcH). When adaptive is true, near-1:1 / upscaled views (r >= 0.85)
// completely bypass descreen and USM; downscales in (0.55, 0.85) ramp smoothly; heavy downscales
// (r <= 0.55) cap projected target-space blur at sigmaDstCap = 0.42 * (sigmaBase / 0.90).
func ResolveScaleAdaptiveSpatial(srcW, srcH, dstW, dstH, descreen, usmAmount int, adaptive bool) (effSigma float64, hasDescreen bool, effUSM int) {
	descreen = clampInt(descreen, 0, MaxDescreen)
	usmAmount = clampInt(usmAmount, 0, MaxUSMAmount)

	if !adaptive {
		if descreen > 0 {
			effSigma = math.Max(0.3, 0.3+(float64(descreen)/100.0)*2.4)
			hasDescreen = true
		}
		return effSigma, hasDescreen, usmAmount
	}

	r := 1.0
	if srcW > 0 && srcH > 0 && dstW > 0 && dstH > 0 {
		r = math.Min(float64(dstW)/float64(srcW), float64(dstH)/float64(srcH))
	}
	var alpha float64
	switch {
	case r >= 0.85:
		return 0, false, 0
	case r <= 0.55:
		alpha = 1.0
	default:
		alpha = (0.85 - r) / 0.30
	}

	effUSM = int(math.Round(float64(usmAmount) * alpha))
	if descreen > 0 {
		sigmaBase := 0.3 + (float64(descreen)/100.0)*2.4
		sigmaDstCap := 0.42 * (sigmaBase / 0.90)
		sigmaDstTarget := sigmaDstCap * alpha
		effSigma = math.Min(sigmaBase, sigmaDstTarget/math.Max(r, 1e-4))
		if effSigma < 0.30 {
			effSigma = 0
			hasDescreen = false
		} else {
			hasDescreen = true
		}
	}
	return effSigma, hasDescreen, effUSM
}

// resolvePreSpaceDescreenSigma scales source-space descreen sigma into the pre-downsampled
// coordinate grid whenever preFactor > 1 so box pre-downsampling never amplifies blur radius.
func resolvePreSpaceDescreenSigma(srcSigma float64, hasDescreen bool, preFactor int) (float64, bool) {
	if !hasDescreen || !(srcSigma > 0) {
		return 0, false
	}
	if preFactor > 1 {
		srcSigma /= float64(preFactor)
	}
	if srcSigma <= 0 {
		return 0, false
	}
	return srcSigma, true
}

// computeDescreenKernelFromSigma builds a normalized 1D Gaussian kernel for an explicit sigma.
func computeDescreenKernelFromSigma(sigma float64) (radius int, weights [maxDescreenWindow]float32) {
	if !(sigma > 0) {
		weights[0] = 1.0
		return 0, weights
	}
	radius = clampInt(int(math.Ceil(sigma*2.5)), 1, maxDescreenRadius)
	invTwoSigma2 := 1.0 / (2.0 * sigma * sigma)
	var tmp [maxDescreenWindow]float64
	sum := 0.0
	for k := -radius; k <= radius; k++ {
		w := math.Exp(-float64(k*k) * invTwoSigma2)
		tmp[k+radius] = w
		sum += w
	}
	invSum := 1.0
	if sum > 1e-12 {
		invSum = 1.0 / sum
	}
	for i := 0; i < radius*2+1; i++ {
		weights[i] = float32(tmp[i] * invSum)
	}
	return radius, weights
}

// computeDescreenKernel builds a normalized 1D Gaussian kernel matching spatial_filter_core.h:
// sigma = max(0.3, 0.3 + (descreen/100)*2.4), radius = clamp(ceil(sigma*2.5), 1, 10).
func computeDescreenKernel(descreen int) (radius int, weights [maxDescreenWindow]float32) {
	sigma := math.Max(0.3, 0.3+(float64(descreen)/100.0)*2.4)
	return computeDescreenKernelFromSigma(sigma)
}

// computeUSMKernel builds a normalized 1D Gaussian kernel matching spatial_filter_core.cpp:
// sigma = max(0.5, usmRadius), radius = clamp(ceil(sigma*2.0), 1, 6).
func computeUSMKernel(usmRadius float64) (radius int, weights [maxUSMWindow]float32) {
	sigma := math.Max(0.5, usmRadius)
	radius = clampInt(int(math.Ceil(sigma*2.0)), 1, maxUSMRadius)
	invTwoSigma2 := 1.0 / (2.0 * sigma * sigma)
	var tmp [maxUSMWindow]float64
	sum := 0.0
	for k := -radius; k <= radius; k++ {
		w := math.Exp(-float64(k*k) * invTwoSigma2)
		tmp[k+radius] = w
		sum += w
	}
	invSum := 1.0
	if sum > 1e-12 {
		invSum = 1.0 / sum
	}
	for i := 0; i < radius*2+1; i++ {
		weights[i] = float32(tmp[i] * invSum)
	}
	return radius, weights
}

func poly3(x, c0, c1, c2, c3 float64) float64 {
	return c0 + x*(c1+x*(c2+x*c3))
}

func resizeKernelSupport(kernel string) float64 {
	switch kernel {
	case KernelLanczos3, KernelSpline36:
		return 3.0
	case KernelBilinear, KernelArea:
		return 1.0
	default: // KernelCatmullRom, KernelMitchell
		return 2.0
	}
}

func evaluateResizeKernel(x float64, kernel string) float64 {
	ax := math.Abs(x)
	switch kernel {
	case KernelLanczos3:
		if ax >= 3.0 {
			return 0
		}
		if ax < 1e-6 {
			return 1
		}
		a := math.Pi * ax
		return (math.Sin(a) / a) * (math.Sin(a/3.0) / (a / 3.0))
	case KernelSpline36:
		if ax < 1.0 {
			return poly3(ax, 1.0, -3.0/209.0, -453.0/209.0, 13.0/11.0)
		}
		if ax < 2.0 {
			return poly3(ax-1.0, 0.0, -156.0/209.0, 270.0/209.0, -6.0/11.0)
		}
		if ax < 3.0 {
			return poly3(ax-2.0, 0.0, 26.0/209.0, -45.0/209.0, 1.0/11.0)
		}
		return 0
	case KernelMitchell:
		if ax < 1.0 {
			return (7.0*ax*ax*ax - 12.0*ax*ax + 16.0/3.0) / 6.0
		}
		if ax < 2.0 {
			return ((-7.0/3.0)*ax*ax*ax + 12.0*ax*ax - 20.0*ax + 32.0/3.0) / 6.0
		}
		return 0
	case KernelBilinear:
		if ax < 1.0 {
			return 1.0 - ax
		}
		return 0
	case KernelArea:
		if ax < 0.5 {
			return 1
		}
		return 0
	default: // KernelCatmullRom (B=0, C=0.5)
		if ax < 1.0 {
			return (9.0*ax*ax*ax - 15.0*ax*ax + 6.0) / 6.0
		}
		if ax < 2.0 {
			return (-3.0*ax*ax*ax + 15.0*ax*ax - 24.0*ax + 12.0) / 6.0
		}
		return 0
	}
}

func evalAxisWeight(center, srcCoord, scale, ratio float64, kernel string) float64 {
	if kernel == KernelArea {
		radius := (scale + 1.0) * 0.5
		dist := math.Abs(center - srcCoord)
		w := math.Min(math.Min(scale, 1.0), radius-dist)
		if w > 0 {
			return w
		}
		return 0
	}
	return evaluateResizeKernel((center-srcCoord)/ratio, kernel)
}

func computeAxisRadius(scale float64, kernel string) int {
	if kernel == KernelArea {
		r := int(math.Ceil((scale + 1.0) * 0.5))
		return clampInt(r, 1, maxResampleTaps-1)
	}
	ratio := math.Max(1.0, scale)
	r := int(math.Floor(resizeKernelSupport(kernel)*ratio + 0.5))
	return clampInt(r, 1, maxResampleTaps-1)
}

type horizTap struct {
	startLocal   int
	count        int
	weightOffset int
}

type streamPlan struct {
	preW, preH   int
	dstW, dstH   int
	channels     int // 1 for gray, 3 for RGB
	hasDescreen  bool
	identityX    bool
	identityY    bool
	scaleX       float64
	scaleY       float64
	dRadius      int
	dWindow      int
	resRadiusX   int
	resRadiusY   int
	resWindowY   int
	tileDstW     int
	maxSrcBandW  int
	maxRawBandW  int
	scratchBytes int
	kernel       string
}

func computeTileScratchBytes(tileDstW, preW, channels int, p *streamPlan) (bytes, maxSrcBandW, maxRawBandW int) {
	if p.identityX {
		maxSrcBandW = tileDstW
	} else {
		centerSpan := 0.0
		if tileDstW > 1 {
			centerSpan = float64(tileDstW-1) * p.scaleX
		}
		span := int(math.Ceil(centerSpan)) + 2*p.resRadiusX + 2
		maxSrcBandW = clampInt(span, 1, preW)
	}
	maxRawBandW = min(preW, maxSrcBandW+2*p.dRadius)

	total := maxRawBandW * channels // rawRow uint8
	if p.hasDescreen {
		total += p.dWindow * maxSrcBandW * channels * 2 // descreenRing Q8.8 uint16
	}
	total += maxSrcBandW * channels * 4 // srcFloatRow float32
	if !p.identityX {
		total += tileDstW * 24                       // horizTaps (~24B each)
		total += tileDstW * (p.resRadiusX*2 + 1) * 4 // horizWeights float32
	}
	if !p.identityY || !p.identityX {
		total += p.resWindowY * tileDstW * channels * 4 // resampleRing float32
	}
	return total, maxSrcBandW, maxRawBandW
}

func buildStreamPlanForSigma(preW, preH, dstW, dstH, channels int, hasDescreen bool, descreenSigma float64, kernel string) streamPlan {
	p := streamPlan{
		preW:        preW,
		preH:        preH,
		dstW:        dstW,
		dstH:        dstH,
		channels:    channels,
		hasDescreen: hasDescreen && descreenSigma > 0,
		identityX:   preW == dstW,
		identityY:   preH == dstH,
		scaleX:      float64(preW) / float64(dstW),
		scaleY:      float64(preH) / float64(dstH),
		kernel:      kernel,
	}
	if p.hasDescreen {
		p.dRadius = clampInt(int(math.Ceil(descreenSigma*2.5)), 1, maxDescreenRadius)
		p.dWindow = p.dRadius*2 + 1
	}
	if !p.identityX {
		p.resRadiusX = computeAxisRadius(p.scaleX, kernel)
	}
	if !p.identityY {
		p.resRadiusY = computeAxisRadius(p.scaleY, kernel)
		p.resWindowY = p.resRadiusY*2 + 1
	} else {
		p.resWindowY = 1
	}

	tileDstW := dstW
	bytes, maxSrcW, maxRawW := computeTileScratchBytes(tileDstW, preW, channels, &p)
	if bytes > maxStreamingScratchBytes {
		lo, hi := 1, dstW-1
		bestW := 1
		bestBytes, bestSrcW, bestRawW := computeTileScratchBytes(1, preW, channels, &p)
		for lo <= hi {
			mid := lo + (hi-lo)/2
			candBytes, candSrcW, candRawW := computeTileScratchBytes(mid, preW, channels, &p)
			if candBytes <= maxStreamingScratchBytes {
				bestW, bestBytes, bestSrcW, bestRawW = mid, candBytes, candSrcW, candRawW
				lo = mid + 1
			} else {
				hi = mid - 1
			}
		}
		tileDstW, bytes, maxSrcW, maxRawW = bestW, bestBytes, bestSrcW, bestRawW
	}
	p.tileDstW = tileDstW
	p.maxSrcBandW = maxSrcW
	p.maxRawBandW = maxRawW
	p.scratchBytes = bytes
	return p
}

func buildStreamPlan(preW, preH, dstW, dstH, channels, descreen int, kernel string) streamPlan {
	hasDescreen := descreen > 0
	sigma := 0.0
	if hasDescreen {
		sigma = math.Max(0.3, 0.3+(float64(descreen)/100.0)*2.4)
	}
	return buildStreamPlanForSigma(preW, preH, dstW, dstH, channels, hasDescreen, sigma, kernel)
}

// EstimatePass12ScratchBytes reports the exact streaming scratch heap bytes used
// by Pass 1 (descreen) + Pass 2 (resampling) for given dimensions and filter settings.
func EstimatePass12ScratchBytes(preW, preH, dstW, dstH, channels, descreen int, kernel string) int {
	if preW <= 0 || preH <= 0 || dstW <= 0 || dstH <= 0 || channels <= 0 {
		return 0
	}
	return buildStreamPlan(preW, preH, dstW, dstH, channels, descreen, kernel).scratchBytes
}

// runDescreenAndResample executes Pass 1 (optional 1D Gaussian descreen via 2R+1 ring buffer)
// and Pass 2 (separable 6-kernel resampling via 2R+1 ring buffer) with < 1 MiB scratch.
func runDescreenAndResample(
	ctx context.Context,
	view *orientedView,
	dstW, dstH int,
	gray bool,
	hasDescreen bool,
	descreenSigma float64,
	kernel string,
) (image.Image, error) {
	channels := 3
	if gray {
		channels = 1
	}
	plan := buildStreamPlanForSigma(view.preW, view.preH, dstW, dstH, channels, hasDescreen, descreenSigma, kernel)

	var grayDst *image.Gray
	var rgbaDst *image.RGBA
	if gray {
		grayDst = image.NewGray(image.Rect(0, 0, dstW, dstH))
	} else {
		rgbaDst = image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	}

	// Fast identity path: no descreen, no resize.
	if !plan.hasDescreen && plan.identityX && plan.identityY {
		if gray {
			for y := 0; y < dstH; y++ {
				if err := checkRowCtx(ctx, y); err != nil {
					return nil, err
				}
				off := grayDst.PixOffset(0, y)
				view.readPreRowGray(y, 0, dstW, grayDst.Pix[off:off+dstW])
			}
			return grayDst, nil
		}
		rowBuf := make([]uint8, dstW*3)
		for y := 0; y < dstH; y++ {
			if err := checkRowCtx(ctx, y); err != nil {
				return nil, err
			}
			view.readPreRowRGB(y, 0, dstW, rowBuf)
			off := rgbaDst.PixOffset(0, y)
			for x := 0; x < dstW; x++ {
				s := x * 3
				d := off + x*4
				rgbaDst.Pix[d] = rowBuf[s]
				rgbaDst.Pix[d+1] = rowBuf[s+1]
				rgbaDst.Pix[d+2] = rowBuf[s+2]
				rgbaDst.Pix[d+3] = 255
			}
		}
		return rgbaDst, nil
	}

	var dKernel [maxDescreenWindow]float32
	if plan.hasDescreen {
		_, dKernel = computeDescreenKernelFromSigma(descreenSigma)
	}

	// Allocate streaming ring buffers once for the planned tile width (< 1 MiB).
	rawRow := make([]uint8, plan.maxRawBandW*channels)
	var descreenRing []uint16
	if plan.hasDescreen {
		descreenRing = make([]uint16, plan.dWindow*plan.maxSrcBandW*channels)
	}
	srcFloatRow := make([]float32, plan.maxSrcBandW*channels)
	var horizTaps []horizTap
	var horizWeights []float32
	if !plan.identityX {
		horizTaps = make([]horizTap, plan.tileDstW)
		horizWeights = make([]float32, plan.tileDstW*(plan.resRadiusX*2+1))
	}
	var resampleRing []float32
	if !plan.identityY || !plan.identityX {
		resampleRing = make([]float32, plan.resWindowY*plan.tileDstW*channels)
	}

	var dRingRow [maxDescreenWindow]int
	var rRingRow [maxResampleWindow]int

	for tileX0 := 0; tileX0 < dstW; tileX0 += plan.tileDstW {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		tileW := min(plan.tileDstW, dstW-tileX0)

		var srcBandX0, srcBandX1 int
		if plan.identityX {
			srcBandX0 = tileX0
			srcBandX1 = tileX0 + tileW
		} else {
			minBase := int(math.Floor((float64(tileX0) + 0.5) * plan.scaleX))
			maxBase := int(math.Floor((float64(tileX0+tileW-1) + 0.5) * plan.scaleX))
			srcBandX0 = clampInt(minBase-plan.resRadiusX, 0, view.preW-1)
			srcBandX1 = clampInt(maxBase+plan.resRadiusX, 0, view.preW-1) + 1
		}
		srcBandW := srcBandX1 - srcBandX0
		rawX0 := max(0, srcBandX0-plan.dRadius)
		rawX1 := min(view.preW, srcBandX1+plan.dRadius)
		rawBandW := rawX1 - rawX0

		for i := range dRingRow {
			dRingRow[i] = -1
		}
		for i := range rRingRow {
			rRingRow[i] = -1
		}

		// Build horizontal resampling tap table for this column tile.
		if !plan.identityX {
			ratioX := math.Max(1.0, plan.scaleX)
			rad := plan.resRadiusX
			writePos := 0
			var merged [maxResampleWindow]float64
			for lx := 0; lx < tileW; lx++ {
				ox := tileX0 + lx
				srcX := (float64(ox) + 0.5) * plan.scaleX
				baseIdx := int(math.Floor(srcX))
				base := float64(baseIdx) + 0.5
				minSx := clampInt(baseIdx-rad, 0, view.preW-1)
				maxSx := clampInt(baseIdx+rad, 0, view.preW-1)
				span := maxSx - minSx + 1
				for i := 0; i < span; i++ {
					merged[i] = 0
				}
				wSum := 0.0
				for k := -rad; k <= rad; k++ {
					w := evalAxisWeight(base+float64(k), srcX, plan.scaleX, ratioX, kernel)
					if math.Abs(w) < 1e-7 {
						continue
					}
					sx := clampInt(baseIdx+k, 0, view.preW-1)
					merged[sx-minSx] += w
					wSum += w
				}
				if math.Abs(wSum) > 1e-6 {
					first := 0
					for first < span && math.Abs(merged[first]) < 1e-12 {
						first++
					}
					last := span - 1
					for last > first && math.Abs(merged[last]) < 1e-12 {
						last--
					}
					count := last - first + 1
					invSum := 1.0 / wSum
					horizTaps[lx] = horizTap{
						startLocal:   (minSx + first) - srcBandX0,
						count:        count,
						weightOffset: writePos,
					}
					for i := 0; i < count; i++ {
						horizWeights[writePos+i] = float32(merged[first+i] * invSum)
					}
					writePos += count
				} else {
					fallbackSx := clampInt(baseIdx, 0, view.preW-1)
					horizTaps[lx] = horizTap{
						startLocal:   fallbackSx - srcBandX0,
						count:        1,
						weightOffset: writePos,
					}
					horizWeights[writePos] = 1.0
					writePos++
				}
			}
		}

		ensureDescreenHorizRow := func(rawY int) []uint16 {
			rawY = clampInt(rawY, 0, view.preH-1)
			slot := rawY % plan.dWindow
			dstSlice := descreenRing[slot*plan.maxSrcBandW*channels : (slot+1)*plan.maxSrcBandW*channels]
			if dRingRow[slot] == rawY {
				return dstSlice
			}
			if gray {
				view.readPreRowGray(rawY, rawX0, rawBandW, rawRow)
				rad := plan.dRadius
				for lx := 0; lx < srcBandW; lx++ {
					gx := srcBandX0 + lx
					var acc float32
					for k := -rad; k <= rad; k++ {
						sx := clampInt(gx+k, 0, view.preW-1) - rawX0
						acc += float32(rawRow[sx]) * dKernel[k+rad]
					}
					dstSlice[lx] = roundClampU16F(acc * 256.0)
				}
			} else {
				view.readPreRowRGB(rawY, rawX0, rawBandW, rawRow)
				rad := plan.dRadius
				for lx := 0; lx < srcBandW; lx++ {
					gx := srcBandX0 + lx
					var accR, accG, accB float32
					for k := -rad; k <= rad; k++ {
						sx := (clampInt(gx+k, 0, view.preW-1) - rawX0) * 3
						w := dKernel[k+rad]
						accR += float32(rawRow[sx]) * w
						accG += float32(rawRow[sx+1]) * w
						accB += float32(rawRow[sx+2]) * w
					}
					o := lx * 3
					dstSlice[o] = roundClampU16F(accR * 256.0)
					dstSlice[o+1] = roundClampU16F(accG * 256.0)
					dstSlice[o+2] = roundClampU16F(accB * 256.0)
				}
			}
			dRingRow[slot] = rawY
			return dstSlice
		}

		fetchSourceFloatRow := func(sy int) []float32 {
			sy = clampInt(sy, 0, view.preH-1)
			out := srcFloatRow[:srcBandW*channels]
			if !plan.hasDescreen {
				if gray {
					view.readPreRowGray(sy, srcBandX0, srcBandW, rawRow)
					for i := 0; i < srcBandW; i++ {
						out[i] = float32(rawRow[i])
					}
				} else {
					view.readPreRowRGB(sy, srcBandX0, srcBandW, rawRow)
					for i := 0; i < srcBandW*3; i++ {
						out[i] = float32(rawRow[i])
					}
				}
				return out
			}
			rad := plan.dRadius
			var rows [maxDescreenWindow][]uint16
			for k := -rad; k <= rad; k++ {
				rows[k+rad] = ensureDescreenHorizRow(sy + k)
			}
			clear(out)
			for t := 0; t < plan.dWindow; t++ {
				tapRow := rows[t]
				w := dKernel[t] * (1.0 / 256.0)
				for i := 0; i < srcBandW*channels; i++ {
					out[i] += float32(tapRow[i]) * w
				}
			}
			for i := 0; i < srcBandW*channels; i++ {
				out[i] = float32(roundClampU8F(out[i]))
			}
			return out
		}

		ensureResampleRingRow := func(sy int) []float32 {
			sy = clampInt(sy, 0, view.preH-1)
			slot := sy % plan.resWindowY
			dstSlice := resampleRing[slot*plan.tileDstW*channels : (slot+1)*plan.tileDstW*channels]
			if rRingRow[slot] == sy {
				return dstSlice
			}
			sRow := fetchSourceFloatRow(sy)
			if plan.identityX {
				copy(dstSlice[:tileW*channels], sRow[:tileW*channels])
			} else if gray {
				for lx := 0; lx < tileW; lx++ {
					tap := horizTaps[lx]
					var acc float32
					for t := 0; t < tap.count; t++ {
						acc += sRow[tap.startLocal+t] * horizWeights[tap.weightOffset+t]
					}
					dstSlice[lx] = acc
				}
			} else {
				for lx := 0; lx < tileW; lx++ {
					tap := horizTaps[lx]
					var accR, accG, accB float32
					for t := 0; t < tap.count; t++ {
						w := horizWeights[tap.weightOffset+t]
						o := (tap.startLocal + t) * 3
						accR += sRow[o] * w
						accG += sRow[o+1] * w
						accB += sRow[o+2] * w
					}
					d := lx * 3
					dstSlice[d] = accR
					dstSlice[d+1] = accG
					dstSlice[d+2] = accB
				}
			}
			rRingRow[slot] = sy
			return dstSlice
		}

		writeFloatRow := func(oy int, row []float32) {
			if gray {
				off := grayDst.PixOffset(tileX0, oy)
				for lx := 0; lx < tileW; lx++ {
					grayDst.Pix[off+lx] = roundClampU8F(row[lx])
				}
			} else {
				off := rgbaDst.PixOffset(tileX0, oy)
				for lx := 0; lx < tileW; lx++ {
					s := lx * 3
					d := off + lx*4
					rgbaDst.Pix[d] = roundClampU8F(row[s])
					rgbaDst.Pix[d+1] = roundClampU8F(row[s+1])
					rgbaDst.Pix[d+2] = roundClampU8F(row[s+2])
					rgbaDst.Pix[d+3] = 255
				}
			}
		}

		var vMerged [maxResampleWindow]float64
		var tapSy [maxResampleWindow]int
		var tapW [maxResampleWindow]float32
		var rowPtrs [maxResampleWindow][]float32
		const chunkPixels = 64
		var chunkBuf [chunkPixels * 3]float32

		for oy := 0; oy < dstH; oy++ {
			if err := checkRowCtx(ctx, oy); err != nil {
				return nil, err
			}
			if plan.identityY {
				if plan.identityX {
					writeFloatRow(oy, fetchSourceFloatRow(oy))
				} else {
					writeFloatRow(oy, ensureResampleRingRow(oy))
				}
				continue
			}

			srcY := (float64(oy) + 0.5) * plan.scaleY
			baseIdx := int(math.Floor(srcY))
			base := float64(baseIdx) + 0.5
			ratioY := math.Max(1.0, plan.scaleY)
			rad := plan.resRadiusY
			minSy := clampInt(baseIdx-rad, 0, view.preH-1)
			maxSy := clampInt(baseIdx+rad, 0, view.preH-1)
			span := maxSy - minSy + 1
			for i := 0; i < span; i++ {
				vMerged[i] = 0
			}
			wSum := 0.0
			for k := -rad; k <= rad; k++ {
				w := evalAxisWeight(base+float64(k), srcY, plan.scaleY, ratioY, kernel)
				if math.Abs(w) < 1e-7 {
					continue
				}
				sy := clampInt(baseIdx+k, 0, view.preH-1)
				vMerged[sy-minSy] += w
				wSum += w
			}
			numTaps := 0
			if math.Abs(wSum) > 1e-6 {
				invSum := 1.0 / wSum
				for i := 0; i < span; i++ {
					if math.Abs(vMerged[i]) < 1e-12 {
						continue
					}
					tapSy[numTaps] = minSy + i
					tapW[numTaps] = float32(vMerged[i] * invSum)
					numTaps++
				}
			}
			if numTaps == 0 {
				tapSy[0] = clampInt(baseIdx, 0, view.preH-1)
				tapW[0] = 1.0
				numTaps = 1
			}
			for t := 0; t < numTaps; t++ {
				rowPtrs[t] = ensureResampleRingRow(tapSy[t])
			}

			for startX := 0; startX < tileW; startX += chunkPixels {
				cw := min(chunkPixels, tileW-startX)
				cf := cw * channels
				clear(chunkBuf[:cf])
				for t := 0; t < numTaps; t++ {
					srcSlice := rowPtrs[t][startX*channels : startX*channels+cf]
					w := tapW[t]
					for j := 0; j < cf; j++ {
						chunkBuf[j] += srcSlice[j] * w
					}
				}
				if gray {
					off := grayDst.PixOffset(tileX0+startX, oy)
					for j := 0; j < cw; j++ {
						grayDst.Pix[off+j] = roundClampU8F(chunkBuf[j])
					}
				} else {
					off := rgbaDst.PixOffset(tileX0+startX, oy)
					for j := 0; j < cw; j++ {
						s := j * 3
						d := off + j*4
						rgbaDst.Pix[d] = roundClampU8F(chunkBuf[s])
						rgbaDst.Pix[d+1] = roundClampU8F(chunkBuf[s+1])
						rgbaDst.Pix[d+2] = roundClampU8F(chunkBuf[s+2])
						rgbaDst.Pix[d+3] = 255
					}
				}
			}
		}
	}

	if gray {
		return grayDst, nil
	}
	return rgbaDst, nil
}

// applyAntiRainbowRGB applies the 5-point Kaleido cross softening filter
// (8*center + left + right + top + bottom + 6) / 12 in-place via a 3-row ring buffer.
func applyAntiRainbowRGB(ctx context.Context, img *image.RGBA) error {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil
	}
	rowBytes := w * 3
	ring := make([]uint8, 3*rowBytes)
	ringRow := [3]int{-1, -1, -1}

	loadRow := func(y int) []uint8 {
		y = clampInt(y, 0, h-1)
		slot := y % 3
		dst := ring[slot*rowBytes : (slot+1)*rowBytes]
		if ringRow[slot] == y {
			return dst
		}
		off := img.PixOffset(b.Min.X, b.Min.Y+y)
		for x := 0; x < w; x++ {
			s := off + x*4
			d := x * 3
			dst[d] = img.Pix[s]
			dst[d+1] = img.Pix[s+1]
			dst[d+2] = img.Pix[s+2]
		}
		ringRow[slot] = y
		return dst
	}

	for y := 0; y < h; y++ {
		if err := checkRowCtx(ctx, y); err != nil {
			return err
		}
		// Pre-load top, center, and bottom before overwriting row y in-place.
		top := loadRow(y - 1)
		cur := loadRow(y)
		bot := loadRow(y + 1)

		off := img.PixOffset(b.Min.X, b.Min.Y+y)
		for x := 0; x < w; x++ {
			cOff := x * 3
			lOff := max(0, x-1) * 3
			rOff := min(w-1, x+1) * 3
			d := off + x*4
			for ch := 0; ch < 3; ch++ {
				sum := 8*int(cur[cOff+ch]) + int(cur[lOff+ch]) + int(cur[rOff+ch]) + int(top[cOff+ch]) + int(bot[cOff+ch])
				img.Pix[d+ch] = uint8((sum + 6) / 12)
			}
			img.Pix[d+3] = 255
		}
	}
	return nil
}

// EstimateUSMScratchBytes reports the exact streaming scratch heap bytes used
// by target-space BT.709 USM sharpening for given dimensions.
func EstimateUSMScratchBytes(dstW, dstH, channels int, usmRadius float64) int {
	if dstW <= 0 || dstH <= 0 || channels <= 0 {
		return 0
	}
	uRad, _ := computeUSMKernel(usmRadius)
	uWin := uRad*2 + 1
	tileW := min(dstW, 4096)
	if dstW > 4096 {
		tileW = 2048
	}
	haloW := min(dstW, tileW+2*uRad)
	// lumaRing (uWin * tileW * 4) + pixRing ((uRad+1) * tileW * channels) + stageLuma (haloW * 4)
	total := uWin*tileW*4 + (uRad+1)*tileW*channels + haloW*4
	if dstW > tileW {
		// Two narrow left-halo ping-pong strips for seamless multi-tile in-place sharpening.
		total += 2 * uRad * dstH * channels
	}
	return total
}

// applyUSMGray applies separable 1D Gaussian BT.709 USM sharpening in-place on *image.Gray
// using a 2R+1 row rolling luma ring buffer (< 1 MiB scratch).
func applyUSMGray(ctx context.Context, img *image.Gray, amount int, radius float64, threshold int) error {
	if amount <= 0 {
		return nil
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil
	}
	uRad, uKernel := computeUSMKernel(radius)
	uWin := uRad*2 + 1
	gain := float32(amount) / 100.0
	cutoff := float32(threshold)

	tileWMax := w
	if w > 4096 {
		tileWMax = 2048
	}
	lumaRing := make([]float32, uWin*tileWMax)
	pixSlots := uRad + 1
	pixRing := make([]uint8, pixSlots*tileWMax)
	rowLuma := make([]float32, min(w, tileWMax+2*uRad))
	var savedLeftHalo []uint8
	var nextLeftHalo []uint8
	if w > tileWMax {
		savedLeftHalo = make([]uint8, h*uRad)
		nextLeftHalo = make([]uint8, h*uRad)
	}

	var lumaRingRow [maxUSMWindow]int
	var lumaRowPtrs [maxUSMWindow][]float32

	for tileX0 := 0; tileX0 < w; tileX0 += tileWMax {
		tileW := min(tileWMax, w-tileX0)
		haloX0 := max(0, tileX0-uRad)
		haloX1 := min(w, tileX0+tileW+uRad)
		haloW := haloX1 - haloX0
		hasSavedLeft := tileX0 > 0
		hasNextTile := tileX0+tileW < w

		// Preserve right border of this tile before in-place overwrite so next tile reads unsharpened pixels.
		if hasNextTile {
			srcColStart := tileX0 + tileW - uRad
			for y := 0; y < h; y++ {
				if err := checkRowCtx(ctx, y); err != nil {
					return err
				}
				rowOff := img.PixOffset(b.Min.X, b.Min.Y+y)
				for c := 0; c < uRad; c++ {
					cx := clampInt(srcColStart+c, 0, w-1)
					nextLeftHalo[y*uRad+c] = img.Pix[rowOff+cx]
				}
			}
		}

		for i := range lumaRingRow {
			lumaRingRow[i] = -1
		}

		ensureLumaRow := func(ry int) []float32 {
			ry = clampInt(ry, 0, h-1)
			slot := ry % uWin
			dstLuma := lumaRing[slot*tileWMax : slot*tileWMax+tileW]
			if lumaRingRow[slot] == ry {
				return dstLuma
			}
			rowOff := img.PixOffset(b.Min.X, b.Min.Y+ry)
			for lx := 0; lx < haloW; lx++ {
				gx := haloX0 + lx
				var pv uint8
				if hasSavedLeft && gx < tileX0 {
					pv = savedLeftHalo[ry*uRad+(gx-(tileX0-uRad))]
				} else {
					pv = img.Pix[rowOff+gx]
				}
				rowLuma[lx] = float32(pv)
			}
			// Save unsharpened center pixels for this row.
			pSlot := ry % pixSlots
			pDst := pixRing[pSlot*tileWMax : pSlot*tileWMax+tileW]
			copy(pDst, img.Pix[rowOff+tileX0:rowOff+tileX0+tileW])

			for dx := 0; dx < tileW; dx++ {
				gx := tileX0 + dx
				var sum float32
				for k := -uRad; k <= uRad; k++ {
					sx := clampInt(gx+k, 0, w-1) - haloX0
					sum += rowLuma[sx] * uKernel[k+uRad]
				}
				dstLuma[dx] = sum
			}
			lumaRingRow[slot] = ry
			return dstLuma
		}

		for oy := 0; oy < h; oy++ {
			if err := checkRowCtx(ctx, oy); err != nil {
				return err
			}
			for dy := -uRad; dy <= uRad; dy++ {
				lumaRowPtrs[dy+uRad] = ensureLumaRow(oy + dy)
			}
			centerRow := pixRing[(oy%pixSlots)*tileWMax : (oy%pixSlots)*tileWMax+tileW]
			outOff := img.PixOffset(b.Min.X+tileX0, b.Min.Y+oy)
			for dx := 0; dx < tileW; dx++ {
				var blur float32
				for t := 0; t < uWin; t++ {
					blur += lumaRowPtrs[t][dx] * uKernel[t]
				}
				c := float32(centerRow[dx])
				delta := c - blur
				if delta > cutoff || delta < -cutoff {
					img.Pix[outOff+dx] = roundClampU8F(c + delta*gain)
				} else {
					img.Pix[outOff+dx] = centerRow[dx]
				}
			}
		}

		if hasNextTile {
			savedLeftHalo, nextLeftHalo = nextLeftHalo, savedLeftHalo
		}
	}
	return nil
}

// applyUSMRGBA applies separable 1D Gaussian BT.709 USM sharpening in-place on opaque *image.RGBA
// using a 2R+1 row rolling luma ring buffer (< 1 MiB scratch).
func applyUSMRGBA(ctx context.Context, img *image.RGBA, amount int, radius float64, threshold int) error {
	if amount <= 0 {
		return nil
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil
	}
	uRad, uKernel := computeUSMKernel(radius)
	uWin := uRad*2 + 1
	gain := float32(amount) / 100.0
	cutoff := float32(threshold)

	tileWMax := w
	if w > 4096 {
		tileWMax = 2048
	}
	lumaRing := make([]float32, uWin*tileWMax)
	pixSlots := uRad + 1
	pixRing := make([]uint8, pixSlots*tileWMax*3)
	rowLuma := make([]float32, min(w, tileWMax+2*uRad))
	var savedLeftHalo []uint8
	var nextLeftHalo []uint8
	if w > tileWMax {
		savedLeftHalo = make([]uint8, h*uRad*3)
		nextLeftHalo = make([]uint8, h*uRad*3)
	}

	var lumaRingRow [maxUSMWindow]int
	var lumaRowPtrs [maxUSMWindow][]float32

	for tileX0 := 0; tileX0 < w; tileX0 += tileWMax {
		tileW := min(tileWMax, w-tileX0)
		haloX0 := max(0, tileX0-uRad)
		haloX1 := min(w, tileX0+tileW+uRad)
		haloW := haloX1 - haloX0
		hasSavedLeft := tileX0 > 0
		hasNextTile := tileX0+tileW < w

		if hasNextTile {
			srcColStart := tileX0 + tileW - uRad
			for y := 0; y < h; y++ {
				if err := checkRowCtx(ctx, y); err != nil {
					return err
				}
				rowOff := img.PixOffset(b.Min.X, b.Min.Y+y)
				for c := 0; c < uRad; c++ {
					cx := clampInt(srcColStart+c, 0, w-1)
					s := rowOff + cx*4
					d := (y*uRad + c) * 3
					nextLeftHalo[d] = img.Pix[s]
					nextLeftHalo[d+1] = img.Pix[s+1]
					nextLeftHalo[d+2] = img.Pix[s+2]
				}
			}
		}

		for i := range lumaRingRow {
			lumaRingRow[i] = -1
		}

		ensureLumaRow := func(ry int) []float32 {
			ry = clampInt(ry, 0, h-1)
			slot := ry % uWin
			dstLuma := lumaRing[slot*tileWMax : slot*tileWMax+tileW]
			if lumaRingRow[slot] == ry {
				return dstLuma
			}
			rowOff := img.PixOffset(b.Min.X, b.Min.Y+ry)
			for lx := 0; lx < haloW; lx++ {
				gx := haloX0 + lx
				var r, g, bl uint8
				if hasSavedLeft && gx < tileX0 {
					s := (ry*uRad + (gx - (tileX0 - uRad))) * 3
					r, g, bl = savedLeftHalo[s], savedLeftHalo[s+1], savedLeftHalo[s+2]
				} else {
					s := rowOff + gx*4
					r, g, bl = img.Pix[s], img.Pix[s+1], img.Pix[s+2]
				}
				rowLuma[lx] = 0.2126*float32(r) + 0.7152*float32(g) + 0.0722*float32(bl)
			}
			pSlot := ry % pixSlots
			pDst := pixRing[pSlot*tileWMax*3 : pSlot*tileWMax*3+tileW*3]
			for dx := 0; dx < tileW; dx++ {
				s := rowOff + (tileX0+dx)*4
				d := dx * 3
				pDst[d] = img.Pix[s]
				pDst[d+1] = img.Pix[s+1]
				pDst[d+2] = img.Pix[s+2]
			}
			for dx := 0; dx < tileW; dx++ {
				gx := tileX0 + dx
				var sum float32
				for k := -uRad; k <= uRad; k++ {
					sx := clampInt(gx+k, 0, w-1) - haloX0
					sum += rowLuma[sx] * uKernel[k+uRad]
				}
				dstLuma[dx] = sum
			}
			lumaRingRow[slot] = ry
			return dstLuma
		}

		for oy := 0; oy < h; oy++ {
			if err := checkRowCtx(ctx, oy); err != nil {
				return err
			}
			for dy := -uRad; dy <= uRad; dy++ {
				lumaRowPtrs[dy+uRad] = ensureLumaRow(oy + dy)
			}
			centerRow := pixRing[(oy%pixSlots)*tileWMax*3 : (oy%pixSlots)*tileWMax*3+tileW*3]
			outOff := img.PixOffset(b.Min.X+tileX0, b.Min.Y+oy)
			for dx := 0; dx < tileW; dx++ {
				var blur float32
				for t := 0; t < uWin; t++ {
					blur += lumaRowPtrs[t][dx] * uKernel[t]
				}
				c := dx * 3
				rF := float32(centerRow[c])
				gF := float32(centerRow[c+1])
				bF := float32(centerRow[c+2])
				luma := 0.2126*rF + 0.7152*gF + 0.0722*bF
				delta := luma - blur
				d := outOff + dx*4
				if delta > cutoff || delta < -cutoff {
					adj := delta * gain
					img.Pix[d] = roundClampU8F(rF + adj)
					img.Pix[d+1] = roundClampU8F(gF + adj)
					img.Pix[d+2] = roundClampU8F(bF + adj)
				} else {
					img.Pix[d] = centerRow[c]
					img.Pix[d+1] = centerRow[c+1]
					img.Pix[d+2] = centerRow[c+2]
				}
				img.Pix[d+3] = 255
			}
		}

		if hasNextTile {
			savedLeftHalo, nextLeftHalo = nextLeftHalo, savedLeftHalo
		}
	}
	return nil
}

func computeLevelBias(p2, t float64) float64 {
	p := clamp01(p2)
	if p < 0.05 {
		p = 0.05
	} else if p > 0.95 {
		p = 0.95
	}
	x := clamp01(t)
	if x <= p {
		return (x * (1.0 - p)) / p
	}
	return ((x-p)*p)/(1.0-p) + (1.0 - p)
}

func evaluateManualLevels(v float64, lvl Levels) float64 {
	black := lvl.Black / 100.0
	white := lvl.White / 100.0
	span := math.Max(0.0001, white-black)
	stretched := clamp01((clamp01(v) - black) / span)
	return clamp01(computeLevelBias(lvl.Center/100.0, stretched))
}

func computeAutoLevelsBounds(counts [256]int, totalPixels int) (low, high int) {
	budget := totalPixels / 100
	for n := 0; low < 255 && n+counts[low] <= budget; low++ {
		n += counts[low]
	}
	for n := 0; high < 255 && n+counts[255-high] <= budget; high++ {
		n += counts[255-high]
	}
	// Cap stretching at 24 on each end to preserve soft tones and flat art.
	low = min(low, 24)
	high = 255 - min(high, 24)
	if high <= low {
		return 0, 255
	}
	return low, high
}

func buildMergedToneLUT(autoLevels bool, autoLow, autoHigh int, lvl Levels, gamma float64, includeInvert bool) [256]uint8 {
	hasManual := !lvl.IsIdentity()
	hasGamma := math.Abs(gamma-1.0) > 1e-6
	var lut [256]uint8
	for i := range lut {
		var v float64
		if autoLevels {
			v = clamp01(float64(i-autoLow) / float64(autoHigh-autoLow))
		} else {
			v = float64(i) / 255.0
		}
		if hasManual {
			v = evaluateManualLevels(v, lvl)
		}
		if hasGamma {
			v = math.Pow(v, gamma)
		}
		if includeInvert {
			v = 1.0 - v
		}
		lut[i] = roundClampU8(255.0 * clamp01(v))
	}
	return lut
}

func needsToneLUT(p Params) bool {
	return p.AutoLevels || p.HasNonIdentityLevels() || math.Abs(p.Gamma-1.0) > 1e-6 || p.Invert
}

// applyToneLUTGray applies the merged 256B levels + gamma + invert LUT in-place.
func applyToneLUTGray(ctx context.Context, img *image.Gray, p Params) error {
	if !needsToneLUT(p) {
		return nil
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	autoLow, autoHigh := 0, 255
	if p.AutoLevels {
		var counts [256]int
		for y := 0; y < h; y++ {
			if err := checkRowCtx(ctx, y); err != nil {
				return err
			}
			off := img.PixOffset(b.Min.X, b.Min.Y+y)
			for x := 0; x < w; x++ {
				counts[img.Pix[off+x]]++
			}
		}
		autoLow, autoHigh = computeAutoLevelsBounds(counts, w*h)
	}
	lut := buildMergedToneLUT(p.AutoLevels, autoLow, autoHigh, p.Levels, p.Gamma, p.Invert)
	for y := 0; y < h; y++ {
		if err := checkRowCtx(ctx, y); err != nil {
			return err
		}
		off := img.PixOffset(b.Min.X, b.Min.Y+y)
		for x := 0; x < w; x++ {
			img.Pix[off+x] = lut[img.Pix[off+x]]
		}
	}
	return nil
}

// applyToneLUTRGBA applies the merged 256B luminance LUT using hue-preserving
// proportional luminance scaling on RGB pixels, followed by RGB inversion when invert=1.
func applyToneLUTRGBA(ctx context.Context, img *image.RGBA, p Params) error {
	if !needsToneLUT(p) {
		return nil
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	hasLumCurve := p.AutoLevels || p.HasNonIdentityLevels() || math.Abs(p.Gamma-1.0) > 1e-6
	autoLow, autoHigh := 0, 255
	if p.AutoLevels {
		var counts [256]int
		for y := 0; y < h; y++ {
			if err := checkRowCtx(ctx, y); err != nil {
				return err
			}
			off := img.PixOffset(b.Min.X, b.Min.Y+y)
			for x := 0; x < w; x++ {
				s := off + x*4
				counts[lumaBT709U8(img.Pix[s], img.Pix[s+1], img.Pix[s+2])]++
			}
		}
		autoLow, autoHigh = computeAutoLevelsBounds(counts, w*h)
	}
	lumLUT := buildMergedToneLUT(p.AutoLevels, autoLow, autoHigh, p.Levels, p.Gamma, false)
	for y := 0; y < h; y++ {
		if err := checkRowCtx(ctx, y); err != nil {
			return err
		}
		off := img.PixOffset(b.Min.X, b.Min.Y+y)
		for x := 0; x < w; x++ {
			s := off + x*4
			r, g, bl := img.Pix[s], img.Pix[s+1], img.Pix[s+2]
			if hasLumCurve {
				yIn := lumaBT709U8(r, g, bl)
				yOut := lumLUT[yIn]
				if yIn == 0 {
					r, g, bl = yOut, yOut, yOut
				} else if yOut != yIn {
					scale := float64(yOut) / float64(yIn)
					r = roundClampU8(float64(r) * scale)
					g = roundClampU8(float64(g) * scale)
					bl = roundClampU8(float64(bl) * scale)
				}
			}
			if p.Invert {
				r = 255 - r
				g = 255 - g
				bl = 255 - bl
			}
			img.Pix[s] = r
			img.Pix[s+1] = g
			img.Pix[s+2] = bl
			img.Pix[s+3] = 255
		}
	}
	return nil
}

// applyDitherFloyd16 quantizes *image.Gray to the 16-level e-ink palette {0,17,...,255}
// using Floyd-Steinberg error diffusion with only 2 integer error rows.
func applyDitherFloyd16(ctx context.Context, img *image.Gray) error {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil
	}
	curErr := make([]int32, w+2)
	nextErr := make([]int32, w+2)

	for y := 0; y < h; y++ {
		if err := checkRowCtx(ctx, y); err != nil {
			return err
		}
		clear(nextErr)
		off := img.PixOffset(b.Min.X, b.Min.Y+y)
		for x := 0; x < w; x++ {
			orig := img.Pix[off+x]
			// Keep pure white (255) and pure black (0) paper/ink backgrounds spotless.
			if orig == 0 || orig == 255 {
				continue
			}
			// Round fixed-point (x16) accumulated error to nearest integer.
			e := curErr[x+1]
			var adj int32
			if e >= 0 {
				adj = (e + 8) >> 4
			} else {
				adj = -((-e + 8) >> 4)
			}
			val := clampInt(int(orig)+int(adj), 0, 255)
			q := (val + 8) / 17
			out := q * 17
			img.Pix[off+x] = uint8(out)

			quantErr := int32(val - out)
			if quantErr != 0 {
				curErr[x+2] += quantErr * 7
				nextErr[x] += quantErr * 3
				nextErr[x+1] += quantErr * 5
				nextErr[x+2] += quantErr
			}
		}
		curErr, nextErr = nextErr, curErr
	}
	return nil
}

// applyDitherAtkinson16 quantizes *image.Gray to the 16-level e-ink palette {0,17,...,255}
// using Bill Atkinson error diffusion (6/8 total error diffused across 6 neighbors via 3
// lightweight rolling integer rows, < 40 KiB scratch at max edge) while keeping pure 0/255
// paper and solid ink regions spotless.
func applyDitherAtkinson16(ctx context.Context, img *image.Gray) error {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil
	}
	curErr := make([]int32, w+4)
	nextErr1 := make([]int32, w+4)
	nextErr2 := make([]int32, w+4)

	for y := 0; y < h; y++ {
		if err := checkRowCtx(ctx, y); err != nil {
			return err
		}
		clear(nextErr2)
		off := img.PixOffset(b.Min.X, b.Min.Y+y)
		for x := 0; x < w; x++ {
			orig := img.Pix[off+x]
			if orig == 0 || orig == 255 {
				continue
			}
			// Accumulated error is stored in 1/8 fixed-point units; round symmetrically with >> 3.
			e := curErr[x+2]
			var adj int32
			if e >= 0 {
				adj = (e + 4) >> 3
			} else {
				adj = -((-e + 4) >> 3)
			}
			val := clampInt(int(orig)+int(adj), 0, 255)
			q := (val + 8) / 17
			out := q * 17
			img.Pix[off+x] = uint8(out)

			quantErr := int32(val - out)
			if quantErr != 0 {
				curErr[x+3] += quantErr   // (x+1, y)
				curErr[x+4] += quantErr   // (x+2, y)
				nextErr1[x+1] += quantErr // (x-1, y+1)
				nextErr1[x+2] += quantErr // (x,   y+1)
				nextErr1[x+3] += quantErr // (x+1, y+1)
				nextErr2[x+2] += quantErr // (x,   y+2)
			}
		}
		curErr, nextErr1, nextErr2 = nextErr1, nextErr2, curErr
	}
	return nil
}

var bayer4x4 = [4][4]int{
	{0, 8, 2, 10},
	{12, 4, 14, 6},
	{3, 11, 1, 9},
	{15, 7, 13, 5},
}

// applyDitherBayer16 quantizes *image.Gray to the 16-level e-ink palette {0,17,...,255}
// using a 4x4 ordered Bayer threshold matrix with exact preservation of palette levels.
func applyDitherBayer16(ctx context.Context, img *image.Gray) error {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil
	}
	for y := 0; y < h; y++ {
		if err := checkRowCtx(ctx, y); err != nil {
			return err
		}
		rowMat := &bayer4x4[y&3]
		off := img.PixOffset(b.Min.X, b.Min.Y+y)
		for x := 0; x < w; x++ {
			v := int(img.Pix[off+x])
			lo := v / 17
			rem := v - lo*17
			if rem > 0 && lo < 15 && rem*16 > rowMat[x&3]*17+8 {
				lo++
			}
			img.Pix[off+x] = uint8(lo * 17)
		}
	}
	return nil
}
