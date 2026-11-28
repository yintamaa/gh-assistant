// Formatting shared by the views.
import { h } from './dom.js';

export const STAGES = ['triage', 'claim', 'worktree', 'implement', 'review', 'submit', 'babysit', 'done'];
export const COLUMN_LABELS = { triage: 'Triage', claim: 'Claim', implement: 'Implement', review: 'Review', submit: 'Submit', babysit: 'Babysit', done: 'Done / stopped' };

const ZERO = '0001-01-01T00:00:00Z';

export function isTime(t) {
  return t && t !== ZERO && !String(t).startsWith('0001-');
}

export function ago(t, now = Date.now()) {
  if (!isTime(t)) return '';
  const s = Math.max(0, Math.round((now - new Date(t).getTime()) / 1000));
  if (s < 45) return `${s}s ago`;
  const m = Math.round(s / 60);
  if (m < 60) return `${m}m ago`;
  const hr = Math.round(m / 60);
  if (hr < 36) return `${hr}h ago`;
  return `${Math.round(hr / 24)}d ago`;
}

export function stamp(t) {
  if (!isTime(t)) return '';
  const d = new Date(t);
  const pad = (n) => String(n).padStart(2, '0');
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

export function clock(t) {
  if (!isTime(t)) return '';
  const d = new Date(t);
  const pad = (n) => String(n).padStart(2, '0');
  const today = new Date();
  const sameDay = d.toDateString() === today.toDateString();
  return sameDay ? `${pad(d.getHours())}:${pad(d.getMinutes())}` : `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

export function timeEl(t) {
  return h('time', { datetime: isTime(t) ? t : undefined, title: stamp(t) }, ago(t));
}

export function bytes(n) {
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`;
  return `${(n / 1024 / 1024).toFixed(1)} MB`;
}

// statusChip shows a job's state in words, never colour alone.
export function statusChip(j) {
  if (j.status === 'done') return h('span', { class: 'chip ok' }, j.outcome === 'merged' ? 'Merged' : 'Done');
  if (j.status === 'discarded') return h('span', { class: 'chip' }, 'Discarded');
  if (j.status === 'abandoned') return h('span', { class: 'chip' }, 'Abandoned');
  if (j.status === 'blocked') return h('span', { class: 'chip block' }, 'Stopped');
  if (j.status === 'waiting') return h('span', { class: 'chip wait' }, 'Waiting');
  if (j.console && j.console.running) return h('span', { class: 'chip run' }, 'Running');
  return h('span', { class: 'chip run' }, 'Active');
}

const GATE_WORDS = { 'issue-comment': 'Approve claim', 'pr-create': 'Approve PR', 'pr-comment': 'Approve reply', stage: 'Approve stage' };

export function needsLabel(j) {
  if (j.needsYou === 'gate' && j.gate) return GATE_WORDS[j.gate.kind] || 'Approve';
  if (j.needsYou === 'prepare') return 'Prepare approval';
  if (j.needsYou === 'stopped') return 'Stopped for you';
  return '';
}

export function trackClass(j) {
  if (j.status === 'done') return 'ok';
  if (j.status === 'blocked') return 'block';
  if (j.status === 'waiting') return 'wait';
  return '';
}

// track is the pipeline from triage to done, filled up to the job's stage.
export function track(j, labels) {
  const cur = STAGES.indexOf(j.stage);
  const done = j.status === 'done';
  const bar = h('div', { class: `track ${trackClass(j)}`, role: 'img', 'aria-label': `stage ${j.stage} of ${STAGES.join(', ')}` },
    STAGES.map((s, i) => h('i', { class: done || i < cur ? 'done' : i === cur ? 'cur' : '' })));
  if (!labels) return bar;
  return h('div', null, bar, h('div', { class: 'track-labels', 'aria-hidden': 'true' },
    STAGES.map((s, i) => h('span', { class: i === cur ? 'cur' : '' }, s))));
}

export function prMeta(j) {
  const out = [];
  if (j.pr) out.push(h('span', null, `PR #${j.pr}`));
  const s = j.prSummary;
  if (s && s.checksRead) {
    const total = s.checksPassed + s.checksFailed + s.checksPending;
    if (s.checksFailed > 0) out.push(h('span', { class: 'bad' }, `${s.checksFailed} failing`));
    else if (s.checksPending > 0) out.push(h('span', null, `checks ${s.checksPassed}/${total}`));
    else if (total > 0) out.push(h('span', { class: 'good' }, `checks ${s.checksPassed}/${total}`));
  }
  if (s && s.reviewDecision) {
    const words = { APPROVED: 'approved', CHANGES_REQUESTED: 'changes requested', REVIEW_REQUIRED: 'review required' };
    out.push(h('span', { class: s.reviewDecision === 'CHANGES_REQUESTED' ? 'bad' : s.reviewDecision === 'APPROVED' ? 'good' : '' }, words[s.reviewDecision] || s.reviewDecision.toLowerCase()));
  }
  if (s && s.mergeable === 'CONFLICTING') out.push(h('span', { class: 'bad' }, 'conflicts'));
  return out;
}

export function ref(j) {
  return `${j.repo}#${j.issue}`;
}

// reasonText is a job's reason in console words: a gate waits for approval
// here, not for a re-run with --yes.
export function reasonText(j) {
  if (j.needsYou === 'gate' && j.gate) return `Waiting for your approval: the ${j.gate.stage} stage is ready to ${j.gate.kind === 'stage' ? 'run' : 'post the text shown in Needs you'}.`;
  return j.reason || '';
}

// receiptText shortens a GitHub URL receipt to the part after the repository.
export function receiptText(r, upstream) {
  const prefix = `https://github.com/${upstream}/`;
  return r && r.startsWith(prefix) ? r.slice(prefix.length) : r || '';
}
