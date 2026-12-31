# computah

[![CI](https://github.com/davasorus/computah/actions/workflows/ci.yml/badge.svg)](https://github.com/davasorus/computah/actions/workflows/ci.yml)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)

A self-hosted, terminal-based AI coding agent in Go. It runs against any
OpenAI-compatible model server — a local one like [LM Studio](https://lmstudio.ai/)
or [Ollama](https://ollama.com/) with no key required, or an authenticated
cloud/gateway endpoint via an API key. It reads and edits code in a working
directory, runs commands with approval, keeps resumable sessions, remembers
across them via [engram](https://github.com/davasorus/engram), and extends
itself with MCP tool servers.

## Install

```bash
go install github.com/davasorus/computah@latest
```

This drops a `computah` binary on your `PATH` (`$(go env GOPATH)/bin`).

## Container image

The image contains the static `computah` binary with `bash`, `git`, and CA
certificates. It runs as a non-root user. Mount a project at `/work`:

```bash
docker run --rm -v "$PWD:/work" -w /work \
  ghcr.io/davasorus/computah:latest run --url http://host.docker.internal:1234
```

## Usage

```bash
computah                    # start the interactive agent in the current dir
computah run ./project      # ...or in a specific working directory
computah run --resume latest
computah exec "add a health endpoint" --yes    # one-shot, non-interactive
computah eval cases.json --runs 3               # run an eval file
computah dashboard --write                      # web dashboard (two-way)
computah dashboard --headless                   # web-only, no terminal UI
computah config init                            # create ~/.agent/config.json
computah config add-mcp sandbox --command sandbox --arg mcp --prefer
computah version
```

`computah` with no subcommand is equivalent to `computah run`.

## AI Usage
- This was created using a combination of Online Claude Code and offline [gemma-4-12B](https://huggingface.co/google/gemma-4-12B)

### Global flags

| Flag | Meaning |
|------|---------|
| `--url` | Base URL of the OpenAI-compatible server (default: auto-detect / config) |
| `--model` | Model id (default: first chat model on the server / config) |

An optional API key for authenticated endpoints (cloud OpenAI, a proxied
gateway) is read from `api_key` in the config file or the `COMPUTAH_API_KEY`
env var; it's sent as a `Bearer` token. Local servers need no key — leave it
unset.

Values resolve **flag → `COMPUTAH_*` env → config file → auto-detect**.

## Configuration

Two layers, both optional:

- **CLI surface** (`url`, `model`) via Viper: a flag, a `COMPUTAH_URL` /
  `COMPUTAH_MODEL` env var, or `~/.agent/computah.yaml`.
- **Agent behavior** (compaction, budgets, MCP servers, hooks, etc.) via the
  agent's own `~/.agent/config.json`.

Copy [`config.example.json`](config.example.json) to `~/.agent/config.json`
and keep only the fields you need — every field is optional and unknown keys
(like the `"// ..."` comments in the example) are ignored, so defaults apply
for anything you omit.

### The `config` command

You can manage the config without hand-editing JSON:

```bash
computah config path                 # print the config file location
computah config init                 # create a starter config (--force to overwrite)
computah config show                 # print the current effective config
computah config get <key>            # print one value
computah config set <key> <value>    # set a scalar (types inferred: 16384, true, "text")

# MCP servers
computah config add-mcp <name> --command <exe> --arg <a> --arg <b> [--prefer] [--prefer-hint "..."]
computah config add-mcp <name> --url <url> --auth api_key --token-env MCP_TOKEN
computah config add-mcp <name> --url <url> --auth oauth
computah config add-mcp <name> --url <url> --auth none
computah config remove-mcp <name>
computah mcp login <name>        # OAuth browser sign-in for a URL server
computah mcp status              # local OAuth credential state
computah mcp logout <name>       # delete saved OAuth credentials

# Hooks
computah config set-hook <post_edit|pre_command|post_turn> "<command>"
computah config remove-hook <name>
```

Writes are a typed round-trip — the file is rewritten as clean, indented JSON.
If it contains keys the agent doesn't model (e.g. hand-added `"// comment"`
keys), a `config.json.bak` backup is made first, so a rewrite never silently
drops anything. `set` rejects unknown keys, so a typo can't corrupt the file.

### `~/.agent/config.json` fields

| Field | Default | Purpose |
|-------|---------|---------|
| `url`, `model`, `api_key` | auto / — | server URL, model id, Bearer token for authenticated endpoints |
| `aux_model` | main model | smaller model for compaction, titles, commit messages |
| `plan_model` | main model | stronger model for `/plan` turns |
| `fast_model` | main model | cheaper model for trivial follow-ups ("continue", "commit that") |
| `reasoning_effort` / `plan_reasoning_effort` | — | `low\|medium\|high` thinking budget for normal / `/plan` turns |
| `price_in_per_m` / `price_out_per_m` | 0 (off) | USD per 1M tokens — enables session cost in `/stats` |
| `compact_tokens` | model-based | context size at which history is compacted |
| `max_tokens` | 8192 | per-generation output cap |
| `max_turn_iters` | 40 | hard per-turn tool-call budget |
| `command_timeout_sec` | 300 | `run_command` time limit |
| `shell_env` | `login` | `login` captures the login-shell environment once; `inherit` uses the process environment |
| `budget_minutes` / `budget_ktokens` | 0 (off) | warn past a wall-clock / token budget |
| `protected` | built-in list | extra write-protected globs (e.g. `.env`, `secrets/*`) |
| `verify_command` | — | command the agent can run to self-check (e.g. `go build ./... && go test ./...`) |
| `no_checkpoints` | false | disable per-turn git snapshots |
| `read_only_tools` | — | command tool names that are safe in plan mode |
| `auto_approve_tools` | — | command tool names that skip prompts without read-only access |
| `embed_model` | — | embedding model id → enables `code_search` (semantic code search) |
| `notify_sec` | 10 | toast+bell for turns longer than this (0 = off) |
| `hooks` | — | shell commands at lifecycle points (see below) |
| `mcp_servers` | — | external tool servers (see below) |

### Repository command tools

Computah does not load `.agent/tools/*.json` from a repository by default. These
manifests can run executable code. Review the manifests before you trust them.

```bash
computah trust-tools [workdir]
```

Trust binds to the canonical repository path and the exact manifest contents.
Run the command again after a manifest change. Personal tools in
`~/.agent/tools` remain trusted.

A manifest cannot grant itself read-only or prompt-free execution. Add the
tool name to `read_only_tools` to allow it in plan mode. Add the tool name to
`auto_approve_tools` to run it without a prompt. The two lists are independent:
a read-only tool still needs `auto_approve_tools` to skip the prompt.

### Hooks

`hooks` maps a lifecycle point to a shell command. Hook values use environment
variables. `post_edit` uses `COMPUTAH_HOOK_FILE`. `pre_command` uses
`COMPUTAH_HOOK_CMD`. Quote each variable in the hook command. A **nonzero
`pre_command` exit blocks the command**.

```json
"hooks": {
  "post_edit":   "gofmt -w \"$COMPUTAH_HOOK_FILE\"",
  "pre_command": "true",
  "post_turn":   "git status -sb"
}
```

The environment passes file paths and commands as data. Do not use the old
`{file}` or `{cmd}` placeholders.

### MCP servers

`mcp_servers` extends the agent with external [MCP](https://modelcontextprotocol.io/)
tool servers over **stdio** (a child process) or **HTTP**. Set `prefer: true`
to steer the model toward a server in the system prompt, and `prefer_hint` to
describe *how* it should use a non-notes server.

```json
"mcp_servers": {
  "sandbox": {
    "command": "sandbox",
    "args": ["mcp", "-image", "python:3-alpine"],
    "prefer": true,
    "prefer_hint": "Run untrusted or experimental code here, in an isolated container, rather than run_command."
  },
  "remote": {
    "url": "https://mcp.example.com/sse",
    "token": "your-token",
    "headers": { "X-Extra": "value" }
  }
}
```

Per-server keys: `command`/`args`/`env` (stdio) or `url`/`auth`/`token`/`headers`/`insecure`
(HTTP); `no_prefix` registers tools under their own names; `prefer` / `prefer_hint`
control system-prompt steering. Tool annotations from the server are not trusted.

HTTP `auth` supports three modes:

- `api_key`: sends a configured bearer token or API-key headers.
- `oauth`: uses an OAuth 2.1 browser login.
- `none`: sends no authentication. Use this for local or public servers.

For API-key servers, set `auth` to `api_key` and use `token` or `token_env`.
For servers that use a different API-key header, set that header in `headers`.
For OAuth-protected HTTP servers, set `auth` to `oauth` and omit `token`,
`token_env`, and `Authorization` headers. Run `computah mcp login <name>` to sign
in with the browser. The command uses an OAuth 2.1 authorization-code flow with
PKCE and a loopback callback. It verifies the connection with `tools/list` before
it saves credentials in `~/.agent/mcp-oauth/`. Agent startup refreshes saved tokens
but never opens a browser. Use `computah mcp status` to see local credential state
and `computah mcp logout <name>` to delete it. `remove-mcp` deletes the saved
credential with the server entry.

For compatibility, an omitted `auth` field keeps the old behavior: a token or
`token_env` selects `api_key`; otherwise the server uses OAuth.

MCP tools require approval by default. Use `read_only_tools` for tools that are
safe in plan mode. They still require approval unless you also add them to
`auto_approve_tools`. Set `read_only` or `auto_approve` to true to apply either
policy to all tools on a server. Use `disabled_tools` to prevent a tool from
being registered:

```json
"mcp_servers": {
  "engram": {
    "url": "http://localhost:8088/mcp/",
    "read_only_tools": ["mem_search", "mem_read"],
    "auto_approve_tools": ["mem_search", "mem_read"]
  }
}
```

## Memory

computah's memory is [**engram**](https://github.com/davasorus/engram) — a
self-hosted memory service (a brain, not a notes folder) that the agent talks
to over MCP. It's how the agent recalls decisions, runbooks, and context across
sessions and projects, and records durable conclusions as it works.

engram is wired in like any other MCP server — there's nothing computah-specific
to enable. Run engram (see its repo), then add it to `mcp_servers` in
`~/.agent/config.json`:

```json
"mcp_servers": {
  "engram": {
    "url": "http://localhost:8088/mcp/",
    "auth": "none",
    "no_prefix": true,
    "prefer": true,
    "prefer_hint": "Use engram for durable memory: recall past decisions, runbooks, and context, and record significant conclusions."
  }
}
```

Or via the CLI:

```bash
computah config add-mcp engram --url http://localhost:8088/mcp/ \
  --auth none --prefer --prefer-hint "Use engram for durable memory."
```

engram exposes `mem_search`, `mem_read`, `mem_write`, `mem_patch`, `mem_links`,
`mem_list`, and `mem_delete`; `-stdio` transport is also available if you'd
rather run it as a subprocess than an HTTP endpoint. `prefer: true` steers the
model to reach for memory first; `no_prefix` keeps the tool names as-is.

## Layout

```
computah/
  main.go              entry — hands off to cmd/
  cmd/                 Cobra command tree (run, exec, eval, dashboard, version)
  internal/
    core/              shared types (Message, Event), event bus, styling, config
    agent/             the engine: sandbox, tool registry, loop, sessions, MCP
    md/                terminal markdown rendering
    tui/               full-screen Bubble Tea interface
    web/               read-only / two-way / headless web dashboard
    tools_ext/         engine tool plug-ins (edits, embeddings/code_search, git)
```

`core` imports nothing; `agent` builds on `core`; the presentation packages
(`md`, `tui`, `web`) and `tools_ext` build on `agent`. `agent` never imports
them back — `cmd` injects the UI and tool registrations through hooks, so the
dependency graph stays acyclic.

## Requirements

- Go 1.27.5+
- A local OpenAI-compatible server (LM Studio, etc.) reachable at `--url`
