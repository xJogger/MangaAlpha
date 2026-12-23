package kobo

import (
	"context"
	"image"
	"math"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/einkimg"
)

const (
	maxImageEdge   = 3200
	maxImagePixels = 24_000_000
)

func cropComicMargins(src image.Image) image.Rectangle {
	return einkimg.CropComicMargins(src, src.Bounds())
}

func cropComicMarginsCtx(ctx context.Context, src image.Image, bounds image.Rectangle) (image.Rectangle, error) {
	return einkimg.CropComicMarginsCtx(ctx, src, bounds)
}

type comicPart struct {
	bounds   image.Rectangle
	rotation int
}

func comicParts(b image.Rectangle, spread, direction string) []comicPart {
	if float64(b.Dx()) <= 1.15*float64(b.Dy()) || b.Dx() < 2 || spread == "keep" {
		return []comicPart{{bounds: b}}
	}
	if spread == "rotate" {
		rotation := 1
		if direction == "rtl" {
			rotation = -1
		}
		return []comicPart{{bounds: b, rotation: rotation}}
	}
	mid := b.Min.X + b.Dx()/2
	left := comicPart{bounds: image.Rect(b.Min.X, b.Min.Y, mid, b.Max.Y)}
	right := comicPart{bounds: image.Rect(mid, b.Min.Y, b.Max.X, b.Max.Y)}
	if direction == "rtl" {
		return []comicPart{right, left}
	}
	return []comicPart{left, right}
}

func comicUsesPNG(model ModelPreset, device database.KoboDevice) bool {
	return !model.PreserveOriginal && !model.IsColor && normalizeKoboDitherMode(device.DitherMode) != einkimg.DitherNone
}

func processComicImage(src image.Image, part comicPart, model ModelPreset, device database.KoboDevice) image.Image {
	img, err := processComicImageCtx(context.Background(), src, part, model, device)
	if err != nil {
		return src
	}
	return img
}

func processComicImageCtx(ctx context.Context, src image.Image, part comicPart, model ModelPreset, device database.KoboDevice) (image.Image, error) {
	w, h := part.bounds.Dx(), part.bounds.Dy()
	rot := 0
	if part.rotation > 0 {
		rot = 90
		w, h = h, w
	} else if part.rotation < 0 {
		rot = 270
		w, h = h, w
	}
	if w <= 0 || h <= 0 {
		return nil, einkimg.ErrInvalidParams
	}

	scale := min(1, float64(maxImageEdge)/float64(max(w, h)), math.Sqrt(float64(maxImagePixels)/float64(w)/float64(h)))
	if !model.PreserveOriginal {
		scale = min(float64(model.Width)/float64(w), float64(model.Height)/float64(h))
	}
	dstW := max(1, int(math.Round(float64(w)*scale)))
	dstH := max(1, int(math.Round(float64(h)*scale)))

	descreen := max(0, min(einkimg.MaxDescreen, device.Descreen))
	params := einkimg.DefaultParams()
	params.Rotate = rot
	params.Kernel = einkimg.KernelCatmullRom
	params.Descreen = descreen

	if model.PreserveOriginal || model.IsColor {
		params.Gray = false
		params.AutoLevels = false
		params.Gamma = 1.0
		params.AntiRainbow = model.IsColor && device.AntiRainbow
		params.Dither = einkimg.DitherNone
	} else {
		gamma := device.Gamma
		if gamma <= 0 || math.IsNaN(gamma) || math.IsInf(gamma, 0) {
			gamma = 1.0
		} else if gamma < 0.1 {
			gamma = 0.1
		} else if gamma > 10.0 {
			gamma = 10.0
		}
		params.Gray = true
		params.AutoLevels = true
		params.Gamma = gamma
		params.AntiRainbow = false
		params.Dither = normalizeKoboDitherMode(device.DitherMode)
	}

	return einkimg.RenderRegion(ctx, src, part.bounds, dstW, dstH, params)
}
