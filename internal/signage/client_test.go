package signage

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"ski-timing-daemon/internal/config"
)

func TestSignageClientEndpointsAndRetry(t *testing.T) {
	var layoutSetCalls atomic.Int32
	var layoutClearCalls atomic.Int32
	var gotBasicAuth atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		if ok && u == "admin" && p == "secret" {
			gotBasicAuth.Store(true)
		}

		switch r.URL.Path {
		case "/ajax/layout/set":
			n := layoutSetCalls.Add(1)
			if n == 1 {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"success":false,"errorCode":"INTERNAL_SERVER_ERROR","errorMessage":"transient"}`))
				return
			}
			if r.URL.Query().Get("layoutName") != "L2_TIMING" {
				t.Errorf("unexpected layoutName=%q", r.URL.Query().Get("layoutName"))
			}
			_, _ = w.Write([]byte(`{"success":true}`))
		case "/ajax/layout/clear":
			layoutClearCalls.Add(1)
			_, _ = w.Write([]byte(`{"success":true}`))
		case "/ajax/ping":
			_, _ = w.Write([]byte(`{"success":true,"result":{"pong":"pong"}}`))
		case "/ajax/displayInfo":
			_, _ = w.Write([]byte(`{"success":true,"result":{"displays":[{"id":"0","main":true,"name":"Built-in","width":1920,"height":1080}]}}`))
		case "/ajax/deviceInfo":
			// Android unwrapped format
			_, _ = w.Write([]byte(`{"deviceName":"RK3588","softwareVersion":"4.13.0","hardwareModel":"rk3588","currentScreenLayout":"L1_IDLE","rooted":true}`))
		case "/ajax/layout/get":
			_, _ = w.Write([]byte(`{"success":true,"result":{"layouts":[{"id":1,"name":"L1_IDLE"},{"id":2,"name":"L2_TIMING"}]}}`))
		case "/ajax/screenshot":
			b64 := base64.StdEncoding.EncodeToString([]byte{0xFF, 0xD8, 0xFF, 0xE0})
			_, _ = w.Write([]byte(`{"success":true,"result":{"data":"` + b64 + `"}}`))
		case "/ajax/beep":
			_, _ = w.Write([]byte(`{"success":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := config.Default().Signage
	cfg.BaseURL = srv.URL
	cfg.Username = "admin"
	cfg.Password = "secret"
	cfg.DryRun = false

	c := NewClient(cfg, nil)
	ctx := context.Background()

	if err := c.SetTimingLayout(ctx); err != nil {
		t.Fatalf("SetTimingLayout should succeed on retry: %v", err)
	}
	if layoutSetCalls.Load() != 2 {
		t.Fatalf("expected 2 attempts for SetTimingLayout, got %d", layoutSetCalls.Load())
	}
	if !gotBasicAuth.Load() {
		t.Fatalf("expected HTTP Basic Auth header")
	}

	if err := c.SetIdleLayout(ctx); err != nil {
		t.Fatalf("SetIdleLayout failed: %v", err)
	}
	if layoutClearCalls.Load() != 1 {
		t.Fatalf("expected /ajax/layout/clear call")
	}

	health := c.Health(ctx)
	if !health.Online || health.Device == nil || health.Device.HardwareModel != "rk3588" || len(health.Displays) != 1 {
		t.Fatalf("unexpected health response: %+v", health)
	}

	layouts, err := c.GetLayouts(ctx)
	if err != nil || len(layouts) != 2 {
		t.Fatalf("expected 2 layouts, got %v (err=%v)", layouts, err)
	}

	img, _, err := c.Screenshot(ctx, true, "")
	if err != nil || len(img) != 4 {
		t.Fatalf("expected 4 decoded screenshot bytes, got %d (err=%v)", len(img), err)
	}

	if err := c.Beep(ctx); err != nil {
		t.Fatalf("Beep failed: %v", err)
	}
}

