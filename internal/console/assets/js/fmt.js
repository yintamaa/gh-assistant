// Formatting shared by the views.
import { h } from './dom.js';

export const STAGES = ['triage', 'claim', 'worktree', 'implement', 'review', 'submit', 'babysit', 'done'];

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
  if (j.status === 'waiting') return h('span', { class: 'chip needs' }, 'Waiting');
  if (j.console && j.console.running) return h('span', { class: 'chip work' }, 'Running');
  return h('span', { class: 'chip work' }, 'Active');
}

export function icon(name, cls) {
  return h('i', { class: `i i-${name}${cls ? ' ' + cls : ''}`, 'aria-hidden': 'true' });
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

// The Board's sections, in order. Needs you also holds the jobs stopped for
// a person; they are drawn as cards of their own.
export const LANES = [
  { id: 'needs', label: 'Needs you', dot: 'needs' },
  { id: 'progress', label: 'In progress', dot: 'work' },
  { id: 'waiting', label: 'Waiting on maintainers', dot: 'wait' },
  { id: 'done', label: 'Done', dot: 'done' },
];

// lane says which Board section a job belongs to. A babysat pull request
// waits on the maintainers only once the server calls it settled (prSettled:
// the last babysit pass finished, checks read and all passed, no changes
// requested, no conflicts); otherwise it is still in progress, since babysit
// may hand it back to implement or has to run again.
export function lane(j) {
  if (j.needsYou) return 'needs';
  if (j.column === 'done') return 'done';
  const running = j.console && j.console.running;
  if (j.prSettled && !running) return 'waiting';
  return 'progress';
}

const STAGE_WORDS = { triage: 'Triaging', claim: 'Claiming', worktree: 'Preparing worktree', implement: 'Implementing', review: 'Reviewing', submit: 'Submitting', babysit: 'Babysitting' };

// stateWord is a row's status in a few words, with a tone for its color:
// needs (blue), bad (red), ok (green) or plain.
export function stateWord(j) {
  const s = j.prSummary;
  if (j.needsYou === 'stopped') return { text: 'Stopped', tone: 'bad' };
  if (j.needsYou) return { text: needsLabel(j), tone: 'needs' };
  const outcome = j.outcome === 'merged' ? 'Merged' : j.outcome ? j.outcome[0].toUpperCase() + j.outcome.slice(1) : 'Done';
  if (j.status === 'done') return { text: outcome, tone: 'ok' };
  // The PR was merged or closed; only the done stage's cleanup is left.
  if (j.stage === 'done' && j.status === 'active') return { text: `${outcome} · cleanup pending`, tone: j.outcome === 'merged' ? 'ok' : '' };
  if (j.status === 'discarded') return { text: 'Discarded', tone: '' };
  if (j.status === 'abandoned') return { text: 'Abandoned', tone: '' };
  if (j.console && j.console.running) return { text: `${j.console.action} running`, tone: '' };
  if (j.status === 'waiting') return { text: 'Paused', tone: '' };
  if (j.stage === 'babysit') {
    if (s && s.checksRead && s.checksFailed > 0) return { text: 'CI failing', tone: 'bad' };
    if (s && s.mergeable === 'CONFLICTING') return { text: 'Merge conflicts', tone: 'bad' };
    if (s && s.reviewDecision === 'CHANGES_REQUESTED') return { text: 'Changes requested', tone: 'bad' };
    if (s && s.checksRead && s.checksPending > 0) return { text: 'Checks running', tone: '' };
    if (!j.prSettled) return { text: s && s.checksRead ? 'Checking again' : 'Pull request open', tone: '' };
    if (s.reviewDecision === 'APPROVED') return { text: 'Approved, awaiting merge', tone: '' };
    if (s.reviewDecision === 'REVIEW_REQUIRED') return { text: 'Review requested', tone: '' };
    return { text: 'Awaiting review', tone: '' };
  }
  const word = STAGE_WORDS[j.stage] || j.stage;
  if ((j.stage === 'implement' || j.stage === 'review') && j.reviewRounds) return { text: `${word} · round ${j.reviewRounds + 1}`, tone: '' };
  return { text: word, tone: '' };
}

// mark is a job's state as a shape: a ringed dot that needs you, a turning
// arc at work, a clock waiting on others, a check when done, an alert when
// stopped, a hollow ring when dropped.
export function mark(j) {
  const l = lane(j);
  let cls = 'work';
  if (j.needsYou === 'stopped') cls = 'stop i-alert';
  else if (l === 'needs') cls = 'needs';
  else if (l === 'waiting') cls = 'wait i-clock';
  else if (j.status === 'done' || (j.stage === 'done' && j.outcome === 'merged')) cls = 'done i-check';
  else if (l === 'done') cls = 'off';
  else if (j.status === 'waiting' && !(j.console && j.console.running)) cls = 'idle';
  return h('span', { class: `mark ${cls}`, 'aria-hidden': 'true' });
}

function firstLine(s) {
  return String(s || '').split('\n').map((x) => x.trim()).find(Boolean) || '';
}

// rowNote is a row's second line after the references: what a gate will
// post, why a job stopped, or the newest event.
export function rowNote(j) {
  const c = j.console;
  if (c && c.running) return { text: `${c.action} from the console, running since ${ago(c.startedAt)}` };
  // A console action's error is kept until the next one; once the job has
  // moved on (the CLI or watch ran it later), its newest event says more.
  const stale = c && j.latest && isTime(c.finishedAt) && new Date(j.latest.at) > new Date(c.finishedAt);
  if (c && c.error && !stale) return { text: `${c.action} failed: ${c.error}`, bad: true };
  if (j.needsYou === 'gate' && j.gate) {
    const g = j.gate;
    if (g.kind === 'pr-create' && g.title) return { text: `\u201c${g.title}\u201d` };
    if (g.kind !== 'stage' && g.body) return { text: `\u201c${firstLine(g.body)}\u201d` };
    return { text: (g.summary || '').replace(/:$/, '') };
  }
  if (j.needsYou) return { text: reasonText(j) || 'no reason recorded' };
  if (j.status === 'discarded' || j.status === 'abandoned') return { text: j.reason || (j.latest && j.latest.message) || '' };
  return { text: j.latest ? j.latest.message : '' };
}
