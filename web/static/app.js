'use strict';

const MAX_PARALLEL = 2;
const POLL_MS = 5000;

const $ = (sel) => document.querySelector(sel);
const state = { path: '', info: null, lastListing: '', loggedIn: false, authRequired: true, lockedUntil: 0 };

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
    headers: { 'Content-Type': 'application/json' },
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

function enqueue(files) {
  if (!state.loggedIn || !files.length) return;
  $('#queue').hidden = false;
  for (const file of files) {
    const item = { file, dir: state.path, status: 'waiting', xhrs: new Set(), inflight: new Map() };
    item.bar = el('div', { className: 'bar' });
    item.text = el('span', { className: 'status', textContent: '等待中' });
    item.pauseBtn = el('button', { className: 'btn small ghost', type: 'button', textContent: '暫停', hidden: true });
    item.pauseBtn.addEventListener('click', () => (item.status === 'paused' ? resume(item) : pause(item)));
    item.cancelBtn = el('button', { className: 'btn small ghost', type: 'button', textContent: '取消' });
    item.cancelBtn.addEventListener('click', () => cancel(item));
    item.li = el('li', {},
      el('div', { className: 'row' },
        el('span', { className: 'qname', textContent: file.name }),
        el('span', { className: 'qsize', textContent: fmtSize(file.size) }),
        item.pauseBtn,
        item.cancelBtn),
      el('div', { className: 'progress' }, item.bar),
      item.text);
    // The same file picked again (e.g. to resume after a reload) takes over
    // from an older entry that never finished, so it is not uploaded twice.
    for (const old of items) {
      if (old.dir === item.dir && old.file.name === file.name && old.file.size === file.size &&
          old.file.lastModified === file.lastModified && !['done', 'error'].includes(old.status)) {
        if (old.status === 'waiting') queue.splice(queue.indexOf(old), 1);
        old.cancelled = true;
        stopTransfers(old);
        finish(old, 'error', '已由新選擇的同一個檔案接手');
        old.li.className = 'superseded';
      }
    }
    $('#queue-list').append(item.li);
    items.push(item);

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
    const renamed = saved.name !== item.file.name ? `（另存為 ${saved.name}）` : '';
    finish(item, 'done', `完成${renamed}`);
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
  const init = await postJSON('/api/uploads', {
    path: item.dir, name: file.name, size: file.size, lastModified: file.lastModified,
  }).catch(() => { throw new UploadError(0, '無法連線到主機'); });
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
    enqueue(filesFromDrop(e.dataTransfer));
  });
}

// ---------- connect dialog ----------

function setupConnectDialog() {
  const dlg = $('#connect-dialog');
  const sel = $('#url-select');
  const img = $('#qr-img');
  $('#btn-connect').addEventListener('click', () => {
    const urls = (state.info && state.info.urls) || [];
    sel.replaceChildren(...urls.map((u, i) => el('option', { value: String(i), textContent: u })));
    img.src = `/api/qr.png?i=${sel.value || 0}`;
    dlg.showModal();
  });
  sel.addEventListener('change', () => { img.src = `/api/qr.png?i=${sel.value}`; });
}

// ---------- init ----------

async function init() {
  setupDragDrop();
  setupConnectDialog();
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
  const poll = () => { if (state.loggedIn && !document.hidden) loadFiles(true); };
  document.addEventListener('visibilitychange', poll);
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
