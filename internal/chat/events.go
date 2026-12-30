// Package chat is the main AI Chat's engine: the protocol-v2 events a
// `watchtower ai session` process streams to the Desktop app, the translator
// from Claude's stream-json into those events, the system prompt, the replay
// transcript, and the session loop with its provider backends.
package chat

import (
	"encoding/json"
	"fmt"
	"io"
	"sync"

	"watchtower/internal/llmusage"
	"watchtower/internal/providers"
)

// Protocol v2 event types (spec §1.1). There is deliberately no "reset":
// text already shown is never wiped (CHAT-02).
const (
	EventSessionReady = "session_ready"
	EventTurnStart    = "turn_start"
	EventTextDelta    = "text_delta"
	EventToolStart    = "tool_start"
	EventToolEnd      = "tool_end"
	// EventToolWait: a started tool call waits for the owner's Approve on
	// the agent_actions row ActionID (#737). Live only — the row is the
	// durable state; the step's tool_end follows (ok=false when rejected,
	// timed out or stopped).
	EventToolWait = "tool_wait"
	EventUsage    = "usage"
	EventTurnDone = "turn_done"
	EventError    = "error"
	// EventStarted (`ai query --persist`, an embedded chat's turn): the
	// turn's starting rows are committed — ConversationID, OwnerMessageID
	// (0 = none written), AssistantMessageID, TurnID — before its first
	// delta.
	EventStarted = "started"
	// EventSaveError (`ai query --persist`): a write of the turn's reply
	// failed (a flush, its end); Message says which and why, for the Mac to
	// show under the thread (the reply on disk may be stale).
	EventSaveError = "save_error"
)

// A helper's events (a short sub-agent of the turn). HelperID is the chat's
// Agent call that started it, on every one of them; any may carry Dropped.
// The tool events are the chat's own with ID = the helper's tool call, so
// they never become steps of the answer (CHAT-02).
const (
	EventHelperStart     = "helper_start"      // AgentID, HelperType, Description, Task
	EventHelperText      = "helper_text"       // EventKey, Text
	EventHelperToolStart = "helper_tool_start" // as tool_start
	EventHelperToolWait  = "helper_tool_wait"  // as tool_wait
	EventHelperToolEnd   = "helper_tool_end"   // as tool_end
	EventHelperEnd       = "helper_end"        // Status, Summary (the result), Error
)

// helper_end statuses.
const (
	HelperDone    = "done"
	HelperFailed  = "failed"
	HelperStopped = "stopped"
)

// The `ai session --listen` socket's own events (unified chat spec §7):
// the greeting the session sends before the client may write, and the
// line that ends an attach's replay, naming the turn the replay held ("" =
// none). The protocol-v2 events between them are unchanged.
const (
	EventListenReady = "listen_ready"
	EventAttached    = "attached"
)

// turn_done statuses.
const (
	StatusComplete    = "complete"
	StatusInterrupted = "interrupted"
)

// Error codes (spec §5).
const (
	CodeAuth                  = "auth"
	CodeRateLimit             = "rate_limit"
	CodeProviderUnavailable   = "provider_unavailable"
	CodeSessionLost           = "session_lost"
	CodeAttachmentUnsupported = "attachment_unsupported"
	CodeInterrupted           = "interrupted"
	CodeInternal              = "internal"
	// CodeWorkDirUnsafe: the chat's working folder is not private (a symlink
	// or another user's directory) — the owner must delete it.
	CodeWorkDirUnsafe = "workdir_unsafe"
	// CodeWorkbenchFolderUnavailable: the chat's workbench folder is there
	// but cannot be used (no access, a disk not mounted, gone mid-session):
	// the owner restores access or reopens the chat — never deletes it.
	CodeWorkbenchFolderUnavailable = "workbench_folder_unavailable"
	// CodeToolsUnverified: a reply with no text whose recorded tool calls
	// could not be read (the Mac's embedded engine). A pre-approved tool may
	// already have run, so the turn is never retried.
	CodeToolsUnverified = "tools_unverified"
)

// Reasons a composed Tune turn (`ai query --persist --compose
// inbox_tuning`) gives on CodeInternal before it starts, writing nothing.
// No new code: a client reads them as it reads quota_exhausted on
// rate_limit.
const (
	// ReasonConversationBusy: another process's turn holds the
	// conversation's turn lock (chat_turns/<conversation>.lock); retryable.
	ReasonConversationBusy = "conversation_busy"
	// ReasonTurnExists: a row with the turn's id is already in the
	// conversation (a replacement hub's second child for one client key).
	ReasonTurnExists = "turn_exists"
	// ReasonNotFound: the conversation is gone, or it is not an Inbox Tune
	// chat; nothing was written.
	ReasonNotFound = "not_found"
	// ReasonStaleRetry: a Retry named the reply it reruns
	// (--expect-reply) and, under the turn lock, a newer reply is in the
	// conversation (another device's turn landed meanwhile), or the lookup
	// failed; nothing was written.
	ReasonStaleRetry = "stale_retry"
	// ReasonBranchMoved: a Watchman chat's leaf moved off the branch the
	// turn's prompt was built from (a select or a clear landed between the
	// compose and the start, #3014 D3b); nothing was written.
	ReasonBranchMoved = "branch_moved"
	// ReasonAttachmentMissing: a file the owner's message names
	// (--attachment) is no pending file of the chat (removed, already sent,
	// another chat's); nothing was written.
	ReasonAttachmentMissing = "attachment_missing"
	// ReasonAttachmentUnsupported: a file the owner's message names
	// (--attachment) is one the turn's provider cannot take (a PDF for
	// codex, an image for a provider with no image input, a set over the
	// cap); refused before anything was written, with code
	// CodeAttachmentUnsupported.
	ReasonAttachmentUnsupported = "attachment_unsupported"
	// ReasonCheckinStale: a rerun of a Watchman check-in's slot
	// (--checkin) found the chat gone on past its trigger (an owner turn
	// after the failed reply); nothing was written and the daemon skips the
	// slot (#3048 §3).
	ReasonCheckinStale = "checkin_stale"
	// ReasonTakenGone: a message the Mac took from a phone (--taken) does not
	// wait any more: taken back, failed, or its chat was cleared.
	ReasonTakenGone = "taken_gone"
	// ReasonHandOverEnded: nothing of the goal is handed to Watchman any more,
	// so the taken message does not run.
	ReasonHandOverEnded = "hand_over_ended"
	// ReasonTakenUnreadable: the taken message's model pick or the hand-over
	// could not be read; the start may be tried again.
	ReasonTakenUnreadable = "taken_unreadable"
)

// Commands read from stdin.
const (
	CommandTurn   = "turn"
	CommandCancel = "cancel"
	CommandClose  = "close"
	// CommandAttach (listen mode only) makes the sender the session's one
	// client: the current turn's events are replayed to it from the turn's
	// start, then it gets every event live.
	CommandAttach = "attach"
)

// Event is one NDJSON line on the session's stdout.
type Event struct {
	// Cause retains a typed provider failure inside the host. It is deliberately
	// absent from protocol-v2 JSON; routing metadata is added by the chat adapter.
	Cause     error           `json:"-"`
	Type      string          `json:"type"`
	TurnID    string          `json:"turn_id,omitempty"`
	Text      string          `json:"text,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Args      json.RawMessage `json:"args,omitempty"`
	OK        *bool           `json:"ok,omitempty"`
	Summary   string          `json:"summary,omitempty"`
	Sources   []Source        `json:"sources,omitempty"`
	TokensIn  int             `json:"tokens_in,omitempty"`
	TokensOut int             `json:"tokens_out,omitempty"`
	// FreshIn, CacheRead, CacheWrite (5 m + 1 h), CostUSD (the provider's
	// own) and Estimated are a usage event's split beside tokens_in, which
	// stays every input token (CHAT-01).
	FreshIn           int64    `json:"fresh_in,omitempty"`
	CacheRead         int64    `json:"cache_read,omitempty"`
	CacheWrite        int64    `json:"cache_write,omitempty"`
	CostUSD           *float64 `json:"cost_usd,omitempty"`
	Estimated         bool     `json:"estimated,omitempty"`
	Model             string   `json:"model,omitempty"`
	Provider          string   `json:"provider,omitempty"`
	SessionID         string   `json:"session_id,omitempty"`
	PreferredProvider string   `json:"preferred_provider,omitempty"`
	RoutingMode       string   `json:"routing_mode,omitempty"`
	Reason            string   `json:"reason,omitempty"`
	Status            string   `json:"status,omitempty"`
	Code              string   `json:"code,omitempty"`
	Message           string   `json:"message,omitempty"`
	Retryable         bool     `json:"retryable,omitempty"`
	ActionID          int64    `json:"action_id,omitempty"`
	// ConversationID, OwnerMessageID and AssistantMessageID: a started
	// event's rows.
	ConversationID     int64 `json:"conversation_id,omitempty"`
	OwnerMessageID     int64 `json:"owner_message_id,omitempty"`
	AssistantMessageID int64 `json:"assistant_message_id,omitempty"`
	// A helper's fields. EventKey names a text ("<line uuid>:<block>"), so a
	// replay stores it once. Dropped counts the helper's events not kept so
	// far; DroppedStep marks a tool event over the limit, which comes without
	// arguments.
	HelperID    string `json:"helper_id,omitempty"`
	AgentID     string `json:"agent_id,omitempty"`
	HelperType  string `json:"helper_type,omitempty"`
	Description string `json:"description,omitempty"`
	Task        string `json:"task,omitempty"`
	EventKey    string `json:"event_key,omitempty"`
	Dropped     int    `json:"dropped,omitempty"`
	DroppedStep bool   `json:"dropped_step,omitempty"`
	Error       string `json:"error,omitempty"`
	// Capabilities is the actual provider's capability row on a
	// session_ready (EventWriter fills it from Provider): what this
	// session's transport offers, a fallback route's included.
	Capabilities *providers.Capabilities `json:"capabilities,omitempty"`
}

// usageEvent is turnID's usage event for model: tokens_in is every input
// token, the split rides beside it.
func usageEvent(turnID, model string, t llmusage.Tokens) Event {
	return Event{Type: EventUsage, TurnID: turnID, Model: model,
		TokensIn: int(t.AllInput()), TokensOut: int(t.Output),
		FreshIn: t.Input, CacheRead: t.CacheRead, CacheWrite: t.CacheWrite(),
		CostUSD: t.ReportedCostUSD, Estimated: t.Estimated}
}

// ToolWaitMessage is the waiting step's label.
const ToolWaitMessage = "Waiting for your approval"

// toolWaitEvent says the call toolUseID of turnID waits for the owner's
// decision on agent_actions row actionID.
func toolWaitEvent(turnID, toolUseID string, actionID int64) Event {
	return Event{Type: EventToolWait, TurnID: turnID, ID: toolUseID, ActionID: actionID, Message: ToolWaitMessage}
}

// Source is one cited source of a tool_end (spec §3.4). Group, Snippet and
// Date are optional presentation hints for the Desktop sources panel — Group
// is what the panel groups by ("#channel", a Jira project key, "Mail",
// "Meetings"; empty = "Other"), Snippet a short excerpt, Date a YYYY-MM-DD
// day. All three are omitempty, so sources persisted before they existed
// still decode (the Desktop derives a group from a legacy title).
type Source struct {
	Kind    string `json:"kind"`
	Title   string `json:"title"`
	URL     string `json:"url,omitempty"`
	Ref     string `json:"ref"`
	Group   string `json:"group,omitempty"`
	Snippet string `json:"snippet,omitempty"`
	Date    string `json:"date,omitempty"`
}

// SourceKindPublished marks the page or doc a turn published to the owner's
// claude.ai account; the Desktop renders it as a link card, only for an
// https://claude.ai/ URL.
const SourceKindPublished = "claude_ai_published"

// publishedSource is the source of a published artifact; Ref is its URL.
func publishedSource(url, title string) Source {
	return Source{Kind: SourceKindPublished, Title: title, URL: url, Ref: url}
}

// Attachment is a file the owner attached to a turn. Its path travels on
// stdin inside the turn command, never on argv (CHAT-04).
type Attachment struct {
	Path string `json:"path"`
	Mime string `json:"mime"`
	Name string `json:"name"`
}

// Command is one JSONL line on the session's stdin.
type Command struct {
	Type   string `json:"type"`
	TurnID string `json:"turn_id,omitempty"`
	Text   string `json:"text,omitempty"`
	// LocalText ("" = Text) replaces Text for a model on this Mac: it may hold
	// raw text of a source the owner keeps there. The session, which checks the
	// model before each turn, decides (OnThisMac).
	LocalText   string       `json:"local_text,omitempty"`
	Attachments []Attachment `json:"attachments,omitempty"`
	Replay      bool         `json:"replay,omitempty"`
}

// errorEvent builds an error event. A non-empty turnID makes it the turn's
// terminal event.
func errorEvent(turnID, code, msg string, retryable bool) Event {
	return Event{Type: EventError, TurnID: turnID, Code: code, Message: msg, Retryable: retryable}
}

// isTerminal reports whether e ends its turn: every turn ends with exactly one
// turn_done or one turn-scoped error.
func isTerminal(e Event) bool {
	return e.Type == EventTurnDone || (e.Type == EventError && e.TurnID != "")
}

// EventWriter writes events as NDJSON, one line per event. Safe for
// concurrent use; each event is a single Write, so lines never interleave.
type EventWriter struct {
	mu sync.Mutex
	w  io.Writer
	// Observe, when set before the first Emit, hears every event after it
	// is written (the Slack Live status watcher); it must not block.
	Observe func(Event)

	// Listen mode (ServeListen): buf keeps the current turn for the next
	// attach; w is nil while no client is attached; undelivered is set when
	// an event was kept that no client has seen.
	buf         *TurnBuffer
	undelivered bool
}

// NewEventWriter wraps w.
func NewEventWriter(w io.Writer) *EventWriter { return &EventWriter{w: w} }

// Emit writes one event line. In listen mode the event is also kept in the
// turn buffer, and with no client attached it is only kept; a client whose
// write fails is dropped (its reader sees the connection end).
func (w *EventWriter) Emit(e Event) error {
	if e.Type == EventSessionReady && e.Provider != "" && e.Capabilities == nil {
		if c, ok := providers.CapsFor(e.Provider); ok {
			e.Capabilities = &c
		}
	}
	b, err := encodeEvent(e)
	if err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.buf != nil {
		w.buf.Add(e)
		if w.w == nil {
			w.undelivered = true
		}
	}
	if w.w != nil {
		_, err = w.w.Write(b)
		if err != nil && w.buf != nil {
			w.w, w.undelivered, err = nil, true, nil
		}
	}
	if w.Observe != nil {
		w.Observe(e)
	}
	return err
}

func encodeEvent(e Event) ([]byte, error) {
	b, err := json.Marshal(e)
	if err != nil {
		return nil, fmt.Errorf("encoding %s event: %w", e.Type, err)
	}
	return append(b, '\n'), nil
}

// listen switches w to listen mode: every event is kept for the next
// attach, and none is written until a client attached.
func (w *EventWriter) listen() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf, w.w = &TurnBuffer{}, nil
}

// attach makes c the client: the buffered turn is replayed to it, then the
// attached line, then every event live. Under w's lock, so no event is lost
// or sent twice in between.
func (w *EventWriter) attach(c io.Writer) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	replay := w.buf.Replay()
	replay = append(replay, Event{Type: EventAttached, TurnID: w.buf.TurnID()})
	for _, e := range replay {
		b, err := encodeEvent(e)
		if err != nil {
			return err
		}
		if _, err := c.Write(b); err != nil {
			return fmt.Errorf("replaying to the client: %w", err)
		}
	}
	w.w, w.undelivered = c, false
	return nil
}

// detach drops c when it is the client.
func (w *EventWriter) detach(c io.Writer) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.w == c {
		w.w = nil
	}
}

// pending: an event was kept that no client has seen.
func (w *EventWriter) pending() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.undelivered
}
