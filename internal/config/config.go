package config

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// Config holds the complete runtime configuration for ski-timing-daemon.
type Config struct {
	Serial  SerialConfig  `json:"serial"`
	Timing  TimingConfig  `json:"timing"`
	Signage SignageConfig `json:"signage"`
	ONVIF   ONVIFConfig   `json:"onvif"`
	Storage StorageConfig `json:"storage"`
	Web     WebConfig     `json:"web"`
	Logging LoggingConfig `json:"logging"`
}

// SerialConfig configures the FdS TBox serial connection and frame parser.
type SerialConfig struct {
	Enabled                  bool   `json:"enabled"`
	Device                   string `json:"device"`
	BaudRate                 int    `json:"baud_rate"`
	SetDTR                   bool   `json:"set_dtr"`
	SetRTS                   bool   `json:"set_rts"`
	SendACK                  bool   `json:"send_ack"`
	VerifyChecksum           bool   `json:"verify_checksum"`
	StartChannels            []int  `json:"start_channels"`
	FinishChannels           []int  `json:"finish_channels"`
	ReconnectIntervalSeconds int    `json:"reconnect_interval_seconds"`
}

// TimingConfig configures the multi-runner FSM timers and behavior.
type TimingConfig struct {
	RunnerTimeoutSeconds       int     `json:"runner_timeout_seconds"`
	PostRunHoldSeconds         int     `json:"post_run_hold_seconds"`
	CameraResetDelaySeconds    int     `json:"camera_reset_delay_seconds"`
	MinRunSeconds              float64 `json:"min_run_seconds"`
	RestartActiveBib           bool    `json:"restart_active_bib"`
	ClearResultsOnNewWave      bool    `json:"clear_results_on_new_wave"`
	MaxConcurrentRunners       int     `json:"max_concurrent_runners"`
	RecentlyFinishedTTLSeconds int     `json:"recently_finished_ttl_seconds"`
}

// SignageConfig configures the local slideshow.digital REST API client.
type SignageConfig struct {
	BaseURL                   string `json:"base_url"`
	Username                  string `json:"username"`
	Password                  string `json:"password"`
	LayoutIdle                string `json:"layout_idle"`
	LayoutTiming              string `json:"layout_timing"`
	LayoutTimingLengthSeconds int    `json:"layout_timing_length_seconds"`
	UseLayoutClearForIdle     bool   `json:"use_layout_clear_for_idle"`
	BeepOnStart               bool   `json:"beep_on_start"`
	BeepOnFinish              bool   `json:"beep_on_finish"`
	TimeoutSeconds            int    `json:"timeout_seconds"`
	DryRun                    bool   `json:"dry_run"`
}

// ONVIFConfig configures the PTZ camera ONVIF SOAP client.
type ONVIFConfig struct {
	Endpoint            string `json:"endpoint"`
	Username            string `json:"username"`
	Password            string `json:"password"`
	ProfileToken        string `json:"profile_token"`
	PresetStartToken    string `json:"preset_start_token"`
	PresetPanoramaToken string `json:"preset_panorama_token"`
	TimeoutSeconds      int    `json:"timeout_seconds"`
	RetryCount          int    `json:"retry_count"`
	DryRun              bool   `json:"dry_run"`
}

// StorageConfig configures the local SQLite database.
type StorageConfig struct {
	DBPath string `json:"db_path"`
}

// WebConfig configures the embedded HTTP/WebSocket server.
type WebConfig struct {
	ListenAddr string `json:"listen_addr"`
}

// LoggingConfig configures structured stdout + rotating file logging.
type LoggingConfig struct {
	Level      string `json:"level"`
	FilePath   string `json:"file_path"`
	MaxSizeMB  int    `json:"max_size_mb"`
	MaxBackups int    `json:"max_backups"`
}

// Default returns a Config pre-populated with safe production defaults.
func Default() Config {
	return Config{
		Serial: SerialConfig{
			Enabled:                  true,
			Device:                   "/dev/ttyACM0",
			BaudRate:                 9600,
			SetDTR:                   true,
			SetRTS:                   true,
			SendACK:                  false,
			VerifyChecksum:           true,
			StartChannels:            []int{3},
			FinishChannels:           []int{4},
			ReconnectIntervalSeconds: 2,
		},
		Timing: TimingConfig{
			RunnerTimeoutSeconds:       90,
			PostRunHoldSeconds:         30,
			CameraResetDelaySeconds:    30,
			MinRunSeconds:              1.0,
			RestartActiveBib:           true,
			ClearResultsOnNewWave:      true,
			MaxConcurrentRunners:       6,
			RecentlyFinishedTTLSeconds: 5,
		},
		Signage: SignageConfig{
			BaseURL:                   "http://127.0.0.1:8080",
			Username:                  "admin",
			Password:                  "admin",
			LayoutIdle:                "L1_IDLE",
			LayoutTiming:              "L2_TIMING",
			LayoutTimingLengthSeconds: 0,
			UseLayoutClearForIdle:     true,
			BeepOnStart:               false,
			BeepOnFinish:              false,
			TimeoutSeconds:            2,
			DryRun:                    false,
		},
		ONVIF: ONVIFConfig{
			Endpoint:            "http://192.168.1.50/onvif/device_service",
			Username:            "admin",
			Password:            "admin",
			ProfileToken:        "",
			PresetStartToken:    "1",
			PresetPanoramaToken: "2",
			TimeoutSeconds:      4,
			RetryCount:          2,
			DryRun:              false,
		},
		Storage: StorageConfig{
			DBPath: "./data/ski_timing.db",
		},
		Web: WebConfig{
			ListenAddr: ":8090",
		},
		Logging: LoggingConfig{
			Level:      "info",
			FilePath:   "./logs/ski-timing-daemon.log",
			MaxSizeMB:  10,
			MaxBackups: 5,
		},
	}
}

// Load reads JSON configuration from path, layering over Default().
func Load(path string) (Config, error) {
	cfg := Default()

	data, err := os.ReadFile(path)
	if err != nil {
		return cfg, fmt.Errorf("read config %q: %w", path, err)
	}

	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("parse config %q: %w", path, err)
	}

	if err := cfg.Validate(); err != nil {
		return cfg, fmt.Errorf("validate config %q: %w", path, err)
	}

	return cfg, nil
}

// Validate normalizes defaults and checks required invariants.
func (c *Config) Validate() error {
	if c.Serial.Device == "" {
		c.Serial.Device = "/dev/ttyACM0"
	}
	if c.Serial.BaudRate <= 0 {
		c.Serial.BaudRate = 9600
	}
	if len(c.Serial.StartChannels) == 0 {
		c.Serial.StartChannels = []int{3}
	}
	if len(c.Serial.FinishChannels) == 0 {
		c.Serial.FinishChannels = []int{4}
	}
	if c.Serial.ReconnectIntervalSeconds <= 0 {
		c.Serial.ReconnectIntervalSeconds = 2
	}

	if c.Timing.RunnerTimeoutSeconds <= 0 {
		return fmt.Errorf("timing.runner_timeout_seconds must be > 0")
	}
	if c.Timing.PostRunHoldSeconds <= 0 {
		return fmt.Errorf("timing.post_run_hold_seconds must be > 0")
	}
	if c.Timing.CameraResetDelaySeconds < 0 {
		return fmt.Errorf("timing.camera_reset_delay_seconds must be >= 0")
	}
	if c.Timing.MinRunSeconds < 0 {
		return fmt.Errorf("timing.min_run_seconds must be >= 0")
	}
	if c.Timing.MaxConcurrentRunners <= 0 {
		c.Timing.MaxConcurrentRunners = 6
	}
	if c.Timing.RecentlyFinishedTTLSeconds <= 0 {
		c.Timing.RecentlyFinishedTTLSeconds = 5
	}

	c.Signage.BaseURL = strings.TrimRight(strings.TrimSpace(c.Signage.BaseURL), "/")
	if c.Signage.BaseURL == "" {
		c.Signage.BaseURL = "http://127.0.0.1:8080"
	}
	if c.Signage.LayoutIdle == "" {
		c.Signage.LayoutIdle = "L1_IDLE"
	}
	if c.Signage.LayoutTiming == "" {
		c.Signage.LayoutTiming = "L2_TIMING"
	}
	if c.Signage.TimeoutSeconds <= 0 {
		c.Signage.TimeoutSeconds = 2
	}

	c.ONVIF.Endpoint = strings.TrimSpace(c.ONVIF.Endpoint)
	if c.ONVIF.PresetStartToken == "" {
		c.ONVIF.PresetStartToken = "1"
	}
	if c.ONVIF.PresetPanoramaToken == "" {
		c.ONVIF.PresetPanoramaToken = "2"
	}
	if c.ONVIF.TimeoutSeconds <= 0 {
		c.ONVIF.TimeoutSeconds = 4
	}
	if c.ONVIF.RetryCount < 0 {
		c.ONVIF.RetryCount = 0
	}

	if c.Storage.DBPath == "" {
		c.Storage.DBPath = "./data/ski_timing.db"
	}
	if c.Web.ListenAddr == "" {
		c.Web.ListenAddr = ":8090"
	}

	if c.Logging.Level == "" {
		c.Logging.Level = "info"
	}
	if c.Logging.MaxSizeMB <= 0 {
		c.Logging.MaxSizeMB = 10
	}
	if c.Logging.MaxBackups < 1 {
		c.Logging.MaxBackups = 5
	}

	return nil
}

