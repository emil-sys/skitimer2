package serial

import (
	"bytes"
	"context"
	"log/slog"
	"sync"
	"time"

	"ski-timing-daemon/internal/config"
)

// ReaderStatus represents the live connection and parser counters for /admin.
type ReaderStatus struct {
	Enabled        bool   `json:"enabled"`
	Connected      bool   `json:"connected"`
	Device         string `json:"device"`
	BaudRate       int    `json:"baud_rate"`
	SetDTR         bool   `json:"set_dtr"`
	SetRTS         bool   `json:"set_rts"`
	SendACK        bool   `json:"send_ack"`
	VerifyChecksum bool   `json:"verify_checksum"`
	LastError      string `json:"last_error"`
	LastLineAt     string `json:"last_line_at"`
	LinesReceived  uint64 `json:"lines_received"`
	FramesAccepted uint64 `json:"frames_accepted"`
	FramesIgnored  uint64 `json:"frames_ignored"`
	ChecksumErrors uint64 `json:"checksum_errors"`
}

// Reader manages auto-reconnecting serial reads, parsing, and raw frame history.
type Reader struct {
	cfg     config.SerialConfig
	logger  *slog.Logger
	ring    *RingBuffer
	onFrame func(ParsedFrame)

	mu     sync.RWMutex
	status ReaderStatus
}

// NewReader creates a new FdS TBox serial reader with a 50-line raw ring buffer.
func NewReader(cfg config.SerialConfig, logger *slog.Logger, onFrame func(ParsedFrame)) *Reader {
	if logger == nil {
		logger = slog.Default()
	}
	return &Reader{
		cfg:     cfg,
		logger:  logger.With("component", "serial"),
		ring:    NewRingBuffer(50),
		onFrame: onFrame,
		status: ReaderStatus{
			Enabled:        cfg.Enabled,
			Connected:      false,
			Device:         cfg.Device,
			BaudRate:       cfg.BaudRate,
			SetDTR:         cfg.SetDTR,
			SetRTS:         cfg.SetRTS,
			SendACK:        cfg.SendACK,
			VerifyChecksum: cfg.VerifyChecksum,
		},
	}
}

// UpdateConfig hot-reloads parser/runtime serial flags (verify_checksum, send_ack).
func (r *Reader) UpdateConfig(cfg config.SerialConfig) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cfg.VerifyChecksum = cfg.VerifyChecksum
	r.cfg.SendACK = cfg.SendACK
	r.status.VerifyChecksum = cfg.VerifyChecksum
	r.status.SendACK = cfg.SendACK
}

// Status returns a snapshot of the current serial reader state.
func (r *Reader) Status() ReaderStatus {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.status
}

// RecentLines returns up to limit recent raw frames (max 50), newest first.
func (r *Reader) RecentLines(limit int) []RawLogEntry {
	return r.ring.List(limit)
}

// Run blocks until ctx is cancelled, automatically reconnecting every ReconnectIntervalSeconds.
func (r *Reader) Run(ctx context.Context) {
	if !r.cfg.Enabled {
		r.logger.Info("serial reader disabled by config; simulation mode only")
		<-ctx.Done()
		return
	}

	reconnectDelay := time.Duration(r.cfg.ReconnectIntervalSeconds) * time.Second
	if reconnectDelay <= 0 {
		reconnectDelay = 2 * time.Second
	}

	for {
		if ctx.Err() != nil {
			return
		}

		port, controlWarn, err := openPort(r.cfg.Device, r.cfg.BaudRate, r.cfg.SetDTR, r.cfg.SetRTS)
		if err != nil {
			r.setDisconnected(err.Error())
			r.logger.Warn("serial port unavailable, retrying",
				"device", r.cfg.Device,
				"error", err,
				"retry_in", reconnectDelay.String(),
			)
			select {
			case <-ctx.Done():
				return
			case <-time.After(reconnectDelay):
				continue
			}
		}

		if controlWarn != "" {
			r.logger.Warn("modem control ioctl warning (continuing to read)",
				"device", r.cfg.Device,
				"warning", controlWarn,
			)
		}

		r.setConnected()
		r.logger.Info("serial port connected",
			"device", r.cfg.Device,
			"baud_rate", r.cfg.BaudRate,
			"dtr", r.cfg.SetDTR,
			"rts", r.cfg.SetRTS,
		)

		readErr := r.readLoop(ctx, port)
		_ = port.Close()

		if ctx.Err() != nil {
			r.setDisconnected("shutdown")
			return
		}

		errMsg := "disconnected"
		if readErr != nil {
			errMsg = readErr.Error()
		}
		r.setDisconnected(errMsg)
		r.logger.Warn("serial connection lost, reconnecting",
			"device", r.cfg.Device,
			"error", errMsg,
			"retry_in", reconnectDelay.String(),
		)

		select {
		case <-ctx.Done():
			return
		case <-time.After(reconnectDelay):
		}
	}
}

func (r *Reader) readLoop(ctx context.Context, port *serialPort) error {
	buf := make([]byte, 512)
	var acc bytes.Buffer
	const maxLineBytes = 4096

	for {
		n, err := port.ReadContext(ctx, buf)
		if err != nil {
			return err
		}
		if n == 0 {
			continue
		}

		acc.Write(buf[:n])
		if acc.Len() > maxLineBytes {
			r.logger.Warn("serial line buffer overflow, flushing incomplete buffer", "bytes", acc.Len())
			acc.Reset()
			continue
		}

		for {
			data := acc.Bytes()
			nlIdx := bytes.IndexByte(data, '\n')
			if nlIdx < 0 {
				break
			}
			line := string(data[:nlIdx+1])
			acc.Next(nlIdx + 1)

			frame := r.ProcessRawLine(line, "serial")
			r.mu.RLock()
			sendACK := r.cfg.SendACK
			r.mu.RUnlock()
			if sendACK && frame.Status == StatusAccepted {
				if _, wErr := port.Write([]byte{0x06}); wErr != nil {
					r.logger.Warn("failed to send serial ACK", "error", wErr)
				}
			}
		}
	}
}

// ProcessRawLine parses one raw TBox line, records it in the ring buffer and counters,
// and forwards ACCEPTED frames to the FSM callback.
func (r *Reader) ProcessRawLine(raw string, source string) ParsedFrame {
	if source == "" {
		source = "serial"
	}
	r.mu.RLock()
	verifyChecksum := r.cfg.VerifyChecksum
	r.mu.RUnlock()
	frame := ParseLine(raw, verifyChecksum)

	now := time.Now()
	r.ring.Add(RawLogEntry{
		Timestamp:   now.Format("15:04:05.000"),
		TimestampMs: now.UnixMilli(),
		Raw:         frame.RawLine,
		Status:      frame.Status,
		Reason:      frame.Reason,
		Source:      source,
		Kind:        frame.Kind,
		Bib:         frame.Bib,
		Channel:     frame.Channel,
	})

	r.mu.Lock()
	r.status.LinesReceived++
	r.status.LastLineAt = now.Format(time.RFC3339)
	switch frame.Status {
	case StatusAccepted:
		r.status.FramesAccepted++
	case StatusChecksumErr:
		r.status.ChecksumErrors++
	default:
		r.status.FramesIgnored++
	}
	r.mu.Unlock()

	switch frame.Status {
	case StatusAccepted:
		r.logger.Debug("tbox frame accepted",
			"source", source,
			"kind", frame.Kind,
			"bib", frame.Bib,
			"channel", frame.Channel,
			"time", frame.TimeStr,
		)
		if r.onFrame != nil {
			r.onFrame(frame)
		}
	case StatusChecksumErr:
		r.logger.Warn("tbox checksum error",
			"source", source,
			"reason", frame.Reason,
			"raw", frame.RawLine,
		)
	default:
		r.logger.Debug("tbox frame ignored",
			"source", source,
			"reason", frame.Reason,
			"raw", frame.RawLine,
		)
	}

	return frame
}

func (r *Reader) setConnected() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.status.Connected = true
	r.status.LastError = ""
}

func (r *Reader) setDisconnected(errMsg string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.status.Connected = false
	r.status.LastError = errMsg
}

