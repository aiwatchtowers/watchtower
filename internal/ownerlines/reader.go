// Package ownerlines tells what the owner wrote in a session Watchman covers
// (spec 2026-12-31-watchman-sub-sessions-view, Part 4).
package ownerlines

import (
	"time"

	"watchtower/internal/db"
	"watchtower/internal/instructions"
	"watchtower/internal/sessionfeed"
	"watchtower/internal/watchman"
)

// maxLineEnd is how much of each end of a line longer than both is kept: the
// two together stay over the 40,000 characters a review before a merge takes,
// so that review still goes to the owner.
const maxLineEnd = 20_001

// cutMark stands where the middle of a line was cut out.
const cutMark = "… [cut] …"

// Filter picks the owner's lines written since the hand-over (since) out of
// entries, in their order, with secrets redacted. What another session,
// Watchtower or the app typed is not the owner's; what the owner sends from the
// phone is, though Watchtower types it. since counts from the start of its
// second, as a transcript may hold whole seconds, and a line whose time could
// not be read counts too: one line too many is safer than one lost.
func Filter(entries []sessionfeed.Entry, since time.Time) []db.OwnerLine {
	since = since.Truncate(time.Second)
	var out []db.OwnerLine
	for _, e := range entries {
		if e.Kind != sessionfeed.KindOwner || sessionfeed.TypedByOthers(e.Text) || (!e.At.IsZero() && e.At.Before(since)) {
			continue
		}
		text := instructions.StripAppStartPrompts(e.Text)
		if text == "" {
			continue
		}
		out = append(out, db.OwnerLine{Conv: e.Conversation, EntryID: e.ID, At: e.At, Text: cutMiddle(watchman.Redact(text))})
	}
	return out
}

// cutMiddle keeps the first and the last maxLineEnd characters of a line
// longer than both together.
func cutMiddle(s string) string {
	r := []rune(s)
	if len(r) <= 2*maxLineEnd {
		return s
	}
	return string(r[:maxLineEnd]) + cutMark + string(r[len(r)-maxLineEnd:])
}
