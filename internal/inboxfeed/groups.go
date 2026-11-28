package inboxfeed

import (
	"sort"
	"time"

	"watchtower/internal/tower/api"
)

// cardGroup is where c is drawn (Card.Group): waiting while it waits on the
// owner, else today when its Stamp falls in [startOfToday, startOfTomorrow)
// (the client's day), else earlier — an older or a later day, and a stamp
// that does not read, are earlier: never dropped.
func cardGroup(c api.Card, startOfToday, startOfTomorrow time.Time) api.CardGroup {
	if c.Waiting > 0 {
		return api.GroupWaiting
	}
	at, err := time.Parse(time.RFC3339, c.Stamp)
	if err == nil && !at.Before(startOfToday) && at.Before(startOfTomorrow) {
		return api.GroupToday
	}
	return api.GroupEarlier
}

// dayBounds are the start of now's day and of the next, in now's location.
func dayBounds(now time.Time) (startOfToday, startOfTomorrow time.Time) {
	y, m, d := now.Date()
	startOfToday = time.Date(y, m, d, 0, 0, 0, 0, now.Location())
	return startOfToday, startOfToday.AddDate(0, 0, 1)
}

// groupRank orders the groups: waiting, today, earlier.
func groupRank(g api.CardGroup) int {
	switch g {
	case api.GroupWaiting:
		return 0
	case api.GroupToday:
		return 1
	default:
		return 2
	}
}

// waitingKindRank orders the waiting group: approvals (native or the
// recipe's card), then reminders, then the rest.
func waitingKindRank(c api.Card) int {
	switch {
	case c.CardKind == api.CardApprovalNative || c.Approval != nil:
		return 0
	case c.CardKind == api.CardReminder:
		return 1
	default:
		return 2
	}
}

// sortRoot is the root's one order: by group (waiting, today, earlier);
// in waiting approvals, then reminders, then the rest; each newest Stamp
// first. Stable, so equal cards keep the order they were built in. Every
// stamp is the feed's RFC 3339 UTC form, so the strings compare as times.
func sortRoot(cards []api.Card) {
	sort.SliceStable(cards, func(i, j int) bool {
		a, b := cards[i], cards[j]
		if ra, rb := groupRank(a.Group), groupRank(b.Group); ra != rb {
			return ra < rb
		}
		if a.Group == api.GroupWaiting {
			if ka, kb := waitingKindRank(a), waitingKindRank(b); ka != kb {
				return ka < kb
			}
		}
		return a.Stamp > b.Stamp
	})
}
