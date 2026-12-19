// New request and edit. The form is built from the version's contract, so a
// new intent type needs no change here. Nested settings get real fields:
// nobody types JSON unless a setting has no shape to build from.
import { Raw, encode, parseExact, plain, isObject, api, errorOf, contract, h, banner, label } from './lib.js';

const NUMBER_RE = /^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?$/;
const NAME_RE = /^[a-z]([a-z0-9-]*[a-z0-9])?$/;

// formPage shows the form in main.
//   edit: the id of the intent to change
//   from: the id of an intent to start a new request from
//   type: the intent type chosen already
//   team: the team to fill in
//   done(id, message), cancel: where to go next
export async function formPage(main, { edit, from, type, team: teamHint, done, cancel }) {
  const editing = Boolean(edit);
  const top = h('div');
  const slot = h('div');
  const page = h('div', { class: 'form-page' },
    h('h1', {}, editing ? 'Edit request' : 'New request'),
    h('p', { class: 'lead' }, editing
      ? 'Trellis touches only the resources whose settings change.'
      : 'Choose what you need and fill in its settings. Trellis creates the resources, or joins ones that already exist.'),
    top, slot);
  main.replaceChildren(page);
  const stop = (message) => top.replaceChildren(banner('error', message));

  let existing = null;
  let etag = null;
  if (edit || from) {
    const r = await api('GET', `/v1/intents/${edit || from}`);
    if (!r.ok) return stop(errorOf(r).message);
    existing = parseExact(r.text);
    etag = r.etag;
    if (editing && existing.status === 'deleting') return stop('This request is being deleted, so it can\'t change any more.');
  }

  const catalog = await api('GET', '/v1/intent-definitions');
  if (!catalog.ok) return stop(errorOf(catalog).message);
  const active = catalog.data.items.filter((d) => d.status === 'active');
  const names = [...new Set(active.map((d) => d.name))];
  if (!editing && !names.length) return stop('No intent types are published yet. A platform team publishes them with trellis-template load.');

  const chosen = existing ? existing.definition : type;
  const defSel = h('select', { id: 'f-definition', disabled: editing },
    editing ? h('option', {}, existing.definition) : names.map((n) => h('option', { value: n, selected: n === chosen }, n)));
  const verSel = h('select', { id: 'f-version', disabled: editing });
  const team = h('input', { id: 'f-team', value: existing ? existing.team : (teamHint || ''), disabled: editing, autocomplete: 'off', placeholder: 'payments' });
  const name = h('input', { id: 'f-name', value: editing ? existing.name : '', disabled: editing, autocomplete: 'off', placeholder: 'ledger' });
  const settings = h('div');
  const submit = h('button', { class: 'button primary', type: 'submit' }, editing ? 'Save changes' : 'Create request');
  let fields = null;

  const slots = {};
  const envelope = (key, text, input, help) => {
    const err = h('div', { class: 'field-error' });
    const wrap = h('div', { class: 'field' }, h('label', { for: input.id }, text), input, h('div', { class: 'help' }, help), err);
    slots[key] = { wrap, err };
    return wrap;
  };

  function versions() {
    if (editing) return verSel.replaceChildren(h('option', {}, plain(existing.version)));
    const vs = active.filter((d) => d.name === defSel.value).map((d) => d.version);
    const want = existing && existing.definition === defSel.value ? plain(existing.version) : '';
    verSel.replaceChildren(...vs.map((v, n) => h('option', { value: v, selected: String(v) === want }, n === 0 ? `${v} (latest)` : String(v))));
  }

  async function loadContract() {
    const def = editing ? existing.definition : defSel.value;
    const ver = editing ? plain(existing.version) : verSel.value;
    fields = null;
    submit.disabled = true;
    const r = await contract(def, ver);
    if (def !== (editing ? existing.definition : defSel.value) || ver !== (editing ? plain(existing.version) : verSel.value)) return;
    if (!r.ok) return settings.replaceChildren(banner('error', errorOf(r).message));
    fields = settingsFields(r.data.vars, existing && existing.definition === def ? existing.vars : {}, editing);
    settings.replaceChildren(fields.node);
    submit.disabled = false;
  }

  defSel.addEventListener('change', () => { versions(); loadContract(); });
  verSel.addEventListener('change', loadContract);

  const form = h('form', { novalidate: true, onsubmit: send },
    h('div', { class: 'two' },
      envelope('definition', 'Intent type', defSel, editing ? 'Can\'t change after creation.' : 'What kind of infrastructure you need.'),
      envelope('version', 'Version', verSel, editing ? 'Moving to another version isn\'t supported yet.' : 'Use the latest unless you have a reason not to.'),
      envelope('team', 'Team', team, editing ? 'Can\'t change after creation.' : 'Lowercase letters, digits and hyphens.'),
      envelope('name', 'Name', name, editing ? 'Can\'t change after creation.' : 'Unique within the team.')),
    h('h2', {}, 'Settings'),
    settings,
    h('div', { class: 'form-actions' }, submit, h('a', { class: 'button', href: cancel }, 'Cancel')));
  slot.replaceChildren(form);
  versions();
  await loadContract();

  async function send(e) {
    e.preventDefault();
    if (!fields) return;
    top.replaceChildren();
    form.querySelectorAll('.has-error').forEach((x) => x.classList.remove('has-error'));
    form.querySelectorAll('.field-error').forEach((x) => x.replaceChildren());

    const problems = { count: 0 };
    if (!editing) {
      for (const [key, input] of [['team', team], ['name', name]]) {
        if (!NAME_RE.test(input.value.trim())) problem(problems, slots[key], 'Use lowercase letters, digits and hyphens, starting with a letter.');
      }
    }
    const vars = fields.read(problems);
    if (problems.count) return showErrors({ message: 'Some fields need fixing.', details: [] });

    const body = editing
      ? { definition: existing.definition, version: existing.version, team: existing.team, name: existing.name, vars }
      : { definition: defSel.value, version: new Raw(String(verSel.value)), team: team.value.trim(), name: name.value.trim(), vars };
    submit.disabled = true;
    const r = editing
      ? await api('PUT', `/v1/intents/${edit}`, encode(body), { 'If-Match': etag })
      : await api('POST', '/v1/intents', encode(body));
    submit.disabled = false;

    if (r.status === 202) return done(r.data.id, '');
    if (r.status === 200) return done(r.data.id, editing ? 'Nothing changed: the settings are the same as before.' : 'This exact request already exists, so nothing new was created. Here it is.');
    if (r.status === 412) return showErrors({ message: 'Someone changed this request after you opened it. Cancel to see the latest, then edit again.', details: [] });
    showErrors(errorOf(r));
  }

  // Field errors go next to their field; the rest go in the banner.
  function showErrors(err) {
    const rest = [];
    for (const d of err.details || []) {
      const segs = (d.field || '').replace(/\[(\d+)\]/g, '.$1').split('.').filter(Boolean);
      if (segs[0] === 'vars' && fields && fields.mark(segs.slice(1), d.message)) continue;
      const s = slots[segs[0]];
      if (s) mark(s, d.message); else rest.push(d);
    }
    top.replaceChildren(banner('error', err.message, rest));
    const first = form.querySelector('.has-error input:not(:disabled), .has-error select:not(:disabled), .has-error textarea:not(:disabled)');
    if (first) first.focus(); else top.scrollIntoView({ block: 'center' });
  }
}

function mark(slot, message) {
  slot.err.textContent = message;
  slot.wrap.classList.add('has-error');
  return true;
}

// ---------------------------------------------------------------------------
// Settings. Every field has:
//   node                    what to show
//   empty()                 whether the user left it blank
//   read(problems)          the value to send, or undefined to leave it out so
//                           the intent type's default applies. What is wrong is
//                           marked on the field and counted in problems
//   mark(segments, message) shows an API error on the field the path names

function problem(problems, slot, message) {
  problems.count++;
  mark(slot, message);
}

let ids = 0;

function settingsFields(schema, values, editing) {
  const props = (schema && schema.properties) || {};
  if (!Object.keys(props).length) {
    return { node: h('p', { class: 'muted' }, 'This intent type has no settings.'), read: () => ({}), mark: () => false };
  }
  const g = groupFields(schema, values, { editing });
  const part = (want) => g.list.filter((x) => x.required === want).map((x) => x.field.node);
  const optional = part(false);
  return {
    node: h('div', {}, part(true), optional.length ? [h('h3', {}, 'Optional'), optional] : null),
    read: g.read,
    mark: g.mark,
  };
}

function groupFields(schema, values, ctx) {
  const required = new Set(schema.required || []);
  const list = Object.entries(schema.properties).map(([key, p]) => ({
    key, required: required.has(key),
    field: makeField(p || {}, label(key), isObject(values) ? values[key] : undefined, { ...ctx, key, required: required.has(key) }),
  })).sort((a, b) => b.required - a.required);
  return {
    list,
    empty: () => list.every((x) => x.field.empty()),
    read(problems) {
      const out = {};
      for (const { key, field } of list) {
        const v = field.read(problems);
        if (v !== undefined) out[key] = v;
      }
      return out;
    },
    mark(segs, message) {
      const x = list.find((f) => f.key === segs[0]);
      return x ? x.field.mark(segs.slice(1), message) : false;
    },
  };
}

function shape(p) {
  const type = Array.isArray(p.type) ? p.type.find((t) => t !== 'null') : p.type;
  if (Array.isArray(p.enum)) return 'enum';
  if (type === 'boolean' || type === 'integer' || type === 'number' || type === 'string') return type;
  const props = isObject(p.properties) && Object.keys(p.properties).length;
  if (props && !isObject(p.additionalProperties)) return 'group';
  if (!props && isObject(p.additionalProperties)) return 'map';
  if (type === 'array' && isObject(p.items)) return 'list';
  return type === undefined && !props ? 'string' : 'json';
}

function makeField(p, text, current, ctx) {
  const s = shape(p);
  const secret = p['x-secret'] === true;
  // A secret is never shown, so it must stay typeable even when it can't
  // change: the API compares it.
  const locked = ctx.locked || (ctx.editing && p['x-immutable'] === true && !secret);
  const inner = { ...ctx, locked };
  const f = s === 'group' ? groupField(p, text, current, inner)
    : s === 'map' || s === 'list' ? entriesField(p, text, current, inner, s === 'map')
    : inputField(s, p, text, current, inner, secret);
  if (!locked) return f;
  // Locked: show it, and send back exactly what is stored.
  f.node.querySelectorAll('input, select, textarea').forEach((x) => { x.disabled = true; });
  f.node.querySelectorAll('button').forEach((x) => x.remove());
  return { ...f, empty: () => current === undefined, read: () => current };
}

function helpText(p, text, ctx, secret) {
  const notes = [];
  // A title that repeats the label adds only what follows it in brackets.
  const extra = p.title && p.title.toLowerCase().startsWith(text.toLowerCase()) ? p.title.slice(text.length).trim().replace(/^\((.*)\)$/, '$1') : p.title;
  if (extra) notes.push(extra.charAt(0).toUpperCase() + extra.slice(1));
  if (p.description) notes.push(p.description);
  if (p.minimum !== undefined && p.maximum !== undefined) notes.push(`From ${p.minimum} to ${p.maximum}`);
  else if (p.minimum !== undefined) notes.push(`At least ${p.minimum}`);
  else if (p.maximum !== undefined) notes.push(`At most ${p.maximum}`);
  if (secret) notes.push(ctx.editing ? 'Never shown, so enter it again' : 'Never shown after you save it');
  if (p['x-immutable'] === true) notes.push('Can\'t change after creation');
  return notes.length ? notes.join('. ') + '.' : '';
}

function frame(id, p, text, ctx, secret, ...content) {
  const err = h('div', { class: 'field-error' });
  const help = helpText(p, text, ctx, secret);
  const wrap = h('div', { class: 'field' },
    text ? h('label', { for: id }, text) : null, content,
    help ? h('div', { class: 'help' }, help) : null, err);
  return { wrap, err };
}

function inputField(s, p, text, current, ctx, secret) {
  const id = 's' + (++ids);
  const fallback = p.default === undefined ? '' : (typeof p.default === 'object' ? JSON.stringify(p.default) : plain(p.default));
  const unset = ctx.required ? h('option', { value: '' }, 'Choose one') : h('option', { value: '' }, fallback ? `Default (${fallback})` : 'Not set');
  let input;
  let value;
  if (s === 'enum' || s === 'boolean') {
    const options = s === 'enum' ? p.enum.map((v) => [JSON.stringify(v), plain(v)]) : [['true', 'Yes'], ['false', 'No']];
    const now = current === undefined ? '' : encode(current);
    input = h('select', { id }, unset, options.map(([v, t]) => h('option', { value: v, selected: v === now }, t)));
    value = () => new Raw(input.value);
  } else if (s === 'integer' || s === 'number') {
    input = h('input', { id, class: 'short', inputmode: s === 'integer' ? 'numeric' : 'decimal', autocomplete: 'off',
      value: current === undefined ? '' : plain(current), placeholder: fallback });
    value = () => {
      const t = input.value.trim();
      if (!NUMBER_RE.test(t) || (s === 'integer' && /[.eE]/.test(t))) throw new Error(s === 'integer' ? 'Must be a whole number.' : 'Must be a number.');
      return new Raw(t);
    };
  } else if (s === 'string') {
    input = h('input', { id, type: secret ? 'password' : 'text', autocomplete: secret ? 'new-password' : 'off', spellcheck: 'false',
      value: secret || current === undefined ? '' : plain(current), placeholder: fallback });
    value = () => input.value;
  } else {
    input = h('textarea', { id, spellcheck: 'false', placeholder: fallback || 'JSON' });
    input.value = current === undefined ? '' : encode(current, '', '  ');
    value = () => {
      try { JSON.parse(input.value); } catch (e) { throw new Error('This isn\'t valid JSON.'); }
      return new Raw(input.value.trim()); // sent as typed, numbers exact
    };
  }
  const slot = frame(id, p, text, ctx, secret, input);
  const empty = () => input.value.trim() === '';
  return {
    node: slot.wrap,
    empty,
    read(problems) {
      if (empty()) {
        if (ctx.required) problem(problems, slot, 'Required.');
        return undefined;
      }
      try { return value(); } catch (e) {
        problem(problems, slot, e.message);
        return undefined;
      }
    },
    mark: (segs, message) => mark(slot, [segs.join('.'), message].filter(Boolean).join(': ')),
  };
}

function groupField(p, text, current, ctx) {
  const g = groupFields(p, current, ctx);
  const err = h('div', { class: 'field-error' });
  const help = helpText(p, text, ctx, false);
  const wrap = h('fieldset', { class: 'group' }, text ? h('legend', {}, text) : null,
    help ? h('div', { class: 'help' }, help) : null, g.list.map((x) => x.field.node), err);
  return {
    node: wrap,
    empty: g.empty,
    // Left blank, an optional group isn't sent, so nothing in it is required.
    read: (problems) => (!ctx.required && g.empty() ? undefined : g.read(problems)),
    mark: (segs, message) => g.mark(segs, message) || mark({ wrap, err }, message),
  };
}

// entriesField is a map (named entries) or a list (entries in order).
function entriesField(p, text, current, ctx, named) {
  const one = singular(ctx.key || 'entry');
  const item = named ? p.additionalProperties : p.items;
  const rows = [];
  const body = h('div', { class: 'entries' });
  const err = h('div', { class: 'field-error' });
  const help = helpText(p, text, ctx, false);
  const add = h('button', { class: 'button small', type: 'button', onclick: () => { const r = row('', undefined); r.focus(); } }, `Add ${one}`);
  const wrap = h('fieldset', { class: 'group' }, h('legend', {}, text), help ? h('div', { class: 'help' }, help) : null, body, err, add);

  function row(key, value) {
    const field = makeField(item, named && shape(item) !== 'group' ? 'Value' : '', value, { ...ctx, key: one, required: true });
    const keyErr = h('div', { class: 'field-error' });
    const id = 'k' + (++ids);
    const keyInput = named ? h('input', { id, value: key, autocomplete: 'off', spellcheck: 'false' }) : null;
    const keyWrap = named ? h('div', { class: 'field' }, h('label', { for: id }, label(one) + ' name'), keyInput, keyErr) : null;
    const r = {
      field, keyInput, keySlot: { wrap: keyWrap, err: keyErr },
      focus: () => r.node.querySelector('input, select, textarea')?.focus(),
    };
    const remove = h('button', { class: 'text-button', type: 'button', onclick: () => {
      rows.splice(rows.indexOf(r), 1);
      r.node.remove();
      add.focus();
    } }, 'Remove');
    r.node = h('div', { class: 'entry' }, h('div', { class: 'entry-fields' }, keyWrap, field.node), remove);
    rows.push(r);
    body.append(r.node);
    return r;
  }

  if (named && isObject(current)) Object.entries(current).forEach(([k, v]) => row(k, v));
  else if (!named && Array.isArray(current)) current.forEach((v) => row('', v));
  else if (ctx.required && !ctx.locked) row('', undefined);

  return {
    node: wrap,
    empty: () => !rows.length,
    read(problems) {
      if (!rows.length) return ctx.required || current !== undefined ? (named ? {} : []) : undefined;
      if (!named) return rows.map((r) => r.field.read(problems));
      const out = {};
      for (const r of rows) {
        const key = r.keyInput.value.trim();
        if (!key) problem(problems, r.keySlot, 'Required.');
        else if (key in out) problem(problems, r.keySlot, `Another ${one} has this name.`);
        out[key] = r.field.read(problems);
      }
      return out;
    },
    mark(segs, message) {
      const r = named ? rows.find((x) => x.keyInput.value.trim() === segs[0]) : rows[Number(segs[0])];
      if (r) return r.field.mark(segs.slice(1), message);
      return mark({ wrap, err }, [segs.join('.'), message].filter(Boolean).join(': '));
    },
  };
}

function singular(key) {
  const words = key.split('_').join(' ');
  return words.endsWith('ies') ? words.slice(0, -3) + 'y' : words.endsWith('ss') ? words : words.replace(/s$/, '');
}
