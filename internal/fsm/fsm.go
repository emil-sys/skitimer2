package fsm

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	"ski-timing-daemon/internal/config"
	"ski-timing-daemon/internal/serial"
	"ski-timing-daemon/internal/storage"
)

// DisplayState describes the high-level signage display state.
type DisplayState string

const (
	DisplayIdle   DisplayState = "IDLE"
	DisplayActive DisplayState = "ACTIVE"
	DisplayHold   DisplayState = "HOLD"
)

// CameraMode describes the PTZ camera tracking state.
type CameraMode string

const (
	CameraIdleStart      CameraMode = "IDLE_START"
	CameraSingleTracking CameraMode = "SINGLE_TRACKING"
	CameraMultiPanorama  CameraMode = "MULTI_PANORAMA"
)

// SignageController abstracts slideshow.digital layout and beep commands.
type SignageController interface {
	SetTimingLayout(ctx context.Context) error
	SetIdleLayout(ctx context.Context) error
	Beep(ctx context.Context) error
}

// CameraController abstracts ONVIF PTZ preset switching.
type CameraController interface {
	GotoStartPreset(ctx context.Context) error
	GotoPanoramaPreset(ctx context.Context) error
}

// RunStore abstracts SQLite persistence for testability and decoupling.
type RunStore interface {
	NextRunNumber() int
	InsertRun(ctx context.Context, rec *storage.RunRecord) (int64, error)
	UpdateRunFinishFrame(ctx context.Context, id int64, rawFinishFrame string) error
	UpdateRunRRFrame(ctx context.Context, id int64, rawRRFrame string, elapsedMs int64, formattedTime string) error
}

// DailyBestStore is an optional interface implemented by storage.Store to persist daily best resets.
type DailyBestStore interface {
	GetDailyBest(ctx context.Context, now time.Time) (*storage.DailyBest, error)
	ResetBestTime(ctx context.Context, at time.Time) error
}

// ActiveRun represents one skier currently on course.
type ActiveRun struct {
	Bib           int    `json:"bib"`
	RunNumber     int    `json:"run_number"`
	StartEpochMs  int64  `json:"start_epoch_ms"`
	StartedAt     string `json:"started_at"`
	StartHWTime   string `json:"start_hw_time"`
	RawStartFrame string `json:"raw_start_frame"`

	startHWTodMs int64
	startMono    time.Time
	cameraMode   CameraMode
	timer        *time.Timer
	gen          uint64
}

// SessionResult represents one completed or timed-out run from the current wave.
type SessionResult struct {
	DBID           int64  `json:"db_id"`
	RunNumber      int    `json:"run_number"`
	Bib            int    `json:"bib"`
	ElapsedMs      *int64 `json:"elapsed_ms"`
	FormattedTime  string `json:"formatted_time"`
	Status         string `json:"status"`
	FinishedAtMs   int64  `json:"finished_at_ms"`
	DeltaMs        *int64 `json:"delta_ms,omitempty"`
	DeltaFormatted string `json:"delta_formatted,omitempty"`
	IsNewBest      bool   `json:"is_new_best"`
}

// Snapshot is the complete real-time state pushed to WebSocket clients.
type Snapshot struct {
	DisplayState    DisplayState         `json:"display_state"`
	CameraMode      CameraMode           `json:"camera_mode"`
	ServerNowMs     int64                `json:"server_now_ms"`
	HoldRemainingMs int64                `json:"hold_remaining_ms"`
	HoldTotalMs     int64                `json:"hold_total_ms"`
	MaxConcurrent   int                  `json:"max_concurrent_runners"`
	Overlay         config.OverlayConfig `json:"overlay"`
	DailyBest       *storage.DailyBest   `json:"daily_best"`
	ActiveRuns      []ActiveRun          `json:"active_runs"`
	SessionResults  []SessionResult      `json:"session_results"`
}

type recentFinish struct {
	dbID      int64
	expiresAt time.Time
}

// Machine is the thread-safe multi-runner ski timing state machine.
type Machine struct {
	mu sync.Mutex

	timingCfg  config.TimingConfig
	serialCfg  config.SerialConfig
	signageCfg config.SignageConfig
	overlayCfg config.OverlayConfig

	signage SignageController
	camera  CameraController
	store   RunStore
	logger  *slog.Logger

	displayState  DisplayState
	cameraMode    CameraMode
	cameraAtStart bool

	activeRuns       map[int]*ActiveRun
	sessionResults   []SessionResult
	recentlyFinished map[int]recentFinish
	dailyBest        *storage.DailyBest
	dailyBestDate    string

	holdTimer        *time.Timer
	holdDeadline     time.Time
	holdGen          uint64
	cameraResetTimer *time.Timer
	cameraResetGen   uint64
	seqCounter       uint64

	onChange func(Snapshot)
	bgCtx    context.Context
	bgCancel context.CancelFunc
	wg       sync.WaitGroup
}

// New creates a new Machine starting in IDLE / IDLE_START.
func New(
	timingCfg config.TimingConfig,
	serialCfg config.SerialConfig,
	signageCfg config.SignageConfig,
	store RunStore,
	signageCtrl SignageController,
	cameraCtrl CameraController,
	logger *slog.Logger,
	onChange func(Snapshot),
) *Machine {
	if logger == nil {
		logger = slog.Default()
	}
	bgCtx, bgCancel := context.WithCancel(context.Background())
	now := time.Now()
	m := &Machine{
		timingCfg:        timingCfg,
		serialCfg:        serialCfg,
		signageCfg:       signageCfg,
		overlayCfg:       config.DefaultConfig().Overlay,
		store:            store,
		signage:          signageCtrl,
		camera:           cameraCtrl,
		logger:           logger.With("component", "fsm"),
		displayState:     DisplayIdle,
		cameraMode:       CameraIdleStart,
		cameraAtStart:    true,
		activeRuns:       make(map[int]*ActiveRun),
		sessionResults:   make([]SessionResult, 0, 8),
		recentlyFinished: make(map[int]recentFinish),
		dailyBestDate:    now.Format("2006-01-02"),
		onChange:         onChange,
		bgCtx:            bgCtx,
		bgCancel:         bgCancel,
	}
	if bestStore, ok := store.(DailyBestStore); ok {
		if best, err := bestStore.GetDailyBest(context.Background(), now); err == nil && best != nil {
			m.dailyBest = best
		}
	}
	return m
}

// ResetDailyBest persists best_time_reset_at in SQLite, clears the in-memory daily best,
// and broadcasts the updated snapshot to all WebSocket clients.
func (m *Machine) ResetDailyBest() error {
	now := time.Now()
	if bestStore, ok := m.store.(DailyBestStore); ok {
		if err := bestStore.ResetBestTime(context.Background(), now); err != nil {
			return err
		}
	}

	m.mu.Lock()
	m.dailyBest = nil
	m.dailyBestDate = now.Format("2006-01-02")
	snap := m.snapshotLocked(now)
	m.mu.Unlock()

	m.logger.Info("daily best time reset")
	m.notify(snap)
	return nil
}

// FormatDeltaMs formats a time delta in milliseconds as ski-racing split text (e.g. "-0.18", "+0.42", "+1:02.15").
func FormatDeltaMs(deltaMs int64) string {
	sign := "+"
	absMs := deltaMs
	if deltaMs < 0 {
		sign = "-"
		absMs = -deltaMs
	}
	// Round to hundredths (0.01s) like FIS ski timing split displays.
	totalCs := (absMs + 5) / 10
	cs := totalCs % 100
	totalSec := totalCs / 100
	mins := totalSec / 60
	secs := totalSec % 60
	if mins > 0 {
		return fmt.Sprintf("%s%d:%02d.%02d", sign, mins, secs, cs)
	}
	return fmt.Sprintf("%s%d.%02d", sign, secs, cs)
}

// Shutdown stops all pending timers and waits briefly for async I/O tasks to finish.
func (m *Machine) Shutdown() {
	m.mu.Lock()
	for _, r := range m.activeRuns {
		if r.timer != nil {
			r.timer.Stop()
		}
	}
	if m.holdTimer != nil {
		m.holdTimer.Stop()
	}
	if m.cameraResetTimer != nil {
		m.cameraResetTimer.Stop()
	}
	m.mu.Unlock()

	m.bgCancel()
	m.wg.Wait()
}

// UpdateConfig hot-reloads timing, serial channel, signage beep, and overlay settings
// without restarting the daemon and immediately broadcasts the updated snapshot.
func (m *Machine) UpdateConfig(
	timingCfg config.TimingConfig,
	serialCfg config.SerialConfig,
	signageCfg config.SignageConfig,
	overlayCfg config.OverlayConfig,
) {
	m.mu.Lock()
	m.timingCfg = timingCfg
	m.serialCfg = serialCfg
	m.signageCfg = signageCfg
	m.overlayCfg = overlayCfg
	snap := m.snapshotLocked(time.Now())
	m.mu.Unlock()

	m.notify(snap)
}

// SetOverlayConfig updates overlay settings (e.g., card_alpha) and immediately notifies WebSocket clients.
func (m *Machine) SetOverlayConfig(overlayCfg config.OverlayConfig) {
	m.mu.Lock()
	m.overlayCfg = overlayCfg
	snap := m.snapshotLocked(time.Now())
	m.mu.Unlock()

	m.notify(snap)
}

// Snapshot returns a consistent point-in-time copy of the machine state.
func (m *Machine) Snapshot() Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.snapshotLocked(time.Now())
}

// HandleFrame routes an accepted FdS TBox ParsedFrame into the FSM.
func (m *Machine) HandleFrame(frame serial.ParsedFrame) {
	if frame.Status != serial.StatusAccepted || frame.Bib <= 0 {
		return
	}

	switch frame.Kind {
	case serial.FrameTN:
		if m.isStartChannel(frame.Channel) {
			m.handleStart(frame)
		} else if m.isFinishChannel(frame.Channel) {
			m.handleFinishTN(frame)
		} else {
			m.logger.Debug("ignoring TN frame on unconfigured channel",
				"bib", frame.Bib,
				"channel", frame.Channel,
			)
		}
	case serial.FrameRR:
		m.handleFinishRR(frame)
	}
}

// SimulateStart triggers a synthetic TN start frame for bib.
func (m *Machine) SimulateStart(bib int) error {
	if bib <= 0 {
		return fmt.Errorf("bib must be > 0")
	}
	now := time.Now()
	ch := 3
	if len(m.serialCfg.StartChannels) > 0 {
		ch = m.serialCfg.StartChannels[0]
	}
	raw := serial.BuildTNFrame(bib, int(now.Unix()%10000), ch, now, "SIM")
	frame := serial.ParseLine(raw, true)
	m.HandleFrame(frame)
	return nil
}

// SimulateFinish triggers a synthetic RR finish frame for an active bib (or a default 12.345s run).
func (m *Machine) SimulateFinish(bib int) error {
	if bib <= 0 {
		return fmt.Errorf("bib must be > 0")
	}
	m.mu.Lock()
	var elapsedMs int64 = 12345
	if r, ok := m.activeRuns[bib]; ok {
		elapsedMs = time.Since(r.startMono).Milliseconds()
		minMs := int64(m.timingCfg.MinRunSeconds * 1000)
		if elapsedMs < minMs {
			elapsedMs = minMs + 125
		}
	}
	m.mu.Unlock()

	raw := serial.BuildRRFrame(bib, elapsedMs)
	frame := serial.ParseLine(raw, true)
	m.HandleFrame(frame)
	return nil
}

// SimulateTimeout immediately times out an active runner by bib.
func (m *Machine) SimulateTimeout(bib int) error {
	m.mu.Lock()
	r, ok := m.activeRuns[bib]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("bib %d is not currently active", bib)
	}
	gen := r.gen
	m.mu.Unlock()

	m.handleRunnerTimeout(bib, gen)
	return nil
}

// ForceReset aborts all active runners, resets the display to IDLE, and returns the camera to Preset 1.
func (m *Machine) ForceReset() {
	m.mu.Lock()
	now := time.Now()

	m.cancelHoldTimersLocked()

	abortedRecords := make([]*storage.RunRecord, 0, len(m.activeRuns))
	for bib, run := range m.activeRuns {
		if run.timer != nil {
			run.timer.Stop()
		}
		abortedRecords = append(abortedRecords, &storage.RunRecord{
			RunNumber:     run.RunNumber,
			Bib:           bib,
			StartedAt:     run.StartedAt,
			FinishedAt:    now.Format(time.RFC3339),
			ElapsedMs:     nil,
			FormattedTime: "ABORTED",
			Status:        storage.StatusAborted,
			CameraMode:    string(run.cameraMode),
			RawStartFrame: run.RawStartFrame,
			Notes:         "force_reset",
			CreatedAt:     now.Format(time.RFC3339),
		})
		delete(m.activeRuns, bib)
	}

	m.displayState = DisplayIdle
	m.cameraMode = CameraIdleStart
	m.cameraAtStart = true
	m.sessionResults = nil
	m.recentlyFinished = make(map[int]recentFinish)

	snap := m.snapshotLocked(now)
	m.mu.Unlock()

	for _, rec := range abortedRecords {
		if m.store != nil {
			if _, err := m.store.InsertRun(context.Background(), rec); err != nil {
				m.logger.Error("failed to store aborted run", "bib", rec.Bib, "error", err)
			}
		}
	}

	m.logger.Warn("force reset executed -> IDLE & camera Preset 1", "aborted_runners", len(abortedRecords))
	m.asyncSignageIdle()
	m.asyncCameraStart()
	m.notify(snap)
}

func (m *Machine) handleStart(frame serial.ParsedFrame) {
	m.mu.Lock()
	now := time.Now()
	m.pruneRecentlyFinishedLocked(now)

	bib := frame.Bib

	// Case 1: Re-start of an already active bib.
	if existing, exists := m.activeRuns[bib]; exists {
		if !m.timingCfg.RestartActiveBib {
			m.mu.Unlock()
			m.logger.Info("ignoring duplicate start for active bib (restart_active_bib=false)", "bib", bib)
			return
		}
		if existing.timer != nil {
			existing.timer.Stop()
		}
		m.seqCounter++
		gen := m.seqCounter
		existing.StartEpochMs = now.UnixMilli()
		existing.StartedAt = now.Format(time.RFC3339)
		existing.StartHWTime = frame.TimeStr
		existing.startHWTodMs = frame.TimeOfDayMs
		existing.startMono = now
		existing.RawStartFrame = frame.RawLine
		existing.gen = gen
		existing.timer = m.startRunnerTimerLocked(bib, gen)

		snap := m.snapshotLocked(now)
		triggerBeep := m.signageCfg.BeepOnStart
		m.mu.Unlock()

		m.logger.Info("runner restarted on course",
			"bib", bib,
			"run_number", existing.RunNumber,
			"hw_time", frame.TimeStr,
		)
		if triggerBeep {
			m.asyncSignageBeep()
		}
		m.notify(snap)
		return
	}

	// Case 2: New runner entering the course.
	if len(m.activeRuns) >= m.timingCfg.MaxConcurrentRunners {
		m.logger.Warn("max_concurrent_runners soft cap reached; continuing to track valid bib",
			"active_count", len(m.activeRuns),
			"max_concurrent", m.timingCfg.MaxConcurrentRunners,
			"bib", bib,
		)
	}

	runNumber := 0
	if m.store != nil {
		runNumber = m.store.NextRunNumber()
	}

	m.seqCounter++
	gen := m.seqCounter

	prevDisplay := m.displayState
	var doSignageTiming bool
	var doCameraStart bool
	var doCameraPanorama bool

	newRun := &ActiveRun{
		Bib:           bib,
		RunNumber:     runNumber,
		StartEpochMs:  now.UnixMilli(),
		StartedAt:     now.Format(time.RFC3339),
		StartHWTime:   frame.TimeStr,
		RawStartFrame: frame.RawLine,
		startHWTodMs:  frame.TimeOfDayMs,
		startMono:     now,
		cameraMode:    CameraSingleTracking,
		gen:           gen,
	}
	newRun.timer = m.startRunnerTimerLocked(bib, gen)
	m.activeRuns[bib] = newRun

	activeCount := len(m.activeRuns)

	switch {
	case prevDisplay == DisplayIdle && activeCount == 1:
		// Fall A: Was IDLE -> activate L2_TIMING, keep camera on Preset 1 (autotracking).
		m.displayState = DisplayActive
		m.cameraMode = CameraSingleTracking
		m.cameraAtStart = false
		m.sessionResults = nil
		doSignageTiming = true

	case prevDisplay == DisplayHold && activeCount == 1:
		// Fall B: Started during 30s HOLD -> cancel timers, stay seamlessly on L2_TIMING.
		m.cancelHoldTimersLocked()
		m.displayState = DisplayActive
		m.cameraMode = CameraSingleTracking
		if !m.cameraAtStart {
			doCameraStart = true
		}
		m.cameraAtStart = false
		if m.timingCfg.ClearResultsOnNewWave {
			m.sessionResults = nil
		}

	case activeCount >= 2:
		// Fall C: Multi-skier mode -> switch camera immediately to Panorama Preset 2.
		m.cancelHoldTimersLocked()
		m.displayState = DisplayActive
		if m.cameraMode != CameraMultiPanorama {
			m.cameraMode = CameraMultiPanorama
			m.cameraAtStart = false
			doCameraPanorama = true
		}
		for _, r := range m.activeRuns {
			r.cameraMode = CameraMultiPanorama
		}

	default:
		// Safety net if activeCount == 1 while already ACTIVE.
		m.displayState = DisplayActive
		if m.cameraMode == CameraIdleStart {
			m.cameraMode = CameraSingleTracking
		}
		m.cameraAtStart = false
	}

	snap := m.snapshotLocked(now)
	triggerBeep := m.signageCfg.BeepOnStart
	m.mu.Unlock()

	m.logger.Info("runner started",
		"bib", bib,
		"run_number", runNumber,
		"active_count", activeCount,
		"display_state", snap.DisplayState,
		"camera_mode", snap.CameraMode,
	)

	if doSignageTiming {
		m.asyncSignageTiming()
	}
	if doCameraStart {
		m.asyncCameraStart()
	}
	if doCameraPanorama {
		m.asyncCameraPanorama()
	}
	if triggerBeep {
		m.asyncSignageBeep()
	}

	m.notify(snap)
}

func (m *Machine) handleFinishRR(frame serial.ParsedFrame) {
	m.mu.Lock()
	now := time.Now()
	m.pruneRecentlyFinishedLocked(now)

	bib := frame.Bib
	netMs := frame.NetTimeMs
	formatted := serial.FormatTimingMs(netMs)

	// Deduplication: if TN Ch 4 finished this bib within the last 5s, enrich existing DB record.
	if _, active := m.activeRuns[bib]; !active {
		if recent, ok := m.recentlyFinished[bib]; ok {
			dbID := recent.dbID
			// Also refine the displayed SessionResult with official RR precision.
			for i := range m.sessionResults {
				if m.sessionResults[i].DBID == dbID {
					v := netMs
					m.sessionResults[i].ElapsedMs = &v
					m.sessionResults[i].FormattedTime = formatted
					break
				}
			}
			snap := m.snapshotLocked(now)
			m.mu.Unlock()

			if m.store != nil && dbID > 0 {
				if err := m.store.UpdateRunRRFrame(context.Background(), dbID, frame.RawLine, netMs, formatted); err != nil {
					m.logger.Error("failed to enrich run with RR frame", "bib", bib, "db_id", dbID, "error", err)
				}
			}
			m.logger.Info("enriched recent TN finish with official RR frame",
				"bib", bib,
				"db_id", dbID,
				"formatted_time", formatted,
			)
			m.notify(snap)
			return
		}
	}

	// Active run or RR without active start (e.g., daemon restarted mid-run).
	run, hadActive := m.activeRuns[bib]
	var rec *storage.RunRecord

	if hadActive {
		if run.timer != nil {
			run.timer.Stop()
		}
		delete(m.activeRuns, bib)
		elapsedCopy := netMs
		rec = &storage.RunRecord{
			RunNumber:     run.RunNumber,
			Bib:           bib,
			StartedAt:     run.StartedAt,
			FinishedAt:    now.Format(time.RFC3339),
			ElapsedMs:     &elapsedCopy,
			FormattedTime: formatted,
			Status:        storage.StatusFinish,
			CameraMode:    string(run.cameraMode),
			RawStartFrame: run.RawStartFrame,
			RawRRFrame:    frame.RawLine,
			CreatedAt:     now.Format("2006-01-02T15:04:05.000000Z07:00"),
		}
	} else {
		runNumber := 0
		if m.store != nil {
			runNumber = m.store.NextRunNumber()
		}
		elapsedCopy := netMs
		rec = &storage.RunRecord{
			RunNumber:     runNumber,
			Bib:           bib,
			StartedAt:     "",
			FinishedAt:    now.Format(time.RFC3339),
			ElapsedMs:     &elapsedCopy,
			FormattedTime: formatted,
			Status:        storage.StatusFinish,
			CameraMode:    string(m.cameraMode),
			RawRRFrame:    frame.RawLine,
			Notes:         "rr_without_active_start",
			CreatedAt:     now.Format("2006-01-02T15:04:05.000000Z07:00"),
		}
	}

	// Persist synchronously while holding minimal work or unlock? Better: store immediately
	// so dbID is ready for recentlyFinished cache and sessionResults.
	var dbID int64
	if m.store != nil {
		id, err := m.store.InsertRun(context.Background(), rec)
		if err != nil {
			m.logger.Error("failed to insert RR finish run", "bib", bib, "error", err)
		} else {
			dbID = id
		}
	}

	m.recentlyFinished[bib] = recentFinish{
		dbID:      dbID,
		expiresAt: now.Add(time.Duration(m.timingCfg.RecentlyFinishedTTLSeconds) * time.Second),
	}

	elapsedCopy := netMs
	deltaMs, deltaFmt, isNewBest := m.evaluateDailyBestLocked(now, bib, rec.RunNumber, netMs, formatted)
	m.prependResultLocked(SessionResult{
		DBID:           dbID,
		RunNumber:      rec.RunNumber,
		Bib:            bib,
		ElapsedMs:      &elapsedCopy,
		FormattedTime:  formatted,
		Status:         string(storage.StatusFinish),
		FinishedAtMs:   now.UnixMilli(),
		DeltaMs:        deltaMs,
		DeltaFormatted: deltaFmt,
		IsNewBest:      isNewBest,
	})

	var doSignageTiming bool
	if len(m.activeRuns) == 0 {
		if m.displayState == DisplayIdle {
			doSignageTiming = true
		}
		m.enterHoldLocked(now)
	}

	snap := m.snapshotLocked(now)
	triggerBeep := m.signageCfg.BeepOnFinish
	m.mu.Unlock()

	m.logger.Info("runner finished via RR",
		"bib", bib,
		"run_number", rec.RunNumber,
		"elapsed_ms", netMs,
		"formatted_time", formatted,
		"had_active_start", hadActive,
		"remaining_active", len(snap.ActiveRuns),
		"display_state", snap.DisplayState,
	)

	if doSignageTiming {
		m.asyncSignageTiming()
	}
	if triggerBeep {
		m.asyncSignageBeep()
	}
	m.notify(snap)
}

func (m *Machine) handleFinishTN(frame serial.ParsedFrame) {
	m.mu.Lock()
	now := time.Now()
	m.pruneRecentlyFinishedLocked(now)

	bib := frame.Bib

	run, active := m.activeRuns[bib]
	if !active {
		// Check 5s deduplication cache: RR arrived first, TN Ch 4 only enriches raw_finish_frame.
		if recent, ok := m.recentlyFinished[bib]; ok {
			dbID := recent.dbID
			m.mu.Unlock()
			if m.store != nil && dbID > 0 {
				if err := m.store.UpdateRunFinishFrame(context.Background(), dbID, frame.RawLine); err != nil {
					m.logger.Error("failed to enrich run with TN finish frame", "bib", bib, "db_id", dbID, "error", err)
				}
			}
			m.logger.Debug("enriched recent RR finish with TN Ch4 frame", "bib", bib, "db_id", dbID)
			return
		}

		// Orphaned TN Ch 4 without active start or recent finish -> strictly ignore!
		m.mu.Unlock()
		m.logger.Warn("ignoring orphaned TN finish impulse without active start",
			"bib", bib,
			"channel", frame.Channel,
			"raw", frame.RawLine,
		)
		return
	}

	// Calculate elapsed time from hardware timestamps (with midnight rollover); fallback to monotonic clock.
	var elapsedMs int64
	if run.StartHWTime != "" && frame.TimeStr != "" {
		elapsedMs = serial.DiffTimeOfDayMs(run.startHWTodMs, frame.TimeOfDayMs)
	} else {
		elapsedMs = time.Since(run.startMono).Milliseconds()
	}

	if float64(elapsedMs)/1000.0 < m.timingCfg.MinRunSeconds {
		m.mu.Unlock()
		m.logger.Warn("ignoring TN finish impulse below min_run_seconds",
			"bib", bib,
			"elapsed_ms", elapsedMs,
			"min_run_seconds", m.timingCfg.MinRunSeconds,
		)
		return
	}

	if run.timer != nil {
		run.timer.Stop()
	}
	delete(m.activeRuns, bib)

	formatted := serial.FormatTimingMs(elapsedMs)
	elapsedCopy := elapsedMs
	rec := &storage.RunRecord{
		RunNumber:      run.RunNumber,
		Bib:            bib,
		StartedAt:      run.StartedAt,
		FinishedAt:     now.Format(time.RFC3339),
		ElapsedMs:      &elapsedCopy,
		FormattedTime:  formatted,
		Status:         storage.StatusFinish,
		CameraMode:     string(run.cameraMode),
		RawStartFrame:  run.RawStartFrame,
		RawFinishFrame: frame.RawLine,
		CreatedAt:      now.Format("2006-01-02T15:04:05.000000Z07:00"),
	}

	var dbID int64
	if m.store != nil {
		id, err := m.store.InsertRun(context.Background(), rec)
		if err != nil {
			m.logger.Error("failed to insert TN finish run", "bib", bib, "error", err)
		} else {
			dbID = id
		}
	}

	m.recentlyFinished[bib] = recentFinish{
		dbID:      dbID,
		expiresAt: now.Add(time.Duration(m.timingCfg.RecentlyFinishedTTLSeconds) * time.Second),
	}

	elapsedResult := elapsedMs
	deltaMs, deltaFmt, isNewBest := m.evaluateDailyBestLocked(now, bib, run.RunNumber, elapsedMs, formatted)
	m.prependResultLocked(SessionResult{
		DBID:           dbID,
		RunNumber:      run.RunNumber,
		Bib:            bib,
		ElapsedMs:      &elapsedResult,
		FormattedTime:  formatted,
		Status:         string(storage.StatusFinish),
		FinishedAtMs:   now.UnixMilli(),
		DeltaMs:        deltaMs,
		DeltaFormatted: deltaFmt,
		IsNewBest:      isNewBest,
	})

	if len(m.activeRuns) == 0 {
		m.enterHoldLocked(now)
	}

	snap := m.snapshotLocked(now)
	triggerBeep := m.signageCfg.BeepOnFinish
	m.mu.Unlock()

	m.logger.Info("runner finished via TN",
		"bib", bib,
		"run_number", run.RunNumber,
		"elapsed_ms", elapsedMs,
		"formatted_time", formatted,
		"remaining_active", len(snap.ActiveRuns),
		"display_state", snap.DisplayState,
	)

	if triggerBeep {
		m.asyncSignageBeep()
	}
	m.notify(snap)
}

func (m *Machine) handleRunnerTimeout(bib int, expectedGen uint64) {
	m.mu.Lock()
	run, ok := m.activeRuns[bib]
	if !ok || run.gen != expectedGen {
		m.mu.Unlock()
		return
	}

	now := time.Now()
	delete(m.activeRuns, bib)

	rec := &storage.RunRecord{
		RunNumber:     run.RunNumber,
		Bib:           bib,
		StartedAt:     run.StartedAt,
		FinishedAt:    now.Format(time.RFC3339),
		ElapsedMs:     nil,
		FormattedTime: "TIMEOUT",
		Status:        storage.StatusTimeout,
		CameraMode:    string(run.cameraMode),
		RawStartFrame: run.RawStartFrame,
		CreatedAt:     now.Format(time.RFC3339),
	}

	var dbID int64
	if m.store != nil {
		id, err := m.store.InsertRun(context.Background(), rec)
		if err != nil {
			m.logger.Error("failed to insert timeout run", "bib", bib, "error", err)
		} else {
			dbID = id
		}
	}

	m.prependResultLocked(SessionResult{
		DBID:          dbID,
		RunNumber:     run.RunNumber,
		Bib:           bib,
		ElapsedMs:     nil,
		FormattedTime: "TIMEOUT",
		Status:        string(storage.StatusTimeout),
		FinishedAtMs:  now.UnixMilli(),
	})

	if len(m.activeRuns) == 0 {
		m.enterHoldLocked(now)
	}

	snap := m.snapshotLocked(now)
	m.mu.Unlock()

	m.logger.Warn("runner timed out",
		"bib", bib,
		"run_number", run.RunNumber,
		"timeout_seconds", m.timingCfg.RunnerTimeoutSeconds,
		"remaining_active", len(snap.ActiveRuns),
		"display_state", snap.DisplayState,
	)
	m.notify(snap)
}

func (m *Machine) enterHoldLocked(now time.Time) {
	m.cancelHoldTimersLocked()
	m.displayState = DisplayHold

	holdDur := time.Duration(m.timingCfg.PostRunHoldSeconds) * time.Second
	m.holdDeadline = now.Add(holdDur)
	m.holdGen++
	holdGen := m.holdGen

	m.holdTimer = time.AfterFunc(holdDur, func() {
		m.handleHoldExpired(holdGen)
	})

	// Optional earlier camera reset delay (default 7s while post_run_hold_seconds is 30s).
	camDelay := time.Duration(m.timingCfg.CameraResetDelaySeconds) * time.Second
	if !m.cameraAtStart && camDelay < holdDur {
		m.cameraResetGen++
		camGen := m.cameraResetGen
		if camDelay <= 0 {
			m.cameraAtStart = true
			m.cameraMode = CameraIdleStart
			m.asyncCameraStart()
		} else {
			m.cameraResetTimer = time.AfterFunc(camDelay, func() {
				m.handleEarlyCameraReset(camGen)
			})
		}
	}
}

func (m *Machine) handleEarlyCameraReset(expectedGen uint64) {
	m.mu.Lock()
	if m.cameraResetGen != expectedGen || len(m.activeRuns) > 0 || m.cameraAtStart {
		m.mu.Unlock()
		return
	}
	m.cameraAtStart = true
	m.cameraMode = CameraIdleStart
	snap := m.snapshotLocked(time.Now())
	m.mu.Unlock()

	m.logger.Info("camera reset delay elapsed -> returning camera to Preset 1")
	m.asyncCameraStart()
	m.notify(snap)
}

func (m *Machine) handleHoldExpired(expectedGen uint64) {
	m.mu.Lock()
	if m.holdGen != expectedGen || len(m.activeRuns) > 0 {
		m.mu.Unlock()
		return
	}

	now := time.Now()
	m.displayState = DisplayIdle
	m.cameraMode = CameraIdleStart
	m.holdDeadline = time.Time{}
	m.sessionResults = nil

	needCameraReset := !m.cameraAtStart
	m.cameraAtStart = true

	snap := m.snapshotLocked(now)
	m.mu.Unlock()

	m.logger.Info("post-run hold expired -> returning display to IDLE and camera to Preset 1",
		"trigger_camera_reset", needCameraReset,
	)

	m.asyncSignageIdle()
	if needCameraReset {
		m.asyncCameraStart()
	}
	m.notify(snap)
}

func (m *Machine) cancelHoldTimersLocked() {
	m.holdGen++
	if m.holdTimer != nil {
		m.holdTimer.Stop()
		m.holdTimer = nil
	}
	m.holdDeadline = time.Time{}

	m.cameraResetGen++
	if m.cameraResetTimer != nil {
		m.cameraResetTimer.Stop()
		m.cameraResetTimer = nil
	}
}

func (m *Machine) startRunnerTimerLocked(bib int, gen uint64) *time.Timer {
	dur := time.Duration(m.timingCfg.RunnerTimeoutSeconds) * time.Second
	return time.AfterFunc(dur, func() {
		m.handleRunnerTimeout(bib, gen)
	})
}

func (m *Machine) prependResultLocked(res SessionResult) {
	m.sessionResults = append([]SessionResult{res}, m.sessionResults...)
	const maxSessionHistory = 12
	if len(m.sessionResults) > maxSessionHistory {
		m.sessionResults = m.sessionResults[:maxSessionHistory]
	}
}

func (m *Machine) pruneRecentlyFinishedLocked(now time.Time) {
	for bib, rf := range m.recentlyFinished {
		if now.After(rf.expiresAt) {
			delete(m.recentlyFinished, bib)
		}
	}
}

func (m *Machine) evaluateDailyBestLocked(now time.Time, bib, runNumber int, elapsedMs int64, formatted string) (*int64, string, bool) {
	today := now.Format("2006-01-02")
	if m.dailyBestDate != today {
		m.dailyBest = nil
		m.dailyBestDate = today
	}

	// First valid run of the day (or since reset).
	if m.dailyBest == nil {
		var zero int64
		m.dailyBest = &storage.DailyBest{
			Bib:           bib,
			ElapsedMs:     elapsedMs,
			FormattedTime: formatted,
			RunNumber:     runNumber,
			CreatedAt:     now.Format(time.RFC3339),
		}
		return &zero, "BESTZEIT", true
	}

	// Faster than previous daily best -> negative delta + new best!
	if elapsedMs < m.dailyBest.ElapsedMs {
		delta := elapsedMs - m.dailyBest.ElapsedMs
		m.dailyBest = &storage.DailyBest{
			Bib:           bib,
			ElapsedMs:     elapsedMs,
			FormattedTime: formatted,
			RunNumber:     runNumber,
			CreatedAt:     now.Format(time.RFC3339),
		}
		return &delta, "BESTZEIT " + FormatDeltaMs(delta), true
	}

	// Slower or equal -> positive/zero delta against current best.
	delta := elapsedMs - m.dailyBest.ElapsedMs
	return &delta, FormatDeltaMs(delta), false
}

func (m *Machine) snapshotLocked(now time.Time) Snapshot {
	if today := now.Format("2006-01-02"); m.dailyBestDate != today {
		m.dailyBest = nil
		m.dailyBestDate = today
	}
	var bestCopy *storage.DailyBest
	if m.dailyBest != nil {
		cp := *m.dailyBest
		bestCopy = &cp
	}

	active := make([]ActiveRun, 0, len(m.activeRuns))
	for _, r := range m.activeRuns {
		active = append(active, *r)
	}
	sort.Slice(active, func(i, j int) bool {
		if active[i].StartEpochMs != active[j].StartEpochMs {
			return active[i].StartEpochMs < active[j].StartEpochMs
		}
		return active[i].Bib < active[j].Bib
	})

	results := make([]SessionResult, len(m.sessionResults))
	copy(results, m.sessionResults)

	var holdRemMs int64
	if m.displayState == DisplayHold && !m.holdDeadline.IsZero() {
		rem := time.Until(m.holdDeadline).Milliseconds()
		if rem > 0 {
			holdRemMs = rem
		}
	}

	return Snapshot{
		DisplayState:    m.displayState,
		CameraMode:      m.cameraMode,
		ServerNowMs:     now.UnixMilli(),
		HoldRemainingMs: holdRemMs,
		HoldTotalMs:     int64(m.timingCfg.PostRunHoldSeconds) * 1000,
		MaxConcurrent:   m.timingCfg.MaxConcurrentRunners,
		Overlay:         m.overlayCfg,
		DailyBest:       bestCopy,
		ActiveRuns:      active,
		SessionResults:  results,
	}
}

func (m *Machine) isStartChannel(ch int) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range m.serialCfg.StartChannels {
		if c == ch {
			return true
		}
	}
	return false
}

func (m *Machine) isFinishChannel(ch int) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range m.serialCfg.FinishChannels {
		if c == ch {
			return true
		}
	}
	return false
}

func (m *Machine) notify(snap Snapshot) {
	if m.onChange != nil {
		m.onChange(snap)
	}
}

func (m *Machine) runAsync(name string, fn func(ctx context.Context) error) {
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		ctx, cancel := context.WithTimeout(m.bgCtx, 10*time.Second)
		defer cancel()
		if err := fn(ctx); err != nil {
			m.logger.Error("async action failed", "action", name, "error", err)
		}
	}()
}

func (m *Machine) asyncSignageTiming() {
	if m.signage == nil {
		return
	}
	m.runAsync("signage.SetTimingLayout", m.signage.SetTimingLayout)
}

func (m *Machine) asyncSignageIdle() {
	if m.signage == nil {
		return
	}
	m.runAsync("signage.SetIdleLayout", m.signage.SetIdleLayout)
}

func (m *Machine) asyncSignageBeep() {
	if m.signage == nil {
		return
	}
	m.runAsync("signage.Beep", m.signage.Beep)
}

func (m *Machine) asyncCameraStart() {
	if m.camera == nil {
		return
	}
	m.runAsync("camera.GotoStartPreset", m.camera.GotoStartPreset)
}

func (m *Machine) asyncCameraPanorama() {
	if m.camera == nil {
		return
	}
	m.runAsync("camera.GotoPanoramaPreset", m.camera.GotoPanoramaPreset)
}

