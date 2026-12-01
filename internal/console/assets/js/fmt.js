// Formatting shared by the views.
import { h } from './dom.js';
import { t, relative, date } from './i18n.js';

export const STAGES = ['triage', 'claim', 'worktree', 'implement', 'review', 'submit', 'babysit', 'done'];

const ZERO = '0001-01-01T00:00:00Z';

export function isTime(t) {
  return t && t !== ZERO && !String(t).startsWith('0001-');
}

export function ago(at, now = Date.now()) {
  if (!isTime(at)) return '';
  return relative((now - new Date(at).getTime()) / 1000);
}

export function stamp(at) {
  if (!isTime(at)) return '';
  return date(new Date(at), { dateStyle: 'medium', timeStyle: 'short' });
}

export function clock(at) {
  if (!isTime(at)) return '';
  const d = new Date(at);
  const pad = (n) => String(n).padStart(2, '0');
  const today = new Date();
  const sameDay = d.toDateString() === today.toDateString();
  return sameDay ? `${pad(d.getHours())}:${pad(d.getMinutes())}` : `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

export function timeEl(at) {
  return h('time', { datetime: isTime(at) ? at : undefined, title: stamp(at) }, ago(at));
}

export function bytes(n) {
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`;
  return `${(n / 1024 / 1024).toFixed(1)} MB`;
}

// statusChip shows a job's state in words, never colour alone.
export function statusChip(j) {
  if (j.status === 'done') return h('span', { class: 'chip ok' }, j.outcome === 'merged' ? t('status.merged') : t('status.done'));
  if (j.status === 'discarded') return h('span', { class: 'chip' }, t('status.discarded'));
  if (j.status === 'abandoned') return h('span', { class: 'chip' }, t('status.abandoned'));
  if (j.status === 'blocked') return h('span', { class: 'chip block' }, t('status.stopped'));
  if (j.status === 'waiting') return h('span', { class: 'chip needs' }, t('status.waiting'));
  if (j.console && j.console.running) return h('span', { class: 'chip work' }, t('status.running'));
  return h('span', { class: 'chip work' }, t('status.active'));
}

export function icon(name, cls) {
  return h('i', { class: `i i-${name}${cls ? ' ' + cls : ''}`, 'aria-hidden': 'true' });
}

function gateWord(kind) {
  const words = { 'issue-comment': t('gate.approveClaim'), 'pr-create': t('gate.approvePR'), 'pr-comment': t('gate.approveReply'), stage: t('gate.approveStage') };
  return words[kind] || t('gate.approve');
}

export function needsLabel(j) {
  if (j.needsYou === 'gate' && j.gate) return gateWord(j.gate.kind);
  if (j.needsYou === 'prepare') return t('needs.prepare');
  if (j.needsYou === 'stopped') return t('needs.stopped');
  return '';
}

// stageName is a pipeline stage's short name: Triage, Claim … (分诊、认领…).
export function stageName(s) {
  const names = { triage: t('stage.triage'), claim: t('stage.claim'), worktree: t('stage.worktree'), implement: t('stage.implement'), review: t('stage.review'),
    submit: t('stage.submit'), babysit: t('stage.babysit'), done: t('stage.done'), other: t('stage.other') };
  return names[s] || s;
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
  const bar = h('div', { class: `track ${trackClass(j)}`, role: 'img', 'aria-label': t('track.aria', { stage: stageName(j.stage), stages: STAGES.map(stageName).join(', ') }) },
    STAGES.map((s, i) => h('i', { class: done || i < cur ? 'done' : i === cur ? 'cur' : '' })));
  if (!labels) return bar;
  return h('div', null, bar, h('div', { class: 'track-labels', 'aria-hidden': 'true' },
    STAGES.map((s, i) => h('span', { class: i === cur ? 'cur' : '' }, stageName(s).toLowerCase()))));
}

export function prMeta(j) {
  const out = [];
  if (j.pr) out.push(h('span', null, t('pr.ref', { pr: String(j.pr) })));
  const s = j.prSummary;
  if (s && s.checksRead) {
    const total = s.checksPassed + s.checksFailed + s.checksPending;
    if (s.checksFailed > 0) out.push(h('span', { class: 'bad' }, t('pr.failing', { n: s.checksFailed })));
    else if (s.checksPending > 0) out.push(h('span', null, t('pr.checks', { passed: s.checksPassed, total })));
    else if (total > 0) out.push(h('span', { class: 'good' }, t('pr.checks', { passed: s.checksPassed, total })));
  }
  if (s && s.reviewDecision) {
    out.push(h('span', { class: s.reviewDecision === 'CHANGES_REQUESTED' ? 'bad' : s.reviewDecision === 'APPROVED' ? 'good' : '' }, reviewWord(s.reviewDecision)));
  }
  if (s && s.mergeable === 'CONFLICTING') out.push(h('span', { class: 'bad' }, t('pr.conflicts')));
  return out;
}

// reviewWord is a pull request's review decision in words.
export function reviewWord(d) {
  const words = { APPROVED: t('pr.approved'), CHANGES_REQUESTED: t('pr.changesRequested'), REVIEW_REQUIRED: t('pr.reviewRequired') };
  return words[d] || String(d || '').toLowerCase().replace(/_/g, ' ');
}

export function ref(j) {
  return `${j.repo}#${j.issue}`;
}

// reasonText is a job's reason in console words: a gate waits for approval
// here, not for a re-run with --yes.
export function reasonText(j) {
  if (j.needsYou === 'gate' && j.gate) {
    const stage = stageName(j.gate.stage);
    return j.gate.kind === 'stage' ? t('reason.gateRun', { stage }) : t('reason.gatePost', { stage });
  }
  return j.reason || '';
}

// receiptText shortens a GitHub URL receipt to the part after the repository.
export function receiptText(r, upstream) {
  const prefix = `https://github.com/${upstream}/`;
  return r && r.startsWith(prefix) ? r.slice(prefix.length) : r || '';
}

// The Board's sections, in order. Needs you also holds the jobs stopped for
// a person; they are drawn as cards of their own.
export function lanes() {
  return [
    { id: 'needs', label: t('lane.needs'), empty: t('lane.needsEmpty'), dot: 'needs' },
    { id: 'progress', label: t('lane.progress'), empty: t('lane.progressEmpty'), dot: 'work' },
    { id: 'waiting', label: t('lane.waiting'), empty: t('lane.waitingEmpty'), dot: 'wait' },
    { id: 'done', label: t('lane.done'), empty: t('lane.doneEmpty'), dot: 'done' },
  ];
}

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

function stageWord(s) {
  const words = { triage: t('doing.triage'), claim: t('doing.claim'), worktree: t('doing.worktree'), implement: t('doing.implement'), review: t('doing.review'),
    submit: t('doing.submit'), babysit: t('doing.babysit') };
  return words[s] || s;
}

// outcomeWord is how a finished job ended.
export function outcomeWord(o) {
  const words = { merged: t('outcome.merged'), 'closed without merge': t('outcome.closed'), done: t('status.done') };
  if (!o) return t('status.done');
  return words[o] || o[0].toUpperCase() + o.slice(1);
}

// stateWord is a row's status in a few words, with a tone for its color:
// needs (blue), bad (red), ok (green) or plain.
export function stateWord(j) {
  const s = j.prSummary;
  if (j.needsYou === 'stopped') return { text: t('status.stopped'), tone: 'bad' };
  if (j.needsYou) return { text: needsLabel(j), tone: 'needs' };
  const outcome = outcomeWord(j.outcome);
  if (j.status === 'done') return { text: outcome, tone: 'ok' };
  // The PR was merged or closed; only the done stage's cleanup is left.
  if (j.stage === 'done' && j.status === 'active') return { text: t('state.cleanupPending', { outcome }), tone: j.outcome === 'merged' ? 'ok' : '' };
  if (j.status === 'discarded') return { text: t('status.discarded'), tone: '' };
  if (j.status === 'abandoned') return { text: t('status.abandoned'), tone: '' };
  if (j.console && j.console.running) return { text: t('state.actionRunning', { action: actionWord(j.console.action) }), tone: '' };
  if (j.status === 'waiting') return { text: t('state.paused'), tone: '' };
  if (j.stage === 'babysit') {
    if (s && s.checksRead && s.checksFailed > 0) return { text: t('state.ciFailing'), tone: 'bad' };
    if (s && s.mergeable === 'CONFLICTING') return { text: t('state.conflicts'), tone: 'bad' };
    if (s && s.reviewDecision === 'CHANGES_REQUESTED') return { text: t('state.changesRequested'), tone: 'bad' };
    if (s && s.checksRead && s.checksPending > 0) return { text: t('state.checksRunning'), tone: '' };
    if (!j.prSettled) return { text: s && s.checksRead ? t('state.checkingAgain') : t('state.prOpen'), tone: '' };
    if (s.reviewDecision === 'APPROVED') return { text: t('state.approvedAwaitingMerge'), tone: '' };
    if (s.reviewDecision === 'REVIEW_REQUIRED') return { text: t('state.reviewRequested'), tone: '' };
    return { text: t('state.awaitingReview'), tone: '' };
  }
  const word = stageWord(j.stage);
  if ((j.stage === 'implement' || j.stage === 'review') && j.reviewRounds) return { text: t('state.round', { word, round: j.reviewRounds + 1 }), tone: '' };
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
  if (c && c.running) return { text: t('note.running', { action: actionWord(c.action), since: ago(c.startedAt) }) };
  // A console action's error is kept until the next one; once the job has
  // moved on (the CLI or watch ran it later), its newest event says more.
  const stale = c && j.latest && isTime(c.finishedAt) && new Date(j.latest.at) > new Date(c.finishedAt);
  if (c && c.error && !stale) return { text: t('note.failed', { action: actionWord(c.action), error: c.error }), bad: true };
  if (j.needsYou === 'gate' && j.gate) {
    const g = j.gate;
    if (g.kind === 'pr-create' && g.title) return { text: `\u201c${g.title}\u201d` };
    if (g.kind !== 'stage' && g.body) return { text: `\u201c${firstLine(g.body)}\u201d` };
    return { text: (g.summary || '').replace(/:$/, '') };
  }
  if (j.needsYou) return { text: reasonText(j) || t('note.noReason') };
  if (j.status === 'discarded' || j.status === 'abandoned') return { text: j.reason || (j.latest && j.latest.message) || '' };
  return { text: j.latest ? j.latest.message : '' };
}

// actionWord is a console action's name: resume, approve, abandon.
export function actionWord(a) {
  const [verb, stage] = String(a || '').split(' ');
  if (verb === 'approve' && stage) return t('action.approveStage', { stage: stageName(stage) });
  const words = { resume: t('action.resume'), approve: t('action.approve'), abandon: t('action.abandon') };
  return words[a] || a;
}

// riskWord names a risk level (P0 high, P1 low, P2 none).
export function riskWord(level) {
  return { P0: t('risk.P0'), P1: t('risk.P1'), P2: t('risk.P2') }[level] || level || '';
}

// riskChip is a job's risk level as a small chip; nothing before triage.
export function riskChip(level) {
  if (!level) return null;
  return h('span', { class: `chip risk-${level}`, title: riskWord(level) }, level);
}
