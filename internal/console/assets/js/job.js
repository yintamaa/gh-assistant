// Job detail: stage timeline, review findings, the write ledger, logs, and
// the pinned agents beside them.
import { h, clear } from './dom.js';
import * as api from './api.js';
import { ago, clock, stamp, bytes, statusChip, needsLabel, track, prMeta, timeEl, isTime, reasonText, receiptText } from './fmt.js';
import { short as tokens, total, stacked } from './usage.js';

const STAGE_NAMES = { triage: 'Triage', claim: 'Claim', worktree: 'Worktree', implement: 'Implement', review: 'Review', submit: 'Submit', babysit: 'Babysit', done: 'Done', other: 'Other' };
const LOG_GROUPS = { triage: 'Triage', implement: 'Implement and verify', review: 'Review', submit: 'Reply agent (PR text, review replies)', other: 'Other' };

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
    const words = { done: 'done', current: d.status === 'active' ? 'running' : d.status, next: '', skipped: 'skipped', stopped: d.status };
    return h('li', { class: `${s.state} ${s.state === 'current' ? cls : ''}` },
      h('div', { class: 'st' }, h('i'), h('span', null, STAGE_NAMES[s.stage] || s.stage)),
      h('div', { class: 'events' },
        s.events.length ? s.events.slice(-8).map((ev) => h('div', { class: 'ev' }, h('time', { datetime: ev.at, title: stamp(ev.at) }, clock(ev.at)), h('span', null, ev.message)))
          : h('div', { class: 'none' }, words[s.state] || ''),
        s.events.length > 8 ? h('div', { class: 'none small' }, `${s.events.length - 8} earlier events not shown`) : null));
  }));
}

function findings(d) {
  const limit = d.reviewRoundLimit ? ` of ${d.reviewRoundLimit}` : '';
  const meta = `${d.reviewRounds || 0} round${d.reviewRounds === 1 ? '' : 's'} with findings${limit}`;
  if (!d.findings.length) return panel('Review', meta, h('div', { class: 'body muted' }, 'No open findings from the last review.'));
  return panel('Review', meta, h('div', { class: 'table-wrap' }, h('table', { class: 'data' },
    h('thead', null, h('tr', null, h('th', null, 'Severity'), h('th', null, 'Finding'), h('th', null, 'Where'))),
    h('tbody', null, d.findings.map((f) => h('tr', null,
      h('td', null, h('span', { class: `chip sev-${f.severity}` }, f.severity)),
      h('td', null, h('div', null, f.title), f.detail ? h('div', { class: 'muted small' }, f.detail) : null),
      h('td', { class: 'mono where' }, f.file ? `${f.file}${f.line ? ':' + f.line : ''}` : '')))))));
}

function ledger(d) {
  if (!d.ledger.length) return panel('Write ledger', 'every GitHub write: intent, write, read-back, receipt', h('div', { class: 'body muted' }, 'Nothing has been written to GitHub for this job.'));
  return panel('Write ledger', 'intent recorded → written → read back → receipt', h('div', { class: 'table-wrap' }, h('table', { class: 'data ledger' },
    h('thead', null, h('tr', null, h('th', null, 'Write'), h('th', null, 'Target'), h('th', null, 'Read-back'), h('th', null, 'Receipt'), h('th', null, 'Intent → confirmed'))),
    h('tbody', null, d.ledger.map((w) => h('tr', null,
      h('td', { class: 'kind' }, h('div', null, w.kind), h('div', { class: 'mono faint' }, w.id)),
      h('td', { class: 'mono target' }, w.target),
      h('td', null, h('span', { class: `state-${w.state}` }, w.state === 'done' ? 'confirmed' : w.state), w.error ? h('div', { class: 'small muted' }, w.error) : null),
      h('td', { class: 'receipt' }, w.receiptURL ? h('a', { href: w.receiptURL, class: 'mono', title: w.receipt }, receiptText(w.receiptURL, d.upstream)) : h('span', { class: 'mono' }, w.receipt || '')),
      h('td', { class: 'nowrap' },
        h('div', { title: stamp(w.createdAt) }, clock(w.createdAt)),
        h('div', { class: 'faint', title: stamp(w.doneAt) }, isTime(w.doneAt) ? clock(w.doneAt) : 'not yet'))))))));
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
  if (!d.logs.length) return panel('Logs', 'agent and verify output', h('div', { class: 'body muted' }, 'No logs yet.'));
  const groups = new Map();
  for (const l of d.logs) {
    if (!groups.has(l.stage)) groups.set(l.stage, []);
    groups.get(l.stage).push(l);
  }
  const order = ['triage', 'implement', 'review', 'submit', 'other'];
  return panel('Logs', 'tail of each file, text only', h('div', { class: 'logs' }, order.filter((g) => groups.has(g)).map((g) =>
    h('div', { class: 'log-group' }, h('h4', null, LOG_GROUPS[g]), groups.get(g).map((l) => [
      h('button', { class: 'log-row', type: 'button', 'aria-expanded': open.log === l.name ? 'true' : 'false', on: { click: () => loadLog(d, l.name, redraw) } },
        h('span', { class: 'mono' }, l.name), h('span', { class: 'faint small' }, l.role), h('span', { class: 'faint small nowrap' }, bytes(l.size)), h('span', { class: 'faint small nowrap' }, ago(l.modTime))),
      open.log === l.name ? h('div', { class: 'log-view' },
        open.error ? h('div', { class: 'notice error' }, open.error)
          : open.text === null ? h('div', { class: 'faint' }, 'Loading…')
            : [open.truncated ? h('div', { class: 'hint' }, 'Showing the last 64 KB.') : null, h('pre', { class: 'text-block log-block' }, open.text)]) : null,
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
  const counted = d.countCacheReads ? 'all kinds' : 'without cache reads';
  return panel('Token usage', limit > 0 ? `${tokens(used)} of ${tokens(limit)} per job, ${counted}` : `${tokens(sum)} · no per-job limit`, h('div', { class: 'body' },
    limit > 0 ? h('div', { class: `u-meter ${state}` }, h('span', { style: { width: `${Math.min(100, (100 * used) / limit)}%` } })) : null,
    sum ? stacked(u) : h('div', { class: 'hint' }, 'No agent call has reported usage yet.'),
    Object.keys(roles).length ? h('dl', { class: 'kv u-roles' }, Object.entries(roles).map(([r, n]) => [h('dt', null, r), h('dd', null, tokens(n))])) : null,
    unknown ? h('div', { class: 'hint' }, `${unknown} ${unknown === 1 ? 'call' : 'calls'} reported no usage.`) : null));
}

function side(d) {
  const roles = h('table', { class: 'data' }, h('tbody', null, d.executions.map((e) => h('tr', null,
    h('td', { class: 'muted' }, e.role),
    h('td', null, h('span', { class: 'mono' }, `${e.provider}:${e.model}`), e.effort ? h('span', { class: 'faint' }, ` @${e.effort}`) : null)))));
  const parts = [panel('Pinned agents', 'fixed when the job was queued', roles,
    d.implementer ? h('div', { class: 'body small muted' }, 'Last change by ', h('span', { class: 'mono' }, `${d.implementer.provider}:${d.implementer.model}`)) : null)];
  if (d.triage) {
    const t = d.triage;
    parts.push(panel('Triage', t.fit ? 'fit' : 'not a fit', h('div', { class: 'body' }, h('dl', { class: 'kv' },
      h('dt', null, 'Size'), h('dd', null, t.size || ''),
      h('dt', null, 'ETA'), h('dd', null, t.eta || ''),
      h('dt', null, 'Plan'), h('dd', null, t.plan || ''),
      h('dt', null, 'Why'), h('dd', null, t.reason || ''),
      t.location && t.location.length ? [h('dt', null, 'Where'), h('dd', { class: 'mono' }, t.location.join(', '))] : null))));
  }
  const s = d.prSummary;
  if (d.pr || s) {
    parts.push(panel('Pull request', s ? `checked ${ago(s.checkedAt)}` : '', h('div', { class: 'body' }, h('dl', { class: 'kv' },
      h('dt', null, 'PR'), h('dd', null, d.prURL ? h('a', { href: d.prURL }, `#${d.pr}`) : `#${d.pr}`),
      s ? [h('dt', null, 'State'), h('dd', null, (s.state || '').toLowerCase())] : null,
      s && s.checksRead ? [h('dt', null, 'Checks'), h('dd', null, `${s.checksPassed} passed, ${s.checksFailed} failing, ${s.checksPending} pending`)] : null,
      s && s.reviewDecision ? [h('dt', null, 'Review'), h('dd', null, s.reviewDecision.toLowerCase().replace(/_/g, ' '))] : null,
      s && s.mergeable ? [h('dt', null, 'Mergeable'), h('dd', null, s.mergeable.toLowerCase())] : null,
      d.handledComments ? [h('dt', null, 'Handled'), h('dd', null, `${d.handledComments} comments and checks`)] : null))));
  }
  parts.push(usagePanel(d));
  parts.push(panel('Branch', null, h('div', { class: 'body' }, h('dl', { class: 'kv' },
    h('dt', null, 'Branch'), h('dd', { class: 'mono' }, d.branch || ''),
    h('dt', null, 'Worktree'), h('dd', { class: 'mono' }, d.worktree || ''),
    d.headSHA ? [h('dt', null, 'Pushed'), h('dd', { class: 'mono' }, short(d.headSHA))] : null,
    d.reviewedSHA ? [h('dt', null, 'Reviewed'), h('dd', { class: 'mono' }, short(d.reviewedSHA))] : null,
    d.claim && d.claim.url ? [h('dt', null, 'Claim'), h('dd', null, h('a', { href: d.claim.url }, 'comment'), ` · ${ago(d.claim.postedAt)}${d.claim.renewals ? `, renewed ${d.claim.renewals}×` : ''}`)] : null))));
  return h('div', { class: 'side' }, parts);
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
      e.target.textContent = 'Resuming…';
    } } }, 'Resume'));
  }
  if (d.issueURL) actions.push(h('a', { class: 'btn', href: d.issueURL }, 'Issue'));
  if (d.prURL) actions.push(h('a', { class: 'btn', href: d.prURL }, `PR #${d.pr}`));
  return h('section', { class: 'panel job-header' },
    h('div', { class: 'titlebar' },
      h('div', null,
        h('div', { class: 'eyebrow' }, h('span', { class: 'mono' }, `${d.upstream}#${d.issue}`), statusChip(d), h('span', null, `stage ${d.stage}`), h('span', null, 'updated ', timeEl(d.updatedAt)), prMeta(d)),
        h('h2', null, d.title || d.id)),
      h('div', { class: 'row' }, actions)),
    track(d, true),
    d.reason || d.outcome ? h('div', { class: reasonCls, title: d.reason || '' }, reasonText(d) || `outcome: ${d.outcome}`) : null,
    d.console ? h('div', { class: d.console.error ? 'notice error' : 'notice' },
      `${d.console.action} from the console: ${d.console.running ? 'running since ' + ago(d.console.startedAt) : d.console.error ? 'failed: ' + d.console.error : 'finished ' + ago(d.console.finishedAt)}`,
      d.console.output ? h('pre', { class: 'text-block log-block' }, d.console.output) : null) : null);
}

export async function renderJob(root, ctx) {
  const id = ctx.arg;
  if (open.job !== id) Object.assign(open, { log: null, text: null, error: null, job: id, seq: open.seq + 1 });
  let d = await api.get(`/jobs/${encodeURIComponent(id)}`);
  const draw = () => {
    ctx.setContext(`${d.upstream}#${d.issue}`, d.title || '');
    clear(root, headerPanel(d), h('div', { class: 'job-layout' },
      h('div', { class: 'stack' }, panel('Timeline', `${d.timeline.filter((s) => s.state === 'done').length} of 8 stages done`, timelineList(d)), findings(d), ledger(d), logs(d, draw)),
      side(d)));
  };
  draw();
  return async () => {
    d = await api.get(`/jobs/${encodeURIComponent(id)}`);
    draw();
  };
}
