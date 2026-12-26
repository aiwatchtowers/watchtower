package meeting

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aiconsent"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/fsutil"
	"watchtower/internal/localonly"
	"watchtower/internal/prompts"
	"watchtower/internal/providerrouting"
	"watchtower/internal/providers"
)

const (
	savedRecapReply    = `{"summary":"agreed","key_decisions":["d"],"action_items":[],"open_questions":[]}`
	savedChaptersReply = `{"overall_summary":"o","chapters":[{"title":"Budget","start_sec":0,"end_sec":60,"participants":["A"],"summary":"s","decisions":[],"action_items":[{"text":"send it"}],"open_questions":[]}]}`
)

// savedGen answers each call by its tag. local says where its calls run; on,
// when set, runs inside each call and may fail it.
type savedGen struct {
	local bool
	calls atomic.Int32
	on    func() error
	user  string // the last prompt
	reply string // instead of the good one
}

func (g *savedGen) StaysLocal(context.Context) bool { return g.local }

func (g *savedGen) Generate(ctx context.Context, _, user, _ string) (string, *digest.Usage, string, error) {
	if err := digest.CheckSend(ctx); err != nil { // as the real ones
		return "", nil, "", err
	}
	g.calls.Add(1)
	g.user = user
	if g.on != nil {
		if err := g.on(); err != nil {
			return "", nil, "", err
		}
	}
	if g.reply != "" {
		return g.reply, nil, "", nil
	}
	if tag, _ := digest.SourceFromContext(ctx); tag == prompts.MeetingChapters {
		return savedChaptersReply, nil, "", nil
	}
	return savedRecapReply, nil, "", nil
}

var (
	bothTags   = []string{prompts.MeetingRecap, prompts.MeetingChapters}
	daemonCtx  = aiconsent.WithAdmitted(context.Background(), "phase:test")
	buttonCtx  = aiconsent.WithOwnerStarted(context.Background())
	serverDown = &localonly.Waiting{Reason: localonly.ServerDown}
)

type savedRig struct {
	db   *db.DB
	gen  *savedGen
	pipe *Pipeline
	id   int64
}

// newSavedRig is a saved recording whose recap and chapters wait.
func newSavedRig(t *testing.T) *savedRig {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	r := &savedRig{db: openTestDB(t), gen: &savedGen{local: true}}
	r.pipe = New(r.db, &config.Config{ActiveWorkspace: "acme"}, r.gen, nil)
	id, err := r.db.InsertMeetingTranscript(db.MeetingTranscript{Title: "Sync", TranscriptText: "we agreed the budget",
		SegmentsJSON: sql.NullString{Valid: true, String: `[{"idx":0,"start_sec":0,"end_sec":60,"speaker":"A","text":"we agreed the budget"}]`}})
	require.NoError(t, err)
	r.id = id
	r.wait(t)
	return r
}

func (r *savedRig) item() string { return strconv.FormatInt(r.id, 10) }

func (r *savedRig) wait(t *testing.T) {
	t.Helper()
	for _, tag := range bothTags {
		require.NoError(t, r.db.MarkLocalWaiting(tag, r.item(), time.Now()))
	}
}

func (r *savedRig) waits(t *testing.T, tag string) bool {
	t.Helper()
	rows, err := r.db.LocalWaiting(tag)
	require.NoError(t, err)
	return len(rows) > 0
}

func (r *savedRig) result(t *testing.T, tag string) string {
	t.Helper()
	tr, err := r.db.GetMeetingTranscript(r.id)
	require.NoError(t, err)
	if tag == prompts.MeetingChapters {
		return tr.ChaptersJSON.String
	}
	return tr.SummaryJSON.String
}

func forBothTags(t *testing.T, test func(t *testing.T, r *savedRig, tag string)) {
	for _, tag := range bothTags {
		t.Run(tag, func(t *testing.T) { test(t, newSavedRig(t), tag) })
	}
}

func (r *savedRig) press(tag string) error {
	if tag == prompts.MeetingChapters {
		return r.pipe.GenerateAndStoreChapters(buttonCtx, r.id, false)
	}
	return r.pipe.GenerateAndStoreRecap(buttonCtx, r.id, false)
}

func TestRetryWaiting_MakesItOnce(t *testing.T) {
	forBothTags(t, func(t *testing.T, r *savedRig, tag string) {
		require.NoError(t, r.pipe.RetryWaiting(daemonCtx, tag, r.id))
		assert.NotEmpty(t, r.result(t, tag))
		assert.False(t, r.waits(t, tag))
		var source string
		require.NoError(t, r.db.QueryRow(`SELECT source FROM pipeline_runs WHERE status = 'done' AND error_msg = ''`).Scan(&source))
		assert.Equal(t, "daemon", source)

		r.wait(t) // a row that outlived the result
		require.NoError(t, r.pipe.RetryWaiting(daemonCtx, tag, r.id))
		assert.EqualValues(t, 1, r.gen.calls.Load())
		assert.False(t, r.waits(t, tag))
	})
}

func TestRetryWaiting_ARecapOnTheEventCountsAsDone(t *testing.T) {
	r := newSavedRig(t)
	seedTestEvent(t, r.db)
	require.NoError(t, r.db.UpsertMeetingRecap("evt1", "text", `{"summary":"by hand"}`, r.id))
	require.NoError(t, r.pipe.RetryWaiting(daemonCtx, prompts.MeetingRecap, r.id))
	assert.Zero(t, r.gen.calls.Load())
	assert.False(t, r.waits(t, prompts.MeetingRecap))
}

func TestRetryWaiting_AWaitSpendsNothing(t *testing.T) {
	for name, stop := range map[string]error{
		"local model": serverDown, "quota": &providerrouting.Deferred{Provider: "claude"}, "paused": aiconsent.ErrPaused,
	} {
		t.Run(name, func(t *testing.T) {
			forBothTags(t, func(t *testing.T, r *savedRig, tag string) {
				r.gen.local = name == "local model"
				r.gen.on = func() error { return stop }
				for range 4 {
					require.ErrorIs(t, r.pipe.RetryWaiting(daemonCtx, tag, r.id), stop)
				}
				assert.True(t, r.waits(t, tag))
				failing, err := r.db.LocalFailing(tag)
				require.NoError(t, err)
				assert.Empty(t, failing)
			})
		})
	}
}

// Every way the local model can be unavailable leaves the result waiting, after
// a save and in the daemon.
func TestSavedRecap_WaitsForEachServerReason(t *testing.T) {
	for _, reason := range []localonly.Reason{localonly.ServerSlow, localonly.ServerInvalid, localonly.ModelBack} {
		t.Run(string(reason), func(t *testing.T) {
			forBothTags(t, func(t *testing.T, r *savedRig, tag string) {
				wait := &localonly.Waiting{Reason: reason}
				r.gen.on = func() error { return wait }
				err := r.press(tag)
				require.ErrorIs(t, err, wait)
				assert.True(t, r.pipe.KeepForLater(buttonCtx, tag, r.id, err))
				require.ErrorIs(t, r.pipe.RetryWaiting(daemonCtx, tag, r.id), wait)
				assert.True(t, r.waits(t, tag))
				assert.Equal(t, -1, r.skipped(t, tag))
				failing, err := r.db.LocalFailing(tag)
				require.NoError(t, err)
				assert.Empty(t, failing)
			})
		})
	}
}

// A row that stays keeps why, also after a try that found the model back.
func TestRetryWaiting_TheRowKeepsTheLastReason(t *testing.T) {
	forBothTags(t, func(t *testing.T, r *savedRig, tag string) {
		r.gen.local = true
		reason := func(err error) string {
			r.gen.on = func() error { return err }
			require.Error(t, r.pipe.RetryWaiting(daemonCtx, tag, r.id))
			waiting, err := r.db.LocalWaitingByTag()
			require.NoError(t, err)
			require.NotZero(t, waiting[tag].Rows)
			return waiting[tag].Reason
		}
		assert.Equal(t, "server_down", reason(serverDown))
		assert.Equal(t, "model_not_loaded", reason(&localonly.Waiting{Reason: localonly.ModelNotLoaded}))
		assert.Empty(t, reason(&localonly.ItemError{Kind: localonly.TimedOut, Sent: true}), "the model was loaded")
	})
}

// A button's recap shows that the model loads, also for work of another kind.
func TestGenerateAndStore_ALocalAnswerClearsTheFailedLoadOfOthers(t *testing.T) {
	r, _ := localRig(t)
	require.NoError(t, r.db.MarkLocalWaiting("digest.channel", "", time.Now()))
	require.NoError(t, r.db.NoteLocalWait("digest.channel", "", string(localonly.ModelNotLoaded), time.Now()))
	require.NoError(t, r.press(prompts.MeetingRecap))
	waiting, err := r.db.LocalWaitingByTag()
	require.NoError(t, err)
	assert.Equal(t, 1, waiting["digest.channel"].Rows)
	assert.Empty(t, waiting["digest.channel"].Reason)
}

func TestRetryWaiting_AShutdownKeepsTheRow(t *testing.T) {
	r := newSavedRig(t)
	ctx, cancel := context.WithCancel(daemonCtx)
	r.gen.on = func() error { cancel(); return ctx.Err() }
	require.ErrorIs(t, r.pipe.RetryWaiting(ctx, prompts.MeetingRecap, r.id), context.Canceled)
	assert.True(t, r.waits(t, prompts.MeetingRecap))
	failing, err := r.db.LocalFailing(prompts.MeetingRecap)
	require.NoError(t, err)
	assert.Empty(t, failing)
}

// skipped returns the attempts of the tag's skipped row, -1 without one.
func (r *savedRig) skipped(t *testing.T, tag string) int {
	t.Helper()
	attempts := -1
	err := r.db.QueryRow(`SELECT attempts FROM ai_local_state WHERE kind = 'skipped' AND tag = ? AND item = ?`,
		tag, r.item()).Scan(&attempts)
	if !errors.Is(err, sql.ErrNoRows) {
		require.NoError(t, err)
	}
	return attempts
}

// digest.LimitOnce: a working local model gets one try, and the reason stays.
func TestRetryWaiting_ALocalFailureIsFinalAtOnce(t *testing.T) {
	for name, tc := range map[string]struct {
		on    func() error
		reply string
		why   int
	}{
		"too long":                {on: func() error { return &localonly.ItemError{Kind: localonly.TooLong} }, why: db.TranscriptTooLong},
		"not sent for its length": {on: func() error { return &localonly.ItemError{Kind: localonly.TooLong, Limit: 100} }, why: db.TranscriptTooLong},
		"bad reply":               {on: func() error { return &localonly.ItemError{Kind: localonly.BadReply} }, why: db.TranscriptFailed},
		"unreadable":              {reply: "not json", why: db.TranscriptFailed},
	} {
		t.Run(name, func(t *testing.T) {
			forBothTags(t, func(t *testing.T, r *savedRig, tag string) {
				r.gen.on, r.gen.reply = tc.on, tc.reply
				err := r.pipe.RetryWaiting(daemonCtx, tag, r.id)
				require.Error(t, err)
				assert.False(t, StopsPass(err))
				assert.False(t, r.waits(t, tag))
				assert.Equal(t, tc.why, r.skipped(t, tag))

				r.gen.on, r.gen.reply = nil, ""
				require.NoError(t, r.press(tag), "the owner can still ask for it")
				assert.NotEmpty(t, r.result(t, tag))
			})
		})
	}
}

// A try noted while the clock was ahead must not hold the recording back until
// the clock is there.
func TestWaitingResults_ATryInTheFutureDoesNotRest(t *testing.T) {
	r := newSavedRig(t)
	for ahead, want := range map[time.Duration]int{-time.Hour: 1, 48 * time.Hour: 2} {
		require.NoError(t, r.db.TranscriptTried(prompts.MeetingRecap, r.id, time.Now().Add(ahead)))
		rows, err := r.pipe.WaitingResults(daemonCtx)
		require.NoError(t, err)
		assert.Len(t, rows, want, "tried at %s from now", ahead)
	}
}

// Trouble that is not the recording's keeps the row and ends the pass.
func TestRetryWaiting_AnUnusableProviderKeepsTheRow(t *testing.T) {
	for name, failure := range map[string]error{
		"unreachable": digest.WithCause(errors.New("connection refused"), digest.ErrAICall),
		"login":       providers.WithFailure("claude", providers.Auth, errors.New("no")),
		"policy":      providers.WithFailure("claude", providers.Policy, errors.New("no")),
		// A connection that timed out matches context.DeadlineExceeded too.
		"no connection in time": digest.WithCause(fmt.Errorf("dial: %w", context.DeadlineExceeded), digest.ErrAICall),
		// Nobody was asked: the prompt may not leave and has no local form.
		"refused as cloud only": &localonly.CloudOnly{Sources: []string{"meetings"}},
		// Only the cap on daemon calls counts, not a timeout the provider reports.
		"provider's own timeout": digest.WithCause(providers.WithFailure("claude", providers.Timeout, errors.New("timeout_error")), digest.ErrAICall),
	} {
		t.Run(name, func(t *testing.T) {
			forBothTags(t, func(t *testing.T, r *savedRig, tag string) {
				r.gen.local = false
				r.gen.on = func() error { return failure }
				for range 4 {
					err := r.pipe.RetryWaiting(daemonCtx, tag, r.id)
					require.ErrorIs(t, err, failure)
					assert.True(t, StopsPass(err))
				}
				assert.True(t, r.waits(t, tag))
				failing, err := r.db.LocalFailing(tag)
				require.NoError(t, err)
				assert.Empty(t, failing)
			})
		})
	}
}

// A result that cannot be written is no failure of the model.
func TestRetryWaiting_AFailedWriteKeepsTheRow(t *testing.T) {
	for _, local := range []bool{true, false} {
		forBothTags(t, func(t *testing.T, r *savedRig, tag string) {
			_, err := r.db.Exec(`CREATE TRIGGER full BEFORE UPDATE OF summary_json, chapters_json ON meeting_transcripts
				BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
			require.NoError(t, err)
			r.gen.local = local
			var warnings bytes.Buffer
			r.pipe.SetWarnings(&warnings)
			err = r.pipe.RetryWaiting(daemonCtx, tag, r.id)
			require.ErrorContains(t, err, "disk full")
			assert.True(t, StopsPass(err), "the next one could not be stored either")
			assert.Contains(t, warnings.String(), "could not be stored")
			assert.True(t, r.waits(t, tag))
			assert.Equal(t, -1, r.skipped(t, tag))
		})
	}
}

func TestRetryWaiting_APauseIsNoFailedRun(t *testing.T) {
	forBothTags(t, func(t *testing.T, r *savedRig, tag string) {
		r.gen.on = func() error { return aiconsent.ErrPaused }
		require.ErrorIs(t, r.pipe.RetryWaiting(daemonCtx, tag, r.id), aiconsent.ErrPaused)
		var failed int
		require.NoError(t, r.db.QueryRow(`SELECT COUNT(*) FROM pipeline_runs WHERE status <> 'done' OR error_msg <> ''`).Scan(&failed))
		assert.Zero(t, failed)
	})
}

func TestRetryWaiting_TheCloudGetsOneTry(t *testing.T) {
	forBothTags(t, func(t *testing.T, r *savedRig, tag string) {
		r.gen.local = false
		r.gen.on = func() error { return errors.New("broken") }
		require.Error(t, r.pipe.RetryWaiting(daemonCtx, tag, r.id))
		assert.False(t, r.waits(t, tag))
		assert.Equal(t, -1, r.skipped(t, tag), "nothing the local model did")
	})
}

func TestRetryWaiting_NothingToMakeLeavesNoRow(t *testing.T) {
	for name, spoil := range map[string]string{
		"private": `UPDATE meeting_transcripts SET private = 1`,
		"deleted": `DELETE FROM meeting_transcripts`,
	} {
		t.Run(name, func(t *testing.T) {
			forBothTags(t, func(t *testing.T, r *savedRig, tag string) {
				_, err := r.db.Exec(spoil)
				require.NoError(t, err)
				require.Error(t, r.pipe.RetryWaiting(daemonCtx, tag, r.id))
				assert.Zero(t, r.gen.calls.Load())
				assert.False(t, r.waits(t, tag))
			})
		})
	}
	t.Run("no segments", func(t *testing.T) {
		r := newSavedRig(t)
		_, err := r.db.Exec(`UPDATE meeting_transcripts SET segments_json = NULL`)
		require.NoError(t, err)
		require.ErrorContains(t, r.pipe.RetryWaiting(daemonCtx, prompts.MeetingChapters, r.id), "has no segments")
		assert.False(t, r.waits(t, prompts.MeetingChapters))
	})
}

// A local call takes minutes: what the owner did meanwhile stands.
func TestGenerateAndStore_SeesWhatChangedDuringTheCall(t *testing.T) {
	t.Run("deleted", func(t *testing.T) {
		forBothTags(t, func(t *testing.T, r *savedRig, tag string) {
			r.gen.on = func() error {
				_, err := r.db.Exec(`DELETE FROM meeting_transcripts`)
				return err
			}
			require.ErrorContains(t, r.pipe.RetryWaiting(daemonCtx, tag, r.id), "not found")
			assert.False(t, r.waits(t, tag))
			var recaps int
			require.NoError(t, r.db.QueryRow(`SELECT COUNT(*) FROM meeting_recaps`).Scan(&recaps))
			assert.Zero(t, recaps)
		})
	})
	t.Run("an action item became a target", func(t *testing.T) {
		r := newSavedRig(t)
		require.NoError(t, r.db.SetMeetingTranscriptChapters(r.id, savedChaptersReply))
		r.gen.on = func() error {
			return r.db.SetMeetingTranscriptChapters(r.id,
				`{"overall_summary":"o","chapters":[{"title":"Budget","action_items":[{"text":"send it","converted_target_id":7}]}]}`)
		}
		require.NoError(t, r.press(prompts.MeetingChapters))
		assert.Contains(t, r.result(t, prompts.MeetingChapters), `"converted_target_id":7`)
	})
}

func TestGenerateAndStore_ButtonWaitsForTheDaemonsRun(t *testing.T) {
	forBothTags(t, func(t *testing.T, r *savedRig, tag string) {
		inside, goOn := make(chan struct{}), make(chan struct{})
		r.gen.on = func() error {
			close(inside) // a second call would panic
			<-goOn
			return nil
		}
		daemon, button := make(chan error, 1), make(chan error, 1)
		go func() { daemon <- r.pipe.RetryWaiting(daemonCtx, tag, r.id) }()
		<-inside
		go func() { button <- r.press(tag) }()
		select {
		case err := <-button:
			t.Fatalf("the button did not wait for the running generation: %v", err)
		case <-time.After(100 * time.Millisecond):
		}
		close(goOn)
		require.NoError(t, <-daemon)
		require.NoError(t, <-button)
		assert.EqualValues(t, 1, r.gen.calls.Load())
	})
}

func TestRetryWaiting_LeavesARunningButtonAlone(t *testing.T) {
	forBothTags(t, func(t *testing.T, r *savedRig, tag string) {
		r.gen.on = func() error {
			assert.ErrorIs(t, r.pipe.RetryWaiting(daemonCtx, tag, r.id), ErrGenerating)
			assert.True(t, r.waits(t, tag))
			return nil
		}
		require.NoError(t, r.press(tag))
		assert.EqualValues(t, 1, r.gen.calls.Load())
		assert.False(t, r.waits(t, tag), "made by hand: nothing waits any more")
	})
}

func TestGenerateAndStore_AButtonGivesUpOnALongRun(t *testing.T) {
	r := newSavedRig(t)
	old := generationWait
	generationWait = 50 * time.Millisecond
	t.Cleanup(func() { generationWait = old })
	path, err := r.pipe.generationLockPath(recapGeneration, r.id)
	require.NoError(t, err)
	unlock, err := fsutil.LockFile(context.Background(), path)
	require.NoError(t, err)
	defer unlock()
	require.ErrorIs(t, r.press(prompts.MeetingRecap), ErrGenerating)
	require.NoError(t, r.press(prompts.MeetingChapters), "the chapters are another result")
}

func TestGenerateAndStore_AFailedButtonTouchesNoRow(t *testing.T) {
	for name, failure := range map[string]error{"wait": serverDown, "too long": &localonly.ItemError{Kind: localonly.TooLong}} {
		t.Run(name, func(t *testing.T) {
			forBothTags(t, func(t *testing.T, r *savedRig, tag string) {
				r.gen.on = func() error { return failure }
				require.ErrorIs(t, r.press(tag), failure)
				assert.True(t, r.waits(t, tag))
				assert.Equal(t, -1, r.skipped(t, tag))
			})
		})
	}
}

func TestKeepForLater(t *testing.T) {
	fresh := func(t *testing.T) *savedRig {
		r := newSavedRig(t)
		_, err := r.db.Exec(`DELETE FROM ai_local_state`)
		require.NoError(t, err)
		return r
	}
	keep := func(r *savedRig, err error) bool {
		return r.pipe.KeepForLater(buttonCtx, prompts.MeetingRecap, r.id, err)
	}
	t.Run("a wait leaves a row", func(t *testing.T) {
		r := fresh(t)
		assert.True(t, keep(r, serverDown))
		assert.True(t, r.waits(t, prompts.MeetingRecap))
	})
	t.Run("the row names the reason", func(t *testing.T) {
		r := fresh(t)
		assert.True(t, keep(r, callError{&localonly.Waiting{Reason: localonly.ModelNotLoaded}}))
		waiting, err := r.db.LocalWaitingByTag()
		require.NoError(t, err)
		assert.Equal(t, "model_not_loaded", waiting[prompts.MeetingRecap].Reason)
	})
	for kind, why := range map[localonly.ItemKind]int{
		localonly.TooLong: db.TranscriptTooLong, localonly.BadReply: db.TranscriptFailed} {
		t.Run(string(kind)+" is remembered", func(t *testing.T) {
			r := fresh(t)
			assert.False(t, keep(r, callError{&localonly.ItemError{Kind: kind}}))
			assert.False(t, r.waits(t, prompts.MeetingRecap))
			assert.Equal(t, why, r.skipped(t, prompts.MeetingRecap))
		})
	}
	for name, other := range map[string]error{
		"success": nil, "ordinary error": callError{errors.New("broken")},
		"quota": callError{&providerrouting.Deferred{Provider: "claude"}},
	} {
		t.Run(name+" leaves none", func(t *testing.T) {
			r := fresh(t)
			assert.False(t, keep(r, other))
			assert.False(t, r.waits(t, prompts.MeetingRecap))
			assert.Equal(t, -1, r.skipped(t, prompts.MeetingRecap))
		})
	}
	t.Run("a local timeout waits on", func(t *testing.T) {
		r := fresh(t)
		assert.True(t, keep(r, callError{&localonly.ItemError{Kind: localonly.TimedOut, Sent: true}}))
		assert.True(t, r.waits(t, prompts.MeetingRecap))
	})
	t.Run("a cloud timeout is not counted: the daemon makes no call for it", func(t *testing.T) {
		r := fresh(t)
		err := r.slowCloud().GenerateAndStoreRecap(buttonCtx, r.id, false)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		assert.False(t, keep(r, err))
		var rows int
		require.NoError(t, r.db.QueryRow(`SELECT COUNT(*) FROM ai_local_state`).Scan(&rows))
		assert.Zero(t, rows)
	})
	t.Run("a recording that turned private leaves none", func(t *testing.T) {
		for _, err := range []error{serverDown, callError{&localonly.ItemError{Kind: localonly.TooLong}}} {
			r := fresh(t)
			require.NoError(t, turnPrivate(r))
			assert.False(t, keep(r, err))
			assert.False(t, r.waits(t, prompts.MeetingRecap))
			assert.Equal(t, -1, r.skipped(t, prompts.MeetingRecap))
		}
	})
}

// The row is there during the local call, for a restart in the middle of it.
func TestKeepUntilDone(t *testing.T) {
	forBothTags(t, func(t *testing.T, r *savedRig, tag string) {
		_, err := r.db.Exec(`DELETE FROM ai_local_state`)
		require.NoError(t, err)
		r.gen.local = false
		r.pipe.KeepUntilDone(buttonCtx, tag, r.id)
		assert.False(t, r.waits(t, tag), "a cloud call leaves no row")

		r.gen.local = true
		r.pipe.KeepUntilDone(buttonCtx, tag, r.id)
		r.gen.on = func() error { assert.True(t, r.waits(t, tag)); return nil }
		require.NoError(t, r.press(tag))
		assert.False(t, r.waits(t, tag))
	})
}
