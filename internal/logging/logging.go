package logging

import (
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"ski-timing-daemon/internal/config"
)

// DefaultRingCapacity is the number of recent log lines kept in RAM for /admin.
const DefaultRingCapacity = 150

// RotatingFileWriter is a pure-Go, thread-safe size-rotating log file writer
// designed to protect embedded Android flash storage from unbounded growth.
type RotatingFileWriter struct {
	mu         sync.Mutex
	path       string
	maxBytes   int64
	maxBackups int
	file       *os.File
	curSize    int64
}

// NewRotatingFileWriter opens or creates the log file with maxSizeMB size threshold.
func NewRotatingFileWriter(path string, maxSizeMB int, maxBackups int) (*RotatingFileWriter, error) {
	return NewRotatingFileWriterBytes(path, int64(maxSizeMB)*1024*1024, maxBackups)
}

// NewRotatingFileWriterBytes opens or creates the log file with an explicit byte limit.
func NewRotatingFileWriterBytes(path string, maxBytes int64, maxBackups int) (*RotatingFileWriter, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("create log dir: %w", err)
	}
	w := &RotatingFileWriter{
		path:       path,
		maxBytes:   maxBytes,
		maxBackups: maxBackups,
	}
	if err := w.openExistingOrNew(); err != nil {
		return nil, err
	}
	return w, nil
}

func (w *RotatingFileWriter) openExistingOrNew() error {
	f, err := os.OpenFile(w.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return fmt.Errorf("open log file %q: %w", w.path, err)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return fmt.Errorf("stat log file %q: %w", w.path, err)
	}
	w.file = f
	w.curSize = info.Size()
	return nil
}

// Write appends p to the log file, rotating (.log -> .log.1 -> .log.2) if maxBytes would be exceeded.
func (w *RotatingFileWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.file == nil {
		if err := w.openExistingOrNew(); err != nil {
			return 0, err
		}
	}

	if w.maxBytes > 0 && w.curSize > 0 && w.curSize+int64(len(p)) > w.maxBytes {
		if err := w.rotateLocked(); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "log rotate error: %v\n", err)
		}
	}

	n, err := w.file.Write(p)
	w.curSize += int64(n)
	return n, err
}

func (w *RotatingFileWriter) rotateLocked() error {
	if w.file != nil {
		_ = w.file.Close()
		w.file = nil
	}

	// Remove oldest backup exceeding maxBackups, then shift .N-1 -> .N ... .1 -> .2.
	if w.maxBackups >= 1 {
		_ = os.Remove(fmt.Sprintf("%s.%d", w.path, w.maxBackups))
		for i := w.maxBackups - 1; i >= 1; i-- {
			src := fmt.Sprintf("%s.%d", w.path, i)
			dst := fmt.Sprintf("%s.%d", w.path, i+1)
			if _, err := os.Stat(src); err == nil {
				_ = os.Rename(src, dst)
			}
		}
		_ = os.Rename(w.path, fmt.Sprintf("%s.1", w.path))
	} else {
		_ = os.Remove(w.path)
	}

	return w.openExistingOrNew()
}

// Close closes the underlying log file.
func (w *RotatingFileWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file == nil {
		return nil
	}
	err := w.file.Close()
	w.file = nil
	return err
}

// LogRingBuffer captures the last N log lines in memory for live viewing in /admin.
type LogRingBuffer struct {
	mu       sync.RWMutex
	lines    []string
	capacity int
	next     int
	count    int
	partial  bytes.Buffer
}

// NewLogRingBuffer creates a thread-safe in-memory log ring buffer.
func NewLogRingBuffer(capacity int) *LogRingBuffer {
	if capacity <= 0 {
		capacity = DefaultRingCapacity
	}
	return &LogRingBuffer{
		lines:    make([]string, capacity),
		capacity: capacity,
	}
}

// Write implements io.Writer so it can be plugged directly into io.MultiWriter.
func (b *LogRingBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.partial.Write(p)
	for {
		data := b.partial.Bytes()
		idx := bytes.IndexByte(data, '\n')
		if idx < 0 {
			break
		}
		line := strings.TrimRight(string(data[:idx]), "\r")
		b.partial.Next(idx + 1)
		b.appendLocked(line)
	}
	return len(p), nil
}

func (b *LogRingBuffer) appendLocked(line string) {
	b.lines[b.next] = line
	b.next = (b.next + 1) % b.capacity
	if b.count < b.capacity {
		b.count++
	}
}

// Lines returns up to limit most recent log lines in chronological order (oldest -> newest).
func (b *LogRingBuffer) Lines(limit int) []string {
	b.mu.RLock()
	defer b.mu.RUnlock()

	n := b.count
	if limit > 0 && limit < n {
		n = limit
	}
	out := make([]string, 0, n)
	start := (b.next - n + b.capacity) % b.capacity
	for i := 0; i < n; i++ {
		out = append(out, b.lines[(start+i)%b.capacity])
	}
	return out
}

// Setup creates a structured slog.Logger writing simultaneously to stdout,
// an in-memory 150-line LogRingBuffer, and a size-rotating log file.
func Setup(cfg config.LoggingConfig) (*slog.Logger, *LogRingBuffer, io.Closer, error) {
	level := parseLevel(cfg.Level)
	ring := NewLogRingBuffer(DefaultRingCapacity)

	writers := []io.Writer{os.Stdout, ring}

	var closer io.Closer = io.NopCloser(nil)
	if strings.TrimSpace(cfg.FilePath) != "" {
		rfw, err := NewRotatingFileWriter(cfg.FilePath, cfg.MaxSizeMB, cfg.MaxBackups)
		if err != nil {
			return nil, ring, nil, err
		}
		writers = append(writers, rfw)
		closer = rfw
	}

	multi := io.MultiWriter(writers...)
	handler := slog.NewJSONHandler(multi, &slog.HandlerOptions{
		Level: level,
	})
	logger := slog.New(handler)
	slog.SetDefault(logger)

	return logger, ring, closer, nil
}

func parseLevel(s string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}
