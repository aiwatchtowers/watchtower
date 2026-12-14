package inboxfeed

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/tower/api"
)

const limitRoot int64 = 1

// limitCard is a card of the root stamped min minutes after a fixed
// moment, in group g, waiting w rows.
func limitCard(id string, minute int, g api.CardGroup, w int) api.Card {
	at := time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC).Add(time.Duration(minute) * time.Minute)
	return api.Card{ID: id, FolderID: limitRoot, Stamp: at.Format(stampLayout), Group: g, Waiting: w}
}

func sumWaiting(cards []api.Card) int {
	n := 0
	for _, c := range cards {
		n += c.Waiting
	}
	return n
}

func TestLimit_WaitingNeverCutBeforeOthers(t *testing.T) {
	var cards []api.Card
	for i := range 310 {
		cards = append(cards, limitCard(fmt.Sprintf("w%d", i), i, api.GroupWaiting, 1))
	}
	for i := range 5 {
		// Today's cards are newer than every waiting one: newness never lifts
		// them over a waiting card.
		cards = append(cards, limitCard(fmt.Sprintf("t%d", i), 1000+i, api.GroupToday, 0))
	}
	kept, more := Limit(cards, 300)
	require.Len(t, kept, 300)
	for i, c := range kept {
		assert.Equal(t, fmt.Sprintf("w%d", i+10), c.ID, "the newest 300 waiting cards are kept, in list order")
	}
	assert.Equal(t, []api.FolderMore{{FolderID: limitRoot, Count: 15, Waiting: 10}}, more)
}

func TestLimit_MoreWaitingCountsRows(t *testing.T) {
	cards := []api.Card{
		limitCard("a1", 50, api.GroupWaiting, 1),
		limitCard("a2", 40, api.GroupWaiting, 1),
		limitCard("messages", 10, api.GroupWaiting, 3), // Waiting for me's stand-in: 3 rows
		limitCard("a3", 5, api.GroupWaiting, 1),
		limitCard("o1", 60, api.GroupToday, 0),
	}
	kept, more := Limit(cards, 2)
	assert.Equal(t, []string{"a1", "a2"}, cardIDs(kept))
	require.Len(t, more, 1)
	assert.Equal(t, 3, more[0].Count, "cards, not rows")
	assert.Equal(t, 4, more[0].Waiting, "the cut cards' rows: 3 + 1")
	assert.Equal(t, sumWaiting(cards), sumWaiting(kept)+more[0].Waiting,
		"kept rows and cut rows add up to the folder's Waiting")
}

func TestLimit_TodayBeforeEarlier(t *testing.T) {
	cards := []api.Card{
		limitCard("e1", 30, api.GroupEarlier, 0), // an earlier card newer than today's (a later day)
		limitCard("t1", 20, api.GroupToday, 0),
		limitCard("t2", 10, api.GroupToday, 0),
		limitCard("e2", 5, api.GroupEarlier, 0),
		limitCard("e3", 1, api.GroupEarlier, 0),
	}
	kept, more := Limit(cards, 3)
	assert.Equal(t, []string{"e1", "t1", "t2"}, cardIDs(kept))
	assert.Equal(t, []api.FolderMore{{FolderID: limitRoot, Count: 2}}, more)
}

func TestLimit_KeptKeepListOrder(t *testing.T) {
	cards := []api.Card{
		limitCard("e1", 1, api.GroupEarlier, 0),
		limitCard("t1", 2, api.GroupToday, 0),
		limitCard("w1", 3, api.GroupWaiting, 1),
		limitCard("e2", 9, api.GroupEarlier, 0),
		limitCard("w2", 4, api.GroupWaiting, 1),
	}
	kept, more := Limit(cards, 4)
	assert.Equal(t, []string{"t1", "w1", "e2", "w2"}, cardIDs(kept), "input order, not tier order")
	assert.Equal(t, []api.FolderMore{{FolderID: limitRoot, Count: 1}}, more)

	all, none := Limit(cards, 0)
	assert.Equal(t, cards, all, "n <= 0 caps nothing")
	assert.Nil(t, none)
}

func TestFoldEarlier_CutsOnlyEarlier(t *testing.T) {
	cards := []api.Card{
		limitCard("w1", 1, api.GroupWaiting, 2),
		limitCard("t1", 2, api.GroupToday, 0),
		limitCard("e1", 9, api.GroupEarlier, 0),
		limitCard("w2", 3, api.GroupWaiting, 1),
		limitCard("e2", 7, api.GroupEarlier, 0),
		limitCard("e3", 8, api.GroupEarlier, 0),
	}
	kept, more := FoldEarlier(cards, 1)
	assert.Equal(t, []string{"w1", "t1", "e1", "w2"}, cardIDs(kept), "the newest earlier card stays; waiting and today are never cut")
	assert.Equal(t, []api.FolderMore{{FolderID: limitRoot, Count: 2, Group: "earlier"}}, more)

	all, none := FoldEarlier(cards, 0)
	assert.Equal(t, cards, all, "n <= 0 folds nothing")
	assert.Nil(t, none)
}

// Over every case, a cap of one card (with and without the earlier fold)
// loses no waiting row: per folder, the kept cards' Waiting plus More's is
// the uncapped feed's.
func TestLimit_FeedMoreWaitingAddsUp(t *testing.T) {
	perFolder := func(f api.Feed) map[int64]int {
		out := map[int64]int{}
		for _, c := range f.Cards {
			out[c.FolderID] += c.Waiting
		}
		for _, m := range f.More {
			out[m.FolderID] += m.Waiting
		}
		return out
	}
	for _, c := range loadCases(t) {
		t.Run(c.Name, func(t *testing.T) {
			d := seeded(t, c.Seed)
			all := buildCase(t, d, c, api.FeedRequest{})
			for _, req := range []api.FeedRequest{{Limit: 1}, {Limit: 1, EarlierLimit: 1}} {
				assert.Equal(t, perFolder(all), perFolder(buildCase(t, d, c, req)), "%+v", req)
			}
		})
	}
}

// Build folds the earlier cards before Limit counts them: the fold's More
// entries (Group "earlier") come first, Limit's after them.
func TestFoldEarlier_BuildFoldsBeforeTheLimit(t *testing.T) {
	var c feedCase
	for _, k := range loadCases(t) {
		if k.Name == "limit_keeps_approvals_and_waiting_first" {
			c = k
		}
	}
	require.NotEmpty(t, c.Name)
	d := seeded(t, c.Seed)
	all := buildCase(t, d, c, api.FeedRequest{})
	earlier := 0
	for _, k := range all.Cards {
		if k.Group == api.GroupEarlier {
			earlier++
		}
	}
	require.GreaterOrEqual(t, earlier, 2, "the case needs two earlier cards to fold one")

	folded := buildCase(t, d, c, api.FeedRequest{EarlierLimit: 1})
	assert.Len(t, folded.Cards, len(all.Cards)-earlier+1)
	cut := 0
	for _, m := range folded.More {
		assert.Equal(t, "earlier", m.Group)
		cut += m.Count
	}
	assert.Equal(t, earlier-1, cut)

	both := buildCase(t, d, c, api.FeedRequest{EarlierLimit: 1, Limit: 1})
	require.Len(t, both.Cards, 1)
	assert.Equal(t, folded.More, both.More[:len(folded.More)], "the fold's entries first")
	for _, m := range both.More[len(folded.More):] {
		assert.Empty(t, m.Group, "Limit's entries after them")
	}
}

// TestLimit_MoreCarriesWaitingOlder: the cut carries the left-out cards'
// WaitingOlder beside their Waiting, so the kept cards' part plus it is
// the folder's.
func TestLimit_MoreCarriesWaitingOlder(t *testing.T) {
	cards := []api.Card{
		limitCard("new", 30, api.GroupWaiting, 1),
		limitCard("old", 20, api.GroupWaiting, 1),
		limitCard("mixed", 10, api.GroupWaiting, 2),
	}
	cards[1].WaitingOlder, cards[2].WaitingOlder = 1, 1
	kept, more := Limit(cards, 1)
	assert.Equal(t, []string{"new"}, cardIDs(kept))
	assert.Equal(t, []api.FolderMore{{FolderID: limitRoot, Count: 2, Waiting: 3, WaitingOlder: 2}}, more)
}
