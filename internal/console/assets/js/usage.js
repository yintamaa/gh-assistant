// Usage: tokens of every Claude Code and Codex session on this machine,
// gh-assistant's own calls among them, and its budgets. The scope control
// narrows every section to gh-assistant's own calls. Magnitude over time
// uses one hue (the accent) in quantile steps; the four token kinds have
// their own colours, and every value is also written out.
import { h, clear } from './dom.js';
import * as api from './api.js';
import { ago, stamp } from './fmt.js';
import { t, compact, date } from './i18n.js';

export function kinds() {
  return [
    { id: 'input', label: t('kind.input') },
    { id: 'output', label: t('kind.output') },
    { id: 'cacheWrite', label: t('kind.cacheWrite') },
    { id: 'cacheRead', label: t('kind.cacheRead') },
  ];
}
const KIND_IDS = ['input', 'output', 'cacheWrite', 'cacheRead'];
const RANGES = [7, 30, 90];
const SCOPES = ['all', 'own'];
const SCOPE_KEY = 'gha-console-usage-scope';

function savedScope() {
  try {
    const s = localStorage.getItem(SCOPE_KEY);
    return SCOPES.includes(s) ? s : 'all';
  } catch (_) {
    return 'all';
  }
}

const ui = { days: 30, scope: savedScope(), selected: '', error: '' };

// short formats a token count in the console's language: 950, 12.3K,
// 4.5M (950、1.2万、450万).
export function short(n) {
  return compact(n);
}

export function total(u) {
  return u ? (u.input || 0) + (u.output || 0) + (u.cacheWrite || 0) + (u.cacheRead || 0) : 0;
}

function full(n) {
  return t('usage.tokens', { n: Number(n) || 0 });
}

function parseDay(day) {
  const [y, m, d] = day.split('-').map(Number);
  return new Date(y, m - 1, d);
}

function dayLabel(day) {
  return date(parseDay(day), { weekday: 'short', day: 'numeric', month: 'short' });
}

function monthName(d) {
  return date(d, { month: 'short' });
}

// weekdayRows names Monday, Wednesday, Friday and Sunday beside the grid.
function weekdayRows() {
  // 1 January 2024 was a Monday.
  return [0, 1, 2, 3, 4, 5, 6].map((i) => (i % 2 ? '' : date(new Date(2024, 0, 1 + i), { weekday: 'short' })));
}

function panel(title, meta, ...body) {
  return h('section', { class: 'panel' }, h('header', null, h('h2', null, title), meta ? h('span', { class: 'meta' }, meta) : null), ...body);
}

// stacked is a bar of the four kinds with a legend that writes every value.
export function stacked(u) {
  const sum = total(u);
  const ks = kinds();
  const bar = h('div', { class: 'u-stack', role: 'img', 'aria-label': ks.map((k) => `${k.label} ${short(u[k.id] || 0)}`).join(', ') },
    sum ? ks.map((k) => (u[k.id] ? h('span', { class: `u-seg k-${k.id}`, style: { 'flex-grow': u[k.id] } }) : null)) : null);
  const legend = h('div', { class: 'u-legend' }, ks.map((k) => h('div', { class: 'u-lrow' },
    h('span', { class: 'u-lname' }, h('span', { class: `u-key k-${k.id}` }), k.label),
    h('span', { class: 'u-lval', title: full(u[k.id] || 0) }, short(u[k.id] || 0)),
    h('span', { class: 'u-lpct' }, sum ? `${Math.round((100 * (u[k.id] || 0)) / sum)}%` : '–'))));
  return [bar, legend];
}

function stat(label, value, sub) {
  return h('div', { class: 'u-stat' }, h('span', { class: 'u-stat-label' }, label), h('span', { class: 'u-stat-value', title: full(value) }, short(value)), sub ? h('span', { class: 'u-stat-sub' }, sub) : null);
}

function segmented(label, options, isOn, pick) {
  return h('div', { class: 'fchips', role: 'group', 'aria-label': label }, options.map(([value, text]) => h('button', {
    class: 'fchip', type: 'button', 'aria-pressed': isOn(value) ? 'true' : 'false',
    on: { click: () => { if (!isOn(value)) pick(value); } },
  }, text)));
}

// toolbar holds the scope (every agent, or gh-assistant only) and the
// period; both fetch the report again, and the choice is kept only once
// that report has arrived.
function toolbar(redraw) {
  const scope = segmented(t('usage.scopeAria'), [['all', t('usage.scopeAll')], ['own', t('usage.scopeOwn')]], (v) => ui.scope === v, (v) => redraw(true, { scope: v }));
  const range = segmented(t('usage.periodAria'), RANGES.map((n) => [n, t('usage.days', { n })]), (v) => ui.days === v, (v) => redraw(true, { days: v }));
  return h('div', { class: 'filters u-toolbar' }, scope, h('div', { class: 'ftools' }, range));
}

function own(rep) {
  return rep.scope === 'own';
}

function summary(rep) {
  const tot = rep.totals;
  const windowUsage = { input: 0, output: 0, cacheWrite: 0, cacheRead: 0 };
  for (const g of rep.providers) for (const k of KIND_IDS) windowUsage[k] += g.usage[k] || 0;
  return h('section', { class: 'panel u-summary' },
    h('header', null, h('h2', null, own(rep) ? t('usage.summaryOwn') : t('usage.scopeAll'))),
    h('div', { class: 'body' },
      h('div', { class: 'u-stats' },
        stat(t('usage.today'), total(tot.today)),
        stat(t('usage.last7'), total(tot.week)),
        stat(t('usage.last30'), total(tot.month))),
      h('div', { class: 'u-kinds' }, h('div', { class: 'u-kinds-head' }, t('usage.byKind', { n: rep.days })), stacked(windowUsage))));
}

function meter(used, limit, state) {
  const pct = limit > 0 ? Math.min(100, (100 * used) / limit) : 0;
  return h('div', { class: `u-meter ${state || ''}`, role: 'meter', 'aria-valuemin': '0', 'aria-valuemax': String(limit || 0), 'aria-valuenow': String(used) },
    h('span', { style: { width: `${pct}%` } }));
}

function stateWord(s) {
  const words = { ok: t('budget.ok'), near: t('budget.near'), over: t('budget.over'), unknown: t('budget.unknown') };
  return words[s] || '';
}

function budget(rep) {
  const b = rep.budget;
  const rows = [];
  const limitText = (n) => (n > 0 ? short(n) : t('budget.unlimited'));
  const of = (used, limit) => t('budget.of', { used: short(used), limit: limitText(limit) });
  const dayState = b.perDayTokens > 0 ? (b.today >= b.perDayTokens ? 'over' : b.today * 5 >= b.perDayTokens * 4 ? 'near' : '') : '';
  rows.push(h('div', { class: 'u-brow' },
    h('div', { class: 'u-bline' }, h('span', null, t('budget.todayAll')), h('span', { class: `u-bval ${dayState}` }, of(b.today, b.perDayTokens))),
    b.perDayTokens > 0 ? meter(b.today, b.perDayTokens, dayState) : null));
  for (const r of b.repos) {
    rows.push(h('div', { class: 'u-brow' },
      h('div', { class: 'u-bline' }, h('span', { class: 'mono u-bname', title: r.repo }, r.repo), h('span', { class: `u-bval ${r.state === 'ok' ? '' : r.state}` }, of(r.used, r.limit))),
      r.limit > 0 ? meter(r.used, r.limit, r.state === 'ok' ? '' : r.state) : null));
  }
  if (!b.repos.length) rows.push(h('div', { class: 'hint' }, t('budget.noCallsToday')));
  let note = null;
  if (b.state === 'near') note = h('div', { class: 'notice warn' }, t('budget.nearNote'));
  if (b.state === 'unknown') note = h('div', { class: 'notice warn' }, t('budget.unknownNote'));
  if (b.state === 'over') note = h('div', { class: 'notice warn' }, t('budget.overNote'));
  return h('section', { class: `panel u-budget ${b.state}` },
    h('header', null, h('h2', null, t('budget.title')), h('span', { class: `meta u-bstate ${b.state}` }, stateWord(b.state))),
    h('div', { class: 'body' },
      note,
      h('div', { class: 'u-brows' }, rows),
      h('dl', { class: 'kv u-bkv' },
        h('dt', null, t('budget.perJob')), h('dd', null, limitText(b.perJobTokens)),
        h('dt', null, t('budget.perRepoDay')), h('dd', null, limitText(b.perRepoDayTokens)),
        h('dt', null, t('budget.maxTurns')), h('dd', null, b.claudeMaxTurns > 0 ? String(b.claudeMaxTurns) : t('budget.cliDefault'))),
      h('p', { class: 'hint' }, b.countCacheReads ? t('budget.countsAll') : t('budget.countsNoCache'))));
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
    return day ? monthName(parseDay(day)) : '';
  });
  if (!months[0] && !months.slice(1, 3).some(Boolean)) months[0] = monthName(parseDay(days[0].day));
  const sel = byDay[ui.selected];
  const selD = sel.d;
  // The selected day, written out: its total, the four kinds and, for
  // every agent, the part gh-assistant's own calls used.
  const detail = h('div', { class: 'u-cal-detail', 'aria-live': 'polite' },
    h('div', { class: 'u-stat-label' }, ui.selected === rep.today ? t('usage.todayDay', { day: dayLabel(ui.selected) }) : dayLabel(ui.selected)),
    h('div', { class: 'u-stat-value', title: full(selD.total) }, short(selD.total)),
    selD.total ? stacked(selD.usage) : h('div', { class: 'hint' }, own(rep) ? t('usage.noOwnDay') : t('usage.noDay')),
    own(rep) ? null : h('div', { class: 'hint u-cal-own' }, selD.own ? t('usage.ownDay', { n: short(selD.own) }) : t('usage.noOwnDay')));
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
  return panel(t('usage.daily'), own(rep) ? t('usage.dailyMetaOwn') : t('usage.dailyMeta'),
    h('div', { class: 'body u-cal-body' },
      h('div', { class: 'u-cal-side' },
        h('div', { class: 'u-cal' },
          h('div', { class: 'u-cal-days', 'aria-hidden': 'true' }, h('span', { class: 'u-cal-month' }), weekdayRows().map((w) => h('span', null, w))),
          h('div', { class: 'u-cal-scroll' }, grid)),
        h('div', { class: 'u-cal-legend', 'aria-hidden': 'true' }, h('span', null, t('usage.less')), [0, 1, 2, 3, 4].map((s) => h('span', { class: `u-cell s${s}` })), h('span', null, t('usage.more')))),
      detail));
}

function meterRows(groups, name) {
  if (!groups.length) return h('div', { class: 'empty small' }, t('usage.noPeriod'));
  const top = groups[0].total || 1;
  return h('div', { class: 'u-rows' }, groups.map((g) => h('div', { class: 'u-row' },
    h('span', { class: 'u-row-name', title: name(g) }, name(g)),
    h('span', { class: 'u-bar' }, h('span', { style: { width: `${Math.max(1, (100 * g.total) / top)}%` } })),
    h('span', { class: 'u-row-val', title: full(g.total) }, short(g.total)))));
}

const PROVIDER_NAMES = { claude: 'Claude Code', codex: 'Codex' };

function kindCells(u) {
  return KIND_IDS.map((k) => h('td', { class: 'num u-kind', title: full(u[k] || 0) }, short(u[k] || 0)));
}

function projects(rep) {
  if (!rep.projects.length) return panel(t('usage.byProject'), '', h('div', { class: 'empty small' }, t('usage.noPeriod')));
  return panel(t('usage.byProject'), own(rep) ? t('usage.projectMetaOwn') : t('usage.projectMeta'), h('div', { class: 'table-wrap' }, h('table', { class: 'data u-table' },
    h('thead', null, h('tr', null, h('th', null, t('usage.project')), kinds().map((k) => h('th', { class: 'num u-kind' }, k.label)), h('th', { class: 'num' }, t('usage.total')))),
    h('tbody', null, rep.projects.slice(0, 25).map((g) => h('tr', null,
      h('td', { class: 'mono u-name', title: g.name }, g.name), kindCells(g.usage), h('td', { class: 'num strong', title: full(g.total) }, short(g.total))))))),
  rep.projects.length > 25 ? h('div', { class: 'body hint' }, t('usage.moreProjects', { n: rep.projects.length - 25 })) : null);
}

function jobs(rep) {
  const b = rep.budget;
  if (!rep.jobs.length) {
    return panel(t('usage.byJob'), '', h('div', { class: 'empty small' }, h('strong', null, t('usage.noJobs')), t('usage.noJobsBody')));
  }
  const mine = own(rep);
  return panel(t('usage.byJob'), mine ? t('usage.jobMetaOwn') : t('usage.jobMeta'), h('div', { class: 'table-wrap' }, h('table', { class: 'data u-table' },
    h('thead', null, h('tr', null, h('th', null, t('usage.job')), h('th', { class: 'num u-calls' }, t('usage.calls')), h('th', { class: 'num' }, t('usage.own')),
      mine ? null : h('th', { class: 'num' }, t('usage.inWorktree')), h('th', null, t('usage.jobBudget')))),
    h('tbody', null, rep.jobs.map((j) => {
      const state = b.perJobTokens > 0 ? (j.allTime >= b.perJobTokens ? 'over' : j.allTime * 5 >= b.perJobTokens * 4 ? 'near' : '') : '';
      return h('tr', null,
        h('td', { class: 'u-name' }, h('a', { href: `#/jobs/${encodeURIComponent(j.id)}` }, j.upstream ? `${j.upstream}#${j.issue}` : j.id), j.title ? h('div', { class: 'faint small u-title', title: j.title }, j.title) : null),
        h('td', { class: 'num u-calls' }, String(j.calls)),
        h('td', { class: 'num', title: full(total(j.own)) }, short(total(j.own))),
        mine ? null : h('td', { class: 'num', title: full(total(j.logged)) }, total(j.logged) ? short(total(j.logged)) : '–'),
        h('td', { class: 'u-jbudget' }, b.perJobTokens > 0 ? [meter(j.allTime, b.perJobTokens, state), h('span', { class: `small ${state ? 'u-bval ' + state : 'faint'}` }, t('budget.of', { used: short(j.allTime), limit: short(b.perJobTokens) }))] : h('span', { class: 'faint small' }, t('budget.unlimited'))));
    })))));
}

function sources(rep) {
  if (own(rep)) return h('p', { class: 'hint u-foot' }, t('usage.footOwn'));
  const parts = rep.sources.map((s) => `${PROVIDER_NAMES[s.provider] || s.provider}: ${s.dir}${s.found ? '' : t('usage.notFound')}`);
  return h('p', { class: 'hint u-foot' }, t('usage.foot', { sources: parts.join(' · '), ago: ago(rep.indexedAt) || t('common.justNow') }),
    h('span', { title: stamp(rep.indexedAt) }, ''), t('usage.footPrivacy'));
}

function draw(root, ctx, rep, redraw) {
  ctx.setContext(t('nav.usage'), own(rep) ? t('usage.ctxOwn', { n: short(total(rep.totals.today)) }) : t('usage.ctx', { n: short(total(rep.totals.today)) }));
  const mine = own(rep);
  const anyDay = rep.calendar.some((d) => d.total > 0);
  const empty = !rep.providers.length && !rep.jobs.length;
  const parts = [toolbar(redraw), ui.error ? h('div', { class: 'notice error', role: 'alert' }, ui.error) : null, h('div', { class: 'u-top' }, summary(rep), budget(rep))];
  if ((rep.stats.errors || []).length) parts.push(h('div', { class: 'notice warn' }, mine ? t('usage.jobErrors') : t('usage.logErrors'), h('ul', null, rep.stats.errors.map((e) => h('li', null, e)))));
  if (empty && mine) {
    // The 12-week grid still shows older calls outside the period.
    if (anyDay) parts.push(calendar(rep, redraw));
    parts.push(h('div', { class: 'panel empty' }, h('strong', null, t('usage.emptyOwn', { n: rep.days })), t('usage.emptyOwnBody')));
  } else if (empty && !anyDay) {
    parts.push(h('div', { class: 'panel empty' }, h('strong', null, t('usage.empty')), t('usage.emptyBody')));
  } else {
    const period = t('usage.lastDays', { n: rep.days });
    parts.push(calendar(rep, redraw),
      h('div', { class: 'two' },
        panel(t('usage.byAgent'), period, h('div', { class: 'body' }, meterRows(rep.providers, (g) => g.name))),
        panel(t('usage.byModel'), period, h('div', { class: 'body' }, meterRows(rep.models.slice(0, 10), (g) => `${g.name} · ${PROVIDER_NAMES[g.provider] || g.provider}`)))),
      projects(rep), jobs(rep));
  }
  parts.push(sources(rep));
  clear(root, h('div', { class: 'stack usage' }, parts));
}

const path = (o) => `/usage?days=${o.days}&scope=${o.scope}`;

export async function renderUsage(root, ctx) {
  ui.error = '';
  let rep = await api.get(path(ui));
  let seq = 0;
  // redraw(fetch, change): change is a new period or scope, applied only
  // when its report arrives; a failed fetch keeps what is shown and says so.
  const redraw = async (fetch, change) => {
    if (fetch) {
      const mine = ++seq;
      const want = { days: ui.days, scope: ui.scope, ...(change || {}) };
      let next;
      try {
        next = await api.get(path(want));
      } catch (err) {
        if (mine !== seq) return;
        if (err.status === 401 || !change) throw err;
        ui.error = t('usage.loadFailed', { error: err.message });
        draw(root, ctx, rep, redraw);
        return;
      }
      if (mine !== seq) return;
      ui.error = '';
      if (want.scope !== ui.scope) {
        try { localStorage.setItem(SCOPE_KEY, want.scope); } catch (_) { /* private mode: this visit only */ }
      }
      ui.days = want.days;
      ui.scope = want.scope;
      rep = next;
    }
    draw(root, ctx, rep, redraw);
  };
  draw(root, ctx, rep, redraw);
  return async () => redraw(true);
}
