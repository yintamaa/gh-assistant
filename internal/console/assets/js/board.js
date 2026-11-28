// Board: one lane per repository, one column per stage.
import { h, clear } from './dom.js';
import * as api from './api.js';
import { COLUMN_LABELS, ago, statusChip, needsLabel, prMeta } from './fmt.js';

let showDone = true;

function card(j) {
  const needs = needsLabel(j);
  const cls = ['card'];
  if (j.needsYou === 'gate' || j.needsYou === 'prepare') cls.push('needs');
  if (j.status === 'blocked') cls.push('blocked');
  if (j.column === 'done') cls.push('terminal');
  const meta = prMeta(j);
  if (j.reviewRounds && j.stage === 'review') meta.push(h('span', null, `round ${j.reviewRounds}`));
  meta.push(h('span', { title: j.updatedAt }, ago(j.updatedAt)));
  return h('a', { class: cls.join(' '), href: `#/jobs/${encodeURIComponent(j.id)}`, 'aria-label': `${j.upstream} issue ${j.issue}: ${j.title || ''}` },
    h('div', { class: 'card-top' },
      h('span', { class: 'num' }, `#${j.issue}`),
      h('span', { class: 'stage-label' }, j.stage),
      statusChip(j)),
    h('div', { class: 'card-title' }, j.title || '(title not read yet)'),
    h('div', { class: 'card-meta' }, meta),
    needs ? h('div', { class: 'needs-label' }, needs) : null);
}

function draw(root, data) {
  const columns = data.columns;
  const jobs = data.jobs.filter((j) => showDone || j.column !== 'done');
  const repos = new Map();
  for (const j of jobs) {
    if (!repos.has(j.upstream)) repos.set(j.upstream, []);
    repos.get(j.upstream).push(j);
  }
  const lanes = [...repos.keys()].sort();
  const counts = Object.fromEntries(columns.map((c) => [c, jobs.filter((j) => j.column === c).length]));
  const active = data.jobs.filter((j) => j.column !== 'done').length;
  const toggle = h('input', { type: 'checkbox', checked: showDone, on: { change: (e) => { showDone = e.target.checked; draw(root, data); root.querySelector('.toggle input').focus(); } } });

  const summary = h('div', { class: 'board-summary' },
    h('span', null, h('b', null, String(active)), ' open jobs'),
    h('span', null, h('b', null, String(data.needsYou)), ' need you'),
    h('span', null, h('b', null, String(lanes.length)), lanes.length === 1 ? ' repository' : ' repositories'),
    h('div', { class: 'tools' }, h('label', { class: 'toggle' }, toggle, 'Show done and stopped')));

  let body;
  if (data.jobs.length === 0) {
    body = h('div', { class: 'panel' }, h('div', { class: 'empty' },
      h('strong', null, 'No jobs yet'),
      'Start one with gh assistant run owner/repo#123, or let gh assistant watch find candidates.'));
  } else {
    body = h('div', { class: 'board-wrap' }, h('div', { class: 'board', role: 'table', 'aria-label': 'Jobs by repository and stage' },
      h('div', { class: 'board-head', role: 'row' }, columns.map((c) =>
        h('div', { role: 'columnheader' }, COLUMN_LABELS[c] || c, h('b', null, counts[c] ? String(counts[c]) : '')))),
      lanes.map((repo) => {
        const list = repos.get(repo);
        return h('section', { class: 'lane', 'aria-label': repo },
          h('div', { class: 'lane-title' }, h('h3', null, repo), h('span', null, `${list.length} ${list.length === 1 ? 'job' : 'jobs'}`)),
          h('div', { class: 'lane-cells', role: 'row' }, columns.map((c) =>
            h('div', { class: 'cell', role: 'cell', 'aria-label': COLUMN_LABELS[c] }, list.filter((j) => j.column === c).map(card)))));
      })));
  }
  const errors = (data.errors || []).length ? h('div', { class: 'notice warn' }, 'Some job files could not be read:', h('ul', null, data.errors.map((e) => h('li', null, e)))) : null;
  clear(root, summary, errors, body);
}

export async function renderBoard(root, ctx) {
  ctx.setContext('Board', 'jobs by repository and stage');
  const data = ctx.overview || await api.get('/overview');
  draw(root, data);
  return (ov) => draw(root, ov);
}
