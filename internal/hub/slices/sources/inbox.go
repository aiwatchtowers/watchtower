package sources

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"watchtower/internal/hub/secure"
	"watchtower/internal/hub/slices"
	"watchtower/internal/hub/slices/sources/inboxlegacy"
	"watchtower/internal/hub/wire"
	"watchtower/internal/inboxfeed"
	"watchtower/internal/tower/api"
)

// PhoneInboxLimit is the cards the phone's feed keeps (inbox.feed's Limit:
// Needs approval and Waiting for me first, then the rest newest first).
const PhoneInboxLimit = 300

// PhoneBriefDays is how many past Morning brief days the phone opens from
// its own inbox_brief_day records: the first History rows of the root brief
// card. The older ones show their title only.
const PhoneBriefDays = 7

// shortBriefClip is the most bytes a text of the short brief keeps on a card
// over the record budget.
const shortBriefClip = 256

// inboxRecordBudget is the most a card's payload may be: the envelope cap
// less its header, signature and padding.
const inboxRecordBudget = secure.MaxEnvelopeBytes - 4096

// inboxFeedReuse is how long one build serves the other kinds: the kinds of
// one cycle, never a later retry.
const inboxFeedReuse = 5 * time.Second

// briefDaysMaxAge is the oldest the remembered inbox_brief_day items may be
// served at: the safety net for an edit nothing reported (no change watch),
// shown within about this age plus one full-diff period
// (slices.FullDiffEvery).
const briefDaysMaxAge = 10 * time.Minute

// briefDaysSoftAge is how long remembered brief days still serve after a
// soft nudge (PublishSoon: the change watch marks every database kind on any
// commit, so the daemon's own writes would void them every cycle). A Mac or
// other-process edit to a past day so shows on the phone within about this
// age plus up to one full-diff period (slices.FullDiffEvery); a hard nudge
// (an applied inbox_act) rebuilds at once.
const briefDaysSoftAge = 60 * time.Second

// fallbackTitleChars caps the title of a card published in its fallback
// form.
const fallbackTitleChars = 200

// InboxFeed builds the Inbox feed (inbox.feed) with o; the hub's is the
// daemon tower's own command, so the phone reads what the Mac reads.
type InboxFeed func(ctx context.Context, o inboxfeed.Options) (api.Feed, error)

// inboxFolderRecord is an inbox_folder record: the folder, how many of its
// cards PhoneInboxLimit left out and how many of those wait on the owner
// (Feed.More's entries for it, one per group, summed), and the ids of its
// cards in the feed's order. The replica keeps no publish order, so the
// phone lists a folder's cards by CardIDs; carrying the order here keeps
// card records order-free, so a new card changes only its own record and its
// folder's.
type inboxFolderRecord struct {
	api.Folder
	More        int `json:"more,omitempty"`
	MoreWaiting int `json:"more_waiting,omitempty"`
	// MoreWaitingOlder is the older part of MoreWaiting (Feed.More's
	// FolderMore.WaitingOlder entries for it, summed).
	MoreWaitingOlder int      `json:"more_waiting_older,omitempty"`
	CardIDs          []string `json:"card_ids"`
	// Setup and Folded are the feed's own (Feed.Setup, Feed.Folded), on the
	// root's record only: the feed has no record of its own on the phone.
	Setup  *api.FeedSetup `json:"setup,omitempty"`
	Folded int            `json:"folded,omitempty"`
}

// InboxSource is the phone Inbox (mobile Inbox spec §6): inbox_folder-<id>,
// one record per folder of the feed (hidden ones flagged, as the Mac's menu
// gets them; the phone's screen models hide them), inbox_card-<id>, one
// per card, from one feed built with Limit PhoneInboxLimit and Clip, and
// inbox_brief_day-<date>, the full day card of each of the root brief card's
// first PhoneBriefDays History dates (inbox.feed's Day request for each,
// narrowed to the brief card's folder; today's day is the root card, never
// repeated). A legacy card keeps its typed section (UTC stamps: the phone
// draws plan times in its own zone) and carries it as a block document too
// (inboxlegacy); one past the record budget drops the typed items and keeps
// the (capped) document. Any other card past the budget is published in a
// fallback form, never failing the kind; a day card takes the same path. The
// feed is built outside any write transaction, once per cycle for the three
// kinds; a failed build fails them all, which keep their last records (the
// publisher logs the error class), and a failed day build fails
// inbox_brief_day alone, whole, so no day leaves on a partial set. With no
// root brief card (no day left) inbox_brief_day is empty and its records go.
// now nil is time.Now.
func InboxSource(build InboxFeed, now func() time.Time) []slices.Source {
	if now == nil {
		now = time.Now
	}
	f := &inboxFeedCache{build: build, now: now, served: map[slices.Kind]bool{}}
	return []slices.Source{
		inboxKindSource{f, slices.KindInboxFolder}, inboxKindSource{f, slices.KindInboxCard},
		inboxKindSource{f, slices.KindInboxBriefDay},
	}
}

// inboxFeedCache shares one build between the kinds of a cycle: a kind
// that already took the cached feed, or a feed older than inboxFeedReuse,
// builds a new one.
type inboxFeedCache struct {
	build InboxFeed
	now   func() time.Time

	mu      sync.Mutex
	feed    *api.Feed
	builtAt time.Time
	served  map[slices.Kind]bool

	days briefDaysMemo
}

// briefDaysMemo is the last inbox_brief_day items and what they were built
// for: a cycle serves them again without a Day build while the key holds,
// no hard nudge came since the build began, no soft one either once they
// are briefDaysSoftAge old, and they are younger than briefDaysMaxAge. A
// failed or incomplete build is not kept.
type briefDaysMemo struct {
	// hard and soft count the nudges (forgetBriefDays); a build remembers
	// both as they were when it began, so a nudge during the build counts
	// against its result: a hard one voids it, a soft one once it is
	// briefDaysSoftAge old. Neither is ever lost: the count stays moved
	// until a build begins after it.
	hard, soft atomic.Uint64

	mu                   sync.Mutex
	key                  string
	builtAt              time.Time
	builtHard, builtSoft uint64
	items                []slices.Item
}

// forgetBriefDays counts a nudge against the remembered brief days: hard
// voids them, soft once they are briefDaysSoftAge old. It never blocks (a
// build may hold the memo's lock).
func (c *inboxFeedCache) forgetBriefDays(hard bool) {
	if hard {
		c.days.hard.Add(1)
	} else {
		c.days.soft.Add(1)
	}
}

// take is the cycle's feed for k and the moment it was built at.
func (c *inboxFeedCache) take(ctx context.Context, k slices.Kind) (*api.Feed, time.Time, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if age := now.Sub(c.builtAt); c.feed == nil || c.served[k] || age < 0 || age > inboxFeedReuse {
		c.feed, c.served = nil, map[slices.Kind]bool{}
		// OmitMacOnly: the phone has no journal pane, and the card must not
		// take a slot under the limit.
		feed, err := c.build(ctx, inboxfeed.Options{Limit: PhoneInboxLimit, Clip: true, OmitMacOnly: true, Now: now})
		if err != nil {
			return nil, time.Time{}, err
		}
		c.feed, c.builtAt = &feed, now
	}
	c.served[k] = true
	return c.feed, c.builtAt, nil
}

type inboxKindSource struct {
	c    *inboxFeedCache
	kind slices.Kind
}

func (s inboxKindSource) Kind() slices.Kind { return s.kind }

// Nudged is the publisher's word that the kind is being marked dirty: hard
// for an applied action (PublishNow), soft for a database commit the change
// watch saw or a republish (PublishSoon). Every Inbox kind is nudged
// together, and any of them counts against the brief days.
func (s inboxKindSource) Nudged(hard bool) { s.c.forgetBriefDays(hard) }

func (s inboxKindSource) Items(ctx context.Context) ([]slices.Item, error) {
	feed, at, err := s.c.take(ctx, s.kind)
	if err != nil {
		return nil, err
	}
	switch s.kind {
	case slices.KindInboxFolder:
		return folderItems(feed)
	case slices.KindInboxBriefDay:
		return s.c.briefDayItems(ctx, feed, at)
	default:
		return cardItems(feed)
	}
}

// briefDayItems are the inbox_brief_day records under root, the cycle's
// root feed built at at: the remembered items while their key (at's date and
// the History rows they cover) holds and the nudges since their build began
// allow (briefDaysMemo), else one Day build per date. A
// date gone between the two reads is left out and that result is not kept;
// a failed build fails the kind and forgets the memo, so the next cycle
// builds again.
func (c *inboxFeedCache) briefDayItems(ctx context.Context, root *api.Feed, at time.Time) ([]slices.Item, error) {
	m := &c.days
	m.mu.Lock()
	defer m.mu.Unlock()
	brief, ok := rootBriefCard(root)
	if !ok {
		m.key, m.items = "", nil
		return []slices.Item{}, nil
	}
	history := brief.Legacy.History
	history = history[:min(len(history), PhoneBriefDays)]
	key := briefDaysKey(at, brief, history)
	hard, soft := m.hard.Load(), m.soft.Load()
	age := at.Sub(m.builtAt)
	fresh := age >= 0 && age < briefDaysMaxAge && (m.builtSoft == soft || age < briefDaysSoftAge)
	if m.items != nil && m.key == key && m.builtHard == hard && fresh {
		return cloneItems(m.items), nil
	}
	m.key, m.items = "", nil
	items, err := buildBriefDays(ctx, c.build, brief.FolderID, history, at)
	if err != nil {
		return nil, err
	}
	if len(items) == len(history) {
		// A nudge during the build moved its count past the one kept here:
		// it counts against these items.
		m.key, m.builtAt, m.builtHard, m.builtSoft, m.items = key, at, hard, soft, items
	}
	return cloneItems(items), nil
}

// buildBriefDays is one Day build per History date, narrowed to the brief
// card's folder. The tower reads at its own clock and zone (towerInboxFeed
// sends no Now and no TZ), as for the root feed, so the days agree with the
// root card's History; Now is at for a builder that reads it.
func buildBriefDays(ctx context.Context, build InboxFeed, folder int64, history []api.BriefDay, at time.Time) ([]slices.Item, error) {
	var dates []string
	cards := make([]api.Card, 0, len(history))
	for _, h := range history {
		feed, err := build(ctx, inboxfeed.Options{Folder: &folder, Clip: true, OmitMacOnly: true, Day: h.Date, Now: at})
		if err != nil {
			return nil, fmt.Errorf("hub slices: inbox brief day %s: %w", h.Date, err)
		}
		id := inboxfeed.BriefCardID(h.Date)
		for _, c := range feed.Cards {
			if c.ID == id {
				cards = append(cards, c)
				dates = append(dates, h.Date)
				break
			}
		}
	}
	items, err := cardItems(&api.Feed{Cards: cards})
	if err != nil {
		return nil, err
	}
	for i := range items {
		items[i].ID = dates[i]
	}
	return items, nil
}

// briefDaysKey is what the brief days were built for: at's date (the
// hub's clock, the tower's zone in the daemon), the brief card's folder and
// each History row's date, read flag, stamp and title.
func briefDaysKey(at time.Time, brief api.Card, history []api.BriefDay) string {
	var b strings.Builder
	b.WriteString(at.Format("2006-01-02"))
	b.WriteString("|" + strconv.FormatInt(brief.FolderID, 10))
	for _, h := range history {
		b.WriteString("|" + h.Date + ":" + strconv.FormatBool(h.Unread) + ":" + h.Stamp + ":" + h.Title)
	}
	return b.String()
}

// cloneItems copies items and their payloads: the publisher owns what Items
// returns, the memo keeps its own.
func cloneItems(items []slices.Item) []slices.Item {
	out := make([]slices.Item, len(items))
	for i, it := range items {
		it.Payload = bytes.Clone(it.Payload)
		out[i] = it
	}
	return out
}

// rootBriefCard is the feed's Morning brief card: the root one (a root
// feed lists no other day).
func rootBriefCard(feed *api.Feed) (api.Card, bool) {
	for _, c := range feed.Cards {
		if c.Legacy != nil && c.Legacy.Kind == api.LegacyMorningBrief {
			return c, true
		}
	}
	return api.Card{}, false
}

func folderItems(feed *api.Feed) ([]slices.Item, error) {
	// A folder may have one More entry per group (the earlier fold's and
	// Limit's): its record carries their sum.
	more, waiting, older := map[int64]int{}, map[int64]int{}, map[int64]int{}
	for _, m := range feed.More {
		more[m.FolderID] += m.Count
		waiting[m.FolderID] += m.Waiting
		older[m.FolderID] += m.WaitingOlder
	}
	ids := map[int64][]string{}
	for _, c := range feed.Cards {
		ids[c.FolderID] = append(ids[c.FolderID], c.ID)
	}
	out := make([]slices.Item, 0, len(feed.Folders))
	for _, f := range feed.Folders {
		cardIDs := ids[f.ID]
		if cardIDs == nil {
			cardIDs = []string{}
		}
		rec := inboxFolderRecord{Folder: f, More: more[f.ID], MoreWaiting: waiting[f.ID],
			MoreWaitingOlder: older[f.ID], CardIDs: cardIDs}
		if f.Kind == api.FolderRoot {
			rec.Setup, rec.Folded = feed.Setup, feed.Folded
		}
		payload, err := wire.Marshal(rec)
		if err != nil {
			return nil, err
		}
		out = append(out, slices.Item{ID: strconv.FormatInt(f.ID, 10), Payload: payload})
	}
	return out, nil
}

func cardItems(feed *api.Feed) ([]slices.Item, error) {
	out := make([]slices.Item, 0, len(feed.Cards))
	for _, c := range feed.Cards {
		if c.Legacy != nil {
			c = projectLegacy(c)
		}
		payload, err := wire.Marshal(c)
		if err != nil {
			return nil, err
		}
		if len(payload) > inboxRecordBudget && c.Legacy != nil {
			// A long legacy list: its document (capped) stands alone, with
			// only the facts of the rows it draws (BoundFacts, clipped). The
			// brief's History page (at most 30 small rows) and its day title
			// stay: the phone opens the inbox_brief_day records from it. So
			// does its short brief, which the phone draws first.
			c.Legacy = &api.LegacySection{Kind: c.Legacy.Kind, Items: []api.LegacyItem{}, Attention: []api.LegacyAttention{},
				History: c.Legacy.History, HistoryMore: c.Legacy.HistoryMore, DayTitle: c.Legacy.DayTitle,
				Short: inboxfeed.ClipShortBrief(c.Legacy.Short, shortBriefClip)}
			if payload, err = wire.Marshal(c); err != nil {
				return nil, err
			}
		}
		if len(payload) > inboxRecordBudget {
			// One record over the envelope cap would fail the whole kind:
			// the card goes out in its fallback form instead.
			if payload, err = wire.Marshal(fallbackCard(c)); err != nil {
				return nil, err
			}
		}
		out = append(out, slices.Item{ID: c.ID, Payload: payload})
	}
	return out, nil
}

// projectLegacy is a legacy card as the phone gets it: its typed section
// and the section as a block document. A section that does not project
// carries one line sending the owner to the Mac (logged by class).
func projectLegacy(c api.Card) api.Card {
	if c.ID == inboxfeed.FoldedCardID {
		c.Blocks = inboxlegacy.Folded(c.Preview)
		return c
	}
	doc, err := inboxlegacy.Project(*c.Legacy)
	if err != nil {
		log.Printf("hub slices: an inbox legacy card was not projected (%s)", errClass(err))
		doc = inboxlegacy.Unprojected()
	}
	c.Blocks = doc
	c.RefFacts = inboxlegacy.BoundFacts(doc, c.RefFacts)
	return c
}

// fallbackCard is c too large to publish: its ids, place, time, waiting
// and group, its title clipped, and the too-large sentence as its body; a notice with no
// blocks, actions, approval or legacy section, so the phone sends the owner
// to the Mac.
func fallbackCard(c api.Card) api.Card {
	title := c.Title
	if utf8.RuneCountInString(title) > fallbackTitleChars {
		title = string([]rune(title)[:fallbackTitleChars-1]) + ellipsis
	}
	return api.Card{
		ID: c.ID, FolderID: c.FolderID, CardKind: api.CardNotice, Title: title,
		Preview: inboxfeed.TooLargeSentence, Body: inboxfeed.TooLargeSentence,
		Stamp: c.Stamp, Unread: c.Unread, Priority: c.Priority, Pinned: c.Pinned,
		Waiting: c.Waiting, Group: c.Group,
		ContentHash: c.ContentHash, Actions: []api.CardAction{}, RefFacts: []api.RefFacts{},
	}
}
