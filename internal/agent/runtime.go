// Runtime and Session ownership.
//
// A Runtime is process scope: configuration, the tool registry, the approval
// broker, and the frontends attached to it. A Runtime can host many sessions.
//
// A Session is conversation scope: the canonical transcript, its checkpoints,
// todo list, request stats, and budget counters. Two sessions in one process
// never share those values.
//
// Turn scope (tool policy, callbacks, finish reason) is still passed by value
// through the call stack and is never stored here.
package agent

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/davasorus/computah/internal/core"
)

// Runtime is the process-scoped owner shared by every session in one process.
// Frontends and the CLI create one Runtime at startup and attach sessions to
// it. The compatibility globals in runtime_state.go remain for old tests, but
// new code must hold a *Runtime.
type Runtime struct {
	mu sync.RWMutex

	legacy bool

	baseURL         string
	model           string
	planModel       string
	fastModel       string
	auxModel        string
	verifyCommand   string
	shellEnv        string
	apiKey          string
	reasoningEffort string
	planEffort      string
	contextV2       bool
	checkpointsOff  bool

	// hooks are process configuration. A session reads them through Runtime.
	hooks map[string]string

	// root is the working directory used by hooks, completion, and command
	// rendering. Sessions may have their own Sandbox root; this is the
	// frontend's default.
	root string

	// tools is the tool registry shared by sessions that use this Runtime.
	// A nil registry uses the package-level compatibility registry.
	tools *toolRegistry

	// builtinToolNames snapshots non-MCP tool names for no_prefix MCP
	// registration.
	builtinMu        sync.RWMutex
	builtinToolNames map[string]bool

	// approvals routes approval prompts for this Runtime's frontends. A nil
	// broker uses the package-level compatibility broker.
	approvals *approvalBrokerT

	// budgetMinutes and budgetKTokens are process configuration. Session
	// tracks its own elapsed time and token counters.
	budgetMinutes int
	budgetKTokens int

	// priceInPerM and priceOutPerM apply to every session's stats in this
	// process.
	priceInPerM  float64
	priceOutPerM float64
}

// Session is the conversation-scoped state owned by one SessionController.
// It is safe to run multiple sessions concurrently.
type Session struct {
	// legacy marks the compatibility session. Its stats, todos, and budget
	// counters live in the historical package variables.
	legacy bool

	// rt is the Runtime this session belongs to.
	rt *Runtime

	// stats records this session's requests and token use.
	stats statsRecorder

	todos struct {
		sync.RWMutex
		items []todoItem
	}

	// budget warning state belongs to this session, not the process.
	budgetMu     sync.Mutex
	start        time.Time
	timeWarnedAt int
	tokWarnedAt  int

	spawnMu    sync.Mutex
	spawnDepth int
}

// NewRuntime creates a process-scoped runtime with an isolated tool registry
// and approval broker. Built-in tools are copied from the default registry so
// a fresh Runtime is usable without global registration.
func NewRuntime() *Runtime {
	return &Runtime{
		tools:     cloneToolRegistry(defaultToolRegistry),
		approvals: &approvalBrokerT{},
	}
}

// cloneToolRegistry snapshots a registry into isolated storage.
func cloneToolRegistry(src *toolRegistry) *toolRegistry {
	dst := newToolRegistry()
	if src == nil {
		return dst
	}
	entries, readOnly := src.snapshotState()
	dst.replaceAll(entries, readOnly)
	return dst
}

// defaultRuntime backs the package-level compatibility APIs. It reads and
// writes the historical package variables so old tests and startup code keep
// working while production sessions use isolated state.
var defaultRuntime = &Runtime{legacy: true}

// DefaultRuntime returns the process runtime used by legacy entry points.
func DefaultRuntime() *Runtime { return defaultRuntime }

// NewSession creates conversation-scoped state for a Runtime.
func (r *Runtime) NewSession() *Session {
	return &Session{rt: r, start: time.Now()}
}

// compatSession backs the legacy package-level state accessors.
var compatSession = &Session{legacy: true, rt: defaultRuntime}

// --- Runtime config accessors ---

func (r *Runtime) BaseURL() string {
	if r == nil || r.legacy {
		return runtimeBaseURL()
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.baseURL
}

func (r *Runtime) Model() string {
	if r == nil || r.legacy {
		return runtimeModel()
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.model
}

func (r *Runtime) ModelConfig() (plan, fast, aux string) {
	if r == nil || r.legacy {
		return runtimeModelConfig()
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.planModel, r.fastModel, r.auxModel
}

// PlanModel returns the configured plan model, or the active model.
func (r *Runtime) PlanModel() string {
	plan, _, _ := r.ModelConfig()
	if plan != "" {
		return plan
	}
	return r.Model()
}

// FastModel returns the configured fast model, or the active model.
func (r *Runtime) FastModel() string {
	_, fast, _ := r.ModelConfig()
	if fast != "" {
		return fast
	}
	return r.Model()
}

// AuxModel returns the configured housekeeping model, or the active model.
func (r *Runtime) AuxModel() string {
	_, _, aux := r.ModelConfig()
	if aux != "" {
		return aux
	}
	return r.Model()
}

// ModelForTurn selects the session model for one turn. Plan mode never reads
// mutable state, and trivial turns use the configured fast model.
func (r *Runtime) ModelForTurn(policy turnPolicy, base, userInput string) string {
	plan, fast, _ := r.ModelConfig()
	fallback := base
	if fallback == "" {
		fallback = r.Model()
	}
	if policy.plan {
		if plan != "" {
			return plan
		}
		return fallback
	}
	if fast != "" && isTrivialTurn(userInput) {
		return fast
	}
	return fallback
}

func (r *Runtime) VerifyCommand() string {
	if r == nil || r.legacy {
		return runtimeVerifyCommand()
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.verifyCommand
}

// ShellEnv returns the configured shell-environment mode. The default is
// "login": capture the login shell environment once and reuse it.
func (r *Runtime) ShellEnv() string {
	if r == nil || r.legacy {
		return runtimeShellEnv()
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.shellEnv
}

func (r *Runtime) APIKey() string {
	if r == nil || r.legacy {
		return runtimeAPIKey()
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.apiKey
}

func (r *Runtime) Efforts() (normal, plan string) {
	if r == nil || r.legacy {
		return runtimeEfforts()
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.reasoningEffort, r.planEffort
}

func (r *Runtime) ContextV2() bool {
	if r == nil || r.legacy {
		return runtimeContextV2()
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.contextV2
}

func (r *Runtime) CheckpointsOff() bool {
	if r == nil || r.legacy {
		return runtimeCheckpointsOff()
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.checkpointsOff
}

func (r *Runtime) Hooks() map[string]string {
	if r == nil || r.legacy {
		return copyHooks(hooks)
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return copyHooks(r.hooks)
}

func copyHooks(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func (r *Runtime) Root() string {
	if r == nil || r.legacy {
		return curRoot
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.root
}

func (r *Runtime) BudgetConfig() (minutes, ktokens int) {
	if r == nil || r.legacy {
		return budgetMinutes, budgetKTokens
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.budgetMinutes, r.budgetKTokens
}

func (r *Runtime) Pricing() (in, out float64) {
	if r == nil || r.legacy {
		return priceInPerM, priceOutPerM
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.priceInPerM, r.priceOutPerM
}

func (r *Runtime) SetConnection(baseURL, model string) {
	if r == nil || r.legacy {
		setRuntimeConnection(baseURL, model)
		return
	}
	r.mu.Lock()
	r.baseURL, r.model = baseURL, model
	r.mu.Unlock()
}

func (r *Runtime) SetModel(model string) {
	if r == nil || r.legacy {
		setRuntimeModel(model)
		return
	}
	r.mu.Lock()
	r.model = model
	r.mu.Unlock()
}

func (r *Runtime) SetModelConfig(plan, fast, aux string) {
	if r == nil || r.legacy {
		setRuntimeModelConfig(plan, fast, aux)
		return
	}
	r.mu.Lock()
	r.planModel, r.fastModel, r.auxModel = plan, fast, aux
	r.mu.Unlock()
}

func (r *Runtime) SetVerifyCommand(cmd string) {
	if r == nil || r.legacy {
		setRuntimeVerifyCommand(cmd)
		return
	}
	r.mu.Lock()
	r.verifyCommand = cmd
	r.mu.Unlock()
}

func (r *Runtime) SetShellEnv(mode string) {
	if r == nil || r.legacy {
		setRuntimeShellEnv(mode)
		return
	}
	r.mu.Lock()
	r.shellEnv = mode
	r.mu.Unlock()
}

func (r *Runtime) SetAPIKey(key string) {
	if r == nil || r.legacy {
		setRuntimeAPIKey(key)
		return
	}
	r.mu.Lock()
	r.apiKey = key
	r.mu.Unlock()
}

func (r *Runtime) SetEfforts(normal, plan string) {
	if r == nil || r.legacy {
		setRuntimeEfforts(normal, plan)
		return
	}
	r.mu.Lock()
	r.reasoningEffort, r.planEffort = normal, plan
	r.mu.Unlock()
}

func (r *Runtime) SetContextV2(on bool) {
	if r == nil || r.legacy {
		setRuntimeContextV2(on)
		return
	}
	r.mu.Lock()
	r.contextV2 = on
	r.mu.Unlock()
}

func (r *Runtime) SetCheckpointsOff(off bool) {
	if r == nil || r.legacy {
		setRuntimeCheckpointsOff(off)
		return
	}
	r.mu.Lock()
	r.checkpointsOff = off
	r.mu.Unlock()
}

func (r *Runtime) SetHooks(h map[string]string) {
	if r == nil || r.legacy {
		hooks = copyHooks(h)
		return
	}
	r.mu.Lock()
	r.hooks = copyHooks(h)
	r.mu.Unlock()
}

func (r *Runtime) SetRoot(root string) {
	if r == nil || r.legacy {
		curRoot = root
		return
	}
	r.mu.Lock()
	r.root = root
	r.mu.Unlock()
}

func (r *Runtime) SetBudgetConfig(minutes, ktokens int) {
	if r == nil || r.legacy {
		budgetMinutes, budgetKTokens = minutes, ktokens
		return
	}
	r.mu.Lock()
	r.budgetMinutes, r.budgetKTokens = minutes, ktokens
	r.mu.Unlock()
}

func (r *Runtime) SetPricing(in, out float64) {
	if r == nil || r.legacy {
		priceInPerM, priceOutPerM = in, out
		return
	}
	r.mu.Lock()
	r.priceInPerM, r.priceOutPerM = in, out
	r.mu.Unlock()
}

// ToolRegistry returns the Runtime's tool registry. The legacy runtime uses
// the package-level registry compatibility storage.
func (r *Runtime) ToolRegistry() *toolRegistry {
	if r == nil || r.legacy {
		return defaultToolRegistry
	}
	return r.tools
}

// Approvals returns the Runtime's approval broker.
func (r *Runtime) Approvals() *approvalBrokerT {
	if r == nil || r.legacy {
		return approvals
	}
	return r.approvals
}

// --- Session-scoped todos ---

func (s *Session) setTodos(items []todoItem) {
	if s == nil || s.legacy {
		setTodos(items)
		return
	}
	s.todos.Lock()
	s.todos.items = append([]todoItem(nil), items...)
	s.todos.Unlock()
	core.EmitState(CurrentDashboardState())
}

func (s *Session) currentTodos() []todoItem {
	if s == nil || s.legacy {
		return currentTodos()
	}
	s.todos.RLock()
	defer s.todos.RUnlock()
	return append([]todoItem(nil), s.todos.items...)
}

// --- Session-scoped stats/budget helpers ---

func (s *Session) statsSnapshot() StatsSnapshot {
	if s == nil || s.legacy {
		return legacyStatsSnapshot()
	}
	s.stats.mu.Lock()
	defer s.stats.mu.Unlock()
	return StatsSnapshot{
		Requests:   s.stats.requests,
		PromptTk:   s.stats.promptTk,
		GenTk:      s.stats.genTk,
		ThinkTk:    s.stats.thinkTk,
		LastTTFBms: s.stats.lastTTFB.Milliseconds(),
		CostUSD:    s.stats.sessionCostUSDForRuntime(s.rt),
	}
}

func (s *Session) statsRender() string {
	if s == nil || s.legacy {
		return stats.render()
	}
	return s.stats.renderForRuntime(s.rt)
}

func (s *Session) budgetTokensUsed() int {
	if s == nil || s.legacy {
		return budgetTokensUsed()
	}
	s.stats.mu.Lock()
	defer s.stats.mu.Unlock()
	return s.stats.genTk + s.stats.thinkTk
}

func (s *Session) checkBudget() {
	if s == nil || s.legacy {
		checkBudget()
		return
	}
	rt := s.rt
	if rt == nil {
		rt = DefaultRuntime()
	}
	minutes, ktokens := rt.BudgetConfig()
	s.budgetMu.Lock()
	defer s.budgetMu.Unlock()
	if !s.start.IsZero() && minutes > 0 {
		mins := int(time.Since(s.start).Minutes())
		step := minutes / 2
		if step < 1 {
			step = 1
		}
		reached := minutes
		for reached+step <= mins {
			reached += step
		}
		if mins >= minutes && reached > s.timeWarnedAt {
			s.timeWarnedAt = reached
			emitLineC(cYellow, fmt.Sprintf("  ⏱ session budget: %d min elapsed (ceiling %d) — good moment to /commit or wrap up",
				mins, minutes))
		}
	}
	if ktokens > 0 {
		usedK := s.budgetTokensUsed() / 1000
		step := ktokens / 2
		if step < 1 {
			step = 1
		}
		reached := ktokens
		for reached+step <= usedK {
			reached += step
		}
		if usedK >= ktokens && reached > s.tokWarnedAt {
			s.tokWarnedAt = reached
			emitLineC(cYellow, fmt.Sprintf("  ⏱ session budget: ~%dk tokens generated (ceiling %dk) — consider /compact or a fresh session",
				usedK, ktokens))
		}
	}
}

func (s *Session) renderBudget() string {
	if s == nil || s.legacy {
		return renderBudget()
	}
	rt := s.rt
	if rt == nil {
		rt = DefaultRuntime()
	}
	minutes, ktokens := rt.BudgetConfig()
	usedK := s.budgetTokensUsed() / 1000
	s.budgetMu.Lock()
	start := s.start
	s.budgetMu.Unlock()

	var b strings.Builder
	appendf := func(format string, args ...any) {
		fmt.Fprintf(&b, format, args...)
	}
	if minutes == 0 && ktokens == 0 {
		return "no session budget set — config \"budget_minutes\" and/or \"budget_ktokens\" enable warnings\n"
	}
	if !start.IsZero() {
		mins := time.Since(start).Minutes()
		if minutes > 0 {
			appendf("time:   %.0f min / %d min ceiling (%.0f%%)\n", mins, minutes, 100*mins/float64(minutes))
		} else {
			appendf("time:   %.0f min (no ceiling)\n", mins)
		}
	}
	if ktokens > 0 {
		appendf("tokens: ~%dk / %dk ceiling (%d%%) generated+reasoning\n", usedK, ktokens, 100*usedK/ktokens)
	} else {
		appendf("tokens: ~%dk generated+reasoning (no ceiling)\n", usedK)
	}
	return b.String()
}

// RuntimeContext is a convenience for code that only needs a context.
func (r *Runtime) RuntimeContext() context.Context { return RuntimeContext() }
