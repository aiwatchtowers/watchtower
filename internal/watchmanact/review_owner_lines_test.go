package watchmanact

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/ownerlines"
	"watchtower/internal/sessionfeed"
	"watchtower/internal/watchman"
)

// sessionLines is the transcripts of several sessions: one conversation each,
// "conv-<id>", and those a test adds or loses.
type sessionLines struct {
	mu      sync.Mutex
	entries map[string][]sessionfeed.Entry // by conversation
	convs   map[int64][]string
	gone    map[string]bool
	reads   map[string]int
	// before runs at the start of each read of a conversation, the n-th from 1;
	// its error fails it.
	before func(conv string, n int) error
}

func (l *sessionLines) Conversations(_ context.Context, id int64) ([]sessionfeed.Conversation, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []sessionfeed.Conversation
	for _, conv := range l.convs[id] {
		c := sessionfeed.Conversation{AgentSessionID: conv, Path: "/tmp/acme/" + conv + ".jsonl"}
		if l.gone[conv] {
			c.Path = ""
		}
		out = append(out, c)
	}
	return out, nil
}

func (l *sessionLines) Read(_ context.Context, c sessionfeed.Conversation, _ *sessionfeed.Cursor) (*sessionfeed.Result, error) {
	l.mu.Lock()
	l.reads[c.AgentSessionID]++
	n, before := l.reads[c.AgentSessionID], l.before
	l.mu.Unlock()
	if before != nil {
		if err := before(c.AgentSessionID, n); err != nil {
			return nil, err
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return &sessionfeed.Result{Offset: 1, Entries: append([]sessionfeed.Entry(nil), l.entries[c.AgentSessionID]...)}, nil
}

// setEnv is a review of task/export, whose target has two sessions: the item's
// own and docs.
type setEnv struct {
	*reviewEnv
	l     *sessionLines
	docs  int64
	convs map[int64]string // the current conversation
}

func newSetEnv(t *testing.T, test func(t *testing.T, e *setEnv)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		e := &setEnv{reviewEnv: newReviewEnv(t), convs: map[int64]string{},
			l: &sessionLines{entries: map[string][]sessionfeed.Entry{}, convs: map[int64][]string{}, gone: map[string]bool{}, reads: map[string]int{}}}
		_, err := e.db.Exec(`UPDATE targets SET branch = 'task/export' WHERE id = ?`, e.target)
		e.must(err)
		_, err = e.db.Exec(`UPDATE terminal_sessions SET agent_session_id = NULL, title = 'The export' WHERE id = ?`, e.session)
		e.must(err)
		res, err := e.db.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, target_id) VALUES (?, 'claude', 'The docs', '/tmp/acme', ?)`, e.wb, e.target)
		e.must(err)
		e.docs, err = res.LastInsertId()
		e.must(err)
		e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: e.docs, ArmedAt: time.Now(), ArmedBy: "cli"}))
		e.twin.d.OwnerLines = ownerlines.New(e.db, e.l, nil, time.Now)
		time.Sleep(time.Second) // after the hand-over
		e.converse(e.session, "export-1")
		e.converse(e.docs, "docs-1")
		test(t, e)
	})
}

// converse makes conv the session's current conversation.
func (e *setEnv) converse(session int64, conv string) {
	e.t.Helper()
	e.l.mu.Lock()
	e.l.convs[session] = append(e.l.convs[session], conv)
	e.l.mu.Unlock()
	e.convs[session] = conv
	_, err := e.db.Exec(`UPDATE terminal_sessions SET agent_session_id = ? WHERE id = ?`, conv, session)
	e.must(err)
	e.turned(session)
}

// turned is the end of a turn of the session, a second on.
func (e *setEnv) turned(session int64) {
	e.t.Helper()
	time.Sleep(time.Second)
	_, err := e.db.Exec(`UPDATE terminal_sessions SET agent_state = 'waiting', agent_state_at = ? WHERE id = ?`, db.AgentStateStamp(time.Now()), session)
	e.must(err)
	time.Sleep(time.Second)
}

func (e *setEnv) writes(session int64, text string) {
	e.t.Helper()
	conv := e.convs[session]
	e.l.mu.Lock()
	e.l.entries[conv] = append(e.l.entries[conv], sessionfeed.Entry{ID: fmt.Sprint(conv, len(e.l.entries[conv])), Kind: sessionfeed.KindOwner, At: time.Now(), Text: text})
	e.l.mu.Unlock()
	e.turned(session)
}

// ownerApproves is the owner's own approval of the branch now.
func (e *setEnv) ownerApproves() {
	e.t.Helper()
	time.Sleep(time.Second)
	e.must(e.db.WithTx(func(tx *sql.Tx) error {
		return db.SaveOwnerReadsTx(tx, 1000, e.wb, "/tmp/acme", "task/export", map[int64]time.Time{e.session: time.Now().Truncate(time.Second)})
	}))
	time.Sleep(time.Second)
}

func (e *setEnv) review() int64 {
	e.t.Helper()
	// An item of an earlier review keeps its key.
	_, err := e.db.Exec(`UPDATE watchman_items SET ref_id = ref_id + 100000 WHERE kind = 'review_code'`)
	e.must(err)
	id := e.queueReview()
	require.NotZero(e.t, e.run()) // with the merge an Approve queued before
	return id
}

func (e *setEnv) wantApproved(itemID int64) {
	e.t.Helper()
	it := e.item(itemID)
	require.Equal(e.t, OutcomeApproved, it.Outcome, "%s %s %s", it.State, it.ParkReason, it.Error)
}

// wantLeft checks a review left to the owner: nothing approved, nothing to
// merge.
func (e *setEnv) wantLeft(itemID int64, reason string) {
	e.t.Helper()
	it := e.item(itemID)
	wantOutcome(e.t, it, OutcomeParked)
	assert.Equal(e.t, reason, it.ParkReason)
	for _, r := range e.rounds() {
		assert.NotEqual(e.t, db.ReviewOutcomeApproved, r.Outcome)
	}
	assert.Zero(e.t, e.mergeItems())
}

// The exact words the owner reads.
func TestReviewOwnerLines_Words(t *testing.T) {
	assert.Equal(t, "you wrote more in these sessions than Watchman can read before a merge", reasonOwnerWroteMuch)
	assert.Equal(t, 40_000, reviewLinesLimit)
	assert.Equal(t, "“The docs” is not handed to Watchman; check that you did not ask to wait there", notHandedOver([]string{"The docs"}))
	assert.Equal(t, "“The docs” and “The tests” are not handed to Watchman; check that you did not ask to wait there", notHandedOver([]string{"The docs", "The tests"}))
	assert.Equal(t, "the conversation of “The docs” is gone; check that you did not ask to wait", goneConversations([]string{"The docs"}))
	assert.Equal(t, "the conversations of “a”, “b” and “c” are gone; check that you did not ask to wait", goneConversations([]string{"a", "b", "c"}))
	assert.Equal(t, "“1”, “2”, “3”, “4”, “5” and 2 more", quotedTitles([]string{"1", "2", "3", "4", "5", "6", "7"}))
	assert.NotContains(t, notHandedOver([]string{"deploy password=hunter2hunter2"}), "hunter2")
}

func TestMergeReview_ReadsEverySession(t *testing.T) {
	newSetEnv(t, func(t *testing.T, e *setEnv) {
		e.writes(e.session, "start with the parser")
		at := time.Now()
		e.writes(e.docs, "and mention the export")
		id := e.review()
		e.wantApproved(id)
		got := e.decided[0].OwnerLines
		require.Len(t, got, 2)
		assert.Equal(t, "The export", got[0].Session)
		assert.Equal(t, watchman.OwnerLine{At: at.UTC(), Session: "The docs", Text: "and mention the export"}, got[1])
		assert.Equal(t, 1, e.mergeItems())

		e.place.Round.TreeSHA, e.place.Round.HeadSHA = "t2", "h2"
		e.writes(e.docs, "thanks")
		e.wantApproved(e.review())
		assert.Equal(t, []string{"thanks"}, e.ownerTexts(1), "the first approval read the others")
	})
}

// The reviewed session is a helper on its parent's branch: what he wrote in the
// parent and in another helper goes to the review too.
func TestMergeReview_ReadsTheParentOfAHelper(t *testing.T) {
	t.Run("the parent", func(t *testing.T) { reviewOfAHelper(t, false) })
	t.Run("restarted", func(t *testing.T) { reviewOfAHelper(t, true) })
}

func reviewOfAHelper(t *testing.T, restarted bool) {
	t.Helper()
	newSetEnv(t, func(t *testing.T, e *setEnv) {
		e.exec(`UPDATE targets SET branch = '' WHERE id = ?`, e.target)
		lead := e.addSession("claude", e.target, 0)
		e.exec(`UPDATE terminal_sessions SET parent_session_id = ? WHERE id IN (?, ?)`, lead, e.session, e.docs)
		e.exec(`INSERT INTO terminal_session_worktrees (session_id, root, branch, first_at) VALUES (?, '/tmp/acme', 'task/export', '2026-12-31T09:00:00.000Z')`, lead)
		e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: lead, ArmedAt: time.Now(), ArmedBy: "cli"}))
		time.Sleep(time.Second)
		e.converse(lead, "lead-1")
		e.writes(lead, "do not merge yet")
		e.writes(e.docs, "mention the export")
		e.exec(`UPDATE terminal_sessions SET finished_at = ? WHERE id = ?`, time.Now().UTC().Format(time.RFC3339), lead)
		if restarted {
			e.restart(lead)
		}
		e.review()
		assert.Equal(t, []string{"do not merge yet", sessionfeed.DoubtMark + "mention the export"}, e.ownerTexts(0))
	})
}

func TestMergeReview_AWordToWaitLeavesItToTheOwner(t *testing.T) {
	newSetEnv(t, func(t *testing.T, e *setEnv) {
		e.writes(e.docs, "do not merge yet")
		e.decideFn = func(_ context.Context, it watchman.Item) (watchman.Decision, error) {
			d := reviewDecision(ReviewApprove)
			if len(it.OwnerLines) == 1 && it.OwnerLines[0].Text == "do not merge yet" {
				d.Handoff, d.Rationale = watchman.HandoffOwnerOnly, `He wrote "do not merge yet" in “The docs”.`
			}
			return d, nil
		}
		e.wantLeft(e.review(), reasonReviewHandedBack+`: He wrote "do not merge yet" in “The docs”.`)
	})
}

func TestMergeReview_TheWholeOfWhatHeWrote(t *testing.T) {
	t.Run("a long paste and eleven lines", func(t *testing.T) {
		newSetEnv(t, func(t *testing.T, e *setEnv) {
			paste := strings.Repeat("a log line ", 9000/11) + "do not merge yet"
			e.writes(e.docs, paste)
			for n := range 10 {
				e.writes(e.session, fmt.Sprint("line ", n))
			}
			e.review()
			got := e.ownerTexts(0)
			require.Len(t, got, 11)
			assert.Equal(t, paste, got[0])
		})
	})
	for _, more := range []int{0, 1} {
		t.Run(fmt.Sprint("40,000 and ", more), func(t *testing.T) {
			newSetEnv(t, func(t *testing.T, e *setEnv) {
				e.writes(e.session, strings.Repeat("й", 20_000))
				e.writes(e.docs, strings.Repeat("й", 20_000+more))
				id := e.review()
				if more == 0 {
					e.wantApproved(id)
					return
				}
				e.wantLeft(id, reasonOwnerWroteMuch)
				assert.Zero(t, e.decideCalls())
			})
		})
	}
}

func TestMergeReview_AGoneConversation(t *testing.T) {
	newSetEnv(t, func(t *testing.T, e *setEnv) {
		e.converse(e.docs, "docs-2")
		e.l.gone["docs-1"] = true
		e.writes(e.docs, "go on")
		id := e.review()
		e.wantLeft(id, "the conversation of “The docs” is gone; check that you did not ask to wait")
		assert.Equal(t, 1, e.item(id).Attempts, "at once")
		assert.Equal(t, db.ReviewLeftOn("task/export"), e.item(id).Error, "the branch, for the owner's approval of it")
		assert.Zero(t, e.decideCalls())

		e.ownerApproves()
		e.wantApproved(e.review())
		e.place.Round.TreeSHA, e.place.Round.HeadSHA = "t2", "h2"
		e.writes(e.docs, "thanks")
		e.wantApproved(e.review())
	})
}

// What ends the wait of the other decisions does not end the review's: only the
// owner's approval of the branch does.
func TestMergeReview_OnlyAnApprovalSettlesAGoneConversation(t *testing.T) {
	const gone = "the conversation of “The export” is gone; check that you did not ask to wait"
	lost := func(e *setEnv) {
		e.converse(e.session, "export-2")
		e.l.gone["export-1"] = true
		e.turned(e.session)
	}
	// ordinary asks a question of the item's session.
	ordinary := func(e *setEnv) int64 {
		e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) { return decision("SQLite"), nil }
		_, itemID := e.question("Which store?")
		e.run()
		e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
			return reviewDecision(ReviewApprove), nil
		}
		return itemID
	}
	t.Run("his line about something else", func(t *testing.T) {
		newSetEnv(t, func(t *testing.T, e *setEnv) {
			lost(e)
			item := ordinary(e)
			require.Equal(t, gone, e.item(item).ParkReason)
			time.Sleep(time.Second)
			e.writes(e.session, "use a smaller font")
			item = ordinary(e)
			wantOutcome(t, e.item(item), OutcomeAnswered)
			e.wantLeft(e.review(), gone)
		})
	})
	t.Run("his answer to the ask left for the loss", func(t *testing.T) {
		newSetEnv(t, func(t *testing.T, e *setEnv) {
			lost(e)
			ask := e.fileDesignReview()
			e.run()
			require.Equal(t, gone, e.item(ask).ParkReason)
			time.Sleep(time.Second)
			_, err := e.db.Exec(`UPDATE owner_asks SET status = 'answered', answer = '{"verdict":"approved"}' WHERE kind = 'review'`)
			e.must(err)
			item := ordinary(e)
			wantOutcome(t, e.item(item), OutcomeAnswered)
			e.wantLeft(e.review(), gone)
		})
	})
	t.Run("Watchman's own approval", func(t *testing.T) {
		newSetEnv(t, func(t *testing.T, e *setEnv) {
			e.wantApproved(e.review())
			merges := e.mergeItems()
			// A loss found after it, and another approval of Watchman's since.
			lost(e)
			e.place.Round.TreeSHA, e.place.Round.HeadSHA = "t2", "h2"
			_, err := e.db.Exec(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, question, state, outcome, round_id, created_at)
				VALUES (?, ?, 'review_code', 'session', 9999, '', 'done', 'approved', 9999, ?)`, e.wb, e.session, time.Now().UTC().Format(time.RFC3339))
			e.must(err)
			time.Sleep(time.Minute)
			e.must(e.db.WithTx(func(tx *sql.Tx) error {
				return db.SaveOwnerReadsTx(tx, 9999, e.wb, "/tmp/acme", "task/export", map[int64]time.Time{e.session: time.Now()})
			}))
			e.turned(e.session)
			id := e.review()
			it := e.item(id)
			assert.Equal(t, OutcomeParked, it.Outcome)
			assert.Equal(t, gone, it.ParkReason)
			assert.Equal(t, merges, e.mergeItems())
		})
	})
}

func TestMergeReview_ASessionNotHandedOver(t *testing.T) {
	newSetEnv(t, func(t *testing.T, e *setEnv) {
		res, err := e.db.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, target_id) VALUES (?, 'agy', 'The tests', '/tmp/acme', ?)`, e.wb, e.target)
		e.must(err)
		tests, _ := res.LastInsertId()
		_, err = e.db.Exec(`DELETE FROM watchman_arming WHERE scope = 'session' AND ref_id = ?`, e.docs)
		e.must(err)
		e.converse(tests, "tests-1")
		e.writes(e.docs, "do not merge yet")
		id := e.review()
		e.wantLeft(id, "“The docs” and “The tests” are not handed to Watchman; check that you did not ask to wait there")
		assert.Equal(t, 1, e.item(id).Attempts)
		assert.Zero(t, e.decideCalls())
		assert.Zero(t, e.l.reads["docs-1"], "its transcript is not read")

		e.ownerApproves()
		e.wantApproved(e.review())
	})
}

func TestMergeReview_AFailedReadOfAnySession(t *testing.T) {
	newSetEnv(t, func(t *testing.T, e *setEnv) {
		e.writes(e.docs, "do not merge yet")
		e.l.before = func(conv string, _ int) error {
			if conv == "docs-1" {
				return errors.New("disk")
			}
			return nil
		}
		id := e.review()
		for n, wait := range []time.Duration{30 * time.Second, 5 * time.Minute} {
			e.wantQueued(id, n+1, reasonOwnerUnread, time.Now().Add(wait))
			time.Sleep(wait)
			require.Equal(t, 1, e.run())
		}
		e.wantLeft(id, reasonOwnerUnread)
		assert.Zero(t, e.decideCalls())
	})
}

// A line that comes while Watchman decides drops the approval, in whatever
// session of the work it is; so does a read that fails by then.
func TestMergeReview_ALineBeforeTheApproval(t *testing.T) {
	for _, own := range []bool{true, false} {
		t.Run(fmt.Sprint("the item's own session ", own), func(t *testing.T) {
			newSetEnv(t, func(t *testing.T, e *setEnv) {
				session := e.docs
				if own {
					session = e.session
				}
				var wrote time.Time
				e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
					if wrote.IsZero() {
						wrote = time.Now()
						e.writes(session, "do not merge yet")
					}
					return reviewDecision(ReviewApprove), nil
				}
				id := e.review()
				e.wantQueued(id, 0, "", wrote.Add(time.Minute))
				assert.Zero(t, e.mergeItems())
				for _, r := range e.rounds() {
					assert.Equal(t, "open", r.Status)
				}
				time.Sleep(time.Minute)
				require.Equal(t, 1, e.run())
				assert.Equal(t, []string{"do not merge yet"}, e.ownerTexts(1))
			})
		})
	}
	t.Run("unread by then", func(t *testing.T) {
		newSetEnv(t, func(t *testing.T, e *setEnv) {
			e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
				e.turned(e.docs)
				e.l.before = func(string, int) error { return errors.New("disk") }
				return reviewDecision(ReviewApprove), nil
			}
			id := e.review()
			e.wantQueued(id, 1, reasonOwnerUnread, time.Now().Add(30*time.Second))
			assert.Zero(t, e.mergeItems())
		})
	})
}

// A line that comes while Watchman decides to ask for changes keeps them from
// the agent, and so does a read that fails by then.
func TestMergeReview_ALineBeforeTheChanges(t *testing.T) {
	quiet := func(e *setEnv) {
		e.t.Helper()
		assert.Empty(e.t, e.lines())
		for _, r := range e.rounds() {
			assert.Equal(e.t, "open", r.Status)
		}
	}
	t.Run("a line", func(t *testing.T) {
		newSetEnv(t, func(t *testing.T, e *setEnv) {
			var wrote time.Time
			e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
				if wrote.IsZero() {
					wrote = time.Now()
					e.writes(e.docs, "wait")
				}
				return reviewDecision(ReviewChanges), nil
			}
			id := e.review()
			e.wantQueued(id, 0, "", wrote.Add(time.Minute))
			quiet(e)
			time.Sleep(time.Minute)
			require.Equal(t, 1, e.run())
			assert.Equal(t, []string{"wait"}, e.ownerTexts(1))
			wantOutcome(t, e.item(id), OutcomeChanges)
		})
	})
	t.Run("unread by then", func(t *testing.T) {
		newSetEnv(t, func(t *testing.T, e *setEnv) {
			e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
				e.turned(e.docs)
				e.l.before = func(string, int) error { return errors.New("disk") }
				return reviewDecision(ReviewChanges), nil
			}
			id := e.review()
			e.wantQueued(id, 1, reasonOwnerUnread, time.Now().Add(30*time.Second))
			quiet(e)
		})
	})
}

// A queued line that the agent takes during the decision loses its doubt mark
// and is no new line.
func TestMergeReview_AQueuedLineTakenMeanwhile(t *testing.T) {
	for _, choice := range []string{ReviewApprove, ReviewChanges} {
		t.Run(choice, func(t *testing.T) {
			newSetEnv(t, func(t *testing.T, e *setEnv) {
				conv, at := e.convs[e.docs], time.Now()
				now := func(id, text string) {
					e.l.mu.Lock()
					e.l.entries[conv] = []sessionfeed.Entry{{ID: id, Kind: sessionfeed.KindOwner, At: at, Text: text}}
					e.l.mu.Unlock()
					e.turned(e.docs)
				}
				now("Q12", sessionfeed.DoubtMark+"mention the export")
				e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
					now("u1", "mention the export")
					return reviewDecision(choice), nil
				}
				id := e.review()
				want := OutcomeApproved
				if choice == ReviewChanges {
					want = OutcomeChanges
				}
				assert.Equal(t, []string{sessionfeed.DoubtMark + "mention the export"}, e.ownerTexts(0))
				wantOutcome(t, e.item(id), want)
			})
		})
	}
}

// A helper's approval, which queues no merge, notes what it read too.
func TestMergeReview_AHelpersApprovalIsNoted(t *testing.T) {
	newSetEnv(t, func(t *testing.T, e *setEnv) {
		e.helperOfNewParent()
		e.writes(e.session, "looks good")
		id := e.review()
		e.wantApproved(id)
		assert.Zero(t, e.mergeItems())
		read, _, err := e.db.OwnerApprovals(context.Background(), e.wb, "/tmp/acme", "task/export")
		e.must(err)
		assert.Contains(t, read, e.session)
	})
}

// addTarget adds a target under parent (0 = none).
func (e *setEnv) addTarget(parent int64, branch string) int64 {
	e.t.Helper()
	res, err := e.db.Exec(`INSERT INTO targets (text, level, custom_label, period_start, period_end, source_type, project_id, parent_id, branch)
		VALUES ('The export', 'custom', 'project', '2026-11-18', '2026-11-18', 'chat', ?, NULLIF(?, 0), ?)`, e.wb, parent, branch)
	e.must(err)
	id, err := res.LastInsertId()
	e.must(err)
	return id
}

func (e *setEnv) exec(q string, args ...any) {
	e.t.Helper()
	_, err := e.db.Exec(q, args...)
	e.must(err)
}

// The set goes by the branch: wherever the reviewed session stands, a word to
// wait in a leaf under any target that carries the branch counts.
func TestMergeReview_AWordToWaitUnderTheBranchsTarget(t *testing.T) {
	// The docs are in a leaf of an umbrella with the branch.
	for _, tc := range []struct {
		name   string
		branch string // the reviewed one
		place  func(e *setEnv, umbrella int64)
		git    string // what git says is the default branch; "" = nothing
		counts bool
	}{
		{"its leaf carries the branch too", "task/export", func(e *setEnv, umbrella int64) {
			e.exec(`UPDATE targets SET parent_id = ? WHERE id = ?`, umbrella, e.target)
		}, "main", true},
		{"no target", "task/export", func(e *setEnv, _ int64) {
			e.exec(`UPDATE targets SET branch = '' WHERE id = ?`, e.target)
			e.exec(`UPDATE terminal_sessions SET target_id = NULL WHERE id = ?`, e.session)
		}, "main", true},
		{"a target outside", "task/export", func(e *setEnv, _ int64) {
			e.exec(`UPDATE targets SET branch = '' WHERE id = ?`, e.target)
		}, "main", true},
		{"a target outside with the branch", "task/export", func(*setEnv, int64) {}, "main", true},
		{"two umbrellas, one done", "task/export", func(e *setEnv, umbrella int64) {
			e.exec(`UPDATE targets SET branch = '' WHERE id = ?`, e.target)
			e.addTarget(0, "task/export")
			e.exec(`UPDATE targets SET status = 'done' WHERE id = ?`, umbrella)
		}, "main", true},
		{"another branch", "task/export", func(e *setEnv, umbrella int64) {
			e.exec(`UPDATE targets SET branch = 'feature/other' WHERE id = ?`, umbrella)
		}, "main", false},
		{"the default branch", "trunk", func(e *setEnv, umbrella int64) {
			e.exec(`UPDATE targets SET branch = 'trunk' WHERE id = ?`, umbrella)
		}, "trunk", false},
		{"main, with the default branch not known", "main", func(e *setEnv, umbrella int64) {
			e.exec(`UPDATE targets SET branch = 'main' WHERE id = ?`, umbrella)
		}, "", false},
		{"main, which is not the default branch", "main", func(e *setEnv, umbrella int64) {
			e.exec(`UPDATE targets SET branch = 'main' WHERE id = ?`, umbrella)
		}, "develop", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			newSetEnv(t, func(t *testing.T, e *setEnv) {
				umbrella := e.addTarget(0, "task/export")
				e.exec(`UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, e.addTarget(umbrella, ""), e.docs)
				e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: e.session, ArmedAt: time.Now(), ArmedBy: "cli"}))
				tc.place(e, umbrella)
				e.place.Branch = tc.branch
				e.twin.d.PRBase = func(context.Context, string, string) (string, string, error) { return "", "main", nil }
				run := e.twin.d.Run
				e.twin.d.Run = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
					if strings.HasSuffix(strings.Join(args, " "), "refs/remotes/origin/HEAD") && tc.git != "" {
						return []byte("origin/" + tc.git + "\n"), nil
					}
					return run(ctx, dir, name, args...)
				}
				e.writes(e.docs, "do not merge yet")
				e.decideFn = func(_ context.Context, it watchman.Item) (watchman.Decision, error) {
					d := reviewDecision(ReviewApprove)
					if len(it.OwnerLines) > 0 {
						d.Handoff, d.Rationale = watchman.HandoffOwnerOnly, "He said to wait."
					}
					return d, nil
				}
				id := e.review()
				if tc.counts {
					e.wantLeft(id, reasonReviewHandedBack+": He said to wait.")
				} else {
					e.wantApproved(id)
				}
			})
		})
	}
}

// A session that never tells the time of a turn is named in the review of each
// round, once: nothing is reviewed again by itself.
func TestMergeReview_NoTimeOfATurnIsNamedOncePerRound(t *testing.T) {
	newSetEnv(t, func(t *testing.T, e *setEnv) {
		_, err := e.db.Exec(`DELETE FROM watchman_arming WHERE scope = 'session' AND ref_id = ?`, e.docs)
		e.must(err)
		_, err = e.db.Exec(`UPDATE terminal_sessions SET launch_gen = 2, agent_state = NULL, agent_state_at = NULL WHERE id = ?`, e.docs)
		e.must(err)
		const reason = "“The docs” is not handed to Watchman; check that you did not ask to wait there"
		items := func() (n int) {
			e.must(e.db.QueryRow(`SELECT COUNT(*) FROM watchman_items`).Scan(&n))
			return n
		}
		for round := 1; round <= 2; round++ {
			e.wantLeft(e.review(), reason)
			e.ownerApproves()
			for range 3 {
				time.Sleep(time.Hour)
				require.Zero(t, e.run())
			}
			assert.Equal(t, round, items())
		}
		assert.Zero(t, e.decideCalls())
	})
}
