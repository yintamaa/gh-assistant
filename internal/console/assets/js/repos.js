// Repos: gates and limits, bound profiles (safe fields editable) and
// binding a new repository from a read-only draft.
import { h, clear } from './dom.js';
import * as api from './api.js';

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
    ui.flash = { where, text: where === 'settings' ? 'Saved to the config file. A watch that is already running keeps the settings it started with; restart it to apply them.' : 'Saved to the config file.' };
  } catch (err) {
    ui.flash = { where, kind: 'error', text: err.status === 409 ? `${err.message}. Reload to see the current values.` : err.message };
  } finally {
    ui.busy = false;
  }
  await reload();
}

function settings(data, reload) {
  const selects = {};
  const grid = h('div', { class: 'gates-grid' }, data.gates.map((g) => {
    const sel = h('select', { 'aria-label': `${g.stage} gate` }, ['auto', 'confirm', 'off'].map((v) =>
      h('option', { value: v, selected: g.value === v, disabled: v === 'off' && !g.canOff }, v)));
    selects[g.stage] = sel;
    return h('label', { class: 'field', title: `default: ${g.default}` }, h('span', null, g.stage), sel);
  }));
  const claims = h('input', { type: 'number', min: '0', max: '100', value: String(data.activeClaimsPerRepo), 'aria-label': 'Active claims per repository' });
  const submit = () => save('settings', () => api.post('/repos/settings', {
    version: data.version,
    gates: Object.fromEntries(Object.entries(selects).map(([k, s]) => [k, s.value])),
    activeClaimsPerRepo: Number(claims.value),
  }), reload);
  return panel('Gates and limits', 'apply to every bound repository',
    h('div', { class: 'body stack' },
      h('div', { class: 'hint' }, 'confirm asks before the stage runs and shows the exact text it will write; auto runs it; off skips claim and pauses other stages. ',
        `Defaults: ${data.gates.filter((g) => g.default === 'confirm').map((g) => g.stage).join(' and ')} confirm, the rest auto.`),
      grid,
      h('div', { class: 'row' }, h('label', { class: 'field' }, h('span', null, 'Active claims per repository (0 means no limit)'), claims)),
      flash('settings'),
      h('div', { class: 'actions' }, h('button', { class: 'btn primary', type: 'button', disabled: ui.busy, on: { click: submit } }, 'Save gates and limits'))));
}

function kv(rows) {
  return h('dl', { class: 'kv' }, rows.filter(Boolean).map(([k, v]) => [h('dt', null, k), h('dd', null, v)]));
}

function profileList(data) {
  return h('div', { class: 'table-wrap' }, h('table', { class: 'data' },
    h('thead', null, h('tr', null, h('th', null, 'Profile'), h('th', null, 'Upstream'), h('th', null, 'Claim'), h('th', null, 'Verify'), h('th', null, 'Watched'), h('th', { class: 'num' }, 'Open jobs'))),
    h('tbody', null, data.profiles.map((p) => h('tr', null,
      h('td', null, h('a', { href: `#/repos/${encodeURIComponent(p.id)}` }, p.id)),
      h('td', { class: 'mono' }, p.upstream),
      h('td', null, p.claim.mode),
      h('td', null, String((p.verify || []).length)),
      h('td', null, p.listed ? 'yes' : 'no'),
      h('td', { class: 'num' }, String(p.activeJobs)))))));
}

function profileDetail(data, p, reload) {
  const paths = h('textarea', { rows: '3', class: 'short', value: (p.scan.paths || []).join('\n'), 'aria-label': 'Scan paths' });
  const keywords = h('textarea', { rows: '3', class: 'short', value: (p.scan.keywords || []).join('\n'), 'aria-label': 'Scan keywords' });
  // One command per line; a command that itself spans lines cannot be
  // edited that way, so the list is then left to the config file.
  const multiLine = (p.verify || []).some((c) => c.includes('\n'));
  const verifyEditable = data.verifyEditable && !multiLine;
  const verify = h('textarea', { rows: '3', class: 'short', value: (p.verify || []).join('\n'), 'aria-label': 'Verify commands', readOnly: !verifyEditable });
  const tmpl = h('textarea', { rows: '3', class: 'short', value: p.claim.template || '', 'aria-label': 'Claim template' });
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
        ['Upstream', h('span', { class: 'mono' }, p.upstream)],
        ['Fork', h('span', { class: 'mono' }, p.fork || 'derived from your login')],
        ['Default branch', h('span', { class: 'mono' }, p.defaultBranch)],
        ['Claim', `${p.claim.mode}${p.claim.renewHours ? `, renew every ${p.claim.renewHours} h` : ''}${p.claim.staleTakeoverHours ? `, stale after ${p.claim.staleTakeoverHours} h` : ''}`],
        ['Update', `${p.update}${p.forcePush ? ', force-push allowed' : ', never force-push'}`],
        ['Commits', `${p.commit}, ${p.language}`],
        p.labels && p.labels.needs && p.labels.needs.length ? ['Labels', `${p.labels.needs.join(', ')}${p.labels.canAdd ? '' : ' (asks a maintainer)'}`] : null,
        p.checkout ? ['Checkout', h('span', { class: 'mono' }, p.checkout)] : null,
      ]),
      h('div', { class: 'hint' }, 'Other fields are edited in the config file. Verify commands run in the worktree without GitHub credentials.'),
      h('div', { class: 'form-grid' },
        h('label', { class: 'field' }, h('span', null, 'Scan paths, one per line'), paths),
        h('label', { class: 'field' }, h('span', null, 'Scan keywords, one per line'), keywords),
        h('label', { class: 'field wide' }, h('span', null, verifyEditable ? 'Verify commands, one per line'
          : multiLine ? 'Verify commands (one of them spans several lines; edit them in the config file)'
            : 'Verify commands (edit them in the config file while the console accepts remote connections)'), verify),
        h('label', { class: 'field wide' }, h('span', null, 'Claim template (Go template: .Summary .Plan .ETA .Machine .Branch .Issue .Agent)'), tmpl)),
      flash('profile'),
      h('div', { class: 'actions' }, h('button', { class: 'btn primary', type: 'button', disabled: ui.busy, on: { click: submit } }, 'Save profile'),
        h('a', { class: 'btn quiet', href: '#/repos' }, 'Close'))));
}

function bindPanel(data, reload, redraw) {
  const upstream = h('input', { type: 'text', placeholder: 'owner/name', 'aria-label': 'Repository', value: ui.bindUpstream || '' });
  const id = h('input', { type: 'text', placeholder: 'profile id (optional)', 'aria-label': 'Profile id', value: ui.bindID || '' });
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
    h('div', { class: 'hint' }, 'Reads the repository\'s contributing guide, agent instructions, PR template and recent commits. Nothing is saved until you confirm.'),
    h('div', { class: 'form-grid' }, h('label', { class: 'field' }, h('span', null, 'Repository'), upstream), h('label', { class: 'field' }, h('span', null, 'Profile id'), id)),
    h('div', { class: 'actions' }, h('button', { class: 'btn', type: 'button', disabled: ui.busy, on: { click: draft } }, ui.busy && !ui.bind ? 'Drafting…' : 'Draft profile')),
  ];
  if (ui.bindError) parts.push(h('div', { class: 'notice error' }, ui.bindError));
  if (ui.bind) {
    const d = ui.bind.draft;
    const p = d.profile;
    parts.push(h('div', { class: 'stack' },
      h('h3', null, `Draft for ${p.upstream}`),
      kv([
        ['Profile id', h('span', { class: 'mono' }, p.id)],
        ['Claim', p.claim.mode],
        ['Update', `${p.update}${p.forcePush ? ', force-push allowed' : ''}`],
        ['Commits', `${p.commit}, ${p.language}`],
        ['Verify', h('span', { class: 'mono' }, (p.verify || []).join(' · ') || 'none found')],
        ['PR template', p.prTemplate || 'none'],
        ['Fork', d.fork && d.fork.exists ? d.fork.fullName : d.fork && d.fork.command ? `none yet; create it with ${d.fork.command}` : 'not checked'],
        ['Checkout', h('span', { class: 'mono' }, `${d.checkout} (${d.checkoutExists ? 'exists' : 'will be cloned'})`)],
      ]),
      d.evidence && d.evidence.length ? h('div', null, h('div', { class: 'hint' }, 'Evidence'), h('ul', { class: 'small muted' }, d.evidence.map((e) => h('li', null, e)))) : null,
      d.warnings && d.warnings.length ? h('div', { class: 'notice warn' }, 'Warnings', h('ul', null, d.warnings.map((w) => h('li', null, w)))) : null,
      ui.bind.exists ? h('div', { class: 'notice warn' }, `A profile named ${p.id} already exists; choose another profile id.`) : null,
      flash('bind'),
      h('div', { class: 'actions' },
        h('button', { class: 'btn primary', type: 'button', disabled: ui.busy || ui.bind.exists, on: { click: () => save('bind', async () => {
          await api.post('/bind/save', { draftID: ui.bind.draftID, version: data.version });
          ui.bind = null;
          ui.bindUpstream = '';
          ui.bindID = '';
        }, reload) } }, 'Save profile'),
        h('button', { class: 'btn quiet', type: 'button', on: { click: () => { ui.bind = null; redraw(); } } }, 'Discard draft'))));
  }
  return panel('Bind a repository', 'runs the read-only bind draft', h('div', { class: 'body stack' }, parts));
}

export async function renderRepos(root, ctx) {
  let data = await api.get('/repos');
  const reload = async () => { data = await api.get('/repos'); draw(); };
  const draw = () => {
    ctx.setContext('Repositories', data.config ? `config ${data.config}` : '');
    const p = ctx.arg ? data.profiles.find((x) => x.id === ctx.arg) : null;
    clear(root, h('div', { class: 'stack' },
      data.error ? h('div', { class: 'notice error' }, data.error) : null,
      panel('Bound repositories', `${data.profiles.length} profile${data.profiles.length === 1 ? '' : 's'}`,
        data.profiles.length ? profileList(data) : h('div', { class: 'empty' }, h('strong', null, 'No repositories bound'), 'Draft a profile below, or run gh assistant bind owner/repo.')),
      p ? profileDetail(data, p, reload) : null,
      h('div', { class: 'two' }, settings(data, reload), bindPanel(data, reload, draw))));
  };
  draw();
  // Not polled (it is a form); the Refresh button reloads it.
  return reload;
}
