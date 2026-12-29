package bangumi

// INVARIANT(§5.10, §5.16)

import (
	"bufio"
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"math"
	"math/bits"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
)

const (
	biEncoderShortlistSize = 32
	biEncoderMaxTopK       = 8
	biEncoderMinCosine     = 0.55

	biEncoderCacheFilename   = "bangumi-archive.bienc.bin"
	biEncoderCacheMagic      = "BENC"
	biEncoderCacheVersion    = 1
	biEncoderCacheHeaderSize = 18 // 4B magic + 4B ver + 4B modelCRC32 + 4B count + 2B fpLen
	biEncoderCacheRecordSize = 8 + 8 + masmV3BiEncDim
	biEncoderMaxCacheEntries = 2_000_000
	biEncoderMaxFPLen        = 512
	biEncoderGoschedStride   = 256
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

func (a *ArchiveIndex) biEncCachePath() string {
	if a == nil || strings.TrimSpace(a.dbPath) == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(a.dbPath), biEncoderCacheFilename)
}

// cancelAndWaitBiEncoder cancels any in-flight bi-encoder build and waits for
// biEncWg to drain outside ftsReadMu/mu/biEncMu.
func (a *ArchiveIndex) cancelAndWaitBiEncoder() {
	if a == nil {
		return
	}
	a.biEncOpMu.Lock()
	defer a.biEncOpMu.Unlock()

	a.mu.Lock()
	cancel := a.biEncCancel
	a.biEncCancel = nil
	a.biEncPendingSig = ""
	a.biEncGen++
	a.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	a.biEncWg.Wait()
}

// EnableBackgroundBiEncoder lifts startup deferral (used by NewServiceDeferred /
// StartBackgroundLoops once UpgradeMaintenanceGate opens) so heavy neural
// bi-encoder indexing never competes with main_db_upgrade for CPU or RAM on
// constrained 768 MiB devices, and triggers any deferred build.
func (a *ArchiveIndex) EnableBackgroundBiEncoder() {
	if a == nil {
		return
	}
	a.biEncOpMu.Lock()
	a.mu.Lock()
	wasDeferred := a.biEncDeferred
	a.biEncDeferred = false
	pendingSig := a.biEncPendingSig
	a.biEncPendingSig = ""
	ready := !a.closed && a.status.Ready && a.db != nil
	a.mu.Unlock()
	a.biEncOpMu.Unlock()

	if wasDeferred && ready && pendingSig != "" {
		a.syncBiEncoderAsync(pendingSig)
	}
}

// syncBiEncoderAsync launches a single-flight background goroutine tracked by
// biEncWg to load or dynamically compute per-subject 64-bit/64d bi-encoder
// fingerprints for the currently mounted bangumi-archive.db. Any previous
// in-flight build is canceled and drained via biEncWg.Wait() outside locks
// before overwriting biEncDoneCh and spawning a replacement worker.
func (a *ArchiveIndex) syncBiEncoderAsync(dbFingerprint string) {
	if a == nil {
		return
	}

	a.biEncOpMu.Lock()
	defer a.biEncOpMu.Unlock()

	a.mu.Lock()
	if a.closed || !a.status.Ready || a.db == nil {
		a.mu.Unlock()
		return
	}
	if a.biEncDeferred {
		a.biEncPendingSig = dbFingerprint
		a.mu.Unlock()
		return
	}
	a.mu.Unlock()

	eng := DefaultMicroEngine()
	if eng == nil || !eng.HasBiEncoder() {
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
	a.biEncCancel = nil
	a.biEncGen++
	a.mu.Unlock()

	if prevCancel != nil {
		prevCancel()
	}
	a.biEncWg.Wait()

	a.mu.Lock()
	if a.closed || !a.status.Ready || a.db == nil {
		a.mu.Unlock()
		return
	}
	a.biEncMu.RLock()
	alreadyUpToDate = a.biEnc != nil && a.biEnc.modelCRC32 == modelCRC && a.biEnc.dbFingerprint == dbFingerprint
	a.biEncMu.RUnlock()
	if alreadyUpToDate {
		a.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.biEncCancel = cancel
	a.biEncGen++
	gen := a.biEncGen
	startEpoch := a.archiveEpoch
	doneCh := make(chan struct{})
	a.biEncDoneCh = doneCh
	a.biEncWg.Add(1)
	a.mu.Unlock()

	go a.runBackgroundBiEncoderBuild(ctx, cancel, doneCh, eng, modelCRC, dbFingerprint, gen, startEpoch)
}

func extractBiEncoderSubjectTitles(
	name, nameCN, aliasesJSON string,
	aliasesBuf *[]database.AlternateTitle,
	outBuf []string,
) []string {
	outBuf = outBuf[:0]
	cn := strings.TrimSpace(nameCN)
	if cn != "" {
		outBuf = append(outBuf, cn)
	}
	if jp := strings.TrimSpace(name); jp != "" && jp != cn {
		outBuf = append(outBuf, jp)
	}
	if len(outBuf) < 3 && aliasesJSON != "" && aliasesJSON != "[]" {
		*aliasesBuf = (*aliasesBuf)[:0]
		if json.Unmarshal([]byte(aliasesJSON), aliasesBuf) == nil {
			for _, alt := range *aliasesBuf {
				if len(outBuf) >= 3 {
					break
				}
				for _, part := range SplitSafeAliases(strings.TrimSpace(alt.Title)) {
					if len(outBuf) >= 3 {
						break
					}
					if part = strings.TrimSpace(part); part != "" {
						outBuf = appendUniqueText(outBuf, part)
					}
				}
			}
		}
	}
	return outBuf
}

func loadBiEncoderCacheFile(
	ctx context.Context,
	cachePath string,
	expectedModelCRC uint32,
	expectedFingerprint string,
) (*biEncoderIndex, error) {
	if strings.TrimSpace(cachePath) == "" {
		return nil, errors.New("bienc cache: empty path")
	}
	f, err := os.Open(cachePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	maxSize := int64(biEncoderCacheHeaderSize+biEncoderMaxFPLen+4) + int64(biEncoderMaxCacheEntries)*int64(biEncoderCacheRecordSize)
	if !fi.Mode().IsRegular() || fi.Size() < biEncoderCacheHeaderSize+4 || fi.Size() > maxSize {
		return nil, fmt.Errorf("bienc cache: invalid file size %d", fi.Size())
	}

	br := bufio.NewReaderSize(f, 64<<10)
	hasher := crc32.NewIEEE()
	tr := io.TeeReader(br, hasher)

	var hdr [biEncoderCacheHeaderSize]byte
	if _, err := io.ReadFull(tr, hdr[:]); err != nil {
		return nil, fmt.Errorf("bienc cache: read header: %w", err)
	}
	if string(hdr[0:4]) != biEncoderCacheMagic {
		return nil, errors.New("bienc cache: invalid magic")
	}
	ver := binary.LittleEndian.Uint32(hdr[4:8])
	if ver != biEncoderCacheVersion {
		return nil, fmt.Errorf("bienc cache: unsupported version %d", ver)
	}
	gotModelCRC := binary.LittleEndian.Uint32(hdr[8:12])
	if gotModelCRC != expectedModelCRC {
		return nil, fmt.Errorf("bienc cache: model crc mismatch got=0x%08x want=0x%08x", gotModelCRC, expectedModelCRC)
	}
	count := binary.LittleEndian.Uint32(hdr[12:16])
	if count > biEncoderMaxCacheEntries {
		return nil, fmt.Errorf("bienc cache: entry count %d exceeds cap %d", count, biEncoderMaxCacheEntries)
	}
	fpLen := int(binary.LittleEndian.Uint16(hdr[16:18]))
	if fpLen > biEncoderMaxFPLen {
		return nil, fmt.Errorf("bienc cache: fingerprint len %d exceeds cap %d", fpLen, biEncoderMaxFPLen)
	}
	wantSize := int64(biEncoderCacheHeaderSize) + int64(fpLen) + int64(count)*int64(biEncoderCacheRecordSize) + 4
	if fi.Size() != wantSize {
		return nil, fmt.Errorf("bienc cache: size mismatch got=%d want=%d", fi.Size(), wantSize)
	}

	fpBuf := make([]byte, fpLen)
	if fpLen > 0 {
		if _, err := io.ReadFull(tr, fpBuf); err != nil {
			return nil, fmt.Errorf("bienc cache: read fingerprint: %w", err)
		}
	}
	if string(fpBuf) != expectedFingerprint {
		return nil, errors.New("bienc cache: db fingerprint mismatch")
	}

	n := int(count)
	sigs := make([]uint64, n)
	vecs := make([][masmV3BiEncDim]int8, n)
	subjectIDs := make([]int64, n)

	const batchRecs = 512
	recBuf := make([]byte, batchRecs*biEncoderCacheRecordSize)
	for pos := 0; pos < n; {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		take := min(batchRecs, n-pos)
		chunk := recBuf[:take*biEncoderCacheRecordSize]
		if _, err := io.ReadFull(tr, chunk); err != nil {
			return nil, fmt.Errorf("bienc cache: read records at %d: %w", pos, err)
		}
		for j := 0; j < take; j++ {
			off := j * biEncoderCacheRecordSize
			sid := int64(binary.LittleEndian.Uint64(chunk[off : off+8]))
			if sid <= 0 {
				return nil, fmt.Errorf("bienc cache: invalid subject_id %d at %d", sid, pos+j)
			}
			sig := binary.LittleEndian.Uint64(chunk[off+8 : off+16])
			dstVec := &vecs[pos+j]
			vecBytes := chunk[off+16 : off+16+masmV3BiEncDim]
			for d := 0; d < masmV3BiEncDim; d++ {
				v := int8(vecBytes[d])
				if v == -128 {
					return nil, fmt.Errorf("bienc cache: forbidden int8(-128) at %d[%d]", pos+j, d)
				}
				dstVec[d] = v
			}
			subjectIDs[pos+j] = sid
			sigs[pos+j] = sig
		}
		pos += take
	}

	var crcBuf [4]byte
	if _, err := io.ReadFull(br, crcBuf[:]); err != nil {
		return nil, fmt.Errorf("bienc cache: read crc32: %w", err)
	}
	wantCRC := binary.LittleEndian.Uint32(crcBuf[:])
	gotCRC := hasher.Sum32()
	if gotCRC != wantCRC {
		return nil, fmt.Errorf("bienc cache: crc32 mismatch got=0x%08x want=0x%08x", gotCRC, wantCRC)
	}

	return &biEncoderIndex{
		modelCRC32:    gotModelCRC,
		dbFingerprint: expectedFingerprint,
		sigs:          sigs,
		vecs:          vecs,
		subjectIDs:    subjectIDs,
	}, nil
}

func saveBiEncoderCacheFile(ctx context.Context, cachePath string, idx *biEncoderIndex) error {
	if strings.TrimSpace(cachePath) == "" || idx == nil {
		return errors.New("bienc cache: invalid save arguments")
	}
	n := len(idx.sigs)
	if n != len(idx.vecs) || n != len(idx.subjectIDs) {
		return errors.New("bienc cache: mismatched slice lengths")
	}
	if n > biEncoderMaxCacheEntries {
		return fmt.Errorf("bienc cache: entry count %d exceeds cap %d", n, biEncoderMaxCacheEntries)
	}
	fpBytes := []byte(idx.dbFingerprint)
	if len(fpBytes) > biEncoderMaxFPLen {
		return fmt.Errorf("bienc cache: fingerprint len %d exceeds cap %d", len(fpBytes), biEncoderMaxFPLen)
	}

	var randBuf [6]byte
	_, _ = rand.Read(randBuf[:])
	tmpPath := fmt.Sprintf("%s.tmp.%d.%s", cachePath, os.Getpid(), hex.EncodeToString(randBuf[:]))
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	cleanupTmp := true
	closed := false
	defer func() {
		if !closed {
			_ = f.Close()
		}
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	bw := bufio.NewWriterSize(f, 64<<10)
	hasher := crc32.NewIEEE()
	mw := io.MultiWriter(bw, hasher)

	var hdr [biEncoderCacheHeaderSize]byte
	copy(hdr[0:4], biEncoderCacheMagic)
	binary.LittleEndian.PutUint32(hdr[4:8], biEncoderCacheVersion)
	binary.LittleEndian.PutUint32(hdr[8:12], idx.modelCRC32)
	binary.LittleEndian.PutUint32(hdr[12:16], uint32(n))
	binary.LittleEndian.PutUint16(hdr[16:18], uint16(len(fpBytes)))
	if _, err := mw.Write(hdr[:]); err != nil {
		return err
	}
	if len(fpBytes) > 0 {
		if _, err := mw.Write(fpBytes); err != nil {
			return err
		}
	}

	var rec [biEncoderCacheRecordSize]byte
	for i := 0; i < n; i++ {
		if i%1024 == 0 && ctx.Err() != nil {
			return ctx.Err()
		}
		binary.LittleEndian.PutUint64(rec[0:8], uint64(idx.subjectIDs[i]))
		binary.LittleEndian.PutUint64(rec[8:16], idx.sigs[i])
		srcVec := &idx.vecs[i]
		for d := 0; d < masmV3BiEncDim; d++ {
			rec[16+d] = byte(srcVec[d])
		}
		if _, err := mw.Write(rec[:]); err != nil {
			return err
		}
	}

	var crcBuf [4]byte
	binary.LittleEndian.PutUint32(crcBuf[:], hasher.Sum32())
	if _, err := bw.Write(crcBuf[:]); err != nil {
		return err
	}
	if err := bw.Flush(); err != nil {
		return err
	}
	closed = true
	if err := f.Close(); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err := os.Rename(tmpPath, cachePath); err != nil {
		return err
	}
	cleanupTmp = false
	return nil
}

func (a *ArchiveIndex) publishBiEncoder(built *biEncoderIndex, dbFingerprint string, gen, startEpoch uint64) bool {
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
	return published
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
	// Defer LIFO order: cancel() -> biEncWg.Done() -> close(doneCh), so observing
	// <-doneCh guarantees biEncWg has already decremented.
	defer close(doneCh)
	defer a.biEncWg.Done()
	defer cancel()

	started := time.Now()
	if ctx.Err() != nil {
		return
	}

	// Fast path: load locally derived bangumi-archive.bienc.bin if modelCRC32,
	// dbFingerprint, and IEEE CRC32 all match (< 20ms, zero re-encoding).
	cachePath := a.biEncCachePath()
	if cachePath != "" {
		if cached, err := loadBiEncoderCacheFile(ctx, cachePath, modelCRC, dbFingerprint); err == nil {
			if a.publishBiEncoder(cached, dbFingerprint, gen, startEpoch) && a.logger != nil {
				a.logger.Info("Bangumi dynamic bi-encoder index loaded from local cache",
					"entries", len(cached.sigs),
					"duration_ms", time.Since(started).Milliseconds())
			}
			return
		}
		if ctx.Err() != nil {
			return
		}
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

	const chunkSQL = `SELECT id, coalesce(is_series, 0), name, name_cn, aliases_json FROM bgm_subjects WHERE id > ? ORDER BY id ASC LIMIT 1000`

	var (
		lastID     int64
		batch      = make([]rawSubj, 0, 1000)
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
			if idx%biEncoderGoschedStride == 0 {
				if ctx.Err() != nil {
					return
				}
				if idx > 0 {
					runtime.Gosched()
				}
			}
			titlesBuf = extractBiEncoderSubjectTitles(item.name, item.nameCN, item.aliasesJSON, &aliases, titlesBuf)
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
		runtime.Gosched()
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

	published := a.publishBiEncoder(built, dbFingerprint, gen, startEpoch)
	if !published {
		return
	}

	if cachePath != "" && ctx.Err() == nil {
		if err := saveBiEncoderCacheFile(ctx, cachePath, built); err != nil && ctx.Err() == nil && a.logger != nil {
			a.logger.Warn("save Bangumi bi-encoder local cache failed", "error", err)
		}
	}

	if a.logger != nil {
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
// that builds a biEncoderIndex from an open read-only SQLite handle, matching
// runBackgroundBiEncoderBuild's title & alias extraction identically.
func buildBiEncoderIndexSync(ctx context.Context, db *sql.DB, eng *MicroEngine, dbFingerprint string) (*biEncoderIndex, error) {
	if db == nil || eng == nil || !eng.HasBiEncoder() {
		return nil, nil
	}
	childTankobons, _, err := preloadChildTankobonIDs(ctx, db)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT id, coalesce(is_series, 0), name, name_cn, aliases_json FROM bgm_subjects ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var (
		aliases    []database.AlternateTitle
		titlesBuf  = make([]string, 0, 3)
		sigs       []uint64
		vecs       [][masmV3BiEncDim]int8
		subjectIDs []int64
	)
	for rows.Next() {
		var id int64
		var isSeries int
		var name, nameCN, aliasesJSON string
		if err := rows.Scan(&id, &isSeries, &name, &nameCN, &aliasesJSON); err != nil {
			return nil, err
		}
		if isSeries == 0 {
			if _, isChild := childTankobons[id]; isChild {
				continue
			}
		}
		titlesBuf = extractBiEncoderSubjectTitles(name, nameCN, aliasesJSON, &aliases, titlesBuf)
		if len(titlesBuf) == 0 {
			continue
		}
		if encoded, ok := eng.EncodeBiEncoderMultiTitle(titlesBuf); ok {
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
