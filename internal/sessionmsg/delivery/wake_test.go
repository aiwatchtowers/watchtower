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
	upWake, err := agentbus.OpenWake(t.Context(), w.d, up, w.wb, w.now)
	require.NoError(t, err)
	_, err = agentbus.OpenWake(t.Context(), w.d, down, w.wb, w.now)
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
	id := w.queue(t, sessionmsg.KindMessage, 0, to, "from the owner chat")

	w.del.Tick(t.Context())
	assert.Empty(t, w.port.resumes())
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
