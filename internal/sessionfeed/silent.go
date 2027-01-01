package sessionfeed

import (
	"slices"
	"strings"

	"watchtower/internal/harness"
)

// withoutSilent is res without the answers that say nothing: blank ones, and
// the texts harness id writes for an empty reply (harness.SilentReplier; a
// module that is not registered or names none has none). Every read of a
// conversation ends here, whoever parsed it. res itself is not changed: it
// may be a module's own.
func withoutSilent(id harness.ID, res *Result) *Result {
	if res == nil {
		return nil
	}
	var phrases []string
	if h, err := harness.Lookup(id); err == nil {
		if s, ok := harness.As[harness.SilentReplier](h); ok {
			phrases = s.SilentReplies()
		}
	}
	silent := func(e Entry) bool {
		if e.Kind != KindAgent {
			return false
		}
		text := strings.TrimSpace(e.Text)
		return text == "" || slices.Contains(phrases, text)
	}
	if !slices.ContainsFunc(res.Entries, silent) {
		return res
	}
	out := *res
	out.Entries = slices.DeleteFunc(slices.Clone(res.Entries), silent)
	return &out
}
