package agent

// spawnHelperProcess starts a helper subprocess that creates a descendant and
// records its pid. The helper process is portable and avoids shell utilities.
func spawnHelperProcess(pidFile string) []string {
	return helperProcessArgs("spawn", pidFile)
}
