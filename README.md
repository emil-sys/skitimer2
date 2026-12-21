# ski-timing-daemon

Vollautomatischer, rein lokaler **Ski-Zeitnahme-Daemon** in Go (`CGO_ENABLED=0`, Pure Go) für gerootete Android-Displays (**Rockchip RK3588**, Linux `aarch64`) — ohne Cloud und ohne externen PC.

Unterstützt **1 bis maximal 6 Skifahrer gleichzeitig auf der Strecke** mit automatischer PTZ-Kamerasteuerung (ONVIF), lokaler `slideshow.digital`-Steuerung (OpenAPI 3.0), Broadcast-Timing-Seitenleiste, Admin-/Simulations-Dashboard und parallelem SQLite-Zugriff (WAL-Modus).

---

## Funktionsumfang

- **FdS TBox Serieller Reader (`internal/serial`):**
  - Pure-Go Linux `termios`/`ioctl` (`9600 8N1`, `DTR+RTS=HIGH`, kein ACK, automatischer Reconnect alle 2 s).
  - Strikt spaltenbasierter Parser für `TN`- und `RR`-Frames inkl. 16-Bit-Prüfsumme (`sum(bytes(payload)) & 0xFFFF`).
  - Ignoriert unzugewiesene Rohimpulse (`bib <= 0` oder leere Bib-Spalte) und verwaister Ziel-Impulse ohne Start.
  - 50-Zeilen-Ringbuffer inkl. Parser-Status (`ACCEPTED` / `IGNORED` / `CHECKSUM_ERR`) für Live-Diagnose.
- **Multi-Runner State Machine & ONVIF PTZ (`internal/fsm`, `internal/onvif`):**
  - **1 Läufer (`SINGLE_TRACKING`):** Aktiviert `L2_TIMING`; Kamera bleibt im Autotracking auf Start-Preset (`1`).
  - **2–6 Läufer (`MULTI_PANORAMA`):** Schaltet sofort per ONVIF `GotoPreset(2)` auf Panorama um.
  - **Re-Start derselben Bib:** Überschreibt Startzeit und Timeout-Timer synchron zur TBox (`restart_active_bib: true`).
  - **Deduplizierung `RR` + `TN` Ch 4:** 5-Sekunden-Cache verhindert doppelte Läufe und reichert den bestehenden DB-Eintrag an.
  - **Nachlauf (`30 s`) & Reset:** Nach dem letzten Zieleinlauf/Timeout bleibt das Ergebnis 30 s sichtbar (`HOLD`), danach Rückkehr zu `L1_IDLE` (`/ajax/layout/clear`) und ONVIF `GotoPreset(1)`. Startet während `HOLD` ein neuer Läufer, bleibt `L2_TIMING` nahtlos aktiv.
- **`slideshow.digital` REST API Client (`internal/signage`):**
  - Vollständige Unterstützung der offiziellen OpenAPI-3.0-Endpunkte (`/ajax/layout/set`, `/ajax/layout/clear`, `/ajax/layout/get`, `/ajax/ping`, `/ajax/displayInfo`, `/ajax/deviceInfo`, `/ajax/screenshot`, `/ajax/reload`, `/ajax/reboot`, `/ajax/screen/brightness`, `/ajax/screen/power`, `/ajax/beep`).
- **SQLite WAL Datenbank (`internal/storage`):**
  - Pure-Go `modernc.org/sqlite` mit `PRAGMA journal_mode=WAL; PRAGMA busy_timeout=5000;`.
  - Export-APIs für externe Renn-Software: `GET /api/runs` (JSON) und `GET /api/runs.csv` (UTF-8 BOM CSV).
- **Eingebettete Web-Oberflächen (`web/` via `go:embed`):**
  - **`GET /overlay/timing`**: Kontrastreiche vertikale Seitenleiste (`100vh`, kein Scrollen, dynamische Skalierung für 1, 2–3 und 4–6 Läufer, 60-fps-Stoppuhr synchronisiert zu `server_now_ms`).
  - **`GET /admin`**: Smartphone- & Laptop-taugliches Admin-, Diagnose-, Display-, Kamera- und Multi-Skier-Simulations-Dashboard.

---

## Projektstruktur

```text
ski-timing-daemon/
├── .github/workflows/build-release.yml  # GitHub Actions CI + Cross-Compile (linux/arm64 & linux/amd64)
├── cmd/ski-timing-daemon/main.go    # Entrypoint & Graceful Shutdown (SIGINT/SIGTERM)
├── internal/
│   ├── config/config.go             # JSON-Konfiguration, Defaults & Validierung
│   ├── logging/logging.go           # Strukturiertes slog-Logging (stdout + rotierende Logdatei)
│   ├── serial/                      # Linux termios/ioctl, Auto-Reconnect, FdS TBox Parser & Ringbuffer
│   ├── storage/sqlite.go            # Pure-Go SQLite (WAL) + JSON/CSV Export
│   ├── signage/client.go            # slideshow.digital OpenAPI 3.0 Client
│   ├── onvif/client.go              # Pure-Go ONVIF SOAP 1.2 + WS-Security PasswordDigest PTZ Client
│   ├── fsm/fsm.go                   # Multi-Runner State Machine & Kamera-Modi
│   └── web/                         # HTTP-Server, REST-APIs & WebSocket-Hub
├── web/
│   ├── embed.go                     # go:embed für alle Frontend-Assets
│   ├── overlay/                     # /overlay/timing (HTML/CSS/JS)
│   └── admin/                       # /admin Dashboard (HTML/CSS/JS)
├── scripts/start-daemon.sh          # Autostart-/Supervisor-Skript für gerootetes Android (RK3588)
├── config.example.json              # Beispielkonfiguration
├── Makefile
└── go.mod
```

---

## Build & Cross-Compile (`linux/arm64`)

### Automatisch über GitHub Actions
Bei jedem Push auf `main`/`master` oder Tag (`v*`) kompiliert `.github/workflows/build-release.yml` (mit Node-24-kompatiblen Actions `@v7`):
1. `go mod verify`
2. `CGO_ENABLED=0 go vet ./...`
3. `CGO_ENABLED=0 go test -v ./...`
4. `GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags="-s -w ..." -o dist/ski-timing-daemon-linux-arm64 ./cmd/ski-timing-daemon`
5. `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags="-s -w ..." -o dist/ski-timing-daemon-linux-amd64 ./cmd/ski-timing-daemon`

Die fertigen Binaries inkl. `SHA256SUMS.txt`, `config.example.json` und `scripts/start-daemon.sh` stehen als GitHub Actions Artifact (`ski-timing-daemon-binaries`) und bei `v*`-Tags direkt als GitHub Release bereit.

### Lokal bauen & testen
```bash
go mod tidy
make test
make build-arm64
make build-amd64
```

---

## Deployment auf Rockchip RK3588 (gerootetes Android)

1. Dateien auf das Display kopieren (z. B. per `adb push`):
   ```bash
   adb shell mkdir -p /data/local/ski-timing-daemon
   adb push dist/ski-timing-daemon-linux-arm64 /data/local/ski-timing-daemon/
   adb push config.example.json /data/local/ski-timing-daemon/config.json
   adb push scripts/start-daemon.sh /data/local/ski-timing-daemon/
   adb shell chmod +x /data/local/ski-timing-daemon/ski-timing-daemon-linux-arm64 /data/local/ski-timing-daemon/start-daemon.sh
   ```
2. `/data/local/ski-timing-daemon/config.json` anpassen (Kamera-IP/Credentials, `slideshow.digital` Basic-Auth, Layout-Namen `L1_IDLE` / `L2_TIMING`).
3. In `slideshow.digital`:
   - **`L1_IDLE`**: Regulärer Zeitplan / Werbung / Infos.
   - **`L2_TIMING`**: Split-Screen — links RTSP-Stream der PTZ-Kamera (~72 % Breite), rechts Web-Zone (~28 % Breite) mit URL `http://127.0.0.1:8090/overlay/timing`.
4. Autostart (z. B. Magisk `/data/adb/service.d/99-ski-timing.sh` ruft `/data/local/ski-timing-daemon/start-daemon.sh &` auf).
5. Admin-Dashboard im LAN öffnen: `http://<DISPLAY-IP>:8090/admin`.

---

## API-Übersicht

| Methode | Pfad | Beschreibung |
| :--- | :--- | :--- |
| `GET` | `/overlay/timing` | Vertikale Broadcast-Timing-Seitenleiste (1–6 Läufer) |
| `GET` | `/admin` | Admin-, Kamera-, Display- & Simulations-Dashboard |
| `GET` | `/ws` | Live-WebSocket mit vollständigem State-Snapshot |
| `GET` | `/api/runs` | JSON-Läufe (`?limit=100&date=YYYY-MM-DD&bib=1`) |
| `GET` | `/api/runs.csv` | UTF-8-BOM CSV-Export für Renn-Software / Excel |
| `GET` | `/api/raw-lines` | Letzte TBox-Rohzeilen inkl. Parser-Status |
| `GET` | `/api/signage/status` | `slideshow.digital` Health (`/ajax/ping` + `displayInfo` + `deviceInfo`) |
| `GET` | `/api/signage/layouts` | Verfügbare Layouts (`/ajax/layout/get`) |
| `GET` | `/api/signage/screenshot` | Live-Screenshot des Displays (`/ajax/screenshot`) |
| `POST` | `/api/test/layout/idle` | Manuell `L1_IDLE` aktivieren |
| `POST` | `/api/test/layout/timing` | Manuell `L2_TIMING` aktivieren |
| `POST` | `/api/signage/reload` | `slideshow.digital` App/RTSP neu laden |
| `POST` | `/api/signage/reboot` | Display neu starten (Root erforderlich) |
| `POST` | `/api/signage/brightness` | Bildschirmhelligkeit setzen (`{"value": 80}`) |
| `POST` | `/api/signage/power` | Display Ein/Aus (`{"value": true}`) |
| `POST` | `/api/signage/beep` | Test-Beep auslösen |
| `POST` | `/api/test/onvif/preset-start` | Kamera auf Start-Preset (`1`) fahren |
| `POST` | `/api/test/onvif/preset-panorama` | Kamera auf Panorama-Preset (`2`) fahren |
| `GET` | `/api/test/onvif/presets` | Alle ONVIF-Kamera-Presets abrufen |
| `POST` | `/api/sim/start` | Start simulieren (`{"bib": 1}`) |
| `POST` | `/api/sim/finish` | Ziel simulieren (`{"bib": 1}`) |
| `POST` | `/api/sim/timeout` | Timeout simulieren (`{"bib": 1}`) |
| `POST` | `/api/sim/raw` | Rohe TBox-Zeile injizieren (`{"line": "..."}`) |
| `POST` | `/api/sim/reset` | Sofortiger Reset auf `IDLE` & Kamera Preset 1 |

