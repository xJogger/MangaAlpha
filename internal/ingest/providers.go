package ingest

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/localfs"
	"github.com/xJogger/fake-komga-115/internal/netlimit"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
	"github.com/xJogger/fake-komga-115/internal/webdav"
)

func supportsIngestCIDs(lib database.Library) bool {
	return lib.EffectiveProvider() == database.Provider115
}

func (c *Coordinator) collectScopedDirs(
	ctx context.Context,
	entry *pendingEntry,
	isFinalAttempt bool,
) (dirs []database.ScopedRefreshDir, notReady bool, makingProgress bool, truncated bool, notReadyReason string, err error) {
	if entry.library.CryptEnabled {
		return nil, false, false, false, "", ErrCryptNotDirectlyIngestible
	}
	switch entry.library.EffectiveProvider() {
	case database.ProviderLocal:
		return c.collectLocalDirs(ctx, entry)
	case database.ProviderWebDAV:
		dirs, truncated, err = c.collectWebDAVDirs(ctx, entry)
		return dirs, false, false, truncated, "", err
	case database.ProviderGDrive:
		return nil, false, false, false, "", errors.New("incremental path ingest is not supported for Google Drive libraries; trigger a library scan instead")
	case database.ProviderRemoteMA, database.ProviderSuwayomi:
		return nil, false, false, false, "", ErrRemoteMountNotDirectlyIngestible
	case database.Provider115:
		dirs, notReady, truncated, notReadyReason, err = c.collect115Dirs(ctx, entry, isFinalAttempt)
		return dirs, notReady, false, truncated, notReadyReason, err
	default:
		return nil, false, false, false, "", fmt.Errorf("%w: unsupported provider %q", ErrInvalidRequest, entry.library.EffectiveProvider())
	}
}

// readLocalIngestFS bounds concurrent local filesystem calls and enforces a per-call timeout
// so a hung mount or failing disk cannot stall the single-worker ingest Coordinator or App.Close().
func readLocalIngestFS[T any](ctx context.Context, slot chan struct{}, timeout time.Duration, read func() (T, error)) (T, error) {
	var zero T
	opCtx := ctx
	var cancel context.CancelFunc
	if timeout > 0 {
		opCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	select {
	case slot <- struct{}{}:
	case <-opCtx.Done():
		return zero, opCtx.Err()
	}
	type result struct {
		value T
		err   error
	}
	done := make(chan result, 1)
	go func() {
		defer func() { <-slot }()
		if err := opCtx.Err(); err != nil {
			done <- result{err: err}
			return
		}
		value, err := read()
		done <- result{value, err}
	}()
	select {
	case <-opCtx.Done():
		return zero, opCtx.Err()
	case res := <-done:
		if err := opCtx.Err(); err != nil {
			return zero, err
		}
		return res.value, res.err
	}
}

func (c *Coordinator) callLocalCleanRoot(ctx context.Context, raw string) (string, error) {
	fn := c.localCleanRootFn
	if fn == nil {
		fn = localfs.CleanRoot
	}
	return readLocalIngestFS(ctx, c.localIOSlot, c.localIOTimeout, func() (string, error) {
		return fn(raw)
	})
}

func (c *Coordinator) callLocalEvalSymlinks(ctx context.Context, target string) (string, error) {
	fn := c.localEvalSymlinksFn
	if fn == nil {
		fn = filepath.EvalSymlinks
	}
	return readLocalIngestFS(ctx, c.localIOSlot, c.localIOTimeout, func() (string, error) {
		return fn(target)
	})
}

type localStatInfo struct {
	isDir   bool
	modTime time.Time
}

func (c *Coordinator) callLocalStat(ctx context.Context, target string) (localStatInfo, error) {
	return readLocalIngestFS(ctx, c.localIOSlot, c.localIOTimeout, func() (localStatInfo, error) {
		if c.localStatFn != nil {
			info, err := c.localStatFn(target)
			if err != nil {
				return localStatInfo{}, err
			}
			return localStatInfo{isDir: info.IsDir(), modTime: info.ModTime().UTC()}, nil
		}
		info, err := os.Stat(target)
		if err != nil {
			return localStatInfo{}, err
		}
		return localStatInfo{isDir: info.IsDir(), modTime: info.ModTime().UTC()}, nil
	})
}

func (c *Coordinator) callLocalListDirectory(ctx context.Context, rootPath, relDir string) ([]localfs.Entry, error) {
	fn := c.localListDirFn
	if fn == nil {
		fn = localfs.ListDirectory
	}
	return readLocalIngestFS(ctx, c.localIOSlot, c.localIOTimeout, func() ([]localfs.Entry, error) {
		return fn(rootPath, relDir)
	})
}

func (c *Coordinator) libraryBookCount(ctx context.Context, libraryID string) (int64, error) {
	var count int64
	err := c.store.DB().QueryRowContext(ctx, `SELECT count(*) FROM books WHERE library_id=?`, libraryID).Scan(&count)
	return count, err
}

func (c *Coordinator) existingSeriesModifiedAt(ctx context.Context, libraryID, cid string) (time.Time, bool) {
	var raw sql.NullString
	err := c.store.DB().QueryRowContext(ctx, `
SELECT file_modified_at FROM series WHERE library_id=? AND cid=? AND one_shot=0 LIMIT 1`,
		libraryID, cid).Scan(&raw)
	if err != nil || !raw.Valid {
		return time.Time{}, false
	}
	s := strings.TrimSpace(raw.String)
	if s == "" {
		return time.Time{}, false
	}
	if ts, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return ts.UTC(), true
	}
	if ts, err := time.Parse(time.RFC3339, s); err == nil {
		return ts.UTC(), true
	}
	return time.Time{}, false
}

func (c *Coordinator) existingParentCIDsInLocalScope(ctx context.Context, libraryID, relDir string, recursive, enforceDepthCap bool) ([]string, error) {
	if !recursive {
		var exists bool
		if err := c.store.DB().QueryRowContext(ctx, `
SELECT EXISTS(SELECT 1 FROM books WHERE library_id=? AND parent_cid=?)`, libraryID, relDir).Scan(&exists); err != nil {
			return nil, err
		}
		if !exists {
			return nil, nil
		}
		return []string{relDir}, nil
	}

	var rowsQuery string
	var args []any
	if relDir == "." {
		rowsQuery = `SELECT DISTINCT parent_cid FROM books WHERE library_id=?`
		args = []any{libraryID}
	} else {
		rowsQuery = `SELECT DISTINCT parent_cid FROM books WHERE library_id=? AND (parent_cid=? OR (parent_cid>=? AND parent_cid<?))`
		args = []any{libraryID, relDir, relDir + "/", relDir + "0"}
	}
	rows, err := c.store.DB().QueryContext(ctx, rowsQuery, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	baseDepth := relDirDepth(relDir)
	var out []string
	for rows.Next() {
		var pcid string
		if err := rows.Scan(&pcid); err != nil {
			return nil, err
		}
		if !enforceDepthCap || relDirDepth(pcid)-baseDepth <= MaxRecursiveDepth {
			out = append(out, pcid)
		}
	}
	return out, rows.Err()
}

func normalize115RelDir(raw string) string {
	cleaned := strings.Trim(strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/"), "/")
	if cleaned == "" || cleaned == "." {
		return ""
	}
	cleaned = path.Clean(cleaned)
	if cleaned == "." || cleaned == "/" {
		return ""
	}
	return strings.Trim(cleaned, "/")
}

func (c *Coordinator) existing115ParentCIDsForPath(ctx context.Context, lib database.Library, rootName, relPath string, recursive, enforceDepthCap bool) ([]string, error) {
	fullRel := normalize115RelDir(rootName)
	relClean := normalize115RelDir(relPath)
	if relClean != "" {
		if fullRel == "" {
			fullRel = relClean
		} else {
			fullRel = path.Join(fullRel, relClean)
		}
	}
	return c.existing115ParentCIDsForFullRel(ctx, lib.ID, fullRel, recursive, enforceDepthCap)
}

func (c *Coordinator) existing115ParentCIDsForFullRel(ctx context.Context, libraryID, fullRel string, recursive, enforceDepthCap bool) ([]string, error) {
	fullRel = normalize115RelDir(fullRel)
	var query string
	var args []any
	if fullRel == "" {
		query = `SELECT DISTINCT b.parent_cid,
CASE WHEN s.one_shot=1 THEN s.relative_path ELSE s.relative_path || '/_' END AS book_like_rel
FROM series s JOIN books b ON b.series_id=s.id
WHERE s.library_id=?`
		args = []any{libraryID}
	} else {
		query = `SELECT DISTINCT b.parent_cid,
CASE WHEN s.one_shot=1 THEN s.relative_path ELSE s.relative_path || '/_' END AS book_like_rel
FROM series s JOIN books b ON b.series_id=s.id
WHERE s.library_id=? AND (s.relative_path=? OR (s.relative_path>=? AND s.relative_path<?))`
		args = []any{libraryID, fullRel, fullRel + "/", fullRel + "0"}
	}
	rows, err := c.store.DB().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	baseDepth := relDirDepth(fullRel)
	seen := make(map[string]struct{})
	var out []string
	for rows.Next() {
		var pcid, bookLikeRel string
		if err := rows.Scan(&pcid, &bookLikeRel); err != nil {
			return nil, err
		}
		if pcid == "" {
			continue
		}
		bookLikeRel = strings.ReplaceAll(strings.TrimSpace(bookLikeRel), "\\", "/")
		dirRel := normalize115RelDir(path.Dir(bookLikeRel))
		if !recursive {
			if dirRel != fullRel {
				continue
			}
		} else {
			if fullRel != "" && dirRel != fullRel && !strings.HasPrefix(dirRel, fullRel+"/") {
				continue
			}
			if enforceDepthCap {
				depth := relDirDepth(dirRel) - baseDepth
				if depth < 0 || depth > MaxRecursiveDepth {
					continue
				}
			}
		}
		if _, dup := seen[pcid]; dup {
			continue
		}
		seen[pcid] = struct{}{}
		out = append(out, pcid)
	}
	return out, rows.Err()
}

func relDirDepth(relDir string) int {
	relDir = strings.Trim(strings.ReplaceAll(strings.TrimSpace(relDir), "\\", "/"), "/")
	if relDir == "" || relDir == "." {
		return 0
	}
	return strings.Count(relDir, "/") + 1
}

func sanitizeIngestTime(t, batchNow time.Time) time.Time {
	s := database.SanitizeFileTime(t, batchNow)
	if s == "" {
		return time.Time{}
	}
	parsed, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}
	}
	return parsed.UTC()
}

func (c *Coordinator) collectLocalDirs(ctx context.Context, entry *pendingEntry) ([]database.ScopedRefreshDir, bool, bool, bool, string, error) {
	batchNow := c.nowFn().UTC()
	lib := entry.library
	rootClean, err := c.callLocalCleanRoot(ctx, lib.RootPath)
	if err != nil {
		return nil, false, false, false, "", fmt.Errorf("local library root: %w", err)
	}
	rootResolved, rErr := c.callLocalEvalSymlinks(ctx, rootClean)
	if rErr != nil || rootResolved == "" {
		if ctx.Err() != nil {
			return nil, false, false, false, "", ctx.Err()
		}
		rootResolved = rootClean
	}
	rootName := path.Base(strings.ReplaceAll(rootClean, "\\", "/"))
	if localfs.IsDocumentRoot(rootClean) || rootName == "" || rootName == "/" || rootName == "." {
		rootName = lib.Name
	}

	relDir := entry.target.relPath
	if relDir == "" {
		relDir = "."
	}

	// If caller notified a comic file path (existing file or missing comic file), target its parent dir.
	if !localfs.IsDocumentRoot(rootClean) && relDir != "." {
		fullTarget, err := localfs.ResolveSafePath(rootClean, relDir)
		if err != nil {
			return nil, false, false, false, "", ErrPathOutsideLibrary
		}
		info, statErr := c.callLocalStat(ctx, fullTarget)
		if statErr != nil && (errors.Is(statErr, context.DeadlineExceeded) || errors.Is(statErr, context.Canceled)) {
			return nil, false, false, false, "", fmt.Errorf("stat local %s: %w", relDir, statErr)
		}
		if statErr == nil && !info.isDir {
			relDir = path.Dir(relDir)
		} else if errors.Is(statErr, fs.ErrNotExist) && isComic(path.Base(relDir)) {
			parentRel := path.Dir(relDir)
			parentFull, pErr := localfs.ResolveSafePath(rootClean, parentRel)
			if pErr == nil {
				pInfo, pStatErr := c.callLocalStat(ctx, parentFull)
				if pStatErr != nil && (errors.Is(pStatErr, context.DeadlineExceeded) || errors.Is(pStatErr, context.Canceled)) {
					return nil, false, false, false, "", fmt.Errorf("stat local %s: %w", parentRel, pStatErr)
				}
				if (pStatErr == nil && pInfo.isDir) || (errors.Is(pStatErr, fs.ErrNotExist) && parentRel != ".") {
					relDir = parentRel
				}
			}
		}
	}

	probeLocalRootNonEmpty := func() error {
		rootEntries, err := c.callLocalListDirectory(ctx, rootClean, ".")
		if err != nil {
			return fmt.Errorf("probe local library root: %w", err)
		}
		if len(rootEntries) == 0 {
			existingBooks, err := c.libraryBookCount(ctx, lib.ID)
			if err != nil {
				return err
			}
			if existingBooks > 0 {
				return fmt.Errorf("%w (local library has %d books)", ErrEmptyMountpoint, existingBooks)
			}
		}
		return nil
	}

	entries, err := c.callLocalListDirectory(ctx, rootClean, relDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			existingParents, qErr := c.existingParentCIDsInLocalScope(ctx, lib.ID, relDir, entry.recursive, false)
			if qErr != nil {
				return nil, false, false, false, "", qErr
			}
			if len(existingParents) == 0 {
				return nil, false, false, false, "", nil
			}
			// Mountpoint protection: MUST verify library root is reachable and non-empty before clearing!
			if err := probeLocalRootNonEmpty(); err != nil {
				return nil, false, false, false, "", err
			}
			dirs := make([]database.ScopedRefreshDir, 0, len(existingParents))
			for _, pcid := range existingParents {
				dirs = append(dirs, makeEmptyLocalScopedDir(rootName, pcid))
			}
			return dirs, false, false, false, "", nil
		}
		return nil, false, false, false, "", fmt.Errorf("list local %s: %w", relDir, err)
	}
	if relDir == "." && len(entries) == 0 {
		existingBooks, err := c.libraryBookCount(ctx, lib.ID)
		if err != nil {
			return nil, false, false, false, "", err
		}
		if existingBooks > 0 {
			return nil, false, false, false, "", fmt.Errorf("%w (local library has %d books)", ErrEmptyMountpoint, existingBooks)
		}
	}

	type queueItem struct {
		relDir  string
		depth   int
		realKey string
		modTime time.Time
		entries []localfs.Entry
	}
	visitedReal := map[string]bool{
		rootClean:    true,
		rootResolved: true,
	}
	startReal := rootResolved
	startMod := batchNow
	if !localfs.IsDocumentRoot(rootClean) && relDir != "." {
		if fullPath, pErr := localfs.ResolveSafePath(rootClean, relDir); pErr == nil {
			if info, sErr := c.callLocalStat(ctx, fullPath); sErr == nil {
				startMod = info.modTime
			} else if errors.Is(sErr, context.DeadlineExceeded) || errors.Is(sErr, context.Canceled) {
				return nil, false, false, false, "", fmt.Errorf("stat local %s: %w", relDir, sErr)
			}
			if resolved, eErr := c.callLocalEvalSymlinks(ctx, fullPath); eErr == nil && resolved != "" {
				startReal = resolved
			} else if errors.Is(eErr, context.DeadlineExceeded) || errors.Is(eErr, context.Canceled) {
				return nil, false, false, false, "", fmt.Errorf("resolve local %s: %w", relDir, eErr)
			} else {
				startReal = fullPath
			}
			visitedReal[startReal] = true
		}
	}

	queue := []queueItem{{
		relDir:  relDir,
		depth:   0,
		realKey: startReal,
		modTime: startMod,
		entries: entries,
	}}
	visitedRel := make(map[string]struct{})
	var out []database.ScopedRefreshDir
	truncated := false
	depthTruncated := false
	currentSnap := make(map[string]localFileStat)

	for len(queue) > 0 && len(out) < MaxRecursiveDirs {
		if err := ctx.Err(); err != nil {
			return nil, false, false, false, "", err
		}
		cur := queue[0]
		queue = queue[1:]

		curEntries := cur.entries
		if curEntries == nil {
			var lErr error
			curEntries, lErr = c.callLocalListDirectory(ctx, rootClean, cur.relDir)
			if lErr != nil {
				if errors.Is(lErr, fs.ErrNotExist) {
					continue
				}
				return nil, false, false, false, "", fmt.Errorf("list local %s: %w", cur.relDir, lErr)
			}
		}

		visitedRel[cur.relDir] = struct{}{}
		var comics []database.ScopedRefreshFile
		for _, e := range curEntries {
			if e.IsDir {
				if entry.recursive {
					rk := e.RealDirKey
					if rk == "" && cur.realKey != "" {
						rk = filepath.Join(cur.realKey, e.Name)
					}
					if rk != "" && visitedReal[rk] {
						continue
					}
					if cur.depth >= MaxRecursiveDepth {
						depthTruncated = true
						continue
					}
					if len(out)+1+len(queue) >= MaxRecursiveDirs {
						truncated = true
						continue
					}
					if rk != "" {
						visitedReal[rk] = true
					}
					queue = append(queue, queueItem{
						relDir:  e.RelPath,
						depth:   cur.depth + 1,
						realKey: rk,
						modTime: e.ModifiedAt,
					})
				}
				continue
			}
			if isTempDownloadFile(e.Name) {
				continue
			}
			if isComic(e.Name) {
				currentSnap[e.RelPath] = localFileStat{
					size:    e.Size,
					modTime: e.ModifiedAt,
				}
				comics = append(comics, database.ScopedRefreshFile{
					FileID:         e.RelPath,
					Name:           e.Name,
					Size:           e.Size,
					FileCreatedAt:  sanitizeIngestTime(e.ModifiedAt, batchNow),
					FileModifiedAt: sanitizeIngestTime(e.ModifiedAt, batchNow),
				})
			}
		}

		dirName := rootName
		fullRel := rootName
		if cur.relDir != "." {
			dirName = path.Base(cur.relDir)
			fullRel = path.Join(rootName, cur.relDir)
		}
		out = append(out, database.ScopedRefreshDir{
			ParentCID:    cur.relDir,
			DirName:      dirName,
			RelativePath: fullRel,
			ModifiedAt:   sanitizeIngestTime(cur.modTime, batchNow),
			Files:        comics,
		})
	}
	if len(queue) > 0 {
		truncated = true
	}

	// Zero-unpack active-write deferral for watch-triggered local refreshes:
	// if any comic archive is still 0 bytes, newly modified within the active-write window,
	// or still growing relative to the previous snapshot, defer without incrementing failure
	// retryCount (capped by MaxActiveWriteWait = 30m).
	if entry.watchTriggered && entry.action != ActionDelete {
		deferReason := c.checkLocalActiveWriteDeferral(entry, currentSnap)
		entry.localFileSnap = currentSnap
		if deferReason != "" {
			if c.nowFn().Sub(entry.firstSeen) < c.maxActiveWriteWait {
				return nil, true, true, false, deferReason, nil
			}
			return nil, true, false, false, deferReason + " (max active-write wait exceeded)", nil
		}
	}

	// On recursive refresh, only remove previously indexed child directories when traversal
	// completed without hitting MaxRecursiveDirs; otherwise unvisited live directories could be wiped.
	if entry.recursive && !truncated {
		existingParents, qErr := c.existingParentCIDsInLocalScope(ctx, lib.ID, relDir, true, true)
		if qErr == nil {
			for _, pcid := range existingParents {
				if _, seen := visitedRel[pcid]; !seen {
					out = append(out, makeEmptyLocalScopedDir(rootName, pcid))
				}
			}
		}
	}
	return out, false, false, truncated || depthTruncated, "", nil
}

func (c *Coordinator) checkLocalActiveWriteDeferral(entry *pendingEntry, currentSnap map[string]localFileStat) string {
	now := c.nowFn()
	activeWindow := min(c.activeWriteDelay, 2*time.Second)
	for relPath, curStat := range currentSnap {
		if curStat.size == 0 {
			return "local comic file is still empty (size=0); deferring"
		}
		if prev, seen := entry.localFileSnap[relPath]; seen {
			if curStat.size != prev.size || !curStat.modTime.Equal(prev.modTime) {
				return "local comic file is still growing; deferring"
			}
			continue
		}
		if activeWindow > 0 && !curStat.modTime.IsZero() && now.Sub(curStat.modTime) < activeWindow && curStat.modTime.Sub(now) <= time.Minute {
			return "local comic file was just modified; deferring to confirm write completion"
		}
	}
	return ""
}

func makeEmptyLocalScopedDir(rootName, relDir string) database.ScopedRefreshDir {
	dirName := rootName
	fullRel := rootName
	if relDir != "." {
		dirName = path.Base(relDir)
		fullRel = path.Join(rootName, relDir)
	}
	return database.ScopedRefreshDir{
		ParentCID:    relDir,
		DirName:      dirName,
		RelativePath: fullRel,
		Files:        nil,
	}
}

func (c *Coordinator) collectWebDAVDirs(ctx context.Context, entry *pendingEntry) ([]database.ScopedRefreshDir, bool, error) {
	if c.webdav == nil {
		return nil, false, errors.New("WebDAV manager is not configured")
	}
	batchNow := c.nowFn().UTC()
	lib := entry.library
	account, err := c.store.WebDAVAccountSecret(ctx, lib.WebDAVAccountID)
	if err != nil {
		return nil, false, fmt.Errorf("load WebDAV account: %w", err)
	}
	rootRemote := webdav.CleanRemotePath(lib.RootPath)
	rootName := path.Base(rootRemote)
	if rootName == "" || rootName == "/" || rootName == "." {
		rootName = lib.Name
	}

	relDir := entry.target.relPath
	if relDir == "" {
		relDir = "."
	}
	if relDir != "." && isComic(path.Base(relDir)) {
		relDir = path.Dir(relDir)
	}

	probeWebDAVRootNonEmpty := func() error {
		rootEntries, err := c.webdav.ListDirectory(ctx, account, rootRemote, rootRemote)
		if err != nil {
			return fmt.Errorf("probe WebDAV library root: %w", err)
		}
		if len(rootEntries) == 0 {
			existingBooks, err := c.libraryBookCount(ctx, lib.ID)
			if err != nil {
				return err
			}
			if existingBooks > 0 {
				return fmt.Errorf("%w (WebDAV library has %d books)", ErrEmptyMountpoint, existingBooks)
			}
		}
		return nil
	}

	targetRemote := webdav.JoinRemotePath(rootRemote, relDir)
	entries, err := c.webdav.ListDirectory(ctx, account, targetRemote, rootRemote)
	if err != nil {
		if errors.Is(err, webdav.ErrNotFound) {
			existingParents, qErr := c.existingParentCIDsInLocalScope(ctx, lib.ID, relDir, entry.recursive, false)
			if qErr != nil {
				return nil, false, qErr
			}
			if len(existingParents) == 0 {
				return nil, false, nil
			}
			if err := probeWebDAVRootNonEmpty(); err != nil {
				return nil, false, err
			}
			dirs := make([]database.ScopedRefreshDir, 0, len(existingParents))
			for _, pcid := range existingParents {
				dirs = append(dirs, makeEmptyLocalScopedDir(rootName, pcid))
			}
			return dirs, false, nil
		}
		return nil, false, fmt.Errorf("list WebDAV %s: %w", relDir, err)
	}
	if relDir == "." && len(entries) == 0 {
		existingBooks, err := c.libraryBookCount(ctx, lib.ID)
		if err != nil {
			return nil, false, err
		}
		if existingBooks > 0 {
			return nil, false, fmt.Errorf("%w (WebDAV library has %d books)", ErrEmptyMountpoint, existingBooks)
		}
	}

	type queueItem struct {
		relDir  string
		depth   int
		modTime time.Time
		entries []webdav.Entry
	}
	queue := []queueItem{{
		relDir:  relDir,
		depth:   0,
		entries: entries,
	}}
	visitedRel := make(map[string]struct{})
	var out []database.ScopedRefreshDir
	truncated := false
	depthTruncated := false

	for len(queue) > 0 && len(out) < MaxRecursiveDirs {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		cur := queue[0]
		queue = queue[1:]

		curEntries := cur.entries
		if curEntries == nil {
			var lErr error
			curEntries, lErr = c.webdav.ListDirectory(ctx, account, webdav.JoinRemotePath(rootRemote, cur.relDir), rootRemote)
			if lErr != nil {
				if errors.Is(lErr, webdav.ErrNotFound) {
					continue
				}
				return nil, false, fmt.Errorf("list WebDAV %s: %w", cur.relDir, lErr)
			}
		}

		visitedRel[cur.relDir] = struct{}{}
		var comics []database.ScopedRefreshFile
		for _, e := range curEntries {
			if e.IsDir {
				if entry.recursive {
					if cur.depth >= MaxRecursiveDepth {
						depthTruncated = true
						continue
					}
					if len(out)+1+len(queue) >= MaxRecursiveDirs {
						truncated = true
						continue
					}
					queue = append(queue, queueItem{
						relDir:  e.RelPath,
						depth:   cur.depth + 1,
						modTime: e.ModifiedAt,
					})
				}
				continue
			}
			if isComic(e.Name) {
				comics = append(comics, database.ScopedRefreshFile{
					FileID:         e.RelPath,
					Name:           e.Name,
					Size:           e.Size,
					SHA1:           e.ETag,
					FileCreatedAt:  sanitizeIngestTime(e.ModifiedAt, batchNow),
					FileModifiedAt: sanitizeIngestTime(e.ModifiedAt, batchNow),
				})
			}
		}

		dirName := rootName
		fullRel := rootName
		if cur.relDir != "." {
			dirName = path.Base(cur.relDir)
			fullRel = path.Join(rootName, cur.relDir)
		}
		dirMod := cur.modTime
		if dirMod.IsZero() {
			if existingMod, ok := c.existingSeriesModifiedAt(ctx, lib.ID, cur.relDir); ok {
				dirMod = existingMod
			} else {
				dirMod = batchNow
			}
		}
		out = append(out, database.ScopedRefreshDir{
			ParentCID:    cur.relDir,
			DirName:      dirName,
			RelativePath: fullRel,
			ModifiedAt:   sanitizeIngestTime(dirMod, batchNow),
			Files:        comics,
		})
	}
	if len(queue) > 0 {
		truncated = true
	}

	if entry.recursive && !truncated {
		existingParents, qErr := c.existingParentCIDsInLocalScope(ctx, lib.ID, relDir, true, true)
		if qErr == nil {
			for _, pcid := range existingParents {
				if _, seen := visitedRel[pcid]; !seen {
					out = append(out, makeEmptyLocalScopedDir(rootName, pcid))
				}
			}
		}
	}
	return out, truncated || depthTruncated, nil
}

func (c *Coordinator) collect115Dirs(
	ctx context.Context,
	entry *pendingEntry,
	isFinalAttempt bool,
) ([]database.ScopedRefreshDir, bool, bool, string, error) {
	if c.one115 == nil {
		return nil, false, false, "", errors.New("115 client is not configured")
	}
	batchNow := c.nowFn().UTC()
	lib := entry.library

	probe115RootNonEmpty := func() error {
		rootFiles, err := c.one115.ListDirectory(ctx, lib.RootCID)
		if err != nil {
			return fmt.Errorf("probe 115 library root: %w", err)
		}
		if len(rootFiles) == 0 {
			existingBooks, err := c.libraryBookCount(ctx, lib.ID)
			if err != nil {
				return err
			}
			if existingBooks > 0 {
				return fmt.Errorf("%w (115 library has %d books)", ErrEmptyMountpoint, existingBooks)
			}
		}
		return nil
	}

	var missingParentRel string
	handleMissing115 := func() ([]database.ScopedRefreshDir, bool, bool, string, error) {
		return c.handleMissing115Entry(ctx, lib, entry, isFinalAttempt, missingParentRel, probe115RootNonEmpty)
	}

	detail, resolvedMissingParent, err := c.resolve115FolderTarget(ctx, entry)
	missingParentRel = resolvedMissingParent
	if err != nil {
		if oneonefive.IsNotFoundError(err) {
			return handleMissing115()
		}
		return nil, false, false, "", err
	}

	// If target resolved to a file rather than a directory, switch to its parent folder.
	if !detail.IsDir {
		detail, err = c.one115.FolderInfoWithPaths(ctx, detail.ParentID())
		if err != nil {
			if oneonefive.IsNotFoundError(err) {
				return handleMissing115()
			}
			return nil, false, false, "", err
		}
	}

	// Authoritative containment check using full path chain (including self).
	startRelPath, within := detail.RelativePathInLibrary(lib.RootCID, lib.Name)
	if !within {
		return nil, false, false, "", ErrPathOutsideLibrary
	}
	startDirName := detail.Name
	if detail.ID == lib.RootCID || strings.TrimSpace(startDirName) == "" {
		startDirName = path.Base(startRelPath)
	}

	type queueItem struct {
		cid     string
		name    string
		relPath string
		modTime time.Time
		depth   int
	}
	visitedCID := map[string]bool{detail.ID: true}
	listedCID := map[string]bool{}
	queue := []queueItem{{
		cid:     detail.ID,
		name:    startDirName,
		relPath: startRelPath,
		modTime: detail.ModifiedAt,
		depth:   0,
	}}

	var (
		out             []database.ScopedRefreshDir
		notReady        bool
		notReadyReasons []string
		completeNames   = make(map[string]struct{})
		truncated       bool
		depthTruncated  bool
	)

	for len(queue) > 0 && len(out) < MaxRecursiveDirs {
		if err := ctx.Err(); err != nil {
			return nil, false, false, "", err
		}
		cur := queue[0]
		queue = queue[1:]

		files, lErr := c.one115.ListDirectory(ctx, cur.cid)
		if lErr != nil {
			if oneonefive.IsNotFoundError(lErr) && cur.depth > 0 {
				continue
			}
			return nil, false, false, "", fmt.Errorf("list 115 %s: %w", cur.relPath, lErr)
		}
		if cur.cid == lib.RootCID && len(files) == 0 {
			existingBooks, err := c.libraryBookCount(ctx, lib.ID)
			if err != nil {
				return nil, false, false, "", err
			}
			if existingBooks > 0 {
				return nil, false, false, "", fmt.Errorf("%w (115 library has %d books)", ErrEmptyMountpoint, existingBooks)
			}
		}

		var comics []database.ScopedRefreshFile
		for _, f := range files {
			if f.IsDir {
				if entry.recursive {
					childCID := strings.TrimSpace(f.ID)
					if childCID == "" || visitedCID[childCID] {
						continue
					}
					if cur.depth >= MaxRecursiveDepth {
						depthTruncated = true
						continue
					}
					if len(out)+1+len(queue) >= MaxRecursiveDirs {
						truncated = true
						continue
					}
					visitedCID[childCID] = true
					queue = append(queue, queueItem{
						cid:     childCID,
						name:    f.Name,
						relPath: path.Join(cur.relPath, f.Name),
						modTime: f.ModifiedAt,
						depth:   cur.depth + 1,
					})
				}
				continue
			}
			if !isComic(f.Name) {
				continue
			}
			// Align with scanner/manager.go: only skip Incomplete (fta != "1") files.
			// Never skip Size == 0 files that are complete, so existing 0-byte books are not deleted. INVARIANT(§2.6)
			if f.Incomplete {
				notReady = true
				notReadyReasons = appendUniqueString(notReadyReasons, "incomplete 115 file(s) pending")
				continue
			}
			completeNames[strings.ToLower(f.Name)] = struct{}{}
			comics = append(comics, database.ScopedRefreshFile{
				FileID:         f.ID,
				Name:           f.Name,
				Size:           f.Size,
				PickCode:       f.PickCode,
				SHA1:           f.SHA1,
				FileCreatedAt:  sanitizeIngestTime(f.CreatedAt, batchNow),
				FileModifiedAt: sanitizeIngestTime(f.ModifiedAt, batchNow),
			})
		}

		out = append(out, database.ScopedRefreshDir{
			ParentCID:    cur.cid,
			DirName:      cur.name,
			RelativePath: cur.relPath,
			ModifiedAt:   sanitizeIngestTime(cur.modTime, batchNow),
			Files:        comics,
		})
		listedCID[cur.cid] = true
	}
	if len(queue) > 0 {
		truncated = true
	}

	// On recursive refresh, remove previously indexed child directories within MaxRecursiveDepth
	// only when traversal completed without hitting MaxRecursiveDirs.
	if entry.recursive && !truncated {
		existingParents, qErr := c.existing115ParentCIDsForFullRel(ctx, lib.ID, startRelPath, true, true)
		if qErr != nil {
			return nil, false, false, "", qErr
		}
		var missingParents []string
		for _, pcid := range existingParents {
			if !listedCID[pcid] {
				missingParents = append(missingParents, pcid)
			}
		}
		if len(missingParents) > 0 {
			if !listedCID[lib.RootCID] {
				if err := probe115RootNonEmpty(); err != nil {
					return nil, false, false, "", err
				}
			}
			for _, pcid := range missingParents {
				out = append(out, database.ScopedRefreshDir{ParentCID: pcid, Files: nil})
			}
		}
	}

	// Verify all expected files are present and complete.
	for expected := range entry.expectFiles {
		if _, ok := completeNames[strings.ToLower(expected)]; !ok {
			notReady = true
			notReadyReasons = appendUniqueString(notReadyReasons, "expected file(s) not yet ready on 115")
			break
		}
	}

	return out, notReady, truncated || depthTruncated, strings.Join(notReadyReasons, "; "), nil
}

var tempDownloadSuffixes = []string{
	".baiduyun.p.downloading",
	".syncthing.tmp",
	".crdownload",
	".downloading",
	".filepart",
	".part",
	".tmp",
	".!qb",
	".aria2",
}

func isTempDownloadFile(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" {
		return false
	}
	for _, suffix := range tempDownloadSuffixes {
		if strings.HasSuffix(lower, suffix) {
			return true
		}
	}
	return false
}

// isComic mirrors scanner.isComic to ensure identical archive file selection.
func isComic(name string) bool {
	name = strings.ToLower(name)
	if strings.HasSuffix(name, ".cbz") || strings.HasSuffix(name, ".zip") || strings.HasSuffix(name, ".pdf") || strings.HasSuffix(name, ".epub") {
		return true
	}
	if !strings.HasSuffix(name, ".cbr") && !strings.HasSuffix(name, ".rar") {
		return false
	}
	return !isSecondaryRARVolume(name)
}

func isSecondaryRARVolume(name string) bool {
	extension := path.Ext(name)
	stem := strings.TrimSuffix(name, extension)
	index := strings.LastIndex(stem, ".part")
	if index < 0 {
		return false
	}
	number := strings.TrimPrefix(stem[index:], ".part")
	if number == "" {
		return false
	}
	volume, err := strconv.Atoi(number)
	return err == nil && volume > 1
}

func (c *Coordinator) resolvePathForLibrary(ctx context.Context, lib database.Library, rawPath string) (targetSpec, string, error) {
	if lib.CryptEnabled {
		return targetSpec{}, "", ErrCryptNotDirectlyIngestible
	}
	caps := lib.Caps()
	if caps.IsVirtualRemoteMount {
		return targetSpec{}, "", ErrRemoteMountNotDirectlyIngestible
	}
	switch lib.EffectiveProvider() {
	case database.ProviderLocal:
		return resolveLocalPathForLibrary(lib, rawPath)
	case database.ProviderWebDAV:
		return resolveWebDAVPathForLibrary(lib, rawPath)
	case database.ProviderGDrive:
		return targetSpec{}, "", errors.New("incremental path ingest is not supported for Google Drive libraries; trigger a library scan instead")
	case database.Provider115:
		return c.resolve115PathForLibrary(ctx, lib, rawPath)
	default:
		return targetSpec{}, "", fmt.Errorf("%w: unsupported provider %q", ErrInvalidRequest, lib.EffectiveProvider())
	}
}

func isAbsoluteInputPath(raw string) bool {
	if strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "\\") {
		return true
	}
	if len(raw) >= 2 && ((raw[0] >= 'a' && raw[0] <= 'z') || (raw[0] >= 'A' && raw[0] <= 'Z')) && raw[1] == ':' {
		return true
	}
	return false
}

func resolveLocalPathForLibrary(lib database.Library, rawPath string) (targetSpec, string, error) {
	rootSlash := cleanSlashPath(lib.RootPath)
	if rootSlash == "" {
		return targetSpec{}, "", ErrPathOutsideLibrary
	}
	if isAbsoluteInputPath(rawPath) {
		inSlash := cleanSlashPath(rawPath)
		rel, ok := stripPathPrefix(inSlash, rootSlash)
		if !ok {
			return targetSpec{}, "", ErrPathOutsideLibrary
		}
		if rel == "" {
			rel = "."
		}
		return targetSpec{relPath: rel, displayRel: rel}, "local:" + rel, nil
	}
	rel := strings.Trim(path.Clean("/"+strings.ReplaceAll(rawPath, "\\", "/")), "/")
	if rel == "" || rel == "." {
		rel = "."
	}
	if _, err := localfs.ResolveSafePath(lib.RootPath, rel); err != nil {
		return targetSpec{}, "", ErrPathOutsideLibrary
	}
	return targetSpec{relPath: rel, displayRel: rel}, "local:" + rel, nil
}

func resolveWebDAVPathForLibrary(lib database.Library, rawPath string) (targetSpec, string, error) {
	rootRemote := webdav.CleanRemotePath(lib.RootPath)
	if isAbsoluteInputPath(rawPath) {
		inClean := webdav.CleanRemotePath(rawPath)
		rel, ok := stripPathPrefix(inClean, rootRemote)
		if !ok {
			return targetSpec{}, "", ErrPathOutsideLibrary
		}
		if rel == "" {
			rel = "."
		}
		return targetSpec{relPath: rel, displayRel: rel}, "webdav:" + rel, nil
	}
	rel := strings.Trim(path.Clean("/"+strings.ReplaceAll(rawPath, "\\", "/")), "/")
	if rel == "" || rel == "." {
		rel = "."
	}
	return targetSpec{relPath: rel, displayRel: rel}, "webdav:" + rel, nil
}

func (c *Coordinator) cached115RootPath(ctx context.Context, lib database.Library, forceRefresh bool) (cached115Root, error) {
	if lib.RootCID == "" || lib.RootCID == "0" {
		return cached115Root{absPath: "/", rootName: lib.Name, fetchedAt: c.nowFn()}, nil
	}
	now := c.nowFn()
	if !forceRefresh {
		c.rootCacheMu.Lock()
		cached, ok := c.root115[lib.ID]
		c.rootCacheMu.Unlock()
		if ok && now.Sub(cached.fetchedAt) < c.root115TTL {
			return cached, nil
		}
	}
	if c.one115 == nil {
		return cached115Root{}, errors.New("115 client is not configured")
	}
	detail, err := c.one115.FolderInfoWithPaths(netlimit.WithLowPriority(ctx), lib.RootCID)
	if err != nil {
		return cached115Root{}, err
	}
	rootName := strings.TrimSpace(detail.Name)
	if rootName == "" {
		rootName = lib.Name
	}
	entry := cached115Root{
		absPath:   detail.FullAbsPath(),
		rootName:  rootName,
		fetchedAt: now,
	}
	c.rootCacheMu.Lock()
	c.root115[lib.ID] = entry
	c.rootCacheMu.Unlock()
	return entry, nil
}

func (c *Coordinator) resolve115PathForLibrary(ctx context.Context, lib database.Library, rawPath string) (targetSpec, string, error) {
	rootInfo, err := c.cached115RootPath(ctx, lib, false)
	if err != nil {
		return targetSpec{}, "", err
	}
	if isAbsoluteInputPath(rawPath) {
		inClean := oneonefive.NormalizeAbsPath(rawPath)
		rel, ok := stripPathPrefix(inClean, rootInfo.absPath)
		if !ok {
			// Refresh cached 115 root path once in case the root folder was renamed/moved.
			if refreshed, rErr := c.cached115RootPath(ctx, lib, true); rErr == nil {
				rootInfo = refreshed
				rel, ok = stripPathPrefix(inClean, rootInfo.absPath)
			}
		}
		if !ok {
			return targetSpec{}, "", ErrPathOutsideLibrary
		}
		if rel == "" {
			rel = "."
		}
		return targetSpec{
			relPath:    rel,
			abs115Path: inClean,
			displayRel: rel,
		}, "115:" + inClean, nil
	}
	rel := strings.Trim(path.Clean("/"+strings.ReplaceAll(rawPath, "\\", "/")), "/")
	if rel == "" || rel == "." {
		rel = "."
	}
	absPath := rootInfo.absPath
	if rel != "." {
		absPath = oneonefive.NormalizeAbsPath(path.Join(rootInfo.absPath, rel))
	}
	return targetSpec{
		relPath:    rel,
		abs115Path: absPath,
		displayRel: rel,
	}, "115:" + absPath, nil
}

func (c *Coordinator) autoMatchLibraryForPath(ctx context.Context, libs []database.Library, rawPath string) (database.Library, targetSpec, string, error) {
	if !isAbsoluteInputPath(rawPath) {
		return database.Library{}, targetSpec{}, "", fmt.Errorf("%w: absolute path is required when libraryId is omitted", ErrInvalidRequest)
	}
	inLocal := cleanSlashPath(rawPath)
	inRemote := oneonefive.NormalizeAbsPath(rawPath)

	type candidate struct {
		lib       database.Library
		prefixLen int
		spec      targetSpec
		dirKey    string
	}
	var bestEnabled *candidate
	var bestHidden *candidate

	consider := func(lib database.Library, rootStr, inStr, keyPrefix string, abs115 bool) {
		rel, ok := stripPathPrefix(inStr, rootStr)
		if !ok {
			return
		}
		if rel == "" {
			rel = "."
		}
		pLen := len(rootStr)
		if rootStr == "/" {
			pLen = 1
		}
		spec := targetSpec{relPath: rel, displayRel: rel}
		dirKey := keyPrefix + rel
		if abs115 {
			spec.abs115Path = inStr
			dirKey = keyPrefix + inStr
		}
		cand := &candidate{lib: lib, prefixLen: pLen, spec: spec, dirKey: dirKey}
		if lib.Enabled {
			if bestEnabled == nil || cand.prefixLen > bestEnabled.prefixLen {
				bestEnabled = cand
			}
		} else {
			if bestHidden == nil || cand.prefixLen > bestHidden.prefixLen {
				bestHidden = cand
			}
		}
	}

	for _, lib := range libs {
		if !lib.Caps().HasPhysicalArchiveBytes {
			continue
		}
		switch lib.EffectiveProvider() {
		case database.ProviderLocal:
			rootSlash := cleanSlashPath(lib.RootPath)
			if rootSlash != "" {
				consider(lib, rootSlash, inLocal, "local:", false)
			}
		case database.ProviderWebDAV:
			rootRemote := webdav.CleanRemotePath(lib.RootPath)
			consider(lib, rootRemote, inRemote, "webdav:", false)
		case database.Provider115:
			// Never let a root-level 115 library (cid=0, absPath="/") participate in
			// cross-provider auto-matching when libraryId is omitted; otherwise unmatched
			// or hidden local/WebDAV paths would be swallowed as 115 ingest tasks.
			if lib.RootCID == "" || lib.RootCID == "0" {
				continue
			}
			rootInfo, err := c.cached115RootPath(ctx, lib, false)
			if err != nil || rootInfo.absPath == "" || rootInfo.absPath == "/" {
				continue
			}
			consider(lib, rootInfo.absPath, inRemote, "115:", true)
		}
	}

	if bestEnabled != nil {
		if bestEnabled.lib.CryptEnabled {
			return database.Library{}, targetSpec{}, "", ErrCryptNotDirectlyIngestible
		}
		return bestEnabled.lib, bestEnabled.spec, bestEnabled.dirKey, nil
	}
	if bestHidden != nil {
		return database.Library{}, targetSpec{}, "", ErrLibraryHidden
	}
	return database.Library{}, targetSpec{}, "", ErrNoMatchingLibrary
}

func cleanSlashPath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if localfs.IsDocumentRoot(trimmed) {
		return trimmed
	}
	cleaned := strings.ReplaceAll(filepath.Clean(trimmed), "\\", "/")
	if len(cleaned) > 1 {
		cleaned = strings.TrimRight(cleaned, "/")
	}
	return cleaned
}

func (c *Coordinator) resolve115FolderTarget(ctx context.Context, entry *pendingEntry) (oneonefive.FolderDetail, string, error) {
	if entry.target.isCID {
		detail, err := c.one115.FolderInfoWithPaths(ctx, entry.target.cid)
		return detail, "", err
	}
	detail, err := c.one115.FolderInfoByPath(ctx, entry.target.abs115Path)
	if err == nil || !oneonefive.IsNotFoundError(err) || !isComic(path.Base(entry.target.abs115Path)) {
		return detail, "", err
	}
	// Caller notified a specific comic file path; try its parent folder.
	parentAbs := oneonefive.NormalizeAbsPath(path.Dir(entry.target.abs115Path))
	pDetail, pErr := c.one115.FolderInfoByPath(ctx, parentAbs)
	if pErr == nil {
		return pDetail, "", nil
	}
	if oneonefive.IsNotFoundError(pErr) {
		if parentRel := path.Dir(entry.target.relPath); parentRel != "" && parentRel != "." {
			return detail, parentRel, err
		}
	}
	return detail, "", err
}

func (c *Coordinator) resolveMissing115CIDParentCIDs(ctx context.Context, lib database.Library, entry *pendingEntry) ([]string, error) {
	var parentCIDs []string
	if entry.recursive {
		var dirRel string
		if err := c.store.DB().QueryRowContext(ctx, `SELECT relative_path FROM series WHERE library_id=? AND cid=? AND one_shot=0 LIMIT 1`, lib.ID, entry.target.cid).Scan(&dirRel); err == nil {
			dirRel = normalize115RelDir(dirRel)
		} else if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if dirRel == "" {
			var oneShotRel string
			if err := c.store.DB().QueryRowContext(ctx, `
SELECT s.relative_path
FROM books b
JOIN series s ON s.id=b.series_id
WHERE b.library_id=? AND b.parent_cid=? AND s.one_shot=1
LIMIT 1`, lib.ID, entry.target.cid).Scan(&oneShotRel); err == nil {
				oneShotRel = strings.ReplaceAll(strings.TrimSpace(oneShotRel), "\\", "/")
				if oneShotRel != "" {
					dirRel = normalize115RelDir(path.Dir(oneShotRel))
				}
			} else if !errors.Is(err, sql.ErrNoRows) {
				return nil, err
			}
		}
		if dirRel != "" {
			var qErr error
			parentCIDs, qErr = c.existing115ParentCIDsForFullRel(ctx, lib.ID, dirRel, true, false)
			if qErr != nil {
				return nil, qErr
			}
		}
	}
	if len(parentCIDs) == 0 {
		var exists bool
		if err := c.store.DB().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM books WHERE library_id=? AND parent_cid=?)`, lib.ID, entry.target.cid).Scan(&exists); err != nil {
			return nil, err
		}
		if exists {
			parentCIDs = []string{entry.target.cid}
		}
	}
	return parentCIDs, nil
}

func (c *Coordinator) handleMissing115Entry(
	ctx context.Context,
	lib database.Library,
	entry *pendingEntry,
	isFinalAttempt bool,
	missingParentRel string,
	probe115RootNonEmpty func() error,
) ([]database.ScopedRefreshDir, bool, bool, string, error) {
	// On explicit delete, immediately check DB + probe root and wipe cleanly.
	// On refresh, retry with backoff for CD2->115 eventual consistency first.
	if entry.action != ActionDelete && !isFinalAttempt {
		return nil, true, false, "115 target folder not yet visible; retrying", nil
	}
	var (
		parentCIDs []string
		qErr       error
	)
	if entry.target.isCID {
		parentCIDs, qErr = c.resolveMissing115CIDParentCIDs(ctx, lib, entry)
		if qErr != nil {
			return nil, false, false, "", qErr
		}
	} else if rootInfo, rErr := c.cached115RootPath(ctx, lib, false); rErr == nil {
		rootName := rootInfo.rootName
		if lib.RootCID == "0" || strings.TrimSpace(rootName) == "" {
			rootName = lib.Name
		}
		parentCIDs, qErr = c.existing115ParentCIDsForPath(ctx, lib, rootName, entry.target.relPath, entry.recursive, false)
		if qErr != nil {
			return nil, false, false, "", qErr
		}
		if len(parentCIDs) == 0 && missingParentRel != "" {
			parentCIDs, qErr = c.existing115ParentCIDsForPath(ctx, lib, rootName, missingParentRel, entry.recursive, false)
			if qErr != nil {
				return nil, false, false, "", qErr
			}
		}
	}

	if len(parentCIDs) == 0 {
		if entry.action == ActionDelete {
			return nil, false, false, "", nil
		}
		return nil, true, false, "115 target folder not found after retries", nil
	}
	if entry.action != ActionDelete && len(entry.expectFiles) > 0 {
		return nil, true, false, "115 target folder not found for expected files", nil
	}
	if err := probe115RootNonEmpty(); err != nil {
		return nil, false, false, "", err
	}
	dirs := make([]database.ScopedRefreshDir, 0, len(parentCIDs))
	for _, pcid := range parentCIDs {
		dirs = append(dirs, database.ScopedRefreshDir{ParentCID: pcid, Files: nil})
	}
	return dirs, false, false, "", nil
}

func stripPathPrefix(target, root string) (string, bool) {
	if root == "" {
		return "", false
	}
	if root == "/" {
		if !strings.HasPrefix(target, "/") {
			return "", false
		}
		rel := strings.TrimPrefix(target, "/")
		if rel == "" {
			return ".", true
		}
		return rel, true
	}
	if target == root {
		return ".", true
	}
	if strings.HasPrefix(target, root+"/") {
		return strings.TrimPrefix(target, root+"/"), true
	}
	return "", false
}
