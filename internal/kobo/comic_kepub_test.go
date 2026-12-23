package kobo

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"io"
	"strings"
	"testing"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestModelPresetsAndProfile(t *testing.T) {
	dimensions := map[string][2]int{
		"mini": {600, 800}, "touch": {600, 800}, "glo": {758, 1024}, "nia": {758, 1024}, "aura": {758, 1024},
		"aura_hd": {1080, 1440}, "aura_h2o": {1080, 1430}, "aura_one": {1404, 1872},
		"clara_hd": {1072, 1448}, "clara_2e": {1072, 1448}, "clara_bw": {1072, 1448}, "clara_colour": {1072, 1448},
		"libra_h2o": {1264, 1680}, "libra_2": {1264, 1680}, "libra_colour": {1264, 1680},
		"forma": {1440, 1920}, "sage": {1440, 1920}, "elipsa": {1404, 1872}, "elipsa_2e": {1404, 1872},
	}
	if got := len(ModelPresets()); got != len(dimensions)+2 {
		t.Fatalf("preset count=%d", got)
	}
	for name, size := range dimensions {
		id := "kobo_" + name
		model, err := ResolveModel(database.KoboDevice{ModelID: id})
		if err != nil || model.Width != size[0] || model.Height != size[1] || model.IsColor != strings.HasSuffix(name, "_colour") {
			t.Fatalf("%s: %+v, %v", id, model, err)
		}
		if matched, ok := MatchDetectedModel(model.Name); !ok || matched != model {
			t.Fatalf("header %s: %+v %t", model.Name, matched, ok)
		}
	}
	if matched, ok := MatchDetectedModel("  Kobo Libra Color "); !ok || matched.ID != "kobo_libra_colour" {
		t.Fatalf("normalized header: %+v %t", matched, ok)
	}
	if _, ok := MatchDetectedModel("unknown model"); ok {
		t.Fatal("matched unknown model")
	}
	original, err := ResolveModel(database.KoboDevice{DetectedModel: "Kobo Sage"})
	if err != nil || !original.PreserveOriginal || original.Width != 0 {
		t.Fatalf("empty model selected detected settings: %+v, %v", original, err)
	}
	base := database.KoboDevice{ModelID: "custom", CustomWidth: 840, CustomHeight: 1100, IsColor: true, Gamma: 1}
	custom, err := ResolveModel(base)
	if err != nil || custom.Width != 840 || custom.Height != 1100 || !custom.IsColor {
		t.Fatalf("custom: %+v, %v", custom, err)
	}
	profile := ProfileHash(base)
	for name, change := range map[string]func(*database.KoboDevice){
		"model":        func(d *database.KoboDevice) { d.ModelID = "" },
		"width":        func(d *database.KoboDevice) { d.CustomWidth++ },
		"height":       func(d *database.KoboDevice) { d.CustomHeight++ },
		"color":        func(d *database.KoboDevice) { d.IsColor = false },
		"direction":    func(d *database.KoboDevice) { d.ReadingDirection = "LTR" },
		"spread":       func(d *database.KoboDevice) { d.SpreadMode = "rotate" },
		"crop":         func(d *database.KoboDevice) { d.CropMargins = true },
		"gamma":        func(d *database.KoboDevice) { d.Gamma = 1.8 },
		"anti-rainbow": func(d *database.KoboDevice) { d.AntiRainbow = true },
		"descreen":     func(d *database.KoboDevice) { d.Descreen = 30 },
		"dither-floyd": func(d *database.KoboDevice) { d.DitherMode = "floyd16" },
		"dither-bayer": func(d *database.KoboDevice) { d.DitherMode = "bayer16" },
	} {
		device := base
		change(&device)
		if got := ProfileHash(device); got == profile {
			t.Errorf("%s did not change profile hash", name)
		}
	}
	base.DetectedModel, base.UnreadOnly = "Kobo Sage", true
	if got := ProfileHash(base); got != profile {
		t.Fatal("non-conversion settings changed profile hash")
	}
}

func TestProfileHashV480GoldenCompatibility(t *testing.T) {
	// Hard-locked golden hashes matching v4.8.0 byte-for-byte when Descreen==0
	// and DitherMode is "" or "none".
	goldens := []struct {
		name   string
		device database.KoboDevice
		want   string
	}{
		{
			name: "clara_bw",
			device: database.KoboDevice{
				ModelID: "kobo_clara_bw", ReadingDirection: "RTL", SpreadMode: "split",
				CropMargins: true, Gamma: 1.0,
			},
			want: "c2bf3ff6bac789c68401390dc56f8dd141aa9a4a46513842802f19d1adc2bc09",
		},
		{
			name: "libra_colour",
			device: database.KoboDevice{
				ModelID: "kobo_libra_colour", IsColor: true, ReadingDirection: "RTL", SpreadMode: "split",
				CropMargins: true, Gamma: 1.0, AntiRainbow: true,
			},
			want: "49e90f6e15fd23043475e9b23f08fe99028e851b04579ba48093f4bf8ea45357",
		},
		{
			name: "custom_840x1100",
			device: database.KoboDevice{
				ModelID: "custom", CustomWidth: 840, CustomHeight: 1100, IsColor: true, Gamma: 1.0,
			},
			want: "0f1f8348f9c23a5422d7f9f27f72fb953d07011c88c4c667f5e788c1c701323e",
		},
	}

	for _, tc := range goldens {
		t.Run(tc.name, func(t *testing.T) {
			dEmpty := tc.device
			dEmpty.Descreen = 0
			dEmpty.DitherMode = ""
			if got := ProfileHash(dEmpty); got != tc.want {
				t.Fatalf("Descreen=0 DitherMode=\"\" hash = %s, want v4.8.0 golden %s", got, tc.want)
			}

			dNone := tc.device
			dNone.Descreen = 0
			dNone.DitherMode = "none"
			if got := ProfileHash(dNone); got != tc.want {
				t.Fatalf("Descreen=0 DitherMode=\"none\" hash = %s, want v4.8.0 golden %s", got, tc.want)
			}

			dDescreen := tc.device
			dDescreen.Descreen = 25
			hDescreen := ProfileHash(dDescreen)
			if hDescreen == tc.want {
				t.Fatalf("Descreen=25 unexpectedly matched v1 golden hash")
			}

			dFloyd := tc.device
			dFloyd.DitherMode = "floyd16"
			hFloyd := ProfileHash(dFloyd)
			if hFloyd == tc.want || hFloyd == hDescreen {
				t.Fatalf("DitherMode=floyd16 hash collided: %s", hFloyd)
			}

			dBayer := tc.device
			dBayer.DitherMode = "bayer16"
			hBayer := ProfileHash(dBayer)
			if hBayer == tc.want || hBayer == hFloyd {
				t.Fatalf("DitherMode=bayer16 hash collided: %s", hBayer)
			}

			// Negative Descreen clamps to 0 (v1 golden hash); >100 clamps to 100.
			dNeg := tc.device
			dNeg.Descreen = -5
			if got := ProfileHash(dNeg); got != tc.want {
				t.Fatalf("Descreen=-5 hash = %s, want v1 golden %s", got, tc.want)
			}
			d100 := tc.device
			d100.Descreen = 100
			dOver := tc.device
			dOver.Descreen = 250
			if got, want100 := ProfileHash(dOver), ProfileHash(d100); got != want100 {
				t.Fatalf("Descreen=250 hash = %s, want Descreen=100 hash %s", got, want100)
			}
		})
	}
}

func TestComicKepubDescreenAndDitherPNGOutput(t *testing.T) {
	grad := image.NewRGBA(image.Rect(0, 0, 128, 128))
	for y := 0; y < 128; y++ {
		for x := 0; x < 128; x++ {
			v := uint8(x * 2)
			grad.SetRGBA(x, y, color.RGBA{R: v, G: v, B: v, A: 255})
		}
	}
	for _, dither := range []string{"floyd16", "bayer16"} {
		t.Run(dither, func(t *testing.T) {
			zr := comicTestZip(t, grad, database.KoboDevice{
				ModelID:          "kobo_clara_bw",
				ReadingDirection: "RTL",
				SpreadMode:       "keep",
				CropMargins:      false,
				Gamma:            1.0,
				Descreen:         30,
				DitherMode:       dither,
			})
			opf := entryText(t, zr, "OEBPS/content.opf")
			if !strings.Contains(opf, `href="images/1.png" media-type="image/png"`) {
				t.Fatalf("OPF missing PNG manifest entry for %s: %s", dither, opf)
			}
			rawPNG := []byte(entryText(t, zr, "OEBPS/images/1.png"))
			if len(rawPNG) < 33 || rawPNG[24] != 8 || rawPNG[25] != 0 || rawPNG[28] != 0 {
				t.Fatalf("%s PNG IHDR invalid: depth=%d colorType=%d interlace=%d", dither, rawPNG[24], rawPNG[25], rawPNG[28])
			}
			decoded, err := png.Decode(bytes.NewReader(rawPNG))
			if err != nil {
				t.Fatalf("png.Decode: %v", err)
			}
			grayImg, ok := decoded.(*image.Gray)
			if !ok {
				t.Fatalf("decoded type = %T, want *image.Gray", decoded)
			}
			for i, px := range grayImg.Pix {
				if px%17 != 0 {
					t.Fatalf("%s produced non-16-level pixel %d at %d", dither, px, i)
				}
			}
		})
	}
}

func comicTestZip(t *testing.T, src image.Image, device database.KoboDevice) *zip.Reader {
	t.Helper()
	var data, out bytes.Buffer
	if err := png.Encode(&data, src); err != nil {
		t.Fatal(err)
	}
	source := func(ctx context.Context, wait func(context.Context) error, visit func(archive.ConversionPage) error) error {
		if err := wait(ctx); err != nil {
			return err
		}
		return visit(archive.ConversionPage{Data: data.Bytes()})
	}
	waits := 0
	if err := ConvertComicToKepub(t.Context(), &out, ComicMeta{ID: "fixture", Title: "A & B"}, device, source,
		func(context.Context) error { waits++; return nil }); err != nil {
		t.Fatal(err)
	}
	if waits != 1 {
		t.Fatalf("wait called %d times per source page", waits)
	}
	zr, err := zip.NewReader(bytes.NewReader(out.Bytes()), int64(out.Len()))
	if err != nil {
		t.Fatal(err)
	}
	if zr.File[0].Name != "mimetype" || zr.File[0].Method != zip.Store || zr.File[0].Flags&8 != 0 ||
		entryText(t, zr, "mimetype") != epubMimetype {
		t.Fatalf("invalid first EPUB member: %+v", zr.File[0].FileHeader)
	}
	for _, name := range []string{"META-INF/container.xml", "OEBPS/content.opf", "OEBPS/nav.xhtml", "OEBPS/toc.ncx", "OEBPS/page-1.xhtml"} {
		assertXML(t, entryText(t, zr, name))
	}
	return zr
}

func entryText(t *testing.T, z *zip.Reader, name string) string {
	t.Helper()
	file, err := z.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	data, err := io.ReadAll(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func assertXML(t *testing.T, data string) {
	t.Helper()
	d := xml.NewDecoder(strings.NewReader(data))
	for {
		if _, err := d.Token(); err == io.EOF {
			return
		} else if err != nil {
			t.Fatalf("invalid XML: %v", err)
		}
	}
}

func comicJPEG(t *testing.T, zr *zip.Reader, name string) image.Image {
	t.Helper()
	img, err := jpeg.Decode(strings.NewReader(entryText(t, zr, "OEBPS/images/"+name+".jpg")))
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func TestComicKepubSpreadDirectionAndPreservation(t *testing.T) {
	spread := image.NewRGBA(image.Rect(0, 0, 120, 70))
	draw.Draw(spread, image.Rect(0, 0, 60, 70), image.NewUniform(color.RGBA{R: 255, A: 255}), image.Point{}, draw.Src)
	draw.Draw(spread, image.Rect(60, 0, 120, 70), image.NewUniform(color.RGBA{B: 255, A: 255}), image.Point{}, draw.Src)
	for _, direction := range []string{"RTL", "LTR"} {
		t.Run(direction, func(t *testing.T) {
			zr := comicTestZip(t, spread, database.KoboDevice{ReadingDirection: direction})
			opf := entryText(t, zr, "OEBPS/content.opf")
			for _, snippet := range []string{`page-progression-direction="` + strings.ToLower(direction) + `"`,
				`pre-paginated`, `properties="cover-image"`, "A &amp; B", `idref="page2"`} {
				if !strings.Contains(opf, snippet) {
					t.Errorf("OPF missing %s", snippet)
				}
			}
			page := entryText(t, zr, "OEBPS/page-1.xhtml")
			if !strings.Contains(page, `<meta name="viewport" content="width=60, height=70"/>`) ||
				!strings.Contains(page, `<span class="koboSpan" id="kobo.1.1">`) {
				t.Fatalf("page XHTML missing viewport or Kobo span: %s", page)
			}
			for n, name := range []string{"1", "2"} {
				img := comicJPEG(t, zr, name)
				r, _, b, _ := img.At(30, 35).RGBA()
				wantRed := (direction == "LTR") == (n == 0)
				if img.Bounds() != image.Rect(0, 0, 60, 70) || (wantRed && r < 60000) || (!wantRed && b < 60000) {
					t.Fatalf("page %d: %v red=%d blue=%d", n+1, img.Bounds(), r, b)
				}
			}
		})
	}
	for _, test := range []struct {
		mode   string
		bounds image.Rectangle
	}{{"rotate", image.Rect(0, 0, 70, 120)}, {"keep", spread.Bounds()}} {
		zr := comicTestZip(t, spread, database.KoboDevice{SpreadMode: test.mode})
		if img := comicJPEG(t, zr, "1"); img.Bounds() != test.bounds {
			t.Errorf("%s: got %v want %v", test.mode, img.Bounds(), test.bounds)
		}
	}
}

func TestComicCropGammaAndKaleido(t *testing.T) {
	page := image.NewRGBA(image.Rect(0, 0, 100, 200))
	draw.Draw(page, page.Bounds(), image.White, image.Point{}, draw.Src)
	draw.Draw(page, image.Rect(10, 15, 90, 170), image.NewUniform(color.RGBA{R: 80, G: 130, B: 190, A: 255}), image.Point{}, draw.Src)
	draw.Draw(page, image.Rect(45, 186, 55, 192), image.Black, image.Point{}, draw.Src)
	if got := cropComicMargins(page); got != image.Rect(10, 15, 90, 170) {
		t.Fatalf("crop including page number: %v", got)
	}
	d := database.KoboDevice{ModelID: "kobo_mini", Gamma: 1, CropMargins: true}
	neutral := comicJPEG(t, comicTestZip(t, page, d), "1")
	d.Gamma = 1.8
	dark := comicJPEG(t, comicTestZip(t, page, d), "1")
	gr, gg, gb, _ := neutral.At(200, 400).RGBA()
	dr, _, _, _ := dark.At(200, 400).RGBA()
	if neutral.Bounds().Dy() != 800 || gr != gg || gg != gb || gr <= dr+1000 {
		t.Fatalf("grayscale gamma: bounds=%v gray=(%d,%d,%d) dark=%d", neutral.Bounds(), gr, gg, gb, dr)
	}
	stripes := image.NewRGBA(image.Rect(0, 0, 40, 60))
	for y := range 60 {
		for x := range 40 {
			stripes.SetRGBA(x, y, color.RGBA{R: uint8(255 * (x % 2)), B: 160, A: 255})
		}
	}
	d = database.KoboDevice{ModelID: "custom", CustomWidth: 40, CustomHeight: 60, IsColor: true}
	model, err := ResolveModel(d)
	if err != nil {
		t.Fatal(err)
	}
	full := comicPart{bounds: stripes.Bounds()}
	crisp := processComicImage(stripes, full, model, d)
	d.AntiRainbow = true
	soft := processComicImage(stripes, full, model, d)
	crispR, _, _, _ := crisp.At(1, 20).RGBA()
	softR, softG, softB, _ := soft.At(1, 20).RGBA()
	if softR >= crispR || softG != 0 || softB < 39000 {
		t.Fatalf("anti-rainbow softened color: (%d,%d,%d), initial red=%d", softR, softG, softB, crispR)
	}
	colorPage := comicJPEG(t, comicTestZip(t, stripes, d), "1")
	r, g, b, _ := colorPage.At(3, 20).RGBA()
	if colorPage.Bounds() != stripes.Bounds() || (r == g && g == b) {
		t.Fatalf("colour output lost RGB or size: %v (%d,%d,%d)", colorPage.Bounds(), r, g, b)
	}
	long := image.NewGray(image.Rect(0, 0, 5, 3500))
	if b := processComicImage(long, comicPart{bounds: long.Bounds()}, ModelPreset{PreserveOriginal: true}, d).Bounds(); b.Dy() != 3200 {
		t.Fatalf("original safety clamp: %v", b)
	}
}

func TestComicConversionContextCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	source := func(ctx context.Context, before func(context.Context) error, _ func(archive.ConversionPage) error) error {
		return before(ctx)
	}
	if err := ConvertComicToKepub(ctx, io.Discard, ComicMeta{}, database.KoboDevice{}, source, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled conversion: %v", err)
	}
}

func TestComicKepubFixedLayoutOPFPrefixCSSAndSecondPassGutterCrop(t *testing.T) {
	// 240x120 double-page spread:
	// - 10px outer white margin on all sides
	// - Left artwork at x=[10,100), y=[10,110) (90x100, red)
	// - 40px white center binding gutter at x=[100,140) (20px per split half)
	// - Right artwork at x=[140,230), y=[10,110) (90x100, blue)
	spread := image.NewRGBA(image.Rect(0, 0, 240, 120))
	draw.Draw(spread, spread.Bounds(), image.White, image.Point{}, draw.Src)
	draw.Draw(spread, image.Rect(10, 10, 100, 110), image.NewUniform(color.RGBA{R: 220, G: 30, B: 30, A: 255}), image.Point{}, draw.Src)
	draw.Draw(spread, image.Rect(140, 10, 230, 110), image.NewUniform(color.RGBA{R: 30, G: 30, B: 220, A: 255}), image.Point{}, draw.Src)

	zr := comicTestZip(t, spread, database.KoboDevice{
		ReadingDirection: "RTL",
		SpreadMode:       "split",
		CropMargins:      true,
	})

	opf := entryText(t, zr, "OEBPS/content.opf")
	if !strings.Contains(opf, `prefix="rendition: http://www.idpf.org/vocab/rendition/#"`) {
		t.Fatalf("OPF missing fixed-layout rendition prefix: %s", opf)
	}

	page1 := entryText(t, zr, "OEBPS/page-1.xhtml")
	wantCSS := `<style>@page{margin:0}html,body{margin:0;padding:0;width:100%;height:100%;text-align:center}img{display:block;margin:0 auto}</style>`
	if !strings.Contains(page1, wantCSS) {
		t.Fatalf("page-1.xhtml missing KCC-style zero-margin CSS:\ngot:  %s\nwant: %s", page1, wantCSS)
	}
	if !strings.Contains(page1, `<meta name="viewport" content="width=90, height=100"/>`) ||
		!strings.Contains(page1, `<span class="koboSpan" id="kobo.1.1">`) {
		t.Fatalf("page-1.xhtml missing cropped viewport or koboSpan: %s", page1)
	}

	// Both split halves must have their 20px inner gutter cropped off -> 90x100 each (NOT 110x100).
	for idx, name := range []string{"1", "2"} {
		img := comicJPEG(t, zr, name)
		if img.Bounds() != image.Rect(0, 0, 90, 100) {
			t.Fatalf("split half %s bounds = %v, want (0,0)-(90,100) after second-pass gutter crop", name, img.Bounds())
		}
		r, _, b, _ := img.At(45, 50).RGBA()
		if idx == 0 && b < 45000 {
			t.Fatalf("RTL page 1 should be blue right half, got r=%d b=%d", r, b)
		}
		if idx == 1 && r < 45000 {
			t.Fatalf("RTL page 2 should be red left half, got r=%d b=%d", r, b)
		}
	}

	// When CropMargins=false, split halves keep full 120x120 dimensions.
	uncropped := comicTestZip(t, spread, database.KoboDevice{
		ReadingDirection: "RTL",
		SpreadMode:       "split",
		CropMargins:      false,
	})
	if got := comicJPEG(t, uncropped, "1").Bounds(); got != image.Rect(0, 0, 120, 120) {
		t.Fatalf("uncropped split half bounds = %v, want (0,0)-(120,120)", got)
	}

	// Edge case: spread with one blank white half and ink only on the right edge (still wide enough to split)
	// must not fail or collapse the blank half to empty bounds.
	halfBlank := image.NewRGBA(image.Rect(0, 0, 240, 100))
	draw.Draw(halfBlank, halfBlank.Bounds(), image.White, image.Point{}, draw.Src)
	draw.Draw(halfBlank, image.Rect(0, 0, 2, 100), image.Black, image.Point{}, draw.Src)
	draw.Draw(halfBlank, image.Rect(160, 10, 230, 90), image.Black, image.Point{}, draw.Src)
	halfBlankZip := comicTestZip(t, halfBlank, database.KoboDevice{
		ReadingDirection: "RTL",
		SpreadMode:       "split",
		CropMargins:      true,
	})
	if b1 := comicJPEG(t, halfBlankZip, "1").Bounds(); b1 != image.Rect(0, 0, 70, 80) {
		t.Fatalf("halfBlank page 1 (right artwork) bounds = %v, want (0,0)-(70,80)", b1)
	}
	if b2 := comicJPEG(t, halfBlankZip, "2").Bounds(); b2.Dx() <= 0 || b2.Dy() <= 0 {
		t.Fatalf("halfBlank page 2 bounds must be non-empty: %v", b2)
	}
}
