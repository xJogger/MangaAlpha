// Upstream MangaAlpha mount export protocol: allow_downstream_mount gate,
// UserScope+can_mount, mount-chain anti-loop, and summary-only zip_indexes reads.
// INVARIANT(§1.3, §2.8, §3.4, §5.1, §5.15)

package httpserver

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/remotemount"
)

const (
	defaultMountSnapshotLimit = 500
	maxMountSnapshotLimit     = 500
	mountSQLChunkSize         = 400
)

var mountSSEKeepaliveInterval = 25 * time.Second

var mountAllowedSSEEvents = map[string]bool{
	"LibraryChanged":  true,
	"SeriesAdded":     true,
	"SeriesChanged":   true,
	"SeriesDeleted":   true,
	"BookAdded":       true,
	"BookChanged":     true,
	"BookDeleted":     true,
	"MetadataChanged": true,
}

type mountLibraryDTO struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	ProviderType    string `json:"providerType"`
	SeriesCount     int64  `json:"seriesCount"`
	BookCount       int64  `json:"bookCount"`
	CatalogRevision int64  `json:"catalogRevision"`
}

type mountLibrariesResponse struct {
	InstanceID string            `json:"instanceId"`
	Libraries  []mountLibraryDTO `json:"libraries"`
}

type mountSnapshotResponse struct {
	InstanceID       string                `json:"instanceId"`
	LibraryID        string                `json:"libraryId"`
	LibraryName      string                `json:"libraryName"`
	Cursor           string                `json:"cursor"`
	NextCursor       string                `json:"nextCursor,omitempty"`
	CatalogRevision  int64                 `json:"catalogRevision"`
	FullSnapshot     bool                  `json:"fullSnapshot"`
	CursorReset      bool                  `json:"cursorReset,omitempty"`
	Unchanged        bool                  `json:"unchanged"`
	HasMore          bool                  `json:"hasMore"`
	Series           []mountSnapshotSeries `json:"series"`
	DeletedSeriesIDs []string              `json:"deletedSeriesIds"`
}

type mountSnapshotSeries struct {
	ID            string                      `json:"id"`
	Name          string                      `json:"name"`
	RelativePath  string                      `json:"relativePath"`
	OneShot       bool                        `json:"oneShot"`
	CoverRevision string                      `json:"coverRevision"`
	UpdatedAt     string                      `json:"updatedAt"`
	Metadata      mountSnapshotSeriesMetadata `json:"metadata"`
	Books         []mountSnapshotBook         `json:"books"`
}

type mountSnapshotSeriesMetadata struct {
	Title        string            `json:"title"`
	Summary      string            `json:"summary"`
	Status       string            `json:"status"`
	Publisher    string            `json:"publisher"`
	Language     string            `json:"language"`
	AgeRating    int               `json:"ageRating"`
	IsNSFW       bool              `json:"isNsfw"`
	BgmSubjectID int64             `json:"bgmSubjectId"`
	Genres       []string          `json:"genres"`
	Tags         []string          `json:"tags"`
	Authors      []database.Author `json:"authors"`
}

type mountSnapshotBook struct {
	ID             string  `json:"id"`
	Name           string  `json:"name"`
	Title          string  `json:"title"`
	Size           int64   `json:"size"`
	SHA1           string  `json:"sha1"`
	NumberSort     float64 `json:"numberSort"`
	PageCount      int     `json:"pageCount"`
	FileCreatedAt  string  `json:"fileCreatedAt"`
	FileModifiedAt string  `json:"fileModifiedAt"`
	UpdatedAt      string  `json:"updatedAt"`
	ReadingDirHint string  `json:"readingDirHint"`
}

type mountCursorKind uint8

const (
	mountCursorEmpty mountCursorKind = iota
	mountCursorRev
	mountCursorCID
)

type parsedMountCursor struct {
	kind     mountCursorKind
	afterCID string
	rev      int64
}

type mountDataPlaneKind uint8

const (
	mountDataPlaneNone mountDataPlaneKind = iota
	mountDataPlaneSeries
	mountDataPlaneBook
)

func parseMountBookDataPlaneParts(parts []string) (mountDataPlaneKind, string) {
	if len(parts) < 3 || parts[1] == "" {
		return mountDataPlaneNone, ""
	}
	switch parts[2] {
	case "thumbnail", "manifest", "file", "unlock":
		if len(parts) == 3 {
			return mountDataPlaneBook, parts[1]
		}
	case "read-progress":
		if len(parts) == 3 || (len(parts) == 4 && parts[3] == "beacon") {
			return mountDataPlaneBook, parts[1]
		}
	case "pages":
		if len(parts) == 3 || len(parts) == 4 {
			return mountDataPlaneBook, parts[1]
		}
		if len(parts) == 5 && (parts[4] == "raw" || parts[4] == "thumbnail") {
			return mountDataPlaneBook, parts[1]
		}
	}
	return mountDataPlaneNone, ""
}

func parseMountDataPlaneTarget(urlPath string) (mountDataPlaneKind, string) {
	if adminRel, ok := strings.CutPrefix(urlPath, "/admin/api/"); ok {
		parts := strings.Split(strings.Trim(adminRel, "/"), "/")
		if len(parts) == 3 && parts[0] == "books" && parts[1] != "" && parts[2] == "unlock" {
			return mountDataPlaneBook, parts[1]
		}
		return mountDataPlaneNone, ""
	}
	rel, ok := strings.CutPrefix(urlPath, "/api/v1/")
	if !ok {
		return mountDataPlaneNone, ""
	}
	parts := strings.Split(strings.Trim(rel, "/"), "/")
	if len(parts) == 3 && parts[0] == "series" && parts[1] != "" && parts[2] == "thumbnail" {
		return mountDataPlaneSeries, parts[1]
	}
	if len(parts) >= 3 && parts[0] == "books" {
		return parseMountBookDataPlaneParts(parts)
	}
	return mountDataPlaneNone, ""
}

func (s *Server) mountChainMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawChain := strings.TrimSpace(strings.Join(r.Header.Values(HeaderMAMountChain), ","))
		if rawChain == "" {
			next.ServeHTTP(w, r)
			return
		}
		localID, err := s.store.InstanceIdentityID(r.Context())
		if err != nil {
			s.writeDBError(w, r, err)
			return
		}
		w.Header().Set(HeaderMAInstanceID, localID)
		hops, ok := s.validateRequestMountChain(w, r, localID)
		if !ok {
			return
		}
		ctx := remotemount.WithIncomingMountChain(r.Context(), strings.Join(hops, ","))
		if kind, targetID := parseMountDataPlaneTarget(r.URL.Path); kind != mountDataPlaneNone {
			scope, allowed := s.enforceMountDataPlaneAccess(w, r, ctx, kind, targetID)
			if !allowed {
				return
			}
			// Align authorized mount data-plane NSFW visibility with the mount control plane
			// (AllowNSFW + CanMountLibrary) without mutating persisted user show_nsfw settings.
			if scope.AllowNSFW && !scope.ShowNSFW {
				scope.ShowNSFW = true
				ctx = database.WithUserScope(ctx, scope)
				if principal, hasPrincipal := s.currentPrincipal(r); hasPrincipal {
					principal.ShowNSFW = true
					ctx = context.WithValue(ctx, authContextKey{}, principal)
				}
			}
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// enforceMountDataPlaneAccess enforces L1 (allow_downstream_mount) and L2 (enabled physical
// exportable library + UserScope + can_mount) fail-closed gates on every X-MA-Mount-Chain
// data-plane request while keeping /api/v1/instance-identity and GET /api/v1/series?size=1 intact.
func (s *Server) enforceMountDataPlaneAccess(
	w http.ResponseWriter,
	r *http.Request,
	ctx context.Context,
	kind mountDataPlaneKind,
	targetID string,
) (database.UserScope, bool) {
	if s == nil || s.store == nil {
		writeError(w, http.StatusForbidden, "REMOTE_MOUNT_DISABLED", "该服务器未开启允许下级挂载，请在后台管理中启用后重试。")
		return database.UserScope{}, false
	}
	allowed, err := s.store.AllowDownstreamMount(ctx)
	if err != nil {
		s.writeDBError(w, r, err)
		return database.UserScope{}, false
	}
	if !allowed {
		writeError(w, http.StatusForbidden, "REMOTE_MOUNT_DISABLED", "该服务器未开启允许下级挂载，请在后台管理中启用后重试。")
		return database.UserScope{}, false
	}
	scope, hasScope := database.UserScopeFromContext(ctx)
	if !hasScope {
		if principal, ok := s.currentPrincipal(r); ok {
			scope = principal.userScope()
			hasScope = true
		}
	}
	if !hasScope {
		writeError(w, http.StatusUnauthorized, "UNAUTHORIZED", "Authentication required.")
		return database.UserScope{}, false
	}

	var libID string
	switch kind {
	case mountDataPlaneSeries:
		internalID, err := s.store.ResolveSeriesID(ctx, targetID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				writeError(w, http.StatusNotFound, "NOT_FOUND", "Series not found.")
				return database.UserScope{}, false
			}
			s.writeDBError(w, r, err)
			return database.UserScope{}, false
		}
		if err := s.store.DB().QueryRowContext(ctx, `SELECT library_id FROM series WHERE id=?`, internalID).Scan(&libID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				writeError(w, http.StatusNotFound, "NOT_FOUND", "Series not found.")
				return database.UserScope{}, false
			}
			s.writeDBError(w, r, err)
			return database.UserScope{}, false
		}
	case mountDataPlaneBook:
		internalID, err := s.store.ResolveBookID(ctx, targetID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				writeError(w, http.StatusNotFound, "NOT_FOUND", "Book not found.")
				return database.UserScope{}, false
			}
			s.writeDBError(w, r, err)
			return database.UserScope{}, false
		}
		if err := s.store.DB().QueryRowContext(ctx, `SELECT library_id FROM books WHERE id=?`, internalID).Scan(&libID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				writeError(w, http.StatusNotFound, "NOT_FOUND", "Book not found.")
				return database.UserScope{}, false
			}
			s.writeDBError(w, r, err)
			return database.UserScope{}, false
		}
	default:
		return scope, true
	}

	lib, err := s.store.LibraryBasic(ctx, libID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Library not found.")
			return database.UserScope{}, false
		}
		s.writeDBError(w, r, err)
		return database.UserScope{}, false
	}
	if !lib.Enabled || lib.UnionParentID != "" ||
		!lib.Caps().AllowedInDownstreamMountExport ||
		!scope.AllowsLibraryWithProvider(lib.ID, lib.ProviderType) ||
		!scope.CanMountLibrary(lib.ID) {
		writeError(w, http.StatusForbidden, "MOUNT_FORBIDDEN", "Current user is not authorized to mount this library.")
		return database.UserScope{}, false
	}
	return scope, true
}

func encodeMountCIDCursor(lastCID string, rev int64) string {
	return "cid:" + base64.RawURLEncoding.EncodeToString([]byte(lastCID)) + ":rev:" + strconv.FormatInt(rev, 10)
}

func (s *Server) registerMountExportRoutes(r chi.Router) {
	r.Route("/mount", func(mr chi.Router) {
		mr.With(s.withCatalogRevisionHeader).Get("/libraries", s.mountExportLibraries)
		mr.With(s.withCatalogRevisionHeader).Get("/libraries/{libraryID}/snapshot", s.mountExportLibrarySnapshot)
		mr.Get("/libraries/{libraryID}/events", s.mountExportLibraryEvents)
	})
}

func isASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func parseMountSnapshotCursor(raw string) (parsedMountCursor, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return parsedMountCursor{kind: mountCursorEmpty}, nil
	}
	if rest, ok := strings.CutPrefix(raw, "rev:"); ok {
		if !isASCIIDigits(rest) {
			return parsedMountCursor{}, fmt.Errorf("invalid rev cursor")
		}
		rev, err := strconv.ParseInt(rest, 10, 64)
		if err != nil || rev < 0 {
			return parsedMountCursor{}, fmt.Errorf("invalid rev cursor")
		}
		return parsedMountCursor{kind: mountCursorRev, rev: rev}, nil
	}
	if rest, ok := strings.CutPrefix(raw, "cid:"); ok {
		b64CID, revStr, sepOK := strings.Cut(rest, ":rev:")
		if !sepOK || b64CID == "" || !isASCIIDigits(revStr) {
			return parsedMountCursor{}, fmt.Errorf("invalid cid cursor")
		}
		decoded, err := base64.RawURLEncoding.DecodeString(b64CID)
		if err != nil || len(decoded) == 0 || base64.RawURLEncoding.EncodeToString(decoded) != b64CID {
			return parsedMountCursor{}, fmt.Errorf("invalid cid cursor payload")
		}
		rev, err := strconv.ParseInt(revStr, 10, 64)
		if err != nil || rev < 0 {
			return parsedMountCursor{}, fmt.Errorf("invalid cid cursor revision")
		}
		return parsedMountCursor{kind: mountCursorCID, afterCID: string(decoded), rev: rev}, nil
	}
	return parsedMountCursor{}, fmt.Errorf("unsupported cursor format")
}

func (s *Server) prepareMountExportRequest(w http.ResponseWriter, r *http.Request) (string, database.UserScope, bool) {
	var scope database.UserScope
	if principal, ok := s.currentPrincipal(r); ok {
		scope = principal.userScope()
	} else if ctxScope, ok := database.UserScopeFromContext(r.Context()); ok {
		scope = ctxScope
	} else {
		writeError(w, http.StatusUnauthorized, "UNAUTHORIZED", "Authentication required.")
		return "", database.UserScope{}, false
	}

	localID, err := s.store.InstanceIdentityID(r.Context())
	if err != nil {
		s.writeDBError(w, r, err)
		return "", database.UserScope{}, false
	}
	w.Header().Set(HeaderMAInstanceID, localID)
	if _, ok := s.validateRequestMountChain(w, r, localID); !ok {
		return "", database.UserScope{}, false
	}
	allowed, err := s.store.AllowDownstreamMount(r.Context())
	if err != nil {
		s.writeDBError(w, r, err)
		return "", database.UserScope{}, false
	}
	if !allowed {
		writeError(w, http.StatusForbidden, "REMOTE_MOUNT_DISABLED", "该服务器未开启允许下级挂载，请在后台管理中启用后重试。")
		return "", database.UserScope{}, false
	}
	return localID, scope, true
}

func (s *Server) resolveMountTargetLibrary(
	w http.ResponseWriter,
	r *http.Request,
	scope database.UserScope,
	rawLibraryID string,
) (database.Library, bool) {
	rawLibraryID = strings.TrimSpace(rawLibraryID)
	if rawLibraryID == "" {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Library not found.")
		return database.Library{}, false
	}
	lib, err := s.store.LibraryBasic(r.Context(), rawLibraryID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Library not found.")
			return database.Library{}, false
		}
		s.writeDBError(w, r, err)
		return database.Library{}, false
	}
	if !lib.Enabled || lib.UnionParentID != "" || !scope.AllowsLibraryWithProvider(lib.ID, lib.ProviderType) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Library not found.")
		return database.Library{}, false
	}
	caps := lib.Caps()
	if !caps.AllowedInDownstreamMountExport {
		writeError(w, http.StatusForbidden, "MOUNT_FORBIDDEN", "Only physical libraries can be exported as mount targets.")
		return database.Library{}, false
	}
	if !scope.CanMountLibrary(lib.ID) {
		writeError(w, http.StatusForbidden, "MOUNT_FORBIDDEN", "Current user is not authorized to mount this library.")
		return database.Library{}, false
	}
	return lib, true
}

func (s *Server) mountExportLibraries(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	localID, scope, ok := s.prepareMountExportRequest(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	catalogRev, err := s.store.CatalogRevision(ctx)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	libs, err := s.store.Libraries(ctx, true)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	out := make([]mountLibraryDTO, 0, len(libs))
	for _, lib := range libs {
		caps := lib.Caps()
		if !lib.Enabled || lib.UnionParentID != "" || !caps.AllowedInDownstreamMountExport {
			continue
		}
		if !scope.AllowsLibraryWithProvider(lib.ID, lib.ProviderType) || !scope.CanMountLibrary(lib.ID) {
			continue
		}
		out = append(out, mountLibraryDTO{
			ID:              lib.PublicID(),
			Name:            lib.Name,
			ProviderType:    lib.EffectiveProvider(),
			SeriesCount:     lib.SeriesCount,
			BookCount:       lib.BookCount,
			CatalogRevision: catalogRev,
		})
	}
	writeJSON(w, http.StatusOK, mountLibrariesResponse{
		InstanceID: localID,
		Libraries:  out,
	})
}

type mountSeriesRow struct {
	series         database.Series
	updatedAtRaw   string
	thumbUpdatedAt string
	thumbSourceVer string
}

func (s *Server) mountExportLibrarySnapshot(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	localID, scope, ok := s.prepareMountExportRequest(w, r)
	if !ok {
		return
	}
	lib, ok := s.resolveMountTargetLibrary(w, r, scope, chi.URLParam(r, "libraryID"))
	if !ok {
		return
	}

	limit := defaultMountSnapshotLimit
	if rawLimit := strings.TrimSpace(r.URL.Query().Get("limit")); rawLimit != "" {
		parsed, err := strconv.Atoi(rawLimit)
		if err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_LIMIT", "limit must be an integer")
			return
		}
		if parsed <= 0 {
			limit = defaultMountSnapshotLimit
		} else if parsed > maxMountSnapshotLimit {
			limit = maxMountSnapshotLimit
		} else {
			limit = parsed
		}
	}

	cursor, err := parseMountSnapshotCursor(r.URL.Query().Get("cursor"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "MOUNT_INVALID_CURSOR", "Invalid snapshot cursor format.")
		return
	}

	ctx := r.Context()
	catalogRev, err := s.store.CatalogRevision(ctx)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}

	if cursor.kind == mountCursorRev && cursor.rev == catalogRev {
		writeJSON(w, http.StatusOK, mountSnapshotResponse{
			InstanceID:       localID,
			LibraryID:        lib.PublicID(),
			LibraryName:      lib.Name,
			Cursor:           fmt.Sprintf("rev:%d", catalogRev),
			CatalogRevision:  catalogRev,
			FullSnapshot:     false,
			Unchanged:        true,
			HasMore:          false,
			Series:           []mountSnapshotSeries{},
			DeletedSeriesIDs: []string{},
		})
		return
	}

	afterCID := ""
	cursorReset := false
	if cursor.kind == mountCursorCID {
		if cursor.rev != catalogRev {
			// Upstream catalog changed mid-pagination; reset to page 1 of the latest revision
			// so keyset scanning never misses or duplicates shifted rows.
			afterCID = ""
			cursorReset = true
		} else {
			afterCID = cursor.afterCID
		}
	}

	excludeNSFW := !scope.AllowNSFW
	pageRows, hasMore, err := s.loadMountSnapshotSeriesRows(ctx, lib.ID, excludeNSFW, afterCID, limit)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}

	outSeries, err := s.hydrateMountSnapshotSeries(ctx, lib, pageRows, excludeNSFW)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}

	resp := mountSnapshotResponse{
		InstanceID:       localID,
		LibraryID:        lib.PublicID(),
		LibraryName:      lib.Name,
		Cursor:           fmt.Sprintf("rev:%d", catalogRev),
		CatalogRevision:  catalogRev,
		FullSnapshot:     true,
		CursorReset:      cursorReset,
		Unchanged:        false,
		HasMore:          hasMore,
		Series:           outSeries,
		DeletedSeriesIDs: []string{},
	}
	if hasMore && len(pageRows) > 0 {
		resp.NextCursor = encodeMountCIDCursor(pageRows[len(pageRows)-1].series.CID, catalogRev)
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) loadMountSnapshotSeriesRows(
	ctx context.Context,
	libraryID string,
	excludeNSFW bool,
	afterCID string,
	limit int,
) ([]mountSeriesRow, bool, error) {
	const sqlFirstAll = `
SELECT s.id, s.short_id, s.library_id, s.cid, s.name, s.relative_path,
       s.one_shot, s.one_shot_override, s.books_count, s.updated_at,
       coalesce(st.updated_at, ''), coalesce(st.source_version, '')
FROM series s
LEFT JOIN series_thumbnails st ON st.series_id = s.id
WHERE s.library_id = ?
ORDER BY s.cid ASC
LIMIT ?`

	const sqlFirstSafe = `
SELECT s.id, s.short_id, s.library_id, s.cid, s.name, s.relative_path,
       s.one_shot, s.one_shot_override, s.books_count, s.updated_at,
       coalesce(st.updated_at, ''), coalesce(st.source_version, '')
FROM series s
LEFT JOIN series_thumbnails st ON st.series_id = s.id
WHERE s.library_id = ?
  AND NOT EXISTS (SELECT 1 FROM series_metadata sm_nsfw WHERE sm_nsfw.series_id = s.id AND sm_nsfw.is_nsfw = 1)
ORDER BY s.cid ASC
LIMIT ?`

	const sqlAfterAll = `
SELECT s.id, s.short_id, s.library_id, s.cid, s.name, s.relative_path,
       s.one_shot, s.one_shot_override, s.books_count, s.updated_at,
       coalesce(st.updated_at, ''), coalesce(st.source_version, '')
FROM series s
LEFT JOIN series_thumbnails st ON st.series_id = s.id
WHERE s.library_id = ?
  AND s.cid > ?
ORDER BY s.cid ASC
LIMIT ?`

	const sqlAfterSafe = `
SELECT s.id, s.short_id, s.library_id, s.cid, s.name, s.relative_path,
       s.one_shot, s.one_shot_override, s.books_count, s.updated_at,
       coalesce(st.updated_at, ''), coalesce(st.source_version, '')
FROM series s
LEFT JOIN series_thumbnails st ON st.series_id = s.id
WHERE s.library_id = ?
  AND s.cid > ?
  AND NOT EXISTS (SELECT 1 FROM series_metadata sm_nsfw WHERE sm_nsfw.series_id = s.id AND sm_nsfw.is_nsfw = 1)
ORDER BY s.cid ASC
LIMIT ?`

	var (
		rows *sql.Rows
		err  error
	)
	if afterCID == "" {
		query := sqlFirstAll
		if excludeNSFW {
			query = sqlFirstSafe
		}
		rows, err = s.store.DB().QueryContext(ctx, query, libraryID, limit+1)
	} else {
		query := sqlAfterAll
		if excludeNSFW {
			query = sqlAfterSafe
		}
		rows, err = s.store.DB().QueryContext(ctx, query, libraryID, afterCID, limit+1)
	}
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()

	items := make([]mountSeriesRow, 0, min(limit, 64))
	for rows.Next() {
		var (
			row         mountSeriesRow
			oneShotInt  int
			overrideInt int
		)
		if err := rows.Scan(
			&row.series.ID, &row.series.ShortID, &row.series.LibraryID, &row.series.CID,
			&row.series.Name, &row.series.RelativePath, &oneShotInt, &overrideInt,
			&row.series.BooksCount, &row.updatedAtRaw,
			&row.thumbUpdatedAt, &row.thumbSourceVer,
		); err != nil {
			return nil, false, err
		}
		row.series.OneShot = oneShotInt != 0
		row.series.OneShotOverride = overrideInt != 0
		items = append(items, row)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}

	hasMore := false
	if len(items) > limit {
		hasMore = true
		items = items[:limit]
	}
	return items, hasMore, nil
}

func (s *Server) hydrateMountSnapshotSeries(
	ctx context.Context,
	lib database.Library,
	rows []mountSeriesRow,
	excludeNSFW bool,
) ([]mountSnapshotSeries, error) {
	if len(rows) == 0 {
		return []mountSnapshotSeries{}, nil
	}

	seriesModels := make([]database.Series, len(rows))
	seriesIDs := make([]string, len(rows))
	for i := range rows {
		seriesModels[i] = rows[i].series
		seriesIDs[i] = rows[i].series.ID
	}

	metaMap, err := s.store.SeriesMetadatas(ctx, seriesModels)
	if err != nil {
		return nil, err
	}
	genresBySeries, err := s.loadMountSeriesStringTable(ctx,
		`SELECT series_id, genre FROM series_genres WHERE series_id IN (?...) ORDER BY series_id ASC, genre ASC`,
		seriesIDs)
	if err != nil {
		return nil, err
	}
	tagsBySeries, err := s.loadMountSeriesStringTable(ctx,
		`SELECT series_id, tag FROM series_tags WHERE series_id IN (?...) ORDER BY series_id ASC, tag ASC`,
		seriesIDs)
	if err != nil {
		return nil, err
	}
	authorsBySeries, err := s.loadMountSeriesAuthors(ctx, seriesIDs)
	if err != nil {
		return nil, err
	}
	booksBySeries, err := s.loadMountSnapshotBooks(ctx, seriesIDs, excludeNSFW)
	if err != nil {
		return nil, err
	}
	effCoverPolicy, _ := s.store.EffectiveLibraryCoverPolicy(ctx, lib.ID)

	out := make([]mountSnapshotSeries, 0, len(rows))
	for _, row := range rows {
		sid := row.series.ID
		meta := metaMap[sid]

		title := strings.TrimSpace(meta.Title)
		if title == "" {
			title = row.series.Name
		}
		status := strings.TrimSpace(meta.Status)
		if status == "" {
			status = "ONGOING"
		}
		ageRating := 0
		if meta.AgeRating != nil {
			ageRating = *meta.AgeRating
		}
		var bgmSubjectID int64
		if meta.BgmSubjectID != nil && *meta.BgmSubjectID > 0 {
			bgmSubjectID = *meta.BgmSubjectID
		}

		genres := mergeUniqueStrings(meta.Genres, genresBySeries[sid])
		tags := mergeUniqueStrings(meta.Tags, tagsBySeries[sid])
		authors := mergeUniqueAuthors(meta.Authors, authorsBySeries[sid])
		books := booksBySeries[sid]
		if books == nil {
			books = []mountSnapshotBook{}
		}

		out = append(out, mountSnapshotSeries{
			ID:            row.series.PublicID(),
			Name:          row.series.Name,
			RelativePath:  row.series.RelativePath,
			OneShot:       row.series.EffectiveOneShot(),
			CoverRevision: buildMountCoverRevision(effCoverPolicy, row.thumbUpdatedAt, row.thumbSourceVer, meta),
			UpdatedAt:     row.updatedAtRaw,
			Metadata: mountSnapshotSeriesMetadata{
				Title:        title,
				Summary:      meta.Summary,
				Status:       status,
				Publisher:    meta.Publisher,
				Language:     meta.Language,
				AgeRating:    ageRating,
				IsNSFW:       meta.IsNSFW,
				BgmSubjectID: bgmSubjectID,
				Genres:       genres,
				Tags:         tags,
				Authors:      authors,
			},
			Books: books,
		})
	}
	return out, nil
}

func chunkMountIDs(ids []string, size int) [][]string {
	if len(ids) == 0 || size <= 0 {
		return nil
	}
	chunks := make([][]string, 0, (len(ids)+size-1)/size)
	for start := 0; start < len(ids); start += size {
		end := min(start+size, len(ids))
		chunks = append(chunks, ids[start:end])
	}
	return chunks
}

func (s *Server) loadMountSeriesStringTable(
	ctx context.Context,
	queryTemplate string,
	seriesIDs []string,
) (map[string][]string, error) {
	out := make(map[string][]string, len(seriesIDs))
	for _, chunk := range chunkMountIDs(seriesIDs, mountSQLChunkSize) {
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		if err := func() error {
			rows, err := s.store.DB().QueryContext(ctx, database.ExpandInPlaceholders(queryTemplate, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var sid, val string
				if err := rows.Scan(&sid, &val); err != nil {
					return err
				}
				if trimmed := strings.TrimSpace(val); trimmed != "" {
					out[sid] = append(out[sid], trimmed)
				}
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *Server) loadMountSeriesAuthors(ctx context.Context, seriesIDs []string) (map[string][]database.Author, error) {
	const tmpl = `SELECT series_id, name, role FROM series_authors WHERE series_id IN (?...) ORDER BY series_id ASC, name ASC, role ASC`
	out := make(map[string][]database.Author, len(seriesIDs))
	for _, chunk := range chunkMountIDs(seriesIDs, mountSQLChunkSize) {
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		if err := func() error {
			rows, err := s.store.DB().QueryContext(ctx, database.ExpandInPlaceholders(tmpl, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var sid string
				var a database.Author
				if err := rows.Scan(&sid, &a.Name, &a.Role); err != nil {
					return err
				}
				a.Name = strings.TrimSpace(a.Name)
				a.Role = strings.TrimSpace(a.Role)
				if a.Name != "" {
					out[sid] = append(out[sid], a)
				}
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *Server) loadMountSnapshotBooks(
	ctx context.Context,
	seriesIDs []string,
	excludeNSFW bool,
) (map[string][]mountSnapshotBook, error) {
	const sqlAll = `
SELECT b.id, b.short_id, b.series_id, b.name,
       coalesce(bm.title, ''),
       b.size, b.sha1, b.effective_number_sort,
       coalesce(z.page_count, 0),
       coalesce(b.file_created_at, ''),
       coalesce(b.file_modified_at, ''),
       b.updated_at,
       b.reading_dir_hint
FROM books b
LEFT JOIN book_metadata bm ON bm.book_id = b.id
LEFT JOIN zip_indexes z INDEXED BY idx_zip_indexes_summary ON z.book_id = b.id
WHERE b.series_id IN (?...)
ORDER BY b.series_id ASC, b.effective_number_sort ASC, b.name COLLATE NOCASE ASC, b.id ASC`

	const sqlSafe = `
SELECT b.id, b.short_id, b.series_id, b.name,
       coalesce(bm.title, ''),
       b.size, b.sha1, b.effective_number_sort,
       coalesce(z.page_count, 0),
       coalesce(b.file_created_at, ''),
       coalesce(b.file_modified_at, ''),
       b.updated_at,
       b.reading_dir_hint
FROM books b
LEFT JOIN book_metadata bm ON bm.book_id = b.id
LEFT JOIN zip_indexes z INDEXED BY idx_zip_indexes_summary ON z.book_id = b.id
WHERE b.series_id IN (?...)
  AND coalesce(bm.bgm_is_nsfw, 0) = 0
ORDER BY b.series_id ASC, b.effective_number_sort ASC, b.name COLLATE NOCASE ASC, b.id ASC`

	tmpl := sqlAll
	if excludeNSFW {
		tmpl = sqlSafe
	}

	out := make(map[string][]mountSnapshotBook, len(seriesIDs))
	for _, chunk := range chunkMountIDs(seriesIDs, mountSQLChunkSize) {
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		if err := func() error {
			rows, err := s.store.DB().QueryContext(ctx, database.ExpandInPlaceholders(tmpl, len(chunk)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var (
					id, shortID, seriesID, metaTitle string
					item                             mountSnapshotBook
				)
				if err := rows.Scan(
					&id, &shortID, &seriesID, &item.Name,
					&metaTitle,
					&item.Size, &item.SHA1, &item.NumberSort,
					&item.PageCount,
					&item.FileCreatedAt,
					&item.FileModifiedAt,
					&item.UpdatedAt,
					&item.ReadingDirHint,
				); err != nil {
					return err
				}
				if shortID != "" {
					item.ID = shortID
				} else {
					item.ID = id
				}
				item.Title = strings.TrimSpace(metaTitle)
				if item.Title == "" {
					item.Title = database.StripArchiveExt(item.Name)
				}
				out[seriesID] = append(out[seriesID], item)
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func mergeUniqueStrings(primary, extra []string) []string {
	out := make([]string, 0, len(primary)+len(extra))
	seen := make(map[string]struct{}, len(primary)+len(extra))
	for _, list := range [][]string{primary, extra} {
		for _, item := range list {
			v := strings.TrimSpace(item)
			if v == "" {
				continue
			}
			if _, ok := seen[v]; ok {
				continue
			}
			seen[v] = struct{}{}
			out = append(out, v)
		}
	}
	return out
}

func mergeUniqueAuthors(primary, extra []database.Author) []database.Author {
	out := make([]database.Author, 0, len(primary)+len(extra))
	type authorKey struct{ name, role string }
	seen := make(map[authorKey]struct{}, len(primary)+len(extra))
	for _, list := range [][]database.Author{primary, extra} {
		for _, a := range list {
			name := strings.TrimSpace(a.Name)
			role := strings.TrimSpace(a.Role)
			if name == "" {
				continue
			}
			key := authorKey{name: name, role: role}
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, database.Author{Name: name, Role: role})
		}
	}
	return out
}

func buildMountCoverRevision(coverPolicy, thumbUpdatedAt, thumbSourceVer string, meta database.SeriesMetadata) string {
	h := sha256.New()
	for _, part := range []string{
		coverPolicy,
		meta.CoverSource,
		meta.BgmCoverURL,
		meta.BgmCoverPath,
		meta.ExtCoverURL,
		meta.ExtCoverPath,
		thumbUpdatedAt,
		thumbSourceVer,
	} {
		_, _ = io.WriteString(h, part)
		_, _ = io.WriteString(h, "|")
	}
	sum := h.Sum(nil)
	return hex.EncodeToString(sum[:8])
}

func (s *Server) revalidateMountStreamAccess(ctx context.Context, userID, libraryID string) (database.Library, database.UserScope, bool) {
	if s == nil || s.store == nil || strings.TrimSpace(userID) == "" || strings.TrimSpace(libraryID) == "" {
		return database.Library{}, database.UserScope{}, false
	}
	allowed, err := s.store.AllowDownstreamMount(ctx)
	if err != nil || !allowed {
		return database.Library{}, database.UserScope{}, false
	}
	lib, err := s.store.LibraryBasic(ctx, libraryID)
	if err != nil || !lib.Enabled || lib.UnionParentID != "" || !lib.Caps().AllowedInDownstreamMountExport {
		return database.Library{}, database.UserScope{}, false
	}
	u, err := s.store.UserByID(ctx, userID)
	if err != nil || !u.Enabled {
		return database.Library{}, database.UserScope{}, false
	}
	scope := u.Scope()
	if !scope.AllowsLibraryWithProvider(lib.ID, lib.ProviderType) || !scope.CanMountLibrary(lib.ID) {
		return database.Library{}, database.UserScope{}, false
	}
	return lib, scope, true
}

func (s *Server) mountExportLibraryEvents(w http.ResponseWriter, r *http.Request) {
	localID, scope, ok := s.prepareMountExportRequest(w, r)
	if !ok {
		return
	}
	lib, ok := s.resolveMountTargetLibrary(w, r, scope, chi.URLParam(r, "libraryID"))
	if !ok {
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "SSE_UNSUPPORTED", "Streaming is not supported by this response writer.")
		return
	}
	userID := scope.UserID
	if strings.TrimSpace(userID) == "" {
		userID = database.UserIDFromContext(r.Context())
	}
	lastSentCatalogRev, _ := s.store.CatalogRevision(r.Context())

	// Subscribe before writing the initial SSE prelude so immediately published events are never lost.
	rawLastID, hasLastID := extractRawLastEventID(r)
	ch, unsubscribe, replay, ok := s.sse.subscribeWithReplay(userID, sseChannelMount, lib.ID, rawLastID, hasLastID)
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "SSE_CAPACITY_EXCEEDED", "Event streams are unavailable or at capacity.")
		return
	}
	defer unsubscribe()

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "private, no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.Header().Set(HeaderMAInstanceID, localID)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(": connected\n\n"))
	flusher.Flush()

	interval := mountSSEKeepaliveInterval
	if interval <= 0 {
		interval = 25 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	var lastDeliveredSeq uint64
	sendEvent := func(evt sseEvent) (wrote bool, alive bool) {
		freshLib, freshScope, stillAllowed := s.revalidateMountStreamAccess(r.Context(), userID, lib.ID)
		if !stillAllowed {
			return false, false
		}
		lib = freshLib
		data, rev, matched := s.filterAndEnrichMountEvent(r.Context(), freshLib, freshScope, evt)
		if !matched {
			return false, true
		}
		if rev > lastSentCatalogRev {
			lastSentCatalogRev = rev
		}
		if err := writeSSEFrame(w, sseEvent{ID: evt.ID, RawID: evt.RawID, Event: evt.Event, Data: data}); err != nil {
			return false, false
		}
		flusher.Flush()
		if evt.ID > lastDeliveredSeq {
			lastDeliveredSeq = evt.ID
		}
		return true, true
	}

	switch replay.decision {
	case sseReplayResyncWindow, sseReplayResyncReset, sseReplayResyncInvalid:
		if err := writeSSEResync(w, replay.decision, replay.bootEpoch, replay.currentSeq); err != nil {
			return
		}
		flusher.Flush()
		lastDeliveredSeq = replay.currentSeq
	case sseReplayEvents:
		sub := sseSubscriber{userID: normalizeSSEUserID(userID), kind: sseChannelMount, libraryID: lib.ID}
		var authCache sseReplayAuthCache
		for _, rec := range replay.events {
			if r.Context().Err() != nil {
				return
			}
			if !s.allowReplayedSSEEvent(r.Context(), sub, rec.meta, &authCache) {
				continue
			}
			if _, alive := sendEvent(rec.mountEvt); !alive {
				return
			}
		}
		if replay.currentSeq > lastDeliveredSeq {
			lastDeliveredSeq = replay.currentSeq
		}
	}

	for {
		select {
		case <-r.Context().Done():
			return
		case evt, open := <-ch:
			if !open {
				return
			}
			if evt.ID > 0 && evt.ID <= lastDeliveredSeq {
				continue
			}
			if _, alive := sendEvent(evt); !alive {
				return
			}
		case <-ticker.C:
			freshLib, _, stillAllowed := s.revalidateMountStreamAccess(r.Context(), userID, lib.ID)
			if !stillAllowed {
				return
			}
			lib = freshLib
			// Drain any already-queued live event first so specific events advance
			// lastSentCatalogRev before the keepalive catalog-revision fallback runs.
			select {
			case evt, open := <-ch:
				if !open {
					return
				}
				if evt.ID > 0 && evt.ID <= lastDeliveredSeq {
					continue
				}
				wrote, alive := sendEvent(evt)
				if !alive {
					return
				}
				if wrote {
					continue
				}
			default:
			}
			if curRev, err := s.store.CatalogRevision(r.Context()); err == nil && curRev > lastSentCatalogRev {
				lastSentCatalogRev = curRev
				if payload, mErr := json.Marshal(map[string]any{
					"libraryId":       lib.PublicID(),
					"catalogRevision": curRev,
				}); mErr == nil {
					if _, err := fmt.Fprintf(w, "event: LibraryChanged\ndata: %s\n\n", payload); err != nil {
						return
					}
					flusher.Flush()
					continue
				}
			}
			if _, err := w.Write([]byte(": keepalive\n\n")); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func (s *Server) filterAndEnrichMountEvent(
	ctx context.Context,
	targetLib database.Library,
	scope database.UserScope,
	evt sseEvent,
) (string, int64, bool) {
	if !mountAllowedSSEEvents[evt.Event] {
		return "", 0, false
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(evt.Data), &payload); err != nil || payload == nil {
		return "", 0, false
	}

	rawLibID, _ := payload["libraryId"].(string)
	rawLibID = strings.TrimSpace(rawLibID)
	rawSeriesID, _ := payload["seriesId"].(string)
	rawSeriesID = strings.TrimSpace(rawSeriesID)
	rawBookID, _ := payload["bookId"].(string)
	rawBookID = strings.TrimSpace(rawBookID)

	if evt.Event == "LibraryChanged" {
		if rawLibID == "" || (rawLibID != targetLib.ID && (targetLib.ShortID == "" || rawLibID != targetLib.ShortID)) {
			return "", 0, false
		}
	} else if rawLibID != "" {
		if rawLibID != targetLib.ID && (targetLib.ShortID == "" || rawLibID != targetLib.ShortID) {
			return "", 0, false
		}
	} else if !s.mountEventMatchesLibraryFallback(ctx, targetLib.ID, rawSeriesID, rawBookID) {
		return "", 0, false
	}

	if !scope.AllowNSFW && s.mountEventIsNSFW(ctx, evt.Event, payload, rawSeriesID, rawBookID) {
		return "", 0, false
	}

	out := make(map[string]any, len(payload)+2)
	for k, v := range payload {
		out[k] = v
	}
	out["libraryId"] = targetLib.PublicID()
	rev, _ := extractPositiveCatalogRevision(out["catalogRevision"])
	if rev <= 0 || evt.Event == "LibraryChanged" {
		if curRev, err := s.store.CatalogRevision(ctx); err == nil && curRev >= rev {
			out["catalogRevision"] = curRev
			rev = curRev
		}
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return "", 0, false
	}
	return string(encoded), rev, true
}

func extractPositiveCatalogRevision(raw any) (int64, bool) {
	switch v := raw.(type) {
	case float64:
		if v > 0 {
			return int64(v), true
		}
	case int64:
		if v > 0 {
			return v, true
		}
	case int:
		if v > 0 {
			return int64(v), true
		}
	}
	return 0, false
}

func (s *Server) mountEventMatchesLibraryFallback(ctx context.Context, targetLibID, rawSeriesID, rawBookID string) bool {
	if rawSeriesID != "" {
		resolved, err := s.store.ResolveSeriesID(ctx, rawSeriesID)
		if err != nil {
			return false
		}
		var libID string
		if err := s.store.DB().QueryRowContext(ctx, `SELECT library_id FROM series WHERE id=?`, resolved).Scan(&libID); err == nil {
			return libID == targetLibID
		}
		return false
	}
	if rawBookID != "" {
		resolved, err := s.store.ResolveBookID(ctx, rawBookID)
		if err != nil {
			return false
		}
		var libID string
		if err := s.store.DB().QueryRowContext(ctx, `SELECT library_id FROM books WHERE id=?`, resolved).Scan(&libID); err == nil {
			return libID == targetLibID
		}
		return false
	}
	return false
}

func (s *Server) mountEventIsNSFW(
	ctx context.Context,
	eventType string,
	payload map[string]any,
	rawSeriesID, rawBookID string,
) bool {
	if flag, ok := payload["isNsfw"].(bool); ok && flag {
		return true
	}
	if eventType == "SeriesDeleted" || eventType == "BookDeleted" {
		return false
	}
	if rawSeriesID != "" {
		if resolved, err := s.store.ResolveSeriesID(ctx, rawSeriesID); err == nil {
			var nsfw int
			if err := s.store.DB().QueryRowContext(ctx, `SELECT is_nsfw FROM series_metadata WHERE series_id=?`, resolved).Scan(&nsfw); err == nil && nsfw != 0 {
				return true
			}
		}
	}
	if rawBookID != "" {
		if resolved, err := s.store.ResolveBookID(ctx, rawBookID); err == nil {
			var seriesNSFW, bookNSFW int
			err := s.store.DB().QueryRowContext(ctx, `
SELECT coalesce(sm.is_nsfw, 0), coalesce(bm.bgm_is_nsfw, 0)
FROM books b
LEFT JOIN series_metadata sm ON sm.series_id = b.series_id
LEFT JOIN book_metadata bm ON bm.book_id = b.id
WHERE b.id = ?`, resolved).Scan(&seriesNSFW, &bookNSFW)
			if err == nil && (seriesNSFW != 0 || bookNSFW != 0) {
				return true
			}
		}
	}
	return false
}

// allowCatalogSSEEvent enforces channel-isolated SSE visibility:
//   - komga channel (/sse/v1/events): enforces UI EffectiveShowNSFW() for NSFW events.
//   - mount channel (/api/v1/mount/.../events): enforces target library match, CanMountLibrary,
//     and AllowNSFW (decoupled from upstream personal UI ShowNSFW).
func (s *Server) allowCatalogSSEEvent(ctx context.Context, sub sseSubscriber, libraryID, providerType string, isNSFW bool) bool {
	if s == nil || s.store == nil || strings.TrimSpace(libraryID) == "" {
		return false
	}
	u, err := s.store.UserByID(ctx, sub.userID)
	if err != nil || !u.Enabled {
		return false
	}
	return s.allowSSECatalogEventForUser(ctx, sub, u, libraryID, providerType, isNSFW, nil)
}

func (s *Server) publishMetadataChangedEvent(ctx context.Context, libraryID, seriesID, bookID string, isNSFW bool) {
	if s == nil || s.sse == nil || s.store == nil || strings.TrimSpace(libraryID) == "" {
		return
	}
	enabled, libProvider, isUnionMember, found, err := s.store.LibrarySSEAccessInfo(ctx, libraryID)
	if err != nil || !found || !enabled || isUnionMember {
		return
	}
	rev, _ := s.store.CatalogRevision(ctx)
	payload := map[string]any{
		"libraryId":       s.publicLibraryID(ctx, libraryID),
		"catalogRevision": rev,
	}
	if seriesID != "" {
		payload["seriesId"] = s.publicSeriesID(ctx, seriesID)
	}
	if bookID != "" {
		payload["bookId"] = bookID
	}
	if isNSFW {
		payload["isNsfw"] = true
	}
	s.publishCatalogSSEEvent(ctx, "MetadataChanged", payload, libraryID, libProvider, isNSFW)
}
