package httpserver

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/xJogger/fake-komga-115/internal/database"
	internalid "github.com/xJogger/fake-komga-115/internal/id"
	"github.com/xJogger/fake-komga-115/internal/kobo"
)

const (
	koboMiB               = 1 << 20
	koboGiB               = 1 << 30
	koboMultipartOverhead = 1 << 20
)

var errKoboQuota = errors.New("Kobo upload quota exceeded")

type koboUploadAccount struct {
	sync.Mutex
	reconciled bool
}

func (s *Server) koboUploadAccountLock(userID string) *koboUploadAccount {
	value, _ := s.koboUploadAccounts.LoadOrStore(userID, &koboUploadAccount{})
	return value.(*koboUploadAccount)
}

func (s *Server) koboUploadAccount(ctx context.Context) *koboUploadAccount {
	return s.koboUploadAccountLock(database.UserIDFromContext(ctx))
}

// Older uploads recorded only the original EPUB size. Reconcile each
// account's existing files once per server process before using its quota.
func (a *koboUploadAccount) reconcile(ctx context.Context, store *database.Store, service *kobo.Service) error {
	if a.reconciled || service == nil {
		return nil
	}
	uploads, err := store.ListKoboUploads(ctx)
	if err != nil {
		return err
	}
	user := database.UserIDFromContext(ctx)
	for _, u := range uploads {
		var size int64
		for _, stored := range []string{u.FilePath, u.KepubPath, u.CoverPath} {
			info, err := service.StatUpload(u.UserID, stored)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			size += info.Size()
		}
		if size > u.SizeBytes {
			if _, err := store.DB().ExecContext(ctx, `UPDATE kobo_uploads SET size_bytes=? WHERE user_id=? AND id=? AND deleted_at=0`,
				size, user, u.ID); err != nil {
				return err
			}
		}
	}
	a.reconciled = true
	return nil
}

type koboQuotaWriter struct {
	dst       io.Writer
	remaining int64
}

func (w *koboQuotaWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > w.remaining {
		return 0, errKoboQuota
	}
	n, err := w.dst.Write(p)
	w.remaining -= int64(n)
	return n, err
}

func (s *Server) koboUploadLimits(r *http.Request) (maxBook, quota int64) {
	return s.store.Int64Setting(r.Context(), "kobo_upload_max_book_mib", 200) * koboMiB,
		s.store.Int64Setting(r.Context(), "kobo_upload_user_quota_gib", 5) * koboGiB
}

func koboUploadDTO(u database.KoboUpload) map[string]any {
	return map[string]any{
		"id": u.ID, "title": u.Title, "authors": u.Authors, "summary": u.Summary,
		"filename": u.Filename, "sizeBytes": u.SizeBytes, "isKepub": u.IsKepub || u.KepubPath != "",
		"convertToKepub": u.ConvertToKepub, "targetDeviceId": u.TargetDeviceID,
		"progressPercent": u.ProgressPercent, "completed": u.Completed, "hasCover": u.CoverPath != "",
		"createdAt": u.CreatedAt,
	}
}

func (s *Server) koboSendRoutes(r chi.Router) {
	r.Get("/", s.koboSendList)
	r.Post("/upload", s.koboSendUpload)
	r.Post("/upload/init", s.koboSendUploadInit)
	r.Put("/upload/{uploadID}/parts/{partIndex}", s.koboSendUploadPart)
	r.Post("/upload/{uploadID}/complete", s.koboSendUploadComplete)
	r.Delete("/upload/{uploadID}", s.koboSendUploadAbort)
	r.Get("/{id}/cover", s.koboSendCover)
	r.Delete("/{id}", s.koboSendDelete)
}

func (s *Server) koboUploadTempDir() string {
	if s.kobo == nil || s.kobo.UploadsDir == "" {
		return ""
	}
	return filepath.Join(s.kobo.UploadsDir, ".tmp")
}

func sanitizeKoboUploadFilename(raw string) (string, bool) {
	name := filepath.Base(strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/"))
	if name == "" || name == "." || name == ".." || name == "/" || len(name) > 255 ||
		!strings.HasSuffix(strings.ToLower(name), ".epub") || strings.ContainsAny(name, "\x00\r\n") {
		return "", false
	}
	return name, true
}

func (s *Server) koboSendList(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	account := s.koboUploadAccount(ctx)
	account.Lock()
	err := account.reconcile(ctx, s.store, s.kobo)
	account.Unlock()
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	uploads, err := s.store.ListKoboUploads(ctx)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	devices, err := s.store.ListKoboDevices(ctx)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	maxBook, quota := s.koboUploadLimits(r)
	out := make([]map[string]any, 0, len(uploads))
	var used int64
	for _, u := range uploads {
		out = append(out, koboUploadDTO(u))
		used += u.SizeBytes
	}
	w.Header().Set("Cache-Control", "private, no-store")
	writeJSON(w, 200, map[string]any{
		"uploads": out, "usedBytes": used, "quotaBytes": quota, "maxBookBytes": maxBook,
		"devices": koboDevicesDTO(devices),
	})
}

func (s *Server) koboSendUpload(w http.ResponseWriter, r *http.Request) {
	if s.kobo == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	ctx := r.Context()
	account := s.koboUploadAccount(ctx)
	account.Lock()
	defer account.Unlock()
	if ctx.Err() != nil {
		return
	}
	if err := account.reconcile(ctx, s.store, s.kobo); err != nil {
		s.writeDBError(w, r, err)
		return
	}
	maxBook, quota := s.koboUploadLimits(r)
	used, err := s.store.UserKoboUploadBytes(ctx)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	if used >= quota {
		writeError(w, 413, "KOBO_QUOTA_EXCEEDED", "Kobo upload quota exceeded.")
		return
	}
	limit := min(maxBook, quota-used)
	r.Body = http.MaxBytesReader(w, r.Body, limit+koboMultipartOverhead)
	multipart, err := r.MultipartReader()
	if err != nil {
		writeError(w, 400, "INVALID_EPUB_UPLOAD", "Expected a multipart EPUB upload.")
		return
	}

	userID := database.UserIDFromContext(ctx)
	u := database.KoboUpload{ID: internalid.NewTSID(), ConvertToKepub: true}
	dir, err := s.kobo.CreateUploadDir(userID, u.ID)
	if err != nil {
		writeError(w, 500, "KOBO_UPLOAD_STORAGE", "Cannot prepare Kobo upload storage.")
		return
	}
	published := false
	defer func() {
		if !published {
			if err := os.RemoveAll(dir); err != nil {
				s.logger.Warn("Cannot clean up failed Kobo upload")
			}
		}
	}()

	relDir := path.Join(userID, u.ID)
	original := filepath.Join(dir, "book.epub")
	for {
		part, err := multipart.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			koboUploadReadError(w, err)
			return
		}
		if part.FormName() == "file" {
			name, ok := sanitizeKoboUploadFilename(part.FileName())
			if u.FilePath != "" || !ok {
				writeError(w, 400, "INVALID_EPUB_UPLOAD", "Choose one .epub or .kepub.epub file.")
				return
			}
			u.Filename = name
			u.FilePath = path.Join(relDir, "book.epub")
			f, err := os.OpenFile(original, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			if err != nil {
				writeError(w, 500, "KOBO_UPLOAD_STORAGE", "Cannot write Kobo upload.")
				return
			}
			var copyErr error
			u.SizeBytes, copyErr = io.Copy(f, io.LimitReader(part, limit))
			closeErr := f.Close()
			var extra int64
			if copyErr == nil && u.SizeBytes == limit {
				extra, copyErr = io.CopyN(io.Discard, part, 1)
				if errors.Is(copyErr, io.EOF) {
					copyErr = nil
				}
			}
			if extra > 0 {
				if limit < maxBook {
					writeError(w, 413, "KOBO_QUOTA_EXCEEDED", "Kobo upload quota exceeded.")
				} else {
					writeError(w, 413, "KOBO_BOOK_TOO_LARGE", "EPUB exceeds the configured book size limit.")
				}
				return
			}
			if copyErr != nil || closeErr != nil {
				koboUploadReadError(w, errors.Join(copyErr, closeErr))
				return
			}
			continue
		}

		value, err := io.ReadAll(io.LimitReader(part, 257))
		if err != nil {
			koboUploadReadError(w, err)
			return
		}
		if len(value) > 256 {
			writeError(w, 400, "INVALID_EPUB_UPLOAD", "Invalid upload form field.")
			return
		}
		switch part.FormName() {
		case "targetDeviceId":
			u.TargetDeviceID = strings.TrimSpace(string(value))
		case "convertToKepub":
			u.ConvertToKepub, err = strconv.ParseBool(string(value))
			if err != nil {
				writeError(w, 400, "INVALID_EPUB_UPLOAD", "Invalid KePub conversion preference.")
				return
			}
		default:
			writeError(w, 400, "INVALID_EPUB_UPLOAD", "Unknown upload form field.")
			return
		}
	}
	if u.FilePath == "" {
		writeError(w, 400, "INVALID_EPUB_UPLOAD", "EPUB file is required.")
		return
	}
	published = s.finalizeKoboUpload(w, r, u, dir, relDir, original, used, quota)
}

func (s *Server) finalizeKoboUpload(w http.ResponseWriter, r *http.Request, u database.KoboUpload, dir, relDir, original string, used, quota int64) bool {
	ctx := r.Context()
	if u.TargetDeviceID != "" {
		if _, err := s.store.KoboDeviceByID(ctx, u.TargetDeviceID); err != nil {
			s.writeKoboItemError(w, r, err)
			return false
		}
	}
	meta, err := kobo.ExtractEPUBMetadata(original)
	if err != nil {
		writeError(w, 400, "INVALID_EPUB_UPLOAD", "Cannot read EPUB metadata.")
		return false
	}
	u.Title, u.Authors, u.Summary, u.Language = meta.Title, strings.Join(meta.Authors, ", "), meta.Summary, meta.Language
	if strings.TrimSpace(u.Title) == "" {
		u.Title = strings.TrimSuffix(u.Filename, filepath.Ext(u.Filename))
	}
	u.IsKepub = meta.IsAlreadyKepub || strings.HasSuffix(strings.ToLower(u.Filename), ".kepub.epub")
	switch http.DetectContentType(meta.Cover) {
	case "image/jpeg", "image/png", "image/gif", "image/webp", "image/bmp":
		coverBytes := int64(len(meta.Cover))
		if coverBytes > quota-used-u.SizeBytes {
			writeError(w, 413, "KOBO_QUOTA_EXCEEDED", "Kobo upload quota exceeded.")
			return false
		}
		u.CoverPath = path.Join(relDir, "cover")
		if err := os.WriteFile(filepath.Join(dir, "cover"), meta.Cover, 0o600); err != nil {
			writeError(w, 500, "KOBO_UPLOAD_STORAGE", "Cannot save the EPUB cover.")
			return false
		}
		u.SizeBytes += coverBytes
	}
	if u.ConvertToKepub && !u.IsKepub {
		u.KepubPath = path.Join(relDir, "book.kepub.epub")
		out, err := os.OpenFile(filepath.Join(dir, "book.kepub.epub"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			writeError(w, 500, "KOBO_UPLOAD_STORAGE", "Cannot write converted EPUB.")
			return false
		}
		budget := quota - used - u.SizeBytes
		bounded := &koboQuotaWriter{dst: out, remaining: budget}
		err = kobo.WriteTextKepub(ctx, original, bounded)
		closeErr := out.Close()
		var pathErr *os.PathError
		switch {
		case errors.Is(err, errKoboQuota):
			writeError(w, 413, "KOBO_QUOTA_EXCEEDED", "Kobo upload quota exceeded.")
			return false
		case closeErr != nil || errors.As(err, &pathErr):
			writeError(w, 500, "KOBO_UPLOAD_STORAGE", "Cannot write converted EPUB.")
			return false
		case err != nil:
			writeError(w, 422, "KOBO_CONVERSION_FAILED", "Cannot convert the EPUB to KePub.")
			return false
		}
		u.SizeBytes += budget - bounded.remaining
	}
	u.CreatedAt = time.Now().Unix()
	if err := s.insertKoboUpload(r, u, quota); err != nil {
		if errors.Is(err, errKoboQuota) {
			writeError(w, 413, "KOBO_QUOTA_EXCEEDED", "Kobo upload quota exceeded.")
		} else {
			s.writeKoboItemError(w, r, err)
		}
		return false
	}
	writeJSON(w, 201, koboUploadDTO(u))
	return true
}

func (s *Server) koboSendUploadInit(w http.ResponseWriter, r *http.Request) {
	if s.kobo == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	tempDir := s.koboUploadTempDir()

	var req struct {
		Filename       string             `json:"filename"`
		TotalBytes     int64              `json:"totalBytes"`
		ChunkBytes     int64              `json:"chunkBytes"`
		ConvertToKepub flexibleUploadBool `json:"convertToKepub"`
		TargetDeviceID string             `json:"targetDeviceId"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	name, ok := sanitizeKoboUploadFilename(req.Filename)
	if !ok {
		writeError(w, 400, "INVALID_EPUB_UPLOAD", "Choose one .epub or .kepub.epub file.")
		return
	}
	if req.TotalBytes <= 0 {
		writeError(w, 400, "INVALID_EPUB_UPLOAD", "EPUB file size must be positive.")
		return
	}
	targetDeviceID := strings.TrimSpace(req.TargetDeviceID)
	if len(targetDeviceID) > 256 {
		writeError(w, 400, "INVALID_EPUB_UPLOAD", "Invalid target device.")
		return
	}

	ctx := r.Context()
	if targetDeviceID != "" {
		if _, err := s.store.KoboDeviceByID(ctx, targetDeviceID); err != nil {
			s.writeKoboItemError(w, r, err)
			return
		}
	}

	userID := database.UserIDFromContext(ctx)
	account := s.koboUploadAccountLock(userID)
	account.Lock()
	defer account.Unlock()
	if ctx.Err() != nil {
		return
	}
	if err := account.reconcile(ctx, s.store, s.kobo); err != nil {
		s.writeDBError(w, r, err)
		return
	}
	maxBook, quota := s.koboUploadLimits(r)
	used, err := s.store.UserKoboUploadBytes(ctx)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	chunkStore := s.chunkUploadStore()
	pending := chunkStore.pendingBytesForUser(chunkUploadKindKobo, userID, chunkStore.now())
	if quota > 0 && (used >= quota || pending >= quota-used || req.TotalBytes > quota-used-pending) {
		writeError(w, 413, "KOBO_QUOTA_EXCEEDED", "Kobo upload quota exceeded.")
		return
	}
	if req.TotalBytes > maxBook {
		writeError(w, 413, "KOBO_BOOK_TOO_LARGE", "EPUB exceeds the configured book size limit.")
		return
	}

	convertToKepub := true
	if req.ConvertToKepub.set {
		convertToKepub = req.ConvertToKepub.value
	}
	sess := &chunkUploadSession{
		kind:           chunkUploadKindKobo,
		userID:         userID,
		filename:       name,
		totalBytes:     req.TotalBytes,
		chunkBytes:     normalizeChunkUploadBytes(req.ChunkBytes),
		convertToKepub: convertToKepub,
		targetDeviceID: targetDeviceID,
	}
	if err := chunkStore.create(tempDir, sess); err != nil {
		if errors.Is(err, errChunkSessionLimit) {
			writeError(w, http.StatusTooManyRequests, "UPLOAD_TOO_MANY_SESSIONS", "Too many concurrent upload sessions.")
			return
		}
		writeError(w, 500, "KOBO_UPLOAD_STORAGE", "Cannot prepare Kobo upload storage.")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"uploadId":   sess.id,
		"chunkBytes": sess.chunkBytes,
	})
}

func (s *Server) koboSendUploadPart(w http.ResponseWriter, r *http.Request) {
	if s.kobo == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	s.handleChunkUploadPart(w, r, chunkUploadKindKobo, func(w http.ResponseWriter, _ int64) {
		writeError(w, http.StatusRequestEntityTooLarge, "KOBO_UPLOAD_TOO_LARGE", "Kobo upload exceeds the allowed request size.")
	})
}

func (s *Server) koboSendUploadComplete(w http.ResponseWriter, r *http.Request) {
	if s.kobo == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	var req struct {
		ConvertToKepub flexibleUploadBool `json:"convertToKepub"`
		TargetDeviceID *string            `json:"targetDeviceId"`
	}
	if err := decodeOptionalJSON(w, r, &req); err != nil {
		if writeMaxBytesError(w, err) {
			return
		}
		writeError(w, 400, "INVALID_EPUB_UPLOAD", "Invalid upload completion options.")
		return
	}
	var overrideTargetDeviceID string
	if req.TargetDeviceID != nil {
		overrideTargetDeviceID = strings.TrimSpace(*req.TargetDeviceID)
		if len(overrideTargetDeviceID) > 256 {
			writeError(w, 400, "INVALID_EPUB_UPLOAD", "Invalid target device.")
			return
		}
	}

	uploadID := chi.URLParam(r, "uploadID")
	sess, ok := s.chunkUploadStore().consumeForComplete(w, r, chunkUploadKindKobo, uploadID)
	if !ok {
		return
	}
	defer func() {
		_ = os.RemoveAll(sess.dir)
	}()

	convertToKepub := sess.convertToKepub
	if req.ConvertToKepub.set {
		convertToKepub = req.ConvertToKepub.value
	}
	targetDeviceID := sess.targetDeviceID
	if req.TargetDeviceID != nil {
		targetDeviceID = overrideTargetDeviceID
	}

	ctx := r.Context()
	account := s.koboUploadAccount(ctx)
	account.Lock()
	defer account.Unlock()
	if ctx.Err() != nil {
		return
	}
	if err := account.reconcile(ctx, s.store, s.kobo); err != nil {
		s.writeDBError(w, r, err)
		return
	}
	maxBook, quota := s.koboUploadLimits(r)
	used, err := s.store.UserKoboUploadBytes(ctx)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	if used >= quota || sess.totalBytes > quota-used {
		writeError(w, 413, "KOBO_QUOTA_EXCEEDED", "Kobo upload quota exceeded.")
		return
	}
	if sess.totalBytes > maxBook {
		writeError(w, 413, "KOBO_BOOK_TOO_LARGE", "EPUB exceeds the configured book size limit.")
		return
	}

	userID := database.UserIDFromContext(ctx)
	u := database.KoboUpload{
		ID:             internalid.NewTSID(),
		Filename:       sess.filename,
		TargetDeviceID: targetDeviceID,
		ConvertToKepub: convertToKepub,
		SizeBytes:      sess.totalBytes,
	}
	dir, err := s.kobo.CreateUploadDir(userID, u.ID)
	if err != nil {
		writeError(w, 500, "KOBO_UPLOAD_STORAGE", "Cannot prepare Kobo upload storage.")
		return
	}
	published := false
	defer func() {
		if !published {
			if err := os.RemoveAll(dir); err != nil {
				s.logger.Warn("Cannot clean up failed Kobo upload")
			}
		}
	}()

	relDir := path.Join(userID, u.ID)
	original := filepath.Join(dir, "book.epub")
	u.FilePath = path.Join(relDir, "book.epub")
	if err := moveStagedFile(sess.partPath, original); err != nil {
		writeError(w, 500, "KOBO_UPLOAD_STORAGE", "Cannot finalize Kobo upload file.")
		return
	}
	published = s.finalizeKoboUpload(w, r, u, dir, relDir, original, used, quota)
}

func (s *Server) koboSendUploadAbort(w http.ResponseWriter, r *http.Request) {
	if s.kobo == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	s.handleChunkUploadAbort(w, r, chunkUploadKindKobo)
}

func koboUploadReadError(w http.ResponseWriter, err error) {
	var maxErr *http.MaxBytesError
	var pathErr *os.PathError
	switch {
	case errors.As(err, &maxErr):
		writeError(w, 413, "KOBO_UPLOAD_TOO_LARGE", "Kobo upload exceeds the allowed request size.")
	case errors.As(err, &pathErr):
		writeError(w, 500, "KOBO_UPLOAD_STORAGE", "Cannot write Kobo upload.")
	default:
		writeError(w, 400, "INVALID_EPUB_UPLOAD", "Incomplete multipart upload.")
	}
}

func (s *Server) insertKoboUpload(r *http.Request, u database.KoboUpload, quota int64) error {
	ctx := r.Context()
	userID := database.UserIDFromContext(ctx)
	// The aggregate check and insert run in a single SQLite write statement.
	res, err := s.store.DB().ExecContext(ctx, `
INSERT INTO kobo_uploads(id,user_id,target_device_id,filename,title,authors,summary,language,file_path,kepub_path,cover_path,
 size_bytes,is_kepub,convert_to_kepub,created_at,updated_at)
SELECT ?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?
WHERE (?='' OR EXISTS (SELECT 1 FROM kobo_devices WHERE user_id=? AND id=?))
  AND (SELECT COALESCE(SUM(size_bytes),0) FROM kobo_uploads WHERE user_id=? AND deleted_at=0)<=?`,
		u.ID, userID, u.TargetDeviceID, u.Filename, u.Title, u.Authors, u.Summary, u.Language, u.FilePath,
		u.KepubPath, u.CoverPath, u.SizeBytes, u.IsKepub, u.ConvertToKepub, u.CreatedAt, u.CreatedAt,
		u.TargetDeviceID, userID, u.TargetDeviceID, userID, quota-u.SizeBytes)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil || n > 0 {
		return err
	}
	if u.TargetDeviceID != "" {
		if _, err := s.store.KoboDeviceByID(ctx, u.TargetDeviceID); err != nil {
			return err
		}
	}
	return errKoboQuota
}

func (s *Server) koboSendCover(w http.ResponseWriter, r *http.Request) {
	u, err := s.store.KoboUploadByID(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.writeKoboItemError(w, r, err)
		return
	}
	if u.DeletedAt != 0 || u.CoverPath == "" {
		http.NotFound(w, r)
		return
	}
	s.serveKoboUpload(w, r, u.UserID, u.CoverPath, "", "")
}

func (s *Server) koboSendDelete(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	account := s.koboUploadAccount(ctx)
	account.Lock()
	defer account.Unlock()
	u, err := s.store.KoboUploadByID(ctx, chi.URLParam(r, "id"))
	if err != nil {
		s.writeKoboItemError(w, r, err)
		return
	}
	if s.kobo == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if err := s.kobo.RemoveUploadFiles(u.UserID, u.ID, u.FilePath, u.KepubPath, u.CoverPath); err != nil {
		writeError(w, 500, "KOBO_UPLOAD_STORAGE", "Cannot remove Kobo upload files. Retry deletion to finish cleanup.")
		return
	}
	if u.DeletedAt == 0 {
		// Once the files are gone, finish releasing quota even if the client disconnected.
		commitCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := s.store.SoftDeleteKoboUpload(commitCtx, u.ID); err != nil && !errors.Is(err, sql.ErrNoRows) {
			s.writeDBError(w, r, err)
			return
		}
	}
	w.WriteHeader(204)
}
