import { totp } from './totp.js';

// ---- the API client --------------------------------------------------------
//
// The whole contract in one function: send the session cookie, and send the
// CSRF token in the X-CSRF-Token header on every unsafe request. The token
// comes from GET /auth/me and changes whenever the session is rotated (sign
// in, second factor, step-up), so it is taken from every response.

let csrf = '';
const logEl = document.getElementById('log');

function logLine(text) {
  logEl.textContent = text + '\n' + logEl.textContent;
}

async function api(path, { method = 'GET', body, noCSRF = false } = {}) {
  const headers = {};
  if (body) headers['Content-Type'] = 'application/json';
  const unsafe = method !== 'GET';
  if (unsafe && csrf && !noCSRF) headers['X-CSRF-Token'] = csrf;
  const res = await fetch(path, {
    method,
    credentials: 'same-origin', // the session cookie is HttpOnly: the page never sees it
    headers,
    body: body ? JSON.stringify(body) : undefined,
  });
  const doc = res.status === 204 ? null : await res.json().catch(() => null);
  const sent = headers['X-CSRF-Token'] ? ' [X-CSRF-Token sent]' : unsafe ? ' [no CSRF header]' : '';
  logLine(method + ' ' + path + sent + ' -> ' + res.status + (doc && doc.code ? ' ' + doc.code : ''));
  if (!res.ok) {
    throw Object.assign(new Error((doc && (doc.detail || doc.title)) || res.statusText), {
      status: res.status,
      code: doc && doc.code,
      retryAfter: res.headers.get('Retry-After'),
    });
  }
  const me = doc && (doc.csrf_token !== undefined ? doc : doc.me);
  if (me && me.csrf_token) csrf = me.csrf_token;
  return doc;
}

// Step-up: sensitive endpoints answer 401 reauth_required (needs the password
// again) or mfa_required (needs a fresh second factor). Ask, POST /auth/reauth,
// and retry once.
async function withStepUp(call) {
  try {
    return await call();
  } catch (e) {
    if (e.code === 'reauth_required') {
      await api('/auth/reauth', { method: 'POST', body: { password: await ask('Confirm your password', 'password') } });
    } else if (e.code === 'mfa_required') {
      await api('/auth/reauth', { method: 'POST', body: { code: await ask('Enter a current authentication code', 'text') } });
    } else {
      throw e;
    }
    return call();
  }
}

// ---- small DOM helpers (no innerHTML: nothing from the server is parsed as HTML) ----

function h(tag, attrs = {}, ...children) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (k.startsWith('on')) el.addEventListener(k.slice(2), v);
    else el.setAttribute(k, v);
  }
  el.append(...children);
  return el;
}

const app = document.getElementById('app');
function show(...nodes) { app.replaceChildren(...nodes); }
function errorText(e) { return e.code === 'rate_limited' ? e.message + ' (retry in ' + e.retryAfter + ' s)' : e.message; }

// A button or form handler that shows its error in the given element.
function guarded(errEl, fn) {
  return async (event) => {
    event.preventDefault();
    errEl.textContent = '';
    try { await fn(event); } catch (e) { errEl.textContent = errorText(e); }
  };
}

// ask shows a modal and resolves with what the user typed.
function ask(label, type) {
  return new Promise((resolve, reject) => {
    const input = h('input', { type, required: '', autocomplete: type === 'password' ? 'current-password' : 'one-time-code' });
    const dialog = h('dialog', {},
      h('form', { method: 'dialog' }, h('label', {}, label, input),
        h('button', {}, 'Continue'), h('button', { type: 'button', onclick: () => dialog.close('cancel') }, 'Cancel')));
    dialog.addEventListener('close', () => {
      dialog.remove();
      if (dialog.returnValue === 'cancel' || !input.value) reject(new Error('cancelled'));
      else resolve(input.value);
    });
    document.body.append(dialog);
    dialog.showModal();
    input.focus();
  });
}

// The demo authenticator remembers the secret in sessionStorage only so the
// page can sign in again after "Sign out". A real authenticator app does that.
const SECRET_KEY = 'authspa.demo-secret';

// ---- views -----------------------------------------------------------------

async function render() {
  const me = await api('/auth/me');
  if (!me.authenticated) return loginView();
  if (me.limited) return secondFactorView();
  return accountView(me);
}

function loginView() {
  const err = h('p', { class: 'error', role: 'alert' });
  const user = h('input', { name: 'username', value: 'alice', autocomplete: 'username', required: '' });
  const pass = h('input', { name: 'password', type: 'password', autocomplete: 'current-password', required: '' });
  show(
    h('form', { onsubmit: guarded(err, async () => {
        const doc = await api('/auth/login', { method: 'POST', body: { username: user.value, password: pass.value } });
        return doc.mfa_required ? secondFactorView() : render();
      }) },
      h('label', {}, 'Username', user), h('label', {}, 'Password', pass), h('button', {}, 'Sign in'), err),
    h('p', { class: 'note' }, 'Demo account: alice / correct horse battery staple'),
  );
}

// secondFactorView finishes a sign-in that is "limited": the password was right
// and the account has TOTP on, so the session may only do /login/2fa, /reauth and /logout.
function secondFactorView() {
  const err = h('p', { class: 'error', role: 'alert' });
  const code = h('input', { name: 'code', autocomplete: 'one-time-code', inputmode: 'numeric', required: '' });
  const recovery = h('input', { name: 'recovery', autocomplete: 'off' });
  const finish = (body) => guarded(err, async () => { await api('/auth/login/2fa', { method: 'POST', body }); await render(); });
  const demo = sessionStorage.getItem(SECRET_KEY);
  show(
    h('form', { onsubmit: (e) => finish({ code: code.value })(e) },
      h('p', {}, 'Enter the code from your authenticator app.'), h('label', {}, 'Code', code), h('button', {}, 'Verify'),
      demo ? h('button', { type: 'button', onclick: async () => { code.value = await totp(demo); } }, 'Fill in the demo authenticator code') : ''),
    h('form', { onsubmit: (e) => finish({ recovery_code: recovery.value })(e) },
      h('p', {}, 'Lost the device? Use one recovery code. Each works once.'),
      h('label', {}, 'Recovery code', recovery), h('button', {}, 'Use recovery code'), err),
    logoutButton(err),
  );
}

function logoutButton(err) {
  return h('button', { type: 'button', onclick: guarded(err, async () => { await api('/auth/logout', { method: 'POST' }); csrf = ''; await render(); }) }, 'Sign out');
}

function accountView(me) {
  const err = h('p', { class: 'error', role: 'alert' });
  const twofa = h('section');
  const notes = h('section');
  const codes = h('section');

  const refresh = async () => { csrf = (await api('/auth/me')).csrf_token; await render(); };

  // Two-factor: enroll -> confirm (shows recovery codes once) -> disable.
  if (me.two_factor_enabled) {
    twofa.append(
      h('p', {}, 'Two-factor authentication is on.'),
      h('button', { onclick: guarded(err, async () => {
        const doc = await withStepUp(() => api('/auth/2fa/recovery-codes', { method: 'POST' }));
        showCodes(codes, doc.recovery_codes);
      }) }, 'Replace recovery codes'),
      h('button', { onclick: guarded(err, async () => {
        await withStepUp(() => api('/auth/2fa/disable', { method: 'POST' }));
        sessionStorage.removeItem(SECRET_KEY);
        await refresh();
      }) }, 'Turn two-factor off'),
    );
  } else {
    twofa.append(h('p', {}, 'Two-factor authentication is off.'),
      h('button', { onclick: guarded(err, async () => enrollView(twofa, codes, err, refresh)) }, 'Turn two-factor on'));
  }

  const text = h('input', { name: 'text', required: '', maxlength: '200' });
  const reloadNotes = async () => {
    const { notes: list } = await api('/api/notes');
    notes.replaceChildren(h('h2', {}, 'Notes'), h('ul', {}, ...list.map((n) => h('li', {}, n))),
      h('form', { onsubmit: guarded(err, async () => { await api('/api/notes', { method: 'POST', body: { text: text.value } }); await reloadNotes(); }) },
        h('label', {}, 'New note', text), h('button', {}, 'Add')),
      h('button', { onclick: guarded(err, async () => { await api('/api/notes', { method: 'POST', body: { text: 'x' }, noCSRF: true }); }) },
        'POST without the CSRF header (expect 403)'));
  };

  show(
    h('p', {}, 'Signed in as ', h('strong', {}, me.user.name || me.user.username), ' with ', h('code', {}, me.permissions.map((p) => p.object + ':' + p.action).join(', '))),
    h('p', { class: 'note' }, 'CSRF token for unsafe requests: ', h('code', {}, csrf.slice(0, 8) + '…')),
    twofa, codes, notes, logoutButton(err), err,
  );
  reloadNotes().catch((e) => { err.textContent = errorText(e); });
}

async function enrollView(twofa, codes, err, refresh) {
  const { secret, otpauth_uri: uri } = await withStepUp(() => api('/auth/2fa/enroll', { method: 'POST' }));
  const code = h('input', { name: 'code', inputmode: 'numeric', autocomplete: 'one-time-code', required: '' });
  twofa.replaceChildren(
    h('p', {}, 'Add this secret to an authenticator app (or use the demo one below), then enter a code:'),
    h('p', {}, h('code', {}, secret)), h('p', { class: 'note' }, h('code', {}, uri)),
    h('form', { onsubmit: guarded(err, async () => {
      const doc = await api('/auth/2fa/confirm', { method: 'POST', body: { code: code.value } });
      sessionStorage.setItem(SECRET_KEY, secret);
      showCodes(codes, doc.recovery_codes);
      twofa.replaceChildren(h('p', {}, 'Two-factor authentication is on.'), h('button', { onclick: refresh }, 'Continue'));
    }) }, h('label', {}, 'Code', code), h('button', {}, 'Confirm'),
    h('button', { type: 'button', onclick: async () => { code.value = await totp(secret); } }, 'Fill in the demo authenticator code')),
  );
}

function showCodes(el, list) {
  el.replaceChildren(h('h2', {}, 'Recovery codes'),
    h('p', { class: 'note' }, 'Shown once. Each code signs you in once if you lose your device.'),
    h('ul', {}, ...list.map((c) => h('li', {}, h('code', {}, c)))));
}

render().catch((e) => show(h('p', { class: 'error' }, errorText(e))));
