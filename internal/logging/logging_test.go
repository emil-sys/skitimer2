package logging

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestRotatingFileWriterRotatesAndCapsBackups(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "ski-timing.log")

	// Small 100-byte limit with maxBackups=2 -> .log, .log.1, .log.2 only.
	w, err := NewRotatingFileWriterBytes(logPath, 100, 2)
	if err != nil {
		t.Fatalf("NewRotatingFileWriterBytes failed: %v", err)
	}
	defer w.Close()

	line := []byte("2026-12-22T12:00:00Z INFO ski-timing-daemon test log rotation line payload\n")
	for i := 0; i < 10; i++ {
		if _, err := w.Write(line); err != nil {
			t.Fatalf("write %d failed: %v", i, err)
		}
	}

	for _, p := range []string{logPath, logPath + ".1", logPath + ".2"} {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatalf("expected rotated file %s to exist: %v", p, err)
		}
		if info.Size() == 0 {
			t.Fatalf("expected %s to be non-empty", p)
		}
	}

	if _, err := os.Stat(logPath + ".3"); !os.IsNotExist(err) {
		t.Fatalf("expected backup .3 NOT to exist when max_backups=2")
	}
}

func TestLogRingBufferOrderAndConcurrency(t *testing.T) {
	ring := NewLogRingBuffer(5)

	for i := 1; i <= 12; i++ {
		_, _ = fmt.Fprintf(ring, "line-%02d\n", i)
	}

	got := ring.Lines(150)
	want := []string{"line-08", "line-09", "line-10", "line-11", "line-12"}
	if len(got) != len(want) {
		t.Fatalf("len=%d, want %d (%v)", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("line[%d]=%q, want %q", i, got[i], want[i])
		}
	}

	// Concurrent writes + reads for -race verification.
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				_, _ = fmt.Fprintf(ring, "worker-%d-msg-%d\n", id, j)
				_ = ring.Lines(5)
			}
		}(g)
	}
	wg.Wait()
	if len(ring.Lines(5)) != 5 {
		t.Fatalf("expected 5 buffered lines after concurrent writes")
	}
}

