// Board: every job as a row, grouped by what it waits for: you, the agent,
// the maintainers, or nothing (done). Filters narrow by state, repository
// and words; a stopped job can be resumed or abandoned in place.
import { h, clear } from './dom.js';
import * as api from './api.js';
import { ago, stamp, icon, lanes, lane, stateWord, mark, rowNote, riskChip } from './fmt.js';
import { t } from './i18n.js';

const DONE_LIMIT = 6;

// Survives polling and navigation: the chosen filters and what is being
// typed or run on a stopped card.
const ui = { filter: 'all', repo: '', query: '', allDone: false, abandoning: null, draft: '', composing: false, deferred: false, notes: {}, busy: {} };

function matches(j) {
  if (ui.repo && j.upstream !== ui.repo) return false;
  const q = ui.query.trim().toLowerCase();
  if (!q) return true;
  const hay = `${j.title || ''} ${j.upstream}#${j.issue} ${j.repo} ${j.pr ? 'pr #' + j.pr : ''}`.toLowerCase();
  return q.split(/\s+/).every((w) => hay.includes(w.replace(/^#/, '')) || hay.includes(w));
}

function refLine(j, note) {
  const slash = j.upstream.indexOf('/');
  // On a phone the owner is dropped; the repository and number stay.
  const parts = [h('span', { class: 'ref' }, h('span', { class: 'owner' }, j.upstream.slice(0, slash + 1)), `${j.upstream.slice(slash + 1)}#${j.issue}`)];
  if (j.pr) parts.push(h('span', { class: 'sep' }, '·'), h('span', { class: 'ref' }, t('pr.ref', { pr: String(j.pr) })));
  if (note && note.text) parts.push(h('span', { class: 'sep ev-sep' }, '·'), h('span', { class: note.bad ? 'ev bad' : 'ev', title: note.text }, note.text));
  return h('div', { class: 'wrow-line2' }, parts);
}

function rowLink(j) {
  const word = stateWord(j);
  const title = j.title || t('board.noTitle');
  return h('a', { class: 'wrow', href: `#/jobs/${encodeURIComponent(j.id)}`, 'data-key': `row:${j.id}`, 'aria-label': t('board.rowAria', { title, state: word.text, repo: j.upstream, issue: String(j.issue) }) },
    mark(j),
    h('div', { class: 'wrow-main' },
      h('div', { class: 'wrow-line1' },
        h('span', { class: 'wrow-title', title }, title),
        riskChip(j.risk),
        h('span', { class: `wrow-state ${word.tone}` }, word.text)),
      refLine(j, rowNote(j))),
    h('div', { class: 'wrow-aside' },
      h('time', { datetime: j.updatedAt, title: stamp(j.updatedAt) }, ago(j.updatedAt)),
      icon('chevron')));
}

// keepFocus redraws a container and puts the focus (and the caret of a
// text field) back on the element with the same data-key, so a poll does
// not take the keyboard away from a row, a button or a half-typed reason.
function keepFocus(container, redraw) {
  const active = document.activeElement;
  const key = active && container.contains(active) ? active.getAttribute('data-key') : null;
  const caret = key && typeof active.selectionStart === 'number' ? [active.selectionStart, active.selectionEnd] : null;
  redraw();
  if (!key) return;
  const next = [...container.querySelectorAll('[data-key]')].find((el) => el.getAttribute('data-key') === key);
  if (!next) return;
  next.focus({ preventScroll: true });
  if (caret) next.setSelectionRange(caret[0], caret[1]);
}

function focusAbandon() {
  const el = document.getElementById('abandon-reason');
  if (el) el.focus();
}

// stoppedCard is a job stopped for a person, on the danger wash, with
// Resume and Abandon in place.
function stoppedCard(j, redraw, reload) {
  const running = Boolean(j.console && j.console.running);
  const busy = ui.busy[j.id];
  const note = ui.notes[j.id];
  // started says the server took the action; it then runs in the
  // background, and the row's second line follows it from the job's
  // console state (running, failed), so no note claims it succeeded.
  const act = async (fn, started) => {
    // One action at a time per job, from the buttons and from Enter alike.
    if (ui.busy[j.id] || running) return;
    ui.busy[j.id] = true;
    ui.notes[j.id] = null;
    redraw();
    let accepted = false;
    try {
      await fn();
      accepted = true;
      // Another card's open form and draft are not this action's to drop.
      if (ui.abandoning === j.id) {
        ui.abandoning = null;
        ui.draft = '';
      }
    } catch (err) {
      ui.notes[j.id] = { text: err.message, bad: true };
    }
    ui.busy[j.id] = false;
    try {
      await reload();
    } catch (err) {
      // The action's outcome stands; say the list may be behind and draw
      // the controls again from what is known.
      const n = accepted ? { text: started } : ui.notes[j.id];
      ui.notes[j.id] = { text: `${n ? n.text + ' ' : ''}${t('board.refreshFailed', { error: err.message })}`, bad: Boolean(n && n.bad) };
      redraw();
    }
  };
  const resume = () => act(() => api.post(`/jobs/${encodeURIComponent(j.id)}/resume`), t('board.resumeStarted'));
  const parts = [rowLink(j)];
  if (ui.abandoning === j.id) {
    // The typed reason lives in ui.draft, so a redraw (a poll, a failed
    // submit) keeps it.
    const reason = h('input', { type: 'text', id: 'abandon-reason', 'data-key': `reason:${j.id}`, value: ui.draft, placeholder: t('abandon.placeholder'), maxlength: '500', 'aria-label': t('abandon.aria'),
      on: {
        input: (e) => { ui.draft = e.target.value; },
        // A redraw would end an input-method composition; hold it until done.
        compositionstart: () => { ui.composing = true; },
        compositionend: () => { ui.composing = false; if (ui.deferred) { ui.deferred = false; redraw(); } },
      } });
    const cancel = () => { ui.abandoning = null; ui.draft = ''; ui.composing = false; ui.notes[j.id] = null; redraw(); };
    const submit = () => act(() => api.post(`/jobs/${encodeURIComponent(j.id)}/abandon`, { reason: reason.value }), t('board.abandonStarted'));
    // Enter that picks an input-method candidate is not a submit.
    reason.addEventListener('keydown', (e) => { if (e.isComposing || e.keyCode === 229) return; if (e.key === 'Enter') submit(); if (e.key === 'Escape') cancel(); });
    parts.push(h('div', { class: 'wrow-confirm' }, reason,
      h('button', { class: 'btn small danger', type: 'button', 'data-key': `abandon-submit:${j.id}`, disabled: busy || running, on: { click: submit } }, t('btn.abandon')),
      h('button', { class: 'btn small quiet', type: 'button', 'data-key': `abandon-cancel:${j.id}`, on: { click: cancel } }, t('btn.cancel'))));
    parts.push(h('div', { class: 'wrow-actions' }, note && note.bad
      ? h('span', { class: 'msg', role: 'alert' }, note.text)
      : h('span', { class: 'hint' }, t('abandon.hint'))));
  } else {
    parts.push(h('div', { class: 'wrow-actions' },
      h('button', { class: 'linkbtn', type: 'button', 'data-key': `resume:${j.id}`, disabled: running || busy, on: { click: resume } }, icon('resume', 'sm'), busy ? t('btn.working') : t('btn.resume')),
      h('button', { class: 'linkbtn', type: 'button', 'data-key': `abandon:${j.id}`, disabled: running || busy, on: { click: () => { ui.abandoning = j.id; ui.draft = ''; ui.notes[j.id] = null; redraw(); focusAbandon(); } } }, icon('close', 'sm'), t('btn.abandonMore')),
      note ? h('span', { class: 'msg', role: 'status' }, note.text) : null));
  }
  return h('div', { class: 'wcard danger' }, parts);
}

function section(l, jobs, redraw, reload) {
  if (l.id === 'needs') {
    const asks = jobs.filter((j) => j.needsYou !== 'stopped');
    const stopped = jobs.filter((j) => j.needsYou === 'stopped');
    return h('section', { class: 'wsec', 'aria-label': l.label },
      h('div', { class: 'wsec-head' }, h('h2', null, l.label), h('span', { class: 'n' }, String(jobs.length))),
      asks.length ? h('div', { class: 'wcard' }, asks.map((j) => rowLink(j))) : null,
      stopped.map((j) => stoppedCard(j, redraw, reload)));
  }
  let shown = jobs;
  let more = null;
  if (l.id === 'done' && !ui.allDone && jobs.length > DONE_LIMIT && ui.filter !== 'done') {
    shown = jobs.slice(0, DONE_LIMIT);
    more = h('button', { class: 'more', type: 'button', 'data-key': 'show-more-done', on: { click: () => { ui.allDone = true; redraw(); } } }, t('board.showMore', { n: jobs.length - DONE_LIMIT }));
  }
  return h('section', { class: 'wsec', 'aria-label': l.label },
    h('div', { class: 'wsec-head' }, h('h2', null, l.label), h('span', { class: 'n' }, String(jobs.length))),
    h('div', { class: 'wcard' }, shown.map((j) => rowLink(j)), more));
}

function onboarding() {
  return h('div', { class: 'panel onboard' },
    h('span', { class: 'glyph' }, icon('board')),
    h('h2', null, t('board.emptyTitle')),
    h('p', null, t('board.emptyBody')),
    h('div', { class: 'cmds' },
      h('div', { class: 'cmd' }, h('span', null, t('board.cmdRun')), h('code', null, 'gh assistant run owner/repo#123')),
      h('div', { class: 'cmd' }, h('span', null, t('board.cmdWatch')), h('code', null, 'gh assistant watch'))),
    h('div', { class: 'links' }, h('a', { href: '#/repos' }, t('board.linkBind')), h('a', { href: '#/agents' }, t('board.linkAgents')), h('a', { href: '#/watch' }, t('board.linkWatch'))));
}

export async function renderBoard(root, ctx) {
  if (!ctx.relocale) {
    ui.abandoning = null;
    ui.draft = '';
  }
  ui.composing = false;
  ui.deferred = false;
  let data = ctx.overview || await api.get('/overview');
  const LANES = lanes();

  const chips = {};
  const chipBar = h('div', { class: 'fchips', role: 'group', 'aria-label': t('board.show') },
    [...LANES, { id: 'all', label: t('board.all') }].map((l) => {
      const n = h('span', { class: 'n' });
      const b = h('button', { class: 'fchip', type: 'button', 'aria-pressed': 'false', on: { click: () => { ui.filter = ui.filter === l.id ? 'all' : l.id; drawList(); } } },
        l.dot ? h('span', { class: `dot ${l.dot}` }) : null, h('span', null, l.label), n);
      chips[l.id] = { b, n };
      return b;
    }));
  const repoSelect = h('select', { 'aria-label': t('board.repository'), on: { change: (e) => { ui.repo = e.target.value; drawList(); } } });
  const search = h('input', { type: 'search', placeholder: t('board.searchPlaceholder'), 'aria-label': t('board.searchAria'), value: ui.query, on: { input: (e) => { ui.query = e.target.value; drawList(); } } });
  const filters = h('div', { class: 'filters' }, chipBar,
    h('div', { class: 'ftools' }, repoSelect, h('label', { class: 'search' }, icon('search', 'sm'), search)));
  const notices = h('div');
  const list = h('div', { class: 'stack' });
  let repoKey = '';

  function paintRepos() {
    const repos = [...new Set(data.jobs.map((j) => j.upstream))].sort();
    if (ui.repo && !repos.includes(ui.repo)) ui.repo = '';
    const key = repos.join(',');
    if (key === repoKey) return;
    repoKey = key;
    clear(repoSelect, h('option', { value: '' }, t('board.allRepos')), repos.map((r) => h('option', { value: r }, r)));
    repoSelect.value = ui.repo;
    repoSelect.hidden = repos.length < 2;
  }

  function drawList() {
    if (ui.composing) {
      ui.deferred = true;
      return;
    }
    const scope = data.jobs.filter(matches);
    const groups = Object.fromEntries(LANES.map((l) => [l.id, []]));
    for (const j of scope) groups[lane(j)].push(j);
    // Approvals first, then the jobs stopped for you.
    groups.needs.sort((a, b) => (a.needsYou === 'stopped') - (b.needsYou === 'stopped'));
    for (const l of LANES) chips[l.id].n.textContent = String(groups[l.id].length);
    chips.all.n.textContent = String(scope.length);
    for (const [id, c] of Object.entries(chips)) c.b.setAttribute('aria-pressed', ui.filter === id ? 'true' : 'false');

    const open = data.jobs.filter((j) => j.column !== 'done').length;
    const repos = new Set(data.jobs.map((j) => j.upstream)).size;
    ctx.setContext(t('nav.board'), data.jobs.length ? `${t('board.openJobs', { n: open })} · ${t('board.repos', { n: repos })}` : '');

    // An open Abandon form belongs to a card that is shown; once filters
    // hide the card or the job is no longer stopped, the form is dropped.
    const shownStopped = ui.filter === 'all' || ui.filter === 'needs' ? groups.needs.filter((j) => j.needsYou === 'stopped').map((j) => j.id) : [];
    if (ui.abandoning && !shownStopped.includes(ui.abandoning)) {
      ui.abandoning = null;
      ui.draft = '';
    }
    const shown = LANES.filter((l) => (ui.filter === 'all' ? groups[l.id].length > 0 : ui.filter === l.id));
    const sections = shown.map((l) => (groups[l.id].length
      ? section(l, groups[l.id], drawList, reload)
      : h('section', { class: 'wsec', 'aria-label': l.label },
        h('div', { class: 'wsec-head' }, h('h2', null, l.label), h('span', { class: 'n' }, '0')),
        h('div', { class: 'panel empty' }, h('strong', null, l.empty), scope.length ? t('board.otherStates') : ''))));
    if (!sections.length) {
      sections.push(h('div', { class: 'panel empty' }, h('strong', null, t('board.noMatch')), h('div', null, t('board.noMatchBody'), ' ',
        h('button', { class: 'btn small', type: 'button', 'data-key': 'clear-filters', on: { click: () => { ui.repo = ''; ui.query = ''; ui.filter = 'all'; search.value = ''; repoSelect.value = ''; drawList(); } } }, t('board.clearFilters')))));
    }
    keepFocus(list, () => clear(list, sections));
  }

  function paintNotices() {
    const errors = data.errors || [];
    notices.hidden = !errors.length;
    clear(notices, errors.length ? h('div', { class: 'notice warn' }, t('board.unreadable'), h('ul', null, errors.map((e) => h('li', null, e)))) : null);
  }

  async function reload() {
    data = await api.get('/overview');
    draw();
  }

  function draw() {
    paintNotices();
    if (!data.jobs.length) {
      ctx.setContext(t('nav.board'), '');
      // Job files that exist but cannot be read are not "no jobs yet".
      clear(root, h('div', { class: 'board' }, notices, notices.hidden ? onboarding()
        : h('div', { class: 'panel empty' }, h('strong', null, t('board.noneReadable')), t('board.noneReadableBody'))));
      repoKey = '';
      return;
    }
    if (!root.contains(filters)) clear(root, h('div', { class: 'board' }, filters, notices, list));
    paintRepos();
    drawList();
  }

  draw();
  return async (ov) => {
    data = ov;
    draw();
  };
}
