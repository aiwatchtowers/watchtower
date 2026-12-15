package delivery

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentbus"
	"watchtower/internal/aiconsent"
	"watchtower/internal/db"
	"watchtower/internal/sessionmsg"
)

func (w *world) setPaused(paused bool) {
	w.logMu.Lock()
	defer w.logMu.Unlock()
	w.paused = paused
}

// BGAI-01 (#2965 final review): a wake is background AI. While Background
// AI is paused no wake starts: no launch, no wake row (nothing charged),
// the message stays queued and its sender is told once why it waits. Once
// allowed again, the next tick wakes the session, and its agent runs
// admitted under that wake ("wake:<id>").
func TestBGAI01_PausedHoldsAWake(t *testing.T) {
	w := newWorld(t)
	from, to := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
	w.setPaused(true)
	id := w.queue(t, sessionmsg.KindMessage, from, to, "hi")

	w.del.Tick(t.Context())
	w.del.Tick(t.Context())
	assert.Empty(t, w.port.resumes(), "no wake while paused")
	assert.Empty(t, w.wakeStates(t, to), "no wake row: nothing charged")
	assert.Equal(t, row{state: "queued", reason: db.SessionMessageWaitingPrefix + aiconsent.ErrPaused.Error()}, w.row(t, id))
	lines := w.toSession(t, from)
	require.Len(t, lines, 1, "the sender is told once")
	assert.Equal(t, sessionmsg.WaitingLine(to, aiconsent.ErrPaused.Error()), lines[0].Text)

	w.setPaused(false)
	w.del.Tick(t.Context())
	assert.Equal(t, []int64{to}, w.port.resumes())
	var wake int64
	require.NoError(t, w.d.QueryRow(`SELECT id FROM session_wakes WHERE session_id = ?`, to).Scan(&wake))
	assert.Equal(t, []string{"wake:" + strconv.FormatInt(wake, 10)}, w.port.units, "the woken agent runs admitted")

	// Paused while the wake waited for the session's lock: admit refuses;
	// no launch, no wake row.
	w2 := newWorld(t)
	a, b := w2.session(t, "A", "waiting", 0), w2.session(t, "B", "waiting", 0)
	w2.port.atLock = func() { w2.setPaused(true) }
	id2 := w2.queue(t, sessionmsg.KindMessage, a, b, "hi")
	w2.del.Tick(t.Context())
	assert.Empty(t, w2.port.resumes())
	assert.Empty(t, w2.wakeStates(t, b))
	assert.Equal(t, "queued", w2.row(t, id2).state)

	// A nil reader is the process's consent, which fails closed with no
	// config path: no wake.
	w3 := newWorld(t)
	c, e := w3.session(t, "A", "waiting", 0), w3.session(t, "B", "waiting", 0)
	w3.del.Consent = nil
	prevPath := aiconsent.SetConfigPath("")
	prevOverride := aiconsent.SetCurrentOverrideForTest(nil)
	t.Cleanup(func() {
		aiconsent.SetConfigPath(prevPath)
		aiconsent.SetCurrentOverrideForTest(prevOverride)
	})
	w3.queue(t, sessionmsg.KindMessage, c, e, "hi")
	w3.del.Tick(t.Context())
	assert.Empty(t, w3.port.resumes())
	assert.Empty(t, w3.wakeStates(t, e))
}

// PROJ-17 (#2965 final review): the Desktop's delete stops the run at once
// and marks the row deleting only when its Undo window ends. A session
// stopped less than WakeStopGrace ago is not woken: nothing is written
// (no wake row, no waiting mark), and a later tick decides. Past the grace
// it wakes as before.
func TestWake_StopGraceHoldsARecentStop(t *testing.T) {
	w := newWorld(t)
	from, to := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
	w.port.setRun(to, runStart, true)
	w.del.Tick(t.Context()) // the run is listed
	w.port.setRun(to, runStart, false)
	id := w.queue(t, sessionmsg.KindMessage, from, to, "hi")
	stopped := w.now

	w.del.Tick(t.Context())
	w.now = stopped.Add(WakeStopGrace - time.Second)
	w.del.Tick(t.Context())
	assert.Empty(t, w.port.resumes(), "no wake inside the grace")
	assert.Empty(t, w.wakeStates(t, to))
	assert.Equal(t, row{state: "queued"}, w.row(t, id), "nothing written")
	assert.Empty(t, w.toSession(t, from))

	w.now = stopped.Add(WakeStopGrace)
	w.del.Tick(t.Context())
	assert.Equal(t, []int64{to}, w.port.resumes(), "past the grace it wakes")

	// The Undo window ended in a delete: the mark makes the rule refuse.
	w2 := newWorld(t)
	a, b := w2.session(t, "A", "waiting", 0), w2.session(t, "B", "waiting", 0)
	w2.port.setRun(b, runStart, true)
	w2.del.Tick(t.Context())
	w2.port.setRun(b, runStart, false)
	w2.queue(t, sessionmsg.KindMessage, a, b, "hi")
	w2.del.Tick(t.Context())
	_, err := w2.d.Exec(`UPDATE terminal_sessions SET delete_requested_at = ? WHERE id = ?`,
		w2.now.Add(5*time.Second).Format(time.RFC3339), b)
	require.NoError(t, err)
	w2.now = w2.now.Add(WakeStopGrace)
	w2.del.Tick(t.Context())
	assert.Empty(t, w2.port.resumes(), "a deleted session is never woken")
	assert.Empty(t, w2.wakeStates(t, b))

	// A daemon that just started has seen no stop: every wake waits out
	// the grace from its start (a delete may have begun before it).
	w3 := newWorld(t)
	c, e := w3.session(t, "A", "waiting", 0), w3.session(t, "B", "waiting", 0)
	w3.del.started = w3.now
	w3.queue(t, sessionmsg.KindMessage, c, e, "hi")
	w3.del.Tick(t.Context())
	assert.Empty(t, w3.port.resumes())
	w3.now = w3.now.Add(WakeStopGrace)
	w3.del.Tick(t.Context())
	assert.Equal(t, []int64{e}, w3.port.resumes())
}

// WakeStopGrace outlasts one Desktop Undo window (PROJ-17), read from its
// Swift source so the two cannot drift, so a wake right after a single
// delete is not launched only to be stopped. It is no guarantee (a later
// delete restarts the window): the Desktop's commit stops any run of a
// marked row (TerminalCenterReattachTests' testProj17_TheCommitStops…).
func TestWakeStopGraceOutlastsTheUndoWindow(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "..", "..", "WatchtowerDesktop", "Sources", "WatchtowerCore",
		"Services", "PendingSessionDeletes.swift"))
	require.NoError(t, err)
	m := regexp.MustCompile(`static let window: TimeInterval = ([0-9.]+)`).FindSubmatch(src)
	require.NotNil(t, m, "PendingSessionDeletes.window not found")
	window, err := strconv.ParseFloat(string(m[1]), 64)
	require.NoError(t, err)
	undo := time.Duration(window * float64(time.Second))
	assert.GreaterOrEqual(t, WakeStopGrace, 3*undo, "the grace must outlast the Undo window with room for the stop and the write")
}

// #2965 final review: admit reads liveness under the session's reopen
// lock: a session of the same armed Watchman subtree that started since
// the tick's list holds the subtree, so the wake is skipped (no row).
func TestWake_AdmitSeesASubtreeSessionStartedMeanwhile(t *testing.T) {
	w := newWorld(t)
	root := w.target(t, 0)
	leafA, leafB := w.target(t, root), w.target(t, root)
	_, err := w.d.Exec(`INSERT INTO watchman_arming (scope, ref_id, armed_at, armed_by) VALUES ('target', ?, ?, 'cli')`,
		root, w.now.Format(time.RFC3339))
	require.NoError(t, err)
	from := w.session(t, "Lead", "waiting", 0)
	a, b := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
	w.bind(t, a, leafA)
	w.bind(t, b, leafB)
	w.port.atLock = func() { w.port.setRun(b, w.now, true) } // Watchman started B meanwhile
	id := w.queue(t, sessionmsg.KindMessage, from, a, "one")

	w.del.Tick(t.Context())
	assert.Empty(t, w.port.resumes())
	assert.Empty(t, w.wakeStates(t, a), "no wake row")
	assert.Equal(t, "queued", w.row(t, id).state)
}

// #2965 final review: the wake switch turned off after the admission
// (while the agent's install ran) is read again right before the launch:
// nothing launches, the admitted wake row is dropped (no charge), the
// message stays queued, and the next tick marks it waiting.
func TestWake_SwitchOffBeforeTheLaunch(t *testing.T) {
	w := newWorld(t)
	from, to := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
	w.port.beforeLaunch = func() {
		require.NoError(t, agentbus.SetWakes(context.Background(), w.d, w.wb, false, w.now))
	}
	id := w.queue(t, sessionmsg.KindMessage, from, to, "hi")

	w.del.Tick(t.Context())
	assert.Empty(t, w.port.resumes())
	assert.Empty(t, w.wakeStates(t, to), "dropped: nothing charged")
	assert.Equal(t, row{state: "queued"}, w.row(t, id))
	w.del.Tick(t.Context())
	assert.Equal(t, fmt.Sprintf("%sagent wakes are off for this workbench", db.SessionMessageWaitingPrefix), w.row(t, id).reason)
}

// The switch cannot be read right before the launch: fail closed (no
// launch, no charge, the message stays queued) and the read error is logged.
func TestWake_SwitchUnreadableBeforeTheLaunchIsLogged(t *testing.T) {
	w := newWorld(t)
	from, to := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
	w.port.beforeLaunch = func() {
		_, err := w.d.Exec(`ALTER TABLE workbench_bus_settings RENAME TO workbench_bus_settings_gone`)
		require.NoError(t, err)
	}
	id := w.queue(t, sessionmsg.KindMessage, from, to, "hi")

	w.del.Tick(t.Context())
	assert.Empty(t, w.port.resumes())
	assert.Empty(t, w.wakeStates(t, to), "dropped: nothing charged")
	assert.Equal(t, row{state: "queued"}, w.row(t, id))
	assert.Contains(t, strings.Join(w.logs, "\n"), "reading the wake switch")
}
