'use strict';

// Exercise the actual inline login script without a browser, CDN, or network.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const vm = require('node:vm');

const root = path.resolve(__dirname, '..');
const source = fs.readFileSync(path.join(root, 'web/admin/index.html'), 'utf8');
const inlineScript = [...source.matchAll(/<script>([\s\S]*?)<\/script>/g)].at(-1)?.[1];
assert.ok(inlineScript, 'the admin page must contain its inline application script');

const defaultConfig = {
  captcha_enabled: true, captcha_provider: 'cap', captcha_normal_provider: 'cap',
  cap_api_endpoint: '/cap/test-site/', cf_enabled: true, cf_site_key: 'test-turnstile-site',
};

function deferred() {
  let resolve;
  const promise = new Promise(done => { resolve = done; });
  return { promise, resolve };
}

function fixture(options = {}) {
  const elements = new Map();
  const mountedCallbacks = [];
  const requests = [];
  const renders = [];
  const removedWidgets = [];
  let state, mounted = false, domScheduled = false, currentWidgetKey = '';
  let configIndex = 0, loginIndex = 0;

  class Element {
    constructor(tagName) {
      this.tagName = tagName; this.id = ''; this.dataset = {}; this.style = {};
      this.attributes = {}; this.listeners = new Map(); this.children = [];
    }
    setAttribute(name, value) { this.attributes[name] = String(value); }
    getAttribute(name) { return this.attributes[name] ?? null; }
    addEventListener(name, callback) {
      if (!this.listeners.has(name)) this.listeners.set(name, []);
      this.listeners.get(name).push(callback);
    }
    dispatch(name, detail) {
      for (const callback of this.listeners.get(name) || []) callback({ type: name, detail });
    }
    appendChild(child) { this.children.push(child); child.parentNode = this; if (child.id) elements.set(child.id, child); return child; }
    remove() { if (elements.get(this.id) === this) elements.delete(this.id); }
    querySelector() { return null; }
  }

  function renderDOM() {
    domScheduled = false;
    if (!mounted || !state) return;
    const visible = !state.isLogin.value && state.adminCaptchaRequired.value &&
      (!state.adminCaptchaReady || state.adminCaptchaReady.value);
    const provider = state.adminCaptchaProvider.value;
    const key = visible ? provider + ':' + state.adminCaptchaEpoch.value : '';
    if (key === currentWidgetKey) return;
    elements.delete('admin-cap-widget'); elements.delete('admin-cf-widget');
    currentWidgetKey = key;
    if (visible) {
      const element = new Element(provider === 'cap' ? 'cap-widget' : 'div');
      element.id = provider === 'cap' ? 'admin-cap-widget' : 'admin-cf-widget';
      elements.set(element.id, element);
    }
  }
  function scheduleDOM() {
    if (!mounted || domScheduled) return;
    domScheduled = true;
    queueMicrotask(renderDOM);
  }
  const Vue = {
    ref(initial) {
      let value = initial;
      return { get value() { return value; }, set value(next) { value = next; scheduleDOM(); } };
    },
    reactive(value) { return value; },
    computed(callback) { return { get value() { return callback(); } }; },
    nextTick(callback) { return Promise.resolve().then(() => { renderDOM(); return callback?.(); }); },
    onMounted(callback) { mountedCallbacks.push(callback); },
    createApp(component) {
      const app = {
        use() { return app; },
        mount() {
          state = component.setup(); mounted = true; renderDOM();
          for (const callback of mountedCallbacks) callback();
          return state;
        },
      };
      return app;
    },
  };
  const storage = new Map();
  const mediaQuery = { matches: false, addEventListener() {} };
  const document = {
    documentElement: new Element('html'), body: new Element('body'), head: new Element('head'),
    createElement(tagName) { return new Element(tagName); },
    getElementById(id) { return elements.get(id) || null; },
    querySelector() { return null; },
  };
  const turnstile = {
    render(element, callbacks) {
      assert.equal(elements.get('admin-cf-widget'), element, 'render must target the current mounted widget');
      const id = 'test-widget-' + renders.length;
      renders.push({ id, element, callbacks });
      return id;
    },
    remove(id) { removedWidgets.push(id); },
  };
  const window = { location: { pathname: '/active12/' }, matchMedia: () => mediaQuery };
  if (options.turnstile !== false) window.turnstile = turnstile;
  const response = (status, body) => ({ ok: status >= 200 && status < 300, status, json: async () => body });
  const context = vm.createContext({
    Vue, document, window, ElementPlus: { ElMessage: { success() {}, error() {} }, ElMessageBox: {} },
    localStorage: { getItem: key => storage.get(key) ?? null, setItem: (key, value) => storage.set(key, value) },
    matchMedia: () => mediaQuery, navigator: {}, location: window.location, setTimeout, clearTimeout,
    fetch: async (url, init = {}) => {
      const request = { url, method: init.method || 'GET', body: init.body ? JSON.parse(init.body) : null };
      requests.push(request);
      if (url === '/api/config') {
        const config = typeof options.config === 'function' ? await options.config(configIndex++) :
          (Array.isArray(options.config) ? options.config[Math.min(configIndex++, options.config.length - 1)] : options.config);
        return response(200, { data: config || defaultConfig });
      }
      if (url.endsWith('/api/login-state')) return response(200, { data: { totp_required: !!options.totp } });
      if (url.endsWith('/api/login')) {
        let reply = typeof options.login === 'function' ? await options.login(request, loginIndex++) :
          (options.login || [])[loginIndex++];
        reply ||= { status: 200, body: { data: {} } };
        if (reply instanceof Error) throw reply;
        return response(reply.status || 200, reply.body || { data: {} });
      }
      if (url.endsWith('/api/version')) return response(200, { data: { version: '1.5' } });
      return response(200, { data: {} });
    },
  });
  vm.runInContext(inlineScript, context, { filename: 'web/admin/index.html' });
  return {
    get state() { return state; }, document, window, requests, renders, removedWidgets, turnstile,
    loginRequests: () => requests.filter(request => request.url.endsWith('/api/login')),
    cap: () => document.getElementById('admin-cap-widget'),
    async flush() { await new Promise(setImmediate); renderDOM(); },
    solveCap(token = 'cap-test-token') {
      const widget = document.getElementById('admin-cap-widget');
      assert.ok(widget, 'CAP widget must be mounted');
      assert.equal(widget.getAttribute('data-cap-api-endpoint'), '/cap/test-site/');
      widget.dispatch('solve', { token });
    },
  };
}

test('source and deployed admin pages stay identical', () => {
  assert.equal(fs.readFileSync(path.join(root, 'web/admin/dist/index.html'), 'utf8'), source);
  assert.match(source, /<cap-widget\b[^>]*:data-cap-api-endpoint="adminCapEndpoint"/, 'CAP endpoint must be bound before custom-element connection');
});

test('mounted configuration renders CAP and blocks login until solved', async () => {
  const f = fixture();
  await f.flush();
  assert.ok(f.cap());
  assert.equal(f.cap().getAttribute('data-cap-api-endpoint'), '/cap/test-site/');
  await f.state.doLogin();
  assert.equal(f.loginRequests().length, 0);
  assert.ok(f.state.le.value);
  f.solveCap();
  await f.state.doLogin();
  assert.equal(f.loginRequests().length, 1);
  assert.equal(f.loginRequests()[0].body.cap_token, 'cap-test-token');
  assert.equal(f.loginRequests()[0].body.cf_turnstile_response, '');
  assert.equal(f.state.isLogin.value, true);
});

test('first click waits for configuration and duplicate clicks cannot submit', async () => {
  const config = deferred();
  const f = fixture({ config: () => config.promise });
  const first = f.state.doLogin();
  const second = f.state.doLogin();
  assert.equal(f.state.loading.value, true);
  await f.flush();
  assert.equal(f.loginRequests().length, 0);
  config.resolve(defaultConfig);
  await Promise.all([first, second]);
  assert.equal(f.loginRequests().length, 0);
  assert.ok(f.cap());
});

test('server 428 mounts CAP and a newly solved token can complete login', async () => {
  const f = fixture({
    config: { ...defaultConfig, captcha_enabled: false },
    login: [{ status: 428, body: { error: 'captcha_required', captcha: { provider: 'cap', required: true } } }],
  });
  await f.flush();
  assert.equal(f.cap(), null);
  await f.state.doLogin();
  await f.flush();
  assert.equal(f.state.isLogin.value, false);
  assert.equal(f.state.adminCaptchaRequired.value, true);
  f.solveCap('after-428');
  await f.state.doLogin();
  assert.equal(f.loginRequests().length, 2);
  assert.equal(f.loginRequests()[1].body.cap_token, 'after-428');
  assert.equal(f.state.isLogin.value, true);
});

test('CAP reset invalidates a solved token before any request is made', async () => {
  const f = fixture();
  await f.flush();
  f.solveCap('expired-cap');
  f.cap().dispatch('reset');
  await f.state.doLogin();
  assert.equal(f.loginRequests().length, 0);
});

test('CAP errors replace the widget and ignore late callbacks from the old instance', async () => {
  const f = fixture();
  await f.flush();
  f.solveCap('invalid-cap');
  const old = f.cap();
  old.dispatch('error');
  await f.flush();
  assert.notEqual(f.cap(), old);
  old.dispatch('solve', { token: 'late-old-cap' });
  await f.state.doLogin();
  assert.equal(f.loginRequests().length, 0);
  f.solveCap('replacement-cap');
  await f.state.doLogin();
  assert.equal(f.loginRequests()[0].body.cap_token, 'replacement-cap');
});

test('401 after successful CAPTCHA verification consumes the token and requires a new solve', async () => {
  const f = fixture({ login: [{ status: 401, body: { error: 'invalid credentials' } }] });
  await f.flush();
  f.solveCap('consumed-cap');
  const old = f.cap();
  await f.state.doLogin();
  await f.flush();
  assert.notEqual(f.cap(), old);
  assert.equal(f.state.isLogin.value, false);
  await f.state.doLogin();
  assert.equal(f.loginRequests().length, 1);
  f.solveCap('fresh-cap');
  await f.state.doLogin();
  assert.equal(f.loginRequests()[1].body.cap_token, 'fresh-cap');
  assert.equal(f.state.isLogin.value, true);
});

test('403 captcha failure remounts CAP instead of reusing the rejected token', async () => {
  const f = fixture({ login: [{ status: 403, body: { error: 'captcha_failed', captcha: { provider: 'cap' } } }] });
  await f.flush();
  f.solveCap('rejected-cap');
  const old = f.cap();
  await f.state.doLogin();
  await f.flush();
  assert.notEqual(f.cap(), old);
  await f.state.doLogin();
  assert.equal(f.loginRequests().length, 1);
});

test('network failure after an actual POST invalidates the potentially consumed token', async () => {
  const f = fixture({ login: [new Error('network unavailable')] });
  await f.flush();
  f.solveCap('possibly-consumed-cap');
  const old = f.cap();
  await f.state.doLogin();
  await f.flush();
  assert.notEqual(f.cap(), old);
  assert.equal(f.state.isLogin.value, false);
  assert.match(f.state.le.value, /network unavailable/);
  old.dispatch('solve', { token: 'late-old-cap' });
  await f.state.doLogin();
  assert.equal(f.loginRequests().length, 1);
  f.solveCap('fresh-after-network-failure');
  await f.state.doLogin();
  assert.equal(f.loginRequests()[1].body.cap_token, 'fresh-after-network-failure');
});

test('428 escalation switches from CAP to Turnstile and submits only the new token', async () => {
  const f = fixture({ login: [{ status: 428, body: { error: 'captcha_escalation_required', captcha: { provider: 'turnstile' } } }] });
  await f.flush();
  f.solveCap('cap-before-escalation');
  const old = f.cap();
  await f.state.doLogin();
  await f.flush();
  assert.equal(f.cap(), null);
  assert.equal(f.state.adminCaptchaProvider.value, 'turnstile');
  assert.equal(f.state.adminCaptchaEscalated.value, true);
  assert.equal(f.renders.length, 1);
  assert.equal(f.renders[0].callbacks.sitekey, 'test-turnstile-site');
  old.dispatch('solve', { token: 'late-cap' });
  await f.state.doLogin();
  assert.equal(f.loginRequests().length, 1);
  f.renders[0].callbacks.callback('turnstile-after-escalation');
  await f.state.doLogin();
  assert.equal(f.loginRequests()[1].body.cap_token, '');
  assert.equal(f.loginRequests()[1].body.cf_turnstile_response, 'turnstile-after-escalation');
  assert.equal(f.state.isLogin.value, true);
});

test('expired Turnstile instances are removed and their late tokens are ignored', async () => {
  const f = fixture({ config: { ...defaultConfig, captcha_normal_provider: 'turnstile' } });
  await f.flush();
  const old = f.renders[0];
  old.callbacks.callback('expired-turnstile');
  old.callbacks['expired-callback']();
  await f.flush();
  assert.ok(f.removedWidgets.includes(old.id));
  assert.equal(f.renders.length, 2);
  old.callbacks.callback('late-turnstile');
  await f.state.doLogin();
  assert.equal(f.loginRequests().length, 0);
  f.renders[1].callbacks.callback('fresh-turnstile');
  await f.state.doLogin();
  assert.equal(f.loginRequests()[0].body.cf_turnstile_response, 'fresh-turnstile');
});

test('Turnstile error callback clears a previously solved token', async () => {
  const f = fixture({ config: { ...defaultConfig, captcha_normal_provider: 'turnstile' } });
  await f.flush();
  f.renders[0].callbacks.callback('failed-turnstile');
  f.renders[0].callbacks['error-callback']();
  await f.state.doLogin();
  assert.equal(f.loginRequests().length, 0);
});

test('repeated clicks while a login is pending send one POST', async () => {
  const pending = deferred();
  const f = fixture({ login: () => pending.promise });
  await f.flush();
  f.solveCap();
  const first = f.state.doLogin();
  await f.flush();
  const second = f.state.doLogin();
  assert.equal(f.loginRequests().length, 1);
  pending.resolve({ status: 200, body: { data: {} } });
  await Promise.all([first, second]);
  assert.equal(f.state.isLogin.value, true);
});

test('TOTP validation is preserved and the valid code accompanies CAPTCHA login', async () => {
  const f = fixture({ totp: true });
  await f.flush();
  f.solveCap('cap-with-totp');
  await f.state.doLogin();
  assert.equal(f.loginRequests().length, 0);
  f.state.lt.value = '123456';
  await f.state.doLogin();
  assert.equal(f.loginRequests()[0].body.totp, '123456');
  assert.equal(f.loginRequests()[0].body.cap_token, 'cap-with-totp');
});

test('a required CAPTCHA with missing endpoint refreshes configuration before rendering', async () => {
  const f = fixture({ config: [{ ...defaultConfig, cap_api_endpoint: '' }, defaultConfig] });
  await f.flush();
  assert.ok(f.requests.filter(request => request.url === '/api/config').length >= 2);
  assert.ok(f.cap());
  assert.equal(f.cap().getAttribute('data-cap-api-endpoint'), '/cap/test-site/');
});

test('persistently missing endpoint produces an error without a dead CAP widget or POST', async () => {
  const f = fixture({ config: { ...defaultConfig, cap_api_endpoint: '' } });
  await f.flush();
  await f.state.doLogin();
  assert.equal(f.cap(), null);
  assert.ok(f.state.le.value);
  assert.equal(f.loginRequests().length, 0);
});

test('disabled Turnstile falls back to CAP just as the backend does', async () => {
  const f = fixture({ config: { ...defaultConfig, captcha_normal_provider: 'turnstile', cf_enabled: false } });
  await f.flush();
  assert.equal(f.state.adminCaptchaProvider.value, 'cap');
  assert.ok(f.cap());
  assert.equal(f.renders.length, 0);
});

test('missing site key on server escalation leaves a clear error and no dead Turnstile widget', async () => {
  const f = fixture({
    config: { ...defaultConfig, captcha_enabled: false, cf_site_key: '' },
    login: [{ status: 428, body: { error: 'captcha_escalation_required', captcha: { provider: 'turnstile' } } }],
  });
  await f.flush();
  await f.state.doLogin();
  await f.flush();
  assert.equal(f.document.getElementById('admin-cf-widget'), null);
  assert.equal(f.renders.length, 0);
  assert.equal(f.state.adminCaptchaReady.value, false);
  assert.ok(f.state.le.value);
  await f.state.doLogin();
  assert.equal(f.loginRequests().length, 1);
});

test('lazy Turnstile loading after escalation renders the mounted challenge once', async () => {
  const f = fixture({
    turnstile: false,
    login: [{ status: 428, body: { error: 'captcha_escalation_required', captcha: { provider: 'turnstile' } } }],
  });
  await f.flush();
  f.solveCap('cap-before-script-loading');
  await f.state.doLogin();
  await f.flush();
  const script = f.document.getElementById('admin-turnstile-script');
  assert.ok(script);
  assert.equal(f.renders.length, 0);
  f.window.turnstile = f.turnstile;
  f.window.onAdminTurnstileReady();
  script.onload();
  assert.equal(f.renders.length, 1);
});

test('logout reloads changed security settings and discards the previous challenge', async () => {
  const f = fixture({ config: [defaultConfig, { ...defaultConfig, captcha_enabled: false }] });
  await f.flush();
  f.solveCap('first-login-cap');
  await f.state.doLogin();
  await f.state.doLogout();
  await f.flush();
  assert.equal(f.state.isLogin.value, false);
  assert.equal(f.state.adminCaptchaRequired.value, false);
  assert.equal(f.cap(), null);
  await f.state.doLogin();
  assert.equal(f.loginRequests().length, 2);
  assert.equal(f.loginRequests()[1].body.cap_token, '');
});

test('CAP script uses one fresh CDN fallback and stops after both loads fail', async () => {
  const f = fixture();
  await f.flush();
  const local = f.document.getElementById('admin-cap-widget-script');
  assert.ok(local);
  assert.equal(local.src, '/cap/assets/widget.js');
  local.onerror();
  const fallback = f.document.getElementById('admin-cap-widget-script');
  assert.ok(fallback);
  assert.notEqual(fallback, local, 'a failed module script must be replaced to retry execution');
  assert.equal(fallback.src, 'https://cdn.jsdelivr.net/npm/@cap.js/widget');
  assert.equal(f.document.head.children.filter(child => child.tagName === 'script').length, 2);
  fallback.onerror();
  await f.flush();
  assert.equal(f.document.getElementById('admin-cap-widget-script'), null);
  assert.match(f.state.le.value, /加载失败|failed to load/i);
  const appended = f.document.head.children.length;
  fallback.onerror?.();
  await f.flush();
  assert.equal(f.document.head.children.length, appended, 'failure must not trigger an endless script fallback loop');
  assert.equal(f.loginRequests().length, 0);
});

test('login retries failed CAP loading without replacing the widget or duplicating its listeners', async () => {
  const f = fixture();
  await f.flush();
  const widget = f.cap();
  const local = f.document.getElementById('admin-cap-widget-script');
  local.onerror();
  f.document.getElementById('admin-cap-widget-script').onerror();
  await f.flush();
  await f.state.doLogin();
  const retry = f.document.getElementById('admin-cap-widget-script');
  assert.ok(retry);
  assert.notEqual(retry, local);
  assert.equal(retry.src, '/cap/assets/widget.js');
  assert.equal(f.cap(), widget);
  for (const name of ['solve', 'reset', 'error']) assert.equal(widget.listeners.get(name)?.length, 1, name + ' must be bound once');
  assert.equal(f.loginRequests().length, 0);
  f.solveCap('cap-after-loader-retry');
  await f.state.doLogin();
  assert.equal(f.loginRequests().length, 1);
  assert.equal(f.loginRequests()[0].body.cap_token, 'cap-after-loader-retry');
  assert.equal(f.state.isLogin.value, true);
});
