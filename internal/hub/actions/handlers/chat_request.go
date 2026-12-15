package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"sync"
	"time"

	"watchtower/internal/hub/actions"
)

// ChatWatchLength is how long one session_chat_request keeps a chat watched
// (SessionChatRunner.Timing.watch, FEED-05): the phone repeats the request
// every minute while its Chat screen is open.
const ChatWatchLength = 5 * time.Minute

const (
	chatTimeoutMessage = "Your tower did not answer in time — check the chat there"
	chatUnknownSession = "unknown_session"
	// requestTimeout is the request handlers' own deadline (one DB read).
	requestTimeout = 10 * time.Second
)

// SessionWindows answers whether a session is in a runner-fed slice's
// window; the terminal_session source implements it (one truth for what
// the phone sees). Published: an agent session of a published workbench
// (TerminalSessionSlice.publishedSessions, the session_chat window).
// InReportWindow: a published session that is live or was active in the
// last 7 days (SessionReportSlice.window).
type SessionWindows interface {
	Published(ctx context.Context, sessionID int64) (bool, error)
	InReportWindow(ctx context.Context, sessionID int64) (bool, error)
}

// ChatWatch is one watched chat: the session's own (AgentID and ToolUseID
// empty) or one subagent's (both set), watched until Expires. RequestedAt
// (the phone's created_at) and ReceivedAt (the hub's clock when the request
// arrived) are the request that opened the watch, for the open timing line
// only; zero when unknown. LastOpen is the phone's numbers of its previous
// chat open, carried by this request (nil: none sent, or malformed).
type ChatWatch struct {
	SessionID          int64
	AgentID, ToolUseID string
	Expires            time.Time
	RequestedAt        time.Time
	ReceivedAt         time.Time
	LastOpen           *ChatOpenTiming
}

// ChatOpenTiming is session_chat_request's optional `last_open` param: how
// the phone's previous chat open went, in whole milliseconds (the Kit's
// SessionChatOpenTiming). Numbers and one enum only, never text; a nil
// number did not happen. It is logged, never stored.
type ChatOpenTiming struct {
	TapToRecordMS, DecodeMS, FirstFrameMS, AbandonedMS *int64
	// Source is where the screen's chat came from: "replica" or "kept"
	// ("" when not sent).
	Source string
	// Where the open's time went (board #3119), each optional: the app
	// process's age at the tap, requests the phone skipped because one still
	// waited in its outbox, the last return to the foreground before the tap
	// (at most a minute before) and that return's read of every zone.
	ProcessAgeMS, RequestsSkipped, SinceActiveMS, WakeMS *int64
	// CarriedOver: an earlier app process measured these numbers and died
	// before its next request; a later one sent them.
	CarriedOver *bool
	// WakeSocket is that return's socket check: "pong", "retired" or
	// "no_socket" ("" when not sent).
	WakeSocket string
}

// LastOpenLine starts the line that logs a phone's last open on its own,
// when no watch's open line carries it (a repeat inside a live watch, a
// request that opens no watch).
const LastOpenLine = "hub slices: session chat last open:"

// Fields is t as last_open_* log fields, each only when sent, every one
// with a leading space ("" for nil): numbers and the source enum, no text.
func (t *ChatOpenTiming) Fields() string {
	if t == nil {
		return ""
	}
	var out string
	for _, f := range t.numbers() {
		if *f.v != nil {
			out += fmt.Sprintf(" last_open_%s=%d", f.name, **f.v)
		}
	}
	if t.Source != "" {
		out += " last_open_source=" + t.Source
	}
	if t.CarriedOver != nil {
		out += fmt.Sprintf(" last_open_carried_over=%t", *t.CarriedOver)
	}
	if t.WakeSocket != "" {
		out += " last_open_wake_socket=" + t.WakeSocket
	}
	return out
}

// numbers is t's number fields with their wire keys, in log order.
func (t *ChatOpenTiming) numbers() []struct {
	name string
	v    **int64
} {
	return []struct {
		name string
		v    **int64
	}{
		{"tap_to_record_ms", &t.TapToRecordMS}, {"decode_ms", &t.DecodeMS},
		{"first_frame_ms", &t.FirstFrameMS}, {"abandoned_ms", &t.AbandonedMS},
		{"process_age_ms", &t.ProcessAgeMS}, {"requests_skipped", &t.RequestsSkipped},
		{"since_active_ms", &t.SinceActiveMS}, {"wake_ms", &t.WakeMS},
	}
}

// lastOpenSources is ChatOpenTiming.Source's enum.
var lastOpenSources = []string{"replica", "kept"}

// lastOpenWakeSockets is ChatOpenTiming.WakeSocket's enum.
var lastOpenWakeSockets = []string{"pong", "retired", "no_socket"}

// Why a `last_open` param was dropped, logged once per class.
const (
	lastOpenNotObject = "not_object"
	lastOpenBadNumber = "bad_number"
	lastOpenBadSource = "bad_source"
	lastOpenBadFlag   = "bad_flag"
	lastOpenBadWake   = "bad_wake_socket"
)

// lastOpenParam is params.last_open: nil when missing, null or empty; a
// malformed value is nil with the class it failed on. Unknown keys are
// ignored (a newer phone may add one).
func lastOpenParam(r actions.Request) (*ChatOpenTiming, string) {
	if isNull(r, "last_open") {
		return nil, ""
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(r.Action.Params["last_open"], &raw); err != nil || raw == nil {
		return nil, lastOpenNotObject
	}
	var t ChatOpenTiming
	for _, f := range t.numbers() {
		v, ok := raw[f.name]
		if !ok || string(v) == "null" {
			continue
		}
		var n int64
		if err := json.Unmarshal(v, &n); err != nil || n < 0 {
			return nil, lastOpenBadNumber
		}
		*f.v = &n
	}
	if !enumParam(raw, "source", &t.Source, lastOpenSources) {
		return nil, lastOpenBadSource
	}
	if v, ok := raw["carried_over"]; ok && string(v) != "null" {
		var b bool
		if err := json.Unmarshal(v, &b); err != nil {
			return nil, lastOpenBadFlag
		}
		t.CarriedOver = &b
	}
	if !enumParam(raw, "wake_socket", &t.WakeSocket, lastOpenWakeSockets) {
		return nil, lastOpenBadWake
	}
	if t == (ChatOpenTiming{}) {
		return nil, ""
	}
	return &t, ""
}

// enumParam reads raw[name] into dst when sent and not null; false when it
// is not one of allowed.
func enumParam(raw map[string]json.RawMessage, name string, dst *string, allowed []string) bool {
	v, ok := raw[name]
	if !ok || string(v) == "null" {
		return true
	}
	return json.Unmarshal(v, dst) == nil && slices.Contains(allowed, *dst)
}

// dropLastOpen logs a malformed `last_open` once per class for the hub's
// life: the request goes on without it.
func (h *Handlers) dropLastOpen(class string) {
	h.mu.Lock()
	first := !h.lastOpenDropped[class]
	if h.lastOpenDropped == nil {
		h.lastOpenDropped = map[string]bool{}
	}
	h.lastOpenDropped[class] = true
	h.mu.Unlock()
	if first {
		log.Printf("hub actions: session_chat_request: dropping a malformed last_open (%s)", class)
	}
}

// ChatWatches is the in-memory registry of the chats the phone asked for
// (FEED-05): session_chat_request opens or extends a watch, the session_chat
// source (Task 8) publishes only the watched chats and drops a payload whose
// watch ended. Nothing in it is ever written to disk.
type ChatWatches interface {
	// Watch opens or extends the watch of w's chat until w.Expires; a repeat
	// never shortens a watch a newer request already holds, and keeps the
	// RequestedAt/ReceivedAt of the request that opened it.
	Watch(w ChatWatch)
	// Active is every watch still open at now (expired ones are dropped).
	Active(now time.Time) []ChatWatch
	// DropAll forgets every watch (no phone is linked any more).
	DropAll()
}

type chatKey struct {
	session          int64
	agent, toolUseID string
}

// ChatWatchRegistry is the hub's ChatWatches.
type ChatWatchRegistry struct {
	mu      sync.Mutex
	watches map[chatKey]ChatWatch
}

// NewChatWatchRegistry is an empty registry.
func NewChatWatchRegistry() *ChatWatchRegistry {
	return &ChatWatchRegistry{watches: map[chatKey]ChatWatch{}}
}

// Watch implements ChatWatches.
func (r *ChatWatchRegistry) Watch(w ChatWatch) {
	r.mu.Lock()
	defer r.mu.Unlock()
	k := chatKey{w.SessionID, w.AgentID, w.ToolUseID}
	cur, ok := r.watches[k]
	switch {
	case !ok, !w.ReceivedAt.IsZero() && !cur.Expires.After(w.ReceivedAt):
		// New, or the old one ended before this request: it opens a watch.
		r.watches[k] = w
	case w.Expires.After(cur.Expires):
		cur.Expires = w.Expires
		r.watches[k] = cur
	}
}

// Active implements ChatWatches.
func (r *ChatWatchRegistry) Active(now time.Time) []ChatWatch {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]ChatWatch, 0, len(r.watches))
	for k, w := range r.watches {
		if !w.Expires.After(now) {
			delete(r.watches, k)
			continue
		}
		out = append(out, w)
	}
	return out
}

// DropAll implements ChatWatches.
func (r *ChatWatchRegistry) DropAll() {
	r.mu.Lock()
	defer r.mu.Unlock()
	clear(r.watches)
}

// sessionChatRequest is `session_chat_request` (entity the session id,
// params {session_id?, subagent_id?, tool_use_id?, last_open?}: the
// subagent's two ids come together or not at all; session_id, when sent,
// must be the entity; last_open is the phone's previous open's timing,
// logged by the session_chat source and dropped when malformed, never a
// refusal).
// Opens or extends the 5-minute watch of the session's chat (or one
// subagent's), counted from when the phone asked: a request older than the
// watch applies without one. Idempotent: a re-run only extends the watch.
// Needs no grant: reading is what the phone's link already allows. A session
// outside the published window fails not_found with the message
// unknown_session. The result is {}; the chat reaches the phone through the
// session_chat slice.
func (h *Handlers) sessionChatRequest(ctx context.Context, r actions.Request) actions.Outcome {
	return h.withRequestTimeout(ctx, "session_chat_request", chatTimeoutMessage, func(ctx context.Context) actions.Outcome {
		return h.applySessionChatRequest(ctx, r)
	})
}

func (h *Handlers) applySessionChatRequest(ctx context.Context, r actions.Request) actions.Outcome {
	sessionID, ok := entityID(r)
	if !ok {
		return failed(reasonInvalidParams, "session_chat_request needs a session id")
	}
	if !isNull(r, "session_id") {
		if v, ok := intParam(r, "session_id"); !ok || v != sessionID {
			return failed(reasonInvalidParams, "session_id does not match the session")
		}
	}
	agentID, ok := optionalText(r, "subagent_id")
	if !ok {
		return failed(reasonInvalidParams, "subagent_id must be a text")
	}
	toolUseID, ok := optionalText(r, "tool_use_id")
	if !ok {
		return failed(reasonInvalidParams, "tool_use_id must be a text")
	}
	if (agentID == "") != (toolUseID == "") {
		return failed(reasonInvalidParams, "subagent_id and tool_use_id come together")
	}
	lastOpen, malformed := lastOpenParam(r)
	if malformed != "" {
		h.dropLastOpen(malformed)
	}
	known := false
	if h.d.Windows != nil {
		var err error
		if known, err = h.d.Windows.Published(ctx, sessionID); err != nil {
			return writeFailed("session_chat_request: reading the published sessions", err, sessionUnreadableMessage)
		}
	}
	if !known {
		// No watch, so no open line: the phone sent these numbers once.
		if lastOpen != nil {
			log.Print(LastOpenLine + lastOpen.Fields())
		}
		return failed(reasonNotFound, chatUnknownSession)
	}
	// The watch counts from when the phone asked, not from when the relay
	// got to the record. A phone clock ahead of the Mac (negative age) still
	// gets a full watch; a request older than the watch opens none.
	now := h.d.Clock()
	age := now.Sub(r.Action.CreatedAt.Time)
	if age >= ChatWatchLength || h.d.ChatWatches == nil {
		// No watch, so no open line: the phone sent these numbers once.
		if lastOpen != nil {
			log.Print(LastOpenLine + lastOpen.Fields())
		}
		return applied(nil)
	}
	// The timing starts at the dispatcher's receipt, before this handler's
	// own database work.
	received := r.ReceivedAt
	if received.IsZero() {
		received = now
	}
	remaining := min(ChatWatchLength, ChatWatchLength-age)
	h.d.ChatWatches.Watch(ChatWatch{SessionID: sessionID, AgentID: agentID, ToolUseID: toolUseID, Expires: now.Add(remaining),
		RequestedAt: r.Action.CreatedAt.Time, ReceivedAt: received, LastOpen: lastOpen})
	return applied(nil)
}

// optionalText is params[name] as a non-empty text, "" when missing or null;
// ok is false for any other value.
func optionalText(r actions.Request, name string) (string, bool) {
	if isNull(r, name) {
		return "", true
	}
	var v string
	if err := json.Unmarshal(r.Action.Params[name], &v); err != nil || v == "" {
		return "", false
	}
	return v, true
}

// withRequestTimeout is withTimeout with the request handlers' shorter
// deadline (10 s, or the Deps' Timeout when a test set a shorter one).
func (h *Handlers) withRequestTimeout(ctx context.Context, name, msg string, work func(context.Context) actions.Outcome) actions.Outcome {
	ctx, cancel := context.WithTimeout(ctx, min(requestTimeout, h.d.Timeout))
	defer cancel()
	return h.withTimeout(ctx, name, msg, work)
}
