// Repos: gates and limits, bound profiles (safe fields editable) and
// binding a new repository from a read-only draft.
import { h, clear } from './dom.js';
import * as api from './api.js';
import { stageName } from './fmt.js';
import { t, list } from './i18n.js';

const ui = { selected: null, flash: null, bind: null, bindError: null, busy: false };

function lines(s) {
  return s.split('\n').map((x) => x.trim()).filter(Boolean);
}

function panel(title, meta, ...body) {
  return h('section', { class: 'panel' }, h('header', null, h('h2', null, title), meta ? h('span', { class: 'meta' }, meta) : null), ...body);
}

function flash(where) {
  if (!ui.flash || ui.flash.where !== where) return null;
  return h('div', { class: `notice ${ui.flash.kind || ''}`, role: 'status' }, ui.flash.text);
}

async function save(where, fn, reload) {
  ui.busy = true;
  try {
    await fn();
    ui.flash = { where, text: t('repos.saved') };
  } catch (err) {
    ui.flash = { where, kind: 'error', text: err.status === 409 ? `${err.message}${t('repos.reload')}` : err.message };
  } finally {
    ui.busy = false;
  }
  await reload();
}

function settings(data, reload) {
  const selects = {};
  const grid = h('div', { class: 'gates-grid' }, data.gates.map((g) => {
    const sel = h('select', { 'aria-label': t('repos.gateAria', { stage: stageName(g.stage) }) }, ['auto', 'confirm', 'off'].map((v) =>
      h('option', { value: v, selected: g.value === v, disabled: v === 'off' && !g.canOff }, v)));
    selects[g.stage] = sel;
    return h('label', { class: 'field', title: t('repos.gateDefault', { value: g.default }) }, h('span', null, stageName(g.stage)), sel);
  }));
  const claims = h('input', { type: 'number', min: '0', max: '100', value: String(data.activeClaimsPerRepo), 'aria-label': t('repos.claimsAria') });
  const submit = () => save('settings', () => api.post('/repos/settings', {
    version: data.version,
    gates: Object.fromEntries(Object.entries(selects).map(([k, s]) => [k, s.value])),
    activeClaimsPerRepo: Number(claims.value),
  }), reload);
  return panel(t('repos.gates'), t('repos.gatesMeta'),
    h('div', { class: 'body stack' },
      h('div', { class: 'hint' }, t('repos.gatesHint'), ' ',
        t('repos.gatesDefaults', { stages: list(data.gates.filter((g) => g.default === 'confirm').map((g) => stageName(g.stage))) })),
      grid,
      h('div', { class: 'row' }, h('label', { class: 'field' }, h('span', null, t('repos.claimsLabel')), claims)),
      flash('settings'),
      h('div', { class: 'actions' }, h('button', { class: 'btn primary', type: 'button', disabled: ui.busy, on: { click: submit } }, t('repos.saveGates')))));
}

function kv(rows) {
  return h('dl', { class: 'kv' }, rows.filter(Boolean).map(([k, v]) => [h('dt', null, k), h('dd', null, v)]));
}

function profileList(data) {
  return h('div', { class: 'table-wrap' }, h('table', { class: 'data' },
    h('thead', null, h('tr', null, h('th', null, t('repos.profile')), h('th', null, t('repos.upstream')), h('th', null, t('stage.claim')), h('th', null, t('repos.verify')), h('th', null, t('repos.watched')), h('th', { class: 'num' }, t('repos.openJobs')))),
    h('tbody', null, data.profiles.map((p) => h('tr', null,
      h('td', null, h('a', { href: `#/repos/${encodeURIComponent(p.id)}` }, p.id)),
      h('td', { class: 'mono' }, p.upstream),
      h('td', null, p.claim.mode),
      h('td', null, String((p.verify || []).length)),
      h('td', null, p.listed ? t('common.yes') : t('common.no')),
      h('td', { class: 'num' }, String(p.activeJobs)))))));
}

function profileDetail(data, p, reload) {
  const paths = h('textarea', { rows: '3', class: 'short', value: (p.scan.paths || []).join('\n'), 'aria-label': t('repos.scanPathsAria') });
  const keywords = h('textarea', { rows: '3', class: 'short', value: (p.scan.keywords || []).join('\n'), 'aria-label': t('repos.scanKeywordsAria') });
  // One command per line; a command that itself spans lines cannot be
  // edited that way, so the list is then left to the config file.
  const multiLine = (p.verify || []).some((c) => c.includes('\n'));
  const verifyEditable = data.verifyEditable && !multiLine;
  const verify = h('textarea', { rows: '3', class: 'short', value: (p.verify || []).join('\n'), 'aria-label': t('repos.verifyAria'), readOnly: !verifyEditable });
  const tmpl = h('textarea', { rows: '3', class: 'short', value: p.claim.template || '', 'aria-label': t('repos.templateAria') });
  // Only fields that changed are sent, so saving one never rewrites another.
  const changed = (el, orig) => el.value !== orig;
  const orig = { paths: paths.value, keywords: keywords.value, verify: verify.value, tmpl: tmpl.value };
  const submit = () => save('profile', () => api.post(`/profiles/${encodeURIComponent(p.id)}`, {
    version: data.version,
    scanPaths: changed(paths, orig.paths) ? lines(paths.value) : undefined,
    scanKeywords: changed(keywords, orig.keywords) ? lines(keywords.value) : undefined,
    verify: verifyEditable && changed(verify, orig.verify) ? lines(verify.value) : undefined,
    claimTemplate: changed(tmpl, orig.tmpl) ? tmpl.value : undefined,
  }), reload);
  return panel(p.id, p.upstream,
    h('div', { class: 'body stack' },
      kv([
        [t('repos.upstream'), h('span', { class: 'mono' }, p.upstream)],
        [t('repos.fork'), h('span', { class: 'mono' }, p.fork || t('repos.forkDerived'))],
        [t('repos.defaultBranch'), h('span', { class: 'mono' }, p.defaultBranch)],
        [t('stage.claim'), `${p.claim.mode}${p.claim.renewHours ? t('repos.renewEvery', { n: p.claim.renewHours }) : ''}${p.claim.staleTakeoverHours ? t('repos.staleAfter', { n: p.claim.staleTakeoverHours }) : ''}`],
        [t('repos.update'), `${p.update}${p.forcePush ? t('repos.forcePushAllowed') : t('repos.forcePushNever')}`],
        [t('repos.commits'), `${p.commit}, ${p.language}`],
        p.labels && p.labels.needs && p.labels.needs.length ? [t('repos.labels'), `${p.labels.needs.join(', ')}${p.labels.canAdd ? '' : t('repos.asksMaintainer')}`] : null,
        p.checkout ? [t('repos.checkout'), h('span', { class: 'mono' }, p.checkout)] : null,
      ]),
      h('div', { class: 'hint' }, t('repos.otherFields')),
      h('div', { class: 'form-grid' },
        h('label', { class: 'field' }, h('span', null, t('repos.scanPaths')), paths),
        h('label', { class: 'field' }, h('span', null, t('repos.scanKeywords')), keywords),
        h('label', { class: 'field wide' }, h('span', null, verifyEditable ? t('repos.verifyEditable')
          : multiLine ? t('repos.verifyMultiLine')
            : t('repos.verifyRemote')), verify),
        h('label', { class: 'field wide' }, h('span', null, t('repos.template')), tmpl)),
      flash('profile'),
      h('div', { class: 'actions' }, h('button', { class: 'btn primary', type: 'button', disabled: ui.busy, on: { click: submit } }, t('repos.saveProfile')),
        h('a', { class: 'btn quiet', href: '#/repos' }, t('btn.close')))));
}

function bindPanel(data, reload, redraw) {
  const upstream = h('input', { type: 'text', placeholder: 'owner/name', 'aria-label': t('board.repository'), value: ui.bindUpstream || '' });
  const id = h('input', { type: 'text', placeholder: t('repos.idPlaceholder'), 'aria-label': t('repos.profileID'), value: ui.bindID || '' });
  const draft = async () => {
    ui.bindUpstream = upstream.value;
    ui.bindID = id.value;
    ui.bind = null;
    ui.bindError = null;
    ui.busy = true;
    redraw();
    try {
      ui.bind = await api.post('/bind', { upstream: upstream.value, id: id.value });
    } catch (err) {
      ui.bindError = err.message;
    }
    ui.busy = false;
    redraw();
  };
  upstream.addEventListener('keydown', (e) => { if (e.key === 'Enter') draft(); });
  const parts = [
    h('div', { class: 'hint' }, t('repos.bindHint')),
    h('div', { class: 'form-grid' }, h('label', { class: 'field' }, h('span', null, t('board.repository')), upstream), h('label', { class: 'field' }, h('span', null, t('repos.profileID')), id)),
    h('div', { class: 'actions' }, h('button', { class: 'btn', type: 'button', disabled: ui.busy, on: { click: draft } }, ui.busy && !ui.bind ? t('repos.drafting') : t('repos.draft'))),
  ];
  if (ui.bindError) parts.push(h('div', { class: 'notice error' }, ui.bindError));
  if (ui.bind) {
    const d = ui.bind.draft;
    const p = d.profile;
    parts.push(h('div', { class: 'stack' },
      h('h3', null, t('repos.draftFor', { repo: p.upstream })),
      kv([
        [t('repos.profileID'), h('span', { class: 'mono' }, p.id)],
        [t('stage.claim'), p.claim.mode],
        [t('repos.update'), `${p.update}${p.forcePush ? t('repos.forcePushAllowed') : ''}`],
        [t('repos.commits'), `${p.commit}, ${p.language}`],
        [t('repos.verify'), h('span', { class: 'mono' }, (p.verify || []).join(' · ') || t('repos.noneFound'))],
        [t('repos.prTemplate'), p.prTemplate || t('common.none')],
        [t('repos.fork'), d.fork && d.fork.exists ? d.fork.fullName : d.fork && d.fork.command ? t('repos.forkCreate', { command: d.fork.command }) : t('repos.notChecked')],
        [t('repos.checkout'), h('span', { class: 'mono' }, `${d.checkout} (${d.checkoutExists ? t('repos.exists') : t('repos.willClone')})`)],
      ]),
      d.evidence && d.evidence.length ? h('div', null, h('div', { class: 'hint' }, t('repos.evidence')), h('ul', { class: 'small muted' }, d.evidence.map((e) => h('li', null, e)))) : null,
      d.warnings && d.warnings.length ? h('div', { class: 'notice warn' }, t('repos.warnings'), h('ul', null, d.warnings.map((w) => h('li', null, w)))) : null,
      ui.bind.exists ? h('div', { class: 'notice warn' }, t('repos.exists409', { id: p.id })) : null,
      flash('bind'),
      h('div', { class: 'actions' },
        h('button', { class: 'btn primary', type: 'button', disabled: ui.busy || ui.bind.exists, on: { click: () => save('bind', async () => {
          await api.post('/bind/save', { draftID: ui.bind.draftID, version: data.version });
          ui.bind = null;
          ui.bindUpstream = '';
          ui.bindID = '';
        }, reload) } }, t('repos.saveProfile')),
        h('button', { class: 'btn quiet', type: 'button', on: { click: () => { ui.bind = null; redraw(); } } }, t('repos.discardDraft')))));
  }
  return panel(t('board.linkBind'), t('repos.bindMeta'), h('div', { class: 'body stack' }, parts));
}

export async function renderRepos(root, ctx) {
  let data = await api.get('/repos');
  const reload = async () => { data = await api.get('/repos'); draw(); };
  const draw = () => {
    ctx.setContext(t('title.repos'), data.config ? t('repos.config', { path: data.config }) : '');
    const p = ctx.arg ? data.profiles.find((x) => x.id === ctx.arg) : null;
    clear(root, h('div', { class: 'stack' },
      data.error ? h('div', { class: 'notice error' }, data.error) : null,
      panel(t('repos.bound'), t('repos.profiles', { n: data.profiles.length }),
        data.profiles.length ? profileList(data) : h('div', { class: 'empty' }, h('strong', null, t('repos.noneBound')), t('repos.noneBoundBody'))),
      p ? profileDetail(data, p, reload) : null,
      h('div', { class: 'two' }, settings(data, reload), bindPanel(data, reload, draw))));
  };
  draw();
  // Not polled (it is a form); the Refresh button reloads it.
  return reload;
}
