// gh-assistant console: shell, routing and polling. Views live in js/.
import { h, clear } from './js/dom.js';
import * as api from './js/api.js';
import { ago, icon, isTime } from './js/fmt.js';
import { renderBoard } from './js/board.js';
import { renderInbox } from './js/inbox.js';
import { renderJob } from './js/job.js';
import { renderRepos } from './js/repos.js';
import { renderAgents } from './js/agents.js';
import { renderWatch } from './js/watch.js';
import { renderUsage, short } from './js/usage.js';
import { t, LOCALES, locale, setLocale, onLocaleChange, applyLang } from './js/i18n.js';

const POLL_MS = 4000;

// Labels and titles are message keys, looked up when drawn.
const routes = [
  { id: 'board', path: '#/board', label: () => t('nav.board'), icon: 'board', title: () => t('nav.board'), render: renderBoard, live: true },
  { id: 'inbox', path: '#/inbox', label: () => t('nav.inbox'), icon: 'inbox', title: () => t('nav.inbox'), render: renderInbox, live: true },
  { id: 'repos', path: '#/repos', label: () => t('nav.repos'), icon: 'repo', title: () => t('title.repos'), render: renderRepos, live: false },
  { id: 'agents', path: '#/agents', label: () => t('nav.agents'), icon: 'agent', title: () => t('nav.agents'), render: renderAgents, live: false },
  { id: 'watch', path: '#/watch', label: () => t('nav.watch'), icon: 'watch', title: () => t('nav.watch'), render: renderWatch, live: true },
  { id: 'usage', path: '#/usage', label: () => t('nav.usage'), icon: 'usage', title: () => t('nav.usage'), render: renderUsage, live: false },
];
const jobRoute = { id: 'job', title: () => t('title.job'), render: renderJob, live: true };

const ui = {};
let overview = null;
let session = null;
let current = null; // { route, arg, refresh, id }
let navSeq = 0;
let lastOK = 0;
let failed = '';
let timer = null;

function parseHash() {
  const hash = location.hash || '#/board';
  const parts = hash.replace(/^#\//, '').split('/');
  if (parts[0] === 'jobs' && parts[1]) return { route: jobRoute, arg: decodeURIComponent(parts[1]) };
  const route = routes.find((r) => r.id === parts[0]) || routes[0];
  return { route, arg: parts[1] ? decodeURIComponent(parts[1]) : '' };
}

function shell() {
  ui.counts = {};
  const nav = h('nav', { class: 'nav', 'aria-label': t('nav.aria') }, routes.map((r) => {
    const count = h('span', { class: 'count', hidden: true });
    ui.counts[r.id] = count;
    return h('a', { href: r.path, 'data-route': r.id }, icon(r.icon), h('span', { class: 'label' }, r.label()), count);
  }));
  ui.nav = nav;
  ui.version = h('div', { class: 'ver' });
  ui.title = h('h1');
  ui.context = h('span', { class: 'context' });
  ui.watch = h('span');
  ui.usage = h('a', { class: 'usage-pill', href: '#/usage', hidden: true });
  ui.fresh = h('span');
  ui.view = h('main', { id: 'view', tabindex: '-1' });
  const app = document.getElementById('app');
  app.className = 'shell';
  clear(app,
    h('aside', { class: 'rail' },
      h('a', { class: 'brand', href: '#/board', 'aria-label': t('app.brandAria') },
        h('span', { class: 'brand-mark' }, icon('pr')),
        h('span', { class: 'brand-text' }, h('strong', null, 'gh-assistant'), h('span', null, t('app.console')))),
      nav, h('div', { class: 'rail-foot' }, langSwitch(), ui.version)),
    h('div', { class: 'main' },
      ui.topbar = h('header', { class: 'topbar' }, h('div', { class: 'heading' }, ui.title, ui.context),
        h('div', { class: 'right' }, ui.usage, ui.watch, ui.fresh,
          h('button', { class: 'btn quiet small', type: 'button', on: { click: () => tick(true) } }, icon('resume', 'sm'), t('app.refresh')))),
      ui.view));
}

export function setContext(title, context) {
  ui.title.textContent = title;
  ui.context.textContent = context || '';
  document.title = `${title} · gh-assistant`;
}

function paintChrome() {
  const { route } = parseHash();
  for (const a of ui.nav.querySelectorAll('a')) {
    const on = a.dataset.route === route.id || (route.id === 'job' && a.dataset.route === 'board');
    if (on) a.setAttribute('aria-current', 'page');
    else a.removeAttribute('aria-current');
  }
  if (overview) {
    const n = overview.needsYou;
    ui.counts.inbox.hidden = n === 0;
    ui.counts.inbox.textContent = String(n);
    const w = overview.watch;
    const dot = h('span', { class: `dot ${w.running ? 'on' : 'off'}` });
    let words = t('app.watchOff');
    if (w.running && w.status) words = t('app.watchOn', { ago: ago(w.status.lastScan) || t('common.notYet') });
    else if (w.found && w.status) {
      const when = ago(isTime(w.status.stoppedAt) ? w.status.stoppedAt : w.status.heartbeatAt);
      words = when ? t('app.watchStopped', { ago: when }) : t('app.watchStoppedPlain');
    }
    clear(ui.watch, h('a', { href: '#/watch', class: 'watch-pill' }, dot, words));
    paintUsage(route.id === 'board' ? overview.usage : null);
  }
  const when = lastOK ? t('app.updated', { ago: ago(new Date(lastOK).toISOString()) }) : '';
  const fail = failed === 'unreachable' ? t('app.unreachable') : failed ? t('app.refreshFailed', { error: failed }) : '';
  ui.fresh.textContent = fail ? `${fail}${when ? ' · ' + t('app.last', { when }) : ''}` : when;
  ui.fresh.className = failed ? 'fresh stale' : 'fresh';
}

// paintUsage writes today's tokens on the Board: gh-assistant's own calls
// against the daily budget, and every agent on the machine once a usage
// report has counted them.
function paintUsage(u) {
  ui.usage.hidden = !u;
  if (!u) return;
  const own = u.limit > 0 ? t('budget.of', { used: short(u.own), limit: short(u.limit) }) : short(u.own);
  ui.usage.className = `usage-pill ${u.state === 'ok' ? '' : u.state}`;
  ui.usage.setAttribute('title', t('app.usageTitle'));
  clear(ui.usage, h('span', { class: 'faint' }, t('usage.today')), h('strong', null, own), h('span', { class: 'faint' }, 'gh-assistant'),
    u.machine >= 0 ? h('span', { class: 'u-machine' }, h('span', { class: 'sep' }, '·'), h('strong', null, short(u.machine)), h('span', { class: 'faint' }, t('app.allAgents'))) : null);
}

async function tick(force) {
  try {
    overview = await api.get('/overview');
    if (current && (current.route.live || force) && current.refresh) await current.refresh(overview);
    lastOK = Date.now();
    failed = '';
  } catch (err) {
    if (err.status === 401) { loggedIn = false; return showLogin(); }
    failed = err.status ? err.message : 'unreachable';
  }
  paintChrome();
}

function schedule() {
  clearInterval(timer);
  timer = setInterval(() => { if (!document.hidden) tick(false); }, POLL_MS);
}

// Each navigation renders into its own node, attached only while it is the
// current one, so a slow response from a page the user already left cannot
// draw over the page they are on.
async function navigate(relocale) {
  const { route, arg } = parseHash();
  const id = ++navSeq;
  const live = () => id === navSeq;
  const root = h('div', { class: 'page' }, h('div', { class: 'empty' }, t('common.loading')));
  clear(ui.view, root);
  setContext(route.title(), '');
  current = { route, arg, refresh: null, id };
  const ctx = {
    arg, overview, session,
    // relocale: the same page drawn again in another language; drafts stay.
    relocale: relocale === true,
    setContext: (title, context) => { if (live()) setContext(title, context); },
    navigate: (hash) => { location.hash = hash; },
  };
  try {
    const refresh = await route.render(root, ctx);
    if (live()) current.refresh = refresh ? async (ov) => { if (live()) await refresh(ov); } : null;
  } catch (err) {
    if (err.status === 401) { loggedIn = false; return showLogin(); }
    if (live()) clear(root, h('div', { class: 'notice error' }, err.message));
  }
  if (live()) paintChrome();
}

function showLogin() {
  clearInterval(timer);
  const app = document.getElementById('app');
  app.className = '';
  clear(app, h('div', { class: 'empty login' },
    h('strong', null, t('app.loginTitle')),
    t('app.loginBody'),
    h('div', { class: 'login-lang' }, langSwitch())));
}

// langSwitch is the English / 中文 control; switching draws everything
// again in place, without a reload.
function langSwitch() {
  return h('div', { class: 'lang', role: 'group', 'aria-label': t('app.language') }, LOCALES.map((l) => h('button', {
    class: 'lang-btn', type: 'button', lang: l.id, 'aria-pressed': locale() === l.id ? 'true' : 'false', title: l.name,
    on: { click: () => setLocale(l.id) },
  }, h('span', { class: 'long' }, l.name), h('span', { class: 'short', 'aria-hidden': 'true' }, l.short))));
}

let loggedIn = false;

function redrawAll() {
  if (!loggedIn) return showLogin();
  const y = window.scrollY;
  shell();
  paintVersion();
  navigate(true).then(() => window.scrollTo(0, y));
}

function paintVersion() {
  ui.version.textContent = `${session.version || 'dev'} · ${session.config || ''}`;
}

async function start() {
  applyLang();
  document.title = 'gh-assistant';
  onLocaleChange(redrawAll);
  api.takeKey();
  try {
    session = await api.session();
  } catch (err) {
    return showLogin();
  }
  loggedIn = true;
  shell();
  paintVersion();
  if (!location.hash) history.replaceState(null, '', '#/board');
  try { overview = await api.get('/overview'); lastOK = Date.now(); } catch (_) { /* shown by tick */ }
  window.addEventListener('hashchange', navigate);
  window.addEventListener('scroll', () => ui.topbar.classList.toggle('scrolled', window.scrollY > 4), { passive: true });
  document.addEventListener('visibilitychange', () => { if (!document.hidden) tick(false); });
  await navigate();
  schedule();
}

start();
