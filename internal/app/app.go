package app

// INVARIANT(§2.9, §3.5)

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/buildinfo"
	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/cd2watch"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/extmeta"
	"github.com/xJogger/fake-komga-115/internal/feedback"
	"github.com/xJogger/fake-komga-115/internal/fswatch"
	"github.com/xJogger/fake-komga-115/internal/gdrive"
	"github.com/xJogger/fake-komga-115/internal/httpserver"
	"github.com/xJogger/fake-komga-115/internal/ingest"
	"github.com/xJogger/fake-komga-115/internal/kobo"
	"github.com/xJogger/fake-komga-115/internal/maintenance"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
	"github.com/xJogger/fake-komga-115/internal/pipeline"
	"github.com/xJogger/fake-komga-115/internal/remotemount"
	"github.com/xJogger/fake-komga-115/internal/scanner"
	"github.com/xJogger/fake-komga-115/internal/thumbnail"
	"github.com/xJogger/fake-komga-115/internal/updater"
	"github.com/xJogger/fake-komga-115/internal/upgrade"
	"github.com/xJogger/fake-komga-115/internal/webdav"
	"golang.org/x/time/rate"
)

const SettingDiagnosticsVerbose = "diagnostics_verbose"

// StartupStagger configures staggered start delays for background maintenance
// workers so the HTTP server stays responsive immediately after binding.
type StartupStagger struct {
	WarmShelfDelay          time.Duration
	FTSStartDelay           time.Duration
	GalleryMaintenanceDelay time.Duration
	BangumiAutoUpgradeDelay time.Duration
}

func defaultStartupStagger() StartupStagger {
	return StartupStagger{
		WarmShelfDelay:          2 * time.Second,
		FTSStartDelay:           4 * time.Second,
		GalleryMaintenanceDelay: 6 * time.Second,
		BangumiAutoUpgradeDelay: 8 * time.Second,
	}
}

type Options struct {
	Host                 string
	Port                 int
	PortManagedBy        string
	DataDir              string
	Logger               *slog.Logger
	LoopbackToken        string
	TrustedProxies       string
	InitialAdminUsername string
	InitialAdminPassword string
	OnPortChanged        func(int)
	StartupStagger       *StartupStagger
	RemoteMountOptions   []remotemount.Option
}

type App struct {
	server        *http.Server
	httpSrv       *httpserver.Server
	rawHandler    http.Handler
	routes        http.Handler
	store         *database.Store
	scanner       *scanner.Manager
	ingest        *ingest.Coordinator
	fsWatch       *fswatch.Manager
	cd2Watch      *cd2watch.Subscriber
	pipelines     *pipeline.Manager
	thumbs        *thumbnail.Service
	covers        *thumbnail.BatchManager
	tasks         *maintenance.Manager
	cache         *cache.Manager
	archive       *archive.Service
	webdavMgr     *webdav.Manager
	gdriveMgr     *gdrive.Manager
	remoteMount   *remotemount.Manager
	Kobo          *kobo.Service
	bangumi       *bangumi.Service
	metadata      *extmeta.Manager
	updater       *updater.Service
	feedback      *feedback.Service
	diag          *diagnostics.Recorder
	logger        *slog.Logger
	upgradeGate   *upgrade.Gate
	listenAddr    atomic.Value
	warmCancel    context.CancelFunc
	warmDone      chan struct{}
	upgradeCtx    context.Context
	upgradeCancel context.CancelFunc
	upgradeWG     sync.WaitGroup
	bgGateCtx     context.Context
	bgGateCancel  context.CancelFunc
	bgGateWG      sync.WaitGroup
	publicCov     *publicBangumiCoverFetcher
	closeOnce     sync.Once
	closeDone     chan struct{}
	closeErr      error

	host           string
	port           int
	portManagedBy  string
	onPortChanged  func(int)
	stagger        StartupStagger
	initStartedAt  time.Time
	srvMu          sync.Mutex
	activeSrv      *activeHTTPServer
	drainingSrvs   map[*activeHTTPServer]struct{}
	shuttingDown   bool
	errCh          chan error
	errChClosed    bool
	drainDelay     time.Duration
	shutdownCh     chan struct{}
	shutdownChOnce sync.Once

	lanOpMu       sync.Mutex
	lanMu         sync.Mutex
	lanServer     *http.Server
	lanBaseCancel context.CancelFunc
	lanPort       int
	lanAddr       string
	lanErr        string
}

func New(ctx context.Context, options Options) (*App, error) {
	initStart := time.Now()
	if options.LoopbackToken != "" && options.Host != "127.0.0.1" {
		return nil, errors.New("loopback guard requires IPv4 loopback")
	}
	if options.Logger == nil {
		options.Logger = slog.Default()
	}
	stagger := defaultStartupStagger()
	if options.StartupStagger != nil {
		stagger = *options.StartupStagger
	}
	dataDir, err := filepath.Abs(options.DataDir)
	if err != nil {
		return nil, fmt.Errorf("resolve data directory: %w", err)
	}
	dataDir = filepath.Clean(dataDir)
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, err
	}
	diagRecorder, err := diagnostics.New(dataDir, false)
	if err != nil {
		return nil, fmt.Errorf("init diagnostics: %w", err)
	}
	diagnostics.SetDefault(diagRecorder)

	stageStart := time.Now()
	options.Logger.Info("startup stage start", "stage", "database")
	upgradeGate := upgrade.NewGate(options.Logger)
	store, err := database.OpenWithOptions(filepath.Join(dataDir, "fake-komga-115.db"), database.OpenOptions{
		Logger:             options.Logger,
		FTSStartDelay:      stagger.FTSStartDelay,
		DeferUpgradeToGate: true,
		DeferFTSStart:      true,
		UpgradeGate:        upgradeGate,
	})
	if err != nil {
		diagRecorder.Record(diagnostics.Event{
			Level:     diagnostics.LevelError,
			Component: "app",
			Stage:     "startup",
			Action:    "open_db",
			Code:      diagnostics.ClassifyError(err),
			Detail:    err.Error(),
		})
		return nil, err
	}
	options.Logger.Info("startup stage complete", "stage", "database", "duration_ms", time.Since(stageStart).Milliseconds())

	portManagedBy := resolveAppPortManagedBy(options)
	effectivePort := options.Port
	if portManagedBy == "" {
		if rawPort, pErr := store.GetSetting(context.Background(), SettingListenPort); pErr == nil {
			if parsed, convErr := strconv.Atoi(strings.TrimSpace(rawPort)); convErr == nil && parsed >= 1024 && parsed <= 65535 {
				effectivePort = parsed
			}
		}
	}

	if rawVerbose, sErr := store.GetSetting(context.Background(), SettingDiagnosticsVerbose); sErr == nil {
		if parsed, pErr := strconv.ParseBool(strings.TrimSpace(rawVerbose)); pErr == nil {
			diagRecorder.SetVerbose(parsed)
		}
	}
	if err := seedInitialAdminFromOptions(context.Background(), store, options); err != nil {
		store.Close()
		return nil, err
	}
	cacheManager, err := cache.New(store, filepath.Join(dataDir, "cache"))
	if err != nil {
		store.Close()
		return nil, err
	}
	client := oneonefive.New(store, options.Logger)
	webdavManager := webdav.NewManager()
	proxyURLProvider := func(ctx context.Context) string {
		proxy, _ := store.GetSetting(ctx, bangumi.SettingProxyURL)
		return proxy
	}
	gdriveManager := gdrive.NewManager(store, gdrive.WithProxyURLProvider(func() string {
		return proxyURLProvider(context.Background())
	}))
	var httpSrvRef atomic.Pointer[httpserver.Server]
	var thumbsRef atomic.Pointer[thumbnail.Service]
	rmOpts := append([]remotemount.Option{
		remotemount.WithLocalServerHooks(remotemount.LocalServerHooks{
			OnLibrarySynced: func(libraryID string, _ remotemount.SyncCounts) {
				if srv := httpSrvRef.Load(); srv != nil {
					srv.NotifyRemoteLibrarySynced(libraryID)
				}
			},
			OnSeriesCoverChanged: func(libraryID, remoteSeriesID string) {
				if thumbs := thumbsRef.Load(); thumbs != nil {
					thumbs.InvalidateVirtualCover(libraryID, "series", remoteSeriesID)
				}
			},
			RangeCacheMaxBytes: func(ctx context.Context) int64 {
				return store.Int64Setting(ctx, "range_cache_max_bytes", remotemount.DefaultRangeCacheMaxBytes)
			},
		}),
	}, options.RemoteMountOptions...)
	remoteMountMgr := remotemount.New(store, cacheManager, options.Logger, rmOpts...)
	scanManager := scanner.NewWithWebDAV(store, client, webdavManager, options.Logger).WithGDrive(gdriveManager)
	scanManager.SetRemoteMountSyncer(remoteMountMgr)
	archiveService := archive.NewServiceWithWebDAV(store, client, webdavManager, cacheManager, options.Logger).WithGDrive(gdriveManager).WithVirtualMediaProvider(&remoteMountArchiveAdapter{mgr: remoteMountMgr})
	archiveService.SetComicInfoParser(parseBookComicInfo)

	stageStart = time.Now()
	options.Logger.Info("startup stage start", "stage", "bangumi")
	bangumiService, err := bangumi.NewServiceDeferred(store, filepath.Join(dataDir, "bangumi"), options.Logger)
	if err != nil {
		archiveService.Close()
		_ = remoteMountMgr.Close()
		_ = cacheManager.Close()
		scanManager.Close()
		store.Close()
		return nil, err
	}
	options.Logger.Info("startup stage complete", "stage", "bangumi", "duration_ms", time.Since(stageStart).Milliseconds())

	stageStart = time.Now()
	thumbnailService, err := thumbnail.NewWithDataDir(
		store, filepath.Join(dataDir, "thumbnails", "series"), dataDir, options.Logger,
	)
	if err != nil {
		_ = bangumiService.Close()
		archiveService.Close()
		_ = remoteMountMgr.Close()
		_ = cacheManager.Close()
		scanManager.Close()
		store.Close()
		return nil, err
	}
	options.Logger.Info("startup stage complete", "stage", "thumbnails", "duration_ms", time.Since(stageStart).Milliseconds())
	thumbsRef.Store(thumbnailService)
	thumbnailService.SetBangumiCoverFetcher(bangumiService.FetchCoverBytes)
	thumbnailService.WithVirtualCoverFetcher(&remoteMountThumbnailAdapter{mgr: remoteMountMgr})
	archiveService.SetEPUBCoverSink(thumbnailService)
	thumbnailService.SetTankobonMatcher(func(ctx context.Context, series database.Series, meta database.SeriesMetadata, books []thumbnail.VolumeMatchBook, allowLive bool) ([]thumbnail.VolumeMatchResult, error) {
		subjectID := *meta.BgmSubjectID
		relations, err := bangumiService.OfflineBookRelations(ctx, subjectID)
		if err == nil && len(relations.Tankobons) == 0 && len(relations.Related) == 0 && allowLive {
			relations.Tankobons, err = bangumiService.TankobonsForSubject(ctx, subjectID, true)
		}
		if err != nil {
			return nil, err
		}
		if len(relations.Tankobons) == 0 && len(relations.Related) == 0 && series.BooksCount > 1 {
			return nil, nil
		}
		volumes := make([]bangumi.VolumeMatchBook, len(books))
		for i, book := range books {
			volumes[i] = bangumi.VolumeMatchBook{BookID: book.BookID, Name: book.Name, Number: book.Number}
		}
		matches := bangumi.MatchBooksToSeriesRelationsWithContext(subjectID, series.EffectiveOneShot(), series.Name, series.RelativePath, volumes, relations)
		for i := range matches {
			match := &matches[i]
			if match.MatchedBy == "oneshot_fallback" {
				match.NSFWKnown = relations.Parent.NSFWKnown
				match.NSFW = meta.IsNSFW || relations.Parent.NSFW
			}
		}
		if allowLive {
			bangumiService.VerifyTankobonRatings(ctx, matches)
		}
		out := make([]thumbnail.VolumeMatchResult, 0, len(matches))
		for _, match := range matches {
			if match.NSFW && !meta.IsNSFW && (meta.NSFWLock || strings.HasPrefix(match.MatchedBy, "related_")) {
				continue
			}
			out = append(out, thumbnail.VolumeMatchResult{
				BookID: match.BookID, SubjectID: match.SubjectID, ParentSubjectID: subjectID, CoverURL: match.CoverURL, NSFW: match.NSFW, NSFWKnown: match.NSFWKnown,
			})
		}
		return out, nil
	})

	stageStart = time.Now()
	options.Logger.Info("startup stage start", "stage", "extmeta")
	externalCovers, err := extmeta.NewCoverService(extmeta.CoverConfig{DataDir: dataDir, ProxyURLProvider: proxyURLProvider})
	var metadataManager *extmeta.Manager
	if err == nil {
		metadataManager, err = extmeta.NewManager(store, bangumiService, externalCovers, dataDir, options.Logger, extmeta.ManagerOptions{
			ProxyURLProvider: proxyURLProvider, ImportedCoversDir: filepath.Join(dataDir, "imported-covers"),
		})
	}
	if err != nil {
		thumbnailService.Close()
		_ = bangumiService.Close()
		archiveService.Close()
		_ = remoteMountMgr.Close()
		_ = cacheManager.Close()
		scanManager.Close()
		store.Close()
		return nil, err
	}
	options.Logger.Info("startup stage complete", "stage", "extmeta", "duration_ms", time.Since(stageStart).Milliseconds())

	stageStart = time.Now()
	options.Logger.Info("startup stage start", "stage", "kobo")
	koboService, err := kobo.NewService(ctx, dataDir, store, archiveService)
	if err != nil {
		metadataManager.Close()
		thumbnailService.Close()
		_ = bangumiService.Close()
		archiveService.Close()
		_ = remoteMountMgr.Close()
		_ = cacheManager.Close()
		scanManager.Close()
		store.Close()
		return nil, fmt.Errorf("init Kobo service: %w", err)
	}
	options.Logger.Info("startup stage complete", "stage", "kobo", "duration_ms", time.Since(stageStart).Milliseconds())
	koboService.SetFirstPageThumbnailHook(func(ctx context.Context, book database.Book, page1 []byte) {
		if err := thumbnailService.GenerateBookThumbnail(ctx, book, page1); err != nil && !errors.Is(err, context.Canceled) {
			options.Logger.Warn("generate kobo first-page book thumbnail", "book_id", book.ID, "error", err)
		}
	})
	store.SetBookVersionMigrationHook(koboService.MigrateLegacyBookVersions)
	store.SetImportedCoverCleanup(metadataManager.RemoveUnusedImportedCovers)
	store.SetBookCustomCoverCleanup(thumbnailService.RemoveUnusedBookCustomCovers)
	thumbnailService.SetExternalCoverFetcher(metadataManager.FetchCover)
	publicCovers := rate.NewLimiter(12, 8)
	publicCoverFetcher := newPublicBangumiCoverFetcherWithTransport(bangumiService.SharedTransport)
	thumbnailService.SetPublicBangumiCoverFetcher(func(ctx context.Context, coverURL string, subjectID int64) ([]byte, error) {
		if err := publicCovers.Wait(ctx); err != nil {
			return nil, err
		}
		return publicCoverFetcher.fetch(ctx, proxyURLProvider(ctx), coverURL, subjectID)
	})
	thumbnailService.SetBookExternalCoverFetcher(func(ctx context.Context, sourceID, entryID, parentEntryID, coverURL string) ([]byte, string, error) {
		if sourceID == "" {
			cover, err := externalCovers.GetOrFetch(ctx, "book-custom", entryID, coverURL)
			return cover.Bytes, cover.MediaType, err
		}
		return metadataManager.FetchBookCover(ctx, sourceID, entryID, parentEntryID, coverURL)
	})
	thumbnailService.SetNSFWFallbackCoverFetcher(metadataManager.FetchFallbackNSFWCover, metadataManager.InvalidateFallbackCoverCache)

	coverManager := thumbnail.NewBatchManager(
		store, archiveService, thumbnailService, options.Logger,
	)
	maintenanceManager := maintenance.New(
		store, archiveService, thumbnailService, options.Logger,
	)
	pipelineManager := pipeline.NewDeferred(
		store, scanManager, bangumiService, coverManager, options.Logger,
	)
	pipelineManager.SetMetadataManager(metadataManager)
	ingestCoordinator := ingest.New(
		store, client, webdavManager, scanManager, options.Logger,
	)
	ingestCoordinator.SetScraper(metadataManager)
	fsWatchManager := fswatch.NewManager(
		store, ingestCoordinator, options.Logger, fswatch.ManagerOptions{},
	)
	cd2WatchSubscriber := cd2watch.NewSubscriber(
		store, ingestCoordinator, options.Logger, cd2watch.SubscriberOptions{},
	)
	updaterService := updater.NewService(store, options.Logger)
	updaterService.SetDataDir(dataDir)
	feedbackService := feedback.NewService(feedback.Options{
		Store:            feedback.NewSettingStore(store),
		ProxyURLProvider: proxyURLProvider,
		AppVersion:       buildinfo.Version,
		TelemetryMetrics: diagRecorder.Metrics(),
		UpgradeGate:      upgradeGate,
		RuntimeHintProvider: func() string {
			if portManagedBy == "docker" {
				return "docker"
			}
			if portManagedBy == "android" {
				return "android"
			}
			return ""
		},
		LibraryScaleProvider: func(ctx context.Context) feedback.TelemetryScaleRaw {
			raw := feedback.TelemetryScaleRaw{
				MainDBBytes: store.DatabaseSizeBytes(),
				AuxDBBytes:  sumAuxSQLiteBytes(dataDir),
			}
			if upgradeGate != nil && !upgradeGate.Ready() {
				return raw
			}
			qCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			adminCtx := database.WithUserScope(qCtx, database.UserScope{
				UserID:       database.PrimaryAdminUserID,
				IsAdmin:      true,
				AllLibraries: true,
				AllowNSFW:    true,
				ShowNSFW:     true,
			})
			libs, series, books, _, err := store.Counts(adminCtx)
			if err == nil {
				raw.LibrariesCount = int(libs)
				raw.SeriesCount = series
				raw.BooksCount = books
			}
			return raw
		},
		DiagnosticsExport: func(ctx context.Context) string {
			if diagRecorder == nil {
				return ""
			}
			return diagRecorder.ExportSanitized(500)
		},
	})
	handler := httpserver.New(
		store, client, scanManager, cacheManager, archiveService, thumbnailService,
		coverManager, maintenanceManager, httpserver.RuntimeInfo{
			DataDir:        dataDir,
			Host:           options.Host,
			Port:           effectivePort,
			PortManagedBy:  portManagedBy,
			TrustedProxies: options.TrustedProxies,
		}, options.Logger,
	).WithServices(webdavManager, bangumiService).WithGDrive(gdriveManager).WithRemoteMount(remoteMountMgr).WithPipeline(pipelineManager).WithIngest(ingestCoordinator).WithFSWatch(fsWatchManager).WithCD2Watch(cd2WatchSubscriber).WithDiagnostics(diagRecorder).WithTelemetryMetrics(diagRecorder.Metrics()).WithUpdater(updaterService).WithMetadata(metadataManager).WithKobo(koboService).WithFeedback(feedbackService).WithUpgradeGate(upgradeGate)
	httpSrvRef.Store(handler)
	scanManager.AddCompletionListener(func(libraryID, _, _, status string) {
		if status != "success" {
			return
		}
		if srv := httpSrvRef.Load(); srv != nil {
			srv.NotifyRemoteLibrarySynced(libraryID)
		}
	})
	ingestCoordinator.SetOnLibraryChanged(func(libraryID string) {
		if srv := httpSrvRef.Load(); srv != nil {
			srv.NotifyRemoteLibrarySynced(libraryID)
		}
	})
	if err := handler.CleanupMetadataUploads(); err != nil {
		options.Logger.Warn("clean up stale metadata uploads", "code", diagnostics.ClassifyError(err))
	}

	rawHandler := handler.Handler()
	var routes http.Handler = rawHandler
	if options.LoopbackToken != "" {
		routes = loopbackGuard(options.LoopbackToken, routes)
	}
	initialAddr := net.JoinHostPort(options.Host, strconv.Itoa(effectivePort))
	server := &http.Server{
		Addr:              initialAddr,
		Handler:           routes,
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	needMainUpgrade, err := store.NeedsStartupUpgrade(context.Background())
	if err != nil {
		pipelineManager.Close()
		koboService.Close()
		metadataManager.Close()
		thumbnailService.Close()
		_ = bangumiService.Close()
		archiveService.Close()
		_ = remoteMountMgr.Close()
		_ = cacheManager.Close()
		scanManager.Close()
		store.Close()
		return nil, fmt.Errorf("check main startup upgrade: %w", err)
	}
	needBangumiUpgrade := bangumiService != nil && bangumiService.HasPendingStartupUpgrade()
	needExtmetaUpgrade := metadataManager != nil && metadataManager.HasPendingStartupUpgrade()

	upgradeCtx, upgradeCancel := context.WithCancel(context.Background())
	bgGateCtx, bgGateCancel := context.WithCancel(context.Background())
	a := &App{
		server: server, httpSrv: handler, rawHandler: rawHandler, routes: routes, store: store, scanner: scanManager, ingest: ingestCoordinator, fsWatch: fsWatchManager, cd2Watch: cd2WatchSubscriber, pipelines: pipelineManager,
		thumbs: thumbnailService, covers: coverManager, tasks: maintenanceManager, cache: cacheManager, archive: archiveService, webdavMgr: webdavManager, gdriveMgr: gdriveManager, remoteMount: remoteMountMgr, bangumi: bangumiService,
		updater: updaterService, feedback: feedbackService, metadata: metadataManager, diag: diagRecorder, logger: options.Logger,
		upgradeGate: upgradeGate, upgradeCtx: upgradeCtx, upgradeCancel: upgradeCancel,
		bgGateCtx: bgGateCtx, bgGateCancel: bgGateCancel,
		publicCov: publicCoverFetcher, Kobo: koboService,
		host: options.Host, port: effectivePort, portManagedBy: portManagedBy, onPortChanged: options.OnPortChanged,
		stagger: stagger, initStartedAt: initStart,
		drainingSrvs: make(map[*activeHTTPServer]struct{}),
		drainDelay:   defaultOldPortDrainWait,
		shutdownCh:   make(chan struct{}),
	}
	if needMainUpgrade || needBangumiUpgrade || needExtmetaUpgrade {
		upgradeGate.BeginUpgrade()
		if needMainUpgrade {
			upgradeGate.RegisterTask("main_db_upgrade", "升级主数据库索引与短 ID")
		}
		if needBangumiUpgrade {
			upgradeGate.RegisterTask("bangumi_db_upgrade", "升级 Bangumi 离线数据库索引")
		}
		if needExtmetaUpgrade {
			upgradeGate.RegisterTask("extmeta_db_upgrade", "升级外部元数据侧车索引")
		}
		// Coordinate one-time startup migrations off the main startup thread while binding
		// lifecycle strictly to App.Shutdown/App.Close before store.Close(). On terminal
		// failure, explicitly MarkFailed + record a sanitized diagnostics event rather than
		// leaving the gate stuck in upgrading=true forever.
		a.upgradeWG.Add(1)
		go func() {
			defer a.upgradeWG.Done()
			recordFailure := func(phase string, err error) {
				if err == nil {
					return
				}
				diagRecorder.Record(diagnostics.Event{
					Level:     diagnostics.LevelError,
					Component: "app",
					Stage:     "startup",
					Action:    "upgrade_failed",
					Code:      diagnostics.ClassifyError(err),
					Detail:    diagnostics.SanitizeText(err.Error()),
					Meta:      map[string]any{"phase": phase},
				})
				upgradeGate.MarkFailed(err)
			}
			if needMainUpgrade {
				mainErr := store.RunStartupUpgrade(upgradeCtx, upgradeGate)
				if upgradeCtx.Err() != nil {
					return
				}
				if mainErr != nil {
					recordFailure("main_db_upgrade", mainErr)
					return
				}
			}
			if needBangumiUpgrade {
				upgradeGate.UpdateProgress("bangumi_db_upgrade", 0, 1, "upgrading local Bangumi offline archive")
				bErr := bangumiService.WaitStartupUpgrade(upgradeCtx)
				upgradeGate.FinishTask("bangumi_db_upgrade", bErr)
				if upgradeCtx.Err() != nil {
					return
				}
				if bErr != nil {
					recordFailure("bangumi_db_upgrade", bErr)
					return
				}
			}
			if needExtmetaUpgrade {
				upgradeGate.UpdateProgress("extmeta_db_upgrade", 0, 1, "upgrading local external metadata sidecars")
				eErr := metadataManager.WaitStartupUpgrade(upgradeCtx)
				upgradeGate.FinishTask("extmeta_db_upgrade", eErr)
				if upgradeCtx.Err() != nil {
					return
				}
				if eErr != nil {
					recordFailure("extmeta_db_upgrade", eErr)
					return
				}
			}
			upgradeGate.MarkReady()
		}()
	}

	// Gate routine background tasks behind UpgradeMaintenanceGate without blocking startup.
	handler.StartTelemetryLoop(bgGateCtx)
	store.StartSearchFTSWorker(stagger.FTSStartDelay)
	a.runAfterUpgrade(metadataManager.StartScheduler)
	a.runAfterUpgrade(bangumiService.StartBackgroundLoops)
	a.runAfterUpgrade(pipelineManager.StartScheduler)
	a.runAfterUpgrade(func() {
		bangumiService.StartLegacyArchiveAutoUpgrade(stagger.BangumiAutoUpgradeDelay)
	})
	a.runAfterUpgrade(func() {
		remoteMountMgr.Start(bgGateCtx)
	})
	handler.WithPortSwitcher(a.SwitchPort)
	options.Logger.Info("application initialized", "port", effectivePort, "port_managed_by", portManagedBy, "duration_ms", time.Since(initStart).Milliseconds())
	return a, nil
}

// UpgradeGate returns the startup UpgradeMaintenanceGate coordinating one-time major migrations.
func (a *App) UpgradeGate() *upgrade.Gate {
	if a == nil {
		return nil
	}
	return a.upgradeGate
}

func (a *App) runAfterUpgrade(fn func()) {
	if fn == nil {
		return
	}
	if a.upgradeGate == nil || a.upgradeGate.Ready() {
		fn()
		return
	}
	a.bgGateWG.Add(1)
	go func() {
		defer a.bgGateWG.Done()
		if err := a.upgradeGate.WaitReady(a.bgGateCtx); err != nil {
			return
		}
		fn()
	}()
}

func (a *App) Diagnostics() *diagnostics.Recorder { return a.diag }
func (a *App) Updater() *updater.Service          { return a.updater }
func (a *App) UpdateRestartCh() <-chan updater.SelfUpdatePlan {
	if a == nil || a.updater == nil {
		return nil
	}
	return a.updater.RestartCh()
}

func (a *App) HasAdmin(ctx context.Context) (bool, error) {
	return a.store.HasAdmin(ctx)
}

func (a *App) SetDiagnosticsVerbose(ctx context.Context, verbose bool) error {
	if err := a.store.SetSetting(ctx, SettingDiagnosticsVerbose, strconv.FormatBool(verbose)); err != nil {
		return err
	}
	a.diag.SetVerbose(verbose)
	return nil
}

// StartLANServer starts an auxiliary 0.0.0.0:<port> HTTP listener sharing the
// standard authenticated MangaAlpha handler (without the Android WebView
// loopback cookie guard) so LAN devices and Komga clients can connect.
// Requires an initialized administrator password before binding.
func (a *App) StartLANServer(port int) (string, error) {
	if port < 1024 || port > 65535 {
		err := errors.New("LAN port must be between 1024 and 65535")
		a.setLANError(err.Error())
		return "", err
	}
	claimed, err := a.store.HasAdmin(context.Background())
	if err != nil {
		a.setLANError(err.Error())
		return "", err
	}
	if !claimed {
		err := errors.New("administrator password must be configured before enabling LAN server")
		a.setLANError(err.Error())
		a.diag.Record(diagnostics.Event{
			Level:     diagnostics.LevelWarn,
			Component: "app",
			Stage:     "lan_server",
			Action:    "start_blocked",
			Code:      "ADMIN_REQUIRED",
			Detail:    err.Error(),
			Meta:      map[string]any{"port": port, "lanEnabled": false},
		})
		return "", err
	}

	a.lanOpMu.Lock()
	defer a.lanOpMu.Unlock()

	if a.isShuttingDown() {
		return "", httpserver.ErrServerShuttingDown
	}

	a.lanMu.Lock()
	if a.lanServer != nil && a.lanPort == port {
		addr := a.lanAddr
		a.lanMu.Unlock()
		return addr, nil
	}
	prev := a.lanServer
	prevCancel := a.lanBaseCancel
	a.lanServer = nil
	a.lanBaseCancel = nil
	a.lanPort = 0
	a.lanAddr = ""
	a.lanErr = ""
	a.lanMu.Unlock()

	if prev != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		shErr := prev.Shutdown(ctx)
		cancel()
		if prevCancel != nil {
			prevCancel()
		}
		if shErr != nil {
			_ = prev.Close()
		}
	}

	if a.isShuttingDown() {
		return "", httpserver.ErrServerShuttingDown
	}

	addr := net.JoinHostPort("0.0.0.0", strconv.Itoa(port))
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		a.setLANError(err.Error())
		a.diag.Record(diagnostics.Event{
			Level:     diagnostics.LevelError,
			Component: "app",
			Stage:     "lan_server",
			Action:    "bind_failed",
			Code:      diagnostics.ClassifyError(err),
			Detail:    err.Error(),
			Meta:      map[string]any{"port": port, "lanEnabled": false},
		})
		return "", err
	}
	lanBaseCtx, lanBaseCancel := context.WithCancel(context.Background())
	srv := &http.Server{
		Addr:              addr,
		Handler:           a.rawHandler,
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       2 * time.Minute,
		BaseContext:       func(net.Listener) context.Context { return lanBaseCtx },
	}
	bound := listener.Addr().String()
	if a.isShuttingDown() {
		lanBaseCancel()
		_ = listener.Close()
		return "", httpserver.ErrServerShuttingDown
	}
	a.lanMu.Lock()
	a.lanServer = srv
	a.lanBaseCancel = lanBaseCancel
	a.lanPort = port
	a.lanAddr = bound
	a.lanErr = ""
	a.lanMu.Unlock()

	a.logger.Info("LAN server listening", "address", bound)
	a.diag.Record(diagnostics.Event{
		Level:     diagnostics.LevelInfo,
		Component: "app",
		Stage:     "lan_server",
		Action:    "started",
		Detail:    "auxiliary LAN listener started",
		Meta:      map[string]any{"port": port, "lanEnabled": true},
	})
	go func() {
		if err := srv.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			a.logger.Warn("LAN server stopped with error", "error", err)
			a.lanMu.Lock()
			if a.lanServer == srv {
				a.lanServer = nil
				a.lanBaseCancel = nil
				a.lanPort = 0
				a.lanAddr = ""
				a.lanErr = err.Error()
			}
			a.lanMu.Unlock()
			lanBaseCancel()
			a.diag.Record(diagnostics.Event{
				Level:     diagnostics.LevelError,
				Component: "app",
				Stage:     "lan_server",
				Action:    "serve_error",
				Code:      diagnostics.ClassifyError(err),
				Detail:    err.Error(),
				Meta:      map[string]any{"port": port, "lanEnabled": false},
			})
		}
	}()
	return bound, nil
}

func (a *App) isShuttingDown() bool {
	a.srvMu.Lock()
	defer a.srvMu.Unlock()
	return a.shuttingDown
}

func (a *App) StopLANServer() error {
	return a.stopLANServer(context.Background())
}

func (a *App) stopLANServer(ctx context.Context) error {
	a.lanOpMu.Lock()
	defer a.lanOpMu.Unlock()

	a.lanMu.Lock()
	srv := a.lanServer
	baseCancel := a.lanBaseCancel
	port := a.lanPort
	a.lanServer = nil
	a.lanBaseCancel = nil
	a.lanPort = 0
	a.lanAddr = ""
	a.lanErr = ""
	a.lanMu.Unlock()
	if srv == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	err := srv.Shutdown(ctx)
	if baseCancel != nil {
		baseCancel()
	}
	if err != nil {
		_ = srv.Close()
	}
	a.logger.Info("LAN server stopped", "port", port)
	a.diag.Record(diagnostics.Event{
		Level:     diagnostics.LevelInfo,
		Component: "app",
		Stage:     "lan_server",
		Action:    "stopped",
		Detail:    "auxiliary LAN listener stopped",
		Meta:      map[string]any{"port": port, "lanEnabled": false},
	})
	return err
}

func (a *App) LANStatus() (active bool, port int, lastErr string) {
	a.lanMu.Lock()
	defer a.lanMu.Unlock()
	return a.lanServer != nil, a.lanPort, a.lanErr
}

func (a *App) setLANError(msg string) {
	a.lanMu.Lock()
	a.lanErr = msg
	a.lanMu.Unlock()
}

func (a *App) Run() error {
	errCh, err := a.Start()
	if err != nil {
		return err
	}
	return <-errCh
}

// ListenAddr returns the bound TCP address after Start succeeds (useful when Port is 0, e.g., embedded mobile runtimes).
func (a *App) ListenAddr() string {
	if v, ok := a.listenAddr.Load().(string); ok && v != "" {
		return v
	}
	a.srvMu.Lock()
	addr := net.JoinHostPort(a.host, strconv.Itoa(a.port))
	a.srvMu.Unlock()
	return addr
}

func waitContextDelay(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return ctx.Err() == nil
	}
}

// Start binds the listening socket before returning. Callers can safely open a
// browser after this succeeds without racing a later bind failure.
func (a *App) Start() (<-chan error, error) {
	a.srvMu.Lock()
	if a.shuttingDown {
		a.srvMu.Unlock()
		return nil, httpserver.ErrServerShuttingDown
	}
	listenTarget := net.JoinHostPort(a.host, strconv.Itoa(a.port))
	listener, err := net.Listen("tcp", listenTarget)
	if err != nil {
		a.srvMu.Unlock()
		return nil, err
	}
	addr := listener.Addr().String()
	boundPort := a.port
	if tcpAddr, ok := listener.Addr().(*net.TCPAddr); ok && tcpAddr.Port > 0 {
		boundPort = tcpAddr.Port
	}
	baseCtx, cancelBase := context.WithCancel(context.Background())
	srv := newHTTPServer(addr, a.routes, baseCtx)
	inst := &activeHTTPServer{
		srv:        srv,
		cancelBase: cancelBase,
		port:       boundPort,
		addr:       addr,
		done:       make(chan struct{}),
	}
	a.port = boundPort
	a.server = srv
	a.activeSrv = inst
	a.listenAddr.Store(addr)
	a.httpSrv.SetRuntimePort(boundPort)
	errCh := make(chan error, 1)
	a.errCh = errCh
	a.errChClosed = false
	warmCtx, warmCancel := context.WithCancel(context.Background())
	warmDone := make(chan struct{})
	a.warmCancel, a.warmDone = warmCancel, warmDone
	a.srvMu.Unlock()

	a.logger.Info("server listening", "address", addr, "port", boundPort, "startup_duration_ms", time.Since(a.initStartedAt).Milliseconds())
	a.diag.Record(diagnostics.Event{
		Level:     diagnostics.LevelInfo,
		Component: "app",
		Stage:     "startup",
		Action:    "listening",
		Detail:    "HTTP server started",
		Meta:      map[string]any{"port": boundPort, "version": buildinfo.Version},
	})
	stagger := a.stagger
	go func() {
		defer close(warmDone)
		if a.upgradeGate != nil {
			if err := a.upgradeGate.WaitReady(warmCtx); err != nil {
				return
			}
		}
		var bgWG sync.WaitGroup
		bgWG.Add(1)
		go func() {
			defer bgWG.Done()
			if !waitContextDelay(warmCtx, stagger.WarmShelfDelay) {
				return
			}
			a.store.WarmShelf(warmCtx)
		}()
		if a.metadata != nil {
			bgWG.Add(1)
			go func() {
				defer bgWG.Done()
				if !waitContextDelay(warmCtx, stagger.GalleryMaintenanceDelay) {
					return
				}
				a.metadata.StartGalleryMaintenance()
			}()
		}
		if a.fsWatch != nil {
			a.fsWatch.Start(warmCtx)
		}
		if a.cd2Watch != nil {
			bgWG.Add(1)
			go func() {
				defer bgWG.Done()
				a.cd2Watch.Start()
			}()
		}
		bgWG.Wait()
	}()
	go a.serveHTTP(inst, listener)
	return errCh, nil
}

func (a *App) Shutdown(ctx context.Context) error {
	a.srvMu.Lock()
	a.shuttingDown = true
	active := a.activeSrv
	draining := make([]*activeHTTPServer, 0, len(a.drainingSrvs))
	for inst := range a.drainingSrvs {
		draining = append(draining, inst)
	}
	a.srvMu.Unlock()
	a.signalShutdownCh()

	a.cancelWork()
	a.diag.Record(diagnostics.Event{
		Level:     diagnostics.LevelInfo,
		Component: "app",
		Stage:     "shutdown",
		Action:    "stop",
		Detail:    "HTTP server shutting down",
	})
	lanErr := a.stopLANServer(ctx)

	targets := make([]*activeHTTPServer, 0, len(draining)+1)
	if active != nil {
		targets = append(targets, active)
	}
	targets = append(targets, draining...)

	var (
		wg    sync.WaitGroup
		errMu sync.Mutex
		errs  []error
	)
	if lanErr != nil {
		errs = append(errs, lanErr)
	}
	for _, target := range targets {
		wg.Add(1)
		go func(inst *activeHTTPServer) {
			defer wg.Done()
			// Drain active HTTP requests gracefully before canceling BaseContext;
			// SSE streams were already closed via a.cancelWork() -> CloseSSE().
			err := inst.srv.Shutdown(ctx)
			inst.cancelBase()
			if err != nil {
				_ = inst.srv.Close()
			}
			select {
			case <-inst.done:
			case <-ctx.Done():
			}
			if err != nil {
				errMu.Lock()
				errs = append(errs, err)
				errMu.Unlock()
			}
		}(target)
	}
	wg.Wait()

	if a.Kobo != nil {
		if koboErr := a.Kobo.Wait(ctx); koboErr != nil {
			errs = append(errs, koboErr)
		}
	}
	upgradeDone := make(chan struct{})
	go func() {
		defer close(upgradeDone)
		a.upgradeWG.Wait()
		a.bgGateWG.Wait()
	}()
	select {
	case <-upgradeDone:
	case <-ctx.Done():
		errs = append(errs, ctx.Err())
	}
	return errors.Join(errs...)
}

func (a *App) cancelWork() {
	if a.upgradeCancel != nil {
		a.upgradeCancel()
	}
	if a.bgGateCancel != nil {
		a.bgGateCancel()
	}
	if a.Kobo != nil {
		a.Kobo.Stop()
	}
	if a.httpSrv != nil {
		a.httpSrv.CloseSSE()
	}
	a.srvMu.Lock()
	warmCancel := a.warmCancel
	a.srvMu.Unlock()
	if warmCancel != nil {
		warmCancel()
	}
	if a.pipelines != nil {
		a.pipelines.Stop()
	}
	if a.ingest != nil {
		a.ingest.Stop()
	}
	a.tasks.Stop()
	a.covers.Stop()
	a.scanner.Stop()
	if a.bangumi != nil {
		a.bangumi.Stop()
	}
}

func (a *App) Close() error {
	return a.CloseContext(context.Background())
}

// CloseContext bounds the wait for teardown. Cleanup continues on timeout,
// but callers replacing the process must wait for successful closure.
func (a *App) CloseContext(ctx context.Context) error {
	a.closeOnce.Do(func() {
		a.cancelWork()
		a.closeDone = make(chan struct{})
		go func() {
			defer close(a.closeDone)
			a.closeErr = a.closeResources()
		}()
	})
	select {
	case <-a.closeDone:
		return a.closeErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (a *App) closeResources() error {
	a.signalShutdownCh()
	a.srvMu.Lock()
	a.shuttingDown = true
	warmDone := a.warmDone
	targets := make([]*activeHTTPServer, 0, 1+len(a.drainingSrvs))
	if a.activeSrv != nil {
		targets = append(targets, a.activeSrv)
	}
	for inst := range a.drainingSrvs {
		targets = append(targets, inst)
	}
	a.srvMu.Unlock()
	_ = a.StopLANServer()
	for _, inst := range targets {
		inst.cancelBase()
		_ = inst.srv.Close()
		<-inst.done
	}
	if warmDone != nil {
		<-warmDone
	}
	a.upgradeWG.Wait()
	a.bgGateWG.Wait()
	if a.fsWatch != nil {
		a.fsWatch.Close()
	}
	if a.cd2Watch != nil {
		a.cd2Watch.Close()
	}
	if a.pipelines != nil {
		a.pipelines.Close()
	}
	if a.ingest != nil {
		a.ingest.Close()
	}
	if a.metadata != nil {
		a.metadata.Close()
	}
	a.tasks.Close()
	a.covers.Close()
	if a.thumbs != nil {
		a.thumbs.Close()
	}
	a.scanner.Close()
	if a.Kobo != nil {
		a.Kobo.Close()
	}
	a.archive.Close()
	if a.remoteMount != nil {
		_ = a.remoteMount.Close()
	}
	var cacheErr error
	if a.cache != nil {
		cacheErr = a.cache.Close()
	}
	if a.updater != nil {
		a.updater.Close()
	}
	if a.httpSrv != nil {
		a.httpSrv.Close()
	}
	if a.feedback != nil {
		a.feedback.Close()
	}
	var bgmErr error
	if a.bangumi != nil {
		bgmErr = a.bangumi.Close()
	}
	if a.publicCov != nil {
		a.publicCov.closeIdleConnections()
	}
	if a.webdavMgr != nil {
		a.webdavMgr.Close()
	}
	if a.gdriveMgr != nil {
		a.gdriveMgr.Close()
	}
	return errors.Join(bgmErr, cacheErr, a.store.Close())
}

type publicBangumiCoverFetcher struct {
	mu              sync.Mutex
	proxy           string
	client          *http.Client
	newClient       func(proxy string) *http.Client
	sharedTransport func(proxy string) (*http.Transport, error)
	retryWaits      []time.Duration
	wait            func(context.Context, time.Duration) error
}

type errorRoundTripper struct{ err error }

func (e errorRoundTripper) RoundTrip(*http.Request) (*http.Response, error) { return nil, e.err }

func newPublicBangumiCoverFetcher() *publicBangumiCoverFetcher {
	return newPublicBangumiCoverFetcherWithTransport(nil)
}

func newPublicBangumiCoverFetcherWithTransport(sharedTransport func(proxy string) (*http.Transport, error)) *publicBangumiCoverFetcher {
	return &publicBangumiCoverFetcher{
		sharedTransport: sharedTransport,
		newClient: func(proxy string) *http.Client {
			if sharedTransport != nil {
				tr, err := sharedTransport(proxy)
				if err != nil {
					return &http.Client{Timeout: 20 * time.Second, Transport: errorRoundTripper{err: err}}
				}
				return &http.Client{Timeout: 20 * time.Second, Transport: tr}
			}
			return extmeta.NewSafeHTTPClient(proxy, 20*time.Second)
		},
		retryWaits: []time.Duration{250 * time.Millisecond, 600 * time.Millisecond},
		wait:       waitPublicCoverRetry,
	}
}

func waitPublicCoverRetry(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (f *publicBangumiCoverFetcher) httpClient(proxy string) *http.Client {
	proxy = strings.TrimSpace(proxy)
	f.mu.Lock()
	if f.client != nil && f.proxy == proxy {
		client := f.client
		f.mu.Unlock()
		return client
	}
	newClient := f.newClient
	if newClient == nil {
		newClient = func(p string) *http.Client {
			return extmeta.NewSafeHTTPClient(p, 20*time.Second)
		}
	}
	client := newClient(proxy)
	checkRedirect := client.CheckRedirect
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if !bangumi.IsAllowedBangumiCoverURL(req.URL.String()) {
			return bangumi.ErrCoverUnavailable
		}
		if checkRedirect != nil {
			return checkRedirect(req, via)
		}
		return nil
	}
	prev := f.client
	f.proxy = proxy
	f.client = client
	f.mu.Unlock()
	if prev != nil && prev.Transport != client.Transport {
		prev.CloseIdleConnections()
	}
	return client
}

func (f *publicBangumiCoverFetcher) closeIdleConnections() {
	f.mu.Lock()
	client := f.client
	f.mu.Unlock()
	if client != nil {
		client.CloseIdleConnections()
	}
}

func (f *publicBangumiCoverFetcher) fetch(ctx context.Context, proxy, coverURL string, subjectID int64) ([]byte, error) {
	if !bangumi.IsAllowedBangumiCoverURL(coverURL) {
		if subjectID <= 0 {
			return nil, bangumi.ErrCoverUnavailable
		}
		coverURL = bangumi.CoverEndpointURL(subjectID)
	}
	client := f.httpClient(proxy)
	waits := f.retryWaits
	if waits == nil {
		waits = []time.Duration{250 * time.Millisecond, 600 * time.Millisecond}
	}
	waitFn := f.wait
	if waitFn == nil {
		waitFn = waitPublicCoverRetry
	}
	const maxCoverBytes = 16 << 20
	var lastErr error
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, coverURL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", "MangaAlpha")
		resp, err := client.Do(req)
		if err != nil {
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
			if errors.Is(err, bangumi.ErrCoverUnavailable) {
				return nil, bangumi.ErrCoverUnavailable
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if errors.Is(err, extmeta.ErrInvalidProxyURL) || errors.Is(err, extmeta.ErrInvalidURL) || errors.Is(err, bangumi.ErrInvalidProxyURL) {
				return nil, err
			}
			lastErr = err
		} else {
			status := resp.StatusCode
			switch {
			case bangumi.IsPermanentCoverHTTPStatus(status):
				_ = resp.Body.Close()
				return nil, bangumi.ErrCoverUnavailable
			case status == http.StatusOK:
				if resp.Request != nil && strings.HasPrefix(path.Base(resp.Request.URL.Path), "no_icon_subject") {
					_ = resp.Body.Close()
					return nil, bangumi.ErrCoverUnavailable
				}
				raw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxCoverBytes+1))
				_ = resp.Body.Close()
				if readErr != nil {
					if ctx.Err() != nil {
						return nil, ctx.Err()
					}
					lastErr = readErr
				} else if len(raw) == 0 || len(raw) > maxCoverBytes {
					return nil, bangumi.ErrCoverUnavailable
				} else {
					return raw, nil
				}
			case bangumi.IsTransientCoverHTTPStatus(status):
				_ = resp.Body.Close()
				lastErr = fmt.Errorf("Bangumi cover download returned HTTP %d", status)
			default:
				_ = resp.Body.Close()
				return nil, fmt.Errorf("Bangumi cover download returned HTTP %d", status)
			}
		}
		if attempt >= len(waits) {
			return nil, lastErr
		}
		if wErr := waitFn(ctx, waits[attempt]); wErr != nil {
			return nil, wErr
		}
	}
}

func parseBookComicInfo(reader io.Reader) (database.BookScrapedMetadata, database.SeriesComicInfoBackfill, error) {
	meta, err := extmeta.ParseComicInfoXML(reader)
	if err != nil {
		return database.BookScrapedMetadata{}, database.SeriesComicInfoBackfill{}, err
	}
	var authors []database.Author
	for _, author := range meta.DetailedAuthors {
		authors = append(authors, database.Author{Name: author.Name, Role: author.Role})
	}
	var links []database.Link
	for _, link := range meta.Links {
		links = append(links, database.Link{Label: link.Label, URL: link.URL})
	}
	book := database.BookScrapedMetadata{
		Title: meta.Title, Summary: meta.Summary, Number: meta.Number, NumberSort: meta.NumberSort,
		ReleaseDate: meta.ReleaseDate, ISBN: meta.ISBN, Authors: authors, Tags: meta.Tags, Links: links,
		SeriesGroup: meta.SeriesGroup, StoryArc: meta.StoryArc, StoryArcNumber: meta.StoryArcNumber,
	}
	series := database.SeriesComicInfoBackfill{
		Title: meta.Series, TitleSort: meta.SeriesSort, Summary: meta.Summary,
		Publisher: meta.Publisher, Language: meta.LanguageISO, ReleaseDate: meta.ReleaseDate,
		TotalBookCount: meta.Count, AgeRating: meta.AgeRatingInt, ReadingDirection: meta.ReadingDirection,
		Genres: meta.Genres, Tags: meta.Tags, Authors: authors, Links: links, IsNSFW: meta.IsNSFW,
	}
	if meta.LocalizedSeries != "" {
		series.AlternateTitles = []database.AlternateTitle{{Title: meta.LocalizedSeries}}
	}
	return book, series, nil
}

func seedInitialAdminFromOptions(ctx context.Context, store *database.Store, options Options) error {
	user := strings.TrimSpace(options.InitialAdminUsername)
	pass := options.InitialAdminPassword
	if user == "" && pass == "" {
		return nil
	}
	claimed, err := store.HasAdmin(ctx)
	if err != nil {
		return fmt.Errorf("check administrator setup state: %w", err)
	}
	if claimed {
		options.Logger.Info("administrator already configured; ignoring FK115_ADMIN_USERNAME/FK115_ADMIN_PASSWORD")
		return nil
	}
	if user == "" || pass == "" {
		return errors.New("both FK115_ADMIN_USERNAME and FK115_ADMIN_PASSWORD must be set together for unattended initialization")
	}
	admin, err := store.ClaimAdmin(ctx, user, pass)
	if err != nil {
		return fmt.Errorf("initialize administrator from environment: %w", err)
	}
	options.Logger.Info("initial administrator configured from environment", "username", admin.Username)
	return nil
}

// sumAuxSQLiteBytes returns the combined byte size of local Bangumi and external
// metadata SQLite databases (and WAL/SHM sidecars) via shallow directory stats only.
func sumAuxSQLiteBytes(dataDir string) int64 {
	var total int64
	for _, sub := range []string{"bangumi", "extmeta"} {
		dir := filepath.Join(dataDir, sub)
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			name := strings.ToLower(entry.Name())
			if !strings.HasSuffix(name, ".db") && !strings.HasSuffix(name, ".db-wal") && !strings.HasSuffix(name, ".db-shm") && !strings.HasSuffix(name, ".sqlite") {
				continue
			}
			if info, err := entry.Info(); err == nil && info.Size() > 0 {
				total += info.Size()
			}
		}
	}
	return total
}

type remoteMountArchiveAdapter struct {
	mgr *remotemount.Manager
}

func (a *remoteMountArchiveAdapter) ListVirtualPages(ctx context.Context, lib database.Library, book database.Book) ([]archive.VirtualPageMeta, error) {
	pages, err := a.mgr.ListVirtualPages(ctx, lib, book)
	if err != nil {
		return nil, mapRemoteMountArchiveErr(err)
	}
	out := make([]archive.VirtualPageMeta, len(pages))
	for i, p := range pages {
		out[i] = archive.VirtualPageMeta{
			Index:     p.Index,
			Name:      p.Name,
			MediaType: p.MediaType,
			Width:     p.Width,
			Height:    p.Height,
		}
	}
	return out, nil
}

func (a *remoteMountArchiveAdapter) ReadVirtualPage(ctx context.Context, lib database.Library, book database.Book, pageNum int) (archive.VirtualPageContent, error) {
	data, err := a.mgr.ReadVirtualPage(ctx, lib, book, pageNum)
	if err != nil {
		return archive.VirtualPageContent{}, mapRemoteMountArchiveErr(err)
	}
	return archive.VirtualPageContent{
		Data:      data.Data,
		MediaType: data.MediaType,
		FileName:  data.FileName,
	}, nil
}

func (a *remoteMountArchiveAdapter) UnlockVirtualBook(ctx context.Context, lib database.Library, book database.Book, password string) (int, error) {
	n, err := a.mgr.UnlockVirtualBook(ctx, lib, book, password)
	if err != nil {
		return 0, mapRemoteMountArchiveErr(err)
	}
	return n, nil
}

func (a *remoteMountArchiveAdapter) OpenVirtualBookStream(ctx context.Context, lib database.Library, book database.Book) (archive.VirtualBookStream, error) {
	stream, err := a.mgr.OpenVirtualBookStream(ctx, lib, book)
	if err != nil {
		return archive.VirtualBookStream{}, mapRemoteMountArchiveErr(err)
	}
	return archive.VirtualBookStream{
		Body:        stream.Body,
		ContentType: stream.ContentType,
		FileName:    stream.FileName,
		Size:        stream.Size,
		ModTime:     stream.ModTime,
	}, nil
}

func mapRemoteMountArchiveErr(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, remotemount.ErrUpstreamPasswordRequired):
		return archive.ErrArchivePasswordRequired
	case errors.Is(err, remotemount.ErrUpstreamPasswordInvalid):
		return archive.ErrArchivePasswordInvalid
	case errors.Is(err, remotemount.ErrUpstreamEPUBUnsupported):
		return archive.ErrEPUBDRMUnsupported
	case errors.Is(err, remotemount.ErrUpstreamUnlockUnsupported):
		return archive.ErrVirtualUnlockUnsupported
	default:
		return err
	}
}

type remoteMountThumbnailAdapter struct {
	mgr *remotemount.Manager
}

func (a *remoteMountThumbnailAdapter) FetchVirtualCover(ctx context.Context, lib database.Library, seriesOrBook, remoteID, ifNoneMatch string) (thumbnail.VirtualCoverResult, error) {
	res, err := a.mgr.FetchVirtualCover(ctx, lib, seriesOrBook, remoteID, ifNoneMatch)
	if err != nil {
		return thumbnail.VirtualCoverResult{}, err
	}
	return thumbnail.VirtualCoverResult{
		Data:        res.Data,
		ContentType: res.ContentType,
		ETag:        res.ETag,
		NotModified: res.NotModified,
	}, nil
}

// The Android WebView uses a per-process cookie in addition to normal app
// authentication. The loopback port alone is not a security boundary.
func loopbackGuard(token string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, _ := net.SplitHostPort(r.Host)
		cookie, err := r.Cookie("fk115_mobile_guard")
		if host != "127.0.0.1" || err != nil || subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(token)) != 1 {
			http.NotFound(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}
