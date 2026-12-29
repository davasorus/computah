// Session browser. Sessions render into a separate container so live SSE
// events cannot append to an archived transcript (WEB-7).
(function (global) {
  'use strict';
  var C = global.Computah = global.Computah || {};
  var viewingSession = null;
  var sessionFeed = null;
  var liveFeed = null;

  function sessionButton(label, className, onClick) {
    var button = C.el('button', className, label);
    button.type = 'button';
    button.addEventListener('click', onClick);
    return button;
  }

  function renderMessage(message) {
    var el = C.el;
    var role = String(message.role || '');
    var row = el('div', 'ev ' + (role === 'user' ? 'user' : role === 'tool' ? 'tool_done' : role === 'assistant' ? 'assistant' : 'line'));
    var body = el('span', 'b md');
    if (role === 'user') body.appendChild(el('span', 'glyph', '❯ '));
    if (role === 'tool') body.appendChild(el('span', 'glyph', '↳ '));
    body.appendChild(C.renderMarkdown(message.content || ''));
    (message.tool_calls || []).forEach(function (call) {
      var line = el('div', 'tool_call_line');
      line.appendChild(el('span', 'glyph', '⚙ '));
      line.appendChild(document.createTextNode(String(call.name || '') + '(' + String(call.arguments || '') + ')'));
      body.appendChild(line);
    });
    row.appendChild(body);
    return row;
  }

  function showSession(name) {
    viewingSession = name;
    C.setViewingSession(name);
    if (!sessionFeed) return;
    C.clear(sessionFeed);
    C.clear(liveFeed);
    sessionFeed.style.display = '';
    liveFeed.style.display = 'none';
    var status = C.el('div', 'ev status');
    var statusBody = C.el('span', 'b');
    statusBody.appendChild(C.el('span', 'glyph', '• '));
    statusBody.appendChild(document.createTextNode(
      'viewing session ' + name + ' (read-only) — choose Live to return'));
    status.appendChild(statusBody);
    sessionFeed.appendChild(status);
    fetch(C.apiURL('/api/session?name=' + encodeURIComponent(name)), { headers: C.authHeaders() })
      .then(function (response) {
        if (!response.ok) throw new Error('session unavailable');
        return response.json();
      }).then(function (data) {
        (data.messages || []).forEach(function (message) {
          sessionFeed.appendChild(renderMessage(message));
        });
      }).catch(function () {
        sessionFeed.appendChild(C.el('div', 'ev error', 'could not load session'));
      });
  }

  C.showLive = function showLive() {
    viewingSession = null;
    C.setViewingSession(null);
    if (!sessionFeed) return;
    C.clear(sessionFeed);
    sessionFeed.style.display = 'none';
    liveFeed.style.display = '';
    C.refreshSessions();
  };

  C.refreshSessions = function refreshSessions() {
    if (viewingSession !== null) return;
    fetch('/api/sessions', { headers: C.authHeaders() }).then(function (response) {
      if (!response.ok) throw new Error('sessions unavailable');
      return response.json();
    }).then(function (data) {
      var list = document.getElementById('sessions');
      C.clear(list);
      if (!data.available) {
        list.appendChild(C.el('li', 'empty', 'persistence off'));
        return;
      }
      var sessions = data.sessions || [];
      var live = C.el('li', viewingSession === null ? 'viewing' : '');
      live.appendChild(sessionButton('▶ live', 'session-button', function () { C.showLive(); }));
      list.appendChild(live);
      if (!sessions.length) {
        list.appendChild(C.el('li', 'empty', 'none yet'));
        return;
      }
      sessions.forEach(function (session) {
        var item = C.el('li', (session.latest ? 'latest ' : '') +
          (viewingSession === session.name ? 'viewing' : ''));
        var title = C.el('span', 'stitle', session.title || '');
        var meta = C.el('span', 'smeta', String(session.name || '') + ' · ' + session.messages + ' msgs');
        var button = sessionButton('', 'session-button', function () { showSession(String(session.name || '')); });
        button.appendChild(title);
        button.appendChild(meta);
        item.appendChild(button);
        list.appendChild(item);
      });
    }).catch(function () {});
  };

  C.initSessions = function initSessions(live) {
    liveFeed = live;
    sessionFeed = document.getElementById('session-feed');
    C.setViewingSession = function (name) { viewingSession = name; };
    C.refreshSessions();
  };

  C.viewingSession = function () { return viewingSession; };
})(globalThis);
