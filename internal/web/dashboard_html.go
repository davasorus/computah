// Dashboard HTML — served at /. A single page with same-origin CSS/JS.
// Instrument-panel aesthetic: dark, monospace, dense; the live event stream
// is the centerpiece. Scripts are separate embedded assets so the CSP
// can forbid inline script.
package web

const dashHTML = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="csrf-token" content="%CSRF_TOKEN%">
<meta name="dash-token" content="%DASH_TOKEN%">
<meta name="dash-control-token" content="%DASH_CONTROL_TOKEN%">
<title>agent · live</title>
<style>
  :root {
    --bg: #0b0e14;
    --panel: #11151f;
    --line: #1c2230;
    --ink: #c7d0e0;
    --dim: #5b6577;
    --cyan: #56b6c2;
    --amber: #d19a66;
    --green: #98c379;
    --red: #e06c75;
    --violet: #c678dd;
    --mono: ui-monospace, "SF Mono", "JetBrains Mono", "Cascadia Code", Menlo, Consolas, monospace;
  }
  * { box-sizing: border-box; }
  html, body { margin: 0; height: 100%; }
  body {
    background: var(--bg); color: var(--ink); font-family: var(--mono);
    font-size: 13px; line-height: 1.5; display: grid;
    grid-template-rows: auto auto 1fr auto; height: 100vh; overflow: hidden;
  }
  #topbar {
    border-bottom: 1px solid var(--line); background: var(--panel);
    display: flex; align-items: center; gap: 16px; padding: 10px 16px;
    flex-wrap: wrap;
  }
  .brand { font-weight: 600; letter-spacing: 0.5px; color: var(--ink); }
  .brand b { color: var(--cyan); }
  .live { display: inline-flex; align-items: center; gap: 6px; color: var(--dim); font-size: 11px; }
  .dot { width: 7px; height: 7px; border-radius: 50%; background: var(--dim); }
  .dot.on { background: var(--green); box-shadow: 0 0 6px var(--green); }
  .working { display: inline-flex; align-items: center; gap: 7px; color: var(--dim); font-size: 12px; }
  .working.on { color: var(--amber); }
  .spin { width: 10px; height: 10px; border-radius: 50%; border: 2px solid var(--line); border-top-color: var(--amber); display: none; }
  .working.on .spin { display: inline-block; animation: spin 0.7s linear infinite; }
  @keyframes spin { to { transform: rotate(360deg); } }
  .stats { display: flex; gap: 20px; margin-left: auto; flex-wrap: wrap; }
  .stat { display: flex; flex-direction: column; }
  .stat .k { color: var(--dim); font-size: 10px; text-transform: uppercase; letter-spacing: 0.6px; }
  .stat .v { color: var(--ink); font-variant-numeric: tabular-nums; }
  #controls {
    border-bottom: 1px solid var(--line); background: var(--bg);
    display: flex; align-items: center; gap: 8px; padding: 6px 16px;
  }
  #controls button, #rail-toggle {
    background: var(--panel); color: var(--ink); border: 1px solid var(--line);
    border-radius: 4px; padding: 3px 10px; font-family: var(--mono); font-size: 11px;
    cursor: pointer;
  }
  #controls button:hover, #rail-toggle:hover { border-color: var(--cyan); color: var(--cyan); }
  #controls button:disabled { opacity: 0.4; cursor: default; }
  #model { cursor: pointer; }
  #rail-toggle { display: none; margin-left: auto; }
  main { display: grid; grid-template-columns: minmax(0, 1fr) 280px; min-height: 0; }
  #feed, #session-feed {
    overflow-y: auto; padding: 12px 16px; scroll-behavior: smooth;
  }
  #session-feed { display: none; }
  .ev { display: flex; gap: 10px; padding: 1px 0; white-space: pre-wrap; word-break: break-word; }
  .ev .t { color: var(--dim); flex: 0 0 auto; font-size: 11px; padding-top: 1px; }
  .ev .b { flex: 1 1 auto; min-width: 0; }
  .ev.tool_call .b { color: var(--dim); }
  .ev.tool_done .b { color: var(--dim); }
  .ev.error .b { color: var(--red); }
  .ev.status .b { color: var(--violet); }
  .ev.stats .b { color: var(--dim); }
  .ev.overwrite .b { color: var(--dim); }
  .ev.assistant .b, .ev.token .b { color: var(--ink); }
  .ev.user .b { color: var(--green); }
  .diff { margin: 4px 0; border: 1px solid var(--line); border-radius: 6px;
    overflow-x: auto; background: var(--bg); }
  .diff .dl { display: block; white-space: pre; padding: 0 10px; font-size: 12px; line-height: 1.45; }
  .diff .dl.add { color: var(--green); background: rgba(152,195,121,0.08); }
  .diff .dl.del { color: var(--red); background: rgba(224,108,117,0.08); }
  .diff .dl.hunk { color: var(--dim); }
  .diff .dl.meta { color: var(--dim); }
  .ev.approval { background: rgba(209,154,102,0.08); border-left: 2px solid var(--amber); padding: 4px 8px; margin: 4px 0; }
  .ev.approval .apr-q { color: var(--amber); }
  .ev.approval button { background: var(--panel); color: var(--ink); border: 1px solid var(--line); border-radius: 4px; padding: 2px 8px; margin-left: 4px; cursor: pointer; font-family: var(--mono); font-size: 11px; }
  .ev.approval .apr-y { border-color: var(--green); color: var(--green); }
  .ev.approval .apr-n { border-color: var(--red); color: var(--red); }
  .ev.approval button:disabled { opacity: 0.4; cursor: default; }
  .md h1, .md h2, .md h3, .md h4 { color: var(--cyan); margin: 8px 0 4px; font-size: 1em; font-weight: 700; }
  .md p { margin: 4px 0; }
  .md ul, .md ol { margin: 4px 0; padding-left: 20px; }
  .md li { margin: 1px 0; }
  .md code { background: var(--bg); color: var(--amber); padding: 1px 4px; border-radius: 3px; }
  .md pre { background: var(--bg); border: 1px solid var(--line); border-radius: 6px; padding: 8px 10px; overflow-x: auto; margin: 6px 0; }
  .md pre code { background: none; color: var(--green); padding: 0; }
  .md blockquote { border-left: 3px solid var(--line); margin: 4px 0; padding-left: 10px; color: var(--dim); }
  .md del { color: var(--dim); }
  .md a { color: var(--cyan); }
  .md table { border-collapse: collapse; margin: 8px 0; font-size: 0.95em; }
  .md th, .md td { border: 1px solid var(--line); padding: 4px 10px; text-align: left; }
  .md th { background: var(--bg); color: var(--cyan); font-weight: 700; }
  .md tbody tr:nth-child(even) { background: rgba(255,255,255,0.02); }
  .glyph { color: var(--dim); }
  .truncated { color: var(--dim); font-style: italic; }
  aside {
    border-left: 1px solid var(--line); background: var(--panel);
    overflow-y: auto; padding: 12px 14px;
  }
  aside h2 {
    font-size: 10px; text-transform: uppercase; letter-spacing: 0.8px;
    color: var(--dim); margin: 0 0 8px; font-weight: 600;
  }
  #todos { list-style: none; margin: 0 0 20px; padding: 0; }
  #todos li { display: flex; gap: 8px; padding: 3px 0; align-items: baseline; }
  #todos .box { color: var(--dim); flex: 0 0 auto; }
  #todos li.done .box { color: var(--green); }
  #todos li.done .txt { color: var(--dim); text-decoration: line-through; }
  #sessions { list-style: none; margin: 0; padding: 0; }
  #sessions li { padding: 0; border-bottom: 1px solid var(--line); }
  #sessions li.empty { color: var(--dim); border: none; padding: 5px 0; }
  .session-button {
    display: block; width: 100%; text-align: left; background: none; border: none;
    color: inherit; font: inherit; padding: 5px 0; cursor: pointer;
  }
  .session-button:hover .stitle, .session-button:focus .stitle { color: var(--cyan); }
  #sessions .stitle { display: block; font-size: 12px; color: var(--ink); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  #sessions .smeta { display: block; font-size: 10px; color: var(--dim); }
  #sessions li.latest .stitle::after { content: " ● latest"; color: var(--green); font-size: 10px; }
  #sessions .viewing .stitle { color: var(--cyan); }
  #composer {
    display: flex; gap: 8px; align-items: flex-end; padding: 10px 16px;
    border-top: 1px solid var(--line); background: var(--panel);
  }
  #composer textarea {
    flex: 1; min-height: 38px; max-height: 160px; resize: vertical;
    background: var(--bg); border: 1px solid var(--line); color: var(--ink);
    font-family: var(--mono); font-size: 13px; line-height: 1.4; padding: 8px 10px;
    border-radius: 6px; outline: none;
  }
  #composer textarea:focus { border-color: var(--cyan); }
  #composer button {
    background: var(--cyan); color: var(--bg); border: none; padding: 8px 16px;
    border-radius: 6px; font-family: var(--mono); font-weight: 600; cursor: pointer;
  }
  #composer button:disabled { opacity: 0.5; cursor: default; }
  .empty { color: var(--dim); font-style: italic; }
  ::-webkit-scrollbar { width: 10px; height: 10px; }
  ::-webkit-scrollbar-thumb { background: var(--line); border-radius: 6px; }
  ::-webkit-scrollbar-track { background: transparent; }
  @media (max-width: 720px) {
    body { grid-template-rows: auto auto 1fr auto; }
    main { grid-template-columns: 1fr; }
    aside { display: none; }
    body.rail-open aside {
      display: block; position: fixed; inset: 0 0 0 auto; width: min(85vw, 320px);
      z-index: 10; box-shadow: -4px 0 20px rgba(0,0,0,0.5);
    }
    #rail-toggle { display: inline-block; }
    .stats { gap: 12px; }
    #topbar { gap: 10px; }
  }
</style>
</head>
<body>
  <header id="topbar">
    <span class="brand"><b>agent</b> · live</span>
    <span class="live" role="status" aria-live="polite"><span class="dot" id="dot" aria-hidden="true"></span><span id="conn">connecting…</span></span>
    <span class="working" id="working" role="status" aria-live="polite"><span class="spin" id="spin" aria-hidden="true"></span><span id="worktext">idle</span></span>
    <div class="stats">
      <div class="stat"><span class="k">requests</span><span class="v" id="s-req">—</span></div>
      <div class="stat"><span class="k">sent tk</span><span class="v" id="s-prompt">—</span></div>
      <div class="stat"><span class="k">thought</span><span class="v" id="s-think">—</span></div>
      <div class="stat"><span class="k">gen tk</span><span class="v" id="s-gen">—</span></div>
      <div class="stat"><span class="k">last ttfb</span><span class="v" id="s-ttfb">—</span></div>
    </div>
  </header>
  <div id="controls">
    <button type="button" id="cancel" disabled>cancel turn</button>
    <button type="button" id="compact">compact</button>
    <button type="button" id="new-session">new session</button>
    <button type="button" id="model" title="change model">model</button>
    <button type="button" id="rail-toggle" aria-label="Show sessions and todos">sessions/todos</button>
  </div>
  <main>
    <div id="feed"></div>
    <div id="session-feed" aria-live="polite"></div>
    <aside id="rail">
      <h2>todos</h2>
      <ul id="todos"><li class="empty">none yet</li></ul>
      <h2>sessions</h2>
      <ul id="sessions"><li class="empty">loading…</li></ul>
    </aside>
  </main>
  <form id="composer" style="display:none">
    <textarea id="prompt" rows="1" placeholder="send a prompt to the agent… (Enter to send, Shift+Enter for a new line)" autocomplete="off" aria-label="Prompt for the agent"></textarea>
    <button type="submit" aria-label="Send prompt">send</button>
  </form>
  <script src="/render.js?token=%DASH_TOKEN_URL%" defer></script>
  <script src="/approval.js?token=%DASH_TOKEN_URL%" defer></script>
  <script src="/sessions.js?token=%DASH_TOKEN_URL%" defer></script>
  <script src="/stream.js?token=%DASH_TOKEN_URL%" defer></script>
  <script src="/dashboard.js?token=%DASH_TOKEN_URL%" defer></script>
</body>
</html>`
