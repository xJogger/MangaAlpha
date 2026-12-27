package httpserver

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"image"
	"image/color"
	"image/png"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/cd2watch"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/extmeta"
	"github.com/xJogger/fake-komga-115/internal/feedback"
	"github.com/xJogger/fake-komga-115/internal/fswatch"
	"github.com/xJogger/fake-komga-115/internal/gdrive"
	"github.com/xJogger/fake-komga-115/internal/ingest"
	"github.com/xJogger/fake-komga-115/internal/kobo"
	"github.com/xJogger/fake-komga-115/internal/maintenance"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
	"github.com/xJogger/fake-komga-115/internal/pagefavorites"
	"github.com/xJogger/fake-komga-115/internal/pipeline"
	"github.com/xJogger/fake-komga-115/internal/remotemount"
	"github.com/xJogger/fake-komga-115/internal/scanner"
	"github.com/xJogger/fake-komga-115/internal/thumbnail"
	"github.com/xJogger/fake-komga-115/internal/updater"
	"github.com/xJogger/fake-komga-115/internal/upgrade"
	"github.com/xJogger/fake-komga-115/internal/webdav"
)

//go:embed static/web_*.html static/web.css static/ui static/reader_dist static/mangaalpha-bangumi.user.js
var staticFiles embed.FS

type Server struct {
	store                 *database.Store
	client                *oneonefive.Client
	webdav                *webdav.Manager
	gdrive                *gdrive.Manager
	remoteMount           *remotemount.Manager
	bangumi               *bangumi.Service
	metadata              *extmeta.Manager
	scanner               *scanner.Manager
	ingest                *ingest.Coordinator
	pipelines             *pipeline.Manager
	cache                 *cache.Manager
	cacheUsage            adminCacheUsage
	archive               *archive.Service
	pageFavorites         *pagefavorites.Service
	thumbs                *thumbnail.Service
	covers                *thumbnail.BatchManager
	tasks                 *maintenance.Manager
	diag                  *diagnostics.Recorder
	telemetryMetrics      *diagnostics.TelemetryMetrics
	updater               *updater.Service
	feedback              *feedback.Service
	feedbackSubmitSem     chan struct{}
	metadataExportSem     chan struct{}
	metadataExportSemOnce sync.Once
	pprofCaptureSem       chan struct{}
	pprofCaptureSemOnce   sync.Once
	logger                *slog.Logger
	router                chi.Router
	web                   *template.Template
	runtime               RuntimeInfo
	runtimeMu             sync.RWMutex
	runtimePort           int
	onPortChange          func(ctx context.Context, newPort int) error
	sse                   *sseHub
	progressThrottler     *sseProgressThrottler
	trustedProxies        *trustedProxyChecker
	authLimiter           *authRateLimiter
	bgmOAuthStates        *bangumiOAuthStateStore
	gdriveOAuthStates     *gdriveOAuthStateStore
	agentAuth             *agentAuthStore

	placeholder                     []byte
	opdsIndexSem                    chan struct{}
	kobo                            *kobo.Service
	koboSettingsMu                  sync.Mutex
	koboUploadAccounts              sync.Map // user ID -> *koboUploadAccount
	koboHints                       chan struct{}
	chunkUploads                    *chunkUploadStore
	chunkUploadsOnce                sync.Once
	clientConnSeenMu                sync.Mutex
	clientConnSeen                  map[string]time.Time
	clientConnNewWindows            map[string]clientConnWindow
	fsWatch                         *fswatch.Manager
	cd2Watch                        *cd2watch.Subscriber
	upgradeGate                     *upgrade.Gate
	remoteMountAllowLoopbackForTest bool
}

var (
	ErrPortManaged        = errors.New("listen port is managed by the runtime environment")
	ErrPortInUse          = errors.New("listen port is already in use")
	ErrPortInvalid        = errors.New("listen port must be between 1024 and 65535")
	ErrServerShuttingDown = errors.New("server is shutting down")
)

type RuntimeInfo struct {
	DataDir        string
	Host           string
	Port           int
	PortManagedBy  string
	TrustedProxies string
}

func New(
	store *database.Store,
	client *oneonefive.Client,
	scanManager *scanner.Manager,
	cacheManager *cache.Manager,
	archiveService *archive.Service,
	thumbnailService *thumbnail.Service,
	coverManager *thumbnail.BatchManager,
	maintenanceManager *maintenance.Manager,
	runtimeInfo RuntimeInfo,
	logger *slog.Logger,
) *Server {
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	s := &Server{
		store: store, client: client, webdav: webdav.NewManager(),
		scanner: scanManager, cache: cacheManager,
		archive: archiveService, thumbs: thumbnailService, covers: coverManager,
		tasks:             maintenanceManager,
		runtime:           runtimeInfo,
		runtimePort:       runtimeInfo.Port,
		logger:            logger,
		sse:               newSSEHub(),
		progressThrottler: newSSEProgressThrottler(scanner.DefaultProgressThrottleInterval, nil),
		trustedProxies:    newTrustedProxyChecker(runtimeInfo.TrustedProxies),
		authLimiter:       newAuthRateLimiter(),
		bgmOAuthStates:    newBangumiOAuthStateStore(),
		gdriveOAuthStates: newGDriveOAuthStateStore(),
		agentAuth:         newAgentAuthStore(),
		placeholder:       makePlaceholder(),
		opdsIndexSem:      make(chan struct{}, opdsDetachedIndexMaxConcurrent),
		feedbackSubmitSem: make(chan struct{}, 1),
		metadataExportSem: make(chan struct{}, 1),
		pprofCaptureSem:   make(chan struct{}, 1),
		koboHints:         make(chan struct{}, 4),
		chunkUploads:      newChunkUploadStore(),
		clientConnSeen:    make(map[string]time.Time),
		web:               template.Must(template.ParseFS(staticFiles, "static/web_*.html")),
	}
	if s.archive != nil && s.thumbs != nil {
		s.archive.SetEPUBCoverSink(s.thumbs)
	}
	if s.store != nil {
		s.pageFavorites = pagefavorites.New(s.store, s.archive, runtimeInfo.DataDir, logger)
	}
	if s.scanner != nil {
		s.scanner.AddProgressListener(s.publishScanProgressEvent)
	}
	s.router = s.routes()
	return s
}

func (s *Server) WithMetadata(manager *extmeta.Manager) *Server {
	s.metadata = manager
	return s
}

func (s *Server) WithGDrive(manager *gdrive.Manager) *Server {
	if manager != nil {
		s.gdrive = manager
	}
	return s
}

func (s *Server) WithRemoteMount(manager *remotemount.Manager) *Server {
	if manager != nil {
		s.remoteMount = manager
	}
	return s
}

// NotifyRemoteLibrarySynced broadcasts a lightweight LibraryChanged SSE event to
// authorized subscribers after a library or union catalog update commits.
func (s *Server) NotifyRemoteLibrarySynced(libraryID string) {
	if s == nil || s.sse == nil || s.store == nil || strings.TrimSpace(libraryID) == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	enabled, providerType, isUnionMember, found, err := s.store.LibrarySSEAccessInfo(ctx, libraryID)
	if err != nil || !found || !enabled || isUnionMember {
		return
	}
	payload := map[string]any{
		"libraryId": s.publicLibraryID(ctx, libraryID),
	}
	if rev, err := s.store.CatalogRevision(ctx); err == nil && rev > 0 {
		payload["catalogRevision"] = rev
	}
	s.publishCatalogSSEEvent(ctx, "LibraryChanged", payload, libraryID, providerType, false)
}

func (s *Server) WithServices(webdavManager *webdav.Manager, bangumiService *bangumi.Service) *Server {
	if webdavManager != nil {
		s.webdav = webdavManager
	}
	if bangumiService != nil {
		s.bangumi = bangumiService
		if s.thumbs != nil {
			bangumiService.SetCoverCacheInvalidator(s.thumbs.InvalidateBangumiCoverFailures)
			bangumiService.SetUserCoverCacheInvalidator(s.thumbs.InvalidateUserBangumiCoverFailures)
		}
	}
	return s
}

func (s *Server) WithPipeline(pipelineManager *pipeline.Manager) *Server {
	if pipelineManager != nil {
		s.pipelines = pipelineManager
	}
	return s
}

func (s *Server) WithIngest(coordinator *ingest.Coordinator) *Server {
	if coordinator != nil {
		s.ingest = coordinator
	}
	return s
}

func (s *Server) WithDiagnostics(rec *diagnostics.Recorder) *Server {
	if rec != nil {
		s.diag = rec
		if s.telemetryMetrics == nil && rec.Metrics() != nil {
			s.telemetryMetrics = rec.Metrics()
		}
	}
	return s
}

func (s *Server) WithTelemetryMetrics(metrics *diagnostics.TelemetryMetrics) *Server {
	if metrics != nil {
		s.telemetryMetrics = metrics
	}
	return s
}

func (s *Server) TelemetryMetrics() *diagnostics.TelemetryMetrics {
	if s == nil {
		return nil
	}
	if s.telemetryMetrics != nil {
		return s.telemetryMetrics
	}
	if rec := s.diagnosticsRecorder(); rec != nil {
		return rec.Metrics()
	}
	return nil
}

func (s *Server) StartTelemetryLoop(ctx context.Context) {
	if s != nil && s.feedback != nil {
		s.feedback.StartTelemetryLoop(ctx)
	}
}

func (s *Server) WithUpdater(u *updater.Service) *Server {
	if u != nil {
		s.updater = u
	}
	return s
}

func (s *Server) WithFeedback(svc *feedback.Service) *Server {
	s.feedback = svc
	return s
}

func (s *Server) WithKobo(service *kobo.Service) *Server {
	s.kobo = service
	return s
}

func (s *Server) WithUpgradeGate(gate *upgrade.Gate) *Server {
	s.upgradeGate = gate
	return s
}

func (s *Server) WithPortSwitcher(fn func(ctx context.Context, newPort int) error) *Server {
	s.runtimeMu.Lock()
	s.onPortChange = fn
	s.runtimeMu.Unlock()
	return s
}

func (s *Server) RuntimeInfo() RuntimeInfo {
	s.runtimeMu.RLock()
	info := s.runtime
	if s.runtimePort > 0 {
		info.Port = s.runtimePort
	}
	s.runtimeMu.RUnlock()
	return info
}

func (s *Server) SetRuntimePort(port int) {
	if s == nil {
		return
	}
	s.runtimeMu.Lock()
	s.runtimePort = port
	s.runtimeMu.Unlock()
}

func (s *Server) portSwitcher() func(ctx context.Context, newPort int) error {
	s.runtimeMu.RLock()
	fn := s.onPortChange
	s.runtimeMu.RUnlock()
	return fn
}

func (s *Server) Handler() http.Handler { return s.router }

// CloseSSE closes active SSE connections prior to HTTP server shutdown.
func (s *Server) CloseSSE() {
	if s != nil && s.sse != nil {
		s.sse.DisconnectAll()
	}
}

// Close stops server-owned background loops (including automated feedback telemetry)
// and closes active SSE connections. Safe to call multiple times.
func (s *Server) Close() {
	if s == nil {
		return
	}
	s.CloseSSE()
	if s.feedback != nil {
		s.feedback.StopTelemetryLoop()
	}
}

const staleServiceWorkerScript = `self.addEventListener('install', () => self.skipWaiting());
self.addEventListener('activate', (event) => {
  event.waitUntil((async () => {
    try {
      const keys = await caches.keys();
      await Promise.all(keys.map((k) => caches.delete(k).catch(() => false)));
    } catch (_) {}
    try {
      await self.registration.unregister();
    } catch (_) {}
    try {
      const clients = await self.clients.matchAll({ type: 'window' });
      await Promise.all(clients.map((c) => {
        try {
          return typeof c.navigate === 'function' ? c.navigate('/').catch(() => null) : null;
        } catch (_) {
          return null;
        }
      }));
    } catch (_) {}
  })());
});
`

func staleServiceWorkerMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (r.Method != http.MethodGet && r.Method != http.MethodHead) ||
			!strings.EqualFold(strings.TrimSpace(r.Header.Get("Service-Worker")), "script") ||
			isAPIRequestPath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}

		h := w.Header()
		h.Set("Content-Type", "application/javascript; charset=utf-8")
		h.Set("Cache-Control", "no-store")
		h.Set("Service-Worker-Allowed", "/")
		h.Add("Vary", "Service-Worker")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, staleServiceWorkerScript)
		}
	})
}

func (s *Server) routes() chi.Router {
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		recoverer := middleware.Recoverer(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(redactRequestLogPath(r), "/kobo/") {
				defer func() {
					if recovered := recover(); recovered != nil {
						if recovered == http.ErrAbortHandler {
							panic(recovered)
						}
						s.logger.Error("Kobo request panic")
						w.WriteHeader(http.StatusInternalServerError)
					}
				}()
				next.ServeHTTP(w, r)
				return
			}
			recoverer.ServeHTTP(w, r)
		})
	})
	r.Use(s.requestLogger)
	r.Use(securityHeadersMiddleware)
	r.Use(defaultAPICacheControlMiddleware)
	r.Use(staleServiceWorkerMiddleware)
	r.Use(gzipMiddleware)
	r.Use(s.upgradeMaintenanceMiddleware)
	r.Use(s.authMiddleware)
	r.Use(defaultRequestBodyLimitMiddleware)

	r.Get("/health", s.serveHealth)
	r.Head("/health", s.serveHealth)
	r.Get("/api/maintenance/status", s.serveHealth)
	r.Head("/api/maintenance/status", s.serveHealth)
	r.Get("/favicon.ico", s.serveFavicon)
	r.Head("/favicon.ico", s.serveFavicon)

	// Embedded Bookshelf + Auth + Admin SPA routes
	r.Get("/", s.serveHome)
	r.Head("/", s.serveHome)
	r.Get("/setup", s.serveSPA)
	r.Head("/setup", s.serveSPA)
	r.Get("/login", s.serveLogin)
	r.Head("/login", s.serveLogin)
	r.Get("/libraries", s.serveSPA)
	r.Get("/libraries/{libraryID}", s.serveLibraryPageOrSPA)
	r.Get("/collections", s.serveSPA)
	r.Get("/collections/{collectionID}", s.serveCollectionPageOrSPA)
	r.Get("/readlists", s.serveSPA)
	r.Get("/readlists/{readListID}", s.serveReadListPageOrSPA)
	r.Get("/page-favorites", s.serveSPA)
	r.Get("/page-favorites/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/page-favorites", http.StatusTemporaryRedirect)
	})
	r.Get("/history", s.serveSPA)
	r.Get("/series/{seriesID}", s.serveSeriesPageOrSPA)
	r.Get("/book/{bookID}", s.serveBookPageOrSPA)
	r.Get("/books/{bookID}", s.serveBookPageOrSPA)
	r.Get("/bgm/userscript/latest.user.js", s.serveLatestUserscript)
	r.Get("/bgm/userscript/pair", s.serveUserscriptPairPage)
	r.Get("/bgm/{subjectID}", s.serveBangumiJump)
	r.Get("/agent-auth/{requestID}", s.serveSPA)
	r.Get("/account", s.serveSPA)
	r.Get("/kobo-send", s.serveSPA)
	r.Route("/kobo/{token}", s.koboRoutes)
	r.Get("/account/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/account", http.StatusTemporaryRedirect)
	})
	r.Get("/admin", s.serveSPA)
	r.Get("/admin/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/admin", http.StatusTemporaryRedirect)
	})
	r.Get("/ui/*", s.serveUIAsset)
	r.Head("/ui/*", s.serveUIAsset)
	r.Get("/assets/web.css", s.webStyles)
	r.Head("/assets/web.css", s.webStyles)
	r.Get("/eink", s.serveEink)
	r.Head("/eink", s.serveEink)
	r.Route("/eink", s.einkRoutes)

	// Built-in Suwayomi Reader routes (/reader/*)
	r.Get("/reader", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/", http.StatusTemporaryRedirect)
	})
	r.Get("/reader/*", s.serveReader)
	r.Head("/reader/*", s.serveReader)

	// Admin & internal UI API
	r.Route("/admin/api", s.adminRoutes)

	// Agent-friendly management API (/api/agent/v1)
	r.Route("/api/agent/v1", s.agentRoutes)

	// OPDS v1.2 + OPDS-PSE dual entrypoints:
	// 1. /api/opds/v1.2 (Suwayomi-style two-step metadata feed for KOReader opdsforcomic.koplugin)
	// 2. /opds/v1.2     (Standard Komga OPDS v1.2 catalog)
	r.Route("/api/opds/v1.2", s.suwayomiOPDSRoutes)
	r.Route("/opds/v1.2", s.komgaOPDSRoutes)

	// Komga v1 & v2 compatibility API
	r.Get("/sse/v1/events", s.komgaSSEEvents)
	r.Get("/api/logout", s.authLogoutHandler)
	r.Post("/api/logout", s.authLogoutHandler)
	r.Route("/api/v1", func(r chi.Router) {
		r.Use(s.mountChainMiddleware)
		s.komgaRoutes(r)
		s.registerMountExportRoutes(r)
		r.Get("/instance-identity", s.getInstanceIdentity)
		r.Head("/instance-identity", s.getInstanceIdentity)
		r.Post("/eink/probe", s.postEinkProbe)
	})
	r.Get("/api/v2/users/me", s.komgaMe)
	r.Patch("/api/v2/users/me/password", s.komgaPatchMyPassword)
	r.Get("/api/v2/users/me/api-keys", s.komgaListMyAPIKeys)
	r.Post("/api/v2/users/me/api-keys", s.komgaCreateMyAPIKey)
	r.Delete("/api/v2/users/me/api-keys/{keyID}", s.komgaDeleteMyAPIKey)
	r.Get("/api/v2/authors", s.komgaAuthorsV2)
	r.Get("/api/v2/series/{seriesID}/read-progress/tachiyomi", s.getSeriesProgress)
	r.Put("/api/v2/series/{seriesID}/read-progress/tachiyomi", s.putSeriesProgress)

	r.NotFound(s.notFound)
	return r
}

func (s *Server) serveSPA(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	serveValidatedAsset(w, r, shelfHTML, "private, no-cache")
}

func (s *Server) serveLibraryPageOrSPA(w http.ResponseWriter, r *http.Request) {
	rawID := chi.URLParam(r, "libraryID")
	lib, err := s.store.LibraryBasic(r.Context(), rawID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			s.renderNotFound(w)
			return
		}
		s.renderWebError(w, err)
		return
	}
	if !s.store.IsLibraryAccessible(r.Context(), lib.ID) {
		s.renderNotFound(w)
		return
	}
	if pub := lib.PublicID(); pub != "" && pub != rawID {
		target := "/libraries/" + pub
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target, http.StatusTemporaryRedirect)
		return
	}
	s.serveSPA(w, r)
}

func (s *Server) serveFavicon(w http.ResponseWriter, r *http.Request) {
	if len(faviconAsset.data) == 0 {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	serveValidatedAsset(w, r, faviconAsset, "public, max-age=86400")
}

// AppIconPNG returns the embedded MangaAlpha application icon PNG bytes (used by
// the Windows system tray to avoid duplicating binary icon assets).
func AppIconPNG() []byte {
	data, err := staticFiles.ReadFile("static/ui/mangaalpha-icon.png")
	if err != nil {
		return nil
	}
	return data
}

func (s *Server) serveCollectionPageOrSPA(w http.ResponseWriter, r *http.Request) {
	rawID := chi.URLParam(r, "collectionID")
	col, err := s.store.CollectionByID(r.Context(), rawID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			s.renderNotFound(w)
			return
		}
		s.renderWebError(w, err)
		return
	}
	if pub := col.PublicID(); pub != "" && pub != rawID {
		target := "/collections/" + pub
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target, http.StatusTemporaryRedirect)
		return
	}
	s.serveSPA(w, r)
}

func (s *Server) serveReadListPageOrSPA(w http.ResponseWriter, r *http.Request) {
	rawID := chi.URLParam(r, "readListID")
	rl, err := s.store.ReadListByID(r.Context(), rawID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			s.renderNotFound(w)
			return
		}
		s.renderWebError(w, err)
		return
	}
	if pub := rl.PublicID(); pub != "" && pub != rawID {
		target := "/readlists/" + pub
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target, http.StatusTemporaryRedirect)
		return
	}
	s.serveSPA(w, r)
}

func (s *Server) serveSeriesPageOrSPA(w http.ResponseWriter, r *http.Request) {
	seriesID := chi.URLParam(r, "seriesID")
	series, err := s.store.SeriesByID(r.Context(), seriesID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			s.renderNotFound(w)
			return
		}
		s.renderWebError(w, err)
		return
	}
	if pub := series.PublicID(); pub != "" && pub != seriesID {
		target := "/series/" + pub
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target, http.StatusTemporaryRedirect)
		return
	}
	s.serveSPA(w, r)
}

func (s *Server) serveBookPageOrSPA(w http.ResponseWriter, r *http.Request) {
	bookID := chi.URLParam(r, "bookID")
	book, err := s.store.BookByID(r.Context(), bookID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			s.renderNotFound(w)
			return
		}
		s.renderWebError(w, err)
		return
	}
	if pub := book.PublicID(); pub != "" && pub != bookID {
		target := "/books/" + pub
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target, http.StatusTemporaryRedirect)
		return
	}
	s.serveSPA(w, r)
}

func (s *Server) serveUIAsset(w http.ResponseWriter, r *http.Request) {
	rel := strings.TrimPrefix(path.Clean(r.URL.Path), "/ui/")
	if rel == "" || rel == "." || strings.Contains(rel, "..") {
		http.NotFound(w, r)
		return
	}
	asset, err := loadUIAsset(rel)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	setStaticContentType(w, rel)
	cacheControl := "no-cache"
	if hash := shelfAssetHashes[rel]; hash != "" && r.URL.Query().Get("v") == hash {
		cacheControl = immutableStaticCache
	}
	serveValidatedAsset(w, r, asset, cacheControl)
}

type uiAsset struct {
	data     []byte
	gzipData []byte
	etag     string
}

const immutableStaticCache = "public, max-age=31536000, immutable"

var (
	embeddedUIAssets     sync.Map
	embeddedReaderAssets sync.Map
	shelfAssetHashes     = loadShelfAssetHashes()
	shelfHTML            = loadShelfHTML()
	readerHTML           = loadReaderHTML()
	faviconAsset         = loadStaticAsset("static/ui/mangaalpha-icon.png", "image/png")
	webCSSAsset          = loadStaticAsset("static/web.css", "text/css; charset=utf-8")
)

func loadStaticAsset(embedPath, contentType string) uiAsset {
	data, err := staticFiles.ReadFile(embedPath)
	if err != nil {
		return uiAsset{}
	}
	return newUIAsset(data, contentType)
}

func shortAssetHash(data []byte) string {
	sum := sha256.Sum256(data)
	return fmt.Sprintf("%x", sum[:6])
}

func rewriteAppCSS(data []byte, fontHash string) []byte {
	if fontHash == "" {
		return data
	}
	return bytes.ReplaceAll(
		data,
		[]byte(`url("/ui/codename-subset.woff2")`),
		[]byte(`url("/ui/codename-subset.woff2?v=`+fontHash+`")`),
	)
}

func readShelfAppJSFromFS(fsys fs.FS) ([]byte, error) {
	if entries, err := fs.ReadDir(fsys, "static/ui/src"); err == nil {
		var names []string
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			name := entry.Name()
			if strings.HasSuffix(name, ".js") {
				names = append(names, name)
			}
		}
		if len(names) > 0 {
			slices.Sort(names)
			var buf bytes.Buffer
			for i, name := range names {
				chunk, err := fs.ReadFile(fsys, "static/ui/src/"+name)
				if err != nil {
					return nil, err
				}
				if i > 0 {
					buf.WriteByte('\n')
				}
				buf.Write(chunk)
			}
			return buf.Bytes(), nil
		}
	}
	return fs.ReadFile(fsys, "static/ui/app.js")
}

func readShelfAppJS() ([]byte, error) {
	return readShelfAppJSFromFS(staticFiles)
}

func loadShelfAssetHashes() map[string]string {
	hashes := make(map[string]string, 7)
	for _, name := range []string{
		"codename-subset.woff2",
		"mangaalpha-icon.png",
		"mangaalpha-icon-dark.png",
	} {
		if data, err := staticFiles.ReadFile("static/ui/" + name); err == nil {
			hashes[name] = shortAssetHash(data)
		}
	}
	if data, err := readShelfAppJS(); err == nil {
		hashes["app.js"] = shortAssetHash(data)
	}
	if data, err := staticFiles.ReadFile("static/ui/app.css"); err == nil {
		data = rewriteAppCSS(data, hashes["codename-subset.woff2"])
		hashes["app.css"] = shortAssetHash(data)
	}
	return hashes
}

func loadShelfHTML() uiAsset {
	data, _ := staticFiles.ReadFile("static/ui/app.html")
	html := string(data)
	for _, name := range []string{
		"app.css",
		"app.js",
		"mangaalpha-icon.png",
		"mangaalpha-icon-dark.png",
	} {
		hash := shelfAssetHashes[name]
		if hash == "" {
			continue
		}
		url := "/ui/" + name
		html = strings.ReplaceAll(html, url+`"`, url+"?v="+hash+`"`)
		html = strings.ReplaceAll(html, url+`'`, url+"?v="+hash+`'`)
	}
	return newUIAsset([]byte(html), "text/html; charset=utf-8")
}

func loadReaderHTML() uiAsset {
	data, err := staticFiles.ReadFile("static/reader_dist/index.html")
	if err != nil {
		return uiAsset{}
	}
	return newUIAsset(data, "text/html; charset=utf-8")
}

func compressBestGzip(data []byte) []byte {
	if len(data) == 0 {
		return nil
	}
	var buf bytes.Buffer
	gz, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return nil
	}
	if _, err := gz.Write(data); err != nil {
		return nil
	}
	if err := gz.Close(); err != nil {
		return nil
	}
	if buf.Len() >= len(data) {
		return nil
	}
	return buf.Bytes()
}

func newUIAsset(data []byte, contentType string) uiAsset {
	sum := sha256.Sum256(data)
	var gzipData []byte
	if isCompressibleContentType(contentType) {
		gzipData = compressBestGzip(data)
	}
	return uiAsset{
		data:     data,
		gzipData: gzipData,
		etag:     fmt.Sprintf(`"sha256-%x"`, sum[:8]),
	}
}

func loadCachedStaticAsset(cache *sync.Map, cacheKey, embedPath, contentType string, transform func([]byte) []byte) (uiAsset, error) {
	if cached, ok := cache.Load(cacheKey); ok {
		return cached.(uiAsset), nil
	}
	data, err := staticFiles.ReadFile(embedPath)
	if err != nil {
		return uiAsset{}, err
	}
	if transform != nil {
		data = transform(data)
	}
	asset := newUIAsset(data, contentType)
	cached, _ := cache.LoadOrStore(cacheKey, asset)
	return cached.(uiAsset), nil
}

func loadUIAsset(name string) (uiAsset, error) {
	if name == "app.js" {
		if cached, ok := embeddedUIAssets.Load(name); ok {
			return cached.(uiAsset), nil
		}
		data, err := readShelfAppJS()
		if err != nil {
			return uiAsset{}, err
		}
		asset := newUIAsset(data, staticContentType(name))
		cached, _ := embeddedUIAssets.LoadOrStore(name, asset)
		return cached.(uiAsset), nil
	}
	var transform func([]byte) []byte
	if name == "app.css" {
		fontHash := shelfAssetHashes["codename-subset.woff2"]
		transform = func(data []byte) []byte {
			return rewriteAppCSS(data, fontHash)
		}
	}
	return loadCachedStaticAsset(&embeddedUIAssets, name, "static/ui/"+name, staticContentType(name), transform)
}

func loadReaderAsset(rel string) (uiAsset, error) {
	if !fs.ValidPath(rel) {
		return uiAsset{}, fs.ErrInvalid
	}
	return loadCachedStaticAsset(&embeddedReaderAssets, rel, "static/reader_dist/"+rel, staticContentType(rel), nil)
}

func serveValidatedAsset(w http.ResponseWriter, r *http.Request, asset uiAsset, cacheControl string) {
	etag := asset.etag
	if acceptsGzip(r) && isCompressibleContentType(w.Header().Get("Content-Type")) {
		etag = "W/" + etag
	}
	w.Header().Set("Cache-Control", cacheControl)
	w.Header().Set("ETag", etag)
	if matchesETag(r, etag, true) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if acceptsGzip(r) && len(asset.gzipData) > 0 {
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Content-Length", strconv.Itoa(len(asset.gzipData)))
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		_, _ = w.Write(asset.gzipData)
		return
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(asset.data)))
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	_, _ = w.Write(asset.data)
}

func matchesETag(r *http.Request, etag string, allowGzipSuffix bool) bool {
	expected := strings.TrimPrefix(etag, "W/")
	for _, list := range r.Header.Values("If-None-Match") {
		for tag := range strings.SplitSeq(list, ",") {
			tag = strings.TrimPrefix(strings.TrimSpace(tag), "W/")
			if allowGzipSuffix && strings.HasSuffix(tag, `-gzip"`) {
				tag = strings.TrimSuffix(tag, `-gzip"`) + `"`
			}
			if tag == "*" || tag == expected {
				return true
			}
		}
	}
	return false
}

func (s *Server) serveReader(w http.ResponseWriter, r *http.Request) {
	rel := strings.TrimPrefix(path.Clean(r.URL.Path), "/reader")
	rel = strings.TrimPrefix(rel, "/")

	// Convenience redirect: /reader/book/{bookID} -> /reader/series/{seriesID}/book/{bookID}
	if strings.HasPrefix(rel, "book/") {
		bookID := strings.TrimPrefix(rel, "book/")
		if cut := strings.IndexByte(bookID, '/'); cut >= 0 {
			bookID = bookID[:cut]
		}
		book, err := s.store.BookByID(r.Context(), bookID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				s.renderNotFound(w)
				return
			}
			s.renderWebError(w, err)
			return
		}
		seriesPub := s.publicSeriesID(r.Context(), book.SeriesID)
		target := "/reader/series/" + seriesPub + "/book/" + book.PublicID()
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target, http.StatusTemporaryRedirect)
		return
	}

	// Gate direct reader entry URLs (/reader/series/{seriesID}/book/{bookID}) when series/book is missing or library is hidden
	if strings.HasPrefix(rel, "series/") {
		parts := strings.Split(strings.TrimPrefix(rel, "series/"), "/")
		seriesID := parts[0]
		if seriesID == "" {
			s.renderNotFound(w)
			return
		}
		series, err := s.store.SeriesByID(r.Context(), seriesID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				s.renderNotFound(w)
				return
			}
			s.renderWebError(w, err)
			return
		}
		seriesPub := series.PublicID()
		if len(parts) >= 3 && parts[1] == "book" && parts[2] != "" {
			book, err := s.store.BookByID(r.Context(), parts[2])
			if err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					s.renderNotFound(w)
					return
				}
				s.renderWebError(w, err)
				return
			}
			if book.SeriesID != series.ID {
				s.renderNotFound(w)
				return
			}
			bookPub := book.PublicID()
			if seriesPub != seriesID || bookPub != parts[2] {
				target := "/reader/series/" + seriesPub + "/book/" + bookPub
				if r.URL.RawQuery != "" {
					target += "?" + r.URL.RawQuery
				}
				http.Redirect(w, r, target, http.StatusTemporaryRedirect)
				return
			}
		} else if seriesPub != seriesID {
			target := "/reader/series/" + seriesPub
			if r.URL.RawQuery != "" {
				target += "?" + r.URL.RawQuery
			}
			http.Redirect(w, r, target, http.StatusTemporaryRedirect)
			return
		}
	}

	if rel != "" && rel != "." && !strings.Contains(rel, "..") && rel != "placeholder.txt" && rel != "index.html" {
		if asset, err := loadReaderAsset(rel); err == nil {
			setStaticContentType(w, rel)
			cacheControl := "no-cache"
			if strings.HasPrefix(rel, "assets/") {
				cacheControl = immutableStaticCache
			}
			serveValidatedAsset(w, r, asset, cacheControl)
			return
		}
		// Missing asset files under /reader/assets/, /reader/locales/, or /reader/models/ must 404 rather than fall back to index.html
		if strings.HasPrefix(rel, "assets/") || strings.HasPrefix(rel, "locales/") || strings.HasPrefix(rel, "models/") {
			http.NotFound(w, r)
			return
		}
	}

	if readerHTML.data == nil {
		http.Error(w, "Built-in reader bundle is not compiled yet. Run scripts/build-reader.sh.", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	serveValidatedAsset(w, r, readerHTML, "private, no-cache")
}

func staticContentType(rel string) string {
	switch strings.ToLower(path.Ext(rel)) {
	case ".html":
		return "text/html; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".js", ".mjs":
		return "application/javascript; charset=utf-8"
	case ".json":
		return "application/json; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".woff2":
		return "font/woff2"
	case ".woff":
		return "font/woff"
	case ".ttf":
		return "font/ttf"
	case ".txt":
		return "text/plain; charset=utf-8"
	case ".ico":
		return "image/x-icon"
	case ".wasm":
		return "application/wasm"
	case ".webmanifest":
		return "application/manifest+json"
	default:
		return ""
	}
}

func setStaticContentType(w http.ResponseWriter, rel string) {
	if ct := staticContentType(rel); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
}

func collapseSlashes(p string) string {
	for strings.Contains(p, "//") {
		p = strings.ReplaceAll(p, "//", "/")
	}
	return p
}

func redactRequestLogPath(r *http.Request) string {
	if r == nil || r.URL == nil {
		return ""
	}
	for _, candidate := range []string{r.URL.EscapedPath(), r.URL.Path} {
		if candidate == "" {
			continue
		}
		collapsed := collapseSlashes(candidate)
		if strings.HasPrefix(collapsed, "/kobo/") {
			return redactKoboPath(collapsed)
		}
		if cleaned := path.Clean("/" + collapsed); strings.HasPrefix(cleaned, "/kobo/") {
			return redactKoboPath(cleaned)
		}
	}
	return r.URL.Path
}

func redactKoboPath(p string) string {
	rest := strings.TrimLeft(strings.TrimPrefix(collapseSlashes(p), "/kobo/"), "/")
	if rest == "" {
		return "/kobo/"
	}
	if slash := strings.IndexByte(rest, '/'); slash >= 0 {
		return "/kobo/{token}" + rest[slash:]
	}
	return "/kobo/{token}"
}

func diagnosticRouteForRequest(r *http.Request, redactedPath string) string {
	if r == nil {
		return ""
	}
	if rctx := chi.RouteContext(r.Context()); rctx != nil {
		if pat := strings.TrimSpace(rctx.RoutePattern()); pat != "" {
			return pat
		}
	}
	if strings.HasPrefix(redactedPath, "/kobo/{token}") {
		return "/kobo/{token}"
	}
	return "<unmatched>"
}

type httpDiagRecordedKey struct{}

func markHTTPDiagRecorded(r *http.Request) {
	if r == nil {
		return
	}
	if flag, ok := r.Context().Value(httpDiagRecordedKey{}).(*atomic.Bool); ok && flag != nil {
		flag.Store(true)
	}
}

func isHTTPDiagScope(redactedPath string) bool {
	cleaned := path.Clean("/" + collapseSlashes(redactedPath))
	for _, prefix := range []string{"/api/v1", "/api/v2", "/sse", "/opds", "/kobo"} {
		if cleaned == prefix || strings.HasPrefix(cleaned, prefix+"/") {
			return true
		}
	}
	return false
}

func isAllDigits(s string) bool {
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

func isHexByte(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

func isUUIDSegment(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < len(s); i++ {
		switch i {
		case 8, 13, 18, 23:
			if s[i] != '-' {
				return false
			}
		default:
			if !isHexByte(s[i]) {
				return false
			}
		}
	}
	return true
}

func isLongHexSegment(s string) bool {
	if len(s) < 8 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isHexByte(s[i]) {
			return false
		}
	}
	return true
}

// knownKomgaAPISegments is a strict static allowlist of known Komga v1/v2 REST path words.
// Any other unmatched segment (including lowercase usernames or titles) is redacted to {seg}
// to prevent privacy leakage and preserve 60s diagnostic throttle cardinality.
var knownKomgaAPISegments = map[string]struct{}{
	"age-ratings":             {},
	"alphabetical-groups":     {},
	"analyze":                 {},
	"announcements":           {},
	"api-keys":                {},
	"authentication-activity": {},
	"authors":                 {},
	"bangumi":                 {},
	"batch-append":            {},
	"beacon":                  {},
	"book":                    {},
	"books":                   {},
	"capabilities":            {},
	"claim":                   {},
	"client-settings":         {},
	"collections":             {},
	"duplicate-pages":         {},
	"duplicates":              {},
	"eink":                    {},
	"empty-trash":             {},
	"events":                  {},
	"families":                {},
	"file":                    {},
	"filesystem":              {},
	"fonts":                   {},
	"genres":                  {},
	"global":                  {},
	"history":                 {},
	"import":                  {},
	"languages":               {},
	"latest":                  {},
	"libraries":               {},
	"list":                    {},
	"load-status":             {},
	"login":                   {},
	"logout":                  {},
	"lookup":                  {},
	"manifest":                {},
	"match":                   {},
	"me":                      {},
	"metadata":                {},
	"names":                   {},
	"new":                     {},
	"next":                    {},
	"oauth2":                  {},
	"ondeck":                  {},
	"pages":                   {},
	"password":                {},
	"positions":               {},
	"previous":                {},
	"probe":                   {},
	"progression":             {},
	"providers":               {},
	"publishers":              {},
	"raw":                     {},
	"read-progress":           {},
	"readlists":               {},
	"referential":             {},
	"refresh":                 {},
	"release-dates":           {},
	"releases":                {},
	"resource":                {},
	"resources":               {},
	"roles":                   {},
	"scan":                    {},
	"series":                  {},
	"server":                  {},
	"set-cookie":              {},
	"settings":                {},
	"sharing-labels":          {},
	"sse":                     {},
	"syncpoints":              {},
	"tachiyomi":               {},
	"tags":                    {},
	"tasks":                   {},
	"thumbnail":               {},
	"thumbnails":              {},
	"transient-books":         {},
	"unavailable":             {},
	"updated":                 {},
	"user":                    {},
	"users":                   {},
	"v1":                      {},
	"v2":                      {},
}

func sanitizeUnmatchedKomgaAPIPath(rawPath string) string {
	cleaned := path.Clean("/" + collapseSlashes(rawPath))
	var base string
	switch {
	case cleaned == "/api/v1" || strings.HasPrefix(cleaned, "/api/v1/"):
		base = "/api/v1"
	case cleaned == "/api/v2" || strings.HasPrefix(cleaned, "/api/v2/"):
		base = "/api/v2"
	default:
		return "<unmatched>"
	}
	rest := strings.TrimPrefix(cleaned, base)
	rest = strings.Trim(rest, "/")
	if rest == "" {
		return base
	}
	segs := strings.Split(rest, "/")
	const maxSegs = 8
	truncated := len(segs) > maxSegs
	if truncated {
		segs = segs[:maxSegs]
	}
	out := make([]string, 0, len(segs))
	for _, seg := range segs {
		switch {
		case isAllDigits(seg) || isUUIDSegment(seg) || isLongHexSegment(seg):
			out = append(out, "{id}")
		default:
			if _, ok := knownKomgaAPISegments[seg]; ok {
				out = append(out, seg)
			} else {
				out = append(out, "{seg}")
			}
		}
	}
	res := base + "/" + strings.Join(out, "/")
	if truncated {
		res += "/..."
	}
	return res
}

func diagnosticRouteForHTTPStatus(r *http.Request, redactedPath string, status int) string {
	if r == nil {
		return ""
	}
	if rctx := chi.RouteContext(r.Context()); rctx != nil {
		if pat := strings.TrimSpace(rctx.RoutePattern()); pat != "" && !strings.HasSuffix(pat, "/*") {
			return pat
		}
	}
	if strings.HasPrefix(redactedPath, "/kobo/{token}") {
		return "/kobo/{token}"
	}
	if status == http.StatusNotFound || status == http.StatusMethodNotAllowed {
		cleaned := path.Clean("/" + collapseSlashes(redactedPath))
		if cleaned == "/api/v1" || strings.HasPrefix(cleaned, "/api/v1/") ||
			cleaned == "/api/v2" || strings.HasPrefix(cleaned, "/api/v2/") {
			return sanitizeUnmatchedKomgaAPIPath(cleaned)
		}
	}
	return "<unmatched>"
}

func (s *Server) recordHTTPStatusDiagnostic(r *http.Request, w http.ResponseWriter, redactedPath string, status int, dur time.Duration, alreadyRecorded bool) {
	if alreadyRecorded || status < http.StatusBadRequest || status == 499 || status == http.StatusUnauthorized {
		return
	}
	if !isHTTPDiagScope(redactedPath) {
		return
	}
	coverStatus := ""
	if w != nil {
		coverStatus = strings.ToLower(strings.TrimSpace(w.Header().Get("X-FK115-Cover-Status")))
	}
	if status == http.StatusServiceUnavailable && coverStatus == "warming" {
		return
	}
	if status == http.StatusNotFound && coverStatus == "missing" {
		return
	}
	var level string
	switch {
	case status >= 500 && status <= 599:
		level = diagnostics.LevelError
	case status == http.StatusBadRequest,
		status == http.StatusForbidden,
		status == http.StatusNotFound,
		status == http.StatusMethodNotAllowed,
		status == http.StatusUnprocessableEntity,
		status == http.StatusTooManyRequests:
		level = diagnostics.LevelWarn
	default:
		return
	}
	rec := s.diagnosticsRecorder()
	if rec == nil {
		return
	}
	route := diagnosticRouteForHTTPStatus(r, redactedPath, status)
	detail := http.StatusText(status)
	if detail == "" {
		detail = fmt.Sprintf("HTTP %d", status)
	}
	rec.Record(diagnostics.Event{
		Level:      level,
		Component:  "http",
		Stage:      "http_status",
		Action:     r.Method,
		Status:     status,
		Code:       fmt.Sprintf("HTTP_%d", status),
		DurationMs: dur.Milliseconds(),
		Detail:     detail,
		Meta: map[string]any{
			"method":     r.Method,
			"route":      route,
			"httpStatus": status,
		},
	})
}

func classifyTelemetryRoute(r *http.Request) string {
	if r == nil {
		return ""
	}
	rctx := chi.RouteContext(r.Context())
	if rctx == nil {
		return ""
	}
	pat := strings.TrimSpace(rctx.RoutePattern())
	if pat == "" || strings.HasSuffix(pat, "/*") {
		return ""
	}
	if strings.HasSuffix(pat, "/thumbnail") || strings.HasSuffix(pat, "/thumbnails") || strings.HasSuffix(pat, "/cover") {
		return diagnostics.TelemetryBucketCover
	}
	if strings.Contains(pat, "/pages/{pageNumber}") || strings.HasSuffix(pat, "/pages") || pat == "/kobo/{token}/v1/books/{id}/download" {
		return diagnostics.TelemetryBucketPageRead
	}
	// Only record actual scan/scrape trigger or execution POST endpoints so frequent
	// read-only status polls (GET /admin/api/scans, GET /admin/api/bangumi/runs,
	// GET /admin/api/metadata/scrape-runs, GET /admin/api/jobs, etc.) never pollute
	// scan/scrape latency percentiles.
	if r.Method == http.MethodPost {
		switch pat {
		case "/admin/api/scans",
			"/admin/api/libraries/sweep",
			"/admin/api/libraries/{libraryID}/union-refresh",
			"/api/agent/v1/scans",
			"/api/agent/v1/ingest/notify":
			return diagnostics.TelemetryBucketScan
		case "/admin/api/bangumi/runs",
			"/admin/api/series/{seriesID}/bangumi/auto",
			"/admin/api/series/{seriesID}/bangumi/bind",
			"/admin/api/metadata/scrape",
			"/api/agent/v1/bangumi/scrape",
			"/api/agent/v1/metadata/scrape":
			return diagnostics.TelemetryBucketScrape
		}
	}
	switch pat {
	case "/admin/api/series/{seriesID}/bangumi/candidates",
		"/admin/api/series/{seriesID}/metadata/candidates":
		return diagnostics.TelemetryBucketFTSSearch
	case "/admin/api/bookshelf/series",
		"/api/v1/series",
		"/api/v1/books",
		"/api/v1/series/list",
		"/api/v1/books/list":
		if r.URL != nil && r.URL.RawQuery != "" &&
			(strings.Contains(r.URL.RawQuery, "search=") || strings.Contains(r.URL.RawQuery, "q=")) {
			q := r.URL.Query()
			if strings.TrimSpace(q.Get("search")) != "" || strings.TrimSpace(q.Get("q")) != "" {
				return diagnostics.TelemetryBucketFTSSearch
			}
		}
		return diagnostics.TelemetryBucketShelf
	case "/admin/api/bookshelf/continue-reading",
		"/admin/api/bookshelf/history",
		"/admin/api/bookshelf/tags",
		"/admin/api/bookshelf/genres",
		"/api/v1/series/new",
		"/api/v1/series/updated",
		"/api/v1/books/latest",
		"/api/v1/books/ondeck",
		"/api/v1/libraries",
		"/api/v1/collections",
		"/api/v1/readlists":
		return diagnostics.TelemetryBucketShelf
	}
	if strings.HasPrefix(pat, "/admin/api/metadata/search") {
		return diagnostics.TelemetryBucketFTSSearch
	}
	return ""
}

func (s *Server) recordTelemetryRoute(r *http.Request, dur time.Duration) {
	metrics := s.TelemetryMetrics()
	if metrics == nil {
		return
	}
	if bucket := classifyTelemetryRoute(r); bucket != "" {
		metrics.RecordDuration(bucket, dur)
	}
}

func (s *Server) requestLogger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		diagRecorded := &atomic.Bool{}
		r = r.WithContext(context.WithValue(r.Context(), httpDiagRecordedKey{}, diagRecorded))
		wrapped := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
		next.ServeHTTP(wrapped, r)
		dur := time.Since(start)
		status := wrapped.Status()
		redactedPath := redactRequestLogPath(r)
		s.logger.Info("request", "method", r.Method, "path", redactedPath,
			"status", status, "duration", dur)
		s.recordHTTPStatusDiagnostic(r, wrapped, redactedPath, status, dur, diagRecorded.Load())
		s.recordTelemetryRoute(r, dur)
	})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

const defaultMaxRequestBodyBytes int64 = 1 << 20 // 1 MiB ceiling for standard JSON/action endpoints

// isLargeUploadRoute reports whether the request targets an explicit multipart
// or chunked upload route that enforces its own higher http.MaxBytesReader ceiling.
func isLargeUploadRoute(method, rawPath string) bool {
	p := path.Clean("/" + collapseSlashes(rawPath))
	switch method {
	case http.MethodPost:
		if p == "/admin/api/metadata/sources/upload" ||
			p == "/admin/api/feedback/submit" ||
			p == "/admin/api/kobo-send/upload" {
			return true
		}
		if rest, ok := strings.CutPrefix(p, "/admin/api/books/"); ok {
			if bookID, ok := strings.CutSuffix(rest, "/cover"); ok && bookID != "" && !strings.Contains(bookID, "/") {
				return true
			}
		}
		if rest, ok := strings.CutPrefix(p, "/admin/api/metadata/sources/"); ok {
			if sourceID, ok := strings.CutSuffix(rest, "/tag-dict/upload"); ok && sourceID != "" && !strings.Contains(sourceID, "/") {
				return true
			}
		}
	case http.MethodPut:
		for _, prefix := range []string{"/admin/api/metadata/sources/upload/", "/admin/api/kobo-send/upload/"} {
			if rest, ok := strings.CutPrefix(p, prefix); ok {
				parts := strings.Split(rest, "/")
				if len(parts) == 3 && parts[0] != "" && parts[1] == "parts" && parts[2] != "" {
					return true
				}
			}
		}
	}
	return false
}

// defaultRequestBodyLimitMiddleware enforces a 1 MiB ceiling on all non-upload
// POST/PUT/PATCH/DELETE endpoints so oversized payloads fail closed with 413 without OOM.
func defaultRequestBodyLimitMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
			if !isLargeUploadRoute(r.Method, r.URL.Path) {
				if r.ContentLength > defaultMaxRequestBodyBytes {
					writeError(w, http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE", "Request body too large.")
					return
				}
				if r.Body != nil {
					r.Body = http.MaxBytesReader(w, r.Body, defaultMaxRequestBodyBytes)
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

func writeMaxBytesError(w http.ResponseWriter, err error) bool {
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		writeError(w, http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE", "Request body too large.")
		return true
	}
	return false
}

func decodeJSON(w http.ResponseWriter, r *http.Request, target any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, defaultMaxRequestBodyBytes))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		if writeMaxBytesError(w, err) {
			return false
		}
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return false
	}
	return true
}

func decodeOptionalJSONOrWriteError(w http.ResponseWriter, r *http.Request, target any) bool {
	if r.Body == nil || r.Body == http.NoBody {
		return true
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, defaultMaxRequestBodyBytes))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		if errors.Is(err, io.EOF) {
			return true
		}
		if writeMaxBytesError(w, err) {
			return false
		}
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return false
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if writeMaxBytesError(w, err) {
			return false
		}
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "unexpected trailing JSON content")
		return false
	}
	return true
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]string{"error": code, "message": message})
}

func (s *Server) writeDBError(w http.ResponseWriter, r *http.Request, err error) {
	s.writeDBErrorMessage(w, r, err, "")
}

func (s *Server) writeDBErrorMessage(w http.ResponseWriter, r *http.Request, err error, message string) {
	if errors.Is(err, context.Canceled) || (r != nil && errors.Is(r.Context().Err(), context.Canceled)) {
		writeError(w, 499, "REQUEST_CANCELED", "request canceled")
		return
	}
	method, urlPath, routePath := "", "", ""
	if r != nil {
		method, urlPath = r.Method, redactRequestLogPath(r)
		routePath = diagnosticRouteForRequest(r, urlPath)
	}
	if errors.Is(err, context.DeadlineExceeded) || (r != nil && errors.Is(r.Context().Err(), context.DeadlineExceeded)) {
		if s.logger != nil {
			s.logger.Warn("database query timeout", "method", method, "path", urlPath, "error", err)
		}
		if rec := s.diagnosticsRecorder(); rec != nil {
			markHTTPDiagRecorded(r)
			rec.Record(diagnostics.Event{
				Level:     diagnostics.LevelWarn,
				Component: "http",
				Stage:     "db_query",
				Action:    "timeout",
				Code:      "REQUEST_TIMEOUT",
				Status:    http.StatusGatewayTimeout,
				Detail:    "database query exceeded deadline",
				Meta: map[string]any{
					"method": method,
					"route":  routePath,
				},
			})
		}
		writeError(w, http.StatusGatewayTimeout, "REQUEST_TIMEOUT", "request timed out")
		return
	}
	if errors.Is(err, database.ErrSearchIndexUnavailable) {
		if s.logger != nil {
			s.logger.Warn("search index temporarily unavailable", "method", method, "path", urlPath, "error", err)
		}
		w.Header().Set("Retry-After", "2")
		writeError(w, http.StatusServiceUnavailable, "SEARCH_INDEX_UNAVAILABLE", "Search index is rebuilding; please retry shortly.")
		return
	}
	sqliteCode := database.SQLiteErrorCode(err)
	if s.logger != nil {
		s.logger.Error("database error", "method", method, "path", urlPath, "error", err, "sqlite_code", sqliteCode)
	}
	if rec := s.diagnosticsRecorder(); rec != nil {
		markHTTPDiagRecorded(r)
		rec.Record(diagnostics.Event{
			Level:     diagnostics.LevelError,
			Component: "http",
			Stage:     "db_query",
			Action:    "error",
			Code:      "DATABASE_ERROR",
			Status:    http.StatusInternalServerError,
			Detail:    "internal database error",
			Meta: map[string]any{
				"method":     method,
				"route":      routePath,
				"sqliteCode": sqliteCode,
			},
		})
	}
	if message == "" {
		message = "Internal database error."
	}
	writeError(w, http.StatusInternalServerError, "DATABASE_ERROR", message)
}

func intQuery(r *http.Request, key string, fallback int) int {
	value, err := strconv.Atoi(r.URL.Query().Get(key))
	if err != nil {
		return fallback
	}
	return value
}

func listQuery(r *http.Request, key string) []string {
	var out []string
	for _, group := range r.URL.Query()[key] {
		for _, item := range strings.Split(group, ",") {
			if item = strings.TrimSpace(item); item != "" {
				out = append(out, item)
			}
		}
	}
	return out
}

func boolQuery(r *http.Request, key string) *bool {
	value := strings.TrimSpace(r.URL.Query().Get(key))
	if value == "" {
		return nil
	}
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return nil
	}
	return &parsed
}

func (s *Server) archiveError(w http.ResponseWriter, err error) {
	s.archiveErrorForBook(w, "", err)
}

func (s *Server) archiveErrorForBookModel(_ context.Context, w http.ResponseWriter, book database.Book, err error) {
	s.archiveErrorForBook(w, book.PublicID(), err)
}

// archiveErrorForBook writes an archive-reading error response. Callers must
// pass book.PublicID() (never the legacy internal primary key) so EPUB error
// fileDownloadUrl payloads never leak legacy internal book IDs. INVARIANT(§2.8)
func (s *Server) archiveErrorForBook(w http.ResponseWriter, publicBookID string, err error) {
	writeEPUBError := func(code, message string) {
		payload := map[string]string{
			"error":   code,
			"code":    code,
			"message": message,
		}
		if publicBookID != "" {
			payload["fileDownloadUrl"] = bookFileDownloadURL(publicBookID)
		}
		writeJSON(w, http.StatusUnprocessableEntity, payload)
	}
	switch {
	case errors.Is(err, context.Canceled):
		writeError(w, 499, "REQUEST_CANCELED", err.Error())
	case errors.Is(err, context.DeadlineExceeded):
		writeError(w, http.StatusGatewayTimeout, "REQUEST_TIMEOUT", err.Error())
	case errors.Is(err, archive.ErrEPUBReflowUnsupported):
		writeEPUBError("EPUB_REFLOW_UNSUPPORTED", archive.ErrEPUBReflowUnsupported.Error())
	case errors.Is(err, archive.ErrEPUBDRMUnsupported):
		writeEPUBError("EPUB_DRM_UNSUPPORTED", archive.ErrEPUBDRMUnsupported.Error())
	case errors.Is(err, archive.ErrInvalidEPUB):
		writeEPUBError("INVALID_EPUB", archive.ErrInvalidEPUB.Error())
	case errors.Is(err, archive.ErrRangeNotSupported):
		writeError(w, http.StatusNotImplemented, "RANGE_NOT_SUPPORTED", err.Error())
	case errors.Is(err, archive.ErrPageTooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, "PAGE_TOO_LARGE", err.Error())
	case errors.Is(err, archive.ErrEncryptedPDF):
		writeError(w, http.StatusUnprocessableEntity, "PDF_PASSWORD_NOT_SUPPORTED", archive.ErrEncryptedPDF.Error())
	case errors.Is(err, archive.ErrInvalidPDF):
		writeError(w, http.StatusUnprocessableEntity, "INVALID_PDF", "无法读取此 PDF。")
	case errors.Is(err, archive.ErrInvalidZIP), errors.Is(err, archive.ErrUnsupportedZIP):
		writeError(w, http.StatusUnprocessableEntity, "INVALID_ZIP", err.Error())
	case errors.Is(err, archive.ErrSolidRAR):
		writeError(w, http.StatusUnprocessableEntity, "SOLID_RAR_NOT_SUPPORTED", err.Error())
	case errors.Is(err, archive.ErrArchivePasswordRequired):
		writeError(w, http.StatusUnprocessableEntity, "ARCHIVE_PASSWORD_REQUIRED", "此压缩包已加密，请输入解压密码。")
	case errors.Is(err, archive.ErrArchivePasswordBindingInvalid):
		writeError(w, http.StatusLocked, "ARCHIVE_PASSWORD_INVALID", "解压密码不正确，请重新输入。")
	case errors.Is(err, archive.ErrArchivePasswordInvalid):
		writeError(w, http.StatusUnprocessableEntity, "ARCHIVE_PASSWORD_INVALID", "解压密码不正确，请重新输入。")
	case errors.Is(err, archive.ErrEncryptedRAR):
		writeError(w, http.StatusUnprocessableEntity, "ARCHIVE_PASSWORD_REQUIRED", "此压缩包已加密，请输入解压密码。")
	case errors.Is(err, archive.ErrMultiVolumeRAR):
		writeError(w, http.StatusUnprocessableEntity, "MULTI_VOLUME_RAR_NOT_SUPPORTED", err.Error())
	case errors.Is(err, archive.ErrInvalidRAR), errors.Is(err, archive.ErrUnsupportedRAR):
		writeError(w, http.StatusUnprocessableEntity, "INVALID_RAR", err.Error())
	case errors.Is(err, remotemount.ErrSelfMountLoop):
		writeError(w, http.StatusBadRequest, "REMOTE_SELF_MOUNT_LOOP", "禁止将本机 MangaAlpha 实例挂载为自身的远端源。")
	case errors.Is(err, remotemount.ErrMountCycleDetected):
		writeError(w, http.StatusBadRequest, "REMOTE_MOUNT_CYCLE_DETECTED", "检测到远端套娃挂载环路或超过最大跳数限制（最多 3 跳）。")
	case errors.Is(err, remotemount.ErrUpstreamUnlockRateLimited):
		w.Header().Set("Retry-After", "60")
		writeError(w, http.StatusTooManyRequests, "TOO_MANY_REQUESTS", "远端解压密码验证过于频繁，请稍后再试。")
	case errors.Is(err, archive.ErrVirtualUnlockUnsupported), errors.Is(err, remotemount.ErrUpstreamUnlockUnsupported):
		writeError(w, http.StatusBadRequest, "VIRTUAL_UNLOCK_UNSUPPORTED", "该远端挂载源不支持代理校验归档密码。")
	case errors.Is(err, remotemount.ErrUpstreamAuthFailed):
		writeError(w, http.StatusBadGateway, "REMOTE_READ_FAILED", "上游远端书库鉴权失败，请检查远端账号凭据。")
	case errors.Is(err, archive.ErrUnsupportedProvider):
		writeError(w, http.StatusBadRequest, "INVALID_PROVIDER", err.Error())
	case errors.Is(err, archive.ErrVirtualRemoteBook):
		writeError(w, http.StatusBadRequest, "VIRTUAL_BOOK_NO_ARCHIVE_FILE", archive.ErrVirtualRemoteBook.Error())
	case errors.Is(err, archive.ErrUnsupportedArchive):
		writeError(w, http.StatusUnsupportedMediaType, "UNSUPPORTED_ARCHIVE", err.Error())
	default:
		s.logger.Error("archive request", "error", err)
		writeError(w, http.StatusBadGateway, "REMOTE_READ_FAILED", "Failed to read the comic archive.")
	}
}

func makePlaceholder() []byte {
	img := image.NewRGBA(image.Rect(0, 0, 320, 480))
	for y := 0; y < 480; y++ {
		for x := 0; x < 320; x++ {
			shade := uint8(40)
			if (x/32+y/32)%2 == 0 {
				shade = 48
			}
			img.Set(x, y, color.RGBA{shade, shade, shade, 255})
		}
	}
	var buffer bytes.Buffer
	_ = png.Encode(&buffer, img)
	return buffer.Bytes()
}

func (s *Server) writeUncachedPlaceholder(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Length", fmt.Sprint(len(s.placeholder)))
	_, _ = w.Write(s.placeholder)
}
