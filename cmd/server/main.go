package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/xJogger/fake-komga-115/internal/app"
	"github.com/xJogger/fake-komga-115/internal/buildinfo"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/httpserver"
	"github.com/xJogger/fake-komga-115/internal/updater"
)

func main() {
	// Line-1 watch-agent early dispatch before server flags, DB open, or heavy init. INVARIANT(§5.8)
	if isWatchAgentInvocation(os.Args, os.Getenv) {
		os.Exit(runWatchAgent(watchAgentArgs(os.Args), os.Getenv))
	}
	var (
		host        = flag.String("host", envOr("FK115_HOST", "0.0.0.0"), "listen host")
		port        = flag.Int("port", envInt("FK115_PORT", 25600), "listen port")
		dataDirFlag = flag.String("data-dir", "", "data directory (overrides FK115_DATA_DIR and the platform default)")
		openBrowser = flag.Bool(
			"open-browser",
			envBool("FK115_OPEN_BROWSER", runtime.GOOS == "windows"),
			"open the web bookshelf after the server starts",
		)
		noTray = flag.Bool(
			"no-tray",
			envBool("FK115_NO_TRAY", false),
			"disable the Windows system tray icon and run headless",
		)
		trustedProxies = flag.String(
			"trusted-proxies",
			envOr("FK115_TRUSTED_PROXIES", ""),
			"comma-separated trusted reverse proxy IPs/CIDRs or presets ('default'/'private', 'cloudflare', 'none'; empty defaults to loopback and private networks)",
		)
		showVersion = flag.Bool("version", false, "print version and exit")
		waitPID     = flag.Int("wait-pid", 0, "internal: wait for previous process PID to exit before starting")
	)
	flag.Parse()
	explicitDataDir := false
	explicitPort := false
	flag.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "data-dir":
			explicitDataDir = true
		case "port":
			explicitPort = true
		}
	})
	envPortRaw, envPortExists := os.LookupEnv("FK115_PORT")
	hasEnvPort := envPortExists && strings.TrimSpace(envPortRaw) != ""
	portManagedBy := app.ResolvePortManagedBy(runtime.GOOS, "", app.IsDockerEnv(), explicitPort, hasEnvPort)
	dataDir, dataDirWarning, err := prepareStartupDataDir(*showVersion, *waitPID,
		func() { printVersionForPlatform(buildinfo.Version) }, waitForPIDExit,
		func() (string, error, error) {
			return resolveStartupDataDir(runtime.GOOS, *dataDirFlag, explicitDataDir, systemWindowsDataDirDeps())
		})
	if *showVersion {
		return
	}

	trayMode := isWindowsTrayEnabled(*noTray)
	shelfURL := localAdminURL(*host, *port)
	exitOnStartupError(err, trayMode, *port, shelfURL)
	dirLock, lockErr := acquireDataDirLock(dataDir)
	exitOnStartupError(lockErr, trayMode, *port, shelfURL)
	defer dirLock.Release()
	cleanupStaleUpdateFilesForCurrentExe()

	logger, logPath, closeLogger := newServerLogger(dataDir, trayMode)
	defer closeLogger()
	logger.Info("starting mangaalpha",
		"version", buildinfo.Version,
		"os", runtime.GOOS,
		"arch", runtime.GOARCH,
		"host", *host,
		"port", *port,
		"port_managed_by", portManagedBy,
		"tray", trayMode,
	)
	if dataDirWarning != nil {
		logger.Warn("data directory fallback", "error", dataDirWarning)
	}
	if runtime.GOOS == "windows" {
		logger.Info("using data directory", "path", dataDir)
	}

	parentCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithCancel(parentCtx)
	defer cancel()

	a, err := app.New(ctx, app.Options{
		Host:                 *host,
		Port:                 *port,
		PortManagedBy:        portManagedBy,
		DataDir:              dataDir,
		Logger:               logger,
		TrustedProxies:       *trustedProxies,
		InitialAdminUsername: os.Getenv("FK115_ADMIN_USERNAME"),
		InitialAdminPassword: os.Getenv("FK115_ADMIN_PASSWORD"),
		OnPortChanged:        updateTrayPort,
	})
	if err != nil {
		diagnostics.WriteStartupFailure(dataDir, "server", "startup", err)
		logger.Error("initialize application", "error", err)
		if trayMode {
			showStartupErrorDialog(err, *port, shelfURL, logPath)
		}
		os.Exit(1)
	}
	activePort := a.Port()
	shelfURL = localAdminURL(*host, activePort)
	adminURL := strings.TrimRight(shelfURL, "/") + "/admin"
	errCh, err := a.Start()
	if err != nil {
		diagnostics.WriteStartupFailure(dataDir, "server", "startup", err)
		logger.Error("start server", "error", err)
		_ = a.Close()
		if trayMode {
			showStartupErrorDialog(err, activePort, shelfURL, logPath)
		}
		os.Exit(1)
	}
	// Start has finished initializing SQLite and successfully bound the listener.
	cleanupPreviousExecutableForCurrentExe()
	if *openBrowser {
		go func() {
			time.Sleep(250 * time.Millisecond)
			if err := openURL(runtime.GOOS, shelfURL); err != nil {
				logger.Warn("open browser", "error", err, "url", shelfURL)
			}
		}()
	}

	var (
		updatePlanMu sync.Mutex
		updatePlan   *updater.SelfUpdatePlan
	)
	if restartCh := a.UpdateRestartCh(); restartCh != nil {
		go func() {
			select {
			case <-ctx.Done():
			case plan, ok := <-restartCh:
				if ok {
					updatePlanMu.Lock()
					p := plan
					updatePlan = &p
					updatePlanMu.Unlock()
					cancel()
				}
			}
		}()
	}

	var runErr error
	if trayMode {
		runErr = runPlatformLoop(ctx, cancel, errCh, trayConfig{
			Version:  buildinfo.Version,
			Host:     *host,
			Port:     activePort,
			ShelfURL: shelfURL,
			AdminURL: adminURL,
			DataDir:  dataDir,
			LogPath:  logPath,
			IconPNG:  httpserver.AppIconPNG(),
			Logger:   logger,
		})
	} else {
		select {
		case <-ctx.Done():
		case runErr = <-errCh:
		}
	}

	if runErr != nil {
		logger.Error("server stopped", "error", runErr)
		_ = a.Close()
		if trayMode {
			curPort := a.Port()
			showStartupErrorDialog(runErr, curPort, localAdminURL(*host, curPort), logPath)
		}
		os.Exit(1)
	}

	updatePlanMu.Lock()
	pendingPlan := updatePlan
	updatePlanMu.Unlock()

	shutdownTimeout := 15 * time.Second
	if pendingPlan != nil {
		shutdownTimeout = 10 * time.Second
	}
	closeErr := shutdownAndCloseApp(a, shutdownTimeout, 10*time.Second, func(err error) {
		if pendingPlan != nil {
			err = updater.UpdateError("关闭 HTTP 服务时遇到问题", err)
		}
		logger.Error("shutdown", "error", err)
	})
	if pendingPlan == nil {
		if closeErr != nil {
			logger.Error("close application", "error", closeErr)
		}
		return
	}

	if closeErr != nil {
		pendingPlan.CleanupStaging()
		safeErr := updater.UpdateError("服务资源未能及时关闭，已停止自升级", closeErr)
		logger.Error(safeErr.Error())
		closeLogger()
		_, _ = fmt.Fprintln(os.Stderr, safeErr)
		os.Exit(1)
	}
	closeLogger()
	dirLock.Release()
	restartDataDir := dataDir
	if explicitDataDir {
		restartDataDir = ""
	}
	if err := applySelfUpdateAndRestart(*pendingPlan, os.Args, os.Environ(), restartDataDir, trayMode); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, updater.FormatApplyFailure(err))
		os.Exit(1)
	}
}

type appShutdownCloser interface {
	Shutdown(context.Context) error
	CloseContext(context.Context) error
}

func shutdownAndCloseApp(
	a appShutdownCloser,
	shutdownTimeout, closeTimeout time.Duration,
	onShutdownErr func(error),
) error {
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer shutdownCancel()
	if err := a.Shutdown(shutdownCtx); err != nil && onShutdownErr != nil {
		onShutdownErr(err)
	}
	closeCtx, closeCancel := context.WithTimeout(context.Background(), closeTimeout)
	defer closeCancel()
	return a.CloseContext(closeCtx)
}

func envOr(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func envInt(key string, fallback int) int {
	var value int
	if _, err := fmt.Sscanf(os.Getenv(key), "%d", &value); err == nil && value > 0 {
		return value
	}
	return fallback
}

func envBool(key string, fallback bool) bool {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return fallback
	}
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return fallback
	}
	return parsed
}

func localAdminURL(host string, port int) string {
	host = strings.TrimSpace(host)
	switch host {
	case "", "0.0.0.0":
		host = "127.0.0.1"
	case "::", "[::]":
		host = "::1"
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(port)) + "/"
}

func openURL(goos, url string) error {
	name, args, err := browserCommand(goos, url)
	if err != nil {
		return err
	}
	command := exec.Command(name, args...)
	configureCommandForPlatform(command)
	if err := command.Start(); err != nil {
		return err
	}
	go func() { _ = command.Wait() }()
	return nil
}

func exitOnStartupError(err error, trayMode bool, port int, shelfURL string) {
	if err == nil {
		return
	}
	_, _ = fmt.Fprintln(os.Stderr, err)
	if trayMode {
		showStartupErrorDialog(err, port, shelfURL, "")
	}
	os.Exit(1)
}

func browserCommand(goos, url string) (string, []string, error) {
	switch goos {
	case "windows":
		return "rundll32.exe", []string{"url.dll,FileProtocolHandler", url}, nil
	case "darwin":
		return "open", []string{url}, nil
	case "linux":
		return "xdg-open", []string{url}, nil
	default:
		return "", nil, errors.New("opening a browser is not supported on " + goos)
	}
}
