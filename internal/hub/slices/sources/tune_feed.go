package sources

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/rivo/uniseg"

	"watchtower/internal/chatengine"
	"watchtower/internal/chatstore"
	"watchtower/internal/db"
	"watchtower/internal/fsutil"
	hubslices "watchtower/internal/hub/slices"
	"watchtower/internal/hub/wire"
	"watchtower/internal/inboxfeed"
)

// The tune_feed caps (inbox redesign spec, "Phone Tune over the hub"): the
// whole encoded record, the notice in bytes and the proposals kept.
const (
	MaxTuneFeedBytes = MaxChatFeedBytes
	MaxTuneNotice    = 2_000
	MaxTuneProposals = 50
	// MaxTuneProposalCards is how many of the newest pending proposals carry
	// their approval card (TuneProposal.Card).
	MaxTuneProposalCards = 10
)

// TuneTurns is the hub's Tune runner as the record reads it: the turn id
// of the hub's own started child in a conversation and the phone that sent
// it (that phone may stop it by that id) and that child's last save_error
// line while the hub lives.
type TuneTurns interface {
	HubTurn(conv int64) (turn, device string, ok bool)
	Notice(conv int64) string
}

// TuneFeedOptions wires the tune_feed source. Watches, Grant, Available and
// LockPath are required; Turns nil is no hub turns; Now nil is time.Now and
// must be the clock the handlers stamp the requests with.
type TuneFeedOptions struct {
	// Watches are the Tune sheet's requests (tune_feed_request), apart from
	// the main chat's.
	Watches *ChatWatches
	Grant   ChatGrant
	// Available is the hub's chat capability: while it is off the source
	// publishes nothing (the publisher deletes the records).
	Available func() bool
	// LockPath is a conversation's turn lock file (chatstore.TurnLockPathFor
	// of the hub's database).
	LockPath func(conv int64) (string, error)
	Turns    TuneTurns
	Now      func() time.Time
}

// TuneFeedSource is the `tune_feed` slice, record `tune_feed-<conversation
// id>`: a watched Inbox Tune chat as TuneFeedPayload, capped at
// MaxTuneFeedBytes. It is a database kind (ChangeTables' agent_actions
// entry): every commit of another process — a Mac turn's rows, a decision —
// republishes it, the runner nudges it on its child's events, and the chat
// timer on a lock or watch change. A conversation that is gone or is not a
// Tune chat is never published.
type TuneFeedSource struct {
	d *db.DB
	o TuneFeedOptions
}

// TuneFeed builds the tune_feed source over d.
func TuneFeed(d *db.DB, o TuneFeedOptions) *TuneFeedSource {
	if o.Now == nil {
		o.Now = time.Now
	}
	return &TuneFeedSource{d: d, o: o}
}

// Kind is "tune_feed".
func (s *TuneFeedSource) Kind() hubslices.Kind { return hubslices.KindTuneFeed }

// TuneFeedPayload is the tune_feed record: Feed in chat_feed's shape with
// full parts on every message; Running while the conversation's turn lock is
// held (any process); Stoppable while a turn of the hub's own runs, TurnID
// naming it (tune_cancel's turn_id: a phone reopening the sheet mid-reply
// can stop it) and StartedBy the phone that sent it (records go to every
// phone: only that one shows Stop, and the hub refuses any other's); the conversation's proposals; the hub child's last
// save_error line; More when older messages were left out.
type TuneFeedPayload struct {
	Feed      chatengine.Feed `json:"feed"`
	Running   bool            `json:"running"`
	Stoppable bool            `json:"stoppable"`
	TurnID    string          `json:"turn_id,omitempty"`
	StartedBy string          `json:"started_by,omitempty"`
	Proposals []TuneProposal  `json:"proposals"`
	Notice    string          `json:"notice,omitempty"`
	More      bool            `json:"more"`
	// Branches is chatengine.TuneFeed.Branches: the phone offers Edit,
	// Regenerate and the branch arrows only when it is set (#3014 D6b).
	Branches bool `json:"branches,omitempty"`
	// RunningMessageID is the reply the turn lock's holder writes
	// (chatengine.RunningReply on chatstore.TurnLockHolder), set only while
	// Running, once the holder named itself and wrote its reply: the phone marks only it live, so a stopped reply at the
	// end of the shown branch keeps its Stopped mark while another branch
	// streams (#3014 F-485-1). Omitted otherwise; an older tower never
	// sends it.
	RunningMessageID int64 `json:"running_message_id,omitempty"`
	// Routing and Models are chatengine.TuneFeed's: a Watchman goal chat's
	// model pick (auto | pinned with provider and model) and the models it
	// may pick, from providers that run a child (#3014 D-M5). The phone's
	// picker sends its choice as tune_turn's routing. Omitted for any other
	// chat; an older tower never sends them.
	Routing *chatengine.FeedRouting `json:"routing,omitempty"`
	Models  []chatengine.ChatModel  `json:"models,omitempty"`
	// Notes are chatengine.TuneFeed.Notes: the shown rows that are Watchman
	// notes or goal reports, which get no Regenerate or Retry on the phone.
	// Omitted when none; an older tower never sends it.
	Notes []int64 `json:"notes,omitempty"`
	// Taken are chatengine.TuneFeed.Taken: a Watchman goal chat's messages
	// the Mac holds, [] when none. Its presence tells the phone that this
	// Mac takes a message at once, so the phone queues nothing. Omitted for
	// any other chat; an older tower never sends it.
	Taken []chatengine.TakenMessage `json:"taken,omitzero"`
	// Checking says the turn lock's holder is a check-in of Watchman's own.
	Checking bool `json:"checking,omitempty"`
}

// TuneProposal is one of the conversation's proposals; a pending one among
// the newest MaxTuneProposalCards carries Card, its Needs approval card
// (inboxfeed.ProposalCards) encoded as inbox.feed encodes a card, in a
// string: the phone decodes the record with snake-case key conversion and
// the card with the tower interface's own keys (#2985). The phone draws it
// while its Inbox does not hold the card yet, so the proposal can be
// approved or declined in the chat that made it.
type TuneProposal struct {
	chatengine.TuneProposal
	Card string `json:"card,omitempty"`
}

// Items is one record per watched Tune chat, while chat is on and a phone
// holds the chat grant.
func (s *TuneFeedSource) Items(ctx context.Context) ([]hubslices.Item, error) {
	if s.o.Available == nil || !s.o.Available() {
		return nil, nil
	}
	ok, err := s.o.Grant()
	if err != nil {
		return nil, err
	}
	if !ok {
		s.o.Watches.DropAll()
		return nil, nil
	}
	var items []hubslices.Item
	for _, conv := range s.o.Watches.activeFeeds(s.o.Now()) {
		id := strconv.FormatInt(conv, 10)
		b, ok, err := s.record(ctx, conv)
		switch {
		case err != nil && ctx.Err() != nil:
			return nil, err
		case err != nil:
			// One chat's failure keeps its last record (the kind is tried
			// again); the other watched chats still publish.
			log.Printf("hub slices: the tune_feed record of chat %d not rebuilt (%s); the last one stays", conv, errClass(err))
			items = append(items, hubslices.Item{ID: id, Keep: true})
		case ok:
			items = append(items, hubslices.Item{ID: id, Payload: b})
		}
	}
	return items, nil
}

// record is one conversation's payload; ok is false when it is gone or is
// not a Tune chat (checked on every read, not only when it was watched).
func (s *TuneFeedSource) record(ctx context.Context, conv int64) ([]byte, bool, error) {
	f, err := chatengine.ReadTuneFeed(ctx, s.d, conv, MaxTuneProposals, s.o.Now())
	if errors.Is(err, chatstore.ErrConversationGone) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	proposals, err := s.proposals(ctx, f.Proposals)
	if err != nil {
		return nil, false, err
	}
	p := TuneFeedPayload{Feed: f.Feed, Proposals: proposals, More: f.Feed.HasMore, Branches: f.Branches,
		Routing: f.Routing, Models: f.Models, Notes: f.Notes, Taken: f.Taken}
	if p.Running, err = s.held(conv); err != nil {
		return nil, false, err
	}
	if s.o.Turns != nil {
		if turn, device, ok := s.o.Turns.HubTurn(conv); ok && p.Running {
			p.Stoppable, p.TurnID, p.StartedBy = true, turn, device
		}
		p.Notice = chatengine.ClipBytes(s.o.Turns.Notice(conv), MaxTuneNotice)
	}
	if p.Running {
		holder, err := s.holder(conv)
		if err != nil {
			return nil, false, err
		}
		p.Checking = strings.HasPrefix(holder, checkinTurnPrefix)
		if p.RunningMessageID, err = chatengine.RunningReply(ctx, s.d, conv, holder); err != nil {
			return nil, false, err
		}
	}
	b, err := encodeTuneFeed(p)
	return b, err == nil, err
}

// proposals are ps (oldest first) with the cards of the newest
// MaxTuneProposalCards pending ones.
func (s *TuneFeedSource) proposals(ctx context.Context, ps []chatengine.TuneProposal) ([]TuneProposal, error) {
	out := make([]TuneProposal, len(ps))
	var pending []int64
	for i := len(ps) - 1; i >= 0; i-- {
		out[i].TuneProposal = ps[i]
		if ps[i].Status == "pending" && len(pending) < MaxTuneProposalCards {
			pending = append(pending, ps[i].ActionID)
		}
	}
	cards, err := inboxfeed.ProposalCards(ctx, s.d, pending, s.o.Now())
	if err != nil {
		return nil, err
	}
	for i := range out {
		c, ok := cards[out[i].ActionID]
		if !ok {
			continue
		}
		b, err := json.Marshal(c)
		if err != nil {
			return nil, fmt.Errorf("the approval card of proposal %d: %w", out[i].ActionID, err)
		}
		out[i].Card = string(b)
	}
	return out, nil
}

// checkinTurnPrefix starts the turn id of a check-in (cmd/watchman_checkin.go).
const checkinTurnPrefix = "checkin-"

// holder is the turn id of conv's turn lock's holder
// (chatstore.TurnLockHolder), "" while it has not named itself.
func (s *TuneFeedSource) holder(conv int64) (string, error) {
	path, err := s.o.LockPath(conv)
	if err != nil {
		return "", fmt.Errorf("the turn lock of Tune chat %d: %w", conv, err)
	}
	return chatstore.TurnLockHolder(path)
}

// held reads conv's turn lock: running while any process holds it.
func (s *TuneFeedSource) held(conv int64) (bool, error) {
	path, err := s.o.LockPath(conv)
	if err != nil {
		return false, fmt.Errorf("the turn lock of Tune chat %d: %w", conv, err)
	}
	return fsutil.ProbeLockFile(path)
}

// encodeTuneFeed encodes p within MaxTuneFeedBytes, the whole record: the
// proposals' cards go first, oldest first (the Inbox's own record brings
// them too), then the oldest messages of the chat, never a taken one (more then true; the newest one
// always stays), then chat_feed's last resort on what is left — the largest
// text cut, then the largest steps cleared — then the title clipped by
// graphemes, the failed taken messages left out, oldest first, and at last
// the title clipped by bytes. A message that waits is never left out
// (chatstore.MaxTakenTextBytes holds them within the budget). An envelope that still does not fit is an
// error, never a record over the budget.
func encodeTuneFeed(p TuneFeedPayload) ([]byte, error) {
	p.Proposals = append([]TuneProposal(nil), p.Proposals...)
	b, err := wire.Marshal(p)
	for err == nil && len(b) > MaxTuneFeedBytes && dropOldestCard(p.Proposals) {
		b, err = wire.Marshal(p)
	}
	if err != nil || len(b) <= MaxTuneFeedBytes {
		return b, err
	}
	msgSizes, err := sizes(p.Feed.Messages)
	if err != nil {
		return nil, err
	}
	over, drop := len(b)-MaxTuneFeedBytes, 0
	for over > 0 && len(msgSizes)-drop > 1 {
		over -= msgSizes[drop] + 1
		drop++
	}
	if drop > 0 {
		p.Feed.Messages, p.More, p.Feed.HasMore = p.Feed.Messages[drop:], true, true
	}
	p.Feed.Messages = append([]chatengine.FeedMessage(nil), p.Feed.Messages...)
	for {
		b, err := wire.Marshal(p)
		if err != nil || len(b) <= MaxTuneFeedBytes {
			return b, err
		}
		switch over := len(b) - MaxTuneFeedBytes; {
		case shrinkLargestText(p.Feed.Messages, over):
		case clearSteps(p.Feed.Messages):
		case uniseg.GraphemeClusterCount(p.Feed.Conversation.Title) > maxChatLabel:
			p.Feed.Conversation.Title, _ = clipText(p.Feed.Conversation.Title, maxChatLabel)
		case slices.ContainsFunc(p.Taken, failedTaken):
			i := slices.IndexFunc(p.Taken, failedTaken)
			p.Taken = slices.Delete(slices.Clone(p.Taken), i, i+1) // never nil: the key stays
		case p.Feed.Conversation.Title != "":
			p.Feed.Conversation.Title = chatengine.ClipBytes(p.Feed.Conversation.Title, max(len(p.Feed.Conversation.Title)-over, 0))
		default:
			return nil, fmt.Errorf("the tune_feed record of chat %d is %d bytes with nothing left to cut", p.Feed.Conversation.ID, len(b))
		}
	}
}

func failedTaken(t chatengine.TakenMessage) bool { return t.Error != "" }

// dropOldestCard clears the oldest proposal card left; false when none is.
func dropOldestCard(ps []TuneProposal) bool {
	for i := range ps {
		if ps[i].Card != "" {
			ps[i].Card = ""
			return true
		}
	}
	return false
}
