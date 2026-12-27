package httpserver

// INVARIANT(§2.8, §5.14)

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
)

const (
	maxClientSettingKeyLength         = 256
	maxIncomingManagedSeriesKeyLength = 4096
	maxClientSettingValueLength       = 8192
	androidReaderGlobalKey            = "android.reader.global"
	androidReaderEinkGlobalKey        = "android.reader.eink.global"
	koreaderReaderGlobalKey           = "koreader.reader.global"
	koreaderDeviceKeyPrefix           = "koreader.device."
)

var (
	androidReaderSeriesKey             = regexp.MustCompile(`^android\.reader\.(?:eink\.)?series\.[a-zA-Z0-9_-]+$`)
	koreaderReaderSeriesKey            = regexp.MustCompile(`^koreader\.reader\.series\.[a-zA-Z0-9_-]+$`)
	koreaderDeviceKey                  = regexp.MustCompile(`^koreader\.device\.[a-zA-Z0-9._-]+$`)
	managedSeriesClientSettingPrefixes = []string{
		"android.reader.eink.series.",
		"android.reader.series.",
		"koreader.reader.series.",
		"webui.reader.series.",
	}
)

func splitManagedSeriesClientSettingKey(key string) (prefix, seriesID string, ok bool) {
	for _, p := range managedSeriesClientSettingPrefixes {
		if strings.HasPrefix(key, p) {
			return p, strings.TrimPrefix(key, p), true
		}
	}
	return "", "", false
}

func isAndroidReaderSetting(key string) bool {
	return key == androidReaderGlobalKey || key == androidReaderEinkGlobalKey || androidReaderSeriesKey.MatchString(key)
}

func isKOReaderDeviceSetting(key string) bool {
	if !koreaderDeviceKey.MatchString(key) {
		return false
	}
	suffix := strings.TrimPrefix(key, koreaderDeviceKeyPrefix)
	return suffix != "" && !strings.Contains(key, "..")
}

func isKOReaderSetting(key string) bool {
	return key == koreaderReaderGlobalKey || koreaderReaderSeriesKey.MatchString(key) || isKOReaderDeviceSetting(key)
}

func isPrivateJSONReaderSetting(key string) bool {
	return isAndroidReaderSetting(key) || isKOReaderSetting(key)
}

var koreaderForbiddenLocalOnlyFields = map[string]struct{}{
	"api_key":        {},
	"proxy_mode":     {},
	"proxy_url":      {},
	"proxy_username": {},
	"proxy_password": {},
	"insecure_tls":   {},
}

func normalizeKOReaderFieldKey(key string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(key)), "-", "_")
}

func isForbiddenKOReaderField(key string) bool {
	_, forbidden := koreaderForbiddenLocalOnlyFields[normalizeKOReaderFieldKey(key)]
	return forbidden
}

// findForbiddenKOReaderFieldJSON recursively scans a JSON payload (including nested
// objects and objects inside arrays) and returns the first forbidden local-only
// KOReader credential field key found (contract v1.2 §2.1).
func findForbiddenKOReaderFieldJSON(raw []byte) (string, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	type frame struct {
		isObj     bool
		expectKey bool
	}
	var stack []frame
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		switch v := tok.(type) {
		case json.Delim:
			switch v {
			case '{':
				if n := len(stack); n > 0 && stack[n-1].isObj {
					stack[n-1].expectKey = true
				}
				stack = append(stack, frame{isObj: true, expectKey: true})
			case '[':
				if n := len(stack); n > 0 && stack[n-1].isObj {
					stack[n-1].expectKey = true
				}
				stack = append(stack, frame{isObj: false})
			case '}', ']':
				if len(stack) > 0 {
					stack = stack[:len(stack)-1]
				}
			}
		case string:
			if n := len(stack); n > 0 && stack[n-1].isObj && stack[n-1].expectKey {
				if isForbiddenKOReaderField(v) {
					return v, nil
				}
				stack[n-1].expectKey = false
			} else if n := len(stack); n > 0 && stack[n-1].isObj {
				stack[n-1].expectKey = true
			}
		default:
			if n := len(stack); n > 0 && stack[n-1].isObj {
				stack[n-1].expectKey = true
			}
		}
	}
}

// webUIClientSettingRanges keeps the built-in web UI's display preferences
// inside sane bounds; arbitrary webui.* keys remain free-form for the reader.
var webUIClientSettingRanges = map[string]struct {
	min, max  int
	allowZero bool
}{
	"webui.shelf.pageSize":    {min: 12, max: 120},
	"webui.home.continueSize": {min: 4, max: 24, allowZero: true},
	"webui.home.updatedSize":  {min: 4, max: 36, allowZero: true},
	"webui.home.addedSize":    {min: 4, max: 36, allowZero: true},
}

// webUIClientSettingEnums validates enumerated web UI settings stored as plain
// strings in client_settings (including "0"/"1" toggles and view modes).
var webUIClientSettingEnums = map[string]map[string]struct{}{
	"webui.shelf.infiniteScroll": {"0": {}, "1": {}},
	"webui.shelf.expandAdvanced": {"0": {}, "1": {}},
	"webui.series.booksView":     {"list": {}, "cover": {}},
	"webui.ui.coverFit":          {"cover": {}, "contain": {}},
}

type komgaSearchFilters struct {
	Search        string
	LibraryIDs    []string
	CollectionIDs []string
	ReadListIDs   []string
	SeriesID      string
	ReadStatuses  []string
	Statuses      []string
	Genres        []string
	Tags          []string
	Publishers    []string
	Authors       []string
	Languages     []string
	OneShot       *bool
	Filter        *database.FilterNode
	Empty         bool
}

type komgaSearchRequest struct {
	Condition      json.RawMessage `json:"condition"`
	FullTextSearch *string         `json:"fullTextSearch"`
}

func wantsKomgaSessionToken(r *http.Request) (wants bool, remember bool) {
	if r == nil {
		return false, false
	}
	_, hasAuthTokenHdr := r.Header["X-Auth-Token"]
	q := r.URL.Query()
	if q.Has("remember-me") {
		val := strings.TrimSpace(q.Get("remember-me"))
		remember = !strings.EqualFold(val, "false") && val != "0"
	}
	return hasAuthTokenHdr || remember, remember
}

func (s *Server) komgaMe(w http.ResponseWriter, r *http.Request) {
	userID := database.PrimaryAdminUserID
	email := "local@fake-komga-115"
	roles := []string{"USER", "ADMIN", "FILE_DOWNLOAD", "PAGE_STREAMING"}
	sharedAll := true
	sharedLibs := []string{}
	if principal, ok := s.currentPrincipal(r); ok && principal.Username != "" {
		userID = principal.UserID
		email = principal.Username
		if !principal.IsAdmin {
			roles = []string{"USER", "FILE_DOWNLOAD", "PAGE_STREAMING"}
		}
		sharedAll = principal.AllLibraries
		if !sharedAll && len(principal.AllowedLibraryIDs) > 0 {
			if pubs, err := s.store.PublicLibraryIDs(r.Context(), principal.AllowedLibraryIDs); err == nil && pubs != nil {
				sharedLibs = pubs
			} else {
				sharedLibs = append([]string(nil), principal.AllowedLibraryIDs...)
			}
		}
		switch {
		case principal.Method == "basic":
			if _, err := s.issueBasicSessionToken(w, r, principal, explicitKomgaRememberMe(r)); err != nil {
				if errors.Is(err, database.ErrInvalidCredentials) {
					writeError(w, http.StatusUnauthorized, "UNAUTHORIZED", "Authentication is no longer valid.")
					return
				}
				s.writeDBError(w, r, err)
				return
			}
		case principal.Method == "session" && principal.RawSession != "":
			if wantsSession, _ := wantsKomgaSessionToken(r); wantsSession {
				// Echo active session token without creating duplicate auth_sessions rows.
				w.Header().Set("X-Auth-Token", principal.RawSession)
			}
		}
	} else if admin, has, err := s.store.Admin(r.Context()); err == nil && has && admin.Username != "" {
		email = admin.Username
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id":                 userID,
		"email":              email,
		"roles":              roles,
		"sharedAllLibraries": sharedAll,
		"sharedLibrariesIds": sharedLibs,
		"labelsAllow":        []string{},
		"labelsExclude":      []string{},
		"ageRestriction":     nil,
	})
}

func (s *Server) komgaGlobalClientSettings(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{})
}

func (s *Server) komgaClientSettings(w http.ResponseWriter, r *http.Request) {
	settings, err := s.store.ClientSettings(r.Context())
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	out := make(map[string]map[string]any, len(settings))
	for key, item := range settings {
		out[key] = map[string]any{
			"value":                item.Value,
			"allowUnauthenticated": item.AllowUnauthenticated && !isPrivateJSONReaderSetting(key),
		}
	}
	writeJSON(w, http.StatusOK, out)
}

type clientSettingPatch struct {
	Value                json.RawMessage            `json:"value"`
	AllowUnauthenticated bool                       `json:"allowUnauthenticated"`
	Changes              map[string]json.RawMessage `json:"changes"`
}

// resolveManagedClientSettingKey canonicalizes the 3 managed per-series
// client_settings prefixes to `<prefix><13-char TSID>` (length <= 51) and
// returns any distinct legacy key variants to merge/clean atomically.
func (s *Server) resolveManagedClientSettingKey(ctx context.Context, rawKey string) (canonKey string, legacyKeys []string, err error) {
	canonKey = rawKey
	if rawKey != strings.TrimSpace(rawKey) || len(rawKey) > maxIncomingManagedSeriesKeyLength {
		return rawKey, nil, nil
	}
	prefix, rawSID, ok := splitManagedSeriesClientSettingKey(rawKey)
	if !ok || rawSID == "" || s == nil || s.store == nil {
		return rawKey, nil, nil
	}
	if strings.HasPrefix(prefix, "android.") && !isAndroidReaderSetting(rawKey) {
		return rawKey, nil, nil
	}
	if strings.HasPrefix(prefix, "koreader.") && !koreaderReaderSeriesKey.MatchString(rawKey) {
		return rawKey, nil, nil
	}
	pubSID, err := s.store.CanonicalPublicSeriesID(ctx, rawSID)
	if err != nil {
		return "", nil, err
	}
	if pubSID != "" {
		canonKey = prefix + pubSID
	}
	addLegacy := func(candidate string) {
		if candidate == "" || candidate == canonKey {
			return
		}
		for _, existing := range legacyKeys {
			if existing == candidate {
				return
			}
		}
		legacyKeys = append(legacyKeys, candidate)
	}
	addLegacy(rawKey)
	if internalID, rErr := s.store.ResolveSeriesID(ctx, rawSID); rErr == nil && internalID != "" {
		addLegacy(prefix + internalID)
	} else if rErr != nil && !errors.Is(rErr, sql.ErrNoRows) {
		return "", nil, rErr
	}
	return canonKey, legacyKeys, nil
}

func (s *Server) expandManagedClientSettingDeleteKeys(ctx context.Context, keys []string) ([]string, error) {
	if len(keys) == 0 {
		return keys, nil
	}
	out := make([]string, 0, len(keys)*2)
	seen := make(map[string]struct{}, len(keys)*2)
	add := func(k string) {
		if k == "" {
			return
		}
		if _, dup := seen[k]; dup {
			return
		}
		seen[k] = struct{}{}
		out = append(out, k)
	}
	for _, rawKey := range keys {
		add(rawKey)
		canonKey, legacyKeys, err := s.resolveManagedClientSettingKey(ctx, rawKey)
		if err != nil {
			return nil, err
		}
		add(canonKey)
		for _, lk := range legacyKeys {
			add(lk)
		}
	}
	return out, nil
}

func (s *Server) patchKomgaClientSettings(w http.ResponseWriter, r *http.Request) {
	var request map[string]clientSettingPatch
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		if writeMaxBytesError(w, err) {
			return
		}
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	}
	ctx := r.Context()
	rawKeys := make([]string, 0, len(request))
	for key := range request {
		rawKeys = append(rawKeys, key)
	}
	sort.Strings(rawKeys)

	type validatedPatch struct {
		canonKey   string
		legacyKeys []string
		update     clientSettingPatch
		android    bool
		value      *string
		webChanges map[string]*string
	}
	patches := make([]validatedPatch, 0, len(rawKeys))
	for _, rawKey := range rawKeys {
		update := request[rawKey]
		canonKey, legacyKeys, err := s.resolveManagedClientSettingKey(ctx, rawKey)
		if err != nil {
			s.writeDBError(w, r, err)
			return
		}
		privateJSON := isPrivateJSONReaderSetting(canonKey)
		if err := validateClientSetting(canonKey, nil); err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_CLIENT_SETTING", err.Error())
			return
		}
		patch := validatedPatch{
			canonKey:   canonKey,
			legacyKeys: legacyKeys,
			update:     update,
			android:    privateJSON,
		}
		if len(update.Value) != 0 && string(update.Value) != "null" {
			var value string
			err := json.Unmarshal(update.Value, &value)
			if err != nil && privateJSON {
				value = string(update.Value)
			} else if err != nil {
				writeError(w, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
				return
			}
			patch.value = &value
		}
		if err := validateClientSetting(canonKey, patch.value); err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_CLIENT_SETTING", err.Error())
			return
		}
		if privateJSON && patch.value != nil {
			var object map[string]json.RawMessage
			if json.Unmarshal([]byte(*patch.value), &object) != nil || object == nil {
				writeError(w, http.StatusBadRequest, "INVALID_CLIENT_SETTING", "Reader settings require a JSON object.")
				return
			}
		}
		if isKOReaderSetting(canonKey) {
			if patch.value != nil {
				if forbidden, fErr := findForbiddenKOReaderFieldJSON([]byte(*patch.value)); fErr != nil {
					writeError(w, http.StatusBadRequest, "INVALID_CLIENT_SETTING", "Reader settings require valid JSON.")
					return
				} else if forbidden != "" {
					writeError(w, http.StatusBadRequest, "INVALID_CLIENT_SETTING", fmt.Sprintf("KOReader local-only field %q cannot be synced.", forbidden))
					return
				}
			}
			if update.Changes != nil {
				changeFields := make([]string, 0, len(update.Changes))
				for field := range update.Changes {
					changeFields = append(changeFields, field)
				}
				sort.Strings(changeFields)
				for _, field := range changeFields {
					if isForbiddenKOReaderField(field) {
						writeError(w, http.StatusBadRequest, "INVALID_CLIENT_SETTING", fmt.Sprintf("KOReader local-only field %q cannot be synced.", field))
						return
					}
					if forbidden, fErr := findForbiddenKOReaderFieldJSON(update.Changes[field]); fErr != nil {
						writeError(w, http.StatusBadRequest, "INVALID_CLIENT_SETTING", "Reader settings require valid JSON.")
						return
					} else if forbidden != "" {
						writeError(w, http.StatusBadRequest, "INVALID_CLIENT_SETTING", fmt.Sprintf("KOReader local-only field %q cannot be synced.", forbidden))
						return
					}
				}
			}
		}
		if update.Changes != nil {
			webReader := canonKey == "webui.reader.globalMeta" || strings.HasPrefix(canonKey, "webui.reader.series.")
			if patch.value != nil || (!privateJSON && (!webReader || update.AllowUnauthenticated)) {
				writeError(w, http.StatusBadRequest, "INVALID_CLIENT_SETTING", "Field changes are only supported for private reader metadata.")
				return
			}
			if !privateJSON {
				patch.webChanges = make(map[string]*string, len(update.Changes))
				for field, raw := range update.Changes {
					var value *string
					if err := json.Unmarshal(raw, &value); err != nil {
						writeError(w, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
						return
					}
					patch.webChanges[field] = value
				}
			}
		}
		patches = append(patches, patch)
	}
	for _, patch := range patches {
		key := patch.canonKey
		update := patch.update
		android := patch.android
		var err error
		switch {
		case android && update.Changes != nil:
			err = s.mergeAndroidReaderSetting(ctx, key, patch.legacyKeys, update.Changes)
		case patch.webChanges != nil:
			err = s.store.MergeReaderClientSettingWithLegacyKeys(ctx, key, patch.legacyKeys, patch.webChanges, maxClientSettingValueLength)
		case patch.value == nil:
			if len(patch.legacyKeys) > 0 {
				delKeys := make([]string, 0, 1+len(patch.legacyKeys))
				delKeys = append(delKeys, key)
				delKeys = append(delKeys, patch.legacyKeys...)
				err = s.store.DeleteClientSettings(ctx, delKeys)
			} else {
				err = s.store.DeleteClientSetting(ctx, key)
			}
		default:
			value := *patch.value
			if _, enum := webUIClientSettingEnums[key]; enum {
				value = strings.TrimSpace(value)
			} else if _, ranged := webUIClientSettingRanges[key]; ranged {
				value = strings.TrimSpace(value)
			}
			err = s.store.UpsertClientSettingWithLegacyKeys(ctx, key, patch.legacyKeys, value, update.AllowUnauthenticated && !android, maxClientSettingValueLength)
		}
		if err != nil {
			if errors.Is(err, database.ErrClientSettingTooLarge) {
				writeError(w, http.StatusBadRequest, "INVALID_CLIENT_SETTING", err.Error())
				return
			}
			s.writeDBError(w, r, err)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// Android reader preferences preserve JSON field types. The legacy WebUI merge
// uses string fields. Read and write the Android value in the same SQLite transaction.
func (s *Server) mergeAndroidReaderSetting(ctx context.Context, key string, legacyKeys []string, changes map[string]json.RawMessage) error {
	return s.store.WithTx(ctx, func(tx *sql.Tx) error {
		userID := database.UserIDFromContext(ctx)
		var current string
		err := tx.QueryRowContext(ctx, "SELECT value FROM client_settings WHERE user_id=? AND key=?", userID, key).Scan(&current)
		if errors.Is(err, sql.ErrNoRows) {
			for _, legacyKey := range legacyKeys {
				if legacyKey == "" || legacyKey == key {
					continue
				}
				lErr := tx.QueryRowContext(ctx, "SELECT value FROM client_settings WHERE user_id=? AND key=?", userID, legacyKey).Scan(&current)
				if lErr == nil {
					break
				}
				if !errors.Is(lErr, sql.ErrNoRows) {
					return lErr
				}
			}
		} else if err != nil {
			return err
		}
		var fields map[string]json.RawMessage
		if json.Unmarshal([]byte(current), &fields) != nil || fields == nil {
			fields = make(map[string]json.RawMessage)
		}
		for field, value := range changes {
			if string(value) == "null" {
				delete(fields, field)
			} else {
				fields[field] = value
			}
		}
		value, err := json.Marshal(fields)
		if err != nil {
			return err
		}
		if len(value) > maxClientSettingValueLength {
			return database.ErrClientSettingTooLarge
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO client_settings(user_id,key,value,allow_unauthenticated,updated_at) VALUES(?,?,?,0,?)
ON CONFLICT(user_id,key) DO UPDATE SET value=excluded.value,allow_unauthenticated=0,updated_at=excluded.updated_at`,
			userID, key, string(value), time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			return err
		}
		for _, legacyKey := range legacyKeys {
			if legacyKey == "" || legacyKey == key {
				continue
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM client_settings WHERE user_id=? AND key=?`, userID, legacyKey); err != nil {
				return err
			}
		}
		return nil
	})
}

func validateClientSetting(key string, value *string) error {
	trimmedKey := strings.TrimSpace(key)
	if trimmedKey == "" {
		return errors.New("client setting key cannot be empty")
	}
	if key != trimmedKey {
		return errors.New("client setting key cannot have leading or trailing whitespace")
	}
	switch {
	case len(key) > maxClientSettingKeyLength:
		return errors.New("client setting key is too long")
	case strings.HasPrefix(key, "android.") && !isAndroidReaderSetting(key):
		return errors.New("Android reader setting key must be android.reader.global, android.reader.series.<seriesId>, android.reader.eink.global or android.reader.eink.series.<seriesId>")
	case strings.HasPrefix(key, "koreader.") && !isKOReaderSetting(key):
		return errors.New("KOReader setting key must be koreader.reader.global, koreader.reader.series.<seriesId> or koreader.device.<deviceId>")
	case !strings.HasPrefix(key, "koharia.") && !strings.HasPrefix(key, "webui.") && !strings.HasPrefix(key, "kmreader.") && !isAndroidReaderSetting(key) && !isKOReaderSetting(key):
		return errors.New("client setting key must start with koharia., webui., kmreader., android.reader. or koreader.")
	}
	sensitiveTarget := key
	if prefix, _, ok := splitManagedSeriesClientSettingKey(key); ok {
		// Only inspect the fixed prefix segment for managed per-series keys so
		// arbitrary valid series IDs never trigger false-positive sensitive blocks.
		sensitiveTarget = prefix
	} else if isKOReaderDeviceSetting(key) {
		// Only inspect the fixed prefix segment for koreader.device.<deviceId> so
		// arbitrary valid device IDs never trigger false-positive sensitive blocks.
		sensitiveTarget = koreaderDeviceKeyPrefix
	}
	lowerKey := strings.ToLower(sensitiveTarget)
	for _, marker := range []string{"token", "authorization", "cookie", "password"} {
		if strings.Contains(lowerKey, marker) {
			return errors.New("client setting key looks sensitive")
		}
	}
	if value != nil && len(*value) > maxClientSettingValueLength {
		return errors.New("client setting value is too long")
	}
	if value != nil {
		if allowed, ok := webUIClientSettingEnums[key]; ok {
			if _, valid := allowed[strings.TrimSpace(*value)]; !valid {
				return fmt.Errorf("%s must be %s", key, formatAllowedSettingValues(allowed))
			}
		}
		if limits, ok := webUIClientSettingRanges[key]; ok {
			n, err := strconv.Atoi(strings.TrimSpace(*value))
			if err != nil {
				return fmt.Errorf("%s must be an integer", key)
			}
			if (n < limits.min || n > limits.max) && !(n == 0 && limits.allowZero) {
				if limits.allowZero {
					return fmt.Errorf("%s must be 0 or between %d and %d", key, limits.min, limits.max)
				}
				return fmt.Errorf("%s must be between %d and %d", key, limits.min, limits.max)
			}
		}
	}
	return nil
}

func formatAllowedSettingValues(allowed map[string]struct{}) string {
	vals := make([]string, 0, len(allowed))
	for v := range allowed {
		vals = append(vals, v)
	}
	sort.Strings(vals)
	quoted := make([]string, len(vals))
	for i, v := range vals {
		quoted[i] = fmt.Sprintf("%q", v)
	}
	switch len(quoted) {
	case 0:
		return ""
	case 1:
		return quoted[0]
	case 2:
		return quoted[0] + " or " + quoted[1]
	default:
		return strings.Join(quoted[:len(quoted)-1], ", ") + ", or " + quoted[len(quoted)-1]
	}
}

func (s *Server) komgaSeriesList(w http.ResponseWriter, r *http.Request) {
	page := max(0, intQuery(r, "page", 0))
	size := database.ClampSeriesPageSize(intQuery(r, "size", 20))
	unpaged := isUnpagedQuery(r)
	filters, ok := s.readKomgaSearchRequest(w, r, "series")
	if !ok {
		return
	}
	firstSort, sorts := querySorts(r)
	var fallback database.SearchFallbackInfo
	items, total, err := s.store.SeriesPage(r.Context(), database.SeriesQuery{
		Search:         filters.Search,
		LibraryIDs:     filters.LibraryIDs,
		CollectionIDs:  filters.CollectionIDs,
		ReadStatus:     filters.ReadStatuses,
		Statuses:       filters.Statuses,
		Genres:         filters.Genres,
		Tags:           filters.Tags,
		Publishers:     filters.Publishers,
		Authors:        filters.Authors,
		Languages:      filters.Languages,
		OneShot:        filters.OneShot,
		Filter:         filters.Filter,
		Empty:          filters.Empty,
		Page:           page,
		Size:           size,
		Unpaged:        unpaged,
		Sort:           firstSort,
		Sorts:          sorts,
		SearchFallback: &fallback,
	})
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	out, err := s.seriesDTOs(r, items)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	resp := makePage(out, page, size, total, unpaged)
	applySearchFallbackResponse(w, &resp, fallback)
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) komgaBooksList(w http.ResponseWriter, r *http.Request) {
	page := max(0, intQuery(r, "page", 0))
	size := database.ClampBookPageSize(intQuery(r, "size", 20))
	unpaged := isUnpagedQuery(r)
	filters, ok := s.readKomgaSearchRequest(w, r, "books")
	if !ok {
		return
	}
	firstSort, sorts := querySorts(r)
	var fallback database.SearchFallbackInfo
	items, total, err := s.store.BooksPage(r.Context(), database.BookQuery{
		Search:             filters.Search,
		LibraryIDs:         filters.LibraryIDs,
		ReadListIDs:        filters.ReadListIDs,
		SeriesID:           filters.SeriesID,
		DirectSeriesAccess: filters.SeriesID != "",
		ReadStatus:         filters.ReadStatuses,
		Tags:               filters.Tags,
		Authors:            filters.Authors,
		OneShot:            filters.OneShot,
		Filter:             filters.Filter,
		Empty:              filters.Empty,
		Page:               page,
		Size:               size,
		Unpaged:            unpaged,
		Sort:               firstSort,
		Sorts:              sorts,
		SearchFallback:     &fallback,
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
	resp := makePage(out, page, size, total, unpaged)
	applySearchFallbackResponse(w, &resp, fallback)
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) readKomgaSearchRequest(
	w http.ResponseWriter,
	r *http.Request,
	target string,
) (komgaSearchFilters, bool) {
	var request komgaSearchRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	if err := decoder.Decode(&request); err != nil && !errors.Is(err, io.EOF) {
		if writeMaxBytesError(w, err) {
			return komgaSearchFilters{}, false
		}
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return komgaSearchFilters{}, false
	}
	filters := komgaSearchFilters{Search: strings.TrimSpace(r.URL.Query().Get("search"))}
	if request.FullTextSearch != nil {
		filters.Search = strings.TrimSpace(*request.FullTextSearch)
	}
	if len(request.Condition) != 0 && string(bytes.TrimSpace(request.Condition)) != "null" {
		budget := maxKomgaConditionNodes
		node, err := parseKomgaConditionNode(request.Condition, target, 0, &budget)
		if err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_SEARCH_CONDITION", err.Error())
			return komgaSearchFilters{}, false
		}
		if err := s.resolveFilterNodeIDs(r.Context(), &node); err != nil {
			s.writeDBError(w, r, err)
			return komgaSearchFilters{}, false
		}
		simplified := simplifyFilterNode(node)
		applySimplifiedFilterNode(simplified, target, &filters)
	}
	return filters, true
}

func legacyKomgaFilters(r *http.Request, target string) komgaSearchFilters {
	filters := komgaSearchFilters{
		Search:        strings.TrimSpace(r.URL.Query().Get("search")),
		LibraryIDs:    listQuery(r, "library_id"),
		CollectionIDs: listQuery(r, "collection_id"),
		ReadListIDs:   listQuery(r, "readlist_id"),
		Genres:        listQuery(r, "genre"),
		Tags:          listQuery(r, "tag"),
		Publishers:    listQuery(r, "publisher"),
		Authors:       parseLegacyAuthorParams(r),
		Languages:     listQuery(r, "language"),
		OneShot:       boolQuery(r, "oneshot"),
	}
	statuses, ok := normalizeReadStatuses(listQuery(r, "read_status"))
	if !ok {
		filters.Empty = true
		return filters
	}
	filters.ReadStatuses = statuses
	if queryBoolIsTrueOrInvalid(r, "deleted") {
		filters.Empty = true
		return filters
	}
	if target == "books" && hasNonReadyMediaStatus(r) {
		filters.Empty = true
		return filters
	}
	if target == "series" {
		sList, valid := normalizeSeriesStatuses(listQuery(r, "status"))
		if !valid {
			filters.Empty = true
			return filters
		}
		filters.Statuses = sList
		var extraNodes []database.FilterNode
		if complete := boolQuery(r, "complete"); complete != nil {
			op := "isfalse"
			if *complete {
				op = "istrue"
			}
			extraNodes = append(extraNodes, database.FilterNode{Field: "complete", Op: op, BoolValue: complete})
		}
		if ageRatings := listQuery(r, "age_rating"); len(ageRatings) > 0 {
			var ageChoices []database.FilterNode
			for _, rawRating := range ageRatings {
				if strings.EqualFold(rawRating, "none") {
					ageChoices = append(ageChoices, database.FilterNode{Field: "agerating", Op: "isnull"})
					continue
				}
				n, err := strconv.Atoi(rawRating)
				if err != nil {
					continue
				}
				ageChoices = append(ageChoices, database.FilterNode{Field: "agerating", Op: "is", Value: strconv.Itoa(n)})
			}
			if len(ageChoices) == 0 {
				filters.Empty = true
				return filters
			}
			if len(ageChoices) == 1 {
				extraNodes = append(extraNodes, ageChoices[0])
			} else {
				extraNodes = append(extraNodes, database.FilterNode{AnyOf: ageChoices})
			}
		}
		if len(extraNodes) == 1 {
			node := extraNodes[0]
			filters.Filter = &node
		} else if len(extraNodes) > 1 {
			filters.Filter = &database.FilterNode{AllOf: extraNodes}
		}
	}
	return filters
}

func parseLegacyAuthorParams(r *http.Request) []string {
	var out []string
	for _, raw := range r.URL.Query()["author"] {
		// Komga format can be "Name,role" or plain "Name"
		name := raw
		if comma := strings.IndexByte(raw, ','); comma >= 0 {
			name = raw[:comma]
		}
		if name = strings.TrimSpace(name); name != "" {
			out = appendUnique(out, name)
		}
	}
	return out
}

const (
	maxKomgaConditionDepth = 16
	maxKomgaConditionNodes = 256
)

func applyKomgaCondition(raw json.RawMessage, target string, filters *komgaSearchFilters) error {
	budget := maxKomgaConditionNodes
	node, err := parseKomgaConditionNode(raw, target, 0, &budget)
	if err != nil {
		return err
	}
	simplified := simplifyFilterNode(node)
	applySimplifiedFilterNode(simplified, target, filters)
	return nil
}

func parseKomgaConditionNode(raw json.RawMessage, target string, depth int, budget *int) (database.FilterNode, error) {
	if depth > maxKomgaConditionDepth {
		return database.FilterNode{}, errors.New("search condition nesting depth exceeded")
	}
	if *budget <= 0 {
		return database.FilterNode{}, errors.New("search condition complexity limit exceeded")
	}
	*budget--

	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return database.FilterNode{ConstTrue: true}, nil
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &object); err != nil {
		return database.FilterNode{}, err
	}
	stripNullJSONKeys(object)
	if len(object) == 0 {
		return database.FilterNode{ConstTrue: true}, nil
	}
	if allOfRaw, ok := object["allOf"]; ok && len(object) == 1 {
		var rawChildren []json.RawMessage
		if err := json.Unmarshal(allOfRaw, &rawChildren); err != nil {
			return database.FilterNode{}, err
		}
		if len(rawChildren) == 0 {
			return database.FilterNode{ConstTrue: true}, nil
		}
		children := make([]database.FilterNode, 0, len(rawChildren))
		for _, childRaw := range rawChildren {
			child, err := parseKomgaConditionNode(childRaw, target, depth+1, budget)
			if err != nil {
				return database.FilterNode{}, err
			}
			children = append(children, child)
		}
		return database.FilterNode{AllOf: children}, nil
	}
	if anyOfRaw, ok := object["anyOf"]; ok && len(object) == 1 {
		var rawChildren []json.RawMessage
		if err := json.Unmarshal(anyOfRaw, &rawChildren); err != nil {
			return database.FilterNode{}, err
		}
		if len(rawChildren) == 0 {
			return database.FilterNode{ConstTrue: true}, nil
		}
		children := make([]database.FilterNode, 0, len(rawChildren))
		for _, childRaw := range rawChildren {
			child, err := parseKomgaConditionNode(childRaw, target, depth+1, budget)
			if err != nil {
				return database.FilterNode{}, err
			}
			children = append(children, child)
		}
		return database.FilterNode{AnyOf: children}, nil
	}
	if len(object) != 1 {
		return database.FilterNode{ConstFalse: true}, nil
	}
	for field, rawCondition := range object {
		return parseKomgaSimpleCondition(field, rawCondition, target)
	}
	return database.FilterNode{ConstFalse: true}, nil
}

func isJSONNull(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null"))
}

func stripNullJSONKeys(m map[string]json.RawMessage) {
	for k, v := range m {
		if isJSONNull(v) {
			delete(m, k)
		}
	}
}

func isKomgaOperatorKey(lowerKey string) bool {
	switch lowerKey {
	case "is", "isnot", "isnull", "isnotnull", "istrue", "isfalse",
		"contains", "doesnotcontain", "beginswith", "doesnotbeginwith",
		"endswith", "doesnotendwith", "after", "before":
		return true
	default:
		return false
	}
}

func parseKomgaSimpleCondition(field string, rawCondition json.RawMessage, target string) (database.FilterNode, error) {
	var rawObj map[string]json.RawMessage
	if err := json.Unmarshal(rawCondition, &rawObj); err != nil {
		return database.FilterNode{}, err
	}
	// Strip JSON null sibling placeholders before single-operator validation
	// so payloads like {"is":"18","isNot":null} do not collapse to ConstFalse.
	stripNullJSONKeys(rawObj)

	var (
		hasOperatorKey  bool
		operatorRaw     json.RawMessage
		valueRaw        json.RawMessage
		dateTimeRaw     json.RawMessage
		shorthandOp     string
		shorthandValRaw json.RawMessage
		shorthandCount  int
	)
	for k, v := range rawObj {
		lk := strings.ToLower(strings.TrimSpace(k))
		switch {
		case lk == "operator":
			hasOperatorKey = true
			operatorRaw = v
		case lk == "value":
			valueRaw = v
		case lk == "datetime":
			dateTimeRaw = v
		case isKomgaOperatorKey(lk):
			shorthandCount++
			shorthandOp = lk
			shorthandValRaw = v
		}
	}
	if shorthandCount > 1 || (hasOperatorKey && shorthandCount > 0) {
		return database.FilterNode{ConstFalse: true}, nil
	}

	var op string
	if shorthandCount == 1 {
		op = shorthandOp
		valueRaw = shorthandValRaw
		dateTimeRaw = shorthandValRaw
	} else {
		op = trimJSONPrimitive(operatorRaw)
		if op == "" {
			op = "is"
		}
	}
	lowerField := strings.ToLower(strings.TrimSpace(field))

	unmarshalString := func(raw json.RawMessage) (string, error) {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return "", err
		}
		return strings.TrimSpace(s), nil
	}
	unmarshalIntString := func(raw json.RawMessage) (string, error) {
		var n int
		if err := json.Unmarshal(raw, &n); err == nil {
			return strconv.Itoa(n), nil
		}
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return "", err
		}
		s = strings.TrimSpace(s)
		n, err := strconv.Atoi(s)
		if err != nil {
			return "", fmt.Errorf("invalid integer value %q", s)
		}
		return strconv.Itoa(n), nil
	}

	unmarshalBool := func(raw json.RawMessage) (bool, bool) {
		var b bool
		if err := json.Unmarshal(raw, &b); err == nil {
			return b, true
		}
		var s string
		if err := json.Unmarshal(raw, &s); err == nil {
			if parsed, pErr := parseBoolStrict(s); pErr == nil {
				return parsed, true
			}
		}
		return false, false
	}

	switch lowerField {
	case "deleted":
		switch op {
		case "isfalse":
			return database.FilterNode{ConstTrue: true}, nil
		case "istrue":
			return database.FilterNode{ConstFalse: true}, nil
		case "is":
			if b, ok := unmarshalBool(valueRaw); ok {
				if !b {
					return database.FilterNode{ConstTrue: true}, nil
				}
				return database.FilterNode{ConstFalse: true}, nil
			}
			return database.FilterNode{ConstFalse: true}, nil
		case "isnot":
			if b, ok := unmarshalBool(valueRaw); ok {
				if b {
					return database.FilterNode{ConstTrue: true}, nil
				}
				return database.FilterNode{ConstFalse: true}, nil
			}
			return database.FilterNode{ConstFalse: true}, nil
		default:
			return database.FilterNode{ConstFalse: true}, nil
		}
	case "oneshot":
		switch op {
		case "isfalse":
			return database.FilterNode{Field: "oneshot", Op: "isfalse", BoolValue: boolPtr(false)}, nil
		case "istrue":
			return database.FilterNode{Field: "oneshot", Op: "istrue", BoolValue: boolPtr(true)}, nil
		case "is":
			if b, ok := unmarshalBool(valueRaw); ok {
				if b {
					return database.FilterNode{Field: "oneshot", Op: "istrue", BoolValue: boolPtr(true)}, nil
				}
				return database.FilterNode{Field: "oneshot", Op: "isfalse", BoolValue: boolPtr(false)}, nil
			}
			return database.FilterNode{ConstFalse: true}, nil
		case "isnot":
			if b, ok := unmarshalBool(valueRaw); ok {
				if !b {
					return database.FilterNode{Field: "oneshot", Op: "istrue", BoolValue: boolPtr(true)}, nil
				}
				return database.FilterNode{Field: "oneshot", Op: "isfalse", BoolValue: boolPtr(false)}, nil
			}
			return database.FilterNode{ConstFalse: true}, nil
		default:
			return database.FilterNode{ConstFalse: true}, nil
		}
	case "complete":
		if target != "series" {
			return database.FilterNode{ConstFalse: true}, nil
		}
		switch op {
		case "istrue":
			return database.FilterNode{Field: "complete", Op: "istrue", BoolValue: boolPtr(true)}, nil
		case "isfalse":
			return database.FilterNode{Field: "complete", Op: "isfalse", BoolValue: boolPtr(false)}, nil
		case "is":
			if b, ok := unmarshalBool(valueRaw); ok {
				if b {
					return database.FilterNode{Field: "complete", Op: "istrue", BoolValue: boolPtr(true)}, nil
				}
				return database.FilterNode{Field: "complete", Op: "isfalse", BoolValue: boolPtr(false)}, nil
			}
			return database.FilterNode{ConstFalse: true}, nil
		case "isnot":
			if b, ok := unmarshalBool(valueRaw); ok {
				if !b {
					return database.FilterNode{Field: "complete", Op: "istrue", BoolValue: boolPtr(true)}, nil
				}
				return database.FilterNode{Field: "complete", Op: "isfalse", BoolValue: boolPtr(false)}, nil
			}
			return database.FilterNode{ConstFalse: true}, nil
		default:
			return database.FilterNode{ConstFalse: true}, nil
		}
	case "agerating":
		if target != "series" {
			return database.FilterNode{ConstFalse: true}, nil
		}
		switch op {
		case "isnull", "isnotnull":
			return database.FilterNode{Field: "agerating", Op: op}, nil
		case "is", "isnot":
			val, err := unmarshalIntString(valueRaw)
			if err != nil {
				return database.FilterNode{}, err
			}
			return database.FilterNode{Field: "agerating", Op: op, Value: val}, nil
		default:
			return database.FilterNode{ConstFalse: true}, nil
		}
	case "mediastatus":
		if op != "is" && op != "isnot" {
			return database.FilterNode{ConstFalse: true}, nil
		}
		val, err := unmarshalString(valueRaw)
		if err != nil {
			return database.FilterNode{}, err
		}
		ready := strings.EqualFold(val, "READY")
		if (op == "is" && ready) || (op == "isnot" && !ready) {
			return database.FilterNode{ConstTrue: true}, nil
		}
		return database.FilterNode{ConstFalse: true}, nil
	case "libraryid":
		if op != "is" && op != "isnot" {
			return database.FilterNode{ConstFalse: true}, nil
		}
		val, err := unmarshalString(valueRaw)
		if err != nil {
			return database.FilterNode{}, err
		}
		if op == "isnot" && val == "" {
			return database.FilterNode{ConstTrue: true}, nil
		}
		return database.FilterNode{Field: "libraryid", Op: op, Value: val}, nil
	case "tag":
		if op != "is" && op != "isnot" {
			return database.FilterNode{ConstFalse: true}, nil
		}
		val, err := unmarshalString(valueRaw)
		if err != nil {
			return database.FilterNode{}, err
		}
		return database.FilterNode{Field: lowerField, Op: op, Value: val}, nil
	case "collectionid", "genre", "publisher", "language":
		if target != "series" || (op != "is" && op != "isnot") {
			return database.FilterNode{ConstFalse: true}, nil
		}
		val, err := unmarshalString(valueRaw)
		if err != nil {
			return database.FilterNode{}, err
		}
		return database.FilterNode{Field: lowerField, Op: op, Value: val}, nil
	case "readlistid", "seriesid":
		if target != "books" || (op != "is" && op != "isnot") {
			return database.FilterNode{ConstFalse: true}, nil
		}
		val, err := unmarshalString(valueRaw)
		if err != nil {
			return database.FilterNode{}, err
		}
		return database.FilterNode{Field: lowerField, Op: op, Value: val}, nil
	case "readstatus":
		if op != "is" && op != "isnot" {
			return database.FilterNode{ConstFalse: true}, nil
		}
		val, err := unmarshalString(valueRaw)
		if err != nil {
			return database.FilterNode{}, err
		}
		statuses, ok := normalizeReadStatuses([]string{val})
		if !ok || len(statuses) == 0 {
			return database.FilterNode{ConstFalse: true}, nil
		}
		return database.FilterNode{Field: "readstatus", Op: op, Value: statuses[0]}, nil
	case "seriesstatus", "status":
		if target != "series" || (op != "is" && op != "isnot") {
			return database.FilterNode{ConstFalse: true}, nil
		}
		val, err := unmarshalString(valueRaw)
		if err != nil {
			return database.FilterNode{}, err
		}
		sList, ok := normalizeSeriesStatuses([]string{val})
		if !ok || len(sList) == 0 {
			return database.FilterNode{ConstFalse: true}, nil
		}
		return database.FilterNode{Field: "status", Op: op, Value: sList[0]}, nil
	case "author":
		if op != "is" && op != "isnot" {
			return database.FilterNode{ConstFalse: true}, nil
		}
		var authorObj struct {
			Name string `json:"name"`
			Role string `json:"role"`
		}
		if err := json.Unmarshal(valueRaw, &authorObj); err == nil &&
			(strings.TrimSpace(authorObj.Name) != "" || strings.TrimSpace(authorObj.Role) != "") {
			name := strings.TrimSpace(authorObj.Name)
			role := strings.TrimSpace(authorObj.Role)
			return database.FilterNode{Field: "author", Op: op, Value: name, Role: role}, nil
		}
		var name string
		if err := json.Unmarshal(valueRaw, &name); err == nil {
			name = strings.TrimSpace(name)
			if name == "" {
				return database.FilterNode{ConstFalse: true}, nil
			}
			return database.FilterNode{Field: "author", Op: op, Value: name}, nil
		}
		return database.FilterNode{ConstFalse: true}, nil
	case "title", "titlesort":
		switch op {
		case "is", "isnot", "contains", "doesnotcontain", "beginswith", "doesnotbeginwith", "endswith", "doesnotendwith":
		default:
			return database.FilterNode{ConstFalse: true}, nil
		}
		val, err := unmarshalString(valueRaw)
		if err != nil {
			return database.FilterNode{}, err
		}
		fieldKey := "title"
		if lowerField == "titlesort" && target == "series" {
			fieldKey = "titlesort"
		}
		return database.FilterNode{Field: fieldKey, Op: op, Value: val}, nil
	case "sharinglabel":
		switch op {
		case "isnull", "isnotnull":
			if target != "series" {
				if op == "isnull" {
					return database.FilterNode{ConstTrue: true}, nil
				}
				return database.FilterNode{ConstFalse: true}, nil
			}
			return database.FilterNode{Field: "sharinglabel", Op: op}, nil
		case "is", "isnot":
			val, err := unmarshalString(valueRaw)
			if err != nil {
				return database.FilterNode{}, err
			}
			if val == "" {
				return database.FilterNode{ConstTrue: true}, nil
			}
			if target != "series" {
				if op == "isnot" {
					return database.FilterNode{ConstTrue: true}, nil
				}
				return database.FilterNode{ConstFalse: true}, nil
			}
			return database.FilterNode{Field: "sharinglabel", Op: op, Value: val}, nil
		default:
			return database.FilterNode{ConstTrue: true}, nil
		}
	case "mediaprofile":
		if op != "is" && op != "isnot" {
			return database.FilterNode{ConstTrue: true}, nil
		}
		val, err := unmarshalString(valueRaw)
		if err != nil {
			return database.FilterNode{}, err
		}
		if val == "" || target != "books" {
			return database.FilterNode{ConstTrue: true}, nil
		}
		upper := strings.ToUpper(val)
		switch upper {
		case "DIVINA", "PDF", "EPUB":
			return database.FilterNode{Field: "mediaprofile", Op: op, Value: upper}, nil
		default:
			if op == "isnot" {
				return database.FilterNode{ConstTrue: true}, nil
			}
			return database.FilterNode{ConstFalse: true}, nil
		}
	case "isbn":
		if target != "books" {
			return database.FilterNode{ConstTrue: true}, nil
		}
		switch op {
		case "isnull", "isnotnull":
			return database.FilterNode{Field: "isbn", Op: op}, nil
		case "is", "isnot":
			val, err := unmarshalString(valueRaw)
			if err != nil {
				return database.FilterNode{}, err
			}
			if val == "" {
				return database.FilterNode{ConstTrue: true}, nil
			}
			return database.FilterNode{Field: "isbn", Op: op, Value: val}, nil
		default:
			return database.FilterNode{ConstTrue: true}, nil
		}
	case "poster", "filehash", "url":
		// Unstored Komga extension fields degrade neutrally so default client clauses in allOf
		// do not collapse the entire search query to ConstFalse.
		return database.FilterNode{ConstTrue: true}, nil
	case "releasedate":
		switch op {
		case "isnull", "isnotnull":
			return database.FilterNode{Field: "releasedate", Op: op}, nil
		case "after", "before", "is", "isnot":
			rawDate := dateTimeRaw
			if isJSONNull(rawDate) {
				rawDate = valueRaw
			}
			dateStr, err := unmarshalString(rawDate)
			if err != nil {
				return database.FilterNode{}, err
			}
			normalized, err := normalizeReleaseDateFilterValue(dateStr)
			if err != nil {
				return database.FilterNode{}, err
			}
			return database.FilterNode{Field: "releasedate", Op: op, Value: normalized}, nil
		default:
			return database.FilterNode{ConstFalse: true}, nil
		}
	case "readdate":
		switch op {
		case "isnull", "isnotnull":
			return database.FilterNode{Field: "readdate", Op: op}, nil
		case "after", "before", "is", "isnot":
			rawDate := dateTimeRaw
			if isJSONNull(rawDate) {
				rawDate = valueRaw
			}
			dateStr, err := unmarshalString(rawDate)
			if err != nil {
				return database.FilterNode{}, err
			}
			normalized, err := normalizeReadDateFilterValue(dateStr)
			if err != nil {
				return database.FilterNode{}, err
			}
			return database.FilterNode{Field: "readdate", Op: op, Value: normalized}, nil
		default:
			return database.FilterNode{ConstFalse: true}, nil
		}
	default:
		switch op {
		case "isnot", "isnull", "doesnotcontain", "doesnotbeginwith", "doesnotendwith":
			return database.FilterNode{ConstTrue: true}, nil
		case "is":
			if val, err := unmarshalString(valueRaw); err == nil && val == "" {
				return database.FilterNode{ConstTrue: true}, nil
			}
		}
		return database.FilterNode{ConstFalse: true}, nil
	}
}

func normalizeReadDateFilterValue(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("readDate requires a date or dateTime value")
	}
	if len(raw) == 10 {
		if parsed, err := time.Parse("2006-01-02", raw); err == nil {
			return parsed.Format("2006-01-02"), nil
		}
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if parsed, err := time.Parse(layout, raw); err == nil {
			return parsed.UTC().Format(time.RFC3339Nano), nil
		}
	}
	return "", fmt.Errorf("invalid readDate %q", raw)
}

func normalizeReleaseDateFilterValue(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("releaseDate requires a date or dateTime value")
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02"} {
		if parsed, err := time.Parse(layout, raw); err == nil {
			return parsed.Format("2006-01-02"), nil
		}
	}
	return "", fmt.Errorf("invalid releaseDate %q", raw)
}

func isEmptyPositiveLibraryFilter(node database.FilterNode) bool {
	return len(node.AllOf) == 0 && len(node.AnyOf) == 0 &&
		!node.ConstTrue && !node.ConstFalse &&
		node.Field == "libraryid" && node.Op == "is" && node.Value == ""
}

func simplifyFilterNode(node database.FilterNode) database.FilterNode {
	if node.ConstTrue || node.ConstFalse {
		return node
	}
	if len(node.AllOf) > 0 {
		out := make([]database.FilterNode, 0, len(node.AllOf))
		for _, child := range node.AllOf {
			c := simplifyFilterNode(child)
			if c.ConstFalse {
				return database.FilterNode{ConstFalse: true}
			}
			if c.ConstTrue || isEmptyPositiveLibraryFilter(c) {
				continue
			}
			if len(c.AllOf) > 0 {
				out = append(out, c.AllOf...)
			} else {
				out = append(out, c)
			}
		}
		switch len(out) {
		case 0:
			return database.FilterNode{ConstTrue: true}
		case 1:
			return out[0]
		default:
			return database.FilterNode{AllOf: out}
		}
	}
	if len(node.AnyOf) > 0 {
		out := make([]database.FilterNode, 0, len(node.AnyOf))
		sawEmptyLib := false
		for _, child := range node.AnyOf {
			c := simplifyFilterNode(child)
			if c.ConstTrue {
				return database.FilterNode{ConstTrue: true}
			}
			if isEmptyPositiveLibraryFilter(c) {
				sawEmptyLib = true
				continue
			}
			if c.ConstFalse {
				continue
			}
			if len(c.AnyOf) > 0 {
				out = append(out, c.AnyOf...)
			} else {
				out = append(out, c)
			}
		}
		switch len(out) {
		case 0:
			if sawEmptyLib {
				return database.FilterNode{ConstTrue: true}
			}
			return database.FilterNode{ConstFalse: true}
		case 1:
			return out[0]
		default:
			return database.FilterNode{AnyOf: out}
		}
	}
	return node
}

type simpleFilterExtraction struct {
	field   string
	values  []string
	boolVal *bool
	ok      bool
}

func extractSimplePositiveTerm(term database.FilterNode, target string) simpleFilterExtraction {
	isMultiField := func(field string) bool {
		if target == "series" {
			switch field {
			case "libraryid", "collectionid", "readstatus", "status", "genre", "tag", "publisher", "author", "language":
				return true
			}
		} else {
			switch field {
			case "libraryid", "readlistid", "readstatus", "tag", "author":
				return true
			}
		}
		return false
	}

	if term.Field != "" {
		if term.Field == "oneshot" && term.BoolValue != nil {
			return simpleFilterExtraction{field: "oneshot", boolVal: term.BoolValue, ok: true}
		}
		if term.Op == "is" && term.Role == "" && term.Value != "" {
			if isMultiField(term.Field) || (target == "books" && term.Field == "seriesid") {
				return simpleFilterExtraction{field: term.Field, values: []string{term.Value}, ok: true}
			}
		}
		return simpleFilterExtraction{}
	}
	if len(term.AnyOf) > 0 {
		field := ""
		var values []string
		for _, child := range term.AnyOf {
			if child.Field == "" || child.Op != "is" || child.Role != "" || child.Value == "" {
				return simpleFilterExtraction{}
			}
			if !isMultiField(child.Field) && !(target == "books" && child.Field == "seriesid") {
				return simpleFilterExtraction{}
			}
			if field == "" {
				field = child.Field
			} else if child.Field != field {
				return simpleFilterExtraction{}
			}
			values = appendUnique(values, child.Value)
		}
		if field == "seriesid" && len(values) != 1 {
			return simpleFilterExtraction{}
		}
		if field != "" && len(values) > 0 {
			return simpleFilterExtraction{field: field, values: values, ok: true}
		}
	}
	return simpleFilterExtraction{}
}

func intersectStringSlices(a, b []string) []string {
	if len(a) == 0 || len(b) == 0 {
		return nil
	}
	allowed := make(map[string]struct{}, len(b))
	for _, v := range b {
		allowed[v] = struct{}{}
	}
	out := make([]string, 0, min(len(a), len(b)))
	seen := make(map[string]struct{}, len(a))
	for _, v := range a {
		if _, ok := allowed[v]; !ok {
			continue
		}
		if _, dup := seen[v]; dup {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}

func applySimplifiedFilterNode(root database.FilterNode, target string, filters *komgaSearchFilters) {
	if root.ConstTrue || isEmptyPositiveLibraryFilter(root) {
		return
	}
	if root.ConstFalse {
		filters.Empty = true
		return
	}
	terms := []database.FilterNode{root}
	if len(root.AllOf) > 0 {
		terms = root.AllOf
	}
	extractions := make([]simpleFilterExtraction, len(terms))
	fieldCounts := make(map[string]int, len(terms))
	for i, term := range terms {
		ext := extractSimplePositiveTerm(term, target)
		extractions[i] = ext
		if ext.ok {
			fieldCounts[ext.field]++
		}
	}

	var (
		hasLibFilter bool
		mergedLibs   []string
		remaining    []database.FilterNode
	)
	for i, term := range terms {
		ext := extractions[i]
		// Intersect multiple positive libraryId constraints across top-level allOf
		// (each child anyOf already provides the union of its non-empty libraryIds).
		if ext.ok && ext.field == "libraryid" {
			if !hasLibFilter {
				hasLibFilter = true
				mergedLibs = appendUnique(nil, ext.values...)
			} else {
				mergedLibs = intersectStringSlices(mergedLibs, ext.values)
				if len(mergedLibs) == 0 {
					filters.LibraryIDs = nil
					filters.Filter = nil
					filters.Empty = true
					return
				}
			}
			continue
		}
		// Only flatten into fast-path slices when a field appears at most once in the
		// top-level AND conjunction (so `tag=A AND tag=B` stays an intersection, not OR).
		if ext.ok && fieldCounts[ext.field] == 1 {
			switch ext.field {
			case "oneshot":
				filters.OneShot = ext.boolVal
			case "collectionid":
				filters.CollectionIDs = appendUnique(filters.CollectionIDs, ext.values...)
			case "readlistid":
				filters.ReadListIDs = appendUnique(filters.ReadListIDs, ext.values...)
			case "seriesid":
				filters.SeriesID = ext.values[0]
			case "readstatus":
				filters.ReadStatuses = appendUnique(filters.ReadStatuses, ext.values...)
			case "status":
				filters.Statuses = appendUnique(filters.Statuses, ext.values...)
			case "genre":
				filters.Genres = appendUnique(filters.Genres, ext.values...)
			case "tag":
				filters.Tags = appendUnique(filters.Tags, ext.values...)
			case "publisher":
				filters.Publishers = appendUnique(filters.Publishers, ext.values...)
			case "author":
				filters.Authors = appendUnique(filters.Authors, ext.values...)
			case "language":
				filters.Languages = appendUnique(filters.Languages, ext.values...)
			}
			continue
		}
		remaining = append(remaining, term)
	}
	if hasLibFilter {
		filters.LibraryIDs = appendUnique(filters.LibraryIDs, mergedLibs...)
	}
	switch len(remaining) {
	case 0:
		filters.Filter = nil
	case 1:
		node := remaining[0]
		filters.Filter = &node
	default:
		filters.Filter = &database.FilterNode{AllOf: remaining}
	}
}

func trimJSONPrimitive(raw json.RawMessage) string {
	var value string
	if err := json.Unmarshal(raw, &value); err == nil {
		return strings.ToLower(strings.TrimSpace(value))
	}
	return strings.ToLower(strings.Trim(strings.TrimSpace(string(raw)), `"`))
}

func normalizeReadStatuses(values []string) ([]string, bool) {
	if len(values) == 0 {
		return nil, true
	}
	out := make([]string, 0, len(values))
	for _, raw := range values {
		status := strings.ToUpper(strings.TrimSpace(raw))
		if status == "" {
			continue
		}
		switch status {
		case "READ", "IN_PROGRESS", "UNREAD":
			out = appendUnique(out, status)
		default:
			return nil, false
		}
	}
	return out, true
}

func normalizeSeriesStatuses(values []string) ([]string, bool) {
	if len(values) == 0 {
		return nil, true
	}
	out := make([]string, 0, len(values))
	for _, raw := range values {
		status := strings.ToUpper(strings.TrimSpace(raw))
		if status == "" {
			continue
		}
		switch status {
		case "ONGOING", "ENDED", "HIATUS", "ABANDONED":
			out = appendUnique(out, status)
		default:
			return nil, false
		}
	}
	return out, true
}

func queryBoolIsTrueOrInvalid(r *http.Request, key string) bool {
	value := strings.TrimSpace(r.URL.Query().Get(key))
	if value == "" {
		return false
	}
	parsed, err := parseBoolStrict(value)
	return err != nil || parsed
}

func parseBoolStrict(value string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "true":
		return true, nil
	case "false":
		return false, nil
	default:
		return false, errors.New("invalid boolean")
	}
}

func hasNonReadyMediaStatus(r *http.Request) bool {
	statuses := listQuery(r, "media_status")
	for _, status := range statuses {
		if strings.ToUpper(status) != "READY" {
			return true
		}
	}
	return false
}

func appendUnique(values []string, additions ...string) []string {
	seen := make(map[string]bool, len(values)+len(additions))
	for _, value := range values {
		seen[value] = true
	}
	for _, value := range additions {
		if value == "" || seen[value] {
			continue
		}
		values = append(values, value)
		seen[value] = true
	}
	return values
}

func boolPtr(value bool) *bool { return &value }
