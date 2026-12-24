package meeting

import (
	"context"
	"database/sql"
	"errors"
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
}

func (g *savedGen) StaysLocal(context.Context) bool { return g.local }

func (g *savedGen) Generate(ctx context.Context, _, _, _ string) (string, *digest.Usage, string, error) {
	g.calls.Add(1)
	if g.on != nil {
		if err := g.on(); err != nil {
			return "", nil, "", err
		}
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

func TestRetryWaiting_ALocalFailureEndsAfterThree(t *testing.T) {
	for name, failure := range map[string]error{
		"bad reply": &localonly.ItemError{Kind: localonly.BadReply}, "ordinary error": errors.New("broken"),
	} {
		t.Run(name, func(t *testing.T) {
			forBothTags(t, func(t *testing.T, r *savedRig, tag string) {
				r.gen.on = func() error { return failure }
				for range 2 {
					require.Error(t, r.pipe.RetryWaiting(daemonCtx, tag, r.id))
					assert.True(t, r.waits(t, tag))
				}
				require.Error(t, r.pipe.RetryWaiting(daemonCtx, tag, r.id))
				assert.False(t, r.waits(t, tag))
				assert.Equal(t, 3, r.skipped(t, tag))
			})
		})
	}
}

func TestRetryWaiting_TooLongIsFinalAtOnce(t *testing.T) {
	forBothTags(t, func(t *testing.T, r *savedRig, tag string) {
		r.gen.on = func() error { return &localonly.ItemError{Kind: localonly.TooLong} }
		require.Error(t, r.pipe.RetryWaiting(daemonCtx, tag, r.id))
		assert.False(t, r.waits(t, tag))
		assert.Zero(t, r.skipped(t, tag))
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
	t.Run("a wait leaves a row", func(t *testing.T) {
		r := fresh(t)
		assert.True(t, r.pipe.KeepForLater(prompts.MeetingRecap, r.id, serverDown))
		assert.True(t, r.waits(t, prompts.MeetingRecap))
	})
	t.Run("too long is remembered", func(t *testing.T) {
		r := fresh(t)
		assert.False(t, r.pipe.KeepForLater(prompts.MeetingRecap, r.id, &localonly.ItemError{Kind: localonly.TooLong}))
		assert.False(t, r.waits(t, prompts.MeetingRecap))
		assert.Zero(t, r.skipped(t, prompts.MeetingRecap))
	})
	for name, other := range map[string]error{
		"success": nil, "ordinary error": errors.New("broken"), "quota": &providerrouting.Deferred{Provider: "claude"},
		"bad reply": &localonly.ItemError{Kind: localonly.BadReply},
	} {
		t.Run(name+" leaves none", func(t *testing.T) {
			r := fresh(t)
			assert.False(t, r.pipe.KeepForLater(prompts.MeetingRecap, r.id, other))
			assert.False(t, r.waits(t, prompts.MeetingRecap))
			assert.Equal(t, -1, r.skipped(t, prompts.MeetingRecap))
		})
	}
	t.Run("a recording that turned private leaves none", func(t *testing.T) {
		r := fresh(t)
		_, err := r.db.SetMeetingTranscriptPrivate(r.id, true)
		require.NoError(t, err)
		assert.False(t, r.pipe.KeepForLater(prompts.MeetingRecap, r.id, serverDown))
		assert.False(t, r.waits(t, prompts.MeetingRecap))
	})
}
