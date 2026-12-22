(() => {
  'use strict';

  const MAX_SLOTS = 6;
  const rootEl = document.documentElement;
  const slotsEl = document.getElementById('slots');

  // Optional URL override: /overlay/timing?alpha=0.45
  const params = new URLSearchParams(window.location.search);
  let urlAlphaOverride = null;
  if (params.has('alpha')) {
    const parsed = parseFloat(params.get('alpha'));
    if (!Number.isNaN(parsed) && parsed >= 0 && parsed <= 1) {
      urlAlphaOverride = parsed;
      rootEl.style.setProperty('--card-alpha', parsed.toFixed(3));
    }
  }

  let state = {
    display_state: 'IDLE',
    camera_mode: 'IDLE_START',
    server_now_ms: Date.now(),
    overlay: {
      card_alpha: 0.58,
      border_alpha: 0.45,
      text_shadow_strength: 0.85
    },
    active_runs: [],
    session_results: []
  };

  let clockOffsetMs = 0;
  let activeTimeNodes = [];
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

  function applyOverlayStyle(overlay) {
    if (!overlay || typeof overlay !== 'object') return;
    if (urlAlphaOverride !== null) {
      rootEl.style.setProperty('--card-alpha', urlAlphaOverride.toFixed(3));
    } else if (typeof overlay.card_alpha === 'number') {
      const a = Math.max(0, Math.min(1, overlay.card_alpha));
      rootEl.style.setProperty('--card-alpha', a.toFixed(3));
    }
    if (typeof overlay.border_alpha === 'number') {
      const b = Math.max(0, Math.min(1, overlay.border_alpha));
      rootEl.style.setProperty('--border-alpha', b.toFixed(3));
    }
    if (typeof overlay.text_shadow_strength === 'number') {
      const s = Math.max(0, Math.min(1, overlay.text_shadow_strength));
      rootEl.style.setProperty('--shadow-alpha', s.toFixed(3));
    }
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
      overlay: snap.overlay || state.overlay,
      active_runs: Array.isArray(snap.active_runs) ? snap.active_runs : [],
      session_results: Array.isArray(snap.session_results) ? snap.session_results : []
    };

    applyOverlayStyle(state.overlay);
    renderCards();
  }

  function renderCards() {
    // Active runners always on top, then freshly finished/timed-out runners, max 6 total.
    const items = [];
    for (const ar of state.active_runs) {
      if (items.length >= MAX_SLOTS) break;
      items.push({ type: 'active', data: ar });
    }
    for (const res of state.session_results) {
      if (items.length >= MAX_SLOTS) break;
      items.push({ type: 'result', data: res });
    }

    const count = items.length;
    slotsEl.className = `slots count-${count}`;
    slotsEl.dataset.count = String(count);
    activeTimeNodes = [];

    if (count === 0) {
      slotsEl.replaceChildren();
      return;
    }

    const frag = document.createDocumentFragment();
    const nowServer = serverNowMs();

    for (const item of items) {
      const card = document.createElement('article');
      card.className = 'card';

      const bibBlock = document.createElement('div');
      bibBlock.className = 'bib-block';

      const bibNum = document.createElement('div');
      bibNum.className = 'bib-num';
      bibNum.textContent = `#${item.data.bib}`;

      const badge = document.createElement('div');
      badge.className = 'status-badge';

      const timeBlock = document.createElement('div');
      timeBlock.className = 'time-block';

      const timeEl = document.createElement('div');
      timeEl.className = 'time-value';

      if (item.type === 'active') {
        card.classList.add('is-active');
        badge.classList.add('active');
        const dot = document.createElement('span');
        dot.className = 'live-dot';
        badge.appendChild(dot);
        badge.appendChild(document.createTextNode('LIVE'));

        const elapsed = Math.max(0, nowServer - item.data.start_epoch_ms);
        timeEl.textContent = formatLiveStopwatch(elapsed);
        activeTimeNodes.push({ el: timeEl, startEpochMs: item.data.start_epoch_ms });
        timeBlock.appendChild(timeEl);
      } else {
        const isTimeout = item.data.status === 'TIMEOUT';
        card.classList.add(isTimeout ? 'is-timeout' : 'is-finish');
        badge.classList.add(isTimeout ? 'timeout' : 'finish');
        badge.textContent = isTimeout ? 'TIMEOUT' : 'ZIEL';
        timeEl.textContent = item.data.formatted_time || (isTimeout ? 'TIMEOUT' : '--:--.--');
        timeBlock.appendChild(timeEl);

        if (!isTimeout && item.data.delta_formatted) {
          const deltaEl = document.createElement('div');
          deltaEl.className = `delta-badge ${item.data.is_new_best ? 'is-best' : 'is-slower'}`;
          deltaEl.textContent = item.data.delta_formatted;
          timeBlock.appendChild(deltaEl);
        }
      }

      bibBlock.appendChild(bibNum);
      bibBlock.appendChild(badge);
      card.appendChild(bibBlock);
      card.appendChild(timeBlock);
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
    window.requestAnimationFrame(tick);
  }

  function connectWS() {
    if (reconnectTimer) {
      clearTimeout(reconnectTimer);
      reconnectTimer = null;
    }

    const proto = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
    const wsURL = `${proto}//${window.location.host}/ws`;

    try {
      ws = new WebSocket(wsURL);
    } catch (_err) {
      scheduleReconnect();
      return;
    }

    ws.onopen = () => {
      reconnectDelayMs = 500;
    };

    ws.onmessage = (evt) => {
      try {
        const snap = JSON.parse(evt.data);
        applySnapshot(snap);
      } catch (_err) {}
    };

    ws.onclose = () => {
      scheduleReconnect();
    };

    ws.onerror = () => {
      try {
        ws.close();
      } catch (_err) {}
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

  fetch('/api/state')
    .then((r) => (r.ok ? r.json() : null))
    .then((data) => {
      if (data && data.snapshot) applySnapshot(data.snapshot);
    })
    .catch(() => {});

  connectWS();
  window.requestAnimationFrame(tick);
})();
