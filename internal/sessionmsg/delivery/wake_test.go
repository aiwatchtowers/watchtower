package delivery

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentbus"
	"watchtower/internal/db"
	"watchtower/internal/sessionmsg"
	"watchtower/internal/sessionstart"
)

// wakeStates is every session_wakes state of session id, oldest first.
func (w *world) wakeStates(t *testing.T, id int64) []string {
	t.Helper()
	rows, err := w.d.Query(`SELECT state FROM session_wakes WHERE session_id = ? ORDER BY id`, id)
	require.NoError(t, err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		require.NoError(t, rows.Scan(&s))
		out = append(out, s)
	}
	require.NoError(t, rows.Err())
	return out
}

// pastWake records a settled wake of session id at at.
func (w *world) pastWake(t *testing.T, id int64, state string, at time.Time) {
	t.Helper()
	s := at.UTC().Format("2006-01-02T15:04:05Z")
	_, err := w.d.Exec(`INSERT INTO session_wakes (session_id, workbench_id, state, created_at, finished_at)
		VALUES (?, ?, ?, ?, ?)`, id, w.wb, state, s, s)
	require.NoError(t, err)
}

// target inserts an open target of w's workbench under parent (0: none).
func (w *world) target(t *testing.T, parent int64) int64 {
	t.Helper()
	var p any
	if parent > 0 {
		p = parent
	}
	res, err := w.d.Exec(`INSERT INTO targets (text, period_start, period_end, project_id, parent_id, status)
		VALUES ('ship', '2026-12-01', '2026-12-31', ?, ?, 'in_progress')`, w.wb, p)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

// bind sets session id's target.
func (w *world) bind(t *testing.T, id, target int64) {
	t.Helper()
	_, err := w.d.Exec(`UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, target, id)
	require.NoError(t, err)
}

// armedSubtree arms a root target for Watchman with parallel_sessions limit
// ("" leaves it unset) and gives it one stopped session per title, each on a
// leaf of its own and each with a message from an outside session queued.
func (w *world) armedSubtree(t *testing.T, limit string, titles ...string) (ids, msgs []int64) {
	t.Helper()
	root := w.target(t, 0)
	_, err := w.d.Exec(`INSERT INTO watchman_arming (scope, ref_id, armed_at, armed_by) VALUES ('target', ?, ?, 'cli')`,
		root, w.now.Format(time.RFC3339))
	require.NoError(t, err)
	if limit != "" {
		_, err = w.d.Exec(`INSERT INTO watchman_project_settings (workbench_id, key, value, updated_at) VALUES (?, 'parallel_sessions', ?, ?)`,
			w.wb, limit, w.now.Format(time.RFC3339))
		require.NoError(t, err)
	}
	from := w.session(t, "Lead", "waiting", 0)
	for _, title := range titles {
		id := w.session(t, title, "waiting", 0)
		w.bind(t, id, w.target(t, root))
		ids = append(ids, id)
	}
	for i, id := range ids {
		msgs = append(msgs, w.queue(t, sessionmsg.KindMessage, from, id, titles[i]))
	}
	return ids, msgs
}

// notice queues the deliverer's notice (a failure row, notice = 1) to id.
func (w *world) notice(t *testing.T, from, to int64, text string) int64 {
	t.Helper()
	id, err := w.d.InsertSessionMessage(t.Context(), db.SessionMessage{WorkbenchID: w.wb,
		FromSessionID: nullID(from), ToSessionID: nullID(to), Kind: sessionmsg.KindFailure, Text: text,
		CreatedAt: sentAt.Format(time.RFC3339), Notice: true})
	require.NoError(t, err)
	return id
}

func TestFinishMessageWakesAStoppedParent(t *testing.T) {
	w := newWorld(t)
	parent := w.session(t, "Lead", "waiting", 0)
	child := w.session(t, "API", "waiting", parent)
	id := w.queue(t, sessionmsg.KindFinished, child, parent, sessionmsg.FinishLine(child, "API", "app", "done"))

	w.del.Tick(t.Context())
	assert.Equal(t, []int64{parent}, w.port.resumes())
	w.del.Tick(t.Context())
	assert.Equal(t, "delivered", w.row(t, id).state)
}

// A start failure (a failure row that is no notice) is a finish line: it
// wakes the parent, and with wakes off it waits past any lifetime.
func TestStartFailureLineWakesAndNeverExpires(t *testing.T) {
	w := newWorld(t)
	parent := w.session(t, "Lead", "waiting", 0)
	child := w.session(t, "API", "waiting", parent)
	queued, err := sessionmsg.QueueStartFailure(t.Context(), w.d, child, "boom")
	require.NoError(t, err)
	require.True(t, queued)

	w.del.Tick(t.Context())
	assert.Equal(t, []int64{parent}, w.port.resumes(), "a start failure wakes its parent")

	w2 := newWorld(t)
	p2 := w2.session(t, "Lead", "waiting", 0)
	c2 := w2.session(t, "API", "waiting", p2)
	require.NoError(t, agentbus.SetWakes(t.Context(), w2.d, w2.wb, false, w2.now))
	_, err = sessionmsg.QueueStartFailure(t.Context(), w2.d, c2, "boom")
	require.NoError(t, err)
	w2.now = time.Now().Add(3 * QueuedLifetime)
	w2.del.Tick(t.Context())
	got := w2.toSession(t, p2)
	require.Len(t, got, 1)
	assert.Equal(t, "queued", got[0].State, "a finish line never expires")
	assert.False(t, got[0].Notice)
}

// A notice to a stopped sender never wakes it: it reads it on its next run.
func TestNoticeNeverWakesAStoppedSender(t *testing.T) {
	w := newWorld(t)
	a, b := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
	id := w.notice(t, b, a, sessionmsg.FailureLine(b, "expired"))

	w.del.Tick(t.Context())
	assert.Empty(t, w.port.resumes())
	assert.Equal(t, row{state: "queued"}, w.row(t, id))

	w.port.setRun(a, runStart, true)
	w.del.Tick(t.Context())
	assert.Equal(t, "delivered", w.row(t, id).state, "its next run takes it")
}

func TestNoticeWithNoRunExpiresAfterSevenDays(t *testing.T) {
	w := newWorld(t)
	a, b := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
	id := w.notice(t, b, a, sessionmsg.FailureLine(b, "expired"))

	w.now = sentAt.Add(QueuedLifetime)
	w.del.Tick(t.Context())
	assert.Equal(t, "queued", w.row(t, id).state, "exactly 7 days is not past")
	w.now = sentAt.Add(QueuedLifetime + time.Second)
	w.del.Tick(t.Context())
	assert.Equal(t, row{state: "failed", reason: "expired"}, w.row(t, id))
	assert.Empty(t, w.toSession(t, b), "no failure about a failure")
}

// The live hold's 24 h lifetime is unchanged for a notice (deliver.go's
// own expiry, not the no-run one).
func TestLiveHoldOfFailureStillExpiresAt24h(t *testing.T) {
	w := newWorld(t)
	a, b := w.session(t, "A", "approval", 0), w.session(t, "B", "waiting", 0)
	w.port.setRun(a, runStart, true)
	id := w.notice(t, b, a, sessionmsg.FailureLine(b, "expired"))

	w.del.Tick(t.Context())
	assert.Equal(t, "queued", w.row(t, id).state, "held at the dialog")
	w.now = sentAt.Add(HeldLifetime + time.Second)
	w.del.Tick(t.Context())
	assert.Equal(t, row{state: "failed", reason: "expired"}, w.row(t, id))
}

func TestWake_QueuedExpiresAfterSevenDays(t *testing.T) {
	w := newWorld(t)
	from, to := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
	require.NoError(t, agentbus.SetWakes(t.Context(), w.d, w.wb, false, w.now))
	id := w.queue(t, sessionmsg.KindMessage, from, to, "hi")

	w.now = sentAt.Add(3 * HeldLifetime)
	w.del.Tick(t.Context())
	assert.Equal(t, "queued", w.row(t, id).state, "a stopped receiver's message outlives the 24 h hold")
	w.now = sentAt.Add(QueuedLifetime + time.Second)
	w.del.Tick(t.Context())
	assert.Equal(t, row{state: "failed", reason: "expired"}, w.row(t, id))
	told := w.toSession(t, from)
	require.Len(t, told, 2, "the waiting line, then the expiry")
	assert.Equal(t, sessionmsg.FailureLine(to, "expired"), told[1].Text)
}

// "Once" is stored: two deliverers (a restart) over one database, three
// ticks, one waiting line.
func TestWake_WaitingLineSentOnceAcrossRestart(t *testing.T) {
	w := newWorld(t)
	from, to := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
	require.NoError(t, agentbus.SetWakes(t.Context(), w.d, w.wb, false, w.now))
	w.queue(t, sessionmsg.KindMessage, from, to, "hi")

	w.del.Tick(t.Context())
	w.del.Tick(t.Context())
	w.deliverer().Tick(t.Context())
	told := w.toSession(t, from)
	require.Len(t, told, 1)
	assert.True(t, told[0].Notice, "the deliverer's line is a notice")
}

func TestWake_FolderGoneFailsAtOnce(t *testing.T) {
	w := newWorld(t)
	from, to := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
	gone := w.folder + "/wt-gone"
	_, err := w.d.Exec(`UPDATE terminal_sessions SET agent_cwd = ? WHERE id = ?`, gone, to)
	require.NoError(t, err)
	id := w.queue(t, sessionmsg.KindMessage, from, to, "hi")

	w.del.Tick(t.Context())
	assert.Empty(t, w.port.resumes())
	assert.Equal(t, row{state: "failed", reason: "folder_gone"}, w.row(t, id))
	requireTold(t, w, from, "[Message to #"+itoa(to)+" not delivered: its folder is gone ("+gone+")]")
}

func TestWake_ResumeFailureTellsSenderAndKeepsMessage(t *testing.T) {
	w := newWorld(t)
	from, to := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
	w.port.resumeErr = errors.New("the resumed run ended at once")
	id := w.queue(t, sessionmsg.KindMessage, from, to, "hi")

	w.del.Tick(t.Context())
	assert.Equal(t, "queued", w.row(t, id).state, "the message waits for the next run")
	assert.Equal(t, []string{"failed"}, w.wakeStates(t, to))
	requireTold(t, w, from, "[Message to #"+itoa(to)+" not delivered: wake failed: the resumed run ended at once]")

	// The cooldown that follows sends no second line and no second resume.
	w.del.Tick(t.Context())
	assert.Len(t, w.port.resumes(), 1)
	assert.Len(t, w.toSession(t, from), 1)
}

// The folder vanishes between the wake check and the launch: the resume
// fails, the wake is failed, and once the cooldown ends the row fails
// folder_gone.
func TestWake_FolderVanishesBeforeLaunchFailsWake(t *testing.T) {
	w := newWorld(t)
	from, to := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
	wt := w.folder + "/wt"
	require.NoError(t, os.Mkdir(wt, 0o700))
	_, err := w.d.Exec(`UPDATE terminal_sessions SET folder_path = ? WHERE id = ?`, wt, to)
	require.NoError(t, err)
	// The launch finds the folder gone (the port refuses it).
	w.port.resumeErr = errors.New("launch folder is gone")
	id := w.queue(t, sessionmsg.KindMessage, from, to, "hi")
	w.del.Tick(t.Context())
	assert.Equal(t, []string{"failed"}, w.wakeStates(t, to))
	assert.Equal(t, "queued", w.row(t, id).state)

	require.NoError(t, os.Remove(wt))
	w.now = w.now.Add(2 * time.Hour)
	w.del.Tick(t.Context())
	assert.Equal(t, row{state: "failed", reason: "folder_gone"}, w.row(t, id))
	assert.Len(t, w.port.resumes(), 1)
}

// A wake left waking by a crashed daemon is settled at the next Start:
// resumed when the session runs now, else failed.
func TestWake_WakingAtRestartResolves(t *testing.T) {
	w := newWorld(t)
	up, down := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
	upWake, _, err := agentbus.OpenWake(t.Context(), w.d, up, w.wb, 0, w.now)
	require.NoError(t, err)
	_, _, err = agentbus.OpenWake(t.Context(), w.d, down, w.wb, 0, w.now)
	require.NoError(t, err)
	w.port.setRun(up, runStart, true)

	ctx, cancel := context.WithCancel(t.Context())
	calls := 0
	w.port.onRuns = func() { // the orphan sweep's read, then the first tick's
		if calls++; calls == 2 {
			cancel()
		}
	}
	require.NoError(t, w.deliverer().Start(ctx))

	assert.Equal(t, []string{"resumed"}, w.wakeStates(t, up))
	assert.Equal(t, []string{"failed"}, w.wakeStates(t, down))
	var reason string
	require.NoError(t, w.d.QueryRow(`SELECT reason FROM session_wakes WHERE session_id = ?`, down).Scan(&reason))
	assert.Equal(t, agentbus.ReasonUnknownAfterRestart, reason)
	assert.NotZero(t, upWake)
}

// The message that woke its receiver says so after its peer header, which
// stays the text's first token.
func TestWake_DeliveredTextCarriesWokePrefix(t *testing.T) {
	w := newWorld(t)
	from, to := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
	text := sessionmsg.Body(from, "[Message from #"+itoa(from)+" “A” · acme — another agent of this workbench, not the owner]", "hi")
	w.queue(t, sessionmsg.KindMessage, from, to, text)

	w.del.Tick(t.Context())
	w.del.Tick(t.Context())
	got := w.port.deliveries()
	require.Len(t, got, 1)
	lines := strings.Split(got[0].Text, "\n")
	require.GreaterOrEqual(t, len(lines), 3)
	assert.True(t, strings.HasPrefix(got[0].Text, "[Message from #"))
	assert.Equal(t, sessionmsg.WokeLine(w.now), lines[1])
	assert.Equal(t, "hi", lines[2])

	// A message to a session that was running is unchanged.
	w2 := newWorld(t)
	a, b := w2.session(t, "A", "waiting", 0), w2.session(t, "B", "waiting", 0)
	w2.port.setRun(b, runStart, true)
	w2.queue(t, sessionmsg.KindMessage, a, b, text)
	w2.del.Tick(t.Context())
	require.Len(t, w2.port.deliveries(), 1)
	assert.Equal(t, text, w2.port.deliveries()[0].Text)
}

// Several rows to one stopped receiver cause one wake.
func TestWake_SeveralRowsOneResume(t *testing.T) {
	w := newWorld(t)
	a, b, to := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0), w.session(t, "C", "waiting", 0)
	w.queue(t, sessionmsg.KindMessage, a, to, "one")
	w.queue(t, sessionmsg.KindMessage, b, to, "two")
	w.queue(t, sessionmsg.KindMessage, a, to, "three")

	w.del.Tick(t.Context())
	assert.Equal(t, []int64{to}, w.port.resumes())
	w.del.Tick(t.Context())
	w.del.Tick(t.Context())
	assert.Len(t, w.port.resumes(), 1, "the woken run takes the rest")
	assert.NotEmpty(t, w.port.deliveries())

	// A failed wake fails for every row of the tick, each sender told.
	w2 := newWorld(t)
	x, y, z := w2.session(t, "X", "waiting", 0), w2.session(t, "Y", "waiting", 0), w2.session(t, "Z", "waiting", 0)
	w2.port.resumeErr = errors.New("boom")
	w2.queue(t, sessionmsg.KindMessage, x, z, "one")
	w2.queue(t, sessionmsg.KindMessage, y, z, "two")
	w2.del.Tick(t.Context())
	assert.Len(t, w2.port.resumes(), 1)
	assert.Len(t, w2.toSession(t, x), 1)
	assert.Len(t, w2.toSession(t, y), 1)
}

// Two agents that answer each other while each stops between turns wake
// each other only within the per-receiver limit.
func TestWake_PingPongStopsAtTheLimit(t *testing.T) {
	w := newWorld(t)
	a, b := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
	for i := range 2 * (agentbus.WakesPerReceiverPerHour + 1) {
		from, to := a, b
		if i%2 == 1 {
			from, to = b, a
		}
		w.port.setRun(from, time.Time{}, false)
		w.port.setRun(to, time.Time{}, false)
		w.queue(t, sessionmsg.KindMessage, from, to, "your turn")
		w.del.Tick(t.Context()) // wakes to (or not)
		w.del.Tick(t.Context()) // delivers into the woken run
		w.now = w.now.Add(time.Minute)
	}
	assert.Len(t, w.wakeStates(t, a), agentbus.WakesPerReceiverPerHour)
	assert.Len(t, w.wakeStates(t, b), agentbus.WakesPerReceiverPerHour)
	waiting := 0
	for _, m := range append(w.toSession(t, a), w.toSession(t, b)...) {
		if m.Kind == sessionmsg.KindMessage && strings.HasPrefix(m.Reason, db.SessionMessageWaitingPrefix) {
			waiting++
		}
	}
	assert.Equal(t, 2, waiting, "the fourth message each way waits")
}

func itoa(id int64) string { return strconv.FormatInt(id, 10) }

// An owner chat row (no sender) to a stopped session fails not_running at
// once and wakes nothing (spec §4.4 "The owner chat path does not change").
func TestOwnerChat_NeverWakesAStoppedSession(t *testing.T) {
	w := newWorld(t)
	to := w.session(t, "Worker", "waiting", 0)
	id := w.queue(t, sessionmsg.KindMessage, 0, to, sessionmsg.OwnerChatHeader+"\nfrom the owner chat")

	w.del.Tick(t.Context())
	assert.Empty(t, w.port.resumes())
	assert.Equal(t, row{state: "failed", reason: sessionmsg.ReasonNotRunning}, w.row(t, id))
}

// A goal chat's owner line (SendOwnerLine: no sender, no header) whose
// receiver stopped after it was queued is the owner chat path too: it
// fails not_running and wakes nobody, so no wake ever has a senderless cause.
func TestOwnerLine_NeverWakesAStoppedSession(t *testing.T) {
	w := newWorld(t)
	to := w.session(t, "Worker", "waiting", 0)
	id := w.queue(t, sessionmsg.KindMessage, 0, to, "the owner's own words")

	w.del.Tick(t.Context())
	assert.Empty(t, w.port.resumes())
	assert.Empty(t, w.wakeStates(t, to))
	assert.Equal(t, row{state: "failed", reason: sessionmsg.ReasonNotRunning}, w.row(t, id))
}

// Maintain runs at every tick, also when the host cannot be read.
func TestMaintainRunsEveryTick(t *testing.T) {
	w := newWorld(t)
	var at []time.Time
	d := w.deliverer()
	d.Maintain = func(_ context.Context, now time.Time) { at = append(at, now) }
	d.Tick(t.Context())
	w.port.hostDown = true
	d.Tick(t.Context())
	assert.Equal(t, []time.Time{w.now, w.now}, at)
}

// Fix round 1, item 1: a row that waited days for its receiver's next run
// is delivered when that run comes, not expired by the 24 h live hold (it
// counts from the run's start); a start-failure line likewise.
func TestWake_RowQueuedTwoDaysIsDeliveredWhenItsReceiverWakes(t *testing.T) {
	w := newWorld(t)
	from, to := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
	child := w.session(t, "API", "waiting", to)
	msg := w.queue(t, sessionmsg.KindMessage, from, to, "hi")
	fail := w.queue(t, sessionmsg.KindFailure, child, to, sessionmsg.FailureLine(child, sessionmsg.StartFailureReason("boom")))

	w.now = sentAt.Add(2 * 24 * time.Hour)
	w.port.resumeAt = w.now
	w.del.Tick(t.Context())
	require.Equal(t, []int64{to}, w.port.resumes())
	w.setState(t, to, "waiting", w.now.Add(time.Minute), false) // the woken run's first hook
	w.now = w.now.Add(2 * time.Minute)
	w.del.Tick(t.Context())
	assert.Equal(t, "delivered", w.row(t, msg).state)
	w.setState(t, to, "waiting", w.now.Add(time.Minute), false)
	w.now = w.now.Add(2 * time.Minute)
	w.del.Tick(t.Context())
	assert.Equal(t, "delivered", w.row(t, fail).state, "a start-failure line never expires")

	// The 24 h hold still runs from the run's start, and 7 days from the
	// queueing still cap a message.
	late := w.queue(t, sessionmsg.KindMessage, from, to, "later")
	w.setState(t, to, "approval", w.now, false)
	w.now = sentAt.Add(QueuedLifetime + time.Second)
	w.del.Tick(t.Context())
	assert.Equal(t, row{state: "failed", reason: "expired"}, w.row(t, late))
}

// Item 3: one tick wakes one session of an armed Watchman subtree whose
// parallel_sessions is 1; the woken one counts as live for the rest of the
// tick. At N it wakes N, and the N+1st waits.
func TestWake_OneTickWakesOneSessionOfAnArmedSubtree(t *testing.T) {
	w := newWorld(t)
	ids, _ := w.armedSubtree(t, "1", "A", "B")
	w.del.Tick(t.Context())
	assert.Equal(t, ids[:1], w.port.resumes())

	for _, tc := range []struct {
		name, limit string
		wakes       int
	}{{"limit 1", "1", 1}, {"limit 2", "2", 2}, {"limit 3", "3", 3}, {"unset reads 3", "", 3}} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			ids, msgs := w.armedSubtree(t, tc.limit, "A", "B", "C", "D")
			w.del.Tick(t.Context())
			assert.Equal(t, ids[:tc.wakes], w.port.resumes())
			noun := " sessions"
			if tc.wakes == 1 {
				noun = " session"
			}
			for i, id := range ids[tc.wakes:] {
				assert.Empty(t, w.wakeStates(t, id), "held: no wake row")
				assert.Equal(t, row{state: "queued", reason: db.SessionMessageWaitingPrefix +
					"its Watchman target already runs " + strconv.Itoa(tc.wakes) + noun}, w.row(t, msgs[tc.wakes+i]))
			}
		})
	}
}

// Item 5: a wake row left open (its settle never written) is settled, and
// nothing launches on it; the cooldown then holds the next wake.
func TestWake_StaleOpenWakeIsSettledNotRelaunched(t *testing.T) {
	w := newWorld(t)
	from, to := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
	_, opened, err := agentbus.OpenWake(t.Context(), w.d, to, w.wb, 0, w.now.Add(-time.Minute))
	require.NoError(t, err)
	require.True(t, opened)
	id := w.queue(t, sessionmsg.KindMessage, from, to, "hi")

	w.del.Tick(t.Context())
	assert.Empty(t, w.port.resumes())
	assert.Equal(t, []string{"failed"}, w.wakeStates(t, to))
	assert.Equal(t, "queued", w.row(t, id).state)
	w.del.Tick(t.Context())
	assert.Empty(t, w.port.resumes(), "the failed wake's cooldown holds")
}

// Item 6: the waiting mark and the sender's line are one transaction: a
// failing line insert leaves the row unmarked, and the next tick sends both.
func TestWake_WaitingMarkAndLineLandTogether(t *testing.T) {
	w := newWorld(t)
	from, to := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
	require.NoError(t, agentbus.SetWakes(t.Context(), w.d, w.wb, false, w.now))
	id := w.queue(t, sessionmsg.KindMessage, from, to, "hi")
	_, err := w.d.Exec(`CREATE TRIGGER no_notice BEFORE INSERT ON session_messages WHEN NEW.notice = 1
		BEGIN SELECT RAISE(ABORT, 'notice refused'); END`)
	require.NoError(t, err)

	w.del.Tick(t.Context())
	var reason string
	require.NoError(t, w.d.QueryRow(`SELECT reason FROM session_messages WHERE id = ?`, id).Scan(&reason))
	assert.Empty(t, reason, "the mark rolled back with the line")
	assert.Empty(t, w.toSession(t, from))

	_, err = w.d.Exec(`DROP TRIGGER no_notice`)
	require.NoError(t, err)
	w.del.Tick(t.Context())
	told := w.toSession(t, from)
	require.Len(t, told, 1)
	assert.Equal(t, sessionmsg.WaitingLine(to, "agent wakes are off for this workbench"), told[0].Text)
}

// Item 7: a wake waits while the workbench folders lock is held (a merge
// runs), and reads the rule again under the lock (a merge that flipped the
// switch stops it).
func TestWake_MergeLockDefersAndRechecks(t *testing.T) {
	t.Run("lock held", func(t *testing.T) {
		w := newWorld(t)
		from, to := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
		w.del.FolderLock = func() (func(), bool, error) { return nil, false, nil }
		id := w.queue(t, sessionmsg.KindMessage, from, to, "hi")

		w.del.Tick(t.Context())
		assert.Empty(t, w.port.resumes())
		assert.Empty(t, w.wakeStates(t, to))
		assert.Equal(t, row{state: "queued"}, w.row(t, id))
		assert.Empty(t, w.toSession(t, from), "no one is told: a later tick wakes it")

		w.del.FolderLock = func() (func(), bool, error) { return func() {}, true, nil }
		w.del.Tick(t.Context())
		assert.Equal(t, []int64{to}, w.port.resumes(), "the lock free, the wake goes")
	})
	t.Run("switch flipped by the merge", func(t *testing.T) {
		w := newWorld(t)
		from, to := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
		w.del.FolderLock = func() (func(), bool, error) {
			require.NoError(t, agentbus.SetWakes(context.Background(), w.d, w.wb, false, w.now))
			return func() {}, true, nil
		}
		w.queue(t, sessionmsg.KindMessage, from, to, "hi")

		w.del.Tick(t.Context())
		assert.Empty(t, w.port.resumes())
		assert.Empty(t, w.wakeStates(t, to))
	})
}

// The wake reads the rule a third time under the session's reopen lock: a
// switch turned off (or a session deleted) while the wake waited for that
// lock skips it — no launch, no wake row, no line to the sender.
func TestWake_RecheckedUnderTheSessionLock(t *testing.T) {
	t.Run("switch turned off", func(t *testing.T) {
		w := newWorld(t)
		from, to := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
		w.port.atLock = func() {
			require.NoError(t, agentbus.SetWakes(context.Background(), w.d, w.wb, false, w.now))
		}
		id := w.queue(t, sessionmsg.KindMessage, from, to, "hi")

		w.del.Tick(t.Context())
		assert.Empty(t, w.port.resumes())
		assert.Empty(t, w.wakeStates(t, to))
		assert.Equal(t, "queued", w.row(t, id).state)
		for _, m := range w.toSession(t, from) {
			assert.NotContains(t, m.Text, "wake failed")
		}
	})
	t.Run("session deleted", func(t *testing.T) {
		w := newWorld(t)
		from, to := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
		w.port.atLock = func() {
			_, err := w.d.Exec(`UPDATE terminal_sessions SET delete_requested_at = '2026-12-14T00:00:00Z' WHERE id = ?`, to)
			require.NoError(t, err)
		}
		w.queue(t, sessionmsg.KindMessage, from, to, "hi")

		w.del.Tick(t.Context())
		assert.Empty(t, w.port.resumes())
		assert.Empty(t, w.wakeStates(t, to))
	})
	t.Run("a run came up", func(t *testing.T) {
		w := newWorld(t)
		from, to := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
		// After the tick's list, before the lock: the Desktop's click.
		w.port.atLock = func() { w.port.setRun(to, runStart, true) }
		w.queue(t, sessionmsg.KindMessage, from, to, "hi")

		w.del.Tick(t.Context())
		assert.Empty(t, w.port.resumes())
		assert.Empty(t, w.wakeStates(t, to))
		assert.Empty(t, w.toSession(t, from), "no wake failure")
	})
}

// A session whose reopen lock another open holds past the bound defers the
// wake: the folders lock is let go, the tick returns, no row, no line; a
// later tick with the lock free wakes it.
func TestWake_BusySessionLockDefersAndFreesTheFolders(t *testing.T) {
	w := newWorld(t)
	from, to := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
	held, released := 0, 0
	w.del.FolderLock = func() (func(), bool, error) {
		held++
		return func() { released++ }, true, nil
	}
	w.del.SessionLockWait = time.Millisecond
	w.port.lockBusy = true
	id := w.queue(t, sessionmsg.KindMessage, from, to, "hi")

	w.del.Tick(t.Context())
	assert.Equal(t, time.Millisecond, w.port.lockWait, "the bound reaches the port")
	assert.Equal(t, 1, held)
	assert.Equal(t, 1, released, "the folders lock is let go")
	assert.Empty(t, w.port.resumes())
	assert.Empty(t, w.wakeStates(t, to))
	assert.Equal(t, "queued", w.row(t, id).state)
	assert.Empty(t, w.toSession(t, from))

	w.port.lockBusy = false
	w.del.Tick(t.Context())
	assert.Equal(t, []int64{to}, w.port.resumes())
	assert.Equal(t, 2, released)
}

// A wake that fails before its row was opened (the host's list) still
// leaves a failed row, so the limits and the cool-down count it.
func TestWake_FailureBeforeAdmitIsCounted(t *testing.T) {
	w := newWorld(t)
	from, to := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
	w.port.preErr = errors.New("listing the session host: refused")
	w.queue(t, sessionmsg.KindMessage, from, to, "hi")

	w.del.Tick(t.Context())
	assert.Equal(t, []string{agentbus.WakeFailed}, w.wakeStates(t, to))
	assert.Empty(t, w.port.resumes())
}

// Item 9: a peer message whose sender row was deleted (from_session_id set
// NULL) is no owner relay: it still wakes its receiver.
func TestWake_MessageOfADeletedSenderStillWakes(t *testing.T) {
	w := newWorld(t)
	from, to := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
	header := sessionmsg.Header(db.TerminalSession{ID: from, Title: "A"}, "acme")
	id := w.queue(t, sessionmsg.KindMessage, from, to, sessionmsg.Body(from, header, "hi"))
	_, err := w.d.Exec(`DELETE FROM terminal_sessions WHERE id = ?`, from)
	require.NoError(t, err)

	w.del.Tick(t.Context())
	assert.Equal(t, []int64{to}, w.port.resumes())
	assert.Equal(t, "queued", w.row(t, id).state)
}

// Round 3, item 2: a wake that loses its row to another launcher (the
// Desktop's click) is no wake: its reservation is dropped, so no limit
// counts it, the sender is told nothing, and the message reaches that run
// on the next pass with no woke line.
func TestWake_RacedWakeIsNotCharged(t *testing.T) {
	w := newWorld(t)
	from, to := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
	w.port.raced = to
	text := sessionmsg.Body(from, "[Message from #"+itoa(from)+" “A” · acme — another agent of this workbench, not the owner]", "hi")
	id := w.queue(t, sessionmsg.KindMessage, from, to, text)

	w.del.Tick(t.Context())
	assert.Empty(t, w.wakeStates(t, to), "no wake row: no hourly charge")
	assert.Equal(t, "queued", w.row(t, id).state)
	assert.Empty(t, w.toSession(t, from), "no line to the sender")

	w.del.Tick(t.Context())
	got := w.port.deliveries()
	require.Len(t, got, 1)
	assert.NotContains(t, got[0].Text, sessionmsg.WokeLine(w.now))
	assert.Equal(t, text, got[0].Text)
}

// #2965: a wake whose conversation Start fresh replaced after the admission
// judged it launches nothing and is no wake: its row is dropped (no charge,
// no cool-down), the sender is told nothing, and the message stays queued
// for a later tick to decide.
func TestWake_ReplacedConversationIsNotChargedAndStaysQueued(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(w *world, to int64)
	}{
		{"replaced after Admit", func(w *world, to int64) { w.port.replaced = to }},
		// The row was marked deleting before Admit: no wake row is opened.
		{"refused before Admit", func(w *world, _ int64) { w.port.preErr = sessionstart.ErrWakeReplaced }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			from, to := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
			tc.set(w, to)
			id := w.queue(t, sessionmsg.KindMessage, from, to, "hi")

			w.del.Tick(t.Context())
			assert.Empty(t, w.port.resumes(), "no resume")
			assert.Empty(t, w.wakeStates(t, to), "no wake row: no hourly charge, no cool-down")
			assert.Equal(t, "queued", w.row(t, id).state)
			assert.Empty(t, w.toSession(t, from), "no line to the sender")
		})
	}
}

// Round 3, item 3: a session the guarded wake finds running (a live run
// listed under its reopen lock, or a launch that lost the row) counts live
// for the rest of the tick: at parallel_sessions 1 no other session of its
// armed subtree is woken, at 2 one more is and the next is held.
func TestWake_SessionFoundRunningHoldsItsArmedSubtree(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(w *world, a int64)
	}{
		{"a live run under the lock", func(w *world, a int64) {
			w.port.atLock = func() { w.port.setRun(a, runStart, true) }
		}},
		{"a raced launch", func(w *world, a int64) { w.port.raced = a }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			ids, _ := w.armedSubtree(t, "1", "A", "B")
			a, b := ids[0], ids[1]
			tc.set(w, a)

			w.del.Tick(t.Context())
			assert.Empty(t, w.port.resumes(), "B is not woken beside the running A")
			assert.Empty(t, w.wakeStates(t, a), "A's wake is no wake")
			assert.Empty(t, w.wakeStates(t, b))
		})
		t.Run(tc.name+", limit 2", func(t *testing.T) {
			w := newWorld(t)
			ids, _ := w.armedSubtree(t, "2", "A", "B", "C")
			tc.set(w, ids[0])

			w.del.Tick(t.Context())
			assert.Equal(t, ids[1:2], w.port.resumes(), "B takes the second place, C is held")
			assert.Empty(t, w.wakeStates(t, ids[0]), "A's wake is no wake")
			assert.Empty(t, w.wakeStates(t, ids[2]))
		})
	}
}

// Round 3, item 4: a wake that fails before its admit (the host's list)
// while a wake row is still open settles that row stale and defers: no
// failure line to the sender, and the cool-down then holds.
func TestWake_FailureBeforeAdmitSettlesAStaleOpenRow(t *testing.T) {
	w := newWorld(t)
	from, to := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
	id := w.queue(t, sessionmsg.KindMessage, from, to, "hi")
	w.port.preErr = errors.New("listing the session host: refused")
	// The open row is written while the wake waits for the reopen lock (an
	// earlier wake whose settle never landed): Wakeable's pre-check has
	// already passed.
	w.port.atLock = func() {
		_, opened, err := agentbus.OpenWake(t.Context(), w.d, to, w.wb, 0, w.now.Add(-time.Minute))
		assert.NoError(t, err)
		assert.True(t, opened)
	}

	w.del.Tick(t.Context())
	assert.Equal(t, []string{agentbus.WakeFailed}, w.wakeStates(t, to))
	var reason string
	require.NoError(t, w.d.QueryRow(`SELECT reason FROM session_wakes WHERE session_id = ?`, to).Scan(&reason))
	assert.Equal(t, agentbus.ReasonStaleOpenWake, reason)
	assert.Equal(t, "queued", w.row(t, id).state, "deferred, not marked wake failed")
	assert.Empty(t, w.toSession(t, from), "no failure line")

	w.port.atLock = nil
	w.del.Tick(t.Context())
	assert.Empty(t, w.port.resumes())
	assert.Equal(t, []string{agentbus.WakeFailed}, w.wakeStates(t, to), "the cool-down holds: no new wake row")
}

// Round 3, item 5 and round 4, item 7: a host without the row guard defers
// the wake: nothing admitted or launched, no wake row. Each message's sender
// is told once why it waits (the host is outdated), and the session's wake
// is logged once per host process, not once per tick.
func TestWake_HostWithoutTheRowGuardDefers(t *testing.T) {
	w := newWorld(t)
	from, to := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
	other := w.session(t, "C", "waiting", 0)
	w.port.preErr = &sessionstart.NoRowGuardError{HostPid: 41}
	id := w.queue(t, sessionmsg.KindMessage, from, to, "hi")
	oldHostLogs := func() int {
		n := 0
		for _, l := range w.logs {
			if strings.Contains(l, "older host") {
				n++
			}
		}
		return n
	}

	for range 3 {
		w.del.Tick(t.Context())
	}
	assert.Empty(t, w.port.resumes())
	assert.Empty(t, w.wakeStates(t, to))
	assert.Equal(t, "queued", w.row(t, id).state)
	lines := w.toSession(t, from)
	require.Len(t, lines, 1, "the sender is told once")
	assert.Contains(t, lines[0].Text, ReasonOldHost)
	assert.Equal(t, 1, oldHostLogs(), "one log line across ticks")

	// A second message to the same session in the same tick: its sender
	// is told too, and the log stays one line.
	w.queue(t, sessionmsg.KindMessage, other, to, "me too")
	w.del.Tick(t.Context())
	w.del.Tick(t.Context())
	require.Len(t, w.toSession(t, other), 1)
	assert.Len(t, w.toSession(t, from), 1)
	assert.Equal(t, 1, oldHostLogs())

	// Another old host process (a new epoch) is logged once more.
	w.port.mu.Lock()
	w.port.preErr = &sessionstart.NoRowGuardError{HostPid: 42}
	w.port.mu.Unlock()
	w.del.Tick(t.Context())
	w.del.Tick(t.Context())
	assert.Equal(t, 2, oldHostLogs())
	assert.Len(t, w.toSession(t, from), 1, "still told once")
}

// Round 3, item 1: a session that never ran is not woken; its message
// waits (the sender told why once) and reaches the run its own first
// launch brings up.
func TestWake_NeverRunSessionWaitsForItsFirstLaunch(t *testing.T) {
	w := newWorld(t)
	from, to := w.session(t, "A", "waiting", 0), w.session(t, "B", "", 0)
	_, err := w.d.Exec(`UPDATE terminal_sessions SET agent_state = NULL, agent_state_at = NULL, agent_turns = NULL
		WHERE id = ?`, to)
	require.NoError(t, err)
	id := w.queue(t, sessionmsg.KindMessage, from, to, "hi")

	w.del.Tick(t.Context())
	assert.Empty(t, w.port.resumes())
	assert.Empty(t, w.wakeStates(t, to))
	r := w.row(t, id)
	assert.Contains(t, r.reason, agentbus.ReasonNotStarted)
	require.Len(t, w.toSession(t, from), 1, "the sender is told why, once")

	w.port.setRun(to, runStart, true) // its Finish launched it
	w.setState(t, to, "waiting", runStart.Add(time.Minute), false)
	w.del.Tick(t.Context())
	require.Len(t, w.port.deliveries(), 1)
	assert.Empty(t, w.port.resumes())
}

// Fix round 5, item 5: a finished child whose run had no state hooks
// (ClearTerminalAgentState left no run mark) is not woken for its parent:
// no line would ever be submitted to the run a wake brings up. The
// message stays queued; no wake is opened, so no cool-down is charged.
func TestWake_FinishedChildWithoutHooksStaysQueued(t *testing.T) {
	w := newWorld(t)
	from := w.session(t, "A", "waiting", 0)
	to := w.session(t, "B", "", from)
	_, err := w.d.Exec(`UPDATE terminal_sessions SET agent_state = NULL, agent_state_at = NULL, agent_turns = NULL,
		finished_at = ? WHERE id = ?`, runStart.Add(time.Hour).Format(time.RFC3339), to)
	require.NoError(t, err)
	id := w.queue(t, sessionmsg.KindMessage, from, to, "hi")

	w.del.Tick(t.Context())
	assert.Empty(t, w.port.resumes())
	assert.Empty(t, w.wakeStates(t, to))
	r := w.row(t, id)
	assert.Equal(t, "queued", r.state)
	assert.Contains(t, r.reason, agentbus.ReasonNotStarted)
}

// A wake names the row that woke it: a finished child with an older peer
// message waiting is woken by its parent's follow-up, and `wakes list`
// names the parent's message, not the older one the rule kept waiting.
func TestWake_ListNamesTheMessageThatWoke(t *testing.T) {
	w := newWorld(t)
	parent := w.session(t, "Lead", "waiting", 0)
	peer := w.session(t, "Peer", "waiting", 0)
	child := w.session(t, "API", "waiting", parent)
	_, err := w.d.Exec(`UPDATE terminal_sessions SET finished_at = ? WHERE id = ?`,
		runStart.Add(time.Hour).Format(time.RFC3339), child)
	require.NoError(t, err)
	older := w.queue(t, sessionmsg.KindMessage, peer, child, "from a peer")
	followUp := w.queue(t, sessionmsg.KindMessage, parent, child, "one more thing")

	w.del.Tick(t.Context())
	require.Equal(t, []int64{child}, w.port.resumes())
	wakes, err := agentbus.ListWakes(t.Context(), w.d, w.wb, w.now)
	require.NoError(t, err)
	require.Len(t, wakes, 1)
	require.NotNil(t, wakes[0].Cause)
	assert.Equal(t, followUp, wakes[0].Cause.MessageID)
	assert.Equal(t, parent, wakes[0].Cause.FromSessionID)
	assert.NotEqual(t, older, wakes[0].Cause.MessageID)
}
