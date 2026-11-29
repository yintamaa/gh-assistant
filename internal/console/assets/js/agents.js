// Agents: detected CLIs, live model catalogs and the role pools.
import { h, clear } from './dom.js';
import * as api from './api.js';
import { ago } from './fmt.js';
import { t } from './i18n.js';

// drafts holds only the roles the user changed, with the config version
// they started from; a save sends exactly those roles with that version.
const ui = { flash: null, warnings: null, warned: null, drafts: null, base: null };

function panel(title, meta, ...body) {
  return h('section', { class: 'panel' }, h('header', null, h('h2', null, title), meta ? h('span', { class: 'meta' }, meta) : null), ...body);
}

function providers(rep) {
  return h('div', { class: 'table-wrap' }, h('table', { class: 'data' },
    h('thead', null, h('tr', null, h('th', null, 'CLI'), h('th', null, t('agents.program')), h('th', null, t('agents.version')), h('th', null, t('agents.catalog')))),
    h('tbody', null, rep.providers.map((p) => h('tr', null,
      h('td', null, h('strong', null, p.provider)),
      h('td', { class: 'mono' }, p.command || h('span', { class: 'faint' }, p.error || t('agents.notFound'))),
      h('td', { class: 'mono' }, p.version || ''),
      h('td', null, p.catalogError ? h('span', { class: 'state-mismatch' }, p.catalogError)
        : p.models && p.models.length ? h('div', { class: 'models' }, p.models.map((m) => h('code', { title: m.name || '' }, m.id + (m.default ? t('agents.default') : ''))))
          : h('span', { class: 'faint' }, p.command ? t('agents.noModels') : t('agents.notInstalled'))))))));
}

function pools(rep, reload, draw) {
  if (!ui.drafts) {
    ui.drafts = {};
    ui.base = rep.version;
  }
  const rows = rep.roles.map((r) => {
    const value = r.role in ui.drafts ? ui.drafts[r.role] : rep.pools[r.role] || '';
    const input = h('input', { type: 'text', value, class: 'mono', 'aria-label': t('agents.poolAria', { role: r.role }), placeholder: 'provider:model@effort, …',
      on: { input: (e) => { ui.drafts[r.role] = e.target.value; ui.warned = null; } } });
    return h('div', { class: 'pool-row' },
      h('div', { class: 'role' }, r.role),
      h('div', { class: 'stack' },
        input,
        h('div', { class: 'entries' },
          r.entries.length ? r.entries.map((e) => e.execution
            ? h('div', { class: 'ok' }, `${t('agents.available')}  `, h('span', { class: 'mono' }, formatRef(e.ref)), r.pinned && formatRef(e.ref) === formatPinned(r.pinned) ? h('span', { class: 'faint' }, `  ${t('agents.pinnedNew')}`) : null)
            : h('div', { class: 'no' }, `${t('agents.unavailable')}  `, h('span', { class: 'mono' }, formatRef(e.ref)), h('span', { class: 'faint' }, `  ${e.error}`)))
            : h('div', { class: 'faint' }, t('agents.emptyPool')))));
  });
  const submit = async (accept) => {
    let sent = null;
    ui.flash = null;
    try {
      if (!Object.keys(ui.drafts).length) {
        ui.flash = { text: t('agents.nothingChanged') };
        return draw();
      }
      // The pools as sent: warnings are accepted only for exactly these,
      // and answers apply to them, not to edits made while waiting.
      sent = { ...ui.drafts };
      const checked = JSON.stringify(sent);
      const res = await api.post('/agents/pools', { version: ui.base, pools: sent, acceptWarnings: Boolean(accept) && ui.warned === checked });
      ui.flash = { text: res.warnings && res.warnings.length ? t('agents.savedWarnings') : t('agents.saved') };
      ui.warnings = null;
      ui.warned = null;
      // Edits made while saving stay as a draft on top of the saved version.
      for (const k of Object.keys(sent)) if (ui.drafts[k] === sent[k]) delete ui.drafts[k];
      ui.base = res.version;
      if (!Object.keys(ui.drafts).length) ui.drafts = null;
      else ui.flash = { kind: 'warn', text: t('agents.savedPartly') };
    } catch (err) {
      if (err.status === 409 && err.body.warnings) {
        ui.warnings = err.body.warnings;
        ui.warned = JSON.stringify(sent);
      }
      else if (err.status === 409) ui.flash = { kind: 'error', text: t('agents.conflict') };
      else ui.flash = { kind: 'error', text: err.message };
    }
    await reload();
  };
  return panel(t('agents.pools'), t('agents.poolsMeta'),
    h('div', null, rows),
    h('div', { class: 'body stack' },
      h('div', { class: 'hint' }, t('agents.poolsHint')),
      ui.warnings ? h('div', { class: 'notice warn' }, t('agents.poolWarnings'), h('ul', null, ui.warnings.map((w) => h('li', null, w)))) : null,
      ui.flash ? h('div', { class: `notice ${ui.flash.kind || ''}`, role: 'status' }, ui.flash.text) : null,
      h('div', { class: 'actions' },
        ui.warnings ? h('button', { class: 'btn danger', type: 'button', on: { click: () => submit(true) } }, t('agents.saveAnyway')) : h('button', { class: 'btn primary', type: 'button', on: { click: () => submit(false) } }, t('agents.savePools')),
        h('button', { class: 'btn quiet', type: 'button', on: { click: () => { ui.drafts = null; ui.warnings = null; reload(); } } }, t('agents.reset')))));
}

function formatRef(r) {
  return `${r.provider}:${r.model}${r.effort ? '@' + r.effort : ''}`;
}

function formatPinned(e) {
  return `${e.provider}:${e.model}${e.effort ? '@' + e.effort : ''}`;
}

export async function renderAgents(root, ctx) {
  ctx.setContext(t('nav.agents'), t('agents.reading'));
  let rep = await api.get('/agents');
  const reload = async (refresh) => { rep = await api.get(`/agents${refresh ? '?refresh=1' : ''}`); draw(); };
  const draw = () => {
    ctx.setContext(t('nav.agents'), `${t('agents.detected', { ago: ago(rep.detectedAt) })}${rep.config ? ' · ' + rep.config : ''}`);
    clear(root, h('div', { class: 'stack' },
      rep.configError ? h('div', { class: 'notice error' }, rep.configError) : null,
      rep.warnings && rep.warnings.length ? h('div', { class: 'notice warn' }, t('agents.configWarnings'), h('ul', null, rep.warnings.map((w) => h('li', null, w)))) : null,
      h('section', { class: 'panel' },
        h('header', null, h('h2', null, t('agents.clis')), h('span', { class: 'meta' }, t('agents.clisMeta')),
          h('div', { class: 'tools' }, h('button', { class: 'btn small', type: 'button', on: { click: async (e) => { e.target.disabled = true; e.target.textContent = t('agents.detecting'); await reload(true); } } }, t('agents.detectAgain')))),
        providers(rep)),
      rep.configError ? null : pools(rep, () => reload(false), draw)));
  };
  draw();
  // Not polled (it is a form); the Refresh button reloads it without
  // detecting the CLIs again.
  return () => reload(false);
}
