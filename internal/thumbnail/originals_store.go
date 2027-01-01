// Dual-layer cover master vault (originals/{series,books}, bangumi/originals),
// D-08 Bangumi tier state machine with .public cleanup, and dual-layer orphan cleanup.
// INVARIANT(§2.7)

package thumbnail

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/einkimg"
)

var coverImageExts = []string{".jpg", ".png", ".webp", ".gif"}

func coverExtForFormat(format string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "jpeg", "jpg":
		return ".jpg", true
	case "png":
		return ".png", true
	case "webp":
		return ".webp", true
	case "gif":
		return ".gif", true
	default:
		return "", false
	}
}

func coverMediaTypeForFormat(format string) string {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "png":
		return "image/png"
	case "webp":
		return "image/webp"
	case "gif":
		return "image/gif"
	default:
		return "image/jpeg"
	}
}

func masterFileName(key, ext string) string {
	if !strings.HasPrefix(ext, ".") {
		ext = "." + ext
	}
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:]) + ext
}

// validateAndDecodeCoverOriginal validates raw cover bytes via CheckImageSafe + a single
// full image.Decode, returning the decoded image so callers can immediately derive thumbnails
// without decoding the same bytes a second time.
func validateAndDecodeCoverOriginal(raw []byte) (decoded image.Image, format, mediaType, ext string, width, height int, err error) {
	cfg, fmtName, cErr := einkimg.CheckImageSafe(raw)
	if cErr != nil {
		return nil, "", "", "", 0, 0, fmt.Errorf("%w: validate cover image: %w", ErrInvalidCoverImage, cErr)
	}
	ext, ok := coverExtForFormat(fmtName)
	if !ok {
		return nil, "", "", "", 0, 0, fmt.Errorf("%w: unsupported format %q", ErrInvalidCoverImage, fmtName)
	}
	img, _, dErr := decodeCoverImage(raw)
	if dErr != nil {
		return nil, "", "", "", 0, 0, fmt.Errorf("%w: decode cover image: %w", ErrInvalidCoverImage, dErr)
	}
	return img, fmtName, coverMediaTypeForFormat(fmtName), ext, cfg.Width, cfg.Height, nil
}

// validateRawCoverOriginal validates raw cover bytes via CheckImageSafe + full decode
// so zero-transcode master storage never persists corrupt payloads or pixel bombs.
func validateRawCoverOriginal(raw []byte) (mediaType, ext string, width, height int, err error) {
	_, _, mediaType, ext, width, height, err = validateAndDecodeCoverOriginal(raw)
	return mediaType, ext, width, height, err
}

// prepareLocalArchiveMaster builds the 1600px/Q92 local archive master:
// keeps raw bytes verbatim if <= 1600px, safe web format, <= 2 MiB, and non-huge PNG;
// otherwise scales proportionally to <= 1600px with CatmullRom and JPEG Q=92.
func prepareLocalArchiveMaster(raw []byte) (master []byte, mediaType, ext string, width, height int, err error) {
	cfg, format, cErr := einkimg.CheckImageSafe(raw)
	if cErr != nil {
		return nil, "", "", 0, 0, fmt.Errorf("%w: validate cover image: %w", ErrInvalidCoverImage, cErr)
	}
	if formatExt, ok := coverExtForFormat(format); ok &&
		cfg.Width <= CoverMasterMaxEdge && cfg.Height <= CoverMasterMaxEdge &&
		len(raw) <= CoverMasterPassthroughMax &&
		(format != "png" || len(raw) <= CoverMasterPNGPassthroughMax) {
		if _, _, dErr := image.Decode(bytes.NewReader(raw)); dErr != nil {
			return nil, "", "", 0, 0, fmt.Errorf("%w: decode cover image: %w", ErrInvalidCoverImage, dErr)
		}
		return raw, coverMediaTypeForFormat(format), formatExt, cfg.Width, cfg.Height, nil
	}
	jpg, w, h, encErr := encodeCoverJPEG(raw, CoverMasterMaxEdge, CoverMasterJPEGQuality)
	if encErr != nil {
		return nil, "", "", 0, 0, encErr
	}
	return jpg, "image/jpeg", ".jpg", w, h, nil
}

func (s *Service) origSeriesPath(name string) string {
	return filepath.Join(s.origSeriesDir, filepath.Base(name))
}

func (s *Service) origBookPath(name string) string {
	return filepath.Join(s.origBooksDir, filepath.Base(name))
}

type ownSeriesCoverRead struct {
	direct       Data
	hasDirect    bool
	derivedKey   string
	masterBytes  []byte
	fallbackBook *database.Book
}

// readOwnSeriesCoverLocked resolves DB metadata and reads master bytes under operationMu.RLock
// so callers can run heavy image decoding/derivation completely outside the mutex.
func (s *Service) readOwnSeriesCoverLocked(ctx context.Context, seriesID string, includeHidden bool) (ownSeriesCoverRead, error) {
	s.operationMu.RLock()
	defer s.operationMu.RUnlock()

	first, err := s.firstBookForSeriesCover(ctx, seriesID, includeHidden)
	if errors.Is(err, sql.ErrNoRows) {
		return ownSeriesCoverRead{}, nil
	}
	if err != nil {
		return ownSeriesCoverRead{}, err
	}
	item, ok, err := s.metadata(ctx, seriesID)
	if err != nil {
		return ownSeriesCoverRead{}, err
	}
	if !ok {
		return ownSeriesCoverRead{fallbackBook: &first}, nil
	}
	if item.SourceBookID != first.ID || item.SourceVersion != archive.BookVersion(first) {
		s.delete(ctx, seriesID, item)
		return ownSeriesCoverRead{fallbackBook: &first}, nil
	}
	diskPath, isOriginal, exists, statErr := s.findSeriesThumbOnDisk(item.Path)
	if statErr != nil {
		return ownSeriesCoverRead{}, statErr
	}
	if !exists {
		s.delete(ctx, seriesID, item)
		return ownSeriesCoverRead{fallbackBook: &first}, nil
	}
	if !isOriginal {
		return s.readLegacySeriesCoverLocked(ctx, seriesID, first, item, diskPath)
	}
	derivedKey := hashDerivedKey(seriesID, item.SourceVersion, item.Path)
	if derived, hit := s.getDerivedCachedOnly("series", derivedKey); hit {
		return ownSeriesCoverRead{direct: derived, hasDirect: true}, nil
	}
	masterBytes, rErr := os.ReadFile(diskPath)
	if errors.Is(rErr, fs.ErrNotExist) {
		s.delete(ctx, seriesID, item)
		return ownSeriesCoverRead{fallbackBook: &first}, nil
	}
	if rErr != nil {
		return ownSeriesCoverRead{}, rErr
	}
	return ownSeriesCoverRead{derivedKey: derivedKey, masterBytes: masterBytes}, nil
}

func (s *Service) firstBookForSeriesCover(ctx context.Context, seriesID string, includeHidden bool) (database.Book, error) {
	if includeHidden {
		return s.store.FirstBookInSeriesAny(ctx, seriesID)
	}
	return s.store.FirstBookInSeries(ctx, seriesID)
}

func (s *Service) readLegacySeriesCoverLocked(ctx context.Context, seriesID string, first database.Book, item metadata, diskPath string) (ownSeriesCoverRead, error) {
	// Legacy flat thumbnail (e.g. pre-v4.12 300px or canary fossil): serve raw bytes verbatim.
	data, rErr := os.ReadFile(diskPath)
	if errors.Is(rErr, fs.ErrNotExist) {
		s.delete(ctx, seriesID, item)
		return ownSeriesCoverRead{fallbackBook: &first}, nil
	}
	if rErr != nil {
		return ownSeriesCoverRead{}, rErr
	}
	return ownSeriesCoverRead{
		direct:    Data{Bytes: data, MediaType: item.MediaType, Width: item.Width, Height: item.Height},
		hasDirect: true,
	}, nil
}

func (s *Service) fetchExternalDerivedCover(ctx context.Context, fetch ExternalCoverFetcher, sourceID, entryID, ref string) Data {
	if fetch == nil || sourceID == "" || entryID == "" || ref == "" {
		return Data{}
	}
	raw, _, err := fetch(ctx, sourceID, entryID, ref)
	if err != nil || len(raw) == 0 {
		return Data{}
	}
	derived, dErr := s.deriveCover(ctx, "extmeta", hashDerivedKeyWithBytes("ext:"+sourceID+":"+entryID, raw), raw)
	if dErr != nil {
		return Data{}
	}
	return derived
}

func isPreferredSeriesCoverKind(mode, coverKind string) bool {
	switch mode {
	case database.CoverSourceBangumi:
		return coverKind == database.CoverKindBangumi
	case "external", "ext":
		return coverKind != database.CoverKindBangumi
	default:
		return true
	}
}

func (s *Service) firstSeriesCandidateCover(list []database.SeriesCoverCandidate, match func(database.SeriesCoverCandidate) bool, fetch func(database.SeriesCoverCandidate) Data) Data {
	for _, candidate := range list {
		if match(candidate) {
			if data := fetch(candidate); len(data.Bytes) > 0 {
				return data
			}
		}
	}
	return Data{}
}

func (s *Service) findSeriesThumbOnDisk(name string) (diskPath string, isOriginal bool, exists bool, err error) {
	if s.origSeriesDir != "" {
		p := s.origSeriesPath(name)
		if info, sErr := os.Stat(p); sErr == nil && !info.IsDir() {
			return p, true, true, nil
		} else if sErr != nil && !errors.Is(sErr, fs.ErrNotExist) {
			return "", false, false, sErr
		}
	}
	legacy := s.path(name)
	if info, sErr := os.Stat(legacy); sErr == nil && !info.IsDir() {
		return legacy, false, true, nil
	} else if sErr != nil && !errors.Is(sErr, fs.ErrNotExist) {
		return "", false, false, sErr
	}
	return "", false, false, nil
}

func (s *Service) findBookThumbOnDisk(name string) (diskPath string, isOriginal bool, exists bool, err error) {
	if s.origBooksDir != "" {
		p := s.origBookPath(name)
		if info, sErr := os.Stat(p); sErr == nil && !info.IsDir() {
			return p, true, true, nil
		} else if sErr != nil && !errors.Is(sErr, fs.ErrNotExist) {
			return "", false, false, sErr
		}
	}
	if s.bookThumbnailDir != "" {
		legacy := filepath.Join(s.bookThumbnailDir, filepath.Base(name))
		if info, sErr := os.Stat(legacy); sErr == nil && !info.IsDir() {
			return legacy, false, true, nil
		} else if sErr != nil && !errors.Is(sErr, fs.ErrNotExist) {
			return "", false, false, sErr
		}
	}
	return "", false, false, nil
}

func (s *Service) bgmMasterFilePath(subjectID int64, tier, ext string) string {
	return filepath.Join(s.bgmOrigDir, fmt.Sprintf("bgm_%d.%s%s", subjectID, tier, ext))
}

func (s *Service) readBangumiMasterLocked(subjectID int64, tier string, publicOnly bool) (raw []byte, path string, exists bool) {
	if s.bgmOrigDir == "" || subjectID <= 0 {
		return nil, "", false
	}
	for _, ext := range coverImageExts {
		p := s.bgmMasterFilePath(subjectID, tier, ext)
		if data, hit := readBangumiCoverFileStatus(p, publicOnly); hit {
			return data, p, true
		}
	}
	return nil, "", false
}

// bangumiNeedsLargeMaster reports whether the active preset/epoch pair requires
// a Bangumi "large" master:
//   - uhd (800px) always requires "large";
//   - hd (600px) requires "large" once epoch >= 1 (fresh install or exited legacy mode);
//   - hd at epoch == 0 (legacy 400px transition) and compact (420px) accept "common".
func bangumiNeedsLargeMaster(preset CoverPresetSpec, epoch uint64) bool {
	if preset.Name == database.CoverSizePresetUHD {
		return true
	}
	return preset.Name == database.CoverSizePresetHD && epoch >= 1
}

// resolveBangumiDiskCacheLocked implements the Bangumi read hierarchy:
//   - uhd (800) and hd (600, epoch >= 1): only originals/bgm_<id>.large.<ext> is eligible
//     (skips legacy 420 and common masters so high-res large masters are fetched on demand).
//   - compact (420) and legacy hd (epoch == 0): prefers originals/bgm_<id>.large.<ext>
//     (zero-network downgrade reuse), then originals/bgm_<id>.common.<ext>, then legacy
//     flat bgm_<id>.jpg ONLY when epoch == 0.
//     If a private large master (no .public sidecar) exists on disk while a publicOnly caller
//     reads under a common-eligible preset, fall through to independently .public-verified
//     common / legacy files so downgraded public readers never leak private large bytes.
func (s *Service) resolveBangumiDiskCacheLocked(subjectID int64, preset CoverPresetSpec, epoch uint64, publicOnly bool) (raw []byte, tier string, isLegacy bool, found bool) {
	if data, _, exists := s.readBangumiMasterLocked(subjectID, database.BangumiCoverTierLarge, publicOnly); exists && len(data) > 0 {
		return data, database.BangumiCoverTierLarge, false, true
	}
	if bangumiNeedsLargeMaster(preset, epoch) {
		return nil, "", false, false
	}
	if data, _, exists := s.readBangumiMasterLocked(subjectID, database.BangumiCoverTierCommon, publicOnly); exists {
		if len(data) > 0 {
			return data, database.BangumiCoverTierCommon, false, true
		}
		return nil, "", false, false
	}
	if epoch == 0 {
		legacyPath := filepath.Join(s.bgmDir, fmt.Sprintf("bgm_%d.jpg", subjectID))
		if data := s.readBangumiCoverLocked(legacyPath, publicOnly); len(data) > 0 {
			return data, "", true, true
		}
	}
	return nil, "", false, false
}

// hasCachedBangumiCover reports read-only whether a cached Bangumi cover
// satisfying the active (preset, epoch) policy is currently available on disk
// for subjectID within the requested visibility scope.
func (s *Service) hasCachedBangumiCover(subjectID int64, publicOnly bool) bool {
	if s == nil || subjectID <= 0 {
		return false
	}
	preset, epoch, _ := s.activeDerivedTarget()
	s.bgmMu.RLock()
	defer s.bgmMu.RUnlock()
	_, _, _, found := s.resolveBangumiDiskCacheLocked(subjectID, preset, epoch, publicOnly)
	return found
}

func (s *Service) removeBangumiStatLocked(key string) {
	if !s.bgmStatsLoaded || s.bgmStatsSizes == nil {
		return
	}
	if prev, ok := s.bgmStatsSizes[key]; ok {
		delete(s.bgmStatsSizes, key)
		s.bgmStatsTotalBytes -= prev
		if s.bgmStatsTotalBytes < 0 {
			s.bgmStatsTotalBytes = 0
		}
	}
}

func (s *Service) cleanupBangumiTierFilesLocked(subjectID int64, tier, keepExt string) {
	if s.bgmOrigDir == "" || subjectID <= 0 {
		return
	}
	for _, ext := range coverImageExts {
		if keepExt != "" && ext == keepExt {
			continue
		}
		p := s.bgmMasterFilePath(subjectID, tier, ext)
		_ = os.Remove(p)
		_ = os.Remove(p + ".public")
		s.removeBangumiStatLocked("originals/" + filepath.Base(p))
	}
}

func (s *Service) cleanupLegacyBangumiFlatLocked(subjectID int64) {
	if subjectID <= 0 {
		return
	}
	base := fmt.Sprintf("bgm_%d.jpg", subjectID)
	p := filepath.Join(s.bgmDir, base)
	_ = os.Remove(p)
	_ = os.Remove(p + ".public")
	s.removeBangumiStatLocked(base)
	if s.legacyBgmDir != "" && filepath.Clean(s.legacyBgmDir) != filepath.Clean(s.bgmDir) {
		lp := filepath.Join(s.legacyBgmDir, base)
		_ = os.Remove(lp)
		_ = os.Remove(lp + ".public")
	}
}

type fetchedBangumiMaster struct {
	raw        []byte
	tier       string
	isLegacy   bool
	decoded    image.Image
	format     string
	width      int
	height     int
	derived    Data
	derivedDir string
	cleared    bool
}

type bangumiMasterFetchReq struct {
	subjectID   int64
	coverURL    string
	nsfwSeries  bool
	knownPublic bool
	publicOnly  bool
	scope       database.UserScope
	preset      CoverPresetSpec
	epoch       uint64
	targetTier  string
	flightKey   string
}

func (s *Service) bangumiFlightKey(subjectID int64, userID, targetTier string, publicOnly bool) string {
	legacyDiskPath := filepath.Join(s.bgmDir, fmt.Sprintf("bgm_%d.jpg", subjectID))
	if publicOnly {
		if targetTier == database.BangumiCoverTierLarge {
			return "pub:large:" + legacyDiskPath
		}
		return "pub:" + legacyDiskPath
	}
	if targetTier == database.BangumiCoverTierLarge {
		return fmt.Sprintf("%s:false:large:%s", userID, legacyDiskPath)
	}
	return fmt.Sprintf("%s:false:%s", userID, legacyDiskPath)
}

func (s *Service) deriveBangumiMaster(ctx context.Context, subjectID int64, m fetchedBangumiMaster) (Data, error) {
	if m.isLegacy {
		return Data{Bytes: m.raw, MediaType: "image/jpeg"}, nil
	}
	spec, _, activeDir := s.activeDerivedTarget()
	if len(m.derived.Bytes) > 0 && m.derivedDir == activeDir {
		return m.derived, nil
	}
	if m.cleared {
		if m.format == "jpeg" && m.width > 0 && m.height > 0 && m.width <= spec.MaxEdge && m.height <= spec.MaxEdge && len(m.raw) <= CoverDerivedPassthroughMax {
			return Data{Bytes: m.raw, MediaType: "image/jpeg", Width: m.width, Height: m.height}, nil
		}
		return encodeDerivedInMemoryWithDecoded(m.raw, m.decoded, spec)
	}
	key := hashDerivedKeyWithBytes(fmt.Sprintf("bgm:%d:%s", subjectID, m.tier), m.raw)
	return s.deriveCoverWithDecoded(ctx, "bangumi", key, m.raw, m.decoded, m.format, m.width, m.height)
}

func (s *Service) fetchCanonicalBangumiCover(ctx context.Context, subjectID int64, coverURL string, nsfwSeries, knownPublic bool) (Data, error) {
	if subjectID <= 0 {
		return Data{}, errors.New("invalid Bangumi subject ID")
	}
	scope, _ := database.UserScopeFromContext(ctx)
	publicOnly := knownPublic || !scope.EffectiveShowNSFW()
	preset, epoch, _ := s.activeDerivedTarget()

	s.bgmMu.RLock()
	cachedRaw, cachedTier, isLegacy, hit := s.resolveBangumiDiskCacheLocked(subjectID, preset, epoch, publicOnly)
	s.bgmMu.RUnlock()
	if hit {
		return s.deriveBangumiMaster(ctx, subjectID, fetchedBangumiMaster{raw: cachedRaw, tier: cachedTier, isLegacy: isLegacy})
	}
	if nsfwSeries && s.bangumiNSFWCoolingDown(scope.UserID) {
		return Data{}, errBangumiCoverUnavailable
	}
	if s.bgmFetcher == nil && (!knownPublic || s.publicBgmFetcher == nil) {
		return Data{}, errors.New("Bangumi cover fetcher is not configured")
	}

	targetTier := database.BangumiCoverTierCommon
	if bangumiNeedsLargeMaster(preset, epoch) {
		targetTier = database.BangumiCoverTierLarge
	}
	req := bangumiMasterFetchReq{
		subjectID:   subjectID,
		coverURL:    coverURL,
		nsfwSeries:  nsfwSeries,
		knownPublic: knownPublic,
		publicOnly:  publicOnly,
		scope:       scope,
		preset:      preset,
		epoch:       epoch,
		targetTier:  targetTier,
		flightKey:   s.bangumiFlightKey(subjectID, scope.UserID, targetTier, publicOnly),
	}

	probe := coverWarmProbeFromContext(ctx)
	s.bgmSlots.enter(req.flightKey, probe)
	var leaveOnce sync.Once
	leave := func() {
		leaveOnce.Do(func() { s.bgmSlots.leave(req.flightKey) })
	}
	defer leave()
	defer probe.setOnAbort(leave)()

	result := s.bgmFlight.DoChan(req.flightKey, func() (any, error) {
		return s.loadOrFetchBangumiMaster(ctx, req)
	})
	master, err := awaitBangumiMasterFlight(ctx, probe, leave, result)
	if err != nil {
		return Data{}, err
	}
	return s.deriveBangumiMaster(ctx, subjectID, master)
}

func awaitBangumiMasterFlight(ctx context.Context, probe *coverWarmProbe, leave func(), result <-chan singleflight.Result) (fetchedBangumiMaster, error) {
	abortedCh := probe.abortedChan()
	for {
		select {
		case <-ctx.Done():
			leave()
			return fetchedBangumiMaster{}, ctx.Err()
		case <-abortedCh:
			abortedCh = nil
			leave()
		case fetched := <-result:
			if fetched.Err != nil {
				return fetchedBangumiMaster{}, fetched.Err
			}
			return fetched.Val.(fetchedBangumiMaster), nil
		}
	}
}

func (s *Service) loadOrFetchBangumiMaster(ctx context.Context, req bangumiMasterFetchReq) (fetchedBangumiMaster, error) {
	if !s.tryTrackBackground() {
		return fetchedBangumiMaster{}, context.Canceled
	}
	defer s.finishBackground()

	s.bgmMu.RLock()
	failureUntil, bgmEpoch, userEpoch, clearEpoch := s.bgmFailures[req.flightKey], s.bgmEpoch, s.bgmUserEpoch[req.scope.UserID], s.bgmClearEpoch
	rawHit, tierHit, legacyHit, okHit := s.resolveBangumiDiskCacheLocked(req.subjectID, req.preset, req.epoch, req.publicOnly)
	s.bgmMu.RUnlock()
	if okHit {
		return fetchedBangumiMaster{raw: rawHit, tier: tierHit, isLegacy: legacyHit}, nil
	}
	if time.Now().Before(failureUntil) {
		return fetchedBangumiMaster{}, errBangumiCoverUnavailable
	}

	queueCtx, queueCleanup := s.detachWithServiceLifecycle(ctx, 20*time.Second)
	releaseSlot, err := s.bgmSlots.acquire(queueCtx, req.flightKey)
	queueCleanup()
	if err != nil {
		return fetchedBangumiMaster{}, err
	}
	var releaseOnce sync.Once
	releaseSlotClean := func() {
		releaseOnce.Do(releaseSlot)
	}
	defer releaseSlotClean()

	dlCtx, dlCleanup := s.detachWithServiceLifecycle(ctx, 20*time.Second)
	defer dlCleanup()
	s.bgmMu.RLock()
	rawHit, tierHit, legacyHit, okHit = s.resolveBangumiDiskCacheLocked(req.subjectID, req.preset, req.epoch, req.publicOnly)
	s.bgmMu.RUnlock()
	if okHit {
		return fetchedBangumiMaster{raw: rawHit, tier: tierHit, isLegacy: legacyHit}, nil
	}
	if req.nsfwSeries && s.bangumiNSFWCoolingDown(req.scope.UserID) {
		return fetchedBangumiMaster{}, errBangumiCoverUnavailable
	}

	fetched, decoded, format, width, height, ext, err := s.fetchAndValidateBangumiRaw(dlCtx, req, bgmEpoch, userEpoch)
	releaseSlotClean()
	if err != nil {
		return fetchedBangumiMaster{}, err
	}
	master, persisted, err := s.installBangumiMaster(req, clearEpoch, fetched, decoded, format, width, height, ext)
	if err != nil {
		return fetchedBangumiMaster{}, err
	}
	if persisted && master.decoded != nil && s.derivedDir != "" && !s.serviceClosing() {
		_, _, dirBefore := s.activeDerivedTarget()
		key := hashDerivedKeyWithBytes(fmt.Sprintf("bgm:%d:%s", req.subjectID, master.tier), master.raw)
		if derived, dErr := s.deriveCoverWithDecoded(dlCtx, "bangumi", key, master.raw, master.decoded, master.format, master.width, master.height); dErr == nil && len(derived.Bytes) > 0 {
			_, _, dirAfter := s.activeDerivedTarget()
			if dirAfter == dirBefore {
				master.derived = derived
				master.derivedDir = dirAfter
			}
		}
	}
	return master, nil
}

func (s *Service) fetchAndValidateBangumiRaw(dlCtx context.Context, req bangumiMasterFetchReq, bgmEpoch, userEpoch uint64) ([]byte, image.Image, string, int, int, string, error) {
	tierCtx := database.WithBangumiCoverTier(dlCtx, req.targetTier)
	fetched, err := s.fetchBangumiCoverRaw(tierCtx, req.scope, req.coverURL, req.subjectID, req.knownPublic)
	if err != nil {
		s.recordBangumiFetchFailure(req, bgmEpoch, userEpoch, err)
		return nil, nil, "", 0, 0, "", err
	}
	decoded, format, _, ext, width, height, vErr := validateAndDecodeCoverOriginal(fetched)
	if req.nsfwSeries {
		s.recordBangumiNSFWResult(req.scope.UserID, bgmEpoch, userEpoch, vErr)
	}
	if vErr != nil {
		s.cacheBangumiCoverFailure(req.flightKey, req.scope.UserID, req.publicOnly, bgmEpoch, userEpoch, bgmFailureTTL)
		return nil, nil, "", 0, 0, "", vErr
	}
	return fetched, decoded, format, width, height, ext, nil
}

func (s *Service) recordBangumiFetchFailure(req bangumiMasterFetchReq, bgmEpoch, userEpoch uint64, err error) {
	if req.nsfwSeries {
		s.recordBangumiNSFWResult(req.scope.UserID, bgmEpoch, userEpoch, err)
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return
	}
	ttl := bgmTransientFailureTTL
	if isPermanentBangumiCoverError(err) {
		ttl = bgmFailureTTL
	}
	s.cacheBangumiCoverFailure(req.flightKey, req.scope.UserID, req.publicOnly, bgmEpoch, userEpoch, ttl)
}

func (s *Service) installBangumiMaster(
	req bangumiMasterFetchReq,
	clearEpoch uint64,
	fetched []byte,
	decoded image.Image,
	format string,
	width, height int,
	ext string,
) (fetchedBangumiMaster, bool, error) {
	// Write temp files outside s.bgmMu so concurrent hot cover reads are never blocked by disk I/O.
	tmpCover, err := writeTempCacheFile(s.bgmOrigDir, ".bgm-orig-*", fetched)
	if err != nil {
		return fetchedBangumiMaster{}, false, err
	}
	defer os.Remove(tmpCover)

	var tmpPub string
	if req.publicOnly {
		tmpPub, err = writeTempCacheFile(s.bgmOrigDir, ".bgm-pub-*", nil)
		if err != nil {
			return fetchedBangumiMaster{}, false, err
		}
		defer os.Remove(tmpPub)
	}

	targetPath := s.bgmMasterFilePath(req.subjectID, req.targetTier, ext)

	s.bgmMu.Lock()
	defer s.bgmMu.Unlock()
	if s.bgmClearEpoch != clearEpoch {
		return fetchedBangumiMaster{
			raw: fetched, tier: req.targetTier,
			decoded: decoded, format: format, width: width, height: height, cleared: true,
		}, false, nil
	}
	if existing, _, exists := s.readBangumiMasterLocked(req.subjectID, req.targetTier, req.publicOnly); exists && len(existing) > 0 {
		return fetchedBangumiMaster{raw: existing, tier: req.targetTier}, false, nil
	}
	// Clean any older extension for this same tier before installing the new master.
	s.cleanupBangumiTierFilesLocked(req.subjectID, req.targetTier, ext)
	if !req.publicOnly {
		if err := os.Remove(targetPath + ".public"); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fetchedBangumiMaster{}, false, err
		}
	}
	if err := os.Rename(tmpCover, targetPath); err != nil {
		return fetchedBangumiMaster{}, false, err
	}
	if s.bgmStatsLoaded {
		s.recordBangumiCoverStatLocked("originals/"+filepath.Base(targetPath), int64(len(fetched)))
	}
	if req.publicOnly {
		if err := os.Rename(tmpPub, targetPath+".public"); err != nil {
			return fetchedBangumiMaster{}, false, err
		}
	}
	s.cleanupSupersededBangumiFilesLocked(req.subjectID, req.targetTier, req.epoch)
	delete(s.bgmFailures, req.flightKey)
	return fetchedBangumiMaster{
		raw: fetched, tier: req.targetTier,
		decoded: decoded, format: format, width: width, height: height,
	}, true, nil
}

func (s *Service) cleanupSupersededBangumiFilesLocked(subjectID int64, targetTier string, epoch uint64) {
	if targetTier == database.BangumiCoverTierLarge {
		// Upgrading to UHD large cleans old common master AND its .public sidecar, plus legacy flat file.
		s.cleanupBangumiTierFilesLocked(subjectID, database.BangumiCoverTierCommon, "")
		s.cleanupLegacyBangumiFlatLocked(subjectID)
	} else if epoch > 0 {
		s.cleanupLegacyBangumiFlatLocked(subjectID)
	}
}

func isBangumiImageExt(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	return ext == ".jpg" || ext == ".jpeg" || ext == ".png" || ext == ".webp" || ext == ".gif"
}

func (s *Service) recordBangumiCoverStatLocked(key string, size int64) {
	if !s.bgmStatsLoaded || !isBangumiImageExt(key) {
		return
	}
	if s.bgmStatsSizes == nil {
		s.bgmStatsSizes = make(map[string]int64)
	}
	if size < 0 {
		size = 0
	}
	if prev, exists := s.bgmStatsSizes[key]; exists {
		s.bgmStatsTotalBytes -= prev
	}
	s.bgmStatsSizes[key] = size
	s.bgmStatsTotalBytes += size
}

func (s *Service) recordBangumiCoverLocked(name string, size int64) {
	s.recordBangumiCoverStatLocked(name, size)
}

func scanBangumiStatsDir(dir, keyPrefix string, requireLegacyPattern bool, sizes map[string]int64) (int64, error) {
	if dir == "" {
		return 0, nil
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var added int64
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || strings.HasPrefix(name, ".") || !isBangumiImageExt(name) {
			continue
		}
		if requireLegacyPattern && !isBangumiCoverFile(name) {
			continue
		}
		key := keyPrefix + name
		if _, dup := sizes[key]; dup {
			continue
		}
		info, iErr := entry.Info()
		if iErr != nil {
			continue
		}
		sz := max(int64(0), info.Size())
		sizes[key] = sz
		added += sz
	}
	return added, nil
}

func (s *Service) BangumiStats(ctx context.Context) (Stats, error) {
	s.bgmMu.RLock()
	if s.bgmStatsLoaded {
		st := Stats{Files: int64(len(s.bgmStatsSizes)), Bytes: s.bgmStatsTotalBytes}
		s.bgmMu.RUnlock()
		return st, nil
	}
	s.bgmMu.RUnlock()

	s.bgmMu.Lock()
	defer s.bgmMu.Unlock()
	if s.bgmStatsLoaded {
		return Stats{Files: int64(len(s.bgmStatsSizes)), Bytes: s.bgmStatsTotalBytes}, nil
	}
	sizes := make(map[string]int64)
	var totalBytes int64
	dirs := []struct {
		dir        string
		keyPrefix  string
		requirePat bool
	}{
		{s.bgmOrigDir, "originals/", false},
		{s.bgmDir, "", false},
	}
	if s.legacyBgmDir != "" && filepath.Clean(s.legacyBgmDir) != filepath.Clean(s.bgmDir) {
		dirs = append(dirs, struct {
			dir        string
			keyPrefix  string
			requirePat bool
		}{s.legacyBgmDir, "", true})
	}
	for _, spec := range dirs {
		added, err := scanBangumiStatsDir(spec.dir, spec.keyPrefix, spec.requirePat, sizes)
		if err != nil {
			return Stats{}, err
		}
		totalBytes += added
	}
	s.bgmStatsSizes = sizes
	s.bgmStatsTotalBytes = totalBytes
	s.bgmStatsLoaded = true
	return Stats{Files: int64(len(sizes)), Bytes: totalBytes}, nil
}

func (s *Service) ClearBangumiCovers(ctx context.Context) error {
	defer s.statsCleanup.Add(1)
	defer s.invalidateFallbackCoverCache()
	s.clearBookMatchCache()
	if err := s.clearBangumiCoverFiles(); err != nil {
		return err
	}
	s.clearDerivedBucket("bangumi")
	return s.store.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE series_metadata SET bgm_cover_path='' WHERE bgm_cover_path<>''`); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE book_metadata SET bgm_cover_path='' WHERE bgm_cover_path<>''`)
		return err
	})
}

func (s *Service) clearBangumiCoverFiles() error {
	s.bgmMu.Lock()
	defer s.bgmMu.Unlock()
	s.bgmClearEpoch++
	// Invalidate in-memory stats BEFORE removing files so any partial failure forces
	// the next BangumiStats call to rescan disk instead of serving drifted counts.
	s.bgmStatsLoaded = false
	s.bgmStatsSizes = nil
	s.bgmStatsTotalBytes = 0
	s.invalidateBangumiCoverFailuresLocked()
	if err := os.RemoveAll(s.bgmDir); err != nil {
		return err
	}
	if err := os.MkdirAll(s.bgmDir, 0o700); err != nil {
		return err
	}
	if s.bgmOrigDir != "" {
		if err := os.MkdirAll(s.bgmOrigDir, 0o700); err != nil {
			return err
		}
	}
	if s.legacyBgmDir != "" && filepath.Clean(s.legacyBgmDir) != filepath.Clean(s.bgmDir) {
		entries, err := os.ReadDir(s.legacyBgmDir)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		for _, entry := range entries {
			if entry.IsDir() || !isBangumiCoverFile(strings.TrimSuffix(entry.Name(), ".public")) {
				continue
			}
			if err := os.Remove(filepath.Join(s.legacyBgmDir, entry.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
	}
	s.bgmStatsSizes = make(map[string]int64)
	s.bgmStatsTotalBytes = 0
	s.bgmStatsLoaded = true
	return nil
}

func isBangumiCoverFile(name string) bool {
	if !strings.HasPrefix(name, "bgm_") || !strings.HasSuffix(name, ".jpg") {
		return false
	}
	id, err := strconv.ParseInt(strings.TrimSuffix(strings.TrimSuffix(strings.TrimPrefix(name, "bgm_"), ".jpg"), "_unverified"), 10, 64)
	return err == nil && id > 0
}

func (s *Service) cleanupOrphans(ctx context.Context) error {
	if s == nil || s.store == nil || s.store.DB() == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	cleanupStartedAt := time.Now()
	cutoff := cleanupStartedAt.Add(-orphanMinAge)

	s.cleanupStaleDerivedDirs(ctx)

	rows, err := s.store.DB().QueryContext(ctx, `SELECT path FROM series_thumbnails`)
	if err != nil {
		return err
	}
	defer rows.Close()
	known := make(map[string]struct{})
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		known[filepath.Base(name)] = struct{}{}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, dir := range []string{s.origSeriesDir, s.root} {
		if dir == "" {
			continue
		}
		if err := s.sweepOrphanDir(ctx, dir, known, cutoff, s.removeOrphanIfUnreferenced); err != nil {
			return err
		}
	}
	return s.cleanupBookThumbnailOrphans(ctx, cutoff)
}

func (s *Service) sweepOrphanDir(
	ctx context.Context,
	dir string,
	known map[string]struct{},
	cutoff time.Time,
	removeFn func(ctx context.Context, name, fullPath string, cutoff time.Time),
) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		// Skip dotfiles (including concurrent writeAtomic ".thumbnail-*" temp files).
		if strings.HasPrefix(name, ".") {
			continue
		}
		if _, ok := known[name]; ok {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.ModTime().Before(cutoff) {
			continue
		}
		removeFn(ctx, name, filepath.Join(dir, name), cutoff)
	}
	return nil
}

func (s *Service) cleanupBookThumbnailOrphans(ctx context.Context, cutoff time.Time) error {
	if s.bookThumbnailDir == "" && s.origBooksDir == "" {
		return nil
	}
	rows, err := s.store.DB().QueryContext(ctx, `SELECT path FROM book_thumbnails`)
	if err != nil {
		return err
	}
	defer rows.Close()
	known := make(map[string]struct{})
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		known[filepath.Base(name)] = struct{}{}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, dir := range []string{s.origBooksDir, s.bookThumbnailDir} {
		if dir == "" {
			continue
		}
		if err := s.sweepOrphanDir(ctx, dir, known, cutoff, s.removeBookOrphanIfUnreferenced); err != nil {
			return err
		}
	}
	return nil
}
