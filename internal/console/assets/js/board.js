// Board: every job as a row, grouped by what it waits for: you, the agent,
// the maintainers, or nothing (done). Filters narrow by state, repository
// and words; a stopped job can be resumed or abandoned in place.
import { h, clear } from './dom.js';
import * as api from './api.js';
import { ago, stamp, icon, LANES, lane, stateWord, mark, rowNote } from './fmt.js';

const DONE_LIMIT = 6;

// Survives polling and navigation: the chosen filters and what is being
// typed or run on a stopped card.
const ui = { filter: 'all', repo: '', query: '', allDone: false, abandoning: null, notes: {}, busy: {} };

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
  if (j.pr) parts.push(h('span', { class: 'sep' }, '·'), h('span', { class: 'ref' }, `PR #${j.pr}`));
  if (note && note.text) parts.push(h('span', { class: 'sep ev-sep' }, '·'), h('span', { class: note.bad ? 'ev bad' : 'ev', title: note.text }, note.text));
  return h('div', { class: 'wrow-line2' }, parts);
}

function rowLink(j) {
  const word = stateWord(j);
  const title = j.title || '(title not read yet)';
  return h('a', { class: 'wrow', href: `#/jobs/${encodeURIComponent(j.id)}`, 'aria-label': `${title}. ${word.text}. ${j.upstream} issue ${j.issue}` },
    mark(j),
    h('div', { class: 'wrow-main' },
      h('div', { class: 'wrow-line1' },
        h('span', { class: 'wrow-title', title }, title),
        h('span', { class: `wrow-state ${word.tone}` }, word.text)),
      refLine(j, rowNote(j))),
    h('div', { class: 'wrow-aside' },
      h('time', { datetime: j.updatedAt, title: stamp(j.updatedAt) }, ago(j.updatedAt)),
      icon('chevron')));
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
  const act = async (fn, done) => {
    ui.busy[j.id] = true;
    ui.notes[j.id] = null;
    redraw();
    try {
      await fn();
      ui.notes[j.id] = { text: done };
      ui.abandoning = null;
    } catch (err) {
      ui.notes[j.id] = { text: err.message, bad: true };
    }
    ui.busy[j.id] = false;
    await reload();
  };
  const resume = () => act(() => api.post(`/jobs/${encodeURIComponent(j.id)}/resume`), 'Resumed. Confirm gates still wait for approval.');
  const parts = [rowLink(j)];
  if (ui.abandoning === j.id) {
    const reason = h('input', { type: 'text', id: 'abandon-reason', placeholder: 'Reason, posted after "Abandon:"', maxlength: '500', 'aria-label': 'Reason for abandoning' });
    const cancel = () => { ui.abandoning = null; redraw(); };
    const submit = () => act(() => api.post(`/jobs/${encodeURIComponent(j.id)}/abandon`, { reason: reason.value }), 'Abandoning.');
    reason.addEventListener('keydown', (e) => { if (e.key === 'Enter') submit(); if (e.key === 'Escape') cancel(); });
    parts.push(h('div', { class: 'wrow-confirm' }, reason,
      h('button', { class: 'btn small danger', type: 'button', disabled: busy, on: { click: submit } }, 'Abandon'),
      h('button', { class: 'btn small quiet', type: 'button', on: { click: cancel } }, 'Cancel')));
    parts.push(h('div', { class: 'wrow-actions' }, h('span', { class: 'hint' }, 'If a claim is live, "Abandon: <reason>" is posted on the issue.')));
  } else {
    parts.push(h('div', { class: 'wrow-actions' },
      h('button', { class: 'linkbtn', type: 'button', disabled: running || busy, on: { click: resume } }, icon('resume', 'sm'), busy ? 'Working…' : 'Resume'),
      h('button', { class: 'linkbtn', type: 'button', disabled: running || busy, on: { click: () => { ui.abandoning = j.id; redraw(); focusAbandon(); } } }, icon('close', 'sm'), 'Abandon…'),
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
    more = h('button', { class: 'more', type: 'button', on: { click: () => { ui.allDone = true; redraw(); } } }, `Show ${jobs.length - DONE_LIMIT} more`);
  }
  return h('section', { class: 'wsec', 'aria-label': l.label },
    h('div', { class: 'wsec-head' }, h('h2', null, l.label), h('span', { class: 'n' }, String(jobs.length))),
    h('div', { class: 'wcard' }, shown.map((j) => rowLink(j)), more));
}

function onboarding() {
  return h('div', { class: 'panel onboard' },
    h('span', { class: 'glyph' }, icon('board')),
    h('h2', null, 'No jobs yet'),
    h('p', null, 'A job follows one issue from triage to a merged pull request, and stops here whenever it needs you. Start one for an issue you picked, or let watch find candidates in the repositories you bound.'),
    h('div', { class: 'cmds' },
      h('div', { class: 'cmd' }, h('span', null, 'Work on one issue'), h('code', null, 'gh assistant run owner/repo#123')),
      h('div', { class: 'cmd' }, h('span', null, 'Scan bound repositories and babysit open pull requests'), h('code', null, 'gh assistant watch'))),
    h('div', { class: 'links' }, h('a', { href: '#/repos' }, 'Bind a repository'), h('a', { href: '#/agents' }, 'Check agents'), h('a', { href: '#/watch' }, 'Watch status')));
}

export async function renderBoard(root, ctx) {
  ui.abandoning = null;
  let data = ctx.overview || await api.get('/overview');

  const chips = {};
  const chipBar = h('div', { class: 'fchips', role: 'group', 'aria-label': 'Show' },
    [...LANES, { id: 'all', label: 'All' }].map((l) => {
      const n = h('span', { class: 'n' });
      const b = h('button', { class: 'fchip', type: 'button', 'aria-pressed': 'false', on: { click: () => { ui.filter = ui.filter === l.id ? 'all' : l.id; drawList(); } } },
        l.dot ? h('span', { class: `dot ${l.dot}` }) : null, h('span', null, l.label), n);
      chips[l.id] = { b, n };
      return b;
    }));
  const repoSelect = h('select', { 'aria-label': 'Repository', on: { change: (e) => { ui.repo = e.target.value; drawList(); } } });
  const search = h('input', { type: 'search', placeholder: 'Title or number', 'aria-label': 'Filter jobs', value: ui.query, on: { input: (e) => { ui.query = e.target.value; drawList(); } } });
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
    clear(repoSelect, h('option', { value: '' }, 'All repositories'), repos.map((r) => h('option', { value: r }, r)));
    repoSelect.value = ui.repo;
    repoSelect.hidden = repos.length < 2;
  }

  function drawList() {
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
    ctx.setContext('Board', data.jobs.length ? `${open} open ${open === 1 ? 'job' : 'jobs'} · ${repos} ${repos === 1 ? 'repository' : 'repositories'}` : '');

    const errors = data.errors || [];
    notices.hidden = !errors.length;
    clear(notices, errors.length ? h('div', { class: 'notice warn' }, 'Some job files could not be read:', h('ul', null, errors.map((e) => h('li', null, e)))) : null);
    const lanes = LANES.filter((l) => (ui.filter === 'all' ? groups[l.id].length > 0 : ui.filter === l.id));
    const sections = lanes.map((l) => (groups[l.id].length
      ? section(l, groups[l.id], drawList, reload)
      : h('section', { class: 'wsec', 'aria-label': l.label },
        h('div', { class: 'wsec-head' }, h('h2', null, l.label), h('span', { class: 'n' }, '0')),
        h('div', { class: 'panel empty' }, h('strong', null, `Nothing ${l.id === 'needs' ? 'needs you' : l.id === 'done' ? 'done yet' : l.label.toLowerCase()}`), scope.length ? 'Other states have jobs; choose All to see them.' : ''))));
    if (!sections.length) {
      sections.push(h('div', { class: 'panel empty' }, h('strong', null, 'No jobs match'), h('div', null, 'Nothing matches the repository and words chosen. ',
        h('button', { class: 'btn small', type: 'button', on: { click: () => { ui.repo = ''; ui.query = ''; ui.filter = 'all'; search.value = ''; repoSelect.value = ''; drawList(); } } }, 'Clear filters'))));
    }
    clear(list, sections);
  }

  async function reload() {
    data = await api.get('/overview');
    draw();
  }

  function draw() {
    if (!data.jobs.length) {
      ctx.setContext('Board', '');
      clear(root, notices, onboarding());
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
    // Never redraw under someone typing a reason.
    if (ui.abandoning) return;
    draw();
  };
}
