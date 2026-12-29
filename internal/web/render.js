// Rendering primitives for the dashboard. This file is a same-origin ES
// module; it publishes its API on globalThis.Computah so the other dashboard
// modules can share DOM helpers without a build step.
(function (global) {
  'use strict';
  var C = global.Computah = global.Computah || {};

  C.el = function el(tag, className, text) {
    var node = document.createElement(tag);
    if (className) node.className = className;
    if (text !== undefined && text !== null) node.textContent = String(text);
    return node;
  };

  C.clear = function clear(node) {
    node.replaceChildren();
  };

  C.safeKind = function safeKind(kind) {
    kind = String(kind || 'line');
    return /^[a-z0-9_-]+$/i.test(kind) ? kind : 'line';
  };

  C.safeURL = function safeURL(raw) {
    try {
      var url = new URL(String(raw), window.location.origin);
      if (url.protocol !== 'http:' && url.protocol !== 'https:') return null;
      return url.href;
    } catch (_) {
      return null;
    }
  };

  C.looksLikeDiff = function looksLikeDiff(text) {
    var lines = String(text).split('\n');
    for (var i = 0; i < lines.length; i++) {
      var line = lines[i];
      if (line.indexOf('@@') === 0) return true;
      if ((line[0] === '+' || line[0] === '-') && line.indexOf('+++') !== 0 && line.indexOf('---') !== 0) return true;
      if (line.indexOf('diff --git') === 0) return true;
    }
    return false;
  };

  // renderDiffBlock renders a legacy plain-text diff (terminal output). New
  // structured diffs use renderDiffHunks below; both paths use textContent.
  C.renderDiffBlock = function renderDiffBlock(text) {
    var el = C.el;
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
  };

  // renderDiffHunks renders structured EvDiff payloads. Each frontend owns
  // its styling; the browser never receives terminal ANSI (WEB-6).
  C.renderDiffHunks = function renderDiffHunks(hunks) {
    var el = C.el;
    var wrap = el('div', 'diff');
    (hunks || []).forEach(function (hunk) {
      var header = '@@ -' + (hunk.old_start || 0) + ' +' + (hunk.new_start || 0) + ' @@';
      wrap.appendChild(el('span', 'dl hunk', header));
      (hunk.lines || []).forEach(function (line) {
        var cls = 'dl';
        if (line.kind === '+') cls += ' add';
        else if (line.kind === '-') cls += ' del';
        else cls += ' ctx';
        wrap.appendChild(el('span', cls, line.text === '' ? ' ' : line.text));
      });
    });
    return wrap;
  };

  C.appendInline = function appendInline(parent, text) {
    var el = C.el;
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
        var href = C.safeURL(match[7]);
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
  };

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
  C.renderMarkdown = function renderMarkdown(src) {
    var el = C.el;
    var appendInline = C.appendInline;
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
  };

  C.glyphs = {
    tool_call: '⚙', tool_done: '↳', error: '✗', status: '•', stats: '∑',
    user: '❯', assistant: '', token: ''
  };

  C.eventTime = function eventTime(ev) {
    return ev && ev.time ? String(ev.time) : '';
  };

  C.baseRow = function baseRow(kind, time) {
    var row = C.el('div', 'ev ' + C.safeKind(kind));
    row.appendChild(C.el('span', 't', time || ''));
    return row;
  };
})(globalThis);
