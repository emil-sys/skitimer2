package serial

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// FrameKind identifies the FdS TBox ASCII frame prefix.
type FrameKind string

const (
	FrameTN      FrameKind = "TN"
	FrameRR      FrameKind = "RR"
	FrameUnknown FrameKind = "UNKNOWN"
)

// ParseStatus classifies each raw line for the ring buffer and diagnostics.
type ParseStatus string

const (
	StatusAccepted    ParseStatus = "ACCEPTED"
	StatusIgnored     ParseStatus = "IGNORED"
	StatusChecksumErr ParseStatus = "CHECKSUM_ERR"
)

// ParsedFrame holds the structured result of parsing one FdS TBox ASCII line.
type ParsedFrame struct {
	Kind        FrameKind   `json:"kind"`
	Bib         int         `json:"bib"`
	Seq         int         `json:"seq"`
	Channel     int         `json:"channel"`
	TimeStr     string      `json:"time_str"`
	TimeOfDayMs int64       `json:"time_of_day_ms"`
	NetTimeMs   int64       `json:"net_time_ms"`
	DeviceID    string      `json:"device_id"`
	RawLine     string      `json:"raw_line"`
	ChecksumOK  bool        `json:"checksum_ok"`
	Status      ParseStatus `json:"status"`
	Reason      string      `json:"reason"`
}

// ComputeChecksum calculates the 16-bit additive byte checksum of a TBox payload.
func ComputeChecksum(payload string) uint16 {
	var sum uint32
	for i := 0; i < len(payload); i++ {
		sum += uint32(payload[i])
	}
	return uint16(sum & 0xFFFF)
}

// ParseLine parses one CRLF-terminated FdS TBox ASCII line using strict fixed-width columns.
// It never uses strings.Fields on TN frames because the bib column can be blank.
func ParseLine(raw string, verifyChecksum bool) ParsedFrame {
	clean := strings.TrimRight(raw, "\r\n")
	frame := ParsedFrame{
		Kind:    FrameUnknown,
		RawLine: clean,
		Status:  StatusIgnored,
	}

	if strings.TrimSpace(clean) == "" {
		frame.Reason = "empty_line"
		return frame
	}

	payload := clean
	hasTab := false
	checksumPart := ""

	if idx := strings.IndexByte(clean, '\t'); idx >= 0 {
		hasTab = true
		payload = clean[:idx]
		checksumPart = strings.TrimSpace(clean[idx+1:])
	}

	if hasTab && checksumPart != "" {
		parsedHex, err := strconv.ParseUint(checksumPart, 16, 16)
		if err == nil && uint16(parsedHex) == ComputeChecksum(payload) {
			frame.ChecksumOK = true
		}
	}

	if verifyChecksum {
		if !hasTab || checksumPart == "" {
			frame.Status = StatusChecksumErr
			frame.Reason = "missing_checksum"
			return frame
		}
		if !frame.ChecksumOK {
			frame.Status = StatusChecksumErr
			frame.Reason = fmt.Sprintf("checksum_mismatch: expected %04X got %s", ComputeChecksum(payload), checksumPart)
			return frame
		}
	}

	if len(payload) < 2 {
		frame.Status = StatusIgnored
		frame.Reason = "payload_too_short"
		return frame
	}

	prefix := payload[0:2]
	switch prefix {
	case "TN":
		return parseTN(frame, payload)
	case "RR":
		return parseRR(frame, payload)
	default:
		frame.Kind = FrameUnknown
		frame.Status = StatusIgnored
		frame.Reason = "unsupported_prefix:" + prefix
		return frame
	}
}

// parseTN parses fixed-width TN frames:
//
//	payload[0:2]   == "TN"
//	payload[2:7]   == bib (5 chars; empty or <=0 => unassigned, strictly ignore)
//	payload[7:12]  == seq (5 chars)
//	payload[12:15] == channel (3 chars)
//	payload[16:30] == time HH:MM:SS.fffff (14 chars)
//	payload[30:]   == device ID
func parseTN(frame ParsedFrame, payload string) ParsedFrame {
	frame.Kind = FrameTN
	if len(payload) < 30 {
		frame.Status = StatusIgnored
		frame.Reason = "tn_payload_too_short"
		return frame
	}

	bibStr := strings.TrimSpace(payload[2:7])
	if bibStr == "" {
		frame.Status = StatusIgnored
		frame.Reason = "unassigned_bib"
		return frame
	}
	bib, err := strconv.Atoi(bibStr)
	if err != nil || bib <= 0 {
		frame.Status = StatusIgnored
		frame.Reason = "unassigned_bib"
		return frame
	}
	frame.Bib = bib

	seqStr := strings.TrimSpace(payload[7:12])
	if seqStr != "" {
		seq, err := strconv.Atoi(seqStr)
		if err != nil {
			frame.Status = StatusIgnored
			frame.Reason = "invalid_seq"
			return frame
		}
		frame.Seq = seq
	}

	channelStr := strings.TrimSpace(payload[12:15])
	channel, err := strconv.Atoi(channelStr)
	if err != nil {
		frame.Status = StatusIgnored
		frame.Reason = "invalid_channel"
		return frame
	}
	frame.Channel = channel

	timeStr := strings.TrimSpace(payload[16:30])
	todMs, err := ParseClockMs(timeStr)
	if err != nil {
		frame.Status = StatusIgnored
		frame.Reason = "invalid_time:" + err.Error()
		return frame
	}
	frame.TimeStr = timeStr
	frame.TimeOfDayMs = todMs

	if len(payload) > 30 {
		frame.DeviceID = strings.TrimSpace(payload[30:])
	}

	frame.Status = StatusAccepted
	frame.Reason = "ok"
	return frame
}

// parseRR parses official net time frames:
//
//	payload[0:2]  == "RR"
//	payload[2:12] == bib (int > 0)
//	payload[12:]  == net time HH:MM:SS.fffff
func parseRR(frame ParsedFrame, payload string) ParsedFrame {
	frame.Kind = FrameRR
	if len(payload) < 13 {
		frame.Status = StatusIgnored
		frame.Reason = "rr_payload_too_short"
		return frame
	}

	bibStr := strings.TrimSpace(payload[2:12])
	if bibStr == "" {
		frame.Status = StatusIgnored
		frame.Reason = "unassigned_bib"
		return frame
	}
	bib, err := strconv.Atoi(bibStr)
	if err != nil || bib <= 0 {
		frame.Status = StatusIgnored
		frame.Reason = "unassigned_bib"
		return frame
	}
	frame.Bib = bib

	netTimeStr := strings.TrimSpace(payload[12:])
	netMs, err := ParseClockMs(netTimeStr)
	if err != nil {
		frame.Status = StatusIgnored
		frame.Reason = "invalid_net_time:" + err.Error()
		return frame
	}
	frame.TimeStr = netTimeStr
	frame.NetTimeMs = netMs

	frame.Status = StatusAccepted
	frame.Reason = "ok"
	return frame
}

// ParseClockMs converts HH:MM:SS.fffff (or fewer fractional digits) into milliseconds.
func ParseClockMs(s string) (int64, error) {
	s = strings.TrimSpace(s)
	parts := strings.Split(s, ":")
	if len(parts) != 3 {
		return 0, fmt.Errorf("expected HH:MM:SS.fffff, got %q", s)
	}

	hours, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || hours < 0 {
		return 0, fmt.Errorf("invalid hours in %q", s)
	}
	minutes, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || minutes < 0 || minutes > 59 {
		return 0, fmt.Errorf("invalid minutes in %q", s)
	}

	secPart := parts[2]
	var seconds int64
	var millis int64

	if dot := strings.IndexByte(secPart, '.'); dot >= 0 {
		seconds, err = strconv.ParseInt(secPart[:dot], 10, 64)
		if err != nil || seconds < 0 || seconds > 59 {
			return 0, fmt.Errorf("invalid seconds in %q", s)
		}
		frac := secPart[dot+1:]
		if frac != "" {
			// Normalize fractional seconds to 3 digits (milliseconds) without float error.
			for len(frac) < 3 {
				frac += "0"
			}
			millis, err = strconv.ParseInt(frac[:3], 10, 64)
			if err != nil || millis < 0 {
				return 0, fmt.Errorf("invalid fractional seconds in %q", s)
			}
		}
	} else {
		seconds, err = strconv.ParseInt(secPart, 10, 64)
		if err != nil || seconds < 0 || seconds > 59 {
			return 0, fmt.Errorf("invalid seconds in %q", s)
		}
	}

	return ((hours*3600 + minutes*60 + seconds) * 1000) + millis, nil
}

// DiffTimeOfDayMs computes finishMs - startMs in milliseconds, handling midnight wraparound.
func DiffTimeOfDayMs(startMs, finishMs int64) int64 {
	const dayMs int64 = 24 * 60 * 60 * 1000
	diff := finishMs - startMs
	if diff < 0 {
		diff += dayMs
	}
	return diff
}

// FormatTimingMs formats milliseconds into MM:SS.mmm (or H:MM:SS.mmm for >= 1 hour).
func FormatTimingMs(ms int64) string {
	if ms < 0 {
		ms = 0
	}
	totalSec := ms / 1000
	remMs := ms % 1000
	hours := totalSec / 3600
	mins := (totalSec % 3600) / 60
	secs := totalSec % 60
	if hours > 0 {
		return fmt.Sprintf("%d:%02d:%02d.%03d", hours, mins, secs, remMs)
	}
	return fmt.Sprintf("%02d:%02d.%03d", mins, secs, remMs)
}

// BuildTNFrame builds a valid checksummed TN frame matching real FdS TBox output.
func BuildTNFrame(bib, seq, channel int, t time.Time, deviceID string) string {
	bibCol := "     "
	if bib > 0 {
		bibCol = fmt.Sprintf("%5d", bib)
	}
	timeStr := fmt.Sprintf("%02d:%02d:%02d.%03d00", t.Hour(), t.Minute(), t.Second(), t.Nanosecond()/1_000_000)
	if deviceID == "" {
		deviceID = "496"
	}
	payload := fmt.Sprintf("TN%s%5d%3d %s%6s", bibCol, seq, channel, timeStr, deviceID)
	return fmt.Sprintf("%s\t%04X", payload, ComputeChecksum(payload))
}

// BuildRRFrame builds a valid checksummed RR frame matching real FdS TBox output.
func BuildRRFrame(bib int, elapsedMs int64) string {
	if elapsedMs < 0 {
		elapsedMs = 0
	}
	totalSec := elapsedMs / 1000
	remMs := elapsedMs % 1000
	hours := totalSec / 3600
	mins := (totalSec % 3600) / 60
	secs := totalSec % 60
	netStr := fmt.Sprintf("%02d:%02d:%02d.%03d00", hours, mins, secs, remMs)
	payload := fmt.Sprintf("RR%10d    %s", bib, netStr)
	return fmt.Sprintf("%s\t%04X", payload, ComputeChecksum(payload))
}

