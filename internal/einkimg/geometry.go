package einkimg

import (
	"context"
	"image"
	"image/color"
	"math"
)

const cancelRowMask = 15 // Check ctx.Err() every 16 rows.

func checkRowCtx(ctx context.Context, row int) error {
	if ctx != nil && (row&cancelRowMask) == 0 {
		return ctx.Err()
	}
	return nil
}

func comicInkSlow(src image.Image, x, y int) bool {
	r, g, b, a := src.At(x, y).RGBA()
	return min(r, g, b)+0xffff-a < 0xf000
}

func scanRowInkSpan(src image.Image, y, minX, maxX int) (left, right int) {
	left, right = maxX, minX
	switch img := src.(type) {
	case *image.RGBA:
		off := img.PixOffset(minX, y)
		for x := minX; x < maxX; x++ {
			r := img.Pix[off]
			g := img.Pix[off+1]
			b := img.Pix[off+2]
			a := img.Pix[off+3]
			var isInk bool
			if a == 255 {
				isInk = min(r, g, b) < 240
			} else if a > 0 {
				isInk = uint32(min(r, g, b))*0x101+0xffff-uint32(a)*0x101 < 0xf000
			}
			if isInk {
				if left == maxX {
					left = x
				}
				right = x + 1
			}
			off += 4
		}
		return left, right
	case *image.NRGBA:
		off := img.PixOffset(minX, y)
		for x := minX; x < maxX; x++ {
			a := img.Pix[off+3]
			var isInk bool
			if a == 255 {
				isInk = min(img.Pix[off], img.Pix[off+1], img.Pix[off+2]) < 240
			} else if a > 0 {
				r, g, b, a16 := color.NRGBA{R: img.Pix[off], G: img.Pix[off+1], B: img.Pix[off+2], A: a}.RGBA()
				isInk = min(r, g, b)+0xffff-a16 < 0xf000
			}
			if isInk {
				if left == maxX {
					left = x
				}
				right = x + 1
			}
			off += 4
		}
		return left, right
	case *image.Gray:
		off := img.PixOffset(minX, y)
		for x := minX; x < maxX; x++ {
			if img.Pix[off] < 240 {
				if left == maxX {
					left = x
				}
				right = x + 1
			}
			off++
		}
		return left, right
	case *image.YCbCr:
		for x := minX; x < maxX; x++ {
			yi := img.YOffset(x, y)
			ci := img.COffset(x, y)
			r, g, b := color.YCbCrToRGB(img.Y[yi], img.Cb[ci], img.Cr[ci])
			if min(r, g, b) < 240 {
				if left == maxX {
					left = x
				}
				right = x + 1
			}
		}
		return left, right
	default:
		for x := minX; x < maxX; x++ {
			if comicInkSlow(src, x, y) {
				if left == maxX {
					left = x
				}
				right = x + 1
			}
		}
		return left, right
	}
}

// CropComicMargins trims outer white margins within bounds while preserving
// page layout and stripping isolated narrow page numbers in the bottom 10%.
func CropComicMargins(src image.Image, bounds image.Rectangle) image.Rectangle {
	rect, _ := CropComicMarginsCtx(context.Background(), src, bounds)
	return rect
}

// CropComicMarginsCtx performs CropComicMargins with cooperative cancellation every 16 rows.
func CropComicMarginsCtx(ctx context.Context, src image.Image, bounds image.Rectangle) (image.Rectangle, error) {
	b := bounds.Intersect(src.Bounds())
	if b.Empty() {
		return bounds, nil
	}
	var ink, artwork, footer image.Rectangle
	footerTop := b.Max.Y - b.Dy()/10
	maxFooterW := b.Dx() / 8
	for y := b.Min.Y; y < b.Max.Y; y++ {
		if err := checkRowCtx(ctx, y-b.Min.Y); err != nil {
			return image.Rectangle{}, err
		}
		left, right := scanRowInkSpan(src, y, b.Min.X, b.Max.X)
		if right <= left {
			continue
		}
		row := image.Rect(left, y, right, y+1)
		ink = ink.Union(row)
		// A short, narrow band in the bottom 10% can be a page number.
		if y < footerTop || row.Dx() > maxFooterW {
			artwork, footer = ink, image.Rectangle{}
		} else {
			footer = footer.Union(row)
		}
	}
	if !footer.Empty() && footer.Dx() <= maxFooterW && footer.Dy() <= b.Dy()/22 &&
		!artwork.Empty() && footer.Min.Y-artwork.Max.Y >= max(3, b.Dy()/40) {
		return artwork, nil
	}
	if ink.Empty() {
		return b, nil
	}
	return ink, nil
}

// CropHorizontalMargins trims ONLY left and right white margins within bounds,
// strictly preserving bounds.Min.Y and bounds.Max.Y (for webtoon subrect slices).
func CropHorizontalMargins(src image.Image, bounds image.Rectangle) image.Rectangle {
	rect, _ := CropHorizontalMarginsCtx(context.Background(), src, bounds)
	return rect
}

// CropHorizontalMarginsCtx performs horizontal-only margin cropping with cancellation every 16 rows.
func CropHorizontalMarginsCtx(ctx context.Context, src image.Image, bounds image.Rectangle) (image.Rectangle, error) {
	b := bounds.Intersect(src.Bounds())
	if b.Empty() {
		return bounds, nil
	}
	minLeft, maxRight := b.Max.X, b.Min.X
	for y := b.Min.Y; y < b.Max.Y; y++ {
		if err := checkRowCtx(ctx, y-b.Min.Y); err != nil {
			return image.Rectangle{}, err
		}
		left, right := scanRowInkSpan(src, y, b.Min.X, b.Max.X)
		if right > left {
			if left < minLeft {
				minLeft = left
			}
			if right > maxRight {
				maxRight = right
			}
			if minLeft == b.Min.X && maxRight == b.Max.X {
				// Early exit: full horizontal span already contains ink.
				return b, nil
			}
		}
	}
	if maxRight <= minLeft {
		return b, nil
	}
	return image.Rect(minLeft, b.Min.Y, maxRight, b.Max.Y), nil
}

// ResolveRegion computes the effective crop region strictly in pre-rotation original
// image coordinates for subrect slicing, outer crop, spread split, and KCC second-pass gutter crop.
func ResolveRegion(ctx context.Context, src image.Image, p Params) (image.Rectangle, error) {
	orig := src.Bounds()
	if orig.Empty() {
		return image.Rectangle{}, ErrInvalidParams
	}

	// Path A: Original-coordinate subrect slice (webtoon strip).
	// Preserves vertical [Y, Y+H) strictly; crop=1 performs ONLY left/right horizontal trim.
	if p.Subrect != nil {
		if p.Subrect.X < 0 || p.Subrect.Y < 0 || p.Subrect.W <= 0 || p.Subrect.H <= 0 {
			return image.Rectangle{}, ErrInvalidParams
		}
		if p.Subrect.X >= orig.Dx() || p.Subrect.Y >= orig.Dy() {
			return image.Rectangle{}, ErrEmptySubrect
		}
		w := min(p.Subrect.W, orig.Dx()-p.Subrect.X)
		h := min(p.Subrect.H, orig.Dy()-p.Subrect.Y)
		region := image.Rect(
			orig.Min.X+p.Subrect.X,
			orig.Min.Y+p.Subrect.Y,
			orig.Min.X+p.Subrect.X+w,
			orig.Min.Y+p.Subrect.Y+h,
		)
		if region.Empty() {
			return image.Rectangle{}, ErrEmptySubrect
		}
		if region.Dx() >= 2 {
			mid := region.Min.X + region.Dx()/2
			switch p.Part {
			case PartLeft:
				region = image.Rect(region.Min.X, region.Min.Y, mid, region.Max.Y)
			case PartRight:
				region = image.Rect(mid, region.Min.Y, region.Max.X, region.Max.Y)
			}
		}
		if p.Crop {
			var err error
			region, err = CropHorizontalMarginsCtx(ctx, src, region)
			if err != nil {
				return image.Rectangle{}, err
			}
		}
		return region, nil
	}

	// Path B: Full page or double-page spread.
	region := orig
	if p.Crop {
		var err error
		region, err = CropComicMarginsCtx(ctx, src, region)
		if err != nil {
			return image.Rectangle{}, err
		}
	}
	if p.Part == PartLeft || p.Part == PartRight {
		if region.Dx() >= 2 {
			mid := region.Min.X + region.Dx()/2
			if p.Part == PartLeft {
				region = image.Rect(region.Min.X, region.Min.Y, mid, region.Max.Y)
			} else {
				region = image.Rect(mid, region.Min.Y, region.Max.X, region.Max.Y)
			}
		}
		// KCC second-pass inner binding gutter crop after spread split.
		if p.Crop {
			var err error
			region, err = CropComicMarginsCtx(ctx, src, region)
			if err != nil {
				return image.Rectangle{}, err
			}
		}
	}
	return region, nil
}

// ComputeTargetSize resolves final pixel dimensions after rotation and fit policy.
func ComputeTargetSize(srcW, srcH int, p Params) (int, int, error) {
	if srcW <= 0 || srcH <= 0 {
		return 0, 0, ErrInvalidParams
	}
	dstW, dstH := srcW, srcH
	if (p.Width > 0 || p.Height > 0) && p.Fit != FitOriginal {
		var scale float64
		switch p.Fit {
		case FitWidth:
			if p.Width > 0 {
				scale = float64(p.Width) / float64(srcW)
			} else {
				scale = float64(p.Height) / float64(srcH)
			}
		case FitHeight:
			if p.Height > 0 {
				scale = float64(p.Height) / float64(srcH)
			} else {
				scale = float64(p.Width) / float64(srcW)
			}
		case FitCover:
			switch {
			case p.Width > 0 && p.Height > 0:
				scale = math.Max(float64(p.Width)/float64(srcW), float64(p.Height)/float64(srcH))
			case p.Width > 0:
				scale = float64(p.Width) / float64(srcW)
			default:
				scale = float64(p.Height) / float64(srcH)
			}
		default: // FitContain
			switch {
			case p.Width > 0 && p.Height > 0:
				scale = math.Min(float64(p.Width)/float64(srcW), float64(p.Height)/float64(srcH))
			case p.Width > 0:
				scale = float64(p.Width) / float64(srcW)
			default:
				scale = float64(p.Height) / float64(srcH)
			}
		}
		if scale > 0 && !math.IsNaN(scale) && !math.IsInf(scale, 0) {
			dstW = max(1, int(math.Round(float64(srcW)*scale)))
			dstH = max(1, int(math.Round(float64(srcH)*scale)))
		}
	}
	if dstW > MaxOutputEdge || dstH > MaxOutputEdge || dstW > MaxOutputPixels/dstH {
		return 0, 0, ErrImageTooLarge
	}
	return dstW, dstH, nil
}

// orientedView provides zero-copy cropped + rotated pixel access flattened over white,
// with optional on-the-fly integer 2x/4x box area-average pre-downsampling.
type orientedView struct {
	src       image.Image
	rgba      *image.RGBA
	nrgba     *image.NRGBA
	gray      *image.Gray
	ycbcr     *image.YCbCr
	region    image.Rectangle
	rotate    int // 0, 90, 180, 270 clockwise
	vw, vh    int // rotated view dimensions
	preFactor int // 1, 2, or 4
	preW      int
	preH      int
}

func newOrientedView(src image.Image, region image.Rectangle, rotate, preFactor int) orientedView {
	v := orientedView{
		src:       src,
		region:    region,
		rotate:    rotate,
		preFactor: max(1, preFactor),
	}
	switch img := src.(type) {
	case *image.RGBA:
		v.rgba = img
	case *image.NRGBA:
		v.nrgba = img
	case *image.Gray:
		v.gray = img
	case *image.YCbCr:
		v.ycbcr = img
	}
	if rotate == 90 || rotate == 270 {
		v.vw = region.Dy()
		v.vh = region.Dx()
	} else {
		v.vw = region.Dx()
		v.vh = region.Dy()
	}
	v.preW = (v.vw + v.preFactor - 1) / v.preFactor
	v.preH = (v.vh + v.preFactor - 1) / v.preFactor
	return v
}

func (v *orientedView) mapCoord(vx, vy int) (sx, sy int) {
	b := v.region
	switch v.rotate {
	case 90:
		return b.Min.X + vy, b.Max.Y - 1 - vx
	case 180:
		return b.Max.X - 1 - vx, b.Max.Y - 1 - vy
	case 270:
		return b.Max.X - 1 - vy, b.Min.Y + vx
	default:
		return b.Min.X + vx, b.Min.Y + vy
	}
}

// rgbOverWhite reads a single source pixel composited over opaque white.
func (v *orientedView) rgbOverWhite(sx, sy int) (r, g, b uint8) {
	if v.rgba != nil {
		off := v.rgba.PixOffset(sx, sy)
		a := v.rgba.Pix[off+3]
		if a == 255 {
			return v.rgba.Pix[off], v.rgba.Pix[off+1], v.rgba.Pix[off+2]
		}
		if a == 0 {
			return 255, 255, 255
		}
		inv := uint16(255 - a)
		return uint8(min(255, uint16(v.rgba.Pix[off])+inv)),
			uint8(min(255, uint16(v.rgba.Pix[off+1])+inv)),
			uint8(min(255, uint16(v.rgba.Pix[off+2])+inv))
	}
	if v.nrgba != nil {
		off := v.nrgba.PixOffset(sx, sy)
		a := v.nrgba.Pix[off+3]
		if a == 255 {
			return v.nrgba.Pix[off], v.nrgba.Pix[off+1], v.nrgba.Pix[off+2]
		}
		if a == 0 {
			return 255, 255, 255
		}
		a16 := uint32(a)
		inv := uint32(255 - a)
		return uint8((uint32(v.nrgba.Pix[off])*a16 + 255*inv + 127) / 255),
			uint8((uint32(v.nrgba.Pix[off+1])*a16 + 255*inv + 127) / 255),
			uint8((uint32(v.nrgba.Pix[off+2])*a16 + 255*inv + 127) / 255)
	}
	if v.gray != nil {
		y := v.gray.Pix[v.gray.PixOffset(sx, sy)]
		return y, y, y
	}
	if v.ycbcr != nil {
		yi := v.ycbcr.YOffset(sx, sy)
		ci := v.ycbcr.COffset(sx, sy)
		return color.YCbCrToRGB(v.ycbcr.Y[yi], v.ycbcr.Cb[ci], v.ycbcr.Cr[ci])
	}
	r16, g16, b16, a16 := v.src.At(sx, sy).RGBA()
	if a16 == 0xffff {
		return uint8(r16 >> 8), uint8(g16 >> 8), uint8(b16 >> 8)
	}
	if a16 == 0 {
		return 255, 255, 255
	}
	inv := 0xffff - a16
	return uint8(min(0xffff, r16+inv) >> 8),
		uint8(min(0xffff, g16+inv) >> 8),
		uint8(min(0xffff, b16+inv) >> 8)
}

func lumaBT709U8(r, g, b uint8) uint8 {
	// Exact rounded BT.709 luminance in [0..255]: 0.2126*R + 0.7152*G + 0.0722*B.
	y := int(math.Round(0.2126*float64(r) + 0.7152*float64(g) + 0.0722*float64(b)))
	if y < 0 {
		return 0
	}
	if y > 255 {
		return 255
	}
	return uint8(y)
}

func (v *orientedView) readPreRowGray(py, x0, count int, dst []uint8) {
	if py < 0 {
		py = 0
	} else if py >= v.preH {
		py = v.preH - 1
	}
	if v.preFactor == 1 {
		if v.rotate == 0 && v.gray != nil {
			off := v.gray.PixOffset(v.region.Min.X+x0, v.region.Min.Y+py)
			copy(dst[:count], v.gray.Pix[off:off+count])
			return
		}
		for i := 0; i < count; i++ {
			sx, sy := v.mapCoord(x0+i, py)
			if v.gray != nil {
				dst[i] = v.gray.Pix[v.gray.PixOffset(sx, sy)]
			} else {
				r, g, b := v.rgbOverWhite(sx, sy)
				dst[i] = lumaBT709U8(r, g, b)
			}
		}
		return
	}
	f := v.preFactor
	vy0 := py * f
	vy1 := min(v.vh, vy0+f)
	for i := 0; i < count; i++ {
		vx0 := (x0 + i) * f
		vx1 := min(v.vw, vx0+f)
		sum := 0
		n := 0
		for vy := vy0; vy < vy1; vy++ {
			for vx := vx0; vx < vx1; vx++ {
				sx, sy := v.mapCoord(vx, vy)
				if v.gray != nil {
					sum += int(v.gray.Pix[v.gray.PixOffset(sx, sy)])
				} else {
					r, g, b := v.rgbOverWhite(sx, sy)
					sum += int(lumaBT709U8(r, g, b))
				}
				n++
			}
		}
		dst[i] = uint8((sum + n/2) / n)
	}
}

func (v *orientedView) readPreRowRGB(py, x0, count int, dst []uint8) {
	if py < 0 {
		py = 0
	} else if py >= v.preH {
		py = v.preH - 1
	}
	if v.preFactor == 1 {
		for i := 0; i < count; i++ {
			sx, sy := v.mapCoord(x0+i, py)
			r, g, b := v.rgbOverWhite(sx, sy)
			o := i * 3
			dst[o] = r
			dst[o+1] = g
			dst[o+2] = b
		}
		return
	}
	f := v.preFactor
	vy0 := py * f
	vy1 := min(v.vh, vy0+f)
	for i := 0; i < count; i++ {
		vx0 := (x0 + i) * f
		vx1 := min(v.vw, vx0+f)
		var sr, sg, sb, n int
		for vy := vy0; vy < vy1; vy++ {
			for vx := vx0; vx < vx1; vx++ {
				sx, sy := v.mapCoord(vx, vy)
				r, g, b := v.rgbOverWhite(sx, sy)
				sr += int(r)
				sg += int(g)
				sb += int(b)
				n++
			}
		}
		o := i * 3
		dst[o] = uint8((sr + n/2) / n)
		dst[o+1] = uint8((sg + n/2) / n)
		dst[o+2] = uint8((sb + n/2) / n)
	}
}
