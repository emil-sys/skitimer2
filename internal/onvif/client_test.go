package onvif

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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

