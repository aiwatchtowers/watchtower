package agentbus

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/workbenchfolders"
)

var t0 = time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)

type world struct {
	d  *db.DB
	wb int64
}

func newWorld(t *testing.T) world {
	t.Helper()
	d := db.OpenTestDB(t)
	wb, err := d.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	return world{d: d, wb: wb}
}

// session seeds a codex row last launched (last_active_at) two days before
// t0, so no sweep reads it as just launched unless a test touches it.
func (w world) session(t *testing.T, title string) int64 {
	t.Helper()
	res, err := w.d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, last_active_at) VALUES (?, 'codex', ?, '/tmp/x', ?)`,
		w.wb, title, t0.Add(-48*time.Hour).Format(claimTimeLayout))
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

func (w world) setState(t *testing.T, session int64, at time.Time) {
	t.Helper()
	_, err := w.d.Exec(`UPDATE terminal_sessions SET agent_state_at = ? WHERE id = ?`, db.AgentStateStamp(at), session)
	require.NoError(t, err)
}

func (w world) keys(t *testing.T) map[int64][]string {
	t.Helper()
	m, err := HeldBy(context.Background(), w.d, w.wb)
	require.NoError(t, err)
	return m
}

func claimCode(t *testing.T, err error) string {
	t.Helper()
	var r *workbenchfolders.Refusal
	require.ErrorAs(t, err, &r)
	return r.Code
}

func TestProj26_OneHolderPerKey(t *testing.T) {
	w := newWorld(t)
	a, b := w.session(t, "API lane"), w.session(t, "UI lane")
	ctx := context.Background()
	require.NoError(t, Take(ctx, w.d, w.wb, a, "migration:00232", "adding the table", t0))

	err := Take(ctx, w.d, w.wb, b, "migration:00232", "", t0)
	require.Error(t, err)
	assert.Equal(t, CodeHeldBy, claimCode(t, err))
	assert.Contains(t, err.Error(), "held_by: #")
	assert.Contains(t, err.Error(), "“API lane” since 2026-12-13T12:00:00Z — adding the table")
	assert.Equal(t, map[int64][]string{a: {"migration:00232"}}, w.keys(t))
}

func TestClaim_KeyCaseAndSpaceFolded(t *testing.T) {
	k, err := NormalizeKey("  File:CMD/Actions.go ")
	require.NoError(t, err)
	assert.Equal(t, "file:cmd/actions.go", k)
	sigma, err := NormalizeKey("ΟΔΟΣ")
	require.NoError(t, err)
	final, err := NormalizeKey("οδος")
	require.NoError(t, err)
	assert.Equal(t, sigma, final, "Σ, σ and ς are one key")
	composed, err := NormalizeKey("Caf\u00e9")
	require.NoError(t, err)
	decomposed, err := NormalizeKey("cafe\u0301")
	require.NoError(t, err)
	assert.Equal(t, composed, decomposed, "NFC")
	for _, bad := range []string{"", "   ", strings.Repeat("x", 121)} {
		_, err := NormalizeKey(bad)
		require.Error(t, err)
		assert.Equal(t, CodeInvalidKey, claimCode(t, err))
	}
	_, err = NormalizeKey(strings.Repeat("ж", 120))
	require.NoError(t, err, "120 runes, not bytes")
}

func TestClaim_RetakeByHolderIsNoop(t *testing.T) {
	w := newWorld(t)
	a := w.session(t, "a")
	ctx := context.Background()
	require.NoError(t, Take(ctx, w.d, w.wb, a, "k", "first", t0))
	require.NoError(t, Take(ctx, w.d, w.wb, a, "k", "second", t0.Add(time.Hour)))
	cs, err := List(ctx, w.d, w.wb)
	require.NoError(t, err)
	require.Len(t, cs, 1)
	assert.Equal(t, "first", cs[0].Note, "a retake changes nothing")
	assert.Equal(t, "2026-12-13T12:00:00Z", cs[0].Since)
}

func TestClaim_ReleaseNotYours(t *testing.T) {
	w := newWorld(t)
	a, b := w.session(t, "a"), w.session(t, "b")
	ctx := context.Background()
	require.NoError(t, Take(ctx, w.d, w.wb, a, "k", "", t0))

	err := Release(ctx, w.d, w.wb, b, "k")
	require.Error(t, err)
	assert.Equal(t, CodeNotYours, claimCode(t, err))
	assert.Equal(t, map[int64][]string{a: {"k"}}, w.keys(t), "refused release keeps the claim")

	require.NoError(t, Release(ctx, w.d, w.wb, a, "k"))
	assert.Empty(t, w.keys(t))
	require.NoError(t, Release(ctx, w.d, w.wb, a, "k"), "releasing a free key is a no-op")
	require.NoError(t, Take(ctx, w.d, w.wb, b, "k", "", t0), "free again")
}

func TestClaim_ReleaseAllAndDeleteCascade(t *testing.T) {
	w := newWorld(t)
	a, b := w.session(t, "a"), w.session(t, "b")
	ctx := context.Background()
	for _, k := range []string{"x", "y"} {
		require.NoError(t, Take(ctx, w.d, w.wb, a, k, "", t0))
	}
	require.NoError(t, Take(ctx, w.d, w.wb, b, "z", "", t0))
	require.NoError(t, ReleaseAll(ctx, w.d, a))
	assert.Equal(t, map[int64][]string{b: {"z"}}, w.keys(t))
	_, err := w.d.Exec(`DELETE FROM terminal_sessions WHERE id = ?`, b)
	require.NoError(t, err)
	assert.Empty(t, w.keys(t), "a deleted session releases its claims")
}

func TestClaim_StaleSweepSparesRetake(t *testing.T) {
	w := newWorld(t)
	s1, s2 := w.session(t, "s1"), w.session(t, "s2")
	ctx := context.Background()
	now := t0.Add(48 * time.Hour)
	w.setState(t, s1, t0)
	w.setState(t, s2, t0) // s2 is as stale as s1: only the holder match spares its row
	require.NoError(t, Take(ctx, w.d, w.wb, s1, "x", "", t0))

	// The sweep reads (x, s1, created_at) as stale; before it deletes, s1
	// releases and s2 retakes the key (same second). Its delete must spare it.
	afterSweepRead = func() {
		require.NoError(t, Release(ctx, w.d, w.wb, s1, "x"))
		require.NoError(t, Take(ctx, w.d, w.wb, s2, "x", "", t0))
	}
	t.Cleanup(func() { afterSweepRead = nil })

	released, err := SweepStaleClaims(ctx, w.d, nil, now)
	require.NoError(t, err)
	assert.Zero(t, released, "the retaken claim is spared by the holder and created_at match")
	assert.Equal(t, map[int64][]string{s2: {"x"}}, w.keys(t))
}

func TestClaim_StaleSweepSparesAHolderThatJustBecameActive(t *testing.T) {
	w := newWorld(t)
	s := w.session(t, "s")
	ctx := context.Background()
	now := t0.Add(48 * time.Hour)
	w.setState(t, s, t0)
	require.NoError(t, Take(ctx, w.d, w.wb, s, "x", "", t0))
	afterSweepRead = func() { w.setState(t, s, now) } // a hook fires between read and delete
	t.Cleanup(func() { afterSweepRead = nil })
	released, err := SweepStaleClaims(ctx, w.d, nil, now)
	require.NoError(t, err)
	assert.Zero(t, released)
	assert.Equal(t, map[int64][]string{s: {"x"}}, w.keys(t))
}

func TestClaim_StaleIgnoresResumeBump(t *testing.T) {
	w := newWorld(t)
	s := w.session(t, "s")
	ctx := context.Background()
	now := t0.Add(48 * time.Hour)
	w.setState(t, s, now.Add(-25*time.Hour))
	// Resumed an hour ago, past the launch grace: no activity of its own.
	_, err := w.d.Exec(`UPDATE terminal_sessions SET last_active_at = ? WHERE id = ?`, now.Add(-time.Hour).Format(claimTimeLayout), s)
	require.NoError(t, err)
	require.NoError(t, Take(ctx, w.d, w.wb, s, "x", "", now.Add(-time.Minute)))

	released, err := SweepStaleClaims(ctx, w.d, map[int64]bool{s: true}, now)
	require.NoError(t, err)
	assert.Zero(t, released, "a live run keeps its claims")

	released, err = SweepStaleClaims(ctx, w.d, map[int64]bool{}, now)
	require.NoError(t, err)
	assert.EqualValues(t, 1, released)
	assert.Empty(t, w.keys(t))
}

// A holder launched after the live read (its row touched between the read
// and the delete, the run not yet in live) keeps its claim: a Codex row
// writes nothing else before its first SessionStart.
func TestClaim_StaleSweepSparesAHolderLaunchedAfterTheLiveRead(t *testing.T) {
	w := newWorld(t)
	s := w.session(t, "s")
	ctx := context.Background()
	now := t0.Add(48 * time.Hour)
	w.setState(t, s, t0)
	require.NoError(t, Take(ctx, w.d, w.wb, s, "x", "", t0))
	afterSweepRead = func() {
		_, err := w.d.Exec(`UPDATE terminal_sessions SET last_active_at = ? WHERE id = ?`, now.Add(time.Second).Format(claimTimeLayout), s)
		require.NoError(t, err)
	}
	t.Cleanup(func() { afterSweepRead = nil })
	released, err := SweepStaleClaims(ctx, w.d, nil, now)
	require.NoError(t, err)
	assert.Zero(t, released)
	assert.Equal(t, map[int64][]string{s: {"x"}}, w.keys(t))
}

// A launch touched just before the sweep's clock (its run may reach the
// host only after live is read) keeps the claim for launchGrace; a later
// sweep that still finds no run releases it.
func TestClaim_StaleSweepSparesALaunchWithinTheGrace(t *testing.T) {
	w := newWorld(t)
	s := w.session(t, "s")
	ctx := context.Background()
	now := t0.Add(48 * time.Hour)
	w.setState(t, s, t0)
	require.NoError(t, Take(ctx, w.d, w.wb, s, "x", "", t0))
	_, err := w.d.Exec(`UPDATE terminal_sessions SET last_active_at = ? WHERE id = ?`, now.Add(-time.Second).Format(claimTimeLayout), s)
	require.NoError(t, err)

	released, err := SweepStaleClaims(ctx, w.d, nil, now)
	require.NoError(t, err)
	assert.Zero(t, released, "launched within the grace")

	released, err = SweepStaleClaims(ctx, w.d, nil, now.Add(launchGrace))
	require.NoError(t, err)
	assert.EqualValues(t, 1, released, "no run a grace later")
}

func TestClaim_LongClaimOfActiveSessionStays(t *testing.T) {
	w := newWorld(t)
	s := w.session(t, "s")
	ctx := context.Background()
	now := t0.Add(30 * 24 * time.Hour)
	require.NoError(t, Take(ctx, w.d, w.wb, s, "x", "", t0)) // 30 days old
	w.setState(t, s, now.Add(-time.Hour))

	released, err := SweepStaleClaims(ctx, w.d, nil, now)
	require.NoError(t, err)
	assert.Zero(t, released)
	assert.Equal(t, map[int64][]string{s: {"x"}}, w.keys(t))
}

func TestClaim_NeverReportedFallsBackToCreation(t *testing.T) {
	w := newWorld(t)
	s := w.session(t, "s")
	ctx := context.Background()
	require.NoError(t, Take(ctx, w.d, w.wb, s, "x", "", t0))
	released, err := SweepStaleClaims(ctx, w.d, nil, time.Now().Add(48*time.Hour))
	require.NoError(t, err)
	assert.EqualValues(t, 1, released)
}

func TestClaim_HeldByGroupsKeysPerSession(t *testing.T) {
	w := newWorld(t)
	a, b := w.session(t, "a"), w.session(t, "b")
	ctx := context.Background()
	for _, k := range []string{"y", "x"} {
		require.NoError(t, Take(ctx, w.d, w.wb, a, k, "", t0))
	}
	require.NoError(t, Take(ctx, w.d, w.wb, b, "z", "", t0))
	assert.Equal(t, map[int64][]string{a: {"x", "y"}, b: {"z"}}, w.keys(t))
}

func TestClaim_DeletingHolderStillRefuses(t *testing.T) {
	w := newWorld(t)
	a, b := w.session(t, "going away"), w.session(t, "b")
	ctx := context.Background()
	require.NoError(t, Take(ctx, w.d, w.wb, a, "k", "", t0))
	_, err := w.d.Exec(`UPDATE terminal_sessions SET delete_requested_at = ? WHERE id = ?`, db.AgentStateStamp(t0), a)
	require.NoError(t, err)

	err = Take(ctx, w.d, w.wb, b, "k", "", t0)
	require.Error(t, err)
	assert.Equal(t, CodeHeldBy, claimCode(t, err))
	assert.Contains(t, err.Error(), "“going away”")
	cs, err := List(ctx, w.d, w.wb)
	require.NoError(t, err)
	require.Len(t, cs, 1)
	assert.Equal(t, a, cs[0].SessionID)
	assert.Equal(t, CodeNotYours, claimCode(t, Release(ctx, w.d, w.wb, b, "k")))
}

func TestClaim_TakeRetriesWhenTheHolderVanishes(t *testing.T) {
	w := newWorld(t)
	a, b := w.session(t, "a"), w.session(t, "b")
	ctx := context.Background()
	require.NoError(t, Take(ctx, w.d, w.wb, a, "k", "", t0))
	takeSeamFn = func(stage string, attempt int) {
		if stage == "conflict" && attempt == 0 { // the holder releases between the insert and the read
			require.NoError(t, Release(ctx, w.d, w.wb, a, "k"))
		}
	}
	t.Cleanup(func() { takeSeamFn = nil })

	require.NoError(t, Take(ctx, w.d, w.wb, b, "k", "", t0))
	assert.Equal(t, map[int64][]string{b: {"k"}}, w.keys(t), "the second insert won")
}

func TestClaim_TakeGivesUpWhenTheHolderKeepsChanging(t *testing.T) {
	w := newWorld(t)
	a, b := w.session(t, "a"), w.session(t, "b")
	ctx := context.Background()
	require.NoError(t, Take(ctx, w.d, w.wb, a, "k", "", t0))
	takeSeamFn = func(stage string, attempt int) {
		switch {
		case stage == "conflict": // gone before the read, every time
			require.NoError(t, Release(ctx, w.d, w.wb, a, "k"))
		case attempt == 1: // and back before the second insert
			require.NoError(t, Take(ctx, w.d, w.wb, a, "k", "", t0))
		}
	}
	t.Cleanup(func() { takeSeamFn = nil })

	err := Take(ctx, w.d, w.wb, b, "k", "", t0)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "the holder kept changing")
	assert.NotContains(t, err.Error(), CodeHeldBy)
}

func TestClaim_BadNoteHasItsOwnCode(t *testing.T) {
	w := newWorld(t)
	a := w.session(t, "a")
	err := Take(context.Background(), w.d, w.wb, a, "k", strings.Repeat("n", MaxNoteRunes+1), t0)
	require.Error(t, err)
	assert.Equal(t, CodeInvalidNote, claimCode(t, err))
}

func TestClaim_InvalidUTF8IsRefusedAndNothingStored(t *testing.T) {
	w := newWorld(t)
	a := w.session(t, "a")
	ctx := context.Background()
	_, err := NormalizeKey("k\xff")
	require.Error(t, err)
	assert.Equal(t, CodeInvalidKey, claimCode(t, err))

	// The tool and the CLI normalise before Take and Release; a bad note is Take's own refusal.
	err = Take(ctx, w.d, w.wb, a, "k", "bad\xc3(", t0)
	require.Error(t, err)
	assert.Equal(t, CodeInvalidNote, claimCode(t, err))
	assert.Empty(t, w.keys(t), "nothing stored")
}

// #2965 final review M5: a holder that never reported (agent_state_at NULL)
// is judged by its created_at, stored to the second; created in the second
// of the cutoff but before it, it is stale (the millisecond cutoff once
// sorted it after, as text).
func TestClaim_StaleCutoffComparesCreationInOneFormat(t *testing.T) {
	w := newWorld(t)
	s := w.session(t, "s")
	ctx := context.Background()
	now := t0.Add(48*time.Hour + 500*time.Millisecond)
	cutoff := now.Add(-StaleAfter)
	_, err := w.d.Exec(`UPDATE terminal_sessions SET agent_state_at = NULL, created_at = ?, last_active_at = ? WHERE id = ?`,
		cutoff.Truncate(time.Second).Format(claimTimeLayout), cutoff.Truncate(time.Second).Format(claimTimeLayout), s)
	require.NoError(t, err)
	require.NoError(t, Take(ctx, w.d, w.wb, s, "x", "", t0))

	released, err := SweepStaleClaims(ctx, w.d, nil, now)
	require.NoError(t, err)
	assert.EqualValues(t, 1, released)
}

// A merge: claim guards one short step, so it goes once its holder has no
// live run and both the claim and the holder's last activity are older than
// MergeStaleAfter.
func TestSweep_MergeClaimReleasedAfter10Min(t *testing.T) {
	ctx := context.Background()
	now := t0.Add(time.Hour)
	for _, tc := range []struct {
		name          string
		age, inactive time.Duration
		live          bool
		released      int64
	}{
		{"11 min old, inactive 11 min, holder not live", 11 * time.Minute, 11 * time.Minute, false, 1},
		{"11 min old, active 1 min ago", 11 * time.Minute, time.Minute, false, 0},
		{"9 min old, holder not live", 9 * time.Minute, 11 * time.Minute, false, 0},
		{"30 min old, holder live", 30 * time.Minute, 30 * time.Minute, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			s := w.session(t, "s")
			w.setState(t, s, now.Add(-tc.inactive))
			require.NoError(t, Take(ctx, w.d, w.wb, s, MergeClaimPrefix+"feature/acme", "", now.Add(-tc.age)))

			released, err := SweepStaleClaims(ctx, w.d, map[int64]bool{s: tc.live}, now)
			require.NoError(t, err)
			assert.Equal(t, tc.released, released)
		})
	}
}

// The 24 h rule does not reach a merge: claim: a fresh one stays however long
// its holder showed no activity.
func TestSweep_FreshMergeClaimOfAStaleHolderStays(t *testing.T) {
	w := newWorld(t)
	s := w.session(t, "s")
	ctx := context.Background()
	now := t0.Add(48 * time.Hour)
	w.setState(t, s, now.Add(-30*time.Hour))
	require.NoError(t, Take(ctx, w.d, w.wb, s, MergeClaimPrefix+"feature/acme", "", now.Add(-time.Minute)))

	released, err := SweepStaleClaims(ctx, w.d, nil, now)
	require.NoError(t, err)
	assert.Zero(t, released)
}

// A run launched after the live read may be missing from it, so the launch
// grace spares a merge: claim too.
func TestSweep_MergeClaimSparesALaunchWithinTheGrace(t *testing.T) {
	w := newWorld(t)
	s := w.session(t, "s")
	ctx := context.Background()
	now := t0.Add(time.Hour)
	w.setState(t, s, t0)
	require.NoError(t, Take(ctx, w.d, w.wb, s, MergeClaimPrefix+"feature/acme", "", t0))
	afterSweepRead = func() {
		_, err := w.d.Exec(`UPDATE terminal_sessions SET last_active_at = ? WHERE id = ?`, now.Format(claimTimeLayout), s)
		require.NoError(t, err)
	}
	t.Cleanup(func() { afterSweepRead = nil })

	released, err := SweepStaleClaims(ctx, w.d, nil, now)
	require.NoError(t, err)
	assert.Zero(t, released)
}

func TestSweep_OtherClaimsKeep24h(t *testing.T) {
	w := newWorld(t)
	s := w.session(t, "s")
	ctx := context.Background()
	now := t0.Add(48 * time.Hour)
	w.setState(t, s, now.Add(-23*time.Hour))
	for _, k := range []string{"migration:00277", "file:merge:notes"} {
		require.NoError(t, Take(ctx, w.d, w.wb, s, k, "", t0))
	}

	released, err := SweepStaleClaims(ctx, w.d, nil, now)
	require.NoError(t, err)
	assert.Zero(t, released)

	released, err = SweepStaleClaims(ctx, w.d, nil, now.Add(2*time.Hour))
	require.NoError(t, err)
	assert.EqualValues(t, 2, released)
}
