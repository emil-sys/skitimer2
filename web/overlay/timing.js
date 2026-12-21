(() => {
  'use strict';

  const MAX_SLOTS = 6;

  const panelEl = document.getElementById('panel');
  const connDotEl = document.getElementById('conn-dot');
  const modeBadgeEl = document.getElementById('mode-badge');
  const activeCountEl = document.getElementById('active-count');
  const holdBarWrapEl = document.getElementById('hold-bar-wrap');
  const holdBarFillEl = document.getElementById('hold-bar-fill');
  const slotsEl = document.getElementById('slots');

  let state = {
    display_state: 'IDLE',
    camera_mode: 'IDLE_START',
    server_now_ms: Date.now(),
    hold_remaining_ms: 0,
    hold_total_ms: 30000,
    max_concurrent_runners: 6,
    active_runs: [],
    session_results: []
  };

  // Tracks local-clock minus server-clock so stopwatches match server time with zero drift.
  let clockOffsetMs = 0;
  let holdEndClientMs = 0;
  let activeTimeNodes = []; // [{ el, startEpochMs }]

  let ws = null;
  let reconnectDelayMs = 500;
  let reconnectTimer = null;

  function serverNowMs() {
    return Date.now() - clockOffsetMs;
  }

  function formatLiveStopwatch(elapsedMs) {
    if (elapsedMs < 0) elapsedMs = 0;
    const totalCs = Math.floor(elapsedMs / 10);
    const cs = totalCs % 100;
    const totalSec = Math.floor(totalCs / 100);
    const secs = totalSec % 60;
    const mins = Math.floor(totalSec / 60);
    return (
      String(mins).padStart(2, '0') +
      ':' +
      String(secs).padStart(2, '0') +
      '.' +
      String(cs).padStart(2, '0')
    );
  }

  function applySnapshot(snap) {
    const receivedAt = Date.now();
    if (typeof snap.server_now_ms === 'number' && snap.server_now_ms > 0) {
      clockOffsetMs = receivedAt - snap.server_now_ms;
    }

    state = {
      display_state: snap.display_state || 'IDLE',
      camera_mode: snap.camera_mode || 'IDLE_START',
      server_now_ms: snap.server_now_ms || receivedAt,
      hold_remaining_ms: snap.hold_remaining_ms || 0,
      hold_total_ms: snap.hold_total_ms || 30000,
      max_concurrent_runners: snap.max_concurrent_runners || 6,
      active_runs: Array.isArray(snap.active_runs) ? snap.active_runs : [],
      session_results: Array.isArray(snap.session_results) ? snap.session_results : []
    };

    if (state.display_state === 'HOLD' && state.hold_remaining_ms > 0) {
      holdEndClientMs = receivedAt + state.hold_remaining_ms;
    } else {
      holdEndClientMs = 0;
    }

    renderStatic();
  }

  function renderHeader() {
    panelEl.dataset.state = state.display_state;
    panelEl.dataset.camera = state.camera_mode;

    const activeCount = state.active_runs.length;
    const maxCap = state.max_concurrent_runners || MAX_SLOTS;

    modeBadgeEl.className = 'mode-badge';
    if (state.display_state === 'ACTIVE') {
      if (state.camera_mode === 'MULTI_PANORAMA' || activeCount >= 2) {
        modeBadgeEl.textContent = 'MULTI-MODE';
        modeBadgeEl.classList.add('multi');
      } else {
        modeBadgeEl.textContent = 'LIVE';
        modeBadgeEl.classList.add('live');
      }
      activeCountEl.hidden = false;
      activeCountEl.textContent = `${activeCount}/${maxCap}`;
    } else if (state.display_state === 'HOLD') {
      modeBadgeEl.textContent = 'ERGEBNIS';
      modeBadgeEl.classList.add('hold');
      activeCountEl.hidden = true;
    } else {
      modeBadgeEl.textContent = 'BEREIT';
      activeCountEl.hidden = true;
    }

    holdBarWrapEl.classList.toggle('visible', state.display_state === 'HOLD' && holdEndClientMs > 0);
  }

  function renderStatic() {
    renderHeader();

    // Prioritize active runners on top, then recent finished/timeout results, strictly <= 6 slots.
    const items = [];
    for (const ar of state.active_runs) {
      if (items.length >= MAX_SLOTS) break;
      items.push({ type: 'active', data: ar });
    }
    for (const res of state.session_results) {
      if (items.length >= MAX_SLOTS) break;
      items.push({ type: 'result', data: res });
    }

    slotsEl.dataset.count = String(items.length);
    activeTimeNodes = [];

    if (items.length === 0) {
      slotsEl.innerHTML = `
        <div class="empty-state">
          <div class="empty-pulse"></div>
          <div class="empty-title">BEREIT AM START</div>
          <div class="empty-sub">Warte auf Startimpuls…</div>
        </div>`;
      return;
    }

    const frag = document.createDocumentFragment();
    const nowServer = serverNowMs();

    for (const item of items) {
      const card = document.createElement('article');
      card.className = 'card';

      const head = document.createElement('div');
      head.className = 'card-head';

      const bibEl = document.createElement('div');
      bibEl.className = 'bib-pill';
      bibEl.textContent = `#${item.data.bib}`;

      const statusEl = document.createElement('div');
      statusEl.className = 'status-tag';

      const timeEl = document.createElement('div');
      timeEl.className = 'time-value';

      if (item.type === 'active') {
        card.classList.add('is-active');
        statusEl.classList.add('active');
        const dot = document.createElement('span');
        dot.className = 'live-dot';
        statusEl.appendChild(dot);
        statusEl.appendChild(document.createTextNode(items.length === 1 ? 'AUF DER STRECKE' : 'LIVE'));

        const elapsed = Math.max(0, nowServer - item.data.start_epoch_ms);
        timeEl.textContent = formatLiveStopwatch(elapsed);
        activeTimeNodes.push({ el: timeEl, startEpochMs: item.data.start_epoch_ms });
      } else {
        const isTimeout = item.data.status === 'TIMEOUT';
        card.classList.add(isTimeout ? 'is-timeout' : 'is-finish');
        statusEl.classList.add(isTimeout ? 'timeout' : 'finish');
        statusEl.textContent = isTimeout ? 'TIMEOUT' : 'ZIEL';
        timeEl.textContent = item.data.formatted_time || (isTimeout ? 'TIMEOUT' : '--:--.--');
      }

      head.appendChild(bibEl);
      head.appendChild(statusEl);
      card.appendChild(head);
      card.appendChild(timeEl);
      frag.appendChild(card);
    }

    slotsEl.replaceChildren(frag);
  }

  function tick() {
    if (activeTimeNodes.length > 0) {
      const nowServer = serverNowMs();
      for (let i = 0; i < activeTimeNodes.length; i++) {
        const entry = activeTimeNodes[i];
        entry.el.textContent = formatLiveStopwatch(nowServer - entry.startEpochMs);
      }
    }

    if (state.display_state === 'HOLD' && holdEndClientMs > 0 && state.hold_total_ms > 0) {
      const rem = Math.max(0, holdEndClientMs - Date.now());
      const ratio = Math.max(0, Math.min(1, rem / state.hold_total_ms));
      holdBarFillEl.style.transform = `scaleX(${ratio.toFixed(4)})`;
    } else {
      holdBarFillEl.style.transform = 'scaleX(0)';
    }

    window.requestAnimationFrame(tick);
  }

  function connectWS() {
    if (reconnectTimer) {
      clearTimeout(reconnectTimer);
      reconnectTimer = null;
    }

    const proto = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
    const wsURL = `${proto}//${window.location.host}/ws`;

    connDotEl.className = 'conn-dot reconnecting';

    try {
      ws = new WebSocket(wsURL);
    } catch (_err) {
      scheduleReconnect();
      return;
    }

    ws.onopen = () => {
      reconnectDelayMs = 500;
      connDotEl.className = 'conn-dot connected';
    };

    ws.onmessage = (evt) => {
      try {
        const snap = JSON.parse(evt.data);
        applySnapshot(snap);
      } catch (_err) {
        // Ignore malformed frame
      }
    };

    ws.onclose = () => {
      connDotEl.className = 'conn-dot reconnecting';
      scheduleReconnect();
    };

    ws.onerror = () => {
      try {
        ws.close();
      } catch (_err) {
        // Ignore close error
      }
    };
  }

  function scheduleReconnect() {
    if (reconnectTimer) return;
    reconnectTimer = setTimeout(() => {
      reconnectTimer = null;
      connectWS();
    }, reconnectDelayMs);
    reconnectDelayMs = Math.min(reconnectDelayMs * 1.6, 5000);
  }

  // Initial HTTP state fetch as fallback before WS opens, then start WS + rAF loop.
  fetch('/api/state')
    .then((r) => (r.ok ? r.json() : null))
    .then((data) => {
      if (data && data.snapshot) applySnapshot(data.snapshot);
    })
    .catch(() => {});

  connectWS();
  window.requestAnimationFrame(tick);
})();

