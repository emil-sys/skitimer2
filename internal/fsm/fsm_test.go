package fsm

import (
	"context"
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

