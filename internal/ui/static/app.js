// Trellis UI: a thin page over the intent API (/v1). It holds no rules of
// its own: every check and every decision is the API's. Plain JavaScript,
// no build step. This file has the sidebar, the routes and the refresh.
import { api, errorOf, h } from './lib.js';
import { Board, place } from './requests.js';
import { formPage } from './form.js';

const main = document.getElementById('main');
const side = document.getElementById('side');
let board = null; // the board on screen, if one is

// ---------------------------------------------------------------------------
// What every part shares: the team filter and the requests not yet ready.

const remembered = () => { try { return localStorage.getItem('trellis.team') || ''; } catch (e) { return ''; } };

const store = {
  team: remembered(),
  open: null,
  types: [],

  readOpen(type) {
    const q = new URLSearchParams({ sort: 'recent', limit: '500' });
    for (const s of ['pending', 'provisioning', 'updating', 'blocked', 'failed', 'deleting']) q.append('status', s);
    if (type) q.set('definition', type);
    if (this.team) q.set('team', this.team);
    return api('GET', '/v1/intents?' + q);
  },

  // refresh reads everything on screen again.
  async refresh() {
    const asked = this.team;
    const open = await this.readOpen();
    if (asked !== this.team) return;
    this.open = open;
    drawTypes();
    if (board) await board.load();
  },

  setTeam(team) {
    this.team = team;
    try { localStorage.setItem('trellis.team', team); } catch (e) { /* not remembered */ }
    this.refresh();
  },
};

async function loadTypes() {
  const r = await api('GET', '/v1/intent-definitions');
  if (r.ok) store.types = [...new Set(r.data.items.map((d) => d.name))];
  typesError.textContent = r.ok ? '' : errorOf(r).message;
  drawTypes();
  return r.ok;
}

// ---------------------------------------------------------------------------
// The sidebar.

const typeList = h('ul');
const typesError = h('p', { class: 'muted' });
let typing;
const team = h('input', { id: 'team', value: store.team, placeholder: 'All teams', autocomplete: 'off', spellcheck: 'false',
  oninput: () => { clearTimeout(typing); typing = setTimeout(() => store.setTeam(team.value.trim()), 300); } });

side.append(
  h('a', { class: 'brand', href: '#/' }, h('img', { src: 'icon.svg', alt: '', width: 24, height: 24 }), 'Trellis'),
  h('div', { class: 'team' }, h('label', { for: 'team' }, 'Team'), team),
  h('nav', { 'aria-label': 'Intent types' }, typeList, typesError));

let path = '/';
function drawTypes() {
  const items = store.open && store.open.ok ? store.open.data.items : [];
  const link = (text, href, type) => {
    const mine = items.filter((i) => !type || i.definition === type);
    const attention = mine.filter((i) => place(i) === 'attention').length;
    const moving = mine.length - attention;
    const here = board ? board.type === type : type && path === '/new/' + type;
    return h('li', {}, h('a', { href, 'aria-current': here ? 'page' : null }, h('span', { class: 'type' }, text),
      moving ? h('span', { class: 'tally progress', title: `${moving} in progress` }, moving, h('span', { class: 'sr' }, ' in progress')) : null,
      attention ? h('span', { class: 'tally attention', title: `${attention} need attention` }, attention, h('span', { class: 'sr' }, ' need attention')) : null));
  };
  typeList.replaceChildren(link('All requests', '#/', ''), ...store.types.map((t) => link(t, '#/types/' + t, t)));
}

// ---------------------------------------------------------------------------
// Routes.

let notice = ''; // shown once, on the next request opened

async function route() {
  const [p, query] = (location.hash.replace(/^#/, '') || '/').split('?');
  path = p;
  let m;
  if (p === '/') return showBoard('', null);
  if ((m = p.match(/^\/types\/([a-z0-9-]+)$/))) return showBoard(m[1], null);
  if ((m = p.match(/^\/intents\/([0-9a-f-]{36})$/))) {
    const id = m[1];
    const said = notice;
    notice = '';
    if (board) return showBoard(board.type, id, said);
    const r = await api('GET', '/v1/intents/' + id);
    if (path === p) showBoard(r.ok ? r.data.definition : '', id, said);
    return;
  }
  const back = board ? (board.selected ? '#/intents/' + board.selected : board.type ? '#/types/' + board.type : '#/') : '#/';
  board = null;
  drawTypes();
  const done = (id, said) => { notice = said; location.hash = '#/intents/' + id; };
  if ((m = p.match(/^\/intents\/([0-9a-f-]{36})\/edit$/))) return formPage(main, { edit: m[1], done, cancel: '#/intents/' + m[1] });
  if ((m = p.match(/^\/new(?:\/([a-z0-9-]+))?$/))) {
    return formPage(main, { type: m[1], from: new URLSearchParams(query).get('from'), team: store.team, done, cancel: back });
  }
  main.replaceChildren(h('div', { class: 'form-page' }, h('h1', {}, 'Page not found'), h('a', { href: '#/' }, 'See all requests')));
}

function showBoard(type, id, said) {
  if (!board || board.type !== type) {
    board = new Board(type, store, () => { location.hash = type ? '#/types/' + type : '#/'; });
    main.replaceChildren(board.node);
    store.refresh();
  }
  board.select(id, said);
  drawTypes();
}

window.addEventListener('hashchange', route);
window.addEventListener('keydown', (e) => { if (e.key === 'Escape' && board && board.selected) board.onClose(); });

// Keep what is on screen current, one read at a time, and only while someone
// can see it.
async function tick() {
  if (!document.hidden) {
    if (!store.types.length) await loadTypes();
    await store.refresh();
  }
  setTimeout(tick, 2000);
}

loadTypes();
route();
setTimeout(tick, 2000);
