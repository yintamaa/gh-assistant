// JSON API client. The session cookie is HttpOnly; every call also carries
// the session key, which the server handed to this page in the URL fragment
// when the start token was exchanged. The key is kept in this origin's
// storage, so other servers on the same host never see it.

const KEY_NAME = 'gha-console-key';
let key = '';

export class APIError extends Error {
  constructor(status, body) {
    super((body && body.error) || `HTTP ${status}`);
    this.status = status;
    this.body = body || {};
  }
}

function store(k) {
  try { localStorage.setItem(KEY_NAME, k); } catch (_) { /* private mode: keep it in memory */ }
}

function load() {
  try { return localStorage.getItem(KEY_NAME) || ''; } catch (_) { return ''; }
}

// takeKey reads #key=… left by the token exchange and removes it from the
// address bar.
export function takeKey() {
  const m = /^#key=([0-9a-f]+)$/.exec(location.hash);
  if (m) {
    key = m[1];
    store(key);
    history.replaceState(null, '', '#/board');
  } else {
    key = load();
  }
}

async function call(method, path, body) {
  // Read the stored key each time: logging in again in another tab replaces
  // the shared cookie and stores the matching key.
  const current = load() || key;
  const opts = { method, headers: { Accept: 'application/json', 'X-GHA-Key': current }, credentials: 'same-origin' };
  if (body !== undefined) {
    opts.headers['Content-Type'] = 'application/json';
    opts.body = JSON.stringify(body);
  }
  const res = await fetch('/api' + path, opts);
  let data = null;
  try { data = await res.json(); } catch (_) { data = null; }
  if (!res.ok) throw new APIError(res.status, data);
  return data;
}

export const session = () => call('GET', '/session');
export const get = (path) => call('GET', path);
export const post = (path, body) => call('POST', path, body || {});
