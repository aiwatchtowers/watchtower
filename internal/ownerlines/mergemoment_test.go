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
		VALUES (1, 'merge', 'round', ?, ?, 'done', 'merged', 'PR #40 into main', ?, ?, ?, ?)`, ref, branch, errText, folder, f.clock.Format(time.RFC3339), f.clock.Format(time.RFC3339))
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
	anotherHost, sameHost := pr48, pr48
	anotherHost.Host, sameHost.Host = "git.example.com", "GitHub.com"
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
		"his yes on another host":           {func(f *fixture) { f.allowed(1, "owner", anotherHost) }, false},
		"his yes with the host named":       {func(f *fixture) { f.allowed(1, "owner", sameHost) }, true},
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

// The session that runs the merge and the one of the newest approval are not the
// same: a line in a sub-session of either stops it.
func TestSinceMergeMoment_SetsOfBothSessions(t *testing.T) {
	approvedBy := func(id int64) Place {
		p := taskPlace
		p.SessionID = id
		return p
	}
	t.Run("a sub-session was approved last", func(t *testing.T) {
		f := setFixture(t, "claude")
		f.openIn(7, convA)
		f.place(8, 3, 7)
		f.place(9, 3, 7)
		f.say(9, convC, wait)
		f.wantWrote(true, approvedBy(7), 7, "its own approval")
		f.wantWrote(true, approvedBy(8), 7, "the sub-session's")
		f.wantWrote(true, approvedBy(7), 8, "the sub-session runs it")
	})
	t.Run("the restarted parent of the one approved last", func(t *testing.T) {
		for _, where := range []struct {
			id   int64
			conv string
		}{{7, convA}, {9, convB}, {10, convC}} {
			f := newFixture(t, "claude")
			f.target(1, 0, true)
			f.place(7, 0, 0)
			f.place(8, 0, 7)
			f.place(9, 0, 7)
			f.onBranch(7, taskBranch)
			f.restarted(7, 10)
			f.say(where.id, where.conv, wait)
			p := approvedBy(8)
			p.TargetID = 0
			f.wantWrote(true, p, 8, "a line in "+where.conv)
		}
	})
	t.Run("an older session was approved last", func(t *testing.T) {
		f := setFixture(t, "claude")
		f.openIn(7, convA)
		f.place(5, 3, 0)
		f.place(9, 3, 7)
		f.say(9, convC, wait)
		f.wantWrote(true, approvedBy(5), 7, "a sub-session of the one that runs it")
		f.wantWrote(true, approvedBy(7), 5, "of the approved one")
	})
}

// A panic in a read is a failed read, and the next read of the session is not
// held up by it.
func TestSession_PanicInTheRead(t *testing.T) {
	f := setFixture(t, "claude")
	f.say(7, convA, wait)
	f.src.fail = func(context.Context, string) error { panic("disk") }
	_, err := f.read()
	require.ErrorIs(t, err, ErrUnread)
	_, err = f.wrote(taskPlace, 7)
	require.ErrorIs(t, err, ErrUnread)
	f.src.fail = nil
	assert.Equal(t, []string{wait}, f.lines())
}

// A merge somebody else made is found some time later: a line in between is not
// hidden by it.
func TestSinceMergeMoment_FoundLater(t *testing.T) {
	for name, known := range map[string]bool{"its own time is stored": true, "it is not": false} {
		t.Run(name, func(t *testing.T) {
			f := setFixture(t, "claude")
			f.say(7, convA, "start")
			merged := f.tick()
			if known {
				f.exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name) SELECT 1, ?, 0, 'owner', 'acme'
					WHERE NOT EXISTS (SELECT 1 FROM workbench_folders)`, f.folder)
				f.exec(`INSERT INTO workbench_pr_states (project_id, workbench_folder_id, ref, state, pr_number, merged_at, checked_at)
					SELECT 1, id, 'pr:40', 'merged', 40, ?, ? FROM workbench_folders WHERE workbench_id = 1`, merged.Format(time.RFC3339), merged.Format(time.RFC3339))
			}
			f.exec(`INSERT INTO watchman_items (workbench_id, kind, ref_kind, ref_id, question, state, outcome, choice, created_at, decided_at)
				VALUES (1, 'merge', 'round', 1, ?, 'done', 'merged', 'PR #40 into main', ?, ?)`, taskBranch, merged.Add(-time.Hour).Format(time.RFC3339), merged.Add(time.Hour).Format(time.RFC3339))
			f.wantWrote(!known, taskPlace, 7, "a line before the merge")
			f.tick()
			f.say(7, convA, wait)
			f.wantWrote(true, taskPlace, 7, "a line after it, before it was found")
		})
	}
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
