package inboxfeed

import (
	"context"
	"reflect"
	"strings"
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
	// A workbench's direct-apply audit row: pending, never in Needs approval.
	`INSERT INTO agent_actions (id, tool, args_json, status, surface, context_type, context_id, external)
	VALUES (43, 'create_target', '{}', 'pending', 'project', 'project', '1', 0)`,
	// Args past the phone's display clip.
	`INSERT INTO agent_actions (id, tool, args_json, reason, status, created_at, surface, context_type, context_id, conversation_id)
	VALUES (44, 'watchman_goal_set', '{"criteria":"` + strings.Repeat("ж", ArgsDisplayClipBytes) + `"}', 'Owner asks', 'pending',
		'2026-11-16T08:01:00Z', 'watchman', 'watchman_goal', '7', 3)`,
}

// The phone's feed (inbox.feed as the hub builds it) holds a Watchman
// chat's pending proposal in Needs approval, titled in the owner's words.
func TestPhoneFeedHoldsWatchmanProposal(t *testing.T) {
	feed := buildFeed(t, watchmanProposalSeed, Options{Limit: 300, Clip: true, OmitMacOnly: true})
	cards := folderCards(feed, api.FolderApprovals)
	if len(cards) != 2 || cards[0].ID != "a41" || cards[0].Approval == nil {
		t.Fatalf("Needs approval: %+v", cards)
	}
	if a := cards[0].Approval; a.Title != "Change the instruction" || a.Status != "pending" || a.ArgsSHA256 == "" {
		t.Fatalf("approval %+v", *a)
	}
}

// ProposalCards draws a pending proposal as the phone's Inbox does, clipped
// alike; only the folder placement differs (folder 0, no group; the
// "older" mark is the folder's count, not compared). A decided row, a row Needs approval never shows and a missing id
// have none.
func TestProposalCardsMatchTheInboxCard(t *testing.T) {
	d := seeded(t, watchmanProposalSeed)
	got, err := ProposalCards(context.Background(), d, []int64{41, 42, 43, 44, 99}, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[41].ID == "" || got[44].ID == "" {
		t.Fatalf("cards for %v, want the pending 41 and 44", keys(got))
	}
	feed := buildFeed(t, watchmanProposalSeed, Options{Limit: 300, Clip: true, OmitMacOnly: true})
	for _, want := range folderCards(feed, api.FolderApprovals) {
		card := got[map[string]int64{"a41": 41, "a44": 44}[want.ID]]
		if card.FolderID != 0 || card.Group != "" {
			t.Fatalf("%s placement: folder %d, group %q", want.ID, card.FolderID, card.Group)
		}
		card.FolderID, card.Group, card.WaitingOlder = want.FolderID, want.Group, want.WaitingOlder
		if !reflect.DeepEqual(card, want) {
			t.Fatalf("card\n%+v\nInbox's\n%+v", card, want)
		}
	}
	if a := got[44].Approval; a.ArgsComplete || len(a.ArgsDisplay) > ArgsDisplayClipBytes {
		t.Fatalf("the long args are not clipped: %d bytes, complete %v", len(a.ArgsDisplay), a.ArgsComplete)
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
