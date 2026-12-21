package storage

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestSQLiteWALStoreAndCSVExport(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "ski_timing.db")
	store, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer store.Close()

	ctx := context.Background()
	elapsed := int64(5895)
	rec := &RunRecord{
		RunNumber:     store.NextRunNumber(),
		Bib:           1,
		StartedAt:     "2026-12-21T15:03:36+01:00",
		FinishedAt:    "2026-12-21T15:03:42+01:00",
		ElapsedMs:     &elapsed,
		FormattedTime: "00:05.895",
		Status:        StatusFinish,
		CameraMode:    "SINGLE_TRACKING",
		RawStartFrame: "TN    1    0  3 15:03:36.97200   496\t066F",
		RawRRFrame:    "RR         1    00:00:05.89500\t0542",
		CreatedAt:     "2026-12-21T15:03:42+01:00",
	}

	id, err := store.InsertRun(ctx, rec)
	if err != nil || id <= 0 {
		t.Fatalf("InsertRun failed: id=%d err=%v", id, err)
	}

	if err := store.UpdateRunFinishFrame(ctx, id, "TN    1    0  4 15:03:42.86700   496\t0670"); err != nil {
		t.Fatalf("UpdateRunFinishFrame failed: %v", err)
	}

	runs, err := store.ListRuns(ctx, RunFilter{Limit: 10, Date: "2026-12-21", Bib: 1})
	if err != nil {
		t.Fatalf("ListRuns failed: %v", err)
	}
	if len(runs) != 1 || runs[0].RawFinishFrame == "" || runs[0].ElapsedMs == nil || *runs[0].ElapsedMs != 5895 {
		t.Fatalf("unexpected queried runs: %+v", runs)
	}

	var buf bytes.Buffer
	if err := WriteRunsCSV(&buf, runs); err != nil {
		t.Fatalf("WriteRunsCSV failed: %v", err)
	}
	csvBytes := buf.Bytes()
	if !bytes.HasPrefix(csvBytes, []byte{0xEF, 0xBB, 0xBF}) {
		t.Fatalf("expected UTF-8 BOM prefix on CSV")
	}
	if !strings.Contains(string(csvBytes), "00:05.895") {
		t.Fatalf("expected formatted time in CSV output: %s", string(csvBytes))
	}
}

