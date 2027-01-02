package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"runtime/debug"
	"sync"
	"time"

	"watchtower/internal/chatengine"
	"watchtower/internal/chatstore"
	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/secure"
	"watchtower/internal/hub/wire"
	"watchtower/internal/tools"
)

// The AI chat from the phone (iPhone chat spec §4.5; unified chat §6.4).
// The hub is an adapter: every chat_* kind is a call on the daemon's chat
// engine (chatengine.Engine), which alone writes the chat rows. Every kind
// needs the device's chat grant; chat_action_answer also needs its
// permissions grant. While the hub's chat is off (not on the relay, no
// engine, the organization's policy) every one is refused not_supported, so
// a stale phone never runs a turn over iCloud.

// Wire reasons of the chat kinds (the Kit's ChatActionReason).
const (
	reasonConversationBusy  = "conversation_busy"
	reasonAttachmentMissing = "attachment_missing"
	// reasonAttachmentUnsupported: a file the turn's provider cannot take
	// (a Watchman chat's tune_turn): the Kit's ActionReason
	// .attachmentUnsupported, a definitive refusal (text back, pills kept).
	reasonAttachmentUnsupported = "attachment_unsupported"
	reasonChanged               = "changed"
)

// MaxChatText is the most characters (runes) a chat_turn's text may carry.
const MaxChatText = 32000

// MaxChatSearchQuery is the most characters a chat_search (or
// chat_entity_search) query may carry.
const MaxChatSearchQuery = 200

// MaxChatEntityHits is the most hits a chat_entity_search answer carries.
const MaxChatEntityHits = 20

const (
	chatNotAllowedLead        = "This phone is not allowed to use chat"
	chatPermissionsLead       = "This phone is not allowed to answer the chat's actions"
	aiChatTimeoutMessage      = "Your Mac did not answer in time — check the chat there"
	chatGoneMessage           = "This chat no longer exists on your Mac"
	chatMessageGoneMessage    = "This message no longer exists on your Mac"
	chatBusyMessage           = "This chat is already answering. Wait for it or stop it."
	chatAttachmentGone        = "A file of this message is no longer on your Mac. Attach it again."
	chatAttachmentUnsupported = "This model can't take a file of this message"
	chatChangedMessage        = "The action changed — look again"
	chatSessionOnlyMessage    = "This runs only in its chat on the Mac"
	chatActionGoneMessage     = "This action no longer exists on your Mac"
	chatTurnEndedMessage      = "This answer has already ended"
	chatTextTooLongMessage    = "This message is over 32,000 characters"
	chatTurnInvalidMessage    = "Your Mac can't send this message as it is"
	chatHubStoppingMessage    = "Your Mac is stopping chat right now — try again in a moment"
	chatWriteFailedMessage    = "Your Mac could not save this"
	chatReadFailedMessage     = "Your Mac could not read this"
	chatUnavailableFallback   = "This Mac can't run chat"
)

// chatOffMessages are the not_supported messages, by the capability's off
// reason (wire.ChatOff*).
var chatOffMessages = map[string]string{
	wire.ChatOffNotRelay:   "Chat works over Relay. Switch this Mac to Relay to chat.",
	wire.ChatOffRunnerDown: "Chat can't run on your Mac right now",
	wire.ChatOffPolicy:     "Chat is turned off by your organization",
}

// ChatEngine is the daemon's chat engine as the chat kinds use it
// (*chatengine.Engine): every write of a chat row goes through it.
type ChatEngine interface {
	// Turn starts a turn and returns once its start transaction committed.
	Turn(ctx context.Context, req chatengine.TurnRequest) (chatstore.Started, error)
	// Cancel asks the turn's lease holder to stop.
	Cancel(conv int64, turnID string) (bool, error)
	NewConversation(ctx context.Context, projectID *int64, r *chatstore.Routing) (int64, error)
	Manage(ctx context.Context, r chatengine.ManageRequest) error
	SelectBranch(ctx context.Context, messageID int64) error
	MarkRead(ctx context.Context, conv, messageID int64) error
	ConversationExists(ctx context.Context, conv int64) (bool, error)
	ConversationAttachable(ctx context.Context, conv int64) (bool, error)
	AttachBytes(ctx context.Context, conv int64, name string, data []byte) (int64, error)
	EntitySearch(ctx context.Context, q string, kinds []string) ([]chatengine.EntityHit, error)
	SkillsList(ctx context.Context) ([]chatengine.SkillSummary, error)
}

// ChatRequests is the hub's register of what the phone asked of the chat
// (sources.ChatWatches, behind the wiring: handlers cannot import sources).
// at is when the phone asked; the register adds the request's length.
type ChatRequests interface {
	WatchFeed(conv int64, purpose string, at time.Time)
	// WatchTune is WatchFeed for an Inbox Tune chat's tune_feed record.
	WatchTune(conv int64, purpose string, at time.Time)
	RequestPage(conv, before int64, at time.Time)
	RequestSearch(query string, at time.Time)
}

// ChatDeps is the AI chat's side of the hub. Available says whether chat is
// on (the heartbeat's capabilities.chat) and why not; Engine (nil = none,
// Available is then off) runs the turns and writes every chat row; Tools
// approves the chat's actions and runs the ones no session runs (nil = a
// registry with no tools); FilesDir is <workspace>/chat_files, where an
// upload's sealed download waits while it is opened.
type ChatDeps struct {
	Available func() (on bool, reason string)
	Engine    ChatEngine
	Requests  ChatRequests
	Tools     *tools.Registry
	FilesDir  string
	// Spawn runs work after an answer on the hub's tracked background
	// (the hub's stop waits for it, bounded); false = the hub is stopping
	// and work did not start. nil = the handlers' own tracking (WaitChat).
	Spawn func(work func()) bool
	// Tune runs the Inbox Tune chat's turns (tuneKinds); nil = this hub
	// does not serve Tune and the tune_* kinds are refused not_supported.
	Tune TuneRunner
}

// chatKinds are the chat action kinds and their handlers.
func (h *Handlers) chatKinds() map[string]actions.Handler {
	return map[string]actions.Handler{
		"chat_new":           h.chatNew,
		"chat_turn":          h.chatTurn,
		"chat_cancel":        h.chatCancel,
		"chat_feed_request":  h.chatFeedRequest,
		"chat_page":          h.chatPage,
		"chat_search":        h.chatSearch,
		"chat_read":          h.chatRead,
		"chat_branch_select": h.chatBranchSelect,
		"chat_manage":        h.chatManage,
		"chat_action_answer": h.chatActionAnswer,
		"chat_entity_search": h.chatEntitySearch,
		"chat_skills_list":   h.chatSkillsList,
	}
}

// chatGate is every chat kind's first check: chat on, then the device's chat
// grant (and, with permissions, its permissions grant). A refusal is the
// outcome to answer.
func (h *Handlers) chatGate(device secure.ID, permissions bool) (*ChatDeps, *actions.Outcome) {
	c := h.d.Chat
	if c == nil || c.Available == nil {
		o := failed(reasonNotSupported, chatOffMessages[wire.ChatOffPolicy])
		return nil, &o
	}
	if on, reason := c.Available(); !on || c.Engine == nil {
		if on {
			reason = wire.ChatOffRunnerDown
		}
		msg, ok := chatOffMessages[reason]
		if !ok {
			msg = chatUnavailableFallback
		}
		o := failed(reasonNotSupported, msg)
		return nil, &o
	}
	d, linked, err := h.d.Store.Device(device.String())
	if err != nil {
		o := failed(reasonWriteFailed, chatWriteFailedMessage)
		return nil, &o
	}
	if !linked || !d.ChatAllowed {
		o := failed(reasonDeviceNotAllowed, h.chatAllowStep(chatNotAllowedLead, device, "chat"))
		return nil, &o
	}
	if permissions && !d.PermissionsAllowed {
		o := failed(reasonDeviceNotAllowed, h.chatAllowStep(chatPermissionsLead, device, "permissions"))
		return nil, &o
	}
	return c, nil
}

// chatAllowStep is a chat grant refusal: the Mac app's Settings → Mobile on
// a Mac hub, the `watchtower hub allow` line on a server hub.
func (h *Handlers) chatAllowStep(lead string, device secure.ID, grant string) string {
	if !h.d.ServerHost {
		return lead + macTypingAllowStep
	}
	return lead + serverAllowSteps(device, grant)
}

// chatAction runs a chat kind behind its gate with the handlers' deadline.
func (h *Handlers) chatAction(ctx context.Context, name string, r actions.Request, permissions bool,
	work func(context.Context, *ChatDeps) actions.Outcome,
) actions.Outcome {
	return h.withTimeout(ctx, name, aiChatTimeoutMessage, func(ctx context.Context) actions.Outcome {
		c, refused := h.chatGate(r.Device, permissions)
		if refused != nil {
			return *refused
		}
		return work(ctx, c)
	})
}

// chatAsync runs work after the action's answer (an approved action's
// apply): never cut by the pass, and tracked by the hub (ChatDeps.Spawn), so
// a stop waits for it rather than close the database under it; a panic is
// logged and contained. False: the hub is stopping and work did not start.
func (h *Handlers) chatAsync(name string, work func(context.Context)) bool {
	run := func() {
		defer func() {
			if p := recover(); p != nil {
				// The value's type and the stack, never the value (FILES-01:
				// it may carry content). The registry has no path that fails
				// a claimed row from outside it, so an apply that panicked
				// mid-run leaves its row `executing` for `watchtower actions
				// apply --force`.
				log.Printf("hub handlers: %s panicked (%T)\n%s", name, p, debug.Stack())
			}
		}()
		work(context.Background())
	}
	h.chatWork.add()
	if c := h.d.Chat; c != nil && c.Spawn != nil {
		ok := c.Spawn(func() { defer h.chatWork.done(); run() })
		if !ok {
			h.chatWork.done()
		}
		return ok
	}
	go func() {
		defer h.chatWork.done()
		run()
	}()
	return true
}

// WaitChat waits for the chat work started after an answer (tests).
func (h *Handlers) WaitChat() { h.chatWork.wait() }

// chatWork counts the chat work that runs (chatAsync). It is no
// sync.WaitGroup because work starts from idle at any time, also while a
// test waits: a Tune child that ended wakes the waiting messages from its
// reader, and a WaitGroup forbids an Add from zero next to a Wait.
type chatWork struct {
	mu sync.Mutex
	n  int
	// idle is closed when n is back at zero; nil while nobody waits.
	idle chan struct{}
}

func (w *chatWork) add() {
	w.mu.Lock()
	w.n++
	w.mu.Unlock()
}

func (w *chatWork) done() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.n--
	if w.n == 0 && w.idle != nil {
		close(w.idle)
		w.idle = nil
	}
}

// wait returns once no work runs, at once when none does.
func (w *chatWork) wait() {
	w.mu.Lock()
	if w.n == 0 {
		w.mu.Unlock()
		return
	}
	if w.idle == nil {
		w.idle = make(chan struct{})
	}
	idle := w.idle
	w.mu.Unlock()
	<-idle
}

// askedAt is when the phone asked: the action's created_at, never later
// than now (a phone clock ahead of the hub's counts from now).
func (h *Handlers) askedAt(r actions.Request) time.Time {
	now := h.d.Clock()
	if at := r.Action.CreatedAt.Time; !at.IsZero() && at.Before(now) {
		return at
	}
	return now
}

// chatRouting is params.routing: {mode auto|pinned, provider?, model?};
// nil when absent.
func chatRouting(r actions.Request) (*chatstore.Routing, bool) {
	if isNull(r, "routing") {
		return nil, true
	}
	var v struct {
		Mode     string `json:"mode"`
		Provider string `json:"provider"`
		Model    string `json:"model"`
	}
	if err := json.Unmarshal(r.Action.Params["routing"], &v); err != nil {
		return nil, false
	}
	switch v.Mode {
	case "auto":
		return &chatstore.Routing{Automatic: true}, true
	case "pinned":
		if v.Provider == "" {
			return nil, false
		}
		return &chatstore.Routing{Provider: v.Provider, Model: v.Model}, true
	}
	return nil, false
}

// errClass is a log line's error class: never an error's text (FILES-01).
func errClass(err error) string {
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, chatstore.ErrConversationGone):
		return "conversation_gone"
	}
	return "error"
}
