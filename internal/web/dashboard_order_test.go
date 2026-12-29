package web

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestDashboardAssistantRowsPreserveEventOrder executes the real
// dashboard.js under Node with a small DOM mock. An assistant line that
// follows a tool call must create a new row after the tool row. The old
// curAsst logic appended it to the earlier assistant row, moving text above
// the tool event that produced it.
func TestDashboardAssistantRowsPreserveEventOrder(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	harness := `
class FakeNode {
  constructor(tag) {
    this.tagName = tag;
    this.childNodes = [];
    this.className = '';
    this._text = '';
    this.attrs = {};
    this.parentNode = null;
    this.style = {};
    this.classList = { toggle: function () {} };
  }
  appendChild(child) { this.childNodes.push(child); child.parentNode = this; return child; }
  removeChild(child) {
    var i = this.childNodes.indexOf(child);
    if (i >= 0) this.childNodes.splice(i, 1);
    return child;
  }
  replaceChildren() { this.childNodes = Array.prototype.slice.call(arguments); }
  setAttribute(k, v) { this.attrs[k] = String(v); }
  getAttribute(k) { return this.attrs[k] || null; }
  addEventListener() {}
  querySelectorAll() { return []; }
  remove() { if (this.parentNode) this.parentNode.removeChild(this); }
  get firstChild() { return this.childNodes[0] || null; }
  get lastChild() { return this.childNodes[this.childNodes.length - 1] || null; }
  get textContent() {
    if (this._text) return this._text;
    return this.childNodes.map(function (c) { return c.textContent || ''; }).join('');
  }
  set textContent(v) { this._text = String(v); this.childNodes = []; }
}
var elements = {};
['feed', 'dot', 'conn', 'working', 'worktext', 'sessions', 'composer', 'prompt', 'todos', 'cancel', 'compact', 'new-session', 'model', 'rail-toggle', 'session-feed'].forEach(function (id) {
  elements[id] = new FakeNode('div');
});
elements.composer.querySelector = function () { return new FakeNode('button'); };
global.document = {
  querySelector: function () { return null; },
  getElementById: function (id) { return elements[id] || null; },
  createElement: function (tag) { return new FakeNode(tag); },
  createDocumentFragment: function () { return new FakeNode('#fragment'); },
  createTextNode: function (text) { var n = new FakeNode('#text'); n.textContent = text; return n; },
  addEventListener: function () {}
};
global.window = {
  location: { search: '', origin: 'http://localhost' },
  __raf: [],
  __test: null
};
global.EventSource = function () { this.addEventListener = function () {}; };
global.fetch = function () { return Promise.reject(new Error('offline')); };
global.setInterval = function () { return 0; };
global.requestAnimationFrame = function (fn) { window.__raf.push(fn); return window.__raf.length; };
`

	// The ordering test installs its own hook after the modules.
	modules := dashJS
	hook := `
  C.initStream();
  window.__test = {
    add: C.add,
    feed: C.feed,
    flush: function () {
      var callbacks = window.__raf.splice(0);
      callbacks.forEach(function (fn) { fn(); });
    }
  };
`
	script := harness + "\n" + modules + hook + `
function visibleRows() {
  return window.__test.feed.childNodes.map(function (row) {
    return { cls: row.className, text: row.textContent };
  }).filter(function (row) { return row.cls.indexOf('ev ') === 0; });
}
window.__test.add({ kind: 'assistant', text: 'before' });
window.__test.add({ kind: 'tool_call', tool: 'read_file', text: 'x' });
window.__test.add({ kind: 'assistant', text: 'after' });
window.__test.flush();
var rows = visibleRows();
var summary = rows.map(function (r) { return r.cls + ':' + r.text; }).join('|');
if (rows.length !== 3) throw new Error('expected 3 rows, got ' + summary);
if (rows[0].cls.indexOf('assistant') < 0 || rows[0].text.indexOf('before') < 0) {
  throw new Error('first assistant row wrong: ' + summary);
}
if (rows[0].text.indexOf('after') >= 0) {
  throw new Error('later assistant text jumped above the tool row: ' + summary);
}
if (rows[1].cls.indexOf('tool_call') < 0) throw new Error('tool row missing: ' + summary);
if (rows[1].text.indexOf('read_file()') >= 0) throw new Error('empty args should not add parentheses: ' + summary);
if (rows[2].cls.indexOf('assistant') < 0 || rows[2].text.indexOf('after') < 0) {
  throw new Error('later assistant row missing: ' + summary);
}
// A long stream must not grow one row without bound.
var filler = new Array(40).join('x');
for (var i = 0; i < 4000; i++) window.__test.add({ kind: 'assistant', text: i + ' ' + filler });
window.__test.flush();
var all = visibleRows();
var last = all[all.length - 1];
if (last.text.indexOf('earlier assistant output truncated') < 0) {
  throw new Error('long assistant output was not bounded');
}
console.log('ok');
`

	dir := t.TempDir()
	path := filepath.Join(dir, "dashboard_order_test.js")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(node, path)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("dashboard ordering regression: %v\n%s", err, out)
	}
}
