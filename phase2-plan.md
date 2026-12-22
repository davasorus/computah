# Phase 2: Frontend parity

## Objective

Make the REPL, TUI, and headless frontends use one session controller.

## Completed work

1. Add `SessionController` for canonical messages, checkpoints, turns, verification, persistence, cancellation, hooks, budgets, and exit status.
2. Make the REPL, TUI, and headless frontends use the controller.
3. Route engine, tool, shell, and Markdown output through an injected output sink.
4. Replace global stdout capture with functions that return strings.
5. Give the TUI checkpoints, the verify loop, budgets, post-turn hooks, and cancellation.
6. Add controller tests for prompts, shell, file attach, commands, approvals, verification hooks, persistence, and interrupts.
7. Route plan approval through the active frontend.
8. Keep distilled context-v2 wire messages out of the canonical session store.

## Exit criteria

- All frontends use the same lifecycle controller.
- The engine does not read terminal input while Bubble Tea owns the terminal.
- Direct engine output does not write to the TUI or headless terminal.
- Informational commands do not write to global stdout.

## Verification

- `go test ./...` passes.
- `go test -race ./...` passes.
- `go vet ./...` passes.
- `golangci-lint run ./...` reports 0 issues.
- `gofmt` and `git diff --check` pass.