package watchmanact

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// TestMergedHeads (spec 2026-12-29-watchman-manager §4.6): an unattended
// close needs the session's leaf done and its last merge landed.
func TestMergedHeads(t *testing.T) {
	head := func(e *driveEnv, item int64, sha string) {
		_, err := e.db.Exec(`UPDATE watchman_items SET approved_head = ? WHERE id = ?`, sha, item)
		e.must(err)
	}
	// settled is how the owner's "settle anyway" is recorded: an outcome of
	// merged with nothing checked.
	settled := func(e *driveEnv, item int64, sha string) {
		head(e, item, sha)
		_, err := e.db.Exec(`UPDATE watchman_items SET rationale = ? WHERE id = ?`, db.WatchmanSettledByOwner, item)
		e.must(err)
	}
	cases := []struct {
		name    string
		arrange func(e *driveEnv) (session int64)
		heads   []string
		want    string // "" = merged
	}{
		{name: "merged", heads: []string{"h1", "h2"}, arrange: func(e *driveEnv) int64 {
			leaf := e.leaf("Part A", "done")
			s := e.newSession(leaf)
			head(e, e.mergeOf(s, leaf, OutcomeMerged, "", "task/a"), "h1")
			head(e, e.mergeOf(s, leaf, OutcomeMerged, "", "task/a"), "h2")
			return s
		}},
		{name: "no target", want: "no target", arrange: func(e *driveEnv) int64 {
			s := e.newSession(e.leaf("Part A", "done"))
			_, err := e.db.Exec(`UPDATE terminal_sessions SET target_id = NULL WHERE id = ?`, s)
			e.must(err)
			return s
		}},
		{name: "leaf not done", want: "is in_review", arrange: func(e *driveEnv) int64 {
			leaf := e.leaf("Part A", "in_review")
			s := e.newSession(leaf)
			head(e, e.mergeOf(s, leaf, OutcomeMerged, "", "task/a"), "h1")
			return s
		}},
		{name: "nothing merged", want: "not merged", arrange: func(e *driveEnv) int64 {
			return e.newSession(e.leaf("Part A", "done"))
		}},
		{name: "the last merge did not land", want: "not merged", arrange: func(e *driveEnv) int64 {
			leaf := e.leaf("Part A", "done")
			s := e.newSession(leaf)
			head(e, e.mergeOf(s, leaf, OutcomeMerged, "", "task/a"), "h1")
			head(e, e.mergeOf(s, leaf, OutcomeParked, "", "task/a"), "h2")
			return s
		}},
		{name: "the last merge was settled without a check", want: "without a check", arrange: func(e *driveEnv) int64 {
			leaf := e.leaf("Part A", "done")
			s := e.newSession(leaf)
			head(e, e.mergeOf(s, leaf, OutcomeMerged, "", "task/a"), "h1")
			settled(e, e.mergeOf(s, leaf, OutcomeMerged, "", "task/a"), "h2")
			return s
		}},
		{name: "an earlier one was settled so", heads: []string{"h2"}, arrange: func(e *driveEnv) int64 {
			leaf := e.leaf("Part A", "done")
			s := e.newSession(leaf)
			settled(e, e.mergeOf(s, leaf, OutcomeMerged, "", "task/a"), "h1")
			head(e, e.mergeOf(s, leaf, OutcomeMerged, "", "task/a"), "h2")
			return s
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newDriveEnv(t)
			heads, err := MergedHeads(context.Background(), e.db, tc.arrange(e))
			if tc.want != "" {
				require.ErrorContains(t, err, tc.want)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.heads, heads)
		})
	}
}
