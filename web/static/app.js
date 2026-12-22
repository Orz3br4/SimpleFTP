'use strict';

const MAX_PARALLEL = 2;
const POLL_MS = 5000;        // listing refresh without a live connection
const POLL_LIVE_MS = 30000;  // with one: changes are pushed, this only catches edits made on the host's disk

const $ = (sel) => document.querySelector(sel);
const state = { path: '', info: null, lastListing: '', loggedIn: false, authRequired: true, lockedUntil: 0 };

// ---------- device identity ----------
//
// Each browser keeps a random key. It is sent only to the host, which turns
// it into the device ID others see, so a reload or reconnect stays the same
// device and nobody else can act as it.

const KEY_STORE = 'simpleftp.deviceKey';
const NAME_STORE = 'simpleftp.deviceName';
let memKey = '';

function deviceKey() {
  let k = '';
  try { k = localStorage.getItem(KEY_STORE) || ''; } catch { /* storage blocked */ }
  if (!/^[A-Za-z0-9_-]{16,64}$/.test(k)) {
    k = memKey;
    if (!k) {
      const b = new Uint8Array(18);
      crypto.getRandomValues(b);
      k = btoa(String.fromCharCode(...b)).replace(/\+/g, '-').replace(/\//g, '_');
      memKey = k;
    }
    try { localStorage.setItem(KEY_STORE, k); } catch { /* keep it for this page only */ }
  }
  return k;
}

function savedName() {
  try { return localStorage.getItem(NAME_STORE) || ''; } catch { return ''; }
}

// ---------- helpers ----------

function fmtSize(n) {
  if (n < 1024) return `${n} B`;
  const units = ['KB', 'MB', 'GB', 'TB'];
  let i = -1;
  do { n /= 1024; i++; } while (n >= 1024 && i < units.length - 1);
  return `${n.toFixed(n < 10 ? 1 : 0)} ${units[i]}`;
}

function fmtTime(iso) {
  const d = new Date(iso);
  return d.toLocaleString('zh-TW', { year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', hour12: false });
}

function encPath(p) { return p.split('/').map(encodeURIComponent).join('/'); }
function joinPath(dir, name) { return dir ? `${dir}/${name}` : name; }

function el(tag, props = {}, ...children) {
  const e = document.createElement(tag);
  Object.assign(e, props);
  for (const c of children) e.append(c);
  return e;
}

function iconFor(name, isDir) {
  if (isDir) return '📁';
  const ext = name.includes('.') ? name.split('.').pop().toLowerCase() : '';
  const map = {
    image: ['jpg', 'jpeg', 'png', 'gif', 'webp', 'heic', 'heif', 'bmp', 'svg'],
    video: ['mp4', 'mov', 'mkv', 'avi', 'webm', 'm4v'],
    audio: ['mp3', 'wav', 'flac', 'm4a', 'aac', 'ogg'],
    archive: ['zip', 'rar', '7z', 'tar', 'gz', 'xz'],
    doc: ['pdf', 'doc', 'docx', 'xls', 'xlsx', 'ppt', 'pptx', 'txt', 'md', 'csv'],
    app: ['exe', 'msi', 'apk', 'dmg', 'ipa'],
  };
  const icons = { image: '🖼️', video: '🎬', audio: '🎵', archive: '🗜️', doc: '📄', app: '⚙️' };
  for (const [k, list] of Object.entries(map)) if (list.includes(ext)) return icons[k];
  return '📄';
}

let toastTimer;
function toast(msg) {
  const t = $('#toast');
  t.textContent = msg;
  t.hidden = false;
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => { t.hidden = true; }, 3500);
}

async function getJSON(url) {
  const r = await fetch(url, { cache: 'no-store' });
  let body = null;
  try { body = await r.json(); } catch { /* not JSON */ }
  if (r.status === 401 && state.loggedIn) showLogin('登入已失效，請重新輸入 PIN 碼');
  if (!r.ok) throw new Error((body && body.error) || `HTTP ${r.status}`);
  return body;
}

async function postJSON(url, data) {
  const r = await fetch(url, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', 'X-Device-Key': deviceKey() },
    body: JSON.stringify(data || {}),
  });
  let body = null;
  try { body = await r.json(); } catch { /* not JSON */ }
  return { status: r.status, ok: r.ok, body: body || {} };
}

// ---------- login ----------

let lockTimer;

function pinFromHash() {
  const m = location.hash.match(/^#\/?pin=(\d{4,12})$/);
  return m ? m[1] : '';
}

function showLogin(msg) {
  state.loggedIn = false;
  $('#app').hidden = true;
  $('#btn-connect').hidden = true;
  $('#btn-logout').hidden = true;
  $('#login').hidden = false;
  $('#file-list').replaceChildren();
  state.lastListing = '';
  wsDisconnect();
  const err = $('#login-error');
  err.textContent = msg || '';
  err.hidden = !msg;
  const input = $('#pin-input');
  input.value = '';
  input.focus();
}

async function enterApp() {
  state.loggedIn = true;
  $('#login').hidden = true;
  $('#app').hidden = false;
  $('#btn-connect').hidden = false;
  $('#btn-logout').hidden = !state.authRequired;
  wsConnect();
  await loadInfo();
  navigate();
}

// login returns true on success; otherwise it shows why on the login form.
async function login(pin) {
  const { ok, status, body } = await postJSON('/api/auth', { pin });
  if (ok) return true;
  const err = $('#login-error');
  err.hidden = false;
  if (status === 429 && body.retryAfter) {
    lockLogin(body.retryAfter);
  } else {
    err.textContent = body.error || `登入失敗（HTTP ${status}）`;
  }
  return false;
}

function lockLogin(secs) {
  const btn = $('#login-btn');
  const err = $('#login-error');
  clearInterval(lockTimer);
  const until = Date.now() + secs * 1000;
  state.lockedUntil = until;
  const tick = () => {
    const left = Math.ceil((until - Date.now()) / 1000);
    if (left <= 0) {
      clearInterval(lockTimer);
      state.lockedUntil = 0;
      btn.disabled = false;
      err.textContent = '可以再試一次了';
      return;
    }
    btn.disabled = true;
    err.textContent = `嘗試次數過多，請在 ${left} 秒後再試`;
  };
  tick();
  lockTimer = setInterval(tick, 1000);
}

async function logout() {
  await postJSON('/api/logout');
  showLogin();
}

// ---------- info ----------

async function loadInfo() {
  try {
    state.info = await getJSON('/api/info');
  } catch { return; }
  const parts = [];
  if (state.info.freeBytes != null) parts.push(`主機可用空間 ${fmtSize(state.info.freeBytes)}`);
  if (state.info.maxUploadBytes > 0) parts.push(`單一檔案上限 ${fmtSize(state.info.maxUploadBytes)}`);
  const n = $('#limit-note');
  n.textContent = parts.join(' · ');
  n.hidden = parts.length === 0;
}

// ---------- file list ----------

function pathFromHash() {
  if (location.hash.includes('pin=')) return '';
  const h = decodeURIComponent(location.hash.replace(/^#\/?/, ''));
  return h.replace(/^\/+|\/+$/g, '');
}

async function loadFiles(quiet = false) {
  try {
    const data = await getJSON(`/api/files?path=${encodeURIComponent(state.path)}`);
    const key = JSON.stringify(data);
    if (quiet && key === state.lastListing) return;
    state.lastListing = key;
    $('#files-error').hidden = true;
    renderFiles(data.entries);
  } catch (err) {
    if (quiet) return;
    $('#file-list').replaceChildren();
    $('#files-empty').hidden = true;
    const e = $('#files-error');
    e.textContent = `無法載入檔案列表：${err.message}`;
    e.hidden = false;
  }
}

function renderBreadcrumb() {
  const nav = $('#breadcrumb');
  nav.replaceChildren();
  nav.append(el('a', { href: '#/', textContent: '🏠 共享資料夾' }));
  let acc = '';
  for (const seg of state.path ? state.path.split('/') : []) {
    acc = joinPath(acc, seg);
    nav.append(el('span', { className: 'sep', textContent: '/' }));
    nav.append(el('a', { href: `#/${encPath(acc)}`, textContent: seg }));
  }
}

function renderFiles(entries) {
  const list = $('#file-list');
  list.replaceChildren();
  $('#files-empty').hidden = entries.length > 0;
  for (const e of entries) {
    const full = joinPath(state.path, e.name);
    const link = e.isDir
      ? el('a', { className: 'name', href: `#/${encPath(full)}`, textContent: e.name })
      : el('a', { className: 'name', href: `/api/download/${encPath(full)}`, textContent: e.name, download: e.name });
    const meta = el('span', { className: 'meta', textContent: e.isDir ? fmtTime(e.modTime) : `${fmtSize(e.size)} · ${fmtTime(e.modTime)}` });
    const item = el('li', { className: e.isDir ? 'dir' : 'file' },
      el('span', { className: 'icon', textContent: iconFor(e.name, e.isDir) }),
      el('div', { className: 'info' }, link, meta));
    if (!e.isDir) {
      item.append(el('a', { className: 'btn small ghost dl', href: `/api/download/${encPath(full)}`, download: e.name, textContent: '⬇ 下載', title: '下載' }));
    }
    list.append(item);
  }
}

function navigate() {
  state.path = pathFromHash();
  state.lastListing = '';
  renderBreadcrumb();
  loadFiles();
}

// ---------- uploads ----------
//
// Files go up in chunks (the server picks the size). Every chunk carries a
// CRC-32 that the server checks. A failed chunk is retried with backoff; if it
// keeps failing, the upload pauses and resumes by itself when the network is
// back. Choosing the same file again later, even after reloading the page,
// continues where it stopped: the server remembers which chunks it has.

const CHUNK_PARALLEL = 3;
const MAX_RETRIES = 6;
const AUTO_RESUME_MS = 15000;

const queue = [];
const items = [];
let active = 0;

class UploadError extends Error {
  // status: HTTP status, 0 = network failure, -1 = stopped on purpose
  constructor(status, message) { super(message); this.status = status; }
}

const CRC_TABLE = (() => {
  const t = new Uint32Array(256);
  for (let n = 0; n < 256; n++) {
    let c = n;
    for (let k = 0; k < 8; k++) c = c & 1 ? 0xEDB88320 ^ (c >>> 1) : c >>> 1;
    t[n] = c >>> 0;
  }
  return t;
})();

// CRC-32 (IEEE), as hex. crypto.subtle is not used because browsers only
// offer it on HTTPS or localhost, not on http://192.168.x.x.
function crc32(bytes) {
  let c = 0xFFFFFFFF;
  for (let i = 0; i < bytes.length; i++) c = CRC_TABLE[(c ^ bytes[i]) & 0xFF] ^ (c >>> 8);
  return ((c ^ 0xFFFFFFFF) >>> 0).toString(16).padStart(8, '0');
}

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

function fmtDuration(secs) {
  if (!isFinite(secs) || secs < 0) return '';
  if (secs < 60) return `${Math.ceil(secs)} 秒`;
  if (secs < 3600) return `${Math.ceil(secs / 60)} 分鐘`;
  return `${(secs / 3600).toFixed(1)} 小時`;
}

// newItem adds a file to the upload queue's list. opts.dir is the shared
// folder to upload into; for a device-to-device transfer opts.transfer is
// {id, index} and opts.label says who it goes to.
function newItem(file, opts) {
  $('#queue').hidden = false;
  const item = {
    file, dir: opts.transfer ? null : opts.dir, transfer: opts.transfer || null,
    status: 'waiting', xhrs: new Set(), inflight: new Map(),
  };
  item.bar = el('div', { className: 'bar' });
  item.text = el('span', { className: 'status', textContent: '等待中' });
  item.pauseBtn = el('button', { className: 'btn small ghost', type: 'button', textContent: '暫停', hidden: true });
  item.pauseBtn.addEventListener('click', () => (item.status === 'paused' ? resume(item) : pause(item)));
  item.cancelBtn = el('button', { className: 'btn small ghost', type: 'button', textContent: '取消' });
  item.cancelBtn.addEventListener('click', () => (item.transfer ? cancelTransfer(item.transfer.id) : cancel(item)));
  item.li = el('li', {},
    el('div', { className: 'row' },
      el('span', { className: 'qname', textContent: opts.label ? `${opts.label} · ${file.name}` : file.name }),
      el('span', { className: 'qsize', textContent: fmtSize(file.size) }),
      item.pauseBtn,
      item.cancelBtn),
    el('div', { className: 'progress' }, item.bar),
    item.text);
  $('#queue-list').append(item.li);
  items.push(item);
  return item;
}

function enqueue(files) {
  if (!state.loggedIn || !files.length) return;
  for (const file of files) {
    // The same file picked again (e.g. to resume after a reload) takes over
    // from an older entry that never finished, so it is not uploaded twice.
    for (const old of items) {
      if (!old.transfer && old.dir === state.path && old.file.name === file.name && old.file.size === file.size &&
          old.file.lastModified === file.lastModified && !['done', 'error'].includes(old.status)) {
        if (old.status === 'waiting') queue.splice(queue.indexOf(old), 1);
        old.cancelled = true;
        stopTransfers(old);
        finish(old, 'error', '已由新選擇的同一個檔案接手');
        old.li.className = 'superseded';
      }
    }
    const item = newItem(file, { dir: state.path });

    const max = state.info && state.info.maxUploadBytes;
    if (max > 0 && file.size > max) {
      finish(item, 'error', `超過大小上限（${fmtSize(max)}）`);
      continue;
    }
    queue.push(item);
  }
  pump();
}

function pump() {
  while (active < MAX_PARALLEL && queue.length) start(queue.shift());
}

function setStatus(item, status, text) {
  item.status = status;
  item.li.className = status;
  if (text != null) item.text.textContent = text;
  item.pauseBtn.hidden = !(status === 'uploading' || status === 'paused');
  item.pauseBtn.textContent = status === 'paused' ? '繼續' : '暫停';
}

async function start(item) {
  active++;
  item.stopped = false;
  item.userPaused = false;
  clearTimeout(item.autoTimer);
  setStatus(item, 'uploading', '準備中…');
  try {
    const saved = await runUpload(item);
    if (item.transfer) {
      finish(item, 'done', '已送到主機');
    } else {
      const renamed = saved.name !== item.file.name ? `（另存為 ${saved.name}）` : '';
      finish(item, 'done', `完成${renamed}`);
    }
  } catch (err) {
    onUploadError(item, err);
  } finally {
    active--;
    pump();
    if (state.loggedIn) {
      if (item.dir === state.path) loadFiles(true);
      if (active === 0 && queue.length === 0) loadInfo(); // refresh free space
    }
  }
}

function onUploadError(item, err) {
  if (item.cancelled) return; // cancel() already reported it
  if (item.userPaused) {
    setStatus(item, 'paused', `已暫停 · ${progressText(item).text}`);
    return;
  }
  if (err.status === 401) {
    finish(item, 'error', '登入已失效，重新輸入 PIN 碼後再選一次檔案即可續傳');
    if (state.loggedIn) showLogin('登入已失效，請重新輸入 PIN 碼');
    return;
  }
  // Network trouble or a temporary server problem: wait and try again.
  if (err.status === 0 || (err.status >= 500 && err.status !== 507)) {
    setStatus(item, 'paused', '連線中斷，網路恢復後會自動繼續…');
    item.autoTimer = setTimeout(() => resume(item), AUTO_RESUME_MS);
    return;
  }
  finish(item, 'error', err.message || '上傳失敗');
}

async function runUpload(item, completeTries = 0) {
  const { file } = item;
  const init = await (item.transfer
    ? postJSON(`/api/transfers/${item.transfer.id}/files/${item.transfer.index}/upload`, { lastModified: file.lastModified })
    : postJSON('/api/uploads', { path: item.dir, name: file.name, size: file.size, lastModified: file.lastModified })
  ).catch(() => { throw new UploadError(0, '無法連線到主機'); });
  if (!init.ok) throw new UploadError(init.status, init.body.error || `失敗（HTTP ${init.status}）`);
  const st = init.body;
  item.id = st.id;
  item.chunkSize = st.chunkSize;
  item.doneBytes = st.receivedBytes;
  item.startBytes = st.receivedBytes;
  item.t0 = performance.now();
  item.note = st.resumed && st.receivedBytes > 0
    ? ` · 續傳（已有 ${((st.receivedBytes / Math.max(file.size, 1)) * 100).toFixed(0)}%）` : '';
  updateProgress(item);

  const pending = [...st.missing];
  let firstError = null;
  const worker = async () => {
    while (pending.length && !item.stopped) {
      const i = pending.shift();
      try {
        await sendChunk(item, i);
      } catch (err) {
        if (!firstError) firstError = err;
        stopTransfers(item);
      }
    }
  };
  await Promise.all(Array.from({ length: Math.min(CHUNK_PARALLEL, pending.length) }, worker));
  if (firstError) throw firstError;
  if (item.stopped) throw new UploadError(-1, '已停止');

  item.text.textContent = '完成中…';
  const res = await postJSON(`/api/uploads/${item.id}/complete`)
    .catch(() => { throw new UploadError(0, '無法連線到主機'); });
  if (res.status === 409 && completeTries < 2) return runUpload(item, completeTries + 1);
  if (!res.ok) throw new UploadError(res.status, res.body.error || `失敗（HTTP ${res.status}）`);
  return res.body;
}

async function sendChunk(item, i) {
  const start = i * item.chunkSize;
  const buf = new Uint8Array(await item.file.slice(start, Math.min(start + item.chunkSize, item.file.size)).arrayBuffer());
  const crc = crc32(buf);
  for (let attempt = 0; ; attempt++) {
    if (item.stopped) throw new UploadError(-1, '已停止');
    try {
      await putChunk(item, `/api/uploads/${item.id}/chunks/${i}`, buf, crc);
      item.doneBytes += buf.length;
      updateProgress(item);
      return;
    } catch (err) {
      // Not worth retrying: stopped, logged out, upload gone, bad request, disk full.
      if ([-1, 400, 401, 404, 507].includes(err.status) || attempt >= MAX_RETRIES) throw err;
      item.text.textContent = `連線不穩，重試中（${attempt + 1}/${MAX_RETRIES}）…`;
      await sleep(Math.min(1000 * 2 ** attempt, 15000));
    }
  }
}

function putChunk(item, url, body, crc) {
  return new Promise((resolve, reject) => {
    const xhr = new XMLHttpRequest();
    item.xhrs.add(xhr);
    const done = () => { item.xhrs.delete(xhr); item.inflight.delete(xhr); };
    xhr.upload.onprogress = (e) => { item.inflight.set(xhr, e.loaded); updateProgress(item); };
    xhr.onload = () => {
      done();
      if (xhr.status >= 200 && xhr.status < 300) return resolve();
      let msg = '';
      try { msg = JSON.parse(xhr.responseText).error; } catch { /* ignore */ }
      reject(new UploadError(xhr.status, msg || `失敗（HTTP ${xhr.status}）`));
    };
    xhr.onerror = () => { done(); reject(new UploadError(0, '連線中斷')); };
    xhr.onabort = () => { done(); reject(new UploadError(-1, '已停止')); };
    xhr.open('PUT', url);
    xhr.setRequestHeader('X-Chunk-CRC32', crc);
    xhr.send(body);
  });
}

function progressText(item) {
  const size = item.file.size;
  const inflight = [...item.inflight.values()].reduce((a, b) => a + b, 0);
  const loaded = Math.min(size, (item.doneBytes || 0) + inflight);
  const pct = size ? (loaded / size) * 100 : 100;
  return { loaded, pct, text: `${pct.toFixed(pct < 10 ? 1 : 0)}%` };
}

function updateProgress(item) {
  if (item.status !== 'uploading') return;
  const p = progressText(item);
  item.bar.style.width = `${p.pct.toFixed(1)}%`;
  const secs = (performance.now() - item.t0) / 1000;
  const sent = p.loaded - item.startBytes;
  let extra = '';
  if (secs > 0.5 && sent > 0) {
    const rate = sent / secs;
    extra = ` · ${fmtSize(rate)}/s`;
    const eta = fmtDuration((item.file.size - p.loaded) / rate);
    if (eta && p.pct < 100) extra += ` · 剩約 ${eta}`;
  }
  item.text.textContent = `${p.text}${extra}${item.note || ''}`;
}

function stopTransfers(item) {
  item.stopped = true;
  for (const xhr of [...item.xhrs]) xhr.abort();
}

function pause(item) {
  if (item.status !== 'uploading') return;
  item.userPaused = true;
  stopTransfers(item);
}

function resume(item) {
  clearTimeout(item.autoTimer);
  if (item.status !== 'paused' || !state.loggedIn) return;
  setStatus(item, 'waiting', '等待中');
  queue.unshift(item);
  pump();
}

async function cancel(item) {
  clearTimeout(item.autoTimer);
  if (item.status === 'done' || item.status === 'error') return;
  if (item.status === 'waiting') {
    const i = queue.indexOf(item);
    if (i >= 0) queue.splice(i, 1);
  }
  item.cancelled = true;
  stopTransfers(item);
  finish(item, 'error', '已取消');
  if (item.id) fetch(`/api/uploads/${item.id}`, { method: 'DELETE' }).catch(() => {});
}

function finish(item, status, msg) {
  if (item.status === 'done' || item.status === 'error') return;
  clearTimeout(item.autoTimer);
  setStatus(item, status, msg);
  item.pauseBtn.hidden = true;
  item.cancelBtn.hidden = true;
  if (status === 'done') item.bar.style.width = '100%';
}

function clearFinished() {
  for (let i = items.length - 1; i >= 0; i--) {
    if (items[i].status === 'done' || items[i].status === 'error') {
      items[i].li.remove();
      items.splice(i, 1);
    }
  }
  if (!items.length) $('#queue').hidden = true;
}

// Paused by a network drop: pick up again as soon as the browser is back online.
window.addEventListener('online', () => {
  for (const it of items) if (it.status === 'paused' && !it.userPaused) resume(it);
});

// ---------- drag & drop ----------

function filesFromDrop(dt) {
  const files = [];
  let skippedDirs = 0;
  if (dt.items && dt.items.length) {
    for (const it of dt.items) {
      if (it.kind !== 'file') continue;
      const entry = it.webkitGetAsEntry && it.webkitGetAsEntry();
      if (entry && entry.isDirectory) { skippedDirs++; continue; }
      const f = it.getAsFile();
      if (f) files.push(f);
    }
  } else {
    files.push(...dt.files);
  }
  if (skippedDirs) toast(`目前不支援上傳資料夾，已略過 ${skippedDirs} 個資料夾`);
  return files;
}

function setupDragDrop() {
  const overlay = $('#drop-overlay');
  let depth = 0;
  const hasFiles = (e) => e.dataTransfer && [...e.dataTransfer.types].includes('Files');
  window.addEventListener('dragenter', (e) => { if (!hasFiles(e)) return; e.preventDefault(); depth++; overlay.hidden = false; });
  window.addEventListener('dragleave', (e) => { if (!hasFiles(e)) return; depth = Math.max(0, depth - 1); if (!depth) overlay.hidden = true; });
  window.addEventListener('dragover', (e) => { if (hasFiles(e)) e.preventDefault(); });
  window.addEventListener('drop', (e) => {
    if (!hasFiles(e)) return;
    e.preventDefault();
    depth = 0;
    overlay.hidden = true;
    for (const li of document.querySelectorAll('.device-list li.drag-over')) li.classList.remove('drag-over');
    // Dropped on a device: send it there instead of into the shared folder.
    const dev = e.target.closest && e.target.closest('.device-list li[data-id]');
    if (dev) {
      sendFiles(dev.dataset.id, filesFromDrop(e.dataTransfer));
      return;
    }
    enqueue(filesFromDrop(e.dataTransfer));
  });
}

// ---------- live connection ----------
//
// A WebSocket to the host pushes who is online, new files in the shared
// folder and transfer events. It reconnects by itself; meanwhile the file
// list falls back to polling.

const rt = { ws: null, live: false, retry: 0, timer: 0, me: null, devices: [], lastPoll: 0, pongTimer: 0, infoTimer: 0, sendTo: '' };

function wsConnect() {
  if (!state.loggedIn || rt.ws) return;
  clearTimeout(rt.timer);
  const ws = new WebSocket(`${location.protocol === 'https:' ? 'wss' : 'ws'}://${location.host}/api/ws`);
  rt.ws = ws;
  ws.onopen = () => {
    ws.send(JSON.stringify({ type: 'hello', key: deviceKey(), name: savedName(), touch: navigator.maxTouchPoints > 1 }));
  };
  ws.onmessage = (e) => {
    if (rt.ws !== ws) return;
    let m;
    try { m = JSON.parse(e.data); } catch { return; }
    onEvent(m);
  };
  ws.onclose = (e) => {
    if (rt.ws !== ws) return;
    rt.ws = null;
    clearTimeout(rt.pongTimer);
    setLive(false);
    if (!state.loggedIn) return;
    if (e.code === 4001) { showLogin('登入已失效，請重新輸入 PIN 碼'); return; }
    loadFiles(true); // finds out (401) if the session is gone, and catches up meanwhile
    const delay = Math.min(1000 * 2 ** rt.retry, 15000);
    rt.retry++;
    rt.timer = setTimeout(wsConnect, delay);
  };
}

function wsDisconnect() {
  clearTimeout(rt.timer);
  clearTimeout(rt.pongTimer);
  const ws = rt.ws;
  rt.ws = null;
  rt.retry = 0;
  if (ws) ws.close(1000);
  setLive(false);
}

// A phone that slept may hold a socket that is silently dead: when the page
// comes back, ask the host for a pong and reconnect if none arrives.
function wsCheck() {
  if (!state.loggedIn) return;
  if (!rt.ws) { rt.retry = 0; wsConnect(); return; }
  if (rt.ws.readyState !== WebSocket.OPEN) return;
  try { rt.ws.send('{"type":"ping"}'); } catch { /* onclose follows */ }
  clearTimeout(rt.pongTimer);
  const ws = rt.ws;
  rt.pongTimer = setTimeout(() => { if (rt.ws === ws) ws.close(); }, 4000);
}

function setLive(on) {
  rt.live = on;
  const l = $('#live');
  l.className = `live ${on ? 'on' : 'off'}`;
  l.textContent = on ? '即時連線' : '重新連線中…';
}

function onEvent(m) {
  switch (m.type) {
    case 'welcome': {
      rt.retry = 0;
      setLive(true);
      rt.me = m.you;
      renderMe();
      renderDevices(m.devices || []);
      // Transfers the host no longer knows (e.g. it restarted) are over.
      const known = new Set((m.transfers || []).map((t) => t.id));
      for (const t of transfers.values()) {
        if (!known.has(t.v.id) && !FINAL.includes(t.v.state)) upsertTransfer({ ...t.v, state: 'expired' });
      }
      for (const v of m.transfers || []) upsertTransfer(v);
      loadFiles(true); // catch up on anything missed while disconnected
      break;
    }
    case 'pong':
      clearTimeout(rt.pongTimer);
      break;
    case 'you':
      rt.me = m.you;
      renderMe();
      break;
    case 'devices':
      renderDevices(m.devices || []);
      break;
    case 'files_changed':
      if ((m.path || '') === state.path) loadFiles(true);
      if (m.by && rt.me && m.by !== rt.me.id && m.byName) toast(`${m.byName} 上傳了 ${m.name}`);
      clearTimeout(rt.infoTimer);
      rt.infoTimer = setTimeout(loadInfo, 1000); // free space changed
      break;
    case 'transfer':
      upsertTransfer(m.transfer);
      break;
  }
}

// ---------- devices ----------

const KIND_ICON = { phone: '📱', tablet: '📲', desktop: '💻' };

function renderMe() {
  $('#my-name').textContent = rt.me ? rt.me.name : '—';
}

function renameMe() {
  if (!rt.me) return;
  const name = (prompt('這台裝置的名稱（其他裝置會看到）', rt.me.name) || '').trim();
  if (!name || name === rt.me.name) return;
  try { localStorage.setItem(NAME_STORE, name); } catch { /* sent below anyway */ }
  if (rt.ws && rt.ws.readyState === WebSocket.OPEN) rt.ws.send(JSON.stringify({ type: 'rename', name }));
}

function renderDevices(list) {
  rt.devices = list;
  const others = list.filter((d) => !rt.me || d.id !== rt.me.id);
  const ul = $('#device-list');
  ul.replaceChildren(...others.map((d) => {
    const btn = el('button', { className: 'btn small primary', type: 'button', textContent: '傳送檔案' });
    btn.addEventListener('click', () => {
      rt.sendTo = d.id;
      $('#send-input').click();
    });
    const li = el('li', { title: `把檔案拖到這裡，或按「傳送檔案」傳給 ${d.name}` },
      el('span', { className: 'icon', textContent: KIND_ICON[d.kind] || '💻' }),
      el('span', { className: 'dname', textContent: d.name }),
      btn);
    li.dataset.id = d.id;
    li.addEventListener('dragover', () => li.classList.add('drag-over'));
    li.addEventListener('dragleave', () => li.classList.remove('drag-over'));
    return li;
  }));
  $('#devices-empty').hidden = others.length > 0;
  // Device names in transfer cards may have changed.
  for (const t of transfers.values()) renderTransfer(t);
}

function deviceName(id, fallback) {
  const d = rt.devices.find((x) => x.id === id);
  return d ? d.name : fallback;
}

// ---------- device-to-device transfers ----------
//
// The sender asks; once the receiver accepts, the sender uploads each file to
// the host (with the same resumable chunked upload as the shared folder) and
// the receiver downloads it from there. The host deletes each file once it
// has been downloaded.

const FINAL = ['done', 'declined', 'cancelled', 'expired'];
const transfers = new Map(); // id -> { v: view from the host, li, ... }
const localFiles = new Map(); // id -> File[] this page is sending

async function sendFiles(to, files) {
  if (!files.length || !state.loggedIn) return;
  const max = state.info && state.info.maxUploadBytes;
  const big = max > 0 && files.find((f) => f.size > max);
  if (big) { toast(`${big.name} 超過大小上限（${fmtSize(max)}）`); return; }
  const res = await postJSON('/api/transfers', { to, files: files.map((f) => ({ name: f.name, size: f.size })) })
    .catch(() => ({ ok: false, status: 0, body: { error: '無法連線到主機' } }));
  if (!res.ok) {
    if (res.status === 401) { showLogin('登入已失效，請重新輸入 PIN 碼'); return; }
    toast(res.body.error || `傳送失敗（HTTP ${res.status}）`);
    return;
  }
  localFiles.set(res.body.id, files);
  upsertTransfer(res.body);
  toast(`已送出，等待 ${deviceName(to, '對方')} 接受`);
}

const isMine = (v) => !!rt.me && v.from.id === rt.me.id;

function upsertTransfer(v) {
  let t = transfers.get(v.id);
  const old = t && t.v;
  if (!t) {
    t = { started: false };
    transfers.set(v.id, t);
  }
  t.v = v;
  const mine = isMine(v);

  if (mine) {
    if (v.state === 'accepted' && !t.started && localFiles.has(v.id)) {
      t.started = true;
      startSending(v);
    }
    if (FINAL.includes(v.state) && (!old || old.state !== v.state)) {
      const why = { declined: `${v.to.name} 拒絕了`, cancelled: '已取消', expired: '已逾時' }[v.state];
      if (why) stopSending(v.id, why);
      if (old && v.state === 'declined') toast(`${v.to.name} 拒絕了你的檔案`);
      if (old && v.state === 'done') toast(`${v.to.name} 已收到全部檔案`);
      localFiles.delete(v.id);
    }
  } else {
    if (v.state === 'pending' && !old) askAccept(v);
    if (old && old.state === 'pending' && v.state !== 'pending') closeAsk(v.id);
    if (old && old.state !== 'cancelled' && v.state === 'cancelled') toast(`${v.from.name} 取消了傳送`);
    if (old && v.state === 'accepted') {
      const fresh = v.files.filter((f, i) => f.ready && old.files[i] && !old.files[i].ready);
      if (fresh.length === 1) toast(`可以下載了：${fresh[0].name}`);
      else if (fresh.length > 1) toast(`可以下載 ${fresh.length} 個檔案了`);
    }
  }
  renderTransfer(t);
  updateTitle();
}

function startSending(v) {
  const files = localFiles.get(v.id);
  v.files.forEach((f, index) => {
    if (f.ready || !files[index]) return;
    queue.push(newItem(files[index], { transfer: { id: v.id, index }, label: `傳給 ${v.to.name}` }));
  });
  pump();
}

function stopSending(id, msg) {
  for (const item of items) {
    if (!item.transfer || item.transfer.id !== id || ['done', 'error'].includes(item.status)) continue;
    const i = queue.indexOf(item);
    if (i >= 0) queue.splice(i, 1);
    item.cancelled = true;
    stopTransfers(item);
    finish(item, 'error', msg);
  }
}

async function transferAction(id, action) {
  const res = await postJSON(`/api/transfers/${id}/${action}`)
    .catch(() => ({ ok: false, status: 0, body: { error: '無法連線到主機' } }));
  if (res.ok) { upsertTransfer(res.body); return; }
  if (res.status === 401) { showLogin('登入已失效，請重新輸入 PIN 碼'); return; }
  toast(res.body.error || `失敗（HTTP ${res.status}）`);
}

function cancelTransfer(id) {
  if (confirm('要取消這次傳送嗎？')) transferAction(id, 'cancel');
}

// --- incoming request dialog ---

const ask = { queue: [], current: null };

function askAccept(v) {
  ask.queue.push(v.id);
  try { if (navigator.vibrate) navigator.vibrate(200); } catch { /* not supported */ }
  showNextAsk();
}

function showNextAsk() {
  const dlg = $('#request-dialog');
  if (dlg.open) return;
  while (ask.queue.length) {
    const t = transfers.get(ask.queue.shift());
    if (!t || t.v.state !== 'pending') continue;
    const v = t.v;
    ask.current = v.id;
    $('#request-summary').textContent = `${v.from.name} 想傳 ${v.files.length} 個檔案給你（共 ${fmtSize(v.totalSize)}）`;
    const rows = v.files.slice(0, 50).map((f) => el('li', {},
      el('span', { textContent: f.name }), el('span', { textContent: fmtSize(f.size) })));
    if (v.files.length > 50) rows.push(el('li', {}, el('span', { textContent: `…還有 ${v.files.length - 50} 個檔案` })));
    $('#request-files').replaceChildren(...rows);
    dlg.returnValue = '';
    dlg.showModal();
    return;
  }
}

function closeAsk(id) {
  const dlg = $('#request-dialog');
  if (ask.current === id && dlg.open) {
    ask.current = null;
    dlg.close();
  }
}

function setupRequestDialog() {
  const dlg = $('#request-dialog');
  dlg.addEventListener('close', () => {
    const id = ask.current;
    ask.current = null;
    // Closed with Esc: the request stays open on its card.
    if (id && dlg.returnValue === 'accept') transferAction(id, 'accept');
    if (id && dlg.returnValue === 'decline') transferAction(id, 'decline');
    showNextAsk();
  });
}

function updateTitle() {
  let n = 0;
  for (const t of transfers.values()) if (!isMine(t.v) && t.v.state === 'pending') n++;
  document.title = n ? `(${n}) SimpleFTP` : 'SimpleFTP';
}

// --- transfer cards ---

function downloadURL(v, i) {
  return `/api/transfers/${v.id}/files/${i}?t=${encodeURIComponent(v.token || '')}`;
}

function transferStateText(t) {
  const { v } = t;
  const mine = isMine(v);
  const n = v.files.length;
  const pct = v.totalSize ? Math.floor((v.received / v.totalSize) * 100) : 100;
  const allReady = v.files.every((f) => f.ready);
  const got = v.files.filter((f) => f.delivered).length;
  const orphan = mine && !localFiles.has(v.id) && !allReady;
  switch (v.state) {
    case 'pending':
      if (orphan) return '這個頁面沒有要傳的檔案（可能已重新整理），無法繼續';
      return mine ? '等待對方接受…' : '等待你接受';
    case 'accepted':
      if (!allReady) {
        if (orphan && v.received === 0) return '這個頁面沒有要傳的檔案（可能已重新整理），無法繼續';
        return mine ? `傳送中 ${pct}%` : `對方傳送中 ${pct}%`;
      }
      return mine ? `已送到主機，對方已下載 ${got}/${n}` : `可以下載了（已下載 ${got}/${n}）`;
    case 'done': return mine ? '對方已收到全部檔案 ✓' : '已全部下載 ✓';
    case 'declined': return mine ? '對方拒絕了' : '你已拒絕';
    case 'cancelled': return '已取消';
    case 'expired': return '已逾時或主機已重新啟動';
  }
  return v.state;
}

function renderTransfer(t) {
  const { v } = t;
  const mine = isMine(v);
  if (!t.li) {
    t.title = el('span', { className: 'ttitle' });
    t.state = el('span', { className: 'tstate' });
    t.sub = el('span', { className: 'tsub' });
    t.bar = el('div', { className: 'bar' });
    t.files = el('ul', { className: 'tfiles' });
    t.actions = el('div', { className: 'tactions' });
    t.li = el('li', {},
      el('div', { className: 'thead' }, t.title, t.state),
      t.sub,
      el('div', { className: 'progress' }, t.bar),
      t.files, t.actions);
    $('#transfer-list').prepend(t.li);
  }
  const ended = ['declined', 'cancelled', 'expired'].includes(v.state);
  t.li.className = `${mine ? 'outgoing' : 'incoming'} ${v.state}${ended ? ' ended' : ''}`;
  t.title.textContent = mine
    ? `↗ 傳給 ${deviceName(v.to.id, v.to.name)}`
    : `↙ 來自 ${deviceName(v.from.id, v.from.name)}`;
  t.state.textContent = transferStateText(t);
  t.sub.textContent = v.files.length === 1
    ? `${v.files[0].name} · ${fmtSize(v.totalSize)}`
    : `${v.files.length} 個檔案 · ${fmtSize(v.totalSize)}`;
  const pct = v.state === 'done' ? 100 : (v.totalSize ? (v.received / v.totalSize) * 100 : (v.state === 'accepted' ? 100 : 0));
  t.bar.style.width = `${pct.toFixed(1)}%`;

  // Rebuild the file rows and buttons only when something other than the
  // byte counts changed, so a tap on "下載" is not lost to a progress update.
  const sig = JSON.stringify([v.state, v.files.map((f) => [f.ready, f.delivered]), localFiles.has(v.id), rt.devices.length]);
  if (sig !== t.sig) {
    t.sig = sig;
    renderTransferFiles(t, mine);
    renderTransferActions(t, mine);
  }
  for (const [i, f] of v.files.entries()) {
    const s = t.fileStates && t.fileStates[i];
    if (s && !f.ready && f.received > 0) s.textContent = `${Math.floor((f.received / Math.max(f.size, 1)) * 100)}%`;
  }
  $('#transfers').hidden = transfers.size === 0;
}

function renderTransferFiles(t, mine) {
  const { v } = t;
  t.fileStates = [];
  const showFiles = v.state === 'accepted' || v.state === 'done' || v.files.length > 1;
  if (!showFiles) { t.files.replaceChildren(); return; }
  t.files.replaceChildren(...v.files.map((f, i) => {
    let right;
    if (f.delivered) {
      right = el('span', { className: 'fstate ok', textContent: mine ? '✓ 對方已下載' : '✓ 已下載' });
    } else if (f.ready && !mine && v.state === 'accepted') {
      right = el('a', { className: 'btn small primary', href: downloadURL(v, i), download: f.name, textContent: '⬇ 下載' });
    } else if (f.ready) {
      right = el('span', { className: 'fstate', textContent: '已送到主機' });
    } else {
      right = el('span', { className: 'fstate', textContent: v.state === 'accepted' ? '等待中' : '' });
      t.fileStates[i] = right;
    }
    return el('li', {},
      el('span', { className: 'icon', textContent: iconFor(f.name, false) }),
      el('span', { className: 'fname', textContent: f.name, title: f.name }),
      el('span', { className: 'fstate', textContent: fmtSize(f.size) }),
      right);
  }));
}

function renderTransferActions(t, mine) {
  const { v } = t;
  const btn = (text, cls, fn) => {
    const b = el('button', { className: `btn small ${cls}`, type: 'button', textContent: text });
    b.addEventListener('click', fn);
    return b;
  };
  const acts = [];
  if (!mine && v.state === 'pending') {
    acts.push(btn('拒絕', 'ghost', () => transferAction(v.id, 'decline')));
    acts.push(btn('接受', 'primary', () => transferAction(v.id, 'accept')));
  } else if (!FINAL.includes(v.state)) {
    const waiting = !mine && v.state === 'accepted' ? v.files.map((f, i) => [f, i]).filter(([f]) => f.ready && !f.delivered) : [];
    if (waiting.length > 1) {
      acts.push(btn('⬇ 全部下載', 'primary', () => downloadAll(v, waiting.map(([, i]) => i))));
    }
    acts.push(btn('取消', 'ghost', () => cancelTransfer(v.id)));
  } else {
    acts.push(btn('移除', 'ghost', () => removeTransferCard(v.id)));
  }
  t.actions.replaceChildren(...acts);
}

// Starts the downloads one after another; browsers may ask once whether
// this page may download several files.
function downloadAll(v, indexes) {
  indexes.forEach((i, n) => setTimeout(() => {
    const a = el('a', { href: downloadURL(v, i), download: v.files[i].name });
    document.body.append(a);
    a.click();
    a.remove();
  }, n * 700));
}

function removeTransferCard(id) {
  const t = transfers.get(id);
  if (!t) return;
  t.li.remove();
  transfers.delete(id);
  localFiles.delete(id);
  $('#transfers').hidden = transfers.size === 0;
}

function clearFinishedTransfers() {
  for (const t of [...transfers.values()]) if (FINAL.includes(t.v.state)) removeTransferCard(t.v.id);
}

function setupDevices() {
  $('#btn-rename').addEventListener('click', renameMe);
  $('#btn-clear-transfers').addEventListener('click', clearFinishedTransfers);
  $('#send-input').addEventListener('change', (e) => {
    const files = [...e.target.files];
    e.target.value = '';
    if (rt.sendTo) sendFiles(rt.sendTo, files);
  });
  setupRequestDialog();
}

// ---------- connect dialog ----------

function setupConnectDialog() {
  const dlg = $('#connect-dialog');
  const sel = $('#url-select');
  const img = $('#qr-img');
  const showQR = () => { img.src = `/api/qr.png?url=${encodeURIComponent(sel.value)}`; };
  $('#btn-connect').addEventListener('click', async () => {
    await loadInfo(); // the host may have changed networks since the page opened
    const links = (state.info && state.info.links) || [];
    if (!links.length || !state.loggedIn || dlg.open) return;
    sel.replaceChildren(...links.map((l) => el('option', {
      value: l.url, textContent: l.label ? `${l.url}（${l.label}）` : l.url,
    })));
    showQR();
    dlg.showModal();
  });
  sel.addEventListener('change', showQR);
}

// ---------- init ----------

async function init() {
  setupDragDrop();
  setupConnectDialog();
  setupDevices();
  $('#file-input').addEventListener('change', (e) => { enqueue([...e.target.files]); e.target.value = ''; });
  $('#btn-refresh').addEventListener('click', () => { state.lastListing = ''; loadFiles(); });
  $('#btn-clear-queue').addEventListener('click', clearFinished);
  $('#btn-logout').addEventListener('click', logout);
  $('#login-form').addEventListener('submit', async (e) => {
    e.preventDefault();
    const pin = $('#pin-input').value.replace(/\D/g, '');
    if (!pin) return;
    const btn = $('#login-btn');
    btn.disabled = true;
    const ok = await login(pin);
    if (ok) { btn.disabled = false; enterApp(); return; }
    if (Date.now() >= state.lockedUntil) btn.disabled = false;
    $('#pin-input').select();
  });
  window.addEventListener('hashchange', async () => {
    const p = pinFromHash();
    if (p) {
      history.replaceState(null, '', location.pathname + location.search);
      if (!state.loggedIn && await login(p)) enterApp();
      return;
    }
    if (state.loggedIn) navigate();
  });
  const poll = (force) => {
    if (!state.loggedIn || document.hidden) return;
    const now = Date.now();
    if (!force && rt.live && now - rt.lastPoll < POLL_LIVE_MS) return;
    rt.lastPoll = now;
    loadFiles(true);
  };
  document.addEventListener('visibilitychange', () => {
    if (document.hidden) return;
    poll(true);
    wsCheck();
  });
  window.addEventListener('online', wsCheck);
  setInterval(poll, POLL_MS);

  // A QR code from the host carries the PIN as #pin=...; take it out of the
  // address bar right away so it does not linger in history or get shared.
  const pin = pinFromHash();
  if (pin) history.replaceState(null, '', location.pathname + location.search);

  let session;
  try {
    session = await getJSON('/api/session');
  } catch (err) {
    showLogin(`無法連線到主機：${err.message}`);
    return;
  }
  state.authRequired = session.authRequired;
  if (session.authenticated || (pin && await login(pin))) {
    enterApp();
  } else {
    const msg = $('#login-error').hidden ? '' : $('#login-error').textContent;
    showLogin(msg);
  }
}

init();
