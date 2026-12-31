package watchmanact

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/askanswer"
	"watchtower/internal/asks"
	"watchtower/internal/db"
	"watchtower/internal/watchman"
)

// These tests hold the twin's side of spec 2026-12-29-watchman-manager 4.3a: a
// sub-session of a session handed to Watchman is decided for like the session
// itself, and gets no merge and no start through its parent.

// addSession inserts a live session of the workbench; 0 = no target, no parent.
func (e *twinEnv) addSession(kind string, target, parent int64) int64 {
	e.t.Helper()
	res, err := e.db.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, target_id, parent_session_id, agent_state, agent_state_at)
		VALUES (?, ?, 'Sub', '/tmp/acme/sub', 'uuid-' || hex(randomblob(4)), NULLIF(?, 0), NULLIF(?, 0), 'waiting', ?)`,
		e.wb, kind, target, parent, db.AgentStateStamp(time.Now()))
	e.must(err)
	id, err := res.LastInsertId()
	e.must(err)
	e.port.live[id] = true
	return id
}

// throughParent makes e.session a session with its own row only, and returns
// a sub-session of it on a target outside the handed-over work.
func (e *twinEnv) throughParent(kind string) (sub, target int64) {
	e.t.Helper()
	target = e.newTarget(0)
	return e.addSession(kind, target, e.session), target
}

func (e *twinEnv) armTargetRow(id int64) {
	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: id, ArmedAt: time.Now(), ArmedBy: "cli"}))
}

// subLayouts are the layouts of 4.3a; each returns the main session, which
// is covered in its own right, and the sub-session.
func subLayouts() map[string]func(e *twinEnv, kind string) (main, sub int64) {
	underTarget := func(e *twinEnv) (under int64) {
		e.disarm()
		goal := e.newTarget(0)
		under = e.newTarget(goal)
		e.armTargetRow(goal)
		e.must(e.db.SetSessionTarget(e.session, sql.NullInt64{Int64: under, Valid: true}))
		return under
	}
	return map[string]func(e *twinEnv, kind string) (main, sub int64){
		"a: bound to the parent's target": func(e *twinEnv, kind string) (int64, int64) {
			under := underTarget(e)
			sub := e.addSession(kind, 0, e.session)
			_, err := e.db.BindArmedChildren(context.Background())
			e.must(err)
			got, err := e.db.SessionTicket(sub)
			e.must(err)
			require.Equal(e.t, under, got)
			return e.session, sub
		},
		"b: own target under the armed one": func(e *twinEnv, kind string) (int64, int64) {
			return e.session, e.addSession(kind, e.newTarget(underTarget(e)), e.session)
		},
		"c: own target outside": func(e *twinEnv, kind string) (int64, int64) {
			underTarget(e)
			return e.session, e.addSession(kind, e.newTarget(0), e.session)
		},
		"d1: the parent's own row, no target": func(e *twinEnv, kind string) (int64, int64) {
			return e.session, e.addSession(kind, 0, e.session)
		},
		"d2: the parent's own row, a target": func(e *twinEnv, kind string) (int64, int64) {
			sub, _ := e.throughParent(kind)
			return e.session, sub
		},
		"e: depth 2 under a": func(e *twinEnv, kind string) (int64, int64) {
			underTarget(e)
			mid := e.addSession("claude", 0, e.session)
			_, err := e.db.BindArmedChildren(context.Background())
			e.must(err)
			return e.session, e.addSession(kind, 0, mid)
		},
		"e: depth 2 under c": func(e *twinEnv, kind string) (int64, int64) {
			underTarget(e)
			return e.session, e.addSession(kind, e.newTarget(0), e.addSession("claude", e.newTarget(0), e.session))
		},
		"e: depth 2 under d1": func(e *twinEnv, kind string) (int64, int64) {
			return e.session, e.addSession(kind, 0, e.addSession("claude", 0, e.session))
		},
	}
}

// openAsk files a question from session as its agent does, item and all.
func (e *twinEnv) openAsk(session int64, title string) (askID int64) {
	e.t.Helper()
	e.must(e.db.WithTx(func(tx *sql.Tx) error {
		var err error
		askID, _, err = e.db.InsertOwnerAsk(tx, db.OwnerAsk{WorkbenchID: e.wb, SessionID: sql.NullInt64{Int64: session, Valid: true},
			Kind: asks.KindQuestion, Title: title, Payload: oneQuestion})
		return err
	}))
	return askID
}

func (e *twinEnv) askOf(session int64, title string) (askID, itemID int64) {
	e.t.Helper()
	askID = e.openAsk(session, title)
	itemID, inserted, err := e.db.QueueWatchmanWaitPoint(db.WatchmanItem{WorkbenchID: e.wb, SessionID: session,
		Kind: "ask", RefKind: "ask", RefID: askID, Question: title, CreatedAt: time.Now()})
	e.must(err)
	require.True(e.t, inserted, "the ask of session %d reached no Watchman", session)
	return askID, itemID
}

func TestSubSession_AskReachesWatchman(t *testing.T) {
	for name, layout := range subLayouts() {
		t.Run(name, func(t *testing.T) {
			e := newTwinEnv(t)
			main, sub := layout(e, "claude")
			for _, session := range []int64{main, sub} {
				ask, item := e.askOf(session, "Which store?")
				e.run()
				it := e.item(item)
				wantOutcome(t, it, OutcomeAnswered)
				assert.Equal(t, "SQLite", it.Choice)
				status, ans := e.askAnswer(ask)
				assert.Equal(t, "answered", status)
				assert.Equal(t, []string{"SQLite"}, ans.Answers[0].Labels)
			}
			assert.Equal(t, 2, e.decideCalls())
		})
	}
	t.Run("another workbench stays the owner's", func(t *testing.T) {
		e := newTwinEnv(t)
		other, err := e.db.CreateWorkbench("other", t.TempDir())
		e.must(err)
		sub := e.addSession("claude", 0, e.session)
		_, err = e.db.Exec(`UPDATE terminal_sessions SET project_id = ? WHERE id = ?`, other, sub)
		e.must(err)
		main := e.wb
		e.wb = other
		ask := e.openAsk(sub, "Which store?")
		_, inserted, err := e.db.QueueWatchmanWaitPoint(db.WatchmanItem{WorkbenchID: other, SessionID: sub,
			Kind: "ask", RefKind: "ask", RefID: ask, Question: "Which store?", CreatedAt: time.Now()})
		e.must(err)
		assert.False(t, inserted)
		e.wb = main
		assert.Zero(t, e.run())
		status, _ := e.askAnswer(ask)
		assert.Equal(t, "open", status)
	})
	t.Run("an automation's ask stays outside", func(t *testing.T) {
		e := newTwinEnv(t)
		sub := e.addSession("claude", 0, e.session)
		_, err := e.db.Exec(`INSERT INTO automations (id, slug, scope, project_id, path) VALUES (1, 'nightly', 'workbench', ?, '/w/a.md')`, e.wb)
		e.must(err)
		_, err = e.db.Exec(`INSERT INTO automation_runs (id, automation_id, trigger, status) VALUES (1, 1, 'manual', 'succeeded')`)
		e.must(err)
		_, err = e.db.Exec(`UPDATE terminal_sessions SET automation_run_id = 1 WHERE id = ?`, sub)
		e.must(err)
		ask := e.openAsk(sub, "Which store?")
		e.run()
		status, _ := e.askAnswer(ask)
		assert.Equal(t, "open", status)
	})
}

// The host closes or the process dies between the ask and its item: the next
// pass, of a daemon started anew, finds the open ask and queues it once.
func TestSubSession_MissedAskQueuedNextPass(t *testing.T) {
	e := newTwinEnv(t)
	sub, _ := e.throughParent("claude")
	ask := e.openAsk(sub, "Which store?")
	e.twin = NewTwin(e.twin.d)
	scan := func() int {
		n, err := e.db.ScanWatchmanWaitPoints(time.Now(), func(s string) string { return s })
		e.must(err)
		return n
	}
	assert.Equal(t, 1, scan())
	assert.Zero(t, scan(), "queued once")
	e.run()
	status, _ := e.askAnswer(ask)
	assert.Equal(t, "answered", status)
	assert.Equal(t, 1, e.decideCalls())
	assert.Zero(t, scan())
}

// The same rules in the main session and in the sub-session: a call the twin
// allows, one it denies, one that is the owner's alone, and one that is held
// because the database's limits cannot be read.
func TestSubSession_PermissionDecidedAsInMain(t *testing.T) {
	calls := map[string]struct {
		command, choice string
		outcome, status string
		byRule          string // what the permission-evaluate hook says
	}{
		"allowed": {"go test ./internal/x", PermissionAllow, OutcomeAnswered, db.PermissionAllowed, PermissionAllow},
		"refused": {"rm -rf build", PermissionDeny, OutcomeAnswered, db.PermissionDenied, ""},
		"held":    {"git push origin main", PermissionAllow, OutcomeParked, db.PermissionDenied, PermissionDeny},
	}
	branch := func(context.Context, string) string { return "feature/x" }
	for name, layout := range subLayouts() {
		for _, kind := range []string{"claude", "opencode"} {
			for what, c := range calls {
				t.Run(name+"/"+kind+"/"+what, func(t *testing.T) {
					e := newTwinEnv(t)
					e.withPermRun(&permRun{branches: []string{"feature/x"}, headBase: "feature/watchman"})
					e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) { return permDecision(c.choice), nil }
					main, sub := layout(e, kind)
					type result struct {
						outcome, choice, category, park string
						status, by, opinion             string
					}
					decide := func(session int64) result {
						_, err := e.db.Exec(`UPDATE terminal_sessions SET kind = ? WHERE id = ?`, kind, session)
						e.must(err)
						req, err := e.db.OpenPermissionRequest(session, e.wb, "uuid", "Bash", c.command, false, time.Now(), db.AgentOrder{})
						e.must(err)
						item, inserted, err := e.db.QueueWatchmanWaitPoint(db.WatchmanItem{WorkbenchID: e.wb, SessionID: session,
							Kind: "permission", RefKind: "permission", RefID: req, Question: db.WatchmanPermissionText("Bash", c.command), CreatedAt: time.Now()})
						e.must(err)
						require.True(t, inserted, "the request of session %d reached no Watchman", session)
						e.run()
						it := e.item(item)
						require.Equal(t, "done", it.State)
						r := result{outcome: it.Outcome, choice: it.Choice, category: it.Category, park: it.ParkReason}
						r.status, r.by = e.permStatus(req)
						r.opinion, _, err = EvaluatePermission(context.Background(), e.db, session,
							PermissionQuestion{Tool: "Bash", Summary: c.command}, branch, nil, time.Now())
						e.must(err)
						return r
					}
					inMain, inSub := decide(main), decide(sub)
					assert.Equal(t, inMain, inSub)
					assert.Equal(t, c.outcome, inSub.outcome)
					assert.Equal(t, c.status, inSub.status)
					assert.Equal(t, askanswer.ByWatchman, inSub.by)
					assert.Equal(t, c.byRule, inSub.opinion)
				})
			}
		}
	}
	t.Run("its own folders count, not its parent's", func(t *testing.T) {
		e := newTwinEnv(t)
		sub := e.addSession("claude", 0, e.session)
		_, err := e.db.Exec(`UPDATE terminal_sessions SET folder_path = '/tmp/acme-other' WHERE id = ?`, sub)
		e.must(err)
		s, armed, err := e.db.WatchmanArmedSession(sub)
		e.must(err)
		require.True(t, armed)
		assert.Equal(t, "/tmp/acme-other", s.Folder)
	})
}

// failingArming is a store whose arming read fails.
type failingArming struct{ *db.DB }

func (failingArming) WatchmanArmedSession(int64) (db.ArmedSession, bool, error) {
	return db.ArmedSession{}, false, errors.New("the database is locked")
}

// The read of the cover fails: the item stays queued and the permission
// opinion is none, so the owner is asked.
func TestSubSession_ArmingReadFails(t *testing.T) {
	e := newTwinEnv(t)
	sub, _ := e.throughParent("claude")
	_, item := e.askOf(sub, "Which store?")
	_, err := e.db.Exec(`ALTER TABLE watchman_arming RENAME TO watchman_arming_away`)
	e.must(err)
	assert.Zero(t, e.run())
	it := e.item(item)
	assert.Equal(t, "queued", it.State)
	assert.Zero(t, it.Attempts)
	_, err = e.db.Exec(`ALTER TABLE watchman_arming_away RENAME TO watchman_arming`)
	e.must(err)

	got, _, err := EvaluatePermission(context.Background(), failingArming{e.db}, sub, PermissionQuestion{Tool: "Bash", Summary: "go test ./..."},
		func(context.Context, string) string { return "feature/x" }, nil, time.Now())
	require.Error(t, err)
	assert.Empty(t, got)

	e.run()
	wantOutcome(t, e.item(item), OutcomeAnswered)
}

func (e *twinEnv) handoverOf(session, target int64) (askID, itemID int64) {
	e.t.Helper()
	askID = e.openAsk(session, "Left: the CSV import")
	itemID, _, err := queueItem(e.db, db.WatchmanItem{WorkbenchID: e.wb, SessionID: session, TargetID: target,
		Kind: "handover", RefKind: "ask", RefID: askID, Question: "Left: the CSV import"})
	e.must(err)
	return askID, itemID
}

// "Continue" is a start, and a parent gives no right to one: the hand-over is
// parked with no model call, by the next pass too when the first one died.
func TestSubSession_HandoverIsParkedForTheOwner(t *testing.T) {
	continues := func(e *twinEnv) {
		e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
			d := decision(HandoverContinue)
			d.Category = "finish"
			return d, nil
		}
	}
	t.Run("through the parent", func(t *testing.T) {
		e := newTwinEnv(t)
		continues(e)
		sub, target := e.throughParent("claude")
		ask, item := e.handoverOf(sub, target)
		e.run()
		e.wantParked(ask, item, reasonThroughParent)
		assert.Zero(t, e.decideCalls())
		assert.Empty(t, e.started)
	})
	t.Run("the process died before the park", func(t *testing.T) {
		e := newTwinEnv(t)
		continues(e)
		sub, target := e.throughParent("claude")
		ask, item := e.handoverOf(sub, target)
		it, err := e.db.LeaseArmedWatchmanItem(time.Now().Add(-time.Hour), time.Minute, nil)
		e.must(err)
		require.NotNil(t, it)
		e.twin = NewTwin(e.twin.d)
		e.run()
		e.wantParked(ask, item, reasonThroughParent)
		assert.Zero(t, e.decideCalls())
	})
	t.Run("the parent was taken back first", func(t *testing.T) {
		e := newTwinEnv(t)
		continues(e)
		sub, target := e.throughParent("claude")
		ask, item := e.handoverOf(sub, target)
		e.disarm()
		assert.Zero(t, e.run())
		assert.Equal(t, "queued", e.item(item).State)
		status, _ := e.askAnswer(ask)
		assert.Equal(t, "open", status)
	})
	t.Run("covered in its own right as today", func(t *testing.T) {
		e := newTwinEnv(t)
		continues(e)
		sub, target := e.throughParent("claude")
		e.armTargetRow(target)
		_, item := e.handoverOf(sub, target)
		e.run()
		wantOutcome(t, e.item(item), OutcomeAnswered)
		assert.Len(t, e.started, 1)
	})
}

// newThroughEnv is a helperEnv whose session has a target of its own outside
// the handed-over work, and whose parent has its own row: Watchman has the
// session through its parent only. The parent works on another branch.
func newThroughEnv(t *testing.T) *helperEnv {
	t.Helper()
	e := newHelperEnv(t)
	e.disarm()
	_, err := e.db.DeleteWatchmanArming("target", e.target)
	e.must(err)
	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: e.parent, ArmedAt: time.Now(), ArmedBy: "cli"}))
	e.setSession(e.parent, "target_id", nil)
	e.setSession(e.session, "target_inherited", 0)
	e.above.Branch = "task/umbrella"
	e.above.Round.HeadSHA = "p1"
	return e
}

func (e *helperEnv) mark(review int64) string { return e.item(review).Error }

func TestSubSession_ApprovedThroughParentQueuesNoMerge(t *testing.T) {
	e := newThroughEnv(t)
	review := e.approve()
	rounds := e.rounds()
	require.Len(t, rounds, 1)
	assert.Equal(t, db.ReviewOutcomeApproved, rounds[0].Outcome, "the round is closed")
	for range 3 {
		e.passAfter(time.Hour)
	}
	assert.Zero(t, e.mergeItems(), "the parent works: the branch is its to take")
	assert.Empty(t, e.gh.mergeCalls())
	branch, err := e.db.BranchLeftToParent(context.Background(), e.session)
	e.must(err)
	assert.Equal(t, "task/export", branch, "the summary to the parent names it")

	e.gh.inUmb = true // the parent merged the branch into its own
	e.passAfter(time.Hour)
	assert.Empty(t, e.mark(review), "taken: nothing is owed any more")
	e.finishParent()
	e.passAfter(time.Hour)
	assert.Zero(t, e.mergeItems())
}

// Its own target under an armed one keeps the merge, as today.
func TestSubSession_ApprovedInItsOwnRightIsMerged(t *testing.T) {
	e := newThroughEnv(t)
	e.armTargetRow(e.target)
	e.queueReview()
	e.run()
	assert.Equal(t, 1, e.mergeItems())
}

// The review was queued under an armed target the session has left since: only
// its parent covers it now, so its branch is the parent's.
func TestSubSession_ApprovedAfterItLeftTheTargetQueuesNoMerge(t *testing.T) {
	e := newThroughEnv(t)
	e.armTargetRow(e.target)
	review := e.queueReview()
	e.setSession(e.session, "target_id", e.newTarget(0))
	e.run()
	wantOutcome(t, e.item(review), OutcomeApproved)
	assert.Zero(t, e.mergeItems())
	e.passAfter(time.Hour)
	assert.Zero(t, e.mergeItems())
	assert.Empty(t, e.gh.mergeCalls())
	assert.NotEmpty(t, e.mark(review), "it waits for the parent")
	e.finishParent()
	e.passAfter(time.Hour)
	wantOutcome(t, e.merge(), OutcomeParked)
}

// It left the target after the Approve: the mark follows.
func TestSubSession_LeftTheTargetAfterTheApprove(t *testing.T) {
	e := newHelperEnv(t)
	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: e.parent, ArmedAt: time.Now(), ArmedBy: "cli"}))
	e.disarm()
	e.approve()
	e.must(e.db.SetSessionTarget(e.session, sql.NullInt64{Int64: e.newTarget(0), Valid: true}))
	e.above.Branch, e.above.Round.HeadSHA = "task/umbrella", "p1"
	e.passAfter(time.Hour)
	assert.Zero(t, e.mergeItems())
	e.deleteParent()
	e.passAfter(time.Hour)
	wantOutcome(t, e.merge(), OutcomeParked)
	assert.Empty(t, e.gh.mergeCalls())
}

func (e *helperEnv) deleteParent() {
	e.t.Helper()
	_, err := e.db.Exec(`DELETE FROM terminal_sessions WHERE id = ?`, e.parent)
	e.must(err)
}

// approvedRound is an approved round of session at head.
func (e *helperEnv) approvedRound(session int64, head string) int64 {
	e.t.Helper()
	round, err := e.db.CreateReviewRound(db.ReviewRound{ProjectID: e.wb, SessionID: sql.NullInt64{Int64: session, Valid: true},
		Source: db.ReviewSourceFolder, FolderRoot: "/tmp/acme", BaseSHA: "b1", BaseLabel: "main", TreeSHA: "t2", HeadSHA: head})
	e.must(err)
	_, err = e.db.Exec(`UPDATE review_rounds SET outcome = 'approved' WHERE id = ?`, round)
	e.must(err)
	return round
}

func TestSubSession_ApprovedBranchWithoutParentIsACard(t *testing.T) {
	card := func(t *testing.T, e *helperEnv) {
		t.Helper()
		it := e.merge()
		wantOutcome(t, it, OutcomeParked)
		assert.Contains(t, it.ParkReason, "task/export")
		assert.Empty(t, e.gh.mergeCalls())
	}
	for name, leave := range map[string]func(e *helperEnv){
		"finished": func(e *helperEnv) { e.finishParent() },
		"finished, then Watchman restarted": func(e *helperEnv) {
			e.finishParent()
			e.twin = NewTwin(e.twin.d)
		},
		"both finished, and the upkeep ran": func(e *helperEnv) {
			e.finishParent()
			e.setSession(e.session, "finished_at", "2026-12-01T00:00:00Z")
			_, err := e.db.PruneWatchmanArming()
			e.must(err)
		},
		"finished, and its place cannot be read": func(e *helperEnv) {
			e.finishParent()
			e.aboveErr = errors.New("git: no such folder")
		},
		"deleted from the list": func(e *helperEnv) { e.deleteParent() },
		"deleted, and the upkeep ran": func(e *helperEnv) {
			e.deleteParent()
			_, err := e.db.PruneWatchmanArming()
			e.must(err)
		},
		"deleted, then Watchman restarted": func(e *helperEnv) {
			e.deleteParent()
			e.twin = NewTwin(e.twin.d)
		},
		"finished, then deleted": func(e *helperEnv) {
			e.finishParent()
			e.deleteParent()
		},
		"both deleted": func(e *helperEnv) {
			e.deleteParent()
			_, err := e.db.Exec(`DELETE FROM terminal_sessions WHERE id = ?`, e.session)
			e.must(err)
			_, err = e.db.PruneWatchmanArming()
			e.must(err)
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newThroughEnv(t)
			e.approve()
			leave(e)
			e.passAfter(time.Hour)
			card(t, e)
			e.passAfter(time.Hour)
			card(t, e) // one card, once
		})
	}
	// The log says what kind of failure it was, never git's words or a folder
	// (FILES-01).
	t.Run("the log of a place that cannot be read", func(t *testing.T) {
		e := newThroughEnv(t)
		e.approve()
		e.finishParent()
		e.aboveErr = errors.New("fatal: not a git repository: /home/dev/acme")
		out := captureLog(t)
		e.passAfter(time.Hour)
		card(t, e)
		assert.Contains(t, out.String(), "whether the parent took branch task/export is not known (other)")
		assert.NotContains(t, out.String(), "/home/dev/acme")
		assert.NotContains(t, out.String(), "fatal:")
	})
	t.Run("its agent exited without finishing", func(t *testing.T) {
		e := newThroughEnv(t)
		e.approve()
		e.port.live[e.parent] = false
		e.passAfter(time.Minute)
		assert.Zero(t, e.mergeItems(), "it may come back")
		e.passAfter(mergeGrace)
		card(t, e)
	})
	t.Run("the host does not answer", func(t *testing.T) {
		e := newThroughEnv(t)
		e.approve()
		e.liveErr = errors.New("session host is closed")
		for range 3 {
			e.passAfter(time.Hour)
		}
		assert.Zero(t, e.mergeItems(), "nobody knows that the parent is gone")
		e.liveErr = nil
		e.port.live[e.parent] = false
		e.passAfter(time.Hour)
		e.passAfter(mergeGrace)
		card(t, e)
	})
	t.Run("taken back first", func(t *testing.T) {
		e := newThroughEnv(t)
		review := e.approve()
		_, err := e.db.DeleteWatchmanArming("session", e.parent)
		e.must(err)
		e.finishParent()
		e.passAfter(time.Hour)
		assert.Zero(t, e.mergeItems())
		assert.NotEmpty(t, e.mark(review))
	})
	t.Run("taken back between the read and the card", func(t *testing.T) {
		e := newThroughEnv(t)
		review := e.approve()
		items, err := e.db.WaitingHelperMerges(context.Background())
		e.must(err)
		require.Len(t, items, 1)
		_, err = e.db.DeleteWatchmanArming("session", e.parent)
		e.must(err)
		parked, err := e.db.ParkLeftBranch(items[0], db.WatchmanItem{WorkbenchID: e.wb, SessionID: e.session, TargetID: e.target,
			RefKind: "round", RefID: e.roundOf(review)}, "gone", e.clock)
		e.must(err)
		assert.False(t, parked)
		assert.Zero(t, e.mergeItems())
	})
	t.Run("handed over under a target, then deleted", func(t *testing.T) {
		e := newThroughEnv(t)
		_, err := e.db.DeleteWatchmanArming("session", e.parent)
		e.must(err)
		goal := e.newTarget(0)
		e.armTargetRow(goal)
		e.setSession(e.parent, "target_id", goal)
		e.approve()
		e.deleteParent()
		e.passAfter(time.Hour)
		card(t, e)
	})
	// The next pass after the parent came under a target notes it, so the
	// delete after that is still known for one.
	t.Run("moved under a target meanwhile, then deleted", func(t *testing.T) {
		e := newThroughEnv(t)
		e.approve()
		goal := e.newTarget(0)
		e.armTargetRow(goal)
		e.setSession(e.parent, "target_id", goal)
		_, err := e.db.DeleteWatchmanArming("session", e.parent)
		e.must(err)
		e.passAfter(time.Minute)
		assert.Zero(t, e.mergeItems())
		e.deleteParent()
		e.passAfter(time.Hour)
		card(t, e)
	})
	t.Run("a session between them deleted", func(t *testing.T) {
		e := newThroughEnv(t)
		between := e.addSession("claude", e.newTarget(0), e.parent)
		e.setSession(e.session, "parent_session_id", between)
		e.approve()
		_, err := e.db.Exec(`DELETE FROM terminal_sessions WHERE id = ?`, between)
		e.must(err)
		e.passAfter(time.Hour)
		card(t, e)
	})
	t.Run("being deleted", func(t *testing.T) {
		e := newThroughEnv(t)
		e.approve()
		e.setSession(e.parent, "delete_requested_at", "2026-12-01T00:00:00Z")
		e.passAfter(time.Minute)
		_, err := e.db.PruneWatchmanArming()
		e.must(err)
		assert.Zero(t, e.mergeItems(), "the delete may be undone")
		e.setSession(e.parent, "delete_requested_at", nil)
		e.passAfter(time.Hour)
		assert.Zero(t, e.mergeItems())
		// One that never ends holds the branch no longer than an agent gone.
		e.setSession(e.parent, "delete_requested_at", "2026-12-01T00:00:00Z")
		e.passAfter(time.Hour)
		assert.Zero(t, e.mergeItems())
		e.passAfter(mergeGrace)
		card(t, e)
	})
	t.Run("taken back, then deleted", func(t *testing.T) {
		e := newThroughEnv(t)
		review := e.approve()
		_, err := e.db.DeleteWatchmanArming("session", e.parent)
		e.must(err)
		e.deleteParent()
		e.passAfter(time.Hour)
		assert.Zero(t, e.mergeItems())
		assert.NotEmpty(t, e.mark(review))
	})
	t.Run("deleted, then handed over itself", func(t *testing.T) {
		e := newThroughEnv(t)
		e.approve()
		e.deleteParent()
		e.arm()
		e.passAfter(time.Hour)
		wantOutcome(t, e.merge(), OutcomeMerged)
	})
	t.Run("deleted, handed over itself between the read and the card", func(t *testing.T) {
		e := newThroughEnv(t)
		review := e.approve()
		e.deleteParent()
		items, err := e.db.WaitingHelperMerges(context.Background())
		e.must(err)
		require.Len(t, items, 1)
		e.arm()
		parked, err := e.db.ParkLeftBranch(items[0], db.WatchmanItem{WorkbenchID: e.wb, SessionID: e.session, TargetID: e.target,
			RefKind: "round", RefID: e.roundOf(review)}, "gone", e.clock)
		e.must(err)
		assert.False(t, parked)
		e.passAfter(time.Hour)
		wantOutcome(t, e.merge(), OutcomeMerged)
	})
	t.Run("deleted with the branch in its approved round", func(t *testing.T) {
		e := newThroughEnv(t)
		review := e.approve()
		round := e.approvedRound(e.parent, "h1")
		_, err := e.db.Exec(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, round_id, state, outcome, created_at)
			VALUES (?, ?, 'review_code', 'session', ?, ?, 'done', 'approved', '2026-12-01T00:00:00Z')`, e.wb, e.parent, e.parent, round)
		e.must(err)
		e.deleteParent()
		e.passAfter(time.Hour)
		assert.Empty(t, e.mark(review))
		assert.Zero(t, e.mergeItems())
	})
	// The session that replaced the parent took the branch and finished.
	t.Run("the parent's finished replacement has it", func(t *testing.T) {
		for _, last := range []bool{false, true} {
			e := newThroughEnv(t)
			review := e.approve()
			again := e.addSession("claude", 0, 0)
			_, err := e.db.Exec(`INSERT INTO watchman_starts (target_id, cause, session_id, started_at, ok, replaces_session_id)
				VALUES (?, 'restart', ?, '2026-12-01T00:00:00Z', 1, ?)`, e.target, again, e.parent)
			e.must(err)
			e.finishParent()
			e.approvedRound(again, "h1")
			e.setSession(again, "finished_at", "2026-12-01T00:10:00Z")
			if last { // and a live one replaced that
				third := e.addSession("claude", 0, 0)
				_, err := e.db.Exec(`INSERT INTO watchman_starts (target_id, cause, session_id, started_at, ok, replaces_session_id)
					VALUES (?, 'restart', ?, '2026-12-01T00:20:00Z', 1, ?)`, e.target, third, again)
				e.must(err)
			}
			e.passAfter(time.Hour)
			assert.Empty(t, e.mark(review))
			assert.Zero(t, e.mergeItems())
		}
	})
	t.Run("handed over itself meanwhile", func(t *testing.T) {
		e := newThroughEnv(t)
		e.approve()
		e.finishParent()
		e.arm()
		e.passAfter(time.Hour)
		wantOutcome(t, e.merge(), OutcomeMerged)
	})
	t.Run("the parent's approved round has it", func(t *testing.T) {
		e := newThroughEnv(t)
		review := e.approve()
		e.parentApproved("h1", "/tmp/acme", OutcomeMerged)
		_, err := e.db.Exec(`UPDATE review_rounds SET outcome = 'approved' WHERE session_id = ?`, e.parent)
		e.must(err)
		e.passAfter(time.Hour)
		assert.Empty(t, e.mark(review))
		assert.Equal(t, 1, e.mergeItems(), "the parent's own")
	})
}

// during runs do once while the twin decides the next review, or, with late,
// when it reads the review place again after the decision.
func (e *helperEnv) during(late bool, do func()) {
	decided := false
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		decided = true
		if !late {
			do()
		}
		return reviewDecision(ReviewApprove), nil
	}
	if !late {
		return
	}
	place := e.twin.d.ReviewPlace
	e.twin.d.ReviewPlace = func(ctx context.Context, wb, session int64) (ReviewPlace, error) {
		if decided && session == e.session {
			decided = false
			do()
		}
		return place(ctx, wb, session)
	}
}

func (e *helperEnv) upkeep() {
	e.t.Helper()
	_, err := e.db.PruneWatchmanArmingAt(e.clock)
	e.must(err)
}

// The parent goes while the twin decides the review: the approved branch still
// gets its one card, and a Take back at that moment still leaves none.
func TestSubSession_ParentGoneDuringTheDecision(t *testing.T) {
	takeBack := func(e *helperEnv) {
		_, err := e.db.DeleteWatchmanArming("session", e.parent)
		e.must(err)
	}
	for _, late := range []bool{false, true} {
		for name, tc := range map[string]struct {
			do   func(e *helperEnv)
			card bool
		}{
			"deleted":                      {func(e *helperEnv) { e.deleteParent() }, true},
			"deleted, and the upkeep ran":  {func(e *helperEnv) { e.deleteParent(); e.upkeep() }, true},
			"taken back":                   {takeBack, false},
			"taken back, then deleted":     {func(e *helperEnv) { takeBack(e); e.deleteParent(); e.upkeep() }, false},
			"deleted, then taken back too": {func(e *helperEnv) { e.deleteParent(); takeBack(e) }, false},
		} {
			t.Run(fmt.Sprintf("%s, late %v", name, late), func(t *testing.T) {
				e := newThroughEnv(t)
				e.during(late, func() { tc.do(e) })
				review := e.queueReview()
				e.run()
				wantOutcome(t, e.item(review), OutcomeApproved)
				for range 4 {
					e.upkeep()
					e.passAfter(time.Hour)
					// Right after the card too, before the upkeep that drops the row.
					rows, err := e.db.ListWatchmanArming()
					e.must(err)
					assert.Empty(t, rows, "no hand-over is shown")
				}
				assert.Empty(t, e.gh.mergeCalls())
				if !tc.card {
					assert.Zero(t, e.mergeItems())
					return
				}
				it := e.merge()
				wantOutcome(t, it, OutcomeParked)
				assert.Contains(t, it.ParkReason, "task/export")
				e.upkeep()
				assert.Zero(t, e.armingRows(), "the card ends the hold")
			})
		}
	}
	t.Run("deleted, and handed over itself", func(t *testing.T) {
		e := newThroughEnv(t)
		e.during(false, func() { e.deleteParent(); e.arm() })
		e.queueReview()
		e.run()
		assert.Equal(t, 1, e.mergeItems(), "Watchman's to merge")
	})
	// The target it was handed over by went with it: nothing is left to hold
	// the branch, whether the upkeep dropped that target's row yet or not.
	for _, upkeep := range []bool{false, true} {
		t.Run(fmt.Sprintf("deleted with its armed target, upkeep %v", upkeep), func(t *testing.T) {
			e := newThroughEnv(t)
			_, err := e.db.DeleteWatchmanArming("session", e.parent)
			e.must(err)
			goal := e.newTarget(0)
			e.armTargetRow(goal)
			e.setSession(e.parent, "target_id", goal)
			e.during(false, func() {
				e.deleteParent()
				_, err := e.db.Exec(`DELETE FROM targets WHERE id = ?`, goal)
				e.must(err)
				if upkeep {
					e.upkeep()
				}
			})
			e.queueReview()
			e.run()
			e.passAfter(time.Hour)
			assert.Zero(t, e.mergeItems())
			assert.Empty(t, e.gh.mergeCalls())
		})
	}
	// What the start of an attempt noted is no reason to show the owner.
	t.Run("every attempt died", func(t *testing.T) {
		e := newThroughEnv(t)
		review := e.queueReview()
		_, err := e.db.Exec(`UPDATE watchman_items SET attempts = ?, error = ? WHERE id = ?`, MaxAttempts,
			db.HelperMergeMark{Parent: e.parent, Via: e.parent}.String(), review)
		e.must(err)
		e.run()
		it := e.item(review)
		wantOutcome(t, it, OutcomeParked)
		assert.NotContains(t, it.ParkReason, "the merge waits")
	})
}

func (e *helperEnv) armingRows() (n int) {
	e.t.Helper()
	e.must(e.db.QueryRow(`SELECT COUNT(*) FROM watchman_arming`).Scan(&n))
	return n
}

// Watchman stopped in the middle of a review whose session finished after it:
// nobody takes that review again, so its note holds the parent's row no longer
// than its lease.
func TestSubSession_NoteOfADeadReviewHoldsNothing(t *testing.T) {
	for name, gone := range map[string]func(e *helperEnv){
		"the parent finished":    func(e *helperEnv) { e.finishParent() },
		"the parent was deleted": func(e *helperEnv) { e.deleteParent() },
	} {
		t.Run(name, func(t *testing.T) {
			e := newThroughEnv(t)
			review := e.queueReview()
			it, err := e.db.LeaseArmedWatchmanItem(e.clock, LeaseFor, func(it db.WatchmanItem) bool { return it.ID == review })
			e.must(err)
			require.NotNil(t, it)
			covered, err := e.db.NoteHeldReview(context.Background(), *it)
			e.must(err)
			require.True(t, covered)
			// The daemon died here.
			e.setSession(e.session, "finished_at", "2026-12-01T00:00:00Z")
			gone(e)

			e.clock = *it.LeaseUntil
			e.upkeep()
			assert.Equal(t, 1, e.armingRows(), "the lease still runs: so may the review")
			e.clock = e.clock.Add(time.Second)
			e.upkeep()
			assert.Zero(t, e.armingRows())
			st, err := watchman.Status(context.Background(), e.db, 0, watchman.StatusOptions{Git: func(context.Context, string, ...string) ([]byte, error) { return nil, errors.New("not a repository") }})
			e.must(err)
			assert.Empty(t, st.Armed)
			e.passAfter(time.Hour)
			assert.Zero(t, e.mergeItems(), "nothing was approved: no card")
			assert.Empty(t, e.gh.mergeCalls())
		})
	}
}

// A Mac that slept in the middle of a review ends it after its lease, when the
// upkeep dropped the row its note named. It approves nothing then: the pass
// would read the deleted parent as a Take back and tell nobody.
func TestSubSession_ApprovePastTheLeaseOfADroppedCover(t *testing.T) {
	for _, late := range []bool{false, true} {
		t.Run(fmt.Sprintf("late %v", late), func(t *testing.T) {
			e := newThroughEnv(t)
			e.during(late, func() {
				e.deleteParent()
				e.clock = e.clock.Add(LeaseFor + time.Second)
				e.upkeep()
			})
			review := e.queueReview()
			e.run()
			assert.Equal(t, "deciding", e.item(review).State)
			rounds := e.rounds()
			require.Len(t, rounds, 1)
			assert.Empty(t, rounds[0].Outcome, "the round stays open for the owner")
			assert.Zero(t, e.mergeItems())
		})
	}
}

// The same sleep, with the rest that may end meanwhile: the parent and the
// sub-session both finished, or the parent taken back first and gone after. The
// dropped row tells nobody which it was, so nothing is approved, and no later
// pass takes the review again, approves, merges or puts a card.
func TestSubSession_LostLeaseStaysLostOnLaterPasses(t *testing.T) {
	finishBoth := func(e *helperEnv) {
		e.finishParent()
		e.setSession(e.session, "finished_at", "2026-12-01T00:00:00Z")
	}
	for name, gone := range map[string]func(e *helperEnv){
		"both finished":            finishBoth,
		"taken back, then deleted": func(e *helperEnv) { e.takeBackParent(); e.deleteParent() },
	} {
		for _, late := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, late %v", name, late), func(t *testing.T) {
				e := newThroughEnv(t)
				e.during(late, func() {
					gone(e)
					e.clock = e.clock.Add(LeaseFor + time.Second)
					e.upkeep()
				})
				review := e.queueReview()
				e.run()
				for range 3 {
					e.upkeep()
					e.passAfter(time.Hour)
				}
				assert.Equal(t, "deciding", e.item(review).State)
				rounds := e.rounds()
				require.Len(t, rounds, 1)
				assert.Empty(t, rounds[0].Outcome, "the round stays open for the owner")
				assert.Zero(t, e.mergeItems())
				assert.Empty(t, e.gh.mergeCalls())
			})
		}
	}
}

// Only the parent finished: its row stays while the sub-session works, so the
// review ends as it does without the sleep, with the owner's one card.
func TestSubSession_FinishedParentPastTheLeaseGivesTheCard(t *testing.T) {
	e := newThroughEnv(t)
	e.during(false, func() {
		e.finishParent()
		e.clock = e.clock.Add(LeaseFor + time.Second)
		e.upkeep()
	})
	review := e.queueReview()
	e.run()
	wantOutcome(t, e.item(review), OutcomeApproved)
	for range 3 {
		e.upkeep()
		e.passAfter(time.Hour)
	}
	wantOutcome(t, e.merge(), OutcomeParked)
	assert.Empty(t, e.gh.mergeCalls())
}

// takeBackParent is the owner's Take back of the parent. As in
// watchmangoal.TakeBack, only the parent's row goes: the notes on its
// sub-sessions' reviews still name it.
func (e *helperEnv) takeBackParent() {
	e.t.Helper()
	_, err := e.db.DeleteWatchmanArming("session", e.parent)
	e.must(err)
}

// WATCHMAN-04: the owner takes the working parent back while the twin decides,
// and the Mac sleeps past the lease. The review finishes as it does without the
// sleep: approved, with nothing for Watchman to merge.
func TestSubSession_TakeBackPastTheLeaseKeepsTheApproval(t *testing.T) {
	for _, late := range []bool{false, true} {
		t.Run(fmt.Sprintf("late %v", late), func(t *testing.T) {
			e := newThroughEnv(t)
			e.during(late, func() {
				e.takeBackParent()
				e.clock = e.clock.Add(LeaseFor + time.Second)
				e.upkeep()
			})
			review := e.queueReview()
			e.run()
			wantOutcome(t, e.item(review), OutcomeApproved)
			rounds := e.rounds()
			require.Len(t, rounds, 1)
			assert.Equal(t, db.ReviewOutcomeApproved, rounds[0].Outcome)
			e.finishParent()
			for range 3 {
				e.upkeep()
				e.passAfter(time.Hour)
			}
			assert.Zero(t, e.mergeItems(), "the owner took it back: no merge and no card")
			assert.Empty(t, e.gh.mergeCalls())
		})
	}
}

// The same Take back, and the parent finishes too before the lease runs out. The
// upkeep keeps a finished parent's row while its sub-session works, so the row
// that is gone was the owner's to take: the approval stands. A parent a
// check-in restarted, taken back through its replacement, is the same.
func TestSubSession_TakeBackOfAParentThatFinishedKeepsTheApproval(t *testing.T) {
	for name, takeBack := range map[string]func(e *helperEnv){
		"itself": func(e *helperEnv) { e.takeBackParent(); e.finishParent() },
		"through its replacement": func(e *helperEnv) {
			again := e.addSession("claude", 0, 0)
			kept, err := e.db.HandOverCheckinRestart(e.parent, again)
			e.must(err)
			require.True(e.t, kept, "the sub-session is covered through the old one")
			e.finishParent()
			_, err = e.db.DeleteWatchmanArming("session", again)
			e.must(err)
			e.must(e.db.WithTx(func(tx *sql.Tx) error {
				_, err := db.ReleaseReplacedSessionsTx(tx, []int64{again})
				return err
			}))
		},
	} {
		for _, late := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, late %v", name, late), func(t *testing.T) {
				e := newThroughEnv(t)
				e.during(late, func() {
					takeBack(e)
					require.Zero(t, e.armingRows())
					e.clock = e.clock.Add(LeaseFor + time.Second)
					e.upkeep()
				})
				review := e.queueReview()
				e.run()
				wantOutcome(t, e.item(review), OutcomeApproved)
				for range 3 {
					e.upkeep()
					e.passAfter(time.Hour)
				}
				assert.Zero(t, e.mergeItems(), "the owner took it back: no merge and no card")
				assert.Empty(t, e.gh.mergeCalls())
			})
		}
	}
}

// A finished parent that is being deleted is not kept by its sub-session: the
// upkeep may have dropped its row, so nothing is approved.
func TestSubSession_FinishedParentBeingDeletedPastTheLease(t *testing.T) {
	e := newThroughEnv(t)
	e.during(false, func() {
		e.finishParent()
		e.setSession(e.parent, "delete_requested_at", "2026-12-01T00:00:00Z")
		e.clock = e.clock.Add(LeaseFor + time.Second)
		e.upkeep()
		require.Zero(t, e.armingRows())
	})
	review := e.queueReview()
	e.run()
	assert.Equal(t, "deciding", e.item(review).State)
	assert.Empty(t, e.rounds()[0].Outcome, "the round stays open for the owner")
	assert.Zero(t, e.mergeItems())
}

// Another decider took the expired review before this one ended: that one's
// answer counts, and this one's approval is rolled back, taken back or not.
func TestSubSession_ApprovalOfATakenOverReviewIsRolledBack(t *testing.T) {
	for _, takenBack := range []bool{false, true} {
		t.Run(fmt.Sprintf("taken back %v", takenBack), func(t *testing.T) {
			e := newThroughEnv(t)
			var review int64
			var other *db.WatchmanItem
			e.during(true, func() {
				e.clock = e.clock.Add(LeaseFor + time.Second)
				var err error
				other, err = e.db.LeaseArmedWatchmanItem(e.clock, LeaseFor, func(it db.WatchmanItem) bool { return it.ID == review })
				e.must(err)
				if takenBack {
					e.takeBackParent()
				}
			})
			review = e.queueReview()
			e.run()
			require.NotNil(t, other, "the expired lease is free to take")
			var state, lease string
			e.must(e.db.QueryRow(`SELECT state, lease_until FROM watchman_items WHERE id = ?`, review).Scan(&state, &lease))
			assert.Equal(t, "deciding", state)
			assert.Equal(t, other.LeaseUntil.UTC().Format(time.RFC3339), lease, "the other decider's")
			rounds := e.rounds()
			require.Len(t, rounds, 1)
			assert.Empty(t, rounds[0].Outcome)
			assert.Zero(t, e.mergeItems())
		})
	}
}

// Watchman died while it decided, and the owner took the parent back: nothing
// was approved, so nothing is kept. The review waits for a new hand-over, which
// decides it once.
func TestSubSession_TakeBackOfAReviewThatDied(t *testing.T) {
	e := newThroughEnv(t)
	review := e.queueReview()
	it, err := e.db.LeaseArmedWatchmanItem(e.clock, LeaseFor, func(it db.WatchmanItem) bool { return it.ID == review })
	e.must(err)
	require.NotNil(t, it)
	_, err = e.db.NoteHeldReview(context.Background(), *it)
	e.must(err)
	e.takeBackParent() // and the daemon starts again
	for range 3 {
		e.upkeep()
		e.passAfter(time.Hour)
	}
	assert.Equal(t, "deciding", e.item(review).State)
	assert.Empty(t, e.rounds(), "nobody decided it")
	assert.Zero(t, e.mergeItems())

	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: e.parent, ArmedAt: e.clock, ArmedBy: "cli"}))
	e.passAfter(time.Hour)
	wantOutcome(t, e.item(review), OutcomeApproved)
	assert.Len(t, e.rounds(), 1)
	assert.Zero(t, e.mergeItems(), "the parent merges the branch")
}

// The parent that is gone was not the one handed over, and that one is
// restarted before the next pass.
func TestSubSession_CoverRestartedAfterTheParentWent(t *testing.T) {
	for _, restarted := range []bool{false, true} {
		t.Run(fmt.Sprintf("restarted %v", restarted), func(t *testing.T) {
			e := newThroughEnv(t)
			between := e.addSession("claude", e.newTarget(0), e.parent)
			e.setSession(e.session, "parent_session_id", between)
			e.approve()
			e.setSession(e.session, "finished_at", "2026-12-01T00:00:00Z")
			_, err := e.db.Exec(`DELETE FROM terminal_sessions WHERE id = ?`, between)
			e.must(err)
			if restarted {
				again := e.addSession("claude", 0, 0)
				_, err := e.db.HandOverCheckinRestart(e.parent, again)
				e.must(err)
				e.finishParent()
				e.upkeep()
			}
			e.passAfter(time.Hour)
			wantOutcome(t, e.merge(), OutcomeParked)
			assert.Empty(t, e.gh.mergeCalls())
		})
	}
}

// The session handed over is deleted while the parent works: the branch waits
// for the parent, and no hand-over is shown meanwhile.
func TestSubSession_DeletedCoverIsNotShown(t *testing.T) {
	e := newThroughEnv(t)
	between := e.addSession("claude", e.newTarget(0), e.parent)
	e.setSession(e.session, "parent_session_id", between)
	e.port.live[between] = true
	review := e.approve()
	e.deleteParent()
	e.upkeep()
	e.passAfter(time.Hour)
	assert.Zero(t, e.mergeItems(), "the parent still works")
	assert.NotEmpty(t, e.mark(review))
	rows, err := e.db.ListWatchmanArming()
	e.must(err)
	assert.Empty(t, rows)
	e.setSession(between, "finished_at", "2026-12-01T00:00:00Z")
	e.upkeep()
	e.passAfter(time.Hour)
	wantOutcome(t, e.merge(), OutcomeParked)
}

// Through the parent no session is started for a sub-session's stopped work,
// and its target's leaves are not Watchman's to close.
func TestSubSession_NoStartOrCloseThroughParent(t *testing.T) {
	e := newTwinEnv(t)
	sub, target := e.throughParent("claude")
	own, err := e.db.WatchmanItemArmed(sub, target)
	e.must(err)
	assert.False(t, own)
	armed, err := e.db.WatchmanStartArmed(sub, target)
	e.must(err)
	assert.False(t, armed, "no start on its target")
	assert.False(t, e.twin.restartsIn(context.Background(), sub, "/tmp/acme/sub"), "no restart is owed there")

	// A merge item planted for it is never taken up.
	item, _, err := queueItem(e.db, db.WatchmanItem{WorkbenchID: e.wb, SessionID: sub, TargetID: target,
		Kind: "merge", RefKind: "round", RefID: 1, Question: "task/export"})
	e.must(err)
	e.run()
	it := e.item(item)
	assert.Equal(t, "queued", it.State)
	assert.Zero(t, it.Attempts)
}

// The goal is reached: what was covered through its sessions goes with it,
// and so does a session one of them had replaced, in the same commit.
func TestSubSession_ReachedGoalReleasesIt(t *testing.T) {
	covered := func(e *judgeEnv, id int64) bool {
		ok, err := e.db.WatchmanSessionArmed(id)
		e.must(err)
		return ok
	}
	t.Run("a sub-session", func(t *testing.T) {
		e := newJudgeEnv(t)
		sub := e.addSession("claude", 0, e.session)
		require.True(t, covered(e, sub))
		require.True(t, e.reached())
		assert.False(t, covered(e, sub))
	})
	for name, link := range map[string]func(e *judgeEnv, old int64){
		"a stall restart": func(e *judgeEnv, old int64) {
			e.exec(`INSERT INTO watchman_starts (target_id, cause, session_id, started_at, ok, replaces_session_id)
				VALUES (?, 'restart', ?, '2026-12-01T00:00:00Z', 1, ?)`, e.target, e.session, old)
		},
		"a check-in's restart": func(e *judgeEnv, old int64) {
			e.exec(`UPDATE watchman_arming SET replaced_by_session_id = ? WHERE scope = 'session' AND ref_id = ?`, e.session, old)
		},
	} {
		t.Run("the session replaced by "+name, func(t *testing.T) {
			e := newJudgeEnv(t)
			old := e.addSession("claude", e.newTarget(0), 0)
			sub := e.addSession("claude", 0, old)
			e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: old, ArmedAt: time.Now(), ArmedBy: "cli"}))
			e.exec(`UPDATE terminal_sessions SET finished_at = '2026-12-01T00:00:00Z' WHERE id = ?`, old)
			link(e, old)
			require.True(t, covered(e, sub))
			require.True(t, e.reached())
			assert.False(t, covered(e, sub))
			assert.Zero(t, e.armedRows())
		})
	}
}

// subOf inserts a live sub-session of the env's session, on target.
func (e *stallEnv) subOf(target int64) int64 {
	e.t.Helper()
	res, err := e.db.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, parent_session_id, target_id, agent_state, agent_state_at)
		VALUES (?, 'claude', 'Sub', '/tmp/acme', 'uuid-sub', ?, NULLIF(?, 0), 'waiting', ?)`, e.wb, e.session, target, db.AgentStateStamp(stallT0))
	e.must(err)
	id, err := res.LastInsertId()
	e.must(err)
	e.port.mu.Lock()
	defer e.port.mu.Unlock()
	e.port.live[id] = true
	return id
}

func TestStall_SubSessionThroughParentPinged(t *testing.T) {
	t.Run("pinged", func(t *testing.T) {
		e := newStallEnv(t)
		sub := e.subOf(0)
		require.Equal(t, 1, e.check(stallT0.Add(StallAfter)))
		st, err := e.db.WatchmanStall(sub)
		e.must(err)
		require.NotNil(t, st)
		assert.Equal(t, 1, st.Pings)
	})
	t.Run("the parent taken back right before the ping", func(t *testing.T) {
		e := newStallEnv(t)
		e.subOf(0)
		e.onHead = func() {
			_, err := e.db.DeleteWatchmanArming("session", e.session)
			e.must(err)
		}
		assert.Zero(t, e.check(stallT0.Add(StallAfter)))
	})
}

// A restart is a start: after the pings the sub-session is parked with a
// card, and nothing is stopped.
func TestStall_SubSessionThroughParentParksInsteadOfRestart(t *testing.T) {
	setup := func(t *testing.T) (*restartEnv, int64) {
		e := newRestartEnv(t)
		sub := e.subOf(db.SeedTestWorkbenchTarget(t, e.db, e.wb, sql.NullInt64{}, "outside"))
		e.state("working", stallT0)
		return e, sub
	}
	t.Run("parked", func(t *testing.T) {
		e, sub := setup(t)
		at := stallT0
		for range StallMaxPings + 1 {
			at = e.cycleFor(sub, at.Add(time.Second))
		}
		assert.Len(t, e.port.delivered(), StallMaxPings)
		assert.Empty(t, e.stopped())
		assert.Empty(t, e.placed())
		assert.Equal(t, 1, e.stallItemCount())
		assert.Equal(t, StallReason, e.parkedReason())
		assert.False(t, e.finished(sub))
	})
	// The restart was owed when its own target left the handed-over work: with
	// the run gone, no replacement is started.
	t.Run("a restart already owed", func(t *testing.T) {
		e, sub := setup(t)
		at := stallT0
		for range StallMaxPings {
			at = e.cycleFor(sub, at.Add(time.Second))
		}
		_, err := e.db.Exec(`UPDATE watchman_stalls SET last_delivery = ? WHERE session_id = ?`, stallRestarting, sub)
		e.must(err)
		e.setLive(sub, false)
		e.check(at.Add(time.Minute))
		assert.Empty(t, e.placed())
		assert.Zero(t, e.startRows())
		assert.Equal(t, 1, e.stallItemCount())
	})
}

func TestSubSession_TakesLinesAndKeepsAwake(t *testing.T) {
	line := func(e *stallEnv, session int64, text string) {
		e.must(e.db.WithTx(func(tx *sql.Tx) error { return e.db.AddWatchmanLineTx(tx, session, 0, text, stallT0) }))
		// A line about an item goes only into a session still handed over.
		_, err := e.db.Exec(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, outcome, created_at)
			VALUES (?, ?, 'permission', 'permission', ?, 'done', 'answered', '2026-11-21T09:00:00Z')`, e.wb, session, session)
		e.must(err)
		_, err = e.db.Exec(`UPDATE watchman_lines SET item_id = (SELECT MAX(id) FROM watchman_items) WHERE id = (SELECT MAX(id) FROM watchman_lines)`)
		e.must(err)
	}
	e := newStallEnv(t)
	sub := e.subOf(0)
	line(e, sub, "Watchman: do not run this")
	e.twin.DeliverLines(context.Background())
	assert.Equal(t, []string{"Watchman: do not run this"}, e.port.delivered())

	e = newStallEnv(t)
	sub = e.subOf(0)
	line(e, sub, "Watchman: do not run this")
	_, err := e.db.DeleteWatchmanArming("session", e.session)
	e.must(err)
	e.twin.DeliverLines(context.Background())
	assert.Empty(t, e.port.delivered(), "taken back with its parent")
}

// A helper works on its parent's target: its "Continue" waits, no try spent,
// while the parent's session is there, and starts one session after it. A
// target closed meanwhile ends the wait.
func TestSubSession_ContinueOfAHelperWaitsForItsParent(t *testing.T) {
	for name, c := range map[string]struct {
		restart, close bool
		starts         int
		left           string // the item's error in the end
	}{
		"the parent finished":                             {starts: 1},
		"the parent finished, Watchman restarted between": {restart: true, starts: 1},
		"the parent finished the target":                  {close: true, left: string(db.WatchmanOverTargetClosed)},
	} {
		t.Run(name, func(t *testing.T) {
			e := newTwinEnv(t)
			e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
				d := decision(HandoverContinue)
				d.Category = "finish"
				return d, nil
			}
			e.twin.d.LiveForTarget = func(ctx context.Context, target, except int64) ([]int64, error) {
				return TargetLive(ctx, e.db, e.port.Live, target, except)
			}
			e.armTargetRow(e.target)
			helper := e.addSession("claude", e.target, e.session)
			_, err := e.db.Exec(`UPDATE terminal_sessions SET target_inherited = 1 WHERE id = ?`, helper)
			e.must(err)
			_, item := e.handoverOf(helper, e.target)
			for range MaxAttempts + 1 {
				e.run()
			}
			assert.Zero(t, e.startCount(), "the parent works on the target")
			assert.Equal(t, pendingStart, e.item(item).Error, "still owed")
			n, err := e.db.CountWatchmanStarts(e.target, e.twin.d.Clock().Add(-startWindow))
			e.must(err)
			assert.Zero(t, n, "no claim")

			if c.restart {
				e.twin = NewTwin(e.twin.d)
			}
			if c.close {
				_, err := e.db.Exec(`UPDATE targets SET status = 'done' WHERE id = ?`, e.target)
				e.must(err)
			}
			_, err = e.db.Exec(`UPDATE terminal_sessions SET finished_at = ? WHERE id IN (?, ?)`, db.AgentStateStamp(time.Now()), e.session, helper)
			e.must(err)
			e.run()
			e.run()
			assert.Equal(t, c.starts, e.startCount())
			assert.Equal(t, c.left, e.item(item).Error)
		})
	}
}

// The session on a helper's target may be a sub-session too, which takes no
// place of parallel_sessions: the helper's "Continue" waits for it the same,
// and starts one session once its run is over, its row finished or not.
func TestSubSession_ContinueOfAHelperWaitsForASubSession(t *testing.T) {
	for name, c := range map[string]struct {
		mainOver  bool // the helper's parent is a main session, finished; the other is its second helper
		hostDown  bool // the session host does not answer about the other
		restart   bool // Watchman restarts between the refusal and the next pass
		launching bool // the other's row is there, its run not yet
		finish    bool // the other finishes; else its run alone ends
	}{
		"its parent is a sub-session":                 {finish: true},
		"its parent, a sub-session, exits unfinished": {},
		"another helper after the main session":       {mainOver: true, finish: true},
		"Watchman restarted between":                  {restart: true, finish: true},
		"the host does not answer":                    {hostDown: true, finish: true},
		"the other's launch is under way":             {launching: true, finish: true},
	} {
		t.Run(name, func(t *testing.T) {
			e := newTwinEnv(t)
			e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
				d := decision(HandoverContinue)
				d.Category = "finish"
				return d, nil
			}
			down := c.hostDown
			e.twin.d.LiveForTarget = func(ctx context.Context, target, except int64) ([]int64, error) {
				return TargetLive(ctx, e.db, e.port.Live, target, except)
			}
			_, err := db.SetWatchmanProjectSetting(e.db, e.wb, "parallel_sessions", "5", time.Now())
			e.must(err)
			e.armTargetRow(e.target)
			leaf := e.newTarget(e.target)
			other := e.addSession("claude", leaf, e.session)
			parent := other
			if c.mainOver {
				parent = e.session
				_, err := e.db.Exec(`UPDATE terminal_sessions SET target_id = ?, finished_at = ? WHERE id = ?`, leaf, db.AgentStateStamp(time.Now()), e.session)
				e.must(err)
			}
			helper := e.addSession("claude", leaf, parent)
			_, err = e.db.Exec(`UPDATE terminal_sessions SET target_inherited = 1 WHERE id = ?`, helper)
			e.must(err)
			// Old rows: only their runs hold a place.
			old := time.Now().Add(-time.Hour).UTC().Format("2006-01-02T15:04:05Z")
			_, err = e.db.Exec(`UPDATE terminal_sessions SET created_at = ?`, old)
			e.must(err)
			if c.launching {
				_, err = e.db.Exec(`UPDATE terminal_sessions SET created_at = ? WHERE id = ?`, time.Now().UTC().Add(-time.Second).Format("2006-01-02T15:04:05Z"), other)
				e.must(err)
				e.port.live[other] = false
			}
			e.twin.d.Live = func(ctx context.Context, id int64) (askanswer.LiveRun, bool, error) {
				if down && id == other {
					return askanswer.LiveRun{}, false, errors.New("the host is closed")
				}
				return e.port.Live(ctx, id)
			}
			_, item := e.handoverOf(helper, leaf)
			for range MaxAttempts + 1 {
				e.run()
			}
			assert.Zero(t, e.startCount(), "another session works on the target")
			assert.Equal(t, pendingStart, e.item(item).Error, "still owed")
			n, err := e.db.CountWatchmanStarts(leaf, e.twin.d.Clock().Add(-startWindow))
			e.must(err)
			assert.Zero(t, n, "no claim")

			if c.restart {
				e.twin = NewTwin(e.twin.d)
			}
			down = false
			e.port.live[other] = false
			if c.finish {
				_, err = e.db.Exec(`UPDATE terminal_sessions SET finished_at = ? WHERE id = ?`, db.AgentStateStamp(time.Now()), other)
				e.must(err)
			}
			e.run()
			e.run()
			assert.Equal(t, 1, e.startCount())
			assert.Empty(t, e.item(item).Error)
		})
	}
}

// An owed "Continue" outlives the row of the session that asked for it, and a
// row that is gone, or a parent that is, does not say the session was no
// helper: the start waits for whoever works on the target.
func TestSubSession_ContinueOfADeletedHelperWaits(t *testing.T) {
	for name, parentGone := range map[string]bool{"the helper's row is deleted": false, "its parent's row is deleted": true} {
		t.Run(name, func(t *testing.T) {
			e := newTwinEnv(t)
			e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
				d := decision(HandoverContinue)
				d.Category = "finish"
				return d, nil
			}
			e.twin.d.Live = e.port.Live
			e.twin.d.LiveForTarget = func(ctx context.Context, target, except int64) ([]int64, error) {
				return TargetLive(ctx, e.db, e.port.Live, target, except)
			}
			_, err := db.SetWatchmanProjectSetting(e.db, e.wb, "parallel_sessions", "5", time.Now())
			e.must(err)
			e.armTargetRow(e.target)
			helper := e.addSession("claude", e.target, e.session)
			works, deleted := e.session, helper
			if parentGone {
				works, deleted = e.addSession("claude", e.target, e.session), e.session
			}
			_, err = e.db.Exec(`UPDATE terminal_sessions SET target_inherited = 1 WHERE parent_session_id IS NOT NULL`)
			e.must(err)
			_, item := e.handoverOf(helper, e.target)
			e.run()
			require.Zero(t, e.startCount())
			require.Equal(t, pendingStart, e.item(item).Error)

			_, err = e.db.Exec(`UPDATE terminal_sessions SET finished_at = ? WHERE id = ?`, db.AgentStateStamp(time.Now()), helper)
			e.must(err)
			_, err = e.db.Exec(`DELETE FROM terminal_sessions WHERE id = ?`, deleted)
			e.must(err)
			for range MaxAttempts + 1 {
				e.run()
			}
			assert.Zero(t, e.startCount(), "another session works on the target")
			assert.Equal(t, pendingStart, e.item(item).Error, "still owed")

			e.port.live[works] = false
			_, err = e.db.Exec(`UPDATE terminal_sessions SET finished_at = ? WHERE id = ?`, db.AgentStateStamp(time.Now()), works)
			e.must(err)
			e.run()
			e.run()
			assert.Equal(t, 1, e.startCount())
			assert.Empty(t, e.item(item).Error)
		})
	}
}

// The target of a helper's owed start is closed after the last look at it and
// before the claim: no session, no try, no claim left behind.
func TestSubSession_TargetClosedBeforeAHelpersClaim(t *testing.T) {
	e := newTwinEnv(t)
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		d := decision(HandoverContinue)
		d.Category = "finish"
		return d, nil
	}
	e.armTargetRow(e.target)
	helper := e.addSession("claude", e.target, e.session)
	_, err := e.db.Exec(`UPDATE terminal_sessions SET target_inherited = 1 WHERE id = ?`, helper)
	e.must(err)
	_, item := e.handoverOf(helper, e.target)
	_, err = e.db.Exec(`UPDATE terminal_sessions SET finished_at = ? WHERE id = ?`, db.AgentStateStamp(time.Now()), e.session)
	e.must(err)
	prev := beforeStartClaim
	beforeStartClaim = func() {
		_, err := e.db.Exec(`UPDATE targets SET status = 'done' WHERE id = ?`, e.target)
		assert.NoError(t, err)
	}
	t.Cleanup(func() { beforeStartClaim = prev })
	e.run()
	assert.Zero(t, e.startCount())
	it := e.item(item)
	assert.Equal(t, string(db.WatchmanOverTargetClosed), it.Error)
	assert.Zero(t, it.Attempts, "no try spent")
	n, err := e.db.CountWatchmanStarts(e.target, e.twin.d.Clock().Add(-startWindow))
	e.must(err)
	assert.Zero(t, n, "no claim")
}
