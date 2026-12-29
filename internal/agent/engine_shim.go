package agent

// Internal aliases: the engine's public API is exported (RunTurn, etc.) for
// the tui/web packages; these lowercase aliases keep existing in-package call
// sites working unchanged during the split.

var runTurn = RunTurn
var runInfoCommand = RunInfoCommand
var execShell = ExecShell
var tail = Tail
