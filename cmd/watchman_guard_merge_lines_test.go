package cmd

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentfiles"
	"watchtower/internal/db"
	"watchtower/internal/sessionfeed"
	"watchtower/internal/watchman"
	"watchtower/internal/watchmanact"
)

const (
	mergeWrote  = "Watchman: the merge of pull request #48 waits for the owner: the owner wrote in this session after the last review. Continue with other work."
	mergeUnread = "Watchman: could not read what the owner wrote in this session; try again in a minute."
)

// passedMerge is a session with Watchman's pass for the merge of guardHead; wrote
// answers the read of the owner's lines, and reads counts those.
func passedMerge(t *testing.T, wrote func(ctx context.Context) (bool, error)) (r *guardRepo, item int64, reads *int) {
	t.Helper()
	r, reads = newGitHubGuardRepo(t), new(int)
	r.deps.ownerWrote = func(ctx context.Context, session int64, pr db.GuardPR) (bool, error) {
		*reads++
		assert.Equal(t, r.id, session)
		assert.Equal(t, []any{"acme/x", 48, guardHead, int64(1)}, []any{pr.Repo, pr.Number, pr.Head, pr.Folder})
		return wrote(ctx)
	}
	r.ask("gh pr merge 48")
	item = r.lastItem().ID
	r.allowMerge(item, guardHead)
	assert.Zero(t, *reads, "nothing is read without a pass")
	return r, item, reads
}

func (r *guardRepo) itemByID(id int64) db.WatchmanItem {
	r.t.Helper()
	it, err := r.d.WatchmanItemByID(context.Background(), id)
	require.NoError(r.t, err)
	return it
}

// allowOnce is the owner's Allow once on the stop of the merge of guardHead.
func (r *guardRepo) allowOnce(id int64) {
	r.t.Helper()
	require.NoError(r.t, r.d.WithTx(func(tx *sql.Tx) error {
		settled, err := r.d.AllowGuardStopTx(tx, id, watchmanact.MergePassKey(pinnedMerge48+guardHead), r.deps.now())
		assert.False(r.t, settled)
		return err
	}))
}

func TestGuardMerge_PassIsTakenWhenHeWroteNothing(t *testing.T) {
	r, item, reads := passedMerge(t, func(ctx context.Context) (bool, error) {
		end, ok := ctx.Deadline()
		assert.True(t, ok)
		assert.LessOrEqual(t, time.Until(end), time.Second)
		return false, nil
	})
	assert.Empty(t, r.ask(pinnedMerge48+guardHead))
	assert.Equal(t, 1, *reads)
	assert.NotNil(t, r.itemByID(item).PassUsedAt)
}

// A line after the pass makes the merge the owner's stop; his yes to it is taken
// without another read, also after one more line.
func TestGuardMerge_LineAfterThePass(t *testing.T) {
	r, item, reads := passedMerge(t, func(context.Context) (bool, error) { return true, nil })
	woken := 0
	r.deps.wakeMerge = func() { woken++ }
	run := pinnedMerge48 + guardHead
	assert.Equal(t, mergeWrote, r.ask(run))
	it := r.itemByID(item)
	assert.Equal(t, []string{"parked", "", "the owner wrote in this session after the last review", run}, []string{it.Outcome, it.PassBy, it.Rationale, it.GuardText})
	assert.Equal(t, 1, woken)

	r.allowOnce(item)
	assert.Empty(t, r.ask(run))
	assert.Equal(t, 1, *reads, "his own pass is taken without the read")
	assert.NotEmpty(t, r.ask(run), "once")
}

func TestGuardMerge_LinesOfALostSession(t *testing.T) {
	r, item, _ := passedMerge(t, func(context.Context) (bool, error) {
		return false, &watchmanact.OwnerApprovalNeeded{Reason: "the conversation of “The docs” is gone; check that you did not ask to wait"}
	})
	assert.Equal(t, "Watchman: the merge of pull request #48 waits for the owner: the conversation of “The docs” is gone; check that you did not ask to wait. Continue with other work.",
		r.ask(pinnedMerge48+guardHead))
	assert.Equal(t, "parked", r.itemByID(item).Outcome)
}

// A read that fails or does not end gives nothing, and the pass still works.
func TestGuardMerge_LinesUnreadAtThePass(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	for name, fail := range map[string]func() (bool, error){
		"it fails":     func() (bool, error) { return false, errors.New("disk") },
		"it panics":    func() (bool, error) { panic("disk") },
		"it does hang": func() (bool, error) { <-release; return false, nil },
	} {
		t.Run(name, func(t *testing.T) {
			var bad atomic.Bool // a hanging read outlives its run
			bad.Store(true)
			r, item, _ := passedMerge(t, func(context.Context) (bool, error) {
				if bad.Load() {
					return fail()
				}
				return false, nil
			})
			items := len(guardItems(t))
			start := time.Now()
			assert.Equal(t, mergeUnread, r.ask(pinnedMerge48+guardHead))
			assert.Less(t, time.Since(start), 4*time.Second)
			assert.Equal(t, db.GuardByWatchman, r.itemByID(item).PassBy)
			assert.Len(t, guardItems(t), items, "nothing is queued")
			bad.Store(false)
			assert.Empty(t, r.ask(pinnedMerge48+guardHead))
		})
	}
}

// lockedStore cannot write the owner's stop.
type lockedStore struct{ *countingGuardStore }

func (lockedStore) WithdrawMergePass(int64, string, time.Time) (bool, error) {
	return false, errors.New("database is locked")
}

func TestGuardMerge_WithdrawFails(t *testing.T) {
	r, item, _ := passedMerge(t, func(context.Context) (bool, error) { return true, nil })
	open := r.deps.open
	r.deps.open = func() (watchmanGuardStore, error) {
		s, err := open()
		if err != nil {
			return nil, err
		}
		return lockedStore{s.(*countingGuardStore)}, nil
	}
	assert.Equal(t, mergeUnread, r.ask(pinnedMerge48+guardHead))
	assert.Nil(t, r.itemByID(item).PassUsedAt)
}

// The same command twice at once: the other one took the pass while the lines
// were read. This one does not run, whether he wrote or not.
func TestGuardMerge_PassGoneDuringTheRead(t *testing.T) {
	for name, wrote := range map[string]bool{"he wrote": true, "he did not": false} {
		t.Run(name, func(t *testing.T) {
			var r *guardRepo
			r, item, _ := passedMerge(t, func(context.Context) (bool, error) {
				_, err := r.d.Exec(`UPDATE watchman_items SET pass_used_at = ?`, time.Now().UTC().Format(time.RFC3339))
				return wrote, err
			})
			assert.Contains(t, r.ask(pinnedMerge48+guardHead), "Watchman is checking pull request #48")
			assert.Equal(t, "answered", r.itemByID(item).Outcome)
		})
	}
}

// The hook's own read, of a real transcript: the prompt an agent started the
// session with is no line of his, one he typed since is.
func TestGuardMerge_ReadsTheTranscript(t *testing.T) {
	r := newGitHubGuardRepo(t)
	const prompt = "do the export and merge it"
	conv := "aaaaaaaa-0000-0000-0000-000000000001"
	folder, err := filepath.EvalSymlinks(r.work)
	require.NoError(t, err)
	_, err = r.d.Exec(`UPDATE terminal_sessions SET agent_session_id = ?, folder_path = ?, start_prompt_sha256 = ?, agent_state = 'working', agent_state_at = ? WHERE id = ?`,
		conv, folder, sessionfeed.PromptHash(prompt), db.AgentStateStamp(time.Now()), r.id)
	require.NoError(t, err)
	_, err = r.d.Exec(`DELETE FROM terminal_session_agent_sessions WHERE agent_session_id != ?`, conv)
	require.NoError(t, err)
	_, err = r.d.Exec(`UPDATE watchman_arming SET armed_at = ?`, time.Now().Add(-time.Hour).UTC().Format(time.RFC3339))
	require.NoError(t, err)
	says := func(id, text string) {
		raw, err := json.Marshal(map[string]any{"type": "user", "uuid": id, "timestamp": time.Now().UTC().Format("2006-01-02T15:04:05.000Z"),
			"message": map[string]any{"role": "user", "content": text}})
		require.NoError(t, err)
		path := filepath.Join(agentsClaudeDir(), "projects", agentfiles.Slug(folder), conv+".jsonl")
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		require.NoError(t, err)
		_, err = file.Write(append(raw, '\n'))
		require.NoError(t, err)
		require.NoError(t, file.Close())
	}
	pass := func() {
		r.ask("gh pr merge 48")
		r.allowMerge(r.lastItem().ID, guardHead)
	}
	says("u1", prompt)
	pass()
	assert.Empty(t, r.ask(pinnedMerge48+guardHead))
	pass()
	says("u2", "wait, do not merge it yet")
	assert.Equal(t, mergeWrote, r.ask(pinnedMerge48+guardHead))
}

// The pull request's branch is not known: the sessions of the work cannot be
// found, and one of them (here the docs', which Watchman does not read) may hold
// a line of his. The pass stays and is not taken; once the branch is known, the
// docs session stops the merge.
func TestGuardMerge_BranchNotKnown(t *testing.T) {
	r := newGitHubGuardRepo(t)
	res, err := r.d.Exec(`INSERT INTO targets (text, level, custom_label, period_start, period_end, source_type, project_id, branch)
		VALUES ('The export', 'custom', 'project', '2026-12-31', '2026-12-31', 'chat', 1, 'feature/x')`)
	require.NoError(t, err)
	target, err := res.LastInsertId()
	require.NoError(t, err)
	_, err = r.d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, target_id, agent_state, agent_state_at)
		VALUES (1, 'claude', 'The docs', ?, ?, 'waiting', ?)`, r.work, target, db.AgentStateStamp(time.Now()))
	require.NoError(t, err)
	r.ask("gh pr merge 48")
	item := r.lastItem().ID
	r.allowMerge(item, guardHead)
	_, err = r.d.Exec(`UPDATE watchman_items SET merge_pr = json_remove(merge_pr, '$.branch') WHERE id = ?`, item)
	require.NoError(t, err)
	assert.Equal(t, mergeUnread, r.ask(pinnedMerge48+guardHead))
	assert.Nil(t, r.itemByID(item).PassUsedAt)
	assert.Equal(t, db.GuardByWatchman, r.itemByID(item).PassBy)

	_, err = r.d.Exec(`UPDATE watchman_items SET merge_pr = json_set(merge_pr, '$.branch', 'feature/x') WHERE id = ?`, item)
	require.NoError(t, err)
	assert.Contains(t, r.ask(pinnedMerge48+guardHead), "“The docs” is not handed to Watchman")
}

// slowStore is a database whose read of Watchman's pass takes its time.
type slowStore struct {
	*countingGuardStore
	wait func()
}

func (s slowStore) MergeGuardPass(ctx context.Context, sessionID int64, key string, now time.Time) (int64, db.GuardPR, error) {
	s.wait()
	return s.countingGuardStore.MergeGuardPass(ctx, sessionID, key, now)
}

// The hook has one limit for all it does for a merge: past it the merge is
// refused for the moment, and the pass still works.
func TestGuardMerge_OneLimitForTheWholeRun(t *testing.T) {
	was, take := watchmanGuardMergeLimit, watchmanGuardTakeTime
	t.Cleanup(func() { watchmanGuardMergeLimit, watchmanGuardTakeTime = was, take })
	assert.LessOrEqual(t, was, 3500*time.Millisecond)
	release := make(chan struct{})
	defer close(release)
	// Both answers are the same; a loaded machine has 2 s more for each.
	for name, tc := range map[string]struct {
		wait        func()
		limit, take time.Duration
		answeredBy  time.Duration
	}{
		"a step hangs":                      {func() { <-release }, time.Second, take, 3 * time.Second},
		"too little is left to take a pass": {func() { time.Sleep(600 * time.Millisecond) }, 3 * time.Second, 2500 * time.Millisecond, 3 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			r, item, _ := passedMerge(t, func(context.Context) (bool, error) { return false, nil })
			open, slow := r.deps.open, true
			r.deps.open = func() (watchmanGuardStore, error) {
				s, err := open()
				if err != nil || !slow {
					return s, err
				}
				return slowStore{s.(*countingGuardStore), tc.wait}, nil
			}
			watchmanGuardMergeLimit, watchmanGuardTakeTime = tc.limit, tc.take
			start := time.Now()
			assert.Equal(t, guardCannotCheck, r.ask(pinnedMerge48+guardHead))
			assert.Less(t, time.Since(start), tc.answeredBy)
			assert.Nil(t, r.itemByID(item).PassUsedAt)
			slow, watchmanGuardMergeLimit, watchmanGuardTakeTime = false, was, take
			assert.Empty(t, r.ask(pinnedMerge48+guardHead))
		})
	}
}

// A panic in a step of the merge is a refusal.
func TestGuardMerge_PanicInAStep(t *testing.T) {
	r, item, _ := passedMerge(t, func(context.Context) (bool, error) { return false, nil })
	open := r.deps.open
	r.deps.open = func() (watchmanGuardStore, error) {
		s, err := open()
		if err != nil {
			return nil, err
		}
		return slowStore{s.(*countingGuardStore), func() { panic("disk") }}, nil
	}
	assert.Equal(t, watchmanGuardReason(watchman.LimitUnreadable), r.ask(pinnedMerge48+guardHead))
	assert.Nil(t, r.itemByID(item).PassUsedAt)
}

// He allows the merge between the hook's look for his pass and the check: the
// call runs on his yes, and no check is queued beside it.
func TestGuardMerge_AllowedMeanwhile(t *testing.T) {
	r, item, _ := passedMerge(t, func(context.Context) (bool, error) { return true, nil })
	run := pinnedMerge48 + guardHead
	require.Equal(t, mergeWrote, r.ask(run))
	items := len(guardItems(t))
	open, once := r.deps.open, true
	r.deps.open = func() (watchmanGuardStore, error) {
		s, err := open()
		if err != nil {
			return nil, err
		}
		return slowStore{s.(*countingGuardStore), func() {
			if once {
				once = false
				r.allowOnce(item)
			}
		}}, nil
	}
	assert.Empty(t, r.ask(run))
	assert.NotNil(t, r.itemByID(item).PassUsedAt)
	assert.Len(t, guardItems(t), items)
}

// slowCard is a database whose write of the owner's card takes its time.
type slowCard struct {
	*countingGuardStore
	wait func()
}

func (s slowCard) ParkWatchmanGuard(it db.WatchmanItem, at time.Time) error {
	s.wait()
	return s.countingGuardStore.ParkWatchmanGuard(it, at)
}

// The agent heard that the merge is parked for the owner: the card gets more time
// than the answer, as without it he sees nothing, but no endless one.
func TestGuardMerge_TheCardOutlivesTheAnswersLimit(t *testing.T) {
	limit, card := watchmanGuardMergeLimit, watchmanGuardCardLimit
	t.Cleanup(func() { watchmanGuardMergeLimit, watchmanGuardCardLimit = limit, card })
	assert.LessOrEqual(t, card, 4500*time.Millisecond)
	release := make(chan struct{})
	defer close(release)
	// The card of "in time" begins after the hook's start, so it is written past
	// the answer's limit of 1 s, with almost 3 s to spare.
	for name, tc := range map[string]struct {
		wait  func()
		limit time.Duration
		cards int
	}{
		"in time": {func() { time.Sleep(1100 * time.Millisecond) }, 4 * time.Second, 1},
		"never":   {func() { <-release }, 1500 * time.Millisecond, 0},
	} {
		t.Run(name, func(t *testing.T) {
			r := newGitHubGuardRepo(t)
			setAutoMerge(t, r.d, "umbrella")
			open := r.deps.open
			r.deps.open = func() (watchmanGuardStore, error) {
				s, err := open()
				if err != nil {
					return nil, err
				}
				return slowCard{s.(*countingGuardStore), tc.wait}, nil
			}
			watchmanGuardMergeLimit, watchmanGuardCardLimit = time.Second, tc.limit
			start := time.Now()
			out, log := runGuardHook(r.deps, guardInput(t, "Bash", map[string]string{"command": "gh pr merge 48"}, r.work))
			assert.Equal(t, watchmanGuardReason(watchman.LimitMainRef), guardDenial(t, out))
			assert.Less(t, time.Since(start), tc.limit+2*time.Second)
			assert.Len(t, guardItems(t), tc.cards)
			assert.Equal(t, 1-tc.cards, strings.Count(log, "the work on the owner's card for this merge did not end in time; there may be no card"), log)
		})
	}
}
