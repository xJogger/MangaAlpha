package einkimg

import (
	"encoding/hex"
	"encoding/json"
	"image"
	"image/color"
	"math"
	"os"
	"path/filepath"
	"sort"
	"testing"
)

type pointF struct {
	X, Y float64
}

// syntheticTargetLayout records exact deterministic zone boundaries and fine stroke
// center coordinates for the three-zone B4 quantitative quality gate chart.
type syntheticTargetLayout struct {
	W, H int

	// Zone A (top-left quadrant): high-contrast 1px / 2px / 3px pure-black strokes on pure white.
	ZoneA image.Rectangle
	// Recorded 1D single-line stroke sample points in source coordinates, grouped by stroke thickness (1, 2, 3 px).
	StrokeSamples map[int][]image.Point
	// Recorded intersecting H+V stroke-core sample points (kanji/glyph crossings), isomorphic to Web B4 chart.
	IntersectionSamples map[int][]pointF

	// Zone B (top-right quadrant): 45-degree periodic halftone screentones (left half P=3, right half P=4).
	ZoneB image.Rectangle

	// Zone C (bottom half): 0..255 horizontal linear gradient ramp framed by 64px pure-white and pure-black pads.
	ZoneC          image.Rectangle
	WhiteBenchmark image.Rectangle
	BlackBenchmark image.Rectangle
	RampRect       image.Rectangle
}

// buildB4SyntheticTarget deterministically generates the three-zone B4 chart in pure Go
// (zero checked-in binary fixtures).
func buildB4SyntheticTarget(w, h int) (*image.Gray, syntheticTargetLayout) {
	img := image.NewGray(image.Rect(0, 0, w, h))
	for i := range img.Pix {
		img.Pix[i] = 255
	}

	midX := w / 2
	midY := h / 2

	layout := syntheticTargetLayout{
		W:                   w,
		H:                   h,
		ZoneA:               image.Rect(0, 0, midX, midY),
		StrokeSamples:       map[int][]image.Point{1: nil, 2: nil, 3: nil},
		IntersectionSamples: map[int][]pointF{1: nil, 2: nil, 3: nil},
		ZoneB:               image.Rect(midX, 0, w, midY),
		ZoneC:               image.Rect(0, midY, w, h),
	}

	setBlack := func(x, y int) {
		if x >= 0 && x < w && y >= 0 && y < h {
			img.Pix[img.PixOffset(x, y)] = 0
		}
	}

	// Zone A: High-contrast 1px / 2px / 3px intersecting H+V stroke grids (kanji/glyph cores)
	// plus 1D horizontal, vertical, and 45-degree diagonal strokes on pure white
	// (spacing >= 16px >= 6px so neighboring strokes never physically alias).
	pad := 24
	blockW := (midX - pad*2) / 4
	blockH := (midY - pad*2) / 3
	thicknesses := []int{1, 2, 3}
	const strokePitch = 16
	const gridStep = 24
	for rowIdx, thickness := range thicknesses {
		by0 := pad + rowIdx*blockH
		by1 := by0 + blockH - 12

		// Column 0: intersecting horizontal + vertical stroke grid (isomorphic to Web B4 Zone A)
		ix0 := pad
		ix1 := ix0 + blockW - 12
		var gridXs []int
		for cx := ix0 + 10; cx+thickness < ix1-10; cx += gridStep {
			gridXs = append(gridXs, cx)
			for y := by0 + 8; y < by1-8; y++ {
				for dx := 0; dx < thickness; dx++ {
					setBlack(cx+dx, y)
				}
			}
		}
		for cy := by0 + 12; cy+thickness < by1-12; cy += gridStep {
			for x := ix0 + 8; x < ix1-8; x++ {
				for dy := 0; dy < thickness; dy++ {
					setBlack(x, cy+dy)
				}
			}
			for _, cx := range gridXs {
				layout.IntersectionSamples[thickness] = append(layout.IntersectionSamples[thickness], pointF{
					X: float64(cx) + float64(thickness-1)*0.5,
					Y: float64(cy) + float64(thickness-1)*0.5,
				})
			}
		}

		// Column 1: 1D horizontal strokes
		hx0 := pad + blockW
		hx1 := hx0 + blockW - 12
		for y := by0 + 16; y+thickness < by1-16; y += strokePitch {
			for dy := 0; dy < thickness; dy++ {
				for x := hx0 + 8; x < hx1-8; x++ {
					setBlack(x, y+dy)
				}
			}
			cy := y + thickness/2
			for x := hx0 + 20; x < hx1-20; x += 24 {
				layout.StrokeSamples[thickness] = append(layout.StrokeSamples[thickness], image.Pt(x, cy))
			}
		}

		// Column 2: 1D vertical strokes
		vx0 := pad + 2*blockW
		vx1 := vx0 + blockW - 12
		for x := vx0 + 16; x+thickness < vx1-16; x += strokePitch {
			for dx := 0; dx < thickness; dx++ {
				for y := by0 + 8; y < by1-8; y++ {
					setBlack(x+dx, y)
				}
			}
			cx := x + thickness/2
			for y := by0 + 20; y < by1-20; y += 24 {
				layout.StrokeSamples[thickness] = append(layout.StrokeSamples[thickness], image.Pt(cx, y))
			}
		}

		// Column 3: 45-degree diagonal strokes with full thickness x thickness brush
		dx0 := pad + 3*blockW
		dx1 := dx0 + blockW - 12
		diagSpan := min(dx1-dx0-16, by1-by0-16)
		const diagPitch = 20
		for offset := -diagSpan / 2; offset <= diagSpan/2; offset += diagPitch {
			for t := 0; t < diagSpan; t++ {
				baseX := dx0 + 8 + t
				baseY := by0 + 8 + t + offset
				if baseX < dx0+8 || baseX+thickness >= dx1-8 || baseY < by0+8 || baseY+thickness >= by1-8 {
					continue
				}
				for dy := 0; dy < thickness; dy++ {
					for dx := 0; dx < thickness; dx++ {
						setBlack(baseX+dx, baseY+dy)
					}
				}
				if t%24 == 12 {
					layout.StrokeSamples[thickness] = append(layout.StrokeSamples[thickness], image.Pt(baseX+thickness/2, baseY+thickness/2))
				}
			}
		}
	}

	// Zone B: 45-degree halftone periodic dots (left half period=3px, right half period=4px).
	zoneBMidX := midX + (w-midX)/2
	for y := 0; y < midY; y++ {
		off := img.PixOffset(0, y)
		for x := midX; x < zoneBMidX; x++ {
			if (x+y)%3 == 0 {
				img.Pix[off+x] = 0
			}
		}
		for x := zoneBMidX; x < w; x++ {
			if (x+y)%4 == 0 {
				img.Pix[off+x] = 0
			}
		}
	}

	// Zone C: 64px pure-white & pure-black paper/ink benchmark frames surrounding a 0..255 horizontal linear ramp.
	const border = 64
	layout.WhiteBenchmark = image.Rect(0, midY, w, midY+border)
	layout.BlackBenchmark = image.Rect(0, h-border, w, h)
	layout.RampRect = image.Rect(border, midY+border, w-border, h-border)

	// Pure-white top/left border (already 255), pure-black bottom border and right-side pad.
	for y := layout.BlackBenchmark.Min.Y; y < layout.BlackBenchmark.Max.Y; y++ {
		off := img.PixOffset(0, y)
		for x := 0; x < w; x++ {
			img.Pix[off+x] = 0
		}
	}
	for y := layout.RampRect.Min.Y; y < layout.RampRect.Max.Y; y++ {
		off := img.PixOffset(0, y)
		for x := layout.RampRect.Max.X; x < w; x++ {
			img.Pix[off+x] = 0
		}
		rampW := layout.RampRect.Dx()
		for x := layout.RampRect.Min.X; x < layout.RampRect.Max.X; x++ {
			t := float64(x-layout.RampRect.Min.X) / float64(max(1, rampW-1))
			img.Pix[off+x] = roundClampU8(t * 255.0)
		}
	}

	return img, layout
}

func percentileFloat64(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	if p <= 0 {
		return sorted[0]
	}
	if p >= 1 {
		return sorted[len(sorted)-1]
	}
	idx := int(math.Floor(p * float64(len(sorted)-1)))
	return sorted[clampInt(idx, 0, len(sorted)-1)]
}

func percentileInt(sorted []int, p float64) int {
	if len(sorted) == 0 {
		return 0
	}
	if p <= 0 {
		return sorted[0]
	}
	if p >= 1 {
		return sorted[len(sorted)-1]
	}
	idx := int(math.Floor(p * float64(len(sorted)-1)))
	return sorted[clampInt(idx, 0, len(sorted)-1)]
}

func measureZoneAGradientP95(img *image.Gray, rect image.Rectangle) float64 {
	b := rect.Intersect(img.Bounds())
	if b.Dx() < 3 || b.Dy() < 3 {
		return 0
	}
	grads := make([]float64, 0, (b.Dx()-2)*(b.Dy()-2))
	for y := b.Min.Y + 1; y < b.Max.Y-1; y++ {
		rowPrev := img.PixOffset(0, y-1)
		rowCur := img.PixOffset(0, y)
		rowNext := img.PixOffset(0, y+1)
		for x := b.Min.X + 1; x < b.Max.X-1; x++ {
			gx := float64(img.Pix[rowCur+x+1]) - float64(img.Pix[rowCur+x-1])
			gy := float64(img.Pix[rowNext+x]) - float64(img.Pix[rowPrev+x])
			grads = append(grads, math.Hypot(gx, gy)*0.5)
		}
	}
	sort.Float64s(grads)
	return percentileFloat64(grads, 0.95)
}

func measureBlockMeanStdDev8x8(img *image.Gray, rect image.Rectangle) float64 {
	b := rect.Intersect(img.Bounds())
	var means []float64
	for y0 := b.Min.Y; y0+8 <= b.Max.Y; y0 += 8 {
		for x0 := b.Min.X; x0+8 <= b.Max.X; x0 += 8 {
			sum := 0.0
			for dy := 0; dy < 8; dy++ {
				off := img.PixOffset(x0, y0+dy)
				for dx := 0; dx < 8; dx++ {
					sum += float64(img.Pix[off+dx])
				}
			}
			means = append(means, sum/64.0)
		}
	}
	if len(means) == 0 {
		return 0
	}
	avg := 0.0
	for _, m := range means {
		avg += m
	}
	avg /= float64(len(means))
	varSq := 0.0
	for _, m := range means {
		d := m - avg
		varSq += d * d
	}
	return math.Sqrt(varSq / float64(len(means)))
}

func TestSharpnessGateB4_1_Near1To1PassthroughAndIdentity(t *testing.T) {
	// 1. Verify ResolveScaleAdaptiveSpatial completely bypasses descreen & USM for r >= 0.85.
	for _, tc := range []struct {
		name                   string
		srcW, srcH, dstW, dstH int
	}{
		{"r=1.00", 1200, 1600, 1200, 1600},
		{"r=0.88", 1280, 1706, 1128, 1504},
		{"r=0.85_boundary", 1000, 1000, 850, 850},
		{"upscale_1.25", 1000, 1000, 1250, 1250},
	} {
		effSigma, hasDescreen, effUSM := ResolveScaleAdaptiveSpatial(tc.srcW, tc.srcH, tc.dstW, tc.dstH, 25, 40, true)
		if effSigma != 0 || hasDescreen || effUSM != 0 {
			t.Fatalf("%s: ResolveScaleAdaptiveSpatial = (%v, %v, %d), want (0, false, 0)",
				tc.name, effSigma, hasDescreen, effUSM)
		}
	}

	// 2. r = 1.00 (1200x1600 -> 1200x1600) pure spatial path must be exact 0 LSB bit-identical.
	target1200, _ := buildB4SyntheticTarget(1200, 1600)
	pSpatial, _ := ExpandPreset(PresetCrispBW)
	pSpatial.Crop = false
	pSpatial.AutoLevels = false
	pSpatial.Dither = DitherNone

	rendered1x, err := RenderRegion(t.Context(), target1200, target1200.Bounds(), 1200, 1600, pSpatial)
	if err != nil {
		t.Fatalf("RenderRegion 1:1: %v", err)
	}
	gray1x := rendered1x.(*image.Gray)
	maxAbsDiff := 0
	for i := range target1200.Pix {
		d := int(target1200.Pix[i]) - int(gray1x.Pix[i])
		if d < 0 {
			d = -d
		}
		if d > maxAbsDiff {
			maxAbsDiff = d
		}
	}
	if maxAbsDiff != 0 {
		t.Fatalf("B4-1 r=1.00 pure spatial maxAbsDiff = %d, want 0 LSB exact identity", maxAbsDiff)
	}

	// 3. r = 0.88 (1280x1706 -> 1128x1504): adaptive must be bit-identical to pure Mitchell
	//    (zero descreen/USM overhead), and Zone A stroke center minLuma <= 5.
	target1280, layout1280 := buildB4SyntheticTarget(1280, 1706)
	rendered088, err := RenderRegion(t.Context(), target1280, target1280.Bounds(), 1128, 1504, pSpatial)
	if err != nil {
		t.Fatalf("RenderRegion r=0.88: %v", err)
	}
	pPure088 := pSpatial
	pPure088.Descreen = 0
	pPure088.DescreenAdaptive = false
	pPure088.USMAmount = 0
	renderedPure088, err := RenderRegion(t.Context(), target1280, target1280.Bounds(), 1128, 1504, pPure088)
	if err != nil {
		t.Fatalf("RenderRegion pure r=0.88: %v", err)
	}
	gray088 := rendered088.(*image.Gray)
	grayPure088 := renderedPure088.(*image.Gray)
	for i := range gray088.Pix {
		if gray088.Pix[i] != grayPure088.Pix[i] {
			t.Fatalf("B4-1 r=0.88 adaptive diverged from pure Mitchell at pixel %d: got %d want %d",
				i, gray088.Pix[i], grayPure088.Pix[i])
		}
	}
	scaleX := 1128.0 / 1280.0
	scaleY := 1504.0 / 1706.0
	overallMinLuma := 255
	for _, thickness := range []int{1, 2, 3} {
		// Check intersecting H+V stroke cores for ALL thicknesses (1px, 2px, 3px).
		// Note: Mitchell (B=1/3, C=1/3) is an approximating cubic with h(0)=8/9, so at r=0.88
		// a 1px cross has an analytical pure-Mitchell floor of ~12 (<=15) while 2px/3px hit 0 (<=5).
		interMin := 255
		pureInterMin := 255
		if len(layout1280.IntersectionSamples[thickness]) == 0 {
			t.Fatalf("B4-1 r=0.88 missing %dpx intersection samples", thickness)
		}
		for _, pt := range layout1280.IntersectionSamples[thickness] {
			dx := clampInt(int(math.Round((pt.X+0.5)*scaleX-0.5)), 0, 1127)
			dy := clampInt(int(math.Round((pt.Y+0.5)*scaleY-0.5)), 0, 1503)
			for oy := max(0, dy-1); oy <= min(1503, dy+1); oy++ {
				for ox := max(0, dx-1); ox <= min(1127, dx+1); ox++ {
					if v := int(gray088.GrayAt(ox, oy).Y); v < interMin {
						interMin = v
					}
					if v := int(grayPure088.GrayAt(ox, oy).Y); v < pureInterMin {
						pureInterMin = v
					}
				}
			}
		}
		// Check 1D single-line stroke centers as well (including 1px parity vs pure Mitchell).
		lineMin := 255
		pureLineMin := 255
		for _, pt := range layout1280.StrokeSamples[thickness] {
			dx := clampInt(int(math.Floor((float64(pt.X)+0.5)*scaleX)), 0, 1127)
			dy := clampInt(int(math.Floor((float64(pt.Y)+0.5)*scaleY)), 0, 1503)
			for oy := max(0, dy-1); oy <= min(1503, dy+1); oy++ {
				for ox := max(0, dx-1); ox <= min(1127, dx+1); ox++ {
					if v := int(gray088.GrayAt(ox, oy).Y); v < lineMin {
						lineMin = v
					}
					if v := int(grayPure088.GrayAt(ox, oy).Y); v < pureLineMin {
						pureLineMin = v
					}
				}
			}
		}
		if interMin < overallMinLuma {
			overallMinLuma = interMin
		}
		t.Logf("B4-1 r=0.88 Zone A %dpx stroke: intersectionMinLuma=%d (pure=%d), lineMinLuma=%d (pure=%d)",
			thickness, interMin, pureInterMin, lineMin, pureLineMin)
		if interMin != pureInterMin || lineMin != pureLineMin {
			t.Fatalf("B4-1 r=0.88 Zone A %dpx stroke diverged from pure Mitchell: inter %d vs %d, line %d vs %d",
				thickness, interMin, pureInterMin, lineMin, pureLineMin)
		}
		if thickness == 1 {
			if interMin > 15 {
				t.Fatalf("B4-1 r=0.88 Zone A 1px stroke intersection minLuma = %d, want <= 15", interMin)
			}
		} else {
			if interMin > 5 || lineMin > 5 {
				t.Fatalf("B4-1 r=0.88 Zone A %dpx stroke minLuma (inter=%d, line=%d), want <= 5",
					thickness, interMin, lineMin)
			}
		}
	}
	if overallMinLuma > 5 {
		t.Fatalf("B4-1 r=0.88 Zone A overall stroke minLuma = %d, want <= 5", overallMinLuma)
	}
}

func TestSharpnessGateB4_2_And_B4_3_DownscaleCrispnessAndMoireSuppression(t *testing.T) {
	// Master chart 2400x3200 -> 1128x1504 (r = 0.47, Kobo Aura ONE typical manga downscale).
	const srcW, srcH = 2400, 3200
	const dstW, dstH = 1128, 1504
	r := float64(dstW) / float64(srcW)

	effSigma, hasDescreen, effUSM := ResolveScaleAdaptiveSpatial(srcW, srcH, dstW, dstH, 25, 40, true)
	if !hasDescreen || effUSM != 40 {
		t.Fatalf("r=0.47 ResolveScaleAdaptiveSpatial = (%v, %v, %d), want hasDescreen=true effUSM=40",
			effSigma, hasDescreen, effUSM)
	}
	if sigmaDst := effSigma * r; math.Abs(sigmaDst-0.42) > 1e-6 {
		t.Fatalf("B4-2 projected sigma_dst = %.9f, want 0.42 +/- 1e-6", sigmaDst)
	}

	master, layout := buildB4SyntheticTarget(srcW, srcH)

	// Pipeline under test: crisp_bw spatial settings (Mitchell, Descreen=25, Adaptive=true, USM=40, R=1.15, T=4).
	pAdaptive, _ := ExpandPreset(PresetCrispBW)
	pAdaptive.Crop = false
	pAdaptive.AutoLevels = false
	pAdaptive.Dither = DitherNone

	// Reference 1: Pure Mitchell (D=0, USM=0) for gradient preservation baseline.
	pPureMitchell := pAdaptive
	pPureMitchell.Descreen = 0
	pPureMitchell.DescreenAdaptive = false
	pPureMitchell.USMAmount = 0

	// Reference 2 & 3: CatmullRom (D=0) and Lanczos3 (D=0) for Zone B halftone moire beat baseline.
	pCatmull := pPureMitchell
	pCatmull.Kernel = KernelCatmullRom
	pLanczos := pPureMitchell
	pLanczos.Kernel = KernelLanczos3

	imgAdaptive, err := RenderRegion(t.Context(), master, master.Bounds(), dstW, dstH, pAdaptive)
	if err != nil {
		t.Fatalf("RenderRegion adaptive: %v", err)
	}
	imgPureMitchell, err := RenderRegion(t.Context(), master, master.Bounds(), dstW, dstH, pPureMitchell)
	if err != nil {
		t.Fatalf("RenderRegion pure mitchell: %v", err)
	}
	imgCatmull, err := RenderRegion(t.Context(), master, master.Bounds(), dstW, dstH, pCatmull)
	if err != nil {
		t.Fatalf("RenderRegion catmullrom: %v", err)
	}
	imgLanczos, err := RenderRegion(t.Context(), master, master.Bounds(), dstW, dstH, pLanczos)
	if err != nil {
		t.Fatalf("RenderRegion lanczos3: %v", err)
	}

	gAdaptive := imgAdaptive.(*image.Gray)
	gPureMitchell := imgPureMitchell.(*image.Gray)
	gCatmull := imgCatmull.(*image.Gray)
	gLanczos := imgLanczos.(*image.Gray)

	// B4-2a: Zone A 2px & 3px stroke intersection cores independently satisfy P10 <= 18
	// (matching Web B4 kanji/glyph core sampling), while 1D single-line strokes also retain
	// crisp contrast relative to pure Mitchell.
	sampleIntersectionCores := func(g *image.Gray, thickness int) []int {
		pts := layout.IntersectionSamples[thickness]
		if len(pts) == 0 {
			t.Fatalf("B4-2 missing %dpx intersection samples", thickness)
		}
		samples := make([]int, 0, len(pts))
		for _, pt := range pts {
			dx := clampInt(int(math.Round((pt.X+0.5)*r-0.5)), 0, dstW-1)
			dy := clampInt(int(math.Round((pt.Y+0.5)*r-0.5)), 0, dstH-1)
			localMin := 255
			for oy := max(0, dy-1); oy <= min(dstH-1, dy+1); oy++ {
				for ox := max(0, dx-1); ox <= min(dstW-1, dx+1); ox++ {
					if v := int(g.GrayAt(ox, oy).Y); v < localMin {
						localMin = v
					}
				}
			}
			samples = append(samples, localMin)
		}
		sort.Ints(samples)
		return samples
	}

	sampleStrokeCenters := func(g *image.Gray, thicknesses ...int) []int {
		var samples []int
		for _, thickness := range thicknesses {
			for _, pt := range layout.StrokeSamples[thickness] {
				dx := clampInt(int(math.Floor((float64(pt.X)+0.5)*r)), 0, dstW-1)
				dy := clampInt(int(math.Floor((float64(pt.Y)+0.5)*r)), 0, dstH-1)
				localMin := 255
				for oy := max(0, dy-1); oy <= min(dstH-1, dy+1); oy++ {
					for ox := max(0, dx-1); ox <= min(dstW-1, dx+1); ox++ {
						if v := int(g.GrayAt(ox, oy).Y); v < localMin {
							localMin = v
						}
					}
				}
				samples = append(samples, localMin)
			}
		}
		sort.Ints(samples)
		return samples
	}

	p10Inter2 := percentileInt(sampleIntersectionCores(gAdaptive, 2), 0.10)
	p10Inter3 := percentileInt(sampleIntersectionCores(gAdaptive, 3), 0.10)
	combinedAdaptive := sampleStrokeCenters(gAdaptive, 2, 3)
	combinedP10 := percentileInt(combinedAdaptive, 0.10)
	samples3Adaptive := sampleStrokeCenters(gAdaptive, 3)
	p10_3 := percentileInt(samples3Adaptive, 0.10)
	samples2Adaptive := sampleStrokeCenters(gAdaptive, 2)
	samples2Pure := sampleStrokeCenters(gPureMitchell, 2)
	p10_2Adaptive := percentileInt(samples2Adaptive, 0.10)
	p10_2Pure := percentileInt(samples2Pure, 0.10)

	t.Logf("B4-2 r=0.47 Zone A intersections: 2px P10=%d (<=18), 3px P10=%d (<=18); 1D lines: 2px+3px P10=%d, 3px P10=%d, 2px P10=%d (pureMitchell=%d)",
		p10Inter2, p10Inter3, combinedP10, p10_3, p10_2Adaptive, p10_2Pure)
	if p10Inter2 > 18 {
		t.Fatalf("B4-2 r=0.47 Zone A 2px intersection core P10 luma = %d, want <= 18", p10Inter2)
	}
	if p10Inter3 > 18 {
		t.Fatalf("B4-2 r=0.47 Zone A 3px intersection core P10 luma = %d, want <= 18", p10Inter3)
	}
	if combinedP10 > 18 {
		t.Fatalf("B4-2 r=0.47 Zone A 2px+3px 1D stroke center P10 luma = %d, want <= 18", combinedP10)
	}
	if p10_3 > 18 {
		t.Fatalf("B4-2 r=0.47 Zone A 3px 1D stroke center P10 luma = %d, want <= 18", p10_3)
	}
	if p10_2Adaptive > p10_2Pure+12 {
		t.Fatalf("B4-2 r=0.47 Zone A 2px 1D stroke P10 degraded excessively vs pure Mitchell: %d vs %d", p10_2Adaptive, p10_2Pure)
	}

	// Self-verify chart sensitivity against the legacy preFactor=2 + unscaled descreen=40 bug:
	// forcing preFactor=2 with raw sigma(descreen=40) washes out strokes far past 75.
	legacyView := newOrientedView(master, master.Bounds(), 0, 2)
	legacySigma := 0.3 + (40.0/100.0)*2.4
	legacyRaw, err := runDescreenAndResample(t.Context(), &legacyView, dstW, dstH, true, true, legacySigma, KernelLanczos3)
	if err != nil {
		t.Fatalf("legacy control runDescreenAndResample: %v", err)
	}
	legacyGray := legacyRaw.(*image.Gray)
	if err := applyUSMGray(t.Context(), legacyGray, 35, 1.0, 4); err != nil {
		t.Fatalf("legacy control applyUSMGray: %v", err)
	}
	legacyInter2P10 := percentileInt(sampleIntersectionCores(legacyGray, 2), 0.10)
	legacyCombinedP10 := percentileInt(sampleStrokeCenters(legacyGray, 2, 3), 0.10)
	t.Logf("B4-2 legacy preFactor=2+descreen=40 control: 2px-intersection P10=%d, 1D-combined P10=%d (both must exceed 75)",
		legacyInter2P10, legacyCombinedP10)
	if legacyInter2P10 <= 75 || legacyCombinedP10 <= 75 {
		t.Fatalf("B4-2 chart sensitivity check failed: legacy buggy pipeline inter2=%d combined=%d, expected > 75",
			legacyInter2P10, legacyCombinedP10)
	}

	// B4-2b: Zone A P95 edge gradient retention >= 0.92 relative to pure Mitchell.
	zoneADst := image.Rect(0, 0, dstW/2, dstH/2)
	gradAdaptive := measureZoneAGradientP95(gAdaptive, zoneADst)
	gradPure := measureZoneAGradientP95(gPureMitchell, zoneADst)
	gradRatio := gradAdaptive / math.Max(1e-6, gradPure)
	t.Logf("B4-2 r=0.47 Zone A P95 gradient: adaptive=%.2f pureMitchell=%.2f ratio=%.4f (threshold >= 0.92)",
		gradAdaptive, gradPure, gradRatio)
	if gradRatio < 0.92 {
		t.Fatalf("B4-2 Zone A P95 gradient retention ratio = %.4f (adaptive=%.2f, pure=%.2f), want >= 0.92",
			gradRatio, gradAdaptive, gradPure)
	}

	// B4-3: Zone B halftone 8x8 macro-block beat energy suppression <= 0.75x of CatmullRom & Lanczos3 (D=0).
	// Measure inside each halftone sub-panel with 8px margin away from panel borders to isolate beat energy.
	zoneBDstLeft := image.Rect(dstW/2+8, 8, dstW/2+dstW/4-8, dstH/2-8)
	zoneBDstRight := image.Rect(dstW/2+dstW/4+8, 8, dstW-8, dstH/2-8)
	measureZoneBBeat := func(g *image.Gray) float64 {
		s1 := measureBlockMeanStdDev8x8(g, zoneBDstLeft)
		s2 := measureBlockMeanStdDev8x8(g, zoneBDstRight)
		return math.Hypot(s1, s2) / math.Sqrt2
	}
	beatAdaptive := measureZoneBBeat(gAdaptive)
	beatCatmull := measureZoneBBeat(gCatmull)
	beatLanczos := measureZoneBBeat(gLanczos)
	ratioCatmull := beatAdaptive / math.Max(1e-6, beatCatmull)
	ratioLanczos := beatAdaptive / math.Max(1e-6, beatLanczos)
	t.Logf("B4-3 r=0.47 Zone B beat8: adaptive=%.3f catmull=%.3f (ratio=%.4f) lanczos3=%.3f (ratio=%.4f) (threshold <= 0.75)",
		beatAdaptive, beatCatmull, ratioCatmull, beatLanczos, ratioLanczos)
	if ratioCatmull > 0.75 {
		t.Fatalf("B4-3 Zone B moire beat ratio vs CatmullRom = %.4f (%.3f / %.3f), want <= 0.75",
			ratioCatmull, beatAdaptive, beatCatmull)
	}
	if ratioLanczos > 0.75 {
		t.Fatalf("B4-3 Zone B moire beat ratio vs Lanczos3 = %.4f (%.3f / %.3f), want <= 0.75",
			ratioLanczos, beatAdaptive, beatLanczos)
	}
}

func TestSharpnessGateB4_4_ServerDither16CleanPaperAndRampFidelity(t *testing.T) {
	target, layout := buildB4SyntheticTarget(1200, 1600)

	type ditherCase struct {
		mode       string
		maxRMSE    float64
		minBuckets int
	}
	for _, tc := range []ditherCase{
		{mode: DitherFloyd16, maxRMSE: 2.5, minBuckets: 24},
		{mode: DitherAtkinson16, maxRMSE: 4.5, minBuckets: 24},
		{mode: DitherBayer16, maxRMSE: 6.0, minBuckets: 24},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			p := DefaultParams()
			p.Gray = true
			p.Dither = tc.mode
			p.Format = FormatAuto
			p.AutoLevels = false
			p.Crop = false

			rendered, err := RenderRegion(t.Context(), target, target.Bounds(), 1200, 1600, p)
			if err != nil {
				t.Fatalf("RenderRegion(%s): %v", tc.mode, err)
			}
			g := rendered.(*image.Gray)

			// 1. 100% of pixels must lie strictly on the 16-level e-ink palette {0, 17, ..., 255}.
			nonPalette := 0
			for _, px := range g.Pix {
				if px%17 != 0 {
					nonPalette++
				}
			}
			if nonPalette != 0 {
				t.Fatalf("B4-4 %s produced %d non-16-level pixels", tc.mode, nonPalette)
			}

			// 2. Spotless pure-white and pure-black benchmark pads (inset 8px from ramp border).
			whitePad := layout.WhiteBenchmark.Inset(8)
			dirtyWhite := 0
			for y := whitePad.Min.Y; y < whitePad.Max.Y; y++ {
				off := g.PixOffset(0, y)
				for x := whitePad.Min.X; x < whitePad.Max.X; x++ {
					if g.Pix[off+x] != 255 {
						dirtyWhite++
					}
				}
			}
			if dirtyWhite != 0 {
				t.Fatalf("B4-4 %s DirtyWhite = %d pixels (> 0%%)", tc.mode, dirtyWhite)
			}

			blackPad := layout.BlackBenchmark.Inset(8)
			dirtyBlack := 0
			for y := blackPad.Min.Y; y < blackPad.Max.Y; y++ {
				off := g.PixOffset(0, y)
				for x := blackPad.Min.X; x < blackPad.Max.X; x++ {
					if g.Pix[off+x] != 0 {
						dirtyBlack++
					}
				}
			}
			if dirtyBlack != 0 {
				t.Fatalf("B4-4 %s DirtyBlack = %d pixels (> 0%%)", tc.mode, dirtyBlack)
			}

			// 3. Linear ramp 8x8 local mean RMSE against ideal ramp & monotonic tonal bucket count >= 24.
			ramp := layout.RampRect
			rampW := ramp.Dx()
			sumSqErr := 0.0
			blocks := 0
			for y0 := ramp.Min.Y + 8; y0+8 <= ramp.Max.Y-8; y0 += 8 {
				for x0 := ramp.Min.X + 8; x0+8 <= ramp.Max.X-8; x0 += 8 {
					sumActual := 0.0
					sumIdeal := 0.0
					for dy := 0; dy < 8; dy++ {
						off := g.PixOffset(x0, y0+dy)
						for dx := 0; dx < 8; dx++ {
							sumActual += float64(g.Pix[off+dx])
							ideal := 255.0 * float64(x0+dx-ramp.Min.X) / float64(max(1, rampW-1))
							sumIdeal += ideal
						}
					}
					diff := (sumActual - sumIdeal) / 64.0
					sumSqErr += diff * diff
					blocks++
				}
			}
			rmse := math.Sqrt(sumSqErr / float64(max(1, blocks)))

			// Partition the linear ramp into 32 vertical bands and verify monotonic distinct buckets >= 24.
			const numBands = 32
			bandMeans := make([]float64, numBands)
			for bIdx := 0; bIdx < numBands; bIdx++ {
				bx0 := ramp.Min.X + bIdx*rampW/numBands
				bx1 := ramp.Min.X + (bIdx+1)*rampW/numBands
				sum := 0.0
				n := 0
				for y := ramp.Min.Y + 8; y < ramp.Max.Y-8; y++ {
					off := g.PixOffset(0, y)
					for x := bx0; x < bx1; x++ {
						sum += float64(g.Pix[off+x])
						n++
					}
				}
				bandMeans[bIdx] = sum / float64(max(1, n))
			}
			distinctBuckets := 1
			for i := 1; i < numBands; i++ {
				if bandMeans[i]+1.0 < bandMeans[i-1] {
					t.Fatalf("B4-4 %s ramp band %d regressed monotonicity: %.2f < %.2f", tc.mode, i, bandMeans[i], bandMeans[i-1])
				}
				if bandMeans[i]-bandMeans[i-1] >= 1.0 {
					distinctBuckets++
				}
			}
			t.Logf("B4-4 %s: RMSE=%.3f (<= %.1f), monotonicBuckets=%d (>= %d), DirtyWhite=0, DirtyBlack=0",
				tc.mode, rmse, tc.maxRMSE, distinctBuckets, tc.minBuckets)
			if rmse > tc.maxRMSE {
				t.Fatalf("B4-4 %s ramp 8x8 RMSE = %.3f, want <= %.1f", tc.mode, rmse, tc.maxRMSE)
			}
			if distinctBuckets < tc.minBuckets {
				t.Fatalf("B4-4 %s distinct monotonic tonal buckets = %d, want >= %d", tc.mode, distinctBuckets, tc.minBuckets)
			}
		})
	}
}

func TestSharpnessGateB4_5_CrossRatioVectorsAnd900KiBMemoryBudget(t *testing.T) {
	// 1. Verify the 5 canonical cross-platform scaleAdaptiveCases ratios match exact formula (< 1e-6).
	type vector struct {
		name                   string
		srcW, srcH, dstW, dstH int
		descreen, usm          int
		wantSigma              float64
		wantHasDescreen        bool
		wantUSM                int
	}
	vectors := []vector{
		{"r=1.00", 1132, 1600, 1132, 1600, 25, 40, 0.0, false, 0},
		{"r=0.88", 1280, 1706, 1128, 1504, 25, 40, 0.0, false, 0},
		{"r=0.70", 2000, 2000, 1400, 1400, 25, 40, 0.30, true, 20},
		{"r=0.47", 2400, 3200, 1128, 1504, 25, 40, 0.42 / 0.47, true, 40},
		{"r=0.20", 2400, 3200, 480, 640, 25, 40, 0.90, true, 40},
	}
	for _, tc := range vectors {
		gotSigma, gotHas, gotUSM := ResolveScaleAdaptiveSpatial(tc.srcW, tc.srcH, tc.dstW, tc.dstH, tc.descreen, tc.usm, true)
		if gotHas != tc.wantHasDescreen || gotUSM != tc.wantUSM || math.Abs(gotSigma-tc.wantSigma) > 1e-6 {
			t.Fatalf("B4-5 %s: got (sigma=%.9f, has=%v, usm=%d), want (%.9f, %v, %d)",
				tc.name, gotSigma, gotHas, gotUSM, tc.wantSigma, tc.wantHasDescreen, tc.wantUSM)
		}
	}

	// 2. Hard memory guardrail: 4000x6000 -> 1404x1872 (r = 0.312 >= 0.13) must force preFactor=1,
	//    plan.preW == 4000, and plan.scratchBytes <= maxStreamingScratchBytes (900 KiB) across all kernels & Gray/RGB.
	const bigW, bigH = 4000, 6000
	const outW, outH = 1404, 1872
	if pf := selectPreDownsampleFactor(bigW, bigH, outW, outH); pf != 1 {
		t.Fatalf("B4-5 4000x6000 -> 1404x1872 preFactor = %d, want 1", pf)
	}
	effSigma, hasDescreen, _ := ResolveScaleAdaptiveSpatial(bigW, bigH, outW, outH, 25, 40, true)
	for _, kernel := range []string{KernelLanczos3, KernelSpline36, KernelMitchell, KernelCatmullRom, KernelBilinear, KernelArea} {
		for _, ch := range []int{1, 3} {
			plan := buildStreamPlanForSigma(bigW, bigH, outW, outH, ch, hasDescreen, effSigma, kernel)
			if plan.preW != bigW {
				t.Fatalf("B4-5 (%s ch=%d) plan.preW = %d, want %d", kernel, ch, plan.preW, bigW)
			}
			if plan.scratchBytes > maxStreamingScratchBytes {
				t.Fatalf("B4-5 (%s ch=%d) plan.scratchBytes = %d > maxStreamingScratchBytes (%d)",
					kernel, ch, plan.scratchBytes, maxStreamingScratchBytes)
			}
			if est := EstimatePass12ScratchBytes(bigW, bigH, outW, outH, ch, 25, kernel); est > maxStreamingScratchBytes {
				t.Fatalf("B4-5 (%s ch=%d) EstimatePass12ScratchBytes = %d > %d",
					kernel, ch, est, maxStreamingScratchBytes)
			}
		}
	}

	// 3. Extreme thumbnail ratios: r = 0.10 (< 0.13) triggers preFactor=2 with sigma_pre = effSigma / 2;
	//    r = 0.05 (< 0.065) triggers preFactor=4 with sigma_pre = effSigma / 4.
	if pf := selectPreDownsampleFactor(2400, 3200, 240, 320); pf != 2 {
		t.Fatalf("B4-5 r=0.10 preFactor = %d, want 2", pf)
	}
	srcSig010, has010, _ := ResolveScaleAdaptiveSpatial(2400, 3200, 240, 320, 25, 40, true)
	preSig010, hasPre010 := resolvePreSpaceDescreenSigma(srcSig010, has010, 2)
	if !hasPre010 || math.Abs(preSig010-srcSig010/2.0) > 1e-12 {
		t.Fatalf("B4-5 r=0.10 preSigma = (%.12f, %v), want (%.12f, true)", preSig010, hasPre010, srcSig010/2.0)
	}

	if pf := selectPreDownsampleFactor(4000, 4000, 200, 200); pf != 4 {
		t.Fatalf("B4-5 r=0.05 preFactor = %d, want 4", pf)
	}
	srcSig005, has005, _ := ResolveScaleAdaptiveSpatial(4000, 4000, 200, 200, 25, 40, true)
	preSig005, hasPre005 := resolvePreSpaceDescreenSigma(srcSig005, has005, 4)
	if !hasPre005 || math.Abs(preSig005-srcSig005/4.0) > 1e-12 {
		t.Fatalf("B4-5 r=0.05 preSigma = (%.12f, %v), want (%.12f, true)", preSig005, hasPre005, srcSig005/4.0)
	}

	// Verify Spline36 & Bilinear kernel evaluation matches exact zimg / triangle weights at key points.
	if got := evaluateResizeKernel(0, KernelSpline36); math.Abs(got-1.0) > 1e-12 {
		t.Fatalf("Spline36(0) = %v, want 1.0", got)
	}
	if got := evaluateResizeKernel(1.0, KernelSpline36); math.Abs(got) > 1e-12 {
		t.Fatalf("Spline36(1) = %v, want 0.0", got)
	}
	if got := evaluateResizeKernel(2.0, KernelSpline36); math.Abs(got) > 1e-12 {
		t.Fatalf("Spline36(2) = %v, want 0.0", got)
	}
	if got := evaluateResizeKernel(3.0, KernelSpline36); got != 0 {
		t.Fatalf("Spline36(3) = %v, want 0.0", got)
	}
	if got := evaluateResizeKernel(0.25, KernelBilinear); math.Abs(got-0.75) > 1e-12 {
		t.Fatalf("Bilinear(0.25) = %v, want 0.75", got)
	}

	// Sanity check actual rendering at r=0.10 (preFactor=2) succeeds cleanly on synthetic Gray image.
	smallSrc := image.NewGray(image.Rect(0, 0, 400, 400))
	for y := 0; y < 400; y++ {
		for x := 0; x < 400; x++ {
			smallSrc.SetGray(x, y, color.Gray{Y: uint8((x + y) % 256)})
		}
	}
	pSmall, _ := ExpandPreset(PresetCrispBW)
	pSmall.Crop = false
	if _, err := RenderRegion(t.Context(), smallSrc, smallSrc.Bounds(), 40, 40, pSmall); err != nil {
		t.Fatalf("RenderRegion r=0.10 preFactor=2: %v", err)
	}
}

func TestSharpnessGateB4_5_GoldenFixtureScaleAdaptiveParity(t *testing.T) {
	goldenPath := filepath.Join("..", "..", "tests", "fixtures", "manga-filter-golden.json")
	raw, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatalf("read %s: %v", goldenPath, err)
	}

	var doc struct {
		SpatialInput struct {
			Width   int    `json:"width"`
			Height  int    `json:"height"`
			RGBAHex string `json:"rgbaHex"`
		} `json:"spatialInput"`
		ScaleAdaptiveCases []struct {
			ID                  string  `json:"id"`
			SrcW                int     `json:"srcW"`
			SrcH                int     `json:"srcH"`
			DstW                int     `json:"dstW"`
			DstH                int     `json:"dstH"`
			Descreen            int     `json:"descreen"`
			USMAmount           int     `json:"usmAmount"`
			USMRadius           float64 `json:"usmRadius"`
			USMThreshold        int     `json:"usmThreshold"`
			ScaleAdaptive       bool    `json:"scaleAdaptive"`
			Interpolation       string  `json:"interpolation"`
			ExpectedScaleRatio  float64 `json:"expectedScaleRatio"`
			ExpectedAlpha       float64 `json:"expectedAlpha"`
			ExpectedEffSigma    float64 `json:"expectedEffSigma"`
			ExpectedHasDescreen bool    `json:"expectedHasDescreen"`
			ExpectedEffUSM      int     `json:"expectedEffUSM"`
			RGBAHex             string  `json:"rgbaHex"`
		} `json:"scaleAdaptiveCases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal %s: %v", goldenPath, err)
	}
	if len(doc.ScaleAdaptiveCases) < 13 {
		t.Fatalf("expected at least 13 scaleAdaptiveCases in %s, got %d", goldenPath, len(doc.ScaleAdaptiveCases))
	}

	srcBytes, err := hex.DecodeString(doc.SpatialInput.RGBAHex)
	if err != nil {
		t.Fatalf("decode spatialInput.rgbaHex: %v", err)
	}
	if len(srcBytes) != doc.SpatialInput.Width*doc.SpatialInput.Height*4 {
		t.Fatalf("spatialInput byte len = %d, want %d", len(srcBytes), doc.SpatialInput.Width*doc.SpatialInput.Height*4)
	}
	// spatialInput uses RGBA8_STRAIGHT; construct *image.NRGBA so straight alpha is preserved accurately.
	srcImg := image.NewNRGBA(image.Rect(0, 0, doc.SpatialInput.Width, doc.SpatialInput.Height))
	copy(srcImg.Pix, srcBytes)

	rasterChecked := 0
	for _, tc := range doc.ScaleAdaptiveCases {
		gotSigma, gotHas, gotUSM := ResolveScaleAdaptiveSpatial(
			tc.SrcW, tc.SrcH, tc.DstW, tc.DstH,
			tc.Descreen, tc.USMAmount, tc.ScaleAdaptive,
		)
		if math.Abs(gotSigma-tc.ExpectedEffSigma) >= 1e-6 ||
			gotHas != tc.ExpectedHasDescreen ||
			gotUSM != tc.ExpectedEffUSM {
			t.Fatalf("golden %s: ResolveScaleAdaptiveSpatial = (sigma=%.9f, has=%v, usm=%d), want (%.9f, %v, %d)",
				tc.ID, gotSigma, gotHas, gotUSM, tc.ExpectedEffSigma, tc.ExpectedHasDescreen, tc.ExpectedEffUSM)
		}

		if tc.RGBAHex == "" {
			continue
		}
		rasterChecked++
		if tc.SrcW != doc.SpatialInput.Width || tc.SrcH != doc.SpatialInput.Height {
			t.Fatalf("golden %s: unexpected raster source %dx%d != spatialInput %dx%d",
				tc.ID, tc.SrcW, tc.SrcH, doc.SpatialInput.Width, doc.SpatialInput.Height)
		}

		expectedBytes, err := hex.DecodeString(tc.RGBAHex)
		if err != nil {
			t.Fatalf("golden %s: decode rgbaHex: %v", tc.ID, err)
		}
		if len(expectedBytes) != tc.DstW*tc.DstH*4 {
			t.Fatalf("golden %s: expected rgbaHex len = %d, want %d", tc.ID, len(expectedBytes), tc.DstW*tc.DstH*4)
		}

		p := DefaultParams()
		p.Crop = false
		p.Gray = false
		p.AutoLevels = false
		p.Dither = DitherNone
		p.Kernel = tc.Interpolation
		p.Descreen = tc.Descreen
		p.DescreenAdaptive = tc.ScaleAdaptive
		p.USMAmount = tc.USMAmount
		p.USMRadius = tc.USMRadius
		p.USMThreshold = tc.USMThreshold

		rendered, err := RenderRegion(t.Context(), srcImg, srcImg.Bounds(), tc.DstW, tc.DstH, p)
		if err != nil {
			t.Fatalf("golden %s: RenderRegion: %v", tc.ID, err)
		}
		gotRGBA, ok := rendered.(*image.RGBA)
		if !ok {
			t.Fatalf("golden %s: RenderRegion returned %T, want *image.RGBA", tc.ID, rendered)
		}

		// Compute exact opaque rows whose 3-pass receptive field (Pass 1 descreen + Pass 2
		// vertical resample + Pass 3 target-space USM) never touches the bottom 3 semi-transparent
		// rows of spatialInput (y >= 29; einkimg composites alpha over opaque white for e-ink panels).
		const firstAlphaSrcRow = 29
		dRad := 0
		if gotHas {
			dRad = clampInt(int(math.Ceil(gotSigma*2.5)), 1, maxDescreenRadius)
		}
		cleanSrcEnd := firstAlphaSrcRow - dRad
		pass2CleanEnd := cleanSrcEnd
		if tc.SrcH != tc.DstH {
			scaleY := float64(tc.SrcH) / float64(tc.DstH)
			resRadY := computeAxisRadius(scaleY, p.Kernel)
			pass2CleanEnd = 0
			for oy := 0; oy < tc.DstH; oy++ {
				baseIdx := int(math.Floor((float64(oy) + 0.5) * scaleY))
				if baseIdx+resRadY < cleanSrcEnd {
					pass2CleanEnd = oy + 1
				}
			}
		}
		uRad := 0
		if gotUSM > 0 {
			uRad, _ = computeUSMKernel(p.USMRadius)
		}
		validRows := pass2CleanEnd - uRad
		if validRows < 3 {
			t.Fatalf("golden %s: invalid validRows=%d for dstH=%d (dRad=%d pass2CleanEnd=%d uRad=%d)",
				tc.ID, validRows, tc.DstH, dRad, pass2CleanEnd, uRad)
		}

		maxAbsDiff := 0
		worstX, worstY := -1, -1
		sumSq := 0.0
		totalChannels := validRows * tc.DstW * 4
		for y := 0; y < validRows; y++ {
			for x := 0; x < tc.DstW; x++ {
				got := gotRGBA.RGBAAt(x, y)
				off := (y*tc.DstW + x) * 4
				want := [4]uint8{expectedBytes[off], expectedBytes[off+1], expectedBytes[off+2], expectedBytes[off+3]}
				actual := [4]uint8{got.R, got.G, got.B, got.A}
				for ch := 0; ch < 4; ch++ {
					d := int(actual[ch]) - int(want[ch])
					if d < 0 {
						d = -d
					}
					if d > maxAbsDiff {
						maxAbsDiff = d
						worstX, worstY = x, y
					}
					sumSq += float64(d * d)
				}
			}
		}
		psnr := 999.0
		if sumSq > 0 {
			psnr = 10.0 * math.Log10((255.0*255.0)/(sumSq/float64(totalChannels)))
		}
		t.Logf("B4-5 golden %s (%dx%d -> %dx%d, validRows=%d/%d): maxAbsDiff=%d at (%d,%d) (<=2), PSNR=%.2f dB (>=48.0)",
			tc.ID, tc.SrcW, tc.SrcH, tc.DstW, tc.DstH, validRows, tc.DstH, maxAbsDiff, worstX, worstY, psnr)
		if maxAbsDiff > 2 || psnr < 48.0 {
			t.Fatalf("golden %s pixel parity failed: maxAbsDiff=%d at (%d,%d) (want <=2), PSNR=%.2f dB (want >=48.0)",
				tc.ID, maxAbsDiff, worstX, worstY, psnr)
		}
	}
	if rasterChecked < 7 {
		t.Fatalf("expected at least 7 raster scaleAdaptiveCases checked, got %d", rasterChecked)
	}
}
