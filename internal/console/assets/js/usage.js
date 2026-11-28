// Usage: tokens of every Claude Code and Codex session on this machine,
// gh-assistant's own calls among them, and its budgets. Magnitude over
// time uses one hue (the accent) in quantile steps; the four token kinds
// have their own colours, and every value is also written out.
import { h, clear } from './dom.js';
import * as api from './api.js';
import { ago, stamp } from './fmt.js';

export const KINDS = [
  { id: 'input', label: 'Input' },
  { id: 'output', label: 'Output' },
  { id: 'cacheWrite', label: 'Cache write' },
  { id: 'cacheRead', label: 'Cache read' },
];
const RANGES = [7, 30, 90];
const WEEKDAYS = ['Mon', '', 'Wed', '', 'Fri', '', 'Sun'];
const DAY_NAMES = ['Sun', 'Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat'];
const MONTHS = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'];

const ui = { days: 30, selected: '' };

// short formats a token count: 950, 12.3K, 4.5M, 1.2B.
export function short(n) {
  n = Number(n) || 0;
  const fmt = (v, unit) => `${(Math.round(v * 10) / 10).toString()}${unit}`;
  if (n < 1000) return String(n);
  if (n < 1e6) return fmt(n / 1e3, 'K');
  if (n < 1e9) return fmt(n / 1e6, 'M');
  return fmt(n / 1e9, 'B');
}

export function total(u) {
  return u ? (u.input || 0) + (u.output || 0) + (u.cacheWrite || 0) + (u.cacheRead || 0) : 0;
}

function full(n) {
  return `${(Number(n) || 0).toLocaleString('en-US')} tokens`;
}

function parseDay(day) {
  const [y, m, d] = day.split('-').map(Number);
  return new Date(y, m - 1, d);
}

function dayLabel(day) {
  const d = parseDay(day);
  return `${DAY_NAMES[d.getDay()]} ${d.getDate()} ${MONTHS[d.getMonth()]}`;
}

function panel(title, meta, ...body) {
  return h('section', { class: 'panel' }, h('header', null, h('h2', null, title), meta ? h('span', { class: 'meta' }, meta) : null), ...body);
}

// stacked is a bar of the four kinds with a legend that writes every value.
export function stacked(u) {
  const sum = total(u);
  const bar = h('div', { class: 'u-stack', role: 'img', 'aria-label': KINDS.map((k) => `${k.label} ${short(u[k.id] || 0)}`).join(', ') },
    sum ? KINDS.map((k) => (u[k.id] ? h('span', { class: `u-seg k-${k.id}`, style: { 'flex-grow': u[k.id] } }) : null)) : null);
  const legend = h('div', { class: 'u-legend' }, KINDS.map((k) => h('div', { class: 'u-lrow' },
    h('span', { class: 'u-lname' }, h('span', { class: `u-key k-${k.id}` }), k.label),
    h('span', { class: 'u-lval', title: full(u[k.id] || 0) }, short(u[k.id] || 0)),
    h('span', { class: 'u-lpct' }, sum ? `${Math.round((100 * (u[k.id] || 0)) / sum)}%` : '–'))));
  return [bar, legend];
}

function stat(label, value, sub) {
  return h('div', { class: 'u-stat' }, h('span', { class: 'u-stat-label' }, label), h('span', { class: 'u-stat-value', title: full(value) }, short(value)), sub ? h('span', { class: 'u-stat-sub' }, sub) : null);
}

function rangeControl(redraw) {
  return h('div', { class: 'fchips', role: 'group', 'aria-label': 'Period' }, RANGES.map((n) => h('button', {
    class: 'fchip', type: 'button', 'aria-pressed': ui.days === n ? 'true' : 'false',
    on: { click: () => { if (ui.days !== n) { ui.days = n; redraw(true); } } },
  }, `${n} days`)));
}

function summary(rep, redraw) {
  const t = rep.totals;
  const windowUsage = { input: 0, output: 0, cacheWrite: 0, cacheRead: 0 };
  for (const g of rep.providers) for (const k of KINDS) windowUsage[k.id] += g.usage[k.id] || 0;
  return h('section', { class: 'panel u-summary' },
    h('header', null, h('h2', null, 'All agents on this machine'), h('div', { class: 'tools' }, rangeControl(redraw))),
    h('div', { class: 'body' },
      h('div', { class: 'u-stats' },
        stat('Today', total(t.today)),
        stat('Last 7 days', total(t.week)),
        stat('Last 30 days', total(t.month))),
      h('div', { class: 'u-kinds' }, h('div', { class: 'u-kinds-head' }, `By token kind, last ${rep.days} days`), stacked(windowUsage))));
}

function meter(used, limit, state) {
  const pct = limit > 0 ? Math.min(100, (100 * used) / limit) : 0;
  return h('div', { class: `u-meter ${state || ''}`, role: 'meter', 'aria-valuemin': '0', 'aria-valuemax': String(limit || 0), 'aria-valuenow': String(used) },
    h('span', { style: { width: `${pct}%` } }));
}

const STATE_WORDS = { ok: 'within budget', near: 'near the limit', over: 'limit reached', unknown: 'usage unknown' };

function budget(rep) {
  const b = rep.budget;
  const rows = [];
  const limitText = (n) => (n > 0 ? short(n) : 'unlimited');
  rows.push(h('div', { class: 'u-brow' },
    h('div', { class: 'u-bline' }, h('span', null, 'Today, all repositories'), h('span', { class: `u-bval ${b.perDayTokens > 0 ? (b.today >= b.perDayTokens ? 'over' : b.today * 5 >= b.perDayTokens * 4 ? 'near' : '') : ''}` }, `${short(b.today)} of ${limitText(b.perDayTokens)}`)),
    b.perDayTokens > 0 ? meter(b.today, b.perDayTokens, b.today >= b.perDayTokens ? 'over' : b.today * 5 >= b.perDayTokens * 4 ? 'near' : '') : null));
  for (const r of b.repos) {
    rows.push(h('div', { class: 'u-brow' },
      h('div', { class: 'u-bline' }, h('span', { class: 'mono u-bname', title: r.repo }, r.repo), h('span', { class: `u-bval ${r.state === 'ok' ? '' : r.state}` }, `${short(r.used)} of ${limitText(r.limit)}`)),
      r.limit > 0 ? meter(r.used, r.limit, r.state === 'ok' ? '' : r.state) : null));
  }
  if (!b.repos.length) rows.push(h('div', { class: 'hint' }, 'No gh-assistant agent calls today.'));
  let note = null;
  if (b.state === 'near') note = h('div', { class: 'notice warn' }, 'Close to a daily limit. When it is reached, jobs stop before their next agent call and watch starts no agent work until local midnight.');
  if (b.state === 'unknown') note = h('div', { class: 'notice warn' }, 'Some job files could not be read, so today\'s usage is unknown. Day budgets pause agent work until they are fixed or removed.');
  if (b.state === 'over') note = h('div', { class: 'notice warn' }, 'A daily limit is reached. Watch starts no agent work until local midnight; scans and claim renewals go on. Raise the limit in budget to continue today.');
  return h('section', { class: `panel u-budget ${b.state}` },
    h('header', null, h('h2', null, 'gh-assistant budget'), h('span', { class: `meta u-bstate ${b.state}` }, STATE_WORDS[b.state] || '')),
    h('div', { class: 'body' },
      note,
      h('div', { class: 'u-brows' }, rows),
      h('dl', { class: 'kv u-bkv' },
        h('dt', null, 'Per job'), h('dd', null, limitText(b.perJobTokens)),
        h('dt', null, 'Per repository a day'), h('dd', null, limitText(b.perRepoDayTokens)),
        h('dt', null, 'Claude max turns'), h('dd', null, b.claudeMaxTurns > 0 ? String(b.claudeMaxTurns) : 'CLI default')),
      h('p', { class: 'hint' }, b.countCacheReads
        ? 'Budgets count only the agent calls gh-assistant makes, all four token kinds. Your own Claude Code and Codex sessions are shown on this page but never count against them.'
        : 'Budgets count only the agent calls gh-assistant makes: input, output and cache write. Cache reads are shown but not counted unless budget.countCacheReads is set. Your own Claude Code and Codex sessions never count.')));
}

// steps ranks each day with usage among the days with usage: ceil(4 × rank
// / count), where rank counts every equal or smaller day; no usage is 0.
export function steps(totals) {
  const used = totals.filter((n) => n > 0).sort((a, b) => a - b);
  return totals.map((n) => {
    if (n <= 0) return 0;
    let rank = 0;
    while (rank < used.length && used[rank] <= n) rank++;
    return Math.max(1, Math.ceil((4 * rank) / used.length));
  });
}

function calendar(rep, redraw) {
  const days = rep.calendar;
  const lvl = steps(days.map((d) => d.total));
  const byDay = Object.fromEntries(days.map((d, i) => [d.day, { d, step: lvl[i] }]));
  if (!ui.selected || !byDay[ui.selected]) ui.selected = rep.today;
  const first = parseDay(days[0].day);
  const lead = (first.getDay() + 6) % 7; // Monday-first
  const cells = [];
  for (let i = 0; i < lead; i++) cells.push(null);
  for (const d of days) cells.push(d.day);
  const weeks = [];
  for (let i = 0; i < cells.length; i += 7) weeks.push(cells.slice(i, i + 7));
  // A month is named over the week its first day falls in; the first
  // column is named only when the next label is far enough away to fit.
  const months = weeks.map((w) => {
    const day = w.find((x) => x && parseDay(x).getDate() === 1);
    return day ? MONTHS[parseDay(day).getMonth()] : '';
  });
  if (!months[0] && !months.slice(1, 3).some(Boolean)) months[0] = MONTHS[parseDay(days[0].day).getMonth()];
  const sel = byDay[ui.selected];
  const selD = sel.d;
  // The selected day, written out: its total, the four kinds and the part
  // gh-assistant's own calls used.
  const detail = h('div', { class: 'u-cal-detail', 'aria-live': 'polite' },
    h('div', { class: 'u-stat-label' }, ui.selected === rep.today ? `Today, ${dayLabel(ui.selected)}` : dayLabel(ui.selected)),
    h('div', { class: 'u-stat-value', title: full(selD.total) }, short(selD.total)),
    selD.total ? stacked(selD.usage) : h('div', { class: 'hint' }, 'No agent usage on this day.'),
    h('div', { class: 'hint u-cal-own' }, selD.own ? `gh-assistant's own calls: ${short(selD.own)}` : 'No gh-assistant calls on this day.'));
  const grid = h('div', { class: 'u-cal-grid' },
    weeks.map((w, wi) => h('div', { class: 'u-cal-week' },
      h('span', { class: 'u-cal-month', 'aria-hidden': 'true' }, months[wi]),
      Array.from({ length: 7 }, (_, r) => {
        const day = w[r];
        if (!day) return h('span', { class: 'u-cell blank' });
        const { d, step } = byDay[day];
        return h('button', {
          class: `u-cell s${step}${day === rep.today ? ' today' : ''}`, type: 'button',
          'aria-pressed': day === ui.selected ? 'true' : 'false',
          'aria-label': `${dayLabel(day)}: ${full(d.total)}`, title: `${dayLabel(day)} · ${short(d.total)}`,
          on: { click: () => { ui.selected = day; redraw(false); } },
        });
      }))));
  return panel('Daily tokens', 'last 12 weeks, all agents',
    h('div', { class: 'body u-cal-body' },
      h('div', { class: 'u-cal-side' },
        h('div', { class: 'u-cal' },
          h('div', { class: 'u-cal-days', 'aria-hidden': 'true' }, h('span', { class: 'u-cal-month' }), WEEKDAYS.map((w) => h('span', null, w))),
          h('div', { class: 'u-cal-scroll' }, grid)),
        h('div', { class: 'u-cal-legend', 'aria-hidden': 'true' }, h('span', null, 'Less'), [0, 1, 2, 3, 4].map((s) => h('span', { class: `u-cell s${s}` })), h('span', null, 'More'))),
      detail));
}

function meterRows(groups, name) {
  if (!groups.length) return h('div', { class: 'empty small' }, 'No usage in this period.');
  const top = groups[0].total || 1;
  return h('div', { class: 'u-rows' }, groups.map((g) => h('div', { class: 'u-row' },
    h('span', { class: 'u-row-name', title: name(g) }, name(g)),
    h('span', { class: 'u-bar' }, h('span', { style: { width: `${Math.max(1, (100 * g.total) / top)}%` } })),
    h('span', { class: 'u-row-val', title: full(g.total) }, short(g.total)))));
}

const PROVIDER_NAMES = { claude: 'Claude Code', codex: 'Codex' };

function kindCells(u) {
  return KINDS.map((k) => h('td', { class: 'num u-kind', title: full(u[k.id] || 0) }, short(u[k.id] || 0)));
}

function projects(rep) {
  if (!rep.projects.length) return panel('By project', '', h('div', { class: 'empty small' }, 'No usage in this period.'));
  return panel('By project', 'working directory of each session', h('div', { class: 'table-wrap' }, h('table', { class: 'data u-table' },
    h('thead', null, h('tr', null, h('th', null, 'Project'), KINDS.map((k) => h('th', { class: 'num u-kind' }, k.label)), h('th', { class: 'num' }, 'Total'))),
    h('tbody', null, rep.projects.slice(0, 25).map((g) => h('tr', null,
      h('td', { class: 'mono u-name', title: g.name }, g.name), kindCells(g.usage), h('td', { class: 'num strong', title: full(g.total) }, short(g.total))))))),
  rep.projects.length > 25 ? h('div', { class: 'body hint' }, `${rep.projects.length - 25} smaller projects not shown.`) : null);
}

function jobs(rep) {
  const b = rep.budget;
  if (!rep.jobs.length) {
    return panel('By gh-assistant job', '', h('div', { class: 'empty small' }, h('strong', null, 'No job used tokens in this period'), 'Each agent call a job makes records its usage in the job file.'));
  }
  return panel('By gh-assistant job', 'own calls, plus other sessions in the job worktree', h('div', { class: 'table-wrap' }, h('table', { class: 'data u-table' },
    h('thead', null, h('tr', null, h('th', null, 'Job'), h('th', { class: 'num' }, 'Calls'), h('th', { class: 'num' }, 'Own'), h('th', { class: 'num' }, 'In worktree'), h('th', null, 'Job budget'))),
    h('tbody', null, rep.jobs.map((j) => {
      const state = b.perJobTokens > 0 ? (j.allTime >= b.perJobTokens ? 'over' : j.allTime * 5 >= b.perJobTokens * 4 ? 'near' : '') : '';
      return h('tr', null,
        h('td', { class: 'u-name' }, h('a', { href: `#/jobs/${encodeURIComponent(j.id)}` }, j.upstream ? `${j.upstream}#${j.issue}` : j.id), j.title ? h('div', { class: 'faint small u-title', title: j.title }, j.title) : null),
        h('td', { class: 'num' }, String(j.calls)),
        h('td', { class: 'num', title: full(total(j.own)) }, short(total(j.own))),
        h('td', { class: 'num', title: full(total(j.logged)) }, total(j.logged) ? short(total(j.logged)) : '–'),
        h('td', { class: 'u-jbudget' }, b.perJobTokens > 0 ? [meter(j.allTime, b.perJobTokens, state), h('span', { class: `small ${state ? 'u-bval ' + state : 'faint'}` }, `${short(j.allTime)} of ${short(b.perJobTokens)}`)] : h('span', { class: 'faint small' }, 'unlimited')));
    })))));
}

function sources(rep) {
  const parts = rep.sources.map((s) => `${PROVIDER_NAMES[s.provider] || s.provider}: ${s.dir}${s.found ? '' : ' (not found)'}`);
  return h('p', { class: 'hint u-foot' }, `Read-only from ${parts.join(' · ')}. Indexed ${ago(rep.indexedAt) || 'just now'}`,
    h('span', { title: stamp(rep.indexedAt) }, ''), '. Only counts, models, days and project names are kept; no prompt or response text.');
}

function draw(root, ctx, rep, redraw) {
  ctx.setContext('Usage', `${short(total(rep.totals.today))} tokens today`);
  const empty = !rep.calendar.some((d) => d.total > 0) && !rep.providers.length && !rep.jobs.length;
  const parts = [h('div', { class: 'u-top' }, summary(rep, redraw), budget(rep))];
  if ((rep.stats.errors || []).length) parts.push(h('div', { class: 'notice warn' }, 'Some logs could not be read:', h('ul', null, rep.stats.errors.map((e) => h('li', null, e)))));
  if (empty) {
    parts.push(h('div', { class: 'panel empty' }, h('strong', null, 'No agent usage found'), 'Claude Code and Codex write session logs on this machine as you use them; this page reads them, and gh-assistant\'s own calls, without changing anything.'));
  } else {
    parts.push(calendar(rep, redraw),
      h('div', { class: 'two' },
        panel('By agent', `last ${rep.days} days`, h('div', { class: 'body' }, meterRows(rep.providers, (g) => g.name))),
        panel('By model', `last ${rep.days} days`, h('div', { class: 'body' }, meterRows(rep.models.slice(0, 10), (g) => `${g.name} · ${PROVIDER_NAMES[g.provider] || g.provider}`)))),
      projects(rep), jobs(rep));
  }
  parts.push(sources(rep));
  clear(root, h('div', { class: 'stack usage' }, parts));
}

export async function renderUsage(root, ctx) {
  let rep = await api.get(`/usage?days=${ui.days}`);
  let seq = 0;
  const redraw = async (fetch) => {
    if (fetch) {
      const mine = ++seq;
      const next = await api.get(`/usage?days=${ui.days}`);
      if (mine !== seq) return;
      rep = next;
    }
    draw(root, ctx, rep, redraw);
  };
  draw(root, ctx, rep, redraw);
  return async () => redraw(true);
}
