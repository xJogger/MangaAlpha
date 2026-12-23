package httpserver

import (
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/xJogger/fake-komga-115/internal/database"
	internalid "github.com/xJogger/fake-komga-115/internal/id"
	"github.com/xJogger/fake-komga-115/internal/kobo"
)

func (s *Server) koboAccountRoutes(r chi.Router) {
	r.Get("/devices", s.koboDeviceList)
	r.Post("/devices", s.koboCreateDevice)
	r.Patch("/devices/{id}", s.koboPatchDevice)
	r.Delete("/devices/{id}", s.koboDeleteDevice)
	r.Post("/devices/{id}/rotate-token", s.koboRotateToken)
	r.Get("/devices/{id}/dismissed", s.koboDeviceDismissedList)
	r.Post("/devices/{id}/dismissed/restore", s.koboDeviceDismissedRestore)
	r.Post("/kobopatch", s.koboPatchWizard)
	r.Post("/preconvert", s.koboPreconvert)
}

func koboPresetDTO(p kobo.ModelPreset) map[string]any {
	return map[string]any{"id": p.ID, "name": p.Name, "width": p.Width, "height": p.Height,
		"isColor": p.IsColor, "preserveOriginal": p.PreserveOriginal}
}

func koboDeviceDTO(d database.KoboDevice, dismissedCount ...int) map[string]any {
	dismissed := 0
	if len(dismissedCount) > 0 && dismissedCount[0] > 0 {
		dismissed = dismissedCount[0]
	}
	ditherMode := strings.ToLower(strings.TrimSpace(d.DitherMode))
	if ditherMode == "" {
		ditherMode = "none"
	}
	out := map[string]any{
		"id": d.ID, "name": d.Name, "tokenPreview": d.TokenPreview, "modelId": d.ModelID,
		"customWidth": d.CustomWidth, "customHeight": d.CustomHeight, "isColor": d.IsColor,
		"readingDirection": d.ReadingDirection, "spreadMode": d.SpreadMode, "cropMargins": d.CropMargins,
		"gamma": d.Gamma, "antiRainbow": d.AntiRainbow, "descreen": d.Descreen, "ditherMode": ditherMode,
		"unreadOnly": d.UnreadOnly, "detectedModel": d.DetectedModel, "lastSyncAt": d.LastSyncAt,
		"matchedPreset": nil, "dismissedCount": dismissed,
	}
	if preset, ok := kobo.MatchDetectedModel(d.DetectedModel); ok {
		out["matchedPreset"] = koboPresetDTO(preset)
	}
	return out
}

func koboDevicesDTO(devices []database.KoboDevice, dismissedCounts ...map[string]int) []map[string]any {
	var counts map[string]int
	if len(dismissedCounts) > 0 {
		counts = dismissedCounts[0]
	}
	out := make([]map[string]any, 0, len(devices))
	for _, d := range devices {
		out = append(out, koboDeviceDTO(d, counts[d.ID]))
	}
	return out
}

func (s *Server) koboDeviceList(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ds, err := s.store.ListKoboDevices(ctx)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	var dismissedCounts map[string]int
	if len(ds) > 0 {
		dismissedCounts, err = s.store.KoboDeviceDismissedCounts(ctx, database.UserIDFromContext(ctx))
		if err != nil {
			s.writeDBError(w, r, err)
			return
		}
	}
	presets := kobo.ModelPresets()
	models := make([]map[string]any, 0, len(presets))
	for _, p := range presets {
		models = append(models, koboPresetDTO(p))
	}
	w.Header().Set("Cache-Control", "private, no-store")
	writeJSON(w, 200, map[string]any{"devices": koboDevicesDTO(ds, dismissedCounts), "models": models, "koboBaseUrl": s.koboBaseURL(r)})
}

type koboDevicePatch struct {
	Name               *string
	ModelID            *string
	CustomWidth        *int
	CustomHeight       *int
	IsColor            *bool
	ReadingDirection   *string
	SpreadMode         *string
	CropMargins        *bool
	Gamma              *float64
	AntiRainbow        *bool
	Descreen           *int
	DitherMode         *string
	UnreadOnly         *bool
	AdoptDetectedModel bool
}

func applyKoboField[T any](dest *T, value *T) {
	if value != nil {
		*dest = *value
	}
}

func (p koboDevicePatch) apply(d *database.KoboDevice) error {
	applyKoboField(&d.Name, p.Name)
	applyKoboField(&d.ModelID, p.ModelID)
	applyKoboField(&d.CustomWidth, p.CustomWidth)
	applyKoboField(&d.CustomHeight, p.CustomHeight)
	applyKoboField(&d.IsColor, p.IsColor)
	applyKoboField(&d.ReadingDirection, p.ReadingDirection)
	applyKoboField(&d.SpreadMode, p.SpreadMode)
	applyKoboField(&d.CropMargins, p.CropMargins)
	applyKoboField(&d.Gamma, p.Gamma)
	applyKoboField(&d.AntiRainbow, p.AntiRainbow)
	applyKoboField(&d.Descreen, p.Descreen)
	applyKoboField(&d.DitherMode, p.DitherMode)
	applyKoboField(&d.UnreadOnly, p.UnreadOnly)
	if p.AdoptDetectedModel {
		preset, ok := kobo.MatchDetectedModel(d.DetectedModel)
		if !ok {
			return errors.New("No matching preset for the detected device model.")
		}
		d.ModelID = preset.ID
	}
	d.Name = strings.TrimSpace(d.Name)
	d.DitherMode = strings.ToLower(strings.TrimSpace(d.DitherMode))
	if d.DitherMode == "" {
		d.DitherMode = "none"
	}
	if d.Name == "" || len(d.Name) > 128 || d.CustomWidth < 0 || d.CustomHeight < 0 ||
		!(d.Gamma >= 0.1 && d.Gamma <= 10) ||
		d.Descreen < 0 || d.Descreen > 100 ||
		(d.DitherMode != "none" && d.DitherMode != "floyd16" && d.DitherMode != "bayer16") ||
		(d.ReadingDirection != "LTR" && d.ReadingDirection != "RTL") ||
		(d.SpreadMode != "split" && d.SpreadMode != "rotate" && d.SpreadMode != "keep") {
		return errors.New("Invalid Kobo device settings.")
	}
	_, err := kobo.ResolveModel(*d)
	return err
}

func newKoboToken() string {
	var random [32]byte
	rand.Read(random[:])
	return base64.RawURLEncoding.EncodeToString(random[:])
}

func (s *Server) koboDeviceWithURL(w http.ResponseWriter, r *http.Request, status int, device database.KoboDevice, token string, dismissedCount ...int) {
	result := koboDeviceDTO(device, dismissedCount...)
	result["syncUrl"] = s.koboBaseURL(r) + "/kobo/" + token
	w.Header().Set("Cache-Control", "private, no-store")
	writeJSON(w, status, result)
}

func (s *Server) koboCreateDevice(w http.ResponseWriter, r *http.Request) {
	var patch koboDevicePatch
	if !decodeJSON(w, r, &patch) {
		return
	}
	device := database.KoboDevice{
		ID: "kobo_" + internalid.NewTSID(), ReadingDirection: "RTL", SpreadMode: "split",
		CropMargins: true, Gamma: 1, Descreen: 0, DitherMode: "none",
		IDFormatVersion: database.KoboDeviceFormatVersionV2,
	}
	if err := patch.apply(&device); err != nil {
		writeError(w, 400, "INVALID_KOBO_DEVICE", err.Error())
		return
	}
	ctx := r.Context()
	token, now := newKoboToken(), time.Now().Unix()
	device.TokenPreview = token[:6]
	_, err := s.store.DB().ExecContext(ctx, `
INSERT INTO kobo_devices(id,user_id,name,token_hash,token_preview,model_id,custom_width,custom_height,is_color,
 reading_direction,spread_mode,crop_margins,gamma,anti_rainbow,descreen,dither_mode,unread_only,id_format_version,created_at,updated_at)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, device.ID, database.UserIDFromContext(ctx),
		device.Name, koboTokenHash(token), device.TokenPreview, device.ModelID, device.CustomWidth, device.CustomHeight,
		device.IsColor, device.ReadingDirection, device.SpreadMode, device.CropMargins, device.Gamma, device.AntiRainbow,
		device.Descreen, device.DitherMode, device.UnreadOnly, database.KoboDeviceFormatVersionV2, now, now)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	s.triggerKoboAutoPreconvertForDevice(database.UserIDFromContext(ctx), device.ID)
	s.koboDeviceWithURL(w, r, 201, device, token)
}

func (s *Server) koboPatchDevice(w http.ResponseWriter, r *http.Request) {
	var patch koboDevicePatch
	if !decodeJSON(w, r, &patch) {
		return
	}
	ctx := r.Context()
	device, err := s.store.KoboDeviceByID(ctx, chi.URLParam(r, "id"))
	if err != nil {
		s.writeKoboItemError(w, r, err)
		return
	}
	if err := patch.apply(&device); err != nil {
		writeError(w, 400, "INVALID_KOBO_DEVICE", err.Error())
		return
	}
	device, err = s.store.UpdateKoboDevice(ctx, device)
	if err != nil {
		s.writeKoboItemError(w, r, err)
		return
	}
	s.triggerKoboAutoPreconvertForDevice(device.UserID, device.ID)
	counts, err := s.store.KoboDeviceDismissedCounts(ctx, device.UserID)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	writeJSON(w, 200, koboDeviceDTO(device, counts[device.ID]))
}

func (s *Server) koboDeleteDevice(w http.ResponseWriter, r *http.Request) {
	if err := s.store.DeleteKoboDevice(r.Context(), chi.URLParam(r, "id")); err != nil {
		s.writeKoboItemError(w, r, err)
		return
	}
	w.WriteHeader(204)
}

func (s *Server) koboRotateToken(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	token := newKoboToken()
	var id string
	err := s.store.DB().QueryRowContext(ctx, `UPDATE kobo_devices SET token_hash=?,token_preview=?,updated_at=?
WHERE user_id=? AND id=? RETURNING id`, koboTokenHash(token), token[:6], time.Now().Unix(),
		database.UserIDFromContext(ctx), chi.URLParam(r, "id")).Scan(&id)
	if err != nil {
		s.writeKoboItemError(w, r, err)
		return
	}
	device, err := s.store.KoboDeviceByID(ctx, id)
	if err != nil {
		s.writeKoboItemError(w, r, err)
		return
	}
	counts, err := s.store.KoboDeviceDismissedCounts(ctx, device.UserID)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	s.koboDeviceWithURL(w, r, 200, device, token, counts[device.ID])
}

func (s *Server) koboDeviceDismissedList(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	items, err := s.store.ListKoboDeviceDismissedItems(ctx, database.UserIDFromContext(ctx), chi.URLParam(r, "id"))
	if err != nil {
		s.writeKoboItemError(w, r, err)
		return
	}
	var comicIDs []string
	for _, item := range items {
		if item.ItemType == "comic" && item.ItemID != "" {
			comicIDs = append(comicIDs, item.ItemID)
		}
	}
	bookMap, _ := s.store.BookPublicIDMap(ctx, comicIDs)
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		itemID := item.ItemID
		if item.ItemType == "comic" {
			itemID = publicIDOr(bookMap, item.ItemID)
		}
		out = append(out, map[string]any{
			"itemType":    item.ItemType,
			"itemId":      itemID,
			"title":       item.Title,
			"seriesTitle": item.SeriesTitle,
			"dismissedAt": item.DismissedAt,
		})
	}
	w.Header().Set("Cache-Control", "private, no-store")
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

func (s *Server) koboDeviceDismissedRestore(w http.ResponseWriter, r *http.Request) {
	var req struct {
		All   bool                            `json:"all"`
		Items []database.KoboDismissedItemRef `json:"items"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	ctx := r.Context()
	if !req.All {
		if len(req.Items) == 0 || len(req.Items) > 500 {
			writeError(w, http.StatusBadRequest, "INVALID_KOBO_RESTORE", "Specify all=true or 1–500 valid dismissed items.")
			return
		}
		for i := range req.Items {
			itemType := strings.TrimSpace(req.Items[i].ItemType)
			itemID := strings.TrimSpace(req.Items[i].ItemID)
			if (itemType != "comic" && itemType != "upload") || itemID == "" {
				writeError(w, http.StatusBadRequest, "INVALID_KOBO_RESTORE", "Each dismissed item requires itemType ('comic' or 'upload') and itemId.")
				return
			}
			if itemType == "comic" {
				if resolved, err := s.store.ResolveBookID(ctx, itemID); err == nil {
					req.Items[i].ItemID = resolved
				} else if !errors.Is(err, sql.ErrNoRows) {
					s.writeDBError(w, r, err)
					return
				}
			}
		}
	}
	deviceID := chi.URLParam(r, "id")
	userID := database.UserIDFromContext(ctx)
	restoredCount, err := s.store.RestoreKoboDeviceDismissedItems(ctx, deviceID, req.All, req.Items)
	if err != nil {
		s.writeKoboItemError(w, r, err)
		return
	}
	if restoredCount > 0 {
		s.triggerKoboAutoPreconvertForDevice(userID, deviceID)
	}
	w.Header().Set("Cache-Control", "private, no-store")
	writeJSON(w, http.StatusOK, map[string]any{"restoredCount": restoredCount})
}

func (s *Server) koboPreconvert(w http.ResponseWriter, r *http.Request) {
	if s.kobo == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	var req struct{ CollectionID, ReadListID string }
	if !decodeJSON(w, r, &req) {
		return
	}
	if (req.CollectionID == "") == (req.ReadListID == "") {
		writeError(w, 400, "INVALID_KOBO_LIST", "Specify exactly one collectionId or readListId.")
		return
	}
	ctx := r.Context()
	var books []database.Book
	var err error
	if req.ReadListID != "" {
		readListID, rErr := s.store.ResolveReadListID(ctx, req.ReadListID)
		if rErr != nil {
			s.writeKoboItemError(w, r, rErr)
			return
		}
		books, _, err = s.store.ReadListBooksPage(ctx, readListID, database.BookQuery{Unpaged: true})
	} else {
		collectionID, cErr := s.store.ResolveCollectionID(ctx, req.CollectionID)
		if cErr != nil {
			s.writeKoboItemError(w, r, cErr)
			return
		}
		var series []database.Series
		series, _, err = s.store.CollectionSeriesPage(ctx, collectionID, database.SeriesQuery{}, true)
		for _, item := range series {
			var batch []database.Book
			batch, _, err = s.store.BooksPage(ctx, database.BookQuery{SeriesID: item.ID, Unpaged: true})
			if err != nil {
				break
			}
			books = append(books, batch...)
		}
	}
	if err != nil {
		s.writeKoboItemError(w, r, err)
		return
	}
	devices, err := s.store.ListKoboDevices(ctx)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	count := 0
	for _, device := range devices {
		n, err := s.kobo.EnqueueComics(ctx, device.ID, books, true)
		if err != nil {
			writeError(w, 503, "KOBO_QUEUE_UNAVAILABLE", "Kobo conversion queue is unavailable.")
			return
		}
		count += n
	}
	writeJSON(w, 202, map[string]int{"queuedCount": count})
}

var koboFirmwareVersion = regexp.MustCompile(`^4\.[0-9]{1,2}\.[0-9]{5}$`)

func (s *Server) koboPatchWizard(w http.ResponseWriter, r *http.Request) {
	var req struct{ FirmwareVersion, APIEndpoint string }
	if !decodeJSON(w, r, &req) {
		return
	}
	_, valid := parseKoboURL(req.APIEndpoint)
	if !koboFirmwareVersion.MatchString(req.FirmwareVersion) || !valid || len(req.APIEndpoint) > 1024 {
		writeError(w, 400, "INVALID_KOBOPATCH", "Use an exact 4.x.xxxxx firmware version and an HTTP(S) endpoint.")
		return
	}
	const stock = "https://storeapi.kobo.com"
	replacement := req.APIEndpoint
	// Long endpoints belong in Kobo eReader.conf. Block the compiled fallback
	// with a reserved DNS name that fits inside the stock string allocation.
	if len(replacement)+1 > len(stock) {
		replacement = "http://kobo.invalid"
	}
	encoded, _ := json.Marshal(replacement)
	quoted := strings.TrimSuffix(string(encoded), `"`) + `\0"`
	yaml := fmt.Sprintf("# Firmware %s — verify the stock string against this exact firmware.\nMangaAlpha offline Store API fallback:\n  - Enabled: no\n  - FindBaseAddressString: %q\n  - ReplaceString:\n      Find: %q\n      Replace: %s\n      MustMatchLength: false\n",
		req.FirmwareVersion, stock, stock, quoted)
	w.Header().Set("Cache-Control", "private, no-store")
	writeJSON(w, 200, map[string]any{
		"yaml": yaml, "configuration": "[OneStoreServices]\napi_endpoint=" + req.APIEndpoint,
		"warning": "实验功能，需手工配置与数据库备份。补丁需要在完全相同的固件上验证。",
		"checklist": []string{
			"通过 USB 备份 .kobo/KoboReader.sqlite 和 .kobo/Kobo/Kobo eReader.conf。",
			"在配置文件的 [OneStoreServices] 节设置 api_endpoint，先验证正常同步。",
			"使用对应固件的 kobopatch，确认可执行文件中的目标字符串唯一，再启用补丁并检查构建日志。",
			"恢复时重装相同版本的原厂固件，卸载实验补丁后恢复配置和数据库备份。",
		},
	})
}

func (s *Server) triggerKoboAutoPreconvertForUser(userID string) {
	if s != nil && s.kobo != nil && strings.TrimSpace(userID) != "" {
		s.kobo.TriggerSyncedWindowForUser(userID)
	}
}

func (s *Server) triggerKoboAutoPreconvertForDevice(userID, deviceID string) {
	if s != nil && s.kobo != nil && strings.TrimSpace(userID) != "" && strings.TrimSpace(deviceID) != "" {
		s.kobo.TriggerSyncedWindowForDevice(userID, deviceID)
	}
}

var koboSettingDefaults = map[string]string{
	"kobo_convert_qps": "1", "kobo_cache_max_gib": "10", "kobo_base_url": "",
	"kobo_upload_max_book_mib": "200", "kobo_upload_user_quota_gib": "5",
	"kobo_offline_compat_enabled": "true", "kobo_compat_host": "",
	kobo.SettingAutoPreconvertEnabled: "true",
}

func normalizeKoboSetting(key, value string) (string, bool) {
	value = strings.TrimSpace(value)
	switch key {
	case "kobo_base_url", "kobo_compat_host":
		if value == "" {
			return "", true
		}
		_, ok := parseKoboURL(value)
		return strings.TrimRight(value, "/"), ok && len(value) <= 1024
	case "kobo_offline_compat_enabled", kobo.SettingAutoPreconvertEnabled:
		flag, err := strconv.ParseBool(value)
		return strconv.FormatBool(flag), err == nil
	case "kobo_convert_qps":
		qps, err := strconv.ParseFloat(value, 64)
		return value, err == nil && qps > 0 && !math.IsInf(qps, 0)
	default:
		unit := int64(koboGiB)
		if key == "kobo_upload_max_book_mib" {
			unit = koboMiB
		}
		n, err := strconv.ParseInt(value, 10, 64)
		return value, err == nil && n > 0 && n <= (math.MaxInt64-koboMultipartOverhead)/unit
	}
}

func (s *Server) koboQueueStatus(w http.ResponseWriter, r *http.Request) {
	if s.kobo == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	status := s.kobo.Queue.Status()
	var active any
	if status.ActiveJob != nil {
		activeMap := map[string]string{"bookId": s.publicBookID(r.Context(), status.ActiveJob.BookID)}
		if status.ActiveJob.BookID != "" && s.store != nil {
			if titles, err := s.store.KoboBookDisplayTitleByID(r.Context(), status.ActiveJob.BookID); err == nil {
				activeMap["bookTitle"] = titles.BookTitle
				activeMap["seriesTitle"] = titles.SeriesTitle
				activeMap["displayTitle"] = titles.DisplayTitle
			}
		}
		active = activeMap
	}
	writeJSON(w, 200, map[string]any{"koboQueue": map[string]any{
		"activeJob": active, "queuedCount": len(status.QueuedJobs), "qps": status.QPS,
		"completedCount": status.CompletedCount, "failedCount": status.FailedCount,
	}})
}
