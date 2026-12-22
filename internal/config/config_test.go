package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateRejectsInvalidValues(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Config)
	}{
		{
			name:   "card_alpha above 1.0",
			mutate: func(c *Config) { c.Overlay.CardAlpha = 1.2 },
		},
		{
			name:   "card_alpha below 0.0",
			mutate: func(c *Config) { c.Overlay.CardAlpha = -0.1 },
		},
		{
			name:   "invalid baud rate",
			mutate: func(c *Config) { c.Serial.BaudRate = 12345 },
		},
		{
			name:   "zero runner timeout",
			mutate: func(c *Config) { c.Timing.RunnerTimeoutSeconds = 0 },
		},
		{
			name:   "invalid listen port",
			mutate: func(c *Config) { c.Web.ListenAddr = ":99999" },
		},
		{
			name:   "missing listen port",
			mutate: func(c *Config) { c.Web.ListenAddr = "not-a-port" },
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := DefaultConfig()
			tc.mutate(&cfg)
			if err := cfg.Validate(); err == nil {
				t.Fatalf("expected validation error for %s, got nil", tc.name)
			}
		})
	}
}

func TestSaveAtomicCreatesBackupAndReplacesAtomically(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")

	first := DefaultConfig()
	first.ONVIF.Endpoint = "http://10.0.0.10/onvif/device_service"
	first.Overlay.CardAlpha = 0.72
	if err := SaveAtomic(cfgPath, first); err != nil {
		t.Fatalf("initial SaveAtomic failed: %v", err)
	}

	second := first
	second.Overlay.CardAlpha = 0.42
	if err := SaveAtomic(cfgPath, second); err != nil {
		t.Fatalf("second SaveAtomic failed: %v", err)
	}

	// Verify backup contains the previous config.
	bakBytes, err := os.ReadFile(cfgPath + ".bak")
	if err != nil {
		t.Fatalf("expected backup config.json.bak: %v", err)
	}
	var bakCfg Config
	if err := json.Unmarshal(bakBytes, &bakCfg); err != nil {
		t.Fatalf("parse backup: %v", err)
	}
	if bakCfg.Overlay.CardAlpha != 0.72 {
		t.Fatalf("backup card_alpha=%v, want 0.72", bakCfg.Overlay.CardAlpha)
	}

	// Verify live file has new value and no leftover .tmp file.
	loaded, added, err := LoadAndMigrate(cfgPath)
	if err != nil {
		t.Fatalf("LoadAndMigrate failed: %v", err)
	}
	if len(added) != 0 {
		t.Fatalf("expected 0 added fields on up-to-date config, got %v", added)
	}
	if loaded.Overlay.CardAlpha != 0.42 {
		t.Fatalf("loaded card_alpha=%v, want 0.42", loaded.Overlay.CardAlpha)
	}
	if _, err := os.Stat(cfgPath + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("expected temporary file %s to be renamed away", cfgPath+".tmp")
	}
}

func TestAutoMigrationPreservesOldValuesAndAddsNewDefaults(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")

	// Simulate an old/minimal v1 config.json without overlay, updater, or config_version sections.
	legacyJSON := `{
  "serial": {
    "device": "/dev/ttyUSB0",
    "baud_rate": 9600
  },
  "onvif": {
    "endpoint": "http://192.168.55.77/onvif/device_service",
    "username": "camuser",
    "password": "campassword",
    "preset_start_token": "5",
    "preset_panorama_token": "9"
  },
  "signage": {
    "base_url": "http://127.0.0.1:8080",
    "username": "signage-admin",
    "password": "secret-password"
  }
}`
	if err := os.WriteFile(cfgPath, []byte(legacyJSON), 0o644); err != nil {
		t.Fatalf("write legacy config: %v", err)
	}

	cfg, added, err := LoadAndMigrate(cfgPath)
	if err != nil {
		t.Fatalf("LoadAndMigrate failed: %v", err)
	}

	// Existing user values must remain completely untouched.
	if cfg.Serial.Device != "/dev/ttyUSB0" {
		t.Fatalf("serial.device lost: got %q", cfg.Serial.Device)
	}
	if cfg.ONVIF.Endpoint != "http://192.168.55.77/onvif/device_service" ||
		cfg.ONVIF.Username != "camuser" ||
		cfg.ONVIF.Password != "campassword" ||
		cfg.ONVIF.PresetStartToken != "5" ||
		cfg.ONVIF.PresetPanoramaToken != "9" {
		t.Fatalf("existing ONVIF settings were overwritten: %+v", cfg.ONVIF)
	}
	if cfg.Signage.Password != "secret-password" {
		t.Fatalf("existing signage password overwritten: %q", cfg.Signage.Password)
	}

	// Missing new fields must be populated with defaults (never Go zero values).
	if cfg.Overlay.CardAlpha != 0.58 {
		t.Fatalf("overlay.card_alpha=%v, want default 0.58", cfg.Overlay.CardAlpha)
	}
	if cfg.Overlay.BorderAlpha != 0.45 || cfg.Overlay.TextShadowStrength != 0.85 {
		t.Fatalf("unexpected overlay defaults: %+v", cfg.Overlay)
	}
	if cfg.Updater.ReleaseTag != "latest" || cfg.Updater.AssetName != "ski-timing-daemon-linux-arm64" {
		t.Fatalf("unexpected updater defaults: %+v", cfg.Updater)
	}
	if cfg.Timing.RunnerTimeoutSeconds != 90 || cfg.Timing.PostRunHoldSeconds != 30 || cfg.Timing.CameraResetDelaySeconds != 7 {
		t.Fatalf("unexpected timing defaults: %+v", cfg.Timing)
	}
	if cfg.Logging.FilePath != "./data/ski-timing.log" || cfg.Logging.MaxSizeMB != 5 || cfg.Logging.MaxBackups != 2 {
		t.Fatalf("unexpected logging defaults: %+v", cfg.Logging)
	}
	if cfg.ConfigVersion != CurrentConfigVersion {
		t.Fatalf("config_version=%d, want %d", cfg.ConfigVersion, CurrentConfigVersion)
	}

	// Added fields must be reported, backup must exist, and updated config must be saved on disk.
	if len(added) == 0 {
		t.Fatalf("expected newly added fields to be reported")
	}
	joined := strings.Join(added, ",")
	if !strings.Contains(joined, "overlay") || !strings.Contains(joined, "updater") {
		t.Fatalf("expected overlay & updater in added fields, got %v", added)
	}
	if _, err := os.Stat(cfgPath + ".bak"); err != nil {
		t.Fatalf("expected migration backup config.json.bak: %v", err)
	}

	diskBytes, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read migrated config from disk: %v", err)
	}
	if !strings.Contains(string(diskBytes), `"card_alpha": 0.58`) || !strings.Contains(string(diskBytes), `"secret-password"`) {
		t.Fatalf("migrated config on disk missing expected fields:\n%s", string(diskBytes))
	}

	// A second LoadAndMigrate should now find zero missing fields.
	_, added2, err := LoadAndMigrate(cfgPath)
	if err != nil {
		t.Fatalf("second LoadAndMigrate failed: %v", err)
	}
	if len(added2) != 0 {
		t.Fatalf("expected 0 added fields on second load, got %v", added2)
	}
}

func TestRequiresRestartDetection(t *testing.T) {
	oldCfg := DefaultConfig()
	newCfg := oldCfg
	newCfg.Overlay.CardAlpha = 0.4
	newCfg.Timing.PostRunHoldSeconds = 15
	newCfg.ONVIF.PresetPanoramaToken = "4"

	if need, reasons := RequiresRestart(oldCfg, newCfg); need {
		t.Fatalf("runtime-only changes should not require restart, got %v", reasons)
	}

	newCfg.Web.ListenAddr = ":9090"
	need, reasons := RequiresRestart(oldCfg, newCfg)
	if !need || len(reasons) != 1 || reasons[0] != "web.listen_addr" {
		t.Fatalf("expected restart for web.listen_addr, got need=%v reasons=%v", need, reasons)
	}
}

