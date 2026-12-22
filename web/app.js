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
  if (name === 'breakpoint') bpLoad();
}

/* ---------------- 自动换行 ---------------- */

// 放到 body 的 class 上，Repeater / 拦截编辑 / 断点替换报文 / 加解密 / Intruder 的文本框统一生效
function applyWrap(on) {
  document.body.classList.toggle('wrap-on', !!on);
  const b = $('#btnWrap');
  if (!b) return;
  b.classList.toggle('toggle-on', !!on);
  b.setAttribute('aria-pressed', on ? 'true' : 'false');
  b.title = on
    ? '自动换行：开（长行折行显示，点击改为横向滚动）'
    : '自动换行：关（长行横向滚动，点击改为自动折行）';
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

/* ---------------- 敏感信息提取 ---------------- */

function sensMatches(text, re, onMatch) {
  re.lastIndex = 0;
  const out = [];
  let m;
  while ((m = re.exec(text)) !== null) {
    if (!m[0]) { re.lastIndex++; continue; }
    const v = onMatch(m, m.index);
    if (v != null) out.push(v);
  }
  return out;
}

// 从任意文本中提取手机号 / 用户名 / 身份证号 / 邮箱 / 银行卡号 / IP / URL 链接 / 密钥 Token，按类别分组去重
function extractSensitiveInfo(text) {
  // 仅用于身份证号与银行卡号互斥（都可能是 18 位数字），其余类别允许在互相包含的场景（如 URL 里的邮箱）各自提取
  const claims = [];
  const overlaps = (s, e) => claims.some(([a, b]) => s < b && e > a);
  const claim = (s, e) => claims.push([s, e]);
  const found = { phone: [], username: [], idcard: [], email: [], bankcard: [], ip: [], url: [], token: [] };

  // 身份证号优先占位，避免 62 开头的号码被当成银行卡号
  sensMatches(text, /(?<![0-9A-Za-z])[1-9]\d{5}(?:18|19|20)\d{2}(?:0[1-9]|1[0-2])(?:0[1-9]|[12]\d|3[01])\d{3}[0-9Xx](?![0-9A-Za-z])/g, (m, i) => {
    const e = i + m[0].length;
    if (overlaps(i, e)) return null;
    claim(i, e);
    return m[0].toUpperCase();
  }).forEach(v => found.idcard.push(v));

  sensMatches(text, /(?<![0-9A-Za-z])(?:62\d{14,17}|4\d{15}|5[1-5]\d{14}|3[47]\d{13})(?![0-9A-Za-z])/g, (m, i) => {
    const e = i + m[0].length;
    if (overlaps(i, e)) return null;
    claim(i, e);
    return m[0];
  }).forEach(v => found.bankcard.push(v));

  sensMatches(text, /(?<![0-9A-Za-z])(?:\+?86[-\s]?)?1[3-9]\d(?:[-\s]?\d{4}){2}(?![0-9A-Za-z])/g, (m) => {
    const d = m[0].replace(/\D/g, '');
    const n = d.length === 13 && d.startsWith('86') ? d.slice(2) : d;
    return n.length === 11 ? n : null;
  }).forEach(v => found.phone.push(v));

  // 用户名字段："username": "alice" / user_name=alice / 用户名: 张三
  const skipSensVal = (v) => /^[\*xX•·-]+$/.test(v) || /^(?:null|true|false|undefined|none)$/i.test(v);
  sensMatches(text, /(["']?)([A-Za-z_][A-Za-z0-9_-]*)\1(\s*[:=]\s*)["']?([^"'&\s,;{}\[\]]{1,})/g, (m) => {
    const norm = m[2].toLowerCase().replace(/[^a-z0-9]/g, '');
    if (!/^(?:username|user|uname|nickname|nick|account|accountname|login|loginname|displayname|membername|realname)$/.test(norm)) return null;
    const val = m[4].trim();
    return val && !skipSensVal(val) ? val : null;
  }).forEach(v => found.username.push(v));
  sensMatches(text, /(["']?)(用户名称|用户账号|用户帐号|用户名|账号|帐号|登录名|昵称|姓名)\1(\s*[:=]\s*)["']?([^"'&\s,;{}\[\]]{1,})/g, (m) => {
    const val = m[4].trim();
    return val && !skipSensVal(val) ? val : null;
  }).forEach(v => found.username.push(v));
  // XML 标签形态：<username>alice</username>
  sensMatches(text, /<(?:user_?name|user|uname|nick_?name|account|login_?name)\b[^>]*>([^<]{1,200})<\/[a-z0-9_-]+>/gi, (m) => {
    const val = m[1].trim();
    return val && !skipSensVal(val) ? val : null;
  }).forEach(v => found.username.push(v));

  sensMatches(text, /(?<![A-Za-z0-9._%+-])[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}(?![A-Za-z0-9-])/g, (m) => m[0])
    .forEach(v => found.email.push(v));

  sensMatches(text, /(?<![\d.])(?:(?:25[0-5]|2[0-4]\d|1\d{2}|[1-9]?\d)\.){3}(?:25[0-5]|2[0-4]\d|1\d{2}|[1-9]?\d)(?![\d.])/g, (m) => m[0])
    .forEach(v => found.ip.push(v));

  // URL 链接：http(s) / ftp，只收 ASCII 合法 URL 字符，去掉句末标点，要求带主机名
  sensMatches(text, /(?:https?|ftp):\/\/[A-Za-z0-9\-._~:/?#\[\]@!$&()*+,;=%]+/gi, (m) => {
    let u = m[0].replace(/[.,;:!?]+$/, '');
    while (u.endsWith(')')) {
      const opens = (u.match(/\(/g) || []).length;
      const closes = (u.match(/\)/g) || []).length;
      if (closes <= opens) break;
      u = u.slice(0, -1);
    }
    return /^[a-z][a-z0-9+.-]*:\/\/[^/?#\s]+/i.test(u) ? u : null;
  }).forEach(v => found.url.push(v));

  // JWT
  sensMatches(text, /\beyJ[A-Za-z0-9_-]{6,}\.[A-Za-z0-9_-]{6,}\.[A-Za-z0-9_-]*/g, (m) => m[0])
    .forEach(v => found.token.push(v));

  // 常见厂商前缀密钥
  sensMatches(text, /\b(?:(?:sk|pk)_(?:live|test)_[A-Za-z0-9]{10,}|sk-[A-Za-z0-9_-]{16,}|gh[pousr]_[A-Za-z0-9]{20,}|AKIA[0-9A-Z]{16}|xox[baprs]-[A-Za-z0-9-]{10,})\b/g, (m) => m[0])
    .forEach(v => found.token.push(v));

  // Bearer / Basic 认证凭据
  sensMatches(text, /\b(?:Bearer|Basic)\s+([A-Za-z0-9._~+/=-]{8,})/gi, (m) => m[1])
    .forEach(v => found.token.push(v));

  // key=value / "key": "value" 形态的敏感字段
  sensMatches(text, /(["']?)([A-Za-z_][A-Za-z0-9_-]*)\1(\s*[:=]\s*)["']?([^"'&\s,;{}\[\]]{4,})/g, (m) => {
    const key = m[2];
    const norm = key.toLowerCase().replace(/[^a-z0-9]/g, '');
    if (!/(?:password|passwd|pwd|secret|token|apikey|authorization|credential|privatekey|accesskey|sessionid)$/.test(norm)) return null;
    const val = m[4];
    if (skipSensVal(val)) return null;
    return `${key}=${val}`;
  }).forEach(v => found.token.push(v));

  const cats = [
    ['phone', '手机号'],
    ['username', '用户名'],
    ['idcard', '身份证号'],
    ['email', '邮箱'],
    ['bankcard', '银行卡号'],
    ['ip', 'IP 地址'],
    ['url', 'URL 链接'],
    ['token', '密钥/Token'],
  ];
  const groups = [];
  let total = 0;
  for (const [type, label] of cats) {
    const values = Array.from(new Set(found[type]));
    if (!values.length) continue;
    groups.push({ type, label, count: values.length, values });
    total += values.length;
  }
  return { total, groups };
}

const SENS_ROW_LIMIT = 2000;
let sensState = { data: { total: 0, groups: [] }, tab: '', q: '' };

function sensRenderTabs() {
  const { data, tab } = sensState;
  const tabs = data.groups.map((g) => ({
    key: g.type,
    html: `${escapeHtml(g.label)} <span class="cnt">(${g.count})</span>`,
  }));
  tabs.push({ key: 'json', html: 'JSON' });
  $('#sensTabs').innerHTML = tabs
    .map((t) => `<button type="button" class="sens-tab${t.key === tab ? ' active' : ''}" data-tab="${escapeHtml(t.key)}">${t.html}</button>`)
    .join('');
}

function sensRenderRows() {
  const isJson = sensState.tab === 'json';
  $('#sensTableWrap').classList.toggle('hidden', isJson);
  $('#sensJson').classList.toggle('hidden', !isJson);
  $('#sensSearchBar').classList.toggle('hidden', isJson);
  if (isJson) return;

  const g = sensState.data.groups.find((x) => x.type === sensState.tab);
  const tb = $('#sensRows'), empty = $('#sensEmpty');
  const input = $('#sensSearch'), info = $('#sensSearchInfo');
  input.classList.remove('err');
  info.classList.remove('err');
  info.textContent = '';
  if (!g) {
    tb.innerHTML = '';
    empty.textContent = '没有可显示的敏感信息';
    empty.classList.remove('hidden');
    return;
  }

  let re = null;
  let invalid = false;
  const q = sensState.q.trim();
  if (q) {
    try { re = new RegExp(q, 'i'); }
    catch { invalid = true; }
  }
  let list = re ? g.values.filter((v) => re.test(v)) : g.values;
  if (invalid) {
    input.classList.add('err');
    info.classList.add('err');
    info.textContent = '正则表达式无效';
  } else if (q) {
    info.textContent = `匹配 ${list.length} 条`;
  }

  const shown = list.slice(0, SENS_ROW_LIMIT);
  tb.innerHTML = shown
    .map((v, i) => `<tr><td class="sens-idx">${i + 1}</td><td class="sens-val">${escapeHtml(v)}</td></tr>`)
    .join('');
  empty.classList.toggle('hidden', list.length > 0);
  if (!list.length) empty.textContent = '没有匹配搜索条件的内容';
  if (list.length > SENS_ROW_LIMIT) {
    info.textContent = (info.textContent ? info.textContent + '，' : '') + `仅显示前 ${SENS_ROW_LIMIT} 条`;
  }
}

function openSensitive() {
  const r = state.resp;
  if (!r) { toast('请先发送请求，再提取响应中的敏感信息', true); return; }
  if (r.isText === false) { toast('响应不是文本内容（二进制），已跳过提取', true); return; }
  let text = bytesToText(b64ToBytes(r.bodyB64));
  // JSON 里可能有 \uXXXX 转义，补充解码后的键名与字符串值一起扫描
  const obj = tryJSON(text);
  if (obj !== undefined) {
    const leaves = [];
    (function walk(v, d) {
      if (d > 12 || v == null) return;
      if (typeof v === 'string') leaves.push(v);
      else if (Array.isArray(v)) v.forEach((x) => walk(x, d + 1));
      else if (typeof v === 'object') Object.entries(v).forEach(([k, x]) => { leaves.push(k); walk(x, d + 1); });
    })(obj, 0);
    if (leaves.length) text += '\n' + leaves.join('\n');
  }
  const data = extractSensitiveInfo(text);
  sensState = { data, tab: data.groups.length ? data.groups[0].type : 'json', q: '' };
  $('#sensTotal').textContent = data.total + ' 条';
  $('#sensSearch').value = '';
  const json = JSON.stringify(data, null, 2);
  $('#sensJson').innerHTML = highlightJSON(json);
  $('#sensModal')._json = json;
  sensRenderTabs();
  sensRenderRows();
  $('#sensModal').classList.remove('hidden');
}

function closeSensitive() { $('#sensModal').classList.add('hidden'); }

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

// 把一段文本送到「加解密」页的输入区并切过去
function cryptoSetInput(text, label) {
  switchTab('crypto');
  $('#cryptoIn').value = text;
  $('#cryptoInMeta').textContent = text.length + ' 字符';
  $('#cryptoOut').value = '';
  $('#cryptoOutMeta').textContent = '';
  $('#cryptoIn').focus();
  toast(`已把${label}送到加解密（${text.length} 字符）`);
}

/* ---------------- 代理 ---------------- */

const POOL_TYPE_LABEL = { http: 'HTTP 代理', https: 'HTTPS 代理', socks4: 'SOCKS4', socks5: 'SOCKS5' };
const POOL_TYPE_ORDER = ['http', 'https', 'socks4', 'socks5'];
let poolState = null;
let poolTab = 'all';

function updatePoolSummary(p) {
  if (!p) return;
  const pool = p.pool || { total: 0, enabled: 0, mode: 'rotate', every: 5 };
  const badge = $('#poolBadge');
  if (badge) badge.textContent = String(pool.enabled || 0);
  const el = $('#poolStatus');
  if (!el) return;
  const manual = (p.upstream || '').trim();
  const bits = [];
  if (manual) bits.push(`手动上游：${manual}（优先于代理池）`);
  if ((pool.enabled || 0) > 0) {
    const modeTxt = pool.mode === 'fixed' ? '不轮换' : `每 ${pool.every || 5} 次轮换`;
    let curTxt = '';
    if (pool.active) {
      curTxt = ` · 当前 ${pool.active.spec}`;
      if (pool.mode === 'rotate') curTxt += `（${Math.min(pool.used || 0, pool.every || 5)}/${pool.every || 5}）`;
    }
    bits.push(`代理池启用 ${pool.enabled}/${pool.total || 0}（${modeTxt}${curTxt}）`);
  } else if (!manual) {
    bits.push((pool.total || 0) > 0 ? `代理池 ${pool.total} 个代理均未启用（直连）` : '未配置上游代理池');
  }
  el.textContent = bits.join(' ｜ ');
}

function poolSyncModeUI() {
  const fixed = $('#poolMode').value === 'fixed';
  const wrap = $('#poolEveryWrap');
  if (wrap) wrap.classList.toggle('off', fixed);
  const every = $('#poolEvery');
  if (every) every.disabled = fixed;
}

function updatePoolSummaryFromState(extra) {
  const summary = poolState ? {
    total: poolState.total || 0,
    enabled: poolState.enabled || 0,
    mode: poolState.mode || 'rotate',
    every: poolState.every || 5,
    used: poolState.used || 0,
    active: poolState.active || null,
  } : null;
  if (!summary) return;
  state.proxy.pool = summary;
  if (extra) {
    if ('effectiveUpstream' in extra) state.proxy.effectiveUpstream = extra.effectiveUpstream;
    if ('manualUpstream' in extra) state.proxy.upstream = extra.manualUpstream;
  }
  updatePoolSummary(state.proxy);
}

function poolApply(d) {
  if (!d || !d.state) return;
  poolState = d.state;
  updatePoolSummaryFromState(d);
  $('#poolMode').value = poolState.mode || 'rotate';
  $('#poolEvery').value = poolState.every || 5;
  poolSyncModeUI();
  if (!poolTab) poolTab = 'all';
  renderPoolModal();
}

function renderPoolModal() {
  if (!poolState) return;
  const st = poolState;
  const byType = st.byType || {};
  const tabs = [{ key: 'all', label: '全部', total: st.total || 0, enabled: st.enabled || 0 }];
  for (const t of POOL_TYPE_ORDER) {
    const c = byType[t] || { total: 0, enabled: 0 };
    tabs.push({ key: t, label: POOL_TYPE_LABEL[t], total: c.total || 0, enabled: c.enabled || 0 });
  }
  if (!tabs.some((t) => t.key === poolTab)) poolTab = 'all';
  $('#poolTabs').innerHTML = tabs.map((t) =>
    `<button type="button" class="sens-tab${t.key === poolTab ? ' active' : ''}" data-ptab="${t.key}" title="已启用 / 总数">${escapeHtml(t.label)} <span class="cnt">(${t.enabled}/${t.total})</span></button>`
  ).join('');
  $('#poolTotal').textContent = `${st.enabled || 0}/${st.total || 0} 启用`;

  // 状态条
  const modeTxt = st.mode === 'fixed'
    ? '不轮换：固定使用当前代理，失效时自动切换下一个'
    : `每 ${st.every || 5} 次请求轮换下一个`;
  let curTxt = '';
  if ((st.enabled || 0) === 0) {
    curTxt = st.total > 0 ? '未启用任何代理，当前直连' : '代理池为空';
  } else if (st.active) {
    const a = st.active;
    const usedTxt = st.mode === 'fixed' ? '' : ` <span class="meta">已用 ${Math.min(st.used || 0, st.every || 5)}/${st.every || 5}</span>`;
    curTxt = `当前：<span class="pool-cur">${escapeHtml(a.spec || (a.type + '://' + a.hostPort))}</span>${a.label ? ' <span class="meta">· ' + escapeHtml(a.label) + '</span>' : ''}${usedTxt}`;
  } else {
    curTxt = `已启用 ${st.enabled} 个，下次请求自动选择`;
  }
  const manual = (state.proxy && state.proxy.upstream || '').trim();
  const manualTxt = manual
    ? `<span class="pool-warn">手动上游已填写：${escapeHtml(manual)}（优先于代理池，可在 Proxy 页清空）</span>`
    : '';
  const invalidTxt = (st.invalid || 0) > 0
    ? `<span class="pool-warn">验证失效 ${st.invalid} 个（已自动停用，可点「删除失效」清理）</span>`
    : '';
  $('#poolStatusBar').innerHTML = `<span>${escapeHtml(modeTxt)}</span><span>${curTxt}</span>${invalidTxt}${manualTxt}`;

  // 列表
  const list = (st.proxies || []).filter((p) => poolTab === 'all' || p.type === poolTab);
  const invalidInTab = list.filter((p) => p.invalid).length;
  const pruneBtn = $('#btnPoolPrune');
  if (pruneBtn) {
    pruneBtn.disabled = invalidInTab === 0;
    pruneBtn.textContent = invalidInTab > 0 ? `删除失效 (${invalidInTab})` : '删除失效';
    pruneBtn.title = invalidInTab > 0
      ? `删除当前页签下 ${invalidInTab} 个验证失效的代理`
      : '当前页签下没有验证失效的代理，先点「一键验证」';
  }
  const empty = $('#poolEmpty');
  const tb = $('#poolRows');
  if (!list.length) {
    tb.innerHTML = '';
    empty.textContent = poolTab === 'all'
      ? '代理池为空，点右上角「导入」粘贴代理池内容，会自动解析地址、延时与归属地。'
      : `当前分类（${POOL_TYPE_LABEL[poolTab] || poolTab}）下还没有代理，点「导入」添加；无协议前缀的行按导入时选择的类型归类。`;
    empty.classList.remove('hidden');
  } else {
    empty.classList.add('hidden');
    tb.innerHTML = list.map((p, i) => {
      let stateTag = '';
      if (p.invalid) {
        stateTag = `<span class="pool-tag fail" title="验证未通过：${escapeHtml(p.verifyError || '')}">失效</span>`;
      } else if (p.active) stateTag = '<span class="pool-tag cur">当前</span>';
      else if (p.cooling) stateTag = `<span class="pool-tag fail" title="${escapeHtml(p.lastError || '')}">冷却中</span>`;
      else if (p.fails > 0) stateTag = `<span class="pool-tag fail" title="${escapeHtml(p.lastError || '')}">失败 ${p.fails}</span>`;
      const auth = p.user ? `<span class="pool-auth">${escapeHtml(p.user)}${p.hasPass ? ':***' : ''}</span>` : '';
      return `<tr class="pool-row${p.active ? ' pool-row-active' : ''}${p.enabled ? '' : ' pool-row-off'}" data-id="${escapeHtml(p.id)}">
        <td class="pool-idx">${i + 1}</td>
        <td><div class="pool-addr" title="${escapeHtml(p.spec || '')}"><span class="pool-type-tag">${escapeHtml(p.type)}</span><span class="pool-host">${escapeHtml(p.host)}:${p.port}</span>${auth}</div></td>
        <td class="pool-loc" title="${escapeHtml(p.label || '')}">${escapeHtml(p.label || '—')}</td>
        <td class="pool-delay">${p.delayMs ? p.delayMs + ' ms' : '—'}</td>
        <td class="pool-state">${stateTag || '<span class="meta">—</span>'}</td>
        <td class="pool-switch"><input type="checkbox" class="switch sm pool-toggle" data-id="${escapeHtml(p.id)}" ${p.enabled ? 'checked' : ''} title="${p.enabled ? '点击停用' : '点击启用'}"></td>
        <td class="pool-del"><button type="button" class="btn xs danger pool-delete" data-id="${escapeHtml(p.id)}" title="删除该代理">删</button></td>
      </tr>`;
    }).join('');
  }
  $('#poolFootMeta').textContent = `共 ${st.total || 0} 个 · 启用 ${st.enabled || 0} 个 · 当前列表 ${list.length} 个`;
}

async function poolRefresh() {
  try {
    const d = await api('/api/upstream/pool');
    if (!d.ok) { toast(d.error || '读取代理池失败', true); return; }
    poolApply(d);
  } catch (e) { toast(e.message, true); }
}

async function openPoolModal() {
  $('#poolModal').classList.remove('hidden');
  await poolRefresh();
}

async function poolConfig(patch) {
  try {
    const d = await api('/api/upstream/pool/config', patch);
    if (!d.ok) { toast(d.error || '保存失败', true); return; }
    poolApply(d);
    toast('轮换设置已保存');
  } catch (e) { toast(e.message, true); }
}

async function poolVerify() {
  const btn = $('#btnPoolVerify');
  if (!btn || btn.disabled) return;
  const typ = poolTab || 'all';
  const old = btn.textContent;
  btn.disabled = true;
  btn.textContent = '验证中…';
  const pruneBtn = $('#btnPoolPrune');
  if (pruneBtn) pruneBtn.disabled = true;
  try {
    const d = await api('/api/upstream/pool/verify', { type: typ });
    if (!d.ok) { toast(d.error || '验证失败', true); return; }
    poolApply(d);
    const r = d.result || {};
    const failPart = (r.failed || 0) > 0 ? `，失效 ${r.failed} 个（已自动停用）` : '';
    toast(`已验证 ${r.verified ?? 0} 个：通过 ${r.passed ?? 0}${failPart}`);
  } catch (e) { toast(e.message, true); }
  finally {
    btn.disabled = false;
    btn.textContent = old;
    if (poolState) renderPoolModal();
  }
}

async function poolPrune() {
  const btn = $('#btnPoolPrune');
  if (!btn || btn.disabled) return;
  const typ = poolTab || 'all';
  try {
    const d = await api('/api/upstream/pool/prune', { type: typ });
    if (!d.ok) { toast(d.error || '删除失败', true); return; }
    poolApply(d);
    if ((d.removed || 0) > 0) toast(`已删除 ${d.removed} 个失效代理`);
    else toast('当前页签下没有失效代理');
  } catch (e) { toast(e.message, true); }
}

async function poolBatch(enabled) {
  const typ = poolTab || 'all';
  try {
    const d = await api('/api/upstream/pool/batch', { type: typ, enabled });
    if (!d.ok) { toast(d.error || '操作失败', true); return; }
    poolApply(d);
    toast(`${enabled ? '已批量启用' : '已批量停用'} ${d.matched ?? 0} 个代理`);
  } catch (e) { toast(e.message, true); }
}

function openPoolImport() {
  $('#poolImportText').value = '';
  $('#poolImportMsg').textContent = '';
  $('#poolImportType').value = 'socks5';
  $('#poolImportModal').classList.remove('hidden');
  setTimeout(() => $('#poolImportText').focus(), 30);
}

function closePoolImport() { $('#poolImportModal').classList.add('hidden'); }

async function runPoolImport() {
  const text = $('#poolImportText').value;
  if (!text.trim()) {
    $('#poolImportMsg').textContent = '请先粘贴代理池内容';
    $('#poolImportText').focus();
    return;
  }
  const btn = $('#btnPoolImportRun');
  btn.disabled = true;
  btn.textContent = '解析中…';
  try {
    const d = await api('/api/upstream/pool/import', { text, defaultType: $('#poolImportType').value });
    if (!d.ok) {
      $('#poolImportMsg').textContent = d.error || '导入失败';
      toast(d.error || '导入失败', true);
      return;
    }
    const r = d.result || {};
    const parts = [`新增 ${r.added || 0} 个`];
    if (r.updated) parts.push(`更新 ${r.updated} 个`);
    if (r.skipped) parts.push(`跳过重复 ${r.skipped} 个`);
    if (r.ignored) parts.push(`忽略无效 ${r.ignored} 行`);
    closePoolImport();
    poolApply(d);
    toast('导入完成：' + parts.join('，'));
  } catch (e) {
    $('#poolImportMsg').textContent = e.message;
    toast(e.message, true);
  } finally {
    btn.disabled = false;
    btn.textContent = '解析并添加';
  }
}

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
  updatePoolSummary(state.proxy);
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
    if ($('#panel-breakpoint').classList.contains('active')) bpPoll();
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

async function exportHistoryProject() {
  try {
    const r = await fetch('/api/history/export');
    if (!r.ok) throw new Error('导出失败（HTTP ' + r.status + '）');
    const blob = await r.blob();
    const cd = r.headers.get('Content-Disposition') || '';
    const m = /filename="?([^";]+)"?/.exec(cd);
    const name = m ? m[1] : 'goburp-project.json';
    const url = URL.createObjectURL(blob);
    const a = document.createElement('a');
    a.href = url;
    a.download = name;
    document.body.appendChild(a);
    a.click();
    a.remove();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
    toast(`已导出项目：${r.headers.get('X-History-Count') || state.history.length} 条历史`);
  } catch (e) {
    toast(e.message, true);
  }
}

async function importHistoryProject(file) {
  if (!file) return;
  if (!file.size) { toast('文件是空的', true); return; }
  if (file.size > 512 * 1024 * 1024) { toast('项目文件过大（上限 512MB）', true); return; }
  const btn = $('#btnImportHist');
  const label = btn.textContent;
  btn.disabled = true;
  btn.textContent = '导入中…';
  try {
    const text = await file.text();
    const r = await fetch('/api/history/import', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: text,
    });
    let d;
    try { d = await r.json(); } catch { throw new Error('不是有效的项目文件'); }
    if (!d.ok) throw new Error(d.error || '导入失败');
    await loadHistory();
    const skip = d.skipped ? `，跳过 ${d.skipped} 条（重复或无效）` : '';
    toast(`已导入 ${d.imported} 条${skip}，当前共 ${d.total} 条`);
  } catch (e) {
    toast('导入失败：' + e.message, true);
  } finally {
    btn.disabled = false;
    btn.textContent = label;
  }
}

function initHistDrop() {
  const panel = $('#panel-history');
  let depth = 0;
  const hasFiles = (e) => !!(e.dataTransfer && Array.from(e.dataTransfer.types || []).includes('Files'));
  panel.addEventListener('dragenter', (e) => {
    if (!hasFiles(e)) return;
    e.preventDefault();
    depth++;
    panel.classList.add('dragging');
  });
  panel.addEventListener('dragover', (e) => {
    if (!hasFiles(e)) return;
    e.preventDefault();
    e.dataTransfer.dropEffect = 'copy';
  });
  panel.addEventListener('dragleave', (e) => {
    if (!hasFiles(e)) return;
    depth = Math.max(0, depth - 1);
    if (!depth) panel.classList.remove('dragging');
  });
  panel.addEventListener('drop', (e) => {
    if (!hasFiles(e)) return;
    e.preventDefault();
    depth = 0;
    panel.classList.remove('dragging');
    const file = e.dataTransfer.files && e.dataTransfer.files[0];
    if (file) importHistoryProject(file);
  });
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

  // 自动换行开关（全局生效，默认开启）
  const wrapPref = localStorage.getItem('goburp-wrap');
  applyWrap(wrapPref !== '0');
  $('#btnWrap').addEventListener('click', () => {
    const on = !document.body.classList.contains('wrap-on');
    applyWrap(on);
    localStorage.setItem('goburp-wrap', on ? '1' : '0');
    toast(on ? '已开启自动换行' : '已关闭自动换行（长行改为横向滚动）');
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

  // 敏感信息提取弹窗
  $('#btnSensitive').addEventListener('click', openSensitive);
  $('#btnCloseSens').addEventListener('click', closeSensitive);
  $('#sensModal').addEventListener('click', (e) => { if (e.target.id === 'sensModal') closeSensitive(); });
  $('#btnCopySens').addEventListener('click', () => copyText($('#sensModal')._json || '', '敏感信息 JSON 已复制'));
  $('#sensTabs').addEventListener('click', (e) => {
    const b = e.target.closest('.sens-tab');
    if (!b) return;
    sensState.tab = b.dataset.tab;
    sensRenderTabs();
    sensRenderRows();
  });
  let sensSearchTimer = null;
  $('#sensSearch').addEventListener('input', (e) => {
    clearTimeout(sensSearchTimer);
    const v = e.target.value;
    sensSearchTimer = setTimeout(() => { sensState.q = v; sensRenderRows(); }, 120);
  });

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
      updatePoolSummary(state.proxy);
    }, 500);
  });

  // 上游代理池
  $('#btnProxyPool').addEventListener('click', openPoolModal);
  $('#btnPoolClose').addEventListener('click', () => $('#poolModal').classList.add('hidden'));
  $('#poolModal').addEventListener('click', (e) => { if (e.target.id === 'poolModal') $('#poolModal').classList.add('hidden'); });
  $('#btnPoolRefresh').addEventListener('click', poolRefresh);
  $('#poolMode').addEventListener('change', () => {
    poolSyncModeUI();
    poolConfig({ mode: $('#poolMode').value });
  });
  $('#poolEvery').addEventListener('change', () => {
    let v = parseInt($('#poolEvery').value, 10);
    if (!Number.isFinite(v) || v < 1) v = 1;
    if (v > 9999) v = 9999;
    $('#poolEvery').value = v;
    if ($('#poolMode').value === 'rotate') poolConfig({ every: v });
  });
  $('#btnPoolVerify').addEventListener('click', poolVerify);
  $('#btnPoolPrune').addEventListener('click', poolPrune);
  $('#btnPoolBatchOn').addEventListener('click', () => poolBatch(true));
  $('#btnPoolBatchOff').addEventListener('click', () => poolBatch(false));
  $('#poolTabs').addEventListener('click', (e) => {
    const b = e.target.closest('[data-ptab]');
    if (!b) return;
    poolTab = b.dataset.ptab;
    renderPoolModal();
  });
  $('#poolRows').addEventListener('change', async (e) => {
    const cb = e.target.closest('.pool-toggle');
    if (!cb) return;
    const id = cb.dataset.id;
    const enabled = cb.checked;
    try {
      const d = await api('/api/upstream/pool/toggle', { id, enabled });
      if (!d.ok) { cb.checked = !enabled; toast(d.error || '操作失败', true); return; }
      poolApply(d);
    } catch (err) { cb.checked = !enabled; toast(err.message, true); }
  });
  $('#poolRows').addEventListener('click', async (e) => {
    const b = e.target.closest('.pool-delete');
    if (!b) return;
    try {
      const d = await api('/api/upstream/pool/delete', { id: b.dataset.id });
      if (!d.ok) { toast(d.error || '删除失败', true); return; }
      poolApply(d);
      toast('已删除该代理');
    } catch (err) { toast(err.message, true); }
  });
  $('#btnPoolImport').addEventListener('click', openPoolImport);
  $('#btnPoolImportCancel').addEventListener('click', closePoolImport);
  $('#btnPoolImportRun').addEventListener('click', runPoolImport);
  $('#poolImportModal').addEventListener('click', (e) => { if (e.target.id === 'poolImportModal') closePoolImport(); });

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
  $('#btnExportHist').addEventListener('click', exportHistoryProject);
  $('#btnImportHist').addEventListener('click', () => $('#histImportFile').click());
  $('#histImportFile').addEventListener('change', (e) => {
    const f = e.target.files && e.target.files[0];
    e.target.value = '';
    if (f) importHistoryProject(f);
  });
  initHistDrop();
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
  bpInit();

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
let ctxHist = null; // 历史页右键的记录 id

function ctxHide() {
  $('#ctxMenu').classList.add('hidden');
  ctxSel = null;
  ctxHist = null;
  $$('#histBody tr.ctx-on').forEach(tr => tr.classList.remove('ctx-on'));
}

function ctxPlace(e) {
  const menu = $('#ctxMenu');
  menu.style.left = '0px';
  menu.style.top = '0px';
  const r = menu.getBoundingClientRect();
  let x = e.clientX, y = e.clientY;
  if (x + r.width > innerWidth - 8) x = Math.max(8, innerWidth - r.width - 8);
  if (y + r.height > innerHeight - 8) y = Math.max(8, innerHeight - r.height - 8);
  menu.style.left = x + 'px';
  menu.style.top = y + 'px';
  e.preventDefault();
}

// 历史页流量右键：发送到断点 / 重发 / 发送到加解密
function ctxShowHist(e, tr) {
  const id = Number(tr.dataset.id);
  if (!id) return;
  ctxSel = null;
  ctxHist = id;
  $$('#histBody tr.ctx-on').forEach(x => x.classList.remove('ctx-on'));
  tr.classList.add('ctx-on');

  let html = '<div class="ctx-grid">';
  html += '<button data-hact="bp" class="ctx-wide" title="套用为断点规则：自动填好方法 / 主机 / 路径与替换报文">发送到断点</button>';
  html += '<button data-hact="resend" class="ctx-wide" title="按当时实际发出的报文再发一次">重发</button>';
  html += '</div><div class="ctx-sep"></div>';
  html += '<div class="ctx-sec">发送到加解密</div>';
  html += '<div class="ctx-grid">';
  html += '<button data-hact="crypto-req" title="请求体文本填入加解密输入区">请求体</button>';
  html += '<button data-hact="crypto-resp" title="响应体文本填入加解密输入区">响应体</button>';
  html += '</div>';

  const menu = $('#ctxMenu');
  menu.classList.add('narrow');
  menu.innerHTML = html;
  menu.classList.remove('hidden');
  ctxPlace(e);
}

function ctxShow(e) {
  const tr = e.target && e.target.closest ? e.target.closest('#histBody tr[data-id]') : null;
  if (tr) { ctxShowHist(e, tr); return; }
  const ta = e.target && e.target.closest ? e.target.closest('textarea') : null;
  if (!ta || ta.readOnly) return; // 非输入区继续用浏览器原生菜单
  ctxHist = null;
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
  menu.classList.remove('narrow');
  menu.innerHTML = html;
  menu.classList.remove('hidden');
  ctxPlace(e);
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
  if (!b) return;
  const hact = b.dataset.hact;
  if (hact) {
    const id = ctxHist;
    ctxHide();
    if (id) await ctxRunHist(hact, id);
    return;
  }
  if (!ctxSel) return;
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

async function ctxRunHist(act, id) {
  try {
    if (act === 'resend') {
      toast('正在重发 #' + id + '…');
      const r = await api('/api/history/resend', { id });
      if (!r.ok && !r.status) { toast('重发失败：' + (r.error || '未知错误'), true); return; }
      toast(`重发 #${id} → HTTP ${r.status || '-'} · ${fmtBytes(r.bodyLen || 0)} · ${(r.durationMs || 0).toFixed(0)} ms`);
      loadHistory();
      return;
    }
    const d = await api('/api/history/detail?id=' + encodeURIComponent(id));
    if (!d.ok) { toast(d.error || '读取记录失败', true); return; }
    if (act === 'bp') {
      const raw = bytesToText(b64ToBytes(d.reqB64));
      if (!raw.trim()) { toast('该记录没有请求报文', true); return; }
      bpSendFromHistory(raw, id);
      return;
    }
    if (act === 'crypto-req') {
      const raw = bytesToText(b64ToBytes(d.reqB64));
      const mm = raw.match(/\r?\n\r?\n/);
      const body = mm ? raw.slice(mm.index + mm[0].length) : '';
      if (!body) { toast('这条请求没有请求体，可试试「响应体」', true); return; }
      cryptoSetInput(body, '请求体');
      return;
    }
    if (act === 'crypto-resp') {
      const body = bytesToText(b64ToBytes(d.bodyB64));
      if (!body) { toast('这条记录没有响应体', true); return; }
      cryptoSetInput(body, '响应体');
    }
  } catch (e) { toast(e.message, true); }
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

/* ---------------- 断点（URL 命中自动替换报文并发送） ---------------- */

const bpState = { on: false, rules: [], selId: null, dirty: false };
const BP_MODES = { contains: '包含', prefix: '前缀', exact: '完全相同', glob: '通配', regex: '正则' };

function bpRenderStat() {
  const rules = bpState.rules;
  const en = rules.filter(r => r.enabled).length;
  const hits = rules.reduce((a, r) => a + (r.hits || 0), 0);
  const running = !!(state.proxy && state.proxy.running);
  const parts = [];
  if (!running) parts.push('代理未启动');
  parts.push(`规则 ${rules.length} 条（启用 ${en}）`);
  parts.push(`命中 ${hits} 次`);
  $('#bpStat').textContent = parts.join(' · ');
  $('#bpStat').style.color = running ? '' : 'var(--yellow)';
  $('#bpOn').checked = !!bpState.on;
  $('#bpCount').textContent = rules.length;
}

function bpRenderEditMeta() {
  const r = bpState.rules.find(x => x.id === bpState.selId);
  if (!r) {
    $('#bpEditMeta').textContent = bpState.selId ? '' : '新规则（尚未保存）';
    return;
  }
  $('#bpEditMeta').textContent = (r.hits ? `命中 ${r.hits} 次` : '尚未命中') + (r.lastHit ? ` · 最近 ${r.lastHit}` : '');
}

function bpRuleHtml(r, idx, total) {
  const name = r.name ? escapeHtml(r.name) : '（未命名）';
  const method = (r.method || 'ANY').toUpperCase();
  const host = r.host ? ' · ' + escapeHtml(r.host) : '';
  const hitTitle = r.lastHit ? ` title="最近命中 ${escapeHtml(r.lastHit)}"` : '';
  const hits = r.hits
    ? `<span class="th on"${hitTitle}>命中 ${r.hits} 次</span>`
    : '<span class="th">未命中</span>';
  const mode = BP_MODES[r.mode] || r.mode || '包含';
  const rm = r.respMode || 'none';
  const respTag = rm === 'none'
    ? ''
    : `<span class="bp-resp-tag" title="${rm === 'raw' ? '命中后整包替换响应' : '命中后替换响应正文'}">改响应</span>`;
  return `<div class="bp-rule ${r.id === bpState.selId ? 'sel' : ''} ${r.enabled ? '' : 'off'}" data-id="${escapeHtml(r.id)}">
    <div class="bp-rule-main">
      <div class="line1"><span class="m">${escapeHtml(method)}</span><span class="p" title="${escapeHtml(mode + '匹配：' + r.path)}">${escapeHtml(r.path)}</span></div>
      <div class="t"><span class="tl">${name}${host}${respTag}</span>${hits}</div>
    </div>
    <div class="bp-rule-ops">
      <input type="checkbox" class="switch sm bp-row-en" data-act="toggle" ${r.enabled ? 'checked' : ''} title="${r.enabled ? '点击停用该规则' : '点击启用该规则'}">
      <button data-act="up" title="上移（更早匹配）" ${idx === 0 ? 'disabled' : ''}>↑</button>
      <button data-act="down" title="下移（更晚匹配）" ${idx === total - 1 ? 'disabled' : ''}>↓</button>
    </div>
  </div>`;
}

function bpRenderList() {
  bpRenderStat();
  const box = $('#bpRules');
  if (!bpState.rules.length) {
    box.innerHTML = '<div class="empty-tip">还没有断点规则<br>点上方「＋ 新建规则」：填 URL 路径，再写好要替换的请求报文和/或响应修改</div>';
    bpRenderEditMeta();
    return;
  }
  box.innerHTML = bpState.rules.map((r, i) => bpRuleHtml(r, i, bpState.rules.length)).join('');
  bpRenderEditMeta();
}

function bpSyncRespFields() {
  const mode = $('#bpRespMode').value || 'none';
  $('#bpRespBody').classList.toggle('hidden', mode !== 'body');
  $('#bpRespRawWrap').classList.toggle('hidden', mode !== 'raw');
  const hint = $('#bpRespHint');
  if (hint) {
    hint.textContent = mode === 'body'
      ? '命中后自动把响应正文里的查找内容换成替换内容（可勾选正则，替换里用 $1 引用分组），并重算 Content-Length'
      : mode === 'raw'
        ? '命中后先转发请求，再把上游返回的响应整包换成这里的报文（状态行 / 头 / 正文都可改，Content-Length 自动重算）'
        : '不修改返回包；要改返回包时选「正文查找替换」或「整包替换响应」';
  }
}

function bpFillForm(r) {
  $('#bpName').value = r ? (r.name || '') : '';
  $('#bpEnabled').checked = r ? !!r.enabled : true;
  $('#bpMethod').value = r ? ((r.method || 'ANY').toUpperCase()) : 'ANY';
  if (!$('#bpMethod').value) $('#bpMethod').value = 'ANY';
  $('#bpHost').value = r ? (r.host || '') : '';
  $('#bpMode').value = r ? (r.mode || 'contains') : 'contains';
  $('#bpPath').value = r ? (r.path || '') : '';
  $('#bpRaw').value = r ? (r.raw || '') : '';
  const rm = r && r.respMode ? r.respMode : 'none';
  $('#bpRespMode').value = rm;
  if (!$('#bpRespMode').value) $('#bpRespMode').value = 'none';
  $('#bpRespFind').value = r ? (r.respFind || '') : '';
  $('#bpRespRepl').value = r ? (r.respRepl || '') : '';
  $('#bpRespRegex').checked = !!(r && r.respRegex);
  $('#bpRespRaw').value = r ? (r.respRaw || '') : '';
  bpSyncRespFields();
  $('#bpEditTitle').textContent = r ? ('编辑规则' + (r.name ? ' · ' + r.name : '')) : '新建规则';
  $('#btnBpDelete').disabled = !(r && r.id);
  bpState.dirty = false;
  $('#bpDirty').textContent = '';
  bpRenderEditMeta();
}

async function bpLoad() {
  try {
    const d = await api('/api/breakpoints');
    if (!d.ok) return;
    bpState.on = !!d.on;
    bpState.rules = d.rules || [];
    if (bpState.selId && !bpState.rules.some(r => r.id === bpState.selId)) {
      bpState.selId = null;
      bpFillForm(null);
    }
    bpRenderList();
  } catch (e) { toast(e.message, true); }
}

let bpPollBusy = false;
async function bpPoll() {
  if (bpPollBusy) return;
  bpPollBusy = true;
  try {
    const d = await api('/api/breakpoints');
    bpPollBusy = false;
    if (!d.ok) return;
    const rules = d.rules || [];
    const sig = (rs) => JSON.stringify(rs.map(r => [r.id, r.name, r.enabled, r.method, r.host, r.path, r.mode, r.hits || 0, r.lastHit || '', r.raw || '', r.respMode || '', r.respFind || '', r.respRepl || '', !!r.respRegex, r.respRaw || '']));
    if (!!d.on === !!bpState.on && sig(rules) === sig(bpState.rules)) return;
    bpState.on = !!d.on;
    bpState.rules = rules;
    if (bpState.selId && !rules.some(r => r.id === bpState.selId)) {
      bpState.selId = null;
      if (!bpState.dirty) bpFillForm(null);
    }
    bpRenderList();
  } catch { bpPollBusy = false; }
}

function bpMarkDirty() {
  if (!bpState.dirty) {
    bpState.dirty = true;
    $('#bpDirty').textContent = '有未保存的修改';
  }
}

function bpNew() {
  if (bpState.dirty && bpState.selId && !confirm('当前规则有未保存的修改，放弃并新建？')) return;
  bpState.selId = null;
  bpFillForm(null);
  bpRenderList();
  $('#bpName').focus();
}

function bpSelect(id) {
  if (id === bpState.selId) return;
  if (bpState.dirty && bpState.selId && !confirm('当前规则有未保存的修改，放弃并切换？')) return;
  const r = bpState.rules.find(x => x.id === id);
  if (!r) return;
  bpState.selId = id;
  bpFillForm(r);
  bpRenderList();
}

async function bpSave() {
  const body = {
    id: bpState.selId || '',
    name: $('#bpName').value.trim(),
    enabled: $('#bpEnabled').checked,
    method: $('#bpMethod').value,
    host: $('#bpHost').value.trim(),
    mode: $('#bpMode').value,
    path: $('#bpPath').value.trim(),
    raw: $('#bpRaw').value,
    respMode: $('#bpRespMode').value || 'none',
    respFind: $('#bpRespFind').value,
    respRepl: $('#bpRespRepl').value,
    respRegex: $('#bpRespRegex').checked,
    respRaw: $('#bpRespRaw').value,
  };
  if (!body.path) { toast('URL 路径不能为空', true); $('#bpPath').focus(); return; }
  if (!body.raw.trim() && body.respMode === 'none') { toast('替换报文与响应修改不能都空：只改返回包时，请在「响应修改」里选一种方式', true); $('#bpRespMode').focus(); return; }
  if (body.respMode === 'body' && !body.respFind) { toast('请填写响应正文里要查找的内容', true); $('#bpRespFind').focus(); return; }
  if (body.respMode === 'raw' && !body.respRaw.trim()) { toast('请填写整包响应模板（首行如 HTTP/1.1 200 OK）', true); $('#bpRespRaw').focus(); return; }
  try {
    const d = await api('/api/breakpoints/save', body);
    if (!d.ok) { toast(d.error || '保存失败', true); return; }
    bpState.rules = d.rules || [];
    bpState.selId = d.rule.id;
    bpFillForm(d.rule);
    bpRenderList();
    toast(body.id ? '规则已更新' : '规则已新建');
  } catch (e) { toast(e.message, true); }
}

async function bpDelete() {
  const id = bpState.selId;
  if (!id) return;
  const r = bpState.rules.find(x => x.id === id);
  if (!confirm(`删除规则${r && r.name ? '「' + r.name + '」' : ''}？`)) return;
  try {
    const d = await api('/api/breakpoints/delete', { id });
    if (!d.ok) { toast(d.error || '删除失败', true); return; }
    bpState.rules = d.rules || [];
    const first = bpState.rules[0] || null;
    bpState.selId = first ? first.id : null;
    bpFillForm(first);
    bpRenderList();
    toast('规则已删除');
  } catch (e) { toast(e.message, true); }
}

async function bpMove(id, dir) {
  try {
    const d = await api('/api/breakpoints/move', { id, dir });
    if (!d.ok) { toast(d.error || '移动失败', true); return; }
    bpState.rules = d.rules || [];
    bpRenderList();
  } catch (e) { toast(e.message, true); }
}

async function bpToggleRule(id, enabled) {
  const r = bpState.rules.find(x => x.id === id);
  if (!r) return;
  try {
    const d = await api('/api/breakpoints/save', { ...r, enabled });
    if (!d.ok) { toast(d.error || '操作失败', true); bpRenderList(); return; }
    bpState.rules = d.rules || [];
    if (bpState.selId === id && !bpState.dirty) $('#bpEnabled').checked = enabled;
    bpRenderList();
    toast(enabled ? '规则已启用' : '规则已停用');
  } catch (e) { toast(e.message, true); }
}

async function bpToggleOn(on) {
  try {
    const d = await api('/api/breakpoints/config', { on });
    if (!d.ok) { toast(d.error || '操作失败', true); $('#bpOn').checked = !!bpState.on; return; }
    bpState.on = !!d.on;
    bpState.rules = d.rules || [];
    bpRenderList();
    toast(bpState.on ? '断点注入已开启' : '断点注入已关闭');
  } catch (e) { toast(e.message, true); $('#bpOn').checked = !!bpState.on; }
}

// 从报文里提取能自动填进匹配条件的三项：方法 / Host / 路径+查询串
function bpParseReq(raw) {
  const text = String(raw || '').replace(/\r\n/g, '\n').replace(/\r/g, '\n');
  const head = text.split('\n\n')[0] || '';
  const lines = head.split('\n');
  const first = (lines.shift() || '').trim();
  const m = first.match(/^([A-Za-z][A-Za-z0-9_-]*)\s+(\S+)(?:\s+HTTP\/[\d.]+)?$/);
  let method = '', target = '', host = '';
  if (m) { method = m[1].toUpperCase(); target = m[2]; }
  for (const ln of lines) {
    const mm = ln.match(/^\s*host\s*:\s*(.+?)\s*$/i);
    if (mm) { host = mm[1]; break; }
  }
  if (/^[a-z][a-z0-9+.-]*:\/\//i.test(target)) {
    try {
      const u = new URL(target);
      if (!host) host = u.host;
      target = u.pathname + u.search;
    } catch { target = ''; }
  }
  if (target && !target.startsWith('/')) target = ''; // CONNECT host:443 / OPTIONS * 之类不当路径
  return { method, host, path: target };
}

// 把报文填进断点表单：替换报文 + 上面的匹配条件（方法 / 主机包含 / URL 路径 / 匹配方式）
function bpFillFromRaw(raw, opts) {
  const o = opts || {};
  $('#bpRaw').value = raw;
  const info = bpParseReq(raw);
  const sel = $('#bpMethod');
  if (info.method && [...sel.options].some(x => x.value === info.method)) sel.value = info.method;
  else sel.value = 'ANY';
  $('#bpHost').value = info.host || '';
  if (info.path) {
    $('#bpPath').value = info.path;
    $('#bpMode').value = 'contains';
  }
  if (!bpState.selId || !$('#bpName').value.trim() || o.resetName) {
    const p = (info.path || '').split('?')[0];
    $('#bpName').value = [info.method, p].filter(Boolean).join(' ').slice(0, 48);
  }
  bpMarkDirty();
  return info;
}

// toast 里只显示路径部分，太长截断，避免提示条铺满整屏
function bpShortPath(p, n) {
  p = String(p || '').split('?')[0];
  return p.length > n ? p.slice(0, n) + '…' : p;
}

function bpFromReq() {
  const raw = $('#reqEditor') ? $('#reqEditor').value : '';
  if (!raw.trim()) { toast('Repeater 里没有报文，先去 Repeater 写好或粘一条', true); return; }
  const info = bpFillFromRaw(raw);
  const where = [info.method, info.host, bpShortPath(info.path, 40)].filter(Boolean).join(' ');
  if (where) toast('已填入报文并自动匹配：' + where);
  else toast('已填入报文（首行不是标准请求行，匹配条件请手动填）', true);
}

// 历史右键「发送到断点」：新开一条未保存规则并自动带好匹配条件
function bpSendFromHistory(raw, fromId) {
  if (bpState.dirty && bpState.selId && !confirm('当前规则有未保存的修改，放弃并发送到断点？')) return false;
  bpState.selId = null;
  bpFillForm(null);
  bpRenderList();
  const info = bpFillFromRaw(raw, { resetName: true });
  if (!$('#bpName').value.trim()) $('#bpName').value = '流量 #' + fromId;
  switchTab('breakpoint');
  const where = [info.method, info.host, bpShortPath(info.path, 40)].filter(Boolean).join(' ');
  const warn = bpState.on ? '' : '（总开关未开）';
  toast('已发送到断点' + (where ? '：' + where : '') + '，保存后生效' + warn);
  return true;
}

function bpInit() {
  ['bpName', 'bpEnabled', 'bpMethod', 'bpHost', 'bpMode', 'bpPath', 'bpRaw',
    'bpRespMode', 'bpRespFind', 'bpRespRepl', 'bpRespRegex', 'bpRespRaw'].forEach(id => {
    const el = $('#' + id);
    el.addEventListener('input', bpMarkDirty);
    el.addEventListener('change', bpMarkDirty);
  });
  $('#bpRespMode').addEventListener('change', bpSyncRespFields);
  const bpSaveKeys = (e) => {
    if ((e.ctrlKey || e.metaKey) && e.key === 'Enter') { e.preventDefault(); bpSave(); }
  };
  $('#bpRaw').addEventListener('keydown', bpSaveKeys);
  $('#bpRespRaw').addEventListener('keydown', bpSaveKeys);
  $('#bpRespFind').addEventListener('keydown', bpSaveKeys);
  $('#bpRespRepl').addEventListener('keydown', bpSaveKeys);
  $('#bpOn').addEventListener('change', (e) => bpToggleOn(e.target.checked));
  $('#btnBpNew').addEventListener('click', bpNew);
  $('#btnBpSave').addEventListener('click', bpSave);
  $('#btnBpDelete').addEventListener('click', bpDelete);
  $('#btnBpFillReq').addEventListener('click', bpFromReq);
  $('#bpRules').addEventListener('click', (e) => {
    const row = e.target.closest('.bp-rule');
    if (!row) return;
    const act = e.target.closest('[data-act]');
    if (act) {
      e.stopPropagation();
      const a = act.dataset.act;
      if (a === 'up') bpMove(row.dataset.id, -1);
      else if (a === 'down') bpMove(row.dataset.id, 1);
      return;
    }
    bpSelect(row.dataset.id);
  });
  $('#bpRules').addEventListener('change', (e) => {
    const el = e.target.closest('.bp-row-en');
    if (!el) return;
    const row = el.closest('.bp-rule');
    bpToggleRule(row.dataset.id, el.checked);
  });
  bpLoad();
}

/* ---------------- Intruder（爆破） ---------------- */

const intrState = {
  id: '',
  running: false,
  since: 0,
  results: [],
  total: 0,
  base: null,
  scheme: '',
  connectTo: '',
  pollTimer: null,
};

function intrTpl() { return $('#intrEditor').value; }

// 表单状态持久化：模板和 payload 配置刷新页面后还在，重放才有东西可用
const INTR_FORM_IDS = [
  'intrEditor', 'intrLines', 'intrFrom', 'intrTo', 'intrStep', 'intrPad', 'intrBase',
  'intrCharset', 'intrMinLen', 'intrMaxLen', 'intrPrefix', 'intrSuffix',
  'intrAttack', 'intrConc', 'intrDelay', 'intrTimeout', 'intrSrc',
  'intrKeyword', 'intrRegex', 'intrLenDelta', 'intrStopAfter',
  'intrScheme', 'intrConnect',
  'intrDedupe', 'intrStatusDiff', 'intrPersist', 'intrForce',
];

function intrSaveForm() {
  const o = {};
  for (const id of INTR_FORM_IDS) {
    const el = $('#' + id);
    if (!el) continue;
    o[id] = el.type === 'checkbox' ? el.checked : el.value;
  }
  try { localStorage.setItem('goburp-intr', JSON.stringify(o)); } catch { /* 忽略配额错误 */ }
}

function intrLoadForm() {
  let o = null;
  try { o = JSON.parse(localStorage.getItem('goburp-intr') || 'null'); } catch { o = null; }
  if (!o) return;
  for (const [id, v] of Object.entries(o)) {
    const el = $('#' + id);
    if (!el) continue;
    if (el.type === 'checkbox') el.checked = !!v;
    else el.value = v;
  }
}

// 数模板里有多少个 §...§ 位置
function intrSlots() {
  const n = (intrTpl().match(/§/g) || []).length;
  return n < 2 ? 0 : Math.floor(n / 2);
}

function intrPayloadCount() {
  const kind = $('#intrSrc').value;
  if (kind === 'range') {
    const from = parseInt($('#intrFrom').value, 10);
    const to = parseInt($('#intrTo').value, 10);
    let step = parseInt($('#intrStep').value, 10);
    if (!isFinite(from) || !isFinite(to)) return 0;
    if (!step) step = 1;
    const span = Math.abs(to - from);
    if (span === 0) return step > 0 ? 1 : 0;
    if ((to - from) * step < 0) return 0;
    return Math.floor(span / Math.abs(step)) + 1;
  }
  if (kind === 'charset') {
    const chars = [...new Set(($('#intrCharset').value || '').replace(/\s+/g, '').split(''))].length;
    let min = parseInt($('#intrMinLen').value, 10) || 1;
    let max = parseInt($('#intrMaxLen').value, 10) || min;
    if (min < 1) min = 1;
    if (max < min) max = min;
    if (!chars) return 0;
    let total = 0, pow = 1;
    for (let l = 1; l <= max; l++) {
      pow *= chars;
      if (l >= min) {
        total += pow;
        if (total > 1e9) return 1e9;
      }
    }
    return total;
  }
  let lines = ($('#intrLines').value || '').split(/\r?\n/).map(s => s.trim()).filter(Boolean);
  if ($('#intrDedupe').checked) lines = [...new Set(lines)];
  return lines.length;
}

function intrComboCount() {
  const n = intrPayloadCount();
  const slots = intrSlots();
  if (!n || !slots) return 0;
  return $('#intrAttack').value === 'ram' ? n : n * slots;
}

function intrRefreshInfo() {
  const slots = intrSlots();
  const n = intrPayloadCount();
  const total = intrComboCount();
  $('#intrSlotInfo').textContent = slots ? `${slots} 个位置` : '没有 § 标记';
  const attack = $('#intrAttack').value;
  const countEl = $('#intrCount');
  countEl.textContent = slots
    ? `payload ${n} 条${attack === 'ram' ? '' : ` × ${slots} 位置`} = ${total} 条请求`
    : `payload ${n} 条，模板里还没有 § 位置`;
  countEl.classList.toggle('intr-err', total > 200000);
  countEl.classList.toggle('intr-reason', total > 0 && total <= 200000);
}

let intrInfoTimer = null;
function intrScheduleInfo() {
  clearTimeout(intrInfoTimer);
  intrInfoTimer = setTimeout(intrRefreshInfo, 150);
}

function intrMaybeSeed() {
  if (!$('#intrEditor').value.trim()) {
    const fromRep = $('#reqEditor').value;
    if (fromRep.trim()) {
      $('#intrEditor').value = fromRep;
      intrRefreshInfo();
    }
  }
}

function intrMarkSelection() {
  const ta = $('#intrEditor');
  const s = ta.selectionStart, e = ta.selectionEnd;
  if (s === e) { toast('先在模板里选中要替换的文字', true); ta.focus(); return; }
  const v = ta.value;
  const sel = v.slice(s, e);
  if (sel.includes('§')) { toast('选区里已经有 § 了', true); return; }
  ta.value = v.slice(0, s) + '§' + sel + '§' + v.slice(e);
  ta.focus();
  ta.selectionStart = s;
  ta.selectionEnd = e + 2;
  intrScheduleInfo();
}

function intrPayloadSpec() {
  const kind = $('#intrSrc').value;
  const num = (sel) => parseInt($(sel).value, 10) || 0;
  return {
    kind,
    lines: $('#intrLines').value,
    dedupe: $('#intrDedupe').checked,
    from: num('#intrFrom'),
    to: num('#intrTo'),
    step: num('#intrStep'),
    base: parseInt($('#intrBase').value, 10) || 10,
    pad: num('#intrPad'),
    charset: $('#intrCharset').value,
    minLen: num('#intrMinLen'),
    maxLen: num('#intrMaxLen'),
    prefix: $('#intrPrefix').value,
    suffix: $('#intrSuffix').value,
  };
}

function intrReset() {
  intrState.id = '';
  intrState.running = false;
  intrState.since = 0;
  intrState.results = [];
  intrState.total = 0;
  intrState.base = null;
  clearTimeout(intrState.pollTimer);
  $('#btnIntrStop').disabled = true;
  $('#intrBody').innerHTML = '<tr><td colspan="7" class="rp-empty">还没有结果</td></tr>';
  $('#intrHitBadge').textContent = '0';
  $('#intrResultInfo').textContent = '';
  $('#intrStat').textContent = '未开始';
}

async function intrStart() {
  const raw = intrTpl();
  if (!raw.trim()) { toast('请求模板为空', true); return; }
  const slots = intrSlots();
  if (!slots) { toast('先用「标记 §」把要替换的位置框起来', true); return; }
  if ((raw.match(/§/g) || []).length % 2 !== 0) { toast('§ 没有成对，检查一下模板', true); return; }
  if (!intrPayloadCount()) { toast('payload 是空的', true); return; }
  const total = intrComboCount();
  if (total > 200000) { toast(`共 ${total} 条，超过 20 万上限`, true); return; }
  if (total > 100000 && !$('#intrForce').checked) {
    toast(`共 ${total} 条，超过 10 万，确认后勾选「超过 10 万条也照跑」`, true);
    return;
  }

  intrReset();
  const body = {
    raw,
    attack: $('#intrAttack').value,
    payload: intrPayloadSpec(),
    scheme: $('#intrScheme').value || 'https',
    timeout: parseInt($('#intrTimeout').value, 10) || 15,
    connectTo: $('#intrConnect').value.trim(),
    conc: parseInt($('#intrConc').value, 10) || 10,
    delayMs: parseInt($('#intrDelay').value, 10) || 0,
    stopAfter: parseInt($('#intrStopAfter').value, 10) || 0,
    force: $('#intrForce').checked,
    match: {
      statusDiff: $('#intrStatusDiff').checked,
      lenDelta: parseInt($('#intrLenDelta').value, 10) || 0,
      keyword: $('#intrKeyword').value,
      regex: $('#intrRegex').value,
      persist: $('#intrPersist').checked,
    },
  };
  $('#btnIntrRun').disabled = true;
  $('#btnIntrStop').disabled = true;
  $('#intrStat').textContent = '启动中…';
  try {
    const d = await api('/api/intruder/start', body);
    if (!d.ok) {
      toast(d.error || '启动失败', true);
      $('#btnIntrRun').disabled = false;
      $('#intrStat').textContent = '未开始';
      return;
    }
    intrState.id = d.id;
    intrState.total = d.total;
    intrState.running = true;
    intrState.scheme = body.scheme;
    intrState.connectTo = body.connectTo;
    $('#btnIntrStop').disabled = false;
    $('#intrStat').textContent = `跑起来了：0 / ${d.total}`;
    intrPollOnce();
  } catch (e) {
    toast(e.message, true);
    $('#btnIntrRun').disabled = false;
    $('#intrStat').textContent = '未开始';
  }
}

async function intrStop() {
  try {
    await api('/api/intruder/stop', {});
    toast('已请求停止');
  } catch (e) { toast(e.message, true); }
}

function intrUpdateStat(d) {
  const parts = [`${d.done} / ${d.total}`];
  if (d.hits) parts.push(`命中 ${d.hits}`);
  if (d.fails) parts.push(`失败 ${d.fails}`);
  parts.push(`${(d.elapsedMs / 1000).toFixed(1)}s`);
  const rate = d.elapsedMs > 0 ? (d.done / (d.elapsedMs / 1000)) : 0;
  if (d.done > 0 && d.elapsedMs > 0) parts.push(`${rate.toFixed(1)} req/s`);
  if (d.running) parts.push('进行中');
  $('#intrStat').textContent = parts.join(' · ');
  if (d.base) {
    $('#intrResultInfo').dataset.base =
      `基线 ${d.base.status} / ${d.base.len}B`;
  }
}

async function intrPollOnce() {
  let d;
  try {
    d = await api(`/api/intruder/state?since=${intrState.since}&limit=2000`);
  } catch { d = null; }
  if (!d || !d.ok) {
    intrState.pollTimer = setTimeout(intrPollOnce, 800);
    return;
  }
  if (d.id) intrState.id = d.id;
  if (d.base) intrState.base = d.base;
  if (d.scheme) intrState.scheme = d.scheme;
  if (typeof d.connectTo === 'string') intrState.connectTo = d.connectTo;
  intrState.total = d.total || intrState.total;
  if (d.results && d.results.length) {
    for (const r of d.results) intrState.results.push(r);
    intrState.since += d.results.length;
    intrRenderRows();
  }
  intrUpdateStat(d);

  if (d.more) { intrState.pollTimer = setTimeout(intrPollOnce, 0); return; }
  if (d.running) { intrState.pollTimer = setTimeout(intrPollOnce, 320); return; }

  intrState.running = false;
  $('#btnIntrRun').disabled = false;
  $('#btnIntrStop').disabled = true;
  if (d.stopReason) toast('已停止：' + d.stopReason, true);
  else if (d.done >= d.total && d.total > 0) toast(`完成：${d.done} 条，命中 ${d.hits}`);
}

function intrRenderRows() {
  const onlyHit = $('#intrOnlyHit').checked;
  const q = ($('#intrFilter').value || '').toLowerCase();
  let rows = intrState.results;
  if (onlyHit) rows = rows.filter(r => r.hit);
  if (q) {
    rows = rows.filter(r => (`${r.label} ${r.status} ${r.reason || ''} ${r.err || ''}`).toLowerCase().includes(q));
  }
  const hits = intrState.results.filter(r => r.hit).length;
  $('#intrHitBadge').textContent = String(hits);
  const base = intrState.base ? `基线 ${intrState.base.status} / ${fmtBytes(intrState.base.len)}　|　` : '';
  $('#intrResultInfo').textContent = `${base}显示 ${rows.length} / ${intrState.results.length}`;

  const tb = $('#intrBody');
  if (!rows.length) {
    tb.innerHTML = `<tr><td colspan="7" class="rp-empty">${intrState.results.length ? '没有符合过滤条件的结果' : '还没有结果'}</td></tr>`;
    return;
  }
  // 结果按完成顺序入队，显示时按序号排好，跟请求顺序一致
  const sorted = rows.slice().sort((a, b) => a.idx - b.idx);
  const shown = sorted.length > 1500 ? sorted.slice(-1500) : sorted;
  tb.innerHTML = shown.map(r => {
    const st = r.err ? '-' : r.status;
    const reason = r.err
      ? `<span class="intr-err">${escapeHtml(r.err)}</span>`
      : (r.reason ? `<span class="intr-reason">${escapeHtml(r.reason)}</span>` : '<span class="intr-dim">—</span>');
    return `<tr class="${r.hit ? 'hit' : ''}" data-idx="${r.idx}">
      <td class="c-id">${r.idx}</td>
      <td class="c-st ${statusClass(r.status)}">${st}</td>
      <td class="c-len">${r.err ? '-' : fmtBytes(r.len)}</td>
      <td class="c-dur">${r.ms}ms</td>
      <td class="pay intr-pay" title="${escapeHtml(r.label)}">${escapeHtml(r.label)}</td>
      <td>${reason}</td>
      <td><button class="btn xs" data-act="replay">重放</button></td>
    </tr>`;
  }).join('') + (rows.length > shown.length
    ? `<tr><td colspan="7" class="rp-empty">只渲染最近 ${shown.length} 条，共 ${rows.length} 条</td></tr>` : '');
}

// 用结果里的填入值还原出一条完整报文
function intrRawWithFills(fills) {
  const parts = intrTpl().split('§');
  let out = parts[0] || '';
  for (let i = 1; i < parts.length; i += 2) {
    const def = parts[i] || '';
    const val = fills && fills[(i - 1) / 2] !== undefined ? fills[(i - 1) / 2] : def;
    out += val + (parts[i + 1] || '');
  }
  return out;
}

async function intrReplay(idx) {
  const r = intrState.results.find(x => x.idx === idx);
  if (!r) return;
  let raw = '';
  if (intrTpl().includes('§')) {
    raw = intrRawWithFills(r.fill);
  } else {
    // 模板丢了（刷新过页面）就用后端留存的原始报文兜底
    try {
      const d = await api(`/api/intruder/detail?idx=${idx}`);
      if (d.ok && d.detail && d.detail.req) raw = d.detail.req;
    } catch { /* 下面统一提示 */ }
  }
  if (!raw) {
    toast('请求模板丢了（刷新过页面），重新标记一次 § 再重放', true);
    return;
  }
  $('#reqEditor').value = raw;
  localStorage.setItem('goburp-req', raw);
  if (intrState.scheme) {
    $('#schemeSel').value = intrState.scheme;
  }
  const ct = intrState.connectTo || '';
  $('#connectTo').value = ct;
  $('#intrConnect').value = ct;
  if (intrState.scheme) $('#intrScheme').value = intrState.scheme;
  localStorage.setItem('goburp-connect', ct);
  switchTab('repeater');
  scheduleParse();
  sendRequest();
}

async function intrLoadFiles() {
  try {
    const d = await api('/api/files');
    const sel = $('#intrFileSel');
    const keep = sel.value;
    sel.innerHTML = '<option value="">从缓存文件导入…</option>' +
      (d.files || []).map(f => `<option value="${f.id}">${escapeHtml(f.name)} (${fmtBytes(f.size)})</option>`).join('');
    if (keep) sel.value = keep;
  } catch { /* ignore */ }
}

async function intrImportFile(id) {
  try {
    const d = await api('/api/files/text?id=' + encodeURIComponent(id));
    if (!d.ok) { toast(d.error || '读取失败', true); return; }
    $('#intrLines').value = d.text;
    if ($('#intrSrc').value !== 'lines') $('#intrSrc').value = 'lines';
    intrSyncSrc();
    intrRefreshInfo();
    const n = d.text.split(/\r?\n/).filter(s => s.trim()).length;
    toast(`已导入 ${d.name}：${n} 行${d.truncated ? '（文件过大，只取了前 8MB）' : ''}`);
  } catch (e) { toast(e.message, true); }
}

function intrSyncSrc() {
  const kind = $('#intrSrc').value;
  $$('#panel-intruder .intr-src').forEach(el => {
    el.classList.toggle('hidden', el.dataset.src !== kind);
  });
  intrRefreshInfo();
}

function intrInit() {
  intrLoadForm();
  intrSyncSrc();
  intrRefreshInfo();

  $$('.tab').forEach(b => { if (b.dataset.tab === 'intruder') b.addEventListener('click', () => { intrMaybeSeed(); intrLoadFiles(); }); });

  $('#btnIntrMark').addEventListener('click', intrMarkSelection);
  $('#btnIntrFromRep').addEventListener('click', () => {
    const raw = $('#reqEditor').value;
    if (!raw.trim()) { toast('Repeater 里还没有请求', true); return; }
    $('#intrEditor').value = raw;
    $('#intrScheme').value = $('#schemeSel').value || 'https';
    $('#intrConnect').value = $('#connectTo').value.trim();
    intrSaveForm();
    intrRefreshInfo();
    toast('已从 Repeater 取过来，接着用「标记 §」圈位置');
  });

  $('#intrEditor').addEventListener('input', intrScheduleInfo);
  $('#intrEditor').addEventListener('keydown', (e) => {
    if ((e.ctrlKey || e.metaKey) && e.key === 'Enter') { e.preventDefault(); intrStart(); }
  });

  $('#intrUrlBox').addEventListener('keydown', async (e) => {
    if (e.key !== 'Enter') return;
    const url = e.target.value.trim();
    if (!url) return;
    try {
      const d = await api('/api/build', { url });
      if (!d.ok) { toast(d.error || '生成失败', true); return; }
      $('#intrEditor').value = d.raw.replace(/\r\n/g, '\n');
      $('#schemeSel').value = d.scheme;
      e.target.value = '';
      intrRefreshInfo();
      toast('已生成模板，接着圈位置');
    } catch (err) { toast(err.message, true); }
  });

  $('#intrSrc').addEventListener('change', () => { intrSyncSrc(); intrScheduleInfo(); });
  ['intrAttack', 'intrDedupe', 'intrConc', 'intrDelay', 'intrTimeout'].forEach(id => {
    $('#' + id).addEventListener('change', intrScheduleInfo);
  });
  ['intrLines', 'intrFrom', 'intrTo', 'intrStep', 'intrPad', 'intrCharset', 'intrMinLen', 'intrMaxLen',
    'intrPrefix', 'intrSuffix'].forEach(id => {
    $('#' + id).addEventListener('input', intrScheduleInfo);
  });
  $('#intrBase').addEventListener('change', intrScheduleInfo);

  $('#btnIntrRun').addEventListener('click', intrStart);
  $('#btnIntrStop').addEventListener('click', intrStop);
  $('#btnIntrClear').addEventListener('click', intrReset);

  $('#intrOnlyHit').addEventListener('change', intrRenderRows);
  $('#intrFilter').addEventListener('input', intrRenderRows);

  $('#intrFileSel').addEventListener('change', (e) => {
    const id = e.target.value;
    if (id) intrImportFile(id);
  });

  for (const id of INTR_FORM_IDS) {
    const el = $('#' + id);
    if (!el) continue;
    el.addEventListener('change', intrSaveForm);
    if (el.tagName === 'TEXTAREA' || el.type === 'text' || el.type === 'number') {
      el.addEventListener('input', intrSaveForm);
    }
  }

  $('#intrBody').addEventListener('click', (e) => {
    const b = e.target.closest('button[data-act="replay"]');
    if (b) {
      const tr = b.closest('tr[data-idx]');
      if (tr) intrReplay(parseInt(tr.dataset.idx, 10));
      return;
    }
    const tr = e.target.closest('tr[data-idx]');
    if (tr) intrShowDetail(parseInt(tr.dataset.idx, 10));
  });

  intrBindDictDrop();
  intrInitDetail();

  // 刷新页面时如果后端还有任务在跑，接着显示
  api('/api/intruder/state?since=0&limit=2000').then(d => {
    if (!d || !d.ok || !d.id) return;
    intrState.id = d.id;
    intrState.total = d.total;
    intrState.running = !!d.running;
    if (d.results && d.results.length) {
      intrState.results = d.results.slice();
      intrState.since = d.results.length;
    }
    intrState.base = d.base || null;
    if (d.scheme) intrState.scheme = d.scheme;
    if (typeof d.connectTo === 'string') intrState.connectTo = d.connectTo;
    intrRenderRows();
    intrUpdateStat(d);
    if (d.running) { $('#btnIntrRun').disabled = true; intrPollOnce(); }
  }).catch(() => {});
}

document.addEventListener('DOMContentLoaded', intrInit);


/* ---------------- 结果详情：点一行看原始请求 / 响应 ---------------- */

const intrDlgState = { idx: 0, req: '', resp: '', view: 'req', note: '', loading: false };

function intrDlgOpen() { $('#intrDlg').classList.remove('hidden'); }

function intrDlgClose() {
  $('#intrDlg').classList.add('hidden');
  $$('#intrBody tr.opened').forEach(tr => tr.classList.remove('opened'));
}

function intrDlgRender() {
  const view = intrDlgState.view;
  let text = view === 'req' ? intrDlgState.req : intrDlgState.resp;
  if (!text) {
    text = view === 'req'
      ? '（没有拿到请求内容：模板已不在页面上，重新填一次模板即可）'
      : (intrDlgState.loading ? '正在读取…' : '（没有拿到响应内容）');
  }
  $('#intrDlgBody').textContent = text;
  $$('#intrDlgSeg button').forEach(b => b.classList.toggle('active', b.dataset.view === view));
  $('#intrDlgNote').textContent = intrDlgState.note;
}

async function intrShowDetail(idx) {
  const r = intrState.results.find(x => x.idx === idx);
  if (!r) return;
  intrDlgState.idx = idx;
  // 先用模板 + 填入值在本地还原一条请求，后端详情拿不到时也有东西看
  intrDlgState.req = intrTpl().includes('§') ? intrRawWithFills(r.fill) : '';
  intrDlgState.resp = '';
  intrDlgState.view = 'req';
  intrDlgState.loading = true;
  const head = r.err ? '请求失败' : `HTTP ${r.status}`;
  $('#intrDlgTitle').textContent = `#${idx} · ${r.label}`;
  const baseNote = [head, r.err ? r.err : fmtBytes(r.len), `${r.ms}ms`, r.reason].filter(Boolean).join(' · ');
  intrDlgState.note = baseNote;
  intrDlgOpen();
  $$('#intrBody tr.opened').forEach(tr => tr.classList.remove('opened'));
  const row = $(`#intrBody tr[data-idx="${idx}"]`);
  if (row) row.classList.add('opened');
  intrDlgRender();

  try {
    const d = await api(`/api/intruder/detail?idx=${idx}`);
    if (!d.ok) {
      intrDlgState.loading = false;
      intrDlgState.note = (d.error || '没拿到完整报文') + (intrDlgState.req ? ' · 请求内容已按模板在本地还原' : '');
      intrDlgRender();
      return;
    }
    const det = d.detail;
    if (det.req) intrDlgState.req = det.req;
    if (det.resp) intrDlgState.resp = det.resp;
    else if (det.respB64) intrDlgState.resp = `（二进制响应，约 ${fmtBytes(Math.floor(det.respB64.length * 3 / 4))}，未以文本展示）`;
    const extra = [];
    if (det.url) extra.push(det.url);
    if (det.err) extra.push('错误：' + det.err);
    if (det.trunc) extra.push('响应过大，只保留前 48KB');
    intrDlgState.note = [baseNote, ...extra].filter(Boolean).join(' · ');
    intrDlgState.loading = false;
    intrDlgRender();
  } catch (e) {
    intrDlgState.loading = false;
    intrDlgState.note = e.message;
    intrDlgRender();
  }
}

function intrInitDetail() {
  $$('#intrDlgSeg button').forEach(b => b.addEventListener('click', () => {
    intrDlgState.view = b.dataset.view;
    intrDlgRender();
  }));
  $('#btnIntrDlgClose').addEventListener('click', intrDlgClose);
  $('#btnIntrDlgCopy').addEventListener('click', () => {
    const t = intrDlgState.view === 'req' ? intrDlgState.req : intrDlgState.resp;
    copyText(t || '', '已复制');
  });
  $('#btnIntrDlgReplay').addEventListener('click', () => {
    const idx = intrDlgState.idx;
    intrDlgClose();
    intrReplay(idx);
  });
  $('#intrDlg').addEventListener('click', (e) => { if (e.target.id === 'intrDlg') intrDlgClose(); });
  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape' && !$('#intrDlg').classList.contains('hidden')) intrDlgClose();
  });
}

/* ---------------- 字典文件拖入 ---------------- */

function intrDropDictFiles(files) {
  const f = files && files[0];
  if (!f) return;
  if (f.size > 20 * 1024 * 1024) {
    toast(`文件 ${fmtBytes(f.size)}，超过 20MB，先用编辑器切成小一点的字典`, true);
    return;
  }
  const rd = new FileReader();
  rd.onload = () => {
    const text = String(rd.result || '');
    if (text.includes('\u0000')) {
      toast('这像是二进制文件，字典要用纯文本', true);
      return;
    }
    const lines = text.split(/\r?\n/).filter(x => x.trim());
    if (!lines.length) {
      toast('文件里没有可用的行', true);
      return;
    }
    $('#intrLines').value = text;
    if ($('#intrSrc').value !== 'lines') {
      $('#intrSrc').value = 'lines';
      intrSyncSrc();
    }
    intrSaveForm();
    intrRefreshInfo();
    toast(`已载入 ${f.name}：${lines.length} 行`);
  };
  rd.onerror = () => toast('读取文件失败', true);
  rd.readAsText(f);
}

function intrBindDictDrop() {
  const ta = $('#intrLines');
  if (!ta) return;
  const zone = ta.closest('.card') || ta;
  const isFile = (e) => !!(e.dataTransfer && [...(e.dataTransfer.types || [])].includes('Files'));
  const onOver = (e) => {
    if (!isFile(e)) return;
    e.preventDefault();
    e.stopPropagation();
    e.dataTransfer.dropEffect = 'copy';
    ta.classList.add('over');
  };
  const onLeave = (e) => {
    if (!isFile(e)) return;
    e.preventDefault();
    e.stopPropagation();
    ta.classList.remove('over');
  };
  const onDrop = (e) => {
    if (!isFile(e)) return;
    e.preventDefault();
    e.stopPropagation();
    ta.classList.remove('over');
    const fs = [...e.dataTransfer.files];
    if (fs.length) intrDropDictFiles(fs);
  };
  [ta, zone].forEach(el => {
    el.addEventListener('dragenter', onOver);
    el.addEventListener('dragover', onOver);
    el.addEventListener('dragleave', onLeave);
    el.addEventListener('drop', onDrop);
  });
}
