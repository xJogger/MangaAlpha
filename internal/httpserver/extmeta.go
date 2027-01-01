package httpserver

// INVARIANT(§1.1, §5.1)

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/extmeta"
	"github.com/xJogger/fake-komga-115/internal/netguard"
)

const (
	maxMetadataUploadFileBytes int64 = 10 << 30
	maxHTTPMetadataUploadBytes int64 = maxMetadataUploadFileBytes + (2 << 20) // 10 GiB upload + multipart framing
	maxUploadFormFieldBytes    int64 = 64 << 10
	metadataUploadTempPrefix         = ".fk115-upload-part-"
)

func (s *Server) metadataUploadTempDir() string {
	return filepath.Join(s.runtime.DataDir, "extmeta", "tmp")
}

func cleanupMetadataTempDir(dir string) error {
	if dir == "" {
		return nil
	}
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var cleanupErr error
	for _, entry := range entries {
		switch {
		case entry.Type().IsRegular() && strings.HasPrefix(entry.Name(), metadataUploadTempPrefix):
			if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
				cleanupErr = errors.Join(cleanupErr, err)
			}
		case entry.Type().IsDir() && strings.HasPrefix(entry.Name(), chunkUploadSessionPrefix):
			if err := os.RemoveAll(filepath.Join(dir, entry.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
				cleanupErr = errors.Join(cleanupErr, err)
			}
		}
	}
	return cleanupErr
}

// CleanupMetadataUploads removes upload files left by an interrupted server.
// Call it during startup, before accepting requests.
func (s *Server) CleanupMetadataUploads() error {
	var cleanupErr error
	if err := cleanupMetadataTempDir(s.metadataUploadTempDir()); err != nil {
		cleanupErr = errors.Join(cleanupErr, err)
	}
	if s.kobo != nil && s.kobo.UploadsDir != "" {
		if err := cleanupChunkSessionDirs(s.koboUploadTempDir()); err != nil {
			cleanupErr = errors.Join(cleanupErr, err)
		}
	}
	return cleanupErr
}

func (s *Server) metadataRoutes(r chi.Router) {
	r.Post("/metadata/chain-reminder/dismiss", s.dismissMetadataChainReminder)
	r.Head("/metadata/export-duplicates-log", s.exportDuplicatesAuditLog)
	r.Get("/metadata/export-duplicates-log", s.exportDuplicatesAuditLog)
	r.Post("/metadata/export-duplicates-log", s.exportDuplicatesAuditLog)
	r.Head("/metadata/export-comicinfo-zip", s.exportComicInfoZip)
	r.Get("/metadata/export-comicinfo-zip", s.exportComicInfoZip)
	r.Post("/metadata/export-comicinfo-zip", s.exportComicInfoZip)
	r.Group(func(r chi.Router) {
		r.Use(s.requireMetadata)
		r.Get("/metadata/overview", s.metadataOverview)
		r.Post("/metadata/repos", s.subscribeMetadataRepo)
		r.Post("/metadata/repos/{repoID}/refresh", s.refreshMetadataRepo)
		r.Delete("/metadata/repos/{repoID}", s.deleteMetadataRepo)
		r.Get("/metadata/sources", s.listMetadataSources)
		r.Get("/metadata/sources/{sourceID}", s.getMetadataSource)
		r.Post("/metadata/sources/upload", s.uploadMetadataSource)
		r.Post("/metadata/sources/upload/init", s.initMetadataSourceChunkUpload)
		r.Put("/metadata/sources/upload/{uploadID}/parts/{partIndex}", s.putMetadataSourceChunkPart)
		r.Post("/metadata/sources/upload/{uploadID}/complete", s.completeMetadataSourceChunkUpload)
		r.Delete("/metadata/sources/upload/{uploadID}", s.abortMetadataSourceChunkUpload)
		r.Post("/metadata/sources", s.addMetadataSource)
		r.Put("/metadata/sources/{sourceID}", s.updateMetadataSource)
		r.Delete("/metadata/sources/{sourceID}", s.deleteMetadataSource)
		r.Post("/metadata/sources/{sourceID}/sync", s.startMetadataSync)
		r.Post("/metadata/sources/{sourceID}/refresh-titles", s.refreshMetadataTitles)
		r.Post("/metadata/sources/{sourceID}/refresh-authors", s.refreshMetadataAuthors)
		r.Post("/metadata/sources/{sourceID}/tag-dict/upload", s.uploadMetadataTagDictionary)
		r.Post("/metadata/sources/{sourceID}/tag-dict/sync", s.startMetadataTagDictionarySync)
		r.Get("/metadata/syncs", s.listMetadataSyncs)
		r.Put("/libraries/{libraryID}/metadata-sources", s.setLibraryMetadataSources)
		r.Post("/metadata/scrape", s.startMetadataScrape)
		r.Get("/metadata/scrape-runs", s.listMetadataScrapes)
		r.Post("/metadata/scrape-runs/{runID}/cancel", s.cancelMetadataScrape)
		r.Get("/series/{seriesID}/metadata/candidates", s.metadataCandidates)
		r.Post("/series/{seriesID}/metadata/bind", s.bindMetadata)
		r.Delete("/series/{seriesID}/metadata/bind", s.clearMetadataBinding)
		r.Get("/metadata/sources/{sourceID}/entries/{entryID}/cover", s.metadataEntryCover)
		r.Post("/metadata/mappings/export", s.exportCommunityMappings)
		r.Post("/metadata/export-library-source", s.exportLibraryMetadataSource)
		r.Post("/metadata/convert-library-source", s.convertLibraryMetadataSource)
		s.registerMangaBakaAdminRoutes(r)
	})
}

func (s *Server) requireMetadata(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		if s.metadata == nil {
			writeError(w, http.StatusServiceUnavailable, "METADATA_UNAVAILABLE", "Metadata service is unavailable.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) metadataError(w http.ResponseWriter, err error) {
	var netErr net.Error
	var maxBytesErr *http.MaxBytesError
	switch {
	case errors.Is(err, netguard.ErrCellularConfirmRequired):
		writeCellularConfirmation(w)
	case errors.As(err, &maxBytesErr):
		writeError(w, http.StatusRequestEntityTooLarge, "UPLOAD_TOO_LARGE", "Uploaded metadata file exceeds the size limit.")
	case errors.Is(err, sql.ErrNoRows), errors.Is(err, extmeta.ErrEntryNotFound):
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Metadata item not found.")
	case errors.Is(err, extmeta.ErrSSRFBlocked):
		writeError(w, http.StatusBadRequest, "METADATA_SSRF_BLOCKED", extmeta.DescribeError(err))
	case errors.Is(err, extmeta.ErrInvalidProxyURL):
		writeError(w, http.StatusBadRequest, "INVALID_PROXY_URL", extmeta.DescribeError(err))
	case errors.Is(err, extmeta.ErrInvalidManifest):
		writeError(w, http.StatusBadRequest, "INVALID_METADATA_MANIFEST", extmeta.DescribeError(err))
	case errors.Is(err, extmeta.ErrUnsupportedSchema):
		writeError(w, http.StatusBadRequest, "INVALID_METADATA_FORMAT", "Uploaded file is not a supported offline metadata SQLite database.")
	case errors.Is(err, extmeta.ErrInvalidImage):
		writeError(w, http.StatusBadRequest, "INVALID_METADATA_IMAGE", "Cover image format is invalid or unsupported.")
	case errors.Is(err, extmeta.ErrInvalidConfig):
		writeError(w, http.StatusBadRequest, "INVALID_METADATA_CONFIG", "Invalid metadata configuration.")
	case errors.Is(err, extmeta.ErrNoReadySources):
		writeError(w, http.StatusBadRequest, "NO_READY_METADATA_SOURCES", err.Error())
	case errors.Is(err, extmeta.ErrBusy):
		writeError(w, http.StatusConflict, "METADATA_BUSY", "A metadata task is already running.")
	case errors.Is(err, extmeta.ErrUnavailable), errors.Is(err, extmeta.ErrCircuitOpen):
		writeError(w, http.StatusServiceUnavailable, "METADATA_UNAVAILABLE", "Metadata source is unavailable.")
	case errors.Is(err, context.Canceled):
		writeError(w, 499, "REQUEST_CANCELED", "Request canceled.")
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		writeError(w, http.StatusGatewayTimeout, "REQUEST_TIMEOUT", extmeta.DescribeError(err))
	case errors.Is(err, extmeta.ErrRemoteMetadata):
		writeError(w, http.StatusBadGateway, "METADATA_UPSTREAM_FAILED", extmeta.DescribeError(err))
	case errors.Is(err, extmeta.ErrNegativeCached):
		writeError(w, http.StatusBadGateway, "METADATA_UPSTREAM_FAILED", "Could not fetch upstream metadata.")
	default:
		writeError(w, http.StatusInternalServerError, "METADATA_FAILED", "Metadata operation failed.")
	}
}

func (s *Server) metadataResult(w http.ResponseWriter, status int, data any, err error) {
	if err != nil {
		s.metadataError(w, err)
		return
	}
	if status == http.StatusNoContent {
		w.WriteHeader(status)
		return
	}
	writeJSON(w, status, data)
}

func (s *Server) metadataOverview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	repos, err := s.store.ListMetadataRepos(ctx)
	if err != nil {
		s.metadataError(w, err)
		return
	}
	sources, err := s.store.ListMetadataSources(ctx, "")
	if err != nil {
		s.metadataError(w, err)
		return
	}
	chains, err := s.store.ListAllLibraryMetadataChains(ctx)
	if err != nil {
		s.metadataError(w, err)
		return
	}
	states, err := s.store.ListAllLibraryMetadataChainStates(ctx)
	if err != nil {
		s.metadataError(w, err)
		return
	}
	libMap := s.libraryPublicIDMap(ctx)
	publicChains := make(map[string][]database.LibraryMetadataSource, len(chains))
	for internalLibID, items := range chains {
		pubLibID := publicIDOr(libMap, internalLibID)
		mapped := make([]database.LibraryMetadataSource, len(items))
		for i, item := range items {
			item.LibraryID = publicIDOr(libMap, item.LibraryID)
			mapped[i] = item
		}
		publicChains[pubLibID] = mapped
	}
	publicStates := make(map[string]database.LibraryMetadataChainState, len(states))
	for internalLibID, st := range states {
		pubLibID := publicIDOr(libMap, internalLibID)
		st.LibraryID = publicIDOr(libMap, st.LibraryID)
		publicStates[pubLibID] = st
	}
	defaultChain, err := s.store.GetDefaultMetadataChain(ctx)
	if err != nil {
		s.metadataError(w, err)
		return
	}
	if defaultChain == nil {
		defaultChain = []string{}
	}
	var archive bangumi.ArchiveStatus
	if s.bangumi != nil {
		archive = s.bangumi.ArchiveStatus()
	}
	syncs, online := s.metadata.Syncs(), s.metadata.OnlineEnrichStatus()
	mbStatus, _ := s.metadata.MangaBakaStatus(ctx)
	writeJSON(w, http.StatusOK, map[string]any{
		"recommendedRepoUrl": extmeta.RecommendedRepoURL,
		"libraryChainStates": publicStates, "archive": archive, "mangabaka": mbStatus,
		"repos": repos, "sources": s.metadata.SourceViews(ctx, sources), "libraryChains": publicChains,
		"defaultChain": defaultChain,
		"syncs":        syncs, "activeSyncs": syncs, "scrapeRuns": s.publicExtMetaScrapeRuns(ctx, s.metadata.ScrapeRuns()),
		"onlineEnrich": online, "onlineEnrichStatus": online,
	})
}

func (s *Server) listMetadataSources(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sources, err := s.store.ListMetadataSources(ctx, strings.TrimSpace(r.URL.Query().Get("kind")))
	if err != nil {
		s.metadataError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"sources": s.metadata.SourceViews(ctx, sources),
	})
}

func (s *Server) getMetadataSource(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	src, err := s.store.GetMetadataSource(ctx, chi.URLParam(r, "sourceID"))
	if err != nil {
		s.metadataError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.metadata.SourceView(ctx, src))
}

func (s *Server) refreshMetadataTitles(w http.ResponseWriter, r *http.Request) {
	count, err := s.metadata.RefreshGalleryTitles(r.Context(), extmeta.GalleryTitleRefreshOptions{SourceID: chi.URLParam(r, "sourceID")})
	s.metadataResult(w, http.StatusOK, map[string]int{"updated": count}, err)
}

func (s *Server) refreshMetadataAuthors(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DryRun bool `json:"dryRun"`
	}
	if err := decodeOptionalJSON(w, r, &req); err != nil {
		if writeMaxBytesError(w, err) {
			return
		}
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	}
	if !req.DryRun {
		if raw := strings.TrimSpace(r.URL.Query().Get("dryRun")); raw != "" {
			parsed, valid := parseUploadBool(raw)
			if !valid {
				writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "Invalid dryRun parameter.")
				return
			}
			req.DryRun = parsed
		}
	}
	res, err := s.metadata.RefreshGalleryAuthors(r.Context(), extmeta.GalleryAuthorRefreshOptions{
		SourceID: chi.URLParam(r, "sourceID"),
		DryRun:   req.DryRun,
	})
	s.metadataResult(w, http.StatusOK, res, err)
}

func (s *Server) startMetadataTagDictionarySync(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Force         bool `json:"force"`
		AllowCellular bool `json:"allowCellular"`
	}
	if !decodeOptionalJSONOrWriteError(w, r, &req) {
		return
	}
	run, err := s.metadata.StartGalleryDictionarySync(offlineDownloadContext(r, req.AllowCellular), chi.URLParam(r, "sourceID"), req.Force)
	s.metadataResult(w, http.StatusAccepted, run, err)
}

func (s *Server) uploadMetadataTagDictionary(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, extmeta.MaxTagDictionaryUploadBytes+(64<<10))
	if err := r.ParseMultipartForm(2 << 20); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			s.metadataError(w, err)
		} else {
			s.metadataError(w, extmeta.ErrInvalidConfig)
		}
		return
	}
	defer func() { _ = r.MultipartForm.RemoveAll() }()
	uploads := r.MultipartForm.File["file"]
	if len(uploads) != 1 || len(r.MultipartForm.File) != 1 {
		s.metadataError(w, extmeta.ErrInvalidConfig)
		return
	}
	upload := uploads[0]
	if upload.Size > extmeta.MaxTagDictionaryUploadBytes {
		s.metadataError(w, &http.MaxBytesError{Limit: extmeta.MaxTagDictionaryUploadBytes})
		return
	}
	name := strings.ToLower(upload.Filename)
	if !strings.HasSuffix(name, ".json") && !strings.HasSuffix(name, ".json.gz") {
		s.metadataError(w, extmeta.ErrInvalidConfig)
		return
	}
	file, err := upload.Open()
	if err != nil {
		s.metadataError(w, err)
		return
	}
	defer file.Close()
	src, err := s.metadata.UploadGalleryDictionary(r.Context(), chi.URLParam(r, "sourceID"), file)
	if err != nil {
		s.metadataError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.metadata.SourceView(r.Context(), src))
}

func (s *Server) subscribeMetadataRepo(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL string `json:"url"`
	}
	if decodeJSON(w, r, &req) {
		repo, err := s.metadata.SubscribeRepo(r.Context(), req.URL)
		s.metadataResult(w, http.StatusCreated, repo, err)
	}
}

func (s *Server) refreshMetadataRepo(w http.ResponseWriter, r *http.Request) {
	repo, err := s.metadata.RefreshRepo(r.Context(), chi.URLParam(r, "repoID"))
	s.metadataResult(w, http.StatusOK, repo, err)
}

func (s *Server) deleteMetadataRepo(w http.ResponseWriter, r *http.Request) {
	s.metadataResult(w, http.StatusNoContent, nil, s.metadata.DeleteRepo(r.Context(), chi.URLParam(r, "repoID")))
}

func (s *Server) addMetadataSource(w http.ResponseWriter, r *http.Request) {
	req := struct {
		database.MetadataSource
		ImportCovers *bool `json:"importCovers"`
	}{MetadataSource: database.MetadataSource{Enabled: true}}
	if decodeJSON(w, r, &req) {
		src, err := s.metadata.AddConfiguredSource(r.Context(), req.MetadataSource, req.ImportCovers)
		if err != nil {
			s.metadataError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, s.metadata.SourceView(r.Context(), src))
	}
}

func (s *Server) updateMetadataSource(w http.ResponseWriter, r *http.Request) {
	var req extmeta.SourceConfig
	if decodeJSON(w, r, &req) {
		src, err := s.metadata.UpdateSourceConfig(r.Context(), chi.URLParam(r, "sourceID"), req)
		if err != nil {
			s.metadataError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, s.metadata.SourceView(r.Context(), src))
	}
}

func (s *Server) uploadMetadataSource(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxHTTPMetadataUploadBytes)
	mr, err := r.MultipartReader()
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "Expected multipart/form-data upload.")
		return
	}

	fields := make(map[string]string)
	var uploadFilename, tempFilePath string
	defer func() {
		if tempFilePath != "" {
			_ = os.Remove(tempFilePath)
		}
	}()
	readError := func(err error) {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) || r.Context().Err() != nil {
			s.metadataError(w, err)
			return
		}
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "Invalid multipart upload.")
	}

	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			readError(err)
			return
		}
		name := part.FormName()
		switch name {
		case "file":
			if tempFilePath != "" || part.FileName() == "" {
				writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "Expected exactly one file part.")
				return
			}
			uploadFilename = sanitizeUploadFilename(part.FileName())
			tempDir := s.metadataUploadTempDir()
			if err := os.MkdirAll(tempDir, 0o700); err != nil {
				s.metadataError(w, err)
				return
			}
			tmp, err := os.CreateTemp(tempDir, metadataUploadTempPrefix+"*")
			if err != nil {
				s.metadataError(w, err)
				return
			}
			tempFilePath = tmp.Name()
			size, copyErr := io.Copy(tmp, io.LimitReader(part, maxMetadataUploadFileBytes+1))
			closeErr := tmp.Close()
			if copyErr != nil {
				var pathErr *os.PathError
				if errors.As(copyErr, &pathErr) {
					s.metadataError(w, copyErr)
				} else {
					readError(copyErr)
				}
				return
			}
			if closeErr != nil {
				s.metadataError(w, closeErr)
				return
			}
			if size > maxMetadataUploadFileBytes {
				s.metadataError(w, &http.MaxBytesError{Limit: maxMetadataUploadFileBytes})
				return
			}
		case "importCovers", "sourceId", "name", "description", "kind", "enabled", "tagDictSourceId", "tagDisplayMode", "titleMode", "autoUpdate":
			if _, duplicate := fields[name]; duplicate || part.FileName() != "" {
				writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "Invalid or repeated multipart field.")
				return
			}
			data, err := io.ReadAll(io.LimitReader(part, maxUploadFormFieldBytes+1))
			if err != nil {
				readError(err)
				return
			}
			if int64(len(data)) > maxUploadFormFieldBytes {
				writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "Multipart form field exceeds size limit.")
				return
			}
			fields[name] = strings.TrimSpace(string(data))
		default:
			writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "Unknown multipart field.")
			return
		}
	}
	// NextPart stops at the closing delimiter. Drain any epilogue so the
	// request size limit still applies to the entire body.
	if _, err := io.Copy(io.Discard, r.Body); err != nil {
		readError(err)
		return
	}
	if tempFilePath == "" {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "Missing uploaded metadata file.")
		return
	}
	sourceID, cfg, err := buildMetadataUploadConfig(r, uploadFilename, fields)
	if err != nil {
		s.metadataError(w, err)
		return
	}

	s.importUploadedMetadataFile(w, r, sourceID, uploadFilename, tempFilePath, cfg)
}

func buildMetadataUploadConfig(r *http.Request, uploadFilename string, fields map[string]string) (string, extmeta.SourceConfig, error) {
	if kind := fields["kind"]; kind != "" && kind != extmeta.KindOfflineSQLite {
		return "", extmeta.SourceConfig{}, extmeta.ErrInvalidConfig
	}
	sourceID := strings.TrimSpace(r.URL.Query().Get("sourceId"))
	if id, supplied := fields["sourceId"]; supplied {
		if sourceID != "" && id != sourceID {
			return "", extmeta.SourceConfig{}, extmeta.ErrInvalidConfig
		}
		sourceID = id
	}
	var cfg extmeta.SourceConfig
	if name := fields["name"]; name != "" {
		cfg.Name = &name
	} else if sourceID == "" {
		name := defaultUploadSourceName(uploadFilename)
		cfg.Name = &name
	}
	if v := fields["description"]; v != "" {
		cfg.Description = &v
	}
	if v, ok := fields["enabled"]; ok {
		enabled, valid := parseUploadBool(v)
		if !valid {
			return "", extmeta.SourceConfig{}, extmeta.ErrInvalidConfig
		}
		cfg.Enabled = &enabled
	}
	if v, ok := fields["importCovers"]; ok {
		enabled, valid := parseUploadBool(v)
		if !valid {
			return "", extmeta.SourceConfig{}, extmeta.ErrInvalidConfig
		}
		cfg.ImportCovers = &enabled
	}
	// An omitted field preserves the binding. A present empty field clears it.
	if tagDictSourceID, hasTagDictField := fields["tagDictSourceId"]; hasTagDictField {
		cfg.TagDictSourceID = &tagDictSourceID
	}
	if v, ok := fields["titleMode"]; ok {
		cfg.TitleMode = &v
	}
	if v, ok := fields["tagDisplayMode"]; ok {
		cfg.TagDisplayMode = &v
	}
	if v := fields["autoUpdate"]; v != "" {
		cfg.AutoUpdate = &v
	}
	return sourceID, cfg, nil
}

func (s *Server) importUploadedMetadataFile(w http.ResponseWriter, r *http.Request, sourceID, uploadFilename, filePath string, cfg extmeta.SourceConfig) {
	f, err := os.Open(filePath)
	if err != nil {
		s.metadataError(w, err)
		return
	}
	defer f.Close()
	src, err := s.metadata.ImportConfiguredSQLite(r.Context(), sourceID, uploadFilename, f, cfg, nil)
	if err != nil {
		s.metadataError(w, err)
		return
	}
	status := http.StatusOK
	if sourceID == "" {
		status = http.StatusCreated
	}
	writeJSON(w, status, s.metadata.SourceView(r.Context(), src))
}

func (s *Server) initMetadataSourceChunkUpload(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Filename   string `json:"filename"`
		TotalBytes int64  `json:"totalBytes"`
		ChunkBytes int64  `json:"chunkBytes"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	rawName := strings.TrimSpace(req.Filename)
	if rawName == "" {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "Filename is required.")
		return
	}
	if req.TotalBytes <= 0 {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "totalBytes must be positive.")
		return
	}
	if req.TotalBytes > maxMetadataUploadFileBytes {
		s.metadataError(w, &http.MaxBytesError{Limit: maxMetadataUploadFileBytes})
		return
	}

	sess := &chunkUploadSession{
		kind:       chunkUploadKindMetadata,
		userID:     database.UserIDFromContext(r.Context()),
		filename:   sanitizeUploadFilename(rawName),
		totalBytes: req.TotalBytes,
		chunkBytes: normalizeChunkUploadBytes(req.ChunkBytes),
	}
	if err := s.chunkUploadStore().create(s.metadataUploadTempDir(), sess); err != nil {
		if errors.Is(err, errChunkSessionLimit) {
			writeError(w, http.StatusTooManyRequests, "UPLOAD_TOO_MANY_SESSIONS", "Too many concurrent upload sessions.")
			return
		}
		s.metadataError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"uploadId":   sess.id,
		"chunkBytes": sess.chunkBytes,
	})
}

func (s *Server) putMetadataSourceChunkPart(w http.ResponseWriter, r *http.Request) {
	s.handleChunkUploadPart(w, r, chunkUploadKindMetadata, func(w http.ResponseWriter, limit int64) {
		s.metadataError(w, &http.MaxBytesError{Limit: limit})
	})
}

func (s *Server) completeMetadataSourceChunkUpload(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SourceID        *string            `json:"sourceId"`
		Name            *string            `json:"name"`
		Description     *string            `json:"description"`
		Kind            *string            `json:"kind"`
		Enabled         flexibleUploadBool `json:"enabled"`
		ImportCovers    flexibleUploadBool `json:"importCovers"`
		TagDictSourceID *string            `json:"tagDictSourceId"`
		TagDisplayMode  *string            `json:"tagDisplayMode"`
		TitleMode       *string            `json:"titleMode"`
		AutoUpdate      *string            `json:"autoUpdate"`
	}
	if err := decodeOptionalJSON(w, r, &req); err != nil {
		if errors.Is(err, extmeta.ErrInvalidConfig) {
			s.metadataError(w, extmeta.ErrInvalidConfig)
			return
		}
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			s.metadataError(w, err)
			return
		}
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	}

	fields := make(map[string]string)
	if req.SourceID != nil {
		if id := strings.TrimSpace(*req.SourceID); id != "" {
			fields["sourceId"] = id
		}
	}
	if req.Name != nil {
		fields["name"] = strings.TrimSpace(*req.Name)
	}
	if req.Description != nil {
		fields["description"] = strings.TrimSpace(*req.Description)
	}
	if req.Kind != nil {
		fields["kind"] = strings.TrimSpace(*req.Kind)
	}
	if req.Enabled.set {
		fields["enabled"] = strconv.FormatBool(req.Enabled.value)
	}
	if req.ImportCovers.set {
		fields["importCovers"] = strconv.FormatBool(req.ImportCovers.value)
	}
	if req.TagDictSourceID != nil {
		fields["tagDictSourceId"] = strings.TrimSpace(*req.TagDictSourceID)
	}
	if req.TagDisplayMode != nil {
		fields["tagDisplayMode"] = strings.TrimSpace(*req.TagDisplayMode)
	}
	if req.TitleMode != nil {
		fields["titleMode"] = strings.TrimSpace(*req.TitleMode)
	}
	if req.AutoUpdate != nil {
		fields["autoUpdate"] = strings.TrimSpace(*req.AutoUpdate)
	}

	// Pre-validate completion parameters before consuming the staged session so
	// 400 errors leave the uploaded parts intact for retry.
	if _, _, err := buildMetadataUploadConfig(r, "", fields); err != nil {
		s.metadataError(w, err)
		return
	}

	uploadID := chi.URLParam(r, "uploadID")
	sess, ok := s.chunkUploadStore().consumeForComplete(w, r, chunkUploadKindMetadata, uploadID)
	if !ok {
		return
	}
	defer func() {
		_ = os.RemoveAll(sess.dir)
	}()

	sourceID, cfg, err := buildMetadataUploadConfig(r, sess.filename, fields)
	if err != nil {
		s.metadataError(w, err)
		return
	}
	s.importUploadedMetadataFile(w, r, sourceID, sess.filename, sess.partPath, cfg)
}

func (s *Server) abortMetadataSourceChunkUpload(w http.ResponseWriter, r *http.Request) {
	s.handleChunkUploadAbort(w, r, chunkUploadKindMetadata)
}

func sanitizeUploadFilename(raw string) string {
	cleaned := strings.NewReplacer("\x00", "", "\r", "", "\n", "").Replace(strings.TrimSpace(raw))
	base := path.Base(strings.ReplaceAll(cleaned, "\\", "/"))
	if base == "" || base == "." || base == ".." || base == "/" {
		return "upload.sqlite"
	}
	return base
}

func defaultUploadSourceName(filename string) string {
	name := strings.TrimSpace(filename)
	for _, ext := range []string{".zstd", ".zst", ".gzip", ".gz", ".zip", ".sqlite3", ".sqlite", ".db"} {
		if strings.HasSuffix(strings.ToLower(name), ext) {
			name = name[:len(name)-len(ext)]
		}
	}
	name = strings.TrimSpace(name)
	if name == "" || name == "." {
		return "Uploaded SQLite Metadata"
	}
	return name
}

func parseUploadBool(raw string) (value, valid bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true, true
	case "0", "false", "no", "off":
		return false, true
	default:
		return false, false
	}
}

func (s *Server) deleteMetadataSource(w http.ResponseWriter, r *http.Request) {
	s.metadataResult(w, http.StatusNoContent, nil, s.metadata.DeleteSource(r.Context(), chi.URLParam(r, "sourceID")))
}

func (s *Server) startMetadataSync(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Force         bool `json:"force"`
		AllowCellular bool `json:"allowCellular"`
	}
	if !decodeOptionalJSONOrWriteError(w, r, &req) {
		return
	}
	run, err := s.metadata.StartSourceSync(offlineDownloadContext(r, req.AllowCellular), chi.URLParam(r, "sourceID"), req.Force)
	s.metadataResult(w, http.StatusAccepted, run, err)
}

func (s *Server) listMetadataSyncs(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"syncs": s.metadata.Syncs()})
}

func (s *Server) setLibraryMetadataSources(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SourceIDs []string `json:"sourceIds"`
	}
	if decodeJSON(w, r, &req) {
		ctx := r.Context()
		internalID, err := s.store.ResolveLibraryID(ctx, chi.URLParam(r, "libraryID"))
		if err != nil {
			s.metadataError(w, err)
			return
		}
		chain, err := s.metadata.SetLibrarySources(ctx, internalID, req.SourceIDs)
		if err != nil {
			s.metadataError(w, err)
			return
		}
		state, err := s.store.GetLibraryMetadataChainState(ctx, internalID)
		pubLibID := s.publicLibraryID(ctx, internalID)
		if err == nil {
			if lib, lErr := s.store.LibraryBasic(ctx, internalID); lErr == nil {
				if !lib.Enabled {
					state.NeedsRematch = false
				}
				pubLibID = lib.PublicID()
			}
			state.LibraryID = pubLibID
		}
		for i := range chain {
			chain[i].LibraryID = pubLibID
		}
		s.metadataResult(w, http.StatusOK, map[string]any{"sources": chain, "chainState": state}, err)
	}
}

func (s *Server) dismissMetadataChainReminder(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	var req struct {
		LibraryID string `json:"libraryId"`
	}
	if err := decodeOptionalJSON(w, r, &req); err != nil {
		if writeMaxBytesError(w, err) {
			return
		}
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	}
	ctx := r.Context()
	libID := strings.TrimSpace(req.LibraryID)
	if libID != "" {
		resolved, err := s.store.ResolveLibraryID(ctx, libID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				writeError(w, http.StatusNotFound, "NOT_FOUND", "Library not found.")
				return
			}
			s.writeDBError(w, r, err)
			return
		}
		libID = resolved
	}
	if err := s.store.DismissMetadataChainReminder(ctx, libID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Library not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"dismissed": true,
		"libraryId": s.publicLibraryID(ctx, libID),
	})
}

func (s *Server) startMetadataScrape(w http.ResponseWriter, r *http.Request) {
	var req struct {
		LibraryID   string   `json:"libraryId"`
		LibraryIDs  []string `json:"libraryIds"`
		Mode        string   `json:"mode"`
		AllowOnline bool     `json:"allowOnline"`
	}
	if decodeJSON(w, r, &req) {
		ctx := r.Context()
		if len(req.LibraryIDs) > 0 {
			resolved, err := s.store.ResolveLibraryIDs(ctx, req.LibraryIDs)
			if err != nil {
				s.metadataError(w, err)
				return
			}
			req.LibraryIDs = resolved
		} else if trimmed := strings.TrimSpace(req.LibraryID); trimmed != "" {
			if resolved, err := s.store.ResolveLibraryID(ctx, trimmed); err == nil {
				req.LibraryID = resolved
			} else if !errors.Is(err, sql.ErrNoRows) {
				s.metadataError(w, err)
				return
			}
		}
		run, err := s.metadata.StartMultiScrape(ctx, req.LibraryID, req.Mode, req.AllowOnline, req.LibraryIDs)
		if err == nil {
			run = s.publicExtMetaScrapeRun(ctx, run)
		}
		s.metadataResult(w, http.StatusAccepted, run, err)
	}
}

func (s *Server) listMetadataScrapes(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"runs":         s.publicExtMetaScrapeRuns(r.Context(), s.metadata.ScrapeRuns()),
		"onlineEnrich": s.metadata.OnlineEnrichStatus(),
	})
}

func (s *Server) cancelMetadataScrape(w http.ResponseWriter, r *http.Request) {
	s.metadataResult(w, http.StatusNoContent, nil, s.metadata.CancelScrape(chi.URLParam(r, "runID")))
}

func (s *Server) metadataCandidates(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	seriesID, err := s.store.ResolveSeriesID(ctx, chi.URLParam(r, "seriesID"))
	if err != nil {
		s.metadataError(w, err)
		return
	}
	query := r.URL.Query()
	sourceID := query.Get("sourceId")
	if sourceID == "" {
		sourceID = "bangumi"
	}
	hits, err := s.metadata.SearchCandidates(ctx, seriesID, sourceID, query.Get("q"))
	s.metadataResult(w, http.StatusOK, hits, err)
}

func (s *Server) bindMetadata(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SourceID string `json:"sourceId"`
		EntryID  string `json:"entryId"`
	}
	if decodeJSON(w, r, &req) {
		ctx := r.Context()
		seriesID, err := s.store.ResolveSeriesID(ctx, chi.URLParam(r, "seriesID"))
		if err != nil {
			s.metadataError(w, err)
			return
		}
		meta, err := s.metadata.BindSeriesExternal(ctx, seriesID, req.SourceID, req.EntryID, "manual")
		if err == nil {
			meta.SeriesID = s.publicSeriesID(ctx, seriesID)
		}
		s.metadataResult(w, http.StatusOK, meta, err)
	}
}

func (s *Server) clearMetadataBinding(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	seriesID, err := s.store.ResolveSeriesID(ctx, chi.URLParam(r, "seriesID"))
	if err != nil {
		s.metadataError(w, err)
		return
	}
	meta, err := s.metadata.ClearSeriesExternal(ctx, seriesID)
	if err == nil {
		meta.SeriesID = s.publicSeriesID(ctx, seriesID)
	}
	s.metadataResult(w, http.StatusOK, meta, err)
}

func (s *Server) metadataEntryCover(w http.ResponseWriter, r *http.Request) {
	data, mediaType, err := s.metadata.EntryCover(r.Context(), chi.URLParam(r, "sourceID"), chi.URLParam(r, "entryID"))
	if err != nil {
		s.metadataError(w, err)
		return
	}
	w.Header().Set("Content-Type", mediaType)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	_, _ = w.Write(data)
}

func (s *Server) exportCommunityMappings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		database.MappingExportFilter
		Filter  *database.MappingExportFilter `json:"filter"`
		Preview bool                          `json:"preview"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Filter != nil {
		req.MappingExportFilter = *req.Filter
	}
	if len(req.MappingExportFilter.LibraryIDs) > 0 {
		resolved, err := s.store.ResolveLibraryIDs(r.Context(), req.MappingExportFilter.LibraryIDs)
		if err != nil {
			s.metadataError(w, err)
			return
		}
		req.MappingExportFilter.LibraryIDs = resolved
	}
	req.Preview = req.Preview || strings.EqualFold(r.URL.Query().Get("preview"), "true")
	export, err := s.metadata.ExportCommunityMappings(r.Context(), req.MappingExportFilter, req.Preview)
	if err != nil || req.Preview {
		s.metadataResult(w, http.StatusOK, export, err)
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Content-Disposition", `attachment; filename="metadata-mappings.ndjson"`)
	w.Header().Set("Content-Length", strconv.Itoa(len(export.NDJSON)))
	_, _ = w.Write(export.NDJSON)
}

func (s *Server) metadataExportSemaphore() chan struct{} {
	s.metadataExportSemOnce.Do(func() {
		if s.metadataExportSem == nil {
			s.metadataExportSem = make(chan struct{}, 1)
		}
	})
	return s.metadataExportSem
}

func (s *Server) acquireMetadataExportSlot(w http.ResponseWriter) (func(), bool) {
	sem := s.metadataExportSemaphore()
	select {
	case sem <- struct{}{}:
		return func() { <-sem }, true
	default:
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Retry-After", "10")
		writeError(w, http.StatusTooManyRequests, "EXPORT_IN_PROGRESS", "已有元数据导出任务正在进行，请稍后重试。")
		return nil, false
	}
}

func (s *Server) exportLibraryMetadataSource(w http.ResponseWriter, r *http.Request) {
	var req struct {
		LibraryIDs             []string `json:"libraryIds"`
		CoverMode              string   `json:"coverMode"`
		CoverQuality           string   `json:"coverQuality"`
		IncludeReadingProgress bool     `json:"includeReadingProgress"`
		SourceName             string   `json:"sourceName"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	ctx := r.Context()
	coverMode, err := extmeta.NormalizeExportCoverMode(req.CoverMode)
	if err != nil {
		s.metadataError(w, err)
		return
	}
	coverQuality, err := extmeta.NormalizeExportCoverQuality(req.CoverQuality)
	if err != nil {
		s.metadataError(w, err)
		return
	}
	releaseExportSlot, ok := s.acquireMetadataExportSlot(w)
	if !ok {
		return
	}
	defer releaseExportSlot()
	if len(req.LibraryIDs) > 0 {
		resolved, err := s.store.ResolveLibraryIDs(ctx, req.LibraryIDs)
		if err != nil {
			s.metadataError(w, err)
			return
		}
		req.LibraryIDs = resolved
	}

	tmpDir := s.metadataUploadTempDir()
	if err := os.MkdirAll(tmpDir, 0o700); err != nil {
		s.metadataError(w, err)
		return
	}
	tmpFile, err := os.CreateTemp(tmpDir, metadataUploadTempPrefix+"export-*.sqlite")
	if err != nil {
		s.metadataError(w, err)
		return
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Close()
	defer func() {
		_ = os.Remove(tmpPath)
		_ = os.Remove(tmpPath + "-wal")
		_ = os.Remove(tmpPath + "-shm")
	}()

	stats, err := s.metadata.ExportLibraryToSQLite(ctx, tmpPath, extmeta.LibraryExportOptions{
		LibraryIDs:             req.LibraryIDs,
		CoverMode:              coverMode,
		CoverQuality:           coverQuality,
		IncludeReadingProgress: req.IncludeReadingProgress,
		ProgressUserID:         database.UserIDFromContext(ctx),
	})
	if err != nil {
		s.metadataError(w, err)
		return
	}

	f, err := os.Open(tmpPath)
	if err != nil {
		s.metadataError(w, err)
		return
	}
	defer f.Close()

	filename := "mangaalpha-library-meta-" + time.Now().UTC().Format("20060102-150405") + ".sqlite"
	w.Header().Set("Content-Type", "application/vnd.sqlite3")
	w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)
	w.Header().Set("Content-Length", strconv.FormatInt(stats.FileSize, 10))
	w.Header().Set("X-MangaAlpha-Series-Count", strconv.FormatInt(stats.SeriesCount, 10))
	w.Header().Set("X-MangaAlpha-Book-Count", strconv.FormatInt(stats.BookCount, 10))
	w.Header().Set("X-MangaAlpha-Cover-Count", strconv.FormatInt(stats.CoverCount, 10))
	w.Header().Set("X-MangaAlpha-Progress-Count", strconv.FormatInt(stats.ProgressCount, 10))
	_, _ = io.Copy(w, f)
}

func (s *Server) convertLibraryMetadataSource(w http.ResponseWriter, r *http.Request) {
	var req struct {
		LibraryIDs             []string `json:"libraryIds"`
		CoverMode              string   `json:"coverMode"`
		CoverQuality           string   `json:"coverQuality"`
		IncludeReadingProgress bool     `json:"includeReadingProgress"`
		SourceName             string   `json:"sourceName"`
		PinToTop               *bool    `json:"pinToTop"`
		TargetLibraryIDs       []string `json:"targetLibraryIds"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	ctx := r.Context()
	coverMode, err := extmeta.NormalizeExportCoverMode(req.CoverMode)
	if err != nil {
		s.metadataError(w, err)
		return
	}
	coverQuality, err := extmeta.NormalizeExportCoverQuality(req.CoverQuality)
	if err != nil {
		s.metadataError(w, err)
		return
	}
	releaseExportSlot, ok := s.acquireMetadataExportSlot(w)
	if !ok {
		return
	}
	defer releaseExportSlot()
	if len(req.LibraryIDs) > 0 {
		resolved, err := s.store.ResolveLibraryIDs(ctx, req.LibraryIDs)
		if err != nil {
			s.metadataError(w, err)
			return
		}
		req.LibraryIDs = resolved
	}
	if len(req.TargetLibraryIDs) > 0 {
		resolved, err := s.store.ResolveLibraryIDs(ctx, req.TargetLibraryIDs)
		if err != nil {
			s.metadataError(w, err)
			return
		}
		req.TargetLibraryIDs = resolved
	}
	pinToTop := true
	if req.PinToTop != nil {
		pinToTop = *req.PinToTop
	}
	res, err := s.metadata.ConvertLibraryToSource(ctx, extmeta.ConvertLibrarySourceOptions{
		LibraryExportOptions: extmeta.LibraryExportOptions{
			LibraryIDs:             req.LibraryIDs,
			CoverMode:              coverMode,
			CoverQuality:           coverQuality,
			IncludeReadingProgress: req.IncludeReadingProgress,
			ProgressUserID:         database.UserIDFromContext(ctx),
		},
		SourceName:       req.SourceName,
		PinToTop:         pinToTop,
		TargetLibraryIDs: req.TargetLibraryIDs,
	})
	s.metadataResult(w, http.StatusCreated, res, err)
}

func parseExportLibraryIDsQuery(r *http.Request) []string {
	q := r.URL.Query()
	var out []string
	for _, raw := range q["libraryIds"] {
		for _, part := range strings.Split(raw, ",") {
			if id := strings.TrimSpace(part); id != "" {
				out = append(out, id)
			}
		}
	}
	for _, raw := range q["libraryId"] {
		if id := strings.TrimSpace(raw); id != "" {
			out = append(out, id)
		}
	}
	return out
}

// exportDuplicatesAuditLog streams a UTF-8 duplicate manga audit log across physical
// libraries (strictly excluding virtual union libraries, zero archive unpacking, zero catalog writes).
// All preflight validation, concurrency gating, and report computation finish before writing 200 headers.
func (s *Server) exportDuplicatesAuditLog(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()

	var libraryIDs []string
	if r.Method == http.MethodPost {
		var req struct {
			LibraryIDs []string `json:"libraryIds"`
		}
		if err := decodeOptionalJSON(w, r, &req); err != nil {
			var maxBytesErr *http.MaxBytesError
			if errors.As(err, &maxBytesErr) {
				s.metadataError(w, err)
				return
			}
			writeError(w, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
			return
		}
		libraryIDs = req.LibraryIDs
	} else {
		libraryIDs = parseExportLibraryIDsQuery(r)
	}

	releaseExportSlot, ok := s.acquireMetadataExportSlot(w)
	if !ok {
		return
	}
	defer releaseExportSlot()

	if len(libraryIDs) > 0 {
		resolved, err := s.store.ResolveLibraryIDs(ctx, libraryIDs)
		if err != nil {
			s.writeDBError(w, r, err)
			return
		}
		libraryIDs = resolved
	}

	libs, err := s.store.ListPhysicalLibraries(ctx, libraryIDs)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}

	filename := "mangaalpha-duplicates-" + time.Now().UTC().Format("20060102-150405") + ".txt"
	if r.Method == http.MethodHead {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-MangaAlpha-Scanned-Libraries", strconv.Itoa(len(libs)))
		w.WriteHeader(http.StatusOK)
		return
	}

	report, err := s.store.BuildDuplicateAuditReport(ctx, database.DuplicateExportOptions{
		LibraryIDs: libraryIDs,
	})
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-MangaAlpha-Scanned-Libraries", strconv.Itoa(len(report.ScannedLibraries)))
	w.Header().Set("X-MangaAlpha-Series-Duplicate-Groups", strconv.Itoa(len(report.SeriesGroups)))
	w.Header().Set("X-MangaAlpha-Book-Duplicate-Groups", strconv.Itoa(len(report.BookGroups)))
	w.Header().Set("X-MangaAlpha-Reclaimable-Bytes", strconv.FormatInt(report.TotalReclaimableBytes, 10))
	w.WriteHeader(http.StatusOK)
	_ = database.FormatDuplicateAuditReport(w, report)
}

// exportComicInfoZip streams a ZIP archive of standard ComicInfo.xml files and root manifest.json
// purely from SQLite metadata tables (strictly excluding virtual union libraries, zero archive
// unpacking, zero catalog writes, peak memory < 16 MiB).
// All parameter, library, concurrency, and temp-file preflight checks finish before writing 200 headers.
func (s *Server) exportComicInfoZip(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()

	var (
		rawScope   string
		libraryIDs []string
	)
	if r.Method == http.MethodPost {
		var req struct {
			Scope      string   `json:"scope"`
			LibraryIDs []string `json:"libraryIds"`
		}
		if err := decodeOptionalJSON(w, r, &req); err != nil {
			var maxBytesErr *http.MaxBytesError
			if errors.As(err, &maxBytesErr) {
				s.metadataError(w, err)
				return
			}
			writeError(w, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
			return
		}
		rawScope = req.Scope
		libraryIDs = req.LibraryIDs
	} else {
		rawScope = r.URL.Query().Get("scope")
		libraryIDs = parseExportLibraryIDsQuery(r)
	}

	scope, err := extmeta.NormalizeComicInfoExportScope(rawScope)
	if err != nil {
		s.metadataError(w, err)
		return
	}

	releaseExportSlot, ok := s.acquireMetadataExportSlot(w)
	if !ok {
		return
	}
	defer releaseExportSlot()

	if len(libraryIDs) > 0 {
		resolved, err := s.store.ResolveLibraryIDs(ctx, libraryIDs)
		if err != nil {
			s.writeDBError(w, r, err)
			return
		}
		libraryIDs = resolved
	}

	tmpDir := s.metadataUploadTempDir()
	filename := "mangaalpha-comicinfo-" + time.Now().UTC().Format("20060102-150405") + ".zip"
	if r.Method == http.MethodHead {
		libs, err := s.store.ListPhysicalLibraries(ctx, libraryIDs)
		if err != nil {
			s.writeDBError(w, r, err)
			return
		}
		if tmpDir != "" {
			if err := os.MkdirAll(tmpDir, 0o700); err != nil {
				s.metadataError(w, err)
				return
			}
			probe, err := os.CreateTemp(tmpDir, metadataUploadTempPrefix+"comicinfo-probe-*.tmp")
			if err != nil {
				s.metadataError(w, err)
				return
			}
			probePath := probe.Name()
			_ = probe.Close()
			_ = os.Remove(probePath)
		}
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-MangaAlpha-Scanned-Libraries", strconv.Itoa(len(libs)))
		w.WriteHeader(http.StatusOK)
		return
	}

	headersWritten := false
	_, err = extmeta.ExportComicInfoZip(ctx, s.store, w, extmeta.ComicInfoExportOptions{
		Scope:      scope,
		LibraryIDs: libraryIDs,
		TempDir:    tmpDir,
		OnReady: func() {
			headersWritten = true
			w.Header().Set("Content-Type", "application/zip")
			w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusOK)
		},
	})
	if err != nil && !headersWritten {
		var pathErr *os.PathError
		if errors.Is(err, extmeta.ErrInvalidConfig) || errors.Is(err, extmeta.ErrUnavailable) || errors.As(err, &pathErr) {
			s.metadataError(w, err)
			return
		}
		s.writeDBError(w, r, err)
		return
	}
}
