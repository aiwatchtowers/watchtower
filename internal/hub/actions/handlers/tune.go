package handlers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"watchtower/internal/chat"
	"watchtower/internal/chatstore"
	"watchtower/internal/db"
	"watchtower/internal/hub/actions"
	"watchtower/internal/policy"
	"watchtower/internal/tower"
	"watchtower/internal/tower/api"
)

// The Inbox Tune chat from the phone (inbox redesign spec, "Phone Tune over
// the hub", ask #1997). The phone's Tune sheet runs on the same embedded
// path as the Mac's Tune panel: each turn is one composed `watchtower ai
// query --persist --compose inbox_tuning` child the hub's TuneRunner
// spawns, which alone writes the turn's rows; the chat engine is not used.
// Every kind sits behind chatGate (chat on, the device's chat grant) and,
// when it names a conversation, acts only on a composed one
// (chatstore.ComposedContextTypes): tune_turn, tune_cancel and
// tune_feed_request serve the Watchman chat too, which watchman_chat_start
// opens (watchman_chat.go); tune_start is the Inbox's alone.

// Wire reason of a Tune Stop of a reply this phone did not start.
const reasonNotPermitted = "not_permitted"

const (
	tuneFullMessage       = "Your Mac is answering two Tune chats — try again in a moment"
	tuneStartFailed       = "Your Mac couldn't start this reply"
	tuneMacTurnMessage    = "This reply runs on the Mac — stop it there"
	tuneOtherPhoneMessage = "This reply was started from another phone — stop it there"
	tuneStillStarting     = "Your Mac is still starting this reply — check the chat in a moment"
	tuneStopUnknown       = "Your Mac could not stop this reply — check the chat there"
	tuneStoppingMessage   = "Your Mac is stopping Inbox Tune right now — try again in a moment"
	tuneNoRunnerMessage   = "Inbox Tune can't run on your Mac right now"
	composedFullMessage   = "Your Mac is answering two chats already — try again in a moment"
	composedStopMessage   = "Your Mac is stopping its chats right now — try again in a moment"
	// orchestratorPolicyMsg refuses the console chat's turns and taps under
	// any MobileSync but allowed (spec §6.6: the chat reads knowledge).
	orchestratorPolicyMsg = "Your organization turned the chat on iPhone off"
	// deviceUnlinkedMessage refuses a turn of a phone unlinked while it
	// waited: its next step is to link it again, not a grant.
	deviceUnlinkedMessage = "This iPhone is no longer linked to your tower — link it again to chat"
	// orchestratorWorkbenchGone is the tower's sentence for a gone
	// workbench (chatstore), for a console chat that left its workbench.
	orchestratorWorkbenchGone = "This workbench no longer exists."
	tuneNoFilesMessage        = "This chat takes no files"
	tuneTurnParamsMessage     = "tune_turn needs a conversation_id or the orchestrator's context_type and context_id, a text and a client_key"
)

// The hub's own Tune turn ids: hub-<client_key>.
const tuneTurnPrefix = "hub-"

// maxTuneClientKey bounds a client key: it rides argv as the turn id and
// names the tower request, so it is a UUID-like token (letters, digits,
// hyphens) of at most this many bytes.
const maxTuneClientKey = 64

// validTuneClientKey says whether key is such a token.
func validTuneClientKey(key string) bool {
	if key == "" || len(key) > maxTuneClientKey || key[0] == '-' {
		return false
	}
	for _, r := range key {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-') {
			return false
		}
	}
	return true
}

var (
	// ErrTuneFull: the runner already runs its most children.
	ErrTuneFull = errors.New("handlers: the Tune runner is full")
	// ErrTuneStopping: the hub is stopping and starts no child.
	ErrTuneStopping = errors.New("handlers: the Tune runner is stopping")
	// ErrTuneTurnRunning: a child of the same turn still runs (a resend
	// after an unknown answer); no second child is started.
	ErrTuneTurnRunning = errors.New("handlers: this Tune turn's child still runs")
	// ErrTuneNotAllowed: the turn's device has Chat off at the spawn (a
	// phone turn of the orchestrator chat); no child.
	ErrTuneNotAllowed = errors.New("handlers: this device may no longer chat")
	// ErrTuneUnlinked: the turn's device is no longer linked at the spawn;
	// no child.
	ErrTuneUnlinked = errors.New("handlers: this device is no longer linked")
)

// TuneTurn is one composed turn for the runner: its conversation, the
// conversation's context (an Inbox Tune chat's id is the folder it was started
// in, a Watchman chat's its target), its turn id, the
// owner's words (stdin only, never argv: CHAT-04) and the phone that sent
// it (only that phone may stop it). An orchestrator turn also carries when
// the phone sent it (SentAt: a turn queued over ten minutes reads only) and
// the grants the runner read from the device record right before the spawn
// (Grants, orchestrator.ParseAccess names; "" = unreadable, so no
// --turn-grants and the turn reads only).
type TuneTurn struct {
	ConversationID int64
	ContextType    string
	ContextID      string
	TurnID         string
	Text           string
	Device         string
	Grants         string
	SentAt         time.Time
	// AttachmentIDs are the pending files of a Watchman goal chat the
	// owner's message carries (ids only on the child's argv: CHAT-04).
	AttachmentIDs []int64
}

// maxTuneAttachments caps one turn's files: each is an argv flag.
const maxTuneAttachments = 32

// attachmentIDsParam is params' attachment_ids: nil when absent or null,
// ok false when it is no list of positive ids or too long.
func attachmentIDsParam(r actions.Request) ([]int64, bool) {
	if isNull(r, "attachment_ids") {
		return nil, true
	}
	var ids []int64
	if err := json.Unmarshal(r.Action.Params["attachment_ids"], &ids); err != nil || len(ids) > maxTuneAttachments {
		return nil, false
	}
	for _, id := range ids {
		if id <= 0 {
			return nil, false
		}
	}
	return ids, true
}

// TuneStart is how a child's start went, read from its events, never from
// its exit status (`ai query` reports a failure before the start as an
// error event and exits 0): Started with the owner row when it wrote
// `started`; Errored with the event's reason when an error came first;
// neither when it ended without a line.
type TuneStart struct {
	Started        bool
	OwnerMessageID int64
	Errored        bool
	Reason         string
	// Message is the child's error sentence; only attachment_unsupported's
	// reaches the phone (it names the file and why).
	Message string
}

// TuneRunner runs the hub's Tune children (hub.tuneRunner).
type TuneRunner interface {
	// Start spawns t's child and returns once it wrote `started` or an
	// error, or ended; the child keeps running past the answer.
	// ErrTuneFull, ErrTuneStopping or ErrTuneTurnRunning when none was
	// spawned.
	Start(ctx context.Context, t TuneTurn) (TuneStart, error)
	// Cancel sends SIGTERM to the hub's own child of turnID in conv when
	// device started it (a child not yet forked gets it right after). found
	// is false when the hub runs no such child; otherDevice is true (and
	// nothing is sent) when another phone did; err is a failed signal.
	Cancel(conv int64, turnID, device string) (found, otherDevice bool, err error)
	// HubTurn is the turn id of a started child of the hub's in conv and the
	// phone that sent it.
	HubTurn(conv int64) (turn, device string, ok bool)
	// Held says whether conv's turn lock is held, by any process.
	Held(conv int64) (bool, error)
}

// tuneKinds are the Inbox Tune kinds and their handlers, apart from
// chatKinds (relay_ops.json and the engine's op lists do not cover them).
func (h *Handlers) tuneKinds() map[string]actions.Handler {
	return map[string]actions.Handler{
		"tune_start":        h.tuneStart,
		"tune_turn":         h.tuneTurn,
		"tune_cancel":       h.tuneCancel,
		"tune_feed_request": h.tuneFeedRequest,
	}
}

// tuneAction runs a Tune kind behind chatGate with the handlers' deadline;
// a hub with chat but no Tune runner refuses not_supported.
func (h *Handlers) tuneAction(ctx context.Context, name string, r actions.Request,
	work func(context.Context, *ChatDeps) actions.Outcome,
) actions.Outcome {
	return h.tuneActionFirst(ctx, name, r, nil, work)
}

// tuneActionFirst is tuneAction with first (nil: none) run before chatGate,
// inside the same deadline: a refusal of first's wins over the gate's.
func (h *Handlers) tuneActionFirst(ctx context.Context, name string, r actions.Request,
	first func(context.Context) *actions.Outcome, work func(context.Context, *ChatDeps) actions.Outcome,
) actions.Outcome {
	return h.withTimeout(ctx, name, aiChatTimeoutMessage, func(ctx context.Context) actions.Outcome {
		if first != nil {
			if refused := first(ctx); refused != nil {
				return *refused
			}
		}
		c, refused := h.chatGate(r.Device, false)
		if refused != nil {
			return *refused
		}
		if c.Tune == nil {
			return failed(reasonNotSupported, tuneNoRunnerMessage)
		}
		return work(ctx, c)
	})
}

// tuneStart is `tune_start` (params {folder_id, new, client_key}): with new
// false the newest Tune chat of any folder (the Mac panel's rule), else — or
// with none — a new one in folder_id through the tower's chat.new, as the
// hub. A repeated client_key answers the first id: the tower's ledger keeps
// the chat.new answer by request id, the handlers keep the reuse answer for
// the hub's life. Result {conversation_id}.
func (h *Handlers) tuneStart(ctx context.Context, r actions.Request) actions.Outcome {
	return h.tuneAction(ctx, "tune_start", r, func(ctx context.Context, _ *ChatDeps) actions.Outcome {
		key, okKey := stringParam(r, "client_key")
		folder, okFolder := intParam(r, "folder_id")
		if !okKey || !validTuneClientKey(key) || !okFolder {
			return failed(reasonInvalidParams, "tune_start needs a folder_id and a client_key")
		}
		fresh := false
		if !isNull(r, "new") {
			v, ok := boolParam(r, "new")
			if !ok {
				return failed(reasonInvalidParams, "new must be true or false")
			}
			fresh = v
		}
		if id, ok := h.tuneStarted(key); ok {
			return applied(map[string]any{"conversation_id": id})
		}
		if !fresh {
			id, ok, err := newestTuneChat(ctx, h.d.DB)
			if err != nil {
				log.Printf("hub tune: reading the newest Tune chat failed (%s)", errClass(err))
				return failed(reasonWriteFailed, chatReadFailedMessage)
			}
			if ok {
				h.rememberTuneStart(key, id)
				return applied(map[string]any{"conversation_id": id})
			}
		}
		id, refused := h.newTuneChat(ctx, r, key, folder)
		if refused != nil {
			return *refused
		}
		h.rememberTuneStart(key, id)
		return applied(map[string]any{"conversation_id": id})
	})
}

// newTuneChat is chat.new of an Inbox Tune chat in folder, through the
// tower as the hub (the request id names the phone's client key); a refusal
// is write_failed with the tower's sentence.
func (h *Handlers) newTuneChat(ctx context.Context, r actions.Request, key string, folder int64) (int64, *actions.Outcome) {
	return h.towerChatNew(ctx, r, "tune-start-"+key,
		api.ChatContext{Type: chatstore.TuneContextType, ID: strconv.FormatInt(folder, 10)},
		func(api.RefusalCode) string { return reasonWriteFailed })
}

// towerChatNew is chat.new of a chat in chatContext through the tower as the
// hub, under requestID (the tower's ledger answers a repeat with the first
// id); a refusal answers refusedReason(code) with the tower's sentence.
func (h *Handlers) towerChatNew(ctx context.Context, r actions.Request, requestID string, chatContext api.ChatContext,
	refusedReason func(api.RefusalCode) string,
) (int64, *actions.Outcome) {
	refuse := func(reason, msg string) (int64, *actions.Outcome) {
		o := failed(reason, msg)
		return 0, &o
	}
	if h.d.Tower == nil {
		return refuse(reasonNotSupported, tuneNoRunnerMessage)
	}
	params, err := json.Marshal(api.ChatNewRequest{WriteParams: api.WriteParams{RequestID: requestID}, Context: &chatContext})
	if err != nil {
		return refuse(reasonWriteFailed, chatWriteFailedMessage)
	}
	resp := h.d.Tower.Call(ctx, api.Request{V: api.EnvelopeVersion, ID: r.RecordName, Command: "chat.new", Params: params},
		tower.Origin{Transport: "hub", Device: r.Device.String()})
	if resp.Status != api.StatusOK {
		if resp.Refusal != nil {
			return refuse(refusedReason(resp.Refusal.Code), resp.Refusal.Sentence)
		}
		log.Printf("hub tune: opening a %s chat failed (%s)", chatContext.Type, resp.Status)
		return refuse(reasonWriteFailed, chatWriteFailedMessage)
	}
	var out api.ChatNewResponse
	if err := json.Unmarshal(resp.Result, &out); err != nil || out.ConversationID <= 0 {
		return refuse(reasonWriteFailed, chatWriteFailedMessage)
	}
	return out.ConversationID, nil
}

func (h *Handlers) tuneStarted(key string) (int64, bool) {
	h.tuneMu.Lock()
	defer h.tuneMu.Unlock()
	id, ok := h.tuneStarts[key]
	return id, ok
}

func (h *Handlers) rememberTuneStart(key string, id int64) {
	h.tuneMu.Lock()
	defer h.tuneMu.Unlock()
	if h.tuneStarts == nil {
		h.tuneStarts = map[string]int64{}
	}
	if _, ok := h.tuneStarts[key]; !ok {
		h.tuneStarts[key] = id
	}
}

// tuneConversationLock is conv's in-process turn lock: tune_turn runs one
// at a time per conversation, so a resend waits for the first one's start.
func (h *Handlers) tuneConversationLock(conv int64) *sync.Mutex {
	h.tuneMu.Lock()
	defer h.tuneMu.Unlock()
	if h.tuneConvs == nil {
		h.tuneConvs = map[int64]*sync.Mutex{}
	}
	mu, ok := h.tuneConvs[conv]
	if !ok {
		mu = &sync.Mutex{}
		h.tuneConvs[conv] = mu
	}
	return mu
}

// tuneTurn is `tune_turn` (params {conversation_id | context_type +
// context_id, text, client_key, attachment_ids?}): a turn of turn id hub-<client_key> on the
// runner. The context form names the orchestrator's chat of a workbench
// only, made on first use through the tower's chat.new (one per workbench).
// A resend of the key is answered with the first turn (already: true);
// otherwise the child is spawned and the answer waits for its start, judged
// by its events (see tuneStartOutcome). Result {conversation_id, turn_id,
// owner_message_id, already}.
func (h *Handlers) tuneTurn(ctx context.Context, r actions.Request) actions.Outcome {
	first := func(ctx context.Context) *actions.Outcome { return h.orchestratorTurnRefused(ctx, r) }
	return h.tuneActionFirst(ctx, "tune_turn", r, first, func(ctx context.Context, c *ChatDeps) actions.Outcome {
		conv, okConv := intParam(r, "conversation_id")
		ctxType, okType := stringParam(r, "context_type")
		ctxID, okID := stringParam(r, "context_id")
		text, okText := stringParam(r, "text")
		key, okKey := stringParam(r, "client_key")
		files, okFiles := attachmentIDsParam(r)
		byContext := !isNull(r, "context_type") || !isNull(r, "context_id")
		switch {
		case !okKey || !validTuneClientKey(key):
			return failed(reasonInvalidParams, tuneTurnParamsMessage)
		case byContext && (!isNull(r, "conversation_id") || !okType || !okID):
			return failed(reasonInvalidParams, tuneTurnParamsMessage)
		case byContext && ctxType != db.OrchestratorContextType:
			return failed(reasonInvalidParams, "tune_turn takes a context only for the orchestrator chat")
		case !byContext && !okConv:
			return failed(reasonInvalidParams, tuneTurnParamsMessage)
		case !okText || (strings.TrimSpace(text) == "" && len(files) == 0):
			// A Watchman message may be files only (#3014 B3); a chat that
			// takes no files is refused below.
			return failed(reasonInvalidParams, chatTurnInvalidMessage)
		case utf8.RuneCountInString(text) > MaxChatText:
			return failed(reasonInvalidParams, chatTextTooLongMessage)
		case !okFiles:
			return failed(reasonInvalidParams, tuneTurnParamsMessage)
		case byContext && len(files) > 0:
			// A by-context turn may create the console chat, and files are
			// uploaded into a chat that exists: they ride a turn by its
			// conversation id only (#3014), refused here before the chat
			// is created.
			return failed(reasonInvalidParams, tuneNoFilesMessage)
		}
		var chatContext api.ChatContext
		if byContext {
			if refused := h.orchestratorRefused(); refused != nil {
				return *refused
			}
			var refused *actions.Outcome
			if conv, refused = h.newOrchestratorChat(ctx, r, key, ctxID); refused != nil {
				return *refused
			}
			chatContext = api.ChatContext{Type: ctxType, ID: ctxID}
		} else {
			var refused *actions.Outcome
			if chatContext, refused = h.tuneChat(ctx, conv); refused != nil {
				return *refused
			}
			if chatContext.Type == db.OrchestratorContextType {
				if refused := h.orchestratorRefused(); refused != nil {
					return *refused
				}
			}
		}
		if len(files) > 0 && !chatstore.TakesFiles(chatContext.Type) {
			return failed(reasonInvalidParams, tuneNoFilesMessage)
		}
		if strings.TrimSpace(text) == "" {
			// Files only: the owner row stores no text, as the main chat's.
			text = ""
		}
		turnID := tuneTurnPrefix + key
		mu := h.tuneConversationLock(conv)
		mu.Lock()
		defer mu.Unlock()
		if o, done := h.tuneTurnFound(ctx, conv, chatContext.Type, turnID, true, false); done {
			return o
		}
		// The wait for the start is bounded by the handlers' deadline only
		// to free the conversation's lock when a child is stuck before its
		// start: by then withTimeout has already answered outcome_unknown,
		// so this branch answers nothing new (a resend with the same key
		// finds the turn if it started after all).
		startCtx, cancel := context.WithTimeout(ctx, h.d.Timeout)
		defer cancel()
		st, err := c.Tune.Start(startCtx, TuneTurn{ConversationID: conv, ContextType: chatContext.Type, ContextID: chatContext.ID,
			TurnID: turnID, Text: text, Device: r.Device.String(), SentAt: r.Action.CreatedAt.Time, AttachmentIDs: files})
		switch {
		case errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled):
			return failed(reasonOutcomeUnknown, aiChatTimeoutMessage)
		case errors.Is(err, ErrTuneTurnRunning):
			if o, done := h.tuneTurnFound(ctx, conv, chatContext.Type, turnID, true, true); done {
				return o
			}
			return failed(reasonOutcomeUnknown, tuneStillStarting)
		case errors.Is(err, ErrTuneUnlinked):
			return failed(reasonDeviceNotAllowed, deviceUnlinkedMessage)
		case errors.Is(err, ErrTuneNotAllowed):
			return failed(reasonDeviceNotAllowed, h.chatAllowStep(chatNotAllowedLead, r.Device, "chat"))
		case errors.Is(err, ErrTuneFull):
			if chatContext.Type != chatstore.TuneContextType {
				return failed(reasonConversationBusy, composedFullMessage)
			}
			return failed(reasonConversationBusy, tuneFullMessage)
		case errors.Is(err, ErrTuneStopping):
			if chatContext.Type != chatstore.TuneContextType {
				return failed(reasonNotSupported, composedStopMessage)
			}
			return failed(reasonNotSupported, tuneStoppingMessage)
		case err != nil:
			log.Printf("hub tune: starting a turn of chat %d failed (%s)", conv, errClass(err))
			return failed(reasonWriteFailed, tuneStartFailed)
		}
		return h.tuneStartOutcome(ctx, conv, chatContext.Type, turnID, st)
	})
}

// orchestratorRefused refuses the console chat's phone writes (a turn, and
// every orchestrator.* row of watchman_act) under any MobileSync but allowed:
// the chat reads knowledge, which workbench_only keeps off the phone. It is
// read at the call, so a turn queued before the switch is refused too.
func (h *Handlers) orchestratorRefused() *actions.Outcome {
	if h.d.Policy == nil || h.d.Policy() == policy.MobileAllowed {
		return nil
	}
	o := failed(reasonNotSupported, orchestratorPolicyMsg)
	return &o
}

// newOrchestratorChat is chat.new of workbench rawID's console chat, through
// the tower as the hub: the tower answers the workbench's one chat (made on
// first use), so two first turns at once land in one conversation; a
// refusal (a gone workbench, a bad id) answers its code's reason with the
// tower's sentence (refusalReason). The tower's ledger keeps the first
// answer of the key, so a resend after a workbench merge moved that chat
// would land in the other workbench's: the answer is checked to still be
// rawID's console chat, else the workbench is gone (not_found).
func (h *Handlers) newOrchestratorChat(ctx context.Context, r actions.Request, key, rawID string) (int64, *actions.Outcome) {
	conv, refused := h.towerChatNew(ctx, r, "orchestrator-turn-"+key,
		api.ChatContext{Type: db.OrchestratorContextType, ID: rawID}, refusalReason)
	if refused != nil {
		return 0, refused
	}
	c, ok, err := tuneChatFolder(ctx, h.d.DB, conv)
	if err != nil {
		log.Printf("hub tune: reading chat %d failed (%s)", conv, errClass(err))
		o := failed(reasonWriteFailed, chatReadFailedMessage)
		return 0, &o
	}
	if !ok || c.Type != db.OrchestratorContextType || !sameID(c.ID, rawID) {
		o := failed(reasonNotFound, orchestratorWorkbenchGone)
		return 0, &o
	}
	return conv, nil
}

// sameID says whether a and b name one row id ("7" and "07" do).
func sameID(a, b string) bool {
	x, errA := strconv.ParseInt(a, 10, 64)
	y, errB := strconv.ParseInt(b, 10, 64)
	return errA == nil && errB == nil && x == y
}

// orchestratorTurnRefused is orchestratorRefused for a tune_turn of the
// console chat — its context form, or its conversation_id when that names
// one — read before chatGate (inside the handlers' deadline), so the
// policy's sentence wins over a hub with chat off or without a Tune runner
// (after a restart too). An unreadable
// chat is left to the turn's own reads.
func (h *Handlers) orchestratorTurnRefused(ctx context.Context, r actions.Request) *actions.Outcome {
	refused := h.orchestratorRefused()
	if refused == nil {
		return nil
	}
	if ctxType, ok := stringParam(r, "context_type"); ok {
		if ctxType == db.OrchestratorContextType {
			return refused
		}
		return nil
	}
	conv, ok := intParam(r, "conversation_id")
	if !ok || h.d.DB == nil {
		return nil
	}
	if c, found, err := tuneChatFolder(ctx, h.d.DB, conv); err == nil && found && c.Type == db.OrchestratorContextType {
		return refused
	}
	return nil
}

// tuneStartOutcome judges a child's start by its events: `started` is the
// turn. Without it the turn id is looked up first — a child can die after
// its start commit and before `started`, and a replacement hub's child can
// find an orphan's rows (turn_exists) or time out busy on an orphan that
// committed — so a row there is the turn (already when the child said its
// turn exists or was busy). Only with no row does the reason decide:
// conversation_busy, not_found, else write_failed.
func (h *Handlers) tuneStartOutcome(ctx context.Context, conv int64, ctxType, turnID string, st TuneStart) actions.Outcome {
	if st.Started {
		return tuneTurnApplied(conv, turnID, st.OwnerMessageID, false)
	}
	already := st.Errored && (st.Reason == chat.ReasonTurnExists || st.Reason == chat.ReasonConversationBusy)
	if o, done := h.tuneTurnFound(ctx, conv, ctxType, turnID, already, true); done {
		return o
	}
	switch {
	case st.Errored && st.Reason == chat.ReasonConversationBusy:
		return failed(reasonConversationBusy, chatBusyMessage)
	case st.Errored && st.Reason == chat.ReasonNotFound:
		return failed(reasonNotFound, chatGoneMessage)
	case st.Errored && st.Reason == chat.ReasonAttachmentMissing:
		return failed(reasonAttachmentMissing, chatAttachmentGone)
	case st.Errored && st.Reason == chat.ReasonAttachmentUnsupported:
		// A file the provider cannot take, refused before the child wrote
		// anything: the phone keeps the text and the pills.
		msg := st.Message
		if msg == "" {
			msg = chatAttachmentUnsupported
		}
		return failed(reasonAttachmentUnsupported, msg)
	}
	return failed(reasonWriteFailed, tuneStartFailed)
}

// tuneTurnFound answers turnID's turn when its owner row is in conv; done
// is false when it is not. A failed read answers write_failed before a
// child was spawned and outcome_unknown after (spawned: the child may have
// written its turn).
func (h *Handlers) tuneTurnFound(ctx context.Context, conv int64, ctxType, turnID string, already, spawned bool) (actions.Outcome, bool) {
	owner, ok, err := tuneTurnOwner(ctx, h.d.DB, conv, ctxType, turnID)
	if err != nil {
		log.Printf("hub tune: looking up a turn of chat %d failed (%s)", conv, errClass(err))
		if spawned {
			return failed(reasonOutcomeUnknown, aiChatTimeoutMessage), true
		}
		return failed(reasonWriteFailed, chatReadFailedMessage), true
	}
	if !ok {
		return actions.Outcome{}, false
	}
	return tuneTurnApplied(conv, turnID, owner, already), true
}

func tuneTurnApplied(conv int64, turnID string, owner int64, already bool) actions.Outcome {
	return applied(map[string]any{"conversation_id": conv, "turn_id": turnID, "owner_message_id": owner, "already": already})
}

// tuneCancel is `tune_cancel` (params {conversation_id, turn_id}): a Stop
// of the hub's own child of that turn, started from this phone (SIGTERM: its
// reply ends partial). v1: each device stops its own turns, so a reply
// another phone started, or one no hub child runs (the Mac's, a previous
// hub's), is not_permitted; a turn that no longer holds the conversation —
// ended, or followed by another hub turn — is already: true.
func (h *Handlers) tuneCancel(ctx context.Context, r actions.Request) actions.Outcome {
	return h.tuneAction(ctx, "tune_cancel", r, func(ctx context.Context, c *ChatDeps) actions.Outcome {
		conv, okConv := intParam(r, "conversation_id")
		turnID, okTurn := stringParam(r, "turn_id")
		if !okConv || !okTurn || turnID == "" {
			return failed(reasonInvalidParams, "tune_cancel needs a conversation_id and a turn_id")
		}
		if _, refused := h.tuneChat(ctx, conv); refused != nil {
			return *refused
		}
		switch found, other, err := c.Tune.Cancel(conv, turnID, r.Device.String()); {
		case found && other:
			return failed(reasonNotPermitted, tuneOtherPhoneMessage)
		case found && errors.Is(err, os.ErrProcessDone):
			// The child ended between the lookup and the signal: so did
			// its turn.
			return applied(map[string]any{"already": true})
		case found && err != nil:
			log.Printf("hub tune: stopping a turn of chat %d failed (%s)", conv, errClass(err))
			return failed(reasonOutcomeUnknown, tuneStopUnknown)
		case found:
			return applied(map[string]any{"already": false})
		}
		held, err := c.Tune.Held(conv)
		if err != nil {
			log.Printf("hub tune: reading the turn lock of chat %d failed (%s)", conv, errClass(err))
			return failed(reasonWriteFailed, chatReadFailedMessage)
		}
		if _, _, hub := c.Tune.HubTurn(conv); held && !hub {
			return failed(reasonNotPermitted, tuneMacTurnMessage)
		}
		return applied(map[string]any{"already": true})
	})
}

// tuneFeedRequest is `tune_feed_request` (params {conversation_id, purpose
// open|prefetch}; a missing purpose is open): watches the Tune chat's
// tune_feed record as chat_feed_request watches a chat's feed.
func (h *Handlers) tuneFeedRequest(ctx context.Context, r actions.Request) actions.Outcome {
	return h.tuneAction(ctx, "tune_feed_request", r, func(ctx context.Context, c *ChatDeps) actions.Outcome {
		conv, ok := intParam(r, "conversation_id")
		if !ok || conv <= 0 {
			return failed(reasonInvalidParams, "tune_feed_request needs a conversation_id")
		}
		purpose := "open"
		if !isNull(r, "purpose") {
			if purpose, ok = stringParam(r, "purpose"); !ok || (purpose != "open" && purpose != "prefetch") {
				return failed(reasonInvalidParams, "purpose must be open or prefetch")
			}
		}
		if _, refused := h.tuneChat(ctx, conv); refused != nil {
			return *refused
		}
		c.Requests.WatchTune(conv, purpose, h.askedAt(r))
		return applied(nil)
	})
}

// tuneChat is conv's context when its turns are composed; not_found when it
// is gone or is any other chat (a main chat never reaches the Tune path).
func (h *Handlers) tuneChat(ctx context.Context, conv int64) (api.ChatContext, *actions.Outcome) {
	c, ok, err := tuneChatFolder(ctx, h.d.DB, conv)
	if err != nil {
		log.Printf("hub tune: reading chat %d failed (%s)", conv, errClass(err))
		o := failed(reasonWriteFailed, chatReadFailedMessage)
		return c, &o
	}
	if !ok {
		o := failed(reasonNotFound, chatGoneMessage)
		return c, &o
	}
	return c, nil
}

// tuneChatFolder is the context of chat conv (an Inbox Tune chat's folder, a
// Watchman chat's target); ok is false when conv is gone or its turns are not
// composed.
func tuneChatFolder(ctx context.Context, d *db.DB, conv int64) (c api.ChatContext, ok bool, err error) {
	err = d.QueryRowContext(ctx, `SELECT COALESCE(context_type, ''), COALESCE(context_id, '') FROM chat_conversations WHERE id = ?`,
		conv).Scan(&c.Type, &c.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return c, false, nil
	}
	return c, err == nil && slices.Contains(chatstore.ComposedContextTypes, c.Type), err
}

// newestTuneChat is the newest Inbox Tune chat of any folder (the Mac
// panel's InboxTuningChatSurface.recent order).
func newestTuneChat(ctx context.Context, d *db.DB) (int64, bool, error) {
	var id int64
	err := d.QueryRowContext(ctx, `SELECT id FROM chat_conversations WHERE context_type = ?
		ORDER BY updated_at DESC, id DESC LIMIT 1`, chatstore.TuneContextType).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	return id, err == nil, err
}

// tuneTurnOwner is the owner row of turn turnID in conv; ok is false when
// none was committed. An orchestrator chat's turn is also found by its key
// (orchestrator_turns), which a Clear keeps: a resend after a Clear answers
// the first turn instead of running it again.
func tuneTurnOwner(ctx context.Context, d *db.DB, conv int64, ctxType, turnID string) (int64, bool, error) {
	var id int64
	err := d.QueryRowContext(ctx, `SELECT id FROM chat_messages WHERE conversation_id = ? AND turn_id = ? AND role = 'user'
		ORDER BY id LIMIT 1`, conv, turnID).Scan(&id)
	switch {
	case err == nil:
		return id, true, nil
	case !errors.Is(err, sql.ErrNoRows):
		return 0, false, err
	case ctxType != db.OrchestratorContextType:
		return 0, false, nil
	}
	rec, ok, err := db.OrchestratorTurn(d, conv, turnID)
	if err != nil || !ok {
		return 0, false, err
	}
	return rec.OwnerMessageID, true, nil
}
