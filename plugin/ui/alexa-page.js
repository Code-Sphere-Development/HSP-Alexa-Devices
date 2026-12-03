// @ts-nocheck -- plain browser JS served as-is by the core
// alexa-page: the Alexa devices of this system (overview, test announcement,
// remove) and, inside the "Gerät hinzufügen" dialog, the sign-in to Amazon with
// the choice of devices (alexa-add-page). The page runs in a sandboxed iframe:
// no <form>, no fetch of /api, texts via window.smarthome.t. DOM is built with
// createElement/textContent only. The password is sent with the login action
// only and dropped from the page right away.
const PLUGIN_ID = 'alexadevices';
const REFRESH_MS = 10000;

// --- texts ---------------------------------------------------------------------
// Inside the sandbox frame of market plugins the page has an opaque origin: it
// cannot fetch /api and cannot submit forms. Texts therefore come from
// window.smarthome.t (the bridge knows the plugin's translations); only
// outside the sandbox the config-schema endpoint is the fallback.

let texts = {};

async function loadTexts() {
  if (window.origin === 'null') return; // sandboxed: no fetch of /api possible
  try {
    const res = await fetch(`/api/v1/admin/plugins/${PLUGIN_ID}/config-schema`, { credentials: 'same-origin' });
    if (!res.ok) return;
    const tr = (await res.json()).translations || {};
    const lang = (document.documentElement.lang || 'de').slice(0, 2);
    texts = { ...(tr.de || {}), ...(tr[lang] || {}) };
  } catch {
    texts = {};
  }
}

/** The text for key, or undefined if neither the bridge nor the fallback knows it. */
function lookup(key) {
  const t = window.smarthome && window.smarthome.t;
  if (typeof t === 'function') {
    const v = t(key);
    if (typeof v === 'string' && v !== '' && v !== key) return v;
  }
  return texts[key];
}

function tr(key, params) {
  let msg = lookup(key);
  if (msg === undefined) msg = key;
  if (params) msg = msg.replace(/\{(\w+)\}/g, (whole, name) => (name in params ? String(params[name]) : whole));
  return msg;
}

const call = (action, payload) => window.smarthome.pluginAction(PLUGIN_ID, action, payload || {});

/** The plugin's own error code ("plugin_duplicate" -> "duplicate"). */
function errorCode(e) {
  const code = e && e.code ? String(e.code) : '';
  return code.startsWith('plugin_') ? code.slice('plugin_'.length) : code;
}

function errorText(e) {
  const code = errorCode(e);
  const known = code ? lookup(`alexadevices.err.${code}`) : undefined;
  if (known !== undefined) return known;
  return e && e.message ? e.message : String(e);
}


/** The country codes the plugin knows, in the order of the select. */
const COUNTRIES = ['au', 'br', 'ca', 'de', 'es', 'fr', 'in', 'it', 'jp', 'mx', 'nl', 'uk', 'us'];

const validEmail = (s) => /^[^\s@]+@[^\s@]+$/.test(s) && s.length <= 254;
const normalizeOTP = (s) => String(s).replace(/[\s-]/g, '');

// --- DOM -----------------------------------------------------------------------

function el(tag, props = {}, ...children) {
  const node = document.createElement(tag);
  Object.assign(node, props);
  node.append(...children);
  return node;
}

function button(label, onClick, className = '') {
  const b = el('button', { type: 'button', textContent: label, className });
  b.addEventListener('click', onClick);
  return b;
}

const style = `
  :host { display: block; padding: 1rem; font-family: inherit; }
  h2 { margin: 0 0 .75rem; font-size: 1.25rem; }
  h3 { margin: 1rem 0 .5rem; font-size: 1rem; }

  section { border: 1px solid var(--color-border, #8884); border-radius: .5rem; padding: .75rem; margin-block: .75rem; }
  .row { display: flex; flex-wrap: wrap; gap: .5rem; align-items: center; }
  .meta { color: var(--color-text-muted, #888); font-size: .85rem; }
  .error { color: var(--color-problem, #c00); }
  .ok { color: var(--color-accent, #080); }
  .notice { border: 1px solid var(--color-warn, #b80); border-radius: .5rem; padding: .6rem .75rem; background: color-mix(in srgb, var(--color-warn, #b80) 15%, transparent); }
  .table-wrap { overflow-x: auto; }
  table { border-collapse: collapse; width: 100%; }
  th, td { text-align: left; padding: .35rem .6rem; border-bottom: 1px solid var(--color-border, #8883); white-space: nowrap; }
  td.actions { display: flex; gap: .5rem; align-items: center; }
  details { margin-block: .75rem; }
  summary { cursor: pointer; font-weight: 600; margin-bottom: .5rem; }
  label.field { display: grid; gap: .35rem; margin-block: .6rem; max-width: 28rem; }
  /* Same look as the app's controls: the theme tokens reach into the shadow DOM. */
  input, select {
    font: inherit; padding: var(--space-2, .5rem) var(--space-3, .75rem); min-height: var(--control-height, 2.5rem); box-sizing: border-box;
    border-radius: var(--radius-m, .625rem); border: 1px solid var(--color-border, #8884);
    background: var(--color-surface-raised, #fff); color: var(--color-text, inherit); max-width: 100%;
  }
  input[aria-invalid="true"] { border-color: var(--color-problem, #c00); }
  input:focus-visible, select:focus-visible { outline: 2px solid var(--color-accent, #0c625c); outline-offset: 1px; }
  button {
    font: inherit; font-weight: 600; cursor: pointer; padding: var(--space-1, .25rem) var(--space-3, .75rem); min-height: 2rem;
    border-radius: var(--radius-m, .625rem); border: 1px solid var(--color-border, #8884);
    background: var(--color-surface-raised, #fff); color: var(--color-text, inherit);
  }
  button:hover:not(:disabled) { border-color: color-mix(in srgb, var(--color-text, #000) 30%, var(--color-border, #8884)); }
  button:focus-visible { outline: 2px solid var(--color-accent, #0c625c); outline-offset: 2px; }
  button:disabled { opacity: .55; cursor: default; }
  button.primary, button.danger { min-height: var(--control-height, 2.5rem); padding-inline: var(--space-4, 1rem); border-color: transparent; }
  button.primary { background: var(--color-accent, #0c625c); color: var(--color-accent-text, #fff); }
  button.danger { background: var(--color-problem, #c0392b); color: #fff; }
`;

function messageNodes(message) {
  if (!message) return [];
  return [el('p', { className: message.kind, role: message.kind === 'error' ? 'alert' : 'status', textContent: message.text })];
}


function sortByName(list) {
  const collator = new Intl.Collator(undefined, { sensitivity: 'base', numeric: true });
  return [...list].sort((a, b) => collator.compare(a.name, b.name) || (a.serial < b.serial ? -1 : 1));
}

function onlineText(d) {
  if (d.online === null || d.online === undefined) return tr('alexadevices.ui.online.unknown');
  return tr(d.online ? 'alexadevices.ui.online.yes' : 'alexadevices.ui.online.no');
}

const healthText = (h) => tr(`alexadevices.ui.health.${h === '' ? 'unknown' : h}`);

class AlexaPage extends HTMLElement {
  data = null; // {accounts}
  message = null;
  confirm = null; // serial waiting for the removal confirmation
  speak = { serial: '', text: '' };
  busy = false;

  async connectedCallback() {
    this.attachShadow({ mode: 'open' });
    await loadTexts();
    await this.refresh();
    this.timer = setInterval(() => this.refresh(true), REFRESH_MS);
  }

  disconnectedCallback() {
    clearInterval(this.timer);
  }

  async refresh(quiet = false) {
    if (quiet && (this.confirm !== null || this.speak.text !== '')) return; // do not rebuild under the user's hands
    try {
      this.data = await call('list');
      if (!quiet) this.message = this.message && this.message.kind === 'ok' ? this.message : null;
    } catch (e) {
      if (!quiet) this.message = { kind: 'error', text: `${tr('alexadevices.ui.error')}: ${errorText(e)}` };
    }
    this.render();
  }

  accounts() {
    return this.data ? this.data.accounts : [];
  }

  render() {
    const parts = [el('style', { textContent: style }), el('p', { className: 'notice', textContent: tr('alexadevices.ui.unofficial') }),
      ...messageNodes(this.message)];
    const accts = this.accounts();
    if (this.data && accts.length === 0) parts.push(el('p', { className: 'meta', textContent: tr('alexadevices.ui.empty') }));
    for (const a of accts) parts.push(this.accountSection(a));
    if (accts.some((a) => a.devices.length > 0)) parts.push(this.speakSection(accts));
    parts.push(el('p', {}, button(tr('alexadevices.ui.refresh'), () => this.refresh())));
    this.shadowRoot.replaceChildren(...parts);
  }

  accountSection(a) {
    const th = (k) => el('th', { textContent: tr(k) });
    const rows = sortByName(a.devices).map((d) => el('tr', {}, el('td', { textContent: d.name }), el('td', { className: 'meta', textContent: d.type }),
      el('td', { textContent: onlineText(d) }), el('td', { className: 'actions' }, ...this.actionsOf(a, d))));
    return el('section', {},
      el('h3', { textContent: `${tr('alexadevices.ui.account')}: ${a.email} (${a.country.toUpperCase()})` }),
      el('p', { className: a.health === 'login_required' || a.health === 'cloud_unreachable' ? 'error' : 'meta', textContent: healthText(a.health) }),
      el('div', { className: 'table-wrap' }, el('table', {},
        el('thead', {}, el('tr', {}, th('alexadevices.ui.col.name'), th('alexadevices.ui.col.type'), th('alexadevices.ui.col.online'), el('th'))),
        el('tbody', {}, ...rows))));
  }

  actionsOf(a, d) {
    if (this.confirm === d.serial) {
      return [el('span', { textContent: tr('alexadevices.ui.remove_confirm', { name: d.name }) }),
        button(tr('alexadevices.ui.remove_yes'), () => this.remove(a, d), 'danger'),
        button(tr('alexadevices.ui.remove_no'), () => { this.confirm = null; this.render(); })];
    }
    return [button(tr('alexadevices.ui.remove'), () => { this.confirm = d.serial; this.render(); })];
  }

  speakSection(accts) {
    const devices = sortByName(accts.flatMap((a) => a.devices));
    if (!devices.some((d) => d.serial === this.speak.serial)) this.speak.serial = devices[0].serial;
    const select = el('select', { id: 'speak-device' }, ...devices.map((d) => el('option', { value: d.serial, textContent: d.name, selected: d.serial === this.speak.serial })));
    select.addEventListener('change', () => { this.speak.serial = select.value; });
    const input = el('input', { id: 'speak-text', type: 'text', value: this.speak.text, maxLength: 250, autocomplete: 'off', placeholder: tr('alexadevices.ui.speak_text_placeholder') });
    input.addEventListener('input', () => { this.speak.text = input.value; });
    input.addEventListener('keydown', (ev) => { if (ev.key === 'Enter') { ev.preventDefault(); this.say(devices); } });
    const send = button(tr('alexadevices.ui.speak_send'), () => this.say(devices), 'primary');
    send.disabled = this.busy;
    return el('section', {}, el('h3', { textContent: tr('alexadevices.ui.speak_title') }),
      el('label', { className: 'field', htmlFor: 'speak-device' }, el('span', { className: 'meta', textContent: tr('alexadevices.ui.speak_device') }), select),
      el('label', { className: 'field', htmlFor: 'speak-text' }, el('span', { className: 'meta', textContent: tr('alexadevices.ui.speak_text') }), input),
      el('div', { className: 'row' }, send));
  }

  async say(devices) {
    const text = this.speak.text.trim();
    if (this.busy || text === '') return;
    this.busy = true;
    this.message = null;
    const dev = devices.find((d) => d.serial === this.speak.serial);
    try {
      await call('speak', { serial: this.speak.serial, text });
      this.message = { kind: 'ok', text: tr('alexadevices.ui.spoken', { name: dev ? dev.name : '' }) };
      this.speak.text = '';
    } catch (e) {
      this.message = { kind: 'error', text: errorText(e) };
    }
    this.busy = false;
    this.render();
  }

  async remove(a, d) {
    this.confirm = null;
    this.message = null;
    try {
      await call('remove', { account: a.id, serial: d.serial });
      this.message = { kind: 'ok', text: tr('alexadevices.ui.removed', { name: d.name }) };
    } catch (e) {
      this.message = { kind: 'error', text: errorText(e) };
    }
    await this.refresh(true);
  }
}

if (!customElements.get('alexa-page')) customElements.define('alexa-page', AlexaPage);

/**
 * The "Gerät hinzufügen" dialog: sign in (country, email, password), then the
 * one-time code if Amazon asks for it, then the choice of devices. No <form>:
 * the sandbox frame does not allow submitting, so buttons and Enter call the
 * step directly.
 */
class AlexaAddPage extends HTMLElement {
  step = 'login'; // login | otp | pick
  values = { country: 'de', email: '', password: '', otp: '' };
  shown = {};
  busy = false;
  message = null;
  session = '';
  devices = [];
  chosen = new Set();
  accounts = [];

  async connectedCallback() {
    this.attachShadow({ mode: 'open' });
    await loadTexts();
    try {
      this.accounts = (await call('list')).accounts;
    } catch {
      this.accounts = [];
    }
    this.render();
  }

  field(name, labelKey, props = {}) {
    const id = `f-${name}`;
    const input = props.options
      ? el('select', { id }, ...props.options.map((o) => el('option', { value: o, textContent: o.toUpperCase(), selected: o === this.values[name] })))
      : el('input', { id, type: 'text', value: this.values[name], autocomplete: 'off', spellcheck: false, ...props });
    input.disabled = this.busy;
    const err = this.shown[name];
    if (err) input.setAttribute('aria-invalid', 'true');
    const kids = [el('span', { className: 'meta', textContent: tr(labelKey) }), input];
    if (err) kids.push(el('span', { className: 'error', role: 'alert', textContent: err }));
    const update = () => {
      this.values[name] = input.value;
      if (this.shown[name]) {
        this.shown[name] = this.check()[name];
        if (!this.shown[name]) { input.removeAttribute('aria-invalid'); const n = input.parentNode.querySelector('.error'); if (n) n.remove(); }
      }
    };
    input.addEventListener('input', update);
    input.addEventListener('change', update);
    input.addEventListener('keydown', (ev) => { if (ev.key === 'Enter') { ev.preventDefault(); this.submit(); } });
    return el('label', { className: 'field', htmlFor: id }, ...kids);
  }

  /** Error text per field of the current step (empty object: valid). */
  check() {
    const v = this.values;
    const errors = {};
    if (this.step === 'login') {
      if (!validEmail(v.email.trim())) errors.email = tr('alexadevices.val.email');
      if (v.password === '') errors.password = tr('alexadevices.val.password');
    } else if (this.step === 'otp') {
      if (!/^\d{4,8}$/.test(normalizeOTP(v.otp))) errors.otp = tr('alexadevices.val.otp');
    }
    return errors;
  }

  render() {
    const parts = [el('style', { textContent: style }), el('p', { className: 'notice', textContent: tr('alexadevices.ui.unofficial') }),
      ...messageNodes(this.message)];
    const submitLabel = (key) => tr(this.busy ? 'alexadevices.add.busy' : key);
    if (this.step === 'login') {
      parts.push(el('p', { className: 'meta', textContent: tr('alexadevices.add.intro') }),
        this.field('country', 'alexadevices.add.country', { options: COUNTRIES }),
        this.field('email', 'alexadevices.add.email', { placeholder: 'name@example.com', inputMode: 'email' }),
        this.field('password', 'alexadevices.add.password', { type: 'password', autocomplete: 'off' }),
        el('div', { className: 'row' }, this.submitButton(submitLabel('alexadevices.add.login'))));
      parts.push(...this.existingSection());
    } else if (this.step === 'otp') {
      parts.push(el('p', { className: 'meta', textContent: tr('alexadevices.add.otp_intro') }),
        this.field('otp', 'alexadevices.add.otp', { inputMode: 'numeric', maxLength: 12 }),
        el('div', { className: 'row' }, this.submitButton(submitLabel('alexadevices.add.otp_send'))));
    } else {
      parts.push(...this.pickSection());
    }
    this.shadowRoot.replaceChildren(...parts);
  }

  submitButton(label) {
    const b = button(label, () => this.submit(), 'primary');
    b.disabled = this.busy;
    return b;
  }

  existingSection() {
    if (this.accounts.length === 0) return [];
    return [el('h3', { textContent: tr('alexadevices.add.existing') }),
      ...this.accounts.map((a) => el('p', { className: 'row' }, el('span', { textContent: `${a.email} (${a.country.toUpperCase()})` }),
        button(tr('alexadevices.add.existing_show'), () => this.showAccount(a))))];
  }

  pickSection() {
    const list = sortByName(this.devices);
    const items = list.map((d) => {
      const box = el('input', { type: 'checkbox', id: `d-${d.serial}`, checked: this.chosen.has(d.serial), disabled: d.added });
      box.addEventListener('change', () => { if (box.checked) this.chosen.add(d.serial); else this.chosen.delete(d.serial); });
      const label = d.added ? `${d.name} (${tr('alexadevices.add.already')})` : `${d.name} – ${onlineText(d)}`;
      return el('p', { className: 'row' }, box, el('label', { htmlFor: `d-${d.serial}`, textContent: label }));
    });
    const out = [el('h3', { textContent: tr('alexadevices.add.pick') })];
    if (list.length === 0) out.push(el('p', { className: 'meta', textContent: tr('alexadevices.add.none') }));
    else out.push(...items, el('div', { className: 'row' }, this.submitButton(tr(this.busy ? 'alexadevices.add.busy' : 'alexadevices.add.submit'))));
    return out;
  }

  async showAccount(a) {
    this.busy = true;
    this.message = null;
    this.render();
    try {
      const res = await call('devices', { account: a.id });
      this.session = res.session;
      this.devices = res.devices;
      this.chosen = new Set();
      this.step = 'pick';
    } catch (e) {
      this.message = { kind: 'error', text: errorText(e) };
    }
    this.busy = false;
    this.render();
  }

  async submit() {
    if (this.busy) return;
    this.message = null;
    if (this.step === 'pick') return this.add();
    this.shown = this.check();
    if (Object.keys(this.shown).length > 0) {
      this.message = { kind: 'error', text: tr('alexadevices.add.fix') };
      this.render();
      return;
    }
    this.busy = true;
    this.render();
    try {
      const res = this.step === 'login'
        ? await call('login_start', { country: this.values.country, email: this.values.email.trim(), password: this.values.password })
        : await call('login_otp', { session: this.session, code: normalizeOTP(this.values.otp) });
      this.values.password = ''; // never kept longer than the call
      this.session = res.session;
      if (res.status === 'otp_required') {
        this.step = 'otp';
        this.values.otp = '';
      } else {
        this.devices = res.devices;
        this.chosen = new Set();
        this.step = 'pick';
      }
      this.shown = {};
    } catch (e) {
      this.values.password = '';
      this.message = { kind: 'error', text: errorText(e) };
      if (this.step === 'otp' && errorCode(e) !== 'bad_otp') this.step = 'login'; // the sign-in is gone
    }
    this.busy = false;
    this.render();
  }

  async add() {
    if (this.chosen.size === 0) {
      this.message = { kind: 'error', text: tr('alexadevices.add.select_one') };
      this.render();
      return;
    }
    this.busy = true;
    this.render();
    try {
      const res = await call('add', { session: this.session, serials: [...this.chosen] });
      this.message = { kind: 'ok', text: tr('alexadevices.add.success', { count: res.added }) };
      this.step = 'login';
      this.session = '';
      this.devices = [];
      this.chosen = new Set();
      try {
        this.accounts = (await call('list')).accounts;
      } catch {
        /* the list is only a convenience */
      }
    } catch (e) {
      this.message = { kind: 'error', text: errorText(e) };
    }
    this.busy = false;
    this.render();
  }
}

if (!customElements.get('alexa-add-page')) customElements.define('alexa-add-page', AlexaAddPage);
