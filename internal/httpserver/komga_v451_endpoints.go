package httpserver

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/providercap"
)

const maxDeleteClientSettingsBodyBytes = 64 << 10

// querySorts extracts all non-empty repeated ?sort=... values in order.
func querySorts(r *http.Request) (string, []string) {
	if r == nil {
		return "", nil
	}
	raw := r.URL.Query()["sort"]
	if len(raw) == 0 {
		return "", nil
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if trimmed := strings.TrimSpace(item); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	if len(out) == 0 {
		return "", nil
	}
	return out[0], out
}

func libraryRequiresRemoteTrafficPrompt(library database.Library, unionLayers []database.UnionLayerProviderSummary) bool {
	caps := library.Caps()
	if !caps.IsUnion {
		return caps.RequiresRemoteTrafficPromptForKobo
	}
	if unionLayers != nil {
		for _, layer := range unionLayers {
			if providercap.Spec(layer.ProviderType).RequiresRemoteTrafficPromptForKobo {
				return true
			}
		}
		return false
	}
	for _, layer := range library.UnionLayers {
		if providercap.Spec(layer.ProviderType).RequiresRemoteTrafficPromptForKobo {
			return true
		}
	}
	return false
}

func komgaLibraryDTO(library database.Library, libMaps ...map[string]string) map[string]any {
	var libMap map[string]string
	if len(libMaps) > 0 {
		libMap = libMaps[0]
	}
	return komgaLibraryDTOWithLayers(library, libMap, nil)
}

func komgaLibraryDTOWithLayers(
	library database.Library,
	libMap map[string]string,
	unionLayers []database.UnionLayerProviderSummary,
) map[string]any {
	entry := map[string]any{
		"id":                                library.PublicID(),
		"name":                              library.Name,
		"root":                              "",
		"unavailable":                       false,
		"providerType":                      library.ProviderType,
		"requiresRemoteTrafficPrompt":       libraryRequiresRemoteTrafficPrompt(library, unionLayers),
		"webdavAccountName":                 library.WebDAVAccountName,
		"gdriveAccountName":                 library.GDriveAccountName,
		"importComicInfoBook":               false,
		"importComicInfoSeries":             false,
		"importComicInfoSeriesAppendVolume": false,
		"importComicInfoCollection":         false,
		"importComicInfoReadList":           false,
		"importEpubBook":                    false,
		"importEpubSeries":                  false,
		"importMylarSeries":                 false,
		"importLocalArtwork":                false,
		"importBarcodeIsbn":                 false,
		"scanForceModifiedTime":             false,
		"scanOnStartup":                     false,
		"scanInterval":                      "DISABLED",
		"scanCbx":                           true,
		"scanPdf":                           true,
		"scanEpub":                          true,
		"scanDirectoryExclusions":           []string{},
		"repairExtensions":                  false,
		"convertToCbz":                      false,
		"emptyTrashAfterScan":               false,
		"seriesCover":                       "FIRST",
		"hashFiles":                         false,
		"hashPages":                         false,
		"hashKoreader":                      false,
		"analyzeDimensions":                 false,
		"oneshotsDirectory": func() any {
			if library.OneShot {
				return "."
			}
			if library.OneshotsDirectory != "" {
				return library.OneshotsDirectory
			}
			return nil
		}(),
	}
	if len(library.UnionLayers) > 0 {
		entry["unionLayers"] = publicUnionLayers(library.UnionLayers, libMap)
	}
	return entry
}

func (s *Server) komgaLibraryByID(w http.ResponseWriter, r *http.Request) {
	rawID := strings.TrimSpace(chi.URLParam(r, "libraryId"))
	if rawID == "" {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Library not found.")
		return
	}
	// Resolve external 13-char TSID to internal libraries.id before UserScope checks. INVARIANT(§2.8)
	internalID, err := s.store.ResolveLibraryID(r.Context(), rawID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Library not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	if scope, ok := database.UserScopeFromContext(r.Context()); ok && !scope.AllowsLibrary(internalID) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Library not found.")
		return
	}
	library, err := s.store.LibraryBasic(r.Context(), internalID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Library not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	if !library.Enabled || library.UnionParentID != "" {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Library not found.")
		return
	}
	var unionLayers []database.UnionLayerProviderSummary
	if library.IsUnion() {
		if scope, hasScope := database.UserScopeFromContext(r.Context()); hasScope && !scope.IsAdmin {
			unionLayers, err = s.store.UnionLibraryLayerProviders(r.Context(), library.ID)
			if err != nil {
				s.writeDBError(w, r, err)
				return
			}
		}
	}
	var libMap map[string]string
	if len(library.UnionLayers) > 0 {
		libMap = s.libraryPublicIDMap(r.Context())
	}
	writeJSON(w, http.StatusOK, komgaLibraryDTOWithLayers(library, libMap, unionLayers))
}

func (s *Server) komgaBooksLatest(w http.ResponseWriter, r *http.Request) {
	page := max(0, intQuery(r, "page", 0))
	size := database.ClampBookPageSize(intQuery(r, "size", 20))
	unpaged := isUnpagedQuery(r)
	empty := queryBoolIsTrueOrInvalid(r, "deleted")
	firstSort, sorts := querySorts(r)
	if len(sorts) == 0 {
		firstSort = "createdDate,desc"
		sorts = []string{firstSort}
	}
	libIDs, err := s.resolveOptionalLibraryIDs(r.Context(), listQuery(r, "library_id"))
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	items, total, err := s.store.BooksPage(r.Context(), database.BookQuery{
		LibraryIDs: libIDs,
		Empty:      empty,
		Page:       page,
		Size:       size,
		Unpaged:    unpaged,
		Sort:       firstSort,
		Sorts:      sorts,
	})
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	out, err := s.bookDTOs(r, items)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, makePage(out, page, size, total, unpaged))
}

func (s *Server) komgaSeriesThumbnails(w http.ResponseWriter, r *http.Request) {
	if _, err := s.store.SeriesByID(r.Context(), chi.URLParam(r, "seriesID")); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Series not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, []any{})
}

func (s *Server) komgaBookThumbnails(w http.ResponseWriter, r *http.Request) {
	rawID := chi.URLParam(r, "bookID")
	if _, err := s.store.BookByID(r.Context(), rawID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			if _, vErr := s.store.VirtualChapterByID(r.Context(), rawID); vErr == nil {
				writeJSON(w, http.StatusOK, []any{})
				return
			}
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Book not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, []any{})
}

func (s *Server) komgaAgeRatings(w http.ResponseWriter, r *http.Request) {
	libIDs, err := s.resolveOptionalLibraryIDs(r.Context(), listQuery(r, "library_id"))
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	items, err := s.store.AgeRatings(r.Context(), libIDs)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	if items == nil {
		items = []string{}
	}
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) deleteKomgaClientSettings(w http.ResponseWriter, r *http.Request) {
	var keys []string
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxDeleteClientSettingsBodyBytes))
	if err := decoder.Decode(&keys); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE", "Client settings delete payload too large.")
			return
		}
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	}
	expandedKeys, err := s.expandManagedClientSettingDeleteKeys(r.Context(), keys)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	if err := s.store.DeleteClientSettings(r.Context(), expandedKeys); err != nil {
		s.writeDBError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// normalizeKomgaReleaseDate strictly normalizes release date metadata to a valid
// calendar YYYY-MM-DD string (e.g. "2020" -> "2020-01-01", "2020-05" -> "2020-05-01").
// Empty or unparseable values return nil (JSON null).
func normalizeKomgaReleaseDate(raw string) any {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if parsed, err := time.Parse(layout, s); err == nil {
			return parsed.Format("2006-01-02")
		}
	}
	if idx := strings.IndexAny(s, "Tt "); idx > 0 {
		s = strings.TrimSpace(s[:idx])
	}
	s = strings.NewReplacer("/", "-", ".", "-").Replace(s)
	parts := strings.Split(s, "-")
	if len(parts) < 1 || len(parts) > 3 {
		return nil
	}
	if len(parts[0]) != 4 {
		return nil
	}
	year, err := strconv.Atoi(parts[0])
	if err != nil || year < 1 || year > 9999 {
		return nil
	}
	month := 1
	day := 1
	if len(parts) >= 2 {
		if len(parts[1]) == 0 || len(parts[1]) > 2 {
			return nil
		}
		m, err := strconv.Atoi(parts[1])
		if err != nil || m < 1 || m > 12 {
			return nil
		}
		month = m
	}
	if len(parts) == 3 {
		if len(parts[2]) == 0 || len(parts[2]) > 2 {
			return nil
		}
		d, err := strconv.Atoi(parts[2])
		if err != nil || d < 1 || d > 31 {
			return nil
		}
		day = d
	}
	dt := time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC)
	if dt.Year() != year || int(dt.Month()) != month || dt.Day() != day {
		return nil
	}
	return dt.Format("2006-01-02")
}

func explicitKomgaRememberMe(r *http.Request) bool {
	if r == nil {
		return false
	}
	q := r.URL.Query()
	if !q.Has("remember-me") {
		return false
	}
	val := strings.TrimSpace(q.Get("remember-me"))
	return !strings.EqualFold(val, "false") && val != "0"
}

func (s *Server) basicSessionClientScopeKey(r *http.Request) string {
	if r == nil {
		return ""
	}
	ua := strings.TrimSpace(r.UserAgent())
	if devID := requestDeviceID(r); devID != "" {
		return "dev:" + devID + "\x00ua:" + ua
	}
	clientIP := ""
	if s != nil && s.trustedProxies != nil {
		clientIP = s.trustedProxies.clientIP(r)
	}
	return "ip:" + strings.TrimSpace(clientIP) + "\x00ua:" + ua
}

// issueBasicSessionToken mints or reuses (with 0 DB writes on cache hit) a per-device
// session token for an HTTP Basic authenticated principal and writes X-Auth-Token + session cookies.
func (s *Server) issueBasicSessionToken(w http.ResponseWriter, r *http.Request, principal authPrincipal, remember bool) (string, error) {
	_, password, ok := r.BasicAuth()
	if !ok {
		return "", database.ErrInvalidCredentials
	}
	scopeKey := s.basicSessionClientScopeKey(r)
	rawToken, reused, err := s.store.GetOrIssueBasicSession(
		r.Context(),
		principal.UserID,
		principal.Username,
		password,
		principal.BasicPasswordHash,
		scopeKey,
		r.UserAgent(),
		remember,
	)
	if err != nil {
		return "", err
	}
	if !reused {
		if devID := requestDeviceID(r); devID != "" {
			_ = s.store.BindSessionDeviceID(r.Context(), rawToken, principal.UserID, devID)
		}
	}
	s.setSessionCookies(w, r, rawToken, remember)
	w.Header().Set("X-Auth-Token", rawToken)
	return rawToken, nil
}
