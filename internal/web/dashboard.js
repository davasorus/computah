'use strict';

(function () {
  var meta = function (name) {
    var node = document.querySelector('meta[name="' + name + '"]');
    return node ? node.getAttribute('content') || '' : '';
  };
  var csrfToken = meta('csrf-token');
  var dashToken = meta('dash-token');
  if (!dashToken) {
    dashToken = new URLSearchParams(window.location.search).get('token') || '';
  }

  function authHeaders(extra) {
    var headers = { 'X-CSRF-Token': csrfToken, 'X-Dash-Token': dashToken };
    if (extra) {
      Object.keys(extra).forEach(function (key) { headers[key] = extra[key]; });
    }
    return headers;
  }

  function apiURL(path) {
    var url = new URL(path, window.location.origin);
    if (dashToken) url.searchParams.set('token', dashToken);
    return url.pathname + url.search;
  }

  function el(tag, className, text) {
    var node = document.createElement(tag);
    if (className) node.className = className;
    if (text !== undefined && text !== null) node.textContent = String(text);
    return node;
  }

  function clear(node) {
    node.replaceChildren();
  }

  function safeKind(kind) {
    kind = String(kind || 'line');
    return /^[a-z0-9_-]+$/i.test(kind) ? kind : 'line';
  }

  function safeURL(raw) {
    try {
      var url = new URL(String(raw), window.location.origin);
      if (url.protocol !== 'http:' && url.protocol !== 'https:') return null;
      return url.href;
    } catch (_) {
      return null;
    }
  }

  var feed = document.getElementById('feed');
  var dot = document.getElementById('dot');
  var conn = document.getElementById('conn');
  var working = document.getElementById('working');
  var worktext = document.getElementById('worktext');
  var atBottom = true;
  var curAsst = null;
  var asstFrame = 0;
  // A single assistant run can stream for a long time. Bound the retained
  // text so one runaway reply cannot grow the page without limit.
  var maxAssistantBlock = 128 * 1024;
  var glyphs = {
    tool_call: '⚙', tool_done: '↳', error: '✗', status: '•', stats: '∑',
    user: '❯', assistant: '', token: ''
  };
  var owRows = {};

  feed.addEventListener('scroll', function () {
    atBottom = feed.scrollHeight - feed.scrollTop - feed.clientHeight < 40;
  });

  function keepFeedBounded() {
    while (feed.childNodes.length > 2000) feed.removeChild(feed.firstChild);
    if (atBottom) feed.scrollTop = feed.scrollHeight;
  }

  function eventTime(ev) {
    return ev && ev.time ? String(ev.time) : '';
  }

  function baseRow(kind, time) {
    var row = el('div', 'ev ' + safeKind(kind));
    row.appendChild(el('span', 't', time || ''));
    return row;
  }

  // The active assistant block closes as soon as another visible event
  // arrives. Later assistant lines start a new row, so text never moves
  // above an intervening tool call.
  function finalizeAssistant() {
    if (!curAsst) return;
    flushAssistantRender();
    curAsst = null;
  }

  function scheduleAssistantRender() {
    if (asstFrame) return;
    if (typeof requestAnimationFrame !== 'function') {
      flushAssistantRender();
      return;
    }
    asstFrame = requestAnimationFrame(flushAssistantRender);
  }

  function flushAssistantRender() {
    asstFrame = 0;
    if (!curAsst || !curAsst.dirty) return;
    curAsst.dirty = false;
    clear(curAsst.body);
    if (curAsst.truncated) {
      curAsst.body.appendChild(el('div', 'truncated', '… earlier assistant output truncated …'));
    }
    curAsst.body.appendChild(renderMarkdown(curAsst.raw));
    keepFeedBounded();
  }

  function add(ev) {
    ev = ev || {};
    var kind = safeKind(ev.kind);
    var text = ev.text === undefined || ev.text === null ? '' : String(ev.text);

    if (kind === 'overwrite') {
      var key = String(ev.key || '');
      var row = owRows[key];
      if (ev.meta && ev.meta.clear === '1') {
        if (row) { row.remove(); delete owRows[key]; }
        return;
      }
      if (!row) {
        finalizeAssistant();
        row = baseRow('overwrite', eventTime(ev));
        row.appendChild(el('span', 'b'));
        feed.appendChild(row);
        owRows[key] = row;
      }
      row.firstChild.textContent = eventTime(ev);
      row.lastChild.textContent = text;
      keepFeedBounded();
      return;
    }

    if (kind === 'busy') {
      var on = text === '1';
      working.classList.toggle('on', on);
      worktext.textContent = on ? 'working…' : 'idle';
      if (!on) finalizeAssistant();
      return;
    }

    if (kind === 'thinking') {
      conn.textContent = 'connected';
      if (working.classList.contains('on')) worktext.textContent = text || 'working…';
      return;
    }

    if (kind === 'assistant') {
      // EvAssistant arrives once per rendered markdown line. Consecutive
      // lines belong to one block, but a visible tool/status/error event
      // closes the block so later assistant text cannot jump above it.
      if (!curAsst) {
        var arow = baseRow('assistant', eventTime(ev));
        var abody = el('span', 'b md');
        arow.appendChild(abody);
        feed.appendChild(arow);
        curAsst = { raw: text, body: abody, dirty: true, truncated: false };
      } else {
        curAsst.raw += '\n' + text;
        curAsst.dirty = true;
      }
      if (curAsst.raw.length > maxAssistantBlock) {
        curAsst.raw = curAsst.raw.slice(-maxAssistantBlock);
        curAsst.truncated = true;
      }
      scheduleAssistantRender();
      return;
    }

    if (kind === 'approval') {
      finalizeAssistant();
      var id = ev.meta && ev.meta.id ? String(ev.meta.id) : '';
      var box = baseRow('approval', eventTime(ev));
      var body = el('span', 'b');
      var question = el('span', 'apr-q', 'approve: ' + text + ' ');
      var yes = el('button', 'apr-y', 'yes');
      var no = el('button', 'apr-n', 'no');
      var allowAlways = ev.meta && ev.meta.allow_always === 'true';
      var always = null;
      box.setAttribute('role', 'group');
      box.setAttribute('aria-label', 'Approval required for ' + String(ev.tool || 'tool'));
      question.setAttribute('role', 'status');
      question.setAttribute('aria-live', 'polite');
      yes.setAttribute('aria-label', 'Approve once');
      no.setAttribute('aria-label', 'Deny approval');
      yes.type = no.type = 'button';
      body.appendChild(question);
      body.appendChild(yes);
      body.appendChild(document.createTextNode(' '));
      if (allowAlways) {
        always = el('button', 'apr-a', 'always ' + (ev.tool || ''));
        always.setAttribute('aria-label', 'Always approve ' + String(ev.tool || 'tool'));
        always.type = 'button';
        body.appendChild(always);
        body.appendChild(document.createTextNode(' '));
      }
      body.appendChild(no);
      box.appendChild(body);
      feed.appendChild(box);

      function answer(decision) {
        box.querySelectorAll('button').forEach(function (button) { button.disabled = true; });
        fetch('/api/approve', {
          method: 'POST',
          headers: authHeaders({ 'Content-Type': 'application/json' }),
          body: JSON.stringify({ id: id, decision: decision })
        }).then(function (response) {
          if (!response.ok) throw new Error('approval rejected');
          question.textContent = 'approve: ' + text + '  → ' + decision;
        }).catch(function () {
          question.textContent = 'approval failed — reload with a valid token';
          box.querySelectorAll('button').forEach(function (button) { button.disabled = false; });
        });
      }
      yes.addEventListener('click', function () { answer('once'); });
      if (allowAlways) {
        always.addEventListener('click', function () { answer('always'); });
      }
      no.addEventListener('click', function () { answer('deny'); });
      keepFeedBounded();
      return;
    }

    if (kind === 'user') finalizeAssistant();

    if (kind === 'line' && ev.meta && ev.meta.raw === '1' && looksLikeDiff(text)) {
      finalizeAssistant();
      var dblock = el('div', 'ev line');
      dblock.appendChild(renderDiffBlock(text));
      feed.appendChild(dblock);
      keepFeedBounded();
      return;
    }

    // Any other visible event ends the current assistant block. This keeps
    // assistant → tool → assistant in DOM order.
    finalizeAssistant();
    var row = baseRow(kind, eventTime(ev));
    var rowBody = el('span', 'b');
    var bodyText = text;
    if (kind === 'tool_call') {
      bodyText = String(ev.tool || '') + (text ? '(' + text + ')' : '') +
        (ev.meta && ev.meta.inline === '1' ? ' [inline]' : '');
    } else if (kind === 'tool_done') {
      bodyText = (ev.tool ? String(ev.tool) + ': ' : '') + text;
    }
    var glyph = glyphs[kind] || '';
    if (glyph) rowBody.appendChild(el('span', 'glyph', glyph + ' '));
    rowBody.appendChild(document.createTextNode(bodyText));
    row.appendChild(rowBody);
    feed.appendChild(row);
    keepFeedBounded();
  }

  function looksLikeDiff(text) {
    var lines = String(text).split('\n');
    for (var i = 0; i < lines.length; i++) {
      var line = lines[i];
      if (line.indexOf('@@') === 0) return true;
      if ((line[0] === '+' || line[0] === '-') && line.indexOf('+++') !== 0 && line.indexOf('---') !== 0) return true;
      if (line.indexOf('diff --git') === 0) return true;
    }
    return false;
  }

  function renderDiffBlock(text) {
    var wrap = el('div', 'diff');
    String(text).split('\n').forEach(function (line) {
      var cls = 'dl';
      if (line.indexOf('@@') === 0) cls += ' hunk';
      else if (line.indexOf('+++') === 0 || line.indexOf('---') === 0 || line.indexOf('diff --git') === 0) cls += ' meta';
      else if (line[0] === '+') cls += ' add';
      else if (line[0] === '-') cls += ' del';
      wrap.appendChild(el('span', cls, line === '' ? ' ' : line));
    });
    return wrap;
  }

  function appendInline(parent, text) {
    var source = String(text);
    var pattern = /(`[^`]+`)|(\*\*[^*]+\*\*)|(~~[^~]+~~)|(\*[^*]+\*)|(\[([^\]]+)\]\(([^)]+)\))/g;
    var last = 0;
    var match;
    while ((match = pattern.exec(source)) !== null) {
      if (match.index > last) parent.appendChild(document.createTextNode(source.slice(last, match.index)));
      var token = match[0];
      var node;
      if (match[1]) {
        node = el('code', '', token.slice(1, -1));
      } else if (match[2]) {
        node = el('strong', '', token.slice(2, -2));
      } else if (match[3]) {
        node = el('del', '', token.slice(2, -2));
      } else if (match[4]) {
        node = el('em', '', token.slice(1, -1));
      } else if (match[5]) {
        var href = safeURL(match[7]);
        if (!href) {
          parent.appendChild(document.createTextNode(token));
          last = pattern.lastIndex;
          continue;
        }
        node = el('a', '', match[6]);
        node.href = href;
        node.target = '_blank';
        node.rel = 'noopener noreferrer';
      }
      parent.appendChild(node);
      last = pattern.lastIndex;
    }
    if (last < source.length) parent.appendChild(document.createTextNode(source.slice(last)));
  }

  function isTableSep(line) {
    return /^\s*\|?[\s:|-]+\|[\s:|-]*$/.test(line) && line.indexOf('-') !== -1;
  }

  function tableCells(row) {
    return row.trim().replace(/^\|/, '').replace(/\|$/, '').split('|').map(function (cell) {
      return cell.trim();
    });
  }

  // renderMarkdown builds DOM nodes only. Model and transcript text is always
  // assigned with textContent, never parsed as HTML.
  function renderMarkdown(src) {
    var root = document.createDocumentFragment();
    var lines = String(src).split('\n');
    var i = 0;
    while (i < lines.length) {
      var line = lines[i];
      var fence = line.match(/^\s*```(\w*)/);
      if (fence) {
        var code = [];
        i++;
        while (i < lines.length && !/^\s*```/.test(lines[i])) { code.push(lines[i]); i++; }
        i++;
        var pre = el('pre');
        pre.appendChild(el('code', '', code.join('\n')));
        root.appendChild(pre);
        continue;
      }
      if (line.indexOf('|') !== -1 && i + 1 < lines.length && isTableSep(lines[i + 1])) {
        var header = tableCells(line);
        i += 2;
        var rows = [];
        while (i < lines.length && lines[i].indexOf('|') !== -1 && lines[i].trim() !== '') {
          rows.push(tableCells(lines[i]));
          i++;
        }
        var table = el('table');
        var thead = el('thead');
        var headRow = el('tr');
        header.forEach(function (cell) {
          var th = el('th');
          appendInline(th, cell);
          headRow.appendChild(th);
        });
        thead.appendChild(headRow);
        table.appendChild(thead);
        var tbody = el('tbody');
        rows.forEach(function (cells) {
          var tr = el('tr');
          for (var c = 0; c < header.length; c++) {
            var td = el('td');
            appendInline(td, cells[c] || '');
            tr.appendChild(td);
          }
          tbody.appendChild(tr);
        });
        table.appendChild(tbody);
        root.appendChild(table);
        continue;
      }
      var heading = line.match(/^\s*(#{1,6})\s+(.*)$/);
      if (heading) {
        var h = el('h' + heading[1].length);
        appendInline(h, heading[2]);
        root.appendChild(h);
        i++;
        continue;
      }
      if (/^\s*>\s?/.test(line)) {
        var quote = el('blockquote');
        appendInline(quote, line.replace(/^\s*>\s?/, ''));
        root.appendChild(quote);
        i++;
        continue;
      }
      if (/^\s*[-*+]\s+/.test(line) || /^\s*\d+\.\s+/.test(line)) {
        var ordered = /^\s*\d+\.\s+/.test(line);
        var list = el(ordered ? 'ol' : 'ul');
        while (i < lines.length && (/^\s*[-*+]\s+/.test(lines[i]) || /^\s*\d+\.\s+/.test(lines[i]))) {
          var item = el('li');
          appendInline(item, lines[i].replace(/^\s*(?:[-*+]|\d+\.)\s+/, ''));
          list.appendChild(item);
          i++;
        }
        root.appendChild(list);
        continue;
      }
      if (line.trim() === '') { i++; continue; }
      var para = [line];
      i++;
      while (i < lines.length && lines[i].trim() !== '' &&
             !/^\s*(#{1,6}\s|[-*+]\s|\d+\.\s|>)/.test(lines[i]) &&
             !/^\s*```/.test(lines[i]) && lines[i].indexOf('|') === -1) {
        para.push(lines[i]);
        i++;
      }
      var p = el('p');
      appendInline(p, para.join(' '));
      root.appendChild(p);
    }
    return root;
  }

  var es = new EventSource(apiURL('/events'));
  var kinds = ['line', 'token', 'thinking', 'tool_call', 'tool_done', 'user',
    'assistant', 'stats', 'status', 'error', 'busy', 'approval', 'overwrite'];
  kinds.forEach(function (kind) {
    es.addEventListener(kind, function (message) {
      try { add(JSON.parse(message.data)); } catch (_) {}
    });
  });
  es.onopen = function () {
    dot.classList.add('on');
    conn.textContent = 'connected';
  };
  es.onerror = function () {
    dot.classList.remove('on');
    conn.textContent = 'reconnecting…';
  };

  function num(n) {
    return n == null ? '—' : String(n).replace(/\B(?=(\d{3})+(?!\d))/g, ',');
  }

  function refreshState() {
    fetch('/api/state', { headers: authHeaders() }).then(function (response) {
      if (!response.ok) throw new Error('state unavailable');
      return response.json();
    }).then(function (data) {
      var stats = data.stats || {};
      document.getElementById('s-req').textContent = num(stats.requests);
      document.getElementById('s-prompt').textContent = num(stats.prompt_tk);
      document.getElementById('s-think').textContent = num(stats.think_tk);
      document.getElementById('s-gen').textContent = num(stats.gen_tk);
      document.getElementById('s-ttfb').textContent = stats.last_ttfb_ms ? (stats.last_ttfb_ms / 1000).toFixed(1) + 's' : '—';
      updateComposer(!!data.can_submit);
      var list = document.getElementById('todos');
      clear(list);
      var todos = data.todos || [];
      if (!todos.length) {
        list.appendChild(el('li', 'empty', 'none yet'));
        return;
      }
      todos.forEach(function (todo) {
        var item = el('li', todo.done ? 'done' : '');
        item.appendChild(el('span', 'box', todo.done ? '[x]' : '[ ]'));
        item.appendChild(el('span', 'txt', todo.text || ''));
        list.appendChild(item);
      });
    }).catch(function () {});
  }

  var viewingSession = null;

  function refreshSessions() {
    fetch('/api/sessions', { headers: authHeaders() }).then(function (response) {
      if (!response.ok) throw new Error('sessions unavailable');
      return response.json();
    }).then(function (data) {
      var list = document.getElementById('sessions');
      clear(list);
      if (!data.available) {
        list.appendChild(el('li', 'empty', 'persistence off'));
        return;
      }
      var sessions = data.sessions || [];
      if (!sessions.length) {
        list.appendChild(el('li', 'empty', 'none yet'));
        return;
      }
      var live = el('li', viewingSession === null ? 'viewing' : '');
      live.appendChild(el('span', 'stitle', '▶ live'));
      live.addEventListener('click', function () { openSession('__live__'); });
      list.appendChild(live);
      sessions.forEach(function (session) {
        var item = el('li', (session.latest ? 'latest ' : '') +
          (viewingSession === session.name ? 'viewing' : ''));
        item.appendChild(el('span', 'stitle', session.title || ''));
        item.appendChild(el('span', 'smeta', String(session.name || '') + ' · ' + session.messages + ' msgs'));
        item.addEventListener('click', function () { openSession(String(session.name || '')); });
        list.appendChild(item);
      });
    }).catch(function () {});
  }

  function openSession(name) {
    if (name === '__live__') {
      viewingSession = null;
      window.location.reload();
      return;
    }
    viewingSession = name;
    fetch(apiURL('/api/session?name=' + encodeURIComponent(name)), { headers: authHeaders() })
      .then(function (response) {
        if (!response.ok) throw new Error('session unavailable');
        return response.json();
      }).then(function (data) {
        clear(feed);
        var status = el('div', 'ev status');
        var statusBody = el('span', 'b');
        statusBody.appendChild(el('span', 'glyph', '• '));
        statusBody.appendChild(document.createTextNode(
          'viewing session ' + name + ' (read-only) — click ▶ live to return'));
        status.appendChild(statusBody);
        feed.appendChild(status);
        (data.messages || []).forEach(function (message) {
          var row = el('div', 'ev ' + (message.role === 'user' ? 'user' : 'assistant'));
          var body = el('span', 'b md');
          if (message.role === 'user') body.appendChild(el('span', 'glyph', '❯ '));
          body.appendChild(renderMarkdown(message.content || ''));
          row.appendChild(body);
          feed.appendChild(row);
        });
        refreshSessions();
      }).catch(function () {});
  }

  var composer = document.getElementById('composer');
  var promptInput = document.getElementById('prompt');

  function updateComposer(canSubmit) {
    composer.style.display = canSubmit ? 'flex' : 'none';
    promptInput.setAttribute('aria-label', 'Prompt for the agent');
    composer.querySelector('button').setAttribute('aria-label', 'Send prompt');
  }

  composer.addEventListener('submit', function (event) {
    event.preventDefault();
    var text = promptInput.value.trim();
    if (!text) return;
    var button = composer.querySelector('button');
    button.disabled = true;
    fetch('/api/submit', {
      method: 'POST',
      headers: authHeaders({ 'Content-Type': 'application/json' }),
      body: JSON.stringify({ text: text })
    }).then(function (response) {
      if (response.ok) {
        promptInput.value = '';
        return;
      }
      return response.text().then(function (body) {
        add({ kind: 'error', text: 'submit failed: ' + body, time: '' });
      });
    }).catch(function () {
      add({ kind: 'error', text: 'submit failed: network', time: '' });
    }).finally(function () {
      button.disabled = false;
    });
  });

  refreshState();
  setInterval(refreshState, 2000);
  refreshSessions();
  setInterval(function () { if (viewingSession === null) refreshSessions(); }, 5000);
})();