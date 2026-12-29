// Live transport and transcript state. Owns the SSE connection, sequence
// resume, bounded feed, and transient state (busy/thinking/spinner).
(function (global) {
  'use strict';
  var C = global.Computah = global.Computah || {};
  var feed = null;
  var dot = null;
  var conn = null;
  var working = null;
  var worktext = null;
  var atBottom = true;
  var curAsst = null;
  var asstFrame = 0;
  var maxAssistantBlock = 128 * 1024;
  var owRows = {};
  var lastSeq = 0;
  var pendingApproval = null;
  var approvalBox = null;
  var source = null;

  C.initStream = function initStream() {
    feed = document.getElementById('feed');
    dot = document.getElementById('dot');
    conn = document.getElementById('conn');
    working = document.getElementById('working');
    worktext = document.getElementById('worktext');
    feed.addEventListener('scroll', function () {
      atBottom = feed.scrollHeight - feed.scrollTop - feed.clientHeight < 40;
    });
    C.feed = feed;
    C.keepFeedBounded = keepFeedBounded;
    C.finalizeAssistant = finalizeAssistant;
  };

  function keepFeedBounded() {
    while (feed.childNodes.length > 2000) feed.removeChild(feed.firstChild);
    if (atBottom) feed.scrollTop = feed.scrollHeight;
  }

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
    C.clear(curAsst.body);
    if (curAsst.truncated) {
      curAsst.body.appendChild(C.el('div', 'truncated', '… earlier assistant output truncated …'));
    }
    curAsst.body.appendChild(C.renderMarkdown(curAsst.raw));
    keepFeedBounded();
  }

  function setBusy(on) {
    working.classList.toggle('on', on);
    worktext.textContent = on ? 'working…' : 'idle';
    if (!on) finalizeAssistant();
    var cancel = document.getElementById('cancel');
    if (cancel) cancel.disabled = !on;
  }

  function appendRow(row) {
    feed.appendChild(row);
    keepFeedBounded();
  }

  function showApproval(ev) {
    var id = ev.meta && ev.meta.id ? String(ev.meta.id) : (ev.id ? String(ev.id) : '');
    if (!id) return;
    if (approvalBox && approvalBox.parentNode) {
      if (approvalBox.getAttribute('data-id') === id) {
        pendingApproval = ev;
        return;
      }
      approvalBox.remove();
      approvalBox = null;
    }
    pendingApproval = ev;
    approvalBox = C.renderApproval(ev, appendRow);
    approvalBox.setAttribute('data-id', id);
  }

  function clearApproval() {
    pendingApproval = null;
    if (approvalBox && approvalBox.parentNode) approvalBox.remove();
    approvalBox = null;
  }

  C.add = function add(ev) {
    ev = ev || {};
    var kind = C.safeKind(ev.kind);
    var text = ev.text === undefined || ev.text === null ? '' : String(ev.text);

    if (kind === 'reset') {
      finalizeAssistant();
      C.clear(feed);
      owRows = {};
      approvalBox = null;
      pendingApproval = null;
      C.applyState({ busy: false, todos: [], approval: null });
      return;
    }
    if (kind === 'state') {
      if (C.viewingSession && C.viewingSession() !== null) return;
      C.applyState(ev);
      return;
    }
    if (kind === 'diff') {
      finalizeAssistant();
      var dblock = C.el('div', 'ev line');
      dblock.appendChild(C.renderDiffHunks(ev.diff));
      appendRow(dblock);
      return;
    }
    if (kind === 'overwrite') {
      var key = String(ev.key || '');
      var row = owRows[key];
      if (ev.meta && ev.meta.clear === '1') {
        if (row) { row.remove(); delete owRows[key]; }
        return;
      }
      if (!row) {
        finalizeAssistant();
        row = C.baseRow('overwrite', C.eventTime(ev));
        row.appendChild(C.el('span', 'b'));
        feed.appendChild(row);
        owRows[key] = row;
      }
      row.firstChild.textContent = C.eventTime(ev);
      row.lastChild.textContent = text;
      keepFeedBounded();
      return;
    }
    if (kind === 'busy') {
      setBusy(text === '1');
      return;
    }
    if (kind === 'thinking') {
      conn.textContent = 'connected';
      if (working.classList.contains('on')) worktext.textContent = text || 'working…';
      return;
    }
    if (kind === 'assistant') {
      if (C.viewingSession && C.viewingSession() !== null) return;
      if (!curAsst) {
        var arow = C.baseRow('assistant', C.eventTime(ev));
        var abody = C.el('span', 'b md');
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
      showApproval(ev);
      return;
    }
    if (kind === 'user') {
      finalizeAssistant();
      clearApproval();
    }

    if (C.viewingSession && C.viewingSession() !== null) return;

    if (kind === 'line' && ev.meta && ev.meta.raw === '1' && C.looksLikeDiff(text)) {
      // emitDiffPair also sends a structured EvDiff. The terminal keeps
      // this styled copy; the browser skips it to avoid a duplicate block.
      if (ev.meta.structured === '1') return;
      finalizeAssistant();
      var legacy = C.el('div', 'ev line');
      legacy.appendChild(C.renderDiffBlock(text));
      appendRow(legacy);
      return;
    }

    finalizeAssistant();
    var row = C.baseRow(kind, C.eventTime(ev));
    var rowBody = C.el('span', 'b');
    var bodyText = text;
    if (kind === 'tool_call') {
      bodyText = String(ev.tool || '') + (text ? '(' + text + ')' : '') +
        (ev.meta && ev.meta.inline === '1' ? ' [inline]' : '');
    } else if (kind === 'tool_done') {
      bodyText = (ev.tool ? String(ev.tool) + ': ' : '') + text;
    }
    var glyph = C.glyphs[kind] || '';
    if (glyph) rowBody.appendChild(C.el('span', 'glyph', glyph + ' '));
    rowBody.appendChild(document.createTextNode(bodyText));
    row.appendChild(rowBody);
    appendRow(row);
  };

  C.applyState = function applyState(ev) {
    var data = ev;
    if (ev.meta && ev.meta.json) {
      try { data = JSON.parse(ev.meta.json); } catch (_) { return; }
    }
    setBusy(!!data.busy);
    var model = document.getElementById('model');
    if (model && data.model) model.textContent = data.model;
    if (data.todos) C.renderTodos(data.todos);
    if (data.approval && data.approval.id) {
      showApproval({
        kind: 'approval',
        meta: { id: data.approval.id, allow_always: String(data.approval.allow_always) },
        text: data.approval.prompt,
        tool: data.approval.tool,
        time: ''
      });
    } else if (!data.approval) {
      clearApproval();
    }
  };

  C.renderTodos = function renderTodos(todos) {
    var list = document.getElementById('todos');
    C.clear(list);
    todos = todos || [];
    if (!todos.length) {
      list.appendChild(C.el('li', 'empty', 'none yet'));
      return;
    }
    todos.forEach(function (todo) {
      var item = C.el('li', todo.done ? 'done' : '');
      item.appendChild(C.el('span', 'box', todo.done ? '[x]' : '[ ]'));
      item.appendChild(C.el('span', 'txt', todo.text || ''));
      list.appendChild(item);
    });
  };

  C.connect = function connect() {
    if (source) source.close();
    var path = '/events';
    if (lastSeq > 0) path += '?last=' + encodeURIComponent(String(lastSeq));
    source = new EventSource(C.apiURL(path));
    var kinds = ['line', 'token', 'thinking', 'tool_call', 'tool_done', 'user',
      'assistant', 'stats', 'status', 'error', 'busy', 'approval', 'overwrite',
      'diff', 'state', 'reset'];
    kinds.forEach(function (kind) {
      source.addEventListener(kind, function (message) {
        try {
          var ev = JSON.parse(message.data);
          if (message.lastEventId) {
            lastSeq = Number(message.lastEventId);
            C.__lastSeq = lastSeq;
          } else if (ev.seq) {
            lastSeq = Number(ev.seq);
            C.__lastSeq = lastSeq;
          }
          C.add(ev);
        } catch (_) {}
      });
    });
    source.onopen = function () {
      dot.classList.add('on');
      conn.textContent = 'connected';
    };
    source.onerror = function () {
      dot.classList.remove('on');
      conn.textContent = 'reconnecting…';
      // EventSource reconnects with Last-Event-ID on its own. Also pass the
      // last sequence in the URL so a fresh dashboard process can reset
      // explicitly instead of silently starting from an old point.
      if (source) {
        var resume = lastSeq > 0 ? '?last=' + encodeURIComponent(String(lastSeq)) : '';
        source.close();
        source = new EventSource(C.apiURL('/events' + resume));
      }
    };
  };

  C.lastSeq = function () { return lastSeq; };
})(globalThis);
