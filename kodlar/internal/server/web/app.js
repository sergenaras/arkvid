(() => {
  'use strict';

  const FILTER_CHIPS = [
    { id: 'all', label: 'Tümü' },
    { id: 'resume', label: 'Yarım Kalanlar' },
    { id: 'unwatched', label: 'İzlenmemişler' },
    { id: 'subs', label: 'Altyazılılar' },
    { id: 'long', label: 'Uzun (1 saat+)' },
  ];

  const SPEED_STEPS = [0.75, 1, 1.25, 1.5, 1.75, 2];

  const state = {
    view: 'library',
    navKey: 'home',
    channels: [],
    allVideos: [],
    selectedChannelId: 0,
    activeChip: 'all',
    sortBy: 'archived',
    searchQuery: '',
    searchLang: '',
    currentVideo: null,
    currentCues: [],
    activeCueIdx: -1,
    sideTab: 'transcript',
    theaterMode: false,
    playbackRate: Number(localStorage.getItem('arkvid_speed') || '1') || 1,
    jobs: [],
    transcribeJobs: [],
    currentCheckpoints: [],
    whisperModels: [],
    whisperAvailable: true,
    lastSavedPos: -1,
    lastSavedAt: 0,
    pendingSeekHandler: null,
  };

  // --- DOM Helpers ---
  const $ = (sel) => document.querySelector(sel);
  const $$ = (sel) => Array.from(document.querySelectorAll(sel));

  function el(tag, attrs = {}, ...children) {
    const node = document.createElement(tag);
    for (const [k, v] of Object.entries(attrs)) {
      if (v === undefined || v === null) continue;
      if (k === 'class') node.className = v;
      else if (k === 'text') node.textContent = v;
      else if (k.startsWith('on') && typeof v === 'function') node.addEventListener(k.slice(2), v);
      else node.setAttribute(k, String(v));
    }
    for (const ch of children) {
      if (ch === null || ch === undefined) continue;
      node.append(typeof ch === 'string' ? document.createTextNode(ch) : ch);
    }
    return node;
  }

  // Safely render FTS5 snippet strings containing only <mark>...</mark> without innerHTML.
  function renderMarkedSnippet(raw) {
    const frag = document.createDocumentFragment();
    if (!raw) return frag;
    const parts = raw.split(/(<mark>|<\/mark>)/);
    let inMark = false;
    for (const p of parts) {
      if (p === '<mark>') { inMark = true; continue; }
      if (p === '</mark>') { inMark = false; continue; }
      if (!p) continue;
      if (inMark) {
        const m = document.createElement('mark');
        m.textContent = p;
        frag.append(m);
      } else {
        frag.append(document.createTextNode(p));
      }
    }
    return frag;
  }

  async function api(path, options = {}) {
    const res = await fetch(path, options);
    const data = await res.json().catch(() => ({}));
    if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`);
    return data;
  }

  function formatDuration(sec) {
    const s = Math.max(0, Math.floor(sec || 0));
    const h = Math.floor(s / 3600);
    const m = Math.floor((s % 3600) / 60);
    const rem = s % 60;
    const pad = (n) => String(n).padStart(2, '0');
    return h > 0 ? `${h}:${pad(m)}:${pad(rem)}` : `${pad(m)}:${pad(rem)}`;
  }

  function formatBytes(bytes) {
    if (!bytes) return '0 B';
    const units = ['B', 'KB', 'MB', 'GB', 'TB'];
    let i = 0;
    let val = bytes;
    while (val >= 1024 && i < units.length - 1) {
      val /= 1024;
      i++;
    }
    return `${val.toFixed(i === 0 ? 0 : 1)} ${units[i]}`;
  }

  function formatUploadDate(d) {
    if (!d || d.length !== 8) return d || '';
    return `${d.slice(6, 8)}.${d.slice(4, 6)}.${d.slice(0, 4)}`;
  }

  function getInitials(name) {
    const words = String(name || 'AV').trim().split(/\s+/).filter(Boolean);
    if (!words.length) return 'AV';
    if (words.length === 1) return words[0].slice(0, 2).toUpperCase();
    return (words[0][0] + words[1][0]).toUpperCase();
  }

  // --- Sidebar & Navigation ---
  function setSidebarOpen(open) {
    const sb = $('#sidebar');
    sb.classList.toggle('is-collapsed', !open);
    $('#btn-sidebar-toggle').setAttribute('aria-expanded', open ? 'true' : 'false');
  }

  function syncSidebarActive() {
    $$('.sidebar-link').forEach((btn) => {
      const k = btn.dataset.nav;
      const isAct = (state.view === 'library' && state.selectedChannelId === 0 && k === state.navKey) ||
        (state.view === 'queue' && k === 'queue') ||
        (state.view === 'system' && k === 'system');
      btn.classList.toggle('is-active', isAct);
    });
    $$('.sidebar-channel').forEach((btn) => {
      const cid = Number(btn.dataset.channelId || 0);
      btn.classList.toggle('is-active', state.view === 'library' && state.selectedChannelId === cid && cid > 0);
    });
  }

  function switchView(name) {
    if (state.view === 'player' && name !== 'player') {
      saveWatchProgress({ force: true });
      const videoEl = $('#video-el');
      if (videoEl && !videoEl.paused) videoEl.pause();
    }
    state.view = name;
    $$('.view').forEach((v) => v.classList.toggle('is-active', v.id === `view-${name}`));

    // Auto-collapse sidebar on mobile or when entering watch view for theater space
    if (window.innerWidth <= 960 || name === 'player') {
      setSidebarOpen(false);
    } else {
      setSidebarOpen(true);
    }

    syncSidebarActive();

    if (name === 'library') {
      loadChannels();
      if (state.searchQuery) runSearch();
      else loadVideos();
    } else if (name === 'queue') {
      loadJobs();
    } else if (name === 'system') {
      loadSystemView();
    }
  }

  // --- Version & Stats ---
  async function loadVersion() {
    try {
      const info = await api('/api/version');
      $('#app-version').textContent = `arkvid v${info.version} (${info.os}/${info.arch})`;
    } catch {}
  }

  async function loadStats() {
    try {
      const st = await api('/api/stats');
      const hrs = (st.total_duration_sec / 3600).toFixed(1);
      $('#stat-pill').textContent = `${st.total_videos} video · ${hrs} sa · ${formatBytes(st.total_bytes)}`;

      const sbSum = $('#sidebar-summary');
      if (sbSum) {
        const healthOk = st.corrupted_videos + st.missing_videos === 0;
        const healthEl = el('strong', { text: healthOk ? 'SHA-256 OK' : `${st.corrupted_videos + st.missing_videos} Hata` });
        if (healthOk) healthEl.style.color = 'var(--ok)';
        else healthEl.style.color = 'var(--err)';
        sbSum.replaceChildren(
          el('div', { class: 'sidebar-stat-row' }, el('span', { text: 'Arşiv Boyutu' }), el('strong', { text: formatBytes(st.total_bytes) })),
          el('div', { class: 'sidebar-stat-row' }, el('span', { text: 'Altyazı İndeksi' }), el('strong', { text: `${st.total_cues.toLocaleString('tr-TR')} satır` })),
          el('div', { class: 'sidebar-stat-row' }, el('span', { text: 'Bütünlük' }), healthEl)
        );
      }
      return st;
    } catch {
      $('#stat-pill').textContent = 'Bağlantı yok';
      return null;
    }
  }

  // --- Sidebar Channels & Filter Chips ---
  async function loadChannels() {
    try {
      state.channels = await api('/api/channels');
      const wrap = $('#sidebar-channels');
      wrap.replaceChildren();
      if (!state.channels.length) {
        wrap.append(el('div', { class: 'muted', style: 'padding: 0 0.75rem; font-size: 0.8rem;', text: 'Henüz kanal yok' }));
        return;
      }
      for (const ch of state.channels) {
        wrap.append(el('button', {
          type: 'button',
          class: `sidebar-channel ${state.selectedChannelId === ch.id ? 'is-active' : ''}`,
          'data-channel-id': String(ch.id),
          onclick: () => {
            state.selectedChannelId = ch.id;
            state.activeChip = 'all';
            state.navKey = 'channel';
            state.searchQuery = '';
            $('#search-input').value = '';
            $('#search-clear').hidden = true;
            renderFilterChips();
            switchView('library');
          },
        },
          el('span', { class: 'avatar avatar-sm', text: getInitials(ch.name) }),
          el('span', { class: 'sidebar-channel-name', text: ch.name }),
          el('span', { class: 'sidebar-channel-count', text: String(ch.video_count) })
        ));
      }
      syncSidebarActive();
    } catch (err) {
      console.error('channels error', err);
    }
  }

  function renderFilterChips() {
    const strip = $('#filter-chips');
    strip.replaceChildren();
    for (const ch of FILTER_CHIPS) {
      const isAct = state.activeChip === ch.id && state.selectedChannelId === 0;
      strip.append(el('button', {
        type: 'button',
        class: `chip ${isAct ? 'is-active' : ''}`,
        text: ch.label,
        onclick: () => {
          state.selectedChannelId = 0;
          state.activeChip = ch.id;
          state.navKey = ch.id === 'resume' ? 'resume' : 'home';
          state.searchQuery = '';
          $('#search-input').value = '';
          $('#search-clear').hidden = true;
          renderFilterChips();
          syncSidebarActive();
          renderVideoGrid();
        },
      }));
    }
  }

  async function loadVideos() {
    $('#search-results').hidden = true;
    $('#search-summary').hidden = true;
    $('#video-grid').hidden = false;

    const params = new URLSearchParams({ sort: state.sortBy, limit: '200' });
    if (state.selectedChannelId > 0) params.set('channel_id', String(state.selectedChannelId));

    state.allVideos = await api(`/api/videos?${params}`);
    renderVideoGrid();
  }

  function applyLocalFilter(videos) {
    if (state.activeChip === 'resume') {
      return videos.filter((v) => v.watch_position_sec >= 3 && !v.watched && (v.duration_sec === 0 || v.watch_position_sec < v.duration_sec - 5));
    }
    if (state.activeChip === 'unwatched') {
      return videos.filter((v) => !v.watched && (v.watch_position_sec || 0) < 3);
    }
    if (state.activeChip === 'subs') {
      return videos.filter((v) => v.subtitle_langs && v.subtitle_langs.length > 0);
    }
    if (state.activeChip === 'long') {
      return videos.filter((v) => (v.duration_sec || 0) >= 3600);
    }
    return videos;
  }

  function renderVideoGrid() {
    const banner = $('#active-filter-banner');
    if (state.selectedChannelId > 0) {
      const ch = state.channels.find((c) => c.id === state.selectedChannelId);
      $('#active-filter-text').textContent = `Kanal filtresi: ${ch ? ch.name : '#' + state.selectedChannelId}`;
      banner.hidden = false;
    } else {
      banner.hidden = true;
    }

    const videos = applyLocalFilter(state.allVideos);
    const grid = $('#video-grid');
    grid.replaceChildren();

    if (!videos.length) {
      const hasAny = state.allVideos.length > 0;
      $('#empty-library-title').textContent = hasAny ? 'Bu filtreye uyan video yok' : 'Arşivde henüz video yok';
      $('#empty-library-desc').textContent = hasAny
        ? 'Farklı bir filtre çipi seçebilir veya tüm videolara dönebilirsiniz.'
        : 'İndirme Kuyruğu sekmesinden bir YouTube video, oynatma listesi veya kanal bağlantısı ekleyerek ilk arşivinizi oluşturabilirsiniz.';
      $('#goto-queue-btn').hidden = hasAny;
      $('#empty-library').hidden = false;
      return;
    }
    $('#empty-library').hidden = true;

    for (const v of videos) {
      const thumb = v.thumbnail_file
        ? el('img', { src: `/media/${v.id}/thumb`, alt: v.title, loading: 'lazy' })
        : el('div', { class: 'thumb-placeholder', text: 'MP4' });

      const hasSubs = v.subtitle_langs && v.subtitle_langs.length > 0;
      let progressBar = null;
      if (v.duration_sec > 0 && (v.watch_position_sec >= 3 || v.watched)) {
        const pct = v.watched && v.watch_position_sec < 3
          ? 100
          : Math.min(100, Math.max(2, (v.watch_position_sec / v.duration_sec) * 100));
        const fill = el('div', { class: 'thumb-progress-fill' });
        fill.style.width = `${pct.toFixed(1)}%`;
        progressBar = el('div', { class: 'thumb-progress', 'aria-hidden': 'true' }, fill);
      }

      const subParts = [formatUploadDate(v.upload_date), formatBytes(v.filesize_bytes)].filter(Boolean);
      const subLine = el('div', { class: 'card-sub' }, subParts.join(' · '));
      if (v.watch_position_sec >= 3 && (v.duration_sec === 0 || v.watch_position_sec < v.duration_sec - 5)) {
        subLine.append(' · ', el('span', { class: 'card-resume-accent', text: `Kaldığın yer ${formatDuration(v.watch_position_sec)}` }));
      } else if (v.watched) {
        subLine.append(' · ', el('span', { class: 'card-watched-ok', text: 'İzlendi' }));
      }
      if (v.integrity_status && v.integrity_status !== 'ok') {
        subLine.append(' · ', el('span', { class: 'card-err-badge', text: v.integrity_status.toUpperCase() }));
      }

      const card = el('button', {
        type: 'button',
        class: 'video-card',
        onclick: () => openPlayer(v.id, 0),
      },
        el('div', { class: 'thumb-wrap' },
          thumb,
          el('div', { class: 'thumb-hover-play', 'aria-hidden': 'true', text: '▶' }),
          hasSubs ? el('span', { class: 'thumb-cc-badge', text: 'CC' }) : null,
          el('span', { class: 'duration-tag', text: formatDuration(v.duration_sec) }),
          progressBar
        ),
        el('div', { class: 'yt-card-meta' },
          el('span', { class: 'avatar', text: getInitials(v.uploader_name) }),
          el('div', { class: 'yt-card-text' },
            el('h3', { class: 'card-title', text: v.title }),
            el('div', { class: 'card-channel', text: v.uploader_name }),
            subLine
          )
        )
      );
      grid.append(card);
    }
  }

  // --- Full-Text Search ---
  async function runSearch() {
    const q = state.searchQuery.trim();
    if (!q) {
      loadVideos();
      return;
    }
    $('#search-clear').hidden = false;
    $('#video-grid').hidden = true;
    $('#empty-library').hidden = true;
    $('#active-filter-banner').hidden = true;

    const params = new URLSearchParams({ q, limit: '40' });
    if (state.searchLang) params.set('lang', state.searchLang);

    const hits = await api(`/api/search?${params}`);
    const summary = $('#search-summary');
    summary.hidden = false;
    summary.textContent = `"${q}" için ${hits.length} video eşleşti (başlık, açıklama ve altyazılar tarandı).`;

    const list = $('#search-results');
    list.hidden = false;
    list.replaceChildren();

    if (!hits.length) {
      list.append(el('div', { class: 'empty-state' },
        el('h2', { text: 'Eşleşen sonuç bulunamadı' }),
        el('p', { text: 'Farklı anahtar kelimeler deneyebilir veya dil filtresini "Tümü" yapabilirsiniz.' })
      ));
      return;
    }

    for (const hit of hits) {
      const v = hit.video;
      const thumbNode = v.thumbnail_file
        ? el('img', { src: `/media/${v.id}/thumb`, alt: v.title, loading: 'lazy' })
        : el('div', { class: 'thumb-placeholder', text: 'MP4' });

      const cueNodes = (hit.cue_matches || []).map((cm) => {
        const snippetSpan = el('span');
        snippetSpan.append(renderMarkedSnippet(cm.snippet));
        return el('button', {
          type: 'button',
          class: 'cue-jump',
          onclick: () => openPlayer(v.id, cm.start_sec, cm.lang),
        },
          el('span', { class: 'ts-badge', text: `${formatDuration(cm.start_sec)} (${cm.lang.toUpperCase()})` }),
          snippetSpan
        );
      });

      const metaDiv = hit.meta_snippet ? (() => {
        const p = el('div', { class: 'card-sub' });
        p.append(renderMarkedSnippet(hit.meta_snippet));
        return p;
      })() : null;

      list.append(el('article', { class: 'search-hit' },
        el('button', { type: 'button', class: 'hit-thumb', onclick: () => openPlayer(v.id, 0) },
          el('div', { class: 'thumb-wrap' },
            thumbNode,
            el('span', { class: 'duration-tag', text: formatDuration(v.duration_sec) })
          )
        ),
        el('div', {},
          el('button', { type: 'button', class: 'hit-title-btn', text: v.title, onclick: () => openPlayer(v.id, 0) }),
          el('div', { class: 'card-sub', text: `${v.uploader_name} · ${formatUploadDate(v.upload_date)} · ${formatDuration(v.duration_sec)}` }),
          metaDiv,
          cueNodes.length ? el('div', { class: 'cue-hits' }, ...cueNodes) : null
        )
      ));
    }
  }

  // --- Watch Progress Persistence ---
  function saveWatchProgress({ force = false, beacon = false, overridePos = null, overrideWatched = null } = {}) {
    if (!state.currentVideo) return;
    const videoEl = $('#video-el');
    if (!videoEl) return;

    const v = state.currentVideo.video;
    const dur = Number.isFinite(videoEl.duration) && videoEl.duration > 0 ? videoEl.duration : (v.duration_sec || 0);
    let pos = overridePos !== null ? overridePos : (videoEl.currentTime || 0);
    if (!Number.isFinite(pos) || pos < 0) pos = 0;

    if (overridePos === null && videoEl.readyState < 1) return;

    let watched = overrideWatched !== null ? overrideWatched : v.watched;
    if (overridePos === null && dur >= 30 && pos >= dur - 10) {
      watched = true;
      pos = 0;
    } else if (overridePos === null && pos >= 3) {
      watched = false;
    }

    const now = Date.now();
    if (!force && state.lastSavedPos >= 0 && Math.abs(pos - state.lastSavedPos) < 2 && now - state.lastSavedAt < 4000) {
      return;
    }
    if (!force && now - state.lastSavedAt < 4000) {
      return;
    }

    state.lastSavedPos = pos;
    state.lastSavedAt = now;
    v.watch_position_sec = pos;
    v.watched = watched;

    const payload = JSON.stringify({ position_sec: Math.round(pos * 10) / 10, watched });
    const url = `/api/videos/${v.id}/progress`;

    if (beacon && navigator.sendBeacon) {
      navigator.sendBeacon(url, new Blob([payload], { type: 'application/json' }));
      return;
    }

    fetch(url, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: payload,
      keepalive: true,
    }).catch(() => {});
  }

  // --- YouTube Watch View ---
  function renderPlayerHeaderAndTech(detail) {
    const v = detail.video;
    $('#player-title').textContent = v.title;
    $('#player-avatar').textContent = getInitials(v.uploader_name);
    $('#player-channel-name').textContent = v.uploader_name;
    $('#player-meta').textContent = `Yayın: ${formatUploadDate(v.upload_date)} · Süre: ${formatDuration(v.duration_sec)} · ${formatBytes(v.filesize_bytes)}`;
    $('#player-description').textContent = v.description || 'Açıklama bulunmuyor.';

    const tech = $('#player-tech');
    tech.replaceChildren(
      el('span', { text: `Çözünürlük: ${v.width}×${v.height} (${v.video_codec || 'h264'}/${v.audio_codec || 'aac'})` }),
      el('span', { text: `Boyut: ${formatBytes(v.filesize_bytes)}` }),
      el('span', { text: `Dil: ${v.language || '-'}` }),
      el('span', { text: `Kaynak ID: ${v.source}/${v.source_id}` }),
      el('span', { text: `Klasör: ${v.dir_path}` }),
      v.original_url ? el('span', { text: `Orijinal URL: ${v.original_url}` }) : null
    );
  }

  function setAdminDrawerOpen(open) {
    const drawer = $('#admin-info-drawer');
    const toggleBtn = $('#btn-toggle-admin-info');
    drawer.hidden = !open;
    toggleBtn.setAttribute('aria-expanded', open ? 'true' : 'false');
    toggleBtn.textContent = open ? 'Teknik Bilgi ▴' : 'Teknik Bilgi ▾';
  }

  function setSideTab(tabName) {
    state.sideTab = tabName;
    $$('.side-tab').forEach((t) => {
      const act = t.dataset.sideTab === tabName;
      t.classList.toggle('is-active', act);
      t.setAttribute('aria-selected', act ? 'true' : 'false');
    });
    $('#side-panel-transcript').hidden = tabName !== 'transcript';
    $('#side-panel-upnext').hidden = tabName !== 'upnext';
  }

  function setTheaterMode(enabled) {
    state.theaterMode = enabled;
    $('#player-layout').classList.toggle('is-theater', enabled);
    $('#btn-theater').textContent = enabled ? 'Normal Mod' : 'Sinema Modu';
  }

  function applyPlaybackSpeed(rate) {
    state.playbackRate = rate;
    try { localStorage.setItem('arkvid_speed', String(rate)); } catch {}
    const videoEl = $('#video-el');
    if (videoEl) videoEl.playbackRate = rate;
    const sel = $('#playback-speed');
    if (sel) sel.value = String(rate);
  }

  async function renderUpNext(currentDetail) {
    let pool = state.allVideos;
    if (!pool.length) {
      pool = await api('/api/videos?sort=archived&limit=100').catch(() => []);
      state.allVideos = pool;
    }
    const cur = currentDetail.video;
    const others = pool.filter((v) => v.id !== cur.id);
    // Prioritize same channel first, then remaining archive videos
    others.sort((a, b) => {
      const aSame = a.channel_db_id && a.channel_db_id === cur.channel_db_id ? 1 : 0;
      const bSame = b.channel_db_id && b.channel_db_id === cur.channel_db_id ? 1 : 0;
      return bSame - aSame;
    });

    const wrap = $('#upnext-list');
    wrap.replaceChildren();
    if (!others.length) {
      wrap.append(el('p', { class: 'muted', text: 'Arşivde başka video yok.' }));
      return;
    }
    for (const v of others.slice(0, 40)) {
      const thumb = v.thumbnail_file
        ? el('img', { src: `/media/${v.id}/thumb`, alt: v.title, loading: 'lazy' })
        : el('div', { class: 'thumb-placeholder', text: 'MP4' });

      let bar = null;
      if (v.duration_sec > 0 && (v.watch_position_sec >= 3 || v.watched)) {
        const pct = v.watched && v.watch_position_sec < 3 ? 100 : Math.min(100, (v.watch_position_sec / v.duration_sec) * 100);
        const fill = el('div', { class: 'thumb-progress-fill' });
        fill.style.width = `${pct.toFixed(1)}%`;
        bar = el('div', { class: 'thumb-progress' }, fill);
      }

      wrap.append(el('button', {
        type: 'button',
        class: 'upnext-item',
        onclick: () => openPlayer(v.id, 0),
      },
        el('div', { class: 'thumb-wrap' },
          thumb,
          el('span', { class: 'duration-tag', text: formatDuration(v.duration_sec) }),
          bar
        ),
        el('div', {},
          el('div', { class: 'upnext-title', text: v.title }),
          el('div', { class: 'upnext-meta', text: v.uploader_name }),
          el('div', { class: 'upnext-meta', text: `${formatUploadDate(v.upload_date)} · ${formatBytes(v.filesize_bytes)}` })
        )
      ));
    }
  }

  async function openPlayer(videoId, startSec = 0, preferredLang = '') {
    if (state.view === 'player' && state.currentVideo) {
      saveWatchProgress({ force: true });
    }

    const detail = await api(`/api/videos/${videoId}`);
    state.currentVideo = detail;
    state.activeCueIdx = -1;
    state.lastSavedPos = detail.video.watch_position_sec || 0;
    state.lastSavedAt = Date.now();

    switchView('player');
    setAdminDrawerOpen(false);
    setSideTab('transcript');

    const v = detail.video;
    renderPlayerHeaderAndTech(detail);

    // Setup HTML5 video + multi-language WebVTT tracks
    const videoEl = $('#video-el');
    if (state.pendingSeekHandler) {
      videoEl.removeEventListener('loadedmetadata', state.pendingSeekHandler);
      state.pendingSeekHandler = null;
    }
    videoEl.pause();
    videoEl.replaceChildren();
    videoEl.src = `/media/${v.id}/video`;

    const subs = detail.subtitles || [];
    const defaultLang = preferredLang || (subs.find((s) => s.lang === 'tr')?.lang) || (subs[0]?.lang) || '';

    for (const sub of subs) {
      const track = el('track', {
        kind: 'subtitles',
        srclang: sub.lang,
        label: sub.label || sub.lang.toUpperCase(),
        src: `/media/${v.id}/sub/${encodeURIComponent(sub.lang)}`,
      });
      if (sub.lang === defaultLang) track.default = true;
      videoEl.append(track);
    }

    const canResume = startSec <= 0 && v.watch_position_sec >= 3 && (v.duration_sec === 0 || v.watch_position_sec < v.duration_sec - 5);
    const targetSec = startSec > 0 ? startSec : (canResume ? v.watch_position_sec : 0);

    const resumeBanner = $('#resume-banner');
    if (canResume) {
      $('#resume-text').textContent = `Kaldığın yer: ${formatDuration(v.watch_position_sec)}`;
      resumeBanner.hidden = false;
    } else {
      resumeBanner.hidden = true;
    }

    videoEl.load();
    applyPlaybackSpeed(state.playbackRate);
    if (targetSec > 0) {
      const seekOnce = () => {
        videoEl.currentTime = targetSec;
        videoEl.playbackRate = state.playbackRate;
        if (startSec > 0) videoEl.play().catch(() => {});
        videoEl.removeEventListener('loadedmetadata', seekOnce);
        if (state.pendingSeekHandler === seekOnce) state.pendingSeekHandler = null;
      };
      state.pendingSeekHandler = seekOnce;
      videoEl.addEventListener('loadedmetadata', seekOnce);
    }

    // Chapters
    const chapters = detail.chapters || [];
    const chBox = $('#chapters-box');
    const chList = $('#chapters-list');
    chList.replaceChildren();
    if (chapters.length) {
      chBox.hidden = false;
      for (const ch of chapters) {
        chList.append(el('button', {
          type: 'button',
          class: 'chapter-btn',
          onclick: () => {
            videoEl.currentTime = ch.start_sec;
            videoEl.play().catch(() => {});
          },
        },
          el('span', { class: 'ts-badge', text: formatDuration(ch.start_sec) }),
          el('span', { text: ch.title })
        ));
      }
    } else {
      chBox.hidden = true;
    }

    renderPlayerChecksums(v.integrity_status, detail.checksums || []);
    renderUpNext(detail);

    // Transcript language selector
    const langSel = $('#transcript-lang');
    langSel.replaceChildren();
    $('#transcript-filter').value = '';
    if (!subs.length) {
      langSel.append(el('option', { value: '', text: 'Altyazı Yok' }));
      state.currentCues = [];
      updateExportLinks(v.id, '');
      renderTranscript('');
    } else {
      for (const sub of subs) {
        langSel.append(el('option', { value: sub.lang, text: sub.label || sub.lang.toUpperCase() }));
      }
      langSel.value = defaultLang;
      await loadTranscript(v.id, defaultLang);
    }
    syncPlayerAIProgress();
    loadCurrentVideoCheckpoints(v.id);
    window.scrollTo({ top: 0, behavior: 'instant' });
  }

  function renderPlayerChecksums(status, checksums) {
    const badge = $('#player-integrity-badge');
    badge.className = `status-badge status-${status === 'ok' ? 'ok' : 'err'}`;
    badge.textContent = status === 'ok' ? 'SAĞLAM (SHA-256)' : status.toUpperCase();

    const tbody = $('#player-checksums');
    tbody.replaceChildren();
    for (const cs of checksums) {
      tbody.append(el('tr', {},
        el('td', { text: cs.rel_path }),
        el('td', { text: formatBytes(cs.size_bytes) }),
        el('td', {}, el('code', { text: cs.sha256.slice(0, 16) + '…' })),
        el('td', {}, el('span', { class: `status-badge status-${cs.status === 'ok' ? 'ok' : 'err'}`, text: cs.status }))
      ));
    }
  }

  function updateExportLinks(videoId, lang) {
    const menu = $('#export-sub-menu');
    if (!menu) return;
    menu.open = false;
    if (!videoId || !lang) {
      menu.hidden = true;
      return;
    }
    menu.hidden = false;
    const base = `/api/videos/${videoId}/subtitles/${encodeURIComponent(lang)}/export`;
    $('#export-txt').href = `${base}?format=txt`;
    $('#export-md').href = `${base}?format=md`;
    $('#export-srt').href = `${base}?format=srt`;
    $('#export-vtt').href = `${base}?format=vtt`;
  }

  async function loadTranscript(videoId, lang) {
    updateExportLinks(videoId, lang);
    if (!lang) {
      state.currentCues = [];
      renderTranscript('');
      return;
    }
    state.currentCues = await api(`/api/videos/${videoId}/cues?lang=${encodeURIComponent(lang)}`);
    renderTranscript($('#transcript-filter').value);
  }

  function renderTranscript(filterText) {
    const list = $('#transcript-list');
    list.replaceChildren();
    const f = (filterText || '').trim().toLocaleLowerCase('tr');
    const cues = state.currentCues;

    if (!cues.length) {
      list.append(
        el('p', { class: 'muted', text: 'Bu dilde indekslenmiş altyazı satırı yok.' }),
        el('div', { class: 'empty-transcript-actions' },
          el('button', {
            type: 'button',
            class: 'btn btn-primary btn-sm',
            text: 'Otomatik Transkript Oluştur (Offline AI)',
            onclick: openAISubDialog,
          }),
          el('button', {
            type: 'button',
            class: 'btn btn-ghost btn-sm',
            text: '+ .vtt / .srt Dosyası Yükle',
            onclick: openSubUploadDialog,
          })
        )
      );
      return;
    }

    const videoEl = $('#video-el');
    let count = 0;
    cues.forEach((c, idx) => {
      if (f && !c.text.toLocaleLowerCase('tr').includes(f)) return;
      count++;
      list.append(el('button', {
        type: 'button',
        class: 'cue-row',
        'data-cue-idx': String(idx),
        onclick: () => {
          videoEl.currentTime = c.start_sec;
          videoEl.play().catch(() => {});
        },
      },
        el('span', { class: 'ts-badge', text: formatDuration(c.start_sec) }),
        el('span', { text: c.text })
      ));
    });
    if (count === 0) {
      list.append(el('p', { class: 'muted', text: 'Filtreyle eşleşen satır bulunamadı.' }));
    }
  }

  function syncActiveTranscriptCue() {
    if (state.view !== 'player' || state.sideTab !== 'transcript' || !state.currentCues.length) return;
    const t = $('#video-el').currentTime;
    const idx = state.currentCues.findIndex((c) => t >= c.start_sec && t <= c.end_sec + 0.4);
    if (idx === state.activeCueIdx) return;
    if (state.activeCueIdx >= 0) {
      const prev = $(`.cue-row[data-cue-idx="${state.activeCueIdx}"]`);
      if (prev) prev.classList.remove('is-current');
    }
    state.activeCueIdx = idx;
    if (idx >= 0) {
      const cur = $(`.cue-row[data-cue-idx="${idx}"]`);
      if (cur) {
        cur.classList.add('is-current');
        cur.scrollIntoView({ block: 'nearest' });
      }
    }
  }

  // --- Download Queue & SSE ---
  async function loadJobs() {
    try {
      state.jobs = await api('/api/jobs');
      renderJobs();
    } catch (err) {
      console.error('jobs error', err);
    }
  }

  function upsertJobInState(job) {
    const idx = state.jobs.findIndex((j) => j.id === job.id);
    if (idx >= 0) state.jobs[idx] = job;
    else state.jobs.unshift(job);
    renderJobs();
  }

  function renderJobs() {
    const activeCount = state.jobs.filter((j) => ['queued', 'probing', 'downloading', 'postprocessing'].includes(j.status)).length;
    for (const sel of ['#active-jobs-badge', '#sidebar-jobs-badge']) {
      const badge = $(sel);
      if (badge) {
        badge.textContent = String(activeCount);
        badge.hidden = activeCount === 0;
      }
    }

    const list = $('#jobs-list');
    list.replaceChildren();
    if (!state.jobs.length) {
      list.append(el('p', { class: 'muted', text: 'Henüz indirme işi bulunmuyor.' }));
      return;
    }

    for (const j of state.jobs) {
      const pct = Math.min(100, Math.max(0, Number(j.progress_pct || 0)));
      const actions = [];
      if (j.status === 'failed' || j.status === 'cancelled') {
        actions.push(el('button', {
          type: 'button',
          class: 'btn btn-ghost btn-sm',
          text: 'Yeniden Dene',
          onclick: async () => {
            const updated = await api(`/api/jobs/${j.id}/retry`, { method: 'POST' });
            upsertJobInState(updated);
          },
        }));
      }
      const delLabel = ['downloading', 'probing', 'postprocessing'].includes(j.status) ? 'İptal Et' : 'Sil';
      actions.push(el('button', {
        type: 'button',
        class: 'btn btn-danger btn-sm',
        text: delLabel,
        onclick: async () => {
          await api(`/api/jobs/${j.id}`, { method: 'DELETE' });
          await loadJobs();
        },
      }));

      const fill = el('div', { class: 'progress-fill' });
      fill.style.width = `${pct.toFixed(1)}%`;

      list.append(el('div', { class: 'job-card' },
        el('div', { class: 'job-top' },
          el('div', {},
            el('div', { class: 'job-title', text: j.title || j.url }),
            el('div', { class: 'job-url', text: j.url })
          ),
          el('span', { class: `status-badge status-${j.status}`, text: `${j.status} · ${pct.toFixed(0)}%` })
        ),
        el('div', { class: 'progress-track' }, fill),
        el('div', { class: 'job-foot' },
          el('span', { text: `${j.completed_items}/${j.total_items} öğe · ${j.current_item || 'Bekliyor'} ${j.speed ? `(${j.speed}${j.eta ? ', ETA ' + j.eta : ''})` : ''}` }),
          el('div', { class: 'player-actions' }, ...actions)
        ),
        j.error_msg ? el('div', { class: 'job-err', text: j.error_msg }) : null
      ));
    }
  }

  function connectSSE() {
    const indicator = $('#sse-indicator');
    const es = new EventSource('/api/events');
    es.onopen = () => {
      indicator.classList.add('is-live');
      indicator.title = 'Canlı sunucu bağlantısı aktif';
    };
    es.onerror = () => {
      indicator.classList.remove('is-live');
      indicator.title = 'Yeniden bağlanılıyor…';
    };
    es.addEventListener('job_update', (e) => {
      try {
        const ev = JSON.parse(e.data);
        if (ev.job) upsertJobInState(ev.job);
      } catch {}
    });
    es.addEventListener('video_added', () => {
      loadStats();
      loadChannels();
      if (state.view === 'library' && !state.searchQuery) loadVideos();
    });
    es.addEventListener('transcribe_update', (e) => {
      try {
        const ev = JSON.parse(e.data);
        if (ev.job) handleTranscribeEvent(ev.job, false);
      } catch {}
    });
    es.addEventListener('transcribe_chunk', (e) => {
      try {
        const ev = JSON.parse(e.data);
        if (ev.job) handleTranscribeEvent(ev.job, true);
      } catch {}
    });
    es.addEventListener('model_update', (e) => {
      try {
        const ev = JSON.parse(e.data);
        updateModelStatusUI(ev);
      } catch {}
    });
  }

  // --- Offline AI Transcription (whisper.cpp) ---
  async function loadTranscribeState() {
    try {
      const [mRes, jRes] = await Promise.all([
        api('/api/transcribe/models'),
        api('/api/transcribe/jobs'),
      ]);
      state.whisperAvailable = !!mRes.available;
      state.whisperModels = mRes.models || [];
      state.transcribeJobs = jRes || [];
      renderModelsList();
      syncPlayerAIProgress();
    } catch {}
  }

  function upsertTranscribeJob(job) {
    const idx = state.transcribeJobs.findIndex((j) => j.id === job.id);
    if (idx >= 0) state.transcribeJobs[idx] = job;
    else state.transcribeJobs.unshift(job);
  }

  async function handleTranscribeEvent(job, chunkSaved) {
    upsertTranscribeJob(job);
    syncPlayerAIProgress();

    if (state.view === 'player' && state.currentVideo && state.currentVideo.video.id === job.video_id) {
      if (chunkSaved || job.status === 'completed' || job.status === 'cancelled' || job.status === 'failed') {
        loadCurrentVideoCheckpoints(job.video_id);
      }
      if (chunkSaved || job.status === 'completed') {
        const updated = await api(`/api/videos/${job.video_id}`).catch(() => null);
        if (updated) {
          state.currentVideo = updated;
          renderPlayerChecksums(updated.video.integrity_status, updated.checksums || []);
          const lang = job.resolved_lang || job.lang;
          attachLiveSubtitleTrack(updated, lang);
          await refreshTranscriptDropdown(updated, lang);
        }
        loadStats();
      }
    }
  }

  async function loadCurrentVideoCheckpoints(videoId) {
    try {
      state.currentCheckpoints = await api(`/api/videos/${videoId}/transcribe/checkpoints`);
    } catch {
      state.currentCheckpoints = [];
    }
    syncPlayerAIProgress();
  }

  function attachLiveSubtitleTrack(detail, lang) {
    if (!lang) return;
    const videoEl = $('#video-el');
    if (!videoEl) return;
    const oldTrack = videoEl.querySelector(`track[srclang="${CSS.escape(lang)}"]`);
    if (oldTrack) oldTrack.remove();
    const subInfo = (detail.subtitles || []).find((s) => s.lang === lang);
    const newTrack = el('track', {
      kind: 'subtitles',
      srclang: lang,
      label: (subInfo && subInfo.label) || lang.toUpperCase(),
      src: `/media/${detail.video.id}/sub/${encodeURIComponent(lang)}?t=${Date.now()}`,
    });
    videoEl.append(newTrack);
  }

  async function refreshTranscriptDropdown(detail, selectLang) {
    const langSel = $('#transcript-lang');
    langSel.replaceChildren();
    const subs = detail.subtitles || [];
    if (!subs.length) {
      langSel.append(el('option', { value: '', text: 'Altyazı Yok' }));
      updateExportLinks(detail.video.id, '');
      return;
    }
    for (const sub of subs) {
      langSel.append(el('option', { value: sub.lang, text: sub.label || sub.lang.toUpperCase() }));
    }
    const target = selectLang && subs.some((s) => s.lang === selectLang) ? selectLang : subs[0].lang;
    langSel.value = target;
    await loadTranscript(detail.video.id, target);
  }

  function syncPlayerAIProgress() {
    const box = $('#ai-progress-box');
    const resumeBox = $('#ai-resume-box');
    if (!box) return;
    if (state.view !== 'player' || !state.currentVideo) {
      box.hidden = true;
      if (resumeBox) resumeBox.hidden = true;
      return;
    }
    const vid = state.currentVideo.video.id;
    const job = state.transcribeJobs.find(
      (j) => j.video_id === vid && ['queued', 'downloading_model', 'extracting', 'transcribing'].includes(j.status)
    );
    if (job) {
      box.hidden = false;
      if (resumeBox) resumeBox.hidden = true;
      const pct = Math.min(100, Math.max(0, Number(job.progress_pct || 0)));
      $('#ai-progress-msg').textContent = `${job.message} (${pct.toFixed(0)}%)`;
      $('#ai-progress-fill').style.width = `${pct.toFixed(1)}%`;
      $('#btn-cancel-ai').dataset.jobId = String(job.id);
      return;
    }
    box.hidden = true;

    // Show 1-click Resume banner if an unfinished checkpoint exists on disk
    if (resumeBox) {
      const cp = (state.currentCheckpoints || [])[0];
      if (cp && cp.completed_chunks > 0 && cp.completed_chunks < cp.total_chunks) {
        resumeBox.hidden = false;
        $('#ai-resume-msg').textContent = `Yarım kalan AI transkripti (${cp.lang.toUpperCase()}): Bölüm ${cp.completed_chunks}/${cp.total_chunks} (%${Math.round(cp.percent || 0)})`;
      } else {
        resumeBox.hidden = true;
      }
    }
  }

  async function openAISubDialog() {
    if (!state.currentVideo) return;
    await Promise.all([loadTranscribeState(), loadCurrentVideoCheckpoints(state.currentVideo.video.id)]);
    const sel = $('#ai-model');
    sel.replaceChildren();
    for (const m of state.whisperModels) {
      const status = m.installed ? 'Kurulu — Çevrimdışı Hazır' : `~${m.size_mb} MB (İlk kullanımda indirilir)`;
      const opt = el('option', { value: m.id, text: `${m.name} · ${status}` });
      if (m.recommended) opt.selected = true;
      sel.append(opt);
    }
    const cp = (state.currentCheckpoints || [])[0];
    const vLang = (cp && cp.lang) || (state.currentVideo.video.language || '').toLowerCase();
    const langSel = $('#ai-lang');
    langSel.value = ['tr', 'en', 'de', 'fr', 'es'].includes(vLang) ? vLang : 'tr';
    if (cp && cp.model_id && state.whisperModels.some((m) => m.id === cp.model_id)) {
      sel.value = cp.model_id;
    }

    const cpNotice = $('#ai-checkpoint-notice');
    const restartChk = $('#ai-restart-chk');
    if (restartChk) restartChk.checked = false;
    if (cpNotice) {
      if (cp && cp.completed_chunks > 0 && cp.completed_chunks < cp.total_chunks) {
        $('#ai-checkpoint-text').textContent = `Yarım kalan kayıt bulundu: Bölüm ${cp.completed_chunks}/${cp.total_chunks} (%${Math.round(cp.percent || 0)}, ${cp.lang.toUpperCase()}). Bölüm ${cp.completed_chunks + 1}'den devam edilecek.`;
        cpNotice.hidden = false;
      } else {
        cpNotice.hidden = true;
      }
    }

    const fb = $('#ai-feedback');
    fb.textContent = state.whisperAvailable ? '' : 'Uyarı: whisper-cli bulunamadı.';
    $('#ai-start-btn').disabled = !state.whisperAvailable;
    $('#ai-sub-dialog').showModal();
  }

  function renderModelsList() {
    const list = $('#models-list');
    if (!list) return;
    list.replaceChildren();
    if (!state.whisperModels.length) {
      list.append(el('p', { class: 'muted', text: 'Model listesi alınamadı.' }));
      return;
    }
    for (const m of state.whisperModels) {
      const right = m.installed
        ? el('span', { class: 'status-badge status-ok', text: 'KURULU' })
        : el('button', {
            type: 'button',
            class: 'btn btn-ghost btn-sm',
            'data-model-btn': m.id,
            text: `İndir (~${m.size_mb} MB)`,
            onclick: async (e) => {
              const btn = e.currentTarget;
              btn.disabled = true;
              btn.textContent = 'İndiriliyor…';
              try {
                await api(`/api/transcribe/models/${encodeURIComponent(m.id)}/download`, { method: 'POST' });
              } catch (err) {
                btn.disabled = false;
                btn.textContent = `Hata: ${err.message}`;
              }
            },
          });
      list.append(el('div', { class: 'doctor-item' },
        el('div', {},
          el('strong', { text: `${m.name} (${m.filename})` }),
          el('div', { class: 'muted', text: m.description }),
          el('div', { class: 'muted', 'data-model-status': m.id })
        ),
        right
      ));
    }
  }

  function updateModelStatusUI(ev) {
    const statusEl = $(`[data-model-status="${ev.model_id}"]`);
    if (statusEl) statusEl.textContent = ev.message || '';
    if (ev.percent >= 100 || ev.percent < 0) loadTranscribeState();
  }

  // --- System, Integrity & Doctor ---
  async function loadSystemView() {
    const st = await loadStats();
    if (st) {
      const grid = $('#system-stats');
      const healthLabel = st.corrupted_videos + st.missing_videos === 0 ? 'SAĞLAM' : `${st.corrupted_videos} bozuk / ${st.missing_videos} eksik`;
      grid.replaceChildren(
        statCard('Arşivlenen Video', String(st.total_videos)),
        statCard('Kanal Sayısı', String(st.total_channels)),
        statCard('Toplam Süre', `${(st.total_duration_sec / 3600).toFixed(1)} saat`),
        statCard('Disk Kullanımı', formatBytes(st.total_bytes)),
        statCard('İndeksli Altyazı Satırı', String(st.total_cues)),
        statCard('Bütünlük Durumu', healthLabel)
      );
    }
    await loadDoctor();
    await loadTranscribeState();
    checkForUpdates(false);
  }

  function statCard(label, value) {
    return el('div', { class: 'stat-card' }, el('small', { text: label }), el('strong', { text: value }));
  }

  async function loadDoctor() {
    const rep = await api('/api/doctor');
    const list = $('#doctor-list');
    list.replaceChildren();
    for (const c of rep.checks || []) {
      const statusCls = c.status === 'ok' ? 'ok' : c.status === 'warn' ? 'warn' : 'err';
      list.append(el('div', { class: 'doctor-item' },
        el('div', {},
          el('strong', { text: `${c.name} ${c.version ? '(' + c.version + ')' : ''}` }),
          el('div', { class: 'muted', text: c.message }),
          c.suggestion && c.status !== 'ok' ? el('div', {}, el('code', { text: c.suggestion })) : null
        ),
        el('span', { class: `status-badge status-${statusCls}`, text: c.status })
      ));
    }
  }

  // --- Self-Update (GitHub Releases) ---
  async function checkForUpdates(silent = false) {
    const statusEl = $('#update-status');
    const notesEl = $('#update-notes');
    const actionsEl = $('#update-actions');
    const toolsWrap = $('#update-tools-wrap');
    const toolsChk = $('#opt-update-tools');
    const pill = $('#footer-update-pill');
    if (!silent && statusEl) statusEl.textContent = 'GitHub Releases kontrol ediliyor…';

    try {
      const res = await api('/api/update/check');
      const sbBadge = $('#sidebar-update-badge');

      if (toolsWrap && toolsChk) {
        const hasPortable = !!res.portable_zip_url;
        toolsWrap.hidden = !hasPortable;
        if (hasPortable && res.tools_missing) toolsChk.checked = true;
      }

      if (res.update_available) {
        if (pill) {
          pill.textContent = `Güncelleme var: v${res.latest_version}`;
          pill.hidden = false;
        }
        if (sbBadge) sbBadge.hidden = false;
        if (statusEl) statusEl.textContent = `✓ ${res.message}`;
        if (notesEl) {
          notesEl.textContent = res.release_notes || 'Sürüm notu eklenmemiş.';
          notesEl.hidden = false;
        }
        if (actionsEl) actionsEl.hidden = false;
        const link = $('#update-release-link');
        if (link && res.release_url) link.href = res.release_url;
      } else {
        if (pill) pill.hidden = true;
        if (sbBadge) sbBadge.hidden = true;
        if (!silent && statusEl) statusEl.textContent = `✓ ${res.message}`;
        if (notesEl) notesEl.hidden = true;
        // Still allow refreshing tools/ from latest GitHub release on Windows if user wants
        if (actionsEl) actionsEl.hidden = !(res.portable_zip_url && toolsChk && toolsChk.checked);
      }
    } catch (err) {
      if (!silent && statusEl) statusEl.textContent = `Kontrol edilemedi: ${err.message}`;
    }
  }

  async function applySelfUpdate() {
    const btn = $('#btn-apply-update');
    const statusEl = $('#update-status');
    const includeTools = !!($('#opt-update-tools') && $('#opt-update-tools').checked);
    btn.disabled = true;
    btn.textContent = includeTools ? 'Tam Paket İndiriliyor & Doğrulanıyor…' : 'İndiriliyor & SHA-256 Doğrulanıyor…';
    statusEl.textContent = includeTools
      ? 'GitHub son sürümü + tools/ paketi indiriliyor ve SHA-256 doğrulanıyor…'
      : 'Yeni sürüm indiriliyor ve SHA-256 doğrulaması yapılıyor…';
    try {
      const res = await api('/api/update/apply', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ include_tools: includeTools }),
      });
      statusEl.textContent = `✓ ${res.message} Sunucu yeniden başlatılıyor, sayfa otomatik yenilenecek…`;
      for (let i = 0; i < 30; i++) {
        await new Promise((r) => setTimeout(r, 1000));
        try {
          const ver = await api('/api/version');
          if (ver && ver.version) {
            window.location.reload();
            return;
          }
        } catch {}
      }
      statusEl.textContent = 'Güncelleme tamamlandı; lütfen sayfayı yenileyin.';
    } catch (err) {
      statusEl.textContent = `Güncelleme hatası: ${err.message}`;
      btn.disabled = false;
      btn.textContent = 'Şimdi Güncelle & Yeniden Başlat';
    }
  }

  async function updateYTDLP() {
    const btn = $('#btn-update-ytdlp');
    const statusEl = $('#update-status');
    btn.disabled = true;
    btn.textContent = 'yt-dlp İndiriliyor…';
    try {
      const res = await api('/api/update/ytdlp', { method: 'POST' });
      statusEl.textContent = `✓ ${res.message}`;
      await loadDoctor();
    } catch (err) {
      statusEl.textContent = `yt-dlp güncelleme hatası: ${err.message}`;
    } finally {
      btn.disabled = false;
      btn.textContent = 'yt-dlp Güncelle';
    }
  }

  // --- Dialogs ---
  function installDialogFallback() {
    if ('closedBy' in HTMLDialogElement.prototype) return;
    const outside = (e, dialog) => {
      const r = dialog.getBoundingClientRect();
      return e.clientX < r.left || e.clientX > r.right || e.clientY < r.top || e.clientY > r.bottom;
    };
    for (const dialog of $$('dialog[closedby="any"]')) {
      let pressedOutside = false;
      dialog.addEventListener('pointerdown', (e) => { pressedOutside = outside(e, dialog); });
      dialog.addEventListener('pointerup', (e) => { if (pressedOutside && outside(e, dialog)) dialog.close(); });
    }
  }

  function openDeleteDialog() {
    if (!state.currentVideo) return;
    const v = state.currentVideo.video;
    $('#delete-dialog-msg').textContent = `"${v.title}" (${formatBytes(v.filesize_bytes)}) silinecek.`;
    $('#delete-feedback').textContent = '';
    const confirmBtn = $('#btn-confirm-delete');
    confirmBtn.disabled = false;
    confirmBtn.textContent = 'Evet, Kalıcı Olarak Sil';
    $('#delete-dialog').showModal();
  }

  function openEditDialog() {
    if (!state.currentVideo) return;
    const v = state.currentVideo.video;
    $('#edit-title').value = v.title || '';
    $('#edit-uploader').value = v.uploader_name || '';
    $('#edit-date').value = v.upload_date || '';
    $('#edit-lang').value = v.language || '';
    $('#edit-description').value = v.description || '';
    $('#edit-feedback').textContent = '';
    $('#edit-dialog').showModal();
  }

  function openSubUploadDialog() {
    if (!state.currentVideo) return;
    $('#sub-file-input').value = '';
    $('#sub-content').value = '';
    $('#sub-feedback').textContent = '';
    $('#sub-dialog').showModal();
  }

  // --- YouTube Keyboard Shortcuts ---
  function handleGlobalKeydown(e) {
    const tag = (e.target && e.target.tagName || '').toLowerCase();
    const isTyping = tag === 'input' || tag === 'textarea' || tag === 'select' || (e.target && e.target.isContentEditable);
    if (isTyping || e.metaKey || e.ctrlKey || e.altKey) return;
    if (document.querySelector('dialog[open]')) return;

    if (e.key === '/') {
      e.preventDefault();
      $('#search-input').focus();
      $('#search-input').select();
      return;
    }

    if (state.view !== 'player') return;
    const videoEl = $('#video-el');
    if (!videoEl) return;

    switch (e.key) {
      case ' ':
      case 'k':
      case 'K':
        e.preventDefault();
        if (videoEl.paused) videoEl.play().catch(() => {});
        else videoEl.pause();
        break;
      case 'j':
      case 'J':
        e.preventDefault();
        videoEl.currentTime = Math.max(0, videoEl.currentTime - 10);
        break;
      case 'l':
      case 'L':
        e.preventDefault();
        videoEl.currentTime = Math.min(videoEl.duration || Infinity, videoEl.currentTime + 10);
        break;
      case 'ArrowLeft':
        e.preventDefault();
        videoEl.currentTime = Math.max(0, videoEl.currentTime - 5);
        break;
      case 'ArrowRight':
        e.preventDefault();
        videoEl.currentTime = Math.min(videoEl.duration || Infinity, videoEl.currentTime + 5);
        break;
      case 'm':
      case 'M':
        e.preventDefault();
        videoEl.muted = !videoEl.muted;
        break;
      case 'f':
      case 'F':
        e.preventDefault();
        if (document.fullscreenElement) document.exitFullscreen().catch(() => {});
        else videoEl.requestFullscreen?.().catch(() => {});
        break;
      case 't':
      case 'T':
        e.preventDefault();
        setTheaterMode(!state.theaterMode);
        break;
      case '>': {
        e.preventDefault();
        const idx = SPEED_STEPS.indexOf(state.playbackRate);
        const next = SPEED_STEPS[Math.min(SPEED_STEPS.length - 1, (idx < 0 ? 1 : idx) + 1)];
        applyPlaybackSpeed(next);
        break;
      }
      case '<': {
        e.preventDefault();
        const idx = SPEED_STEPS.indexOf(state.playbackRate);
        const prev = SPEED_STEPS[Math.max(0, (idx < 0 ? 1 : idx) - 1)];
        applyPlaybackSpeed(prev);
        break;
      }
    }
  }

  // --- Wire Events ---
  function init() {
    installDialogFallback();
    renderFilterChips();

    if (window.innerWidth <= 960) setSidebarOpen(false);

    $('#btn-sidebar-toggle').addEventListener('click', () => {
      setSidebarOpen($('#sidebar').classList.contains('is-collapsed'));
    });

    const goHome = () => {
      state.selectedChannelId = 0;
      state.activeChip = 'all';
      state.navKey = 'home';
      state.searchQuery = '';
      $('#search-input').value = '';
      $('#search-clear').hidden = true;
      renderFilterChips();
      switchView('library');
    };

    $('#brand-btn').addEventListener('click', goHome);
    $('#back-to-library').addEventListener('click', () => switchView('library'));
    $('#btn-clear-filter').addEventListener('click', goHome);

    const openQueueAndFocus = () => {
      state.navKey = 'queue';
      switchView('queue');
      setTimeout(() => $('#enqueue-url')?.focus(), 50);
    };
    $('#btn-quick-download').addEventListener('click', openQueueAndFocus);
    $('#goto-queue-btn').addEventListener('click', openQueueAndFocus);

    $$('.sidebar-link').forEach((btn) => {
      btn.addEventListener('click', () => {
        const nav = btn.dataset.nav;
        state.navKey = nav;
        if (nav === 'home') {
          goHome();
        } else if (nav === 'resume') {
          state.selectedChannelId = 0;
          state.activeChip = 'resume';
          state.searchQuery = '';
          $('#search-input').value = '';
          $('#search-clear').hidden = true;
          renderFilterChips();
          switchView('library');
        } else if (nav === 'queue') {
          switchView('queue');
        } else if (nav === 'system') {
          switchView('system');
        }
      });
    });

    $('#search-form').addEventListener('submit', (e) => {
      e.preventDefault();
      state.searchQuery = $('#search-input').value;
      state.searchLang = $('#search-lang').value;
      if (state.view !== 'library') switchView('library');
      else runSearch();
    });

    $('#search-clear').addEventListener('click', () => {
      state.searchQuery = '';
      $('#search-input').value = '';
      $('#search-clear').hidden = true;
      loadVideos();
    });

    $('#sort-select').addEventListener('change', (e) => {
      state.sortBy = e.target.value;
      loadVideos();
    });

    // Watch View Controls
    $('#btn-theater').addEventListener('click', () => setTheaterMode(!state.theaterMode));
    $('#playback-speed').addEventListener('change', (e) => applyPlaybackSpeed(Number(e.target.value) || 1));

    $('#btn-watch-channel').addEventListener('click', () => {
      if (!state.currentVideo || !state.currentVideo.video.channel_db_id) return;
      state.selectedChannelId = state.currentVideo.video.channel_db_id;
      state.activeChip = 'all';
      state.navKey = 'channel';
      state.searchQuery = '';
      $('#search-input').value = '';
      $('#search-clear').hidden = true;
      renderFilterChips();
      switchView('library');
    });

    $$('.side-tab').forEach((btn) => {
      btn.addEventListener('click', () => setSideTab(btn.dataset.sideTab));
    });

    $('#transcript-lang').addEventListener('change', (e) => {
      if (state.currentVideo) loadTranscript(state.currentVideo.video.id, e.target.value);
    });
    $('#transcript-filter').addEventListener('input', (e) => renderTranscript(e.target.value));

    const videoEl = $('#video-el');
    videoEl.addEventListener('timeupdate', () => {
      syncActiveTranscriptCue();
      saveWatchProgress();
    });
    videoEl.addEventListener('pause', () => saveWatchProgress({ force: true }));
    videoEl.addEventListener('seeked', () => saveWatchProgress({ force: true }));
    videoEl.addEventListener('ended', () => {
      $('#resume-banner').hidden = true;
      saveWatchProgress({ force: true, overridePos: 0, overrideWatched: true });
    });

    $('#btn-restart-video').addEventListener('click', () => {
      videoEl.currentTime = 0;
      $('#resume-banner').hidden = true;
      saveWatchProgress({ force: true, overridePos: 0, overrideWatched: false });
      videoEl.play().catch(() => {});
    });

    document.addEventListener('visibilitychange', () => {
      if (document.visibilityState === 'hidden' && state.view === 'player') {
        saveWatchProgress({ force: true, beacon: true });
      }
    });
    window.addEventListener('pagehide', () => {
      if (state.view === 'player') saveWatchProgress({ force: true, beacon: true });
    });
    document.addEventListener('keydown', handleGlobalKeydown);

    $('#btn-toggle-admin-info').addEventListener('click', () => setAdminDrawerOpen($('#admin-info-drawer').hidden));
    $('#btn-close-admin-info').addEventListener('click', () => setAdminDrawerOpen(false));
    $('#btn-edit-video').addEventListener('click', openEditDialog);
    $('#btn-delete-video').addEventListener('click', openDeleteDialog);
    $('#btn-add-sub').addEventListener('click', openSubUploadDialog);

    $('#btn-confirm-delete').addEventListener('click', async () => {
      if (!state.currentVideo) return;
      const vid = state.currentVideo.video.id;
      const btn = $('#btn-confirm-delete');
      const fb = $('#delete-feedback');
      btn.disabled = true;
      btn.textContent = 'Siliniyor…';
      fb.textContent = '';

      // Release the <video> stream first so Windows does not hold an open file lock on video.mp4
      const vEl = $('#video-el');
      vEl.pause();
      vEl.removeAttribute('src');
      vEl.replaceChildren();
      vEl.load();

      try {
        await api(`/api/videos/${vid}`, { method: 'DELETE' });
        state.currentVideo = null;
        $('#delete-dialog').close();
        await Promise.all([loadStats(), loadChannels()]);
        switchView('library');
      } catch (err) {
        fb.textContent = `Silme hatası: ${err.message}`;
        btn.disabled = false;
        btn.textContent = 'Evet, Kalıcı Olarak Sil';
      }
    });
    $('#btn-ai-sub').addEventListener('click', openAISubDialog);
    $('#btn-refresh-models').addEventListener('click', loadTranscribeState);

    $('#btn-cancel-ai').addEventListener('click', async (e) => {
      const id = e.currentTarget.dataset.jobId;
      if (!id) return;
      await api(`/api/transcribe/jobs/${id}`, { method: 'DELETE' }).catch(() => {});
    });

    $('#btn-resume-ai').addEventListener('click', async () => {
      if (!state.currentVideo) return;
      const cp = (state.currentCheckpoints || [])[0];
      if (!cp) return;
      try {
        const job = await api(`/api/videos/${state.currentVideo.video.id}/transcribe`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ lang: cp.lang, model_id: cp.model_id, restart: false }),
        });
        upsertTranscribeJob(job);
        syncPlayerAIProgress();
      } catch (err) {
        console.error('resume ai error', err);
      }
    });

    $('#ai-sub-form').addEventListener('submit', async (e) => {
      e.preventDefault();
      if (!state.currentVideo) return;
      const btn = $('#ai-start-btn');
      const fb = $('#ai-feedback');
      btn.disabled = true;
      fb.textContent = 'Başlatılıyor…';
      try {
        const job = await api(`/api/videos/${state.currentVideo.video.id}/transcribe`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({
            lang: $('#ai-lang').value,
            model_id: $('#ai-model').value,
            restart: !!($('#ai-restart-chk') && $('#ai-restart-chk').checked),
          }),
        });
        upsertTranscribeJob(job);
        syncPlayerAIProgress();
        $('#ai-sub-dialog').close();
      } catch (err) {
        fb.textContent = `Hata: ${err.message}`;
      } finally {
        btn.disabled = false;
      }
    });

    $('#edit-video-form').addEventListener('submit', async (e) => {
      e.preventDefault();
      if (!state.currentVideo) return;
      const btn = $('#edit-save-btn');
      const fb = $('#edit-feedback');
      btn.disabled = true;
      fb.textContent = 'Kaydediliyor…';
      try {
        const updated = await api(`/api/videos/${state.currentVideo.video.id}`, {
          method: 'PATCH',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({
            title: $('#edit-title').value.trim(),
            uploader_name: $('#edit-uploader').value.trim(),
            upload_date: $('#edit-date').value.trim(),
            language: $('#edit-lang').value.trim(),
            description: $('#edit-description').value,
          }),
        });
        state.currentVideo = updated;
        renderPlayerHeaderAndTech(updated);
        renderPlayerChecksums(updated.video.integrity_status, updated.checksums || []);
        $('#edit-dialog').close();
      } catch (err) {
        fb.textContent = `Hata: ${err.message}`;
      } finally {
        btn.disabled = false;
      }
    });

    $('#sub-file-input').addEventListener('change', async (e) => {
      const file = e.target.files && e.target.files[0];
      if (!file) return;
      $('#sub-content').value = await file.text();
    });

    $('#upload-sub-form').addEventListener('submit', async (e) => {
      e.preventDefault();
      if (!state.currentVideo) return;
      const btn = $('#sub-save-btn');
      const fb = $('#sub-feedback');
      btn.disabled = true;
      fb.textContent = 'İndeksleniyor…';
      try {
        const lang = $('#sub-lang').value;
        const res = await api(`/api/videos/${state.currentVideo.video.id}/subtitles`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ lang, content: $('#sub-content').value }),
        });
        const updated = res.detail;
        state.currentVideo = updated;
        renderPlayerChecksums(updated.video.integrity_status, updated.checksums || []);
        attachLiveSubtitleTrack(updated, lang);
        await refreshTranscriptDropdown(updated, lang);
        $('#sub-dialog').close();
      } catch (err) {
        fb.textContent = `Hata: ${err.message}`;
      } finally {
        btn.disabled = false;
      }
    });

    $('#btn-verify-one').addEventListener('click', async () => {
      if (!state.currentVideo) return;
      const btn = $('#btn-verify-one');
      btn.disabled = true;
      btn.textContent = 'Doğrulanıyor…';
      try {
        const rep = await api(`/api/verify/${state.currentVideo.video.id}`, { method: 'POST' });
        const mapped = (rep.files || []).map((f) => ({
          rel_path: f.rel_path,
          size_bytes: f.size_bytes,
          sha256: f.expected_sha256,
          status: f.status,
        }));
        renderPlayerChecksums(rep.status, mapped);
      } finally {
        btn.disabled = false;
        btn.textContent = 'SHA-256 Doğrula';
      }
    });

    $('#btn-open-info').addEventListener('click', async () => {
      if (!state.currentVideo) return;
      const dialog = $('#info-dialog');
      const body = $('#info-dialog-body');
      body.textContent = 'Yükleniyor…';
      dialog.showModal();
      try {
        const data = await api(`/api/videos/${state.currentVideo.video.id}/info`);
        body.textContent = JSON.stringify(data, null, 2);
      } catch (err) {
        body.textContent = `Hata: ${err.message}`;
      }
    });

    $('#enqueue-form').addEventListener('submit', async (e) => {
      e.preventDefault();
      const fb = $('#enqueue-feedback');
      const submitBtn = $('#enqueue-submit');
      fb.textContent = '';
      submitBtn.disabled = true;
      try {
        const job = await api('/api/jobs', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({
            url: $('#enqueue-url').value.trim(),
            max_height: Number($('#opt-height').value) || 1080,
            cookies_from_browser: $('#opt-cookies').value,
            sleep_seconds: Number($('#opt-sleep').value) || 0,
            transcode_fallback: $('#opt-transcode').checked,
          }),
        });
        $('#enqueue-url').value = '';
        fb.textContent = `✓ Kuyruğa eklendi (İş #${job.id})`;
        upsertJobInState(job);
      } catch (err) {
        fb.textContent = `Hata: ${err.message}`;
      } finally {
        submitBtn.disabled = false;
      }
    });

    $('#refresh-jobs-btn').addEventListener('click', loadJobs);
    $('#btn-refresh-doctor').addEventListener('click', loadDoctor);

    $('#btn-verify-all').addEventListener('click', async () => {
      const btn = $('#btn-verify-all');
      const out = $('#verify-output');
      btn.disabled = true;
      out.textContent = 'Tüm arşiv dosyalarının SHA-256 özetleri doğrulanıyor…';
      try {
        const res = await api('/api/verify', { method: 'POST' });
        out.replaceChildren(
          el('p', { text: `Doğrulanan: ${res.checked_videos} | Sağlam: ${res.ok_videos} | Bozuk: ${res.corrupted_videos} | Eksik: ${res.missing_videos}` })
        );
        const bad = (res.reports || []).filter((r) => r.status !== 'ok');
        for (const b of bad) {
          out.append(el('div', { class: 'job-err', text: `[${b.status.toUpperCase()}] #${b.video_id} ${b.title}` }));
        }
        await loadSystemView();
      } catch (err) {
        out.textContent = `Hata: ${err.message}`;
      } finally {
        btn.disabled = false;
      }
    });

    $('#btn-reindex').addEventListener('click', async () => {
      const btn = $('#btn-reindex');
      const out = $('#verify-output');
      btn.disabled = true;
      out.textContent = 'Diskteki arşiv klasörleri taranıp veritabanı yeniden kuruluyor…';
      try {
        const res = await api('/api/reindex', { method: 'POST' });
        out.textContent = `✓ Yeniden indeksleme tamamlandı: ${res.indexed_videos} video indekslendi.`;
        await loadSystemView();
      } catch (err) {
        out.textContent = `Hata: ${err.message}`;
      } finally {
        btn.disabled = false;
      }
    });

    $$('#export-sub-menu .export-item').forEach((a) => {
      a.addEventListener('click', () => { $('#export-sub-menu').open = false; });
    });

    $('#btn-check-update').addEventListener('click', () => checkForUpdates(false));
    $('#btn-apply-update').addEventListener('click', applySelfUpdate);
    $('#btn-update-ytdlp').addEventListener('click', updateYTDLP);
    $('#opt-update-tools').addEventListener('change', (e) => {
      if (e.target.checked) $('#update-actions').hidden = false;
    });
    $('#footer-update-pill').addEventListener('click', () => {
      state.navKey = 'system';
      switchView('system');
      setTimeout(() => $('#update-panel')?.scrollIntoView({ behavior: 'smooth' }), 100);
    });

    connectSSE();
    loadVersion();
    loadStats();
    loadChannels();
    loadVideos();
    loadJobs();
    loadTranscribeState();
    checkForUpdates(true);
  }

  init();
})();
