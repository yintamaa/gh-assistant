// Watch: whether `gh assistant watch` is running and what its last scan saw.
import { h, clear } from './dom.js';
import * as api from './api.js';
import { ago, stamp, timeEl } from './fmt.js';

function stat(label, value) {
  return h('div', { class: 'stat' }, h('span', null, label), h('span', null, value));
}

function result(c) {
  if (c.action === 'started') return h('span', { class: 'chip run' }, 'job started');
  if (c.action === 'reported') return h('span', { class: 'chip wait' }, 'new candidate');
  if (c.action === 'failed') return h('span', { class: 'chip block' }, 'could not start');
  if (c.action === 'deferred') return h('span', { class: 'chip wait' }, 'waiting for the token budget');
  if (c.job) return h('a', { href: `#/jobs/${encodeURIComponent(c.job)}` }, 'has a job');
  if (c.excluded && c.excluded.length) return h('span', { class: 'muted' }, c.excluded.join('; '));
  if (c.seen) return h('span', { class: 'faint' }, 'reported earlier');
  return h('span', { class: 'faint' }, '');
}

function draw(root, ctx, w) {
  const st = w.status;
  ctx.setContext('Watch', w.running ? 'running' : 'not running');
  const head = h('section', { class: 'panel' }, h('div', { class: 'status-line' },
    h('div', { class: 'big' }, h('span', { class: `dot ${w.running ? 'on' : 'off'}` }), w.running ? 'Watch is running' : 'Watch is not running'),
    st ? stat('Last scan', st.lastScan ? timeEl(st.lastScan) : 'not yet') : null,
    st ? stat('Last babysit pass', st.lastBabysit ? timeEl(st.lastBabysit) : 'not yet') : null,
    st ? stat('Heartbeat', timeEl(st.heartbeatAt)) : null,
    st ? stat('Intervals', `scan ${st.scanSeconds}s · babysit ${Math.round(st.babysitSeconds / 60)}m`) : null,
    st ? stat('New candidates', st.autoRun ? 'start jobs (autoRun)' : 'reported only') : null,
    st && w.running ? stat('Process', `pid ${st.pid}, since ${stamp(st.startedAt)}`) : null));
  const parts = [head];
  if (w.error) parts.push(h('div', { class: 'notice error' }, w.error));
  if (!w.found) {
    parts.push(h('div', { class: 'panel' }, h('div', { class: 'empty' }, h('strong', null, 'Watch has not run yet'), 'Start it in a terminal with gh assistant watch. It scans the repositories in repos and babysits open pull requests.')));
  } else if (!w.running) {
    parts.push(h('div', { class: 'notice' }, `Stopped ${ago(st.stoppedAt || st.heartbeatAt)}. Start it again with gh assistant watch; the results below are from its last scan.`));
  }
  if (st && st.candidates && st.candidates.length) {
    parts.push(h('section', { class: 'panel' }, h('header', null, h('h2', null, 'Last scan'), h('span', { class: 'meta' }, `${st.candidates.length} issues looked at, best first per repository`)),
      h('div', { class: 'table-wrap' }, h('table', { class: 'data' },
        h('thead', null, h('tr', null, h('th', null, 'Issue'), h('th', null, 'Title'), h('th', { class: 'num' }, 'Score'), h('th', null, 'Result'))),
        h('tbody', null, st.candidates.map((c) => h('tr', null,
          h('td', { class: 'mono nowrap' }, c.url ? h('a', { href: c.url }, `${c.repo}#${c.number}`) : `${c.repo}#${c.number}`),
          h('td', null, c.title),
          h('td', { class: 'num' }, String(c.score)),
          h('td', null, result(c)))))))));
  }
  if (st && st.errors && st.errors.length) {
    parts.push(h('section', { class: 'panel' }, h('header', null, h('h2', null, 'Recent errors')),
      h('div', { class: 'table-wrap' }, h('table', { class: 'data' }, h('tbody', null, st.errors.slice().reverse().map((e) => h('tr', null,
        h('td', { class: 'nowrap faint', title: stamp(e.at) }, ago(e.at)), h('td', null, e.message))))))));
  }
  clear(root, h('div', { class: 'stack' }, parts));
}

export async function renderWatch(root, ctx) {
  draw(root, ctx, await api.get('/watch'));
  return async () => draw(root, ctx, await api.get('/watch'));
}
