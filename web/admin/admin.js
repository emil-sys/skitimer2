(() => {
  'use strict';

  const wsPill = document.getElementById('ws-pill');
  const toastEl = document.getElementById('toast');

  const kpiDisplay = document.getElementById('kpi-display');
  const kpiHold = document.getElementById('kpi-hold');
  const kpiCamera = document.getElementById('kpi-camera');
  const kpiActiveCount = document.getElementById('kpi-active-count');
  const kpiSerial = document.getElementById('kpi-serial');
  const kpiSerialDetail = document.getElementById('kpi-serial-detail');
  const kpiSignage = document.getElementById('kpi-signage');
  const kpiSignageDetail = document.getElementById('kpi-signage-detail');

  const simBibInput = document.getElementById('sim-bib');
  const simAutoInc = document.getElementById('sim-auto-inc');
  const activeRunnersEl = document.getElementById('active-runners-list');
  const sessionResultsEl = document.getElementById('session-results-list');
  const simRawInput = document.getElementById('sim-raw-input');

  const onvifPresetsEl = document.getElementById('onvif-presets-list');
  const signageLayoutsEl = document.getElementById('signage-layouts');
  const signageDeviceMetaEl = document.getElementById('signage-device-meta');
  const screenshotImg = document.getElementById('signage-screenshot');
  const screenshotPlaceholder = document.getElementById('screenshot-placeholder');
  const chkAutoScreenshot = document.getElementById('chk-auto-screenshot');

  const brightnessSlider = document.getElementById('brightness-slider');
  const brightnessVal = document.getElementById('brightness-val');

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
    active_runs: [],
    session_results: []
  };
  let clockOffsetMs = 0;
  let holdEndClientMs = 0;
  let clockNodes = [];
  let toastTimer = null;
  let screenshotTimer = null;
  let ws = null;
  let reconnectDelay = 600;

  function showToast(msg, isError = false) {
    toastEl.textContent = msg;
    toastEl.className = isError ? 'toast error' : 'toast';
    toastEl.hidden = false;
    if (toastTimer) clearTimeout(toastTimer);
    toastTimer = setTimeout(() => {
      toastEl.hidden = true;
    }, 3400);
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
      active_runs: Array.isArray(snap.active_runs) ? snap.active_runs : [],
      session_results: Array.isArray(snap.session_results) ? snap.session_results : []
    };
    holdEndClientMs = snapshot.display_state === 'HOLD' && snapshot.hold_remaining_ms > 0
      ? now + snapshot.hold_remaining_ms
      : 0;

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

    // Active runners list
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

    // Session results chips
    if (snapshot.session_results.length === 0) {
      sessionResultsEl.innerHTML = '<span class="muted-empty">Noch keine Ergebnisse in dieser Welle.</span>';
    } else {
      sessionResultsEl.innerHTML = snapshot.session_results
        .map((r) => {
          const cls = r.status === 'TIMEOUT' ? 'badge-warn' : 'badge-ok';
          return `<span class="badge ${cls}">#${r.bib}: ${escapeHTML(r.formatted_time)}</span>`;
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

  // --- Data Refreshers ---

  async function refreshRawLines() {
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
    } catch (err) {
      // silent during background poll
    }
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
    } catch (err) {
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
      setTimeout(connectWS, reconnectDelay);
      reconnectDelay = Math.min(reconnectDelay * 1.6, 5000);
    };

    ws.onerror = () => {
      try { ws.close(); } catch (_err) {}
    };
  }

  // Initial loads
  connectWS();
  refreshRawLines();
  refreshRuns();
  refreshSignageStatusAndLayouts();
  setInterval(refreshRawLines, 4000);
  window.requestAnimationFrame(tickClocks);
})();

