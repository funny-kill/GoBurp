/* GoBurp 控制台前端 */

const $ = (s) => document.querySelector(s);
const $$ = (s) => Array.from(document.querySelectorAll(s));

const state = {
  proxy: {},
  resp: null,
  view: 'pretty',
  pending: [],
  pendingSig: '',
  selId: null,
  history: [],
  filter: { q: '', src: '' },
  sending: false,
  collide: null,
};

/* ---------------- 基础工具 ---------------- */

async function api(path, body) {
  const opt = body === undefined ? {} : {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  };
  const r = await fetch(path, opt);
  const t = await r.text();
  try { return JSON.parse(t); } catch { throw new Error(t || ('HTTP ' + r.status)); }
}

function toast(msg, isErr) {
  const el = $('#toast');
  el.textContent = msg;
  el.className = 'toast show' + (isErr ? ' err' : '');
  clearTimeout(el._t);
  el._t = setTimeout(() => { el.className = 'toast'; }, 2600);
}

function b64ToBytes(s) {
  if (!s) return new Uint8Array(0);
  const bin = atob(s);
  const out = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
  return out;
}

function bytesToText(bytes) {
  return new TextDecoder('utf-8', { fatal: false }).decode(bytes);
}

function hexDump(bytes, limit = 65536) {
  const n = Math.min(bytes.length, limit);
  const lines = [];
  for (let i = 0; i < n; i += 16) {
    const chunk = bytes.subarray(i, Math.min(i + 16, n));
    let hex = '';
    let asc = '';
    for (let j = 0; j < 16; j++) {
      if (j < chunk.length) {
        const b = chunk[j];
        hex += b.toString(16).padStart(2, '0') + ' ';
        asc += (b >= 32 && b < 127) ? String.fromCharCode(b) : '.';
      } else {
        hex += '   ';
        asc += ' ';
      }
      if (j === 7) hex += ' ';
    }
    lines.push(i.toString(16).padStart(8, '0') + '  ' + hex + ' |' + asc + '|');
  }
  if (bytes.length > limit) {
    lines.push('');
    lines.push(`... 共 ${bytes.length} 字节，仅显示前 ${limit} 字节`);
  }
  return lines.join('\n');
}

function looksBinary(bytes) {
  const n = Math.min(bytes.length, 4096);
  for (let i = 0; i < n; i++) if (bytes[i] === 0) return true;
  return false;
}

function fmtBytes(n) {
  if (n < 1024) return n + ' B';
  if (n < 1024 * 1024) return (n / 1024).toFixed(1) + ' KB';
  return (n / 1024 / 1024).toFixed(2) + ' MB';
}

function statusClass(code) {
  if (code >= 200 && code < 300) return 'st-ok';
  if (code >= 300 && code < 400) return 'st-redir';
  if (code >= 400 && code < 500) return 'st-warn';
  if (code >= 500) return 'st-err';
  return '';
}

function escapeHtml(s) {
  return String(s == null ? '' : s)
    .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;');
}

function parseHeadersFromRaw(raw) {
  const norm = raw.replace(/\r\n/g, '\n');
  const head = norm.split('\n\n')[0].split('\n').slice(1);
  const out = [];
  for (const l of head) {
    const i = l.indexOf(':');
    if (i > 0) out.push({ name: l.slice(0, i).trim(), value: l.slice(i + 1).trim() });
  }
  return out;
}

/* ---------------- 格式识别与美化 ---------------- */

// 只转义 < > &，保留引号以便后续 JSON 分词
function escapeMarkup(s) {
  return String(s == null ? '' : s)
    .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;');
}

// 解析 JSON；不是 JSON 返回 undefined（null 也是合法结果，所以不能返回 null）
function tryJSON(text) {
  if (!text) return undefined;
  const t = text.trim();
  if (!t || (t[0] !== '{' && t[0] !== '[')) return undefined;
  if (t.length > 8 * 1024 * 1024) return undefined;
  try { return JSON.parse(t); } catch { return undefined; }
}

function looksXML(text) {
  const t = (text || '').trim();
  return t.startsWith('<') && t.includes('>');
}

// JSON 语法着色：字符串 / 键名 / 数字 / 布尔 / null
function highlightJSON(text) {
  return escapeMarkup(text).replace(
    /("(?:\\.|[^"\\])*")(\s*:)?|\b(true|false|null)\b|(-?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?)/g,
    (m, str, colon, lit, num) => {
      if (str) {
        return colon
          ? `<span class="tok-key">${str}</span>${colon}`
          : `<span class="tok-str">${str}</span>`;
      }
      if (lit) return `<span class="${lit === 'null' ? 'tok-null' : 'tok-bool'}">${lit}</span>`;
      if (num) return `<span class="tok-num">${num}</span>`;
      return m;
    });
}

// XML 简单缩进
function prettyXML(text) {
  if (!text || text.length > 2 * 1024 * 1024) return text;
  const lines = text.replace(/>\s*</g, '><').trim().replace(/(>)(<)(\/*)/g, '$1\n$2$3').split('\n');
  let out = '';
  let ind = 0;
  for (const raw of lines) {
    const l = raw.trim();
    if (!l) continue;
    if (/^<\//.test(l)) ind = Math.max(0, ind - 1);
    out += '  '.repeat(ind) + l + '\n';
    const opening = /^<[A-Za-z_:][\w:.-]*(\s[^>]*)?>$/.test(l) && !/\/>$/.test(l);
    if (opening) ind++;
  }
  return out.replace(/\n$/, '');
}

// ---- JSON 折叠树 ----

function jsonLeaf(v) {
  if (v === null) return '<span class="jnull">null</span>';
  if (typeof v === 'number') return `<span class="jnum">${v}</span>`;
  if (typeof v === 'boolean') return `<span class="jbool">${v}</span>`;
  return `<span class="jstr">${escapeHtml(JSON.stringify(v))}</span>`;
}

function jsonLabel(key, isIndex) {
  if (key === null) return '';
  if (isIndex) return `<span class="jidx">${key}</span>`;
  return `<span class="jkey">${escapeHtml(JSON.stringify(key))}</span><span class="jkind">:</span>`;
}

function buildJsonNode(val, key, isIndex, depth) {
  if (val === null || typeof val !== 'object') {
    const row = document.createElement('div');
    row.className = 'jrow';
    row.innerHTML = jsonLabel(key, isIndex) + jsonLeaf(val);
    return row;
  }
  const isArr = Array.isArray(val);
  const entries = isArr ? val.map((v, i) => [i, v]) : Object.entries(val);
  const det = document.createElement('details');
  det.className = 'jnode';
  if (depth < 2) det.open = true;

  const sum = document.createElement('summary');
  sum.innerHTML = '<span class="jcaret">▶</span>' + jsonLabel(key, isIndex) +
    `<span class="jkind">${isArr ? '[' + entries.length + ']' : '{' + entries.length + '}'}</span>`;
  det.appendChild(sum);

  const box = document.createElement('div');
  box.className = 'jchildren';
  for (const [k, v] of entries) box.appendChild(buildJsonNode(v, k, isArr, depth + 1));
  det.appendChild(box);
  return det;
}

/* ---------------- 主题 ---------------- */

function applyTheme(t) {
  document.documentElement.dataset.theme = t;
  localStorage.setItem('goburp-theme', t);
  $('#themeBtn').textContent = t === 'dark' ? '☀' : '☾';
}

/* ---------------- Tab ---------------- */

function switchTab(name) {
  $$('.tab').forEach(b => b.classList.toggle('active', b.dataset.tab === name));
  $$('.panel').forEach(p => p.classList.toggle('active', p.id === 'panel-' + name));
  if (location.hash.slice(1) !== name) history.replaceState(null, '', '#' + name);
  if (name === 'history') loadHistory();
  if (name === 'mcp') loadMcpInfo();
}

/* ---------------- Repeater ---------------- */

async function sendRequest() {
  if (state.sending) return;
  const raw = $('#reqEditor').value;
  if (!raw.trim()) { toast('请求报文为空', true); return; }

  state.sending = true;
  const btn = $('#btnSend');
  btn.disabled = true;
  btn.textContent = '发送中…';
  $('#respMeta').textContent = '请求中…';

  try {
    const res = await api('/api/send', {
      raw,
      scheme: $('#schemeSel').value,
      connectTo: $('#connectTo').value.trim(),
    });
    if (!res.ok && !res.status) {
      state.resp = null;
      $('#respTitle').textContent = '响应';
      $('#respMeta').innerHTML = `<span class="st-err">✕ ${escapeHtml(res.error || '请求失败')}</span>`;
      $('#respView').textContent = res.error || '请求失败';
      $('#respView').classList.remove('hidden');
      $('#respHeaders').classList.add('hidden');
      $('#respFrame').classList.add('hidden');
      return;
    }
    state.resp = res;
    const cls = statusClass(res.status);
    $('#respMeta').innerHTML =
      `<b class="${cls}">HTTP ${res.status} ${escapeHtml(res.statusText || '')}</b>` +
      ` &nbsp;·&nbsp; ${fmtBytes(res.bodyLen)}` +
      ` &nbsp;·&nbsp; ${res.durationMs.toFixed(0)} ms` +
      (res.contentType ? ` &nbsp;·&nbsp; ${escapeHtml(res.contentType.split(';')[0])}` : '');
    renderResp();
  } catch (e) {
    toast(e.message, true);
  } finally {
    state.sending = false;
    btn.disabled = false;
    btn.innerHTML = '发送 <kbd>Ctrl+↵</kbd>';
  }
}

function renderResp() {
  const r = state.resp;
  const pre = $('#respView'), hd = $('#respHeaders'), fr = $('#respFrame'), js = $('#respJson');
  pre.classList.add('hidden');
  pre.innerHTML = '';
  hd.classList.add('hidden');
  fr.classList.add('hidden');
  js.classList.add('hidden');
  js.innerHTML = '';

  if (!r) { pre.textContent = '等待发送请求…'; pre.classList.remove('hidden'); return; }

  const bytes = b64ToBytes(r.rawB64);
  const body = b64ToBytes(r.bodyB64);

  if (state.view === 'headers') {
    hd.classList.remove('hidden');
    let html = '<table class="hdr-table">';
    for (const h of r.headers || []) {
      html += `<tr><td>${escapeHtml(h.name)}</td><td>${escapeHtml(h.value)}</td></tr>`;
    }
    html += '</table>';
    hd.innerHTML = html;
  } else if (state.view === 'hex') {
    pre.classList.remove('hidden');
    pre.textContent = hexDump(bytes);
  } else if (state.view === 'raw') {
    pre.classList.remove('hidden');
    pre.textContent = looksBinary(bytes)
      ? '该响应包含二进制内容，请切换到 Hex 视图查看。\n\n' + bytesToText(bytes.subarray(0, 2048))
      : bytesToText(bytes);
  } else if (state.view === 'render') {
    const ct = (r.contentType || '').toLowerCase();
    if (ct.includes('html')) {
      fr.classList.remove('hidden');
      fr.srcdoc = bytesToText(body);
    } else {
      pre.classList.remove('hidden');
      pre.textContent = '该响应不是 HTML（Content-Type: ' + (r.contentType || '未知') + '），无法渲染。';
    }
  } else if (state.view === 'json') {
    js.classList.remove('hidden');
    const obj = r.isText ? tryJSON(r.bodyText || '') : undefined;
    if (obj === undefined) {
      js.innerHTML = `<div class="empty-tip">该响应不是 JSON（Content-Type: ${escapeHtml(r.contentType || '未知')}）<br>可切换到 Raw / Hex 查看原文</div>`;
    } else {
      js.appendChild(buildJsonNode(obj, null, false, 0));
    }
  } else {
    pre.classList.remove('hidden');
    if (!r.isText) {
      pre.textContent = '二进制响应（' + fmtBytes(r.bodyLen) + '），请切换到 Hex 或 Raw 视图。';
    } else {
      const text = r.bodyText || '';
      const obj = tryJSON(text);
      if (obj !== undefined) {
        pre.innerHTML = highlightJSON(JSON.stringify(obj, null, 2));
      } else if (looksXML(text)) {
        pre.textContent = prettyXML(text);
      } else {
        pre.textContent = text || '(空响应体)';
      }
    }
  }
}

function formatRaw(text) {
  const norm = text.replace(/\r\n/g, '\n').replace(/\r/g, '\n');
  const i = norm.indexOf('\n\n');
  let head, body;
  if (i < 0) { head = norm; body = ''; }
  else { head = norm.slice(0, i); body = norm.slice(i + 2); }
  let lines = head.split('\n').map(l => l.replace(/[ \t]+$/, ''));
  while (lines.length && lines[lines.length - 1] === '') lines.pop();
  return lines.join('\r\n') + '\r\n\r\n' + body;
}

let parseTimer = null;
function scheduleParse() {
  clearTimeout(parseTimer);
  parseTimer = setTimeout(async () => {
    const raw = $('#reqEditor').value;
    const info = $('#parseInfo');
    if (!raw.trim()) { info.textContent = ''; info.className = 'parse-info'; return; }
    try {
      const p = await api('/api/parse', { raw, scheme: $('#schemeSel').value });
      if (p.ok) {
        info.className = 'parse-info';
        info.textContent = `${p.method} · ${p.url} · body ${p.bodyLen}B`;
      } else {
        info.className = 'parse-info err';
        info.textContent = p.error || '无法解析';
      }
    } catch { /* ignore */ }
  }, 260);
}

/* ---------------- 请求报文格式转换 ---------------- */

async function runConvert(to) {
  const raw = $('#reqEditor').value;
  if (!raw.trim()) { toast('请求报文为空', true); return; }
  try {
    const d = await api('/api/convert', { raw, scheme: $('#schemeSel').value, to });
    if (!d.ok) { toast(d.error || '转换失败', true); return; }
    if (d.kind === 'request') {
      $('#reqEditor').value = d.raw.replace(/\r\n/g, '\n');
      localStorage.setItem('goburp-req', $('#reqEditor').value);
      scheduleParse();
      toast(d.note || '转换完成');
    } else {
      openCode(d.title || '转换结果', d.text || '', d.note || '');
    }
  } catch (e) { toast(e.message, true); }
}

function openCode(title, text, note) {
  $('#codeTitle').textContent = title;
  $('#codeBody').textContent = text;
  $('#codeNote').textContent = note;
  $('#codeModal').classList.remove('hidden');
  $('#codeModal')._text = text;
}

function closeCode() { $('#codeModal').classList.add('hidden'); }

async function copyText(t, msg) {
  if (!t) { toast('没有可复制的内容', true); return; }
  try {
    await navigator.clipboard.writeText(t);
    toast(msg || '已复制到剪贴板');
  } catch {
    const ta = document.createElement('textarea');
    ta.value = t;
    ta.style.position = 'fixed';
    ta.style.opacity = '0';
    document.body.appendChild(ta);
    ta.select();
    try { document.execCommand('copy'); toast(msg || '已复制到剪贴板'); }
    catch { toast('复制失败，请手动选中复制', true); }
    ta.remove();
  }
}

// 当前响应视图对应的纯文本（用于复制）
function currentRespText() {
  const r = state.resp;
  if (!r) return '';
  const rawText = bytesToText(b64ToBytes(r.rawB64));
  const bodyText = bytesToText(b64ToBytes(r.bodyB64));
  switch (state.view) {
    case 'headers':
      return (r.headers || []).map(h => `${h.name}: ${h.value}`).join('\n');
    case 'hex':
      return hexDump(b64ToBytes(r.rawB64));
    case 'raw':
      return rawText;
    case 'json':
    case 'pretty': {
      const obj = r.isText ? tryJSON(bodyText) : undefined;
      return obj === undefined ? bodyText : JSON.stringify(obj, null, 2);
    }
    default:
      return bodyText;
  }
}

/* ---------------- 加解密 / 编解码 ---------------- */

const CRYPTO_OPS = [
  ['编码 / 解码', [
    ['url.encode', 'URL 编码（标准 query）'],
    ['url.encodeComponent', 'URL 编码（Component）'],
    ['url.encodeStrict', 'URL 强制编码（%XX 全编码）'],
    ['url.decode', 'URL 解码'],
    ['b64.encode', 'Base64 编码'],
    ['b64.decode', 'Base64 解码'],
    ['b64url.encode', 'Base64 URL-safe 编码'],
    ['b64url.decode', 'Base64 URL-safe 解码'],
    ['hex.encode', 'Hex 编码（大写）'],
    ['hex.encodeLower', 'Hex 编码（小写）'],
    ['hex.decode', 'Hex 解码'],
    ['base32.encode', 'Base32 编码'],
    ['base32.decode', 'Base32 解码'],
    ['html.encode', 'HTML 实体编码'],
    ['html.decode', 'HTML 实体解码'],
    ['unicode.encode', 'Unicode 转义 \\uXXXX'],
    ['unicode.decode', 'Unicode 转义解码'],
    ['json.escape', 'JSON 转义'],
    ['json.unescape', 'JSON 反转义'],
    ['fullwidth.encode', '全角化'],
    ['fullwidth.decode', '半角化'],
    ['gzip.encode', 'Gzip 压缩 + Base64'],
    ['gzip.decode', 'Gzip 解压（Base64 输入）'],
  ]],
  ['哈希（单向）', [
    ['hash.md5', 'MD5'],
    ['hash.sha1', 'SHA-1'],
    ['hash.sha256', 'SHA-256'],
    ['hash.sha512', 'SHA-512'],
    ['hash.crc32', 'CRC32'],
  ]],
  ['HMAC（需密钥）', [
    ['hmac.md5', 'HMAC-MD5'],
    ['hmac.sha1', 'HMAC-SHA1'],
    ['hmac.sha256', 'HMAC-SHA256'],
  ]],
  ['对称加密（需密钥）', [
    ['aes.cbc.enc', 'AES-CBC 加密'],
    ['aes.cbc.dec', 'AES-CBC 解密'],
    ['aes.ecb.enc', 'AES-ECB 加密'],
    ['aes.ecb.dec', 'AES-ECB 解密'],
    ['aes.ctr.enc', 'AES-CTR 加密'],
    ['aes.ctr.dec', 'AES-CTR 解密'],
    ['aes.gcm.enc', 'AES-GCM 加密'],
    ['aes.gcm.dec', 'AES-GCM 解密'],
    ['des.cbc.enc', 'DES-CBC 加密'],
    ['des.cbc.dec', 'DES-CBC 解密'],
    ['3des.cbc.enc', '3DES-CBC 加密'],
    ['3des.cbc.dec', '3DES-CBC 解密'],
    ['rc4.enc', 'RC4 加密'],
    ['rc4.dec', 'RC4 解密'],
    ['xor.enc', 'XOR 异或加密'],
    ['xor.dec', 'XOR 异或解密'],
  ]],
  ['其他', [
    ['jwt.decode', 'JWT 解析'],
  ]],
];

const CRYPTO_HINT = {
  'url.encode': '空格编码为 +，保留 -_.~',
  'url.encodeComponent': '按 encodeURIComponent 规则，空格为 %20',
  'url.encodeStrict': '每个字节都转 %XX，字母数字也编码',
  'url.decode': '+ 会还原成空格',
  'aes.gcm.enc': 'nonce 前置到密文，解密时自动取',
  'jwt.decode': '只解码，不校验签名',
};

function buildCryptoMenu() {
  const sel = $('#cryptoOp');
  for (const [group, items] of CRYPTO_OPS) {
    const og = document.createElement('optgroup');
    og.label = group;
    for (const [v, label] of items) {
      const o = document.createElement('option');
      o.value = v;
      o.textContent = label;
      og.appendChild(o);
    }
    sel.appendChild(og);
  }
}

function cryptoNeeds(op) {
  const isCipher = /^(aes|des|3des)\./.test(op) || /^(rc4|xor)(\.|$)/.test(op);
  return {
    isCipher,
    needsKey: isCipher || op.startsWith('hmac.'),
    needsIV: /\.(cbc|ctr|gcm)\./.test(op),
  };
}

function syncCryptoParams() {
  const op = $('#cryptoOp').value;
  const { isCipher, needsKey, needsIV } = cryptoNeeds(op);
  $('#cryptoKey').classList.toggle('hidden', !needsKey);
  $('#cryptoIV').classList.toggle('hidden', !needsIV);
  $('#cryptoFmt').classList.toggle('hidden', !isCipher);
  $('#cryptoHint').textContent = CRYPTO_HINT[op] || '';
}

async function runCrypto() {
  const input = $('#cryptoIn').value;
  const op = $('#cryptoOp').value;
  if (!input) { toast('输入为空', true); return; }
  const btn = $('#btnCryptoRun');
  btn.disabled = true;
  try {
    const d = await api('/api/crypto', {
      op,
      input,
      key: $('#cryptoKey').value,
      iv: $('#cryptoIV').value,
      fmt: $('#cryptoFmt').value,
    });
    if (!d.ok) {
      $('#cryptoOut').value = '';
      $('#cryptoOutMeta').textContent = '';
      toast(d.error || '处理失败', true);
      return;
    }
    $('#cryptoOut').value = d.output;
    $('#cryptoOutMeta').textContent =
      (d.note ? d.note + ' · ' : '') + (d.output ? d.output.length + ' 字符' : '空结果');
  } catch (e) {
    toast(e.message, true);
  } finally {
    btn.disabled = false;
  }
}

/* ---------------- 代理 ---------------- */

function updateProxyUI(p) {
  state.proxy = p || {};
  const running = !!state.proxy.running;
  const pill = $('#proxyPill');
  pill.classList.toggle('on', running);
  pill.classList.toggle('off', !running);
  $('#proxyPillText').textContent = running ? `代理 ${state.proxy.port}` : '代理未启动';
  $('#btnProxyToggle').textContent = running ? '停止代理' : '启动代理';
  $('#btnProxyToggle').classList.toggle('danger', running);
  $('#btnProxyToggle').classList.toggle('primary', !running);
  $('#proxyAddr').textContent = running
    ? `监听 ${state.proxy.addr}${state.proxy.lan ? '（局域网）' : ''}`
    : '';
  $('#interceptChk').checked = !!state.proxy.intercept;
  if (document.activeElement !== $('#kwInput')) $('#kwInput').value = state.proxy.keyword || '';
  if (document.activeElement !== $('#upstreamInput')) $('#upstreamInput').value = state.proxy.upstream || '';
  if (document.activeElement !== $('#proxyPort') && running) $('#proxyPort').value = state.proxy.port;
  $('#proxyHint').textContent = `127.0.0.1:${running ? state.proxy.port : 8080}`;
}

function renderPending(items) {
  state.pending = items || [];
  $('#pendCount').textContent = state.pending.length;
  $('#pendCount').style.display = state.pending.length ? '' : 'none';
  const sig = state.pending.map(i => i.id).join(',');
  if (sig === state.pendingSig) return;
  state.pendingSig = sig;

  const box = $('#pendingList');
  if (!state.pending.length) {
    box.innerHTML = '<div class="empty-tip">暂无待处理请求<br>开启拦截后，经过代理的请求会出现在这里</div>';
    state.selId = null;
    return;
  }
  if (state.selId && !state.pending.some(i => i.id === state.selId)) {
    state.selId = null;
    $('#intEditor').value = '';
    $('#intInfo').textContent = '';
  }
  box.innerHTML = state.pending.map(i => `
    <div class="int-item ${i.id === state.selId ? 'sel' : ''}" data-id="${i.id}">
      <div class="line1"><span class="m">${escapeHtml(i.method)}</span><span class="u">${escapeHtml(i.url)}</span></div>
      <div class="t">${escapeHtml(i.time)} · ${escapeHtml(i.host)}</div>
    </div>`).join('');

  box.querySelectorAll('.int-item').forEach(el => {
    el.addEventListener('click', () => selectPending(el.dataset.id));
  });

  if (!state.selId) selectPending(state.pending[0].id);
}

function selectPending(id) {
  const item = state.pending.find(i => i.id === id);
  if (!item) return;
  state.selId = id;
  $$('.int-item').forEach(el => el.classList.toggle('sel', el.dataset.id === id));
  $('#intEditor').value = item.raw;
  $('#intInfo').textContent = `${item.method} ${item.host}`;
}

async function resolvePending(action) {
  if (!state.selId) { toast('请先选择一条待处理请求', true); return; }
  const id = state.selId;
  const raw = $('#intEditor').value;
  try {
    await api('/api/intercept/resolve', { id, action, raw });
    state.selId = null;
    state.pendingSig = '';
    $('#intEditor').value = '';
    $('#intInfo').textContent = '';
    toast(action === 'drop' ? '已丢弃' : '已放行');
    pollOnce();
  } catch (e) { toast(e.message, true); }
}

async function pollOnce() {
  try {
    const st = await api('/api/state');
    updateProxyUI(st.proxy);
    if (st.caPath) $('#caPath').textContent = st.caPath;
    const it = await api('/api/intercept');
    renderPending(it.items);
  } catch { /* ignore */ }
}

/* ---------------- Host 碰撞 ---------------- */

function openCollide() {
  if (!$('#reqEditor').value.trim()) { toast('请先在 Repeater 写一条请求报文', true); return; }
  const ct = $('#connectTo').value.trim();
  if (ct) $('#colTarget').value = ct;
  if ($('#colScheme').value !== $('#schemeSel').value) $('#colScheme').value = $('#schemeSel').value;
  renderCollide();
  $('#collideModal').classList.remove('hidden');
  setTimeout(() => $('#colHosts').focus(), 50);
}

function closeCollide() {
  $('#collideModal').classList.add('hidden');
}

async function runCollide() {
  const target = $('#colTarget').value.trim();
  if (!target) { toast('请填写连接目标（IP:端口）', true); $('#colTarget').focus(); return; }
  const hosts = $('#colHosts').value.split('\n').map(s => s.trim()).filter(s => s && !s.startsWith('#'));
  if (!hosts.length) { toast('Host 列表为空', true); $('#colHosts').focus(); return; }
  const raw = $('#reqEditor').value;
  if (!raw.trim()) { toast('Repeater 里的请求报文为空', true); return; }

  const btn = $('#btnRunCollide');
  btn.disabled = true;
  btn.textContent = '碰撞中…';
  $('#colStat').textContent = `正在测试 ${hosts.length} 个 Host…`;
  try {
    const d = await api('/api/collide', {
      raw,
      scheme: $('#colScheme').value,
      connectTo: target,
      hosts,
      threads: parseInt($('#colThreads').value, 10) || 8,
    });
    if (!d.ok) { toast(d.error || '碰撞失败', true); $('#colStat').textContent = ''; return; }
    state.collide = d;
    renderCollide();
    toast(`完成：${d.total} 个，命中 ${d.distinct} 个`);
  } catch (e) {
    toast(e.message, true);
    $('#colStat').textContent = '';
  } finally {
    btn.disabled = false;
    btn.textContent = '开始碰撞';
  }
}

function renderCollide() {
  const d = state.collide;
  const tb = $('#colBody');
  if (!d) {
    tb.innerHTML = '<tr><td colspan="6" class="rp-empty">还没有结果</td></tr>';
    $('#colStat').textContent = '用当前请求报文逐个替换 Host 头发送，跟原 Host 的响应对比。';
    return;
  }
  const b = d.base || {};
  const baseText = b.error
    ? `原 Host ${b.host || '(无)'} 请求失败：${b.error}`
    : `基线 ${b.host || '(无)'} → HTTP ${b.status} · ${fmtBytes(b.length)}${b.title ? ' · ' + b.title : ''}`;
  const failed = (d.items || []).filter(x => x.error).length;
  $('#colStat').textContent =
    `${baseText}　|　共 ${d.total} 个，命中 ${d.distinct}，失败 ${failed}，耗时 ${d.elapsed} ms`;

  if (!d.items || !d.items.length) {
    tb.innerHTML = '<tr><td colspan="6" class="rp-empty">没有结果</td></tr>';
    return;
  }
  tb.innerHTML = d.items.map((r, i) => `<tr class="${r.distinct ? 'col-hit' : ''}" data-i="${i}">
      <td class="col-host">${escapeHtml(r.host)}${r.distinct ? '<span class="dist-tag">差异</span>' : ''}</td>
      <td class="c-st ${statusClass(r.status)}">${r.error ? '-' : r.status}</td>
      <td class="c-len">${r.error ? '-' : fmtBytes(r.length)}</td>
      <td>${r.error ? `<span class="col-err">${escapeHtml(r.error)}</span>` : `<span class="col-title">${escapeHtml(r.title || '')}</span>`}</td>
      <td class="c-dur">${r.error ? '-' : Math.round(r.ms) + 'ms'}</td>
      <td><button class="btn xs" data-act="fill" ${r.error ? 'disabled' : ''}>填入</button></td>
    </tr>`).join('');
}

// 替换报文里的 Host 头（没有就插在请求行下面）
function setHostHeader(raw, host) {
  const norm = raw.replace(/\r\n/g, '\n');
  const idx = norm.indexOf('\n\n');
  const head = idx >= 0 ? norm.slice(0, idx) : norm;
  const rest = idx >= 0 ? norm.slice(idx) : '';
  const lines = head.split('\n');
  let found = false;
  for (let i = 1; i < lines.length; i++) {
    if (/^host\s*:/i.test(lines[i])) { lines[i] = 'Host: ' + host; found = true; }
  }
  if (!found) lines.splice(1, 0, 'Host: ' + host);
  return lines.join('\n') + rest;
}

// 把某个 Host 的结果填回 Repeater 并立即发送
function fillCollide(host) {
  $('#reqEditor').value = setHostHeader($('#reqEditor').value, host);
  localStorage.setItem('goburp-req', $('#reqEditor').value);
  const target = $('#colTarget').value.trim();
  if (target) {
    $('#connectTo').value = target;
    localStorage.setItem('goburp-connect', target);
  }
  if ($('#colScheme').value !== $('#schemeSel').value) $('#schemeSel').value = $('#colScheme').value;
  closeCollide();
  switchTab('repeater');
  scheduleParse();
  sendRequest();
}

/* ---------------- 历史 ---------------- */

async function loadHistory() {
  try {
    const d = await api('/api/history');
    state.history = d.items || [];
    renderHistory();
  } catch (e) { toast(e.message, true); }
}

function renderHistory() {
  const q = state.filter.q.toLowerCase();
  const src = state.filter.src;
  const rows = state.history.filter(e => {
    if (src && e.source !== src) return false;
    if (!q) return true;
    return (e.url + ' ' + e.method + ' ' + e.status + ' ' + (e.note || '')).toLowerCase().includes(q);
  });
  $('#histCount').textContent = `共 ${state.history.length} 条，显示 ${rows.length} 条`;
  const tb = $('#histBody');
  if (!rows.length) {
    tb.innerHTML = '<tr><td colspan="9" style="text-align:center;color:var(--dim);padding:30px">暂无记录</td></tr>';
    return;
  }
  tb.innerHTML = rows.map(e => `
    <tr data-id="${e.id}">
      <td class="c-id">${e.id}</td>
      <td class="c-time">${escapeHtml(e.time)}</td>
      <td class="c-src"><span class="src-tag ${e.source}">${escapeHtml(e.source)}</span></td>
      <td class="c-m">${escapeHtml(e.method)}</td>
      <td class="url-cell" title="${escapeHtml(e.url)}">${escapeHtml(e.url)}</td>
      <td class="c-st ${statusClass(e.status)}">${e.status || '-'}</td>
      <td class="c-len">${fmtBytes(e.length)}</td>
      <td class="c-dur">${e.duration}ms</td>
      <td class="c-note">${escapeHtml(e.note || '')}</td>
    </tr>`).join('');
  tb.querySelectorAll('tr[data-id]').forEach(tr => {
    tr.addEventListener('click', () => loadHistoryDetail(tr.dataset.id));
  });
}

async function loadHistoryDetail(id) {
  try {
    const d = await api('/api/history/detail?id=' + encodeURIComponent(id));
    const reqText = bytesToText(b64ToBytes(d.reqB64));
    $('#reqEditor').value = reqText;
    localStorage.setItem('goburp-req', reqText);
    scheduleParse();

    const respBytes = b64ToBytes(d.respB64);
    const bodyBytes = b64ToBytes(d.bodyB64);
    const m = d.meta || {};
    state.resp = {
      ok: true,
      status: m.status || 0,
      statusText: '',
      headers: parseHeadersFromRaw(bytesToText(respBytes)),
      rawB64: d.respB64,
      bodyB64: d.bodyB64,
      bodyText: bytesToText(bodyBytes),
      isText: !looksBinary(bodyBytes),
      bodyLen: bodyBytes.length,
      contentType: m.mime || '',
      durationMs: m.duration || 0,
    };
    $('#respMeta').innerHTML =
      `<b class="${statusClass(m.status)}">HTTP ${m.status || '-'}</b>` +
      ` &nbsp;·&nbsp; ${fmtBytes(bodyBytes.length)}` +
      ` &nbsp;·&nbsp; ${m.duration || 0} ms` +
      (m.mime ? ` &nbsp;·&nbsp; ${escapeHtml(String(m.mime).split(';')[0])}` : '');
    renderResp();
    switchTab('repeater');
  } catch (e) { toast(e.message, true); }
}

/* ---------------- MCP ---------------- */

let mcpLoaded = false;

async function loadMcpInfo(force) {
  if (mcpLoaded && !force) return;
  try {
    const d = await (await fetch('/api/mcp/info')).json();
    if (!d.ok) throw new Error(d.error || '接口异常');
    mcpLoaded = true;

    $('#mcpEndpoint').textContent = d.endpoint;
    $('#mcpMeta').textContent = `MCP ${d.protocolVersion} · ${d.tools.length} 个工具 · 无状态 Streamable HTTP`;
    $('#mcpToolCount').textContent = `${d.tools.length} 个`;

    $('#mcpCmdCli').textContent = `claude mcp add --transport http goburp ${d.endpoint}`;
    $('#mcpCmdJson').textContent = JSON.stringify({ mcpServers: { goburp: { type: 'http', url: d.endpoint } } }, null, 2);
    $('#mcpCmdCurl').textContent =
      `curl -s -X POST ${d.endpoint} \\\n` +
      `  -H 'Content-Type: application/json' \\\n` +
      `  -d '{"jsonrpc":"2.0","id":1,"method":"tools/list"}'`;

    $('#mcpTools').innerHTML = d.tools.map(t => `
      <div class="mcp-tool">
        <div class="mcp-tool-name">${escapeHtml(t.name)}</div>
        <div class="mcp-tool-title">${escapeHtml(t.title)}</div>
        <div class="mcp-tool-desc">${escapeHtml(t.description)}</div>
      </div>`).join('');
  } catch (e) {
    $('#mcpEndpoint').textContent = '—';
    $('#mcpMeta').textContent = '无法连接本地服务：' + e.message;
  }
}

function panelMcpInit() {
  $('#panel-mcp').addEventListener('click', (e) => {
    const pre = e.target.closest('pre.cmd');
    if (pre && !e.target.closest('.btn')) copyText(pre.textContent, '已复制');
  });
}

/* ---------------- 初始化 ---------------- */
function initSplitter() {
  const sp = $('#splitter');
  let dragging = false;
  sp.addEventListener('mousedown', (e) => {
    dragging = true;
    sp.classList.add('dragging');
    document.body.style.userSelect = 'none';
    e.preventDefault();
  });
  window.addEventListener('mousemove', (e) => {
    if (!dragging) return;
    const rect = $('#panel-repeater').getBoundingClientRect();
    let w = ((e.clientX - rect.left) / rect.width) * 100;
    w = Math.max(18, Math.min(82, w));
    $('#paneReq').style.flex = `0 0 ${w}%`;
  });
  window.addEventListener('mouseup', () => {
    dragging = false;
    sp.classList.remove('dragging');
    document.body.style.userSelect = '';
  });
}

/* 拦截区：待处理列表 / 编辑框 之间的竖向分割条，宽度按百分比记忆 */
function initIntSplitter() {
  const area = $('.intercept-area');
  const sp = $('#intSplitter');
  const list = $('.int-list-wrap');
  if (!area || !sp || !list) return;

  const MIN = 20, MAX = 82;
  const cur = () => parseFloat(list.style.flex.split(' ').pop()) || 50;
  const apply = (p) => {
    p = Math.max(MIN, Math.min(MAX, p));
    list.style.flex = `0 0 ${p}%`;
    return p;
  };
  const save = () => {
    const p = parseFloat(list.style.flex.split(' ').pop());
    if (p > 0) localStorage.setItem('goburp-int-split', p);
  };

  const saved = parseFloat(localStorage.getItem('goburp-int-split'));
  if (saved >= MIN && saved <= MAX) apply(saved);

  let dragging = false;
  const onMove = (e) => {
    if (!dragging) return;
    const r = area.getBoundingClientRect();
    if (!r.width) return;
    apply(((e.clientX - r.left) / r.width) * 100);
  };
  const onUp = () => {
    if (!dragging) return;
    dragging = false;
    sp.classList.remove('dragging');
    document.body.style.userSelect = '';
    document.body.style.cursor = '';
    save();
  };

  // pointer + mouse 两套事件都接（pointerdown 时顺带指针捕获），重复触发是幂等的
  const start = (e) => {
    if (e.button !== 0) return;
    dragging = true;
    sp.classList.add('dragging');
    document.body.style.userSelect = 'none';
    document.body.style.cursor = 'col-resize';
    if (e.pointerId != null) { try { sp.setPointerCapture(e.pointerId); } catch (_) {} }
    e.preventDefault();
  };
  sp.addEventListener('pointerdown', start);
  sp.addEventListener('mousedown', start);
  window.addEventListener('pointermove', onMove);
  window.addEventListener('mousemove', onMove);
  window.addEventListener('pointerup', onUp);
  window.addEventListener('mouseup', onUp);
  window.addEventListener('pointercancel', onUp);
  window.addEventListener('blur', onUp);
  sp.addEventListener('lostpointercapture', onUp);

  // 点中分割条后可用 ←/→ 微调；双击恢复默认
  sp.tabIndex = 0;
  sp.addEventListener('keydown', (e) => {
    if (e.key !== 'ArrowLeft' && e.key !== 'ArrowRight') return;
    e.preventDefault();
    apply(cur() + (e.key === 'ArrowRight' ? 2 : -2));
    save();
  });
  sp.addEventListener('dblclick', () => {
    list.style.flex = '';
    localStorage.removeItem('goburp-int-split');
  });
}

function init() {
  applyTheme(localStorage.getItem('goburp-theme') || 'dark');

  // Tab（支持 #proxy / #history 这类直达链接）
  const hashTab = location.hash.slice(1);
  if (hashTab && $('#panel-' + hashTab)) switchTab(hashTab);

  // Tab
  $$('.tab').forEach(b => b.addEventListener('click', () => switchTab(b.dataset.tab)));
  $('#themeBtn').addEventListener('click', () => {
    applyTheme(document.documentElement.dataset.theme === 'dark' ? 'light' : 'dark');
  });

  // Repeater
  const savedReq = localStorage.getItem('goburp-req');
  if (savedReq) $('#reqEditor').value = savedReq;
  const savedConn = localStorage.getItem('goburp-connect');
  if (savedConn) $('#connectTo').value = savedConn;
  $('#connectTo').addEventListener('input', () => {
    localStorage.setItem('goburp-connect', $('#connectTo').value.trim());
  });
  $('#reqEditor').addEventListener('input', () => {
    localStorage.setItem('goburp-req', $('#reqEditor').value);
    scheduleParse();
  });
  $('#reqEditor').addEventListener('keydown', (e) => {
    if ((e.ctrlKey || e.metaKey) && e.key === 'Enter') { e.preventDefault(); sendRequest(); }
    if (e.key === 'Tab') {
      e.preventDefault();
      const ta = e.target;
      const s = ta.selectionStart;
      ta.value = ta.value.slice(0, s) + '    ' + ta.value.slice(ta.selectionEnd);
      ta.selectionStart = ta.selectionEnd = s + 4;
    }
  });
  $('#btnSend').addEventListener('click', sendRequest);
  $('#btnFormat').addEventListener('click', () => {
    $('#reqEditor').value = formatRaw($('#reqEditor').value);
    localStorage.setItem('goburp-req', $('#reqEditor').value);
    scheduleParse();
    toast('已整理请求格式');
  });
  // 转换菜单
  const cmenu = $('#convertMenu');
  const showMenu = (on) => cmenu.classList.toggle('hidden', !on);
  $('#btnConvert').addEventListener('click', (e) => {
    e.stopPropagation();
    showMenu(cmenu.classList.contains('hidden'));
  });
  cmenu.addEventListener('click', (e) => {
    const b = e.target.closest('button[data-to]');
    if (!b) return;
    showMenu(false);
    runConvert(b.dataset.to);
  });
  document.addEventListener('click', (e) => {
    if (!e.target.closest('.menu-wrap')) showMenu(false);
  });
  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') { showMenu(false); closeCode(); }
  });

  // 代码弹窗 / 响应复制
  $('#btnCloseCode').addEventListener('click', closeCode);
  $('#codeModal').addEventListener('click', (e) => { if (e.target.id === 'codeModal') closeCode(); });
  $('#btnCopyCode').addEventListener('click', () => copyText($('#codeModal')._text, '代码已复制'));
  $('#btnCopyResp').addEventListener('click', () => copyText(currentRespText(), '已复制当前视图内容'));

  $('#urlBox').addEventListener('keydown', async (e) => {
    if (e.key !== 'Enter') return;
    const url = e.target.value.trim();
    if (!url) return;
    try {
      const d = await api('/api/build', { url });
      if (!d.ok) { toast(d.error || '生成失败', true); return; }
      $('#reqEditor').value = d.raw.replace(/\r\n/g, '\n');
      localStorage.setItem('goburp-req', $('#reqEditor').value);
      $('#schemeSel').value = d.scheme;
      scheduleParse();
      e.target.value = '';
      toast('已生成请求模板');
    } catch (err) { toast(err.message, true); }
  });

  // 响应视图切换
  $('#respViews').addEventListener('click', (e) => {
    const b = e.target.closest('button');
    if (!b) return;
    state.view = b.dataset.view;
    $$('#respViews button').forEach(x => x.classList.toggle('active', x === b));
    renderResp();
  });

  initSplitter();
  initIntSplitter();

  // Proxy
  $('#btnProxyToggle').addEventListener('click', async () => {
    try {
      if (state.proxy.running) {
        await api('/api/proxy/stop', {});
        toast('代理已停止');
      } else {
        const port = parseInt($('#proxyPort').value, 10) || 8080;
        const d = await api('/api/proxy/start', { port, lan: $('#proxyLan').checked });
        if (!d.ok) { toast(d.error || '启动失败', true); return; }
        toast(`代理已启动，端口 ${d.proxy.port}`);
        updateProxyUI(d.proxy);
      }
      pollOnce();
    } catch (e) { toast(e.message, true); }
  });

  $('#interceptChk').addEventListener('change', async (e) => {
    try {
      const d = await api('/api/proxy/config', { intercept: e.target.checked });
      updateProxyUI(d.proxy);
      toast(e.target.checked ? '拦截已开启' : '拦截已关闭');
    } catch (err) { toast(err.message, true); }
  });

  let kwTimer = null;
  $('#kwInput').addEventListener('input', () => {
    clearTimeout(kwTimer);
    kwTimer = setTimeout(async () => {
      try {
        const d = await api('/api/proxy/config', { keyword: $('#kwInput').value });
        state.proxy = d.proxy;
      } catch { /* ignore */ }
    }, 400);
  });

  let upTimer = null;
  $('#upstreamInput').addEventListener('input', () => {
    clearTimeout(upTimer);
    upTimer = setTimeout(async () => {
      const d = await api('/api/proxy/config', { upstream: $('#upstreamInput').value });
      state.proxy = d.proxy;
    }, 500);
  });

  $('#btnForward').addEventListener('click', () => resolvePending('forward'));
  $('#btnDrop').addEventListener('click', () => resolvePending('drop'));

  // 证书一键安装 / 移除
  $('#btnInstallCA').addEventListener('click', async () => {
    const btn = $('#btnInstallCA');
    btn.disabled = true;
    btn.textContent = '安装中…';
    try {
      const d = await api('/api/ca/install', {});
      if (d.ok) toast(d.message || '证书已安装');
      else toast(d.error || '安装失败', true);
    } catch (e) { toast(e.message, true); }
    finally { btn.disabled = false; btn.textContent = '一键安装到信任区'; }
  });
  $('#btnUninstallCA').addEventListener('click', async () => {
    try {
      const d = await api('/api/ca/uninstall', {});
      if (d.ok) toast(d.message || '已移除'); else toast(d.error || '移除失败', true);
    } catch (e) { toast(e.message, true); }
  });
  $('#btnOpenDir').addEventListener('click', async () => {
    try { await api('/api/app/open-dir', {}); } catch (e) { toast(e.message, true); }
  });

  $('#btnForwardAll').addEventListener('click', async () => {
    try {
      const d = await api('/api/intercept/forwardall', {});
      toast(`已放行 ${d.count} 条`);
      pollOnce();
    } catch (e) { toast(e.message, true); }
  });
  $('#intEditor').addEventListener('keydown', (e) => {
    if ((e.ctrlKey || e.metaKey) && e.key === 'Enter') { e.preventDefault(); resolvePending('forward'); }
  });

  // ===== Host 碰撞 =====
  $('#btnCollide').addEventListener('click', openCollide);
  $('#btnCloseCollide').addEventListener('click', closeCollide);
  $('#btnRunCollide').addEventListener('click', runCollide);
  $('#collideModal').addEventListener('click', (e) => {
    if (e.target === $('#collideModal')) closeCollide();
  });
  $('#colHosts').addEventListener('keydown', (e) => {
    if ((e.ctrlKey || e.metaKey) && e.key === 'Enter') { e.preventDefault(); runCollide(); }
  });
  $('#colBody').addEventListener('click', (e) => {
    const btn = e.target.closest('button[data-act="fill"]');
    if (!btn || btn.disabled) return;
    const tr = btn.closest('tr');
    const i = parseInt(tr.dataset.i, 10);
    const r = state.collide && state.collide.items ? state.collide.items[i] : null;
    if (r) fillCollide(r.host);
  });

  // History
  $('#btnRefreshHist').addEventListener('click', loadHistory);
  $('#btnClearHist').addEventListener('click', async () => {
    await api('/api/history/clear', {});
    loadHistory();
    toast('历史已清空');
  });
  $('#histSearch').addEventListener('input', (e) => {
    state.filter.q = e.target.value;
    renderHistory();
  });
  $('#histSource').addEventListener('change', (e) => {
    state.filter.src = e.target.value;
    renderHistory();
  });

  // 加解密
  buildCryptoMenu();
  syncCryptoParams();
  $('#cryptoOp').addEventListener('change', () => {
    syncCryptoParams();
    if ($('#cryptoIn').value) runCrypto();
  });
  $('#btnCryptoRun').addEventListener('click', runCrypto);
  $('#cryptoIn').addEventListener('input', () => {
    $('#cryptoInMeta').textContent = $('#cryptoIn').value.length + ' 字符';
  });
  $('#cryptoIn').addEventListener('keydown', (e) => {
    if ((e.ctrlKey || e.metaKey) && e.key === 'Enter') { e.preventDefault(); runCrypto(); }
  });
  $('#btnCryptoSwap').addEventListener('click', () => {
    const out = $('#cryptoOut').value;
    if (!out) { toast('输出为空', true); return; }
    $('#cryptoIn').value = out;
    $('#cryptoOut').value = '';
    $('#cryptoInMeta').textContent = out.length + ' 字符';
    toast('已把输出换到输入区');
  });
  $('#btnCryptoToInput').addEventListener('click', () => {
    const out = $('#cryptoOut').value;
    if (!out) return;
    $('#cryptoIn').value = out;
    $('#cryptoInMeta').textContent = out.length + ' 字符';
    toast('已放到输入区，可继续套下一层');
  });
  $('#btnCryptoCopy').addEventListener('click', () => copyText($('#cryptoOut').value, '结果已复制'));

  // MCP 页：复制接入地址，点代码块也能复制
  $('#btnCopyMcp').addEventListener('click', () => copyText($('#mcpEndpoint').textContent, '已复制接入地址'));
  panelMcpInit();

  // 轮询
  pollOnce();
  setInterval(pollOnce, 900);

  scheduleParse();

  // 上报渲染状态（后端写日志，便于确认界面已正常加载）
  fetch('/api/client/info', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({
      title: document.title,
      width: innerWidth,
      height: innerHeight,
      dpr: devicePixelRatio,
      panels: document.querySelectorAll('.panel').length,
      ua: navigator.userAgent.slice(0, 160),
    }),
  }).catch(() => {});
}

document.addEventListener('DOMContentLoaded', init);

/* ============ 选区右键菜单：剪切/复制/粘贴 + 选中内容编码解码 ============ */
// [编码 op, 编码名, 解码 op, 解码名]，op 与「加解密」页共用 /api/crypto
const CTX_OPS = [
  ['url.encodeStrict', 'URL 编码', 'url.decode', 'URL 解码'],
  ['b64.encode', 'Base64 编码', 'b64.decode', 'Base64 解码'],
  ['hex.encode', 'Hex 编码', 'hex.decode', 'Hex 解码'],
  ['unicode.encode', 'Unicode 编码', 'unicode.decode', 'Unicode 解码'],
];

let ctxSel = null; // {ta, s, en} 右键那一刻的选区，防止点菜单后选区丢失

function ctxHide() {
  $('#ctxMenu').classList.add('hidden');
  ctxSel = null;
}

function ctxShow(e) {
  const ta = e.target && e.target.closest ? e.target.closest('textarea') : null;
  if (!ta || ta.readOnly) return; // 非输入区继续用浏览器原生菜单
  const s = ta.selectionStart, en = ta.selectionEnd;
  const has = en > s;
  ctxSel = { ta, s, en };

  const cell = (label, hint) => `<span>${label}</span>` + (hint ? `<kbd>${hint}</kbd>` : '');
  const dis = has ? '' : 'disabled';
  let html = '<div class="ctx-grid">';
  html += `<button data-act="cut" ${dis}>${cell('剪切', 'Ctrl+X')}</button>`;
  html += `<button data-act="copy" ${dis}>${cell('复制', 'Ctrl+C')}</button>`;
  html += `<button data-act="paste">${cell('粘贴', 'Ctrl+V')}</button>`;
  html += `<button data-act="all">${cell('全选', 'Ctrl+A')}</button>`;
  html += '</div><div class="ctx-sep"></div>';
  html += '<div class="ctx-grid">';
  html += `<button data-act="file" class="ctx-wide">${cell('插入文件…', '拖入 / 选择')}</button>`;
  html += '</div><div class="ctx-sep"></div>';
  html += `<div class="ctx-sec">${has ? '选中内容编码 / 解码' : '先选中文本，再编码 / 解码'}</div>`;
  html += '<div class="ctx-grid">';
  for (const [encOp, encLabel, decOp, decLabel] of CTX_OPS) {
    html += `<button data-op="${encOp}" ${dis}>${cell(encLabel)}</button>`;
    html += `<button data-op="${decOp}" ${dis}>${cell(decLabel)}</button>`;
  }
  html += '</div>';

  const menu = $('#ctxMenu');
  menu.innerHTML = html;
  menu.style.left = '0px';
  menu.style.top = '0px';
  menu.classList.remove('hidden');

  const r = menu.getBoundingClientRect();
  let x = e.clientX, y = e.clientY;
  if (x + r.width > innerWidth - 8) x = Math.max(8, innerWidth - r.width - 8);
  if (y + r.height > innerHeight - 8) y = Math.max(8, innerHeight - r.height - 8);
  menu.style.left = x + 'px';
  menu.style.top = y + 'px';
  e.preventDefault();
}

// 替换选区：优先走 execCommand，保留浏览器撤销栈并自动触发 input 事件
function ctxReplace(ta, text, s, en, keepSel) {
  ta.focus();
  ta.setSelectionRange(s, en);
  let ok = false;
  try { ok = document.execCommand('insertText', false, text); } catch { ok = false; }
  if (!ok) {
    ta.setRangeText(text, s, en, 'end');
    ta.dispatchEvent(new Event('input', { bubbles: true }));
  }
  if (keepSel && text) ta.setSelectionRange(s, s + text.length);
}

async function ctxRun(ev) {
  const b = ev.target.closest('button');
  if (!b || !ctxSel) return;
  const { ta, s, en } = ctxSel;
  const sel = ta.value.slice(s, en);
  const act = b.dataset.act, op = b.dataset.op;

  if (act === 'all') { ta.focus(); ta.select(); ctxHide(); return; }
  if (act === 'file') { ctxHide(); openFileModal(ta, s, en); return; }
  if (act === 'copy') { await copyText(sel, '已复制选中内容'); ctxHide(); return; }
  if (act === 'cut') {
    await copyText(sel, '已剪切选中内容');
    ctxReplace(ta, '', s, en, false);
    ctxHide();
    return;
  }
  if (act === 'paste') {
    let txt = '';
    try { txt = await navigator.clipboard.readText(); }
    catch { toast('浏览器拒绝读取剪贴板，请用 Ctrl+V 粘贴', true); ctxHide(); return; }
    if (!txt) { toast('剪贴板为空', true); ctxHide(); return; }
    ctxReplace(ta, txt, s, en, false);
    ctxHide();
    return;
  }
  if (op) {
    if (!sel) { ctxHide(); return; }
    try {
      const d = await api('/api/crypto', { op, input: sel });
      if (!d.ok) { toast(d.error || '处理失败', true); ctxHide(); return; }
      ctxReplace(ta, d.output, s, en, true); // 结果保持选中，便于连续解
      toast(b.textContent.trim() + '：已替换选中内容');
    } catch (err) { toast(err.message, true); }
    ctxHide();
  }
}

function initCtxMenu() {
  document.addEventListener('contextmenu', ctxShow);
  const menu = $('#ctxMenu');
  menu.addEventListener('mousedown', (e) => e.preventDefault()); // 保住原输入框的选区
  menu.addEventListener('click', ctxRun);
  document.addEventListener('click', (e) => {
    if (!e.target.closest('.ctx-menu')) ctxHide();
  });
  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') ctxHide();
  });
  window.addEventListener('resize', ctxHide);
  document.addEventListener('scroll', ctxHide, true);
}

document.addEventListener('DOMContentLoaded', initCtxMenu);

/* ============ 插入文件：拖入 / 选择 → 光标处插入二进制占位 ============ */
// 文本框里只放 {{@file:id}}，真实字节由后端在发送前注入；报文结构一个字都不动
let fileSel = null;   // {ta, s, en}：右键那一刻的输入框与选区

function openFileModal(ta, s, en) {
  const pos = typeof s === 'number' ? s : ta.selectionStart;
  fileSel = { ta, s: pos, en: typeof en === 'number' ? Math.max(en, pos) : pos };
  fileHint('');
  $('#fileModal').classList.remove('hidden');
  loadCachedFiles();
}

function closeFileModal() {
  $('#fileModal').classList.add('hidden');
  fileSel = null;
}

function fileHint(msg, isErr) {
  const el = $('#fileHint');
  el.textContent = msg || '';
  el.className = 'hint' + (isErr ? ' err' : '');
}

async function loadCachedFiles() {
  const wrap = $('#fileList');
  try {
    const d = await api('/api/files');
    if (!d.ok || !d.files.length) {
      wrap.innerHTML = '<div class="file-empty">还没有缓存的文件</div>';
      return;
    }
    wrap.innerHTML = d.files.map(f =>
      `<button class="file-row" data-id="${f.id}" data-name="${escapeHtml(f.name)}" data-mime="${escapeHtml(f.mime)}" data-token="{{@file:${f.id}}}" title="点击重新插入">
         <span class="file-name">${escapeHtml(f.name)}</span>
         <span class="file-meta">${escapeHtml(f.mime)} · ${fmtBytes(f.size)}</span>
       </button>`).join('');
  } catch (e) {
    wrap.innerHTML = '<div class="file-empty">读取缓存失败：' + escapeHtml(e.message) + '</div>';
  }
}

async function uploadAndInsert(files) {
  if (!files || !files.length) return;
  fileHint('上传中…');
  try {
    const fd = new FormData();
    for (const f of files) fd.append('file', f, f.name);
    const r = await fetch('/api/file', { method: 'POST', body: fd });
    const t = await r.text();
    let d;
    try { d = JSON.parse(t); } catch { throw new Error(t || ('HTTP ' + r.status)); }
    if (!d.ok) throw new Error(d.error || '上传失败');
    const info = insertFileTokens(d.files);
    if (!info) throw new Error('没有可插入的输入框');
    closeFileModal();
    const one = d.files.length === 1;
    toast(`已在光标处插入 ${one ? '占位符' : d.files.length + ' 个占位符'}：${d.files.map(f => f.name).join('、')}（发送时替换成真实字节）`);
  } catch (e) {
    fileHint(e.message, true);
  }
}

// 在光标 / 选区处直接插入占位符，不改 Content-Type、不加分段头
// Content-Length 只按当前占位文本同步一下（发送时后端会按真实字节重算）
function insertFileTokens(files) {
  const sel = fileSel;
  if (!sel || !files || !files.length) return null;
  const { ta, s, en } = sel;
  const tokens = files.map(f => f.token || `{{@file:${f.id}}}`).join('\n');
  const old = ta.value;

  let text = old.slice(0, s) + tokens + old.slice(en);
  let caret = s + tokens.length;

  // 同步 Content-Length：改头会平移后面的正文，插入点得跟着挪
  const m = /\r?\n\r?\n/.exec(text);
  if (m) {
    const sepAt = m.index;
    const nl = m[0].includes('\r') ? '\r\n' : '\n';
    const head = text.slice(0, sepAt), body = text.slice(sepAt + m[0].length);
    const lines = head.split(/\r?\n/);
    const at = lines.findIndex(l => /^content-length\s*:/i.test(l));
    if (at >= 0) {
      const real = body.replace(/\r?\n/g, '\r\n').length;
      const before = lines[at].length;
      lines[at] = `Content-Length: ${real}`;
      const delta = lines[at].length - before;
      if (delta) {
        text = lines.join(nl) + m[0] + body;
        if (s > sepAt) caret += delta; // 插入点在正文里，头变长会让它右移
      }
    }
  }

  ctxReplace(ta, text, 0, old.length, false);
  if (caret >= 0) ta.setSelectionRange(caret, caret);
  return { count: files.length };
}

function initFileModal() {
  const drop = $('#fileDrop'), input = $('#fileInput');
  drop.addEventListener('click', () => input.click());
  input.addEventListener('change', () => {
    const fs = [...input.files];
    input.value = '';
    uploadAndInsert(fs);
  });
  ['dragenter', 'dragover'].forEach(t => drop.addEventListener(t, (e) => {
    e.preventDefault();
    drop.classList.add('over');
  }));
  ['dragleave', 'dragend', 'drop'].forEach(t => drop.addEventListener(t, (e) => {
    e.preventDefault();
    drop.classList.remove('over');
  }));
  drop.addEventListener('drop', (e) => {
    const fs = e.dataTransfer && e.dataTransfer.files ? [...e.dataTransfer.files] : [];
    if (fs.length) uploadAndInsert(fs);
  });
  // 防止拖到弹窗外被浏览器直接打开文件
  window.addEventListener('dragover', (e) => e.preventDefault());
  window.addEventListener('drop', (e) => e.preventDefault());

  $('#btnFileClose').addEventListener('click', closeFileModal);
  $('#btnFileClear').addEventListener('click', async () => {
    try {
      const d = await api('/api/files/clear', {});
      toast(d.ok ? `已清空 ${d.removed} 个缓存文件` : '清空失败', !d.ok);
      loadCachedFiles();
    } catch (e) { fileHint(e.message, true); }
  });
  $('#fileModal').addEventListener('click', (e) => {
    if (e.target === $('#fileModal')) closeFileModal();
  });
  $('#fileList').addEventListener('click', (e) => {
    const b = e.target.closest('.file-row');
    if (!b) return;
    const r = insertFileTokens([{ id: b.dataset.id, name: b.dataset.name, mime: b.dataset.mime, token: b.dataset.token }]);
    if (r) {
      closeFileModal();
      toast('已重新插入 ' + b.dataset.name);
    }
  });
  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape' && !$('#fileModal').classList.contains('hidden')) closeFileModal();
  });
}

document.addEventListener('DOMContentLoaded', initFileModal);
