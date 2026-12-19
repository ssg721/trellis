// The board: what needs attention, what is in progress and what finished
// recently, for one intent type or all of them. A request opens beside it.
import { api, errorOf, contract, parseExact, h, banner, announce, clock, kv, summary } from './lib.js';

// ---------------------------------------------------------------------------
// Where a request is. Read from its status and generations; the API decides.

// place is the section of the board a request belongs in.
export function place(i) {
  if (i.status === 'ready') return 'recent';
  if (i.status === 'blocked' || i.status === 'failed') return 'attention';
  if (i.status === 'deleting' && i.errors.some((e) => e.class !== 'transient')) return 'attention';
  return 'progress';
}

// progress is the steps a request goes through, and one line on where it is.
function progress(i) {
  const stuck = place(i) === 'attention';
  const planned = i.compiled_generation >= i.generation;
  const retrying = !stuck && i.errors.length > 0;
  const now = stuck ? 'bad' : 'now';
  if (i.status === 'deleting') {
    return { steps: [['done', 'Delete accepted'], [now, 'Removing resources']],
      line: stuck ? 'Can\'t remove resources' : retrying ? 'Removing, trying again' : 'Removing resources' };
  }
  const first = i.generation === 1;
  const again = i.realized_generation === i.generation; // was ready, being put right
  const doing = again ? 'Putting resources back in place' : first ? 'Creating resources' : 'Applying the change';
  return {
    steps: [['done', first ? 'Request accepted' : `Change ${i.generation - 1} accepted`],
      [planned ? 'done' : now, 'Resources planned'],
      [planned ? now : 'todo', doing]],
    line: stuck ? (!planned ? 'Can\'t plan resources' : first ? 'Can\'t create resources' : 'Can\'t apply the change') : retrying ? 'Hit a problem, trying again' : planned ? doing : 'Planning resources',
  };
}

function since(i) {
  const s = place(i);
  if (s === 'attention') return clock(i.updated_at, 'For ', '');
  if (s === 'recent') return clock(i.updated_at);
  return i.status === 'pending' && i.generation === 1 && !i.realized_generation
    ? clock(i.created_at, 'Started ') : clock(i.updated_at, 'Updated ');
}

function track(steps) {
  return h('span', { class: 'track', 'aria-hidden': 'true' }, steps.map(([state]) => h('i', { class: state })));
}

function advice(i) {
  const classes = new Set(i.errors.map((e) => e.class));
  if (classes.has('invalid')) return 'Trellis can\'t do this as asked. Edit the request to fix it.';
  if (classes.has('action_required')) return 'Someone has to fix the cause, such as a permission or a quota. Then retry. Trellis also tries again every 30 minutes.';
  return 'This looks temporary. Trellis keeps trying on its own.';
}

const canRetry = (i) => place(i) === 'attention' && !i.errors.some((e) => e.class === 'invalid');

const retry = (id) => api('POST', `/v1/intents/${id}/retries`);

// ---------------------------------------------------------------------------
// The board.

const PAGE = 25;
const MOST = 500; // the API's largest page

export class Board {
  // type is an intent type, or '' for all. store holds the open requests the
  // sidebar counts too.
  constructor(type, store, onClose) {
    this.type = type;
    this.store = store;
    this.onClose = onClose;
    this.limit = PAGE;
    this.recent = null;
    this.drawn = '';
    this.finished = new Set(); // seen in progress, now ready
    this.seenOpen = new Set();
    this.selected = null;
    this.panel = null;

    this.error = h('div');
    this.lists = h('div');
    this.side = h('div', { class: 'panel-slot' });
    this.node = h('div', { class: 'board-wrap' },
      h('div', { class: 'board' },
        h('header', { class: 'board-head' },
          h('h1', {}, type || 'All requests'),
          h('a', { class: 'button primary', href: type ? `#/new/${type}` : '#/new' }, 'New request')),
        this.error, this.lists),
      this.side);
  }

  select(id, notice) {
    if (this.selected === id && !notice) return;
    const before = this.selected;
    this.selected = id;
    this.panel = id ? new Panel(id, this, notice) : null;
    this.side.replaceChildren(...(this.panel ? [this.panel.node] : []));
    this.node.classList.toggle('has-panel', Boolean(id));
    this.mark();
    if (id) this.panel.load().then(() => this.panel && this.panel.focus());
    else if (before) this.lists.querySelector(`[data-id="${before}"] a`)?.focus();
  }

  mark() {
    this.lists.querySelectorAll('.request').forEach((el) => el.classList.toggle('selected', el.dataset.id === this.selected));
  }

  async load() {
    const q = new URLSearchParams({ status: 'ready', sort: 'recent', limit: this.limit });
    if (this.type) q.set('definition', this.type);
    if (this.store.team) q.set('team', this.store.team);
    const asked = this.store.team;
    const [recent, open] = await Promise.all([api('GET', '/v1/intents?' + q), this.openItems(), this.panel && this.panel.load()]);
    if (asked !== this.store.team) return; // the team changed meanwhile
    const failed = [recent, open].find((r) => !r.ok);
    this.error.replaceChildren(...(failed ? [banner('error', errorOf(failed).message, errorOf(failed).details)] : []));
    if (failed) return;
    this.recent = recent.data;
    const items = [...open.data.items, ...recent.data.items];
    const schemas = new Map();
    await Promise.all([...new Set(items.map((i) => i.definition + '@' + i.version))].map(async (key) => {
      const [name, version] = key.split('@');
      const r = await contract(name, version);
      if (r.ok) schemas.set(key, r.data.vars);
    }));
    this.draw(open.data, recent.data, schemas);
  }

  // The sidebar's list covers every type. Only when it is cut short does one
  // type need its own.
  async openItems() {
    const r = this.store.open;
    if (!r || !r.ok || !this.type) return r || { ok: false, status: 0 };
    if (r.data.next) return this.store.readOpen(this.type);
    return { ok: true, data: { items: r.data.items.filter((i) => i.definition === this.type), next: null } };
  }

  draw(open, recent, schemas) {
    const key = JSON.stringify([open, recent, [...schemas.keys()]]);
    if (key === this.drawn) return;
    this.drawn = key;
    for (const i of recent.items) {
      if (this.seenOpen.delete(i.id)) {
        this.finished.add(i.id);
        announce(`${i.name} is ready`);
        setTimeout(() => this.finished.delete(i.id), 4000);
      }
    }
    open.items.forEach((i) => this.seenOpen.add(i.id));

    const attention = open.items.filter((i) => place(i) === 'attention');
    const moving = open.items.filter((i) => place(i) === 'progress');
    const row = (i) => this.row(i, schemas.get(i.definition + '@' + i.version));
    const focused = this.lists.contains(document.activeElement) && document.activeElement.closest('[data-id]')?.dataset.id;

    if (!open.items.length && !recent.items.length) {
      this.lists.replaceChildren(h('div', { class: 'nothing' },
        h('h2', {}, this.store.team ? `No requests from ${this.store.team} yet` : 'No requests yet'),
        h('p', {}, 'Ask for something and follow it here until it is ready.')));
      return;
    }
    const more = recent.next && this.limit < MOST
      ? h('button', { class: 'button small', type: 'button', onclick: () => { this.limit = Math.min(MOST, this.limit + PAGE); this.load(); } }, 'Show older')
      : recent.next ? h('p', { class: 'muted' }, `Showing the ${MOST} most recent.`) : null;
    this.lists.replaceChildren(...[
      attention.length ? section('Needs attention', attention.length, attention.map(row)) : null,
      section('In progress', moving.length, moving.map(row), 'Nothing in progress.'),
      section('Recent', null, recent.items.map(row), 'Nothing has finished yet.', more),
    ].filter(Boolean));
    this.mark();
    if (focused) this.lists.querySelector(`[data-id="${focused}"] a`)?.focus();
  }

  row(i, schema) {
    const where = place(i);
    const p = where === 'recent' ? null : progress(i);
    const asked = summary(i.vars, schema);
    let problem = null;
    if (where !== 'recent' && i.errors.length) {
      problem = h('div', { class: 'problem' }, h('span', {}, i.errors[0].message, i.errors.length > 1 ? ` (and ${i.errors.length - 1} more)` : ''),
        canRetry(i) ? h('button', { class: 'button small', type: 'button', onclick: async (e) => {
          e.target.disabled = true;
          const r = await retry(i.id);
          if (!r.ok) this.error.replaceChildren(banner('error', errorOf(r).message));
          await this.store.refresh();
        } }, 'Retry now') : null,
        where === 'attention' && !canRetry(i) && i.status !== 'deleting' ? h('a', { class: 'button small', href: `#/intents/${i.id}/edit` }, 'Edit request') : null);
    }
    return h('li', { class: `request ${where}${this.finished.has(i.id) ? ' finished' : ''}`, 'data-id': i.id },
      h('div', { class: 'who' }, h('a', { href: '#/intents/' + i.id }, i.name),
        h('div', { class: 'muted' }, this.type ? i.team : `${i.team}, ${i.definition}`)),
      h('div', { class: 'asked' }, asked.length ? asked : h('span', { class: 'muted' }, 'Default settings')),
      h('div', { class: 'state' }, p ? [track(p.steps), p.line]
        : ['Ready', i.generation > 1 ? h('span', { class: 'muted' }, `, changed ${times(i.generation - 1)}`) : null]),
      h('div', { class: 'when muted' }, since(i)),
      problem);
  }
}

function times(n) { return n === 1 ? 'once' : n === 2 ? 'twice' : n + ' times'; }

function section(title, count, rows, empty, after) {
  return h('section', {}, h('h2', {}, title, count ? h('span', { class: 'count' }, count) : null),
    rows.length ? h('ul', { class: 'requests' }, rows) : h('p', { class: 'muted quiet' }, empty), after);
}

// ---------------------------------------------------------------------------
// One request, beside the board.

class Panel {
  constructor(id, board, notice) {
    this.id = id;
    this.board = board;
    this.drawn = '';
    this.title = h('h2', { tabindex: '-1' }, 'Loading');
    this.sub = h('p', { class: 'muted' });
    this.message = h('div', {}, notice ? banner('info', notice) : null);
    this.body = h('div');
    this.actions = h('div', { class: 'panel-actions' });
    this.node = h('aside', { class: 'panel', 'aria-label': 'Request' },
      h('div', { class: 'panel-head' }, h('div', {}, this.title, this.sub),
        h('button', { class: 'text-button', type: 'button', onclick: () => board.onClose() }, 'Close')),
      this.message, this.body, this.actions);
  }

  focus() { this.title.focus({ preventScroll: true }); }

  async load() {
    if (this.gone) return;
    const r = await api('GET', `/v1/intents/${this.id}`);
    if (r.status === 404) {
      const deleted = this.item && this.item.status === 'deleting';
      this.gone = true;
      if (!this.item) this.title.textContent = 'Request not found';
      this.sub.textContent = '';
      this.message.replaceChildren();
      this.actions.replaceChildren();
      this.body.replaceChildren(h('p', {}, deleted ? 'Deleted. Its resources are gone.' : 'It may have been deleted.'));
      return;
    }
    if (!r.ok) {
      this.message.replaceChildren(banner('error', errorOf(r).message));
      this.unreachable = true;
      return;
    }
    if (this.unreachable) { this.message.replaceChildren(); this.unreachable = false; }
    this.item = r.data;
    this.etag = r.etag;
    if (r.text === this.drawn) return;
    const c = await contract(r.data.definition, r.data.version);
    this.drawn = c.ok ? r.text : '';
    this.draw(r.data, parseExact(r.text), c.ok ? c.data : {});
  }

  draw(i, exact, { vars = {}, outputs: outs = {} }) {
    this.title.textContent = i.name;
    this.sub.textContent = `${i.team}, ${i.definition} version ${i.version}`;
    const where = place(i);
    const p = progress(i);
    const outputs = exact.outputs && Object.keys(exact.outputs).length ? exact.outputs : null;

    this.body.replaceChildren(...[
      where === 'recent'
        ? h('p', { class: 'standing ready' }, 'Ready. Everything is in place. ', h('span', { class: 'muted' }, since(i)))
        : h('div', {}, h('p', { class: 'standing ' + where }, p.line, '. ', h('span', { class: 'muted' }, since(i))),
          h('ol', { class: 'steps' }, p.steps.map(([state, text]) =>
            h('li', { class: state }, h('i', { 'aria-hidden': 'true' }), text, h('span', { class: 'sr' }, { done: ', done', now: ', now', bad: ', stopped', todo: ', waiting' }[state]))))),
      i.errors.length ? h('div', { class: 'trouble ' + where },
        h('ul', { class: 'plain' }, i.errors.map((e) => h('li', {}, e.message, h('div', { class: 'muted' }, e.code)))),
        h('p', {}, advice(i))) : null,
      outputs ? h('section', {}, h('h3', {}, 'Outputs'), kv(outputs, true, outs)) : null,
      h('section', {}, h('h3', {}, 'Settings'), Object.keys(exact.vars).length ? kv(exact.vars, false, vars) : h('p', { class: 'muted' }, 'No settings.')),
      h('section', {}, h('h3', {}, 'Details'), kv({
        Created: new Date(i.created_at).toLocaleString(), 'Last update': new Date(i.updated_at).toLocaleString(),
        Changes: i.generation - 1 - (i.status === 'deleting' ? 1 : 0), ID: i.id,
      })),
    ].filter(Boolean));
    this.drawActions(i);
  }

  drawActions(i) {
    const deleting = i.status === 'deleting';
    const del = h('button', { class: 'button danger', type: 'button' }, 'Delete');
    let armed = null;
    del.addEventListener('click', async () => {
      if (!armed) {
        del.textContent = 'Click again to delete';
        del.classList.add('armed');
        armed = setTimeout(() => { armed = null; del.textContent = 'Delete'; del.classList.remove('armed'); }, 4000);
        return;
      }
      clearTimeout(armed);
      armed = null;
      del.disabled = true;
      const r = await api('DELETE', `/v1/intents/${this.id}`, undefined, this.etag ? { 'If-Match': this.etag } : {});
      this.message.replaceChildren(...(r.ok ? [] : [banner('error',
        r.status === 412 ? 'This request changed after you opened it. Check the latest settings, then delete again.' : errorOf(r).message, errorOf(r).details)]));
      del.disabled = false;
      del.textContent = 'Delete';
      del.classList.remove('armed');
      await this.board.store.refresh();
    });
    this.actions.replaceChildren(...[
      canRetry(i) ? h('button', { class: 'button primary', type: 'button', onclick: async (e) => {
        e.target.disabled = true;
        const r = await retry(this.id);
        e.target.disabled = false;
        this.message.replaceChildren(banner(r.ok ? 'info' : 'error', r.ok ? 'Trying again now.' : errorOf(r).message));
        await this.board.store.refresh();
      } }, 'Retry now') : null,
      deleting ? null : h('a', { class: 'button', href: `#/intents/${this.id}/edit` }, 'Edit'),
      h('a', { class: 'button', href: `#/new/${i.definition}?from=${this.id}` }, 'Duplicate'),
      deleting ? null : del,
    ].filter(Boolean));
  }
}
