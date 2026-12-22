package onvif

import (
	"context"
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ski-timing-daemon/internal/config"
)

func TestONVIFDiscoveryProfilesPresetsAndGoto(t *testing.T) {
	var gotGotoToken string
	var srv *httptest.Server

	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bodyBytes, _ := io.ReadAll(r.Body)
		body := string(bodyBytes)

		if !strings.Contains(body, "PasswordDigest") {
			t.Errorf("expected WS-Security PasswordDigest header")
		}

		switch {
		case strings.Contains(body, "GetServices"):
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope" xmlns:tds="http://www.onvif.org/ver10/device/wsdl">
  <s:Body>
    <tds:GetServicesResponse>
      <tds:Service><tds:Namespace>http://www.onvif.org/ver10/media/wsdl</tds:Namespace><tds:XAddr>` + srv.URL + `/media</tds:XAddr></tds:Service>
      <tds:Service><tds:Namespace>http://www.onvif.org/ver20/ptz/wsdl</tds:Namespace><tds:XAddr>` + srv.URL + `/ptz</tds:XAddr></tds:Service>
    </tds:GetServicesResponse>
  </s:Body>
</s:Envelope>`))

		case strings.Contains(body, "GetProfiles"):
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope" xmlns:trt="http://www.onvif.org/ver10/media/wsdl" xmlns:tt="http://www.onvif.org/ver10/schema">
  <s:Body>
    <trt:GetProfilesResponse>
      <trt:Profiles token="Profile_1">
        <tt:Name>MainStream</tt:Name>
        <tt:PTZConfiguration token="PTZ_1"/>
      </trt:Profiles>
    </trt:GetProfilesResponse>
  </s:Body>
</s:Envelope>`))

		case strings.Contains(body, "GetPresets"):
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope" xmlns:tptz="http://www.onvif.org/ver20/ptz/wsdl" xmlns:tt="http://www.onvif.org/ver10/schema">
  <s:Body>
    <tptz:GetPresetsResponse>
      <tptz:Preset token="1"><tt:Name>Start</tt:Name></tptz:Preset>
      <tptz:Preset token="2"><tt:Name>Panorama</tt:Name></tptz:Preset>
    </tptz:GetPresetsResponse>
  </s:Body>
</s:Envelope>`))

		case strings.Contains(body, "GotoPreset"):
			if strings.Contains(body, "<tptz:PresetToken>2</tptz:PresetToken>") {
				gotGotoToken = "2"
			}
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope" xmlns:tptz="http://www.onvif.org/ver20/ptz/wsdl">
  <s:Body><tptz:GotoPresetResponse/></s:Body>
</s:Envelope>`))

		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	cfg := config.Default().ONVIF
	cfg.Endpoint = srv.URL + "/device"
	cfg.Username = "admin"
	cfg.Password = "pass123"
	cfg.DryRun = false

	c := NewClient(cfg, nil)
	ctx := context.Background()

	presets, err := c.GetPresets(ctx)
	if err != nil {
		t.Fatalf("GetPresets failed: %v", err)
	}
	if len(presets) != 2 || presets[0].Token != "1" || presets[1].Token != "2" {
		t.Fatalf("unexpected presets: %+v", presets)
	}

	if err := c.GotoPanoramaPreset(ctx); err != nil {
		t.Fatalf("GotoPanoramaPreset failed: %v", err)
	}
	if gotGotoToken != "2" {
		t.Fatalf("expected GotoPreset token 2, got %q", gotGotoToken)
	}
}

func TestONVIFClockSkewCompensation15Minutes(t *testing.T) {
	const cameraSkew = 15 * time.Minute
	var dateTimeCalls atomic.Int32
	var authRejects atomic.Int32
	var gotoSucceeded atomic.Bool

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bodyBytes, _ := io.ReadAll(r.Body)
		body := string(bodyBytes)

		cameraNow := time.Now().UTC().Add(cameraSkew)

		// Unauthenticated GetSystemDateAndTime
		if strings.Contains(body, "GetSystemDateAndTime") {
			if strings.Contains(body, "UsernameToken") {
				t.Errorf("GetSystemDateAndTime must NOT include WS-Security UsernameToken")
			}
			dateTimeCalls.Add(1)
			_, _ = fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?>
<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope" xmlns:tds="http://www.onvif.org/ver10/device/wsdl" xmlns:tt="http://www.onvif.org/ver10/schema">
  <s:Body>
    <tds:GetSystemDateAndTimeResponse>
      <tds:SystemDateAndTime>
        <tt:UTCDateTime>
          <tt:Time><tt:Hour>%d</tt:Hour><tt:Minute>%d</tt:Minute><tt:Second>%d</tt:Second></tt:Time>
          <tt:Date><tt:Year>%d</tt:Year><tt:Month>%d</tt:Month><tt:Day>%d</tt:Day></tt:Date>
        </tt:UTCDateTime>
      </tds:SystemDateAndTime>
    </tds:GetSystemDateAndTimeResponse>
  </s:Body>
</s:Envelope>`,
				cameraNow.Hour(), cameraNow.Minute(), cameraNow.Second(),
				cameraNow.Year(), int(cameraNow.Month()), cameraNow.Day(),
			)
			return
		}

		// Parse WS-Security Created + Nonce + Password digest and enforce +/- 60s window around cameraNow.
		var env struct {
			Header struct {
				Security struct {
					UsernameToken struct {
						Password string `xml:"Password"`
						Nonce    string `xml:"Nonce"`
						Created  string `xml:"Created"`
					} `xml:"UsernameToken"`
				} `xml:"Security"`
			} `xml:"Header"`
		}
		if err := xml.Unmarshal(bodyBytes, &env); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		ut := env.Header.Security.UsernameToken
		createdTime, err := time.Parse(time.RFC3339Nano, ut.Created)
		if err != nil {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		diff := cameraNow.Sub(createdTime)
		if diff < 0 {
			diff = -diff
		}
		if diff > 60*time.Second {
			authRejects.Add(1)
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope"><s:Body><s:Fault><s:Code><s:Value>s:Sender</s:Value><s:Subcode><s:Value>ter:NotAuthorized</s:Value></s:Subcode></s:Code><s:Reason><s:Text>Timestamp outside allowed window</s:Text></s:Reason></s:Fault></s:Body></s:Envelope>`))
			return
		}

		nonceBytes, err := base64.StdEncoding.DecodeString(ut.Nonce)
		if err != nil || ComputePasswordDigest(nonceBytes, ut.Created, "pass123") != ut.Password {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}

		switch {
		case strings.Contains(body, "GetServices"):
			_, _ = fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?>
<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope" xmlns:tds="http://www.onvif.org/ver10/device/wsdl">
  <s:Body>
    <tds:GetServicesResponse>
      <tds:Service><tds:Namespace>http://www.onvif.org/ver10/media/wsdl</tds:Namespace><tds:XAddr>%s/media</tds:XAddr></tds:Service>
      <tds:Service><tds:Namespace>http://www.onvif.org/ver20/ptz/wsdl</tds:Namespace><tds:XAddr>%s/ptz</tds:XAddr></tds:Service>
    </tds:GetServicesResponse>
  </s:Body>
</s:Envelope>`, srv.URL, srv.URL)
		case strings.Contains(body, "GotoPreset"):
			gotoSucceeded.Store(true)
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope"><s:Body><tptz:GotoPresetResponse xmlns:tptz="http://www.onvif.org/ver20/ptz/wsdl"/></s:Body></s:Envelope>`))
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	cfg := config.Default().ONVIF
	cfg.Endpoint = srv.URL + "/device"
	cfg.Username = "admin"
	cfg.Password = "pass123"
	cfg.ProfileToken = "Profile_1"
	cfg.DryRun = false

	// Do NOT call SyncClock beforehand: GotoPanoramaPreset should hit 401, auto-sync clock, and retry once!
	c := NewClient(cfg, nil)
	if err := c.GotoPanoramaPreset(context.Background()); err != nil {
		t.Fatalf("expected GotoPanoramaPreset to recover after 15m clock-skew auto-sync, got: %v", err)
	}
	if !gotoSucceeded.Load() {
		t.Fatalf("expected GotoPreset to succeed on retry")
	}
	if authRejects.Load() == 0 || dateTimeCalls.Load() == 0 {
		t.Fatalf("expected initial auth rejection and GetSystemDateAndTime sync, got rejects=%d syncs=%d", authRejects.Load(), dateTimeCalls.Load())
	}

	st := c.Status()
	if !st.Synced {
		t.Fatalf("expected ONVIF clock status synced=true")
	}
	expectedMs := float64((15 * time.Minute).Milliseconds())
	if math.Abs(float64(st.ClockOffsetMs)-expectedMs) > 5000 {
		t.Fatalf("clock_offset_ms=%d, expected ~%v ms", st.ClockOffsetMs, expectedMs)
	}
}

