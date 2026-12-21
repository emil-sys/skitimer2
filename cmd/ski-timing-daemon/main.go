package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"ski-timing-daemon/internal/config"
	"ski-timing-daemon/internal/fsm"
	"ski-timing-daemon/internal/logging"
	"ski-timing-daemon/internal/onvif"
	"ski-timing-daemon/internal/serial"
	"ski-timing-daemon/internal/signage"
	"ski-timing-daemon/internal/storage"
	"ski-timing-daemon/internal/web"
)

var (
	version = "dev"
	commit  = "local"
)

func main() {
	configPath := flag.String("config", "./config.json", "Path to JSON configuration file")
	showVersion := flag.Bool("version", false, "Print version information and exit")
	flag.Parse()

	if *showVersion {
		fmt.Printf("ski-timing-daemon %s (%s)\n", version, commit)
		return
	}

	cfg, err := config.Load(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "configuration error: %v\nHint: copy config.example.json to %s and adjust values.\n", err, *configPath)
		os.Exit(1)
	}

	logger, logCloser, err := logging.Setup(cfg.Logging)
	if err != nil {
		fmt.Fprintf(os.Stderr, "logging setup failed: %v\n", err)
		os.Exit(1)
	}
	defer func() {
		_ = logCloser.Close()
	}()

	logger.Info("starting ski-timing-daemon",
		"version", version,
		"commit", commit,
		"config", *configPath,
		"listen", cfg.Web.ListenAddr,
		"serial_device", cfg.Serial.Device,
		"db_path", cfg.Storage.DBPath,
	)

	store, err := storage.Open(cfg.Storage.DBPath)
	if err != nil {
		logger.Error("failed to initialize SQLite storage", "error", err)
		os.Exit(1)
	}
	defer func() {
		if err := store.Close(); err != nil {
			logger.Error("failed closing SQLite database", "error", err)
		}
	}()

	signageClient := signage.NewClient(cfg.Signage, logger)
	onvifClient := onvif.NewClient(cfg.ONVIF, logger)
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

	serialReader := serial.NewReader(cfg.Serial, logger, machine.HandleFrame)
	webServer := web.NewServer(cfg, machine, serialReader, store, signageClient, onvifClient, wsHub, logger)

	rootCtx, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stopSignals()

	serialDone := make(chan struct{})
	go func() {
		defer close(serialDone)
		serialReader.Run(rootCtx)
	}()

	webErrCh := make(chan error, 1)
	go func() {
		webErrCh <- webServer.Start(rootCtx)
	}()

	select {
	case <-rootCtx.Done():
		logger.Info("shutdown signal received; stopping daemon gracefully")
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
	logger.Info("ski-timing-daemon stopped cleanly")
}

