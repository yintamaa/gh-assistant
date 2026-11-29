// Console language: message tables, interpolation, plurals and the Intl
// formatters for the chosen locale. The choice is kept in this origin's
// storage; without one the browser's language decides (zh* is Chinese).
import en from './msg-en.js';
import zh from './msg-zh-CN.js';

export const LOCALES = [
  { id: 'en', name: 'English', short: 'EN', msgs: en },
  { id: 'zh-CN', name: '中文', short: '中', msgs: zh },
];
const STORE_KEY = 'gha-console-lang';
const listeners = [];
let current = initial();
let cache = {};

function find(id) {
  return LOCALES.find((l) => l.id === id);
}

function stored() {
  try { return localStorage.getItem(STORE_KEY) || ''; } catch (_) { return ''; }
}

function initial() {
  const saved = stored();
  if (find(saved)) return saved;
  const first = (navigator.languages && navigator.languages[0]) || navigator.language || '';
  return /^zh/i.test(first) ? 'zh-CN' : 'en';
}

export function locale() {
  return current;
}

// setLocale switches the language, remembers it and tells the shell to
// draw again.
export function setLocale(id) {
  if (!find(id) || id === current) return;
  current = id;
  cache = {};
  try { localStorage.setItem(STORE_KEY, id); } catch (_) { /* private mode: this tab only */ }
  applyLang();
  for (const fn of listeners) fn(id);
}

export function onLocaleChange(fn) {
  listeners.push(fn);
}

export function applyLang() {
  document.documentElement.lang = current;
}

// t(key, params) looks a message up in the current table (English when it
// is missing) and fills {name} from params. A message with "|" has a
// singular and a plural form, chosen by params.n.
export function t(key, params) {
  const msgs = find(current).msgs;
  let s = key in msgs ? msgs[key] : key in en ? en[key] : key;
  if (s.includes('|')) {
    const forms = s.split('|');
    const n = params && typeof params.n === 'number' ? params.n : 0;
    s = forms[plural(n) === 'one' ? 0 : forms.length - 1];
  }
  if (!params) return s;
  return s.replace(/\{(\w+)\}/g, (m, name) => {
    if (!(name in params)) return m;
    const v = params[name];
    return typeof v === 'number' ? num(v) : String(v);
  });
}

function intl(kind, opts, make) {
  const k = kind + JSON.stringify(opts || {});
  if (!cache[k]) cache[k] = make();
  return cache[k];
}

function plural(n) {
  return intl('plural', null, () => new Intl.PluralRules(current)).select(n);
}

// num writes a number with the locale's grouping.
export function num(n) {
  return intl('num', null, () => new Intl.NumberFormat(current)).format(Number(n) || 0);
}

// compact writes a token count briefly: 12.3K and 4.5M, or 1.2万 and 450万.
export function compact(n) {
  return intl('compact', null, () => new Intl.NumberFormat(current, { notation: 'compact', maximumFractionDigits: 1 })).format(Number(n) || 0);
}

// relative writes seconds in the past: 5s ago, 3m ago, 2d ago (5秒前…).
export function relative(seconds) {
  const f = intl('rel', null, () => new Intl.RelativeTimeFormat(current, { style: 'narrow', numeric: 'always' }));
  const s = Math.max(0, Math.round(seconds));
  if (s < 5) return t('common.justNow');
  if (s < 45) return f.format(-s, 'second');
  const m = Math.round(s / 60);
  if (m < 60) return f.format(-m, 'minute');
  const hr = Math.round(m / 60);
  if (hr < 36) return f.format(-hr, 'hour');
  return f.format(-Math.round(hr / 24), 'day');
}

// date formats a Date with Intl.DateTimeFormat options.
export function date(d, opts) {
  return intl('date', opts, () => new Intl.DateTimeFormat(current, opts)).format(d);
}

// list joins words the locale's way: "a and b" or "a和b".
export function list(items) {
  return intl('list', null, () => new Intl.ListFormat(current, { style: 'long', type: 'conjunction' })).format(items);
}
