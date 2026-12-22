// Dashboard HTML — served at /. A single page with same-origin CSS/JS.
// Instrument-panel aesthetic: dark, monospace, dense; the live event stream
// is the centerpiece. The script is a separate embedded asset so the CSP
// can forbid inline script.
package web

const dashHTML = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="csrf-token" content="%CSRF_TOKEN%">
<meta name="dash-token" content="%DASH_TOKEN%">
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
    grid-template-rows: auto 1fr auto; height: 100vh; overflow: hidden;
  }
  #composer { display: flex; gap: 8px; padding: 10px 16px; border-top: 1px solid var(--line); background: var(--panel); }
  #composer input {
    flex: 1; background: var(--bg); border: 1px solid var(--line); color: var(--ink);
    font-family: var(--mono); font-size: 13px; padding: 8px 10px; border-radius: 6px; outline: none;
  }
  #composer input:focus { border-color: var(--cyan); }
  #composer button {
    background: var(--cyan); color: var(--bg); border: none; padding: 8px 16px;
    border-radius: 6px; font-family: var(--mono); font-weight: 600; cursor: pointer;
  }
  #composer button:disabled { opacity: 0.5; cursor: default; }
  /* top strip: identity + stats */
  header {
    border-bottom: 1px solid var(--line); background: var(--panel);
    display: flex; align-items: center; gap: 24px; padding: 10px 16px;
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
  /* body: feed + rail */
  main { display: grid; grid-template-columns: 1fr 280px; min-height: 0; }
  #feed {
    overflow-y: auto; padding: 12px 16px; scroll-behavior: smooth;
  }
  .ev { display: flex; gap: 10px; padding: 1px 0; white-space: pre-wrap; word-break: break-word; }
  .ev .t { color: var(--dim); flex: 0 0 auto; font-size: 11px; padding-top: 1px; }
  .ev .b { flex: 1 1 auto; }
  /* Event colors are keyed to the SAME semantic roles the CLI and TUI use
     (see internal/core/presentation.go): tool traces and stats are the "dim"
     role, errors "error", user "user", status "status". The concrete hex is
     the dashboard's own palette, but the role→color mapping matches the other
     surfaces so an event means the same thing everywhere. */
  .ev.tool_call .b { color: var(--dim); }   /* RoleDim */
  .ev.tool_done .b { color: var(--dim); }   /* RoleDim */
  .ev.error .b { color: var(--red); }       /* RoleError */
  .ev.status .b { color: var(--violet); }   /* RoleStatus (its own accent) */
  .ev.stats .b { color: var(--dim); }       /* RoleDim */
  .ev.overwrite .b { color: var(--dim); }   /* RoleDim: in-place line, e.g. spinner */
  .ev.assistant .b, .ev.token .b { color: var(--ink); }  /* RoleAssistant */
  .ev.user .b { color: var(--green); }       /* RoleUser */

  /* Live diff blocks: a raw diff event renders as a monospace block with
     per-line coloring — added lines green, removed red, hunk headers dim —
     mirroring the terminal's diff rendering so the dashboard is as useful as
     the CLI for watching edits land. */
  .diff { margin: 4px 0 4px 0; border: 1px solid var(--line); border-radius: 6px;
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
  /* rendered markdown inside assistant blocks */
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
  #sessions li { padding: 5px 0; border-bottom: 1px solid var(--line); cursor: pointer; }
  #sessions li:hover .stitle { color: var(--cyan); }
  #sessions li.empty { color: var(--dim); cursor: default; border: none; }
  #sessions .stitle { display: block; font-size: 12px; color: var(--ink); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  #sessions .smeta { display: block; font-size: 10px; color: var(--dim); }
  #sessions li.latest .stitle::after { content: " ● latest"; color: var(--green); font-size: 10px; }
  #sessions .viewing { color: var(--cyan); }
  .empty { color: var(--dim); font-style: italic; }
  ::-webkit-scrollbar { width: 10px; height: 10px; }
  ::-webkit-scrollbar-thumb { background: var(--line); border-radius: 6px; }
  ::-webkit-scrollbar-track { background: transparent; }
  @media (max-width: 720px) { main { grid-template-columns: 1fr; } aside { display: none; } }
</style>
</head>
<body>
  <header>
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
  <main>
    <div id="feed"></div>
    <aside>
      <h2>todos</h2>
      <ul id="todos"><li class="empty">none yet</li></ul>
      <h2>sessions</h2>
      <ul id="sessions"><li class="empty">loading…</li></ul>
    </aside>
  </main>
  <form id="composer" style="display:none">
    <input id="prompt" type="text" placeholder="send a prompt to the agent…" autocomplete="off" aria-label="Prompt for the agent">
    <button type="submit" aria-label="Send prompt">send</button>
  </form>
  <script src="/dashboard.js?token=%DASH_TOKEN_URL%" defer></script>
</body>
</html>`
