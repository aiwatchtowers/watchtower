package journal

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// stateMapper answers each test key's state; a key it does not name is
// unmapped.
type stateMapper map[string]AccountState

func (m stateMapper) Resolve(_ context.Context, _ RowQuerier, _, key string) (int64, AccountState, error) {
	st, ok := m[key]
	if !ok {
		return 0, AccountUnmapped, nil
	}
	if st == AccountMapped {
		return 7, st, nil
	}
	return 0, st, nil
}

// Every reference of a row is resolved before anything is decided: a row
// whose own account is gone is dropped and records no stall, whatever
// order its columns come in, even when another account it names is
// unmapped.
func TestAOHTranslateOwnGoneBeatsUnmapped(t *testing.T) {
	d := journalDB(t)
	b := Batch{Host: testHost, SeqFrom: 1, Accounts: []BatchAccount{{Source: "slack", ID: 2, Key: "slack:2"}, {Source: "slack", ID: 3, Key: "slack:3"}}}
	m := stateMapper{"slack:2": AccountGone}
	for range 50 {
		r := Row{Table: "briefings", Op: "upsert", NKey: []byte(`["b1"]`), Cols: map[string]any{
			"user_id": "2:UB", "date": "2026-12-01", "role": "owner",
			"team_pulse": `[{"user_id":"3:UZ"}]`, "coaching": `[{"related_user_id":"3:UZ"}]`,
			"attention": `[{"source_type":"people","source_id":"3:UZ"}]`,
		}}
		tr, err := translateAccounts(context.Background(), d, b, []Row{r}, m)
		require.NoError(t, err)
		require.Equal(t, 1, tr.dropped)
		require.Empty(t, tr.stalls)
		require.Empty(t, tr.rows)
	}
}

// A gone account that is not the row's own: a NOT NULL column naming it
// drops the row (nothing can stand in, and it is never rewritten to
// another account); a nullable one becomes NULL (mapRowAccounts).
func TestAOHTranslateGoneNonOwnReference(t *testing.T) {
	d := journalDB(t)
	b := Batch{Host: testHost, SeqFrom: 1, Accounts: []BatchAccount{{Source: "slack", ID: 2, Key: "slack:2"}, {Source: "slack", ID: 3, Key: "slack:3", Gone: true}}}
	m := stateMapper{"slack:2": AccountMapped}
	track := Row{Table: "tracks", Op: "upsert", NKey: []byte(`[1]`), Cols: map[string]any{
		"id": int64(1), "assignee_user_id": "2:UA", "ball_on": "3:UZ", "text": "t",
	}}
	tr, err := translateAccounts(context.Background(), d, b, []Row{track}, m)
	require.NoError(t, err)
	require.Equal(t, 1, tr.dropped, "ball_on is NOT NULL")
	require.Empty(t, tr.rows)
	require.Empty(t, tr.stalls)

	gone := func(source string, id int64) (int64, error) {
		if id == 3 {
			return 0, errAccountGone
		}
		return id + 5, nil
	}
	got, err := mapRowAccounts(track, gone, func(col string) (bool, error) { return col == "ball_on", nil })
	require.NoError(t, err)
	require.Nil(t, got.Cols["ball_on"])
	require.Equal(t, "7:UA", got.Cols["assignee_user_id"])
	_, err = mapRowAccounts(track, gone, nil)
	require.ErrorIs(t, err, errAccountGone)
}

// Two keyed entries of one account in a seq's records (no writer stores
// such, see mergeAccounts) resolve by the smaller key, in either order,
// as mergeAccounts keeps it.
func TestAOHTranslateKeyedTieBreak(t *testing.T) {
	d := journalDB(t)
	a := BatchAccount{Source: "slack", ID: 2, Key: "slack:2a"}
	b := BatchAccount{Source: "slack", ID: 2, Key: "slack:2b"}
	for _, accts := range [][]BatchAccount{{a, b}, {b, a}} {
		batch := Batch{Host: testHost, SeqFrom: 1, Accounts: accts}
		r := Row{Table: "briefings", Op: "upsert", NKey: []byte(`["b1"]`), Cols: map[string]any{"user_id": "2:UB", "date": "2026-12-01", "role": "owner"}}
		tr, err := translateAccounts(context.Background(), d, batch, []Row{r}, stateMapper{})
		require.NoError(t, err)
		require.Equal(t, []accountStall{{key: "slack:2a", source: "slack"}}, tr.stalls)
		require.Equal(t, mergeAccounts(nil, accts), mergeAccounts(nil, []BatchAccount{a}))
	}
}
