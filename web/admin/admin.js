(() => {
  'use strict';

  const wsPill = document.getElementById('ws-pill');
  const buildPill = document.getElementById('build-pill');
  const toastEl = document.getElementById('toast');
  const restartBanner = document.getElementById('restart-banner');
  const restartBannerText = document.getElementById('restart-banner-text');

  const kpiDisplay = document.getElementById('kpi-display');
  const kpiHold = document.getElementById('kpi-hold');
  const kpiCamera = document.getElementById('kpi-camera');
  const kpiActiveCount = document.getElementById('kpi-active-count');
  const kpiSerial = document.getElementById('kpi-serial');
  const kpiSerialDetail = document.getElementById('kpi-serial-detail');
  const kpiSignage = document.getElementById('kpi-signage');
  const kpiSignageDetail = document.getElementById('kpi-signage-detail');
  const kpiBestTime = document.getElementById('kpi-best-time');
  const kpiBestBib = document.getElementById('kpi-best-bib');
  const onvifClockMeta = document.getElementById('onvif-clock-meta');
  const systemLogsPre = document.getElementById('system-logs-pre');
  const chkAutoLogs = document.getElementById('chk-auto-logs');

  const simBibInput = document.getElementById('sim-bib');
  const simAutoInc = document.getElementById('sim-auto-inc');
  const activeRunnersEl = document.getElementById('active-runners-list');
  const sessionResultsEl = document.getElementById('session-results-list');
  const simRawInput = document.getElementById('sim-raw-input');

  const overlayAlphaSlider = document.getElementById('overlay-alpha-slider');
  const overlayAlphaVal = document.getElementById('overlay-alpha-val');
  const overlayAlphaRaw = document.getElementById('overlay-alpha-raw');
  const overlayAlphaURL = document.getElementById('overlay-alpha-url');

  const onvifPresetsEl = document.getElementById('onvif-presets-list');
  const signageLayoutsEl = document.getElementById('signage-layouts');
  const signageDeviceMetaEl = document.getElementById('signage-device-meta');
  const screenshotImg = document.getElementById('signage-screenshot');
  const screenshotPlaceholder = document.getElementById('screenshot-placeholder');
  const chkAutoScreenshot = document.getElementById('chk-auto-screenshot');

  const brightnessSlider = document.getElementById('brightness-slider');
  const brightnessVal = document.getElementById('brightness-val');

  // Update elements
  const updateBuildMeta = document.getElementById('update-build-meta');
  const githubReleaseInfo = document.getElementById('github-release-info');
  const updateFileInput = document.getElementById('update-file-input');
  const btnRollback = document.getElementById('btn-update-rollback');
  const rollbackHint = document.getElementById('rollback-hint');

  // Expert config elements
  const btnExpertToggle = document.getElementById('btn-expert-toggle');
  const expertChevron = document.getElementById('expert-chevron');
  const expertBody = document.getElementById('expert-body');
  const configPathHint = document.getElementById('config-path-hint');
  const tabCfgForm = document.getElementById('tab-cfg-form');
  const tabCfgRaw = document.getElementById('tab-cfg-raw');
  const cfgFormView = document.getElementById('cfg-form-view');
  const cfgRawView = document.getElementById('cfg-raw-view');
  const cfgRawTextarea = document.getElementById('cfg-raw-textarea');
  const cfgRestartNote = document.getElementById('cfg-restart-note');

  const rawLinesBody = document.getElementById('raw-lines-body');
  const runsBody = document.getElementById('runs-body');
  const filterDate = document.getElementById('filter-date');
  const filterBib = document.getElementById('filter-bib');
  const exportCSVLink = document.getElementById('btn-export-csv');

  let snapshot = {
    display_state: 'IDLE',
    camera_mode: 'IDLE_START',
    server_now_ms: Date.now(),
    hold_remaining_ms: 0,
    hold_total_ms: 30000,
    max_concurrent_runners: 6,
    overlay: { card_alpha: 0.58, border_alpha: 0.45, text_shadow_strength: 0.85 },
    active_runs: [],
    session_results: []
  };
  let currentConfig = null;
  let activeConfigTab = 'form';
  let alphaPreviewTimer = null;
  let isDraggingAlpha = false;
  let clockOffsetMs = 0;
  let holdEndClientMs = 0;
  let clockNodes = [];
  let toastTimer = null;
  let screenshotTimer = null;
  let logsTimer = null;
  let ws = null;
  let reconnectDelay = 600;
  let waitingForRestart = false;

  function showToast(msg, isError = false) {
    toastEl.textContent = msg;
    toastEl.className = isError ? 'toast error' : 'toast';
    toastEl.hidden = false;
    if (toastTimer) clearTimeout(toastTimer);
    toastTimer = setTimeout(() => {
      toastEl.hidden = true;
    }, 3800);
  }

  async function apiCall(method, url, body) {
    const opts = { method, headers: {} };
    if (body !== undefined) {
      opts.headers['Content-Type'] = 'application/json';
      opts.body = JSON.stringify(body);
    }
    const resp = await fetch(url, opts);
    const data = await resp.json().catch(() => ({}));
    if (!resp.ok || data.ok === false) {
      throw new Error(data.error || `HTTP ${resp.status}`);
    }
    return data;
  }

  function formatStopwatch(ms) {
    if (ms < 0) ms = 0;
    const cs = Math.floor(ms / 10) % 100;
    const totalSec = Math.floor(ms / 1000);
    const secs = totalSec % 60;
    const mins = Math.floor(totalSec / 60);
    return `${String(mins).padStart(2, '0')}:${String(secs).padStart(2, '0')}.${String(cs).padStart(2, '0')}`;
  }

  function escapeHTML(str) {
    return String(str)
      .replaceAll('&', '&amp;')
      .replaceAll('<', '&lt;')
      .replaceAll('>', '&gt;')
      .replaceAll('"', '&quot;');
  }

  // --- Graceful Restart Banner & Auto-Reload ---
  function startRestartWait(customMsg) {
    waitingForRestart = true;
    restartBannerText.textContent =
      customMsg || 'Daemon startet neu… Seite wird automatisch neu geladen, sobald der Server wieder erreichbar ist.';
    restartBanner.hidden = false;

    // Wait briefly for the daemon to shut down before polling /api/system/info.
    setTimeout(() => {
      const poll = async () => {
        try {
          const r = await fetch(`/api/system/info?t=${Date.now()}`, { cache: 'no-store' });
          if (r.ok) {
            window.location.reload();
            return;
          }
        } catch (_err) {
          // Still restarting
        }
        setTimeout(poll, 700);
      };
      poll();
    }, 1000);
  }

  // --- Overlay Alpha Slider ---
  function updateAlphaDisplay(alpha) {
    const clamped = Math.max(0, Math.min(1, Number(alpha)));
    const pct = Math.round(clamped * 100);
    overlayAlphaSlider.value = String(pct);
    overlayAlphaVal.textContent = `${pct} %`;
    overlayAlphaRaw.textContent = clamped.toFixed(2);
    overlayAlphaURL.textContent = `/overlay/timing?alpha=${clamped.toFixed(2)}`;
  }

  function sendOverlayAlpha(alpha, save) {
    return apiCall('POST', '/api/overlay/alpha', {
      card_alpha: Number(alpha.toFixed(2)),
      save: Boolean(save)
    });
  }

  overlayAlphaSlider.addEventListener('pointerdown', () => { isDraggingAlpha = true; });
  overlayAlphaSlider.addEventListener('pointerup', () => { isDraggingAlpha = false; });
  overlayAlphaSlider.addEventListener('input', () => {
    const alpha = parseInt(overlayAlphaSlider.value, 10) / 100;
    updateAlphaDisplay(alpha);
    if (alphaPreviewTimer) clearTimeout(alphaPreviewTimer);
    alphaPreviewTimer = setTimeout(() => {
      sendOverlayAlpha(alpha, false).catch(() => {});
    }, 60);
  });

  document.getElementById('btn-overlay-alpha-save').onclick = async () => {
    const alpha = parseInt(overlayAlphaSlider.value, 10) / 100;
    try {
      await sendOverlayAlpha(alpha, true);
      showToast(`Overlay-Deckkraft ${Math.round(alpha * 100)} % dauerhaft in config.json gespeichert`);
      loadConfig();
    } catch (err) {
      showToast(`Speichern fehlgeschlagen: ${err.message}`, true);
    }
  };

  // --- Snapshot Rendering ---
  function applySnapshot(snap) {
    const now = Date.now();
    if (snap.server_now_ms) {
      clockOffsetMs = now - snap.server_now_ms;
    }
    snapshot = {
      display_state: snap.display_state || 'IDLE',
      camera_mode: snap.camera_mode || 'IDLE_START',
      server_now_ms: snap.server_now_ms || now,
      hold_remaining_ms: snap.hold_remaining_ms || 0,
      hold_total_ms: snap.hold_total_ms || 30000,
      max_concurrent_runners: snap.max_concurrent_runners || 6,
      overlay: snap.overlay || snapshot.overlay,
      daily_best: snap.daily_best || null,
      active_runs: Array.isArray(snap.active_runs) ? snap.active_runs : [],
      session_results: Array.isArray(snap.session_results) ? snap.session_results : []
    };
    holdEndClientMs = snapshot.display_state === 'HOLD' && snapshot.hold_remaining_ms > 0
      ? now + snapshot.hold_remaining_ms
      : 0;

    if (!isDraggingAlpha && snapshot.overlay && typeof snapshot.overlay.card_alpha === 'number') {
      updateAlphaDisplay(snapshot.overlay.card_alpha);
    }

    renderSnapshot();
  }

  function renderSnapshot() {
    kpiDisplay.textContent = snapshot.display_state;
    kpiDisplay.style.color =
      snapshot.display_state === 'ACTIVE' ? '#38bdf8' :
      snapshot.display_state === 'HOLD' ? '#22c55e' : '#f1f5f9';

    kpiCamera.textContent = snapshot.camera_mode;
    kpiCamera.style.color =
      snapshot.camera_mode === 'MULTI_PANORAMA' ? '#f59e0b' :
      snapshot.camera_mode === 'SINGLE_TRACKING' ? '#38bdf8' : '#f1f5f9';

    const count = snapshot.active_runs.length;
    kpiActiveCount.textContent = `${count} / ${snapshot.max_concurrent_runners} aktive Läufer`;

    if (snapshot.daily_best && snapshot.daily_best.formatted_time) {
      kpiBestTime.textContent = snapshot.daily_best.formatted_time;
      kpiBestBib.textContent = `Bib #${snapshot.daily_best.bib} (Lauf #${snapshot.daily_best.run_number || '-'})`;
    } else {
      kpiBestTime.textContent = '—';
      kpiBestBib.textContent = 'Noch kein Lauf heute';
    }

    clockNodes = [];
    if (count === 0) {
      activeRunnersEl.innerHTML = '<div class="muted-empty">Keine Läufer aktiv.</div>';
    } else {
      const frag = document.createDocumentFragment();
      const serverNow = Date.now() - clockOffsetMs;

      for (const ar of snapshot.active_runs) {
        const row = document.createElement('div');
        row.className = 'runner-row';

        const meta = document.createElement('div');
        meta.className = 'runner-meta';

        const bibSpan = document.createElement('span');
        bibSpan.className = 'runner-bib';
        bibSpan.textContent = `#${ar.bib}`;

        const clockSpan = document.createElement('span');
        clockSpan.className = 'runner-clock';
        clockSpan.textContent = formatStopwatch(serverNow - ar.start_epoch_ms);
        clockNodes.push({ el: clockSpan, startEpochMs: ar.start_epoch_ms });

        meta.append(bibSpan, clockSpan);

        const actions = document.createElement('div');
        actions.className = 'runner-actions';

        const btnFinish = document.createElement('button');
        btnFinish.className = 'btn btn-sm btn-success';
        btnFinish.textContent = `Ziel (#${ar.bib})`;
        btnFinish.onclick = () => simulateFinish(ar.bib);

        const btnRestart = document.createElement('button');
        btnRestart.className = 'btn btn-sm btn-secondary';
        btnRestart.textContent = `Re-Start (#${ar.bib})`;
        btnRestart.onclick = () => simulateStart(ar.bib, false);

        const btnTimeout = document.createElement('button');
        btnTimeout.className = 'btn btn-sm btn-warning';
        btnTimeout.textContent = `Timeout (#${ar.bib})`;
        btnTimeout.onclick = () => simulateTimeout(ar.bib);

        actions.append(btnFinish, btnRestart, btnTimeout);
        row.append(meta, actions);
        frag.appendChild(row);
      }
      activeRunnersEl.replaceChildren(frag);
    }

    if (snapshot.session_results.length === 0) {
      sessionResultsEl.innerHTML = '<span class="muted-empty">Noch keine Ergebnisse in dieser Welle.</span>';
    } else {
      sessionResultsEl.innerHTML = snapshot.session_results
        .map((r) => {
          const cls = r.status === 'TIMEOUT' ? 'badge-warn' : 'badge-ok';
          const delta = r.delta_formatted ? ` (${r.delta_formatted})` : '';
          return `<span class="badge ${cls}">#${r.bib}: ${escapeHTML(r.formatted_time)}${escapeHTML(delta)}</span>`;
        })
        .join('');
    }
  }

  function tickClocks() {
    const serverNow = Date.now() - clockOffsetMs;
    for (const item of clockNodes) {
      item.el.textContent = formatStopwatch(serverNow - item.startEpochMs);
    }
    if (snapshot.display_state === 'HOLD' && holdEndClientMs > 0) {
      const remSec = Math.max(0, (holdEndClientMs - Date.now()) / 1000);
      kpiHold.textContent = `Nachlauf: ${remSec.toFixed(1)} s bis IDLE`;
    } else if (snapshot.display_state === 'ACTIVE') {
      kpiHold.textContent = 'L2_TIMING aktiv';
    } else {
      kpiHold.textContent = 'L1_IDLE / Zeitplan aktiv';
    }
    window.requestAnimationFrame(tickClocks);
  }

  // --- System Info, ONVIF Clock & Live Logs ---
  function renderOnvifClock(onvif) {
    if (!onvif) return;
    if (onvif.dry_run) {
      onvifClockMeta.textContent = 'ONVIF Zeitversatz: 0 ms (Dry-Run)';
      return;
    }
    if (onvif.synced) {
      const ms = onvif.clock_offset_ms || 0;
      const sign = ms > 0 ? '+' : '';
      const sec = (ms / 1000).toFixed(2);
      onvifClockMeta.textContent = `ONVIF Zeitversatz: ${sign}${ms} ms (${sign}${sec} s) · Synchronisiert: ${(onvif.synced_at || '').replace('T', ' ').slice(0, 19)}`;
    } else if (onvif.last_error) {
      onvifClockMeta.textContent = `ONVIF Zeitversatz: nicht synchronisiert (${onvif.last_error})`;
    } else {
      onvifClockMeta.textContent = 'ONVIF Zeitversatz: noch nicht synchronisiert (0 ms)';
    }
  }

  async function loadSystemInfo() {
    try {
      const data = await apiCall('GET', '/api/system/info');
      const b = data.build || {};
      buildPill.textContent = `${b.version || 'dev'} (${b.commit || '?'}) · ${b.os || 'linux'}/${b.arch || '?'}`;
      updateBuildMeta.textContent = `Aktiv: ${b.version} (${b.commit}) · ${b.os}/${b.arch} · Binary: ${b.exe_path || '-'}`;
      btnRollback.disabled = !b.backup_exists;
      rollbackHint.textContent = b.backup_exists
        ? 'Vorherige Binary (.bak) vorhanden — 1-Klick-Rollback bereit.'
        : 'Kein Backup (.bak) vorhanden.';
      if (data.onvif) {
        renderOnvifClock(data.onvif);
      }
    } catch (_err) {}
  }

  async function refreshSystemLogs() {
    if (waitingForRestart) return;
    try {
      const data = await apiCall('GET', '/api/system/logs?limit=150');
      const lines = data.lines || [];
      systemLogsPre.textContent = lines.length > 0 ? lines.join('\n') : 'Noch keine Logzeilen im Ringbuffer.';
      systemLogsPre.scrollTop = systemLogsPre.scrollHeight;
    } catch (err) {
      systemLogsPre.textContent = `Logs konnten nicht geladen werden: ${err.message}`;
    }
  }

  document.getElementById('btn-refresh-logs').onclick = refreshSystemLogs;
  chkAutoLogs.onchange = () => {
    if (logsTimer) {
      clearInterval(logsTimer);
      logsTimer = null;
    }
    if (chkAutoLogs.checked) {
      refreshSystemLogs();
      logsTimer = setInterval(refreshSystemLogs, 3000);
    }
  };

  document.getElementById('btn-reset-best').onclick = async () => {
    if (!window.confirm('Tagesbestzeit jetzt zurücksetzen? (Gilt für alle neuen Läufe ab sofort, überlebt Neustarts)')) {
      return;
    }
    try {
      const data = await apiCall('POST', '/api/runs/reset-best');
      if (data.snapshot) applySnapshot(data.snapshot);
      showToast('Tagesbestzeit wurde zurückgesetzt');
    } catch (err) {
      showToast(`Fehler: ${err.message}`, true);
    }
  };

  document.getElementById('btn-onvif-sync-clock').onclick = async () => {
    try {
      const data = await apiCall('POST', '/api/test/onvif/sync-clock');
      renderOnvifClock(data.onvif);
      showToast(`ONVIF-Uhrzeit synchronisiert (${data.onvif?.clock_offset_ms ?? 0} ms)`);
    } catch (err) {
      showToast(`ONVIF Clock-Sync fehlgeschlagen: ${err.message}`, true);
    }
  };

  document.getElementById('btn-daemon-restart').onclick = async () => {
    if (!window.confirm('Daemon jetzt sauber neu starten?')) return;
    try {
      await apiCall('POST', '/api/system/restart');
      startRestartWait('Daemon startet neu… Verbindung wird automatisch wiederhergestellt.');
    } catch (err) {
      showToast(`Neustart fehlgeschlagen: ${err.message}`, true);
    }
  };

  document.getElementById('btn-update-check').onclick = async () => {
    githubReleaseInfo.textContent = 'Prüfe GitHub Release…';
    try {
      const data = await apiCall('GET', '/api/system/update/check');
      const r = data.release || {};
      const dateStr = (r.updated_at || r.published_at || '').replace('T', ' ').replace('Z', ' UTC');
      const sizeMB = r.asset_size ? `${(r.asset_size / (1024 * 1024)).toFixed(1)} MB` : '-';
      const assetBadge = r.asset_found ? `Asset OK (${sizeMB})` : `Asset "${r.asset_name}" FEHLT`;
      const sumBadge = r.has_checksums ? 'SHA256SUMS.txt OK' : 'SHA256SUMS.txt FEHLT';
      githubReleaseInfo.textContent =
        `Repo: ${r.repo} · Tag: ${r.tag_name} (${r.name || '-'}) · Stand: ${dateStr} · ${assetBadge} · ${sumBadge}`;
      showToast(`GitHub Release ${r.tag_name} geprüft`);
    } catch (err) {
      githubReleaseInfo.textContent = `Fehler bei GitHub-Prüfung: ${err.message}`;
      showToast(`Update-Prüfung fehlgeschlagen: ${err.message}`, true);
    }
  };

  document.getElementById('btn-update-github').onclick = async () => {
    if (!window.confirm('Update direkt von GitHub laden, prüfen und Daemon danach neu starten?')) return;
    githubReleaseInfo.textContent = 'Lade Binary & SHA256SUMS.txt, prüfe ELF-Architektur & --version…';
    try {
      const data = await apiCall('POST', '/api/system/update/github');
      const ver = data.result?.installed_version || 'neue Version';
      startRestartWait(`Update installiert (${ver}) — Daemon startet neu…`);
    } catch (err) {
      githubReleaseInfo.textContent = `Update abgebrochen: ${err.message}`;
      showToast(`GitHub-Update fehlgeschlagen: ${err.message}`, true);
    }
  };

  document.getElementById('btn-update-upload').onclick = async () => {
    const file = updateFileInput.files && updateFileInput.files[0];
    if (!file) {
      showToast('Bitte zuerst eine Linux-Binary auswählen', true);
      return;
    }
    if (!window.confirm(`Datei "${file.name}" prüfen und als neue Daemon-Binary installieren?`)) return;

    const formData = new FormData();
    formData.append('file', file);

    try {
      showToast('Upload läuft — prüfe ELF-Architektur & --version…');
      const resp = await fetch('/api/system/update/upload', { method: 'POST', body: formData });
      const data = await resp.json().catch(() => ({}));
      if (!resp.ok || data.ok === false) {
        throw new Error(data.error || `HTTP ${resp.status}`);
      }
      const ver = data.result?.installed_version || file.name;
      startRestartWait(`Upload installiert (${ver}) — Daemon startet neu…`);
    } catch (err) {
      showToast(`Upload abgelehnt: ${err.message}`, true);
    }
  };

  btnRollback.onclick = async () => {
    if (!window.confirm('Wirklich auf die vorherige Binary (.bak) zurückrollen und neu starten?')) return;
    try {
      const data = await apiCall('POST', '/api/system/update/rollback');
      const ver = data.result?.installed_version || 'Backup';
      startRestartWait(`Rollback ausgeführt (${ver}) — Daemon startet neu…`);
    } catch (err) {
      showToast(`Rollback fehlgeschlagen: ${err.message}`, true);
    }
  };

  // --- Expert Settings (config.json) ---
  function setVal(id, val) {
    const el = document.getElementById(id);
    if (!el) return;
    if (el.type === 'checkbox') {
      el.checked = Boolean(val);
    } else {
      el.value = val === undefined || val === null ? '' : String(val);
    }
  }

  function getVal(id) {
    const el = document.getElementById(id);
    if (!el) return '';
    return el.type === 'checkbox' ? el.checked : el.value;
  }

  function parseIntList(str) {
    return String(str)
      .split(',')
      .map((s) => parseInt(s.trim(), 10))
      .filter((n) => !Number.isNaN(n));
  }

  function populateConfigForm(cfg) {
    if (!cfg) return;
    setVal('cfg-serial-enabled', cfg.serial?.enabled);
    setVal('cfg-serial-device', cfg.serial?.device);
    setVal('cfg-serial-baud', cfg.serial?.baud_rate);
    setVal('cfg-serial-start-ch', (cfg.serial?.start_channels || [3]).join(', '));
    setVal('cfg-serial-finish-ch', (cfg.serial?.finish_channels || [4]).join(', '));
    setVal('cfg-serial-reconnect', cfg.serial?.reconnect_interval_seconds);
    setVal('cfg-serial-dtr', cfg.serial?.set_dtr);
    setVal('cfg-serial-rts', cfg.serial?.set_rts);
    setVal('cfg-serial-ack', cfg.serial?.send_ack);
    setVal('cfg-serial-checksum', cfg.serial?.verify_checksum);

    setVal('cfg-timing-timeout', cfg.timing?.runner_timeout_seconds);
    setVal('cfg-timing-hold', cfg.timing?.post_run_hold_seconds);
    setVal('cfg-timing-cam-delay', cfg.timing?.camera_reset_delay_seconds);
    setVal('cfg-timing-min-run', cfg.timing?.min_run_seconds);
    setVal('cfg-timing-max-runners', cfg.timing?.max_concurrent_runners);
    setVal('cfg-timing-ttl', cfg.timing?.recently_finished_ttl_seconds);
    setVal('cfg-timing-restart-bib', cfg.timing?.restart_active_bib);
    setVal('cfg-timing-clear-wave', cfg.timing?.clear_results_on_new_wave);

    setVal('cfg-onvif-endpoint', cfg.onvif?.endpoint);
    setVal('cfg-onvif-user', cfg.onvif?.username);
    setVal('cfg-onvif-pass', cfg.onvif?.password);
    setVal('cfg-onvif-profile', cfg.onvif?.profile_token);
    setVal('cfg-onvif-preset-start', cfg.onvif?.preset_start_token);
    setVal('cfg-onvif-preset-pano', cfg.onvif?.preset_panorama_token);
    setVal('cfg-onvif-timeout', cfg.onvif?.timeout_seconds);
    setVal('cfg-onvif-retries', cfg.onvif?.retry_count);
    setVal('cfg-onvif-dryrun', cfg.onvif?.dry_run);

    setVal('cfg-signage-url', cfg.signage?.base_url);
    setVal('cfg-signage-user', cfg.signage?.username);
    setVal('cfg-signage-pass', cfg.signage?.password);
    setVal('cfg-signage-idle', cfg.signage?.layout_idle);
    setVal('cfg-signage-timing', cfg.signage?.layout_timing);
    setVal('cfg-signage-length', cfg.signage?.layout_timing_length_seconds);
    setVal('cfg-signage-timeout', cfg.signage?.timeout_seconds);
    setVal('cfg-signage-clear-idle', cfg.signage?.use_layout_clear_for_idle);
    setVal('cfg-signage-beep-start', cfg.signage?.beep_on_start);
    setVal('cfg-signage-beep-finish', cfg.signage?.beep_on_finish);
    setVal('cfg-signage-dryrun', cfg.signage?.dry_run);

    setVal('cfg-overlay-alpha', cfg.overlay?.card_alpha);
    setVal('cfg-overlay-border', cfg.overlay?.border_alpha);
    setVal('cfg-overlay-shadow', cfg.overlay?.text_shadow_strength);

    setVal('cfg-updater-repo', cfg.updater?.github_repo);
    setVal('cfg-updater-tag', cfg.updater?.release_tag);
    setVal('cfg-updater-asset', cfg.updater?.asset_name);
    setVal('cfg-updater-token', cfg.updater?.github_token);

    setVal('cfg-web-listen', cfg.web?.listen_addr);
    setVal('cfg-storage-db', cfg.storage?.db_path);
    setVal('cfg-log-level', cfg.logging?.level);
    setVal('cfg-log-file', cfg.logging?.file_path);
    setVal('cfg-log-max-mb', cfg.logging?.max_size_mb);
    setVal('cfg-log-backups', cfg.logging?.max_backups);

    cfgRawTextarea.value = JSON.stringify(cfg, null, 2);
  }

  function readConfigFromForm() {
    const base = currentConfig ? JSON.parse(JSON.stringify(currentConfig)) : {};
    return {
      ...base,
      serial: {
        ...(base.serial || {}),
        enabled: getVal('cfg-serial-enabled'),
        device: getVal('cfg-serial-device').trim(),
        baud_rate: parseInt(getVal('cfg-serial-baud'), 10),
        set_dtr: getVal('cfg-serial-dtr'),
        set_rts: getVal('cfg-serial-rts'),
        send_ack: getVal('cfg-serial-ack'),
        verify_checksum: getVal('cfg-serial-checksum'),
        start_channels: parseIntList(getVal('cfg-serial-start-ch')),
        finish_channels: parseIntList(getVal('cfg-serial-finish-ch')),
        reconnect_interval_seconds: parseInt(getVal('cfg-serial-reconnect'), 10)
      },
      timing: {
        ...(base.timing || {}),
        runner_timeout_seconds: parseInt(getVal('cfg-timing-timeout'), 10),
        post_run_hold_seconds: parseInt(getVal('cfg-timing-hold'), 10),
        camera_reset_delay_seconds: parseInt(getVal('cfg-timing-cam-delay'), 10),
        min_run_seconds: parseFloat(getVal('cfg-timing-min-run')),
        restart_active_bib: getVal('cfg-timing-restart-bib'),
        clear_results_on_new_wave: getVal('cfg-timing-clear-wave'),
        max_concurrent_runners: parseInt(getVal('cfg-timing-max-runners'), 10),
        recently_finished_ttl_seconds: parseInt(getVal('cfg-timing-ttl'), 10)
      },
      signage: {
        ...(base.signage || {}),
        base_url: getVal('cfg-signage-url').trim(),
        username: getVal('cfg-signage-user').trim(),
        password: getVal('cfg-signage-pass'),
        layout_idle: getVal('cfg-signage-idle').trim(),
        layout_timing: getVal('cfg-signage-timing').trim(),
        layout_timing_length_seconds: parseInt(getVal('cfg-signage-length'), 10),
        use_layout_clear_for_idle: getVal('cfg-signage-clear-idle'),
        beep_on_start: getVal('cfg-signage-beep-start'),
        beep_on_finish: getVal('cfg-signage-beep-finish'),
        timeout_seconds: parseInt(getVal('cfg-signage-timeout'), 10),
        dry_run: getVal('cfg-signage-dryrun')
      },
      onvif: {
        ...(base.onvif || {}),
        endpoint: getVal('cfg-onvif-endpoint').trim(),
        username: getVal('cfg-onvif-user').trim(),
        password: getVal('cfg-onvif-pass'),
        profile_token: getVal('cfg-onvif-profile').trim(),
        preset_start_token: getVal('cfg-onvif-preset-start').trim(),
        preset_panorama_token: getVal('cfg-onvif-preset-pano').trim(),
        timeout_seconds: parseInt(getVal('cfg-onvif-timeout'), 10),
        retry_count: parseInt(getVal('cfg-onvif-retries'), 10),
        dry_run: getVal('cfg-onvif-dryrun')
      },
      overlay: {
        card_alpha: parseFloat(getVal('cfg-overlay-alpha')),
        border_alpha: parseFloat(getVal('cfg-overlay-border')),
        text_shadow_strength: parseFloat(getVal('cfg-overlay-shadow'))
      },
      updater: {
        github_repo: getVal('cfg-updater-repo').trim(),
        release_tag: getVal('cfg-updater-tag').trim(),
        asset_name: getVal('cfg-updater-asset').trim(),
        github_token: getVal('cfg-updater-token').trim()
      },
      storage: {
        ...(base.storage || {}),
        db_path: getVal('cfg-storage-db').trim()
      },
      web: {
        ...(base.web || {}),
        listen_addr: getVal('cfg-web-listen').trim()
      },
      logging: {
        ...(base.logging || {}),
        level: getVal('cfg-log-level').trim(),
        file_path: getVal('cfg-log-file').trim(),
        max_size_mb: parseInt(getVal('cfg-log-max-mb'), 10),
        max_backups: parseInt(getVal('cfg-log-backups'), 10)
      }
    };
  }

  async function loadConfig() {
    try {
      const data = await apiCall('GET', '/api/config');
      currentConfig = data.config;
      if (data.config_path) {
        configPathHint.textContent = `Datei: ${data.config_path} (Backup wird automatisch als .bak gespeichert)`;
      }
      populateConfigForm(currentConfig);
      if (currentConfig?.overlay && typeof currentConfig.overlay.card_alpha === 'number') {
        updateAlphaDisplay(currentConfig.overlay.card_alpha);
      }
    } catch (err) {
      showToast(`Konfiguration laden fehlgeschlagen: ${err.message}`, true);
    }
  }

  async function saveConfig(andRestart) {
    let payload;
    try {
      if (activeConfigTab === 'raw') {
        payload = JSON.parse(cfgRawTextarea.value);
      } else {
        payload = readConfigFromForm();
      }
    } catch (err) {
      showToast(`Ungültiges JSON: ${err.message}`, true);
      return;
    }

    try {
      const data = await apiCall('PUT', '/api/config', payload);
      currentConfig = data.config;
      populateConfigForm(currentConfig);

      if (andRestart) {
        await apiCall('POST', '/api/system/restart');
        startRestartWait('Konfiguration gespeichert — Daemon startet neu…');
        return;
      }

      if (data.restart_required) {
        const reasons = (data.restart_reasons || []).join(', ');
        cfgRestartNote.textContent =
          `Gespeichert (inkl. Backup). Für geänderte Felder (${reasons}) ist ein Daemon-Neustart erforderlich.`;
        cfgRestartNote.hidden = false;
        showToast('Konfiguration gespeichert (Neustart empfohlen)');
      } else {
        cfgRestartNote.hidden = true;
        showToast('Konfiguration gespeichert & sofort live übernommen!');
      }
      refreshSignageStatusAndLayouts();
    } catch (err) {
      showToast(`Speichern fehlgeschlagen: ${err.message}`, true);
    }
  }

  btnExpertToggle.onclick = () => {
    const isOpen = !expertBody.hidden;
    expertBody.hidden = isOpen;
    btnExpertToggle.setAttribute('aria-expanded', String(!isOpen));
    expertChevron.textContent = isOpen ? '▸' : '▾';
    if (!isOpen && !currentConfig) {
      loadConfig();
    }
  };

  tabCfgForm.onclick = () => {
    if (activeConfigTab === 'raw') {
      try {
        currentConfig = JSON.parse(cfgRawTextarea.value);
        populateConfigForm(currentConfig);
      } catch (err) {
        showToast(`JSON-Syntaxfehler im Raw-Editor: ${err.message}`, true);
        return;
      }
    }
    activeConfigTab = 'form';
    cfgFormView.hidden = false;
    cfgRawView.hidden = true;
    tabCfgForm.className = 'btn btn-sm btn-primary';
    tabCfgRaw.className = 'btn btn-sm btn-ghost';
  };

  tabCfgRaw.onclick = () => {
    if (activeConfigTab === 'form') {
      currentConfig = readConfigFromForm();
      cfgRawTextarea.value = JSON.stringify(currentConfig, null, 2);
    }
    activeConfigTab = 'raw';
    cfgFormView.hidden = true;
    cfgRawView.hidden = false;
    tabCfgForm.className = 'btn btn-sm btn-ghost';
    tabCfgRaw.className = 'btn btn-sm btn-primary';
  };

  document.getElementById('btn-cfg-reload').onclick = () => {
    loadConfig();
    showToast('Konfiguration neu geladen');
  };
  document.getElementById('btn-cfg-save').onclick = () => saveConfig(false);
  document.getElementById('btn-cfg-save-restart').onclick = () => saveConfig(true);

  // --- Data Refreshers ---
  async function refreshRawLines() {
    if (waitingForRestart) return;
    try {
      const data = await apiCall('GET', '/api/raw-lines?limit=25');
      const st = data.status || {};
      if (!st.enabled) {
        kpiSerial.textContent = 'SIM-MODUS';
        kpiSerial.style.color = '#f59e0b';
      } else if (st.connected) {
        kpiSerial.textContent = 'VERBUNDEN';
        kpiSerial.style.color = '#22c55e';
      } else {
        kpiSerial.textContent = 'GETRENNT';
        kpiSerial.style.color = '#ef4444';
      }
      kpiSerialDetail.textContent = `${st.device || '/dev/ttyACM0'} @ ${st.baud_rate || 9600} · OK:${st.frames_accepted || 0} IGN:${st.frames_ignored || 0} CHK:${st.checksum_errors || 0}`;

      const lines = data.lines || [];
      if (lines.length === 0) {
        rawLinesBody.innerHTML = '<tr><td colspan="4" class="muted-empty">Noch keine Zeilen empfangen.</td></tr>';
        return;
      }
      rawLinesBody.innerHTML = lines
        .map((l) => {
          const badgeCls =
            l.status === 'ACCEPTED' ? 'badge-ok' :
            l.status === 'CHECKSUM_ERR' ? 'badge-err' : 'badge-muted';
          const info = l.reason && l.reason !== 'ok' ? ` (${l.reason})` : '';
          return `<tr>
            <td>${escapeHTML(l.timestamp)}</td>
            <td><span class="badge badge-info">${escapeHTML(l.source || 'serial')}</span></td>
            <td><span class="badge ${badgeCls}">${escapeHTML(l.status)}</span></td>
            <td>${escapeHTML(l.raw)}${escapeHTML(info)}</td>
          </tr>`;
        })
        .join('');
    } catch (_err) {}
  }

  function buildRunsQuery(limit) {
    const params = new URLSearchParams();
    params.set('limit', String(limit));
    if (filterDate.value) params.set('date', filterDate.value);
    if (filterBib.value) params.set('bib', filterBib.value);
    return params.toString();
  }

  async function refreshRuns() {
    exportCSVLink.href = `/api/runs.csv?${buildRunsQuery(1000)}`;
    if (waitingForRestart) return;
    try {
      const data = await apiCall('GET', `/api/runs?${buildRunsQuery(25)}`);
      const runs = data.runs || [];
      if (runs.length === 0) {
        runsBody.innerHTML = '<tr><td colspan="6" class="muted-empty">Keine Läufe gefunden.</td></tr>';
        return;
      }
      runsBody.innerHTML = runs
        .map((r) => {
          const cls =
            r.status === 'FINISH' ? 'badge-ok' :
            r.status === 'TIMEOUT' ? 'badge-warn' : 'badge-err';
          const created = (r.created_at || '').replace('T', ' ').slice(0, 19);
          return `<tr>
            <td>${r.run_number}</td>
            <td><strong>#${r.bib}</strong></td>
            <td style="font-variant-numeric:tabular-nums"><strong>${escapeHTML(r.formatted_time)}</strong></td>
            <td><span class="badge ${cls}">${escapeHTML(r.status)}</span></td>
            <td>${escapeHTML(r.camera_mode || '-')}</td>
            <td>${escapeHTML(created)}</td>
          </tr>`;
        })
        .join('');
    } catch (_err) {}
  }

  async function refreshSignageStatusAndLayouts() {
    try {
      const st = await fetch('/api/signage/status').then((r) => r.json());
      if (st.online) {
        kpiSignage.textContent = st.dry_run ? 'ONLINE (DRY-RUN)' : 'ONLINE';
        kpiSignage.style.color = st.dry_run ? '#f59e0b' : '#22c55e';
      } else {
        kpiSignage.textContent = 'OFFLINE';
        kpiSignage.style.color = '#ef4444';
      }

      const dispSummary = Array.isArray(st.displays) && st.displays.length > 0
        ? st.displays.map((d) => `${d.name || d.id} (${d.width}×${d.height})`).join(', ')
        : st.error || st.base_url;
      kpiSignageDetail.textContent = dispSummary;

      if (st.device) {
        const d = st.device;
        const parts = [];
        if (d.deviceName) parts.push(`Gerät: ${d.deviceName}`);
        if (d.softwareVersion) parts.push(`v${d.softwareVersion}`);
        if (d.currentScreenLayout) parts.push(`Aktiv: ${d.currentScreenLayout}`);
        if (typeof d.cpuTemperature === 'number') parts.push(`CPU: ${d.cpuTemperature.toFixed(1)}°C`);
        if (typeof d.screenBrightness === 'number') {
          parts.push(`Helligkeit: ${d.screenBrightness}%`);
          brightnessSlider.value = String(d.screenBrightness);
          brightnessVal.textContent = `${d.screenBrightness}%`;
        }
        signageDeviceMetaEl.textContent = parts.join(' · ');
      } else {
        signageDeviceMetaEl.textContent = st.error ? `Fehler: ${st.error}` : '';
      }
    } catch (_err) {
      kpiSignage.textContent = 'FEHLER';
      kpiSignage.style.color = '#ef4444';
    }

    try {
      const data = await apiCall('GET', '/api/signage/layouts');
      const layouts = data.layouts || [];
      if (layouts.length === 0) {
        signageLayoutsEl.innerHTML = '<span class="muted-empty">Keine Layouts gemeldet.</span>';
      } else {
        signageLayoutsEl.innerHTML = layouts
          .map((l) => `<span class="badge badge-info">ID ${l.id}: ${escapeHTML(l.name)}</span>`)
          .join('');
      }
    } catch (err) {
      signageLayoutsEl.innerHTML = `<span class="muted-empty">Layouts nicht erreichbar: ${escapeHTML(err.message)}</span>`;
    }
  }

  function refreshScreenshot() {
    const url = `/api/signage/screenshot?t=${Date.now()}`;
    const img = new Image();
    img.onload = () => {
      screenshotImg.src = url;
      screenshotImg.hidden = false;
      screenshotPlaceholder.hidden = true;
    };
    img.onerror = () => {
      screenshotImg.hidden = true;
      screenshotPlaceholder.hidden = false;
      screenshotPlaceholder.textContent = 'Screenshot fehlgeschlagen (slideshow.digital nicht erreichbar).';
    };
    img.src = url;
  }

  // --- Simulation Actions ---
  async function simulateStart(bib, allowIncrement = true) {
    try {
      await apiCall('POST', '/api/sim/start', { bib });
      showToast(`Start #${bib} simuliert`);
      if (allowIncrement && simAutoInc.checked) {
        simBibInput.value = String(bib + 1);
      }
      refreshRawLines();
    } catch (err) {
      showToast(`Fehler: ${err.message}`, true);
    }
  }

  async function simulateFinish(bib) {
    try {
      await apiCall('POST', '/api/sim/finish', { bib });
      showToast(`Ziel #${bib} simuliert`);
      refreshRawLines();
      refreshRuns();
    } catch (err) {
      showToast(`Fehler: ${err.message}`, true);
    }
  }

  async function simulateTimeout(bib) {
    try {
      await apiCall('POST', '/api/sim/timeout', { bib });
      showToast(`Timeout #${bib} ausgelöst`);
      refreshRuns();
    } catch (err) {
      showToast(`Fehler: ${err.message}`, true);
    }
  }

  // --- Button Handlers ---
  document.getElementById('btn-sim-start').onclick = () => {
    const bib = parseInt(simBibInput.value, 10);
    if (!bib || bib <= 0) {
      showToast('Bitte gültige Startnummer (> 0) eingeben', true);
      return;
    }
    simulateStart(bib, true);
  };

  document.getElementById('btn-sim-raw').onclick = async () => {
    const line = simRawInput.value;
    if (!line.trim()) {
      showToast('Bitte Raw-Frame eingeben', true);
      return;
    }
    try {
      const resp = await fetch('/api/sim/raw', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ line })
      });
      const data = await resp.json();
      const f = data.frame || {};
      showToast(`Frame ${f.status || '?'}: ${f.reason || ''}`, f.status === 'CHECKSUM_ERR');
      refreshRawLines();
      refreshRuns();
    } catch (err) {
      showToast(`Fehler: ${err.message}`, true);
    }
  };

  document.querySelectorAll('#sample-buttons .chip-btn').forEach((btn) => {
    btn.onclick = () => {
      simRawInput.value = btn.dataset.raw || '';
      simRawInput.focus();
    };
  });

  document.getElementById('btn-force-reset').onclick = async () => {
    try {
      await apiCall('POST', '/api/sim/reset');
      showToast('Force Reset → IDLE & Preset 1 ausgeführt');
      refreshRuns();
    } catch (err) {
      showToast(`Fehler: ${err.message}`, true);
    }
  };

  // ONVIF buttons
  document.getElementById('btn-onvif-start').onclick = async () => {
    try {
      await apiCall('POST', '/api/test/onvif/preset-start');
      showToast('ONVIF: Start-Preset (1) gesendet');
    } catch (err) {
      showToast(`ONVIF Fehler: ${err.message}`, true);
    }
  };

  document.getElementById('btn-onvif-panorama').onclick = async () => {
    try {
      await apiCall('POST', '/api/test/onvif/preset-panorama');
      showToast('ONVIF: Panorama-Preset (2) gesendet');
    } catch (err) {
      showToast(`ONVIF Fehler: ${err.message}`, true);
    }
  };

  document.getElementById('btn-onvif-presets').onclick = async () => {
    try {
      const data = await apiCall('GET', '/api/test/onvif/presets');
      const presets = data.presets || [];
      if (presets.length === 0) {
        onvifPresetsEl.innerHTML = '<span class="muted-empty">Kamera hat keine Presets gemeldet.</span>';
        return;
      }
      const frag = document.createDocumentFragment();
      for (const p of presets) {
        const btn = document.createElement('button');
        btn.className = 'chip-btn';
        btn.textContent = `[${p.token}] ${p.name || 'Preset'}`;
        btn.onclick = async () => {
          try {
            await apiCall('POST', '/api/test/onvif/preset', { token: p.token });
            showToast(`ONVIF Preset "${p.token}" gesendet`);
          } catch (err) {
            showToast(`ONVIF Fehler: ${err.message}`, true);
          }
        };
        frag.appendChild(btn);
      }
      onvifPresetsEl.replaceChildren(frag);
      showToast(`${presets.length} Kamera-Presets geladen`);
    } catch (err) {
      showToast(`ONVIF Fehler: ${err.message}`, true);
    }
  };

  // Signage buttons
  document.getElementById('btn-signage-refresh').onclick = refreshSignageStatusAndLayouts;

  document.getElementById('btn-layout-idle').onclick = async () => {
    try {
      await apiCall('POST', '/api/test/layout/idle');
      showToast('Signage: L1_IDLE aktiviert');
    } catch (err) {
      showToast(`Signage Fehler: ${err.message}`, true);
    }
  };

  document.getElementById('btn-layout-timing').onclick = async () => {
    try {
      await apiCall('POST', '/api/test/layout/timing');
      showToast('Signage: L2_TIMING aktiviert');
    } catch (err) {
      showToast(`Signage Fehler: ${err.message}`, true);
    }
  };

  document.getElementById('btn-signage-beep').onclick = async () => {
    try {
      await apiCall('POST', '/api/signage/beep');
      showToast('Signage: Beep ausgelöst');
    } catch (err) {
      showToast(`Signage Fehler: ${err.message}`, true);
    }
  };

  brightnessSlider.oninput = () => {
    brightnessVal.textContent = `${brightnessSlider.value}%`;
  };

  document.getElementById('btn-brightness-set').onclick = async () => {
    const val = parseInt(brightnessSlider.value, 10);
    try {
      await apiCall('POST', '/api/signage/brightness', { value: val });
      showToast(`Helligkeit auf ${val}% gesetzt`);
    } catch (err) {
      showToast(`Helligkeit Fehler: ${err.message}`, true);
    }
  };

  document.getElementById('btn-power-on').onclick = async () => {
    try {
      await apiCall('POST', '/api/signage/power', { value: true });
      showToast('Display eingeschaltet');
    } catch (err) {
      showToast(`Screen Power Fehler: ${err.message}`, true);
    }
  };

  document.getElementById('btn-power-off').onclick = async () => {
    try {
      await apiCall('POST', '/api/signage/power', { value: false });
      showToast('Display ausgeschaltet');
    } catch (err) {
      showToast(`Screen Power Fehler: ${err.message}`, true);
    }
  };

  document.getElementById('btn-signage-reload').onclick = async () => {
    try {
      await apiCall('POST', '/api/signage/reload');
      showToast('slideshow.digital App-Reload ausgelöst');
    } catch (err) {
      showToast(`Reload Fehler: ${err.message}`, true);
    }
  };

  document.getElementById('btn-signage-reboot').onclick = async () => {
    if (!window.confirm('Display wirklich komplett neu starten (Reboot)?')) {
      return;
    }
    try {
      await apiCall('POST', '/api/signage/reboot');
      showToast('Display-Reboot ausgelöst!');
    } catch (err) {
      showToast(`Reboot Fehler: ${err.message}`, true);
    }
  };

  document.getElementById('btn-screenshot').onclick = refreshScreenshot;
  chkAutoScreenshot.onchange = () => {
    if (screenshotTimer) {
      clearInterval(screenshotTimer);
      screenshotTimer = null;
    }
    if (chkAutoScreenshot.checked) {
      refreshScreenshot();
      screenshotTimer = setInterval(refreshScreenshot, 5000);
    }
  };

  document.getElementById('btn-refresh-raw').onclick = refreshRawLines;
  document.getElementById('btn-refresh-runs').onclick = refreshRuns;

  // --- WebSocket Connection ---
  function connectWS() {
    const proto = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
    ws = new WebSocket(`${proto}//${window.location.host}/ws`);
    wsPill.textContent = 'WS: Verbinde…';
    wsPill.className = 'pill badge-warn';

    ws.onopen = () => {
      reconnectDelay = 600;
      wsPill.textContent = 'WS: Live';
      wsPill.className = 'pill badge-ok';
    };

    ws.onmessage = (evt) => {
      try {
        const snap = JSON.parse(evt.data);
        applySnapshot(snap);
        refreshRawLines();
        refreshRuns();
      } catch (_err) {}
    };

    ws.onclose = () => {
      wsPill.textContent = 'WS: Getrennt';
      wsPill.className = 'pill badge-err';
      if (!waitingForRestart) {
        setTimeout(connectWS, reconnectDelay);
        reconnectDelay = Math.min(reconnectDelay * 1.6, 5000);
      }
    };

    ws.onerror = () => {
      try { ws.close(); } catch (_err) {}
    };
  }

  // Initial loads
  connectWS();
  loadSystemInfo();
  loadConfig();
  refreshRawLines();
  refreshRuns();
  refreshSystemLogs();
  refreshSignageStatusAndLayouts();
  setInterval(refreshRawLines, 4000);
  window.requestAnimationFrame(tickClocks);
})();
