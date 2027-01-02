package ownerlines

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/sessionfeed"
)

const (
	folderRoot = "/tmp/acme"
	taskBranch = "task/export"
	umbrella   = "feature/export"
)

// target adds target id under parent (0 = none), with a goal when it is asked.
func (f *fixture) target(id, parent int64, goal bool) {
	f.t.Helper()
	f.exec(`INSERT INTO targets (id, text, level, custom_label, period_start, period_end, source_type, project_id, parent_id)
		VALUES (?, 'Export', 'custom', 'project', '2026-12-31', '2026-12-31', 'chat', 1, NULLIF(?, 0))`, id, parent)
	if goal {
		f.exec(`INSERT INTO watchman_goals (target_id, goal, updated_at, updated_by) VALUES (?, 'the export works', '2026-12-31T00:00:00Z', 'owner_ui')`, id)
	}
}

// place puts session id on target, under session parent (0 = none), adding it
// when it is not there.
func (f *fixture) place(id, target, parent int64) {
	f.t.Helper()
	if s, err := f.d.OwnerSessionNow(context.Background(), id); err == nil && s == nil {
		f.session(id)
	}
	f.exec(`UPDATE terminal_sessions SET target_id = NULLIF(?, 0), parent_session_id = NULLIF(?, 0) WHERE id = ?`, target, parent, id)
}

// save reads session id as its turn end does, so its place outlives it.
func (f *fixture) save(id int64) {
	f.t.Helper()
	_, err := f.r.Session(context.Background(), id)
	require.NoError(f.t, err)
}

func (f *fixture) deleteSession(id int64) {
	f.t.Helper()
	f.exec(`DELETE FROM terminal_sessions WHERE id = ?`, id)
}

func (f *fixture) set(p Place) []int64 {
	f.t.Helper()
	p.WorkbenchID = 1
	ids, err := f.r.MergeSet(context.Background(), p)
	require.NoError(f.t, err)
	return ids
}

func TestMergeSet_ATask(t *testing.T) {
	t.Run("sub-sessions at two levels, the middle one deleted", func(t *testing.T) {
		f := newFixture(t, "claude")
		f.target(1, 0, true)
		f.place(7, 1, 0)
		f.place(8, 1, 7)
		f.place(9, 1, 8)
		f.place(20, 1, 0) // of the same target, not of the task
		assert.Equal(t, []int64{7, 8, 9}, f.set(Place{SessionID: 7, TargetID: 1, Branch: taskBranch}))
		f.save(8)
		f.save(9)
		f.deleteSession(8)
		assert.Equal(t, []int64{7, 8, 9}, f.set(Place{SessionID: 7, TargetID: 1, Branch: taskBranch}))
		f.deleteSession(9)
		assert.Equal(t, []int64{7, 8, 9}, f.set(Place{SessionID: 7, TargetID: 1, Branch: taskBranch}))
	})
	t.Run("a session being deleted, a shell", func(t *testing.T) {
		f := newFixture(t, "claude")
		f.place(8, 0, 7)
		f.place(9, 0, 7)
		f.exec(`UPDATE terminal_sessions SET delete_requested_at = '2026-12-31T10:00:00Z' WHERE id = 8`)
		f.exec(`UPDATE terminal_sessions SET kind = 'shell' WHERE id = 9`)
		assert.Equal(t, []int64{7, 8}, f.set(Place{SessionID: 7, Branch: taskBranch}))
	})
	t.Run("shells are not read one by one", func(t *testing.T) {
		f := newFixture(t, "claude")
		f.place(8, 0, 7)
		f.exec(`UPDATE terminal_sessions SET delete_requested_at = '2026-12-31T10:00:00Z' WHERE id = 8`)
		for id := int64(100); id < 150; id++ {
			f.place(id, 0, 0)
		}
		// A read of one of them by its id fails.
		f.exec(`UPDATE terminal_sessions SET kind = 'shell', agent_background = 'x' WHERE id >= 100`)
		_, err := f.d.GetTerminalSession(100)
		require.Error(t, err)
		assert.Equal(t, []int64{7, 8}, f.set(Place{SessionID: 7, Branch: taskBranch}))
	})
	t.Run("the session Watchman restarted, with its sub-session", func(t *testing.T) {
		f := newFixture(t, "claude")
		f.target(1, 0, true)
		f.place(7, 1, 0)
		f.place(5, 1, 0)
		f.place(6, 1, 5)
		f.exec(`INSERT INTO watchman_starts (target_id, cause, session_id, replaces_session_id, started_at, ok) VALUES (1, 'restart', 7, 5, '2026-12-31T10:00:00Z', 1)`)
		assert.Equal(t, []int64{5, 6, 7}, f.set(Place{SessionID: 7, TargetID: 1, Branch: taskBranch}))
	})
	t.Run("the target carries the branch: every session on it", func(t *testing.T) {
		f := newFixture(t, "claude")
		f.target(1, 0, true)
		f.place(7, 1, 0)
		f.place(20, 1, 0)
		assert.Equal(t, []int64{7, 20}, f.set(Place{SessionID: 7, TargetID: 1, UmbrellaTargets: []int64{1}, Branch: taskBranch}))
	})
}

func TestMergeSet_AnUmbrella(t *testing.T) {
	of := Place{TargetID: 2, UmbrellaTargets: []int64{2}, Branch: umbrella}
	// 1 is the project, 2 the umbrella, 3 a task, 4 a sibling of the umbrella.
	setup := func(t *testing.T) *fixture {
		f := newFixture(t, "claude")
		f.target(1, 0, true)
		f.target(2, 1, true)
		f.target(3, 2, false)
		f.target(4, 1, false)
		f.place(7, 3, 0)
		f.place(8, 2, 0)
		f.place(20, 4, 0)
		f.place(21, 1, 0)
		return f
	}
	t.Run("the whole subtree, finished and deleted sessions too", func(t *testing.T) {
		f := setup(t)
		f.exec(`UPDATE terminal_sessions SET finished_at = '2026-12-31T10:00:00Z' WHERE id = 8`)
		f.save(7)
		f.deleteSession(7)
		assert.Equal(t, []int64{7, 8}, f.set(of))
	})
	t.Run("inner goals, live, reached and two deep", func(t *testing.T) {
		f := setup(t)
		f.target(30, 3, true)
		f.target(31, 30, true)
		f.place(9, 30, 0)
		f.place(10, 31, 0)
		assert.Equal(t, []int64{7, 8, 9, 10}, f.set(of))
		f.exec(`UPDATE watchman_goals SET reached_at = '2026-12-31T10:00:00Z' WHERE target_id = 30`)
		assert.Equal(t, []int64{7, 8, 9, 10}, f.set(of))
	})
	t.Run("a target moved out, and back", func(t *testing.T) {
		f := setup(t)
		f.exec(`UPDATE targets SET parent_id = 4 WHERE id = 3`)
		assert.Equal(t, []int64{8}, f.set(of))
		f.exec(`UPDATE targets SET parent_id = 2 WHERE id = 3`)
		assert.Equal(t, []int64{7, 8}, f.set(of))
	})
	t.Run("a deleted target: by the goals saved with the session", func(t *testing.T) {
		f := setup(t)
		f.target(30, 1, true) // another goal
		f.target(31, 30, false)
		f.place(9, 31, 0)
		for _, id := range []int64{7, 9} {
			f.save(id)
		}
		f.exec(`DELETE FROM targets WHERE id IN (3, 31)`)
		assert.Equal(t, []int64{7, 8}, f.set(of))
	})
	t.Run("a deleted target whose nearest goal is above the umbrella counts", func(t *testing.T) {
		f := setup(t)
		f.exec(`DELETE FROM watchman_goals WHERE target_id = 2`)
		f.save(7)
		f.exec(`DELETE FROM targets WHERE id = 3`)
		assert.Equal(t, []int64{7, 8}, f.set(of))
	})
	t.Run("a helper whose approved work waits for a session of the set", func(t *testing.T) {
		f := setup(t)
		f.place(9, 4, 0)
		f.place(10, 4, 0)
		for session, parent := range map[int64]int64{9: 7, 10: 20} {
			f.exec(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, question, state, outcome, error, created_at)
				VALUES (1, ?, 'review_code', 'session', ?, '', 'done', 'approved', ?, '2026-12-31T10:00:00Z')`, session, session, db.HelperMergeWaits(parent, taskBranch))
		}
		assert.Equal(t, []int64{7, 8, 9}, f.set(of))
	})
	t.Run("a session started to fix the merge of the branch", func(t *testing.T) {
		f := setup(t)
		f.place(9, 4, 0)
		f.place(10, 4, 0)
		for session, branch := range map[int64]string{9: umbrella, 10: taskBranch} {
			f.exec(`INSERT INTO watchman_items (id, workbench_id, kind, ref_kind, ref_id, question, state, outcome, created_at)
				VALUES (?, 1, 'merge', 'target', ?, ?, 'done', 'parked', '2026-12-31T10:00:00Z')`, 100+session, session, branch)
			f.exec(`INSERT INTO watchman_starts (target_id, cause, item_id, session_id, started_at, ok) VALUES (2, 'fix', ?, ?, '2026-12-31T10:00:00Z', 1)`, 100+session, session)
		}
		assert.Equal(t, []int64{7, 8, 9}, f.set(of))
	})
	t.Run("another workbench", func(t *testing.T) {
		f := setup(t)
		f.exec(`INSERT INTO projects (id, name, folder_path) VALUES (2, 'other', '/tmp/other')`)
		f.exec(`UPDATE terminal_sessions SET project_id = 2 WHERE id = 8`)
		assert.Equal(t, []int64{7}, f.set(of))
	})
}

// The set is the subtree of every target that carries the branch: of an umbrella
// and its leaf with one branch the umbrella's, whatever lies between the two.
func TestMergeSet_EveryTargetWithTheBranch(t *testing.T) {
	// 1 is the project, 2 the umbrella, 3 in between, 4 the leaf, 5 beside 3.
	setup := func(t *testing.T, branches map[int64]string) *fixture {
		f := newFixture(t, "claude")
		f.target(1, 0, true)
		f.target(2, 1, true)
		f.target(3, 2, false)
		f.target(4, 3, false)
		f.target(5, 2, false)
		for id, b := range branches {
			f.exec(`UPDATE targets SET branch = ? WHERE id = ?`, b, id)
		}
		f.place(7, 4, 0)
		f.place(8, 5, 0)
		f.place(20, 1, 0)
		return f
	}
	for _, tc := range []struct {
		name     string
		branches map[int64]string
		carry    []int64
		want     []int64
	}{
		{"its parent carries it too", map[int64]string{4: umbrella, 3: umbrella}, []int64{3, 4}, []int64{7}},
		{"the first and the third level", map[int64]string{4: umbrella, 2: umbrella}, []int64{2, 4}, []int64{7, 8}},
		{"another branch in between", map[int64]string{4: umbrella, 3: "feature/other", 2: " " + umbrella}, []int64{2, 4}, []int64{7, 8}},
		{"another branch above", map[int64]string{4: umbrella, 2: "feature/other"}, []int64{4}, []int64{7}},
		{"the umbrella's only", map[int64]string{2: umbrella}, []int64{2}, []int64{7, 8}},
		{"two apart", map[int64]string{3: umbrella, 5: umbrella}, []int64{3, 5}, []int64{7, 8}},
		{"one the session is not under", map[int64]string{5: umbrella}, []int64{5}, []int64{7, 8}},
		{"nobody's", nil, nil, []int64{7}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t, tc.branches)
			carry, err := f.d.TargetsCarrying(context.Background(), umbrella)
			require.NoError(t, err)
			assert.Equal(t, tc.carry, carry)
			assert.Equal(t, tc.want, f.set(Place{SessionID: 7, TargetID: 4, UmbrellaTargets: carry, Branch: umbrella}))
		})
	}
}

var (
	taskPlace     = Place{WorkbenchID: 1, SessionID: 7, TargetID: 3, FolderRoot: folderRoot, Branch: taskBranch}
	umbrellaPlace = Place{WorkbenchID: 1, TargetID: 2, UmbrellaTargets: []int64{2}, FolderRoot: folderRoot, Branch: umbrella}
)

// setFixture has umbrella 2 over task 3, with session 7 on the task.
func setFixture(t *testing.T, kind string) *fixture {
	f := newFixture(t, kind)
	f.target(2, 0, true)
	f.target(3, 2, false)
	f.place(7, 3, 0)
	return f
}

// say is a turn of session id in conv.
func (f *fixture) say(id int64, conv, text string) {
	f.t.Helper()
	if !f.opened[conv] {
		f.openIn(id, conv)
	}
	f.stateOf(id, "working")
	at := f.tick()
	f.append(conv, f.record("u"+at.Format("150405"), text, at))
	f.stateOf(id, "waiting")
	f.tick()
}

func (f *fixture) unread(p Place) SetRead {
	f.t.Helper()
	f.tick()
	read, err := f.r.Unread(context.Background(), p)
	require.NoError(f.t, err)
	return read
}

func setTexts(read SetRead) []string {
	out := []string{}
	for _, l := range read.Lines {
		out = append(out, l.Text)
	}
	return out
}

// approves records round as an approval of p's branch: Watchman's, with what it
// read, or the owner's own now.
func (f *fixture) approves(round int64, p Place, twin bool, readTo map[int64]time.Time) {
	f.t.Helper()
	if twin {
		f.exec(`INSERT INTO watchman_items (workbench_id, kind, ref_kind, ref_id, question, state, outcome, round_id, created_at)
			VALUES (1, 'review_code', 'session', ?, '', 'done', 'approved', ?, '2026-12-31T10:00:00Z')`, round, round)
	} else {
		readTo = map[int64]time.Time{p.SessionID: f.clock.Truncate(time.Second)}
	}
	require.NoError(f.t, f.d.WithTx(func(tx *sql.Tx) error {
		return db.SaveOwnerReadsTx(tx, round, p.WorkbenchID, p.FolderRoot, p.Branch, readTo)
	}))
}

func TestUnread_LinesOfEverySession(t *testing.T) {
	for _, kind := range []string{"claude", "codex"} {
		t.Run(kind, func(t *testing.T) {
			f := setFixture(t, kind)
			f.place(8, 2, 0)
			f.say(8, convB, "start with the parser")
			f.say(7, convA, wait)
			read := f.unread(umbrellaPlace)
			assert.Equal(t, []string{"start with the parser", wait}, setTexts(read))
			assert.Equal(t, int64(8), read.Lines[0].SessionID)
			assert.Equal(t, "Inbox cleanup", read.Lines[0].Title)
			assert.Empty(t, read.Gone)
			assert.Empty(t, read.NotHanded)
			assert.Len(t, read.ReadTo, 2)
			assert.Equal(t, []string{wait}, setTexts(f.unread(taskPlace)))
		})
	}
}

func TestUnread_Approvals(t *testing.T) {
	t.Run("the task's approval does not hide its line from the umbrella", func(t *testing.T) {
		f := setFixture(t, "claude")
		f.say(7, convA, wait)
		f.approves(1, taskPlace, true, f.unread(taskPlace).ReadTo)
		assert.Empty(t, setTexts(f.unread(taskPlace)))
		assert.Equal(t, []string{wait}, setTexts(f.unread(umbrellaPlace)))
	})
	t.Run("Watchman's covers what it read and nothing later", func(t *testing.T) {
		f := setFixture(t, "claude")
		f.say(7, convA, "looks good")
		f.approves(1, umbrellaPlace, true, f.unread(umbrellaPlace).ReadTo)
		f.say(7, convA, wait)
		f.place(8, 2, 0) // a session added later
		f.say(8, convB, "and the docs")
		assert.Equal(t, []string{wait, "and the docs"}, setTexts(f.unread(umbrellaPlace)))
	})
	t.Run("the owner's covers every session up to it", func(t *testing.T) {
		f := setFixture(t, "claude")
		f.place(8, 2, 0)
		f.say(7, convA, wait)
		f.say(8, convB, "and the docs")
		f.approves(1, umbrellaPlace, false, nil)
		assert.Empty(t, setTexts(f.unread(umbrellaPlace)))
		f.say(8, convB, "one more thing")
		assert.Equal(t, []string{"one more thing"}, setTexts(f.unread(umbrellaPlace)))
	})
	t.Run("another folder's, another branch's", func(t *testing.T) {
		f := setFixture(t, "claude")
		f.say(7, convA, wait)
		p := taskPlace
		p.FolderRoot = "/tmp/other"
		f.approves(1, p, false, nil)
		assert.Equal(t, []string{wait}, setTexts(f.unread(taskPlace)))
	})
	t.Run("a line in the second of the owner's approval came after it", func(t *testing.T) {
		f := setFixture(t, "claude")
		f.open(convA)
		f.state("working")
		at := f.tick()
		f.append(convA, f.record("u1", wait, at))
		f.approves(1, taskPlace, false, nil)
		f.state("waiting")
		assert.Equal(t, []string{wait}, setTexts(f.unread(taskPlace)))
	})
	t.Run("a line in the second of the newest one Watchman read is new", func(t *testing.T) {
		f := setFixture(t, "claude")
		f.open(convA)
		f.state("working")
		at := f.tick()
		f.append(convA, f.record("u1", "looks good", at))
		readTo := f.unread(taskPlace).ReadTo
		f.approves(1, taskPlace, true, readTo)
		assert.Empty(t, setTexts(f.unread(taskPlace)), "one it read is not new")
		f.append(convA, f.record("u2", wait, at))
		f.state("waiting")
		assert.Equal(t, []string{wait}, setTexts(f.unread(taskPlace)))
	})
}

func TestUnread_SkipsASessionWithNoTurnSince(t *testing.T) {
	for _, twin := range []bool{true, false} {
		f := setFixture(t, "claude")
		f.place(8, 2, 0)
		f.say(7, convA, wait)
		f.say(8, convB, "and the docs")
		f.approves(1, umbrellaPlace, twin, f.unread(umbrellaPlace).ReadTo)
		f.src.reads = map[string][]string{}
		assert.Empty(t, setTexts(f.unread(umbrellaPlace)))
		assert.Empty(t, f.src.reads, "twin %v", twin)
		f.say(8, convB, "one more thing")
		assert.Equal(t, []string{"one more thing"}, setTexts(f.unread(umbrellaPlace)))
		assert.Empty(t, f.src.reads[convA], "twin %v", twin)
		assert.NotEmpty(t, f.src.reads[convB], "twin %v", twin)
	}
}

func TestUnread_AFailedReadFailsTheSet(t *testing.T) {
	f := setFixture(t, "claude")
	f.place(8, 2, 0)
	f.say(7, convA, wait)
	f.say(8, convB, "and the docs")
	f.src.fail = func(_ context.Context, conv string) error {
		if conv == convB {
			return errors.New("disk")
		}
		return nil
	}
	read, err := f.r.Unread(context.Background(), umbrellaPlace)
	require.ErrorIs(t, err, ErrUnread)
	assert.Empty(t, read.Lines, "half a set is no set")

	f.src.fail = nil
	ctx, cancel := context.WithCancel(context.Background())
	f.src.fail = func(_ context.Context, conv string) error {
		if conv == convA {
			cancel() // the time of the set is up after its first session
		}
		return nil
	}
	_, err = f.r.Unread(ctx, umbrellaPlace)
	require.ErrorIs(t, err, ErrUnread, "a session not reached is not an empty one")
}

// A line typed into a session already read, while the others are read: the read
// took long, so it is made again.
func TestUnread_ALineWhileTheOthersAreRead(t *testing.T) {
	// Each read of the second session takes d; during runs in the first one.
	setup := func(t *testing.T, d time.Duration, during func(f *fixture)) *fixture {
		f := setFixture(t, "claude")
		f.place(8, 2, 0)
		f.say(7, convA, "start with the parser")
		f.say(8, convB, "and the docs")
		first := true
		f.src.fail = func(_ context.Context, conv string) error {
			if conv == convB {
				f.clock = f.clock.Add(d)
				if first {
					first = false
					during(f)
				}
			}
			return nil
		}
		return f
	}
	writes := func(f *fixture) { f.say(7, convA, wait) }

	// Slow once, then quick.
	f := setup(t, 0, func(f *fixture) {
		f.clock = f.clock.Add(2 * time.Second)
		writes(f)
	})
	read, err := f.r.Unread(context.Background(), umbrellaPlace)
	require.NoError(t, err)
	assert.Contains(t, setTexts(read), wait)

	// Slow each time: nobody knows.
	f = setup(t, 2*time.Second, func(*fixture) {})
	read, err = f.r.Unread(context.Background(), umbrellaPlace)
	require.ErrorIs(t, err, ErrUnread)
	assert.Empty(t, read.Lines)
	assert.Len(t, f.src.reads[convB], setTries)

	// Quick: one read is enough.
	f = setup(t, time.Second, func(*fixture) {})
	f.unread(umbrellaPlace)
	assert.Len(t, f.src.reads[convB], 1)
}

func TestUnread_GoneIsSettledByTheOwnersApprovalOnly(t *testing.T) {
	for _, kind := range []string{"claude", "codex"} {
		t.Run(kind, func(t *testing.T) {
			f := setFixture(t, kind)
			f.say(7, convA, "looks good")
			f.say(7, convB, "go on")
			f.remove(convA) // never saved
			read := f.unread(umbrellaPlace)
			assert.Equal(t, []string{"Inbox cleanup"}, read.Gone)
			assert.Equal(t, []string{"go on"}, setTexts(read))

			f.approves(1, umbrellaPlace, true, read.ReadTo)
			f.say(7, convB, "thanks")
			_, err := f.r.Session(context.Background(), 7)
			require.NoError(t, err, "his line settles it for other decisions")
			assert.Equal(t, []string{"Inbox cleanup"}, f.unread(umbrellaPlace).Gone, "but not for a merge, nor does Watchman's approval")

			f.tick()
			f.approves(2, umbrellaPlace, false, nil)
			assert.Empty(t, f.unread(umbrellaPlace).Gone)
			f.say(7, convB, "one more thing")
			read = f.unread(umbrellaPlace)
			assert.Empty(t, read.Gone, "new turns in its other conversation bring nothing back")
			assert.Equal(t, []string{"one more thing"}, setTexts(read))
		})
	}
}

// uncover takes session id back.
func (f *fixture) uncover(id int64) {
	f.t.Helper()
	f.exec(`DELETE FROM watchman_arming WHERE ref_id = ?`, id)
}

func TestUnread_NotHandedOver(t *testing.T) {
	// 8 is a session of the umbrella Watchman does not cover.
	setup := func(t *testing.T) *fixture {
		f := setFixture(t, "claude")
		f.place(8, 2, 0)
		f.uncover(8)
		f.exec(`UPDATE terminal_sessions SET title = 'The docs' WHERE id = 8`)
		f.say(7, convA, "looks good")
		return f
	}
	docs := []string{"The docs"}
	place := umbrellaPlace
	place.SessionID = 7

	t.Run("it had a turn: named, and not read", func(t *testing.T) {
		f := setup(t)
		f.say(8, convB, wait)
		read := f.unread(place)
		assert.Equal(t, docs, read.NotHanded)
		assert.Equal(t, []string{"looks good"}, setTexts(read))
		assert.Empty(t, f.src.reads[convB], "WATCHMAN-04")

		f.approves(1, place, true, read.ReadTo)
		assert.Equal(t, docs, f.unread(place).NotHanded, "Watchman's approval settles nothing")
		f.tick()
		f.approves(2, place, false, nil)
		assert.Empty(t, f.unread(place).NotHanded)
		f.say(8, convB, "another")
		assert.Equal(t, docs, f.unread(place).NotHanded, "a turn after his approval")
	})
	t.Run("it never ran", func(t *testing.T) {
		assert.Empty(t, setup(t).unread(place).NotHanded)
	})
	t.Run("no time of a turn", func(t *testing.T) {
		f := setup(t)
		f.exec(`UPDATE terminal_sessions SET launch_gen = 2, agent_state = NULL, agent_state_at = NULL WHERE id = 8`)
		assert.Equal(t, docs, f.unread(place).NotHanded)
		f.approves(1, place, false, nil)
		assert.Equal(t, docs, f.unread(place).NotHanded, "nothing says that his approval came after the turn")
	})
	t.Run("a turn that runs since before his approval", func(t *testing.T) {
		f := setup(t)
		f.openIn(8, convB)
		f.stateOf(8, "working")
		f.tick()
		f.tick()
		f.approves(1, place, false, nil)
		assert.Equal(t, docs, f.unread(place).NotHanded, "he may have written in it after that")
		f.stateOf(8, "waiting")
		f.tick()
		f.tick()
		f.approves(2, place, false, nil)
		assert.Empty(t, f.unread(place).NotHanded)
	})
	// running has the agent of session 8 stop in a turn: dead, its row says
	// "working" for ever.
	running := func(f *fixture, live Live) {
		f.openIn(8, convB)
		f.stateOf(8, "working")
		f.tick()
		f.tick()
		f.r.live = live
	}
	up := func(ids ...int64) Live {
		return func(context.Context) (map[int64]bool, error) {
			live := map[int64]bool{}
			for _, id := range ids {
				live[id] = true
			}
			return live, nil
		}
	}
	t.Run("killed in a turn", func(t *testing.T) {
		f := setup(t)
		running(f, up(7))
		assert.Equal(t, docs, f.unread(place).NotHanded, "he may have written in that turn")
		f.approves(1, place, false, nil)
		assert.Empty(t, f.unread(place).NotHanded)
	})
	t.Run("killed in a turn before the hand-over", func(t *testing.T) {
		f := setup(t)
		running(f, up(7))
		f.handOver(f.tick())
		assert.Empty(t, f.unread(place).NotHanded)
	})
	t.Run("in a turn, alive or perhaps", func(t *testing.T) {
		for name, live := range map[string]Live{"alive": up(7, 8), "not known": func(context.Context) (map[int64]bool, error) { return nil, errors.New("no host") }} {
			f := setup(t)
			running(f, live)
			f.handOver(f.tick())
			f.approves(1, place, false, nil)
			assert.Equal(t, docs, f.unread(place).NotHanded, name)
		}
	})
	t.Run("its last turn was before the hand-over", func(t *testing.T) {
		f := setup(t)
		f.say(8, convB, wait)
		f.handOver(f.tick())
		assert.Empty(t, f.unread(place).NotHanded)
	})
	t.Run("an agent Watchman cannot cover", func(t *testing.T) {
		f := setup(t)
		f.exec(`UPDATE terminal_sessions SET kind = 'agy' WHERE id = 8`)
		require.NoError(t, f.d.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: 8, ArmedAt: handedOver, ArmedBy: "desktop"}))
		f.stateOf(8, "waiting")
		assert.Equal(t, docs, f.unread(place).NotHanded)
	})
	t.Run("taken back with saved lines", func(t *testing.T) {
		f := setup(t)
		f.exec(`INSERT INTO watchman_arming (scope, ref_id, armed_at, armed_by) VALUES ('session', 8, ?, 'desktop')`, handedOver.Format(time.RFC3339))
		f.say(8, convB, wait)
		f.save(8)
		f.uncover(8)
		f.src.reads = map[string][]string{}
		read := f.unread(place)
		assert.Equal(t, []string{"looks good", wait}, setTexts(read))
		assert.Empty(t, read.NotHanded, "all of it is saved")
		f.say(8, convB, "and the docs")
		read = f.unread(place)
		assert.Equal(t, []string{"looks good", wait}, setTexts(read))
		assert.Equal(t, docs, read.NotHanded, "a turn since")
		assert.Empty(t, f.src.reads[convB])
	})
	t.Run("taken back during the read, with saved lines", func(t *testing.T) {
		f := setup(t)
		f.exec(`INSERT INTO watchman_arming (scope, ref_id, armed_at, armed_by) VALUES ('session', 8, ?, 'desktop')`, handedOver.Format(time.RFC3339))
		f.say(8, convB, wait)
		f.save(8)
		f.say(8, convB, "and the docs")
		f.src.reads = map[string][]string{}
		asked := 0
		f.r.now = func() time.Time { // the set's start, the look at 7, its read, the look at 8, its read
			if asked++; asked == 5 {
				f.uncover(8)
			}
			return f.clock
		}
		_, err := f.r.Unread(context.Background(), place)
		require.ErrorIs(t, err, ErrUnread)
		require.ErrorIs(t, err, ErrNotCovered)
		assert.Empty(t, f.src.reads[convB])
	})
	t.Run("being deleted", func(t *testing.T) {
		f := setup(t)
		f.exec(`INSERT INTO watchman_arming (scope, ref_id, armed_at, armed_by) VALUES ('session', 8, ?, 'desktop')`, handedOver.Format(time.RFC3339))
		f.say(8, convB, wait)
		f.exec(`UPDATE terminal_sessions SET delete_requested_at = '2026-12-31T10:00:00Z' WHERE id = 8`)
		assert.Equal(t, docs, f.unread(place).NotHanded, "nothing of it is saved")
		f.exec(`UPDATE terminal_sessions SET delete_requested_at = NULL WHERE id = 8`)
		f.save(8)
		f.exec(`UPDATE terminal_sessions SET delete_requested_at = '2026-12-31T10:00:00Z' WHERE id = 8`)
		read := f.unread(place)
		assert.Empty(t, read.NotHanded)
		assert.Equal(t, []string{"looks good", wait}, setTexts(read))
	})
}

func TestUnread_ADoubtfulLineKeepsItsMark(t *testing.T) {
	f := setFixture(t, "claude")
	f.say(7, convA, wait)
	f.save(7)
	f.exec(`UPDATE watchman_owner_lines SET text = ? || text`, sessionfeed.DoubtMark)
	assert.Equal(t, []string{sessionfeed.DoubtMark + wait}, setTexts(f.unread(taskPlace)))
}

// onBranch notes that session id worked on branch.
func (f *fixture) onBranch(id int64, branch string) {
	f.t.Helper()
	f.exec(`INSERT INTO terminal_session_worktrees (session_id, root, branch, first_at) VALUES (?, '/tmp/acme', ?, '2026-12-31T09:00:00.000Z')`, id, branch)
}

// restarted notes that Watchman restarted session old as id, with the rows of
// old's worktree, as a stall restart leaves it.
func (f *fixture) restarted(old, id int64) {
	f.t.Helper()
	f.place(id, 0, 0)
	f.exec(`UPDATE terminal_sessions SET (target_id, parent_session_id) = (SELECT target_id, parent_session_id FROM terminal_sessions WHERE id = ?) WHERE id = ?`, old, id)
	f.exec(`INSERT INTO watchman_starts (target_id, cause, session_id, replaces_session_id, started_at, ok) VALUES (1, 'restart', ?, ?, '2026-12-31T10:00:00Z', 1)`, id, old)
	f.exec(`UPDATE terminal_session_worktrees SET session_id = ? WHERE session_id = ?`, id, old)
}

// restartedByChat notes that the owner's restart_session started id in the place
// of old.
func (f *fixture) restartedByChat(old, id int64) {
	f.t.Helper()
	f.place(id, 0, 0)
	f.exec(`UPDATE terminal_sessions SET (target_id, parent_session_id) = (SELECT target_id, parent_session_id FROM terminal_sessions WHERE id = ?) WHERE id = ?`, old, id)
	require.NoError(f.t, f.d.HandOverSessionWorktree(old, id))
}

// Every way a session is tied to the branch of helper 8, whose parent is 7 and
// whose sibling is 9.
func TestMergeSet_TiesToTheBranch(t *testing.T) {
	helper := Place{SessionID: 8, Branch: taskBranch}
	on := func(ids ...int64) func(f *fixture) {
		return func(f *fixture) {
			for _, id := range ids {
				f.onBranch(id, taskBranch)
			}
		}
	}
	for name, c := range map[string]struct {
		set  func(f *fixture)
		of   Place
		want []int64
	}{
		"the parent worked on it": {on(7), helper, []int64{7, 8, 9}},
		"on another one":          {func(f *fixture) { f.onBranch(7, "task/other") }, helper, []int64{8}},
		"not known to":            {func(*fixture) {}, helper, []int64{8}},
		"an approval of it read him": {func(f *fixture) {
			f.approves(1, Place{WorkbenchID: 1, FolderRoot: folderRoot, Branch: taskBranch}, true, map[int64]time.Time{7: f.clock})
		}, helper, []int64{7, 8, 9}},
		"the parent is deleted":          {func(f *fixture) { f.save(7); f.save(8); f.save(9); f.deleteSession(7) }, helper, []int64{7, 8, 9}},
		"all work is on main":            {func(f *fixture) { f.onBranch(7, "main") }, Place{SessionID: 8, Branch: "main"}, []int64{8}},
		"no branch":                      {func(f *fixture) { f.onBranch(7, "") }, Place{SessionID: 8}, []int64{8}},
		"the parent's parent worked on":  {func(f *fixture) { f.place(6, 0, 0); f.place(7, 0, 6); f.onBranch(6, taskBranch) }, helper, []int64{6, 7, 8, 9}},
		"a sub-session of a sub-session": {func(f *fixture) { f.place(11, 0, 9); f.onBranch(7, taskBranch) }, helper, []int64{7, 8, 9, 11}},

		"the parent restarted":                {func(f *fixture) { f.onBranch(7, taskBranch); f.restarted(7, 10) }, helper, []int64{7, 8, 9, 10}},
		"the parent worked on it, taken back": {func(f *fixture) { f.onBranch(7, taskBranch); f.uncover(7) }, helper, []int64{7, 8, 9}},
		"the parent restarted, taken back":    {func(f *fixture) { f.onBranch(7, taskBranch); f.restarted(7, 10); f.uncover(7); f.uncover(10) }, helper, []int64{7, 8, 9, 10}},
		"the helper restarted, the parent taken back": {func(f *fixture) { f.onBranch(7, taskBranch); f.restarted(8, 10); f.uncover(7) },
			Place{SessionID: 10, Branch: taskBranch}, []int64{7, 8, 9, 10}},
		"the parent restarted twice, with a helper of each": {func(f *fixture) {
			f.onBranch(7, taskBranch)
			f.restarted(7, 10)
			f.place(11, 0, 10)
			f.restarted(10, 12)
			f.place(13, 0, 12)
		}, helper, []int64{7, 8, 9, 10, 11, 12, 13}},
		"the parent restarted, its new session being deleted": {func(f *fixture) {
			f.onBranch(7, taskBranch)
			f.restartedByChat(7, 10)
			f.exec(`UPDATE terminal_sessions SET delete_requested_at = '2026-12-31T10:00:00Z' WHERE id = 10`)
		}, helper, []int64{7, 8, 9, 10}},
		"the parent restarted, then deleted": {func(f *fixture) {
			f.onBranch(7, taskBranch)
			f.restarted(7, 10)
			for _, id := range []int64{7, 8, 9, 10} {
				f.save(id)
			}
			f.deleteSession(7)
		}, helper, []int64{7, 8, 9, 10}},
		"the parent's parent restarted": {func(f *fixture) {
			f.place(6, 0, 0)
			f.place(7, 0, 6)
			f.onBranch(6, taskBranch)
			f.restarted(6, 10)
		}, helper, []int64{6, 7, 8, 9, 10}},
		"the parent restarted on another branch": {func(f *fixture) { f.onBranch(7, "task/other"); f.restarted(7, 10) }, helper, []int64{8}},
		"the parent restarted by a check-in": {func(f *fixture) {
			f.place(10, 0, 0)
			f.onBranch(10, taskBranch)
			f.uncover(10)
			f.exec(`UPDATE watchman_arming SET replaced_by_session_id = 10 WHERE ref_id = 7`)
		}, helper, []int64{7, 8, 9, 10}},
		"the parent restarted from the chat": {func(f *fixture) { f.onBranch(7, taskBranch); f.restartedByChat(7, 10) }, helper, []int64{7, 8, 9, 10}},
		"restarted from the chat, no one on the branch": {func(f *fixture) { f.place(11, 0, 8); f.restartedByChat(8, 10) },
			Place{SessionID: 10, Branch: taskBranch}, []int64{8, 10, 11}},
		"restarted from the chat, the first one deleted": {func(f *fixture) {
			f.place(11, 0, 8)
			f.save(8)
			f.save(11)
			f.restartedByChat(8, 10)
			f.deleteSession(8)
		}, Place{SessionID: 10, Branch: taskBranch}, []int64{8, 10, 11}},
		"restarted twice from the chat, the one in between deleted": {func(f *fixture) {
			f.restartedByChat(8, 10)
			f.save(10)
			f.restartedByChat(10, 12)
			f.deleteSession(10)
		}, Place{SessionID: 12, Branch: taskBranch}, []int64{8, 10, 12}},
		// The same target and parent do not make a restart.
		"a later session where the parent stood": {func(f *fixture) {
			f.place(7, 1, 0)
			f.place(10, 1, 0)
			f.onBranch(10, taskBranch)
			f.uncover(10)
		}, helper, []int64{8}},

		"the helper restarted": {func(f *fixture) { f.onBranch(8, taskBranch); f.restarted(8, 10) }, helper, []int64{8, 10}},
		"the helper restarted, by the new one": {func(f *fixture) { f.onBranch(8, taskBranch); f.restarted(8, 10) },
			Place{SessionID: 10, Branch: taskBranch}, []int64{8, 10}},
		"the helper restarted, the parent on the branch": {func(f *fixture) { f.onBranch(7, taskBranch); f.restarted(8, 10) },
			Place{SessionID: 10, Branch: taskBranch}, []int64{7, 8, 9, 10}},

		"no kinship, handed over":     {func(f *fixture) { f.place(20, 0, 0); f.onBranch(20, taskBranch) }, helper, []int64{8, 20}},
		"no kinship, not handed over": {func(f *fixture) { f.place(20, 0, 0); f.onBranch(20, taskBranch); f.uncover(20) }, helper, []int64{8}},
		"no kinship, handed over, finished": {func(f *fixture) {
			f.place(20, 0, 0)
			f.onBranch(20, taskBranch)
			f.exec(`UPDATE terminal_sessions SET finished_at = '2026-12-31T10:00:00Z' WHERE id = 20`)
		}, helper, []int64{8, 20}},
		"no kinship, handed over, on another branch": {func(f *fixture) { f.place(20, 0, 0); f.onBranch(20, "task/other") }, helper, []int64{8}},
		"a sibling on the branch":                    {on(9), helper, []int64{8, 9}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, "claude")
			f.target(1, 0, false)
			f.place(8, 0, 7)
			f.place(9, 0, 7)
			c.set(f)
			assert.Equal(t, c.want, f.set(c.of))
		})
	}
}
