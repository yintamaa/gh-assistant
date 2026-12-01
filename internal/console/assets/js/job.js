// Job detail: stage timeline, review findings, the write ledger, logs, and
// the pinned agents beside them.
import { h, clear } from './dom.js';
import * as api from './api.js';
import { ago, clock, stamp, bytes, statusChip, needsLabel, track, prMeta, timeEl, isTime, reasonText, receiptText, stageName, reviewWord, actionWord, outcomeWord, riskWord, riskChip } from './fmt.js';
import { short as tokens, total, stacked } from './usage.js';
import { t } from './i18n.js';

function logGroup(g) {
  const names = { triage: t('stage.triage'), implement: t('job.logImplement'), review: t('stage.review'), submit: t('job.logSubmit'), other: t('stage.other') };
  return names[g] || g;
}

function statusWord(st) {
  const words = { active: t('job.running'), blocked: t('status.stopped'), waiting: t('status.waiting'), done: t('status.done'), discarded: t('status.discarded'), abandoned: t('status.abandoned') };
  return words[st] || st;
}

const open = { log: null, text: null, truncated: false, error: null, job: null, seq: 0 };

function short(sha) {
  return sha ? sha.slice(0, 12) : '';
}

function panel(title, meta, ...body) {
  return h('section', { class: 'panel' }, h('header', null, h('h3', null, title), meta ? h('span', { class: 'meta' }, meta) : null), ...body);
}

function timelineList(d) {
  const cls = d.status === 'blocked' ? 'block' : d.status === 'waiting' ? 'wait' : '';
  return h('ol', { class: 'timeline' }, d.timeline.map((s) => {
    const words = { done: t('job.stDone'), current: statusWord(d.status), next: '', skipped: t('job.stSkipped'), stopped: statusWord(d.status) };
    return h('li', { class: `${s.state} ${s.state === 'current' ? cls : ''}` },
      h('div', { class: 'st' }, h('i'), h('span', null, stageName(s.stage))),
      h('div', { class: 'events' },
        s.events.length ? s.events.slice(-8).map((ev) => h('div', { class: 'ev' }, h('time', { datetime: ev.at, title: stamp(ev.at) }, clock(ev.at)), h('span', null, ev.message)))
          : h('div', { class: 'none' }, words[s.state] || ''),
        s.events.length > 8 ? h('div', { class: 'none small' }, t('job.earlierEvents', { n: s.events.length - 8 })) : null));
  }));
}

function findings(d) {
  const rounds = d.reviewRounds || 0;
  const meta = d.reviewRoundLimit ? t('job.roundsOf', { n: rounds, limit: d.reviewRoundLimit }) : t('job.rounds', { n: rounds });
  if (!d.findings.length) return panel(t('stage.review'), meta, h('div', { class: 'body muted' }, t('job.noFindings')));
  return panel(t('stage.review'), meta, h('div', { class: 'table-wrap' }, h('table', { class: 'data' },
    h('thead', null, h('tr', null, h('th', null, t('job.severity')), h('th', null, t('job.finding')), h('th', null, t('job.where')))),
    h('tbody', null, d.findings.map((f) => h('tr', null,
      h('td', null, h('span', { class: `chip sev-${f.severity}` }, f.severity)),
      h('td', null, h('div', null, f.title), f.detail ? h('div', { class: 'muted small' }, f.detail) : null),
      h('td', { class: 'mono where' }, f.file ? `${f.file}${f.line ? ':' + f.line : ''}` : '')))))));
}

function ledger(d) {
  if (!d.ledger.length) return panel(t('job.ledger'), t('job.ledgerMetaEmpty'), h('div', { class: 'body muted' }, t('job.ledgerEmpty')));
  return panel(t('job.ledger'), t('job.ledgerMeta'), h('div', { class: 'table-wrap' }, h('table', { class: 'data ledger' },
    h('thead', null, h('tr', null, h('th', null, t('job.write')), h('th', null, t('job.target')), h('th', null, t('job.readBack')), h('th', null, t('job.receipt')), h('th', null, t('job.intentConfirmed')))),
    h('tbody', null, d.ledger.map((w) => h('tr', null,
      h('td', { class: 'kind' }, h('div', null, w.kind), h('div', { class: 'mono faint' }, w.id)),
      h('td', { class: 'mono target' }, w.target),
      h('td', null, h('span', { class: `state-${w.state}` }, w.state === 'done' ? t('job.confirmed') : w.state), w.error ? h('div', { class: 'small muted' }, w.error) : null),
      h('td', { class: 'receipt' }, w.receiptURL ? h('a', { href: w.receiptURL, class: 'mono', title: w.receipt }, receiptText(w.receiptURL, d.upstream)) : h('span', { class: 'mono' }, w.receipt || '')),
      h('td', { class: 'nowrap' },
        h('div', { title: stamp(w.createdAt) }, clock(w.createdAt)),
        h('div', { class: 'faint', title: stamp(w.doneAt) }, isTime(w.doneAt) ? clock(w.doneAt) : t('common.notYet')))))))));
}

async function loadLog(d, name, redraw) {
  if (open.log === name) {
    open.log = null;
    return redraw();
  }
  const seq = ++open.seq;
  open.log = name;
  open.text = null;
  open.error = null;
  redraw();
  let text = null;
  let truncated = false;
  let error = null;
  try {
    const r = await api.get(`/jobs/${encodeURIComponent(d.id)}/log?name=${encodeURIComponent(name)}`);
    text = r.text;
    truncated = r.truncated;
  } catch (err) {
    error = err.message;
  }
  // A later click (another file or job) wins.
  if (seq !== open.seq || open.job !== d.id || open.log !== name) return;
  Object.assign(open, { text, truncated, error });
  redraw();
}

function logs(d, redraw) {
  if (!d.logs.length) return panel(t('job.logs'), t('job.logsMetaEmpty'), h('div', { class: 'body muted' }, t('job.noLogs')));
  const groups = new Map();
  for (const l of d.logs) {
    if (!groups.has(l.stage)) groups.set(l.stage, []);
    groups.get(l.stage).push(l);
  }
  const order = ['triage', 'implement', 'review', 'submit', 'other'];
  return panel(t('job.logs'), t('job.logsMeta'), h('div', { class: 'logs' }, order.filter((g) => groups.has(g)).map((g) =>
    h('div', { class: 'log-group' }, h('h4', null, logGroup(g)), groups.get(g).map((l) => [
      h('button', { class: 'log-row', type: 'button', 'aria-expanded': open.log === l.name ? 'true' : 'false', on: { click: () => loadLog(d, l.name, redraw) } },
        h('span', { class: 'mono' }, l.name), h('span', { class: 'faint small' }, l.role), h('span', { class: 'faint small nowrap' }, bytes(l.size)), h('span', { class: 'faint small nowrap' }, ago(l.modTime))),
      open.log === l.name ? h('div', { class: 'log-view' },
        open.error ? h('div', { class: 'notice error' }, open.error)
          : open.text === null ? h('div', { class: 'faint' }, t('common.loading'))
            : [open.truncated ? h('div', { class: 'hint' }, t('job.lastKB')) : null, h('pre', { class: 'text-block log-block' }, open.text)]) : null,
    ])))));
}

// usagePanel is the tokens the job's agent calls reported, by role, and
// the per-job budget.
function usagePanel(d) {
  const u = d.usage || {};
  const sum = total(u);
  const roles = {};
  let unknown = 0;
  for (const a of d.attempts) {
    if (!a.usage) { unknown++; continue; }
    roles[a.role] = (roles[a.role] || 0) + total(a.usage);
  }
  const limit = d.budgetPerJob || 0;
  const used = d.budgetUsed || 0;
  const state = limit > 0 ? (used >= limit ? 'over' : used * 5 >= limit * 4 ? 'near' : '') : '';
  const meta = limit > 0
    ? (d.countCacheReads ? t('job.usageMetaAll', { used: tokens(used), limit: tokens(limit) }) : t('job.usageMetaNoCache', { used: tokens(used), limit: tokens(limit) }))
    : t('job.usageMetaNoLimit', { sum: tokens(sum) });
  return panel(t('job.tokenUsage'), meta, h('div', { class: 'body' },
    limit > 0 ? h('div', { class: `u-meter ${state}` }, h('span', { style: { width: `${Math.min(100, (100 * used) / limit)}%` } })) : null,
    sum ? stacked(u) : h('div', { class: 'hint' }, t('job.noUsage')),
    Object.keys(roles).length ? h('dl', { class: 'kv u-roles' }, Object.entries(roles).map(([r, n]) => [h('dt', null, r), h('dd', null, tokens(n))])) : null,
    unknown ? h('div', { class: 'hint' }, t('job.unknownCalls', { n: unknown })) : null));
}

function side(d) {
  const roles = h('table', { class: 'data' }, h('tbody', null, d.executions.map((e) => h('tr', null,
    h('td', { class: 'muted' }, e.role),
    h('td', null, h('span', { class: 'mono' }, `${e.provider}:${e.model}`), e.effort ? h('span', { class: 'faint' }, ` @${e.effort}`) : null)))));
  const parts = [panel(t('job.pinned'), t('job.pinnedMeta'), roles,
    d.implementer ? h('div', { class: 'body small muted' }, t('job.lastChangeBy'), ' ', h('span', { class: 'mono' }, `${d.implementer.provider}:${d.implementer.model}`)) : null)];
  if (d.risk) {
    parts.push(panel(t('job.risk'), riskWord(d.risk), h('div', { class: 'body' },
      d.riskReasons && d.riskReasons.length ? h('ul', { class: 'reasons small' }, d.riskReasons.map((r) => h('li', null, r))) : null)));
  }
  if (d.triage) {
    const tr = d.triage;
    parts.push(panel(t('stage.triage'), tr.fit ? t('job.fit') : t('job.notFit'), h('div', { class: 'body' }, h('dl', { class: 'kv' },
      h('dt', null, t('job.size')), h('dd', null, tr.size || ''),
      h('dt', null, t('job.eta')), h('dd', null, tr.eta || ''),
      h('dt', null, t('job.plan')), h('dd', null, tr.plan || ''),
      h('dt', null, t('job.why')), h('dd', null, tr.reason || ''),
      tr.location && tr.location.length ? [h('dt', null, t('job.where')), h('dd', { class: 'mono' }, tr.location.join(', '))] : null))));
  }
  const s = d.prSummary;
  if (d.pr || s) {
    parts.push(panel(t('job.pr'), s ? t('job.checked', { ago: ago(s.checkedAt) }) : '', h('div', { class: 'body' }, h('dl', { class: 'kv' },
      h('dt', null, 'PR'), h('dd', null, d.prURL ? h('a', { href: d.prURL }, `#${d.pr}`) : `#${d.pr}`),
      s ? [h('dt', null, t('job.state')), h('dd', null, prState(s.state))] : null,
      s && s.checksRead ? [h('dt', null, t('job.checks')), h('dd', null, t('job.checksLine', { passed: s.checksPassed, failed: s.checksFailed, pending: s.checksPending }))] : null,
      s && s.reviewDecision ? [h('dt', null, t('stage.review')), h('dd', null, reviewWord(s.reviewDecision))] : null,
      s && s.mergeable ? [h('dt', null, t('job.mergeable')), h('dd', null, mergeableWord(s.mergeable))] : null,
      d.handledComments ? [h('dt', null, t('job.handled')), h('dd', null, t('job.handledLine', { n: d.handledComments }))] : null))));
  }
  parts.push(usagePanel(d));
  parts.push(panel(t('job.branch'), null, h('div', { class: 'body' }, h('dl', { class: 'kv' },
    h('dt', null, t('job.branch')), h('dd', { class: 'mono' }, d.branch || ''),
    h('dt', null, t('stage.worktree')), h('dd', { class: 'mono' }, d.worktree || ''),
    d.headSHA ? [h('dt', null, t('job.pushed')), h('dd', { class: 'mono' }, short(d.headSHA))] : null,
    d.reviewedSHA ? [h('dt', null, t('job.reviewed')), h('dd', { class: 'mono' }, short(d.reviewedSHA))] : null,
    d.claim && d.claim.url ? [h('dt', null, t('stage.claim')), h('dd', null, h('a', { href: d.claim.url }, t('job.comment')), ` · ${ago(d.claim.postedAt)}${d.claim.renewals ? t('job.renewed', { n: d.claim.renewals }) : ''}`)] : null))));
  return h('div', { class: 'side' }, parts);
}

function prState(st) {
  const words = { OPEN: t('job.prOpen'), CLOSED: t('job.prClosed'), MERGED: t('outcome.merged') };
  return words[st] || String(st || '').toLowerCase();
}

function mergeableWord(m) {
  const words = { MERGEABLE: t('job.mergeableYes'), CONFLICTING: t('pr.conflicts'), UNKNOWN: t('job.mergeableUnknown') };
  return words[m] || String(m || '').toLowerCase();
}

function consoleLine(c) {
  const action = actionWord(c.action);
  if (c.running) return t('job.consoleRunning', { action, since: ago(c.startedAt) });
  if (c.error) return t('job.consoleFailed', { action, error: c.error });
  return t('job.consoleFinished', { action, ago: ago(c.finishedAt) });
}

function headerPanel(d) {
  const needs = needsLabel(d);
  const reasonCls = d.status === 'blocked' ? 'reason block' : d.status === 'waiting' ? 'reason wait' : 'reason';
  const actions = [];
  if (d.needsYou) actions.push(h('a', { class: 'btn primary', href: `#/inbox/${encodeURIComponent(d.id)}` }, needs));
  else if (d.status === 'waiting' && !(d.console && d.console.running)) {
    // Waiting for a reason other than a gate (a claim limit, a stage turned
    // off): run it again once the reason is gone.
    actions.push(h('button', { class: 'btn', type: 'button', on: { click: async (e) => {
      e.target.disabled = true;
      try { await api.post(`/jobs/${encodeURIComponent(d.id)}/resume`); } catch (err) { e.target.textContent = err.message; return; }
      e.target.textContent = t('job.resuming');
    } } }, t('btn.resume')));
  }
  if (d.issueURL) actions.push(h('a', { class: 'btn', href: d.issueURL }, t('job.issue')));
  if (d.prURL) actions.push(h('a', { class: 'btn', href: d.prURL }, t('pr.ref', { pr: String(d.pr) })));
  return h('section', { class: 'panel job-header' },
    h('div', { class: 'titlebar' },
      h('div', null,
        h('div', { class: 'eyebrow' }, h('span', { class: 'mono' }, `${d.upstream}#${d.issue}`), statusChip(d), riskChip(d.risk), h('span', null, t('job.stage', { stage: stageName(d.stage) })), h('span', null, t('job.updated'), ' ', timeEl(d.updatedAt)), prMeta(d)),
        h('h2', null, d.title || d.id)),
      h('div', { class: 'row' }, actions)),
    track(d, true),
    d.reason || d.outcome ? h('div', { class: reasonCls, title: d.reason || '' }, reasonText(d) || t('job.outcome', { outcome: outcomeWord(d.outcome) })) : null,
    d.console ? h('div', { class: d.console.error ? 'notice error' : 'notice' },
      consoleLine(d.console),
      d.console.output ? h('pre', { class: 'text-block log-block' }, d.console.output) : null) : null);
}

export async function renderJob(root, ctx) {
  const id = ctx.arg;
  if (open.job !== id) Object.assign(open, { log: null, text: null, error: null, job: id, seq: open.seq + 1 });
  let d = await api.get(`/jobs/${encodeURIComponent(id)}`);
  const draw = () => {
    ctx.setContext(`${d.upstream}#${d.issue}`, d.title || '');
    clear(root, headerPanel(d), h('div', { class: 'job-layout' },
      h('div', { class: 'stack' }, panel(t('job.timeline'), t('job.stagesDone', { n: d.timeline.filter((s) => s.state === 'done').length }), timelineList(d)), findings(d), ledger(d), logs(d, draw)),
      side(d)));
  };
  draw();
  return async () => {
    d = await api.get(`/jobs/${encodeURIComponent(id)}`);
    draw();
  };
}
