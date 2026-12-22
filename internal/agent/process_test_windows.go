//go:build windows

package agent

import "strings"

// windowsShellCommand starts a child PowerShell that starts a descendant and
// records the descendant pid. The outer process waits so the tree remains live
// until the lifecycle code terminates it.
func windowsShellCommand(pidFile string) []string {
	pidFile = "'" + strings.ReplaceAll(pidFile, "'", "''") + "'"
	script := `$p = Start-Process -FilePath ping.exe -ArgumentList '-n','30','127.0.0.1' -PassThru -WindowStyle Hidden; Set-Content -LiteralPath ` +
		pidFile + ` -Value $p.Id; Wait-Process -Id $p.Id`
	return []string{"powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script}
}
