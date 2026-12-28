package harness

// Signal values of SessionCaps.FailureSignal and InterruptSignal: how the
// agent reports a failed or interrupted turn.
const (
	SignalHook = "hook" // a hook event (Claude Code's StopFailure)
	SignalPull = "pull" // read from the transcript by the adapter's Watch
	SignalNone = "none"
)

// SessionCaps is what a Workbench session's agent offers (spec
// 2026-11-05-llm-transport-independence §3.5 "Session capabilities").
// Consumers ask it instead of the kind. The rows are the adapters' Caps();
// agent_capabilities.json carries the same rows to Swift and the phone
// (TestSessionAgent_CapsFixtureMatchesAdapters, the Kit's
// AgentSessionCapabilitiesTests), the POLICY-02 dual-path style.
type SessionCaps struct {
	// StateEvents is the hook events that move the row's state.
	StateEvents []string `json:"state_events"`
	// FailureSignal reports a failed turn: SignalHook, SignalPull or
	// SignalNone.
	FailureSignal string `json:"failure_signal"`
	// InterruptSignal reports the owner's Esc: SignalHook or SignalPull.
	InterruptSignal string `json:"interrupt_signal"`
	// IdleSignal: the agent reports an idle prompt (Claude Code's
	// Notification idle_prompt).
	IdleSignal bool `json:"idle_signal"`
	// PermissionWait: a PermissionRequest hook can hold the prompt while the
	// Mac terminal still shows it, and answer it (PROJ-21: the phone's
	// answer).
	PermissionWait bool `json:"permission_wait"`
	// MidturnInput: a line pasted with its Return while the agent works is
	// taken at the agent's next step instead of waiting for the turn's end.
	MidturnInput bool `json:"midturn_input"`
	// PhoneInput: the hub types a phone line (or the wrap-up line) into the
	// session (PROJ-16).
	PhoneInput bool `json:"phone_input"`
	// Elicitation: the agent reports an MCP elicitation through a hook
	// (Claude Code's Notification elicitation_dialog).
	Elicitation bool `json:"elicitation"`
	// RegistryProbe: `workbench session-probe` can tell a stale background
	// count from live work (Claude Code's session registry, Codex's rollout).
	RegistryProbe bool `json:"registry_probe"`
	// CompressedTranscript: a compressed transcript is read like a plain
	// one (Codex's zstd rollouts, N1).
	CompressedTranscript bool `json:"compressed_transcript"`
	// SubagentFeed: subagents' own transcripts reach the Workchat feed.
	SubagentFeed bool `json:"subagent_feed"`
	// Analytics: the session's transcript is imported into agent analytics
	// (AGENTLOG-01..07).
	Analytics bool `json:"analytics"`
	// LaunchHooks: a hook finds its row (and workbench) through
	// WATCHTOWER_TERMINAL_SESSION_ID (`--agent <kind>`), and the hook set is the
	// same in every folder: it arrives with the launch (its flags, or the
	// session's own plugin), or lies in a file of the folder that names no
	// workbench (a devpack.FolderInstaller). Otherwise the hooks
	// are installed into the folder and name the workbench (`--workbench N`).
	LaunchHooks bool `json:"launch_hooks"`
	// BackgroundTasks: the agent's Stop and SubagentStop list the background
	// tasks still in flight; otherwise the count is the subagent turns still
	// open.
	BackgroundTasks bool `json:"background_tasks"`
	// AppSessionID: the app chooses the agent's session id when it starts a
	// new session (Claude Code's --session-id), so the row holds one from
	// its creation and a relaunch resumes it; otherwise the agent mints its
	// own and its first SessionStart reports it.
	AppSessionID bool `json:"app_session_id"`
	// AnalyticsContext: the transcript records the context parts at session
	// start and the skill listing, which agent analytics' Context and Skills
	// blocks read (Claude Code's; a Codex rollout records neither).
	AnalyticsContext bool `json:"analytics_context"`
	// ClaudeSessionFiles: the agent keeps Claude Code's per-session files
	// the session's cleanup reads to adopt what the session's agents made
	// (auto cleanup spec 2026-11-10 §2): its subagents' records,
	// <projects dir>/<slug>/<session uuid>/subagents/agent-<id>.meta.json,
	// which name the worktrees they were started in (§2a), and its
	// scratchpad, <TMPDIR>/claude-<uid>/<slug>/<session uuid>/ (§2b).
	// Claude Code's; Codex has neither.
	ClaudeSessionFiles bool `json:"claude_session_files"`
	// Wake: a direct message may resume a stopped session of this agent (agent
	// bus, spec 2026-12-13-agent-bus-design). Claude Code's; Codex is not woken
	// in v1.
	Wake bool `json:"wake"`
	// NativeRoute: the channel of its own through which the agent takes a
	// line, past the terminal prompt (spec
	// 2026-12-21-native-session-delivery): RouteMessagingSocket,
	// RouteAppServer, or "" for an agent that has none.
	NativeRoute string `json:"native_route"`
	// StartPrompts: the agent can stop at a prompt of its own before its
	// first hook (a first-run setup, a folder trust question), so a live
	// session without a hook in this run may be waiting for the owner. Shown
	// only; holding lines until the first hook is every agent's rule.
	StartPrompts bool `json:"start_prompts"`
}

// The kinds of SessionCaps.NativeRoute. The values are stored in
// agent_capabilities.json and sent to a running session host, so they keep
// the names of the agents that brought them.
const (
	RouteMessagingSocket = "claude_socket"   // Claude Code's messaging socket
	RouteAppServer       = "codex_appserver" // the app server a Codex run is attached to
)

// TakesLineWhileWorking reports whether a line may go into the session while
// its agent works. Mid-turn input alone is not enough: every dialog that can
// open mid-turn must raise a hook state first (an MCP elicitation
// included), or a line pasted with its Return would answer a form Watchtower
// cannot see.
func (c SessionCaps) TakesLineWhileWorking() bool { return c.MidturnInput && c.Elicitation }

// TakesInterrupt reports whether the phone's one Esc (PROJ-21) may go to the
// session: a prompt the hooks report is never at risk (PermissionWait), and
// no unreported form can be open (Elicitation).
func (c SessionCaps) TakesInterrupt() bool { return c.PermissionWait && c.Elicitation }

// PhoneCaps is what the hub takes from the phone for a session of the
// agent: the terminal_session slice's `phone` key (spec 2026-11-05 §3.5,
// U5), which the phone reads to show the composer, the permission card and
// Interrupt, and the rows the hub's handlers refuse and hold by. The Kit
// fixture phone_caps.json pins it for Go, the Desktop hub and the Kit.
type PhoneCaps struct {
	// Input: lines and the finish request (PROJ-16).
	Input bool `json:"input"`
	// InputWhileWorking: a line goes in while the agent works; otherwise
	// the hub holds it until the agent is idle (TakesLineWhileWorking).
	InputWhileWorking bool `json:"input_while_working"`
	// PermissionAnswer: the phone answers a held permission prompt (PROJ-21).
	PermissionAnswer bool `json:"permission_answer"`
	// Interrupt: the phone's one Esc (PROJ-21, TakesInterrupt).
	Interrupt bool `json:"interrupt"`
}

// Phone is the row's PhoneCaps.
func (c SessionCaps) Phone() PhoneCaps {
	return PhoneCaps{
		Input:             c.PhoneInput,
		InputWhileWorking: c.PhoneInput && c.TakesLineWhileWorking(),
		PermissionAnswer:  c.PermissionWait,
		Interrupt:         c.TakesInterrupt(),
	}
}

// RolloutWatch reports that a failed or interrupted turn is read from the
// agent's transcript, not a hook (failure_signal or interrupt_signal
// "pull"): the session host's watch, or the app's bridge probe (spec
// 2026-11-05 §3.5, G5). An agent that pulls only its interrupts (Copilot:
// Esc fires no hook) is watched too, or nothing would ever read them.
func (c SessionCaps) RolloutWatch() bool {
	return c.FailureSignal == SignalPull || c.InterruptSignal == SignalPull
}

// PullEndsApproval reports that a pulled interrupt also ends an `approval`
// row: the agent pulls its interrupts but not its failures (Copilot: Esc
// in a permission dialog fires no hook, only the transcript's abort), so
// the pull is the only writer that can move such a row. An agent that
// pulls its failures too (Codex) keeps an approval until its watch
// corroborates a failed turn (checkFailedApproval).
func (c SessionCaps) PullEndsApproval() bool {
	return c.InterruptSignal == SignalPull && c.FailureSignal != SignalPull
}
