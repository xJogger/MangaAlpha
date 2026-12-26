package bangumi

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"math/bits"
	"slices"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
)

const (
	biEncoderShortlistSize = 32
	biEncoderMaxTopK       = 8
	biEncoderMinCosine     = 0.35
)

// biEncoderIndex holds dynamically generated per-subject 64-bit sign fingerprints
// and 64-dim symmetric int8 vectors built at runtime from bangumi-archive.db.
type biEncoderIndex struct {
	modelCRC32    uint32
	dbFingerprint string
	sigs          []uint64
	vecs          [][masmV3BiEncDim]int8
	subjectIDs    []int64
}

type biEncoderHit struct {
	SubjectID   int64
	HammingDist int
	CosineScore float64
}

// BiEncoderReady reports whether the dynamic in-memory bi-encoder index is mounted.
func (a *ArchiveIndex) BiEncoderReady() bool {
	if a == nil {
		return false
	}
	a.biEncMu.RLock()
	ready := a.biEnc != nil && len(a.biEnc.sigs) > 0
	a.biEncMu.RUnlock()
	return ready
}

// WaitBiEncoderReady waits until any active background bi-encoder index build
// finishes (or ctx is canceled). Returns nil immediately if no build is active.
func (a *ArchiveIndex) WaitBiEncoderReady(ctx context.Context) error {
	if a == nil {
		return nil
	}
	for {
		a.mu.RLock()
		upCh := a.upgradeDoneCh
		biCh := a.biEncDoneCh
		a.mu.RUnlock()

		if upCh != nil {
			select {
			case <-upCh:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if biCh != nil {
			select {
			case <-biCh:
			case <-ctx.Done():
				return ctx.Err()
			}
		}

		a.mu.RLock()
		nextUp := a.upgradeDoneCh
		nextBi := a.biEncDoneCh
		a.mu.RUnlock()
		if nextUp == upCh && nextBi == biCh {
			return nil
		}
	}
}

func (a *ArchiveIndex) clearBiEncoder() {
	a.biEncMu.Lock()
	a.biEnc = nil
	a.biEncMu.Unlock()
}

// syncBiEncoderAsync launches a non-blocking background goroutine tracked by
// upgradeWg to compute per-subject 64-bit/64d bi-encoder fingerprints from the
// currently mounted bangumi-archive.db when the active MicroEngine supports v3
// bi-encoder projection.
func (a *ArchiveIndex) syncBiEncoderAsync(dbFingerprint string) {
	eng := DefaultMicroEngine()
	if a == nil || eng == nil || !eng.HasBiEncoder() {
		return
	}
	modelCRC := eng.CRC32()

	a.mu.Lock()
	if a.closed || !a.status.Ready || a.db == nil {
		a.mu.Unlock()
		return
	}
	a.biEncMu.RLock()
	alreadyUpToDate := a.biEnc != nil && a.biEnc.modelCRC32 == modelCRC && a.biEnc.dbFingerprint == dbFingerprint
	a.biEncMu.RUnlock()
	if alreadyUpToDate {
		a.mu.Unlock()
		return
	}
	prevCancel := a.biEncCancel
	ctx, cancel := context.WithCancel(context.Background())
	a.biEncCancel = cancel
	a.biEncGen++
	gen := a.biEncGen
	startEpoch := a.archiveEpoch
	doneCh := make(chan struct{})
	a.biEncDoneCh = doneCh
	a.upgradeWg.Add(1)
	a.mu.Unlock()

	if prevCancel != nil {
		prevCancel()
	}

	go a.runBackgroundBiEncoderBuild(ctx, cancel, doneCh, eng, modelCRC, dbFingerprint, gen, startEpoch)
}

func (a *ArchiveIndex) runBackgroundBiEncoderBuild(
	ctx context.Context,
	cancel context.CancelFunc,
	doneCh chan struct{},
	eng *MicroEngine,
	modelCRC uint32,
	dbFingerprint string,
	gen uint64,
	startEpoch uint64,
) {
	defer close(doneCh)
	defer a.upgradeWg.Done()
	defer cancel()

	started := time.Now()
	if ctx.Err() != nil {
		return
	}

	// Preload child tankobons under a short read-fenced query so single volumes
	// never pollute the series bi-encoder index.
	var childTankobons map[int64]struct{}
	preloadOK := func() bool {
		a.ftsReadMu.RLock()
		defer a.ftsReadMu.RUnlock()
		a.mu.RLock()
		db := a.db
		valid := !a.closed && db != nil && a.archiveEpoch == startEpoch && a.biEncGen == gen
		a.mu.RUnlock()
		if !valid {
			return false
		}
		var err error
		childTankobons, _, err = preloadChildTankobonIDs(ctx, db)
		return err == nil
	}()
	if !preloadOK || ctx.Err() != nil {
		return
	}

	type rawSubj struct {
		id          int64
		isSeries    int
		name        string
		nameCN      string
		aliasesJSON string
	}

	const chunkSQL = `SELECT id, coalesce(is_series, 0), name, name_cn, aliases_json FROM bgm_subjects WHERE id > ? ORDER BY id ASC LIMIT 4000`

	var (
		lastID     int64
		batch      = make([]rawSubj, 0, 4000)
		aliases    []database.AlternateTitle
		titlesBuf  = make([]string, 0, 3)
		sigs       []uint64
		vecs       [][masmV3BiEncDim]int8
		subjectIDs []int64
	)

	for {
		if ctx.Err() != nil {
			return
		}
		batch = batch[:0]
		rawRows := 0
		chunkOK := func() bool {
			a.ftsReadMu.RLock()
			defer a.ftsReadMu.RUnlock()
			a.mu.RLock()
			db := a.db
			valid := !a.closed && db != nil && a.archiveEpoch == startEpoch && a.biEncGen == gen
			a.mu.RUnlock()
			if !valid {
				return false
			}
			rows, err := db.QueryContext(ctx, chunkSQL, lastID)
			if err != nil {
				return false
			}
			defer rows.Close()
			for rows.Next() {
				var item rawSubj
				if scanErr := rows.Scan(&item.id, &item.isSeries, &item.name, &item.nameCN, &item.aliasesJSON); scanErr != nil {
					return false
				}
				rawRows++
				lastID = item.id
				if item.isSeries == 0 {
					if _, isChild := childTankobons[item.id]; isChild {
						continue
					}
				}
				batch = append(batch, item)
			}
			return rows.Err() == nil
		}()
		if !chunkOK {
			return
		}
		if rawRows == 0 {
			break
		}

		for idx, item := range batch {
			if idx%128 == 0 && ctx.Err() != nil {
				return
			}
			titlesBuf = titlesBuf[:0]
			if cn := strings.TrimSpace(item.nameCN); cn != "" {
				titlesBuf = append(titlesBuf, cn)
			}
			if jp := strings.TrimSpace(item.name); jp != "" && jp != strings.TrimSpace(item.nameCN) {
				titlesBuf = append(titlesBuf, jp)
			}
			if len(titlesBuf) < 3 && item.aliasesJSON != "" && item.aliasesJSON != "[]" {
				aliases = aliases[:0]
				if json.Unmarshal([]byte(item.aliasesJSON), &aliases) == nil {
					for _, alt := range aliases {
						if len(titlesBuf) >= 3 {
							break
						}
						for _, part := range SplitSafeAliases(strings.TrimSpace(alt.Title)) {
							if len(titlesBuf) >= 3 {
								break
							}
							if part = strings.TrimSpace(part); part != "" {
								titlesBuf = appendUniqueText(titlesBuf, part)
							}
						}
					}
				}
			}
			if len(titlesBuf) == 0 {
				continue
			}
			encoded, ok := eng.EncodeBiEncoderMultiTitle(titlesBuf)
			if !ok {
				continue
			}
			for _, sig := range encoded {
				sigs = append(sigs, sig.Sig64)
				vecs = append(vecs, sig.Vec64)
				subjectIDs = append(subjectIDs, item.id)
			}
		}
	}

	if ctx.Err() != nil {
		return
	}

	built := &biEncoderIndex{
		modelCRC32:    modelCRC,
		dbFingerprint: dbFingerprint,
		sigs:          sigs,
		vecs:          vecs,
		subjectIDs:    subjectIDs,
	}

	a.mu.Lock()
	published := false
	if !a.closed && a.archiveEpoch == startEpoch && a.biEncGen == gen {
		a.biEncMu.Lock()
		a.biEnc = built
		a.biEncMu.Unlock()
		a.biEncSig = dbFingerprint
		published = true
	}
	if a.biEncGen == gen {
		a.biEncCancel = nil
	}
	a.mu.Unlock()

	if published && a.logger != nil {
		a.logger.Info("Bangumi dynamic bi-encoder index mounted",
			"entries", len(sigs),
			"duration_ms", time.Since(started).Milliseconds())
	}
}

// QueryBiEncoderTopK retrieves the Top-K subjects (<= 8) for queryTitle using
// hardware POPCNT 64-bit Hamming shortlist (Top-32) followed by exact 64d int8
// cosine re-ranking over the dynamically built in-memory bi-encoder index.
func (a *ArchiveIndex) QueryBiEncoderTopK(queryTitle string, topK int) []biEncoderHit {
	if a == nil {
		return nil
	}
	a.biEncMu.RLock()
	idx := a.biEnc
	a.biEncMu.RUnlock()
	if idx == nil || len(idx.sigs) == 0 {
		return nil
	}
	eng := DefaultMicroEngine()
	if eng == nil || !eng.HasBiEncoder() {
		return nil
	}
	if idx.modelCRC32 != 0 && eng.CRC32() != idx.modelCRC32 {
		return nil
	}
	qSig, qVec, ok := eng.EncodeBiEncoderTitle(queryTitle)
	if !ok {
		return nil
	}
	return idx.queryTopK(qSig, qVec, topK)
}

func (idx *biEncoderIndex) queryTopK(qSig uint64, qVec [masmV3BiEncDim]int8, topK int) []biEncoderHit {
	if idx == nil || len(idx.sigs) == 0 {
		return nil
	}
	if topK <= 0 || topK > biEncoderMaxTopK {
		topK = biEncoderMaxTopK
	}
	qNormSq := dotInt8Kernel(qVec[:], qVec[:])
	if qNormSq <= 0 {
		return nil
	}
	qNorm := math.Sqrt(float64(qNormSq))

	// Stage 1: Stack-allocated Top-32 hardware POPCNT Hamming shortlist (zero heap allocations).
	var topIdx [biEncoderShortlistSize]int
	var topDist [biEncoderShortlistSize]int
	topLen := 0
	worstPos := 0
	worstDist := 65

	sigs := idx.sigs
	n := len(sigs)
	_ = sigs[n-1]
	for i := 0; i < n; i++ {
		d := bits.OnesCount64(qSig ^ sigs[i])
		if topLen < biEncoderShortlistSize {
			topIdx[topLen] = i
			topDist[topLen] = d
			if topLen == 0 || d > worstDist {
				worstDist = d
				worstPos = topLen
			}
			topLen++
			continue
		}
		if d >= worstDist {
			continue
		}
		topIdx[worstPos] = i
		topDist[worstPos] = d
		wPos := 0
		wDist := topDist[0]
		for k := 1; k < biEncoderShortlistSize; k++ {
			if topDist[k] > wDist {
				wDist = topDist[k]
				wPos = k
			}
		}
		worstPos = wPos
		worstDist = wDist
	}

	// Stage 2: Exact 64d int8 cosine re-ranking over Top-32 and deduplication by subject_id.
	var hitsBuf [biEncoderShortlistSize]biEncoderHit
	hitCount := 0
	for k := 0; k < topLen; k++ {
		entryIdx := topIdx[k]
		sid := idx.subjectIDs[entryIdx]
		if sid <= 0 {
			continue
		}
		cVec := &idx.vecs[entryIdx]
		cNormSq := dotInt8Kernel(cVec[:], cVec[:])
		if cNormSq <= 0 {
			continue
		}
		dot := dotInt8Kernel(qVec[:], cVec[:])
		cos := float64(dot) / (qNorm * math.Sqrt(float64(cNormSq)))
		dist := topDist[k]

		merged := false
		for j := 0; j < hitCount; j++ {
			if hitsBuf[j].SubjectID == sid {
				if cos > hitsBuf[j].CosineScore || (cos == hitsBuf[j].CosineScore && dist < hitsBuf[j].HammingDist) {
					hitsBuf[j].CosineScore = cos
					hitsBuf[j].HammingDist = dist
				}
				merged = true
				break
			}
		}
		if !merged {
			hitsBuf[hitCount] = biEncoderHit{
				SubjectID:   sid,
				HammingDist: dist,
				CosineScore: cos,
			}
			hitCount++
		}
	}

	hits := hitsBuf[:hitCount]
	slices.SortFunc(hits, func(a, b biEncoderHit) int {
		return cmp.Or(
			cmp.Compare(b.CosineScore, a.CosineScore),
			cmp.Compare(a.HammingDist, b.HammingDist),
			cmp.Compare(a.SubjectID, b.SubjectID),
		)
	})
	if len(hits) > topK {
		hits = hits[:topK]
	}
	out := make([]biEncoderHit, len(hits))
	copy(out, hits)
	return out
}

// buildBiEncoderIndexSync is a helper for deterministic tests and offline benchmarks
// that builds a biEncoderIndex from an open read-only SQLite handle.
func buildBiEncoderIndexSync(ctx context.Context, db *sql.DB, eng *MicroEngine, dbFingerprint string) (*biEncoderIndex, error) {
	if db == nil || eng == nil || !eng.HasBiEncoder() {
		return nil, nil
	}
	childTankobons, _, err := preloadChildTankobonIDs(ctx, db)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT id, coalesce(is_series, 0), name, name_cn FROM bgm_subjects ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var (
		sigs       []uint64
		vecs       [][masmV3BiEncDim]int8
		subjectIDs []int64
	)
	for rows.Next() {
		var id int64
		var isSeries int
		var name, nameCN string
		if err := rows.Scan(&id, &isSeries, &name, &nameCN); err != nil {
			return nil, err
		}
		if isSeries == 0 {
			if _, isChild := childTankobons[id]; isChild {
				continue
			}
		}
		var titles []string
		if cn := strings.TrimSpace(nameCN); cn != "" {
			titles = append(titles, cn)
		}
		if jp := strings.TrimSpace(name); jp != "" && jp != strings.TrimSpace(nameCN) {
			titles = append(titles, jp)
		}
		if encoded, ok := eng.EncodeBiEncoderMultiTitle(titles); ok {
			for _, sig := range encoded {
				sigs = append(sigs, sig.Sig64)
				vecs = append(vecs, sig.Vec64)
				subjectIDs = append(subjectIDs, id)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return &biEncoderIndex{
		modelCRC32:    eng.CRC32(),
		dbFingerprint: dbFingerprint,
		sigs:          sigs,
		vecs:          vecs,
		subjectIDs:    subjectIDs,
	}, nil
}
