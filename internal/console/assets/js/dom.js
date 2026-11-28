// DOM helpers. Every piece of data becomes a text node or an attribute
// value; nothing is ever parsed as markup.

const SAFE_URL = /^(https:\/\/github\.com\/|#\/)/;

// h(tag, props, ...children): props.class, props.href (GitHub or in-app
// links only), props.on: {event: fn}, props.style: {property: value}, any other key is set as an attribute.
export function h(tag, props, ...children) {
  const el = document.createElement(tag);
  if (props) {
    for (const [k, v] of Object.entries(props)) {
      if (v === undefined || v === null || v === false) continue;
      if (k === 'class') el.className = v;
      else if (k === 'on') for (const [ev, fn] of Object.entries(v)) el.addEventListener(ev, fn);
      // Inline style goes through the CSSOM: the page's CSP allows no
      // style attributes.
      else if (k === 'style') for (const [prop, val] of Object.entries(v)) el.style.setProperty(prop, String(val));
      else if (k === 'href') {
        if (SAFE_URL.test(String(v))) el.setAttribute('href', String(v));
      } else if (k === 'value') el.value = v;
      else if (k === 'checked' || k === 'disabled' || k === 'readOnly' || k === 'selected') el[k] = Boolean(v);
      else el.setAttribute(k, v === true ? '' : String(v));
    }
    if (tag === 'a' && props.href && /^https:/.test(props.href)) {
      el.setAttribute('target', '_blank');
      el.setAttribute('rel', 'noopener noreferrer');
    }
  }
  append(el, children);
  return el;
}

function append(el, children) {
  for (const c of children) {
    if (c === null || c === undefined || c === false) continue;
    if (Array.isArray(c)) append(el, c);
    else if (c instanceof Node) el.appendChild(c);
    else el.appendChild(document.createTextNode(String(c)));
  }
}

export function clear(el, ...children) {
  el.replaceChildren();
  append(el, children);
  return el;
}

export function text(s) {
  return document.createTextNode(s == null ? '' : String(s));
}
