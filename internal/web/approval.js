// Approval and control requests for the dashboard. The browser only sends
// structured decisions to dedicated endpoints; it never turns prompt text
// into commands.
(function (global) {
  'use strict';
  var C = global.Computah = global.Computah || {};

  C.answerApproval = function answerApproval(box, question, id, decision, label) {
    box.querySelectorAll('button').forEach(function (button) { button.disabled = true; });
    fetch('/api/approve', {
      method: 'POST',
      headers: C.authHeaders({ 'Content-Type': 'application/json' }),
      body: JSON.stringify({ id: id, decision: decision })
    }).then(function (response) {
      if (!response.ok) throw new Error('approval rejected');
      question.textContent = label + '  → ' + decision;
    }).catch(function () {
      question.textContent = 'approval failed — reload with a valid token';
      box.querySelectorAll('button').forEach(function (button) { button.disabled = false; });
    });
  };

  C.renderApproval = function renderApproval(ev, appendRow) {
    var el = C.el;
    var id = ev.meta && ev.meta.id ? String(ev.meta.id) : '';
    if (!id && ev.id) id = String(ev.id);
    var promptText = ev.text !== undefined ? String(ev.text) : String(ev.prompt || '');
    var box = C.baseRow('approval', C.eventTime(ev));
    var body = el('span', 'b');
    var question = el('span', 'apr-q', 'approve: ' + promptText + ' ');
    var yes = el('button', 'apr-y', 'yes');
    var no = el('button', 'apr-n', 'no');
    var allowAlways = (ev.meta && ev.meta.allow_always === 'true') || ev.allow_always === true;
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
    appendRow(box);

    yes.addEventListener('click', function () {
      C.answerApproval(box, question, id, 'once', 'approve: ' + promptText);
    });
    if (allowAlways) {
      always.addEventListener('click', function () {
        C.answerApproval(box, question, id, 'always', 'approve: ' + promptText);
      });
    }
    no.addEventListener('click', function () {
      C.answerApproval(box, question, id, 'deny', 'approve: ' + promptText);
    });
    return box;
  };

  C.control = function control(action, extra, onDone) {
    var body = Object.assign({ action: action }, extra || {});
    fetch('/api/control', {
      method: 'POST',
      headers: C.authHeaders({ 'Content-Type': 'application/json', 'X-Dash-Control': C.controlToken }),
      body: JSON.stringify(body)
    }).then(function (response) {
      if (!response.ok) throw new Error('control failed');
      return response.json();
    }).then(function (data) {
      if (onDone) onDone(data);
    }).catch(function () {
      C.add({ kind: 'error', text: action + ' failed', time: '' });
    });
  };

  C.cancel = function cancel() {
    fetch('/api/cancel', {
      method: 'POST',
      headers: C.authHeaders({ 'Content-Type': 'application/json', 'X-Dash-Control': C.controlToken }),
      body: '{}'
    }).then(function (response) {
      if (!response.ok) throw new Error('cancel failed');
      C.refreshState();
    }).catch(function () {
      C.add({ kind: 'error', text: 'cancel failed', time: '' });
    });
  };
})(globalThis);
