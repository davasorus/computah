# Contributing to computah

computah is a personal self-hosted AI coding agent, but issues and PRs are welcome.

## Development

Requires Go 1.27.5+.

```bash
git clone https://github.com/davasorus/computah
cd computah
make build      # or: go build -o computah .
make test       # go test -race ./...
make lint       # golangci-lint run ./...
```

computah talks to a local OpenAI-compatible model server (e.g. LM Studio). Point
it at yours with `computah run --url http://localhost:1234/v1 --model your-model`.

## Architecture

The code is split into focused packages under `internal/`:

- **core** — shared types (Message, Event), the event bus, styling, and config primitives. Imports nothing.
- **agent** — the engine: sandbox, tool registry, model loop, sessions, approvals, MCP.
- **md** — markdown rendering for the terminal.
- **tui** — the full-screen Bubble Tea interface.
- **web** — the read-only / two-way / headless web dashboard.
- **tools_ext** — engine tool plug-ins (decision, structured edits, embeddings, vault).
- **cmd** — the Cobra command tree; wires the UI and tool packages into the engine via hooks.

Presentation and tool packages depend on `agent`; `agent` never imports them —
the wiring is inverted through hooks in `cmd`, so there are no import cycles.

## Before submitting

- `make test` and `make lint` must pass.
- Keep commits conventional (`feat:`, `fix:`, `docs:`, `build:`, `ci:`) — the
  release changelog is generated from them.

## Release setup

The release workflows need these repository settings:

- Create the `release` environment. Add a required reviewer.
- Add a write-enabled deploy key for this repository. Store the private key
  in the `RELEASE_SSH_KEY` secret. Delete the old `RELEASE_PAT` secret.
- Keep branch protection on `live`. Require the `required` status check.
- Enable GitHub Actions to create and approve pull requests only if a
  workflow needs it. The release flow does not need it.

`prepare-release` runs after CI succeeds on `live`. It computes a version
with `svu`, waits for the required checks on the exact commit, and asks for
approval in the `release` environment. After approval, it verifies that
`live` did not move and pushes an annotated tag with the deploy key.

`release` runs on the tag. It tests the tag, builds the image, runs a smoke
test, pushes the image and manifest to GHCR, and then publishes the GitHub
Release with GoReleaser. It does not push images a second time.

`maintenance` runs each week. It fuzzes each fuzz target for five minutes,
builds a snapshot release, and smoke-tests the snapshot image.

To test a release locally, install GoReleaser v2.20.7 and Syft. Then run:

```bash
goreleaser release --snapshot --clean
bash scripts/smoke-image.sh ghcr.io/davasorus/computah:<snapshot>-amd64
```
