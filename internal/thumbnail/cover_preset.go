// Dual-layer cover size preset definitions, generational switching, and safe JPEG encoding.
// INVARIANT(§1.4, §2.7)

package thumbnail

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	stddraw "image/draw"
	"image/jpeg"
	"os"
	"path/filepath"
	"strings"

	xdraw "golang.org/x/image/draw"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/einkimg"
)

const (
	CoverMasterMaxEdge           = 1600
	CoverMasterJPEGQuality       = 92
	CoverMasterPassthroughMax    = 2 << 20   // 2 MiB
	CoverMasterPNGPassthroughMax = 512 << 10 // 512 KiB
	CoverDerivedPassthroughMax   = 256 << 10 // 256 KiB
)

// CoverPresetSpec defines the target long-edge and JPEG quality for a cover preset.
type CoverPresetSpec struct {
	Name    string
	MaxEdge int
	Quality int
}

// DefaultCoverPreset returns the default "hd" cover size preset (600px / Q82).
func DefaultCoverPreset() CoverPresetSpec {
	return CoverPresetSpec{
		Name:    database.CoverSizePresetHD,
		MaxEdge: 600,
		Quality: 82,
	}
}

// CoverPresetSpecFor resolves a preset identifier to its concrete encoding spec.
func CoverPresetSpecFor(name string) CoverPresetSpec {
	switch database.NormalizeCoverSizePreset(name) {
	case database.CoverSizePresetCompact:
		return CoverPresetSpec{
			Name:    database.CoverSizePresetCompact,
			MaxEdge: 420,
			Quality: 78,
		}
	case database.CoverSizePresetUHD:
		return CoverPresetSpec{
			Name:    database.CoverSizePresetUHD,
			MaxEdge: 800,
			Quality: 85,
		}
	default:
		return DefaultCoverPreset()
	}
}

func derivedGenerationDirName(epoch, clearGen uint64) string {
	if clearGen == 0 {
		return fmt.Sprintf("e%d", epoch)
	}
	return fmt.Sprintf("e%d_r%d", epoch, clearGen)
}

// ActiveCoverPreset returns the service's current cover size preset (defaults to "hd").
func (s *Service) ActiveCoverPreset() CoverPresetSpec {
	if s == nil {
		return DefaultCoverPreset()
	}
	s.presetMu.RLock()
	spec := s.coverPreset
	s.presetMu.RUnlock()
	if spec.MaxEdge <= 0 {
		return DefaultCoverPreset()
	}
	return spec
}

// ActiveCoverPresetEpoch returns the monotonic cover preset change epoch.
func (s *Service) ActiveCoverPresetEpoch() uint64 {
	if s == nil {
		return 0
	}
	s.presetMu.RLock()
	ep := s.coverEpoch
	s.presetMu.RUnlock()
	return ep
}

func (s *Service) activeDerivedTarget() (CoverPresetSpec, uint64, string) {
	if s == nil {
		spec := DefaultCoverPreset()
		return spec, 0, derivedGenerationDirName(0, 0)
	}
	s.presetMu.RLock()
	spec := s.coverPreset
	ep := s.coverEpoch
	clearGen := s.derivedClearGen
	s.presetMu.RUnlock()
	if spec.MaxEdge <= 0 {
		spec = DefaultCoverPreset()
	}
	return spec, ep, derivedGenerationDirName(ep, clearGen)
}

// ApplyCoverPreset switches the active cover size preset and epoch without renaming
// in-use directories, resets derived stats atomically, and schedules async cleanup
// of obsolete generation directories. Never deletes master cover files.
func (s *Service) ApplyCoverPreset(preset string, epoch uint64) {
	if s == nil {
		return
	}
	spec := CoverPresetSpecFor(preset)
	s.presetMu.Lock()
	if s.coverPreset.Name == spec.Name && s.coverEpoch == epoch {
		s.presetMu.Unlock()
		return
	}
	s.coverPreset = spec
	s.coverEpoch = epoch
	s.derivedClearGen = 0
	s.presetMu.Unlock()

	s.resetDerivedStats()
	s.statsCleanup.Add(1)
	s.scheduleStaleDerivedCleanup()
}

func dirHasMatchingFile(dir string, match func(string) bool) bool {
	if strings.TrimSpace(dir) == "" {
		return false
	}
	f, err := os.Open(dir)
	if err != nil {
		return false
	}
	defer f.Close()
	for {
		entries, readErr := f.ReadDir(64)
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || strings.HasPrefix(name, ".") {
				continue
			}
			if match(name) {
				return true
			}
		}
		if readErr != nil || len(entries) == 0 {
			return false
		}
	}
}

func dirHasFlatCoverImages(dir string) bool {
	return dirHasMatchingFile(dir, isBangumiImageExt)
}

func dirHasLegacyFlatBangumiCovers(dir string) bool {
	return dirHasMatchingFile(dir, isBangumiCoverFile)
}

func (s *Service) hasLegacyFlatCoversOnDisk() bool {
	if dirHasFlatCoverImages(s.root) || dirHasFlatCoverImages(s.bookThumbnailDir) {
		return true
	}
	if dirHasLegacyFlatBangumiCovers(s.bgmDir) {
		return true
	}
	if s.legacyBgmDir != "" && filepath.Clean(s.legacyBgmDir) != filepath.Clean(s.bgmDir) && dirHasLegacyFlatBangumiCovers(s.legacyBgmDir) {
		return true
	}
	return false
}

func (s *Service) loadInitialCoverPreset(store *database.Store) {
	spec := DefaultCoverPreset()
	var epoch uint64
	if store != nil && store.DB() != nil {
		ctx := context.Background()
		_, _ = store.EnsureFreshCoverSizePreset(ctx, s.hasLegacyFlatCoversOnDisk)
		if raw, err := store.CoverSizePreset(ctx); err == nil {
			spec = CoverPresetSpecFor(raw)
		}
		if ep, err := store.CoverPresetEpoch(ctx); err == nil {
			epoch = ep
		}
	}
	s.presetMu.Lock()
	s.coverPreset = spec
	s.coverEpoch = epoch
	s.derivedClearGen = 0
	s.presetMu.Unlock()
}

var decodeCoverImageFunc = func(data []byte) (image.Image, string, error) {
	return image.Decode(bytes.NewReader(data))
}

func decodeCoverImage(data []byte) (image.Image, string, error) {
	return decodeCoverImageFunc(data)
}

func encodeDecodedCoverJPEG(source image.Image, maxEdge, quality int) ([]byte, int, int, error) {
	if source == nil {
		return nil, 0, 0, ErrInvalidCoverImage
	}
	if maxEdge <= 0 {
		maxEdge = defaultMaxEdge
	}
	if quality <= 0 || quality > 100 {
		quality = jpegQuality
	}
	b := source.Bounds()
	origW, origH := b.Dx(), b.Dy()
	if origW <= 0 || origH <= 0 {
		return nil, 0, 0, ErrInvalidCoverImage
	}
	width, height := scaledSize(origW, origH, maxEdge)
	target := image.NewRGBA(image.Rect(0, 0, width, height))
	stddraw.Draw(target, target.Bounds(), &image.Uniform{C: color.White}, image.Point{}, stddraw.Src)
	if width != origW || height != origH {
		xdraw.CatmullRom.Scale(target, target.Bounds(), source, b, stddraw.Over, nil)
	} else {
		stddraw.Draw(target, target.Bounds(), source, b.Min, stddraw.Over)
	}
	var output bytes.Buffer
	if err := jpeg.Encode(&output, target, &jpeg.Options{Quality: quality}); err != nil {
		return nil, 0, 0, err
	}
	return output.Bytes(), width, height, nil
}

func encodeCoverJPEG(data []byte, maxEdge, quality int) ([]byte, int, int, error) {
	if _, _, err := einkimg.CheckImageSafe(data); err != nil {
		return nil, 0, 0, fmt.Errorf("%w: validate cover image: %w", ErrInvalidCoverImage, err)
	}
	source, _, err := decodeCoverImage(data)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("%w: decode cover image: %w", ErrInvalidCoverImage, err)
	}
	return encodeDecodedCoverJPEG(source, maxEdge, quality)
}
