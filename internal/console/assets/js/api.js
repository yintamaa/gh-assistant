// JSON API client. The session cookie is HttpOnly; state-changing calls
// carry the CSRF token the session endpoint returns.

let csrf = '';

export class APIError extends Error {
  constructor(status, body) {
    super((body && body.error) || `HTTP ${status}`);
    this.status = status;
    this.body = body || {};
  }
}

async function call(method, path, body) {
  const opts = { method, headers: { Accept: 'application/json' }, credentials: 'same-origin' };
  if (body !== undefined) {
    opts.headers['Content-Type'] = 'application/json';
    opts.headers['X-GHA-CSRF'] = csrf;
    opts.body = JSON.stringify(body);
  }
  const res = await fetch('/api' + path, opts);
  let data = null;
  try { data = await res.json(); } catch (_) { data = null; }
  if (!res.ok) throw new APIError(res.status, data);
  return data;
}

export async function session() {
  const s = await call('GET', '/session');
  csrf = s.csrf;
  return s;
}

export const get = (path) => call('GET', path);
export const post = (path, body) => call('POST', path, body || {});
