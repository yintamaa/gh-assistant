// Watch: whether `gh assistant watch` is running and what its last scan saw.
import { h, clear } from './dom.js';
import * as api from './api.js';
import { ago, stamp, timeEl, isTime } from './fmt.js';
import { t } from './i18n.js';

function stat(label, value) {
  return h('div', { class: 'stat' }, h('span', null, label), h('span', null, value));
}

function result(c) {
  if (c.action === 'started') return h('span', { class: 'chip run' }, t('watch.started'));
  if (c.action === 'reported') return h('span', { class: 'chip wait' }, t('watch.reported'));
  if (c.action === 'failed') return h('span', { class: 'chip block' }, t('watch.failed'));
  if (c.action === 'deferred') return h('span', { class: 'chip wait' }, t('watch.deferred'));
  if (c.job) return h('a', { href: `#/jobs/${encodeURIComponent(c.job)}` }, t('watch.hasJob'));
  if (c.excluded && c.excluded.length) return h('span', { class: 'muted' }, c.excluded.join('; '));
  if (c.seen) return h('span', { class: 'faint' }, t('watch.seen'));
  return h('span', { class: 'faint' }, '');
}

function draw(root, ctx, w) {
  const st = w.status;
  ctx.setContext(t('nav.watch'), w.running ? t('watch.ctxRunning') : t('watch.ctxNotRunning'));
  const head = h('section', { class: 'panel' }, h('div', { class: 'status-line' },
    h('div', { class: 'big' }, h('span', { class: `dot ${w.running ? 'on' : 'off'}` }), w.running ? t('watch.isRunning') : t('watch.isNotRunning')),
    st ? stat(t('watch.lastScan'), st.lastScan ? timeEl(st.lastScan) : t('common.notYet')) : null,
    st ? stat(t('watch.lastBabysit'), st.lastBabysit ? timeEl(st.lastBabysit) : t('common.notYet')) : null,
    st ? stat(t('watch.heartbeat'), timeEl(st.heartbeatAt)) : null,
    st ? stat(t('watch.intervals'), t('watch.intervalsValue', { scan: st.scanSeconds, babysit: Math.round(st.babysitSeconds / 60) })) : null,
    st ? stat(t('watch.newCandidates'), st.autoRun ? t('watch.autoRun') : t('watch.reportOnly')) : null,
    st && w.running ? stat(t('watch.process'), t('watch.processValue', { pid: String(st.pid), since: stamp(st.startedAt) })) : null));
  const parts = [head];
  if (w.error) parts.push(h('div', { class: 'notice error' }, w.error));
  if (!w.found) {
    parts.push(h('div', { class: 'panel' }, h('div', { class: 'empty' }, h('strong', null, t('watch.neverRan')), t('watch.neverRanBody'))));
  } else if (!w.running) {
    parts.push(h('div', { class: 'notice' }, t('watch.stoppedNote', { ago: ago(isTime(st.stoppedAt) ? st.stoppedAt : st.heartbeatAt) })));
  }
  if (st && st.candidates && st.candidates.length) {
    parts.push(h('section', { class: 'panel' }, h('header', null, h('h2', null, t('watch.lastScan')), h('span', { class: 'meta' }, t('watch.lookedAt', { n: st.candidates.length }))),
      h('div', { class: 'table-wrap' }, h('table', { class: 'data' },
        h('thead', null, h('tr', null, h('th', null, t('job.issue')), h('th', null, t('inbox.title')), h('th', { class: 'num' }, t('watch.score')), h('th', null, t('watch.result')))),
        h('tbody', null, st.candidates.map((c) => h('tr', null,
          h('td', { class: 'mono nowrap' }, c.url ? h('a', { href: c.url }, `${c.repo}#${c.number}`) : `${c.repo}#${c.number}`),
          h('td', null, c.title),
          h('td', { class: 'num' }, String(c.score)),
          h('td', null, result(c)))))))));
  }
  if (st && st.errors && st.errors.length) {
    parts.push(h('section', { class: 'panel' }, h('header', null, h('h2', null, t('watch.recentErrors'))),
      h('div', { class: 'table-wrap' }, h('table', { class: 'data' }, h('tbody', null, st.errors.slice().reverse().map((e) => h('tr', null,
        h('td', { class: 'nowrap faint', title: stamp(e.at) }, ago(e.at)), h('td', null, e.message))))))));
  }
  clear(root, h('div', { class: 'stack' }, parts));
}

export async function renderWatch(root, ctx) {
  draw(root, ctx, await api.get('/watch'));
  return async () => draw(root, ctx, await api.get('/watch'));
}
