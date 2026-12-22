package config

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
)

// CurrentConfigVersion tracks config schema revisions for automatic migration.
const CurrentConfigVersion = 3

// Config holds the complete runtime configuration for ski-timing-daemon.
type Config struct {
	ConfigVersion int           `json:"config_version"`
	Serial        SerialConfig  `json:"serial"`
	Timing        TimingConfig  `json:"timing"`
	Signage       SignageConfig `json:"signage"`
	ONVIF         ONVIFConfig   `json:"onvif"`
	Overlay       OverlayConfig `json:"overlay"`
	Updater       UpdaterConfig `json:"updater"`
	Storage       StorageConfig `json:"storage"`
	Web           WebConfig     `json:"web"`
	Logging       LoggingConfig `json:"logging"`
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

// OverlayConfig configures the visual appearance and live transparency of /overlay/timing.
type OverlayConfig struct {
	CardAlpha          float64 `json:"card_alpha"`
	BorderAlpha        float64 `json:"border_alpha"`
	TextShadowStrength float64 `json:"text_shadow_strength"`
}

// UpdaterConfig configures 1-click self-updates from GitHub Releases.
type UpdaterConfig struct {
	GitHubRepo  string `json:"github_repo"`
	ReleaseTag  string `json:"release_tag"`
	AssetName   string `json:"asset_name"`
	GitHubToken string `json:"github_token"`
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

// DefaultConfig returns a Config pre-populated with safe production defaults.
func DefaultConfig() Config {
	return Config{
		ConfigVersion: CurrentConfigVersion,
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
			CameraResetDelaySeconds:    7,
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
		Overlay: OverlayConfig{
			CardAlpha:          0.58,
			BorderAlpha:        0.45,
			TextShadowStrength: 0.85,
		},
		Updater: UpdaterConfig{
			GitHubRepo:  "emil-sys/skitimer2",
			ReleaseTag:  "latest",
			AssetName:   "ski-timing-daemon-linux-arm64",
			GitHubToken: "",
		},
		Storage: StorageConfig{
			DBPath: "./data/ski_timing.db",
		},
		Web: WebConfig{
			ListenAddr: ":8090",
		},
		Logging: LoggingConfig{
			Level:      "info",
			FilePath:   "./data/ski-timing.log",
			MaxSizeMB:  5,
			MaxBackups: 2,
		},
	}
}

// Default is an alias for DefaultConfig kept for backwards compatibility.
func Default() Config {
	return DefaultConfig()
}

// Load reads JSON configuration from path, auto-migrating missing new fields onto disk.
func Load(path string) (Config, error) {
	cfg, _, err := LoadAndMigrate(path)
	return cfg, err
}

// LoadAndMigrate loads path over DefaultConfig(), validates it, and if the file was missing
// any fields from newer releases (or had an older config_version), backs up path to path+".bak"
// and writes the merged config atomically back to disk.
// Returns the loaded Config and the sorted list of newly added field paths.
func LoadAndMigrate(path string) (Config, []string, error) {
	cfg := DefaultConfig()

	data, err := os.ReadFile(path)
	if err != nil {
		return cfg, nil, fmt.Errorf("read config %q: %w", path, err)
	}

	var rawMap map[string]any
	if err := json.Unmarshal(data, &rawMap); err != nil {
		return cfg, nil, fmt.Errorf("parse config %q: %w", path, err)
	}

	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, nil, fmt.Errorf("parse config %q: %w", path, err)
	}

	oldVersion := cfg.ConfigVersion
	if cfg.ConfigVersion < CurrentConfigVersion {
		cfg.ConfigVersion = CurrentConfigVersion
	}

	if err := cfg.Validate(); err != nil {
		return cfg, nil, fmt.Errorf("validate config %q: %w", path, err)
	}

	mergedBytes, err := json.Marshal(cfg)
	if err != nil {
		return cfg, nil, fmt.Errorf("marshal merged config: %w", err)
	}
	var mergedMap map[string]any
	if err := json.Unmarshal(mergedBytes, &mergedMap); err != nil {
		return cfg, nil, fmt.Errorf("decode merged config map: %w", err)
	}

	addedFields := findMissingKeys("", mergedMap, rawMap)
	sort.Strings(addedFields)

	if len(addedFields) > 0 || oldVersion < CurrentConfigVersion {
		if err := SaveAtomic(path, cfg); err != nil {
			return cfg, addedFields, fmt.Errorf("auto-migrate config %q: %w", path, err)
		}
	}

	return cfg, addedFields, nil
}

// SaveAtomic validates cfg, creates a backup at path+".bak" if path already exists,
// writes to path+".tmp" in the same directory with fsync, and atomically renames it to path.
func SaveAtomic(path string, cfg Config) error {
	if cfg.ConfigVersion < CurrentConfigVersion {
		cfg.ConfigVersion = CurrentConfigVersion
	}
	if err := cfg.Validate(); err != nil {
		return err
	}

	encoded, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}
	encoded = append(encoded, '\n')

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create config directory %q: %w", dir, err)
	}

	// Create backup of existing file before replacing.
	if existing, err := os.ReadFile(path); err == nil {
		bakPath := path + ".bak"
		if err := writeFileSync(bakPath, existing, 0o644); err != nil {
			return fmt.Errorf("write backup %q: %w", bakPath, err)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("read existing config %q for backup: %w", path, err)
	}

	tmpPath := filepath.Join(dir, filepath.Base(path)+".tmp")
	if err := writeFileSync(tmpPath, encoded, 0o644); err != nil {
		return fmt.Errorf("write temp config %q: %w", tmpPath, err)
	}

	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("atomic rename %q -> %q: %w", tmpPath, path, err)
	}

	return nil
}

func writeFileSync(path string, data []byte, perm os.FileMode) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// Validate normalizes string whitespace and strictly validates all configuration parameters.
func (c *Config) Validate() error {
	c.Serial.Device = strings.TrimSpace(c.Serial.Device)
	if c.Serial.Device == "" {
		c.Serial.Device = "/dev/ttyACM0"
	}
	if !isSupportedBaud(c.Serial.BaudRate) {
		return fmt.Errorf("serial.baud_rate %d is not supported (allowed: 1200, 2400, 4800, 9600, 19200, 38400, 57600, 115200)", c.Serial.BaudRate)
	}
	if len(c.Serial.StartChannels) == 0 {
		return fmt.Errorf("serial.start_channels must contain at least one channel")
	}
	if len(c.Serial.FinishChannels) == 0 {
		return fmt.Errorf("serial.finish_channels must contain at least one channel")
	}
	if c.Serial.ReconnectIntervalSeconds <= 0 {
		return fmt.Errorf("serial.reconnect_interval_seconds must be > 0")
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
	if c.Timing.MaxConcurrentRunners < 1 || c.Timing.MaxConcurrentRunners > 99 {
		return fmt.Errorf("timing.max_concurrent_runners must be between 1 and 99")
	}
	if c.Timing.RecentlyFinishedTTLSeconds <= 0 {
		return fmt.Errorf("timing.recently_finished_ttl_seconds must be > 0")
	}

	c.Signage.BaseURL = strings.TrimRight(strings.TrimSpace(c.Signage.BaseURL), "/")
	if c.Signage.BaseURL == "" {
		return fmt.Errorf("signage.base_url must not be empty")
	}
	c.Signage.LayoutIdle = strings.TrimSpace(c.Signage.LayoutIdle)
	if c.Signage.LayoutIdle == "" {
		c.Signage.LayoutIdle = "L1_IDLE"
	}
	c.Signage.LayoutTiming = strings.TrimSpace(c.Signage.LayoutTiming)
	if c.Signage.LayoutTiming == "" {
		c.Signage.LayoutTiming = "L2_TIMING"
	}
	if c.Signage.LayoutTimingLengthSeconds < 0 {
		return fmt.Errorf("signage.layout_timing_length_seconds must be >= 0")
	}
	if c.Signage.TimeoutSeconds <= 0 {
		return fmt.Errorf("signage.timeout_seconds must be > 0")
	}

	c.ONVIF.Endpoint = strings.TrimSpace(c.ONVIF.Endpoint)
	c.ONVIF.PresetStartToken = strings.TrimSpace(c.ONVIF.PresetStartToken)
	if c.ONVIF.PresetStartToken == "" {
		c.ONVIF.PresetStartToken = "1"
	}
	c.ONVIF.PresetPanoramaToken = strings.TrimSpace(c.ONVIF.PresetPanoramaToken)
	if c.ONVIF.PresetPanoramaToken == "" {
		c.ONVIF.PresetPanoramaToken = "2"
	}
	if c.ONVIF.TimeoutSeconds <= 0 {
		return fmt.Errorf("onvif.timeout_seconds must be > 0")
	}
	if c.ONVIF.RetryCount < 0 {
		return fmt.Errorf("onvif.retry_count must be >= 0")
	}

	if c.Overlay.CardAlpha < 0.0 || c.Overlay.CardAlpha > 1.0 {
		return fmt.Errorf("overlay.card_alpha must be between 0.0 and 1.0 (got %v)", c.Overlay.CardAlpha)
	}
	if c.Overlay.BorderAlpha < 0.0 || c.Overlay.BorderAlpha > 1.0 {
		return fmt.Errorf("overlay.border_alpha must be between 0.0 and 1.0 (got %v)", c.Overlay.BorderAlpha)
	}
	if c.Overlay.TextShadowStrength < 0.0 || c.Overlay.TextShadowStrength > 1.0 {
		return fmt.Errorf("overlay.text_shadow_strength must be between 0.0 and 1.0 (got %v)", c.Overlay.TextShadowStrength)
	}

	c.Updater.GitHubRepo = strings.TrimSpace(c.Updater.GitHubRepo)
	c.Updater.ReleaseTag = strings.TrimSpace(c.Updater.ReleaseTag)
	if c.Updater.ReleaseTag == "" {
		c.Updater.ReleaseTag = "latest"
	}
	c.Updater.AssetName = strings.TrimSpace(c.Updater.AssetName)
	if c.Updater.AssetName == "" {
		c.Updater.AssetName = "ski-timing-daemon-linux-arm64"
	}

	c.Storage.DBPath = strings.TrimSpace(c.Storage.DBPath)
	if c.Storage.DBPath == "" {
		return fmt.Errorf("storage.db_path must not be empty")
	}

	c.Web.ListenAddr = strings.TrimSpace(c.Web.ListenAddr)
	if err := validateListenAddr(c.Web.ListenAddr); err != nil {
		return fmt.Errorf("web.listen_addr %q: %w", c.Web.ListenAddr, err)
	}

	c.Logging.Level = strings.ToLower(strings.TrimSpace(c.Logging.Level))
	if c.Logging.Level == "" {
		c.Logging.Level = "info"
	}
	if c.Logging.MaxSizeMB <= 0 {
		return fmt.Errorf("logging.max_size_mb must be > 0")
	}
	if c.Logging.MaxBackups < 1 {
		return fmt.Errorf("logging.max_backups must be >= 1")
	}

	return nil
}

// RequiresRestart compares oldCfg and newCfg and returns whether a daemon restart
// is required to apply changes that cannot be hot-reloaded at runtime.
func RequiresRestart(oldCfg, newCfg Config) (bool, []string) {
	var reasons []string

	if oldCfg.Web.ListenAddr != newCfg.Web.ListenAddr {
		reasons = append(reasons, "web.listen_addr")
	}
	if oldCfg.Storage.DBPath != newCfg.Storage.DBPath {
		reasons = append(reasons, "storage.db_path")
	}
	if !reflect.DeepEqual(oldCfg.Logging, newCfg.Logging) {
		reasons = append(reasons, "logging")
	}
	if oldCfg.Serial.Enabled != newCfg.Serial.Enabled ||
		oldCfg.Serial.Device != newCfg.Serial.Device ||
		oldCfg.Serial.BaudRate != newCfg.Serial.BaudRate ||
		oldCfg.Serial.SetDTR != newCfg.Serial.SetDTR ||
		oldCfg.Serial.SetRTS != newCfg.Serial.SetRTS ||
		oldCfg.Serial.ReconnectIntervalSeconds != newCfg.Serial.ReconnectIntervalSeconds {
		reasons = append(reasons, "serial_port")
	}

	return len(reasons) > 0, reasons
}

func isSupportedBaud(baud int) bool {
	switch baud {
	case 1200, 2400, 4800, 9600, 19200, 38400, 57600, 115200:
		return true
	default:
		return false
	}
}

func validateListenAddr(addr string) error {
	if addr == "" {
		return fmt.Errorf("must not be empty")
	}
	_, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid host:port format: %w", err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return fmt.Errorf("port must be between 1 and 65535")
	}
	return nil
}

func findMissingKeys(prefix string, expected, actual map[string]any) []string {
	var missing []string
	for k, expVal := range expected {
		fullKey := k
		if prefix != "" {
			fullKey = prefix + "." + k
		}
		actVal, exists := actual[k]
		if !exists {
			missing = append(missing, fullKey)
			continue
		}
		expSub, expIsMap := expVal.(map[string]any)
		actSub, actIsMap := actVal.(map[string]any)
		if expIsMap && actIsMap {
			missing = append(missing, findMissingKeys(fullKey, expSub, actSub)...)
		} else if expIsMap && !actIsMap {
			missing = append(missing, fullKey)
		}
	}
	return missing
}
