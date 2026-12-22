package signage

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"ski-timing-daemon/internal/config"
)

// Client talks to the local slideshow.digital OpenAPI 3.0 REST API.
type Client struct {
	mu     sync.RWMutex
	cfg    config.SignageConfig
	http   *http.Client
	logger *slog.Logger
}

// Layout represents one screen layout returned by GET /ajax/layout/get.
type Layout struct {
	ID          int            `json:"id"`
	Name        string         `json:"name"`
	Rotation    map[string]int `json:"rotation,omitempty"`
	PowerOff    bool           `json:"powerOff"`
	Screensaver bool           `json:"screensaver"`
}

// DisplayInfo represents one display entry from GET /ajax/displayInfo.
type DisplayInfo struct {
	ID     string `json:"id"`
	Main   bool   `json:"main"`
	Name   string `json:"name"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

// DeviceInfo represents device details from GET /ajax/deviceInfo.
type DeviceInfo struct {
	DeviceID            string   `json:"deviceId,omitempty"`
	DeviceName          string   `json:"deviceName,omitempty"`
	AppName             string   `json:"appName,omitempty"`
	SoftwareVersion     string   `json:"softwareVersion,omitempty"`
	OperatingSystem     string   `json:"operatingSystem,omitempty"`
	HardwareModel       string   `json:"hardwareModel,omitempty"`
	IPAddressInternal   string   `json:"ipAddressInternal,omitempty"`
	CurrentScreenLayout string   `json:"currentScreenLayout,omitempty"`
	CurrentPlaylist     string   `json:"currentPlaylist,omitempty"`
	CurrentVolume       int      `json:"currentVolume,omitempty"`
	ScreenBrightness    *int     `json:"screenBrightness,omitempty"`
	ScreenPower         *bool    `json:"screenPower,omitempty"`
	Rooted              bool     `json:"rooted,omitempty"`
	CPUTemperature      *float64 `json:"cpuTemperature,omitempty"`
}

// HealthStatus aggregates ping, displayInfo, and deviceInfo for /admin.
type HealthStatus struct {
	DryRun      bool          `json:"dry_run"`
	Online      bool          `json:"online"`
	BaseURL     string        `json:"base_url"`
	Pong        string        `json:"pong,omitempty"`
	Displays    []DisplayInfo `json:"displays,omitempty"`
	Device      *DeviceInfo   `json:"device,omitempty"`
	Error       string        `json:"error,omitempty"`
	CheckedAtMs int64         `json:"checked_at_ms"`
}

type apiEnvelope struct {
	Success      bool            `json:"success"`
	Result       json.RawMessage `json:"result,omitempty"`
	ErrorCode    string          `json:"errorCode,omitempty"`
	ErrorMessage string          `json:"errorMessage,omitempty"`
}

// NewClient constructs a SlideShow REST API client with short timeouts.
func NewClient(cfg config.SignageConfig, logger *slog.Logger) *Client {
	if logger == nil {
		logger = slog.Default()
	}
	timeout := time.Duration(cfg.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	return &Client{
		cfg:    cfg,
		logger: logger.With("component", "signage"),
		http: &http.Client{
			Timeout: timeout,
		},
	}
}

// UpdateConfig hot-reloads SlideShow URL, credentials, layout names, timeouts, and dry-run mode.
func (c *Client) UpdateConfig(cfg config.SignageConfig) {
	timeout := time.Duration(cfg.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cfg = cfg
	c.http = &http.Client{Timeout: timeout}
}

func (c *Client) snapshotCfg() (config.SignageConfig, *http.Client) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.cfg, c.http
}

// SetTimingLayout activates the split-screen timing layout (L2_TIMING) via PUT /ajax/layout/set.
// Retries once automatically on transient failure.
func (c *Client) SetTimingLayout(ctx context.Context) error {
	cfg, _ := c.snapshotCfg()
	if cfg.DryRun {
		c.logger.Info("[DRY-RUN] signage SetTimingLayout", "layout", cfg.LayoutTiming)
		return nil
	}
	return c.withRetry(ctx, "SetTimingLayout", func(attemptCtx context.Context) error {
		cur, _ := c.snapshotCfg()
		return c.setLayout(attemptCtx, cur.LayoutTiming, cur.LayoutTimingLengthSeconds)
	})
}

// SetIdleLayout returns the display to its idle layout:
// PUT /ajax/layout/clear when use_layout_clear_for_idle=true, else PUT /ajax/layout/set to layout_idle.
// Retries once automatically on transient failure.
func (c *Client) SetIdleLayout(ctx context.Context) error {
	cfg, _ := c.snapshotCfg()
	if cfg.DryRun {
		c.logger.Info("[DRY-RUN] signage SetIdleLayout",
			"use_clear", cfg.UseLayoutClearForIdle,
			"layout_idle", cfg.LayoutIdle,
		)
		return nil
	}
	return c.withRetry(ctx, "SetIdleLayout", func(attemptCtx context.Context) error {
		cur, _ := c.snapshotCfg()
		if cur.UseLayoutClearForIdle {
			_, err := c.doJSON(attemptCtx, http.MethodPut, "/ajax/layout/clear", nil)
			return err
		}
		return c.setLayout(attemptCtx, cur.LayoutIdle, 0)
	})
}

func (c *Client) setLayout(ctx context.Context, layoutRef string, lengthSeconds int) error {
	q := url.Values{}
	trimmed := strings.TrimSpace(layoutRef)
	if id, err := strconv.Atoi(trimmed); err == nil && id > 0 {
		q.Set("layoutId", strconv.Itoa(id))
	} else {
		q.Set("layoutName", trimmed)
	}
	if lengthSeconds > 0 {
		q.Set("length", strconv.Itoa(lengthSeconds))
	}
	_, err := c.doJSON(ctx, http.MethodPut, "/ajax/layout/set", q)
	return err
}

// Ping checks GET /ajax/ping.
func (c *Client) Ping(ctx context.Context) (string, error) {
	cfg, _ := c.snapshotCfg()
	if cfg.DryRun {
		return "pong (dry-run)", nil
	}
	env, err := c.doJSON(ctx, http.MethodGet, "/ajax/ping", nil)
	if err != nil {
		return "", err
	}
	var res struct {
		Pong string `json:"pong"`
	}
	if len(env.Result) > 0 {
		_ = json.Unmarshal(env.Result, &res)
	}
	if res.Pong == "" {
		res.Pong = "pong"
	}
	return res.Pong, nil
}

// DisplayInfo queries GET /ajax/displayInfo.
func (c *Client) DisplayInfo(ctx context.Context) ([]DisplayInfo, error) {
	cfg, _ := c.snapshotCfg()
	if cfg.DryRun {
		return []DisplayInfo{
			{ID: "0", Main: true, Name: "Simulated RK3588 Display", Width: 1920, Height: 1080},
		}, nil
	}
	env, err := c.doJSON(ctx, http.MethodGet, "/ajax/displayInfo", nil)
	if err != nil {
		return nil, err
	}
	var res struct {
		Displays []DisplayInfo `json:"displays"`
	}
	if len(env.Result) > 0 {
		if err := json.Unmarshal(env.Result, &res); err != nil {
			return nil, fmt.Errorf("decode displayInfo: %w", err)
		}
	}
	return res.Displays, nil
}

// DeviceInfo queries GET /ajax/deviceInfo, handling both raw Android JSON and wrapped Windows JSON.
func (c *Client) DeviceInfo(ctx context.Context) (*DeviceInfo, error) {
	cfg, _ := c.snapshotCfg()
	if cfg.DryRun {
		b := 80
		p := true
		temp := 44.2
		return &DeviceInfo{
			DeviceName:          "Simulated Display",
			SoftwareVersion:     "4.13.0-dryrun",
			HardwareModel:       "rk3588",
			CurrentScreenLayout: cfg.LayoutIdle,
			ScreenBrightness:    &b,
			ScreenPower:         &p,
			Rooted:              true,
			CPUTemperature:      &temp,
		}, nil
	}
	body, err := c.doRaw(ctx, http.MethodGet, "/ajax/deviceInfo", nil)
	if err != nil {
		return nil, err
	}

	// Check if wrapped in {"success": true, "result": {...}} (Windows) or unwrapped (Android).
	var probe struct {
		Success *bool           `json:"success"`
		Result  json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(body, &probe); err == nil && probe.Success != nil && len(probe.Result) > 0 {
		var info DeviceInfo
		if err := json.Unmarshal(probe.Result, &info); err != nil {
			return nil, fmt.Errorf("decode wrapped deviceInfo: %w", err)
		}
		return &info, nil
	}

	var info DeviceInfo
	if err := json.Unmarshal(body, &info); err != nil {
		return nil, fmt.Errorf("decode deviceInfo: %w", err)
	}
	return &info, nil
}

// Health queries ping, displayInfo, and deviceInfo into a single status struct for /admin.
func (c *Client) Health(ctx context.Context) HealthStatus {
	cfg, _ := c.snapshotCfg()
	st := HealthStatus{
		DryRun:      cfg.DryRun,
		BaseURL:     cfg.BaseURL,
		CheckedAtMs: time.Now().UnixMilli(),
	}

	pong, err := c.Ping(ctx)
	if err != nil {
		st.Online = false
		st.Error = err.Error()
		return st
	}
	st.Online = true
	st.Pong = pong

	if displays, err := c.DisplayInfo(ctx); err == nil {
		st.Displays = displays
	}
	if dev, err := c.DeviceInfo(ctx); err == nil {
		st.Device = dev
	}
	return st
}

// GetLayouts queries GET /ajax/layout/get.
func (c *Client) GetLayouts(ctx context.Context) ([]Layout, error) {
	cfg, _ := c.snapshotCfg()
	if cfg.DryRun {
		return []Layout{
			{ID: 1, Name: cfg.LayoutIdle, Rotation: map[string]int{"": 0}},
			{ID: 2, Name: cfg.LayoutTiming, Rotation: map[string]int{"": 0}},
		}, nil
	}
	env, err := c.doJSON(ctx, http.MethodGet, "/ajax/layout/get", nil)
	if err != nil {
		return nil, err
	}
	var res struct {
		Layouts []Layout `json:"layouts"`
	}
	if len(env.Result) > 0 {
		if err := json.Unmarshal(env.Result, &res); err != nil {
			return nil, fmt.Errorf("decode layouts: %w", err)
		}
	}
	return res.Layouts, nil
}

// Screenshot fetches GET /ajax/screenshot and decodes the Base64 image payload.
func (c *Client) Screenshot(ctx context.Context, compressed bool, displayID string) ([]byte, string, error) {
	cfg, _ := c.snapshotCfg()
	if cfg.DryRun {
		// Return a tiny valid SVG placeholder in dry-run mode.
		svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="640" height="360" viewBox="0 0 640 360"><rect width="640" height="360" fill="#0f172a"/><rect x="16" y="16" width="430" height="328" rx="8" fill="#1e293b" stroke="#334155"/><text x="231" y="185" fill="#94a3b8" font-family="sans-serif" font-size="20" text-anchor="middle">RTSP Stream (DRY-RUN)</text><rect x="462" y="16" width="162" height="328" rx="8" fill="#0b1120" stroke="#38bdf8"/><text x="543" y="185" fill="#38bdf8" font-family="sans-serif" font-size="16" text-anchor="middle">Timing Panel</text></svg>`)
		return svg, "image/svg+xml", nil
	}

	q := url.Values{}
	q.Set("compressed", strconv.FormatBool(compressed))
	if strings.TrimSpace(displayID) != "" {
		q.Set("displayId", strings.TrimSpace(displayID))
	}

	// Screenshots can take slightly longer than simple control calls; allow up to 6s.
	reqCtx := ctx
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		reqCtx, cancel = context.WithTimeout(ctx, 6*time.Second)
		defer cancel()
	}

	env, err := c.doJSONWithClient(reqCtx, &http.Client{Timeout: 6 * time.Second}, http.MethodGet, "/ajax/screenshot", q)
	if err != nil {
		return nil, "", err
	}
	var res struct {
		Data string `json:"data"`
	}
	if err := json.Unmarshal(env.Result, &res); err != nil {
		return nil, "", fmt.Errorf("decode screenshot payload: %w", err)
	}
	rawB64 := strings.TrimSpace(res.Data)
	if idx := strings.Index(rawB64, ","); idx >= 0 && strings.HasPrefix(rawB64, "data:") {
		rawB64 = rawB64[idx+1:]
	}
	imgBytes, err := base64.StdEncoding.DecodeString(rawB64)
	if err != nil {
		return nil, "", fmt.Errorf("base64 decode screenshot: %w", err)
	}
	contentType := http.DetectContentType(imgBytes)
	return imgBytes, contentType, nil
}

// Reload triggers PUT /ajax/reload (app restart on device).
func (c *Client) Reload(ctx context.Context) error {
	cfg, _ := c.snapshotCfg()
	if cfg.DryRun {
		c.logger.Info("[DRY-RUN] signage Reload")
		return nil
	}
	_, err := c.doJSON(ctx, http.MethodPut, "/ajax/reload", nil)
	return err
}

// Reboot triggers PUT /ajax/reboot (full device reboot on rooted Android).
func (c *Client) Reboot(ctx context.Context) error {
	cfg, _ := c.snapshotCfg()
	if cfg.DryRun {
		c.logger.Info("[DRY-RUN] signage Reboot")
		return nil
	}
	_, err := c.doJSON(ctx, http.MethodPut, "/ajax/reboot", nil)
	return err
}

// SetBrightness calls PUT /ajax/screen/brightness?value=<0..100>.
func (c *Client) SetBrightness(ctx context.Context, percent int) error {
	if percent < 0 {
		percent = 0
	}
	if percent > 100 {
		percent = 100
	}
	cfg, _ := c.snapshotCfg()
	if cfg.DryRun {
		c.logger.Info("[DRY-RUN] signage SetBrightness", "value", percent)
		return nil
	}
	q := url.Values{}
	q.Set("value", strconv.Itoa(percent))
	_, err := c.doJSON(ctx, http.MethodPut, "/ajax/screen/brightness", q)
	return err
}

// SetScreenPower calls PUT /ajax/screen/power?value=true|false.
func (c *Client) SetScreenPower(ctx context.Context, on bool) error {
	cfg, _ := c.snapshotCfg()
	if cfg.DryRun {
		c.logger.Info("[DRY-RUN] signage SetScreenPower", "value", on)
		return nil
	}
	q := url.Values{}
	q.Set("value", strconv.FormatBool(on))
	_, err := c.doJSON(ctx, http.MethodPut, "/ajax/screen/power", q)
	return err
}

// Beep calls PUT /ajax/beep.
func (c *Client) Beep(ctx context.Context) error {
	cfg, _ := c.snapshotCfg()
	if cfg.DryRun {
		c.logger.Info("[DRY-RUN] signage Beep")
		return nil
	}
	_, err := c.doJSON(ctx, http.MethodPut, "/ajax/beep", nil)
	return err
}

func (c *Client) withRetry(ctx context.Context, op string, fn func(context.Context) error) error {
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			c.logger.Warn("retrying signage request", "op", op, "attempt", attempt+1, "prev_error", lastErr)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(150 * time.Millisecond):
			}
		}
		if err := fn(ctx); err != nil {
			lastErr = err
			continue
		}
		return nil
	}
	return lastErr
}

func (c *Client) doJSON(ctx context.Context, method, path string, query url.Values) (*apiEnvelope, error) {
	_, hc := c.snapshotCfg()
	return c.doJSONWithClient(ctx, hc, method, path, query)
}

func (c *Client) doJSONWithClient(ctx context.Context, hc *http.Client, method, path string, query url.Values) (*apiEnvelope, error) {
	body, err := c.doRawWithClient(ctx, hc, method, path, query)
	if err != nil {
		return nil, err
	}
	var env apiEnvelope
	if len(body) == 0 {
		env.Success = true
		return &env, nil
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, fmt.Errorf("parse signage response %s %s: %w", method, path, err)
	}
	if !env.Success {
		return nil, fmt.Errorf("signage API error (%s): %s", env.ErrorCode, env.ErrorMessage)
	}
	return &env, nil
}

func (c *Client) doRaw(ctx context.Context, method, path string, query url.Values) ([]byte, error) {
	_, hc := c.snapshotCfg()
	return c.doRawWithClient(ctx, hc, method, path, query)
}

func (c *Client) doRawWithClient(ctx context.Context, hc *http.Client, method, path string, query url.Values) ([]byte, error) {
	cfg, _ := c.snapshotCfg()
	fullURL := cfg.BaseURL + path
	if len(query) > 0 {
		fullURL += "?" + query.Encode()
	}

	req, err := http.NewRequestWithContext(ctx, method, fullURL, nil)
	if err != nil {
		return nil, fmt.Errorf("build request %s %s: %w", method, path, err)
	}
	if cfg.Username != "" {
		req.SetBasicAuth(cfg.Username, cfg.Password)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("signage %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 8*1024*1024))
	if err != nil {
		return nil, fmt.Errorf("read signage response %s %s: %w", method, path, err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var apiErr apiEnvelope
		if json.Unmarshal(body, &apiErr) == nil && apiErr.ErrorMessage != "" {
			return nil, fmt.Errorf("signage %s %s HTTP %d (%s): %s", method, path, resp.StatusCode, apiErr.ErrorCode, apiErr.ErrorMessage)
		}
		return nil, fmt.Errorf("signage %s %s HTTP %d: %s", method, path, resp.StatusCode, strings.TrimSpace(string(body)))
	}

	return body, nil
}

