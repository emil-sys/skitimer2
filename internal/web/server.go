package web

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"ski-timing-daemon/internal/config"
	"ski-timing-daemon/internal/fsm"
	"ski-timing-daemon/internal/logging"
	"ski-timing-daemon/internal/onvif"
	"ski-timing-daemon/internal/serial"
	"ski-timing-daemon/internal/signage"
	"ski-timing-daemon/internal/storage"
	"ski-timing-daemon/internal/updater"
	webassets "ski-timing-daemon/web"
)

// Server exposes the timing overlay, admin UI, WebSocket feed, and REST APIs.
type Server struct {
	mu             sync.RWMutex
	cfg            config.Config
	configPath     string
	fsm            *fsm.Machine
	serial         *serial.Reader
	store          *storage.Store
	signage        *signage.Client
	onvif          *onvif.Client
	updater        *updater.Manager
	logRing        *logging.LogRingBuffer
	hub            *Hub
	requestRestart func()
	logger         *slog.Logger
	httpSrv        *http.Server
}

// NewServer wires all HTTP routes, embedded assets, and WebSocket endpoints.
func NewServer(
	cfg config.Config,
	configPath string,
	machine *fsm.Machine,
	serialReader *serial.Reader,
	store *storage.Store,
	signageClient *signage.Client,
	onvifClient *onvif.Client,
	updaterMgr *updater.Manager,
	logRing *logging.LogRingBuffer,
	hub *Hub,
	requestRestart func(),
	logger *slog.Logger,
) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	s := &Server{
		cfg:            cfg,
		configPath:     configPath,
		fsm:            machine,
		serial:         serialReader,
		store:          store,
		signage:        signageClient,
		onvif:          onvifClient,
		updater:        updaterMgr,
		logRing:        logRing,
		hub:            hub,
		requestRestart: requestRestart,
		logger:         logger.With("component", "web"),
	}

	mux := http.NewServeMux()
	s.registerRoutes(mux)

	s.httpSrv = &http.Server{
		Addr:              cfg.Web.ListenAddr,
		Handler:           s.loggingMiddleware(mux),
		ReadHeaderTimeout: 5 * time.Second,
	}
	return s
}

func (s *Server) registerRoutes(mux *http.ServeMux) {
	// Embedded static files (/static/overlay/*, /static/admin/*)
	staticHandler := http.StripPrefix("/static/", http.FileServer(http.FS(webassets.FS)))
	mux.Handle("/static/", staticHandler)

	// Main pages
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		http.Redirect(w, r, "/admin", http.StatusFound)
	})
	mux.HandleFunc("/overlay/timing", s.serveEmbeddedFile("overlay/timing.html", "text/html; charset=utf-8"))
	mux.HandleFunc("/admin", s.serveEmbeddedFile("admin/index.html", "text/html; charset=utf-8"))
	mux.HandleFunc("/admin/", s.serveEmbeddedFile("admin/index.html", "text/html; charset=utf-8"))

	// WebSocket & live state
	mux.HandleFunc("/ws", s.handleWS)
	mux.HandleFunc("/api/state", s.handleState)
	mux.HandleFunc("/api/raw-lines", s.handleRawLines)

	// Storage / external race software endpoints
	mux.HandleFunc("/api/runs", s.handleRunsJSON)
	mux.HandleFunc("/api/runs.csv", s.handleRunsCSV)
	mux.HandleFunc("/api/runs/reset-best", s.handleRunsResetBest)

	// Signage (slideshow.digital) diagnostics & control
	mux.HandleFunc("/api/signage/status", s.handleSignageStatus)
	mux.HandleFunc("/api/signage/layouts", s.handleSignageLayouts)
	mux.HandleFunc("/api/signage/screenshot", s.handleSignageScreenshot)
	mux.HandleFunc("/api/signage/reload", s.handleSignageReload)
	mux.HandleFunc("/api/signage/reboot", s.handleSignageReboot)
	mux.HandleFunc("/api/signage/brightness", s.handleSignageBrightness)
	mux.HandleFunc("/api/signage/power", s.handleSignagePower)
	mux.HandleFunc("/api/signage/beep", s.handleSignageBeep)
	mux.HandleFunc("/api/test/layout/idle", s.handleTestLayoutIdle)
	mux.HandleFunc("/api/test/layout/timing", s.handleTestLayoutTiming)

	// ONVIF camera control
	mux.HandleFunc("/api/test/onvif/preset-start", s.handleOnvifPresetStart)
	mux.HandleFunc("/api/test/onvif/preset-panorama", s.handleOnvifPresetPanorama)
	mux.HandleFunc("/api/test/onvif/presets", s.handleOnvifPresets)
	mux.HandleFunc("/api/test/onvif/preset", s.handleOnvifPresetCustom)
	mux.HandleFunc("/api/test/onvif/sync-clock", s.handleOnvifSyncClock)

	// Multi-skier simulation
	mux.HandleFunc("/api/sim/start", s.handleSimStart)
	mux.HandleFunc("/api/sim/finish", s.handleSimFinish)
	mux.HandleFunc("/api/sim/timeout", s.handleSimTimeout)
	mux.HandleFunc("/api/sim/raw", s.handleSimRaw)
	mux.HandleFunc("/api/sim/reset", s.handleSimReset)

	// Configuration & live overlay transparency
	mux.HandleFunc("/api/config", s.handleConfig)
	mux.HandleFunc("/api/overlay/alpha", s.handleOverlayAlpha)

	// System info, live logs, graceful restart & 1-click self-update / rollback
	mux.HandleFunc("/api/system/info", s.handleSystemInfo)
	mux.HandleFunc("/api/system/logs", s.handleSystemLogs)
	mux.HandleFunc("/api/system/restart", s.handleSystemRestart)
	mux.HandleFunc("/api/system/update/check", s.handleUpdateCheck)
	mux.HandleFunc("/api/system/update/github", s.handleUpdateGitHub)
	mux.HandleFunc("/api/system/update/upload", s.handleUpdateUpload)
	mux.HandleFunc("/api/system/update/rollback", s.handleUpdateRollback)
}

// Start runs the HTTP server and a periodic WebSocket heartbeat for clock synchronization.
func (s *Server) Start(ctx context.Context) error {
	go s.heartbeatLoop(ctx)

	s.logger.Info("HTTP server listening", "addr", s.cfg.Web.ListenAddr)
	err := s.httpSrv.ListenAndServe()
	if err != nil && err != http.ErrServerClosed {
		return err
	}
	return nil
}

// Shutdown gracefully drains HTTP connections.
func (s *Server) Shutdown(ctx context.Context) error {
	return s.httpSrv.Shutdown(ctx)
}

func (s *Server) heartbeatLoop(ctx context.Context) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if s.hub.ClientCount() > 0 {
				s.hub.Broadcast(s.fsm.Snapshot())
			}
		}
	}
}

func (s *Server) serveEmbeddedFile(relPath, contentType string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		data, err := fs.ReadFile(webassets.FS, relPath)
		if err != nil {
			http.Error(w, "embedded asset not found", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(data)
	}
}

func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	s.hub.ServeWS(w, r, s.fsm.Snapshot())
}

func (s *Server) getCfg() config.Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg
}

func (s *Server) handleState(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w)
		return
	}
	cfg := s.getCfg()
	resp := map[string]any{
		"snapshot":   s.fsm.Snapshot(),
		"serial":     s.serial.Status(),
		"ws_clients": s.hub.ClientCount(),
		"config": map[string]any{
			"layout_idle":           cfg.Signage.LayoutIdle,
			"layout_timing":         cfg.Signage.LayoutTiming,
			"preset_start_token":    cfg.ONVIF.PresetStartToken,
			"preset_panorama_token": cfg.ONVIF.PresetPanoramaToken,
			"signage_dry_run":       cfg.Signage.DryRun,
			"onvif_dry_run":         cfg.ONVIF.DryRun,
			"post_run_hold_sec":     cfg.Timing.PostRunHoldSeconds,
			"runner_timeout_sec":    cfg.Timing.RunnerTimeoutSeconds,
			"overlay":               cfg.Overlay,
		},
	}
	if s.updater != nil {
		resp["build"] = s.updater.Info()
	}
	if s.onvif != nil {
		resp["onvif"] = s.onvif.Status()
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleRawLines(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w)
		return
	}
	limit := parseIntQuery(r, "limit", 25)
	if limit > 50 {
		limit = 50
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": s.serial.Status(),
		"lines":  s.serial.RecentLines(limit),
	})
}

func (s *Server) handleRunsJSON(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w)
		return
	}
	filter := parseRunFilter(r, 100)
	runs, err := s.store.ListRuns(r.Context(), filter)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"count": len(runs),
		"runs":  runs,
	})
}

func (s *Server) handleRunsCSV(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w)
		return
	}
	filter := parseRunFilter(r, 1000)
	runs, err := s.store.ListRuns(r.Context(), filter)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	filename := fmt.Sprintf("ski_runs_%s.csv", time.Now().Format("2006-01-02"))
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Header().Set("Cache-Control", "no-store")
	if err := storage.WriteRunsCSV(w, runs); err != nil {
		s.logger.Error("failed writing CSV export", "error", err)
	}
}

// --- Signage endpoints ---

func (s *Server) handleSignageStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w)
		return
	}
	writeJSON(w, http.StatusOK, s.signage.Health(r.Context()))
}

func (s *Server) handleSignageLayouts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w)
		return
	}
	layouts, err := s.signage.GetLayouts(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"layouts": layouts,
	})
}

func (s *Server) handleSignageScreenshot(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w)
		return
	}
	displayID := r.URL.Query().Get("displayId")
	img, contentType, err := s.signage.Screenshot(r.Context(), true, displayID)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-store, max-age=0")
	_, _ = w.Write(img)
}

func (s *Server) handleTestLayoutIdle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w)
		return
	}
	if err := s.signage.SetIdleLayout(r.Context()); err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "layout": s.getCfg().Signage.LayoutIdle})
}

func (s *Server) handleTestLayoutTiming(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w)
		return
	}
	if err := s.signage.SetTimingLayout(r.Context()); err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "layout": s.getCfg().Signage.LayoutTiming})
}

func (s *Server) handleSignageReload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w)
		return
	}
	if err := s.signage.Reload(r.Context()); err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleSignageReboot(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w)
		return
	}
	if err := s.signage.Reboot(r.Context()); err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleSignageBrightness(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w)
		return
	}
	var req struct {
		Value int `json:"value"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if err := s.signage.SetBrightness(r.Context(), req.Value); err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "value": req.Value})
}

func (s *Server) handleSignagePower(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w)
		return
	}
	var req struct {
		Value bool `json:"value"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if err := s.signage.SetScreenPower(r.Context(), req.Value); err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "value": req.Value})
}

func (s *Server) handleSignageBeep(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w)
		return
	}
	if err := s.signage.Beep(r.Context()); err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// --- ONVIF endpoints ---

func (s *Server) handleOnvifPresetStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w)
		return
	}
	if err := s.onvif.GotoStartPreset(r.Context()); err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "preset_token": s.onvif.PresetStartToken()})
}

func (s *Server) handleOnvifPresetPanorama(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w)
		return
	}
	if err := s.onvif.GotoPanoramaPreset(r.Context()); err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "preset_token": s.onvif.PresetPanoramaToken()})
}

func (s *Server) handleOnvifPresetCustom(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w)
		return
	}
	var req struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Token) == "" {
		writeError(w, http.StatusBadRequest, "missing preset token")
		return
	}
	if err := s.onvif.GotoPreset(r.Context(), req.Token); err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "preset_token": req.Token})
}

func (s *Server) handleOnvifPresets(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w)
		return
	}
	presets, err := s.onvif.GetPresets(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"presets":               presets,
		"preset_start_token":    s.onvif.PresetStartToken(),
		"preset_panorama_token": s.onvif.PresetPanoramaToken(),
	})
}

// --- Simulation endpoints ---

func (s *Server) handleSimStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w)
		return
	}
	var req struct {
		Bib int `json:"bib"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Bib <= 0 {
		writeError(w, http.StatusBadRequest, "bib must be a positive integer")
		return
	}

	ch := 3
	if cfg := s.getCfg(); len(cfg.Serial.StartChannels) > 0 {
		ch = cfg.Serial.StartChannels[0]
	}
	now := time.Now()
	raw := serial.BuildTNFrame(req.Bib, int(now.Unix()%10000), ch, now, "SIM")
	frame := s.serial.ProcessRawLine(raw, "sim")

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"frame":    frame,
		"snapshot": s.fsm.Snapshot(),
	})
}

func (s *Server) handleSimFinish(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w)
		return
	}
	var req struct {
		Bib       int   `json:"bib"`
		ElapsedMs int64 `json:"elapsed_ms"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Bib <= 0 {
		writeError(w, http.StatusBadRequest, "bib must be a positive integer")
		return
	}

	elapsedMs := req.ElapsedMs
	if elapsedMs <= 0 {
		snap := s.fsm.Snapshot()
		found := false
		for _, ar := range snap.ActiveRuns {
			if ar.Bib == req.Bib {
				elapsedMs = snap.ServerNowMs - ar.StartEpochMs
				found = true
				break
			}
		}
		if !found {
			elapsedMs = 12345
		}
		minMs := int64(s.getCfg().Timing.MinRunSeconds * 1000)
		if elapsedMs < minMs {
			elapsedMs = minMs + 125
		}
	}

	raw := serial.BuildRRFrame(req.Bib, elapsedMs)
	frame := s.serial.ProcessRawLine(raw, "sim")

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"frame":    frame,
		"snapshot": s.fsm.Snapshot(),
	})
}

func (s *Server) handleSimTimeout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w)
		return
	}
	var req struct {
		Bib int `json:"bib"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Bib <= 0 {
		writeError(w, http.StatusBadRequest, "bib must be a positive integer")
		return
	}
	if err := s.fsm.SimulateTimeout(req.Bib); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"snapshot": s.fsm.Snapshot(),
	})
}

func (s *Server) handleSimRaw(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w)
		return
	}
	var req struct {
		Line string `json:"line"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Line) == "" {
		writeError(w, http.StatusBadRequest, "line must not be empty")
		return
	}

	line := req.Line
	// Convenience for HTML text inputs where typing Tab moves focus:
	// allow literal "\t" / "\r" / "\n" escape sequences if no real tab is present.
	if !strings.Contains(line, "\t") && strings.Contains(line, `\t`) {
		line = strings.ReplaceAll(line, `\t`, "\t")
	}
	line = strings.ReplaceAll(line, `\r`, "\r")
	line = strings.ReplaceAll(line, `\n`, "\n")

	frame := s.serial.ProcessRawLine(line, "sim")
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       frame.Status == serial.StatusAccepted,
		"frame":    frame,
		"snapshot": s.fsm.Snapshot(),
	})
}

func (s *Server) handleSimReset(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w)
		return
	}
	s.fsm.ForceReset()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"snapshot": s.fsm.Snapshot(),
	})
}

// --- Configuration & Live Overlay Endpoints ---

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		cfg := s.getCfg()
		resp := map[string]any{
			"ok":          true,
			"config":      cfg,
			"config_path": s.configPath,
		}
		if s.updater != nil {
			resp["build"] = s.updater.Info()
		}
		writeJSON(w, http.StatusOK, resp)

	case http.MethodPut:
		// Layer incoming JSON onto DefaultConfig() so omitted new fields retain safe defaults.
		newCfg := config.DefaultConfig()
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&newCfg); err != nil {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("ungültiges JSON: %v", err))
			return
		}
		if err := newCfg.Validate(); err != nil {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("Validierungsfehler: %v", err))
			return
		}
		if err := config.SaveAtomic(s.configPath, newCfg); err != nil {
			writeError(w, http.StatusInternalServerError, fmt.Sprintf("Speichern fehlgeschlagen: %v", err))
			return
		}

		s.mu.Lock()
		oldCfg := s.cfg
		s.cfg = newCfg
		s.mu.Unlock()

		// Hot-apply runtime settings immediately across subsystems.
		s.applyRuntimeConfig(newCfg)
		restartNeeded, reasons := config.RequiresRestart(oldCfg, newCfg)

		s.logger.Info("configuration updated via /api/config",
			"config_path", s.configPath,
			"restart_required", restartNeeded,
			"restart_reasons", reasons,
		)

		writeJSON(w, http.StatusOK, map[string]any{
			"ok":               true,
			"config":           newCfg,
			"restart_required": restartNeeded,
			"restart_reasons":  reasons,
		})

	default:
		writeMethodNotAllowed(w)
	}
}

func (s *Server) handleOverlayAlpha(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w)
		return
	}
	var req struct {
		CardAlpha          *float64 `json:"card_alpha"`
		BorderAlpha        *float64 `json:"border_alpha"`
		TextShadowStrength *float64 `json:"text_shadow_strength"`
		Save               bool     `json:"save"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	s.mu.Lock()
	updated := s.cfg
	if req.CardAlpha != nil {
		updated.Overlay.CardAlpha = *req.CardAlpha
	}
	if req.BorderAlpha != nil {
		updated.Overlay.BorderAlpha = *req.BorderAlpha
	}
	if req.TextShadowStrength != nil {
		updated.Overlay.TextShadowStrength = *req.TextShadowStrength
	}
	if err := updated.Validate(); err != nil {
		s.mu.Unlock()
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Save {
		if err := config.SaveAtomic(s.configPath, updated); err != nil {
			s.mu.Unlock()
			writeError(w, http.StatusInternalServerError, fmt.Sprintf("Speichern fehlgeschlagen: %v", err))
			return
		}
	}
	s.cfg = updated
	s.mu.Unlock()

	// Broadcast immediately to all connected /overlay/timing clients via WebSocket!
	s.fsm.SetOverlayConfig(updated.Overlay)

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"saved":   req.Save,
		"overlay": updated.Overlay,
	})
}

func (s *Server) applyRuntimeConfig(cfg config.Config) {
	if s.fsm != nil {
		s.fsm.UpdateConfig(cfg.Timing, cfg.Serial, cfg.Signage, cfg.Overlay)
	}
	if s.signage != nil {
		s.signage.UpdateConfig(cfg.Signage)
	}
	if s.onvif != nil {
		s.onvif.UpdateConfig(cfg.ONVIF)
	}
	if s.serial != nil {
		s.serial.UpdateConfig(cfg.Serial)
	}
	if s.updater != nil {
		s.updater.UpdateConfig(cfg.Updater)
	}
}

// --- System, Restart & 1-Click Self-Update Endpoints ---

func (s *Server) handleSystemInfo(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w)
		return
	}
	if s.updater == nil {
		writeError(w, http.StatusServiceUnavailable, "updater unavailable")
		return
	}
	resp := map[string]any{
		"ok":    true,
		"build": s.updater.Info(),
	}
	if s.onvif != nil {
		resp["onvif"] = s.onvif.Status()
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleSystemLogs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w)
		return
	}
	limit := parseIntQuery(r, "limit", logging.DefaultRingCapacity)
	if limit <= 0 || limit > logging.DefaultRingCapacity {
		limit = logging.DefaultRingCapacity
	}
	var lines []string
	if s.logRing != nil {
		lines = s.logRing.Lines(limit)
	} else {
		lines = []string{}
	}

	if r.URL.Query().Get("download") == "1" {
		filename := fmt.Sprintf("ski-timing-logs_%s.log", time.Now().Format("2006-01-02_150405"))
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write([]byte(strings.Join(lines, "\n") + "\n"))
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":    true,
		"count": len(lines),
		"lines": lines,
	})
}

func (s *Server) handleRunsResetBest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w)
		return
	}
	if err := s.fsm.ResetDailyBest(); err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("Bestzeit zurücksetzen fehlgeschlagen: %v", err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"snapshot": s.fsm.Snapshot(),
	})
}

func (s *Server) handleOnvifSyncClock(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w)
		return
	}
	if _, err := s.onvif.SyncClock(r.Context()); err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":    true,
		"onvif": s.onvif.Status(),
	})
}

func (s *Server) handleSystemRestart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"restarting": true,
		"message":    "Daemon startet in 300ms sauber neu…",
	})
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	s.triggerDelayedRestart()
}

func (s *Server) handleUpdateCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w)
		return
	}
	if s.updater == nil {
		writeError(w, http.StatusServiceUnavailable, "updater unavailable")
		return
	}
	info, err := s.updater.CheckGitHub(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"release": info,
	})
}

func (s *Server) handleUpdateGitHub(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w)
		return
	}
	if s.updater == nil {
		writeError(w, http.StatusServiceUnavailable, "updater unavailable")
		return
	}
	res, err := s.updater.UpdateFromGitHub(r.Context())
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"restarting": true,
		"result":     res,
	})
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	s.triggerDelayedRestart()
}

func (s *Server) handleUpdateUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w)
		return
	}
	if s.updater == nil {
		writeError(w, http.StatusServiceUnavailable, "updater unavailable")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 130<<20) // 130 MiB cap
	if err := r.ParseMultipartForm(16 << 20); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("Multipart-Upload fehlgeschlagen: %v", err))
		return
	}
	file, _, err := r.FormFile("file")
	if err != nil {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("Feld 'file' fehlt im Upload: %v", err))
		return
	}
	defer file.Close()

	res, err := s.updater.UpdateFromReader(file)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"restarting": true,
		"result":     res,
	})
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	s.triggerDelayedRestart()
}

func (s *Server) handleUpdateRollback(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w)
		return
	}
	if s.updater == nil {
		writeError(w, http.StatusServiceUnavailable, "updater unavailable")
		return
	}
	res, err := s.updater.Rollback()
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"restarting": true,
		"result":     res,
	})
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	s.triggerDelayedRestart()
}

func (s *Server) triggerDelayedRestart() {
	if s.requestRestart == nil {
		return
	}
	go func() {
		time.Sleep(300 * time.Millisecond)
		s.requestRestart()
	}()
}

// --- Helpers ---

func (s *Server) loggingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ws" || strings.HasPrefix(r.URL.Path, "/static/") {
			next.ServeHTTP(w, r)
			return
		}
		start := time.Now()
		next.ServeHTTP(w, r)
		s.logger.Debug("http request",
			"method", r.Method,
			"path", r.URL.Path,
			"remote", r.RemoteAddr,
			"duration_ms", time.Since(start).Milliseconds(),
		)
	})
}

func parseRunFilter(r *http.Request, defaultLimit int) storage.RunFilter {
	return storage.RunFilter{
		Limit: parseIntQuery(r, "limit", defaultLimit),
		Date:  strings.TrimSpace(r.URL.Query().Get("date")),
		Bib:   parseIntQuery(r, "bib", 0),
	}
}

func parseIntQuery(r *http.Request, key string, fallback int) int {
	val := strings.TrimSpace(r.URL.Query().Get(key))
	if val == "" {
		return fallback
	}
	n, err := strconv.Atoi(val)
	if err != nil {
		return fallback
	}
	return n
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{
		"ok":    false,
		"error": msg,
	})
}

func writeMethodNotAllowed(w http.ResponseWriter) {
	writeError(w, http.StatusMethodNotAllowed, "method not allowed")
}

