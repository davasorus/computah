// The browser sends `?token=` once. The server exchanges it for an
// HttpOnly cookie, then redirects to a clean URL. Subsequent same-origin
// requests carry the cookie automatically, so the secret does not stay in
// the address bar, history, or EventSource URL.
//
// The HttpOnly cookie also protects the token from page scripts. The page
// gets only the separate CSRF and control tokens, and API calls rely on
// the cookie plus those headers.
'use strict';

const C = globalThis.Computah;

function meta(name) {
  const node = document.querySelector('meta[name="' + name + '"]');
  return node ? node.getAttribute('content') || '' : '';
}

C.csrfToken = meta('csrf-token');
C.controlToken = meta('dash-control-token');
C.dashToken = meta('dash-token');
if (!C.dashToken) {
  C.dashToken = new URLSearchParams(window.location.search).get('token') || '';
}

C.authHeaders = function authHeaders(extra) {
  const headers = { 'X-CSRF-Token': C.csrfToken, 'X-Dash-Token': C.dashToken };
  if (extra) Object.assign(headers, extra);
  return headers;
};

C.apiURL = function apiURL(path) {
  const url = new URL(path, window.location.origin);
  if (C.dashToken) url.searchParams.set('token', C.dashToken);
  return url.pathname + url.search;
};

function num(value) {
  return value == null ? '—' : String(value).replace(/\B(?=(\d{3})+(?!\d))/g, ',');
}

function updateComposer(canSubmit) {
  const composer = document.getElementById('composer');
  const promptInput = document.getElementById('prompt');
  composer.style.display = canSubmit ? 'flex' : 'none';
  promptInput.setAttribute('aria-label', 'Prompt for the agent');
  composer.querySelector('button[type="submit"]').setAttribute('aria-label', 'Send prompt');
}

C.refreshState = function refreshState() {
  fetch('/api/state', { headers: C.authHeaders() }).then(function (response) {
    if (!response.ok) throw new Error('state unavailable');
    return response.json();
  }).then(function (data) {
    const stats = data.stats || {};
    document.getElementById('s-req').textContent = num(stats.requests);
    document.getElementById('s-prompt').textContent = num(stats.prompt_tk);
    document.getElementById('s-think').textContent = num(stats.think_tk);
    document.getElementById('s-gen').textContent = num(stats.gen_tk);
    document.getElementById('s-ttfb').textContent = stats.last_ttfb_ms ? (stats.last_ttfb_ms / 1000).toFixed(1) + 's' : '—';
    updateComposer(!!data.can_submit);
    C.renderTodos(data.todos);
    // Turn advance may update live state. A state snapshot from another
    // session must not overwrite the controller's model in the UI.
    if (C.viewingSession && C.viewingSession() !== null) return;
    C.applyState(data);
    const model = document.getElementById('model');
    if (model && data.model) model.textContent = data.model;
    if (data.dropped_events) {
      document.getElementById('conn').title = data.dropped_events + ' events dropped';
    }
  }).catch(function () {});
};

const composer = document.getElementById('composer');
const promptInput = document.getElementById('prompt');

composer.addEventListener('submit', function (event) {
  event.preventDefault();
  const text = promptInput.value.trim();
  if (!text) return;
  const button = composer.querySelector('button[type="submit"]');
  button.disabled = true;
  fetch('/api/submit', {
    method: 'POST',
    headers: C.authHeaders({ 'Content-Type': 'application/json' }),
    body: JSON.stringify({ text: text })
  }).then(function (response) {
    if (response.ok) {
      promptInput.value = '';
      return;
    }
    return response.text().then(function (body) {
      C.add({ kind: 'error', text: 'submit failed: ' + body, time: '' });
    });
  }).catch(function () {
    C.add({ kind: 'error', text: 'submit failed: network', time: '' });
  }).finally(function () {
    button.disabled = false;
  });
});

promptInput.addEventListener('keydown', function (event) {
  if (event.key === 'Enter' && !event.shiftKey) {
    event.preventDefault();
    composer.requestSubmit();
  }
});

document.getElementById('cancel').addEventListener('click', function () { C.cancel(); });
document.getElementById('compact').addEventListener('click', function () {
  C.control('compact', {}, C.refreshState);
});
document.getElementById('new-session').addEventListener('click', function () {
  C.control('new_session', {}, function () {
    C.showLive();
    C.refreshState();
  });
});
document.getElementById('model').addEventListener('click', function () {
  const next = window.prompt('Model id:');
  if (next) C.control('model', { model: next }, C.refreshState);
});
document.getElementById('rail-toggle').addEventListener('click', function () {
  document.body.classList.toggle('rail-open');
});
document.addEventListener('keydown', function (event) {
  if (event.key === 'Escape') document.body.classList.remove('rail-open');
});

C.initStream();
C.initSessions(document.getElementById('feed'));
C.connect();
C.refreshState();
setInterval(C.refreshState, 2000);
setInterval(C.refreshSessions, 5000);
