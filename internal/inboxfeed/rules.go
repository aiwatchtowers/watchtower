package inboxfeed

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"

	"watchtower/internal/automations"
	"watchtower/internal/automations/blocks"
	"watchtower/internal/automations/builtin"
	"watchtower/internal/db"
	"watchtower/internal/inboxrules"
	"watchtower/internal/tower/api"
)

// The owner's Inbox rules in the feed (quiet start spec §1.4, INBOX-10). A
// writer stored each item's result (inbox_items.rule_action); this file only
// draws it: the card of the folded items, and Waiting for me's card kept
// true to the rules between two of its runs.

// defaultFoldedLimit is how many rows the folded card has when the request
// names no limit.
const defaultFoldedLimit = 200

// waitingOutputKey is the key of the shipped Waiting for me card.
const waitingOutputKey = "waiting"

// shownID is Waiting for me's automation while its own card shows, else 0.
func (w waitingForMe) shownID() int64 {
	if w.standIn || w.turnedOff {
		return 0
	}
	return w.automationID
}

// readRules reads the setup, the counts of what waits and what is folded,
// and the newest foldedLimit folded items. With Waiting for me turned off
// the Inbox lists no messages at all, so nothing is folded either (C22).
func (s *snapshot) readRules(ctx context.Context, tx *sql.Tx, foldedLimit int) error {
	var setup api.FeedSetup
	err := tx.QueryRowContext(ctx, `SELECT state, fresh_start, fresh_start_at, fresh_start_error FROM inbox_setup WHERE id = 1`).
		Scan(&setup.State, &setup.FreshStart, &setup.FreshStartAt, &setup.FreshStartError)
	switch {
	case err == nil:
		s.setup = &setup
	case errors.Is(err, sql.ErrNoRows):
		log.Print("inboxfeed: the inbox setup row is missing") // its migration writes it
	default:
		return fmt.Errorf("inboxfeed: reading the inbox setup: %w", err)
	}
	if s.waitingForMe.turnedOff {
		return nil
	}
	if setup.Waiting, s.folded, err = db.CountOpenInboxItemsTx(ctx, tx, s.now); err != nil {
		return fmt.Errorf("inboxfeed: %w", err)
	}
	if s.folded == 0 {
		return nil
	}
	if foldedLimit <= 0 {
		foldedLimit = defaultFoldedLimit
	}
	items, err := db.FoldedInboxItemsTx(ctx, tx, s.now, foldedLimit)
	if err != nil {
		return fmt.Errorf("inboxfeed: %w", err)
	}
	s.legacy.folded, err = messagesOf(ctx, tx, items, s.now)
	return err
}

// foldedCard is "Folded by your rules": msgs newest first, each with its
// rule's label; total counts the ones past msgs too. It waits for nothing
// and is never unread, nor are its rows.
func foldedCard(msgs []message, total int, folder int64, st refState) api.Card {
	items := make([]api.LegacyItem, 0, len(msgs))
	refs := make([]ref, 0, len(msgs))
	var at time.Time
	for _, m := range msgs {
		if m.Stamp.After(at) {
			at = m.Stamp
		}
		items = append(items, api.LegacyItem{RefKind: api.RefInboxItem, ID: m.ID, Title: m.Title, Subtitle: m.Source,
			Preview: m.WhyMatters, Stamp: formatStamp(m.Stamp), High: m.Priority == "high", Rule: m.Rule})
		refs = append(refs, ref{Kind: api.RefInboxItem, ID: m.ID})
	}
	card := legacyCard(FoldedCardID, folder, "Folded by your rules", "Mentions, DMs and replies",
		strconv.Itoa(total)+" folded", at, false, api.LegacySection{Kind: api.LegacyMessages, Items: items})
	card.RefFacts = st.refFacts(refs, nil)
	return card
}

// refreshWaiting keeps Waiting for me's cards true to the rules until their
// next run, which comes with the next sync:
//   - the shipped card that lacks an item it should list now, or cannot be
//     read, is shown as its next run will write it (C19), also when the owner
//     closed it: a write with new content opens a closed card too;
//   - any other one loses its folded rows and puts the raised ones first.
//
// The stored rows are not touched. A closed card that lacks nothing leaves.
func (s *snapshot) refreshWaiting(ctx context.Context, tx *sql.Tx, all []output) ([]output, error) {
	id := s.waitingForMe.shownID()
	if id == 0 || !slices.ContainsFunc(all, func(o output) bool { return o.AutomationID == id }) {
		return all, nil
	}
	open, err := db.OpenInboxItemsTx(ctx, tx, s.now, builtin.WaitingLimit)
	if err != nil {
		return nil, fmt.Errorf("inboxfeed: %w", err)
	}
	out := make([]output, 0, len(all))
	for _, o := range all {
		if o.AutomationID != id {
			out = append(out, o)
			continue
		}
		doc, err := blocks.Decode(o.BlocksJSON)
		if err != nil {
			log.Printf("inboxfeed: Waiting for me's card o%d cannot be read: %v", o.ID, err)
			doc = nil
		}
		shipped := !o.Overridden && o.Key == waitingOutputKey
		switch {
		case shipped && lacks(doc, open) && !(o.Closed && len(open) == 0):
			if err := s.rebuildWaiting(ctx, tx, &o, open); err != nil {
				return nil, err
			}
		case o.Closed:
			continue
		case doc != nil:
			if err := applyRules(ctx, tx, &o, doc); err != nil {
				return nil, err
			}
		}
		if shipped && len(refsOf(o.BlocksJSON)) == 0 {
			// "Nobody is waiting on you" is no news: a card the rules emptied
			// must not stay in the badge.
			o.Unread = false
		}
		out = append(out, o)
	}
	return out, nil
}

// keepDrawnWaiting stores the shipped Waiting for me card id, just closed,
// as the feed drew it: without its folded rows. The owner closed what they
// saw, so an item unfolded later is one the closed card lacks, and brings it
// back (lacks). The hash moves with the document: a later run that lists the
// item again is new content.
func keepDrawnWaiting(ctx context.Context, tx *sql.Tx, id int64) error {
	var o output
	var actionsJSON string
	err := tx.QueryRowContext(ctx, `SELECT o.id, o.title, o.body, o.priority, o.link, o.actions_json, o.blocks_json
		FROM automation_outputs o JOIN automations a ON a.id = o.automation_id
		WHERE o.id = ? AND o.output_key = '`+waitingOutputKey+`' AND a.builtin_id = '`+waitingForMeBuiltinID+`' AND a.overridden = 0`, id).
		Scan(&o.ID, &o.Title, &o.Body, &o.Priority, &o.Link, &actionsJSON, &o.BlocksJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inboxfeed: reading closed card o%d: %w", id, err)
	}
	doc, err := blocks.Decode(o.BlocksJSON)
	if err != nil || doc == nil {
		return nil //nolint:nilerr // an unreadable card is drawn anew whatever it holds (lacks)
	}
	stored := o.BlocksJSON
	if err := applyRules(ctx, tx, &o, doc); err != nil || o.BlocksJSON == stored {
		return err
	}
	if doc, err = blocks.Decode(o.BlocksJSON); err != nil {
		return fmt.Errorf("inboxfeed: closed card o%d: %w", id, err)
	}
	var actions []db.InboxAction
	if err := json.Unmarshal([]byte(actionsJSON), &actions); err != nil {
		return fmt.Errorf("inboxfeed: closed card o%d's buttons: %w", id, err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE automation_outputs SET blocks_json = ?, body = ?, content_hash = ? WHERE id = ?`,
		o.BlocksJSON, o.Body, blocks.ContentHash(o.Title, o.Body, doc, o.Priority, o.Link, actions), id); err != nil {
		return fmt.Errorf("inboxfeed: storing closed card o%d: %w", id, err)
	}
	return nil
}

// lacks reports whether doc, the shipped card's document, has no list or no
// row for one of open.
func lacks(doc *blocks.Document, open []db.OpenInboxItem) bool {
	if doc == nil {
		return true
	}
	if !slices.ContainsFunc(doc.Blocks, func(b blocks.Block) bool { return b.List != nil }) {
		return true
	}
	listed := inboxRowIDs(doc)
	return slices.ContainsFunc(open, func(it db.OpenInboxItem) bool { return !slices.Contains(listed, int64(it.ID)) })
}

// rebuildWaiting makes o the card the shipped recipe writes for open. The
// senders' names are read through tx: the feed holds the only connection.
func (s *snapshot) rebuildWaiting(ctx context.Context, tx *sql.Tx, o *output, open []db.OpenInboxItem) error {
	doc, err := builtin.WaitingDocument(open, s.now, func(mentions ...string) (map[string]string, error) {
		return db.InboxMentionSenderNamesTx(ctx, tx, mentions...)
	})
	if err != nil {
		return fmt.Errorf("inboxfeed: building Waiting for me's card: %w", err)
	}
	canonical, err := doc.Canonical()
	if err != nil {
		return fmt.Errorf("inboxfeed: encoding card o%d: %w", o.ID, err)
	}
	o.BlocksJSON, o.Body = string(canonical), blocks.PlainText(doc, automations.MaxOutputBodyBytes)
	o.Unwritten, o.Closed = true, false
	return nil
}

// applyRules takes the folded rows out of o's document (doc) and puts the
// raised ones first in their list. A document the rules do not touch keeps
// its stored bytes. A row button is pressed by its index in the stored
// document, so one with row buttons keeps its rows in place: only its body
// changes, and the rows' facts hide the folded ones (artifactCard).
func applyRules(ctx context.Context, tx *sql.Tx, o *output, doc *blocks.Document) error {
	actions, err := ruleActions(ctx, tx, doc)
	if err != nil || len(actions) == 0 {
		return err
	}
	changed, buttons := false, false
	next := blocks.Document{V: doc.V, Blocks: slices.Clone(doc.Blocks)}
	for i, b := range next.Blocks {
		if b.List == nil {
			continue
		}
		top, rest := []blocks.ListRow{}, []blocks.ListRow{}
		for _, r := range b.List.Rows {
			buttons = buttons || len(r.Actions) > 0
			action := ""
			if id, ok := inboxRow(r); ok {
				action = actions[id]
			}
			switch action {
			case inboxrules.ActionFold:
				changed = true
			case inboxrules.ActionTop:
				changed = changed || len(rest) > 0
				top = append(top, r)
			default:
				rest = append(rest, r)
			}
		}
		list := *b.List
		list.Rows = append(top, rest...)
		next.Blocks[i].List = &list
	}
	if !changed {
		return nil
	}
	o.Body = blocks.PlainText(next, automations.MaxOutputBodyBytes)
	if buttons {
		return nil
	}
	canonical, err := next.Canonical()
	if err != nil {
		return fmt.Errorf("inboxfeed: encoding card o%d: %w", o.ID, err)
	}
	o.BlocksJSON = string(canonical)
	return nil
}

// inboxRow is the inbox item row r stands for.
func inboxRow(r blocks.ListRow) (int64, bool) {
	if r.Ref == nil || r.Ref.Kind != blocks.RefInboxItem {
		return 0, false
	}
	return r.Ref.ID, true
}

// inboxRowIDs are the inbox items doc's rows stand for.
func inboxRowIDs(doc *blocks.Document) []int64 {
	var ids []int64
	for _, b := range doc.Blocks {
		if b.List == nil {
			continue
		}
		for _, r := range b.List.Rows {
			if id, ok := inboxRow(r); ok {
				ids = append(ids, id)
			}
		}
	}
	return ids
}

// ruleActions are the rule_action of the inbox items doc's rows name, the
// ones a rule decides only.
func ruleActions(ctx context.Context, tx *sql.Tx, doc *blocks.Document) (map[int64]string, error) {
	var ids []any
	for _, id := range inboxRowIDs(doc) {
		ids = append(ids, id)
	}
	out := map[int64]string{}
	if len(ids) == 0 {
		return out, nil
	}
	err := eachRow(ctx, tx, `SELECT id, rule_action FROM inbox_items WHERE rule_action != '' AND id IN (?`+
		strings.Repeat(",?", len(ids)-1)+`)`, ids, func(rows *sql.Rows) error {
		var id int64
		var action string
		if err := rows.Scan(&id, &action); err != nil {
			return err
		}
		out[id] = action
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("inboxfeed: reading the rules' results: %w", err)
	}
	return out, nil
}
