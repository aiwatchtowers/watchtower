package cmd

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"watchtower/internal/ai"
	"watchtower/internal/chat"
	"watchtower/internal/chat/connectorpolicy"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/providers"
	"watchtower/internal/tools"
)

// sessionCallOrphanAge is how old another conversation's open
// claude_ai_connector_call or builtin_tool_call row must be before a
// starting gate fails it: no live session waits longer than the 15-minute
// approval window.
const sessionCallOrphanAge = 20 * time.Minute

// Test seams for the gate's timing (zero = the gate's defaults).
var (
	aiSessionApprovalTimeout time.Duration
	aiSessionGatePoll        time.Duration
	aiSessionGateNow         func() time.Time // the approval deadline's clock
)

// aiSessionSandbox builds the claude.ai-mode child's file sandbox; tests
// substitute a stand-in for macOS's sandbox-exec.
var aiSessionSandbox = chat.NewChildSandbox

// claudeAISetup is the main chat's claude.ai mode, decided once per `ai
// session` process from one chat.ClaudeAIAvailability answer: the backend's
// mode, the prompt's section and the publish dir always agree.
type claudeAISetup struct {
	mode   chat.ClaudeAIMode
	prompt chat.ClaudeAIPrompt
	// publish is the conversation's publish dir; nil unless mode.On.
	publish *chat.PublishDir
	// reason is what Settings shows for a main chat without claude.ai
	// tools (the unavailable sidecar); "" when it has them, the surface is
	// not main, or the cause is this conversation's own (its provider, its
	// publish dir) — the sidecar is shared by every conversation.
	reason string
}

// resolveClaudeAI decides the session's claude.ai mode. env is the child's
// whole environment (os.Environ() plus whatever ClaudeOptions.Env adds —
// claudeSessionOptions adds nothing), so an API key the app inherited turns
// the mode off. Embedded surfaces get nothing (decision Q2); a Codex or
// Ollama main chat gets the prompt's one line; a Claude main chat gets the
// tools and the file sandbox its child runs in, or the reason it cannot have
// them (no sandbox, no tools).
func resolveClaudeAI(cfg *config.Config, surface string, convID int64, env []string, warn io.Writer) claudeAISetup {
	if surface != "main" {
		return claudeAISetup{}
	}
	provider := providers.ByID(cfg.AI.Provider).ID
	on, reason := chat.ClaudeAIAvailability(env, provider, surface)
	switch {
	case !providers.CapsOf(provider).AssistantConnectors:
		// The provider is the conversation's own (the Desktop passes
		// --provider per chat): Settings keeps what the Claude chats wrote.
		return claudeAISetup{prompt: chat.ClaudeAIPrompt{Kind: chat.ClaudeAIPromptOtherProvider}}
	case !on:
		return claudeAISetup{prompt: chat.ClaudeAIPrompt{Kind: chat.ClaudeAIPromptUnavailable, Reason: reason}, reason: reason}
	}
	sandbox, err := aiSessionSandbox()
	if err != nil {
		// The machine's, not this conversation's: Settings is told.
		fmt.Fprintf(warn, "claude.ai tools are off: %v\n", err)
		reason := "claude.ai tools are off: the file sandbox that keeps the chat out of protected folders is not available."
		return claudeAISetup{prompt: chat.ClaudeAIPrompt{Kind: chat.ClaudeAIPromptUnavailable, Reason: reason}, reason: reason}
	}
	publish, err := chat.NewPublishDir(chat.NeutralWorkDir(), convID)
	if err != nil {
		fmt.Fprintf(warn, "claude.ai tools are off: %v\n", err)
		return claudeAISetup{prompt: chat.ClaudeAIPrompt{Kind: chat.ClaudeAIPromptUnavailable,
			Reason: "claude.ai tools are off: the chat's publish folder could not be prepared."}}
	}
	mode := chat.ClaudeAIMode{On: true, Connectors: cfg.AI.ClaudeAI.Connectors, Sandbox: sandbox}
	return claudeAISetup{mode: mode, publish: publish, prompt: chat.ClaudeAIPrompt{
		Kind: chat.ClaudeAIPromptOn, PublishDir: publish.Path(), Connectors: mode.Connectors}}
}

// connectorsFilePath is the claude.ai connectors sidecar beside the database.
func connectorsFilePath(dbPath string) string {
	return filepath.Join(filepath.Dir(dbPath), chat.ConnectorsFileName)
}

// writeUnavailableConnectors tells Settings why the main chat has no
// claude.ai connectors. Only the main surface writes it: an embedded chat's
// "none" says nothing about the main chat's.
func writeUnavailableConnectors(dbPath string, s claudeAISetup, warn io.Writer) {
	if s.mode.On || s.reason == "" {
		return
	}
	if err := chat.WriteConnectorsFile(connectorsFilePath(dbPath), chat.UnavailableConnectors(time.Now(), s.reason)); err != nil {
		fmt.Fprintf(warn, "claude.ai connectors: %v\n", err)
	}
}

// withClaudeAI turns on claude.ai mode in a Claude session's options: the
// claude.ai built-ins, the switched-off connectors and those of a source kept
// on this Mac (and every connector's sign-in tools) hidden, the sidecar, and
// the permission gate over sink, which refuses what is hidden —
// whose Disabled map is never nil, so the gate always knows the owner's
// switches.
func withClaudeAI(opts chat.ClaudeOptions, w sessionWiring, ext []ai.ExternalMCPServer, sink chat.ActionSink) chat.ClaudeOptions {
	c := w.claudeAI
	opts.ClaudeAI = c.mode
	opts.Tools = ai.SessionBuiltins(true).Tools
	opts.ConnectorsFile = connectorsFilePath(w.dbPath)
	last, err := chat.ReadConnectorsFile(opts.ConnectorsFile)
	if err != nil {
		// Hiding is a convenience; the gate's rules are the enforcement.
		fmt.Fprintf(w.warn, "claude.ai connectors: %v\n", err)
	}
	disabled := effectiveDisabledConnectors(w.cfg, last.Servers...)
	hidden := ai.SessionBuiltins(true).Disallowed
	if extra := chat.DisabledToolTokens(disabled, last); len(extra) > 0 {
		hidden += "," + strings.Join(extra, ",")
	}
	opts.DisallowedTools = ai.WithExternalDisallowed(hidden, ext)
	opts.Gate = &chat.GateOptions{
		Sink: sink, Publish: c.publish,
		Policy: connectorpolicy.Policy{
			Disabled: chat.DisabledConnectorTokens(disabled),
			Refuse:   keptConnectorRefusal(w.cfg.AI.LocalOnly),
		},
		ApprovalTimeout: aiSessionApprovalTimeout, PollInterval: aiSessionGatePoll, Now: aiSessionGateNow,
	}
	return opts
}

// withChatBuiltins puts the session's Claude Code built-ins behind its
// permission gate (#2595; only with ai.ChatBuiltinsOn and the file
// sandbox): the gate claude.ai mode built, or a new one over sink, decides
// each built-in call against the chat's folder (place), the secrets and the
// owner's Allow always rules (read afresh per call), and asks with a
// builtin_tool_call card.
func withChatBuiltins(opts chat.ClaudeOptions, database *db.DB, sink chat.ActionSink, place chatPlace) chat.ClaudeOptions {
	if opts.Gate == nil {
		opts.Gate = &chat.GateOptions{
			Sink: sink, Policy: connectorpolicy.Policy{Disabled: map[string]bool{}},
			ApprovalTimeout: aiSessionApprovalTimeout, PollInterval: aiSessionGatePoll, Now: aiSessionGateNow,
		}
	}
	opts.Gate.Builtin, opts.Gate.LoadRules = place.builtin(), database.ListChatToolRules
	opts.Gate.Builtin.ConversationID = opts.ConversationID // the child's environment names it (claudeEnv)
	opts.Gate.WorkDir = place.cwd                          // the child's cwd, recorded on every card
	return opts
}

// registrySink is the chat permission gate's chat.ActionSink over the
// tool registry. Every row it proposes carries this `ai session` process's
// random session token, and every per-row call passes it, so no other
// process — a respawn, a resumed or replayed session of the same
// conversation — ever claims, finishes or cancels it (AGENT-05).
type registrySink struct {
	reg      *tools.Registry
	database *db.DB
	token    string
	binding  tools.Binding // the conversation's; TurnID is set per call
	now      func() time.Time
	warn     io.Writer
	// leaseDir is where the sweep asks each token's liveness lease ("" =
	// no lease: the age rules alone, chat_session_lease.go).
	leaseDir string
	// lease frees the lease; kept on the sink so the locked file stays
	// referenced (a dropped *os.File is closed by its finalizer, which
	// would free the lock) for as long as the sink lives.
	lease func()
}

func newRegistrySink(reg *tools.Registry, database *db.DB, conv *db.ChatConversation, warn io.Writer) *registrySink {
	return newRegistrySinkFor(reg, database, tools.Binding{Surface: "main", ConversationID: conv.ID,
		ContextType: conv.ContextType, ContextID: conv.ContextID}, warn)
}

// newRegistrySinkFor is a sink whose rows carry b (the chat's surface,
// conversation and context) and a fresh session token.
func newRegistrySinkFor(reg *tools.Registry, database *db.DB, b tools.Binding, warn io.Writer) *registrySink {
	b.SessionToken = rand.Text()
	if warn == nil {
		warn = io.Discard
	}
	return &registrySink{reg: reg, database: database, token: b.SessionToken, now: time.Now, warn: warn, binding: b}
}

// holdLease takes this sink's liveness lease under dir for the run and
// makes its sweep ask the leases there. Without a lease (the folder cannot
// be written) the run goes on: its rows are then swept by the age rules
// alone, as before leases.
func (s *registrySink) holdLease(dir string) (release func()) {
	if dir == "" {
		return func() {} // a database with no file: no lease, no sweep of leases
	}
	s.leaseDir = dir
	release, err := holdChatLease(dir, s.token, s.database)
	if err != nil {
		fmt.Fprintf(s.warn, "chat gate: no liveness lease (%v); a concurrent run may expire this run's cards\n", err)
		return func() {}
	}
	s.lease = release
	return release
}

var _ chat.ActionSink = (*registrySink)(nil)

// reasonWithAsker is a row's reason with the helper that asked on a last line
// of its own; askedBy "" is the chat itself.
func reasonWithAsker(reason, askedBy string) string {
	if askedBy == "" {
		return reason
	}
	return strings.TrimSpace(strings.TrimSpace(reason) + "\n" + tools.AskedByPrefix + askedBy)
}

// connectorCallRecord is a connector-call row's args.
type connectorCallRecord struct {
	Server string          `json:"server"`
	Tool   string          `json:"tool"`
	Input  json.RawMessage `json:"input"`
	Reason string          `json:"reason"`
}

// ProposeConnectorCall records the call as a pending session-applied row on
// the turn the Desktop is running (its ChatTurnCommand turn id), the only
// way such a row comes to be (Propose refuses the tool).
func (s *registrySink) ProposeConnectorCall(ctx context.Context, c chat.ConnectorCall) (int64, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false) // the card shows the input as the model sent it
	if err := enc.Encode(connectorCallRecord{Server: c.Server, Tool: c.Tool, Input: c.Input,
		Reason: reasonWithAsker(c.Reason, c.AskedBy)}); err != nil {
		return 0, fmt.Errorf("encoding the connector call: %w", err)
	}
	// The module that reaches assistant connectors owns this gate, so the row
	// carries its own connector tool, whatever else is registered.
	tool, err := harness.AssistantConnectorCallTool()
	if err != nil {
		return 0, err
	}
	return s.proposePending(ctx, tool, buf.Bytes(), c.TurnID, "connector call")
}

// ProposeBuiltinCall records a built-in call as a pending session-applied
// builtin_tool_call row on the turn (#2595).
func (s *registrySink) ProposeBuiltinCall(ctx context.Context, c chat.BuiltinCall) (int64, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false) // the card shows the input as the model sent it
	if err := enc.Encode(tools.StoredBuiltinCall{Tool: c.Tool, Input: c.Input, Cwd: c.Cwd, TurnID: c.TurnID,
		AlwaysKey: c.AlwaysKey, AlwaysKeys: c.AlwaysKeys, AlwaysLabel: c.AlwaysLabel,
		TouchesCredentials: c.TouchesCredentials,
		Reason:             reasonWithAsker(c.Reason, c.AskedBy)}); err != nil {
		return 0, fmt.Errorf("encoding the built-in call: %w", err)
	}
	return s.proposePending(ctx, tools.BuiltinToolCallTool, buf.Bytes(), c.TurnID, "built-in call")
}

// proposePending records a session call and checks it is pending.
func (s *registrySink) proposePending(ctx context.Context, tool string, args []byte, turnID, what string) (int64, error) {
	b := s.binding
	b.TurnID = turnID
	rc, err := s.reg.ProposeSessionCall(ctx, tool, bytes.TrimSpace(args), b)
	if err != nil {
		return 0, err
	}
	if rc.Status != "pending" {
		// Unreachable while the tool is AlwaysAsk; a call no owner approved
		// must never look approved to the gate.
		return 0, fmt.Errorf("%s #%d was recorded %s, not pending", what, rc.ActionID, rc.Status)
	}
	return rc.ActionID, nil
}

// ActionStatus reads the row's status; a row of another session is
// tools.ErrNotThisSession, never a status this session could act on.
func (s *registrySink) ActionStatus(_ context.Context, id int64) (string, error) {
	row, err := s.database.GetAgentAction(id)
	if err != nil {
		return "", err
	}
	if row == nil {
		return "", fmt.Errorf("#%d: %w", id, tools.ErrNotFound)
	}
	if row.SessionToken != s.token {
		return "", fmt.Errorf("#%d: %w", id, tools.ErrNotThisSession)
	}
	return row.Status, nil
}

// ClaimApproved takes the approved row and returns its stored input — the
// owner's edits included. Any error fails the row if the claim already moved
// it to executing (a failed re-read, an unreadable input): the gate then
// denies the call, and the row must not stay executing until the next
// session start calls its outcome unknown.
func (s *registrySink) ClaimApproved(_ context.Context, id int64) (json.RawMessage, bool, error) {
	row, ok, err := s.reg.ClaimSessionCall(id, s.token)
	if err == nil && !ok {
		return nil, false, nil
	}
	var input json.RawMessage
	if err == nil {
		input, err = approvedInput(row.ArgsJSON)
	}
	if err != nil {
		// Not executing (the claim itself failed) is ErrBadTransition: nothing to undo.
		if ferr := s.reg.FinishSessionCall(id, s.token, "", err.Error()); ferr != nil && !errors.Is(ferr, tools.ErrBadTransition) {
			err = fmt.Errorf("%w (and recording it: %v)", err, ferr)
		}
		return nil, false, err
	}
	return input, true, nil
}

// approvedInput is the input of a stored claude_ai_connector_call or
// builtin_tool_call row (both keep it under "input").
func approvedInput(args string) (json.RawMessage, error) {
	var rec connectorCallRecord
	if err := json.Unmarshal([]byte(args), &rec); err != nil {
		return nil, fmt.Errorf("reading the approved input: %w", err)
	}
	if len(bytes.TrimSpace(rec.Input)) == 0 {
		return nil, errors.New("the approved call has no input")
	}
	return rec.Input, nil
}

func (s *registrySink) FinishCall(_ context.Context, id int64, result, callErr string) error {
	return s.reg.FinishSessionCall(id, s.token, result, callErr)
}

func (s *registrySink) CancelCall(_ context.Context, id int64, reason string) (bool, error) {
	_, ok, err := s.reg.CancelSessionCall(id, s.token, reason)
	return ok, err
}

func (s *registrySink) ExpireCall(_ context.Context, id int64, reason string) (bool, error) {
	return s.reg.ExpireSessionCall(id, s.token, reason)
}

// ExpireOrphans fails every open connector or built-in call of this
// conversation (its previous session or run is gone: this one is starting;
// an executing built-in call lands `failed: interrupted`) and any other
// conversation's older than sessionCallOrphanAge.
func (s *registrySink) ExpireOrphans(context.Context) error {
	var live tools.SessionLiveness
	if s.leaseDir != "" {
		live = chatLeaseLiveness(s.leaseDir)
	}
	n, err := s.reg.ExpireSessionCalls(s.binding.ConversationID, s.now().Add(-sessionCallOrphanAge), live)
	if s.leaseDir != "" && err == nil {
		sweepChatLeases(s.leaseDir, s.database)
	}
	if n > 0 {
		fmt.Fprintf(s.warn, "chat gate: %d call(s) an ended session left open marked failed\n", n)
	}
	return err
}

// newQueryChatGate is a one-shot chat run's permission gate (`ai query
// --tools chat` on a transport with a stream-json child, #2595): the rows
// carry the run's surface, conversation, context and turn; the run's open
// rows of a dead earlier run are expired first. place is the chat's folder
// (resolveChatPlace), whose cwd every card records. The returned close
// frees the run's lease; the caller closes database after it.
func newQueryChatGate(cfg *config.Config, database *db.DB, place chatPlace, warn io.Writer) (*chat.StreamGate, func(), error) {
	if warn == nil {
		warn = io.Discard
	}
	sink := newRegistrySinkFor(buildToolRegistry(cfg, database), database, tools.Binding{
		Surface: aiFlagSurface, ConversationID: aiFlagConversation,
		ContextType: aiFlagContextType, ContextID: aiFlagContextID,
	}, warn)
	// The lease is taken before the sweep, so a run starting beside this
	// one sees it live, and freed only after the run (closeGate).
	releaseLease := sink.holdLease(place.leaseDir())
	g, err := chat.NewStreamGate(chat.GateOptions{
		Sink: sink, Policy: connectorpolicy.Policy{Disabled: map[string]bool{}},
		Builtin: place.builtin(), LoadRules: database.ListChatToolRules, WorkDir: place.cwd,
		ApprovalTimeout: aiSessionApprovalTimeout, PollInterval: aiSessionGatePoll, Now: aiSessionGateNow,
	}, aiFlagTurn, warn)
	if err == nil {
		err = g.ExpireOrphans(context.Background())
	}
	if err != nil {
		releaseLease()
		return nil, nil, err
	}
	return g, releaseLease, nil
}

// switchedOffConnectors is the assistant connectors the owner switched off.
func switchedOffConnectors(cfg *config.Config) []string { return cfg.AI.ClaudeAI.DisabledConnectors }
