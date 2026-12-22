package updater

import (
	"bytes"
	"context"
	"crypto/sha256"
	"debug/elf"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ski-timing-daemon/internal/config"
)

// makeMinimalELF64 creates a syntactically valid 64-byte little-endian ELF64 header
// for unit testing architecture validation without external fixtures.
func makeMinimalELF64(machine elf.Machine) []byte {
	var hdr elf.Header64
	copy(hdr.Ident[:4], elf.ELFMAG)
	hdr.Ident[elf.EI_CLASS] = byte(elf.ELFCLASS64)
	hdr.Ident[elf.EI_DATA] = byte(elf.ELFDATA2LSB)
	hdr.Ident[elf.EI_VERSION] = byte(elf.EV_CURRENT)
	hdr.Ident[elf.EI_OSABI] = byte(elf.ELFOSABI_LINUX)
	hdr.Type = uint16(elf.ET_EXEC)
	hdr.Machine = uint16(machine)
	hdr.Version = uint32(elf.EV_CURRENT)
	hdr.Ehsize = 64

	var buf bytes.Buffer
	_ = binary.Write(&buf, binary.LittleEndian, &hdr)
	return buf.Bytes()
}

func TestVerifyELFBinaryArchitectureChecks(t *testing.T) {
	dir := t.TempDir()

	arm64Path := filepath.Join(dir, "bin-arm64")
	amd64Path := filepath.Join(dir, "bin-amd64")
	zipPath := filepath.Join(dir, "archive.zip")
	htmlPath := filepath.Join(dir, "error.html")

	_ = os.WriteFile(arm64Path, makeMinimalELF64(elf.EM_AARCH64), 0o755)
	_ = os.WriteFile(amd64Path, makeMinimalELF64(elf.EM_X86_64), 0o755)
	_ = os.WriteFile(zipPath, []byte("PK\x03\x04not-an-elf-binary"), 0o644)
	_ = os.WriteFile(htmlPath, []byte("<html>404 Not Found</html>"), 0o644)

	// Matching architectures must succeed.
	if err := VerifyELFBinary(arm64Path, "arm64"); err != nil {
		t.Fatalf("expected arm64 ELF to pass for arm64: %v", err)
	}
	if err := VerifyELFBinary(amd64Path, "amd64"); err != nil {
		t.Fatalf("expected amd64 ELF to pass for amd64: %v", err)
	}

	// Mismatched architecture (amd64 uploaded to arm64 display) MUST fail clearly.
	if err := VerifyELFBinary(amd64Path, "arm64"); err == nil || !strings.Contains(err.Error(), "EM_AARCH64") {
		t.Fatalf("expected architecture mismatch error for amd64 on arm64, got: %v", err)
	}
	if err := VerifyELFBinary(arm64Path, "amd64"); err == nil || !strings.Contains(err.Error(), "EM_X86_64") {
		t.Fatalf("expected architecture mismatch error for arm64 on amd64, got: %v", err)
	}

	// ZIP and HTML files MUST fail clearly.
	if err := VerifyELFBinary(zipPath, "arm64"); err == nil {
		t.Fatalf("expected ZIP file to be rejected")
	}
	if err := VerifyELFBinary(htmlPath, "arm64"); err == nil {
		t.Fatalf("expected HTML file to be rejected")
	}
}

func TestVerifySHA256Sum(t *testing.T) {
	payload := []byte("hello-ski-timing-binary")
	sum := sha256.Sum256(payload)
	hexSum := hex.EncodeToString(sum[:])

	sumsFile := []byte(fmt.Sprintf("%s  ski-timing-daemon-linux-arm64\n", hexSum))
	if err := VerifySHA256Sum(hexSum, sumsFile, "ski-timing-daemon-linux-arm64"); err != nil {
		t.Fatalf("expected valid checksum to pass: %v", err)
	}
	if err := VerifySHA256Sum("deadbeef", sumsFile, "ski-timing-daemon-linux-arm64"); err == nil {
		t.Fatalf("expected mismatched checksum to fail")
	}
	if err := VerifySHA256Sum(hexSum, sumsFile, "other-binary"); err == nil {
		t.Fatalf("expected missing asset name to fail")
	}
}

func TestGitHubUpdateAndRollbackFlow(t *testing.T) {
	dir := t.TempDir()
	exePath := filepath.Join(dir, "ski-timing-daemon-linux-arm64")

	// Existing v1 binary on disk (ARM64 ELF header + v1 marker).
	oldBin := append(makeMinimalELF64(elf.EM_AARCH64), []byte("OLD_V1_MARKER")...)
	if err := os.WriteFile(exePath, oldBin, 0o755); err != nil {
		t.Fatal(err)
	}

	// New v2 binary served by mock GitHub Release server.
	newBin := append(makeMinimalELF64(elf.EM_AARCH64), []byte("NEW_V2_MARKER")...)
	sum := sha256.Sum256(newBin)
	sumsTxt := fmt.Sprintf("%s  ski-timing-daemon-linux-arm64\n", hex.EncodeToString(sum[:]))

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/emil-sys/skitimer2/releases/tags/latest":
			_, _ = fmt.Fprintf(w, `{
				"tag_name": "latest",
				"name": "ski-timing-daemon latest (dev-abc1234)",
				"published_at": "2026-12-22T12:00:00Z",
				"html_url": "%s/release",
				"assets": [
					{
						"name": "ski-timing-daemon-linux-arm64",
						"size": %d,
						"url": "%s/dl/bin",
						"browser_download_url": "%s/dl/bin",
						"updated_at": "2026-12-22T12:00:00Z"
					},
					{
						"name": "SHA256SUMS.txt",
						"size": %d,
						"url": "%s/dl/sums",
						"browser_download_url": "%s/dl/sums"
					}
				]
			}`, srv.URL, len(newBin), srv.URL, srv.URL, len(sumsTxt), srv.URL, srv.URL)
		case "/dl/bin":
			_, _ = w.Write(newBin)
		case "/dl/sums":
			_, _ = w.Write([]byte(sumsTxt))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := config.UpdaterConfig{
		GitHubRepo: "emil-sys/skitimer2",
		ReleaseTag: "latest",
		AssetName:  "ski-timing-daemon-linux-arm64",
	}

	mgr := NewManager(cfg, "dev-0000000", "0000000", exePath, nil)
	mgr.expectedArch = "arm64"
	mgr.apiBaseURL = srv.URL
	mgr.runSelfTest = false // minimal ELF header is not runnable on host CPU

	ctx := context.Background()
	rel, err := mgr.CheckGitHub(ctx)
	if err != nil {
		t.Fatalf("CheckGitHub failed: %v", err)
	}
	if !rel.AssetFound || !rel.HasChecksums || rel.TagName != "latest" {
		t.Fatalf("unexpected release info: %+v", rel)
	}

	res, err := mgr.UpdateFromGitHub(ctx)
	if err != nil {
		t.Fatalf("UpdateFromGitHub failed: %v", err)
	}
	if res.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("unexpected installed sha256: %s", res.SHA256)
	}

	// Verify live binary is now v2 and .bak contains v1.
	gotLive, _ := os.ReadFile(exePath)
	if !bytes.Contains(gotLive, []byte("NEW_V2_MARKER")) {
		t.Fatalf("expected exePath to contain NEW_V2_MARKER")
	}
	gotBak, _ := os.ReadFile(exePath + ".bak")
	if !bytes.Contains(gotBak, []byte("OLD_V1_MARKER")) {
		t.Fatalf("expected exePath.bak to contain OLD_V1_MARKER")
	}
	if !mgr.Info().BackupExists {
		t.Fatalf("expected Info().BackupExists == true")
	}

	// Verify Rollback restores OLD_V1_MARKER cleanly.
	if _, err := mgr.Rollback(); err != nil {
		t.Fatalf("Rollback failed: %v", err)
	}
	gotAfterRollback, _ := os.ReadFile(exePath)
	if !bytes.Contains(gotAfterRollback, []byte("OLD_V1_MARKER")) {
		t.Fatalf("expected exePath to contain OLD_V1_MARKER after rollback")
	}
}

