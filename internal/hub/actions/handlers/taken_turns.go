package handlers

import (
	"context"
	"errors"
	"log"
	"os"
	"strconv"
	"sync"
	"time"

	"watchtower/internal/chat"
	"watchtower/internal/chatstore"
	"watchtower/internal/db"
	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/wire"
)

// The messages of a Watchman goal chat the Mac takes from a phone at once and
// starts when the chat is free (spec 2026-12-29-watchman-manager 6.3). The
// writers of chat_taken_turns and who wins a race: internal/db/taken_turns.go.

// maxTakenTurns is how many messages wait in one chat: each costs a full turn.
const maxTakenTurns = 5

// maxTakenStarts is how many starts a message gets that end without a word.
const maxTakenStarts = 3

// takenHeldMax is how long the Mac may hold a message without aging it
// (orchestrator.PhoneTurnMaxAge): one held longer only reads.
const takenHeldMax = 30 * time.Minute

const takenFullMessage = "Five messages wait for Watchman already. Send this one later."

// The reasons a taken message goes back to its phone with. The phone shows
// them, so none carries an error's own text.
const (
	takenBackReason        = "taken back"
	takenGoalReachedReason = "goal reached"
	takenNoStartReason     = "couldn't start"
	takenChatOffReason     = "chat is off for this phone"
	takenFileGoneReason    = "a file is gone"
	takenFileUnfitReason   = "a file can't be used"
)

// takenDrain is the drain's state for the hub's life.
type takenDrain struct {
	pass sync.Mutex // one pass at a time

	mu       sync.Mutex
	starting map[int64]bool // the chats a start runs in
	// rested are the chats where a start or its result failed since the last
	// tick: no wake starts them again, so the tries are ticks apart.
	rested map[int64]bool
	// unanswered are the turns whose start ran out of time: one whose child
	// is gone by the next look counts as a failed start.
	unanswered map[string]bool
}

func (s *takenDrain) set(m *map[int64]bool, conv int64, on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if *m == nil {
		*m = map[int64]bool{}
	}
	if on {
		(*m)[conv] = true
	} else {
		delete(*m, conv)
	}
}

func (s *takenDrain) idle(conv int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.starting[conv] && !s.rested[conv]
}

func (s *takenDrain) timedOut(turnID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unanswered == nil {
		s.unanswered = map[string]bool{}
	}
	s.unanswered[turnID] = true
}

func (s *takenDrain) wasUnanswered(turnID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	was := s.unanswered[turnID]
	delete(s.unanswered, turnID)
	return was
}

// takeSend answers a Watchman goal chat's send. A text is stored and
// confirmed at once, and the drain starts it; so are files a chat that is not
// free gets. Files a free chat gets start here (direct), as the child checks
// them before it writes the message; done false asks for that start. The
// caller holds the conversation's tuneConversationLock.
func (h *Handlers) takeSend(ctx context.Context, c *ChatDeps, t db.TakenTurn, routing *chatstore.Routing) (o actions.Outcome, done bool) {
	if len(t.AttachmentIDs) > 0 {
		waiting, err := db.TakenTurns(ctx, h.d.DB, t.ConversationID)
		if err != nil {
			log.Printf("hub tune: reading the waiting messages of chat %d failed (%s)", t.ConversationID, errClass(err))
			return failed(reasonWriteFailed, chatReadFailedMessage), true
		}
		free := true
		for _, w := range waiting {
			free = free && w.Error != ""
		}
		if free {
			// An unreadable lock is no free chat: the message waits.
			held, err := c.Tune.Held(t.ConversationID)
			free = err == nil && !held
		}
		if free {
			return actions.Outcome{}, false
		}
	}
	return h.storeTaken(ctx, t, routing), true
}

// takenFound answers a resend of a message the Mac has already taken; done is
// false when it is not among them. It is read before the chat's rows: a
// message only ever moves from here to there, so one of the two reads sees it.
func (h *Handlers) takenFound(ctx context.Context, conv int64, turnID string) (o actions.Outcome, done bool) {
	_, found, err := db.TakenTurnByID(ctx, h.d.DB, conv, turnID)
	if err != nil {
		log.Printf("hub tune: looking up a waiting message of chat %d failed (%s)", conv, errClass(err))
		return failed(reasonWriteFailed, chatReadFailedMessage), true
	}
	if !found {
		return actions.Outcome{}, false
	}
	return tuneTurnApplied(conv, turnID, 0, true), true
}

// takenTextBytes is the size of a taken text in the chat's record.
func takenTextBytes(text string) int {
	b, _ := wire.Marshal(text) // a string always encodes
	return len(b)
}

// storeTaken stores t and wakes the drain, or refuses it when maxTakenTurns
// messages wait or their texts leave no room for it. The answer names no
// message row: there is none yet.
func (h *Handlers) storeTaken(ctx context.Context, t db.TakenTurn, routing *chatstore.Routing) actions.Outcome {
	size := takenTextBytes(t.Text)
	err := chatstore.TakeTurn(ctx, h.d.DB, t, routing, func(taken []db.TakenTurn) bool {
		n, total := 0, size
		for _, w := range taken {
			if w.Error == "" {
				n, total = n+1, total+takenTextBytes(w.Text)
			}
		}
		return n >= maxTakenTurns || total > chatstore.MaxTakenTextBytes
	})
	switch {
	case errors.Is(err, chatstore.ErrTooManyTaken):
		return failed(reasonConversationBusy, takenFullMessage)
	case errors.Is(err, chatstore.ErrAttachmentMissing):
		return failed(reasonAttachmentMissing, chatAttachmentGone)
	case errors.Is(err, chatstore.ErrConversationGone):
		return failed(reasonNotFound, chatGoneMessage)
	case err != nil:
		log.Printf("hub tune: taking a message of chat %d failed (%s)", t.ConversationID, errClass(err))
		return failed(reasonWriteFailed, chatWriteFailedMessage)
	}
	h.WakeTakenTurns()
	return tuneTurnApplied(t.ConversationID, t.TurnID, 0, false)
}

// DrainTakenTurns looks at every waiting message and starts the oldest of
// each free chat: the hub's start and its tick.
func (h *Handlers) DrainTakenTurns(ctx context.Context) {
	h.taken.mu.Lock()
	clear(h.taken.rested)
	h.taken.mu.Unlock()
	h.drainTaken(ctx)
}

// WakeTakenTurns is a drain in the background, now: a message was stored or a
// turn ended. The next tick does the work when the hub is stopping.
func (h *Handlers) WakeTakenTurns() { h.chatAsync("waiting messages", h.drainTaken) }

func (h *Handlers) drainTaken(ctx context.Context) {
	h.taken.pass.Lock()
	defer h.taken.pass.Unlock()
	c := h.d.Chat
	if c == nil || c.Available == nil || c.Tune == nil || h.d.DB == nil {
		return
	}
	waiting, err := db.WaitingTakenTurns(ctx, h.d.DB)
	if err != nil {
		log.Printf("hub tune: reading the waiting messages failed (%s)", errClass(err))
		return
	}
	var chats []int64
	byChat := map[int64][]db.TakenTurn{}
	for _, t := range waiting {
		if byChat[t.ConversationID] == nil {
			chats = append(chats, t.ConversationID)
		}
		byChat[t.ConversationID] = append(byChat[t.ConversationID], t)
	}
	for _, conv := range chats {
		h.drainChat(ctx, c, conv, byChat[conv])
	}
}

// drainChat judges conv's waiting messages, the oldest first: they go back
// when nothing of the goal is handed over any more (in a busy chat too), else
// the oldest starts when the chat is free.
func (h *Handlers) drainChat(ctx context.Context, c *ChatDeps, conv int64, waiting []db.TakenTurn) {
	goal, ended, coverErr := h.takenHandOver(ctx, conv)
	if coverErr == nil && ended != "" {
		for _, t := range waiting {
			switch unlinked, err := h.takenUnlinked(t.Device); {
			case err != nil:
				// It waits for the next pass: no other phone may get its text.
				log.Printf("hub tune: looking up the phone of a waiting message of chat %d failed (%s)", conv, errClass(err))
			case unlinked:
				h.deleteTakenOfDevice(ctx, t.Device)
			default:
				h.failTaken(ctx, t, ended)
			}
		}
		return
	}
	if on, _ := c.Available(); !on || !h.taken.idle(conv) {
		return
	}
	if held, err := c.Tune.Held(conv); err != nil || held {
		return
	}
	t := waiting[0]
	if c.Tune.Runs(conv, t.TurnID) {
		return
	}
	// A start that ran out of time has no child any more: what became of it is
	// in the chat, or it failed without a word.
	if h.taken.wasUnanswered(t.TurnID) {
		if !h.takenLeftover(ctx, t) {
			h.countTakenStart(ctx, t)
		}
		return
	}
	if coverErr != nil {
		log.Printf("hub tune: reading the hand-over of chat %d failed (%s)", conv, errClass(coverErr))
		h.countTakenStart(ctx, t)
		return
	}
	h.taken.set(&h.taken.starting, conv, true)
	if !h.chatAsync("a waiting message", func(ctx context.Context) {
		if h.startTaken(ctx, c, t, goal) {
			h.drainTaken(ctx)
		}
	}) {
		h.taken.set(&h.taken.starting, conv, false)
	}
}

// takenUnlinked reports that device is linked to this Mac no more.
func (h *Handlers) takenUnlinked(device string) (bool, error) {
	if h.d.Store == nil {
		return false, nil
	}
	_, linked, err := h.d.Store.Device(device)
	return err == nil && !linked, err
}

// deleteTakenOfDevice deletes every message of an unlinked phone; false when
// that could not be written.
func (h *Handlers) deleteTakenOfDevice(ctx context.Context, device string) bool {
	if err := db.DeleteTakenTurnsOfDevice(ctx, h.d.DB, device); err != nil {
		log.Printf("hub tune: deleting the messages of an unlinked phone failed (%s)", errClass(err))
		return false
	}
	h.nudgeTuneFeed()
	return true
}

// takenRevoked deletes the taken messages of a phone that was unlinked; one
// that only lost a grant keeps them. What fails here the drain does before it
// starts or returns one of them.
func (h *Handlers) takenRevoked(device string) {
	if h.d.DB == nil {
		return
	}
	unlinked, err := h.takenUnlinked(device)
	if err != nil {
		log.Printf("hub tune: looking up a revoked phone failed (%s)", errClass(err))
		return
	}
	if unlinked {
		ctx, cancel := context.WithTimeout(context.Background(), h.d.Timeout)
		defer cancel()
		h.deleteTakenOfDevice(ctx, device)
	}
}

// takenHandOver is conv's goal and, when nothing of it is handed to Watchman
// any more, the reason its messages go back with.
func (h *Handlers) takenHandOver(ctx context.Context, conv int64) (goal, ended string, err error) {
	chatContext, ok, err := tuneChatFolder(ctx, h.d.DB, conv)
	if err != nil {
		return "", "", err
	}
	if !ok {
		// The chat went with its messages since they were read.
		return "", takenBackReason, nil
	}
	target, err := strconv.ParseInt(chatContext.ID, 10, 64)
	if err != nil {
		return "", "", err
	}
	covered, err := db.WatchmanGoalCovered(ctx, h.d.DB, target)
	if err != nil || covered {
		return chatContext.ID, "", err
	}
	reached, err := db.WatchmanGoalReached(ctx, h.d.DB, target)
	if err != nil {
		return "", "", err
	}
	if reached {
		return chatContext.ID, takenGoalReachedReason, nil
	}
	return chatContext.ID, takenBackReason, nil
}

// startTaken starts t's child and judges how its start went; again asks for
// another pass, for the chat's next message.
func (h *Handlers) startTaken(ctx context.Context, c *ChatDeps, t db.TakenTurn, goal string) (again bool) {
	defer h.taken.set(&h.taken.starting, t.ConversationID, false)
	// The pass read t before this start had the chat: another start may have
	// ended in between, and t with it. From here on no other drain start of this chat runs.
	if now, found, err := db.TakenTurnByID(ctx, h.d.DB, t.ConversationID, t.TurnID); err != nil {
		log.Printf("hub tune: reading a waiting message of chat %d failed (%s)", t.ConversationID, errClass(err))
		return false // a later pass starts it
	} else if !found || now.Error != "" {
		return true
	}
	// Only the way to the Mac ages a message, up to takenHeldMax.
	sentAt := t.SentAt
	if held := h.d.Clock().Sub(t.TakenAt); held > 0 && held <= takenHeldMax {
		sentAt = sentAt.Add(held)
	}
	if h.takenLeftover(ctx, t) {
		return true
	}
	startCtx, cancel := context.WithTimeout(ctx, h.d.Timeout)
	defer cancel()
	st, err := c.Tune.Start(startCtx, TuneTurn{ConversationID: t.ConversationID, ContextType: db.WatchmanGoalContextType, ContextID: goal,
		TurnID: t.TurnID, Text: t.Text, Device: t.Device, SentAt: sentAt, AttachmentIDs: t.AttachmentIDs,
		Mode: TuneModeSend, TakenAt: t.TakenAt})
	switch {
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled):
		h.taken.timedOut(t.TurnID)
		return false
	case errors.Is(err, ErrTuneFull) || errors.Is(err, ErrTuneStopping) || errors.Is(err, ErrTuneTurnRunning):
		return false
	case errors.Is(err, ErrTuneUnlinked):
		return h.deleteTakenOfDevice(ctx, t.Device)
	case errors.Is(err, ErrTuneNotAllowed):
		return h.failTaken(ctx, t, takenChatOffReason)
	case err != nil:
		// The child could not be run: it wrote nothing and said nothing.
		log.Printf("hub tune: starting a waiting message of chat %d failed (%s)", t.ConversationID, errClass(err))
		return h.countTakenStart(ctx, t)
	case st.Started:
		return false // its transaction took the message; its end wakes the drain
	}
	if h.takenLeftover(ctx, t) {
		return true
	}
	if !st.Errored {
		return h.countTakenStart(ctx, t)
	}
	switch st.Reason {
	case chat.ReasonConversationBusy:
		return false
	case chat.ReasonTurnExists:
		// Its row could not be looked up or deleted just now: the next tick
		// does it.
		h.taken.set(&h.taken.rested, t.ConversationID, true)
		return false
	case chat.ReasonHandOverEnded, chat.ReasonTakenGone:
		return true // the next pass sees why
	case chat.ReasonTakenUnreadable:
		return h.countTakenStart(ctx, t)
	case chat.ReasonAttachmentMissing:
		return h.failTaken(ctx, t, takenFileGoneReason)
	case chat.ReasonAttachmentUnsupported:
		return h.failTaken(ctx, t, takenFileUnfitReason)
	}
	return h.failTaken(ctx, t, takenNoStartReason)
}

// takenLeftover deletes t when its turn is in the chat already.
func (h *Handlers) takenLeftover(ctx context.Context, t db.TakenTurn) bool {
	_, ok, err := tuneTurnOwner(ctx, h.d.DB, t.ConversationID, db.WatchmanGoalContextType, t.TurnID)
	if err == nil && ok {
		if err = db.DeleteTakenTurn(ctx, h.d.DB, t.TurnID); err == nil {
			h.nudgeTuneFeed()
			return true
		}
	}
	if err != nil {
		log.Printf("hub tune: looking up a waiting message's turn in chat %d failed (%s)", t.ConversationID, errClass(err))
	}
	return false
}

// failTaken ends t with reason when it still waits; its phone collects the
// text. False when that could not be written: the message waits on.
func (h *Handlers) failTaken(ctx context.Context, t db.TakenTurn, reason string) bool {
	done, err := db.FailTakenTurn(ctx, h.d.DB, t.TurnID, reason)
	if err != nil {
		log.Printf("hub tune: returning a waiting message of chat %d failed (%s)", t.ConversationID, errClass(err))
		h.taken.set(&h.taken.rested, t.ConversationID, true)
		return false
	}
	if done {
		h.nudgeTuneFeed()
	}
	return true
}

// countTakenStart counts a start of t that ended without a word; the last one
// ends the message. The chat rests until the next tick, except when t waits no
// more (gone is true): the owner stopped it, and the chat's next one may start.
func (h *Handlers) countTakenStart(ctx context.Context, t db.TakenTurn) (gone bool) {
	counted, err := db.CountFailedTakenStart(ctx, h.d.DB, t.TurnID, maxTakenStarts, takenNoStartReason)
	if err == nil && !counted {
		return true
	}
	h.taken.set(&h.taken.rested, t.ConversationID, true)
	if err != nil {
		log.Printf("hub tune: counting a failed start in chat %d failed (%s)", t.ConversationID, errClass(err))
		return false
	}
	h.nudgeTuneFeed()
	return false
}

// takenCancel is tune_cancel of a message the Mac has taken; done is false
// when the turn is the runner's to stop. The phone that sent a message
// deletes it: a failed one once its text is back in the phone's draft, and
// one that still waits, with waiting (Take back) or with a plain Stop, which
// also stops the child that prepares it. First the delete, then the chat: of
// a message the child wrote meanwhile a Take back says already: true, and a
// Stop ends its reply. To a Take back one that is nowhere answers as a
// deleted one, so a repeat after a lost answer is safe.
func (h *Handlers) takenCancel(ctx context.Context, c *ChatDeps, conv int64, ctxType, turnID, device string, waiting bool) (o actions.Outcome, done bool) {
	t, found, err := db.TakenTurnByID(ctx, h.d.DB, conv, turnID)
	if err != nil {
		log.Printf("hub tune: looking up a waiting message of chat %d failed (%s)", conv, errClass(err))
		return failed(reasonWriteFailed, chatReadFailedMessage), true
	}
	if found {
		if t.Device != device {
			return failed(reasonNotPermitted, tuneOtherPhoneMessage), true
		}
		deleted, err := db.DeleteTakenTurnOfSender(ctx, h.d.DB, conv, turnID, device)
		if err != nil {
			log.Printf("hub tune: deleting a waiting message of chat %d failed (%s)", conv, errClass(err))
			return failed(reasonWriteFailed, chatWriteFailedMessage), true
		}
		if deleted {
			if !waiting && t.Error == "" {
				// Without its row the child writes nothing, stopped or not.
				if _, _, err := c.Tune.Cancel(conv, turnID, device); err != nil && !errors.Is(err, os.ErrProcessDone) {
					log.Printf("hub tune: stopping the start of a waiting message of chat %d failed (%s)", conv, errClass(err))
				}
			}
			return applied(map[string]any{"already": false}), true
		}
	}
	if !waiting {
		return actions.Outcome{}, false
	}
	_, inChat, err := tuneTurnOwner(ctx, h.d.DB, conv, ctxType, turnID)
	if err != nil && !errors.Is(err, errTuneOwnerGone) {
		log.Printf("hub tune: looking up a turn of chat %d failed (%s)", conv, errClass(err))
		return failed(reasonWriteFailed, chatReadFailedMessage), true
	}
	return applied(map[string]any{"already": inChat || err != nil}), true
}

func (h *Handlers) nudgeTuneFeed() {
	if h.d.NudgeSlices != nil {
		h.d.NudgeSlices(nudgeNames("tune_cancel"))
	}
}
