package inboxfeed

import (
	"slices"
	"sort"
	"time"

	"watchtower/internal/tower/api"
)

// cardGroup is where c is drawn (Card.Group): waiting while it waits on the
// owner, else today when its Stamp's date in day's location is day's date
// (the client's today; dates, not day bounds, so a midnight that a DST
// change skips does not move a card), else earlier — an older or a later
// day, and a stamp that does not read, are earlier: never dropped. A card
// with only older rows is earlier whatever its Stamp. The folded card is its
// own group.
func cardGroup(c api.Card, day time.Time) api.CardGroup {
	if c.ID == FoldedCardID {
		return api.GroupFolded
	}
	if c.Waiting > 0 {
		return api.GroupWaiting
	}
	if onlyOlder(c) {
		return api.GroupEarlier
	}
	at, err := time.Parse(time.RFC3339, c.Stamp)
	if err != nil {
		return api.GroupEarlier
	}
	y, m, d := at.In(day.Location()).Date()
	if ty, tm, td := day.Date(); y == ty && m == tm && d == td {
		return api.GroupToday
	}
	return api.GroupEarlier
}

// groupRank orders the groups: waiting, today, earlier, folded.
func groupRank(g api.CardGroup) int {
	switch g {
	case api.GroupWaiting:
		return 0
	case api.GroupToday:
		return 1
	case api.GroupFolded:
		return 3
	default:
		return 2
	}
}

// waitingKindRank orders the waiting group: approvals (native or the
// recipe's card), then reminders (native or the recipe's card, which
// carries no kind of its own: recipeReminders), then a card with a waiting
// item the owner's rules raise, then the rest.
func (s *snapshot) waitingKindRank(c api.Card) int {
	switch {
	case c.CardKind == api.CardApprovalNative || c.Approval != nil:
		return 0
	case c.CardKind == api.CardReminder || s.recipeReminders[c.ID]:
		return 1
	case slices.ContainsFunc(c.RefFacts, func(f api.RefFacts) bool { return f.Top && f.Waits }):
		return 2
	default:
		return 3
	}
}

// sortRoot is the root's one order: by group (waiting, today, earlier,
// folded); in waiting by kind (waitingKindRank);
// each newest Stamp first. Stable, so equal cards keep the order they were
// built in. Every stamp is the feed's RFC 3339 UTC form, so the strings
// compare as times.
func sortRoot(cards []api.Card, kind func(api.Card) int) {
	sort.SliceStable(cards, func(i, j int) bool {
		a, b := cards[i], cards[j]
		if ra, rb := groupRank(a.Group), groupRank(b.Group); ra != rb {
			return ra < rb
		}
		if a.Group == api.GroupWaiting {
			if ka, kb := kind(a), kind(b); ka != kb {
				return ka < kb
			}
		}
		return a.Stamp > b.Stamp
	})
}
