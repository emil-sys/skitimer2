package serial

import (
	"sync"
	"time"
)

// RawLogEntry stores a single received or simulated raw serial line for diagnostics.
type RawLogEntry struct {
	Timestamp   string      `json:"timestamp"`
	TimestampMs int64       `json:"timestamp_ms"`
	Raw         string      `json:"raw"`
	Status      ParseStatus `json:"status"`
	Reason      string      `json:"reason"`
	Source      string      `json:"source"`
	Kind        FrameKind   `json:"kind"`
	Bib         int         `json:"bib"`
	Channel     int         `json:"channel"`
}

// RingBuffer stores the most recent N raw serial lines in a thread-safe fixed buffer.
type RingBuffer struct {
	mu       sync.RWMutex
	entries  []RawLogEntry
	capacity int
	next     int
	count    int
}

// NewRingBuffer creates a ring buffer with the given capacity (defaults to 50).
func NewRingBuffer(capacity int) *RingBuffer {
	if capacity <= 0 {
		capacity = 50
	}
	return &RingBuffer{
		entries:  make([]RawLogEntry, capacity),
		capacity: capacity,
	}
}

// Add appends a RawLogEntry to the ring buffer, overwriting the oldest entry when full.
func (r *RingBuffer) Add(entry RawLogEntry) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if entry.TimestampMs == 0 {
		now := time.Now()
		entry.TimestampMs = now.UnixMilli()
		entry.Timestamp = now.Format("15:04:05.000")
	}

	r.entries[r.next] = entry
	r.next = (r.next + 1) % r.capacity
	if r.count < r.capacity {
		r.count++
	}
}

// List returns up to limit most recent entries, ordered newest first.
func (r *RingBuffer) List(limit int) []RawLogEntry {
	r.mu.RLock()
	defer r.mu.RUnlock()

	n := r.count
	if limit > 0 && limit < n {
		n = limit
	}
	out := make([]RawLogEntry, 0, n)
	for i := 0; i < n; i++ {
		idx := (r.next - 1 - i + r.capacity) % r.capacity
		out = append(out, r.entries[idx])
	}
	return out
}

