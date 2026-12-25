package einkimg

import (
	"bufio"
	"context"
	"encoding/hex"
	"encoding/json"
	"image"
	"math"
	"math/cmplx"
	"net/url"
	"os"
	"sort"
	"testing"

	"github.com/xJogger/fake-komga-115/internal/cjk"
	"github.com/xJogger/fake-komga-115/internal/natsort"
)

// ---------------------------------------------------------------------------
// M2-P1-Quality: Advanced Perceptual Sharpness, 2D FFT Moire, Kaleido 3 CFA,
// Dark-Invert Shadow Survival, 800x3600 Webtoon Seam & 200 Odd-Prime Parity
// ---------------------------------------------------------------------------

type furiganaDoubletSpec struct {
	name       string
	bg         uint8
	strokeW    int
	gap        int
	horizontal bool // true: two horizontal strokes separated vertically; false: two vertical strokes separated horizontally
	rect       image.Rectangle
	stroke1Pos float64 // center coordinate along cross-stroke axis
	stroke2Pos float64
	valleyPos  float64
	spanStart  int
	spanEnd    int
}

type knifeEdgeSpec struct {
	name       string
	loVal      uint8
	hiVal      uint8
	horizontal bool    // true: horizontal edge (step along Y); false: vertical edge (step along X)
	slant      float64 // ISO 12233 edge slant (cross-axis shift per along-axis source pixel; 0 for axis-aligned)
	rect       image.Rectangle
	edgePos    float64 // exact source boundary at spanStart between loVal (< edge) and hiVal (>= edge)
	spanStart  int
	spanEnd    int
}

type extendedB4Chart struct {
	img      *image.Gray
	doublets []furiganaDoubletSpec
	edges    []knifeEdgeSpec
}

// buildExtendedB4ZoneAChart constructs Zone A furigana micro-doublets (1px/2px strokes,
// 2px/3px gaps, horizontal & vertical, on white=255 and light-gray paper=232) alongside
// single-sided knife edges (0->255 and 32->224).
func buildExtendedB4ZoneAChart(w, h int) extendedB4Chart {
	img := image.NewGray(image.Rect(0, 0, w, h))
	for i := range img.Pix {
		img.Pix[i] = 255
	}
	res := extendedB4Chart{img: img}

	fillRect := func(r image.Rectangle, v uint8) {
		b := r.Intersect(img.Bounds())
		for y := b.Min.Y; y < b.Max.Y; y++ {
			off := img.PixOffset(0, y)
			for x := b.Min.X; x < b.Max.X; x++ {
				img.Pix[off+x] = v
			}
		}
	}

	// Layout 16 furigana doublet cells in a 4x4 grid inside [24, w-24) x [24, h*5/8).
	// Columns: (1px, gap 2), (1px, gap 3), (2px, gap 2), (2px, gap 3)
	// Rows: (bg=255, V), (bg=255, H), (bg=232, V), (bg=232, H)
	combos := []struct {
		strokeW, gap int
	}{
		{1, 2}, {1, 3}, {2, 2}, {2, 3},
	}
	rows := []struct {
		bg         uint8
		horizontal bool
		tag        string
	}{
		{255, false, "w255_V"},
		{255, true, "w255_H"},
		{232, false, "g232_V"},
		{232, true, "g232_H"},
	}

	const margin = 24
	gridH := (h * 5) / 8
	cellW := (w - 2*margin) / 4
	cellH := (gridH - margin) / 4

	for ri, rcfg := range rows {
		for ci, ccfg := range combos {
			x0 := margin + ci*cellW + 8
			y0 := margin + ri*cellH + 8
			x1 := margin + (ci+1)*cellW - 8
			y1 := margin + (ri+1)*cellH - 8
			rect := image.Rect(x0, y0, x1, y1)
			fillRect(rect, rcfg.bg)

			totalSpan := ccfg.strokeW*2 + ccfg.gap
			if !rcfg.horizontal {
				// Vertical parallel strokes at sx1 and sx2.
				sx1 := x0 + (rect.Dx()-totalSpan)/2
				sx2 := sx1 + ccfg.strokeW + ccfg.gap
				syStart := y0 + 16
				syEnd := y1 - 16
				fillRect(image.Rect(sx1, syStart, sx1+ccfg.strokeW, syEnd), 0)
				fillRect(image.Rect(sx2, syStart, sx2+ccfg.strokeW, syEnd), 0)
				res.doublets = append(res.doublets, furiganaDoubletSpec{
					name:       rcfg.tag + "_" + string(rune('0'+ccfg.strokeW)) + "px_g" + string(rune('0'+ccfg.gap)),
					bg:         rcfg.bg,
					strokeW:    ccfg.strokeW,
					gap:        ccfg.gap,
					horizontal: false,
					rect:       rect,
					stroke1Pos: float64(sx1) + float64(ccfg.strokeW)*0.5,
					stroke2Pos: float64(sx2) + float64(ccfg.strokeW)*0.5,
					valleyPos:  float64(sx1+ccfg.strokeW) + float64(ccfg.gap)*0.5,
					spanStart:  syStart + 8,
					spanEnd:    syEnd - 8,
				})
			} else {
				// Horizontal parallel strokes at sy1 and sy2.
				sy1 := y0 + (rect.Dy()-totalSpan)/2
				sy2 := sy1 + ccfg.strokeW + ccfg.gap
				sxStart := x0 + 16
				sxEnd := x1 - 16
				fillRect(image.Rect(sxStart, sy1, sxEnd, sy1+ccfg.strokeW), 0)
				fillRect(image.Rect(sxStart, sy2, sxEnd, sy2+ccfg.strokeW), 0)
				res.doublets = append(res.doublets, furiganaDoubletSpec{
					name:       rcfg.tag + "_" + string(rune('0'+ccfg.strokeW)) + "px_g" + string(rune('0'+ccfg.gap)),
					bg:         rcfg.bg,
					strokeW:    ccfg.strokeW,
					gap:        ccfg.gap,
					horizontal: true,
					rect:       rect,
					stroke1Pos: float64(sy1) + float64(ccfg.strokeW)*0.5,
					stroke2Pos: float64(sy2) + float64(ccfg.strokeW)*0.5,
					valleyPos:  float64(sy1+ccfg.strokeW) + float64(ccfg.gap)*0.5,
					spanStart:  sxStart + 8,
					spanEnd:    sxEnd - 8,
				})
			}
		}
	}

	// Bottom section [gridH+16, h-24): 4 single-sided knife-edge blocks:
	// (0->255 V), (32->224 slanted ISO-12233 V), (0->255 H), (32->224 slanted ISO-12233 H).
	// Using a 1/16 slant on 32->224 measures true subpixel ESF W_10_90 without integer-grid
	// phase bias, while 0->255 stays strictly axis-aligned for 0-LSB anti-halo checking.
	edgeTop := gridH + 16
	edgeBot := h - margin
	edgeCellW := (w - 2*margin) / 4
	edgeDefs := []struct {
		name       string
		lo, hi     uint8
		horizontal bool
		slant      float64
	}{
		{"edge_0_255_V", 0, 255, false, 0.0},
		{"edge_32_224_V", 32, 224, false, 1.0 / 16.0},
		{"edge_0_255_H", 0, 255, true, 0.0},
		{"edge_32_224_H", 32, 224, true, 1.0 / 16.0},
	}
	for i, ed := range edgeDefs {
		x0 := margin + i*edgeCellW + 8
		x1 := margin + (i+1)*edgeCellW - 8
		rect := image.Rect(x0, edgeTop, x1, edgeBot)
		if !ed.horizontal {
			midX := float64(x0+x1) * 0.5
			span0 := edgeTop + 16
			span1 := edgeBot - 16
			for y := edgeTop; y < edgeBot; y++ {
				off := img.PixOffset(0, y)
				ex := midX + ed.slant*float64(y-span0)
				for x := x0; x < x1; x++ {
					if float64(x)+0.5 < ex {
						img.Pix[off+x] = ed.lo
					} else {
						img.Pix[off+x] = ed.hi
					}
				}
			}
			res.edges = append(res.edges, knifeEdgeSpec{
				name:       ed.name,
				loVal:      ed.lo,
				hiVal:      ed.hi,
				horizontal: false,
				slant:      ed.slant,
				rect:       rect,
				edgePos:    midX,
				spanStart:  span0,
				spanEnd:    span1,
			})
		} else {
			midY := float64(edgeTop+edgeBot) * 0.5
			span0 := x0 + 16
			span1 := x1 - 16
			for y := edgeTop; y < edgeBot; y++ {
				off := img.PixOffset(0, y)
				for x := x0; x < x1; x++ {
					ey := midY + ed.slant*float64(x-span0)
					if float64(y)+0.5 < ey {
						img.Pix[off+x] = ed.lo
					} else {
						img.Pix[off+x] = ed.hi
					}
				}
			}
			res.edges = append(res.edges, knifeEdgeSpec{
				name:       ed.name,
				loVal:      ed.lo,
				hiVal:      ed.hi,
				horizontal: true,
				slant:      ed.slant,
				rect:       rect,
				edgePos:    midY,
				spanStart:  span0,
				spanEnd:    span1,
			})
		}
	}
	return res
}

// measureFuriganaValleyModulation computes:
//
//	ValleyModulation = (I_valley - I_core) / max(1, I_bg - I_core)
//
// from an averaged 1D cross-stroke profile in destination image coordinates.
func measureFuriganaValleyModulation(g *image.Gray, sp furiganaDoubletSpec, scaleX, scaleY float64) float64 {
	b := g.Bounds()
	scaleCross := scaleX
	scaleAlong := scaleY
	maxCross := b.Dx() - 1
	maxAlong := b.Dy() - 1
	if sp.horizontal {
		scaleCross = scaleY
		scaleAlong = scaleX
		maxCross = b.Dy() - 1
		maxAlong = b.Dx() - 1
	}

	a0 := clampInt(int(math.Ceil(float64(sp.spanStart)*scaleAlong))+2, 0, maxAlong)
	a1 := clampInt(int(math.Floor(float64(sp.spanEnd)*scaleAlong))-2, a0+1, maxAlong+1)
	if a1 <= a0 {
		return 0
	}

	// Build 1D averaged profile across the doublet centered at valleyPos.
	c1 := sp.stroke1Pos * scaleCross
	c2 := sp.stroke2Pos * scaleCross
	pitchDst := math.Abs(c2 - c1)
	winHalf := int(math.Ceil(pitchDst)) + 4
	midDst := int(math.Round(sp.valleyPos * scaleCross))
	p0 := clampInt(midDst-winHalf, 0, maxCross)
	p1 := clampInt(midDst+winHalf, p0+2, maxCross)

	profile := make([]float64, p1-p0+1)
	for idx := range profile {
		pos := p0 + idx
		sum := 0.0
		for a := a0; a < a1; a++ {
			if sp.horizontal {
				sum += float64(g.GrayAt(a, pos).Y)
			} else {
				sum += float64(g.GrayAt(pos, a).Y)
			}
		}
		profile[idx] = sum / float64(a1-a0)
	}

	// Locate left stroke minimum near c1, right stroke minimum near c2, and valley maximum strictly between them.
	searchRad := max(1, int(math.Ceil(pitchDst*0.42)))
	idx1Center := clampInt(int(math.Round(c1-0.5))-p0, 0, len(profile)-1)
	idx2Center := clampInt(int(math.Round(c2-0.5))-p0, 0, len(profile)-1)
	if idx2Center <= idx1Center+1 {
		idx1Center = clampInt(int(math.Floor(c1-0.5))-p0, 0, len(profile)-2)
		idx2Center = clampInt(int(math.Ceil(c2-0.5))-p0, idx1Center+2, len(profile)-1)
	}

	minIdx1 := idx1Center
	minVal1 := 256.0
	for i := max(0, idx1Center-searchRad); i <= min(idx2Center-1, idx1Center+searchRad); i++ {
		if profile[i] < minVal1 {
			minVal1 = profile[i]
			minIdx1 = i
		}
	}
	minIdx2 := idx2Center
	minVal2 := 256.0
	for i := max(minIdx1+1, idx2Center-searchRad); i <= min(len(profile)-1, idx2Center+searchRad); i++ {
		if profile[i] < minVal2 {
			minVal2 = profile[i]
			minIdx2 = i
		}
	}
	if minIdx2 <= minIdx1+1 {
		return 0
	}
	valleyVal := -1.0
	for i := minIdx1 + 1; i < minIdx2; i++ {
		if profile[i] > valleyVal {
			valleyVal = profile[i]
		}
	}
	iCore := 0.5 * (minVal1 + minVal2)
	denom := math.Max(1.0, float64(sp.bg)-iCore)
	return (valleyVal - iCore) / denom
}

type knifeEdgeMetrics struct {
	w1090           float64
	overshoot       float64 // peak max(profile - hiVal) across full ESF
	undershoot      float64 // peak max(loVal - profile) across full ESF
	outerOvershoot  float64 // outer halo ring (|d| >= 2.0 px from edge) max(profile - hiVal)
	outerUndershoot float64 // outer halo ring (|d| >= 2.0 px from edge) max(loVal - profile)
}

func measureKnifeEdge(g *image.Gray, ed knifeEdgeSpec, scaleX, scaleY float64) knifeEdgeMetrics {
	b := g.Bounds()
	scaleCross := scaleX
	scaleAlong := scaleY
	maxCross := b.Dx() - 1
	maxAlong := b.Dy() - 1
	if ed.horizontal {
		scaleCross = scaleY
		scaleAlong = scaleX
		maxCross = b.Dy() - 1
		maxAlong = b.Dx() - 1
	}

	a0 := clampInt(int(math.Ceil(float64(ed.spanStart)*scaleAlong))+4, 0, maxAlong)
	a1 := clampInt(int(math.Floor(float64(ed.spanEnd)*scaleAlong))-4, a0+1, maxAlong+1)
	loF := float64(ed.loVal)
	hiF := float64(ed.hiVal)
	lvl10 := loF + 0.10*(hiF-loF)
	lvl90 := loF + 0.90*(hiF-loF)

	var m knifeEdgeMetrics
	if math.Abs(ed.slant) > 1e-6 {
		// ISO 12233 super-resolved ESF: project each sample onto signed distance
		// perpendicular to the slanted edge in destination pixel units (8x oversampling).
		const oversample = 8
		const halfRange = 12 // +/- 12 dst px around edge
		numBins := halfRange * 2 * oversample
		binSum := make([]float64, numBins)
		binCnt := make([]int, numBins)
		cosTheta := 1.0 / math.Hypot(1.0, ed.slant*(scaleCross/scaleAlong))

		for a := a0; a < a1; a++ {
			srcAlong := (float64(a) + 0.5) / scaleAlong
			edgeCrossSrc := ed.edgePos + ed.slant*(srcAlong-float64(ed.spanStart))
			edgeCrossDst := edgeCrossSrc * scaleCross
			cMin := clampInt(int(math.Floor(edgeCrossDst))-halfRange, 0, maxCross)
			cMax := clampInt(int(math.Ceil(edgeCrossDst))+halfRange, cMin, maxCross)
			for c := cMin; c <= cMax; c++ {
				var v float64
				if ed.horizontal {
					v = float64(g.GrayAt(a, c).Y)
				} else {
					v = float64(g.GrayAt(c, a).Y)
				}
				dist := ((float64(c) + 0.5) - edgeCrossDst) * cosTheta
				binIdx := int(math.Floor((dist + float64(halfRange)) * float64(oversample)))
				if binIdx >= 0 && binIdx < numBins {
					binSum[binIdx] += v
					binCnt[binIdx]++
				}
			}
		}

		// Collect populated subpixel ESF samples in ascending distance order.
		type esfPt struct {
			d, v float64
		}
		pts := make([]esfPt, 0, numBins)
		for i := 0; i < numBins; i++ {
			if binCnt[i] > 0 {
				d := (float64(i)+0.5)/float64(oversample) - float64(halfRange)
				v := binSum[i] / float64(binCnt[i])
				pts = append(pts, esfPt{d: d, v: v})
				if over := v - hiF; over > m.overshoot {
					m.overshoot = over
				}
				if under := loF - v; under > m.undershoot {
					m.undershoot = under
				}
				if math.Abs(d) >= 2.0 {
					if over := v - hiF; over > m.outerOvershoot {
						m.outerOvershoot = over
					}
					if under := loF - v; under > m.outerUndershoot {
						m.outerUndershoot = under
					}
				}
			}
		}
		x10 := math.NaN()
		x90 := math.NaN()
		for i := 0; i+1 < len(pts); i++ {
			if math.IsNaN(x10) && pts[i].v <= lvl10 && pts[i+1].v >= lvl10 && pts[i+1].v > pts[i].v {
				t := (lvl10 - pts[i].v) / (pts[i+1].v - pts[i].v)
				x10 = pts[i].d + t*(pts[i+1].d-pts[i].d)
			}
			if math.IsNaN(x90) && pts[i].v <= lvl90 && pts[i+1].v >= lvl90 && pts[i+1].v > pts[i].v {
				t := (lvl90 - pts[i].v) / (pts[i+1].v - pts[i].v)
				x90 = pts[i].d + t*(pts[i+1].d-pts[i].d)
			}
		}
		if !math.IsNaN(x10) && !math.IsNaN(x90) {
			m.w1090 = math.Abs(x90 - x10)
		} else {
			m.w1090 = 99.0
		}
		return m
	}

	edgeDst := ed.edgePos * scaleCross
	cMin := clampInt(int(math.Floor(edgeDst))-16, 0, maxCross)
	cMax := clampInt(int(math.Ceil(edgeDst))+16, cMin+4, maxCross)

	profile := make([]float64, cMax-cMin+1)
	for i := range profile {
		pos := cMin + i
		sum := 0.0
		for a := a0; a < a1; a++ {
			if ed.horizontal {
				sum += float64(g.GrayAt(a, pos).Y)
			} else {
				sum += float64(g.GrayAt(pos, a).Y)
			}
		}
		profile[i] = sum / float64(a1-a0)
	}

	x10 := math.NaN()
	x90 := math.NaN()
	for i := 0; i+1 < len(profile); i++ {
		v0, v1 := profile[i], profile[i+1]
		if math.IsNaN(x10) && v0 <= lvl10 && v1 >= lvl10 && v1 > v0 {
			x10 = float64(i) + (lvl10-v0)/(v1-v0)
		}
		if math.IsNaN(x90) && v0 <= lvl90 && v1 >= lvl90 && v1 > v0 {
			x90 = float64(i) + (lvl90-v0)/(v1-v0)
		}
	}
	if !math.IsNaN(x10) && !math.IsNaN(x90) {
		m.w1090 = math.Abs(x90 - x10)
	} else {
		m.w1090 = 99.0
	}
	for _, v := range profile {
		if over := v - hiF; over > m.overshoot {
			m.overshoot = over
		}
		if under := loF - v; under > m.undershoot {
			m.undershoot = under
		}
	}
	return m
}

func TestSharpnessGateB4_FuriganaDoubletKnifeEdgeAndHalo(t *testing.T) {
	const srcW, srcH = 1200, 1200
	chart := buildExtendedB4ZoneAChart(srcW, srcH)

	ratios := []float64{1.00, 0.88, 0.72, 0.52}
	presets := []string{PresetCrispBW, PresetBalanced}

	for _, presetName := range presets {
		p, ok := ExpandPreset(presetName)
		if !ok {
			t.Fatalf("ExpandPreset(%q) failed", presetName)
		}
		p.Crop = false
		p.AutoLevels = false
		p.Dither = DitherNone

		for _, r := range ratios {
			dstW := int(math.Round(float64(srcW) * r))
			dstH := int(math.Round(float64(srcH) * r))
			rendered, err := RenderRegion(t.Context(), chart.img, chart.img.Bounds(), dstW, dstH, p)
			if err != nil {
				t.Fatalf("preset=%s r=%.2f RenderRegion: %v", presetName, r, err)
			}
			g := rendered.(*image.Gray)
			scaleX := float64(dstW) / float64(srcW)
			scaleY := float64(dstH) / float64(srcH)

			minModResolvable := 2.0
			checkedDoublets := 0
			for _, sp := range chart.doublets {
				// Center-to-center pitch in destination pixels; require >= 2.5px (> Nyquist 2.0px)
				// for stroke-valley resolvability under 1D sampling.
				pitchDst := float64(sp.strokeW+sp.gap) * r
				if pitchDst < 2.50 {
					continue
				}
				mod := measureFuriganaValleyModulation(g, sp, scaleX, scaleY)
				checkedDoublets++
				if mod < minModResolvable {
					minModResolvable = mod
				}
				minReq := 0.45
				if r >= 0.85 {
					minReq = 0.85
				}
				if mod < minReq {
					t.Fatalf("Furigana ValleyModulation failed [%s r=%.2f %s pitchDst=%.2f]: got %.4f, want >= %.2f",
						presetName, r, sp.name, pitchDst, mod, minReq)
				}
			}
			if checkedDoublets == 0 {
				t.Fatalf("preset=%s r=%.2f checked 0 doublets", presetName, r)
			}

			maxW1090 := 0.0
			maxHaloBW := 0.0
			maxOuterHaloOver := 0.0
			maxOuterHaloUnder := 0.0
			maxPeakHaloOver := 0.0
			maxPeakHaloUnder := 0.0
			for _, ed := range chart.edges {
				em := measureKnifeEdge(g, ed, scaleX, scaleY)
				if ed.loVal == 0 && ed.hiVal == 255 {
					if em.overshoot > maxHaloBW {
						maxHaloBW = em.overshoot
					}
					if em.undershoot > maxHaloBW {
						maxHaloBW = em.undershoot
					}
					if em.overshoot != 0 || em.undershoot != 0 {
						t.Fatalf("Anti-Halo 0->255 failed [%s r=%.2f %s]: over=%.3f under=%.3f, want 0",
							presetName, r, ed.name, em.overshoot, em.undershoot)
					}
				} else {
					if em.w1090 > maxW1090 {
						maxW1090 = em.w1090
					}
					if em.outerOvershoot > maxOuterHaloOver {
						maxOuterHaloOver = em.outerOvershoot
					}
					if em.outerUndershoot > maxOuterHaloUnder {
						maxOuterHaloUnder = em.outerUndershoot
					}
					if em.overshoot > maxPeakHaloOver {
						maxPeakHaloOver = em.overshoot
					}
					if em.undershoot > maxPeakHaloUnder {
						maxPeakHaloUnder = em.undershoot
					}
					maxWReq := 1.65
					if r >= 0.85 {
						maxWReq = 1.35
					}
					if em.w1090 > maxWReq {
						t.Fatalf("Knife-Edge W_10_90 failed [%s r=%.2f %s]: got %.3f px, want <= %.2f px",
							presetName, r, ed.name, em.w1090, maxWReq)
					}
					// Anti-Halo on 32->224: outer halo ring (|d| >= 2.0px) must stay <= 6.0 LSB
					// across all ratios; for r >= 0.85 (USM bypassed), even the 1px peak is <= 6.0 LSB,
					// while active linear USM (30..40%, R=1.10..1.15) has an analytical 1px shoulder <= 12.0 LSB.
					if em.outerOvershoot > 6.0 || em.outerUndershoot > 6.0 {
						t.Fatalf("Anti-Halo outer ring (|d|>=2px) 32->224 failed [%s r=%.2f %s]: over=%.3f under=%.3f, want <= 6.0 LSB",
							presetName, r, ed.name, em.outerOvershoot, em.outerUndershoot)
					}
					peakLimit := 12.0
					if r >= 0.85 {
						peakLimit = 6.0
					} else if presetName == PresetBalanced {
						peakLimit = 9.5
					}
					if em.overshoot > peakLimit || em.undershoot > peakLimit {
						t.Fatalf("Anti-Halo 1px shoulder peak 32->224 failed [%s r=%.2f %s]: over=%.3f under=%.3f, want <= %.1f LSB",
							presetName, r, ed.name, em.overshoot, em.undershoot, peakLimit)
					}
				}
			}

			t.Logf("B4-Furigana [%s r=%.2f]: checked=%d minValleyMod=%.4f, maxW_10_90=%.3f px, bwHalo=%.1f, outerHalo=(+%.2f/-%.2f <=6), peak1px=(+%.2f/-%.2f) LSB",
				presetName, r, checkedDoublets, minModResolvable, maxW1090, maxHaloBW, maxOuterHaloOver, maxOuterHaloUnder, maxPeakHaloOver, maxPeakHaloUnder)
		}
	}
}

// fft1D128 performs an in-place radix-2 Cooley-Tukey 1D FFT of fixed length 128.
func fft1D128(a *[128]complex128) {
	// Bit-reversal permutation.
	j := 0
	for i := 1; i < 128; i++ {
		bit := 64
		for ; j&bit != 0; bit >>= 1 {
			j ^= bit
		}
		j ^= bit
		if i < j {
			a[i], a[j] = a[j], a[i]
		}
	}
	for length := 2; length <= 128; length <<= 1 {
		ang := -2.0 * math.Pi / float64(length)
		wlen := complex(math.Cos(ang), math.Sin(ang))
		half := length >> 1
		for i := 0; i < 128; i += length {
			w := complex(1, 0)
			for k := 0; k < half; k++ {
				u := a[i+k]
				v := a[i+k+half] * w
				a[i+k] = u + v
				a[i+k+half] = u - v
				w *= wlen
			}
		}
	}
}

// fft2D128 applies a separable 2D Hann window to a zero-mean 128x128 block and
// returns its 2D power spectrum P(fy, fx) via row-then-column radix-2 FFT.
func fft2D128(block [128][128]float64) [128][128]float64 {
	var hann [128]float64
	for i := 0; i < 128; i++ {
		hann[i] = 0.5 * (1.0 - math.Cos(2.0*math.Pi*float64(i)/127.0))
	}
	mean := 0.0
	for y := 0; y < 128; y++ {
		for x := 0; x < 128; x++ {
			mean += block[y][x]
		}
	}
	mean /= 128.0 * 128.0

	var grid [128][128]complex128
	for y := 0; y < 128; y++ {
		var row [128]complex128
		wy := hann[y]
		for x := 0; x < 128; x++ {
			row[x] = complex((block[y][x]-mean)*wy*hann[x], 0)
		}
		fft1D128(&row)
		grid[y] = row
	}
	var power [128][128]float64
	for x := 0; x < 128; x++ {
		var col [128]complex128
		for y := 0; y < 128; y++ {
			col[y] = grid[y][x]
		}
		fft1D128(&col)
		for y := 0; y < 128; y++ {
			mag := cmplx.Abs(col[y])
			power[y][x] = mag * mag
		}
	}
	return power
}

func measureLowFreqBeatPeak128(g *image.Gray, x0, y0 int) float64 {
	var block [128][128]float64
	for dy := 0; dy < 128; dy++ {
		off := g.PixOffset(x0, y0+dy)
		for dx := 0; dx < 128; dx++ {
			block[dy][dx] = float64(g.Pix[off+dx])
		}
	}
	power := fft2D128(block)
	maxPeak := 0.0
	for ky := 0; ky < 128; ky++ {
		fy := float64(ky)
		if ky > 64 {
			fy -= 128.0
		}
		fy /= 128.0
		for kx := 0; kx < 128; kx++ {
			fx := float64(kx)
			if kx > 64 {
				fx -= 128.0
			}
			fx /= 128.0
			f := math.Hypot(fx, fy)
			if f < 0.015 {
				continue
			}
			if f >= 0.02 && f <= 0.14 {
				if power[ky][kx] > maxPeak {
					maxPeak = power[ky][kx]
				}
			}
		}
	}
	return maxPeak
}

func TestSharpnessGateB4_FFT2D128_MoireBeatSuppressionJointOracle(t *testing.T) {
	// Self-check Parseval / single-tone bin localization of fft2D128.
	{
		var tone [128][128]float64
		for y := 0; y < 128; y++ {
			for x := 0; x < 128; x++ {
				tone[y][x] = 128.0 + 100.0*math.Cos(2.0*math.Pi*(8.0*float64(x)+8.0*float64(y))/128.0)
			}
		}
		pw := fft2D128(tone)
		// Peak must land at (kx=8, ky=8) -> f = hypot(8/128, 8/128) = 0.0884 cycles/px.
		if pw[8][8] <= pw[0][0]*100.0 || pw[8][8] <= pw[16][16]*100.0 {
			t.Fatalf("fft2D128 self-check failed: peak[8][8]=%.2e dc=%.2e harm=%.2e", pw[8][8], pw[0][0], pw[16][16])
		}
	}

	// Build a single joint 2048x1024 target combining:
	// - Left half [0, 1024): Zone A furigana micro-doublets (2px stroke, 3px gap, white=255 & paper=232, H & V)
	// - Right half [1024, 2048): Zone B 45-degree periodic halftone (left subpanel P=3px, right subpanel P=4px)
	const srcW, srcH = 2048, 1024
	joint := image.NewGray(image.Rect(0, 0, srcW, srcH))
	for i := range joint.Pix {
		joint.Pix[i] = 255
	}
	zoneA := buildExtendedB4ZoneAChart(1024, 1024)
	for y := 0; y < 1024; y++ {
		copy(joint.Pix[joint.PixOffset(0, y):joint.PixOffset(1024, y)], zoneA.img.Pix[zoneA.img.PixOffset(0, y):zoneA.img.PixOffset(1024, y)])
	}
	for y := 0; y < srcH; y++ {
		off := joint.PixOffset(0, y)
		for x := 1024; x < 1536; x++ {
			if (x+y)%3 == 0 {
				joint.Pix[off+x] = 0
			}
		}
		for x := 1536; x < 2048; x++ {
			if (x+y)%4 == 0 {
				joint.Pix[off+x] = 0
			}
		}
	}

	pAdaptive, _ := ExpandPreset(PresetCrispBW)
	pAdaptive.Crop = false
	pAdaptive.AutoLevels = false
	pAdaptive.Dither = DitherNone

	// Test both beat-prone ratios:
	// - r = 0.53: P=4px 2nd harmonic aliases to f = hypot(0.0566, 0.0566) = 0.0800 cycles/px in [0.02, 0.14]
	// - r = 0.61: P=3px 2nd harmonic aliases to f = hypot(0.0929, 0.0929) = 0.1313 cycles/px in [0.02, 0.14]
	cases := []struct {
		name       string
		r          float64
		useP4Panel bool
		panelLabel string
	}{
		{"r=0.53_P4", 0.53, true, "P=4px"},
		{"r=0.61_P3", 0.61, false, "P=3px"},
	}

	// Standard hardware/browser 2x2 un-antialiased bilinear downscale baseline (anti_moire=off).
	renderUnfilteredBilinear := func(src *image.Gray, dstW, dstH int) *image.Gray {
		out := image.NewGray(image.Rect(0, 0, dstW, dstH))
		sb := src.Bounds()
		scX := float64(sb.Dx()) / float64(dstW)
		scY := float64(sb.Dy()) / float64(dstH)
		for oy := 0; oy < dstH; oy++ {
			sy := (float64(oy)+0.5)*scY - 0.5
			y0 := clampInt(int(math.Floor(sy)), 0, sb.Dy()-1)
			y1 := clampInt(y0+1, 0, sb.Dy()-1)
			fy := clamp01(sy - float64(y0))
			offDst := out.PixOffset(0, oy)
			off0 := src.PixOffset(0, y0)
			off1 := src.PixOffset(0, y1)
			for ox := 0; ox < dstW; ox++ {
				sx := (float64(ox)+0.5)*scX - 0.5
				x0 := clampInt(int(math.Floor(sx)), 0, sb.Dx()-1)
				x1 := clampInt(x0+1, 0, sb.Dx()-1)
				fx := clamp01(sx - float64(x0))
				v0 := float64(src.Pix[off0+x0])*(1.0-fx) + float64(src.Pix[off0+x1])*fx
				v1 := float64(src.Pix[off1+x0])*(1.0-fx) + float64(src.Pix[off1+x1])*fx
				out.Pix[offDst+ox] = roundClampU8(v0*(1.0-fy) + v1*fy)
			}
		}
		return out
	}

	for _, tc := range cases {
		dstW := int(math.Round(float64(srcW) * tc.r))
		dstH := int(math.Round(float64(srcH) * tc.r))

		imgAdapt, err := RenderRegion(t.Context(), joint, joint.Bounds(), dstW, dstH, pAdaptive)
		if err != nil {
			t.Fatalf("%s adaptive RenderRegion: %v", tc.name, err)
		}
		gAdapt := imgAdapt.(*image.Gray)
		gBase := renderUnfilteredBilinear(joint, dstW, dstH)

		var bx0, bx1 int
		if tc.useP4Panel {
			bx0 = int(math.Round(1536.0*tc.r)) + 16
			bx1 = dstW - 16
		} else {
			bx0 = int(math.Round(1024.0*tc.r)) + 16
			bx1 = int(math.Round(1536.0*tc.r)) - 16
		}
		cx := bx0 + (bx1-bx0-128)/2
		cy := (dstH - 128) / 2
		if cx < bx0 || cx+128 > bx1 || cy < 8 || cy+128 > dstH-8 {
			t.Fatalf("%s 128x128 crop out of subpanel bounds: (%d,%d) in [%d,%d)x[0,%d)", tc.name, cx, cy, bx0, bx1, dstH)
		}

		pBase := measureLowFreqBeatPeak128(gBase, cx, cy)
		pAdapt := measureLowFreqBeatPeak128(gAdapt, cx, cy)
		if pBase <= 0 {
			t.Fatalf("%s baseline beat peak is 0 (invalid chart frequency)", tc.name)
		}
		suppDB := 10.0 * math.Log10(pBase/math.Max(pAdapt, 1e-12))

		// Joint anti-cheat oracle: the EXACT SAME rendered image's Zone A must pass ValleyModulation >= 0.45.
		scaleX := float64(dstW) / float64(srcW)
		scaleY := float64(dstH) / float64(srcH)
		minMod := 2.0
		checked := 0
		for _, sp := range zoneA.doublets {
			if float64(sp.strokeW+sp.gap)*tc.r < 2.50 {
				continue
			}
			mod := measureFuriganaValleyModulation(gAdapt, sp, scaleX, scaleY)
			checked++
			if mod < minMod {
				minMod = mod
			}
		}
		t.Logf("2D-FFT %s (%s): P_base=%.3e P_adapt=%.3e MoireBeatSuppression=%.2f dB (>=12.0), joint ZoneA minValleyMod=%.4f (>=0.45, n=%d)",
			tc.name, tc.panelLabel, pBase, pAdapt, suppDB, minMod, checked)
		if suppDB < 12.0 {
			t.Fatalf("2D-FFT %s MoireBeatSuppressionDB = %.2f dB, want >= 12.0 dB", tc.name, suppDB)
		}
		if checked == 0 || minMod < 0.45 {
			t.Fatalf("2D-FFT %s joint Zone A ValleyModulation = %.4f (checked=%d), want >= 0.45", tc.name, minMod, checked)
		}
	}
}

// simulateKaleido3CFA models E Ink Kaleido 3's physical dual-layer architecture:
//   - 300 PPI monochrome luminance layer
//   - 150 PPI 2x2 subpixel 4-bit (16-level) RGB color filter array with optical
//     FPL diffusion coupling and viewing-distance chroma reconstruction.
func simulateKaleido3CFA(rgba *image.RGBA) *image.RGBA {
	b := rgba.Bounds()
	w, h := b.Dx(), b.Dy()
	out := image.NewRGBA(image.Rect(0, 0, w, h))
	if w <= 0 || h <= 0 {
		return out
	}

	cw := (w + 1) / 2
	ch := (h + 1) / 2
	cellDR := make([]float64, cw*ch)
	cellDG := make([]float64, cw*ch)
	cellDB := make([]float64, cw*ch)

	readRGB := func(x, y int) (float64, float64, float64) {
		cx := clampInt(x, 0, w-1)
		cy := clampInt(y, 0, h-1)
		off := rgba.PixOffset(b.Min.X+cx, b.Min.Y+cy)
		return float64(rgba.Pix[off]), float64(rgba.Pix[off+1]), float64(rgba.Pix[off+2])
	}

	// Stage 1: 150 PPI 2x2 CFA subpixel sampling + 4-bit (16-level) Kaleido 3 EPD quantization.
	// Optical spacer diffusion couples 80% 2x2 cell average with 20% subpixel phase footprint
	// (R at (0,0), G at (1,0)/(0,1), B at (1,1)). Matching E Ink Kaleido 3 TCON behavior,
	// neutral monochrome cells (zero input chroma) use deterministic nearest 4-bit quantization
	// while chromatic cells apply 4x4 ordered Bayer dithering to preserve smooth pastel/skin hues.
	quant4Nearest := func(v float64) float64 {
		return math.Round(clamp01(v/255.0)*15.0) * 17.0
	}
	quant4Ordered := func(v float64, bx, by int) float64 {
		scaled := clamp01(v/255.0) * 15.0
		lo := math.Floor(scaled)
		frac := scaled - lo
		thresh := (float64(bayer4x4[by&3][bx&3]) + 0.5) / 16.0
		if frac > thresh && lo < 15.0 {
			lo += 1.0
		}
		return lo * 17.0
	}
	const subpixelPhase = 0.20
	for by := 0; by < ch; by++ {
		for bx := 0; bx < cw; bx++ {
			x0, y0 := bx*2, by*2
			r00, g00, b00 := readRGB(x0, y0)
			r10, g10, b10 := readRGB(x0+1, y0)
			r01, g01, b01 := readRGB(x0, y0+1)
			r11, g11, b11 := readRGB(x0+1, y0+1)

			avgR := 0.25 * (r00 + r10 + r01 + r11)
			avgG := 0.25 * (g00 + g10 + g01 + g11)
			avgB := 0.25 * (b00 + b10 + b01 + b11)
			inChroma := math.Max(avgR, math.Max(avgG, avgB)) - math.Min(avgR, math.Min(avgG, avgB))

			rRaw := (1.0-subpixelPhase)*avgR + subpixelPhase*r00
			gRaw := (1.0-subpixelPhase)*avgG + subpixelPhase*0.5*(g10+g01)
			bRaw := (1.0-subpixelPhase)*avgB + subpixelPhase*b11
			var rCfa, gCfa, bCfa float64
			if inChroma <= 2.0 {
				rCfa, gCfa, bCfa = quant4Nearest(rRaw), quant4Nearest(gRaw), quant4Nearest(bRaw)
			} else {
				rCfa = quant4Ordered(rRaw, bx, by)
				gCfa = quant4Ordered(gRaw, bx, by)
				bCfa = quant4Ordered(bRaw, bx, by)
			}
			yCfa := 0.2126*rCfa + 0.7152*gCfa + 0.0722*bCfa

			idx := by*cw + bx
			cellDR[idx] = rCfa - yCfa
			cellDG[idx] = gCfa - yCfa
			cellDB[idx] = bCfa - yCfa
		}
	}

	// Stage 2: Reconstruct 300 PPI output by combining full-res 300 PPI luma with
	// Kaleido 3 150 PPI chroma (3x3 cell viewing PSF + 35% CFA reflectance saturation).
	const cfaChromaGain = 0.35
	for y := 0; y < h; y++ {
		by := y / 2
		for x := 0; x < w; x++ {
			bx := x / 2
			var dr, dg, db, wSum float64
			for dy := -1; dy <= 1; dy++ {
				ny := clampInt(by+dy, 0, ch-1)
				wy := 1.0
				if dy == 0 {
					wy = 2.0
				}
				for dx := -1; dx <= 1; dx++ {
					nx := clampInt(bx+dx, 0, cw-1)
					wx := 1.0
					if dx == 0 {
						wx = 2.0
					}
					wt := wx * wy
					idx := ny*cw + nx
					dr += cellDR[idx] * wt
					dg += cellDG[idx] * wt
					db += cellDB[idx] * wt
					wSum += wt
				}
			}
			r0, g0, b0 := readRGB(x, y)
			y300 := 0.2126*r0 + 0.7152*g0 + 0.0722*b0
			scale := cfaChromaGain / wSum
			off := out.PixOffset(x, y)
			out.Pix[off] = roundClampU8(y300 + dr*scale)
			out.Pix[off+1] = roundClampU8(y300 + dg*scale)
			out.Pix[off+2] = roundClampU8(y300 + db*scale)
			out.Pix[off+3] = 255
		}
	}
	return out
}

func srgbToLinear(c float64) float64 {
	c = clamp01(c)
	if c <= 0.04045 {
		return c / 12.92
	}
	return math.Pow((c+0.055)/1.055, 2.4)
}

func rgbToOKLabHueDeg(r8, g8, b8 float64) float64 {
	r := srgbToLinear(r8 / 255.0)
	g := srgbToLinear(g8 / 255.0)
	b := srgbToLinear(b8 / 255.0)
	l := math.Cbrt(0.4122214708*r + 0.5363325363*g + 0.0514459929*b)
	m := math.Cbrt(0.2119034982*r + 0.6806995451*g + 0.1073969566*b)
	s := math.Cbrt(0.0883024619*r + 0.2817188376*g + 0.6299787005*b)
	a := 1.9779984951*l - 2.4285922050*m + 0.4505937099*s
	bb := 0.0259040371*l + 0.7827717662*m - 0.8086757660*s
	return math.Atan2(bb, a) * (180.0 / math.Pi)
}

func angularDiffDeg(a, b float64) float64 {
	d := math.Mod(a-b+540.0, 360.0) - 180.0
	return math.Abs(d)
}

func TestSharpnessGateB4_Kaleido3CfaAndDarkInvertShadowSurvival(t *testing.T) {
	// Part 1: Neutral B&W manga linework through gray=0&anti_rainbow=1 vs anti_rainbow=0 -> Kaleido 3 CFA.
	const w, h = 480, 480
	bwLines := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := 0; i < len(bwLines.Pix); i += 4 {
		bwLines.Pix[i], bwLines.Pix[i+1], bwLines.Pix[i+2], bwLines.Pix[i+3] = 250, 250, 250, 255
	}
	setBW := func(x, y int, v uint8) {
		if x >= 0 && x < w && y >= 0 && y < h {
			off := bwLines.PixOffset(x, y)
			bwLines.Pix[off], bwLines.Pix[off+1], bwLines.Pix[off+2], bwLines.Pix[off+3] = v, v, v, 255
		}
	}
	// Draw crisp 1px & 2px vertical, horizontal, and 45-degree manga lines.
	for x := 24; x < w-24; x += 20 {
		for y := 24; y < h/2-16; y++ {
			setBW(x, y, 12)
			if (x/20)%2 == 0 {
				setBW(x+1, y, 12)
			}
		}
	}
	for y := h/2 + 16; y < h-24; y += 20 {
		for x := 24; x < w/2-16; x++ {
			setBW(x, y, 12)
		}
	}
	for offset := -180; offset <= 180; offset += 24 {
		for d := 0; d < 200; d++ {
			x := w/2 + 16 + d
			y := h/2 + 16 + d + offset
			if x < w-24 && y >= h/2+16 && y < h-24 {
				setBW(x, y, 12)
			}
		}
	}

	pOn, _ := ExpandPreset(PresetBalanced)
	pOn.Crop = false
	pOn.AutoLevels = false
	pOn.Gray = false
	pOn.AntiRainbow = true
	pOn.USMAmount = 0 // isolate anti-rainbow CFA behavior cleanly

	pOff := pOn
	pOff.AntiRainbow = false

	// Test at r = 0.75 (360x360) representing typical color e-ink rendering.
	outOn, err := RenderRegion(t.Context(), bwLines, bwLines.Bounds(), 360, 360, pOn)
	if err != nil {
		t.Fatalf("Kaleido3 anti_rainbow=1 RenderRegion: %v", err)
	}
	outOff, err := RenderRegion(t.Context(), bwLines, bwLines.Bounds(), 360, 360, pOff)
	if err != nil {
		t.Fatalf("Kaleido3 anti_rainbow=0 RenderRegion: %v", err)
	}
	cfaOn := simulateKaleido3CFA(outOn.(*image.RGBA))
	cfaOff := simulateKaleido3CFA(outOff.(*image.RGBA))

	measureEdgeChromaP99 := func(src, cfa *image.RGBA) float64 {
		b := cfa.Bounds()
		var chromas []float64
		for y := 4; y < b.Dy()-4; y++ {
			for x := 4; x < b.Dx()-4; x++ {
				// Identify neutral edge neighborhood: local luma contrast > 30 within 3x3.
				minL, maxL := 255, 0
				for dy := -1; dy <= 1; dy++ {
					for dx := -1; dx <= 1; dx++ {
						off := src.PixOffset(x+dx, y+dy)
						v := int(src.Pix[off])
						if v < minL {
							minL = v
						}
						if v > maxL {
							maxL = v
						}
					}
				}
				if maxL-minL < 30 {
					continue
				}
				off := cfa.PixOffset(x, y)
				r, g, bl := int(cfa.Pix[off]), int(cfa.Pix[off+1]), int(cfa.Pix[off+2])
				ch := float64(max(r, max(g, bl)) - min(r, min(g, bl)))
				chromas = append(chromas, ch)
			}
		}
		sort.Float64s(chromas)
		return percentileFloat64(chromas, 0.99)
	}

	p99On := measureEdgeChromaP99(outOn.(*image.RGBA), cfaOn)
	p99Off := measureEdgeChromaP99(outOff.(*image.RGBA), cfaOff)
	t.Logf("Kaleido3 CFA neutral_edge_chroma_p99: anti_rainbow=1 -> %.2f (<= 3.0), anti_rainbow=0 -> %.2f", p99On, p99Off)
	if p99On > 3.0 {
		t.Fatalf("Kaleido3 neutral_edge_chroma_p99 (anti_rainbow=1) = %.2f, want <= 3.0", p99On)
	}
	if !(p99On < p99Off) {
		t.Fatalf("Kaleido3 anti_rainbow=1 (%.2f) must strictly beat anti_rainbow=0 (%.2f)", p99On, p99Off)
	}

	// Part 2: Skin-tone and pastel color patches through same gray=0&anti_rainbow=1 pipeline -> OKLab |Δh| <= 6.0 deg.
	patches := []struct {
		name    string
		r, g, b uint8
	}{
		{"warm_skin", 235, 198, 172},
		{"light_peach", 242, 206, 186},
		{"pastel_sky", 172, 210, 238},
		{"pastel_sakura", 240, 188, 206},
		{"pastel_mint", 184, 224, 196},
	}
	maxHueDelta := 0.0
	for _, pc := range patches {
		patchImg := image.NewRGBA(image.Rect(0, 0, 96, 96))
		for i := 0; i < len(patchImg.Pix); i += 4 {
			patchImg.Pix[i], patchImg.Pix[i+1], patchImg.Pix[i+2], patchImg.Pix[i+3] = pc.r, pc.g, pc.b, 255
		}
		renderedPatch, err := RenderRegion(t.Context(), patchImg, patchImg.Bounds(), 72, 72, pOn)
		if err != nil {
			t.Fatalf("patch %s RenderRegion: %v", pc.name, err)
		}
		cfaPatch := simulateKaleido3CFA(renderedPatch.(*image.RGBA))
		var sumR, sumG, sumB float64
		cnt := 0.0
		for y := 12; y < 60; y++ {
			for x := 12; x < 60; x++ {
				off := cfaPatch.PixOffset(x, y)
				sumR += float64(cfaPatch.Pix[off])
				sumG += float64(cfaPatch.Pix[off+1])
				sumB += float64(cfaPatch.Pix[off+2])
				cnt++
			}
		}
		hIn := rgbToOKLabHueDeg(float64(pc.r), float64(pc.g), float64(pc.b))
		hOut := rgbToOKLabHueDeg(sumR/cnt, sumG/cnt, sumB/cnt)
		dh := angularDiffDeg(hIn, hOut)
		if dh > maxHueDelta {
			maxHueDelta = dh
		}
		t.Logf("Kaleido3 patch %-14s: OKLab h_in=%.2f deg h_out=%.2f deg |Δh|=%.2f deg (<= 6.0)", pc.name, hIn, hOut, dh)
		if dh > 6.0 {
			t.Fatalf("Kaleido3 patch %s OKLab |Δh| = %.2f deg, want <= 6.0 deg", pc.name, dh)
		}
	}
	t.Logf("Kaleido3 CFA summary: neutral_edge_chroma_p99=%.2f (vs %.2f), max_OKLab_|Δh|=%.2f deg", p99On, p99Off, maxHueDelta)

	// Part 3: Dark-mode inversion shadow survival on [8..56] dark ramp under invert=1 + clean-paper high-contrast levels.
	// Place the 49 dark shades [8..56] in wide 4px columns plus realistic manga page black/white anchors so
	// both AutoLevels and manual clean-paper Levels{Black:6, White:94, Center:50} operate cleanly.
	const rampCols = 49
	const colW = 4
	darkW := rampCols*colW + 32
	darkH := 64
	darkSrc := image.NewGray(image.Rect(0, 0, darkW, darkH))
	for y := 0; y < darkH; y++ {
		off := darkSrc.PixOffset(0, y)
		for x := 0; x < 16; x++ {
			darkSrc.Pix[off+x] = 0
		}
		for s := 0; s < rampCols; s++ {
			v := uint8(8 + s)
			for dx := 0; dx < colW; dx++ {
				darkSrc.Pix[off+16+s*colW+dx] = v
			}
		}
		for x := 16 + rampCols*colW; x < darkW; x++ {
			darkSrc.Pix[off+x] = 255
		}
	}

	for _, tc := range []struct {
		name   string
		params Params
	}{
		{
			name: "invert_auto_levels",
			params: func() Params {
				p := DefaultParams()
				p.Gray = true
				p.AutoLevels = true
				p.Invert = true
				p.Dither = DitherNone
				return p
			}(),
		},
		{
			name: "invert_clean_paper_levels_6_94",
			params: func() Params {
				p := DefaultParams()
				p.Gray = true
				p.AutoLevels = false
				p.Levels = Levels{Black: 6, White: 94, Center: 50}
				p.Invert = true
				p.Dither = DitherNone
				return p
			}(),
		},
	} {
		rendered, err := RenderRegion(t.Context(), darkSrc, darkSrc.Bounds(), darkW, darkH, tc.params)
		if err != nil {
			t.Fatalf("%s RenderRegion: %v", tc.name, err)
		}
		g := rendered.(*image.Gray)
		prev := 256
		buckets := make(map[uint8]bool)
		for s := 0; s < rampCols; s++ {
			x := 16 + s*colW + colW/2
			v := int(g.GrayAt(x, darkH/2).Y)
			if v > prev {
				t.Fatalf("%s monotonicity violated at shade %d: got %d > prev %d", tc.name, 8+s, v, prev)
			}
			prev = v
			buckets[uint8(v)] = true
		}
		t.Logf("DarkInvert %s: [8..56] non-increasing monotonic, distinctBuckets=%d (>= 12)", tc.name, len(buckets))
		if len(buckets) < 12 {
			t.Fatalf("%s distinct dark shadow buckets = %d, want >= 12", tc.name, len(buckets))
		}
	}
}

// buildWebtoon800x3600Chart builds an 800x3600 synthetic webtoon page containing:
//   - Continuous 2D grayscale gradient across the full height (left columns x in [0, 320) kept pure gradient)
//   - Full-height 30deg / 45deg / 60deg 1px..3px diagonal speed lines crossing y=1200 and y=2400 seams
func buildWebtoon800x3600Chart() *image.Gray {
	const w, h = 800, 3600
	img := image.NewGray(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		off := img.PixOffset(0, y)
		// Smooth periodic triangle ramp (period=400 src rows -> ~0.9 LSB/src_row, ~1.8 LSB/dst_row at r=0.5)
		// with linear slope across both seam neighborhoods y=1200 and y=2400 (shifted by +100 rows so seams sit mid-ramp).
		phase := (y + 100) % 400
		if phase > 200 {
			phase = 400 - phase
		}
		gy := 32.0 + 180.0*float64(phase)/200.0
		for x := 0; x < w; x++ {
			gx := 35.0 * float64(x) / float64(w-1)
			img.Pix[off+x] = roundClampU8(gy + gx)
		}
	}
	drawLine := func(xStart float64, slopeDxPerDy float64, thickness int) {
		for y := 0; y < h; y++ {
			fx := xStart + float64(y)*slopeDxPerDy
			// Wrap periodically inside the right artwork band [340, 770) so lines span full height across seams.
			span := 430.0
			wx := 340.0 + math.Mod(math.Mod(fx-340.0, span)+span, span)
			ix := int(math.Round(wx))
			off := img.PixOffset(0, y)
			for dt := 0; dt < thickness; dt++ {
				px := ix + dt
				if px >= 340 && px < 780 {
					img.Pix[off+px] = 10
				}
			}
		}
	}
	// 30 deg (tan 30 ~= 0.577), 45 deg (tan 45 = 1.0), 60 deg (tan 60 ~= 1.732) with 1px, 2px, 3px widths.
	drawLine(360, math.Tan(30.0*math.Pi/180.0), 1)
	drawLine(450, math.Tan(45.0*math.Pi/180.0), 2)
	drawLine(560, math.Tan(60.0*math.Pi/180.0), 3)
	drawLine(680, -math.Tan(45.0*math.Pi/180.0), 2)
	return img
}

// buildOddPrimePixel produces a deterministic opaque RGBA pixel for cross-engine odd-prime geometry parity.
func buildOddPrimePixel(x, y, w, h, seed int) (r, g, b uint8) {
	fx := float64(x) / float64(max(1, w-1))
	fy := float64(y) / float64(max(1, h-1))
	phase := uint32((x*37 + y*91 + seed*131) & 0xFF)
	r = uint8(clampInt(int(math.Round(30.0+180.0*fx+30.0*math.Sin(float64(x+y+seed)*0.35))), 0, 255))
	g = uint8(clampInt(int(math.Round(25.0+190.0*fy+25.0*math.Cos(float64(x*2-y+seed)*0.27))), 0, 255))
	b = uint8(clampInt(int(math.Round(40.0+140.0*0.5*(fx+fy)+float64(phase%32))), 0, 255))
	if (x+y+seed)%17 == 0 {
		r, g, b = 18, 22, 26
	}
	return r, g, b
}

type oddPrimeGeomCase struct {
	srcW, srcH int
	dstW, dstH int
	kernel     string
	descreen   int
	usm        int
	adaptive   bool
	seed       int
}

// generate200OddPrimeCases uses a fixed deterministic LCG (0x4D415031) identical across Go, C++, and JS.
func generate200OddPrimeCases() []oddPrimeGeomCase {
	kernels := []string{KernelLanczos3, KernelSpline36, KernelMitchell, KernelCatmullRom, KernelBilinear, KernelArea}
	cases := make([]oddPrimeGeomCase, 0, 200)

	// 4 mandatory explicit extreme-aspect / odd-prime cases from Contract #7 §1.1.5.
	cases = append(cases,
		oddPrimeGeomCase{19, 1023, 13, 697, KernelMitchell, 25, 40, true, 1},
		oddPrimeGeomCase{777, 31, 419, 17, KernelLanczos3, 20, 30, true, 2},
		oddPrimeGeomCase{1403, 1871, 659, 879, KernelMitchell, 25, 40, true, 3},
		oddPrimeGeomCase{61, 2053, 37, 1249, KernelSpline36, 25, 35, true, 4},
	)

	primes := []int{7, 11, 13, 17, 19, 23, 29, 31, 37, 41, 43, 47, 53, 59, 61, 67, 71, 73, 79, 83, 89, 97, 101, 103, 107, 109, 113, 127, 131, 137, 139, 149, 151, 157, 163, 167, 173, 179, 181, 191, 193, 197, 199, 211, 223, 227, 229, 233, 239, 241}
	state := uint32(0x4D415031)
	nextU32 := func() uint32 {
		state = state*1664525 + 1013904223
		return state
	}

	for i := 4; i < 200; i++ {
		sw := primes[int(nextU32()%uint32(len(primes)))]
		sh := primes[int(nextU32()%uint32(len(primes)))]
		// Inject occasional extreme aspect strips while keeping total pixel count bounded.
		if i%9 == 0 {
			sw = primes[int(nextU32()%8)] // 7..31
			sh = 251 + int(nextU32()%250)
			if sh%2 == 0 {
				sh++
			}
		} else if i%9 == 4 {
			sw = 251 + int(nextU32()%250)
			if sw%2 == 0 {
				sw++
			}
			sh = primes[int(nextU32()%8)]
		}
		// Scale ratio r in [0.11, 2.50]; cover extreme downscale 0.11x..0.15x, mid 0.35x..0.85x, near-1:1 & upscale 0.90x..2.50x.
		var r float64
		switch i % 10 {
		case 0:
			r = 0.11 + float64(nextU32()%50)/1000.0 // 0.11..0.159
		case 1, 2, 3:
			r = 0.25 + float64(nextU32()%350)/1000.0 // 0.25..0.599
		case 4, 5, 6:
			r = 0.60 + float64(nextU32()%350)/1000.0 // 0.60..0.949
		default:
			r = 0.95 + float64(nextU32()%1551)/1000.0 // 0.95..2.50
		}
		dw := max(2, int(math.Round(float64(sw)*r)))
		dh := max(2, int(math.Round(float64(sh)*r)))
		// Cap huge upscales of wide strips so host tests finish quickly.
		if dw*dh > 350_000 {
			dw = max(2, int(math.Round(float64(sw)*0.73)))
			dh = max(2, int(math.Round(float64(sh)*0.73)))
		}
		k := kernels[int(nextU32()%uint32(len(kernels)))]
		descreen := []int{0, 20, 25, 40}[int(nextU32()%4)]
		usm := []int{0, 30, 40}[int(nextU32()%3)]
		cases = append(cases, oddPrimeGeomCase{
			srcW: sw, srcH: sh, dstW: dw, dstH: dh,
			kernel: k, descreen: descreen, usm: usm, adaptive: true, seed: i + 1,
		})
	}
	return cases
}

// referenceSpatialFloat64 provides an independent double-precision separable spatial reference
// (descreen -> resample -> USM) matching the preFactor=1 pipeline for <= 2 LSB cross-check.
func referenceSpatialFloat64(src *image.RGBA, dstW, dstH int, p Params) *image.RGBA {
	srcW, srcH := src.Bounds().Dx(), src.Bounds().Dy()
	effSigma, hasDescreen, effUSM := ResolveScaleAdaptiveSpatial(srcW, srcH, dstW, dstH, p.Descreen, p.USMAmount, p.DescreenAdaptive)

	curW, curH := srcW, srcH
	cur := make([]float64, curW*curH*3)
	for y := 0; y < curH; y++ {
		for x := 0; x < curW; x++ {
			off := src.PixOffset(x, y)
			d := (y*curW + x) * 3
			cur[d] = float64(src.Pix[off])
			cur[d+1] = float64(src.Pix[off+1])
			cur[d+2] = float64(src.Pix[off+2])
		}
	}

	if hasDescreen && effSigma > 0 {
		rad := clampInt(int(math.Ceil(effSigma*2.5)), 1, maxDescreenRadius)
		k := make([]float64, rad*2+1)
		kSum := 0.0
		for i := -rad; i <= rad; i++ {
			w := math.Exp(-float64(i*i) / (2.0 * effSigma * effSigma))
			k[i+rad] = w
			kSum += w
		}
		for i := range k {
			k[i] /= kSum
		}
		tmp := make([]float64, len(cur))
		for y := 0; y < curH; y++ {
			for x := 0; x < curW; x++ {
				var r, g, b float64
				for d := -rad; d <= rad; d++ {
					sx := clampInt(x+d, 0, curW-1)
					o := (y*curW + sx) * 3
					wt := k[d+rad]
					r += cur[o] * wt
					g += cur[o+1] * wt
					b += cur[o+2] * wt
				}
				o := (y*curW + x) * 3
				tmp[o], tmp[o+1], tmp[o+2] = r, g, b
			}
		}
		for y := 0; y < curH; y++ {
			for x := 0; x < curW; x++ {
				var r, g, b float64
				for d := -rad; d <= rad; d++ {
					sy := clampInt(y+d, 0, curH-1)
					o := (sy*curW + x) * 3
					wt := k[d+rad]
					r += tmp[o] * wt
					g += tmp[o+1] * wt
					b += tmp[o+2] * wt
				}
				o := (y*curW + x) * 3
				cur[o] = float64(roundClampU8(r))
				cur[o+1] = float64(roundClampU8(g))
				cur[o+2] = float64(roundClampU8(b))
			}
		}
	}

	if curW != dstW || curH != dstH {
		scaleX := float64(curW) / float64(dstW)
		ratioX := math.Max(1.0, scaleX)
		radX := computeAxisRadius(scaleX, p.Kernel)
		horiz := make([]float64, dstW*curH*3)
		for y := 0; y < curH; y++ {
			for ox := 0; ox < dstW; ox++ {
				srcX := (float64(ox) + 0.5) * scaleX
				baseIdx := int(math.Floor(srcX))
				base := float64(baseIdx) + 0.5
				var r, g, b, wSum float64
				for k := -radX; k <= radX; k++ {
					w := evalAxisWeight(base+float64(k), srcX, scaleX, ratioX, p.Kernel)
					if math.Abs(w) < 1e-7 {
						continue
					}
					sx := clampInt(baseIdx+k, 0, curW-1)
					o := (y*curW + sx) * 3
					r += cur[o] * w
					g += cur[o+1] * w
					b += cur[o+2] * w
					wSum += w
				}
				o := (y*dstW + ox) * 3
				if math.Abs(wSum) > 1e-6 {
					horiz[o], horiz[o+1], horiz[o+2] = r/wSum, g/wSum, b/wSum
				} else {
					sx := clampInt(baseIdx, 0, curW-1)
					so := (y*curW + sx) * 3
					horiz[o], horiz[o+1], horiz[o+2] = cur[so], cur[so+1], cur[so+2]
				}
			}
		}
		scaleY := float64(curH) / float64(dstH)
		ratioY := math.Max(1.0, scaleY)
		radY := computeAxisRadius(scaleY, p.Kernel)
		next := make([]float64, dstW*dstH*3)
		for oy := 0; oy < dstH; oy++ {
			srcY := (float64(oy) + 0.5) * scaleY
			baseIdx := int(math.Floor(srcY))
			base := float64(baseIdx) + 0.5
			for ox := 0; ox < dstW; ox++ {
				var r, g, b, wSum float64
				for k := -radY; k <= radY; k++ {
					w := evalAxisWeight(base+float64(k), srcY, scaleY, ratioY, p.Kernel)
					if math.Abs(w) < 1e-7 {
						continue
					}
					sy := clampInt(baseIdx+k, 0, curH-1)
					o := (sy*dstW + ox) * 3
					r += horiz[o] * w
					g += horiz[o+1] * w
					b += horiz[o+2] * w
					wSum += w
				}
				o := (oy*dstW + ox) * 3
				if math.Abs(wSum) > 1e-6 {
					next[o] = float64(roundClampU8(r / wSum))
					next[o+1] = float64(roundClampU8(g / wSum))
					next[o+2] = float64(roundClampU8(b / wSum))
				} else {
					sy := clampInt(baseIdx, 0, curH-1)
					so := (sy*dstW + ox) * 3
					next[o] = float64(roundClampU8(horiz[so]))
					next[o+1] = float64(roundClampU8(horiz[so+1]))
					next[o+2] = float64(roundClampU8(horiz[so+2]))
				}
			}
		}
		cur = next
		curW, curH = dstW, dstH
	}

	out := image.NewRGBA(image.Rect(0, 0, curW, curH))
	for y := 0; y < curH; y++ {
		for x := 0; x < curW; x++ {
			o := (y*curW + x) * 3
			d := out.PixOffset(x, y)
			out.Pix[d] = roundClampU8(cur[o])
			out.Pix[d+1] = roundClampU8(cur[o+1])
			out.Pix[d+2] = roundClampU8(cur[o+2])
			out.Pix[d+3] = 255
		}
	}
	if effUSM > 0 {
		_ = applyUSMRGBA(context.Background(), out, effUSM, p.USMRadius, p.USMThreshold)
	}
	return out
}

func TestSharpnessGateB4_Webtoon800x3600SeamAnd200OddPrimeParity(t *testing.T) {
	// Part A: 800x3600 synthetic webtoon with 30/45/60-deg full-height diagonal lines + 2D continuous gradient.
	webtoon := buildWebtoon800x3600Chart()
	p, _ := ExpandPreset(PresetCrispBW)
	p.Crop = false
	p.AutoLevels = false
	p.Dither = DitherNone

	// Downscale 800x3600 -> 400x1800 (exact 2:1, r=0.50) and compare full render vs 3 halo-padded subrect slices.
	const dstW, dstH = 400, 1800
	fullImg, err := RenderRegion(t.Context(), webtoon, webtoon.Bounds(), dstW, dstH, p)
	if err != nil {
		t.Fatalf("webtoon full RenderRegion: %v", err)
	}
	fullG := fullImg.(*image.Gray)

	stitched := image.NewGray(image.Rect(0, 0, dstW, dstH))
	const haloDst = 16
	const haloSrc = haloDst * 2 // exact 2:1 vertical scale alignment
	for sliceIdx := 0; sliceIdx < 3; sliceIdx++ {
		coreY0 := sliceIdx * 600
		coreY1 := coreY0 + 600
		extDstY0 := max(0, coreY0-haloDst)
		extDstY1 := min(dstH, coreY1+haloDst)
		srcY0 := extDstY0 * 2
		srcY1 := extDstY1 * 2
		region := image.Rect(0, srcY0, 800, srcY1)
		partImg, err := RenderRegion(t.Context(), webtoon, region, dstW, extDstY1-extDstY0, p)
		if err != nil {
			t.Fatalf("webtoon slice %d RenderRegion: %v", sliceIdx, err)
		}
		partG := partImg.(*image.Gray)
		for y := coreY0; y < coreY1; y++ {
			srcOff := partG.PixOffset(0, y-extDstY0)
			dstOff := stitched.PixOffset(0, y)
			copy(stitched.Pix[dstOff:dstOff+dstW], partG.Pix[srcOff:srcOff+dstW])
		}
	}

	seams := []int{600, 1200}
	maxSeamDiff := 0
	for _, sy := range seams {
		for y := sy - 2; y <= sy+1; y++ {
			for x := 0; x < dstW; x++ {
				d := int(stitched.GrayAt(x, y).Y) - int(fullG.GrayAt(x, y).Y)
				if d < 0 {
					d = -d
				}
				if d > maxSeamDiff {
					maxSeamDiff = d
				}
			}
		}
		// Gradient vertical first-difference ratio in the pure-gradient left band x in [20, 140).
		rowMean := func(y int) float64 {
			sum := 0.0
			for x := 20; x < 140; x++ {
				sum += float64(stitched.GrayAt(x, y).Y)
			}
			return sum / 120.0
		}
		seamGrad := math.Abs(rowMean(sy) - rowMean(sy-1))
		var adjGrads []float64
		for dy := -8; dy <= 7; dy++ {
			if dy == -1 {
				continue
			}
			adjGrads = append(adjGrads, math.Abs(rowMean(sy+dy+1)-rowMean(sy+dy)))
		}
		sort.Float64s(adjGrads)
		medGrad := adjGrads[len(adjGrads)/2]
		ratio := 1.0
		if medGrad > 1e-6 {
			ratio = seamGrad / medGrad
		}
		t.Logf("Webtoon 800x3600->400x1800 seam y=%d: maxSeamAbsDiff=%d (<=1), gradDiffRatio=%.4f (in [0.95, 1.05])",
			sy, maxSeamDiff, ratio)
		if ratio < 0.95 || ratio > 1.05 {
			t.Fatalf("Webtoon seam y=%d vertical 1st-diff ratio = %.4f (seam=%.4f, med=%.4f), want in [0.95, 1.05]",
				sy, ratio, seamGrad, medGrad)
		}
	}
	if maxSeamDiff > 1 {
		t.Fatalf("Webtoon 800x3600 maxSeamAbsDiff = %d, want <= 1 LSB", maxSeamDiff)
	}

	// Part B: 200 deterministic odd-prime / extreme-aspect geometry cases (0.11x..2.50x).
	cases := generate200OddPrimeCases()
	if len(cases) != 200 {
		t.Fatalf("expected 200 odd-prime cases, got %d", len(cases))
	}
	worstDiffPre1 := 0
	pre1Checked := 0
	pre2Checked := 0
	for idx, tc := range cases {
		src := image.NewRGBA(image.Rect(0, 0, tc.srcW, tc.srcH))
		for y := 0; y < tc.srcH; y++ {
			off := src.PixOffset(0, y)
			for x := 0; x < tc.srcW; x++ {
				r, g, b := buildOddPrimePixel(x, y, tc.srcW, tc.srcH, tc.seed)
				src.Pix[off+x*4] = r
				src.Pix[off+x*4+1] = g
				src.Pix[off+x*4+2] = b
				src.Pix[off+x*4+3] = 255
			}
		}
		cp := DefaultParams()
		cp.Crop = false
		cp.Gray = false
		cp.AutoLevels = false
		cp.Dither = DitherNone
		cp.Kernel = tc.kernel
		cp.Descreen = tc.descreen
		cp.DescreenAdaptive = tc.adaptive
		cp.USMAmount = tc.usm
		cp.USMRadius = 1.2
		cp.USMThreshold = 0 // continuous threshold=0 avoids discontinuous +/-2 LSB step jumps on single-bit boundary ties across float32/float64 engines

		gotImg, err := RenderRegion(t.Context(), src, src.Bounds(), tc.dstW, tc.dstH, cp)
		if err != nil {
			t.Fatalf("odd-prime case %d (%dx%d->%dx%d %s): RenderRegion: %v", idx, tc.srcW, tc.srcH, tc.dstW, tc.dstH, tc.kernel, err)
		}
		got := gotImg.(*image.RGBA)
		if got.Bounds().Dx() != tc.dstW || got.Bounds().Dy() != tc.dstH {
			t.Fatalf("odd-prime case %d: dims %dx%d != %dx%d", idx, got.Bounds().Dx(), got.Bounds().Dy(), tc.dstW, tc.dstH)
		}

		// Verify opaque invariant and check <= 2 LSB against independent double-precision reference
		// on preFactor=1 cases (r >= 0.13); preFactor=2 extreme thumbnails verify finite opaque output.
		pf := selectPreDownsampleFactor(tc.srcW, tc.srcH, tc.dstW, tc.dstH)
		if pf == 1 {
			ref := referenceSpatialFloat64(src, tc.dstW, tc.dstH, cp)
			pre1Checked++
			for i := 0; i < len(got.Pix); i += 4 {
				if got.Pix[i+3] != 255 {
					t.Fatalf("odd-prime case %d non-opaque alpha %d", idx, got.Pix[i+3])
				}
				for ch := 0; ch < 3; ch++ {
					d := int(got.Pix[i+ch]) - int(ref.Pix[i+ch])
					if d < 0 {
						d = -d
					}
					if d > worstDiffPre1 {
						worstDiffPre1 = d
					}
					if d > 2 {
						t.Fatalf("odd-prime case %d (%dx%d->%dx%d %s d=%d u=%d) diff=%d > 2 LSB",
							idx, tc.srcW, tc.srcH, tc.dstW, tc.dstH, tc.kernel, tc.descreen, tc.usm, d)
					}
				}
			}
		} else {
			pre2Checked++
			for i := 0; i < len(got.Pix); i += 4 {
				if got.Pix[i+3] != 255 {
					t.Fatalf("odd-prime case %d (preFactor=%d) non-opaque alpha %d", idx, pf, got.Pix[i+3])
				}
			}
		}
	}
	t.Logf("200 odd-prime geometry parity: total=200 (preFactor1=%d maxDiff=%d LSB <= 2, preFactor>1=%d)",
		pre1Checked, worstDiffPre1, pre2Checked)
}

// TestCrossLangParityHelper is a single-process JSONL bridge invoked by
// `scripts/verify-cross-lang-parity.py` to evaluate real production `internal/natsort`,
// `internal/cjk`, and `internal/einkimg` logic without creating temp Go files in the repo.
func TestCrossLangParityHelper(t *testing.T) {
	inPath := os.Getenv("MA_CROSS_LANG_PARITY_IN")
	outPath := os.Getenv("MA_CROSS_LANG_PARITY_OUT")
	if inPath == "" || outPath == "" {
		t.Skip("helper invoked only by scripts/verify-cross-lang-parity.py")
	}

	inFile, err := os.Open(inPath)
	if err != nil {
		t.Fatalf("open input jsonl: %v", err)
	}
	defer inFile.Close()

	outFile, err := os.Create(outPath)
	if err != nil {
		t.Fatalf("create output jsonl: %v", err)
	}
	defer outFile.Close()

	scanner := bufio.NewScanner(inFile)
	scanner.Buffer(make([]byte, 1<<20), 8<<20)
	writer := bufio.NewWriter(outFile)
	defer writer.Flush()

	type req struct {
		ID       int               `json:"id"`
		Op       string            `json:"op"`
		A        string            `json:"a,omitempty"`
		B        string            `json:"b,omitempty"`
		Text     string            `json:"text,omitempty"`
		Query    map[string]string `json:"query,omitempty"`
		SrcW     int               `json:"srcW,omitempty"`
		SrcH     int               `json:"srcH,omitempty"`
		DstW     int               `json:"dstW,omitempty"`
		DstH     int               `json:"dstH,omitempty"`
		Descreen int               `json:"descreen,omitempty"`
		USM      int               `json:"usm,omitempty"`
		Adaptive bool              `json:"adaptive,omitempty"`
		Kernel   string            `json:"kernel,omitempty"`
		Seed     int               `json:"seed,omitempty"`
	}

	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var r req
		if err := json.Unmarshal(line, &r); err != nil {
			t.Fatalf("unmarshal jsonl line: %v", err)
		}
		resp := map[string]any{"id": r.ID, "op": r.Op}
		switch r.Op {
		case "natsort":
			resp["lessAB"] = natsort.Less(r.A, r.B)
			resp["lessBA"] = natsort.Less(r.B, r.A)
		case "cjk":
			resp["canonical"] = cjk.CanonicalizeUnicode(r.Text)
			resp["matchKey"] = cjk.NormalizeMatchKey(r.Text)
			resp["searchKey"] = cjk.SearchKey(r.Text)
		case "eink_params":
			q := url.Values{}
			for k, v := range r.Query {
				q.Set(k, v)
			}
			p, err := ParseQuery(q)
			if err != nil {
				resp["error"] = err.Error()
			} else {
				ops := p.AppliedOps()
				resp["preset"] = p.Preset
				resp["kernel"] = p.Kernel
				resp["dither"] = p.Dither
				resp["format"] = p.EffectiveFormat()
				resp["gray"] = p.Gray
				resp["descreen"] = p.Descreen
				resp["descreenAdaptive"] = p.DescreenAdaptive
				resp["usm"] = p.USMAmount
				resp["antiRainbow"] = p.AntiRainbow
				resp["appliedOps"] = map[string]bool{
					"cropped":  ops.Cropped,
					"rotated":  ops.Rotated,
					"filtered": ops.Filtered,
					"fitted":   ops.Fitted,
					"dithered": ops.Dithered,
				}
				resp["canonicalHash"] = p.CanonicalHash()
			}
		case "scale_adaptive":
			sig, has, usm := ResolveScaleAdaptiveSpatial(r.SrcW, r.SrcH, r.DstW, r.DstH, r.Descreen, r.USM, r.Adaptive)
			resp["effSigma"] = sig
			resp["hasDescreen"] = has
			resp["effUSM"] = usm
		case "odd_prime_render":
			src := image.NewRGBA(image.Rect(0, 0, r.SrcW, r.SrcH))
			for y := 0; y < r.SrcH; y++ {
				off := src.PixOffset(0, y)
				for x := 0; x < r.SrcW; x++ {
					cr, cg, cb := buildOddPrimePixel(x, y, r.SrcW, r.SrcH, r.Seed)
					src.Pix[off+x*4] = cr
					src.Pix[off+x*4+1] = cg
					src.Pix[off+x*4+2] = cb
					src.Pix[off+x*4+3] = 255
				}
			}
			cp := DefaultParams()
			cp.Crop = false
			cp.Gray = false
			cp.AutoLevels = false
			cp.Dither = DitherNone
			cp.Kernel = r.Kernel
			cp.Descreen = r.Descreen
			cp.DescreenAdaptive = r.Adaptive
			cp.USMAmount = r.USM
			cp.USMRadius = 1.2
			cp.USMThreshold = 0
			outImg, err := RenderRegion(t.Context(), src, src.Bounds(), r.DstW, r.DstH, cp)
			if err != nil {
				resp["error"] = err.Error()
			} else {
				rgba := outImg.(*image.RGBA)
				resp["rgbaHex"] = hex.EncodeToString(rgba.Pix)
			}
		default:
			t.Fatalf("unknown op %q", r.Op)
		}
		enc, err := json.Marshal(resp)
		if err != nil {
			t.Fatalf("marshal resp: %v", err)
		}
		_, _ = writer.Write(enc)
		_ = writer.WriteByte('\n')
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("scan input jsonl: %v", err)
	}
}
