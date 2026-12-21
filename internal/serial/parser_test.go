package serial

import (
	"testing"
	"time"
)

func TestParseRealHardwareFrames(t *testing.T) {
	tests := []struct {
		name        string
		raw         string
		wantStatus  ParseStatus
		wantKind    FrameKind
		wantBib     int
		wantSeq     int
		wantChannel int
		wantNetMs   int64
		wantDevID   string
	}{
		{
			name:        "Start Bib 1 Ch 3",
			raw:         "TN    1    0  3 15:03:36.97200   496\t066F\r\n",
			wantStatus:  StatusAccepted,
			wantKind:    FrameTN,
			wantBib:     1,
			wantSeq:     0,
			wantChannel: 3,
			wantDevID:   "496",
		},
		{
			name:       "Net time RR Bib 1",
			raw:        "RR         1    00:00:05.89500\t0542\r\n",
			wantStatus: StatusAccepted,
			wantKind:   FrameRR,
			wantBib:    1,
			wantNetMs:  5895,
		},
		{
			name:        "Finish Bib 1 Ch 4",
			raw:         "TN    1    0  4 15:03:42.86700   496\t0670\r\n",
			wantStatus:  StatusAccepted,
			wantKind:    FrameTN,
			wantBib:     1,
			wantSeq:     0,
			wantChannel: 4,
			wantDevID:   "496",
		},
		{
			name:       "Unassigned TN ignored",
			raw:        "TN         1  4 15:03:46.48800   496\t0663\r\n",
			wantStatus: StatusIgnored,
			wantKind:   FrameTN,
			wantBib:    0,
		},
		{
			name:        "Orphaned Finish Bib 1 Ch 4 parses as accepted frame for FSM to ignore",
			raw:         "TN    1    3  4 15:20:01.13000   496\t065C\r\n",
			wantStatus:  StatusAccepted,
			wantKind:    FrameTN,
			wantBib:     1,
			wantSeq:     3,
			wantChannel: 4,
			wantDevID:   "496",
		},
		{
			name:        "Re-Start Bib 3 first",
			raw:         "TN    3    2  3 15:20:07.28600   496\t066E\r\n",
			wantStatus:  StatusAccepted,
			wantKind:    FrameTN,
			wantBib:     3,
			wantSeq:     2,
			wantChannel: 3,
			wantDevID:   "496",
		},
		{
			name:        "Re-Start Bib 3 second",
			raw:         "TN    3   13  3 15:20:31.91000   496\t0677\r\n",
			wantStatus:  StatusAccepted,
			wantKind:    FrameTN,
			wantBib:     3,
			wantSeq:     13,
			wantChannel: 3,
			wantDevID:   "496",
		},
		{
			name:       "RR Bib 3",
			raw:        "RR         3    00:00:12.65700\t053E\r\n",
			wantStatus: StatusAccepted,
			wantKind:   FrameRR,
			wantBib:    3,
			wantNetMs:  12657,
		},
		{
			name:        "Two-digit Bib 10",
			raw:         "TN   10   20  3 15:21:03.48600   496\t068B\r\n",
			wantStatus:  StatusAccepted,
			wantKind:    FrameTN,
			wantBib:     10,
			wantSeq:     20,
			wantChannel: 3,
			wantDevID:   "496",
		},
		{
			name:       "Bad checksum rejected",
			raw:        "TN    1    0  3 15:03:36.97200   496\tFFFF\r\n",
			wantStatus: StatusChecksumErr,
			wantKind:   FrameUnknown,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseLine(tc.raw, true)
			if got.Status != tc.wantStatus {
				t.Fatalf("status=%s, want %s (reason=%s)", got.Status, tc.wantStatus, got.Reason)
			}
			if got.Kind != tc.wantKind {
				t.Fatalf("kind=%s, want %s", got.Kind, tc.wantKind)
			}
			if got.Bib != tc.wantBib {
				t.Fatalf("bib=%d, want %d", got.Bib, tc.wantBib)
			}
			if tc.wantStatus == StatusAccepted {
				if !got.ChecksumOK {
					t.Fatalf("expected ChecksumOK=true")
				}
				if got.Kind == FrameTN {
					if got.Seq != tc.wantSeq {
						t.Fatalf("seq=%d, want %d", got.Seq, tc.wantSeq)
					}
					if got.Channel != tc.wantChannel {
						t.Fatalf("channel=%d, want %d", got.Channel, tc.wantChannel)
					}
					if got.DeviceID != tc.wantDevID {
						t.Fatalf("deviceID=%q, want %q", got.DeviceID, tc.wantDevID)
					}
				}
				if got.Kind == FrameRR && got.NetTimeMs != tc.wantNetMs {
					t.Fatalf("netMs=%d, want %d", got.NetTimeMs, tc.wantNetMs)
				}
			}
		})
	}
}

func TestDiffTimeOfDayMsAndMidnightRollover(t *testing.T) {
	start, err := ParseClockMs("15:03:36.97200")
	if err != nil {
		t.Fatal(err)
	}
	finish, err := ParseClockMs("15:03:42.86700")
	if err != nil {
		t.Fatal(err)
	}
	if diff := DiffTimeOfDayMs(start, finish); diff != 5895 {
		t.Fatalf("diff=%d, want 5895", diff)
	}

	late, _ := ParseClockMs("23:59:55.00000")
	early, _ := ParseClockMs("00:00:07.25000")
	if diff := DiffTimeOfDayMs(late, early); diff != 12250 {
		t.Fatalf("midnight rollover diff=%d, want 12250", diff)
	}
}

func TestBuildFrameRoundTrip(t *testing.T) {
	ts := time.Date(2026, 12, 21, 14, 22, 10, 456_000_000, time.Local)
	tnRaw := BuildTNFrame(42, 7, 3, ts, "496")
	tn := ParseLine(tnRaw, true)
	if tn.Status != StatusAccepted || tn.Bib != 42 || tn.Seq != 7 || tn.Channel != 3 {
		t.Fatalf("unexpected TN round-trip: %+v", tn)
	}

	rrRaw := BuildRRFrame(42, 65432)
	rr := ParseLine(rrRaw, true)
	if rr.Status != StatusAccepted || rr.Bib != 42 || rr.NetTimeMs != 65432 {
		t.Fatalf("unexpected RR round-trip: %+v", rr)
	}
	if got := FormatTimingMs(65432); got != "01:05.432" {
		t.Fatalf("FormatTimingMs=%q, want 01:05.432", got)
	}
}

