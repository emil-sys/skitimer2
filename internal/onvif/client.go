package onvif

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"ski-timing-daemon/internal/config"
)

// Preset describes a PTZ preset returned by ONVIF GetPresets.
type Preset struct {
	Token string `json:"token"`
	Name  string `json:"name"`
}

// Profile describes an ONVIF media profile returned by GetProfiles.
type Profile struct {
	Token  string `json:"token"`
	Name   string `json:"name"`
	HasPTZ bool   `json:"has_ptz"`
}

// ClockStatus exposes the ONVIF camera time synchronization state to /admin.
type ClockStatus struct {
	Synced        bool   `json:"synced"`
	ClockOffsetMs int64  `json:"clock_offset_ms"`
	SyncedAt      string `json:"synced_at,omitempty"`
	LastError     string `json:"last_error,omitempty"`
	DryRun        bool   `json:"dry_run"`
}

// Client is a pure-Go ONVIF SOAP 1.2 PTZ client with WS-Security UsernameToken digest auth.
type Client struct {
	cfg    config.ONVIFConfig
	http   *http.Client
	logger *slog.Logger

	mu            sync.Mutex
	mediaURL      string
	ptzURL        string
	profileToken  string
	clockOffset   time.Duration
	clockSynced   bool
	clockSyncedAt time.Time
	lastClockErr  string
}

// NewClient creates a new ONVIF PTZ client.
func NewClient(cfg config.ONVIFConfig, logger *slog.Logger) *Client {
	if logger == nil {
		logger = slog.Default()
	}
	timeout := time.Duration(cfg.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 4 * time.Second
	}
	return &Client{
		cfg:          cfg,
		logger:       logger.With("component", "onvif"),
		profileToken: strings.TrimSpace(cfg.ProfileToken),
		http: &http.Client{
			Timeout: timeout,
		},
	}
}

// UpdateConfig hot-reloads ONVIF endpoint, credentials, presets, timeouts, and dry-run mode.
func (c *Client) UpdateConfig(cfg config.ONVIFConfig) {
	c.mu.Lock()
	defer c.mu.Unlock()
	endpointChanged := c.cfg.Endpoint != cfg.Endpoint ||
		c.cfg.Username != cfg.Username ||
		c.cfg.Password != cfg.Password ||
		strings.TrimSpace(c.cfg.ProfileToken) != strings.TrimSpace(cfg.ProfileToken)
	c.cfg = cfg
	timeout := time.Duration(cfg.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 4 * time.Second
	}
	c.http = &http.Client{Timeout: timeout}
	if endpointChanged {
		c.mediaURL = ""
		c.ptzURL = ""
		c.profileToken = strings.TrimSpace(cfg.ProfileToken)
		c.clockSynced = false
	}
}

// Status returns the current ONVIF clock synchronization status for /admin.
func (c *Client) Status() ClockStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := ClockStatus{
		Synced:        c.clockSynced,
		ClockOffsetMs: c.clockOffset.Milliseconds(),
		LastError:     c.lastClockErr,
		DryRun:        c.cfg.DryRun,
	}
	if !c.clockSyncedAt.IsZero() {
		st.SyncedAt = c.clockSyncedAt.Format(time.RFC3339)
	}
	return st
}

// SyncClock performs an unauthenticated ONVIF GetSystemDateAndTime call against the
// device service, extracts UTCDateTime, and stores clockOffset = cameraUTC - localUTC.
func (c *Client) SyncClock(ctx context.Context) (time.Duration, error) {
	cfg, _ := c.getConfig()
	if cfg.DryRun {
		c.mu.Lock()
		c.clockOffset = 0
		c.clockSynced = true
		c.clockSyncedAt = time.Now()
		c.lastClockErr = ""
		c.mu.Unlock()
		return 0, nil
	}
	if cfg.Endpoint == "" {
		return 0, fmt.Errorf("onvif: endpoint is not configured")
	}

	body := `<tds:GetSystemDateAndTime xmlns:tds="http://www.onvif.org/ver10/device/wsdl"/>`
	raw, _, err := c.doSOAPRaw(ctx, cfg.Endpoint, "http://www.onvif.org/ver10/device/wsdl/GetSystemDateAndTime", body, false)
	if err != nil {
		c.mu.Lock()
		c.lastClockErr = err.Error()
		c.mu.Unlock()
		return 0, fmt.Errorf("onvif GetSystemDateAndTime: %w", err)
	}

	var resp struct {
		Body struct {
			GetSystemDateAndTimeResponse struct {
				SystemDateAndTime struct {
					UTCDateTime *struct {
						Time struct {
							Hour   int `xml:"Hour"`
							Minute int `xml:"Minute"`
							Second int `xml:"Second"`
						} `xml:"Time"`
						Date struct {
							Year  int `xml:"Year"`
							Month int `xml:"Month"`
							Day   int `xml:"Day"`
						} `xml:"Date"`
					} `xml:"UTCDateTime"`
				} `xml:"SystemDateAndTime"`
			} `xml:"GetSystemDateAndTimeResponse"`
		} `xml:"Body"`
	}
	if err := xml.Unmarshal(raw, &resp); err != nil {
		c.mu.Lock()
		c.lastClockErr = err.Error()
		c.mu.Unlock()
		return 0, fmt.Errorf("decode ONVIF GetSystemDateAndTime: %w", err)
	}

	utc := resp.Body.GetSystemDateAndTimeResponse.SystemDateAndTime.UTCDateTime
	if utc == nil || utc.Date.Year <= 0 || utc.Date.Month < 1 || utc.Date.Month > 12 || utc.Date.Day < 1 || utc.Date.Day > 31 {
		err := fmt.Errorf("onvif GetSystemDateAndTime returned missing or invalid UTCDateTime")
		c.mu.Lock()
		c.lastClockErr = err.Error()
		c.mu.Unlock()
		return 0, err
	}

	cameraUTC := time.Date(
		utc.Date.Year,
		time.Month(utc.Date.Month),
		utc.Date.Day,
		utc.Time.Hour,
		utc.Time.Minute,
		utc.Time.Second,
		0,
		time.UTC,
	)
	offset := cameraUTC.Sub(time.Now().UTC())

	c.mu.Lock()
	c.clockOffset = offset
	c.clockSynced = true
	c.clockSyncedAt = time.Now()
	c.lastClockErr = ""
	c.mu.Unlock()

	c.logger.Info("ONVIF camera clock synchronized",
		"camera_utc", cameraUTC.Format(time.RFC3339),
		"clock_offset_ms", offset.Milliseconds(),
	)
	return offset, nil
}

func (c *Client) getConfig() (config.ONVIFConfig, *http.Client) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cfg, c.http
}

// PresetStartToken returns the configured start/autotracking preset token (default "1").
func (c *Client) PresetStartToken() string {
	cfg, _ := c.getConfig()
	return cfg.PresetStartToken
}

// PresetPanoramaToken returns the configured multi-skier panorama preset token (default "2").
func (c *Client) PresetPanoramaToken() string {
	cfg, _ := c.getConfig()
	return cfg.PresetPanoramaToken
}

// GotoStartPreset moves the camera back to preset_start_token (default "1").
func (c *Client) GotoStartPreset(ctx context.Context) error {
	return c.GotoPreset(ctx, c.PresetStartToken())
}

// GotoPanoramaPreset moves the camera immediately to preset_panorama_token (default "2").
func (c *Client) GotoPanoramaPreset(ctx context.Context) error {
	return c.GotoPreset(ctx, c.PresetPanoramaToken())
}

// GotoPreset sends an ONVIF PTZ GotoPreset SOAP 1.2 request with retry support.
func (c *Client) GotoPreset(ctx context.Context, presetToken string) error {
	presetToken = strings.TrimSpace(presetToken)
	if presetToken == "" {
		return fmt.Errorf("onvif: preset token must not be empty")
	}

	cfg, _ := c.getConfig()
	if cfg.DryRun {
		c.logger.Info("[DRY-RUN] ONVIF GotoPreset", "preset_token", presetToken)
		return nil
	}

	if cfg.Endpoint == "" {
		return fmt.Errorf("onvif: endpoint is not configured")
	}

	attempts := 1 + cfg.RetryCount
	if attempts < 1 {
		attempts = 1
	}

	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		if attempt > 1 {
			c.logger.Warn("retrying ONVIF GotoPreset",
				"preset_token", presetToken,
				"attempt", attempt,
				"prev_error", lastErr,
			)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(250 * time.Millisecond):
			}
		}

		ptzURL, profileToken, err := c.ensurePTZReady(ctx)
		if err != nil {
			lastErr = err
			c.resetDiscoveryCache()
			continue
		}

		body := fmt.Sprintf(
			`<tptz:GotoPreset xmlns:tptz="http://www.onvif.org/ver20/ptz/wsdl">`+
				`<tptz:ProfileToken>%s</tptz:ProfileToken>`+
				`<tptz:PresetToken>%s</tptz:PresetToken>`+
				`</tptz:GotoPreset>`,
			xmlEscape(profileToken),
			xmlEscape(presetToken),
		)

		_, err = c.callSOAP(ctx, ptzURL, "http://www.onvif.org/ver20/ptz/wsdl/GotoPreset", body)
		if err != nil {
			lastErr = err
			c.resetDiscoveryCache()
			continue
		}

		c.logger.Info("ONVIF GotoPreset succeeded",
			"preset_token", presetToken,
			"profile_token", profileToken,
			"ptz_url", ptzURL,
		)
		return nil
	}

	return fmt.Errorf("onvif GotoPreset(%s) failed after %d attempts: %w", presetToken, attempts, lastErr)
}

// GetProfiles queries the ONVIF Media service for available media profiles.
func (c *Client) GetProfiles(ctx context.Context) ([]Profile, error) {
	cfg, _ := c.getConfig()
	if cfg.DryRun {
		return []Profile{
			{Token: "Profile_1", Name: "MainStream (dry-run)", HasPTZ: true},
		}, nil
	}

	mediaURL, _, err := c.discoverServices(ctx)
	if err != nil {
		return nil, err
	}

	body := `<trt:GetProfiles xmlns:trt="http://www.onvif.org/ver10/media/wsdl"/>`
	raw, err := c.callSOAP(ctx, mediaURL, "http://www.onvif.org/ver10/media/wsdl/GetProfiles", body)
	if err != nil {
		return nil, fmt.Errorf("onvif GetProfiles: %w", err)
	}

	var resp struct {
		Body struct {
			GetProfilesResponse struct {
				Profiles []struct {
					Token            string    `xml:"token,attr"`
					Name             string    `xml:"Name"`
					PTZConfiguration *struct{} `xml:"PTZConfiguration"`
				} `xml:"Profiles"`
			} `xml:"GetProfilesResponse"`
		} `xml:"Body"`
	}

	if err := xml.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("decode ONVIF GetProfiles: %w", err)
	}

	profiles := make([]Profile, 0, len(resp.Body.GetProfilesResponse.Profiles))
	for _, p := range resp.Body.GetProfilesResponse.Profiles {
		if p.Token == "" {
			continue
		}
		profiles = append(profiles, Profile{
			Token:  p.Token,
			Name:   p.Name,
			HasPTZ: p.PTZConfiguration != nil,
		})
	}
	return profiles, nil
}

// GetPresets queries all configured PTZ presets on the camera for display in /admin.
func (c *Client) GetPresets(ctx context.Context) ([]Preset, error) {
	cfg, _ := c.getConfig()
	if cfg.DryRun {
		return []Preset{
			{Token: cfg.PresetStartToken, Name: "Start / Autotracking (dry-run)"},
			{Token: cfg.PresetPanoramaToken, Name: "Panorama / Multi-Skier (dry-run)"},
		}, nil
	}

	ptzURL, profileToken, err := c.ensurePTZReady(ctx)
	if err != nil {
		return nil, err
	}

	body := fmt.Sprintf(
		`<tptz:GetPresets xmlns:tptz="http://www.onvif.org/ver20/ptz/wsdl">`+
			`<tptz:ProfileToken>%s</tptz:ProfileToken>`+
			`</tptz:GetPresets>`,
		xmlEscape(profileToken),
	)

	raw, err := c.callSOAP(ctx, ptzURL, "http://www.onvif.org/ver20/ptz/wsdl/GetPresets", body)
	if err != nil {
		c.resetDiscoveryCache()
		return nil, fmt.Errorf("onvif GetPresets: %w", err)
	}

	var resp struct {
		Body struct {
			GetPresetsResponse struct {
				Presets []struct {
					Token string `xml:"token,attr"`
					Name  string `xml:"Name"`
				} `xml:"Preset"`
			} `xml:"GetPresetsResponse"`
		} `xml:"Body"`
	}

	if err := xml.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("decode ONVIF GetPresets: %w", err)
	}

	presets := make([]Preset, 0, len(resp.Body.GetPresetsResponse.Presets))
	for _, p := range resp.Body.GetPresetsResponse.Presets {
		presets = append(presets, Preset{
			Token: p.Token,
			Name:  p.Name,
		})
	}
	return presets, nil
}

func (c *Client) ensurePTZReady(ctx context.Context) (ptzURL string, profileToken string, err error) {
	_, ptzURL, err = c.discoverServices(ctx)
	if err != nil {
		return "", "", err
	}

	c.mu.Lock()
	token := c.profileToken
	c.mu.Unlock()

	if token != "" {
		return ptzURL, token, nil
	}

	profiles, err := c.GetProfiles(ctx)
	if err != nil {
		return "", "", err
	}
	if len(profiles) == 0 {
		return "", "", fmt.Errorf("onvif: camera returned zero media profiles")
	}

	selected := profiles[0].Token
	for _, p := range profiles {
		if p.HasPTZ {
			selected = p.Token
			break
		}
	}

	c.mu.Lock()
	c.profileToken = selected
	c.mu.Unlock()

	c.logger.Info("ONVIF auto-selected profile token", "profile_token", selected)
	return ptzURL, selected, nil
}

// discoverServices resolves Media and PTZ XAddrs via GetServices, falling back to GetCapabilities.
func (c *Client) discoverServices(ctx context.Context) (mediaURL string, ptzURL string, err error) {
	c.mu.Lock()
	endpoint := c.cfg.Endpoint
	if c.mediaURL != "" && c.ptzURL != "" {
		m, p := c.mediaURL, c.ptzURL
		c.mu.Unlock()
		return m, p, nil
	}
	c.mu.Unlock()

	if endpoint == "" {
		return "", "", fmt.Errorf("onvif: endpoint is empty")
	}

	// 1. Try tds:GetServices first (modern ONVIF standard).
	if m, p, gsErr := c.tryGetServices(ctx, endpoint); gsErr == nil && (m != "" || p != "") {
		mediaURL = m
		ptzURL = p
	} else {
		// 2. Fallback to tds:GetCapabilities.
		if m, p, gcErr := c.tryGetCapabilities(ctx, endpoint); gcErr == nil {
			if mediaURL == "" {
				mediaURL = m
			}
			if ptzURL == "" {
				ptzURL = p
			}
		} else {
			c.logger.Warn("ONVIF service discovery failed, falling back to device endpoint",
				"get_services_err", gsErr,
				"get_capabilities_err", gcErr,
				"endpoint", endpoint,
			)
		}
	}

	if mediaURL == "" {
		mediaURL = endpoint
	}
	if ptzURL == "" {
		ptzURL = endpoint
	}

	c.mu.Lock()
	c.mediaURL = mediaURL
	c.ptzURL = ptzURL
	c.mu.Unlock()

	c.logger.Debug("ONVIF service endpoints resolved", "media_url", mediaURL, "ptz_url", ptzURL)
	return mediaURL, ptzURL, nil
}

func (c *Client) tryGetServices(ctx context.Context, endpoint string) (mediaURL, ptzURL string, err error) {
	body := `<tds:GetServices xmlns:tds="http://www.onvif.org/ver10/device/wsdl">` +
		`<tds:IncludeCapability>false</tds:IncludeCapability>` +
		`</tds:GetServices>`

	raw, err := c.callSOAP(ctx, endpoint, "http://www.onvif.org/ver10/device/wsdl/GetServices", body)
	if err != nil {
		return "", "", err
	}

	var resp struct {
		Body struct {
			GetServicesResponse struct {
				Services []struct {
					Namespace string `xml:"Namespace"`
					XAddr     string `xml:"XAddr"`
				} `xml:"Service"`
			} `xml:"GetServicesResponse"`
		} `xml:"Body"`
	}
	if err := xml.Unmarshal(raw, &resp); err != nil {
		return "", "", err
	}

	for _, svc := range resp.Body.GetServicesResponse.Services {
		ns := strings.ToLower(strings.TrimSpace(svc.Namespace))
		xaddr := strings.TrimSpace(svc.XAddr)
		if xaddr == "" {
			continue
		}
		if strings.Contains(ns, "/ver10/media/wsdl") && mediaURL == "" {
			mediaURL = xaddr
		} else if strings.Contains(ns, "/media/wsdl") && mediaURL == "" {
			mediaURL = xaddr
		}
		if strings.Contains(ns, "/ptz/wsdl") && ptzURL == "" {
			ptzURL = xaddr
		}
	}
	return mediaURL, ptzURL, nil
}

func (c *Client) tryGetCapabilities(ctx context.Context, endpoint string) (mediaURL, ptzURL string, err error) {
	body := `<tds:GetCapabilities xmlns:tds="http://www.onvif.org/ver10/device/wsdl">` +
		`<tds:Category>All</tds:Category>` +
		`</tds:GetCapabilities>`

	raw, err := c.callSOAP(ctx, endpoint, "http://www.onvif.org/ver10/device/wsdl/GetCapabilities", body)
	if err != nil {
		return "", "", err
	}

	var resp struct {
		Body struct {
			GetCapabilitiesResponse struct {
				Capabilities struct {
					Media struct {
						XAddr string `xml:"XAddr"`
					} `xml:"Media"`
					PTZ struct {
						XAddr string `xml:"XAddr"`
					} `xml:"PTZ"`
				} `xml:"Capabilities"`
			} `xml:"GetCapabilitiesResponse"`
		} `xml:"Body"`
	}
	if err := xml.Unmarshal(raw, &resp); err != nil {
		return "", "", err
	}
	return strings.TrimSpace(resp.Body.GetCapabilitiesResponse.Capabilities.Media.XAddr),
		strings.TrimSpace(resp.Body.GetCapabilitiesResponse.Capabilities.PTZ.XAddr),
		nil
}

func (c *Client) resetDiscoveryCache() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.mediaURL = ""
	c.ptzURL = ""
	if strings.TrimSpace(c.cfg.ProfileToken) == "" {
		c.profileToken = ""
	}
}

func (c *Client) callSOAP(ctx context.Context, targetURL, soapAction, innerBody string) ([]byte, error) {
	raw, authFailed, err := c.doSOAPRaw(ctx, targetURL, soapAction, innerBody, true)
	if err == nil {
		return raw, nil
	}

	// Automatic clock re-sync + single retry on HTTP 401/400 or SOAP Security fault.
	if authFailed {
		c.logger.Warn("ONVIF auth/security error detected; resyncing camera clock and retrying once",
			"action", soapAction,
			"error", err,
		)
		if _, syncErr := c.SyncClock(ctx); syncErr == nil {
			retryRaw, _, retryErr := c.doSOAPRaw(ctx, targetURL, soapAction, innerBody, true)
			if retryErr == nil {
				return retryRaw, nil
			}
			return nil, retryErr
		} else {
			c.logger.Warn("ONVIF clock resync failed", "error", syncErr)
		}
	}

	return nil, err
}

func (c *Client) doSOAPRaw(ctx context.Context, targetURL, soapAction, innerBody string, withAuth bool) ([]byte, bool, error) {
	envelope, err := c.buildSOAPEnvelope(innerBody, withAuth)
	if err != nil {
		return nil, false, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(envelope))
	if err != nil {
		return nil, false, fmt.Errorf("create SOAP request: %w", err)
	}
	contentType := `application/soap+xml; charset=utf-8`
	if soapAction != "" {
		contentType += fmt.Sprintf(`; action="%s"`, soapAction)
	}
	req.Header.Set("Content-Type", contentType)

	_, hc := c.getConfig()
	resp, err := hc.Do(req)
	if err != nil {
		return nil, false, fmt.Errorf("POST %s: %w", targetURL, err)
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if err != nil {
		return nil, false, fmt.Errorf("read SOAP response: %w", err)
	}

	fault := extractSOAPFault(respBytes)
	isAuthErr := resp.StatusCode == http.StatusUnauthorized ||
		resp.StatusCode == http.StatusBadRequest ||
		isSecurityFault(fault)

	if fault != "" {
		return nil, isAuthErr, fmt.Errorf("SOAP fault (HTTP %d): %s", resp.StatusCode, fault)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, isAuthErr, fmt.Errorf("ONVIF HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}

	return respBytes, false, nil
}

func isSecurityFault(fault string) bool {
	if fault == "" {
		return false
	}
	low := strings.ToLower(fault)
	keywords := []string{
		"notauthorized",
		"unauthorized",
		"failedauthentication",
		"invalidsecurity",
		"security",
		"timestamp",
		"expired",
		"created",
		"wsse",
	}
	for _, kw := range keywords {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

// buildSOAPEnvelope constructs a SOAP 1.2 envelope with optional WS-Security UsernameToken PasswordDigest,
// applying the synchronized camera clockOffset to the Created timestamp and PasswordDigest.
func (c *Client) buildSOAPEnvelope(innerBody string, withAuth bool) ([]byte, error) {
	c.mu.Lock()
	cfg := c.cfg
	offset := c.clockOffset
	c.mu.Unlock()

	var headerXML string
	if withAuth && cfg.Username != "" {
		nonceBytes := make([]byte, 16)
		if _, err := rand.Read(nonceBytes); err != nil {
			return nil, fmt.Errorf("generate ws-security nonce: %w", err)
		}
		created := time.Now().UTC().Add(offset).Format("2006-01-02T15:04:05.000Z")
		digest := ComputePasswordDigest(nonceBytes, created, cfg.Password)
		nonceB64 := base64.StdEncoding.EncodeToString(nonceBytes)

		headerXML = fmt.Sprintf(
			`<s:Header>`+
				`<Security s:mustUnderstand="1" xmlns="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-wssecurity-secext-1.0.xsd">`+
				`<UsernameToken>`+
				`<Username>%s</Username>`+
				`<Password Type="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-username-token-profile-1.0#PasswordDigest">%s</Password>`+
				`<Nonce EncodingType="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-soap-message-security-1.0#Base64Binary">%s</Nonce>`+
				`<Created xmlns="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-wssecurity-utility-1.0.xsd">%s</Created>`+
				`</UsernameToken>`+
				`</Security>`+
				`</s:Header>`,
			xmlEscape(cfg.Username),
			digest,
			nonceB64,
			created,
		)
	}

	env := fmt.Sprintf(
		`<?xml version="1.0" encoding="UTF-8"?>`+
			`<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope">`+
			`%s`+
			`<s:Body>%s</s:Body>`+
			`</s:Envelope>`,
		headerXML,
		innerBody,
	)
	return []byte(env), nil
}

// ComputePasswordDigest implements WS-Security PasswordDigest = Base64(SHA1(nonce + created + password)).
func ComputePasswordDigest(nonce []byte, created, password string) string {
	h := sha1.New()
	_, _ = h.Write(nonce)
	_, _ = h.Write([]byte(created))
	_, _ = h.Write([]byte(password))
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

func extractSOAPFault(raw []byte) string {
	var env struct {
		Body struct {
			Fault *struct {
				Code struct {
					Value   string `xml:"Value"`
					Subcode struct {
						Value string `xml:"Value"`
					} `xml:"Subcode"`
				} `xml:"Code"`
				Reason struct {
					Text string `xml:"Text"`
				} `xml:"Reason"`
				FaultString string `xml:"faultstring"`
			} `xml:"Fault"`
		} `xml:"Body"`
	}
	if err := xml.Unmarshal(raw, &env); err != nil || env.Body.Fault == nil {
		return ""
	}
	f := env.Body.Fault
	parts := make([]string, 0, 3)
	if f.Code.Value != "" {
		parts = append(parts, f.Code.Value)
	}
	if f.Code.Subcode.Value != "" {
		parts = append(parts, f.Code.Subcode.Value)
	}
	if f.Reason.Text != "" {
		parts = append(parts, strings.TrimSpace(f.Reason.Text))
	} else if f.FaultString != "" {
		parts = append(parts, strings.TrimSpace(f.FaultString))
	}
	return strings.Join(parts, ": ")
}

func xmlEscape(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

