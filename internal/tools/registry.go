// Package tools is the assistant's tool registry — the single catalog of
// what the assistant can do, with per-tool access class and trust.
//
// Controlled writes (spec §6): a write tool called through Propose never
// reaches its Execute; the registry records an agent_actions row and hands
// the model a receipt. Execution happens only through Apply, which the
// Desktop drives after the owner approved (or inline when the owner granted
// the tool "execute" trust). MCP is one adapter over this package; the Go
// tool loop for HTTP providers (runtime B) will be the second.
package tools

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"

	"watchtower/internal/agentkind"
	"watchtower/internal/db"
	"watchtower/internal/workbenchfolders"
)

// Access classifies what a tool does: a read never needs approval, a write
// always goes through the proposal flow.
type Access string

const (
	AccessRead  Access = "read"
	AccessWrite Access = "write"
)

// Trust is the owner's standing decision for a write tool: ask every time,
// or execute immediately without a per-call approval.
type Trust string

const (
	TrustAsk     Trust = "ask"
	TrustExecute Trust = "execute"
)

// AutomationSurface is the surface an automation run calls tools on; a
// proposal it records carries AutomationContextType with the run id as its
// context id (spec 2026-10-14-automations-design §6.1).
const (
	AutomationSurface     = "automation"
	AutomationContextType = "automation_run"
)

// AutomationEditorSurface is the "change it in words" chat bound to one
// automation (spec 2026-10-14-automations-design §11, §14.5): it carries
// main's tools and the authoring ones (draft_automation).
const AutomationEditorSurface = "automation_editor"

// InboxSurface is the owner's own press in the Desktop's Inbox (spec
// 2026-10-22-inbox-built-in-automations-design §6.2, gap 17): no MCP server,
// chat or tool loop mounts it, and like the workbench it is no trust place.
// apply_track_action (AlwaysAsk) is proposed and approved by the same press
// (`actions propose --approve`); create_target answers a card's target
// button and the InboxReplyTools a row's Reply, both proposed only.
const InboxSurface = "inbox"

// TargetsSurface is `watchtower mcp --targets` (spec
// 2026-12-20-personal-target-hierarchy): an external agent's proposals to
// change the owner's personal targets. Like the inbox it is no trust place:
// its tools are AlwaysAsk and every proposal waits for the owner's Approve.
const TargetsSurface = "targets"

// TargetsContextType is the context type of every `watchtower mcp --targets`
// proposal; its context id is the connection's random id, so one agent
// process's proposals share it (the Inbox's Approve all group).
const TargetsContextType = "mcp_targets"

// inboxReplyTools are the tools a Reply from an Inbox row proposes (Inbox
// builder B, asks #445 and #451): on the inbox surface, External, and never
// approved in the same press — `actions propose --approve` refuses them, so
// a reply waits for the owner's Approve in Needs approval.
// The list lives in internal/db (db.InboxReplyToolNames), which also needs it
// for the open-approval predicate.
var inboxReplyTools = db.InboxReplyToolNames()

// InboxReplyTools returns a fresh copy of the Reply tools' names.
func InboxReplyTools() []string { return slices.Clone(inboxReplyTools) }

// IsInboxReplyTool reports whether name is one of the Reply tools.
func IsInboxReplyTool(name string) bool { return slices.Contains(inboxReplyTools, name) }

// Binding is where a proposal came from: the chat surface, conversation and
// turn the Desktop passed to the chat-mode server. TurnIDFunc, when set, is
// read once at the start of every registry call (live) into TurnID and wins
// over it — a warm `ai session` spans many turns and publishes the running
// one through a turn file (spec §1.2). TurnID is empty or stale in a live
// chat, so a tool reads the turn from the Binding of its call, after live.
//
// WorkbenchID binds the session to one workbench (`watchtower mcp --workbench
// N`): every call first checks the workbench still exists, and workbench tools
// scope every row they touch to it (DEV-06). A chat bound to a workbench (its
// target's, automation's or ask's — ResolveChatWorkbench) carries it too, set
// per call through WorkbenchIDFunc; its rows keep the chat's own context
// (newProposalRow), and a workbench tool's row pins the workbench into its
// args instead. DirectApply makes Propose apply a non-External tool inline
// for this call only — the owner's standing trust rows are neither read nor
// changed — and refuses an External one outright.
// ChatProjectID is the chat project of a project chat (`ai session
// --project-id N`, passed on as `mcp --chat --chat-project N`): it only
// steers search_knowledge toward the project's pinned sources, and grants
// nothing — a chat project owns no rows a tool could write.
type Binding struct {
	Surface        string
	ConversationID int64
	ContextType    string
	ContextID      string
	TurnID         string
	// TurnIDFunc is read once per registry call (live) into TurnID; "" (a
	// turn file gone or unreadable) means no turn.
	TurnIDFunc func() string
	// ToolUseID is the agent's own id of this call, the one the chat's stream
	// gives the same call; "" when the client did not say. Set per call by the
	// MCP server. It tells who in the chat called, never what is allowed.
	ToolUseID   string
	WorkbenchID int64
	// WorkbenchIDFunc, when set, is read once at the start of every registry
	// call (ListFor, Propose, CallRead, WorkbenchAlive) and wins over
	// WorkbenchID: a chat re-resolves its workbench per call, so one deleted
	// mid-chat stops binding it (0) instead of failing every tool. An error
	// (a failed read) fails the call: a bound chat never runs unbound, where
	// it could name another workbench.
	WorkbenchIDFunc func() (int64, error)
	// GoalTargetID is the target T of a Watchman goal chat (context
	// watchman_goal/T), 0 on every other binding: set by live and bindingOf
	// from the context, never from a flag. The chat's workbench is T's
	// (ResolveChatWorkbench).
	GoalTargetID int64
	// TerminalSessionID is the terminal_sessions row of the Desktop session
	// the MCP server runs in (WATCHTOWER_TERMINAL_SESSION_ID); 0 = none. Filled
	// only by `mcp --workbench`; a tuning proposal cites it as evidence.
	TerminalSessionID int64
	ChatProjectID     int64
	DirectApply       bool
	// Agent is `mcp --agent`: the agent a workbench session runs, when no
	// terminal session row names it (agentLabelFor). Empty = not given.
	Agent agentkind.Kind
	// LocalModel says the model reading the answer runs on this Mac, so a
	// source kept on this Mac is not hidden from it. False means a cloud
	// model. Set only by the in-process runtime-B loops, for one turn, after
	// ollama.CheckOnThisMac passed for that turn's model (agentloop), and by a
	// recipe script's own tool() read, which no model sees (automations'
	// readTool; the run's later cloud calls are refused); never from a flag.
	// Not persisted.
	LocalModel bool
	// OnRawRead, when set, learns right before a read tool runs which sources'
	// raw text this call can return: Tool.RawSourcesOf without the ones hidden
	// from it, whatever is kept on this Mac now, since a source may be ticked
	// later. An error fails the call. Set only for an automation's agent(),
	// whose answer the script may keep. Not persisted.
	OnRawRead func(sources []string) error
	// AutomationRunID is the automation run a call is made for. Set only by
	// the automations executor (with Surface AutomationSurface), never with
	// DirectApply (admitProposal refuses the pair). A proposal records it as
	// context_type 'automation_run' / context_id <run id>, so bindingOf
	// rebuilds it for a later Apply; the run's auto grants are read through it.
	AutomationRunID int64
	// AutomationAgent is set only for calls made inside an automation's
	// agent() (P6's runtime-B loop and its `--surface automation` MCP server):
	// on the automation surface such a call always resolves to ask, whatever
	// grant or trust row exists (spec §6.5, proposals stay pending). Not
	// persisted — a later Apply does not need it.
	AutomationAgent bool
	// SessionToken identifies one chat-session process (a warm `ai session`
	// child's gate). ProposeSessionCall requires it and stores it on the row;
	// only that token claims, finishes or cancels the row. Unused elsewhere.
	SessionToken string
	// TurnGate, when set, is asked before any write call is admitted: nil
	// lets it through, an error refuses it and writes nothing. The
	// Watchman goal chat sets it from its turn's origin and grants (spec
	// 2026-12-13-watchman-chat-session-control §4); reads never pass it.
	TurnGate func(tool string, args json.RawMessage) error
	// AdmitTx, when set, is asked inside the write transaction that records a
	// proposal, after its row (id) is inserted: an error leaves no row and
	// refuses the call. A limit counted from the rows belongs here: TurnGate
	// reads before the insert, so two calls at once may both pass it. It must
	// read through tx only and call nothing slow. A Watchman check-in turn
	// sets it (orchestrator.CheckinAdmit). Not persisted.
	AdmitTx func(tx *sql.Tx, id int64, tool string, args json.RawMessage) error
	// TurnRunning, when set, checks at the call that this binding's turn is
	// the chat's own turn and still runs. A read that changes what the chat
	// has read (read_goal_channel's cursor) changes it only when this is set
	// and answers nil; the Watchman goal chat sets it. An Unattended write
	// needs it too, at the proposal, right before it runs, and in the tool's
	// body after a slow step (UnattendedTurnRuns). Not persisted.
	TurnRunning func() error
	// AskOnly files every write this binding admits as a pending card the
	// owner approves, whatever trust row or grant exists. Not persisted — the
	// owner's later Apply does not need it.
	AskOnly bool
	// CardOnly, when set, is AskOnly for the tools it answers true for: a
	// Watchman check-in turn's goal and instruction writes
	// (orchestrator.CheckinCardOnly). Not persisted, like AskOnly.
	CardOnly func(tool string) bool
	// SessionGate, when set, is asked again inside a tool right before an
	// effect on the session, past its slow steps; TurnGate asked it at the
	// proposal. A Watchman check-in turn sets it
	// (orchestrator.CheckinOwner.SessionGate). Never inside a transaction: it
	// may read a transcript. Not persisted.
	SessionGate func(ctx context.Context, tool string, sessionID int64) error
	// ReadGate, when set, is asked before a read tool runs: an error refuses
	// the call, and ListFor leaves the tool out. A Watchman check-in turn sets
	// it (orchestrator.CheckinReadGate). Not persisted: an applied row is a
	// write.
	ReadGate func(tool string) error
	// Unattended is true for a Watchman check-in turn: nobody is at the chat,
	// so what a write says of its actor is Watchman, not the owner, and its
	// session tools act on armed sessions only. Not persisted, like AskOnly:
	// a card the owner approves is applied as the owner's, so a rule keyed on
	// it must refuse the proposal, not only the run.
	Unattended bool
	// StartTurn is true for the check-in that starts a goal: it moves a clean
	// group of tasks under the goal with no card (update_target, mayAdoptNow).
	// Not persisted, like Unattended.
	StartTurn bool
	// BeforeEffect, set only by the automations executor for a run's call,
	// runs in Apply right before an External tool's Execute, after the row
	// is claimed executing: the run's begun record ships and the writer
	// lease is checked there (spec §6.3, Task 20). An error leaves the
	// effect unmade and the row failed with EffectNotMadePrefix (or
	// EffectNeverMadePrefix when no attempt passed it yet). It gets
	// the claimed row's id. Not persisted: a later Apply of the row (the
	// owner's) runs without it.
	BeforeEffect func(ctx context.Context, actionID int64) error
	// ClientName is the MCP client's name (`initialize` clientInfo.name) of a
	// `watchtower mcp --targets` connection. A personal target tool stores it,
	// clipped, as its args' "client" for the Inbox card — display only, never
	// part of a key or a check. Not persisted on the row itself.
	ClientName string
	// Fence, set by the automations executor with BeforeEffect, is asked
	// inside the transaction of Apply's write of the claimed row's end
	// after Execute (db.TransitionAgentActionFenced): an error — the run's
	// writer lease moved — writes nothing, the row stays executing and the
	// holder settles it. A failure before Execute (the effect not made) is
	// written unfenced: it is true whoever reads it. agent_actions ships
	// whoever holds the lease, so a fenced run's late write would otherwise
	// land over the holder's settle. Asked for External tools only (the
	// rows a settle may write). Not persisted.
	Fence func() error
}

// live is b with TurnIDFunc read into TurnID and WorkbenchIDFunc into
// WorkbenchID: the binding one registry call runs under, so the bound check,
// the stored row and Execute see one read of the running turn. The workbench
// read's error fails that call.
func (b Binding) live() (Binding, error) {
	b.GoalTargetID = goalTargetOf(b.ContextType, b.ContextID)
	if b.TurnIDFunc != nil {
		b.TurnID, b.TurnIDFunc = b.TurnIDFunc(), nil
	}
	if b.WorkbenchIDFunc == nil {
		return b, nil
	}
	id, err := b.WorkbenchIDFunc()
	if err != nil {
		return b, fmt.Errorf("resolving the chat's workbench: %w", err)
	}
	b.WorkbenchID, b.WorkbenchIDFunc = id, nil
	return b, nil
}

// EffectNotMadePrefix starts the error of a row whose External effect was
// not made because Binding.BeforeEffect refused it: the effect certainly
// did not happen on that attempt. It speaks for the last attempt only — an
// earlier one may have landed — so a keyed retry still looks its effect up.
const EffectNotMadePrefix = "not made: "

// EffectNeverMadePrefix is EffectNotMadePrefix (it starts with it, so a
// "not made" check matches both) for a refusal that speaks for every
// attempt so far: the barrier refused the row's first attempt, or a retry
// of a row whose every earlier attempt it had refused. No attempt reached
// the effect, so a retry has nothing to look up (effectMayHaveLanded).
const EffectNeverMadePrefix = EffectNotMadePrefix + "never attempted: "

// effectMayHaveLanded reports whether an earlier attempt of call's row may
// have made its effect: false on a first attempt and on a retry whose row
// failed EffectNeverMadePrefix. A keyed retry looks its effect up only when
// this is true.
func effectMayHaveLanded(d *db.DB, call Call) (bool, error) {
	if !call.Retry {
		return false, nil
	}
	row, err := d.GetAgentAction(call.ActionID)
	if err != nil {
		return false, err
	}
	if row == nil {
		return false, fmt.Errorf("action #%d not found", call.ActionID)
	}
	return !strings.HasPrefix(row.Error, EffectNeverMadePrefix), nil
}

// Call is what Execute receives: the recorded row id (0 for RunDirect), the
// raw arguments and the binding. Retry is set when Apply runs a row that
// had failed before: a failed External write may still have landed (a
// timeout after the request was sent), so such a tool checks for its own
// earlier write before sending it again.
type Call struct {
	ActionID int64
	Args     json.RawMessage
	Binding  Binding
	Retry    bool
	// hidden lists the sources whose raw text this call may not read, set by
	// CallRead; ask it through Hides.
	hidden []string
	// recipeSources is the registry's (SetRecipeSources).
	recipeSources func(automationID int64) []string
}

// Tool is one registry entry.
type Tool struct {
	Name        string
	Description string
	InputSchema *jsonschema.Schema
	Access      Access
	// External marks writes that leave this machine (Jira). Such a tool can
	// never be granted execute trust (AGENT-03).
	External bool
	// CompanyData marks a read tool that returns synced source content —
	// messages, email, calendar, Jira, Linear, Confluence/knowledge,
	// transcripts and recaps, digests, tracks, people cards, memory, ideas,
	// briefings, day plans, inbox, task context, experts. CallRead gates such
	// a call by the session's read budget and writes one audit line for it
	// (READ-01..02). The owner's own board, asks and skills stay unmarked.
	CompanyData bool
	// RawText says what the tool does with the raw text of a source the owner
	// keeps on this Mac, and RawSources which of those sources it can return
	// (config.LocalOnlySlack and the others; set with RawRefuse and
	// RawFilter). Every CompanyData tool sets it (READ-01); an unmarked read
	// sets it when its answer can carry such text all the same.
	RawText    RawMark
	RawSources []string
	// rawSourcesIn narrows RawSources to what a call with args can return, for
	// a tool whose arguments prove it; RawSourcesOf asks it.
	rawSourcesIn func(args json.RawMessage) []string
	// RawHint follows the refusal of a RawRefuse tool: where the summary is.
	RawHint string
	// AlwaysAsk marks a local write too broad to ever run without the
	// owner's per-call Approve (dismiss_tracks: hundreds of rows at once).
	// Like External it can never be granted execute trust and is never
	// applied inline by a direct-apply session.
	AlwaysAsk bool
	// NoRetry marks a tool whose failed row is never run again: the
	// proposal's args were computed against state that has since moved
	// (propose_inbox_route's pinned revision, FOLDER-02), so a fresh
	// proposal is the only way forward. The owner's Retry (inboxfeed
	// RetryAction) refuses such a row and no card offers it; the tool's own
	// Execute refuses Call.Retry, which covers `actions apply`.
	NoRetry bool
	// NeedsWriterLease marks a tool whose Execute inserts a row into a table
	// the always-on hub journals under a bare id (create_track → tracks,
	// create_idea → ideas, remind_me → reminders): only the writer lease's
	// holder may pick such an id, or the two hosts' rows collide. The owner's
	// approve or retry of such a row on a host without the lease is refused
	// not_holder with nothing written, even for a row that is never
	// journalled itself (owner ask #2739). TestAOHInsertToolsNeedTheWriterLease
	// (internal/aoh/journal) checks the flag against the rows the tools
	// insert; TestActionsWriterLeaseToolsAreClassified (cmd) makes every
	// write tool say whether it is one.
	NeedsWriterLease bool
	// Surfaces lists the chat surfaces that may see the tool; empty = every
	// surface.
	Surfaces []string
	// AcceptsWorkbenchArg marks a workbench tool a chat may call: its schema
	// carries an optional workbench_id. The registry resolves the call's
	// workbench from the binding and that argument (workbenchArgOf), strips
	// the argument before the tool's own Validate, Scope and Execute see the
	// args, and pins the resolved id into a chat row's stored args, so a
	// later Apply re-checks the same workbench.
	AcceptsWorkbenchArg bool
	// chatDescription, when set, is Description as a chat surface lists it
	// (ListFor): a workbench tool's text speaks to a terminal session, where
	// a write applies at once; in a chat it is a proposal.
	chatDescription string
	// chatSchema, when set, is InputSchema as a chat surface lists it: the
	// same parameters, worded for a chat (chatSchemaOf). Calls are still
	// validated against InputSchema.
	chatSchema *jsonschema.Schema
	// needsWorkbench marks a workbench tool (WorkbenchTools, NeedsWorkbench): it works only
	// in a workbench, so a binding with none is offered it only when it takes
	// workbench_id (ListFor).
	needsWorkbench bool
	// seesChatWorkbench marks a read that a chat bound to workbench W runs
	// as W's own session would (get_target, list_targets, search_knowledge,
	// get_knowledge_document — owner decision, ask #2118): only W's targets
	// and folder files, never another workbench's. Every other non-workbench
	// tool runs in a chat with no workbench (workbenchArgOf).
	seesChatWorkbench bool
	// Validate runs semantic checks beyond the schema; return *ValidationError
	// for a message the model should see verbatim.
	Validate func(ctx context.Context, d *db.DB, args json.RawMessage) error
	// Execute performs the write. Only Apply (and RunDirect) call it.
	Execute func(ctx context.Context, d *db.DB, call Call) (any, error)
	// Normalize runs once, in Propose, after Validate succeeds and before the
	// args are persisted to agent_actions.args_json: whatever it returns is
	// exactly what Execute sees when Apply runs later, possibly hours after
	// approval. A tool whose Validate resolves something ambiguous (which
	// site a key lives on, which person a name means) uses Normalize to pin
	// that resolution into the stored args, so Execute never re-derives it
	// from free text against data that may have since changed — the owner's
	// approval is of the resolved action, not of a string that gets
	// re-interpreted at apply time. Optional; nil leaves args unchanged.
	Normalize func(ctx context.Context, d *db.DB, args json.RawMessage) (json.RawMessage, error)
	// NormalizeBound is Normalize for what depends on the binding (the
	// stored value a chat's setup edit starts from, read in the bound
	// workbench): it runs once in Propose, after Scope, and its args are the
	// ones stored and executed. Optional.
	NormalizeBound func(ctx context.Context, d *db.DB, args json.RawMessage, b Binding) (json.RawMessage, error)
	// AskFirst is asked in Propose after the args are normalized: true, or
	// an error, records the row pending (a Confirm card) whatever the trust
	// says, so a write toward less control waits for the owner's tap.
	// Optional.
	AskFirst func(ctx context.Context, d *db.DB, args json.RawMessage, b Binding) (bool, error)
	// ApplyLock, when set, is taken by Apply before it claims the row
	// executing and let go once the outcome is recorded: whoever settles
	// the tool's executing rows under the same lock never meets one whose
	// apply is alive. An error claims nothing (the row stays approved).
	// Optional.
	ApplyLock func(ctx context.Context, d *db.DB, row *db.AgentAction) (unlock func(), err error)

	// ValidateBinding runs the argument checks that depend on where the call
	// comes from (create_target's parent_id, accepted on the inbox surface
	// only), in Propose before Validate, so a refusal by surface comes before
	// any database lookup the args would cause; a *ValidationError writes no
	// row. Validate sees no binding, so this is the one place such a rule
	// lives. Optional.
	ValidateBinding func(b Binding, raw json.RawMessage) error

	// Scope runs the checks that need the binding — "does this row belong to
	// the bound workbench" — after Validate in Propose, and again in Apply
	// before Execute, against the binding rebuilt from the stored row. A
	// *ValidationError from Propose writes no row. Optional.
	Scope func(ctx context.Context, d *db.DB, args json.RawMessage, b Binding) error

	// ProposeUnderDirectApply lets an External tool that names the binding's
	// surface run in a direct-apply session — as a PENDING proposal the owner
	// approves in the Desktop, never inline (send_slack_message from a project
	// terminal, DEV-06). Without it an External tool is refused there.
	ProposeUnderDirectApply bool
	// Revise merges an owner edit (patch, a JSON object) into a pending row's
	// stored args and returns the new args; it decides what is editable and
	// re-validates it. Optional: a tool without it takes no edits.
	Revise func(ctx context.Context, d *db.DB, stored, patch json.RawMessage) (json.RawMessage, error)
	// Ready is what must hold before a row may be approved — e.g. the owner
	// picked one of several pinned candidates. Optional.
	Ready func(args json.RawMessage) error
	// Settle, on an External tool that can look its own effect up, tells
	// whether a stranded call (an automation run stopped with the row
	// executing: AOH Task 20) made its effect: landed with the result, or
	// not found (yet: the stopped holder may still make it, so that is
	// settled outcome_unknown too). An error means it cannot tell. nil: a
	// keyless tool, whose stranded call is settled outcome_unknown.
	Settle func(ctx context.Context, d *db.DB, call Call) (result any, landed bool, err error)
	// AppliedBySession marks a row only the live chat session that proposed
	// it may run (claude_ai_connector_call, #737): the call itself is the
	// CLI's pending permission request, so nothing else can perform it. Such
	// a tool is never listed (no MCP surface or loop offers it), Propose
	// refuses it (ProposeSessionCall records it), Apply refuses it before its
	// claim and Execute is never called; the session drives the row through
	// ClaimSessionCall / FinishSessionCall / CancelSessionCall /
	// ExpireSessionCall (each bound to the row's session token), and
	// ExpireSessionCalls fails what a dead session left behind.
	AppliedBySession bool
	// OwnerCard marks a card Watchtower files itself for the owner
	// (browser_grant, browser_signin): never listed and refused by Propose,
	// so no model files one; the owner's approve and reject run as usual.
	OwnerCard bool
	// WaitsForOwner marks a tool whose call blocks until the owner answers
	// (browser_request): mcp.Server.ServeStdio ends such a call as soon as its
	// client leaves, while every other registry call runs to its end.
	WaitsForOwner bool

	// resolved is InputSchema prepared for validation. Unexported: a tool
	// author declares the schema, the registry prepares it once in Register
	// (RunDirect prepares it for a tool built outside the registry).
	resolved *jsonschema.Resolved
}

// resolveSchema prepares InputSchema for validation. Idempotent, and a no-op
// for a tool without a schema (only write tools are required to have one).
func (t *Tool) resolveSchema() error {
	if t.InputSchema == nil || t.resolved != nil {
		return nil
	}
	res, err := t.InputSchema.Resolve(&jsonschema.ResolveOptions{})
	if err != nil {
		return err
	}
	t.resolved = res
	return nil
}

// validateSchema checks args against the tool's declared InputSchema — the
// first gate a call passes, ahead of the tool's own semantic Validate
// (spec §4). Model-facing: the schema's message goes back verbatim, so the
// model learns which argument it got wrong.
func (t *Tool) validateSchema(args json.RawMessage) error {
	if t.resolved == nil {
		return nil
	}
	var v any
	if err := json.Unmarshal(args, &v); err != nil {
		return &ValidationError{Msg: "arguments are not valid JSON"}
	}
	if err := t.resolved.Validate(v); err != nil {
		return &ValidationError{Msg: err.Error()}
	}
	return nil
}

// Receipt is what the model gets back from a write-tool call.
type Receipt struct {
	ActionID int64  `json:"action_id"`
	Status   string `json:"status"`
	Tool     string `json:"tool"`
	Message  string `json:"message"`
	Result   any    `json:"result,omitempty"`
	Error    string `json:"error,omitempty"`
	// Auto is true only when an automation auto grant decided execute (an
	// execute from a tool_trust row leaves it false), so the run logs the
	// write as an auto=1 step.
	Auto bool `json:"auto,omitempty"`
}

// ValidationError carries a model-facing message; no row is written for it.
// Err, when set, is the sentinel behind it (e.g. db.ErrNotInWorkbench), so a
// caller can still match the cause with errors.Is.
type ValidationError struct {
	Msg string
	Err error
}

func (e *ValidationError) Error() string { return e.Msg }

func (e *ValidationError) Unwrap() error { return e.Err }

var (
	ErrUnknownTool     = errors.New("unknown tool")
	ErrNotWritable     = errors.New("tool is not a write tool")
	ErrNotReadable     = errors.New("tool is not a read tool")
	ErrExternalExecute = errors.New("an external tool can never be trusted to execute without approval")
	ErrAlwaysAsk       = errors.New("this tool always needs the owner's approval and can never be trusted to execute")
	// ErrSurfaceNotOffered: a trust setting names a surface the tool is not on.
	ErrSurfaceNotOffered = errors.New("tool is not offered on that surface")
	ErrBadTransition     = errors.New("action is not in an applicable state")
	// ErrArgsChanged is an approve of args the approver was not shown: the
	// row's args are not the ones seen (ApproveSeen's SHA-256 pin), or another
	// edit landed after this approve read them. Always returned wrapped
	// together with ErrBadTransition, so older callers still see that.
	ErrArgsChanged = errors.New("the proposal changed since it was shown")
	ErrNotFound    = errors.New("action not found")
	// ErrAutomationRunGone: an automation run's write whose run no longer
	// exists — refused (fail closed, automationWorkbench), since the run may
	// have been a workbench one whose workbench is gone.
	ErrAutomationRunGone = errors.New("the automation run no longer exists")
	// ErrSessionApplied: an AppliedBySession row reached a path that would run
	// it outside its chat session (Apply, `actions apply`). Wrapped after the
	// tool name: "claude_ai_connector_call runs only in …".
	ErrSessionApplied = errors.New("runs only in the chat session that proposed it")
	// ErrPermanentFailure marks an Execute error no Retry can fix (a Slack
	// send pinned to a workspace that is disabled or removed): Apply lands
	// such a row as a settled failure (failed and dismissed), so it never
	// waits on the owner. Wrap the cause with Permanent.
	ErrPermanentFailure = errors.New("a failure no retry can fix")
)

// permanentError is Permanent's wrapper: its text is the cause's own.
type permanentError struct{ err error }

func (e permanentError) Error() string        { return e.err.Error() }
func (e permanentError) Unwrap() error        { return e.err }
func (e permanentError) Is(target error) bool { return target == ErrPermanentFailure }

// Permanent marks err as a failure no Retry can fix (ErrPermanentFailure),
// keeping its text; nil stays nil.
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return permanentError{err: err}
}

// Registry holds the tools and the DB the proposal rows live in.
type Registry struct {
	db    *db.DB
	tools map[string]*Tool
	order []string
	// reads is the per-session company-data read budget (READ-01).
	reads *readBudget
	// beforeClaim, nil outside tests, runs in apply between its read of the
	// row and its claim: the seam a test lands another Apply in.
	beforeClaim func(id int64)
	// fence, set on a copy by Fenced, is asked inside the transaction of
	// every decision write (propose's insert, approve, reject, dismiss and
	// Apply's claim), never Apply's end; nil on New's registry.
	fence func() error
	// hiddenSources lists the sources kept on this Mac (SetHiddenSources);
	// nil hides nothing.
	hiddenSources func() []string
	// recipeSources lists the sources a recipe may read (SetRecipeSources).
	recipeSources func(automationID int64) []string
	// unreadMarks holds the chats whose brainstorm mark could not be read at
	// their last call, so a repeated failure is logged once; a Fenced copy
	// shares it.
	unreadMarks *sync.Map
}

// Fenced returns a copy of the registry whose decision writes ask fence
// inside their transaction, under the write lock, and write nothing when it
// errs (db.WithWriteFence): the always-on hub's writer-lease re-check of an
// Inbox decision made outside the tower call's Ctx.Write. Propose's insert,
// Approve*, Reject*, Dismiss and Apply's claim are fenced. Apply's end is
// not: a row this host claimed under the lease records what its Execute did
// even when the lease moved meanwhile — nothing but an automation run's
// stranded auto row is ever settled by the holder, so a refused end would
// leave an owner-approved row executing for good. Only Binding.Fence (an
// automation run's) fences the end. The tool's own Execute is not fenced. A
// nil fence returns r itself.
func (r *Registry) Fenced(fence func() error) *Registry {
	if fence == nil {
		return r
	}
	c := *r
	c.fence = fence
	return &c
}

// wdb is the handle of the registry's decision writes: fenced on a Fenced
// copy, the plain handle otherwise.
func (r *Registry) wdb() *db.DB { return r.db.WithWriteFence(r.fence) }

// New creates a registry backed by d.
func New(d *db.DB) *Registry {
	return &Registry{db: d, tools: map[string]*Tool{}, reads: newReadBudget(), unreadMarks: &sync.Map{}}
}

// Register adds a tool; names are unique and write tools need a schema.
func (r *Registry) Register(t *Tool) error {
	if t == nil || strings.TrimSpace(t.Name) == "" {
		return errors.New("register: tool has no name")
	}
	if _, dup := r.tools[t.Name]; dup {
		return fmt.Errorf("register: duplicate tool %q", t.Name)
	}
	if t.Access != AccessRead && t.Access != AccessWrite {
		return fmt.Errorf("register: tool %q has invalid access %q", t.Name, t.Access)
	}
	if t.Access == AccessWrite && (t.InputSchema == nil || t.Validate == nil || t.Execute == nil) {
		return fmt.Errorf("register: write tool %q needs InputSchema, Validate and Execute", t.Name)
	}
	// A read tool is mounted over MCP with the raw AddTool path, which panics on
	// a nil schema (go-sdk mcp/server.go:242-248); a parameterless read tool
	// therefore carries an explicit empty-object schema. Execute is what a read
	// runs (CallRead never calls the write-only Validate). Required here so a bad
	// tool is caught at construction, not by a runtime panic on the MCP path.
	if t.Access == AccessRead && (t.InputSchema == nil || t.Execute == nil) {
		return fmt.Errorf("register: read tool %q needs InputSchema and Execute", t.Name)
	}
	if err := t.resolveSchema(); err != nil {
		return fmt.Errorf("register: tool %q has an unusable InputSchema: %w", t.Name, err)
	}
	r.tools[t.Name] = t
	r.order = append(r.order, t.Name)
	return nil
}

// Get returns the named tool, or false when it is not registered. A renamed
// workbench tool resolves under its pre-rename name too (CanonicalToolName),
// so an agent_actions row recorded before the rename still finds it.
func (r *Registry) Get(name string) (*Tool, bool) {
	t, ok := r.tools[name]
	if !ok {
		t, ok = r.tools[CanonicalToolName(name)]
	}
	return t, ok
}

// List returns the tools visible on surface, in registration order. An
// AppliedBySession or OwnerCard tool is never listed: no MCP server or tool
// loop offers it to a model on any surface.
func (r *Registry) List(surface string) []*Tool {
	var out []*Tool
	for _, name := range r.order {
		t := r.tools[name]
		if visibleOn(t, surface) && !t.AppliedBySession && !t.OwnerCard {
			out = append(out, t)
		}
	}
	return out
}

// ListFor is the tools a binding is offered: List(b.Surface), less the
// workbench tools that cannot name a workbench by argument when the binding
// has none — a chat with no workbench is never offered a tool that could only
// answer "works only in a workbench session". A narrow surface with no
// workbench is offered no workbench tool at all (outsideEveryWorkbench). MCP
// tools/list and the runtime-B loop list through it. A binding whose
// workbench cannot be read keeps the workbench tools that take workbench_id —
// a transient read must not take them off a narrow surface for the whole
// session — and loses the ones that cannot name a workbench (session_work,
// session_file, session_replies); each call then fails on that read (live). A
// read the binding's ReadGate refuses is left out. The workbench read's error
// is returned beside the list, which is still the one to serve, for the caller
// to log.
func (r *Registry) ListFor(b Binding) ([]*Tool, error) {
	b, err := b.live()
	if err != nil {
		b.WorkbenchID = 0
	}
	out := r.List(b.Surface)
	if b.ReadGate != nil {
		out = slices.DeleteFunc(out, func(t *Tool) bool { return t.Access == AccessRead && b.ReadGate(t.Name) != nil })
	}
	if b.Surface != WorkbenchSurface && b.WorkbenchID == 0 {
		out = slices.DeleteFunc(out, func(t *Tool) bool {
			return (t.needsWorkbench && !t.AcceptsWorkbenchArg) || (err == nil && outsideEveryWorkbench(t, b))
		})
	}
	if !KnownChatSurface(b.Surface) {
		return out, err
	}
	for i, t := range out {
		if t.chatDescription == "" && t.chatSchema == nil {
			continue
		}
		chat := *t
		if t.chatDescription != "" {
			chat.Description = t.chatDescription
		}
		if t.chatSchema != nil {
			chat.InputSchema = t.chatSchema
		}
		out[i] = &chat
	}
	return out, err
}

// visibleOn reports whether surface may see t; a surface-less tool is visible
// everywhere. On a narrow surface (narrowSurfaces) only the row's names are,
// whatever t.Surfaces says.
func visibleOn(t *Tool, surface string) bool {
	if NarrowSurface(surface) {
		return SurfaceAllows(surface, t.Name)
	}
	return len(t.Surfaces) == 0 || slices.Contains(t.Surfaces, surface)
}

// VisibleOn reports whether surface may see t (visibleOn) — the check Propose makes, for a caller that wants it
// before paying for the call's arguments.
func (t *Tool) VisibleOn(surface string) bool { return visibleOn(t, surface) }

// NeedsWriterLease reports whether action id's tool is a
// Tool.NeedsWriterLease tool. A missing row or an unknown tool is false: the
// decision that follows reports those as it always does.
func (r *Registry) NeedsWriterLease(id int64) (bool, error) {
	row, err := r.db.GetAgentAction(id)
	if err != nil || row == nil {
		return false, err
	}
	t, ok := r.Get(row.Tool)
	return ok && t.NeedsWriterLease, nil
}

// All returns every registered tool in registration order.
func (r *Registry) All() []*Tool {
	out := make([]*Tool, 0, len(r.order))
	for _, name := range r.order {
		out = append(out, r.tools[name])
	}
	return out
}

// Trust returns the tool's trust level on one chat surface ("ask" when never
// set). Trust is per (tool, surface): an execute granted for the reaction
// path never covers the main chat (target 167, owner ask #109).
func (r *Registry) Trust(name, surface string) (Trust, error) {
	t, ok := r.Get(name)
	if !ok {
		return "", ErrUnknownTool
	}
	s, err := r.db.GetToolTrust(t.Name, surface)
	if err != nil {
		return "", err
	}
	return Trust(s), nil
}

// SetTrust changes the trust level on one surface the tool names; execute is
// refused for External and AlwaysAsk tools, and only a write tool on one of
// its TrustSurfaces takes a trust level at all.
func (r *Registry) SetTrust(name, surface string, trust Trust) error {
	t, ok := r.Get(name)
	if !ok {
		return ErrUnknownTool
	}
	if err := CheckTrustable(t); err != nil {
		return err
	}
	if trust != TrustAsk && trust != TrustExecute {
		return fmt.Errorf("invalid trust %q", trust)
	}
	if t.External && trust == TrustExecute {
		return ErrExternalExecute
	}
	if t.AlwaysAsk && trust == TrustExecute {
		return ErrAlwaysAsk
	}
	if err := trustSurfaceErr(t, surface); err != nil {
		return err
	}
	return r.db.SetToolTrust(t.Name, surface, string(trust))
}

// CheckTrustable refuses a tool trust does not apply to: a read tool never
// proposes, so no tool_trust row could ever be read for it.
func CheckTrustable(t *Tool) error {
	if t.Access != AccessWrite {
		return fmt.Errorf("%w: %s is a read tool; trust applies only to write tools", ErrNotWritable, t.Name)
	}
	return nil
}

// trustSurfaceErr refuses a surface that is no trust place for t: one t is
// not on, the workbench (DEV-06), the inbox (the owner's own press), the
// targets surface (its tools are AlwaysAsk) and, for
// one of its own Inbox tools, the inbox Tune chat (a route or a recipe change
// always waits for the owner's Approve, plan P8). The
// automation surface is a trust place like main (spec 2026-10-14-automations-design §6.2 step 4); its auto grants
// are a separate table the registry reads first.
func trustSurfaceErr(t *Tool, surface string) error {
	switch {
	case surface == WorkbenchSurface:
		return fmt.Errorf("%w: workbench tools always apply in their own workbench", ErrSurfaceNotOffered)
	case surface == InboxSurface:
		return fmt.Errorf("%w: inbox tools run only on the owner's press, which is the approval", ErrSurfaceNotOffered)
	case surface == TargetsSurface:
		return fmt.Errorf("%w: personal target proposals always wait for the owner's Approve", ErrSurfaceNotOffered)
	case surface == SurfaceInboxTuning && isInboxTuningOwnTool(t):
		return fmt.Errorf("%w: inbox tuning tools only file an approval card, and the owner's Approve is the approval", ErrSurfaceNotOffered)
	case strings.TrimSpace(surface) == "" || !visibleOn(t, surface):
		return fmt.Errorf("%w: %s is not on the %q surface", ErrSurfaceNotOffered, t.Name, surface)
	}
	return nil
}

// TrustSurfaces is the surfaces of t a trust level is kept for: none for a
// read tool, and for a write tool every surface but the workbench, whose
// write tools apply under DirectApply and never read trust (DEV-06, target
// 167) — a workbench tool's chat surfaces do take one, so the owner can set,
// say, update_target to execute on main (spec 2026-12-03 §1) — the inbox,
// whose press is the owner's approval, the targets surface (`mcp --targets`,
// every proposal approved), and — for one of its own Inbox tools — the inbox Tune chat, whose route and recipe changes
// always wait for the owner's Approve (P8). A tool the Tune chat shares with
// main takes trust there as on main (spec 2026-12-03 §1). The automation
// surface is one (spec §6.2 step 4).
func TrustSurfaces(t *Tool) []string {
	out := make([]string, 0, len(t.Surfaces))
	if t.Access != AccessWrite {
		return out
	}
	for _, s := range t.Surfaces {
		if s == WorkbenchSurface || s == InboxSurface || s == TargetsSurface || (s == SurfaceInboxTuning && isInboxTuningOwnTool(t)) || !visibleOn(t, s) {
			continue
		}
		out = append(out, s)
	}
	return out
}

// isInboxTuningOwnTool reports whether t is one of the inbox Tune chat's own
// Inbox tools (inboxTuningOwnTools).
func isInboxTuningOwnTool(t *Tool) bool { return slices.Contains(inboxTuningOwnTools, t.Name) }

// reasonOf extracts the mandatory "reason" argument every write tool carries.
func reasonOf(args json.RawMessage) string {
	var r struct {
		Reason string `json:"reason"`
	}
	_ = json.Unmarshal(args, &r)
	return strings.TrimSpace(r.Reason)
}

// Propose validates a write-tool call and records it. With trust "ask" the
// row is pending and nothing executes; with "execute" the row is inserted as
// approved and applied inline, so the model sees the result immediately. The
// row records the tool's current name (Tool.Name), the one name
// agent_actions.tool ever gets. A pre-rename workbench tool name still
// resolves here only so rows stored under it keep working; no adapter sends
// one.
//
// An AppliedBySession tool is refused like a tool the surface does not offer
// (a model naming it on a dispatch-by-name path); ProposeSessionCall is its
// only way in.
func (r *Registry) Propose(ctx context.Context, name string, args json.RawMessage, b Binding) (Receipt, error) {
	return r.propose(ctx, name, args, b, false)
}

// ProposeSessionCall records a call of an AppliedBySession tool for the chat
// session's permission gate: always a pending row (the tool is AlwaysAsk),
// through every gate Propose runs, stamped with b.SessionToken — required,
// it is what binds the row to this one session process. Any other tool is
// refused.
func (r *Registry) ProposeSessionCall(ctx context.Context, name string, args json.RawMessage, b Binding) (Receipt, error) {
	if strings.TrimSpace(b.SessionToken) == "" {
		return Receipt{}, errors.New("a session call needs the session token of the process that will run it")
	}
	return r.propose(ctx, name, args, b, true)
}

func (r *Registry) propose(ctx context.Context, name string, args json.RawMessage, b Binding, session bool) (Receipt, error) {
	b, err := b.live()
	if err != nil {
		return Receipt{}, err
	}
	t, ok := r.Get(name)
	if !ok {
		return Receipt{}, ErrUnknownTool
	}
	if t.Access != AccessWrite {
		return Receipt{}, ErrNotWritable
	}
	if session && !t.AppliedBySession {
		return Receipt{}, fmt.Errorf("%s is not a session-applied tool", t.Name)
	}
	if t.OwnerCard || !session && t.AppliedBySession {
		// Worded like any tool the surface does not offer: the model was
		// never shown this one.
		return Receipt{}, &ValidationError{Msg: fmt.Sprintf("%s is not available on the %s surface", t.Name, b.Surface)}
	}
	args, b, err = r.admitProposal(ctx, t, args, b)
	if err != nil {
		return Receipt{}, err
	}
	trust, auto, err := r.resolveTrust(ctx, t, args, b)
	if err != nil {
		return Receipt{}, err
	}
	id, err := r.insertProposal(newProposalRow(t, args, trust, b), b)
	if err != nil {
		return Receipt{}, err
	}
	if trust == TrustExecute {
		rc, err := r.applyTrusted(ctx, id, b)
		// Auto marks an auto write that landed: a grant-decided call whose
		// Execute failed is a failed row, not an auto=1 step.
		rc.Auto = auto && err == nil && rc.Status == "applied"
		return rc, err
	}
	where := "in this chat"
	if b.DirectApply || b.Surface == AutomationSurface {
		// A workbench session and an automation run have no chat card: the
		// proposal waits in the Desktop's Inbox → Actions strip.
		where = "in Watchtower Desktop (Inbox → Actions)"
	}
	return Receipt{
		ActionID: id, Status: "pending", Tool: t.Name,
		Message: fmt.Sprintf("Proposal #%d recorded (%s). The owner must approve it %s before "+
			"anything happens — tell the owner it awaits their approval and do not claim it is done.", id, t.Name, where),
	}, nil
}

// insertProposal records row. An Inbox button's proposal goes through
// db.InsertInboxButtonProposal, whose one write transaction refuses a second
// open proposal for the button and one whose task already exists (AGENT-05);
// a Reply to an Inbox item goes through db.InsertInboxReplyProposal, which
// refuses a second open reply to the same item. Typed refusals come back
// wrapped. Any other row passes b.AdmitTx in the insert's own transaction; the
// two Inbox kinds never carry one (a check-in's context is its goal chat).
func (r *Registry) insertProposal(row db.AgentAction, b Binding) (int64, error) {
	var (
		id  int64
		err error
	)
	switch {
	case row.ContextType == db.InboxButtonContextType:
		id, err = r.db.InsertInboxButtonProposal(row)
	case row.ContextType == db.InboxItemContextType && IsInboxReplyTool(row.Tool):
		id, err = r.db.InsertInboxReplyProposal(row, inboxReplyTools)
	default:
		return r.insertAdmitted(row, b)
	}
	if err != nil {
		return 0, fmt.Errorf("%s: %w", row.Tool, err)
	}
	return id, nil
}

// insertAdmitted inserts row under b.AdmitTx, whose refusal leaves no row and
// comes back in its own words.
func (r *Registry) insertAdmitted(row db.AgentAction, b Binding) (int64, error) {
	if b.AdmitTx == nil {
		return r.wdb().InsertAgentAction(row)
	}
	var refused error
	id, err := r.wdb().InsertAgentAction(row, func(tx *sql.Tx, id int64) error {
		refused = b.AdmitTx(tx, id, row.Tool, json.RawMessage(row.ArgsJSON))
		return refused
	})
	if refused != nil {
		return 0, &ValidationError{Msg: refused.Error()}
	}
	return id, err
}

// UnattendedTurnRuns refuses an Unattended write whose turn no longer runs, or
// whose turn cannot be read: the MCP child of a cancelled check-in may outlive
// it. Another binding passes. A tool with a slow step asks it again before its
// effect; never inside a transaction (TurnRunning may read the database).
func (b Binding) UnattendedTurnRuns() error {
	if !b.Unattended {
		return nil
	}
	if b.TurnRunning == nil {
		return &ValidationError{Msg: "this check-in has ended: its turn cannot be read"}
	}
	if err := b.TurnRunning(); err != nil {
		return &ValidationError{Msg: "this check-in has ended: " + err.Error()}
	}
	return nil
}

// Approve moves a pending row to approved, first merging the owner's edit
// (patch, optional) through the tool's Revise and checking the tool's Ready.
// With a patch, the new args and the approval land in ONE conditional update
// (still pending, args unchanged since read), so an edit can neither
// overwrite another decision nor approve args the owner did not see. It only
// decides — Apply runs the row afterwards, exactly as before. False (no
// error) means the row was not pending; a Revise/Ready refusal is a
// *ValidationError and leaves the row pending.
func (r *Registry) Approve(ctx context.Context, id int64, patch json.RawMessage) (bool, error) {
	return r.ApproveSeen(ctx, id, patch, "")
}

// ApproveSeen is Approve bound to what the approver was shown (AGENT-07):
// seenArgsSHA256, when given, must equal ArgsSHA256 of the row's stored args,
// else the approve is refused with ErrBadTransition and the row stays
// pending. With or without it, the approval lands only while the row still
// holds the args this call read — a no-patch approve never approves args
// rewritten in between.
func (r *Registry) ApproveSeen(ctx context.Context, id int64, patch json.RawMessage, seenArgsSHA256 string) (bool, error) {
	return r.approveSeen(ctx, id, patch, seenArgsSHA256, func(row *db.AgentAction, args json.RawMessage) (bool, error) {
		return r.wdb().ApproveAgentActionWithArgs(row.ID, row.ArgsJSON, string(args))
	})
}

// approveSeen is ApproveSeen with the final write (land) given: every
// check runs first, so a refused approve writes nothing.
func (r *Registry) approveSeen(ctx context.Context, id int64, patch json.RawMessage, seenArgsSHA256 string,
	land func(*db.AgentAction, json.RawMessage) (bool, error)) (bool, error) {
	row, err := r.db.GetAgentAction(id)
	if err != nil {
		return false, err
	}
	if row == nil {
		return false, ErrNotFound
	}
	if row.Status != "pending" {
		return false, nil
	}
	if _, err := r.automationWorkbench(bindingOf(r.db, row)); err != nil {
		return false, err
	}
	if seenArgsSHA256 != "" && !strings.EqualFold(seenArgsSHA256, ArgsSHA256(row.ArgsJSON)) {
		return false, fmt.Errorf("%w: %w: #%d changed since it was shown; reload it and approve again",
			ErrBadTransition, ErrArgsChanged, id)
	}
	t, known := r.Get(row.Tool)
	hasPatch := len(bytes.TrimSpace(patch)) > 0
	args, err := r.revisedArgs(ctx, row, t, known, hasPatch, patch)
	if err != nil {
		return false, err
	}
	if known && t.Ready != nil {
		if err := t.Ready(args); err != nil {
			return false, err
		}
	}
	ok, err := land(row, args)
	return r.approveWithArgs(row, ok, err)
}

// revisedArgs is a pending row's args after the owner's patch (unchanged
// without one); only a tool with Revise takes edits.
func (r *Registry) revisedArgs(ctx context.Context, row *db.AgentAction, t *Tool, known, hasPatch bool, patch json.RawMessage) (json.RawMessage, error) {
	args := json.RawMessage(row.ArgsJSON)
	if !hasPatch {
		return args, nil
	}
	if !known || t.Revise == nil {
		return nil, &ValidationError{Msg: row.Tool + " takes no edits"}
	}
	args, err := t.Revise(ctx, r.db, args, patch)
	if err != nil {
		return nil, err
	}
	if !json.Valid(args) {
		return nil, fmt.Errorf("revise: tool %q returned invalid JSON", row.Tool)
	}
	return args, nil
}

// Reject is the owner's decline (the Desktop's and the phone's Reject,
// `watchtower actions reject` on the owner's Confirm): pending → rejected,
// and failed → rejected for a row that waits on a Retry (board #1237: the
// owner's way to close a failure they will not retry; its error is kept) —
// in one guarded update. A failed row of a NoRetry or session-applied tool
// is not Reject's (Dismiss, or its session, settles it), nor a dismissed
// one. Closing a failed row is an owner gesture (AGENT-07): a caller that
// is not the owner's own press uses RejectPending. False (no error) means
// the row was in no such state — another decision, or the chat's gate, got
// there first.
func (r *Registry) Reject(id int64) (bool, error) {
	from := []string{"pending"}
	row, err := r.db.GetAgentAction(id)
	if err != nil {
		return false, fmt.Errorf("reading action #%d: %w", id, err)
	}
	if row != nil && row.Status == "failed" && r.failureAwaitsRetry(row.Tool) {
		from = append(from, "failed")
	}
	return r.wdb().RejectAgentAction(id, from)
}

// RejectPending is Reject of a pending row only: the decline that stays
// open under an AI agent's markers (AGENT-07). False (no error) means the
// row was not pending.
func (r *Registry) RejectPending(id int64) (bool, error) {
	return r.wdb().RejectAgentAction(id, []string{"pending"})
}

// failureAwaitsRetry is whether a failed row of tool waits on the owner's
// Retry: a registered tool's, not a NoRetry tool's, not a session-applied
// call's. An unregistered tool fails closed, like dismissFailed.
func (r *Registry) failureAwaitsRetry(tool string) bool {
	t, ok := r.Get(tool)
	return ok && !t.NoRetry && !t.AppliedBySession
}

// approveWithArgs lands the (possibly edited) args and the approval in one
// conditional update; a lost race on a still-pending row means another edit
// landed after this one read the row — refused rather than approving what the
// owner did not see. Without a patch args are the row's own, so the update
// only pins them.
func (r *Registry) approveWithArgs(row *db.AgentAction, ok bool, err error) (bool, error) {
	if err != nil || ok {
		return ok, err
	}
	cur, err := r.db.GetAgentAction(row.ID)
	if err != nil {
		return false, fmt.Errorf("re-reading action #%d after a lost approve: %w", row.ID, err)
	}
	if cur != nil && cur.Status == "pending" {
		return false, fmt.Errorf("%w: %w: #%d was edited elsewhere; reload it and approve again",
			ErrBadTransition, ErrArgsChanged, row.ID)
	}
	return false, nil
}

// admitProposal runs every gate a write call passes before a row is written:
// an automation run's workbench resolved, the bound workbench is alive, the
// surface gate, the direct-apply gate, the args checks, the mandatory reason,
// then the tool's Scope. Any failure writes nothing. It returns the args to
// persist and the binding the call runs under.
func (r *Registry) admitProposal(ctx context.Context, t *Tool, args json.RawMessage, b Binding) (json.RawMessage, Binding, error) {
	b, err := r.automationWorkbench(b)
	if err != nil {
		return nil, b, err
	}
	if err := r.WorkbenchAlive(ctx, b); err != nil {
		return nil, b, err
	}
	if err := automationBindingGate(b); err != nil {
		return nil, b, err
	}
	if b.ContextType == db.InboxButtonContextType && b.Surface != InboxSurface {
		return nil, b, &ValidationError{Msg: "an Inbox button's context is valid only on the inbox surface"}
	}
	if !visibleOn(t, b.Surface) {
		// Get is surface-blind: a caller that dispatches by name (a reaction
		// mapping, a model naming a tool it was never offered) must not reach a
		// tool its surface does not list.
		return nil, b, &ValidationError{Msg: fmt.Sprintf("%s is not available on the %s surface", t.Name, b.Surface)}
	}
	if err := directApplyGate(t, b); err != nil {
		return nil, b, err
	}
	// Before anything decodes or rewrites the arguments.
	if err := refuseRepeatedKeys(args); err != nil {
		return nil, b, err
	}
	args, b, err = workbenchArgOf(ctx, r.db, t, args, b)
	if err != nil {
		return nil, b, err
	}
	if err := b.UnattendedTurnRuns(); err != nil {
		return nil, b, err
	}
	if b.TurnGate != nil {
		if err := b.TurnGate(t.Name, args); err != nil {
			return nil, b, &ValidationError{Msg: err.Error()}
		}
	} else if b.Surface == SurfaceWatchman {
		// The goal chat writes only inside an owner's turn whose origin was
		// read, its three watchman_* tools included (ask #2543; cmd's
		// checkedChatBinding sets its gate).
		return nil, b, &ValidationError{Msg: "this turn's origin is unknown, so it only reads"}
	}
	if t.ValidateBinding != nil {
		if err := t.ValidateBinding(b, args); err != nil {
			return nil, b, err
		}
	}
	args, err = r.prepareProposalArgs(ctx, t, args)
	if err != nil {
		return nil, b, err
	}
	if reasonOf(args) == "" {
		return nil, b, &ValidationError{Msg: `"reason" is required: say why you propose this`}
	}
	if err := t.scope(ctx, r.db, args, b); err != nil {
		return nil, b, err
	}
	if t.NormalizeBound != nil {
		bound, err := t.NormalizeBound(ctx, r.db, args, b)
		if err != nil {
			return nil, b, err
		}
		if !json.Valid(bound) {
			return nil, b, fmt.Errorf("normalize: tool %q returned invalid JSON", t.Name)
		}
		args = bound
	}
	if t.AcceptsWorkbenchArg && KnownChatSurface(b.Surface) {
		// A chat row keeps the chat's context, not the workbench's
		// (newProposalRow): the resolved workbench rides in its args.
		if args, err = pinWorkbenchArg(args, b.WorkbenchID); err != nil {
			return nil, b, err
		}
	}
	return args, b, nil
}

// automationBindingGate keeps an automation run's context on the automation
// surface: a run id or an 'automation_run' context on any other surface (a
// chat started with `--context-type automation_run`, a caller copying a run's
// binding) is refused before a row is written, so such a row can never be
// mistaken for a run's proposal or rebuild a run id at Apply.
func automationBindingGate(b Binding) error {
	if b.Surface == AutomationSurface {
		return nil
	}
	if b.AutomationRunID != 0 || b.ContextType == AutomationContextType {
		return &ValidationError{Msg: "an automation run's context is valid only on the automation surface"}
	}
	return nil
}

// automationWorkbench returns b with the workbench of its automation run
// (spec §13): a run's agent_actions row carries the run, not the workbench
// (newProposalRow), so Propose, Approve and every Apply — inline or a later
// `actions apply` — resolve it from run → automations.project_id, and
// WorkbenchAlive and the tool's Scope then check it the way they check a
// workbench session's row. A run that no longer exists fails closed
// (ErrAutomationRunGone): deleting a workbench cascades its automations and
// runs, so a missing run may have been a workbench one. A binding naming
// another workbench than its run's is refused. A run context whose id does not
// parse fails closed the same way. Bindings off the automation surface or
// without a run pass untouched.
func (r *Registry) automationWorkbench(b Binding) (Binding, error) {
	if b.Surface != AutomationSurface {
		return b, nil
	}
	if b.AutomationRunID == 0 {
		if b.ContextType == AutomationContextType {
			// bindingOf leaves the run id 0 for a context id that does not
			// parse: no run to resolve a workbench from, so fail closed.
			return b, fmt.Errorf("automation run %q: %w", b.ContextID, ErrAutomationRunGone)
		}
		return b, nil
	}
	run, err := r.db.GetAutomationRun(b.AutomationRunID)
	if errors.Is(err, db.ErrAutomationRunNotFound) {
		return b, fmt.Errorf("automation run %d: %w", b.AutomationRunID, ErrAutomationRunGone)
	}
	if err != nil {
		return b, fmt.Errorf("reading automation run %d: %w", b.AutomationRunID, err)
	}
	a, err := r.db.GetAutomation(run.AutomationID)
	if err != nil {
		return b, fmt.Errorf("reading the automation of run %d: %w", b.AutomationRunID, err)
	}
	if b.WorkbenchID != 0 && b.WorkbenchID != a.ProjectID {
		return b, &ValidationError{Msg: fmt.Sprintf("automation run %d does not belong to workbench %d", b.AutomationRunID, b.WorkbenchID)}
	}
	b.WorkbenchID = a.ProjectID
	return b, nil
}

// directApplyGate is what keeps DirectApply narrow: it never runs an External
// tool (AGENT-03, DEV-06), and it runs only a tool that names the binding's
// surface explicitly — a surface-less tool is visible everywhere, so it must
// not inherit direct apply by accident.
func directApplyGate(t *Tool, b Binding) error {
	if !b.DirectApply {
		return nil
	}
	if b.Surface == AutomationSurface || b.AutomationRunID != 0 {
		// A workbench automation never inherits DEV-06's direct apply: its
		// writes are proposals, auto-applied only through a grant (spec §6.1).
		return &ValidationError{Msg: "automations never apply directly; " + t.Name + " is recorded as a proposal only"}
	}
	if t.External && !t.ProposeUnderDirectApply {
		return &ValidationError{Msg: t.Name + " leaves this machine and never runs in a direct-apply session"}
	}
	if t.AlwaysAsk {
		return &ValidationError{Msg: t.Name + " always needs the owner's approval and never runs in a direct-apply session"}
	}
	if !slices.Contains(t.Surfaces, b.Surface) {
		return &ValidationError{Msg: fmt.Sprintf("%s is not available on the %s surface", t.Name, b.Surface)}
	}
	return nil
}

// resolveTrust decides how this one call runs. External is always ask —
// including a ProposeUnderDirectApply tool in a direct-apply session, which is
// therefore recorded pending and waits for the owner's Approve, and so is a
// call the tool's AskFirst answers true for (or fails on), whatever follows:
// SetTrust refuses `execute` for an external tool, but db.SetToolTrust does
// not, and a trust row keyed by tool NAME outlives a tool later being marked
// External — the read side decides too (AGENT-03). DirectApply is execute for
// this call only; the stored trust row is not consulted or changed. An
// AlwaysAsk tool is ask on the same grounds as External, and so is every
// call of an AskOnly binding, every call the binding's CardOnly names (a
// Watchman check-in's goal and instruction writes) and every call of a chat
// whose brainstorm is open or whose mark cannot be read (read at each call, so
// the stored trust works again once the brainstorm ended). Otherwise the row
// for the binding's own surface decides: an execute set for another surface
// does not apply here. The automation surface has its own order
// (resolveAutomationTrust); auto reports that an automation grant decided.
func (r *Registry) resolveTrust(ctx context.Context, t *Tool, args json.RawMessage, b Binding) (trust Trust, auto bool, err error) {
	if t.AskFirst != nil {
		// An error asks too: a write that cannot tell whether it loosens
		// waits for the owner rather than running.
		if ask, err := t.AskFirst(ctx, r.db, args, b); ask || err != nil {
			return TrustAsk, false, nil //nolint:nilerr // an error is an answer here: the owner's Approve
		}
	}
	if r.brainstormOpen(ctx, b.ConversationID) {
		return TrustAsk, false, nil
	}
	if b.AskOnly || (b.CardOnly != nil && b.CardOnly(t.Name)) {
		return TrustAsk, false, nil
	}
	if b.Surface == AutomationSurface {
		return r.resolveAutomationTrust(t, args, b)
	}
	// The inbox, and the inbox Tune chat for its own Inbox tools, are no
	// trust places (trustSurfaceErr): a stray tool_trust row there is never
	// read, so those proposals always wait for Approve.
	if t.External || t.AlwaysAsk || b.Surface == InboxSurface || b.Surface == TargetsSurface ||
		(b.Surface == SurfaceInboxTuning && isInboxTuningOwnTool(t)) {
		return TrustAsk, false, nil
	}
	if b.DirectApply {
		return TrustExecute, false, nil
	}
	trust, err = r.Trust(t.Name, b.Surface)
	return trust, false, err
}

// brainstormOpen reports whether a chat's brainstorm is open; a mark that
// cannot be read counts as open and is logged, once until it reads again.
func (r *Registry) brainstormOpen(ctx context.Context, conversationID int64) bool {
	open, err := r.db.ChatBrainstormOpen(ctx, conversationID)
	if err != nil {
		if _, logged := r.unreadMarks.LoadOrStore(conversationID, true); !logged {
			log.Printf("tools: %v; its changes wait for Approve", err)
		}
		return true
	}
	r.unreadMarks.Delete(conversationID)
	return open
}

// resolveAutomationTrust is the trust order on the automation surface (spec
// 2026-10-14-automations-design §6.2, the AGENT-03 amendment of §14.2), first
// match wins: an AlwaysAsk tool is ask; a call made inside agent() is ask;
// an active auto grant of the run's automation is execute, External
// included; an External tool is otherwise ask; else the tool_trust row of the
// automation surface (ask when absent). An execute whose tool's Ready rejects
// the normalized args (several pinned candidates to pick from) is recorded as
// a pending ask instead, for the owner to resolve: never applied-then-failed.
func (r *Registry) resolveAutomationTrust(t *Tool, args json.RawMessage, b Binding) (Trust, bool, error) {
	if t.AlwaysAsk || b.AutomationAgent {
		return TrustAsk, false, nil
	}
	trust, auto, err := r.automationGrantOrTrust(t, b)
	if err != nil || trust != TrustExecute {
		return trust, false, err
	}
	if !t.readyFor(args) {
		return TrustAsk, false, nil
	}
	return trust, auto, nil
}

// readyFor reports whether args pass the tool's Ready (true without one). A
// refusal is no error of the call — the owner resolves it on the pending row.
func (t *Tool) readyFor(args json.RawMessage) bool {
	return t.Ready == nil || t.Ready(args) == nil
}

// automationGrantOrTrust is steps 2–4 of resolveAutomationTrust. A grant
// applies only while its hash equals both the automation's approval_hash and
// the run's recipe_hash (db.ActiveAutomationToolGrant), and only for the
// automation the bound run belongs to.
func (r *Registry) automationGrantOrTrust(t *Tool, b Binding) (Trust, bool, error) {
	if b.AutomationRunID != 0 {
		granted, err := r.db.ActiveAutomationToolGrant(b.AutomationRunID, t.Name)
		if err != nil {
			return "", false, fmt.Errorf("reading the auto grant of %s for automation run %d: %w", t.Name, b.AutomationRunID, err)
		}
		if granted {
			return TrustExecute, true, nil
		}
	}
	if t.External {
		return TrustAsk, false, nil
	}
	trust, err := r.Trust(t.Name, AutomationSurface)
	return trust, false, err
}

// newProposalRow is the agent_actions row a proposal records. A workbench-bound
// call off the chat surfaces (a workbench session's) stores its workbench in
// context_type/context_id, so Apply — possibly a later `actions apply` —
// rebuilds the same binding (bindingOf). A chat bound to a workbench keeps
// its own context (its cards and get_action find the row by it); its
// workbench tool rows carry the workbench in their args (admitProposal). An
// automation run's call stores its run instead, even in a workbench
// automation: the row must reach the Inbox strip with its run label (spec
// §6.3), so the workbench context is not written for it.
//
// Apply rebuilds the workbench of such a row from its run
// (automationWorkbench), so WorkbenchAlive and the tool's Scope re-check it
// at apply time as they do for a workbench row, and the Apply fails once the
// workbench (and with it the run) is gone.
func newProposalRow(t *Tool, args json.RawMessage, trust Trust, b Binding) db.AgentAction {
	ctxType, ctxID := b.ContextType, b.ContextID
	switch {
	case b.AutomationRunID != 0:
		ctxType, ctxID = AutomationContextType, strconv.FormatInt(b.AutomationRunID, 10)
	case b.WorkbenchID != 0 && !KnownChatSurface(b.Surface):
		ctxType, ctxID = WorkbenchContextType, strconv.FormatInt(b.WorkbenchID, 10)
	}
	row := db.AgentAction{
		Tool: t.Name, External: t.External, ArgsJSON: string(args), Reason: reasonOf(args),
		Surface: b.Surface, ConversationID: b.ConversationID,
		ContextType: ctxType, ContextID: ctxID, TurnID: b.TurnID,
		Status: "pending", TrustAtCreate: string(trust), SessionToken: b.SessionToken,
	}
	if trust == TrustExecute {
		row.Status = "approved"
	}
	return row
}

// goalTargetOf is Binding.GoalTargetID of a binding with this context: T
// of watchman_goal/T, else 0 (an id that does not parse included).
func goalTargetOf(contextType, contextID string) int64 {
	if contextType != db.WatchmanGoalContextType {
		return 0
	}
	id, _ := parseRowID(contextID)
	return id
}

// bindingOf rebuilds the binding a stored row was proposed under. A
// Watchman goal chat's row (context watchman_goal/T) gets its goal and reads
// its workbench through T when the binding goes live, as the chat's own
// binding does (ResolveChatWorkbench, no hint: the target's workbench now).
func bindingOf(d *db.DB, row *db.AgentAction) Binding {
	b := Binding{
		Surface: row.Surface, ConversationID: row.ConversationID,
		ContextType: row.ContextType, ContextID: row.ContextID, TurnID: row.TurnID,
	}
	switch row.ContextType {
	case db.WatchmanGoalContextType:
		b.GoalTargetID = goalTargetOf(row.ContextType, row.ContextID)
		b.WorkbenchIDFunc = func() (int64, error) {
			return ResolveChatWorkbench(context.Background(), d, row.ContextType, row.ContextID, 0)
		}
	case WorkbenchContextType:
		// A malformed id leaves WorkbenchID 0, which every workbench tool refuses.
		b.WorkbenchID, _ = strconv.ParseInt(row.ContextID, 10, 64)
	case AutomationContextType:
		// A malformed id leaves AutomationRunID 0: no run, so no grant.
		b.AutomationRunID, _ = strconv.ParseInt(row.ContextID, 10, 64)
	}
	return b
}

// WorkbenchAlive fails a workbench-bound call once its workbench is gone — the
// first check of every call, read or write, workbench tool or not, so a
// session outliving its workbench answers "workbench N no longer exists".
// Exported for the MCP adapter's get_action, which reads agent_actions
// directly rather than through a registry tool.
func (r *Registry) WorkbenchAlive(ctx context.Context, b Binding) error {
	b, err := b.live()
	if err != nil {
		return err
	}
	if b.WorkbenchID == 0 {
		return nil
	}
	_, err = workbenchOf(ctx, r.db, b)
	return err
}

// scope runs the tool's optional Scope.
func (t *Tool) scope(ctx context.Context, d *db.DB, args json.RawMessage, b Binding) error {
	if t.Scope == nil {
		return nil
	}
	return t.Scope(ctx, d, args, b)
}

// refuseRepeatedKeys refuses arguments where one object, at any depth, has
// the same key twice. Go's decoder keeps the last value and the app's the
// first, so the owner could approve one text and another would be written.
// Text that is not JSON passes: prepareProposalArgs refuses it.
func refuseRepeatedKeys(args json.RawMessage) error {
	type level struct {
		keys    map[string]bool // nil in an array
		wantKey bool
	}
	var open []level
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.UseNumber()
	for {
		tok, err := dec.Token()
		if err != nil { // the end, or not JSON
			return nil //nolint:nilerr // invalid JSON is refused by its own check
		}
		delim, _ := tok.(json.Delim)
		if delim == '}' || delim == ']' {
			open = open[:len(open)-1]
			continue
		}
		if n := len(open); n > 0 && open[n-1].keys != nil {
			top := &open[n-1]
			if top.wantKey {
				key, _ := tok.(string)
				if top.keys[key] {
					return &ValidationError{Msg: fmt.Sprintf("the key %q is given twice in one object; give each key once", key)}
				}
				top.keys[key] = true
				top.wantKey = false
				continue
			}
			top.wantKey = true // after this value
		}
		switch delim {
		case '{':
			open = append(open, level{keys: map[string]bool{}, wantKey: true})
		case '[':
			open = append(open, level{})
		}
	}
}

// prepareProposalArgs validates a write-tool call's arguments (JSON, schema,
// the tool's own Validate) and returns them after the tool's Normalize — the
// exact args that get persisted and later executed.
func (r *Registry) prepareProposalArgs(ctx context.Context, t *Tool, args json.RawMessage) (json.RawMessage, error) {
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	if !json.Valid(args) {
		return nil, &ValidationError{Msg: "arguments are not valid JSON"}
	}
	if err := t.validateSchema(args); err != nil {
		return nil, err
	}
	if err := t.Validate(ctx, r.db, args); err != nil {
		return nil, err
	}
	if t.Normalize == nil {
		return args, nil
	}
	normalized, err := t.Normalize(ctx, r.db, args)
	if err != nil {
		return nil, err
	}
	if !json.Valid(normalized) {
		return nil, fmt.Errorf("normalize: tool %q returned invalid JSON", t.Name)
	}
	return normalized, nil
}

// applyTrusted runs an execute-trust proposal inline: the row was inserted
// as approved, so stamp decided_at the way an owner approval would, then
// apply it under live, the binding it was proposed under.
func (r *Registry) applyTrusted(ctx context.Context, id int64, live Binding) (Receipt, error) {
	if _, err := r.finishTransition(id, []string{"approved"}, "approved", "", "", nil); err != nil {
		return Receipt{}, err
	}
	applied, err := r.apply(ctx, id, live)
	if err != nil {
		// The row exists even though Apply itself could not finish the
		// transition (a rare DB-level race) — the model must still learn
		// the action id and the row's own status, not be told the
		// proposal was never recorded, which risks a duplicate re-propose.
		if row, rerr := r.db.GetAgentAction(id); rerr == nil && row != nil {
			rc := receiptFor(row)
			if row.Status == "approved" {
				// Never claimed (an ApplyLock not taken): nothing ran, and
				// the model learns why, not a bare "approved". Error stays
				// empty: it belongs to a failed status (receiptFor).
				rc.Message = fmt.Sprintf("Action #%d is approved but did not run: %v", id, err)
			}
			return rc, nil
		}
		return Receipt{}, err
	}
	return receiptFor(applied), nil
}

// CallRead runs a read tool's Execute and returns its data. It is the read
// path of both adapters (MCP and the runtime-B loop) — the read twin of
// Propose. It writes NO agent_actions row: a read is not a proposal. A write
// tool is refused with ErrNotReadable, so the proposal flow can never be
// bypassed by calling a write through the read path. b reaches Execute as
// Call.Binding, so a read can scope itself (list_targets in a workbench session).
// A CompanyData tool also passes the session's read budget and writes one
// audit line (callCompanyRead, READ-01..02). A source the owner keeps on this
// Mac is hidden from the call unless b.LocalModel: a RawRefuse tool is refused,
// a RawFilter one leaves the text out (rawtext.go). A narrow surface reads only
// through the tools its row names; the other surfaces check at the listing.
// A read the binding's ReadGate refuses is a ValidationError.
func (r *Registry) CallRead(ctx context.Context, name string, args json.RawMessage, b Binding) (any, error) {
	t, ok := r.Get(name)
	if !ok {
		return nil, ErrUnknownTool
	}
	if t.Access != AccessRead {
		return nil, ErrNotReadable
	}
	if !SurfaceAllows(b.Surface, t.Name) {
		return nil, &ValidationError{Msg: fmt.Sprintf("%s is not available on the %s surface", t.Name, b.Surface)}
	}
	if b.ReadGate != nil {
		if err := b.ReadGate(t.Name); err != nil {
			return nil, &ValidationError{Msg: err.Error()}
		}
	}
	b, err := b.live()
	if err != nil {
		return nil, err
	}
	if err := r.WorkbenchAlive(ctx, b); err != nil {
		return nil, err
	}
	// A parameterless call arrives as absent, empty, or literal null (an MCP
	// client with no arguments, e.g. `ls.Call(name, nil)`); all mean "no
	// filters", so normalize to an empty object before the object schema runs —
	// otherwise a bare read tool would reject its own no-arg call.
	if len(args) == 0 || string(bytes.TrimSpace(args)) == "null" {
		args = json.RawMessage(`{}`)
	}
	if !json.Valid(args) {
		return nil, &ValidationError{Msg: "arguments are not valid JSON"}
	}
	args, b, err = workbenchArgOf(ctx, r.db, t, args, b)
	if err != nil {
		return nil, err
	}
	if t.CompanyData {
		return r.callCompanyRead(ctx, t, args, b)
	}
	if err := t.validateSchema(args); err != nil {
		return nil, err
	}
	return r.executeRead(ctx, t, args, b)
}

// Apply executes an approved (or previously failed) row exactly once and
// records applied/failed. applied and rejected are terminal (AGENT-05).
//
// The row is CLAIMED before the tool runs: `approved|failed → executing` is a
// conditional UPDATE, so of two overlapping applies only one ever reaches
// Execute — the other is refused before its side effect, not after it. A row
// left in `executing` by a process that died mid-flight is not applicable
// either; `watchtower actions apply --force` reclaims it.
func (r *Registry) Apply(ctx context.Context, id int64) (*db.AgentAction, error) {
	return r.apply(ctx, id, Binding{})
}

// applyClaimHook, when set (tests only), runs between apply's read of the
// row and its claim: another apply interleaving there.
var applyClaimHook func(id int64)

// apply is Apply; live is the binding of an inline apply (applyTrusted), whose
// process-only Agent the stored row cannot carry. A later Apply has none.
func (r *Registry) apply(ctx context.Context, id int64, live Binding) (*db.AgentAction, error) {
	row, err := r.db.GetAgentAction(id)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, ErrNotFound
	}
	if t, ok := r.Get(row.Tool); ok && t.AppliedBySession {
		// Refused before the claim: the row stays as it is for its session.
		return nil, fmt.Errorf("#%d: %s %w", id, t.Name, ErrSessionApplied)
	}
	// The read is needed for the tool name and args anyway; checking the status
	// here only buys the caller a message naming the state it was actually in.
	// The claim below is what makes the decision exclusive.
	if row.Status != "approved" && row.Status != "failed" {
		return nil, fmt.Errorf("%w: #%d is %s", ErrBadTransition, id, row.Status)
	}
	// A dismissed failed row is settled (db.TransitionAgentAction never
	// moves one): its error stays, a fresh proposal is the way forward.
	if row.Status == "failed" && row.DismissedAt != "" {
		return nil, fmt.Errorf("%w: #%d is closed (%s); a fresh proposal is", ErrBadTransition, id, row.Error)
	}
	// A NoRetry or retired tool's failed row is never run again, and its
	// claim takes only `approved`: an Apply that read `approved` before
	// another Apply failed the row must not re-run it (Call.Retry is false off
	// that read). A retired tool's row is refused here, before the claim, so
	// its own error stays.
	claimFrom := []string{"approved", "failed"}
	if r.NeverRetried(row.Tool) {
		if row.Status == "failed" {
			if _, registered := r.Get(row.Tool); !registered {
				return nil, fmt.Errorf("%w: #%d failed and %s was removed; dismiss the card", ErrBadTransition, id, row.Tool)
			}
			return nil, fmt.Errorf("%w: #%d failed and %s is never retried; a fresh proposal is", ErrBadTransition, id, row.Tool)
		}
		claimFrom = []string{"approved"}
	}
	if known, ok := r.Get(row.Tool); ok && known.ApplyLock != nil {
		unlock, err := known.ApplyLock(ctx, r.db, row)
		if err != nil {
			return nil, fmt.Errorf("#%d: %w", id, err)
		}
		defer unlock()
	}
	if r.beforeClaim != nil {
		r.beforeClaim(id)
	}
	// Carry the row's existing error through the claim: TransitionAgentAction
	// writes error unconditionally, so claiming `failed → executing` with ""
	// would wipe a prior failure's text before the retry has even started —
	// the audit trail (rows are never deleted) would lose the very thing it
	// exists to keep if the retry then died mid-execute.
	//
	// The claim also requires the error read above: a retry decides from it
	// whether an earlier attempt can have made the effect
	// (EffectNeverMadePrefix), so another apply that claimed, ran and failed
	// the row since this read makes this claim lose instead of acting on a
	// stale "never attempted".
	if applyClaimHook != nil {
		applyClaimHook(id)
	}
	claimed, err := r.wdb().ClaimAgentAction(id, claimFrom, row.Error)
	if err != nil {
		return nil, err
	}
	if !claimed {
		return nil, fmt.Errorf("%w: #%d is already executing or decided", ErrBadTransition, id)
	}
	from := []string{"executing"}
	t, ok := r.Get(row.Tool)
	if !ok {
		return r.finishTransition(id, from, "failed", "", "unknown tool "+row.Tool, nil)
	}
	call := Call{ActionID: id, Args: json.RawMessage(row.ArgsJSON), Binding: bindingOf(r.db, row), Retry: row.Status == "failed"}
	// A goal chat's row reads its workbench through its target now.
	if call.Binding, err = call.Binding.live(); err != nil {
		return r.recordFailure(id, from, nil, err)
	}
	call.Binding.Agent = live.Agent
	call.Binding.TerminalSessionID = live.TerminalSessionID
	call.Binding.BeforeEffect = live.BeforeEffect
	call.Binding.Fence = live.Fence
	call.Binding.Unattended, call.Binding.StartTurn = live.Unattended, live.StartTurn
	call.Binding.TurnRunning, call.Binding.SessionGate = live.TurnRunning, live.SessionGate
	// Re-scope against the stored binding: a retried or late-applied workbench
	// row — an automation run's included, its workbench resolved from the run —
	// must still belong to a live workbench and touch only its rows.
	if call.Binding, err = r.automationWorkbench(call.Binding); err != nil {
		return r.recordFailure(id, from, nil, refusalOf(live, err))
	}
	// A chat's workbench tool row names its workbench in its pinned args:
	// a workbench deleted since the propose fails here, before Execute.
	if call.Args, call.Binding, err = workbenchArgOf(ctx, r.db, t, call.Args, call.Binding); err != nil {
		return r.recordFailure(id, from, nil, refusalOf(live, err))
	}
	if err := r.WorkbenchAlive(ctx, call.Binding); err != nil {
		return r.recordFailure(id, from, nil, refusalOf(live, err))
	}
	if err := t.scope(ctx, r.db, call.Args, call.Binding); err != nil {
		return r.recordFailure(id, from, nil, refusalOf(live, err))
	}
	if t.External && call.Binding.BeforeEffect != nil {
		if err := call.Binding.BeforeEffect(ctx, id); err != nil {
			// Never made by any attempt when this is the first one, or every
			// earlier one was refused here too; otherwise an earlier attempt
			// may have landed and only this one is known not made.
			prefix := EffectNotMadePrefix
			if !call.Retry || strings.HasPrefix(row.Error, EffectNeverMadePrefix) {
				prefix = EffectNeverMadePrefix
			}
			return r.recordFailure(id, from, nil, fmt.Errorf("%s%w", prefix, err))
		}
	}
	// Before Execute a failure is written as it is (the effect certainly
	// was not made: true whoever reads it); after it, the end of an effect
	// that may have been made is fenced (Binding.Fence).
	// Only an automation run's External effect's end is fenced: it is the
	// one a stranded-row settle may write on the new holder; another row is
	// never settled. A Fenced registry's fence (an owner-approved row) is
	// not asked here: its claim was fenced, and the end of a claimed row
	// records what happened, so it must land — refused, the row would stay
	// executing with nothing to settle it.
	fence := live.Fence
	if !t.External {
		fence = nil
	}
	// Last, since the wait for the apply lock and the scope may outlive a
	// check-in's turn. A tool with a slow step of its own asks again.
	if err := call.Binding.UnattendedTurnRuns(); err != nil {
		return r.recordFailure(id, from, nil, refusalOf(live, err))
	}
	result, execErr := t.Execute(ctx, r.db, call)
	execErr = refusalOf(live, execErr)
	if execErr != nil {
		var re ResultError
		if errors.As(execErr, &re) {
			if raw, err := json.Marshal(re.FailureResult()); err == nil {
				return r.recordFailureResult(id, from, fence, execErr, string(raw))
			}
		}
		return r.recordFailure(id, from, fence, execErr)
	}
	resultJSON, err := json.Marshal(result)
	if err != nil {
		resultJSON = []byte("{}")
	}
	return r.finishTransition(id, from, "applied", string(resultJSON), "", fence)
}

// refusalOf makes the refusal (a ValidationError, or a session's, folder's or
// agent's workbenchfolders.Refusal) of a check-in's write permanent: it is the
// check-in's answer, not a card, and the checks that only a check-in passes
// read Binding.Unattended, which a Retry of the stored row does not have, so a
// Retry would do what the check-in was refused. A tool returns a refusal typed
// for this; any other failure keeps its row for the owner.
func refusalOf(b Binding, err error) error {
	var verr *ValidationError
	var refusal *workbenchfolders.Refusal
	if b.Unattended && (errors.As(err, &verr) || errors.As(err, &refusal)) {
		return Permanent(err)
	}
	return err
}

// ResultError is an Execute error that carries a result too: a typed
// refusal the caller acts on (which screen to open). The failed row keeps
// it in result_json and its receipt in Result.
type ResultError interface {
	error
	FailureResult() any
}

// recordFailure lands a claimed row in `failed` with cause as its error; a
// permanent cause (ErrPermanentFailure) lands it settled — failed and
// dismissed, so it never waits on the owner (board #1237). fence is the
// binding's (Binding.Fence), nil outside an automation run.
func (r *Registry) recordFailure(id int64, from []string, fence func() error, cause error) (*db.AgentAction, error) {
	return r.recordFailureResult(id, from, fence, cause, "")
}

// recordFailureResult is recordFailure with the failure's result.
func (r *Registry) recordFailureResult(id int64, from []string, fence func() error, cause error, resultJSON string) (*db.AgentAction, error) {
	if errors.Is(cause, ErrPermanentFailure) {
		return r.settleFailure(id, from, fence, cause)
	}
	row, dbErr := r.finishTransition(id, from, "failed", resultJSON, cause.Error(), fence)
	if dbErr != nil {
		// finishTransition's own CAS can lose a race too (something else
		// moved the row out of `executing` while Execute was still running) —
		// the caller must still learn what the tool itself failed on, not
		// just that recording the failure didn't stick.
		return nil, fmt.Errorf("recording failure %q: %w", cause, dbErr)
	}
	return row, nil
}

// settleFailure is recordFailure for a permanent cause: db.SettleAgentAction,
// then the row re-read; a lost race is ErrBadTransition, as finishTransition's.
// fence, when set (Binding.Fence), is asked inside the settle's transaction,
// as finishTransition asks it.
func (r *Registry) settleFailure(id int64, from []string, fence func() error, cause error) (*db.AgentAction, error) {
	var ok bool
	var err error
	if fence == nil {
		ok, err = r.db.SettleAgentAction(id, from, cause.Error())
	} else {
		ok, err = r.settleFenced(id, from, cause.Error(), fence)
	}
	if err == nil && !ok {
		err = fmt.Errorf("%w: #%d changed state before it could be marked failed", ErrBadTransition, id)
	}
	if err != nil {
		return nil, fmt.Errorf("recording failure %q: %w", cause, err)
	}
	row, err := r.db.GetAgentAction(id)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, ErrNotFound
	}
	return row, nil
}

// settleFenced is db.SettleAgentAction with fence asked inside its
// transaction before the write: an error writes nothing and is returned.
func (r *Registry) settleFenced(id int64, from []string, reason string, fence func() error) (bool, error) {
	tx, err := r.db.Begin()
	if err != nil {
		return false, fmt.Errorf("settling agent action %d: %w", id, err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := fence(); err != nil {
		return false, fmt.Errorf("settling agent action %d: %w", id, err)
	}
	closed, notify, err := r.db.SettleAgentActionsTx(tx, []int64{id}, from, reason)
	if err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("settling agent action %d: %w", id, err)
	}
	notify()
	return len(closed) == 1, nil
}

// finishTransition moves id from one of `from` to `to` and re-reads the row.
// A lost race — the row was no longer in `from` when the UPDATE ran — is
// reported as ErrBadTransition rather than silently returning stale state; a
// row missing on re-read (it should never be deleted, but defend anyway) is
// ErrNotFound. Apply must never return (nil, nil). Since Apply claims the row
// as `executing` first, nothing but another claim can take it away mid-flight:
// an owner reject that lands while Execute runs simply does not match.
//
// fence, when set (Binding.Fence), is asked inside the write's transaction.
func (r *Registry) finishTransition(id int64, from []string, to, resultJSON, errMsg string, fence func() error) (*db.AgentAction, error) {
	ok, err := r.db.TransitionAgentActionFenced(id, from, to, resultJSON, errMsg, fence)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("%w: #%d changed state before it could be marked %s", ErrBadTransition, id, to)
	}
	row, err := r.db.GetAgentAction(id)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, ErrNotFound
	}
	return row, nil
}

func receiptFor(row *db.AgentAction) Receipt {
	rc := Receipt{ActionID: row.ID, Status: row.Status, Tool: row.Tool}
	switch row.Status {
	case "applied":
		var result any
		_ = json.Unmarshal([]byte(row.ResultJSON), &result)
		rc.Result = result
		rc.Message = fmt.Sprintf("Action #%d executed (%s).", row.ID, row.Tool)
	case "executing", "approved", "pending":
		// Not a failure — say so honestly instead of reporting "failed" with
		// whatever error text the row happens to carry (e.g. a prior
		// attempt's error, preserved through the executing claim for the
		// audit trail, but not a fact about THIS status).
		rc.Message = fmt.Sprintf("Action #%d is %s.", row.ID, row.Status)
	default:
		rc.Error = row.Error
		rc.Message = fmt.Sprintf("Action #%d failed (%s): %s", row.ID, row.Tool, row.Error)
		if row.Status == "failed" && row.ResultJSON != "" {
			var result any
			if json.Unmarshal([]byte(row.ResultJSON), &result) == nil {
				rc.Result = result
			}
		}
	}
	return rc
}

// RunDirect validates and executes a tool outside the proposal flow — the
// CLI face (`watchtower jira create`) for humans and tests. ActionID is 0.
func RunDirect(ctx context.Context, d *db.DB, t *Tool, args json.RawMessage) (any, error) {
	// The CLI builds its tool inline, so it never went through Register —
	// prepare the schema here (a no-op for a registered tool).
	if err := t.resolveSchema(); err != nil {
		return nil, err
	}
	if err := t.validateSchema(args); err != nil {
		return nil, err
	}
	if err := t.Validate(ctx, d, args); err != nil {
		return nil, err
	}
	return t.Execute(ctx, d, Call{Args: args})
}
