package inboxfeed

import (
	"sort"
	"unicode/utf8"

	"watchtower/internal/tower/api"
)

// Limit keeps at most n of cards (n > 0) by tier: the waiting cards
// (Waiting > 0) first, then today's, then the earlier ones, each tier
// newest first by stamp — so a waiting card is never cut while a card that
// does not wait is kept. The kept cards stay in their list order; more
// counts, per folder in first-seen order, the cards left out and their
// Waiting rows (FolderMore.Waiting). The folded card is kept past n: it is
// the one place that says what the rules hide. Folders and their counts are never
// cut: only cards past the cap leave.
func Limit(cards []api.Card, n int) (kept []api.Card, more []api.FolderMore) {
	if n <= 0 || len(cards) <= n {
		return cards, nil
	}
	tier := func(c api.Card) int {
		switch {
		case c.Waiting > 0:
			return 0
		case c.Group == api.GroupToday:
			return 1
		}
		return 2
	}
	order := make([]int, 0, len(cards))
	keep := make([]bool, len(cards))
	for i, c := range cards {
		if c.Group == api.GroupFolded {
			keep[i] = true
			continue
		}
		order = append(order, i)
	}
	if len(order) <= n {
		return cards, nil
	}
	sort.SliceStable(order, func(i, j int) bool {
		a, b := cards[order[i]], cards[order[j]]
		if ta, tb := tier(a), tier(b); ta != tb {
			return ta < tb
		}
		return a.Stamp > b.Stamp // RFC 3339 UTC, one layout: text order is time order
	})
	for _, i := range order[:n] {
		keep[i] = true
	}
	return cut(cards, keep, "")
}

// FoldEarlier keeps the newest n of cards' earlier ones (Card.Group
// "earlier", nothing waiting) and every other card (n <= 0 = no cap): the
// FeedRequest.EarlierLimit fold. The kept cards stay in their list order;
// more counts, per folder in first-seen order, the earlier cards left out,
// with Group "earlier".
func FoldEarlier(cards []api.Card, n int) (kept []api.Card, more []api.FolderMore) {
	if n <= 0 {
		return cards, nil
	}
	var earlier []int
	keep := make([]bool, len(cards))
	for i, c := range cards {
		if c.Waiting == 0 && c.Group == api.GroupEarlier {
			earlier = append(earlier, i)
			continue
		}
		keep[i] = true
	}
	if len(earlier) <= n {
		return cards, nil
	}
	sort.SliceStable(earlier, func(i, j int) bool { return cards[earlier[i]].Stamp > cards[earlier[j]].Stamp })
	for _, i := range earlier[:n] {
		keep[i] = true
	}
	return cut(cards, keep, string(api.GroupEarlier))
}

// cut splits cards by keep: the kept ones in their list order, and per
// folder in first-seen order the left-out ones' count, Waiting rows and
// the older part of them (WaitingOlder), tagged group.
func cut(cards []api.Card, keep []bool, group string) (kept []api.Card, more []api.FolderMore) {
	at := map[int64]int{}
	for i, c := range cards {
		if keep[i] {
			kept = append(kept, c)
			continue
		}
		j, ok := at[c.FolderID]
		if !ok {
			j = len(more)
			at[c.FolderID] = j
			more = append(more, api.FolderMore{FolderID: c.FolderID, Group: group})
		}
		more[j].Count++
		more[j].Waiting += c.Waiting
		more[j].WaitingOlder += c.WaitingOlder
	}
	return kept, more
}

// Clip cuts body to at most max bytes on a rune boundary; clipped reports
// whether it cut. A body already within max is returned as is.
func Clip(body string, maxBytes int) (out string, clipped bool) {
	if len(body) <= maxBytes {
		return body, false
	}
	end := maxBytes
	for end > 0 && !utf8.RuneStart(body[end]) {
		end--
	}
	return body[:end], true
}

// clipRecipe clips an approval's recipe disclosure as Clip clips a body: a
// new recipe's text to ClipBytes on a rune boundary, an edit's diff to the
// lines whose texts fit in ClipBytes together (the rest dropped); clipped
// reports whether either was cut.
func clipRecipe(text string, diff []api.DiffLine) (string, []api.DiffLine, bool) {
	text, clipped := Clip(text, ClipBytes)
	size := 0
	for i, l := range diff {
		size += len(l.Text)
		if size > ClipBytes {
			return text, diff[:i], true
		}
	}
	return text, diff, clipped
}
