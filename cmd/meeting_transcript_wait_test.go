package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aiconsent"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/localonly"
	"watchtower/internal/meeting"
	"watchtower/internal/policy/policytest"
	"watchtower/internal/prompts"
	"watchtower/internal/sessions"
)

// saveRecording runs `transcript save --stdin` with segments and returns its
// envelope.
func saveRecording(t *testing.T, text string, flags ...string) map[string]any {
	t.Helper()
	stdin, err := json.Marshal(map[string]any{"transcript": "[A] " + text,
		"segments": []map[string]any{{"idx": 0, "start_sec": 0, "end_sec": 60, "speaker": "A", "text": text}}})
	require.NoError(t, err)
	// Another test may have left its writers and flags on the command.
	transcriptSaveCmd.SetOut(nil)
	transcriptSaveCmd.SetErr(nil)
	resetSetFlags(transcriptSaveCmd)
	args := append([]string{"meeting-prep", "transcript", "save", "--stdin"}, flags...)
	code, stdout, stderr := execKeyCLI(t, []*cobra.Command{transcriptSaveCmd}, string(stdin), args...)
	require.Equal(t, 0, code, stderr)
	env := rawEnvelope(t, []byte(stdout))
	require.Equal(t, true, env["segments_ok"], env["segments_error"])
	return env
}

var longMeeting = strings.TrimSpace(strings.Repeat("we agreed the budget. ", 30))

func waitingItems(t *testing.T, d *db.DB, tag string) []string {
	t.Helper()
	rows, err := d.LocalWaiting(tag)
	require.NoError(t, err)
	items := []string{}
	for _, r := range rows {
		items = append(items, r.Item)
	}
	return items
}

func (w *waitCLI) cloudCalls(t *testing.T) int {
	t.Helper()
	calls, err := os.ReadFile(w.cloudMark)
	if !os.IsNotExist(err) {
		require.NoError(t, err)
	}
	return strings.Count(string(calls), "called")
}

func TestTranscriptSave_AutoWaitsForTheLocalModel(t *testing.T) {
	w := newWaitCLI(t)
	env := saveRecording(t, longMeeting, "--auto")

	assert.Equal(t, false, env["recap_ok"])
	assert.Equal(t, localDown, env["recap_error"])
	assert.Equal(t, true, env["recap_waiting"])
	assert.Equal(t, false, env["chapters_ok"])
	assert.Equal(t, localDown, env["chapters_error"])
	assert.Equal(t, true, env["chapters_waiting"])
	assert.NotContains(t, env, "recap_skipped")
	id := int64(env["transcript_id"].(float64))
	tr, err := w.d.GetMeetingTranscript(id)
	require.NoError(t, err)
	require.NotNil(t, tr, "the recording is saved")
	assert.Equal(t, []string{fmt.Sprint(id)}, waitingItems(t, w.d, prompts.MeetingRecap))
	assert.Equal(t, []string{fmt.Sprint(id)}, waitingItems(t, w.d, prompts.MeetingChapters))
	assert.Zero(t, w.cloudCalls(t))
}

func TestTranscriptSave_WithoutAutoLeavesNoRow(t *testing.T) {
	w := newWaitCLI(t)
	env := saveRecording(t, longMeeting)
	assert.Equal(t, localDown, env["recap_error"])
	assert.Equal(t, localDown, env["chapters_error"])
	assert.NotContains(t, env, "recap_waiting")
	assert.NotContains(t, env, "chapters_waiting")
	assert.Zero(t, allTableCounts(t, w.d)["ai_local_state"])
	assert.Zero(t, w.cloudCalls(t))
}

func TestTranscriptSave_AutoPrivateOrShortLeavesNoRow(t *testing.T) {
	for name, save := range map[string]func(*testing.T) map[string]any{
		"private": func(t *testing.T) map[string]any { return saveRecording(t, longMeeting, "--auto", "--private") },
		"short":   func(t *testing.T) map[string]any { return saveRecording(t, "bye", "--auto") },
	} {
		t.Run(name, func(t *testing.T) {
			w := newWaitCLI(t)
			env := save(t)
			assert.Equal(t, true, env["recap_skipped"])
			assert.NotContains(t, env, "recap_waiting")
			assert.NotContains(t, env, "chapters_waiting")
			assert.Zero(t, allTableCounts(t, w.d)["ai_local_state"])
		})
	}
}

// With nothing ticked --auto changes nothing: the recap, then the chapters.
func TestTranscriptSave_AutoWithNothingTicked(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	envelopes := map[bool]map[string]any{}
	for _, auto := range []bool{false, true} {
		gen := &transcriptMockGen{responses: []string{transcriptMockRecapJSON, savedChapters}}
		stubTranscriptGenerator(t, gen)
		flags := []string{"--title", "Sync"}
		if auto {
			flags = append(flags, "--auto")
		}
		envelopes[auto] = saveRecording(t, longMeeting, flags...)
		assert.Equal(t, 2, gen.calls)
		assert.Equal(t, true, envelopes[auto]["recap_ok"])
		assert.Equal(t, true, envelopes[auto]["chapters_ok"], "the second reply is the chapters'")
		delete(envelopes[auto], "transcript_id")
	}
	assert.Equal(t, envelopes[false], envelopes[true])
}

const savedChapters = `{"overall_summary":"o","chapters":[{"title":"Budget","start_sec":0,"end_sec":60,"participants":["A"],"summary":"s","decisions":[],"action_items":[],"open_questions":[]}]}`

// An ordinary failure is not a wait, and a wait that comes up after the recap
// holds up the chapters alone.
func TestTranscriptSave_AutoTellsAWaitFromAFailure(t *testing.T) {
	for name, tc := range map[string]struct {
		gen              func(tag string) (string, error)
		recap, chapters  []string // waiting items
		recapWaiting, ok bool
	}{
		"broken reply": {gen: func(string) (string, error) { return "not json", nil }, recap: []string{}, chapters: []string{}},
		"too long": {gen: func(string) (string, error) { return "", &localonly.ItemError{Kind: localonly.TooLong} },
			recap: []string{}, chapters: []string{}},
		"unplugged after the recap": {gen: func(tag string) (string, error) {
			if tag == prompts.MeetingChapters {
				return "", &localonly.Waiting{Reason: localonly.OnBattery}
			}
			return transcriptMockRecapJSON, nil
		}, recap: []string{}, chapters: []string{"1"}, ok: true},
		"the chapters ran out of time": {gen: func(tag string) (string, error) {
			if tag == prompts.MeetingChapters {
				return "", &localonly.ItemError{Kind: localonly.TimedOut, Sent: true}
			}
			return transcriptMockRecapJSON, nil
		}, recap: []string{}, chapters: []string{"1"}, ok: true},
	} {
		t.Run(name, func(t *testing.T) {
			cleanup := setupWatchTestEnv(t)
			defer cleanup()
			stubTranscriptGenerator(t, genFunc(tc.gen))
			env := saveRecording(t, longMeeting, "--auto")
			assert.Equal(t, tc.ok, env["recap_ok"])
			assert.NotContains(t, env, "recap_waiting")
			d, err := openDBFromConfig()
			require.NoError(t, err)
			defer d.Close()
			assert.Equal(t, tc.recap, waitingItems(t, d, prompts.MeetingRecap))
			assert.Equal(t, tc.chapters, waitingItems(t, d, prompts.MeetingChapters))
			assert.Equal(t, len(tc.chapters) > 0, env["chapters_waiting"] == true, "the key follows the row")
			if name == "too long" { // the Desktop's notification finds it by this text
				text := (&localonly.ItemError{Kind: localonly.TooLong}).Error()
				assert.Contains(t, env["recap_error"], text)
				assert.Contains(t, env["chapters_error"], text)
			}
		})
	}
}

// The chapters were not tried, so they do not rest for a day with the recap.
func TestTranscriptSave_AutoARecapsTimeoutIsNotTheChapters(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	stubTranscriptGenerator(t, localGen{func(string) (string, error) {
		return "", &localonly.ItemError{Kind: localonly.TimedOut, Sent: true}
	}})
	env := saveRecording(t, longMeeting, "--auto")
	assert.Equal(t, true, env["recap_waiting"])
	assert.Equal(t, true, env["chapters_waiting"])
	d, err := openDBFromConfig()
	require.NoError(t, err)
	defer d.Close()
	assert.Len(t, waitingItems(t, d, prompts.MeetingChapters), 1)
	for tag, tried := range map[string]int{prompts.MeetingRecap: 1, prompts.MeetingChapters: 0} {
		items, err := d.LocalFailing(tag)
		require.NoError(t, err)
		assert.Len(t, items, tried, tag)
	}
}

// genFunc answers a call by its tag.
type genFunc func(tag string) (string, error)

func (f genFunc) Generate(ctx context.Context, _, _, _ string) (string, *digest.Usage, string, error) {
	tag, _ := digest.SourceFromContext(ctx)
	text, err := f(tag)
	return text, nil, "", err
}

// localGen is a generator whose calls stay on this Mac.
type localGen struct{ genFunc }

func (localGen) StaysLocal(context.Context) bool { return true }

// A restart in the middle of a local call must leave rows for the daemon.
func TestTranscriptSave_AutoWritesTheRowsBeforeTheCall(t *testing.T) {
	for _, auto := range []bool{true, false} {
		cleanup := setupWatchTestEnv(t)
		defer cleanup()
		during := -1
		stubTranscriptGenerator(t, localGen{func(tag string) (string, error) {
			if tag == prompts.MeetingChapters {
				return savedChapters, nil
			}
			d, err := openDBFromConfig()
			require.NoError(t, err)
			defer d.Close()
			during = allTableCounts(t, d)["ai_local_state"]
			return transcriptMockRecapJSON, nil
		}})
		flags, want := []string{}, 0
		if auto {
			flags, want = []string{"--auto"}, 2
		}
		env := saveRecording(t, longMeeting, flags...)
		assert.Equal(t, want, during, "auto=%v", auto)
		assert.Equal(t, true, env["recap_ok"])
		assert.Equal(t, true, env["chapters_ok"])
		assert.NotContains(t, env, "recap_waiting")
		assert.NotContains(t, env, "chapters_waiting")
		d, err := openDBFromConfig()
		require.NoError(t, err)
		assert.Zero(t, allTableCounts(t, d)["ai_local_state"], "the results took the rows with them")
		require.NoError(t, d.Close())
	}
}

// The daemon's cloud calls queue for a worker: the leaf asks again after it.
func TestPolicyCheckedGenerator_AsksTheSendCheck(t *testing.T) {
	policytest.Set(t, nil)
	inner := &countingGenerator{}
	closed := errors.New("closed")
	ctx := digest.WithSendCheck(aiconsent.WithOwnerStarted(context.Background()), func() error { return closed })
	_, _, _, err := policyCheckedGenerator{inner: inner, provider: "claude"}.Generate(ctx, "", "", "")
	require.ErrorIs(t, err, closed)
	assert.Zero(t, inner.calls)
}

// With the fallback between providers on, the daemon's cap is the route's own
// deadline. A recap that always runs into it is paid for three times.
func TestDaemonRoute_TheThirdTimeoutOfARecapIsTheLast(t *testing.T) {
	w := newWaitCLI(t)
	id := int64(saveRecording(t, longMeeting, "--auto")["transcript_id"].(float64))
	require.True(t, aiLocalSet(t, "--enabled=false", "--confirm-waiting", "2").Saved)
	cfg, err := config.Load(flagConfig)
	require.NoError(t, err)
	cfg.AI.Fallback = config.AIFallbackConfig{Enabled: true, Provider: "codex"}
	// exec: the cap kills the process it started, with no child left behind.
	require.NoError(t, os.WriteFile(cfg.ClaudePath, []byte("#!/bin/sh\necho called >> '"+w.cloudMark+"'\nexec sleep 30\n"), 0o700))
	pool := sessions.NewSessionPool(1)
	t.Cleanup(pool.Close)
	pipe := meeting.New(w.d, cfg, routedGenerator(cfg, notRouted{t}, pool, 2*time.Second), nil)
	ctx := aiconsent.WithAdmitted(context.Background(), "phase:test")
	for try := 1; try <= 3; try++ {
		assert.Len(t, waitingItems(t, w.d, prompts.MeetingRecap), 1, "before try %d", try)
		require.ErrorIs(t, pipe.RetryWaiting(ctx, prompts.MeetingRecap, id), context.DeadlineExceeded)
	}
	assert.Equal(t, 3, w.cloudCalls(t))
	assert.Empty(t, waitingItems(t, w.d, prompts.MeetingRecap))
	var why int
	require.NoError(t, w.d.QueryRow(`SELECT attempts FROM ai_local_state WHERE kind = 'skipped' AND tag = ?`, prompts.MeetingRecap).Scan(&why))
	assert.Equal(t, db.TranscriptNoAnswer, why)
}

// notRouted is the generator a routed call must not use.
type notRouted struct{ t *testing.T }

func (g notRouted) Generate(context.Context, string, string, string) (string, *digest.Usage, string, error) {
	g.t.Error("the call was not routed")
	return "", nil, "", errors.New("not routed")
}

// The settings ask before a recap that really waits goes to the cloud, and
// after the owner's yes it is made there.
func TestTranscriptSave_WaitingRecapIsAskedAboutBeforeTheCloud(t *testing.T) {
	for name, args := range map[string][]string{
		"switch off":       {"--enabled=false"},
		"meetings removed": {"--remove-source", "meetings"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWaitCLI(t)
			id := int64(saveRecording(t, longMeeting, "--auto")["transcript_id"].(float64))

			st := aiLocalStatus(t)
			assert.NotEmpty(t, st.WaitingSince)
			assert.Contains(t, st.Text, "work has been waiting since")

			got := aiLocalSet(t, args...)
			assert.True(t, got.NeedsConfirmation)
			assert.Equal(t, 2, got.Waiting, "the recap and the chapters")
			require.True(t, aiLocalSet(t, append(args, "--confirm-waiting", "2")...).Saved)

			cfg, err := config.Load(flagConfig)
			require.NoError(t, err)
			pipe := meeting.New(w.d, cfg, cliGenerator(cfg), nil)
			ctx := aiconsent.WithAdmitted(context.Background(), "phase:test")
			w.cloudSays(t, transcriptMockRecapJSON)
			require.NoError(t, pipe.RetryWaiting(ctx, prompts.MeetingRecap, id))
			w.cloudSays(t, savedChapters)
			require.NoError(t, pipe.RetryWaiting(ctx, prompts.MeetingChapters, id))
			assert.Equal(t, 2, w.cloudCalls(t))
			tr, err := w.d.GetMeetingTranscript(id)
			require.NoError(t, err)
			assert.True(t, tr.SummaryJSON.Valid)
			assert.True(t, tr.ChaptersJSON.Valid)
			assert.Empty(t, aiLocalStatus(t).WaitingSince)
		})
	}
}
