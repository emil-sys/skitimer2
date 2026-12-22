package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"ski-timing-daemon/internal/config"
	"ski-timing-daemon/internal/fsm"
	"ski-timing-daemon/internal/logging"
	"ski-timing-daemon/internal/onvif"
	"ski-timing-daemon/internal/serial"
	"ski-timing-daemon/internal/signage"
	"ski-timing-daemon/internal/storage"
	"ski-timing-daemon/internal/updater"
	"ski-timing-daemon/internal/web"
)

var (
	version = "dev"
	commit  = "local"
)

func main() {
	configPath := flag.String("config", "./config.json", "Path to JSON configuration file")
	showVersion := flag.Bool("version", false, "Print version, commit, and architecture information and exit")
	flag.Parse()

	if *showVersion {
		fmt.Printf("ski-timing-daemon %s (%s) %s/%s\n", version, commit, runtime.GOOS, runtime.GOARCH)
		return
	}

	// Capture executable path at startup before any self-update rename can mark /proc/self/exe as "(deleted)".
	exePath := updater.ResolveExePath()

	cfg, migratedFields, err := config.LoadAndMigrate(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "configuration error: %v\nHint: copy config.example.json to %s and adjust values.\n", err, *configPath)
		os.Exit(1)
	}

	logger, logRing, logCloser, err := logging.Setup(cfg.Logging)
	if err != nil {
		fmt.Fprintf(os.Stderr, "logging setup failed: %v\n", err)
		os.Exit(1)
	}

	if len(migratedFields) > 0 {
		logger.Info("config.json automatically migrated with new default fields (backup written to config.json.bak)",
			"config", *configPath,
			"added_fields", migratedFields,
		)
	}

	logger.Info("starting ski-timing-daemon",
		"version", version,
		"commit", commit,
		"os", runtime.GOOS,
		"arch", runtime.GOARCH,
		"exe", exePath,
		"config", *configPath,
		"listen", cfg.Web.ListenAddr,
		"serial_device", cfg.Serial.Device,
		"db_path", cfg.Storage.DBPath,
	)

	store, err := storage.Open(cfg.Storage.DBPath)
	if err != nil {
		logger.Error("failed to initialize SQLite storage", "error", err)
		_ = logCloser.Close()
		os.Exit(1)
	}

	signageClient := signage.NewClient(cfg.Signage, logger)
	onvifClient := onvif.NewClient(cfg.ONVIF, logger)
	updaterMgr := updater.NewManager(cfg.Updater, version, commit, exePath, logger)
	wsHub := web.NewHub(logger)

	machine := fsm.New(
		cfg.Timing,
		cfg.Serial,
		cfg.Signage,
		store,
		signageClient,
		onvifClient,
		logger,
		wsHub.Broadcast,
	)
	machine.SetOverlayConfig(cfg.Overlay)

	restartCh := make(chan struct{}, 1)
	requestRestart := func() {
		select {
		case restartCh <- struct{}{}:
		default:
		}
	}

	serialReader := serial.NewReader(cfg.Serial, logger, machine.HandleFrame)
	webServer := web.NewServer(
		cfg,
		*configPath,
		machine,
		serialReader,
		store,
		signageClient,
		onvifClient,
		updaterMgr,
		logRing,
		wsHub,
		requestRestart,
		logger,
	)

	rootCtx, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stopSignals()

	// Non-blocking startup ONVIF clock sync (compensates drifted RK3588 system clocks without internet).
	go func() {
		syncCtx, cancel := context.WithTimeout(rootCtx, 5*time.Second)
		defer cancel()
		if _, err := onvifClient.SyncClock(syncCtx); err != nil {
			logger.Warn("initial ONVIF clock sync failed (will retry automatically on auth error)", "error", err)
		}
	}()

	serialDone := make(chan struct{})
	go func() {
		defer close(serialDone)
		serialReader.Run(rootCtx)
	}()

	webErrCh := make(chan error, 1)
	go func() {
		webErrCh <- webServer.Start(rootCtx)
	}()

	shouldReExec := false

	select {
	case <-rootCtx.Done():
		logger.Info("shutdown signal received; stopping daemon gracefully")
	case <-restartCh:
		logger.Info("graceful self-restart requested; stopping subsystems before re-exec")
		shouldReExec = true
		stopSignals()
	case err := <-webErrCh:
		if err != nil {
			logger.Error("HTTP server terminated unexpectedly", "error", err)
			stopSignals()
		}
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := webServer.Shutdown(shutdownCtx); err != nil {
		logger.Warn("HTTP server shutdown error", "error", err)
	}

	select {
	case <-serialDone:
	case <-time.After(2 * time.Second):
		logger.Warn("serial reader shutdown timed out")
	}

	machine.Shutdown()

	if err := store.Close(); err != nil {
		logger.Error("failed closing SQLite database", "error", err)
	}

	if shouldReExec {
		logger.Info("executing graceful re-exec", "exe", exePath, "args", os.Args)
		_ = logCloser.Close()
		if err := updater.ReExec(exePath); err != nil {
			fmt.Fprintf(os.Stderr, "graceful re-exec failed: %v\n", err)
			os.Exit(1)
		}
		return
	}

	logger.Info("ski-timing-daemon stopped cleanly")
	_ = logCloser.Close()
}
