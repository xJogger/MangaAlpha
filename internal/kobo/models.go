package kobo

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"unicode"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/einkimg"
)

type ModelPreset struct {
	ID, Name         string
	Width, Height    int
	IsColor          bool
	PreserveOriginal bool
}

var presets = []ModelPreset{
	{ID: "", Name: "Preserve Original", PreserveOriginal: true},
	{ID: "kobo_mini", Name: "Kobo Mini", Width: 600, Height: 800},
	{ID: "kobo_touch", Name: "Kobo Touch", Width: 600, Height: 800},
	{ID: "kobo_glo", Name: "Kobo Glo", Width: 758, Height: 1024},
	{ID: "kobo_nia", Name: "Kobo Nia", Width: 758, Height: 1024},
	{ID: "kobo_aura", Name: "Kobo Aura", Width: 758, Height: 1024},
	{ID: "kobo_aura_hd", Name: "Kobo Aura HD", Width: 1080, Height: 1440},
	{ID: "kobo_aura_h2o", Name: "Kobo Aura H2O", Width: 1080, Height: 1430},
	{ID: "kobo_aura_one", Name: "Kobo Aura One", Width: 1404, Height: 1872},
	{ID: "kobo_clara_hd", Name: "Kobo Clara HD", Width: 1072, Height: 1448},
	{ID: "kobo_clara_2e", Name: "Kobo Clara 2E", Width: 1072, Height: 1448},
	{ID: "kobo_clara_bw", Name: "Kobo Clara BW", Width: 1072, Height: 1448},
	{ID: "kobo_libra_h2o", Name: "Kobo Libra H2O", Width: 1264, Height: 1680},
	{ID: "kobo_libra_2", Name: "Kobo Libra 2", Width: 1264, Height: 1680},
	{ID: "kobo_forma", Name: "Kobo Forma", Width: 1440, Height: 1920},
	{ID: "kobo_sage", Name: "Kobo Sage", Width: 1440, Height: 1920},
	{ID: "kobo_elipsa", Name: "Kobo Elipsa", Width: 1404, Height: 1872},
	{ID: "kobo_elipsa_2e", Name: "Kobo Elipsa 2E", Width: 1404, Height: 1872},
	{ID: "kobo_clara_colour", Name: "Kobo Clara Colour", Width: 1072, Height: 1448, IsColor: true},
	{ID: "kobo_libra_colour", Name: "Kobo Libra Colour", Width: 1264, Height: 1680, IsColor: true},
	{ID: "custom", Name: "Custom"},
}

func ModelPresets() []ModelPreset { return append([]ModelPreset(nil), presets...) }

func MatchDetectedModel(header string) (ModelPreset, bool) {
	normalized := strings.Map(func(r rune) rune {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			return -1
		}
		return unicode.ToLower(r)
	}, header)
	normalized = strings.ReplaceAll(normalized, "color", "colour")
	normalized = strings.TrimPrefix(normalized, "kobo")
	for _, model := range presets[1 : len(presets)-1] {
		if strings.ReplaceAll(strings.TrimPrefix(model.ID, "kobo_"), "_", "") == normalized {
			return model, true
		}
	}
	return ModelPreset{}, false
}

func ResolveModel(device database.KoboDevice) (ModelPreset, error) {
	for _, model := range presets {
		if model.ID != device.ModelID {
			continue
		}
		if model.ID == "custom" {
			model.Width, model.Height, model.IsColor = device.CustomWidth, device.CustomHeight, device.IsColor
			if model.Width < 1 || model.Height < 1 || max(model.Width, model.Height) > maxImageEdge {
				return ModelPreset{}, errors.New("invalid custom Kobo resolution")
			}
		}
		return model, nil
	}
	return ModelPreset{}, errors.New("unknown Kobo model")
}

func normalizeKoboDitherMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "floyd16":
		return "floyd16"
	case "bayer16":
		return "bayer16"
	default:
		return "none"
	}
}

// ProfileHash includes only inputs that identify the conversion profile.
// When Descreen==0 and DitherMode is unset/"none", the exact v1 struct layout
// is marshaled so pre-existing v4.8.0 caches remain 100% byte-identical.
func ProfileHash(d database.KoboDevice) string {
	descreen := max(0, min(einkimg.MaxDescreen, d.Descreen))
	dither := normalizeKoboDitherMode(d.DitherMode)
	if descreen == 0 && dither == "none" {
		profile := struct {
			Version                  int
			Model, Direction, Spread string
			Width, Height            int
			Color, Crop, AntiRainbow bool
			Gamma                    uint64
		}{1, d.ModelID, d.ReadingDirection, d.SpreadMode, d.CustomWidth, d.CustomHeight,
			d.IsColor, d.CropMargins, d.AntiRainbow, math.Float64bits(d.Gamma)}
		data, _ := json.Marshal(profile)
		hash := sha256.Sum256(data)
		return hex.EncodeToString(hash[:])
	}
	profile := struct {
		Version                  int
		Model, Direction, Spread string
		Width, Height            int
		Color, Crop, AntiRainbow bool
		Gamma                    uint64
		Descreen                 int
		DitherMode               string
	}{2, d.ModelID, d.ReadingDirection, d.SpreadMode, d.CustomWidth, d.CustomHeight,
		d.IsColor, d.CropMargins, d.AntiRainbow, math.Float64bits(d.Gamma),
		descreen, dither}
	data, _ := json.Marshal(profile)
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}
