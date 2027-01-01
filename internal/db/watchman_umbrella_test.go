package db

import (
	"context"
	"encoding/json"
	"math/rand"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// umbrellaCases is testdata/watchman_umbrella_cases.json, which the Mac app's
// tests read too; its "about" says what the keys mean.
type umbrellaCases struct {
	Umbrella []struct {
		Name     string `json:"name"`
		Sessions []struct {
			ID     int64 `json:"id"`
			Goal   int64 `json:"goal"`
			Target int64 `json:"target"`
			Parent int64 `json:"parent"`
			OwnRow bool  `json:"own_row"`
		} `json:"sessions"`
		Want map[string]int64 `json:"want"`
	} `json:"umbrella"`
	Waiting []waitingCase `json:"waiting"`
}

type waitingCase struct {
	Name  string `json:"name"`
	Items []struct {
		Kind            string  `json:"kind"`
		RefKind         string  `json:"ref_kind"`
		State           string  `json:"state"`
		Outcome         string  `json:"outcome"`
		Feedback        string  `json:"feedback"`
		OwnerDoneAt     *string `json:"owner_done_at"`
		OwnerMergeSince *string `json:"owner_merge_since"`
		Error           string  `json:"error"`
	} `json:"items"`
	Ask *struct {
		Kind         string `json:"kind"`
		Status       string `json:"status"`
		Answer       string `json:"answer"`
		InAuthorLoop bool   `json:"in_author_loop"`
	} `json:"ask"`
	Permission *struct {
		Status         string  `json:"status"`
		DecidedBy      *string `json:"decided_by"`
		TerminalCallID string  `json:"terminal_call_id"`
	} `json:"permission"`
	Rounds []struct {
		Status string `json:"status"`
	} `json:"rounds"`
	Want bool `json:"want"`
}

func readUmbrellaCases(t *testing.T) umbrellaCases {
	t.Helper()
	raw, err := os.ReadFile("testdata/watchman_umbrella_cases.json")
	require.NoError(t, err)
	var file umbrellaCases
	require.NoError(t, json.Unmarshal(raw, &file))
	require.NotEmpty(t, file.Umbrella)
	require.NotEmpty(t, file.Waiting)
	return file
}

// umbrellaInput is every umbrella case's list and answer by name.
func umbrellaInput(t *testing.T) (lists map[string][]UmbrellaCandidate, wants map[string]map[int64]int64) {
	t.Helper()
	lists, wants = map[string][]UmbrellaCandidate{}, map[string]map[int64]int64{}
	for _, c := range readUmbrellaCases(t).Umbrella {
		want := map[int64]int64{}
		for id, umbrella := range c.Want {
			n, err := strconv.ParseInt(id, 10, 64)
			require.NoError(t, err)
			want[n] = umbrella
		}
		wants[c.Name] = want
		for _, s := range c.Sessions {
			lists[c.Name] = append(lists[c.Name], UmbrellaCandidate{
				SessionID: s.ID, GoalTarget: s.Goal, TargetID: s.Target, ParentID: s.Parent, OwnRow: s.OwnRow,
			})
		}
	}
	return lists, wants
}

func TestWatchmanUmbrellas_Cases(t *testing.T) {
	lists, wants := umbrellaInput(t)
	for name, list := range lists {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, wants[name], WatchmanUmbrellas(list))
		})
	}
	assert.Empty(t, WatchmanUmbrellas(nil))
}

func TestWatchmanUmbrellas_OrderOfInput(t *testing.T) {
	lists, wants := umbrellaInput(t)
	r := rand.New(rand.NewSource(1))
	for name, list := range lists {
		for range 20 {
			r.Shuffle(len(list), func(i, j int) { list[i], list[j] = list[j], list[i] })
			require.Equal(t, wants[name], WatchmanUmbrellas(list), "%s: %+v", name, list)
		}
	}
}

// plantWaiting writes c's rows for session.
func plantWaiting(t *testing.T, d *DB, session int64, c waitingCase) {
	t.Helper()
	insert := func(query string, args ...any) int64 {
		res, err := d.Exec(query, args...)
		require.NoError(t, err)
		id, err := res.LastInsertId()
		require.NoError(t, err)
		return id
	}
	refs := map[string]int64{"session": session, "target": session}
	if a := c.Ask; a != nil {
		doc := ""
		if a.Kind == AskKindReview {
			doc = "docs/plan.md"
		}
		refs["ask"] = insert(`INSERT INTO owner_asks (project_id, session_id, kind, title, doc_path, status, answer) VALUES (1, ?, ?, 'Which way?', ?, ?, ?)`,
			session, a.Kind, doc, a.Status, a.Answer)
		if a.InAuthorLoop {
			insert(`INSERT INTO spec_reviews (ask_id, status, queued_at, loop) VALUES (?, 'done', '2026-12-20T09:00:00Z', 'author')`, refs["ask"])
		}
	}
	if p := c.Permission; p != nil {
		refs["permission"] = insert(`INSERT INTO permission_requests (terminal_session_id, workbench_id, tool_name, status, created_at, decided_by, terminal_call_id)
			VALUES (?, 1, 'Bash', ?, '2026-12-20T09:00:00Z', ?, ?)`, session, p.Status, p.DecidedBy, p.TerminalCallID)
	}
	for _, r := range c.Rounds {
		id := insert(`INSERT INTO review_rounds (project_id, session_id, folder_root, base_sha, tree_sha, status) VALUES (1, ?, '/tmp/acme-s', 'b', 't', ?)`,
			session, r.Status)
		if refs["round"] == 0 {
			refs["round"] = id
		}
	}
	for _, i := range c.Items {
		ref, ok := refs[i.RefKind]
		require.True(t, ok, "the case has no %s the item is about", i.RefKind)
		insert(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, outcome, feedback, owner_done_at, owner_merge_since, error, created_at)
			VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '2026-12-20T09:00:00Z')`,
			session, i.Kind, i.RefKind, ref, i.State, i.Outcome, i.Feedback, i.OwnerDoneAt, i.OwnerMergeSince, i.Error)
	}
}

func TestWatchmanSessionsWaiting_Cases(t *testing.T) {
	for _, c := range readUmbrellaCases(t).Waiting {
		t.Run(c.Name, func(t *testing.T) {
			d := openTestDB(t)
			wmTestWorkbench(t, d, 1)
			wmSession(t, d, 7, 1, "claude", nil, false)
			wmSession(t, d, 8, 1, "claude", nil, false)
			plantWaiting(t, d, 7, c)
			want := map[int64]bool{}
			if c.Want {
				want[7] = true
			}
			got, err := WatchmanSessionsWaiting(context.Background(), d, []int64{7, 8})
			require.NoError(t, err)
			assert.Equal(t, want, got)
			got, err = WatchmanSessionsWaiting(context.Background(), d, []int64{8})
			require.NoError(t, err)
			assert.Empty(t, got, "only the sessions asked for")
		})
	}
}

func TestWatchmanSessionsWaiting_NoSessions(t *testing.T) {
	got, err := WatchmanSessionsWaiting(context.Background(), openTestDB(t), nil)
	require.NoError(t, err)
	assert.Empty(t, got)
}

// The phone's record is built on every commit, so the items are read by
// session: never every finished item of the database.
func TestWatchmanSessionsWaiting_ReadsItemsBySession(t *testing.T) {
	d := openTestDB(t)
	rows, err := d.Query(`EXPLAIN QUERY PLAN `+watchmanSessionsWaitingSQL, "[7,8]")
	require.NoError(t, err)
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		require.NoError(t, rows.Scan(&id, &parent, &unused, &detail))
		plan = append(plan, detail)
	}
	require.NoError(t, rows.Err())
	text := strings.Join(plan, "\n")
	assert.Contains(t, text, "SEARCH watchman_items USING INDEX idx_watchman_items_session (session_id=?", text)
	for _, table := range []string{"watchman_items", "w", "a", "p", "r", "o"} {
		assert.NotRegexp(t, `(?m)^SCAN `+table+`\b`, text)
	}
}
