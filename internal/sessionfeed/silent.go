package sessionfeed

import (
	"slices"
	"strings"
	"time"

	"watchtower/internal/harness"
)

// silentIn reports whether an entry of harness id is an answer that says
// nothing: a blank one, or a text the harness writes for an empty reply
// (harness.SilentReplier; a module that is not registered or names none has
// none).
func silentIn(id harness.ID) func(Entry) bool {
	var phrases []string
	if h, err := harness.Lookup(id); err == nil {
		if s, ok := harness.As[harness.SilentReplier](h); ok {
			phrases = s.SilentReplies()
		}
	}
	return func(e Entry) bool {
		if e.Kind != KindAgent {
			return false
		}
		text := strings.TrimSpace(e.Text)
		return text == "" || slices.Contains(phrases, text)
	}
}

// withoutSilent is res without the answers that say nothing. Every read this
// package does of a conversation ends here, whoever parsed it; a caller that
// keeps parsed entries itself uses DropSilent. res itself is not changed: it
// may be a module's own.
func withoutSilent(id harness.ID, res *Result) *Result {
	if res == nil {
		return nil
	}
	silent := silentIn(id)
	if !slices.ContainsFunc(res.Entries, silent) {
		return res
	}
	out := *res
	out.Entries = slices.DeleteFunc(slices.Clone(res.Entries), silent)
	return &out
}

// DropSilent takes the answers that say nothing out of entries, the whole
// chat of convs as the parsers returned it with its separators, and gives
// each separator the time of the first entry left after it: what BuildContext
// returns for the same records. It changes entries in place and returns nil
// when none is left. It is for a holder of parsed entries, which must keep
// the dropped ones: a later record can still give such a message a text.
func DropSilent(convs []Conversation, entries []Entry) []Entry {
	silentOf := make(map[string]func(Entry) bool, len(convs))
	for _, c := range convs {
		silentOf[c.AgentSessionID] = silentIn(c.harnessID())
	}
	entries = slices.DeleteFunc(entries, func(e Entry) bool {
		silent, ok := silentOf[e.Conversation]
		return ok && silent(e)
	})
	for i := range entries {
		if entries[i].Kind != KindSeparator {
			continue
		}
		entries[i].At = time.Time{}
		if i+1 < len(entries) && entries[i+1].Kind != KindSeparator {
			entries[i].At = entries[i+1].At
		}
	}
	if len(entries) == 0 {
		return nil
	}
	return entries
}
