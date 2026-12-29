package companion

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sync"
	"syscall"
	"time"
)

var (
	version     = "1.4.2"
	buildNumber = "dev"
)

func Run() {
	if len(os.Args) == 4 && os.Args[1] == "--apply-update" {
		if err := runUpdateHelper(os.Args[2], os.Args[3]); err != nil {
			fatalDialog("Companion update failed", err.Error())
		}
		return
	}
	confirmMarker := ""
	if len(os.Args) == 3 && os.Args[1] == "--confirm-update" {
		confirmMarker = os.Args[2]
	}
	dataDir, err := appDataDir()
	if err != nil {
		fatalDialog("ZZZ Wallpaper Companion", err.Error())
		return
	}
	loadLanguage(dataDir)
	releaseInstance, alreadyRunning, err := acquireSingleInstance()
	if err != nil {
		fatalDialog("Companion could not start", err.Error())
		return
	}
	if alreadyRunning {
		config, configErr := newConfigStore(filepath.Join(dataDir, "settings.json"))
		if configErr == nil && companionResponding(config.Get().Port) {
			infoDialog("ZZZ Wallpaper Companion", "The companion is already running. Open Settings from its tray icon.")
		} else {
			infoDialog("ZZZ Wallpaper Companion", "Another companion is running but not answering. If it stays stuck, end it in Task Manager and start the companion again.")
		}
		return
	}
	defer releaseInstance()
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		fatalDialog("ZZZ Wallpaper Companion", err.Error())
		return
	}
	if confirmMarker == "" && maybeLaunchPendingUpdate(dataDir) {
		return
	}
	logWriter, err := setupLogging(dataDir)
	if err == nil {
		defer logWriter.Close()
	}
	appLog.Info("session start",
		"version", version, "build", buildNumber,
		"os", runtime.GOOS+"/"+runtime.GOARCH, "go", runtime.Version(),
		"pid", os.Getpid(), "dataDir", dataDir)
	// GUI builds have no visible stderr. Keep runtime panics and fatal
	// errors available even when they happen outside the main goroutine.
	if crashFile, crashErr := os.OpenFile(filepath.Join(dataDir, "crash.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); crashErr == nil {
		if err := debug.SetCrashOutput(crashFile, debug.CrashOptions{}); err != nil {
			appLog.Warn("enable crash log", "err", err)
		}
		crashFile.Close()
	}

	config, err := newConfigStore(filepath.Join(dataDir, "settings.json"))
	if err != nil {
		fatalDialog("Invalid companion settings", err.Error())
		return
	}
	if config.Get().LaunchOnStartup {
		if err := setLaunchOnStartup(true); err != nil {
			appLog.Warn("refresh startup entry", "err", err)
		}
	}
	resolver := newResolver(dataDir, config)
	ffmpeg := newFFmpegManager(dataDir)
	updater := newUpdateManager(dataDir)
	server := newAPIServer(config, resolver, ffmpeg)
	listener, connectionWarning, err := server.prepareListener()
	if err != nil {
		fatalDialog("Companion settings unavailable", err.Error())
		return
	}
	settingsPort := listener.Addr().(*net.TCPAddr).Port

	serverLog.Info("settings page", "url", settingsURL(settingsPort))

	if connectionWarning != "" {
		serverLog.Warn("connection unavailable", "detail", connectionWarning)
		go func() {
			infoDialog("Companion connection unavailable", connectionWarning+" Open Settings from the notification-area icon to fix it.")
		}()
	}
	quit := make(chan struct{})
	var quitOnce sync.Once
	requestQuit := func() { quitOnce.Do(func() { close(quit) }) }
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	go func() { <-sigCh; requestQuit() }()

	go func() {
		if confirmMarker != "" && connectionWarning == "" {
			if err := os.WriteFile(confirmMarker, []byte("ready\n"), 0o600); err != nil {
				updateLog.Warn("confirm update", "err", err)
			}
		}
		err := server.http.Serve(listener)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			serverLog.Error("server stopped", "err", err)
			fatalDialog("Companion could not start", err.Error())
			requestQuit()
		}
	}()

	go dependencyLoop(config, resolver, ffmpeg, updater, quit)
	go wallpaperPatchLoop(dataDir, quit)
	go func() {
		if err := runTray(config, dataDir, resolver, updater, requestQuit, settingsPort, connectionWarning); err != nil {
			if runtime.GOOS == "windows" {
				trayLog.Warn("tray unavailable", "err", err)
			} else {
				trayLog.Debug("tray unavailable", "err", err)
			}
		}
	}()

	<-quit
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = server.Shutdown(ctx)
	appLog.Info("companion stopped")
}

func appDataDir() (string, error) {
	if override := os.Getenv("ZZZ_COMPANION_DATA_DIR"); override != "" {
		return filepath.Abs(override)
	}
	if root := os.Getenv("LOCALAPPDATA"); root != "" {
		return filepath.Join(root, "ZZZWallpaperCompanion"), nil
	}
	if runtime.GOOS == "windows" {
		return "", errors.New("LOCALAPPDATA is not available")
	}
	if xdg := os.Getenv("XDG_DATA_HOME"); xdg != "" {
		return filepath.Join(xdg, "ZZZWallpaperCompanion"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "share", "ZZZWallpaperCompanion"), nil
}

func dependencyLoop(config *ConfigStore, resolver *Resolver, ffmpeg *FFmpegManager, updater *UpdateManager, quit <-chan struct{}) {
	check := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
		defer cancel()
		if err := resolver.Update(ctx); err != nil {
			if errors.Is(err, errYTDLPUpdating) {
				ytdlpLog.Debug("update skipped: already running")
			} else {
				ytdlpLog.Warn("yt-dlp update failed", "err", err)
			}
		} else {
			ytdlpLog.Info("yt-dlp ready")
		}
		if err := ffmpeg.Ensure(ctx); err != nil {
			ffmpegLog.Warn("FFmpeg setup failed", "err", err)
		} else {
			ffmpegLog.Info("FFmpeg ready")
		}
		if config.Get().AutoUpdate && runtime.GOOS == "windows" {
			result, err := updater.CheckAndStage(ctx)
			if err != nil {
				updateLog.Warn("companion update check", "err", err)
			} else if result.UpdateStaged {
				updateLog.Info("companion update staged", "version", result.LatestVersion)
			}
		}
	}
	check()
	ticker := time.NewTicker(24 * time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			check()
		case <-quit:
			return
		}
	}
}

func settingsURL(port int) string { return fmt.Sprintf("http://127.0.0.1:%d/settings", port) }
