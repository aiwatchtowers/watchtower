package ownerlines

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/sessionfeed"
)

var pr48 = db.GuardPR{Repo: "acme/x", Number: 48, Branch: taskBranch, Base: "main", Default: "main"}

// wrote is SinceMergeMoment of p for the merge of pr48, run by runner.
func (f *fixture) wrote(p Place, runner int64) (bool, error) {
	f.t.Helper()
	if p.PR.Number == 0 {
		p.PR = pr48
		p.PR.Branch = p.Branch
	}
	f.tick()
	return f.r.SinceMergeMoment(context.Background(), p, runner)
}

func (f *fixture) wantWrote(want bool, p Place, runner int64, msg string) {
	f.t.Helper()
	wrote, err := f.wrote(p, runner)
	require.NoError(f.t, err, msg)
	assert.Equal(f.t, want, wrote, msg)
}

// landed records a merge of branch that landed now; errText is the item's.
func (f *fixture) landed(ref int64, branch, errText string, folder any) {
	f.t.Helper()
	f.exec(`INSERT INTO watchman_items (workbench_id, kind, ref_kind, ref_id, question, state, outcome, choice, error, workbench_folder_id, created_at, decided_at)
		VALUES (1, 'merge', 'round', ?, ?, 'done', 'merged', 'PR #40 into main', ?, ?, '2026-12-31T10:00:00Z', ?)`, ref, branch, errText, folder, f.clock.Format(time.RFC3339))
}

// allowed records the owner's yes to the merge of pr now.
func (f *fixture) allowed(ref int64, by string, pr db.GuardPR) {
	f.t.Helper()
	raw, err := json.Marshal(pr)
	require.NoError(f.t, err)
	f.exec(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, outcome, pass_by, pass_until, merge_pr, created_at)
		VALUES (1, 99, 'guard', 'guard', ?, 'done', 'parked', ?, ?, ?, '2026-12-31T10:00:00Z')`, ref, by, f.clock.Add(db.GuardPassFor).Format(time.RFC3339), string(raw))
}

// Each of the four moments hides the lines before it, and none after it.
func TestSinceMergeMoment_EachMoment(t *testing.T) {
	other := pr48
	other.Number, other.Branch = 49, "task/other"
	anotherRepo := pr48
	anotherRepo.Repo = "acme/y"
	sameBranch := db.GuardPR{Repo: "Acme/X", Number: 47, Branch: taskBranch}
	for name, c := range map[string]struct {
		moment func(f *fixture)
		hides  bool
	}{
		"the hand-over": {func(f *fixture) {
			f.exec(`DELETE FROM watchman_owner_sessions`)
			f.exec(`DELETE FROM watchman_owner_lines`)
			f.handOver(f.clock)
		}, true},
		"Watchman's approval":               {func(f *fixture) { f.approves(1, taskPlace, true, f.unread(taskPlace).ReadTo) }, true},
		"the owner's approval":              {func(f *fixture) { f.approves(1, taskPlace, false, nil) }, true},
		"an approval of another branch":     {func(f *fixture) { f.approves(1, umbrellaPlace, true, f.unread(umbrellaPlace).ReadTo) }, false},
		"a merge that landed":               {func(f *fixture) { f.landed(1, taskBranch, "", nil) }, true},
		"another branch landed":             {func(f *fixture) { f.landed(1, "task/other", "", nil) }, false},
		"the branch of another folder":      {func(f *fixture) { f.landed(1, taskBranch, "", 77) }, false},
		"his yes":                           {func(f *fixture) { f.allowed(1, "owner", pr48) }, true},
		"his yes, another PR of the branch": {func(f *fixture) { f.allowed(1, "owner", sameBranch) }, true},
		"his yes to another PR":             {func(f *fixture) { f.allowed(1, "owner", other) }, false},
		"his yes in another repository":     {func(f *fixture) { f.allowed(1, "owner", anotherRepo) }, false},
		"Watchman's pass":                   {func(f *fixture) { f.allowed(1, "watchman", pr48) }, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := setFixture(t, "claude")
			f.openIn(7, convA)
			f.wantWrote(false, taskPlace, 7, "no line")
			f.say(7, convA, wait)
			f.wantWrote(true, taskPlace, 7, "a line and no moment after it")
			f.tick()
			c.moment(f)
			f.wantWrote(!c.hides, taskPlace, 7, "a line before it")
			f.tick()
			f.say(7, convA, "one more thing")
			f.wantWrote(true, taskPlace, 7, "a line after it")
		})
	}
}

// A line in the second of a moment came after it; one written while the merge
// ran, before Watchman found that it landed, counts too.
func TestSinceMergeMoment_TheSameSecond(t *testing.T) {
	f := setFixture(t, "claude")
	f.say(7, convA, wait)
	line := f.unread(taskPlace).Lines[0].At
	f.clock = line
	f.allowed(1, "owner", pr48)
	f.wantWrote(true, taskPlace, 7, "his yes")

	f = setFixture(t, "claude")
	called := f.tick()
	f.say(7, convA, wait)
	f.tick()
	f.landed(1, taskBranch, db.WatchmanMergeCallPrefix+"#40 at "+called.Format(time.RFC3339), nil)
	f.wantWrote(true, taskPlace, 7, "after the merge was called")
}

func TestSinceMergeMoment_Sessions(t *testing.T) {
	f := setFixture(t, "claude")
	f.place(8, 0, 0)
	f.openIn(7, convA)
	f.say(8, convB, wait)
	f.wantWrote(false, taskPlace, 7, "a session beside the branch")
	f.wantWrote(true, taskPlace, 8, "the session that runs the merge")
	f.wantWrote(true, Place{WorkbenchID: 1}, 8, "nothing is known of the branch")
	f.wantWrote(false, Place{WorkbenchID: 1}, 7, "nothing is known of the branch")

	f.say(7, convA, wait)
	f.wantWrote(true, umbrellaPlace, 8, "the umbrella's pull request")
}

// Only the owner's approval settles a session nobody can read: not a line in it
// since, nor his yes to one merge.
func TestSinceMergeMoment_Lost(t *testing.T) {
	lost := func(t *testing.T, f *fixture) *LostError {
		t.Helper()
		_, err := f.wrote(taskPlace, 7)
		var lost *LostError
		require.ErrorAs(t, err, &lost)
		return lost
	}
	f := setFixture(t, "claude")
	f.say(7, convA, "start")
	f.remove(convA)
	assert.Equal(t, &LostError{Gone: []string{"Inbox cleanup"}}, lost(t, f))
	f.say(7, convB, "go on")
	assert.Equal(t, []string{"Inbox cleanup"}, lost(t, f).Gone, "a line since")
	f.tick()
	f.allowed(1, "owner", pr48)
	f.tick()
	assert.Equal(t, []string{"Inbox cleanup"}, lost(t, f).Gone, "his yes")
	f.approves(1, taskPlace, true, f.unread(taskPlace).ReadTo)
	assert.Equal(t, []string{"Inbox cleanup"}, lost(t, f).Gone, "Watchman's approval")
	f.tick()
	f.approves(2, taskPlace, false, nil)
	f.wantWrote(false, taskPlace, 7, "his approval")

	f = setFixture(t, "claude")
	f.place(8, 3, 7)
	f.openIn(7, convA)
	f.say(8, convB, wait)
	f.uncover(8)
	f.exec(`DELETE FROM watchman_arming WHERE ref_id = 7`)
	f.exec(`UPDATE terminal_sessions SET parent_session_id = NULL WHERE id = 8`)
	f.handOver(handedOver)
	p := taskPlace
	p.UmbrellaTargets = []int64{3}
	_, err := f.wrote(p, 7)
	var not *LostError
	require.ErrorAs(t, err, &not)
	assert.Equal(t, []string{"Inbox cleanup"}, not.NotHanded)
}

func TestSinceMergeMoment_Unread(t *testing.T) {
	f := setFixture(t, "claude")
	f.say(7, convA, "start")
	f.src.fail = func(context.Context, string) error { return errors.New("disk") }
	_, err := f.wrote(taskPlace, 7)
	require.ErrorIs(t, err, ErrUnread)
	f.src.fail = nil
	f.exec(`ALTER TABLE watchman_items RENAME COLUMN pass_by TO pass_by_gone`)
	_, err = f.wrote(taskPlace, 7)
	require.ErrorIs(t, err, ErrUnread, "his last yes")
}

// A big transcript is read from where it was saved; one never saved takes too
// long for the hook, and after a save by the daemon it does not.
func TestSinceMergeMoment_BigTranscript(t *testing.T) {
	const size = 200 << 20
	f := setFixture(t, "claude")
	f.startedWith("do the export")
	f.openIn(7, convA)
	f.stateOf(7, "working")
	f.append(convA, f.record("u1", "do the export", f.clock))
	tool, err := json.Marshal(map[string]any{"type": "user", "uuid": "r", "timestamp": "2026-12-31T10:00:00.000Z",
		"message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "x", "content": strings.Repeat("a line of a build\n", 50000)}}}})
	require.NoError(t, err)
	chunk := strings.Repeat(string(tool)+"\n", 20)
	for range size/len(chunk) + 1 {
		f.append(convA, chunk)
	}
	f.stateOf(7, "waiting")
	info, err := os.Stat(f.path(convA))
	require.NoError(t, err)
	require.Greater(t, info.Size(), int64(size))

	// A read from the start stands for one that is too slow, whatever this disk does.
	slow := true
	last := func() string {
		f.src.mu.Lock()
		defer f.src.mu.Unlock()
		reads := f.src.reads[convA]
		require.NotEmpty(t, reads)
		return reads[len(reads)-1]
	}
	f.src.fail = func(ctx context.Context, _ string) error {
		if slow && last() == "" {
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}
	hook := func() (bool, error) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		p := taskPlace
		p.PR = pr48
		f.tick()
		return f.r.SinceMergeMoment(ctx, p, 7)
	}
	_, err = hook()
	require.ErrorIs(t, err, ErrUnread)

	slow = false
	require.Equal(t, 1, f.saveDue())
	slow = true
	f.stateOf(7, "working")
	f.append(convA, chunk[:len(tool)+1])
	wrote, err := hook()
	require.NoError(t, err)
	assert.False(t, wrote, "the prompt an agent started it with is not his line")
	cursor, err := sessionfeed.ParseCursor(last())
	require.NoError(t, err)
	assert.Equal(t, info.Size(), cursor.Offset, "only the tail is read")
}
