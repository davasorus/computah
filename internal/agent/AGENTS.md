# State Ownership

This package has three state scopes. Use the correct scope.

- **Process scope:** `Runtime` owns server configuration. This scope includes the base URL, model names, API key, shell environment mode, reasoning effort, context mode, verify command, checkpoint setting, hooks, tool registry, and approval broker. Use the `Runtime` accessors. Use `Runtime.mu` to protect runtime fields. The login-shell environment is captured once per process and shared by child processes.
- **Session scope:** `SessionController` and its `Session` own conversation data. `SessionController` owns canonical messages, retry state, lifecycle state, and checkpoint history. `Session` owns todos, request stats, and budget counters. Use the controller and session methods. Do not share this state between sessions.
- **Turn scope:** Use this scope for one request. Turn policy, SSE callbacks, and finish reason must move as values through the call stack. Do not store turn state in globals.

Create one `Runtime` at startup. Use `NewSessionControllerWithRuntime` or `NewSessionControllerWithSession` to attach a conversation to it. A `Runtime` can host many concurrent sessions.

The legacy globals in `main.go`, `api.go`, `context.go`, and `runtime_state.go` are compatibility storage for startup and tests. Production code must use the runtime accessors. The package-level `checkpoints` slice is a compatibility path for the terminal REPL and old tests. New code must use `SessionController.Checkpoint`, `Checkpoints`, `ClearCheckpoints`, and `RestoreCheckpoint`.

A controller copies its initial model when it starts. Use `SetModel` to change the active model for one session. This operation does not change another session or the runtime default.

Do not use `t.Parallel` in tests that change legacy globals or process-level frontends.

# Extracted helpers

`internal/tools`, `internal/tools/file`, `internal/tools/fetch`, `internal/tools/schema`, `internal/toolregistry`, `internal/diff`, and `internal/gitx` are helper packages. They have no state. They must not own runtime, session, turn, approval, mutation, checkpoint, or presentation state. Keep agent adapters for these functions. The diff package computes line hunks, renders them, and parses and applies unified patches. The agent keeps path limits, mutation transactions, backup state, and event output.
