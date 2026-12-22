package updater

import (
	"context"
	"crypto/sha256"
	"debug/elf"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"ski-timing-daemon/internal/config"
)

const (
	defaultGitHubAPIBase = "https://api.github.com"
	maxBinarySizeBytes   = 128 * 1024 * 1024 // 128 MiB safety cap
	selfTestTimeout      = 3 * time.Second
)

// BuildInfo exposes running binary version, architecture, and backup status to /admin.
type BuildInfo struct {
	Version      string `json:"version"`
	Commit       string `json:"commit"`
	Arch         string `json:"arch"`
	OS           string `json:"os"`
	GoVersion    string `json:"go_version"`
	ExePath      string `json:"exe_path"`
	BackupExists bool   `json:"backup_exists"`
}

// ReleaseInfo summarizes a GitHub release returned by GET /api/system/update/check.
type ReleaseInfo struct {
	Repo            string `json:"repo"`
	TagName         string `json:"tag_name"`
	Name            string `json:"name"`
	PublishedAt     string `json:"published_at"`
	UpdatedAt       string `json:"updated_at"`
	HTMLURL         string `json:"html_url"`
	AssetName       string `json:"asset_name"`
	AssetFound      bool   `json:"asset_found"`
	AssetSize       int64  `json:"asset_size"`
	HasChecksums    bool   `json:"has_checksums"`
	CurrentVersion  string `json:"current_version"`
	CurrentCommit   string `json:"current_commit"`
	CurrentArch     string `json:"current_arch"`
	AssetDownloadID string `json:"-"`
}

// InstallResult describes a successfully staged and installed binary update.
type InstallResult struct {
	InstalledVersion string `json:"installed_version"`
	BackupPath       string `json:"backup_path"`
	SHA256           string `json:"sha256"`
	Source           string `json:"source"`
}

type githubRelease struct {
	TagName     string        `json:"tag_name"`
	Name        string        `json:"name"`
	PublishedAt string        `json:"published_at"`
	HTMLURL     string        `json:"html_url"`
	Assets      []githubAsset `json:"assets"`
}

type githubAsset struct {
	Name               string `json:"name"`
	Size               int64  `json:"size"`
	URL                string `json:"url"`
	BrowserDownloadURL string `json:"browser_download_url"`
	UpdatedAt          string `json:"updated_at"`
}

// Manager coordinates safe self-updates, ELF checks, rollbacks, and build metadata.
type Manager struct {
	mu           sync.RWMutex
	cfg          config.UpdaterConfig
	version      string
	commit       string
	exePath      string
	expectedArch string
	apiBaseURL   string
	httpClient   *http.Client
	logger       *slog.Logger
	runSelfTest  bool
}

// NewManager creates an updater Manager capturing the executable path at startup
// before any atomic rename could mark /proc/self/exe as "(deleted)".
func NewManager(cfg config.UpdaterConfig, version, commit, exePath string, logger *slog.Logger) *Manager {
	if logger == nil {
		logger = slog.Default()
	}
	if exePath == "" {
		exePath = ResolveExePath()
	}
	return &Manager{
		cfg:          cfg,
		version:      version,
		commit:       commit,
		exePath:      exePath,
		expectedArch: runtime.GOARCH,
		apiBaseURL:   defaultGitHubAPIBase,
		httpClient: &http.Client{
			Timeout: 90 * time.Second,
		},
		logger:      logger.With("component", "updater"),
		runSelfTest: true,
	}
}

// ResolveExePath resolves the absolute path of the running binary, stripping any Linux "(deleted)" suffix.
func ResolveExePath() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	exe = strings.TrimSuffix(exe, " (deleted)")
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		return strings.TrimSuffix(resolved, " (deleted)")
	}
	return exe
}

// UpdateConfig hot-reloads updater settings (repo, tag, asset name, token).
func (m *Manager) UpdateConfig(cfg config.UpdaterConfig) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cfg = cfg
}

// ExePath returns the captured executable path.
func (m *Manager) ExePath() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.exePath
}

// BackupPath returns <exePath>.bak.
func (m *Manager) BackupPath() string {
	exe := m.ExePath()
	if exe == "" {
		return ""
	}
	return exe + ".bak"
}

// Info returns the current BuildInfo including whether a rollback backup exists.
func (m *Manager) Info() BuildInfo {
	m.mu.RLock()
	exe := m.exePath
	ver := m.version
	com := m.commit
	arch := m.expectedArch
	m.mu.RUnlock()

	backupExists := false
	if exe != "" {
		if st, err := os.Stat(exe + ".bak"); err == nil && !st.IsDir() {
			backupExists = true
		}
	}

	return BuildInfo{
		Version:      ver,
		Commit:       com,
		Arch:         arch,
		OS:           runtime.GOOS,
		GoVersion:    runtime.Version(),
		ExePath:      exe,
		BackupExists: backupExists,
	}
}

// CheckGitHub queries GitHub Releases API for the configured repo and release_tag.
func (m *Manager) CheckGitHub(ctx context.Context) (*ReleaseInfo, error) {
	m.mu.RLock()
	cfg := m.cfg
	ver := m.version
	com := m.commit
	arch := m.expectedArch
	m.mu.RUnlock()

	if strings.TrimSpace(cfg.GitHubRepo) == "" {
		return nil, fmt.Errorf("updater.github_repo ist nicht konfiguriert")
	}

	rel, err := m.fetchRelease(ctx, cfg)
	if err != nil {
		return nil, err
	}

	info := &ReleaseInfo{
		Repo:           cfg.GitHubRepo,
		TagName:        rel.TagName,
		Name:           rel.Name,
		PublishedAt:    rel.PublishedAt,
		HTMLURL:        rel.HTMLURL,
		AssetName:      cfg.AssetName,
		CurrentVersion: ver,
		CurrentCommit:  com,
		CurrentArch:    arch,
	}

	for _, a := range rel.Assets {
		if a.Name == cfg.AssetName {
			info.AssetFound = true
			info.AssetSize = a.Size
			info.UpdatedAt = a.UpdatedAt
		}
		if a.Name == "SHA256SUMS.txt" {
			info.HasChecksums = true
		}
	}

	return info, nil
}

// UpdateFromGitHub downloads the configured binary asset + SHA256SUMS.txt from GitHub,
// verifies SHA-256 + ELF architecture + --version self-test, backs up the current binary,
// and atomically replaces it.
func (m *Manager) UpdateFromGitHub(ctx context.Context) (*InstallResult, error) {
	m.mu.RLock()
	cfg := m.cfg
	m.mu.RUnlock()

	if strings.TrimSpace(cfg.GitHubRepo) == "" {
		return nil, fmt.Errorf("updater.github_repo ist nicht konfiguriert")
	}

	rel, err := m.fetchRelease(ctx, cfg)
	if err != nil {
		return nil, err
	}

	var binAsset *githubAsset
	var sumAsset *githubAsset
	for i := range rel.Assets {
		a := &rel.Assets[i]
		if a.Name == cfg.AssetName {
			binAsset = a
		} else if a.Name == "SHA256SUMS.txt" {
			sumAsset = a
		}
	}
	if binAsset == nil {
		return nil, fmt.Errorf("Asset %q wurde im GitHub-Release %q nicht gefunden", cfg.AssetName, rel.TagName)
	}
	if sumAsset == nil {
		return nil, fmt.Errorf("SHA256SUMS.txt fehlt im GitHub-Release %q (Prüfsummen-Verifikation erforderlich)", rel.TagName)
	}

	sumsBytes, err := m.downloadAssetBytes(ctx, cfg, *sumAsset, 1024*1024)
	if err != nil {
		return nil, fmt.Errorf("SHA256SUMS.txt herunterladen: %w", err)
	}

	binResp, err := m.openAssetStream(ctx, cfg, *binAsset)
	if err != nil {
		return nil, fmt.Errorf("Binary %q herunterladen: %w", binAsset.Name, err)
	}
	defer binResp.Body.Close()

	res, err := m.installFromReader(binResp.Body, "github:"+rel.TagName, func(tmpPath string, gotSHA256 string) error {
		return VerifySHA256Sum(gotSHA256, sumsBytes, cfg.AssetName)
	})
	if err != nil {
		return nil, err
	}

	m.logger.Info("GitHub update installed successfully",
		"tag", rel.TagName,
		"asset", cfg.AssetName,
		"sha256", res.SHA256,
		"installed_version", res.InstalledVersion,
	)
	return res, nil
}

// UpdateFromReader validates and installs a binary uploaded directly via the browser UI.
func (m *Manager) UpdateFromReader(src io.Reader) (*InstallResult, error) {
	res, err := m.installFromReader(src, "upload", nil)
	if err != nil {
		return nil, err
	}
	m.logger.Info("uploaded binary installed successfully",
		"sha256", res.SHA256,
		"installed_version", res.InstalledVersion,
	)
	return res, nil
}

// Rollback restores <exePath>.bak after verifying its ELF architecture and --version self-test.
func (m *Manager) Rollback() (*InstallResult, error) {
	m.mu.RLock()
	exePath := m.exePath
	expectedArch := m.expectedArch
	doSelfTest := m.runSelfTest
	m.mu.RUnlock()

	if exePath == "" {
		return nil, fmt.Errorf("Pfad der laufenden Binary konnte nicht ermittelt werden")
	}

	bakPath := exePath + ".bak"
	if st, err := os.Stat(bakPath); err != nil || st.IsDir() {
		return nil, fmt.Errorf("kein Backup gefunden (%s)", bakPath)
	}

	if err := VerifyELFBinary(bakPath, expectedArch); err != nil {
		return nil, fmt.Errorf("Backup-Prüfung fehlgeschlagen: %w", err)
	}

	tmpPath := filepath.Join(filepath.Dir(exePath), ".ski-timing-rollback.tmp")
	defer func() {
		_ = os.Remove(tmpPath)
	}()

	gotSHA, err := copyFileSync(bakPath, tmpPath, 0o755)
	if err != nil {
		return nil, fmt.Errorf("Backup vorbereiten: %w", err)
	}

	var versionOut string
	if doSelfTest {
		versionOut, err = SelfTestBinary(tmpPath)
		if err != nil {
			return nil, fmt.Errorf("Rollback-Selbsttest fehlgeschlagen: %w", err)
		}
	}

	if err := os.Rename(tmpPath, exePath); err != nil {
		return nil, fmt.Errorf("atomarer Rollback fehlgeschlagen: %w", err)
	}

	m.logger.Warn("binary rolled back from backup", "backup", bakPath, "version", versionOut)
	return &InstallResult{
		InstalledVersion: versionOut,
		BackupPath:       bakPath,
		SHA256:           gotSHA,
		Source:           "rollback",
	}, nil
}

func (m *Manager) installFromReader(src io.Reader, source string, verifyHash func(tmpPath, gotSHA256 string) error) (*InstallResult, error) {
	m.mu.RLock()
	exePath := m.exePath
	expectedArch := m.expectedArch
	doSelfTest := m.runSelfTest
	m.mu.RUnlock()

	if exePath == "" {
		return nil, fmt.Errorf("Pfad der laufenden Binary konnte nicht ermittelt werden")
	}

	// 1. Always stage temp file in the exact same directory as exePath (avoids EXDEV on Android!).
	exeDir := filepath.Dir(exePath)
	tmpPath := filepath.Join(exeDir, ".ski-timing-update.tmp")
	_ = os.Remove(tmpPath)

	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	tmpFile, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return nil, fmt.Errorf("temporäre Update-Datei in %q anlegen: %w", exeDir, err)
	}

	hasher := sha256.New()
	limited := io.LimitReader(src, maxBinarySizeBytes+1)
	written, copyErr := io.Copy(io.MultiWriter(tmpFile, hasher), limited)
	syncErr := tmpFile.Sync()
	closeErr := tmpFile.Close()

	if copyErr != nil {
		return nil, fmt.Errorf("Update-Daten schreiben: %w", copyErr)
	}
	if syncErr != nil {
		return nil, fmt.Errorf("Update-Datei synchronisieren: %w", syncErr)
	}
	if closeErr != nil {
		return nil, fmt.Errorf("Update-Datei schließen: %w", closeErr)
	}
	if written == 0 {
		return nil, fmt.Errorf("hochgeladene Datei ist leer")
	}
	if written > maxBinarySizeBytes {
		return nil, fmt.Errorf("Datei überschreitet das Limit von %d MiB", maxBinarySizeBytes/(1024*1024))
	}

	gotSHA := hex.EncodeToString(hasher.Sum(nil))

	// Optional SHA-256 verification (GitHub releases).
	if verifyHash != nil {
		if err := verifyHash(tmpPath, gotSHA); err != nil {
			return nil, err
		}
	}

	// 2. Strict ELF architecture check (rejects ZIPs, HTML, wrong CPU architectures).
	if err := VerifyELFBinary(tmpPath, expectedArch); err != nil {
		return nil, err
	}

	// 3. Ensure executable permissions and run --version self-test (3s timeout).
	if err := os.Chmod(tmpPath, 0o755); err != nil {
		return nil, fmt.Errorf("chmod 0755 fehlgeschlagen: %w", err)
	}

	var installedVer string
	if doSelfTest {
		installedVer, err = SelfTestBinary(tmpPath)
		if err != nil {
			return nil, err
		}
	}

	// 4. Create atomic backup <exePath>.bak in the same directory before replacing.
	bakPath := exePath + ".bak"
	if _, statErr := os.Stat(exePath); statErr == nil {
		bakTmp := filepath.Join(exeDir, ".ski-timing-backup.tmp")
		if _, err := copyFileSync(exePath, bakTmp, 0o755); err != nil {
			_ = os.Remove(bakTmp)
			return nil, fmt.Errorf("Backup %q erstellen: %w", bakPath, err)
		}
		if err := os.Rename(bakTmp, bakPath); err != nil {
			_ = os.Remove(bakTmp)
			return nil, fmt.Errorf("Backup %q finalisieren: %w", bakPath, err)
		}
	}

	// 5. Atomically swap the new binary into place.
	if err := os.Rename(tmpPath, exePath); err != nil {
		return nil, fmt.Errorf("atomares Ersetzen der Binary fehlgeschlagen: %w", err)
	}
	cleanupTmp = false

	return &InstallResult{
		InstalledVersion: installedVer,
		BackupPath:       bakPath,
		SHA256:           gotSHA,
		Source:           source,
	}, nil
}

// VerifyELFBinary verifies that path is a valid Linux ELF executable matching expectedGOARCH.
func VerifyELFBinary(path string, expectedGOARCH string) error {
	f, err := elf.Open(path)
	if err != nil {
		return fmt.Errorf("ungültige Datei (kein Linux-ELF-Binary — z. B. ZIP/HTML/beschädigt): %w", err)
	}
	defer f.Close()

	wantMachine, wantClass, err := goarchToELF(expectedGOARCH)
	if err != nil {
		return err
	}

	if f.Class != wantClass {
		return fmt.Errorf("ELF-Klasse stimmt nicht überein: Binary ist %s, erwartet wird %s (%s)", f.Class, wantClass, expectedGOARCH)
	}
	if f.Machine != wantMachine {
		return fmt.Errorf("ELF-Architektur stimmt nicht überein: Binary ist %s, erwartet wird %s (%s)", f.Machine, wantMachine, expectedGOARCH)
	}
	if f.Type != elf.ET_EXEC && f.Type != elf.ET_DYN {
		return fmt.Errorf("ELF-Typ %s ist nicht ausführbar (erwartet ET_EXEC oder ET_DYN)", f.Type)
	}

	return nil
}

// SelfTestBinary runs `<tmpPath> --version` with a 3s timeout and checks exit code 0.
func SelfTestBinary(tmpPath string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), selfTestTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, tmpPath, "--version")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("Binary-Selbsttest (--version) fehlgeschlagen: %w (Ausgabe: %s)", err, strings.TrimSpace(string(out)))
	}
	trimmed := strings.TrimSpace(string(out))
	if trimmed == "" || !strings.Contains(trimmed, "ski-timing-daemon") {
		return "", fmt.Errorf("Binary-Selbsttest lieferte unerwartete Ausgabe: %q", trimmed)
	}
	return trimmed, nil
}

// VerifySHA256Sum checks gotSHA256 against a standard sha256sum file for assetName.
func VerifySHA256Sum(gotSHA256 string, sumsContent []byte, assetName string) error {
	targetBase := filepath.Base(assetName)
	lines := strings.Split(string(sumsContent), "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		expectedHex := strings.ToLower(fields[0])
		name := strings.TrimPrefix(fields[1], "*")
		name = filepath.Base(name)
		if name == targetBase {
			if strings.ToLower(gotSHA256) != expectedHex {
				return fmt.Errorf("SHA-256 Prüfsumme stimmt nicht überein für %s: erwartet %s, erhalten %s", assetName, expectedHex, gotSHA256)
			}
			return nil
		}
	}
	return fmt.Errorf("Eintrag für %q nicht in SHA256SUMS.txt gefunden", assetName)
}

func (m *Manager) fetchRelease(ctx context.Context, cfg config.UpdaterConfig) (*githubRelease, error) {
	tag := strings.TrimSpace(cfg.ReleaseTag)
	if tag == "" {
		tag = "latest"
	}

	var urls []string
	if tag == "latest" {
		// Try literal rolling tag "latest" first, then GitHub's newest release endpoint.
		urls = []string{
			fmt.Sprintf("%s/repos/%s/releases/tags/latest", strings.TrimRight(m.apiBaseURL, "/"), cfg.GitHubRepo),
			fmt.Sprintf("%s/repos/%s/releases/latest", strings.TrimRight(m.apiBaseURL, "/"), cfg.GitHubRepo),
		}
	} else {
		urls = []string{
			fmt.Sprintf("%s/repos/%s/releases/tags/%s", strings.TrimRight(m.apiBaseURL, "/"), cfg.GitHubRepo, tag),
		}
	}

	var lastErr error
	for _, u := range urls {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("User-Agent", "ski-timing-daemon")
		if strings.TrimSpace(cfg.GitHubToken) != "" {
			req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(cfg.GitHubToken))
		}

		resp, err := m.httpClient.Do(req)
		if err != nil {
			lastErr = fmt.Errorf("GitHub API Anfrage fehlgeschlagen: %w", err)
			continue
		}

		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
		_ = resp.Body.Close()
		if readErr != nil {
			lastErr = readErr
			continue
		}

		if resp.StatusCode == http.StatusNotFound {
			lastErr = fmt.Errorf("GitHub Release %q in %s nicht gefunden (HTTP 404)", tag, cfg.GitHubRepo)
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, fmt.Errorf("GitHub API HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		}

		var rel githubRelease
		if err := json.Unmarshal(body, &rel); err != nil {
			return nil, fmt.Errorf("GitHub Release JSON parsen: %w", err)
		}
		return &rel, nil
	}

	return nil, lastErr
}

func (m *Manager) openAssetStream(ctx context.Context, cfg config.UpdaterConfig, asset githubAsset) (*http.Response, error) {
	token := strings.TrimSpace(cfg.GitHubToken)
	downloadURL := asset.BrowserDownloadURL
	useAPIStream := false
	if token != "" && asset.URL != "" {
		// Private GitHub repos require downloading via the API asset URL with Accept: application/octet-stream.
		downloadURL = asset.URL
		useAPIStream = true
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, downloadURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "ski-timing-daemon")
	if useAPIStream {
		req.Header.Set("Accept", "application/octet-stream")
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := m.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		_ = resp.Body.Close()
		return nil, fmt.Errorf("Asset-Download HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(snippet)))
	}
	return resp, nil
}

func (m *Manager) downloadAssetBytes(ctx context.Context, cfg config.UpdaterConfig, asset githubAsset, limit int64) ([]byte, error) {
	resp, err := m.openAssetStream(ctx, cfg, asset)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(io.LimitReader(resp.Body, limit))
}

func copyFileSync(srcPath, dstPath string, perm os.FileMode) (string, error) {
	in, err := os.Open(srcPath)
	if err != nil {
		return "", err
	}
	defer in.Close()

	out, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return "", err
	}

	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(out, h), in); err != nil {
		_ = out.Close()
		return "", err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return "", err
	}
	if err := out.Close(); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func goarchToELF(goarch string) (elf.Machine, elf.Class, error) {
	switch goarch {
	case "arm64":
		return elf.EM_AARCH64, elf.ELFCLASS64, nil
	case "amd64":
		return elf.EM_X86_64, elf.ELFCLASS64, nil
	case "arm":
		return elf.EM_ARM, elf.ELFCLASS32, nil
	case "386":
		return elf.EM_386, elf.ELFCLASS32, nil
	default:
		return 0, 0, fmt.Errorf("nicht unterstützte Zielarchitektur %q", goarch)
	}
}

