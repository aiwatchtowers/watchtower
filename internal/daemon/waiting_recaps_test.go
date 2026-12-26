package daemon

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/localonly"
	"watchtower/internal/meeting"
	"watchtower/internal/prompts"
)

var waitingMeetingTags = []string{prompts.MeetingRecap, prompts.MeetingChapters}

var waitingReplies = map[string]string{
	prompts.MeetingRecap:    `{"summary":"agreed","key_decisions":[],"action_items":[],"open_questions":[]}`,
	prompts.MeetingChapters: `{"overall_summary":"o","chapters":[{"title":"Budget","start_sec":0,"end_sec":60,"participants":["A"],"summary":"s","decisions":[],"action_items":[],"open_questions":[]}]}`,
}

// seedWaitingRecording is a saved recording whose recap and chapters wait.
func seedWaitingRecording(t *testing.T, database *db.DB, since time.Time) int64 {
	t.Helper()
	id, err := database.InsertMeetingTranscript(db.MeetingTranscript{Title: "Sync", TranscriptText: "we agreed the budget",
		SegmentsJSON: sql.NullString{Valid: true, String: `[{"idx":0,"start_sec":0,"end_sec":60,"speaker":"A","text":"we agreed the budget"}]`}})
	require.NoError(t, err)
	for _, tag := range waitingMeetingTags {
		require.NoError(t, database.MarkLocalWaiting(tag, strconv.FormatInt(id, 10), since))
	}
	return id
}

func waitingRecapsDaemon(t *testing.T, fc *fakeConsent, gen *tagGenerator) (*Daemon, *db.DB) {
	t.Helper()
	d, database, _, _ := newConsentCycleDaemon(t, fc)
	d.SetMeetingPipeline(meeting.New(database, d.config, gen, d.logger))
	return d, database
}

func meetingWaits(t *testing.T, database *db.DB) int {
	t.Helper()
	n := 0
	for _, tag := range waitingMeetingTags {
		rows, err := database.LocalWaiting(tag)
		require.NoError(t, err)
		n += len(rows)
	}
	return n
}

func TestWaitingRecaps_MadeOnceWhenTheModelIsBack(t *testing.T) {
	gen := &tagGenerator{reply: waitingReplies, err: map[string]error{
		prompts.MeetingRecap: errServerDown, prompts.MeetingChapters: errServerDown}}
	d, database := waitingRecapsDaemon(t, newFakeConsent(consentAllowed), gen)
	id := seedWaitingRecording(t, database, time.Now())
	seedWaitingRecording(t, database, time.Now())

	d.runSync(t.Context(), t.Context())
	assert.Equal(t, 4, meetingWaits(t, database))
	assert.Equal(t, 1, gen.calls[prompts.MeetingRecap], "one refusal speaks for the model")
	assert.Zero(t, gen.calls[prompts.MeetingChapters])

	gen.err = nil
	d.runSync(t.Context(), t.Context())
	d.runSync(t.Context(), t.Context())
	assert.Zero(t, meetingWaits(t, database))
	assert.Equal(t, 3, gen.calls[prompts.MeetingRecap])
	assert.Equal(t, 2, gen.calls[prompts.MeetingChapters])
	tr, err := database.GetMeetingTranscript(id)
	require.NoError(t, err)
	assert.Contains(t, tr.SummaryJSON.String, "agreed")
	assert.Contains(t, tr.ChaptersJSON.String, "Budget")
}

func TestBGAI01_PausedMakesNoWaitingRecap(t *testing.T) {
	gen := &tagGenerator{reply: waitingReplies}
	d, database := waitingRecapsDaemon(t, newFakeConsent(consentPausedByOwner), gen)
	seedWaitingRecording(t, database, time.Now())
	d.runSync(t.Context(), t.Context())
	assert.Empty(t, gen.calls)
	assert.Equal(t, 2, meetingWaits(t, database))
	assert.Zero(t, countPipelineRuns(t, database, "meeting_transcript"))
}

// One recording's failure does not hold up the next, and the one that has
// waited longest goes first.
func TestWaitingRecaps_AFailureDoesNotHoldUpTheRest(t *testing.T) {
	for name, failure := range map[string]error{
		"too long": &localonly.ItemError{Kind: localonly.TooLong}, "ordinary error": errors.New("broken"),
	} {
		t.Run(name, func(t *testing.T) {
			gen := &tagGenerator{reply: waitingReplies, err: map[string]error{prompts.MeetingRecap: failure}}
			d, database := waitingRecapsDaemon(t, newFakeConsent(consentAllowed), gen)
			seedWaitingRecording(t, database, time.Now())
			seedWaitingRecording(t, database, time.Now().Add(-time.Hour))
			d.phaseWaitingRecaps(asBackground())
			assert.Equal(t, 2, gen.calls[prompts.MeetingRecap])
			assert.Equal(t, 2, gen.calls[prompts.MeetingChapters])
			assert.Zero(t, meetingWaits(t, database), "too long is final, and the cloud model gets one try")
		})
	}
}

func TestWaitingRecaps_ARowWithoutARecordingGoes(t *testing.T) {
	gen := &tagGenerator{reply: waitingReplies}
	d, database := waitingRecapsDaemon(t, newFakeConsent(consentAllowed), gen)
	for _, item := range []string{"404", "", "x"} {
		require.NoError(t, database.MarkLocalWaiting(prompts.MeetingRecap, item, time.Now()))
	}
	d.phaseWaitingRecaps(asBackground())
	assert.Empty(t, gen.calls)
	assert.Zero(t, meetingWaits(t, database))
}

func TestWaitingRecaps_BudgetEndsThePass(t *testing.T) {
	gen := &tagGenerator{reply: waitingReplies}
	d, database := waitingRecapsDaemon(t, newFakeConsent(consentAllowed), gen)
	seedWaitingRecording(t, database, time.Now())
	old := waitingRecapsBudget
	waitingRecapsBudget = 0
	t.Cleanup(func() { waitingRecapsBudget = old })
	d.phaseWaitingRecaps(asBackground())
	assert.Empty(t, gen.calls)
	assert.Equal(t, 2, meetingWaits(t, database))
}

// A provider that serves nobody says nothing about a recording: with Meetings
// unticked, one offline cycle must not drop the rows.
func TestWaitingRecaps_AnUnreachableProviderKeepsEveryRow(t *testing.T) {
	gen := &tagGenerator{reply: waitingReplies, err: map[string]error{
		prompts.MeetingRecap: digest.WithCause(errors.New("connection refused"), digest.ErrAICall)}}
	d, database := waitingRecapsDaemon(t, newFakeConsent(consentAllowed), gen)
	seedWaitingRecording(t, database, time.Now())
	seedWaitingRecording(t, database, time.Now())
	d.phaseWaitingRecaps(asBackground())
	assert.Equal(t, map[string]int{prompts.MeetingRecap: 1}, gen.calls, "one failure ends the pass")
	assert.Equal(t, 4, meetingWaits(t, database))
}

// slowOnce times out on the one recording whose text holds "endless", after
// more time than a pass has: on the local model with err, in the cloud at the
// cap on its calls.
type slowOnce struct {
	tagGenerator
	local bool
	err   error
	slow  int
}

func (g *slowOnce) StaysLocal(context.Context) bool { return g.local }

func (g *slowOnce) Generate(ctx context.Context, system, user, session string) (string, *digest.Usage, string, error) {
	if !strings.Contains(user, "endless") {
		return g.tagGenerator.Generate(ctx, system, user, session)
	}
	g.slow++
	if !g.local {
		if err := digest.CheckSend(ctx); err != nil { // as cmd's generators
			return "", nil, "", err
		}
		<-ctx.Done()
		return "", nil, "", ctx.Err()
	}
	time.Sleep(2 * waitingRecapsBudget)
	return "", nil, "", g.err
}

// slowDaemon has one recording that times out, waiting longest, and a good
// one. A pass has time for one timeout.
func slowDaemon(t *testing.T, gen *slowOnce) (d *Daemon, database *db.DB, good int64) {
	t.Helper()
	old := waitingRecapsBudget
	waitingRecapsBudget = 20 * time.Millisecond
	t.Cleanup(func() { waitingRecapsBudget = old })
	gen.reply = waitingReplies
	d, database = waitingRecapsDaemon(t, newFakeConsent(consentAllowed), nil)
	// The cap is far above a good call's time, also on a loaded machine.
	d.SetMeetingPipeline(meeting.New(database, d.config, digest.WithCallTimeout(gen, 500*time.Millisecond), d.logger))
	slow := seedWaitingRecording(t, database, time.Now().Add(-time.Hour))
	_, err := database.Exec(`UPDATE meeting_transcripts SET transcript_text = 'endless',
		segments_json = replace(segments_json, 'we agreed the budget', 'endless') WHERE id = ?`, slow)
	require.NoError(t, err)
	return d, database, seedWaitingRecording(t, database, time.Now())
}

func passes(d *Daemon, n int) {
	for range n {
		d.phaseWaitingRecaps(asBackground())
	}
}

func requireMade(t *testing.T, database *db.DB, id int64) {
	t.Helper()
	tr, err := database.GetMeetingTranscript(id)
	require.NoError(t, err)
	require.Contains(t, tr.SummaryJSON.String, "agreed")
	require.Contains(t, tr.ChaptersJSON.String, "Budget")
}

// A recording that times out each time uses up a whole pass, so the next pass
// begins with another one.
func TestWaitingRecaps_ACloudTimeoutDoesNotBlockTheQueue(t *testing.T) {
	gen := &slowOnce{}
	d, database, good := slowDaemon(t, gen)
	passes(d, 4)
	requireMade(t, database, good)
	passes(d, 5)
	assert.Equal(t, 6, gen.slow, "three paid calls for each result")
	assert.Zero(t, meetingWaits(t, database))
}

// The local model would be busy for ten minutes of every cycle, for good, so
// such a recording is tried once a day.
func TestWaitingRecaps_ALocalTimeoutRestsForADay(t *testing.T) {
	for name, err := range map[string]error{
		"timed out": &localonly.ItemError{Kind: localonly.TimedOut, Sent: true},
		// The check after the timeout got no answer either.
		"hung": &localonly.Waiting{Reason: localonly.ServerDown, Sent: true, Cause: context.DeadlineExceeded},
	} {
		t.Run(name, func(t *testing.T) {
			gen := &slowOnce{local: true, err: err}
			d, database, good := slowDaemon(t, gen)
			passes(d, 6)
			requireMade(t, database, good)
			assert.Equal(t, 2, gen.slow, "its recap and its chapters, once each")
			assert.Equal(t, 2, meetingWaits(t, database))

			_, err := database.Exec(`UPDATE ai_local_state SET at = ? WHERE kind = 'failing'`,
				time.Now().Add(-25*time.Hour).UTC().Format(time.RFC3339))
			require.NoError(t, err)
			passes(d, 3)
			assert.Equal(t, 4, gen.slow, "a day later it is tried again")

			gen.local = false
			passes(d, 1)
			assert.Equal(t, 5, gen.slow, "with Meetings unticked it goes to the cloud at once")
		})
	}
}

// A connection dropped during the call is mostly a restart of the server. It
// costs the recording no day, but the next pass begins with another one: the
// recording may be what brings the server down.
func TestWaitingRecaps_ADroppedConnectionOnlyGoesLast(t *testing.T) {
	gen := &slowOnce{local: true, err: &localonly.Waiting{Reason: localonly.ServerDown, Sent: true, Cause: errors.New("EOF")}}
	d, database, good := slowDaemon(t, gen)
	passes(d, 4)
	requireMade(t, database, good)
	before := gen.slow
	passes(d, 2)
	assert.Equal(t, before+2, gen.slow)
	assert.Equal(t, 2, meetingWaits(t, database))
}
