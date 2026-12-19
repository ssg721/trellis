// Shared by every part of the page: exact numbers, the API, building HTML,
// and showing values.

// ---------------------------------------------------------------------------
// Numbers stay exact. The API stores every number in its shortest exact form,
// so the page never turns a typed number into
// a float: it sends the digits as typed.

export class Raw {
  constructor(text) { this.text = text; }
}

// encode writes JSON, with Raw values as their exact text.
export function encode(v, indent = '', step = '') {
  if (v instanceof Raw) return v.text;
  if (v === null) return 'null';
  const nl = step ? '\n' : '';
  const inner = indent + step;
  if (Array.isArray(v)) {
    if (!v.length) return '[]';
    return '[' + nl + v.map((x) => inner + encode(x, inner, step)).join(',' + nl) + nl + indent + ']';
  }
  if (typeof v === 'object') {
    const keys = Object.keys(v).filter((k) => v[k] !== undefined);
    if (!keys.length) return '{}';
    const sep = step ? ': ' : ':';
    return '{' + nl + keys.map((k) => inner + JSON.stringify(k) + sep + encode(v[k], inner, step)).join(',' + nl) + nl + indent + '}';
  }
  return JSON.stringify(v);
}

// parseExact reads JSON keeping each number's source text, where the browser
// supports it (JSON.parse source text access); elsewhere numbers are read as
// usual.
export function parseExact(text) {
  return JSON.parse(text, function (key, value, context) {
    if (typeof value === 'number') {
      return new Raw(context && context.source ? context.source : String(value));
    }
    return value;
  });
}

// plain is one value as text.
export function plain(v) {
  if (v instanceof Raw) return v.text;
  if (v === true) return 'yes';
  if (v === false) return 'no';
  return String(v);
}

export function isObject(v) {
  return v !== null && typeof v === 'object' && !Array.isArray(v) && !(v instanceof Raw);
}

// ---------------------------------------------------------------------------
// The API.

export async function api(method, path, body, headers = {}) {
  const opts = { method, headers: { Accept: 'application/json', ...headers } };
  if (body !== undefined) {
    opts.headers['Content-Type'] = 'application/json';
    opts.body = body;
  }
  let res;
  let text;
  try {
    res = await fetch(path, opts);
    text = await res.text();
  } catch (e) {
    return { status: 0, ok: false, data: null, text: '' };
  }
  let data = null;
  try { data = text ? JSON.parse(text) : null; } catch (e) { /* not JSON */ }
  return { status: res.status, ok: res.ok, data, text, etag: res.headers.get('ETag') };
}

export function errorOf(r) {
  if (r.status === 0) return { message: 'Can\'t reach Trellis. Check that trellis-api is running.', details: [] };
  const e = r.data && r.data.error;
  if (e) return { code: e.code, message: e.message, details: e.details || [] };
  return { message: `Trellis gave an unexpected answer (HTTP ${r.status}).`, details: [] };
}

// contract is one published version's contract. It never changes, so it is
// read once.
const contracts = new Map();
export function contract(name, version) {
  const key = name + '@' + version;
  if (!contracts.has(key)) {
    contracts.set(key, api('GET', `/v1/intent-definitions/${encodeURIComponent(name)}/versions/${version}`).then((r) => {
      if (!r.ok) contracts.delete(key);
      return r;
    }));
  }
  return contracts.get(key);
}

// ---------------------------------------------------------------------------
// Building the page. Text from the API always goes in as text, never HTML.

export function h(tag, attrs, ...children) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v === undefined || v === null || v === false) continue;
    if (k === 'class') el.className = v;
    else if (k.startsWith('on')) el.addEventListener(k.slice(2), v);
    else if (v === true) el.setAttribute(k, '');
    else el.setAttribute(k, v);
  }
  for (const c of children.flat(Infinity)) {
    if (c === undefined || c === null || c === false) continue;
    el.append(c instanceof Node ? c : document.createTextNode(String(c)));
  }
  return el;
}

export function banner(kind, message, details) {
  return h('div', { class: 'banner ' + kind, role: kind === 'error' ? 'alert' : 'status' }, message,
    (details || []).length ? h('ul', {}, details.map((d) => h('li', {}, d.field ? `${d.field}: ${d.message}` : d.message))) : null);
}

export function announce(message) {
  document.getElementById('announce').textContent = message;
}

// ---------------------------------------------------------------------------
// Times. clock makes an element that keeps itself current.

function age(iso) {
  const s = Math.max(0, Math.round((Date.now() - new Date(iso).getTime()) / 1000));
  if (s < 60) return s + 's';
  if (s < 3600) return Math.floor(s / 60) + 'm';
  if (s < 86400) return Math.floor(s / 3600) + 'h';
  return Math.floor(s / 86400) + 'd';
}

export function clock(iso, before = '', after = ' ago') {
  const el = h('time', { datetime: iso, title: new Date(iso).toLocaleString() });
  el.tick = () => { el.textContent = before + age(iso) + after; };
  el.tick();
  return el;
}

setInterval(() => document.querySelectorAll('time').forEach((el) => el.tick && el.tick()), 1000);

// ---------------------------------------------------------------------------
// Names and values, for people.

const ACRONYMS = new Set(['arn', 'arns', 'id', 'ids', 'kms', 'url', 'cidr', 'ip', 'dns', 'vpc', 's3', 'aws', 'ttl', 'fqdn']);

// label turns a var's key into words: log_retention_days → Log retention days.
export function label(key) {
  const words = key.split(/[_\s]+/).filter(Boolean)
    .map((w) => (ACRONYMS.has(w) ? w.toUpperCase().replace(/S$/, w === 'arns' || w === 'ids' ? 's' : 'S') : w));
  const s = words.join(' ');
  return s.charAt(0).toUpperCase() + s.slice(1);
}

// valueView shows any value read by parseExact: nested settings as nested
// lists, not JSON. schema, if known, tells a setting's key from a name the
// user chose.
export function valueView(v, copy = false, schema = {}) {
  if (v === null || v === undefined) return h('span', { class: 'muted' }, 'Not set');
  if (Array.isArray(v)) {
    if (!v.length) return h('span', { class: 'muted' }, 'None');
    return h('ul', { class: 'plain' }, v.map((x) => h('li', {}, valueView(x, copy, schema.items))));
  }
  if (isObject(v)) {
    if (!Object.keys(v).length) return h('span', { class: 'muted' }, 'None');
    return kv(v, copy, schema);
  }
  if (v === '***') return h('span', { class: 'muted' }, 'Hidden');
  const t = plain(v);
  return copy && navigator.clipboard
    ? h('span', { class: 'copyable' }, h('span', {}, t), copyButton(t))
    : h('span', {}, t);
}

export function kv(obj, copy = false, schema = {}) {
  const props = schema.properties || {};
  return h('dl', { class: 'kv' }, Object.entries(obj).map(([k, v]) =>
    h('div', { class: (isObject(v) && Object.keys(v).length) || (typeof v === 'string' && v.length > 36) ? 'nested' : '' },
      h('dt', { title: props[k] ? props[k].title || k : null, class: !props[k] && isObject(schema.additionalProperties) ? 'given' : '' }, props[k] ? label(k) : k),
      h('dd', {}, valueView(v, copy, props[k] || (isObject(schema.additionalProperties) ? schema.additionalProperties : {}))))));
}

function copyButton(text) {
  const b = h('button', { class: 'text-button', type: 'button', onclick: async () => {
    try { await navigator.clipboard.writeText(text); b.textContent = 'Copied'; } catch (e) { b.textContent = 'Can\'t copy'; }
    setTimeout(() => { b.textContent = 'Copy'; }, 1500);
  } }, 'Copy');
  return b;
}

// summary says in one line what a request asks for: the settings the user
// chose, so not the defaults and never a secret. Settings that can't change,
// such as placement, show only when there is nothing else to tell.
export function summary(vars, schema) {
  const props = (schema && schema.properties) || {};
  const parts = [];
  for (const [k, v] of Object.entries(vars || {})) {
    const p = props[k] || {};
    if (v === '***' || v === null || v === '') continue;
    if (p.default !== undefined && JSON.stringify(p.default) === JSON.stringify(v)) continue;
    if (isObject(v) || Array.isArray(v)) {
      const names = Array.isArray(v) ? v.filter((x) => typeof x !== 'object').map(plain) : Object.keys(v);
      if (names.length) parts.push([0, k, names.join(', ')]);
    } else {
      parts.push([p['x-immutable'] === true ? 2 : 1, k, plain(v)]);
    }
  }
  parts.sort((a, b) => a[0] - b[0]);
  const telling = parts.filter(([rank]) => rank < 2);
  return (telling.length ? telling : parts).map(([, k, v]) => h('span', { class: 'pair' }, h('span', { class: 'muted' }, label(k) + ' '), v));
}
