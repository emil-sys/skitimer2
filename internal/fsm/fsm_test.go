package fsm

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"ski-timing-daemon/internal/config"
	"ski-timing-daemon/internal/serial"
	"ski-timing-daemon/internal/storage"
)

type fakeSignage struct {
	mu       sync.Mutex
	timingCt int
	idleCt   int
	beepCt   int
}

func (f *fakeSignage) SetTimingLayout(ctx context.Context) error {
	f.mu.Lock()
	f.timingCt++
	f.mu.Unlock()
	return nil
}

func (f *fakeSignage) SetIdleLayout(ctx context.Context) error {
	f.mu.Lock()
	f.idleCt++
	f.mu.Unlock()
	return nil
}

func (f *fakeSignage) Beep(ctx context.Context) error {
	f.mu.Lock()
	f.beepCt++
	f.mu.Unlock()
	return nil
}

type fakeCamera struct {
	mu         sync.Mutex
	startCt    int
	panoramaCt int
}

func (f *fakeCamera) GotoStartPreset(ctx context.Context) error {
	f.mu.Lock()
	f.startCt++
	f.mu.Unlock()
	return nil
}

func (f *fakeCamera) GotoPanoramaPreset(ctx context.Context) error {
	f.mu.Lock()
	f.panoramaCt++
	f.mu.Unlock()
	return nil
}

type fakeStore struct {
	mu      sync.Mutex
	nextRun int
	nextID  int64
	runs    map[int64]*storage.RunRecord
}

func newFakeStore() *fakeStore {
	return &fakeStore{runs: make(map[int64]*storage.RunRecord)}
}

func (s *fakeStore) NextRunNumber() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextRun++
	return s.nextRun
}

func (s *fakeStore) InsertRun(ctx context.Context, rec *storage.RunRecord) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextID++
	cp := *rec
	cp.ID = s.nextID
	s.runs[cp.ID] = &cp
	return cp.ID, nil
}

func (s *fakeStore) UpdateRunFinishFrame(ctx context.Context, id int64, rawFinishFrame string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, ok := s.runs[id]; ok {
		r.RawFinishFrame = rawFinishFrame
	}
	return nil
}

func (s *fakeStore) UpdateRunRRFrame(ctx context.Context, id int64, rawRRFrame string, elapsedMs int64, formattedTime string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, ok := s.runs[id]; ok {
		r.RawRRFrame = rawRRFrame
		v := elapsedMs
		r.ElapsedMs = &v
		r.FormattedTime = formattedTime
	}
	return nil
}

func TestSingleAndMultiSkierLifecycle(t *testing.T) {
	cfg := config.Default()
	cfg.Timing.PostRunHoldSeconds = 1
	cfg.Timing.CameraResetDelaySeconds = 1
	cfg.Timing.RunnerTimeoutSeconds = 5

	sig := &fakeSignage{}
	cam := &fakeCamera{}
	st := newFakeStore()

	m := New(cfg.Timing, cfg.Serial, cfg.Signage, st, sig, cam, nil, nil)
	defer m.Shutdown()

	// 1. Orphaned TN Ch4 must be ignored completely.
	m.HandleFrame(serial.ParseLine("TN    1    3  4 15:20:01.13000   496\t065C\r\n", true))
	if snap := m.Snapshot(); snap.DisplayState != DisplayIdle || len(st.runs) != 0 {
		t.Fatalf("orphaned finish should not change state or store run: %+v", snap)
	}

	// 2. First skier starts -> ACTIVE, SINGLE_TRACKING, L2_TIMING, NO ONVIF call.
	m.HandleFrame(serial.ParseLine("TN    1    0  3 15:03:36.97200   496\t066F\r\n", true))
	time.Sleep(40 * time.Millisecond)

	snap := m.Snapshot()
	if snap.DisplayState != DisplayActive || snap.CameraMode != CameraSingleTracking || len(snap.ActiveRuns) != 1 {
		t.Fatalf("unexpected state after start 1: %+v", snap)
	}
	sig.mu.Lock()
	timingCt := sig.timingCt
	sig.mu.Unlock()
	cam.mu.Lock()
	startCt, panoCt := cam.startCt, cam.panoramaCt
	cam.mu.Unlock()
	if timingCt != 1 || startCt != 0 || panoCt != 0 {
		t.Fatalf("expected timing=1 startCam=0 panoCam=0, got %d/%d/%d", timingCt, startCt, panoCt)
	}

	// 3. Second skier starts -> MULTI_PANORAMA + immediate ONVIF Preset 2.
	m.HandleFrame(serial.ParseLine("TN    3    2  3 15:20:07.28600   496\t066E\r\n", true))
	time.Sleep(40 * time.Millisecond)

	snap = m.Snapshot()
	if snap.CameraMode != CameraMultiPanorama || len(snap.ActiveRuns) != 2 {
		t.Fatalf("expected MULTI_PANORAMA with 2 runners, got %+v", snap)
	}
	cam.mu.Lock()
	panoCt = cam.panoramaCt
	cam.mu.Unlock()
	if panoCt != 1 {
		t.Fatalf("expected panorama ONVIF call=1, got %d", panoCt)
	}

	// 4. Re-Start Bib 3 -> must NOT create duplicate active run.
	m.HandleFrame(serial.ParseLine("TN    3   13  3 15:20:31.91000   496\t0677\r\n", true))
	if snap := m.Snapshot(); len(snap.ActiveRuns) != 2 {
		t.Fatalf("re-start should keep exactly 2 active runs, got %d", len(snap.ActiveRuns))
	}

	// 5. Bib 1 finishes via RR, followed by TN Ch4 -> deduplicated to 1 DB row with both frames!
	m.HandleFrame(serial.ParseLine("RR         1    00:00:05.89500\t0542\r\n", true))
	m.HandleFrame(serial.ParseLine("TN    1    0  4 15:03:42.86700   496\t0670\r\n", true))

	snap = m.Snapshot()
	if snap.DisplayState != DisplayActive || snap.CameraMode != CameraMultiPanorama || len(snap.ActiveRuns) != 1 {
		t.Fatalf("should stay ACTIVE & MULTI_PANORAMA while Bib 3 is still running: %+v", snap)
	}
	st.mu.Lock()
	if len(st.runs) != 1 || st.runs[1].RawRRFrame == "" || st.runs[1].RawFinishFrame == "" {
		t.Fatalf("expected 1 enriched DB record for Bib 1, got %+v", st.runs)
	}
	st.mu.Unlock()

	// 6. Bib 3 finishes via RR -> transitions to HOLD.
	m.HandleFrame(serial.ParseLine("RR         3    00:00:12.65700\t053E\r\n", true))
	snap = m.Snapshot()
	if snap.DisplayState != DisplayHold || len(snap.ActiveRuns) != 0 || len(snap.SessionResults) != 2 {
		t.Fatalf("expected HOLD with 2 results, got %+v", snap)
	}

	// 7. Wait for 1s hold timer -> resets to IDLE, L1_IDLE, and ONVIF Preset 1.
	time.Sleep(1250 * time.Millisecond)
	snap = m.Snapshot()
	if snap.DisplayState != DisplayIdle || snap.CameraMode != CameraIdleStart || len(snap.SessionResults) != 0 {
		t.Fatalf("expected IDLE after hold expiry, got %+v", snap)
	}
	sig.mu.Lock()
	idleCt := sig.idleCt
	sig.mu.Unlock()
	cam.mu.Lock()
	startCt = cam.startCt
	cam.mu.Unlock()
	if idleCt != 1 || startCt != 1 {
		t.Fatalf("expected idleLayout=1 and cameraStart=1 after hold reset, got %d/%d", idleCt, startCt)
	}
}

func TestStartDuringHoldCancelsResetAndMovesCameraToStart(t *testing.T) {
	cfg := config.Default()
	cfg.Timing.PostRunHoldSeconds = 2
	cfg.Timing.CameraResetDelaySeconds = 2

	sig := &fakeSignage{}
	cam := &fakeCamera{}
	st := newFakeStore()

	m := New(cfg.Timing, cfg.Serial, cfg.Signage, st, sig, cam, nil, nil)
	defer m.Shutdown()

	// Start & finish Bib 1 -> enters HOLD (cameraAtStart is false because 2s hasn't elapsed).
	m.HandleFrame(serial.ParseLine("TN    1    0  3 15:03:36.97200   496\t066F\r\n", true))
	m.HandleFrame(serial.ParseLine("RR         1    00:00:05.89500\t0542\r\n", true))
	if snap := m.Snapshot(); snap.DisplayState != DisplayHold {
		t.Fatalf("expected HOLD, got %s", snap.DisplayState)
	}

	// Start Bib 10 during HOLD -> cancels hold, triggers camera Preset 1, clears old results, stays L2_TIMING.
	m.HandleFrame(serial.ParseLine("TN   10   20  3 15:21:03.48600   496\t068B\r\n", true))
	time.Sleep(50 * time.Millisecond)

	snap := m.Snapshot()
	if snap.DisplayState != DisplayActive || snap.CameraMode != CameraSingleTracking || len(snap.SessionResults) != 0 {
		t.Fatalf("expected clean new wave ACTIVE/SINGLE_TRACKING, got %+v", snap)
	}

	cam.mu.Lock()
	startCt := cam.startCt
	cam.mu.Unlock()
	if startCt != 1 {
		t.Fatalf("expected async GotoStartPreset during HOLD->ACTIVE, got %d", startCt)
	}
}

func TestEarlyCameraResetNoDuplicateAndNewStartAfterReset(t *testing.T) {
	cfg := config.Default()
	cfg.Timing.CameraResetDelaySeconds = 1
	cfg.Timing.PostRunHoldSeconds = 2

	sig := &fakeSignage{}
	cam := &fakeCamera{}
	st := newFakeStore()

	m := New(cfg.Timing, cfg.Serial, cfg.Signage, st, sig, cam, nil, nil)
	defer m.Shutdown()

	// Start & finish Bib 1 -> enters HOLD.
	m.HandleFrame(serial.ParseLine("TN    1    0  3 15:03:36.97200   496\t066F\r\n", true))
	m.HandleFrame(serial.ParseLine("RR         1    00:00:05.89500\t0542\r\n", true))

	// Wait 1.25s -> camera reset timer (1s) must fire while layout is still HOLD (2s).
	time.Sleep(1250 * time.Millisecond)

	snap := m.Snapshot()
	if snap.DisplayState != DisplayHold {
		t.Fatalf("expected DisplayHold at 1.25s, got %s", snap.DisplayState)
	}
	cam.mu.Lock()
	startCt := cam.startCt
	cam.mu.Unlock()
	sig.mu.Lock()
	idleCt := sig.idleCt
	sig.mu.Unlock()
	if startCt != 1 || idleCt != 0 {
		t.Fatalf("after early camera reset expected cameraStart=1 idleLayout=0, got %d/%d", startCt, idleCt)
	}

	// Wait until 2.3s -> hold expires, layout returns to IDLE, but NO second ONVIF call!
	time.Sleep(1050 * time.Millisecond)
	if snap := m.Snapshot(); snap.DisplayState != DisplayIdle {
		t.Fatalf("expected DisplayIdle after hold expiry, got %s", snap.DisplayState)
	}
	cam.mu.Lock()
	startCt = cam.startCt
	cam.mu.Unlock()
	sig.mu.Lock()
	idleCt = sig.idleCt
	sig.mu.Unlock()
	if startCt != 1 || idleCt != 1 {
		t.Fatalf("at hold expiry expected NO duplicate ONVIF call (cameraStart=1, idleLayout=1), got %d/%d", startCt, idleCt)
	}

	// Part 2: New start AFTER early camera reset during HOLD must NOT send an extra ONVIF call.
	m.HandleFrame(serial.ParseLine("TN    1    0  3 15:03:36.97200   496\t066F\r\n", true))
	m.HandleFrame(serial.ParseLine("RR         1    00:00:05.89500\t0542\r\n", true))
	time.Sleep(1250 * time.Millisecond) // camera reset fires (startCt becomes 2)

	cam.mu.Lock()
	beforeNewStart := cam.startCt
	cam.mu.Unlock()
	if beforeNewStart != 2 {
		t.Fatalf("expected cameraStart=2 after second early reset, got %d", beforeNewStart)
	}

	// New skier starts during HOLD after camera is already at start -> no extra ONVIF call!
	m.HandleFrame(serial.ParseLine("TN   10   20  3 15:21:03.48600   496\t068B\r\n", true))
	time.Sleep(80 * time.Millisecond)

	cam.mu.Lock()
	afterNewStart := cam.startCt
	cam.mu.Unlock()
	if afterNewStart != 2 {
		t.Fatalf("expected NO extra ONVIF call when cameraAtStart is already true, got %d", afterNewStart)
	}
}

func TestDailyBestTimeDeltasAndPersistentReset(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "best_test.db")
	store, err := storage.Open(dbPath)
	if err != nil {
		t.Fatalf("storage.Open failed: %v", err)
	}
	defer store.Close()

	cfg := config.Default()
	m := New(cfg.Timing, cfg.Serial, cfg.Signage, store, &fakeSignage{}, &fakeCamera{}, nil, nil)
	defer m.Shutdown()

	// Run 1: Bib 1 -> 10.000s (first valid run of the day => BESTZEIT, delta 0).
	m.HandleFrame(serial.ParseLine(serial.BuildRRFrame(1, 10000), true))
	snap := m.Snapshot()
	if snap.DailyBest == nil || snap.DailyBest.Bib != 1 || snap.DailyBest.ElapsedMs != 10000 {
		t.Fatalf("expected daily best Bib 1 (10000ms), got %+v", snap.DailyBest)
	}
	r1 := snap.SessionResults[0]
	if !r1.IsNewBest || r1.DeltaMs == nil || *r1.DeltaMs != 0 || r1.DeltaFormatted != "BESTZEIT" {
		t.Fatalf("unexpected first run result: %+v", r1)
	}

	// Run 2: Bib 2 -> 9.820s (180ms faster => BESTZEIT -0.18).
	m.HandleFrame(serial.ParseLine(serial.BuildRRFrame(2, 9820), true))
	snap = m.Snapshot()
	if snap.DailyBest == nil || snap.DailyBest.Bib != 2 || snap.DailyBest.ElapsedMs != 9820 {
		t.Fatalf("expected daily best Bib 2 (9820ms), got %+v", snap.DailyBest)
	}
	r2 := snap.SessionResults[0]
	if !r2.IsNewBest || r2.DeltaMs == nil || *r2.DeltaMs != -180 || r2.DeltaFormatted != "BESTZEIT -0.18" {
		t.Fatalf("unexpected faster run result: %+v", r2)
	}

	// Run 3: Bib 3 -> 10.240s (+0.42 slower than 9.820s).
	m.HandleFrame(serial.ParseLine(serial.BuildRRFrame(3, 10240), true))
	snap = m.Snapshot()
	if snap.DailyBest == nil || snap.DailyBest.Bib != 2 || snap.DailyBest.ElapsedMs != 9820 {
		t.Fatalf("daily best should remain Bib 2, got %+v", snap.DailyBest)
	}
	r3 := snap.SessionResults[0]
	if r3.IsNewBest || r3.DeltaMs == nil || *r3.DeltaMs != 420 || r3.DeltaFormatted != "+0.42" {
		t.Fatalf("unexpected slower run result: %+v", r3)
	}

	// Verify daily best survives daemon restart.
	m2 := New(cfg.Timing, cfg.Serial, cfg.Signage, store, &fakeSignage{}, &fakeCamera{}, nil, nil)
	defer m2.Shutdown()
	if b := m2.Snapshot().DailyBest; b == nil || b.Bib != 2 || b.ElapsedMs != 9820 {
		t.Fatalf("daily best did not survive restart: %+v", b)
	}

	// Reset daily best (sleep 2ms so microsecond reset timestamp is strictly after run 3).
	time.Sleep(2 * time.Millisecond)
	if err := m2.ResetDailyBest(); err != nil {
		t.Fatalf("ResetDailyBest failed: %v", err)
	}
	if m2.Snapshot().DailyBest != nil {
		t.Fatalf("expected daily_best == nil immediately after reset")
	}

	// Verify reset persists across restart!
	m3 := New(cfg.Timing, cfg.Serial, cfg.Signage, store, &fakeSignage{}, &fakeCamera{}, nil, nil)
	defer m3.Shutdown()
	if m3.Snapshot().DailyBest != nil {
		t.Fatalf("expected daily_best == nil after restart following reset, got %+v", m3.Snapshot().DailyBest)
	}

	// Run 4 after reset (sleep 2ms so created_at is strictly after best_time_reset_at).
	time.Sleep(2 * time.Millisecond)
	m3.HandleFrame(serial.ParseLine(serial.BuildRRFrame(4, 11500), true))
	snap = m3.Snapshot()
	if snap.DailyBest == nil || snap.DailyBest.Bib != 4 || snap.DailyBest.ElapsedMs != 11500 {
		t.Fatalf("expected post-reset Bib 4 to become new daily best, got %+v", snap.DailyBest)
	}
	if r4 := snap.SessionResults[0]; !r4.IsNewBest || r4.DeltaFormatted != "BESTZEIT" {
		t.Fatalf("expected post-reset run to be BESTZEIT, got %+v", r4)
	}
}

