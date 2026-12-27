package meeting

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/digest"
	"watchtower/internal/fsutil"
	"watchtower/internal/harness/localserver"
	_ "watchtower/internal/harness/ollama" // the server localserver.Registered finds
	"watchtower/internal/localonly"
	"watchtower/internal/prompts"
)

// The owner's edits of a recording, each done behind the generation's back.
var (
	turnPrivate = func(r *savedRig) error { _, err := r.db.SetMeetingTranscriptPrivate(r.id, true); return err }
	deleteIt    = func(r *savedRig) error { _, err := r.db.Exec(`DELETE FROM meeting_transcripts`); return err }
	editIt      = func(r *savedRig) error {
		_, err := r.db.Exec(`UPDATE meeting_transcripts SET transcript_text = 'we cut the budget',
			segments_json = '[{"idx":0,"start_sec":0,"end_sec":60,"speaker":"B","text":"we cut the budget"}]'`)
		return err
	}
)

func (r *savedRig) recapRows(t *testing.T) (n int) {
	t.Helper()
	require.NoError(t, r.db.QueryRow(`SELECT COUNT(*) FROM meeting_recaps`).Scan(&n))
	return n
}

func TestGenerateAndStore_APrivateFlipDuringTheCallStoresNothing(t *testing.T) {
	forBothTags(t, func(t *testing.T, r *savedRig, tag string) {
		seedTestEvent(t, r.db)
		_, err := r.db.Exec(`UPDATE meeting_transcripts SET event_id = 'evt1'`)
		require.NoError(t, err)
		r.gen.on = func() error { return turnPrivate(r) }
		require.EqualError(t, r.pipe.RetryWaiting(daemonCtx, tag, r.id), fmt.Sprintf("recording %d is private", r.id))
		assert.Empty(t, r.result(t, tag))
		assert.Zero(t, r.recapRows(t), "a recap row would hold the private transcript")
		assert.False(t, r.waits(t, tag))
	})
}

// Naming a speaker while the recap is made is usual, and the call is paid for:
// the result is stored with the text it was made from. The first case is the
// one with nothing ticked.
func TestGenerateAndStore_AnEditDuringTheCallKeepsTheResult(t *testing.T) {
	for _, local := range []bool{false, true} {
		t.Run(fmt.Sprintf("local=%v", local), func(t *testing.T) {
			forBothTags(t, func(t *testing.T, r *savedRig, tag string) {
				seedTestEvent(t, r.db)
				_, err := r.db.Exec(`UPDATE meeting_transcripts SET event_id = 'evt1'`)
				require.NoError(t, err)
				r.gen.local = local
				r.gen.on = func() error { return editIt(r) }
				require.NoError(t, r.press(tag))
				assert.EqualValues(t, 1, r.gen.calls.Load())
				assert.False(t, r.waits(t, tag))
				if tag == prompts.MeetingChapters {
					assert.NotEmpty(t, r.result(t, tag))
					return
				}
				var source string
				require.NoError(t, r.db.QueryRow(`SELECT source_text FROM meeting_recaps WHERE transcript_id = ?`, r.id).Scan(&source))
				assert.Equal(t, "we agreed the budget", source)
			})
		})
	}
}

// localRig puts the real guard of the local model in front of the rig's
// generator, which then plays the local server.
func localRig(t *testing.T) (r *savedRig, modelLock string) {
	t.Helper()
	r = newSavedRig(t)
	cfg := &config.Config{ActiveWorkspace: "acme"}
	cfg.AI.LocalOnly = config.LocalOnlyConfig{Enabled: true, Sources: []string{config.LocalOnlyMeetings}, Model: "m"}
	require.NoError(t, os.MkdirAll(cfg.WorkspaceDir(), 0o700))
	up := func(context.Context, string, string) (localserver.State, error) {
		return localserver.State{Reachable: true, Installed: true, OnThisMac: true, ContextTokens: 64_000}, nil
	}
	r.pipe = New(r.db, cfg, localonly.Wrap(cfg, &savedGen{on: func() error { return errors.New("went to the cloud") }}, localonly.Deps{
		Settings:   func() (config.AIConfig, error) { return cfg.AI, nil },
		Schema:     func(string) *jsonschema.Schema { return &jsonschema.Schema{Type: "object"} },
		Consent:    func(context.Context) error { return nil },
		Allowed:    func() error { return nil },
		OnBattery:  func() (bool, error) { return false, nil },
		CheckLocal: up, CheckLoaded: up, CheckOnThisMac: up,
		NewLocal: func(string, string) digest.Generator { return r.gen },
		Logf:     t.Logf,
	}), nil)
	return r, filepath.Join(filepath.Dir(cfg.WorkspaceDir()), "ai-local.lock")
}

// duringTheModelWait presses the button while another call holds the local
// model, does change once the button queues, and frees the model.
func (r *savedRig) duringTheModelWait(t *testing.T, modelLock, tag string, change func(*savedRig) error) error {
	t.Helper()
	unlock, err := fsutil.LockFile(context.Background(), modelLock)
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() { done <- r.press(tag) }()
	require.Eventually(t, func() bool {
		queued, err := fsutil.ProbeLockFile(filepath.Join(filepath.Dir(modelLock), "ai-local-owner.lock"))
		return err == nil && queued
	}, 5*time.Second, 5*time.Millisecond, "the button queues for the model")
	require.NoError(t, change(r))
	unlock()
	return <-done
}

func TestGenerateAndStore_AfterTheModelWaitTheRecordingIsReadAgain(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*savedRig) error
		want   string
	}{"private": {turnPrivate, "is private"}, "deleted": {deleteIt, "not found"}} {
		t.Run(name, func(t *testing.T) {
			for _, tag := range bothTags {
				r, modelLock := localRig(t)
				require.ErrorContains(t, r.duringTheModelWait(t, modelLock, tag, tc.change), tc.want)
				assert.Zero(t, r.gen.calls.Load(), "%s: nothing is sent", tag)
				assert.False(t, r.waits(t, tag))
				assert.Zero(t, r.recapRows(t))
			}
		})
	}
	t.Run("edited", func(t *testing.T) {
		for _, tag := range bothTags {
			r, modelLock := localRig(t)
			require.NoError(t, r.duringTheModelWait(t, modelLock, tag, editIt))
			assert.EqualValues(t, 1, r.gen.calls.Load())
			assert.Contains(t, r.gen.user, "we cut the budget", "%s is made from the new text", tag)
			assert.NotEmpty(t, r.result(t, tag))
		}
	})
}

// A pass that queued for the model would hold the recording's lock, and with
// it the owner's button, behind background work.
func TestRetryWaiting_DoesNotQueueForTheModel(t *testing.T) {
	r, modelLock := localRig(t)
	unlock, err := fsutil.LockFile(context.Background(), modelLock)
	require.NoError(t, err)
	defer unlock()
	ctx, cancel := context.WithCancel(daemonCtx)
	defer time.AfterFunc(5*time.Second, cancel).Stop()
	wait := localonly.AsWait(r.pipe.RetryWaiting(ctx, prompts.MeetingRecap, r.id))
	require.NotNil(t, wait)
	assert.Equal(t, localonly.Busy, wait.Reason)
	assert.True(t, r.waits(t, prompts.MeetingRecap))
}

func TestGenerateAndStore_WithoutALockFolder(t *testing.T) {
	forBothTags(t, func(t *testing.T, r *savedRig, tag string) {
		require.NoError(t, os.MkdirAll(r.pipe.cfg.WorkspaceDir(), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(r.pipe.cfg.WorkspaceDir(), generationLockDir), nil, 0o600))

		require.Error(t, r.pipe.RetryWaiting(daemonCtx, tag, r.id))
		assert.Zero(t, r.gen.calls.Load(), "background work comes back later")
		assert.True(t, r.waits(t, tag))

		require.NoError(t, r.press(tag), "the lock only prevents a second result")
		assert.NotEmpty(t, r.result(t, tag))
	})
}

// slowCloud is a cloud generator whose calls run into the daemon's cap.
func (r *savedRig) slowCloud() *Pipeline {
	r.gen.local = false
	r.gen.on = func() error {
		time.Sleep(20 * time.Millisecond)
		return errors.New("signal: killed")
	}
	return New(r.db, r.pipe.cfg, digest.WithCallTimeout(r.gen, time.Millisecond), nil)
}

// A cloud call that never ends in time is paid for each time, so three such
// calls are all the daemon makes by itself.
func TestRetryWaiting_TheThirdCloudTimeoutIsTheLast(t *testing.T) {
	forBothTags(t, func(t *testing.T, r *savedRig, tag string) {
		capped := r.slowCloud()
		for try := 1; try <= 3; try++ {
			assert.True(t, r.waits(t, tag), "before try %d", try)
			err := capped.RetryWaiting(daemonCtx, tag, r.id)
			require.ErrorIs(t, err, context.DeadlineExceeded)
			assert.True(t, StopsPass(err), "the pass has no time left")
		}
		assert.False(t, r.waits(t, tag))
		assert.Equal(t, 3, r.skipped(t, tag))

		r.gen.on = nil
		require.NoError(t, r.press(tag), "the owner can still ask for it")
		assert.NotEmpty(t, r.result(t, tag))
	})
}

func TestRetryWaiting_ASuccessForgetsTheTimeouts(t *testing.T) {
	forBothTags(t, func(t *testing.T, r *savedRig, tag string) {
		require.Error(t, r.slowCloud().RetryWaiting(daemonCtx, tag, r.id))
		failing, err := r.db.LocalFailing(tag)
		require.NoError(t, err)
		assert.Len(t, failing, 1)

		r.gen.on = nil
		require.NoError(t, r.pipe.RetryWaiting(daemonCtx, tag, r.id))
		failing, err = r.db.LocalFailing(tag)
		require.NoError(t, err)
		assert.Empty(t, failing)
	})
}

// The local model costs nothing, and a slow day is no fault of the recording.
func TestRetryWaiting_ALocalTimeoutIsNeverFinal(t *testing.T) {
	forBothTags(t, func(t *testing.T, r *savedRig, tag string) {
		r.gen.on = func() error { return &localonly.ItemError{Kind: localonly.TimedOut, Sent: true} }
		for range 5 {
			require.Error(t, r.pipe.RetryWaiting(daemonCtx, tag, r.id))
		}
		assert.True(t, r.waits(t, tag))
		assert.Equal(t, -1, r.skipped(t, tag))
	})
}

func TestRetryWaiting_ATimeoutOfAClosedRecordingLeavesNoRow(t *testing.T) {
	for _, local := range []bool{true, false} {
		t.Run(fmt.Sprintf("local=%v", local), func(t *testing.T) {
			forBothTags(t, func(t *testing.T, r *savedRig, tag string) {
				pipe := r.pipe
				timeOut := func() error { return &localonly.ItemError{Kind: localonly.TimedOut, Sent: true} }
				if !local {
					pipe = r.slowCloud()
					timeOut = r.gen.on
				}
				r.gen.on = func() error {
					require.NoError(t, turnPrivate(r))
					return timeOut()
				}
				require.Error(t, pipe.RetryWaiting(daemonCtx, tag, r.id))
				var rows int
				require.NoError(t, r.db.QueryRow(`SELECT COUNT(*) FROM ai_local_state`).Scan(&rows))
				assert.Zero(t, rows)
			})
		})
	}
}

// How a call ended decides whether it is paid for again: when that cannot be
// written, no other call is made.
func TestRetryWaiting_AnOutcomeThatCannotBeWrittenEndsThePass(t *testing.T) {
	forBothTags(t, func(t *testing.T, r *savedRig, tag string) {
		_, err := r.db.Exec(`CREATE TRIGGER full BEFORE DELETE ON ai_local_state
			BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
		require.NoError(t, err)
		r.gen.local = false
		r.gen.on = func() error { return errors.New("broken") }
		err = r.pipe.RetryWaiting(daemonCtx, tag, r.id)
		require.ErrorContains(t, err, "broken")
		require.ErrorContains(t, err, "disk full")
		assert.True(t, StopsPass(err))
	})
}

func TestGenerateAndStore_ARunThatCannotBeRecorded(t *testing.T) {
	forBothTags(t, func(t *testing.T, r *savedRig, tag string) {
		_, err := r.db.Exec(`CREATE TRIGGER full BEFORE INSERT ON pipeline_runs
			BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
		require.NoError(t, err)
		err = r.pipe.RetryWaiting(daemonCtx, tag, r.id)
		require.ErrorContains(t, err, "disk full")
		assert.True(t, StopsPass(err))
		assert.Zero(t, r.gen.calls.Load(), "the result could not be stored either")
		assert.True(t, r.waits(t, tag))

		require.NoError(t, r.press(tag), "the owner's action goes on")
		assert.NotEmpty(t, r.result(t, tag))
	})
}
