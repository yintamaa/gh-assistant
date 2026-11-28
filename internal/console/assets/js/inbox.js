// Needs you: confirm gates with the exact text they will write, and jobs
// stopped for a person.
import { h, clear } from './dom.js';
import * as api from './api.js';
import { ago, statusChip, needsLabel, track, ref, timeEl, mark } from './fmt.js';

const KIND_WORDS = {
  'issue-comment': 'Claim comment',
  'pr-create': 'Pull request',
  'pr-comment': 'Reply on the pull request',
  stage: 'Stage',
};

// Per-item UI state that survives polling: which item is open and what is
// being edited.
const state = { editing: null, rejecting: null, abandoning: null, message: null, busy: false };
let reload = async () => {};

function itemsOf(data) {
  return [...data.gates, ...data.prepare, ...data.stopped];
}

function listItem(j, selected, select) {
  const word = j.needsYou === 'gate' && j.gate ? KIND_WORDS[j.gate.kind] : needsLabel(j);
  const sub = j.needsYou === 'gate' ? `${ref(j)} · ${ago(j.updatedAt)}` : j.reason || ref(j);
  return h('button', { class: 'list-item', type: 'button', 'aria-current': selected ? 'true' : 'false', on: { click: () => select(j.id) } },
    mark(j),
    h('div', { class: 'li-main' },
      h('div', { class: 'li-title' }, j.title || j.id),
      h('div', { class: `li-state ${j.needsYou === 'stopped' ? 'bad' : ''}` }, word),
      h('div', { class: 'li-sub', title: sub }, sub)));
}

function header(j) {
  return h('div', { class: 'detail-head' },
    h('div', { class: 'eyebrow' },
      statusChip(j),
      h('span', { class: 'mono' }, j.upstream),
      j.issueURL ? h('a', { href: j.issueURL }, `issue #${j.issue}`) : h('span', null, `issue #${j.issue}`),
      j.prURL ? h('a', { href: j.prURL }, `PR #${j.pr}`) : null,
      h('a', { href: `#/jobs/${encodeURIComponent(j.id)}` }, 'Job details')),
    h('h2', null, j.title || j.id),
    track(j, true));
}

function runNote(j) {
  const c = j.console;
  if (!c) return null;
  if (c.running) return h('div', { class: 'notice' }, `${c.action}: running since ${ago(c.startedAt)}. The job runs on as gh assistant run would and stops at the next gate.`);
  if (c.error) return h('div', { class: 'notice error' }, `${c.action} failed: ${c.error}`);
  return null;
}

function message() {
  if (!state.message) return null;
  return h('div', { class: `notice ${state.message.kind || ''}`, role: 'status' }, state.message.text);
}

async function act(fn, redraw) {
  state.busy = true;
  state.message = null;
  try {
    await fn();
    await reload();
  } catch (err) {
    state.message = { kind: 'error', text: err.message };
    if (err.status === 409 && /gate changed/.test(err.message)) state.message.text += '. The text was prepared again; review it before approving.';
  } finally {
    state.busy = false;
  }
  redraw();
}

function gateDetail(j, redraw) {
  const g = j.gate;
  const editing = state.editing && state.editing.id === j.id && state.editing.token === g.token;
  const rejecting = state.rejecting === j.id;
  const running = j.console && j.console.running;
  const parts = [h('div', { class: 'gate-what' }, `The ${g.stage} stage will ${g.summary}`)];
  let titleInput = null;
  let bodyInput = null;
  if (g.kind === 'pr-create') {
    if (editing) {
      titleInput = h('input', { type: 'text', value: state.editing.title, 'aria-label': 'Pull request title', maxlength: '200', on: { input: (e) => { state.editing.title = e.target.value; } } });
      parts.push(h('label', { class: 'field' }, h('span', null, 'Title'), titleInput));
    } else {
      parts.push(h('label', { class: 'field' }, h('span', null, 'Title'), h('div', { class: 'text-block' }, g.title)));
    }
  }
  const bodyLabel = g.kind === 'pr-create' ? 'Description' : g.kind === 'stage' ? '' : 'Text';
  if (g.editable) {
    if (editing) {
      bodyInput = h('textarea', { rows: '12', 'aria-label': bodyLabel, value: state.editing.body, on: { input: (e) => { state.editing.body = e.target.value; } } });
      parts.push(h('label', { class: 'field' }, h('span', null, bodyLabel), bodyInput));
    } else {
      parts.push(h('div', { class: 'field' }, h('span', { class: 'hint' }, `${bodyLabel}, exactly as it will be posted${g.edited ? ' (edited)' : ''}`), h('div', { class: 'text-block' }, g.body)));
    }
  }
  parts.push(h('div', { class: 'hint' }, 'Prepared ', timeEl(g.preparedAt), '. A hidden gh-assistant marker is appended so the write can be read back.'));

  const approve = () => act(async () => {
    const body = { stage: g.stage, token: g.token };
    if (editing) {
      if (g.kind === 'pr-create') body.title = state.editing.title;
      body.body = state.editing.body;
    }
    await api.post(`/jobs/${encodeURIComponent(j.id)}/approve`, body);
    state.editing = null;
    state.message = { text: `Approved. ${j.repo}#${j.issue} is running; it stops again at the next gate.` };
  }, redraw);

  const actions = h('div', { class: 'actions' },
    h('button', { class: 'btn primary', type: 'button', disabled: running || state.busy, on: { click: approve } },
      editing ? 'Approve edited text' : g.kind === 'stage' ? 'Approve' : 'Approve and post'),
    g.editable && !editing ? h('button', { class: 'btn', type: 'button', disabled: running, on: { click: () => {
      state.editing = { id: j.id, token: g.token, title: g.title || '', body: g.body || '' };
      redraw();
      const ta = document.querySelector('.detail-body textarea');
      if (ta) ta.focus();
    } } }, 'Edit text') : null,
    editing ? h('button', { class: 'btn quiet', type: 'button', on: { click: () => { state.editing = null; redraw(); } } }, 'Cancel edit') : null,
    !rejecting ? h('button', { class: 'btn danger', type: 'button', disabled: running, on: { click: () => { state.rejecting = j.id; redraw(); focusReason(); } } }, 'Reject…') : null,
    h('span', { class: 'hint' }, 'Approving runs the job on from here, like gh assistant run.'));
  parts.push(actions);

  if (rejecting) {
    const reason = h('input', { type: 'text', id: 'reason', placeholder: 'Why not, for the job history', maxlength: '500' });
    const submit = () => act(async () => {
      await api.post(`/jobs/${encodeURIComponent(j.id)}/reject`, { token: g.token, reason: reason.value });
      state.rejecting = null;
      state.message = { text: `Rejected. ${j.repo}#${j.issue} is stopped; nothing was written to GitHub.` };
    }, redraw);
    reason.addEventListener('keydown', (e) => { if (e.isComposing || e.keyCode === 229) return; if (e.key === 'Enter') submit(); if (e.key === 'Escape') { state.rejecting = null; redraw(); } });
    parts.push(h('div', { class: 'confirm-row' },
      h('label', { class: 'field' }, h('span', null, 'Reject and stop the job. Nothing is written to GitHub.'), reason),
      h('button', { class: 'btn danger', type: 'button', on: { click: submit } }, 'Reject'),
      h('button', { class: 'btn quiet', type: 'button', on: { click: () => { state.rejecting = null; redraw(); } } }, 'Cancel')));
  }
  return parts;
}

function focusReason() {
  const el = document.getElementById('reason');
  if (el) el.focus();
}

function stoppedDetail(j, redraw) {
  const abandoning = state.abandoning === j.id;
  const running = j.console && j.console.running;
  const parts = [
    h('div', { class: 'gate-what' }, j.needsYou === 'prepare' ? 'This job waits at a gate whose text has not been prepared yet.' : 'Stopped for you'),
    h('div', { class: j.needsYou === 'prepare' ? 'notice warn' : 'notice error' }, j.reason || 'no reason recorded'),
  ];
  const resume = () => act(async () => {
    await api.post(`/jobs/${encodeURIComponent(j.id)}/resume`);
    state.message = { text: `Resumed ${j.repo}#${j.issue}. Confirm gates still wait for approval.` };
  }, redraw);
  parts.push(h('div', { class: 'actions' },
    h('button', { class: 'btn primary', type: 'button', disabled: running || state.busy, on: { click: resume } }, j.needsYou === 'prepare' ? 'Prepare the text' : 'Resume'),
    !abandoning ? h('button', { class: 'btn danger', type: 'button', disabled: running, on: { click: () => { state.abandoning = j.id; redraw(); focusReason(); } } }, 'Abandon…') : null,
    h('span', { class: 'hint' }, 'Resume runs the stage again once you have fixed what stopped it.')));
  if (abandoning) {
    const reason = h('input', { type: 'text', id: 'reason', placeholder: 'Reason, posted after "Abandon:"', maxlength: '500' });
    const submit = () => act(async () => {
      await api.post(`/jobs/${encodeURIComponent(j.id)}/abandon`, { reason: reason.value });
      state.abandoning = null;
      state.message = { text: `Abandoning ${j.repo}#${j.issue}.` };
    }, redraw);
    reason.addEventListener('keydown', (e) => { if (e.isComposing || e.keyCode === 229) return; if (e.key === 'Enter') submit(); if (e.key === 'Escape') { state.abandoning = null; redraw(); } });
    parts.push(h('div', { class: 'confirm-row' },
      h('label', { class: 'field' }, h('span', null, 'Abandon the job. If a claim is live, "Abandon: <reason>" is posted on the issue.'), reason),
      h('button', { class: 'btn danger', type: 'button', on: { click: submit } }, 'Abandon'),
      h('button', { class: 'btn quiet', type: 'button', on: { click: () => { state.abandoning = null; redraw(); } } }, 'Cancel')));
  }
  return parts;
}

export async function renderInbox(root, ctx) {
  // Edits left on an earlier visit belong to a page that is gone.
  state.editing = state.rejecting = state.abandoning = state.message = null;
  let data = await api.get('/inbox');
  let selected = ctx.arg;
  const select = (id) => {
    selected = id;
    state.editing = state.rejecting = state.abandoning = state.message = null;
    history.replaceState(null, '', `#/inbox/${encodeURIComponent(id)}`);
    draw();
  };

  const draw = () => {
    const items = itemsOf(data);
    ctx.setContext('Needs you', items.length ? `${data.gates.length} to approve · ${data.stopped.length + data.prepare.length} stopped` : '');
    if (!items.length) {
      clear(root, message(), h('div', { class: 'panel' }, h('div', { class: 'empty' },
        h('strong', null, 'Nothing needs you'),
        'Approvals for claim comments, pull requests and replies appear here, with the exact text, before anything is posted.')));
      return;
    }
    if (!items.find((j) => j.id === selected)) selected = items[0].id;
    const j = items.find((x) => x.id === selected);
    const list = h('div', { class: 'panel list', role: 'navigation', 'aria-label': 'Items' },
      data.gates.length ? h('h3', null, `To approve · ${data.gates.length}`) : null,
      data.gates.map((x) => listItem(x, x.id === selected, select)),
      data.prepare.length ? h('h3', null, `Gate text not prepared · ${data.prepare.length}`) : null,
      data.prepare.map((x) => listItem(x, x.id === selected, select)),
      data.stopped.length ? h('h3', null, `Stopped · ${data.stopped.length}`) : null,
      data.stopped.map((x) => listItem(x, x.id === selected, select)));
    const body = j.needsYou === 'gate' ? gateDetail(j, draw) : stoppedDetail(j, draw);
    clear(root, h('div', { class: 'split' }, list,
      h('section', { class: 'panel', 'aria-label': 'Selected item' }, header(j), h('div', { class: 'detail-body' }, message(), runNote(j), body))));
  };
  reload = async () => { data = await api.get('/inbox'); };
  draw();
  return async () => {
    // Never redraw under someone typing.
    if (state.editing || state.rejecting || state.abandoning) return;
    const active = document.activeElement;
    if (active && (active.tagName === 'TEXTAREA' || active.tagName === 'INPUT')) return;
    data = await api.get('/inbox');
    draw();
  };
}
