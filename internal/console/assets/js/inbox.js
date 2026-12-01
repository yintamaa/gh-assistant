// Needs you: confirm gates with the exact text they will write, and jobs
// stopped for a person.
import { h, clear } from './dom.js';
import * as api from './api.js';
import { ago, statusChip, needsLabel, track, ref, timeEl, mark, stageName, actionWord, riskChip } from './fmt.js';
import { t } from './i18n.js';

function kindWord(kind) {
  const words = { 'issue-comment': t('inbox.kindClaim'), 'pr-create': t('inbox.kindPR'), 'pr-comment': t('inbox.kindReply'), stage: t('inbox.kindStage') };
  return words[kind] || kind;
}

// Per-item UI state that survives polling: which item is open and what is
// being edited.
const state = { editing: null, rejecting: null, abandoning: null, message: null, busy: false };
let reload = async () => {};

function itemsOf(data) {
  return [...data.gates, ...data.prepare, ...data.stopped];
}

function listItem(j, selected, select) {
  const word = j.needsYou === 'gate' && j.gate ? kindWord(j.gate.kind) : needsLabel(j);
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
      j.issueURL ? h('a', { href: j.issueURL }, t('inbox.issueRef', { issue: String(j.issue) })) : h('span', null, t('inbox.issueRef', { issue: String(j.issue) })),
      j.prURL ? h('a', { href: j.prURL }, t('pr.ref', { pr: String(j.pr) })) : null,
      h('a', { href: `#/jobs/${encodeURIComponent(j.id)}` }, t('inbox.jobDetails'))),
    h('h2', null, j.title || j.id),
    track(j, true));
}

function runNote(j) {
  const c = j.console;
  if (!c) return null;
  if (c.running) return h('div', { class: 'notice' }, t('inbox.running', { action: actionWord(c.action), since: ago(c.startedAt) }));
  if (c.error) return h('div', { class: 'notice error' }, t('note.failed', { action: actionWord(c.action), error: c.error }));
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
    if (err.status === 409 && /gate changed/.test(err.message)) state.message.text += t('inbox.gateChanged');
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
  const parts = [h('div', { class: 'gate-what' }, t('inbox.gateWhat', { stage: stageName(g.stage), summary: g.summary }))];
  if (g.risk) {
    // g.risk is "P1 (low risk) (reasons)" as the gate was prepared: the chip
    // carries the level, the line the reasons.
    const m = /^(P[0-2]) \([^)]*\) \((.*)\)$/s.exec(g.risk);
    parts.unshift(h('div', { class: 'gate-risk small' }, riskChip(m ? m[1] : j.risk), ' ', m ? m[2] : g.risk));
  }
  let titleInput = null;
  let bodyInput = null;
  if (g.kind === 'pr-create') {
    if (editing) {
      titleInput = h('input', { type: 'text', value: state.editing.title, 'aria-label': t('inbox.prTitle'), maxlength: '200', on: { input: (e) => { state.editing.title = e.target.value; } } });
      parts.push(h('label', { class: 'field' }, h('span', null, t('inbox.title')), titleInput));
    } else {
      parts.push(h('label', { class: 'field' }, h('span', null, t('inbox.title')), h('div', { class: 'text-block' }, g.title)));
    }
  }
  const bodyLabel = g.kind === 'pr-create' ? t('inbox.description') : g.kind === 'stage' ? '' : t('inbox.text');
  if (g.editable) {
    if (editing) {
      bodyInput = h('textarea', { rows: '12', 'aria-label': bodyLabel, value: state.editing.body, on: { input: (e) => { state.editing.body = e.target.value; } } });
      parts.push(h('label', { class: 'field' }, h('span', null, bodyLabel), bodyInput));
    } else {
      parts.push(h('div', { class: 'field' }, h('span', { class: 'hint' }, g.edited ? t('inbox.asPostedEdited', { label: bodyLabel }) : t('inbox.asPosted', { label: bodyLabel })), h('div', { class: 'text-block' }, g.body)));
    }
  }
  parts.push(h('div', { class: 'hint' }, t('inbox.prepared'), ' ', timeEl(g.preparedAt), t('inbox.marker')));

  const approve = () => act(async () => {
    const body = { stage: g.stage, token: g.token };
    if (editing) {
      if (g.kind === 'pr-create') body.title = state.editing.title;
      body.body = state.editing.body;
    }
    await api.post(`/jobs/${encodeURIComponent(j.id)}/approve`, body);
    state.editing = null;
    state.message = { text: t('inbox.approved', { job: `${j.repo}#${j.issue}` }) };
  }, redraw);

  const actions = h('div', { class: 'actions' },
    h('button', { class: 'btn primary', type: 'button', disabled: running || state.busy, on: { click: approve } },
      editing ? t('inbox.approveEdited') : g.kind === 'stage' ? t('gate.approve') : t('inbox.approvePost')),
    g.editable && !editing ? h('button', { class: 'btn', type: 'button', disabled: running, on: { click: () => {
      state.editing = { id: j.id, token: g.token, title: g.title || '', body: g.body || '' };
      redraw();
      const ta = document.querySelector('.detail-body textarea');
      if (ta) ta.focus();
    } } }, t('inbox.editText')) : null,
    editing ? h('button', { class: 'btn quiet', type: 'button', on: { click: () => { state.editing = null; redraw(); } } }, t('inbox.cancelEdit')) : null,
    !rejecting ? h('button', { class: 'btn danger', type: 'button', disabled: running, on: { click: () => { state.rejecting = j.id; redraw(); focusReason(); } } }, t('inbox.rejectMore')) : null,
    h('span', { class: 'hint' }, t('inbox.approveHint')));
  parts.push(actions);

  if (rejecting) {
    const reason = h('input', { type: 'text', id: 'reason', placeholder: t('inbox.rejectPlaceholder'), maxlength: '500' });
    const submit = () => act(async () => {
      await api.post(`/jobs/${encodeURIComponent(j.id)}/reject`, { token: g.token, reason: reason.value });
      state.rejecting = null;
      state.message = { text: t('inbox.rejected', { job: `${j.repo}#${j.issue}` }) };
    }, redraw);
    reason.addEventListener('keydown', (e) => { if (e.isComposing || e.keyCode === 229) return; if (e.key === 'Enter') submit(); if (e.key === 'Escape') { state.rejecting = null; redraw(); } });
    parts.push(h('div', { class: 'confirm-row' },
      h('label', { class: 'field' }, h('span', null, t('inbox.rejectLabel')), reason),
      h('button', { class: 'btn danger', type: 'button', on: { click: submit } }, t('btn.reject')),
      h('button', { class: 'btn quiet', type: 'button', on: { click: () => { state.rejecting = null; redraw(); } } }, t('btn.cancel'))));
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
    h('div', { class: 'gate-what' }, j.needsYou === 'prepare' ? t('inbox.notPrepared') : t('needs.stopped')),
    h('div', { class: j.needsYou === 'prepare' ? 'notice warn' : 'notice error' }, j.reason || t('note.noReason')),
  ];
  const resume = () => act(async () => {
    await api.post(`/jobs/${encodeURIComponent(j.id)}/resume`);
    state.message = { text: t('inbox.resumed', { job: `${j.repo}#${j.issue}` }) };
  }, redraw);
  parts.push(h('div', { class: 'actions' },
    h('button', { class: 'btn primary', type: 'button', disabled: running || state.busy, on: { click: resume } }, j.needsYou === 'prepare' ? t('inbox.prepareText') : t('btn.resume')),
    !abandoning ? h('button', { class: 'btn danger', type: 'button', disabled: running, on: { click: () => { state.abandoning = j.id; redraw(); focusReason(); } } }, t('btn.abandonMore')) : null,
    h('span', { class: 'hint' }, t('inbox.resumeHint'))));
  if (abandoning) {
    const reason = h('input', { type: 'text', id: 'reason', placeholder: t('abandon.placeholder'), maxlength: '500' });
    const submit = () => act(async () => {
      await api.post(`/jobs/${encodeURIComponent(j.id)}/abandon`, { reason: reason.value });
      state.abandoning = null;
      state.message = { text: t('inbox.abandoning', { job: `${j.repo}#${j.issue}` }) };
    }, redraw);
    reason.addEventListener('keydown', (e) => { if (e.isComposing || e.keyCode === 229) return; if (e.key === 'Enter') submit(); if (e.key === 'Escape') { state.abandoning = null; redraw(); } });
    parts.push(h('div', { class: 'confirm-row' },
      h('label', { class: 'field' }, h('span', null, t('inbox.abandonLabel')), reason),
      h('button', { class: 'btn danger', type: 'button', on: { click: submit } }, t('btn.abandon')),
      h('button', { class: 'btn quiet', type: 'button', on: { click: () => { state.abandoning = null; redraw(); } } }, t('btn.cancel'))));
  }
  return parts;
}

export async function renderInbox(root, ctx) {
  // Edits left on an earlier visit belong to a page that is gone; a
  // language switch draws this page again and keeps them.
  if (!ctx.relocale) state.editing = state.rejecting = state.abandoning = state.message = null;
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
    ctx.setContext(t('nav.inbox'), items.length ? t('inbox.context', { approve: data.gates.length, stopped: data.stopped.length + data.prepare.length }) : '');
    if (!items.length) {
      clear(root, message(), h('div', { class: 'panel' }, h('div', { class: 'empty' },
        h('strong', null, t('lane.needsEmpty')),
        t('inbox.emptyBody'))));
      return;
    }
    if (!items.find((j) => j.id === selected)) selected = items[0].id;
    const j = items.find((x) => x.id === selected);
    const list = h('div', { class: 'panel list', role: 'navigation', 'aria-label': t('inbox.items') },
      data.gates.length ? h('h3', null, `${t('inbox.toApprove')} · ${data.gates.length}`) : null,
      data.gates.map((x) => listItem(x, x.id === selected, select)),
      data.prepare.length ? h('h3', null, `${t('inbox.notPreparedHead')} · ${data.prepare.length}`) : null,
      data.prepare.map((x) => listItem(x, x.id === selected, select)),
      data.stopped.length ? h('h3', null, `${t('status.stopped')} · ${data.stopped.length}`) : null,
      data.stopped.map((x) => listItem(x, x.id === selected, select)));
    const body = j.needsYou === 'gate' ? gateDetail(j, draw) : stoppedDetail(j, draw);
    clear(root, h('div', { class: 'split' }, list,
      h('section', { class: 'panel', 'aria-label': t('inbox.selected') }, header(j), h('div', { class: 'detail-body' }, message(), runNote(j), body))));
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
