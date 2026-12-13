package inboxfeed

import (
	"context"
	"reflect"
	"testing"

	"watchtower/internal/tower/api"
)

// watchmanProposalSeed is a Watchman chat's pending proposal (#2985):
// surface watchman, context watchman_goal, made by a phone's turn.
var watchmanProposalSeed = []string{`INSERT INTO agent_actions (id, tool, args_json, reason, status, created_at, surface,
		context_type, context_id, conversation_id, turn_id)
	VALUES (41, 'watchman_instruction_set', '{"scope":"session","ref_id":12,"text":"close finished sub-sessions"}',
		'Owner asks', 'pending', '2026-11-16T08:00:00Z', 'watchman', 'watchman_goal', '7', 3, 'hub-x')`,
	`INSERT INTO agent_actions (id, tool, args_json, status, surface, context_type, conversation_id)
	VALUES (42, 'watchman_agent_line', '{"session_id":12,"text":"wrap up"}', 'applied', 'watchman', 'watchman_goal', 3)`,
}

// The phone's feed (inbox.feed as the hub builds it) holds a Watchman
// chat's pending proposal in Needs approval, titled in the owner's words.
func TestPhoneFeedHoldsWatchmanProposal(t *testing.T) {
	feed := buildFeed(t, watchmanProposalSeed, Options{Limit: 300, Clip: true, OmitMacOnly: true})
	cards := folderCards(feed, api.FolderApprovals)
	if len(cards) != 1 || cards[0].ID != "a41" || cards[0].Approval == nil {
		t.Fatalf("Needs approval: %+v", cards)
	}
	if a := cards[0].Approval; a.Title != "Change the instruction" || a.Status != "pending" || a.ArgsSHA256 == "" {
		t.Fatalf("approval %+v", *a)
	}
}

// ProposalCards draws a pending proposal as the Inbox does (folder aside)
// and leaves out a decided row and a missing id.
func TestProposalCardsMatchTheInboxCard(t *testing.T) {
	d := seeded(t, watchmanProposalSeed)
	got, err := ProposalCards(context.Background(), d, []int64{41, 42, 99}, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("cards for %v, want only the pending 41", keys(got))
	}
	feed := buildFeed(t, watchmanProposalSeed, Options{Limit: 300, Clip: true, OmitMacOnly: true})
	want := folderCards(feed, api.FolderApprovals)[0]
	card := got[41]
	if card.FolderID != 0 {
		t.Fatalf("folder %d, want 0", card.FolderID)
	}
	card.FolderID, card.Group, card.WaitingOlder = want.FolderID, want.Group, want.WaitingOlder
	if !reflect.DeepEqual(card, want) {
		t.Fatalf("card\n%+v\nInbox's\n%+v", card, want)
	}
	if none, err := ProposalCards(context.Background(), d, nil, testNow); err != nil || len(none) != 0 {
		t.Fatalf("no ids: %v %v", none, err)
	}
}

func keys(m map[int64]api.Card) []int64 {
	var out []int64
	for k := range m {
		out = append(out, k)
	}
	return out
}
