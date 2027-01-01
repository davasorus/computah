// Runtime ownership
//
// Process-scoped configuration lives behind runtimeConfigMu. Startup, /model,
// /effort, /ctx, and the web settings path update it through setters. Turn
// code reads it through accessors, so concurrent sessions cannot observe
// partially updated configuration.
//
// Session-scoped state is owned by SessionController: canonical messages,
// retry state, active model selection, lifecycle, and checkpoint history.
// Per-turn state (tool policy, callbacks, finish reason) travels as values
// through the request call stack and must never be stored in globals.
//
// The underlying package variables are compatibility storage for startup and
// tests. Production reads and writes must use the accessors in this file.
package agent

import "sync"

var runtimeConfigMu sync.RWMutex

func runtimeBaseURL() string {
	runtimeConfigMu.RLock()
	defer runtimeConfigMu.RUnlock()
	return curBaseURL
}

func runtimeModel() string {
	runtimeConfigMu.RLock()
	defer runtimeConfigMu.RUnlock()
	return curModel
}

func runtimeModelConfig() (plan, fast, aux string) {
	runtimeConfigMu.RLock()
	defer runtimeConfigMu.RUnlock()
	return planModel, fastModel, auxModel
}

func runtimeVerifyCommand() string {
	runtimeConfigMu.RLock()
	defer runtimeConfigMu.RUnlock()
	return verifyCommand
}

func runtimeAPIKey() string {
	runtimeConfigMu.RLock()
	defer runtimeConfigMu.RUnlock()
	return apiKey
}

func runtimeShellEnv() string {
	runtimeConfigMu.RLock()
	defer runtimeConfigMu.RUnlock()
	return shellEnvMode
}

func runtimeEfforts() (normal, plan string) {
	runtimeConfigMu.RLock()
	defer runtimeConfigMu.RUnlock()
	return reasoningEffort, planReasoningEffort
}

func runtimeContextV2() bool {
	runtimeConfigMu.RLock()
	defer runtimeConfigMu.RUnlock()
	return contextV2
}

func runtimeCheckpointsOff() bool {
	runtimeConfigMu.RLock()
	defer runtimeConfigMu.RUnlock()
	return checkpointsOff
}

func setRuntimeConnection(baseURL, model string) {
	runtimeConfigMu.Lock()
	defer runtimeConfigMu.Unlock()
	curBaseURL, curModel = baseURL, model
}

func setRuntimeModel(model string) {
	runtimeConfigMu.Lock()
	defer runtimeConfigMu.Unlock()
	curModel = model
}

func setRuntimeModelConfig(plan, fast, aux string) {
	runtimeConfigMu.Lock()
	defer runtimeConfigMu.Unlock()
	planModel, fastModel, auxModel = plan, fast, aux
}

func setRuntimeVerifyCommand(cmd string) {
	runtimeConfigMu.Lock()
	defer runtimeConfigMu.Unlock()
	verifyCommand = cmd
}

func setRuntimeAPIKey(key string) {
	runtimeConfigMu.Lock()
	defer runtimeConfigMu.Unlock()
	apiKey = key
}

func setRuntimeShellEnv(mode string) {
	runtimeConfigMu.Lock()
	defer runtimeConfigMu.Unlock()
	shellEnvMode = mode
}

func setRuntimeEfforts(normal, plan string) {
	runtimeConfigMu.Lock()
	defer runtimeConfigMu.Unlock()
	reasoningEffort, planReasoningEffort = normal, plan
}

func setRuntimeContextV2(on bool) {
	runtimeConfigMu.Lock()
	defer runtimeConfigMu.Unlock()
	contextV2 = on
}

func setRuntimeCheckpointsOff(off bool) {
	runtimeConfigMu.Lock()
	defer runtimeConfigMu.Unlock()
	checkpointsOff = off
}
