# State Ownership

This package has three state scopes. Use the correct scope.

- **Process scope:** Use this scope for server configuration. This scope includes the base URL, model names, API key, reasoning effort, context mode, verify command, and checkpoint setting. Use the accessors in `runtime_state.go`. Use `runtimeConfigMu` to protect all reads and writes.
- **Session scope:** Use this scope for conversation data. `SessionController` owns canonical messages, retry state, the active model, lifecycle state, and checkpoint history. Use the controller methods. Do not share this state between sessions.
- **Turn scope:** Use this scope for one request. Turn policy, SSE callbacks, and finish reason must move as values through the call stack. Do not store turn state in globals.

The legacy globals in `main.go`, `api.go`, and `context.go` are compatibility storage for startup and tests. Production code must use the runtime accessors.

The package-level `checkpoints` slice is a compatibility path for the terminal REPL and old tests. New code must use `SessionController.Checkpoint`, `Checkpoints`, `ClearCheckpoints`, and `RestoreCheckpoint`.

A controller copies its initial model when it starts. Use `SetModel` to change the active model for one session. This operation does not change another session or the process-wide default.

Do not use `t.Parallel` in tests that change legacy globals or process-level frontends.