package cmd

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/llmusage"
	"watchtower/internal/meeting"
)

// transcriptMockGen is a mock digest.Generator for transcript CLI tests.
type transcriptMockGen struct {
	response        string
	responses       []string
	err             error
	lastUserMessage string
	calls           int
}

func (m *transcriptMockGen) Generate(_ context.Context, _, userMessage, _ string) (string, *digest.Usage, string, error) {
	m.calls++
	m.lastUserMessage = userMessage
	if m.err != nil {
		return "", nil, "", m.err
	}
	out := m.response
	if len(m.responses) > 0 {
		out = m.responses[0]
		m.responses = m.responses[1:]
	}
	return out, &digest.Usage{Tokens: llmusage.Tokens{Input: 10, Output: 5, CacheRead: 10}}, "s1", nil
}

const transcriptMockRecapJSON = `{"summary":"s","key_decisions":["d"],"action_items":[],"open_questions":[]}`

// stubTranscriptGenerator swaps the generator factory seam for the test's
// duration.
func stubTranscriptGenerator(t *testing.T, gen digest.Generator) {
	t.Helper()
	old := transcriptGeneratorFactory
	t.Cleanup(func() { transcriptGeneratorFactory = old })
	transcriptGeneratorFactory = func(*config.Config) digest.Generator { return gen }
}

// resetTranscriptFlags restores the transcript command flag vars after a test.
func resetTranscriptFlags(t *testing.T) {
	t.Helper()
	t.Cleanup(func() {
		transcriptSaveFlagFile = ""
		transcriptSaveFlagSegments = ""
		transcriptSaveFlagSpeakers = ""
		transcriptSaveFlagAudio = ""
		transcriptSaveFlagEventID = ""
		transcriptSaveFlagTitle = ""
		transcriptSaveFlagLangStats = ""
		transcriptSaveFlagDuration = 0
		transcriptSaveFlagStdin = false
		transcriptListFlagEventID = ""
		transcriptFollowupChapter = -1
		transcriptSaveFlagPrivate = false
		transcriptSaveFlagAuto = false
		transcriptExportFlagFormat = ""
		transcriptExportFlagOutput = ""
	})
	transcriptSaveFlagFile = ""
	transcriptSaveFlagSegments = ""
	transcriptSaveFlagSpeakers = ""
	transcriptSaveFlagAudio = ""
	transcriptSaveFlagEventID = ""
	transcriptSaveFlagTitle = ""
	transcriptSaveFlagLangStats = ""
	transcriptSaveFlagDuration = 0
	transcriptSaveFlagStdin = false
	transcriptListFlagEventID = ""
	transcriptFollowupChapter = -1
	transcriptSaveFlagPrivate = false
	transcriptSaveFlagAuto = false
	transcriptExportFlagFormat = ""
	transcriptExportFlagOutput = ""
}

// writeTranscriptFile writes content into a temp transcript file and returns its path.
func writeTranscriptFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "transcript.txt")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

// transcriptEnvelope mirrors the frozen stdout contract consumed by the Swift
// TranscriptSaveService.
type transcriptEnvelope struct {
	TranscriptID  int64  `json:"transcript_id"`
	EventID       string `json:"event_id"`
	Title         string `json:"title"`
	RecapOK       bool   `json:"recap_ok"`
	RecapError    string `json:"recap_error"`
	RecapSkipped  bool   `json:"recap_skipped"`
	SegmentsOK    bool   `json:"segments_ok"`
	SegmentsError string `json:"segments_error"`
	SpeakersOK    bool   `json:"speakers_ok"`
	SpeakersError string `json:"speakers_error"`
}

// rawEnvelope decodes into a generic map so tests can assert a key's absence
// (json.Unmarshal into a struct can't distinguish "absent" from "zero value").
func rawEnvelope(t *testing.T, data []byte) map[string]any {
	t.Helper()
	var m map[string]any
	require.NoError(t, json.Unmarshal(data, &m))
	return m
}

func findPipelineRun(t *testing.T, database *db.DB, pipeline string) *db.PipelineRun {
	t.Helper()
	runs, err := database.GetPipelineRuns(20)
	require.NoError(t, err)
	for i := range runs {
		if runs[i].Pipeline == pipeline {
			return &runs[i]
		}
	}
	return nil
}

func TestTranscriptSaveRequiresFile(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)

	err := transcriptSaveCmd.RunE(transcriptSaveCmd, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--transcript-file")
}

func TestTranscriptSaveEmptyFileFails(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)

	transcriptSaveFlagFile = writeTranscriptFile(t, "   \n")

	err := transcriptSaveCmd.RunE(transcriptSaveCmd, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "empty")

	database, err := openDBFromConfig()
	require.NoError(t, err)
	defer database.Close()
	rows, err := database.ListMeetingTranscripts(db.MeetingTranscriptFilter{})
	require.NoError(t, err)
	assert.Empty(t, rows, "no transcript row must be inserted for an empty file")
}

func TestTranscriptSaveAdHocPersistsAndRecaps(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	stubTranscriptGenerator(t, &transcriptMockGen{response: transcriptMockRecapJSON})

	transcriptSaveFlagFile = writeTranscriptFile(t, "we agreed to ship v2 on friday, once QA signs off on the release candidate and the migration playbook has been reviewed by the on-call team for next week's rollout across every affected region and every downstream service owner has confirmed readiness")
	transcriptSaveFlagTitle = "Ad hoc"
	transcriptSaveFlagDuration = 60
	transcriptSaveFlagLangStats = `{"en":60}`

	var buf bytes.Buffer
	transcriptSaveCmd.SetOut(&buf)

	require.NoError(t, transcriptSaveCmd.RunE(transcriptSaveCmd, nil))

	var env transcriptEnvelope
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env))
	assert.Greater(t, env.TranscriptID, int64(0))
	assert.Equal(t, "Ad hoc", env.Title)
	assert.Equal(t, "", env.EventID)
	assert.True(t, env.RecapOK)
	assert.Equal(t, "", env.RecapError)

	database, err := openDBFromConfig()
	require.NoError(t, err)
	defer database.Close()

	rows, err := database.ListMeetingTranscripts(db.MeetingTranscriptFilter{})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, env.TranscriptID, rows[0].ID)
	assert.Equal(t, "Ad hoc", rows[0].Title)
	assert.Equal(t, 60, rows[0].DurationSec)
	assert.Equal(t, `{"en":60}`, rows[0].LangStats)
	require.True(t, rows[0].SummaryJSON.Valid, "ad-hoc recap must land in summary_json")
	assert.Contains(t, rows[0].SummaryJSON.String, `"summary":"s"`)

	run := findPipelineRun(t, database, "meeting_transcript")
	require.NotNil(t, run, "a meeting_transcript pipeline run must be recorded")
	assert.Equal(t, "done", run.Status)
}

func TestTranscriptSaveEventLinkedWritesMeetingRecaps(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	stubTranscriptGenerator(t, &transcriptMockGen{response: transcriptMockRecapJSON})

	database, err := openDBFromConfig()
	require.NoError(t, err)
	require.NoError(t, database.UpsertCalendar(0, db.CalendarCalendar{ID: "primary", Name: "Primary", IsPrimary: true, IsSelected: true}))
	require.NoError(t, database.UpsertCalendarEvent(db.CalendarEvent{
		ID:         "evt-1",
		CalendarID: "primary",
		Title:      "Weekly Sync",
		StartTime:  "2026-07-13T10:00:00Z",
		EndTime:    "2026-07-13T10:30:00Z",
	}))
	database.Close()

	transcriptText := "discussed roadmap; alice owns rollout, bob owns the migration scripts, and the whole team agreed to revisit the timeline once the staging environment reflects this week's schema changes across every affected service"
	transcriptSaveFlagFile = writeTranscriptFile(t, transcriptText)
	transcriptSaveFlagEventID = "evt-1"

	var buf bytes.Buffer
	transcriptSaveCmd.SetOut(&buf)

	require.NoError(t, transcriptSaveCmd.RunE(transcriptSaveCmd, nil))

	var env transcriptEnvelope
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env))
	assert.Equal(t, "evt-1", env.EventID)
	assert.Equal(t, "Weekly Sync", env.Title, "title should default to the event title")
	assert.True(t, env.RecapOK)

	database, err = openDBFromConfig()
	require.NoError(t, err)
	defer database.Close()

	recap, err := database.GetMeetingRecap("evt-1")
	require.NoError(t, err)
	require.NotNil(t, recap, "event-linked recap must land in meeting_recaps")
	assert.Equal(t, transcriptText, recap.SourceText)
	assert.Contains(t, recap.RecapJSON, `"summary":"s"`)

	tr, err := database.GetMeetingTranscript(env.TranscriptID)
	require.NoError(t, err)
	require.NotNil(t, tr)
	assert.False(t, tr.SummaryJSON.Valid, "event-linked transcript must NOT get summary_json")
}

func TestTranscriptSaveEventWithExistingRecapKeepsIt(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	stubTranscriptGenerator(t, &transcriptMockGen{response: transcriptMockRecapJSON})

	const existingRecapJSON = `{"summary":"manual recap","key_decisions":[],"action_items":[],"open_questions":[]}`
	const existingSourceText = "recap the user pasted earlier"

	database, err := openDBFromConfig()
	require.NoError(t, err)
	require.NoError(t, database.UpsertCalendar(0, db.CalendarCalendar{ID: "primary", Name: "Primary", IsPrimary: true, IsSelected: true}))
	require.NoError(t, database.UpsertCalendarEvent(db.CalendarEvent{
		ID:         "evt-recap",
		CalendarID: "primary",
		Title:      "Planning",
		StartTime:  "2026-07-13T11:00:00Z",
		EndTime:    "2026-07-13T11:30:00Z",
	}))
	require.NoError(t, database.UpsertMeetingRecap("evt-recap", existingSourceText, existingRecapJSON, 0))
	database.Close()

	transcriptSaveFlagFile = writeTranscriptFile(t, "transcript recorded after the pasted recap, covering the planning discussion in full so the automatic recap generator has enough material to work with this time instead of falling back to the calendar event's description")
	transcriptSaveFlagEventID = "evt-recap"

	var buf bytes.Buffer
	transcriptSaveCmd.SetOut(&buf)

	require.NoError(t, transcriptSaveCmd.RunE(transcriptSaveCmd, nil))

	var env transcriptEnvelope
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env))
	assert.True(t, env.RecapOK)
	assert.Equal(t, "evt-recap", env.EventID)

	database, err = openDBFromConfig()
	require.NoError(t, err)
	defer database.Close()

	// The pre-existing recap must be untouched (collision guard, mirrors
	// Swift MeetingTranscriptQueries.linkToEvent).
	recap, err := database.GetMeetingRecap("evt-recap")
	require.NoError(t, err)
	require.NotNil(t, recap)
	assert.Equal(t, existingRecapJSON, recap.RecapJSON, "existing recap_json must not be overwritten")
	assert.Equal(t, existingSourceText, recap.SourceText, "existing source_text must not be overwritten")

	// The generated recap lands in the transcript's own summary_json instead.
	tr, err := database.GetMeetingTranscript(env.TranscriptID)
	require.NoError(t, err)
	require.NotNil(t, tr)
	require.True(t, tr.SummaryJSON.Valid, "generated recap must land in summary_json when the event already has a recap")
	assert.Contains(t, tr.SummaryJSON.String, `"summary":"s"`)
}

// segmentsFixtureJSON renders to exactly "[Я] привет\n[Speaker 1] ответ" —
// the transcript text used by the segments save tests (the invariant
// transcript_text = render(segments) must hold at save time).
const segmentsFixtureJSON = `[
	{"idx":0,"start_sec":0,"end_sec":2.5,"speaker":"Я","text":"привет","deleted":false},
	{"idx":1,"start_sec":2.5,"end_sec":5,"speaker":"Speaker 1","text":"ответ","deleted":false}
]`

const segmentsFixtureText = "[Я] привет\n[Speaker 1] ответ"

// longSegmentsFixtureText/longSegmentsFixtureJSON are the segments-save
// fixtures for tests that need the recap/chapters generator actually
// invoked: segmentsFixtureText sits well under minRecapTranscriptChars, so
// tests exercising real recap/chapters generation need a longer transcript
// to clear the short-transcript skip gate. Same invariant as
// segmentsFixtureText: transcript_text = render(segments).
const longSegmentsFixtureText = "[Я] Привет, коллеги! Сегодня у нас важная встреча: обсудим дорожную карту продукта, распределим задачи между командами и подведём итоги прошлого спринта, чтобы точно понимать текущий статус проекта.\n[Speaker 1] Отлично, давайте начнём с обзора открытых вопросов и договоримся, кто берёт на себя следующие шаги."

const longSegmentsFixtureJSON = `[
	{"idx":0,"start_sec":0,"end_sec":8,"speaker":"Я","text":"Привет, коллеги! Сегодня у нас важная встреча: обсудим дорожную карту продукта, распределим задачи между командами и подведём итоги прошлого спринта, чтобы точно понимать текущий статус проекта.","deleted":false},
	{"idx":1,"start_sec":8,"end_sec":14,"speaker":"Speaker 1","text":"Отлично, давайте начнём с обзора открытых вопросов и договоримся, кто берёт на себя следующие шаги.","deleted":false}
]`

// writeSegmentsFile writes content into a temp segments file and returns its path.
func writeSegmentsFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "segments.json")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func TestTranscriptSaveWithSegmentsPersistsColumn(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	stubTranscriptGenerator(t, &transcriptMockGen{response: transcriptMockRecapJSON})

	transcriptSaveFlagFile = writeTranscriptFile(t, longSegmentsFixtureText)
	transcriptSaveFlagSegments = writeSegmentsFile(t, longSegmentsFixtureJSON)
	transcriptSaveFlagTitle = "With segments"

	var buf bytes.Buffer
	transcriptSaveCmd.SetOut(&buf)
	require.NoError(t, transcriptSaveCmd.RunE(transcriptSaveCmd, nil))

	var env transcriptEnvelope
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env))
	assert.True(t, env.RecapOK)
	assert.True(t, env.SegmentsOK, "a valid segments file must report segments_ok=true")
	assert.Equal(t, "", env.SegmentsError)

	database, err := openDBFromConfig()
	require.NoError(t, err)
	defer database.Close()
	tr, err := database.GetMeetingTranscript(env.TranscriptID)
	require.NoError(t, err)
	require.NotNil(t, tr)
	require.True(t, tr.SegmentsJSON.Valid, "segments_json must be persisted when --segments-file is valid")
	utterances, err := meeting.ParseTranscriptSegments([]byte(tr.SegmentsJSON.String))
	require.NoError(t, err)
	assert.Equal(t, tr.TranscriptText, meeting.RenderTranscriptSegments(utterances),
		"invariant: transcript_text = render(segments where !deleted)")
}

func TestTranscriptSaveWithoutSegmentsLeavesColumnNULL(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	stubTranscriptGenerator(t, &transcriptMockGen{response: transcriptMockRecapJSON})

	transcriptSaveFlagFile = writeTranscriptFile(t, "plain transcript, old caller")

	var buf bytes.Buffer
	transcriptSaveCmd.SetOut(&buf)
	require.NoError(t, transcriptSaveCmd.RunE(transcriptSaveCmd, nil))

	var env transcriptEnvelope
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env))
	assert.True(t, env.SegmentsOK, "no segments attempted → nothing dropped, segments_ok=true")
	assert.Equal(t, "", env.SegmentsError)

	database, err := openDBFromConfig()
	require.NoError(t, err)
	defer database.Close()
	tr, err := database.GetMeetingTranscript(env.TranscriptID)
	require.NoError(t, err)
	require.NotNil(t, tr)
	assert.False(t, tr.SegmentsJSON.Valid, "no --segments-file → NULL column, legacy behavior")
}

func TestTranscriptSaveMalformedSegmentsStillPersistsTranscript(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	stubTranscriptGenerator(t, &transcriptMockGen{response: transcriptMockRecapJSON})

	cases := map[string]string{
		"not json":        `{{{not json`,
		"empty array":     `[]`,
		"render mismatch": `[{"idx":0,"start_sec":0,"end_sec":1,"speaker":"Я","text":"другой текст","deleted":false}]`,
	}
	for name, payload := range cases {
		t.Run(name, func(t *testing.T) {
			resetTranscriptFlags(t)
			transcriptSaveFlagFile = writeTranscriptFile(t, segmentsFixtureText)
			transcriptSaveFlagSegments = writeSegmentsFile(t, payload)
			transcriptSaveFlagTitle = "Malformed " + name

			var out, errBuf bytes.Buffer
			transcriptSaveCmd.SetOut(&out)
			transcriptSaveCmd.SetErr(&errBuf)

			// Exit-0 envelope semantics preserved: the transcript row saved.
			require.NoError(t, transcriptSaveCmd.RunE(transcriptSaveCmd, nil))
			assert.Contains(t, errBuf.String(), "warning:", "a bad segments file must warn on stderr")

			var env transcriptEnvelope
			require.NoError(t, json.Unmarshal(out.Bytes(), &env))
			assert.Greater(t, env.TranscriptID, int64(0))
			assert.False(t, env.SegmentsOK, "a dropped segments file must be visible in the envelope, not stderr-only")
			assert.NotEmpty(t, env.SegmentsError, "segments_error must carry the drop reason")

			database, err := openDBFromConfig()
			require.NoError(t, err)
			defer database.Close()
			tr, err := database.GetMeetingTranscript(env.TranscriptID)
			require.NoError(t, err)
			require.NotNil(t, tr, "transcript must persist despite a bad segments file")
			assert.Equal(t, segmentsFixtureText, tr.TranscriptText)
			assert.False(t, tr.SegmentsJSON.Valid, "bad segments file → NULL column")
		})
	}
}

func TestTranscriptSaveMissingSegmentsFileStillPersistsTranscript(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	stubTranscriptGenerator(t, &transcriptMockGen{response: transcriptMockRecapJSON})

	transcriptSaveFlagFile = writeTranscriptFile(t, "text without segments")
	transcriptSaveFlagSegments = filepath.Join(t.TempDir(), "does-not-exist.json")

	var out, errBuf bytes.Buffer
	transcriptSaveCmd.SetOut(&out)
	transcriptSaveCmd.SetErr(&errBuf)

	require.NoError(t, transcriptSaveCmd.RunE(transcriptSaveCmd, nil))
	assert.Contains(t, errBuf.String(), "warning:")

	var env transcriptEnvelope
	require.NoError(t, json.Unmarshal(out.Bytes(), &env))
	assert.False(t, env.SegmentsOK, "an unreadable segments file counts as dropped")
	assert.Contains(t, env.SegmentsError, "reading segments file")

	database, err := openDBFromConfig()
	require.NoError(t, err)
	defer database.Close()
	tr, err := database.GetMeetingTranscript(env.TranscriptID)
	require.NoError(t, err)
	require.NotNil(t, tr)
	assert.False(t, tr.SegmentsJSON.Valid)
}

func TestTranscriptSaveRecapFailureStillPersists(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	stubTranscriptGenerator(t, &transcriptMockGen{err: errors.New("boom")})

	transcriptSaveFlagFile = writeTranscriptFile(t, "some transcript text that is long enough to clear the short-transcript skip gate so the recap generator actually gets invoked and can fail as this test expects it to, exercising the recap failure path end to end")
	transcriptSaveFlagTitle = "Failing recap"

	var buf bytes.Buffer
	transcriptSaveCmd.SetOut(&buf)

	// Recap failure must still exit 0 — the transcript row was persisted.
	require.NoError(t, transcriptSaveCmd.RunE(transcriptSaveCmd, nil))

	var env transcriptEnvelope
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env))
	assert.Greater(t, env.TranscriptID, int64(0))
	assert.False(t, env.RecapOK)
	assert.Contains(t, env.RecapError, "boom")

	database, err := openDBFromConfig()
	require.NoError(t, err)
	defer database.Close()

	tr, err := database.GetMeetingTranscript(env.TranscriptID)
	require.NoError(t, err)
	require.NotNil(t, tr, "transcript row must survive a recap failure")
	assert.False(t, tr.SummaryJSON.Valid)

	run := findPipelineRun(t, database, "meeting_transcript")
	require.NotNil(t, run)
	assert.Equal(t, "error", run.Status)
}

func TestTranscriptRecapRetry(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	stubTranscriptGenerator(t, &transcriptMockGen{response: transcriptMockRecapJSON})

	database, err := openDBFromConfig()
	require.NoError(t, err)
	id, err := database.InsertMeetingTranscript(db.MeetingTranscript{
		Title:          "Retry me",
		TranscriptText: "transcript body for retry",
	})
	require.NoError(t, err)
	database.Close()

	var buf bytes.Buffer
	transcriptRecapCmd.SetOut(&buf)

	require.NoError(t, transcriptRecapCmd.RunE(transcriptRecapCmd, []string{fmt.Sprint(id)}))

	var env transcriptEnvelope
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env))
	assert.Equal(t, id, env.TranscriptID)
	assert.True(t, env.RecapOK)
	assert.Equal(t, "", env.RecapError)
	assert.True(t, env.SegmentsOK, "the recap retry never touches segments — segments_ok must be true")

	database, err = openDBFromConfig()
	require.NoError(t, err)
	defer database.Close()
	tr, err := database.GetMeetingTranscript(id)
	require.NoError(t, err)
	require.NotNil(t, tr)
	assert.True(t, tr.SummaryJSON.Valid, "retry must fill the missing summary")
}

// A near-empty transcript (Whisper hallucinating on near-silent audio) must
// not spend a strong-tier recap call — and must not fold the calendar
// event's description into a fabricated "recap" of nothing.
func TestTranscriptSaveShortTranscriptSkipsRecap(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	mock := &transcriptMockGen{response: transcriptMockRecapJSON}
	stubTranscriptGenerator(t, mock)

	transcriptSaveFlagFile = writeTranscriptFile(t, "Продолжение следует...")
	transcriptSaveFlagTitle = "Too short"

	var buf bytes.Buffer
	transcriptSaveCmd.SetOut(&buf)

	require.NoError(t, transcriptSaveCmd.RunE(transcriptSaveCmd, nil))
	assert.Equal(t, 0, mock.calls, "the generator must never be invoked for a too-short transcript")

	var env transcriptEnvelope
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env))
	assert.Greater(t, env.TranscriptID, int64(0))
	assert.False(t, env.RecapOK)
	assert.Contains(t, env.RecapError, "too short")
	assert.True(t, env.RecapSkipped)

	raw := rawEnvelope(t, buf.Bytes())
	assert.Nil(t, raw["chapters_ok"], "no segments and a skipped recap → chapters never attempted")

	database, err := openDBFromConfig()
	require.NoError(t, err)
	defer database.Close()
	tr, err := database.GetMeetingTranscript(env.TranscriptID)
	require.NoError(t, err)
	require.NotNil(t, tr, "the transcript row must still persist")
	assert.False(t, tr.SummaryJSON.Valid)
}

// A short transcript with a valid, matching segments file must still persist
// segments (segments processing is independent of the recap-length gate),
// while both recap AND chapters stay unattempted — chapters require
// `!recapSkipped`, so the short-transcript gate cascades to them even though
// segments are present and valid (cmd/meeting_transcript.go's
// `!recapSkipped && tr.SegmentsJSON.Valid` guard).
func TestTranscriptSaveShortTranscriptWithSegmentsSkipsRecapButKeepsSegments(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	mock := &transcriptMockGen{response: transcriptMockRecapJSON}
	stubTranscriptGenerator(t, mock)

	transcriptSaveFlagFile = writeTranscriptFile(t, segmentsFixtureText)
	transcriptSaveFlagSegments = writeSegmentsFile(t, segmentsFixtureJSON)
	transcriptSaveFlagTitle = "Short with segments"

	var buf bytes.Buffer
	transcriptSaveCmd.SetOut(&buf)

	require.NoError(t, transcriptSaveCmd.RunE(transcriptSaveCmd, nil))
	assert.Equal(t, 0, mock.calls, "the generator must never be invoked for a too-short transcript, even with valid segments")

	var env transcriptEnvelope
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env))
	assert.True(t, env.SegmentsOK, "a valid segments file must still report segments_ok=true")
	assert.Equal(t, "", env.SegmentsError)
	assert.True(t, env.RecapSkipped)

	raw := rawEnvelope(t, buf.Bytes())
	assert.NotContains(t, raw, "chapters_ok", "chapters must not be attempted when recap is skipped")
	assert.NotContains(t, raw, "chapters_error", "chapters must not be attempted when recap is skipped")

	database, err := openDBFromConfig()
	require.NoError(t, err)
	defer database.Close()
	tr, err := database.GetMeetingTranscript(env.TranscriptID)
	require.NoError(t, err)
	require.NotNil(t, tr)
	require.True(t, tr.SegmentsJSON.Valid, "segments_json must be persisted despite the recap skip")
	assert.False(t, tr.ChaptersJSON.Valid, "chapters must stay NULL when never attempted")
}

// The gate is `<`, not `<=`: a transcript of exactly minRecapTranscriptChars
// runes must still generate a recap. strings.Repeat on a 2-byte-in-UTF-8
// Cyrillic rune pins that the comparison counts runes, not bytes (200 runes
// here is 400 bytes).
func TestTranscriptSaveExactlyMinCharsGeneratesRecap(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	mock := &transcriptMockGen{response: transcriptMockRecapJSON}
	stubTranscriptGenerator(t, mock)

	text := strings.Repeat("п", minRecapTranscriptChars)
	require.Equal(t, minRecapTranscriptChars, len([]rune(text)))
	transcriptSaveFlagFile = writeTranscriptFile(t, text)
	transcriptSaveFlagTitle = "Exactly at the boundary"

	var buf bytes.Buffer
	transcriptSaveCmd.SetOut(&buf)

	require.NoError(t, transcriptSaveCmd.RunE(transcriptSaveCmd, nil))
	assert.Equal(t, 1, mock.calls, "a transcript of exactly minRecapTranscriptChars runes must generate a recap")

	var env transcriptEnvelope
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env))
	assert.True(t, env.RecapOK)
	assert.Equal(t, "", env.RecapError)
	assert.False(t, env.RecapSkipped)
}

// The explicit `transcript recap <id>` retry is never gated — an explicit
// user request always generates, and it must never claim recap_skipped.
func TestTranscriptRecapRetryOnShortTranscriptIsNotGated(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	mock := &transcriptMockGen{response: transcriptMockRecapJSON}
	stubTranscriptGenerator(t, mock)

	database, err := openDBFromConfig()
	require.NoError(t, err)
	id, err := database.InsertMeetingTranscript(db.MeetingTranscript{
		Title:          "Short retry",
		TranscriptText: "Продолжение следует...",
	})
	require.NoError(t, err)
	database.Close()

	var buf bytes.Buffer
	transcriptRecapCmd.SetOut(&buf)

	require.NoError(t, transcriptRecapCmd.RunE(transcriptRecapCmd, []string{fmt.Sprint(id)}))
	assert.Equal(t, 1, mock.calls, "the explicit recap retry must generate even for a short transcript")

	var env transcriptEnvelope
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env))
	assert.True(t, env.RecapOK)
	assert.False(t, env.RecapSkipped)

	raw := rawEnvelope(t, buf.Bytes())
	_, hasKey := raw["recap_skipped"]
	assert.False(t, hasKey, "the recap retry command must never emit recap_skipped")
}

func TestTranscriptListAndShow(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)

	database, err := openDBFromConfig()
	require.NoError(t, err)
	longText := strings.Repeat("word ", 100) // 500 chars — must be snipped in list
	id1, err := database.InsertMeetingTranscript(db.MeetingTranscript{
		Title:          "First",
		TranscriptText: longText,
	})
	require.NoError(t, err)
	_, err = database.InsertMeetingTranscript(db.MeetingTranscript{
		Title:          "Second",
		TranscriptText: "short text",
	})
	require.NoError(t, err)
	database.Close()

	var listBuf bytes.Buffer
	transcriptListCmd.SetOut(&listBuf)
	require.NoError(t, transcriptListCmd.RunE(transcriptListCmd, nil))

	var listed []map[string]any
	require.NoError(t, json.Unmarshal(listBuf.Bytes(), &listed))
	require.Len(t, listed, 2)
	titles := []string{listed[0]["title"].(string), listed[1]["title"].(string)}
	assert.ElementsMatch(t, []string{"First", "Second"}, titles)
	for _, row := range listed {
		_, hasFull := row["transcript_text"]
		assert.False(t, hasFull, "list must omit the full transcript text")
		snippet, ok := row["snippet"].(string)
		require.True(t, ok, "list rows must include a snippet")
		assert.LessOrEqual(t, len([]rune(snippet)), 200)
	}

	var showBuf bytes.Buffer
	transcriptShowCmd.SetOut(&showBuf)
	require.NoError(t, transcriptShowCmd.RunE(transcriptShowCmd, []string{fmt.Sprint(id1)}))

	var shown map[string]any
	require.NoError(t, json.Unmarshal(showBuf.Bytes(), &shown))
	assert.Equal(t, "First", shown["title"])
	assert.Equal(t, longText, shown["transcript_text"], "show must include the full transcript text")
}

func TestTranscriptNotesGeneratesAndStores(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	stubTranscriptGenerator(t, &transcriptMockGen{response: "# Sync\n\n## Summary\nShipped v2."})

	database, err := openDBFromConfig()
	require.NoError(t, err)
	id, err := database.InsertMeetingTranscript(db.MeetingTranscript{
		Title:          "Sync",
		TranscriptText: "we shipped v2",
	})
	require.NoError(t, err)
	database.Close()

	var buf bytes.Buffer
	transcriptNotesCmd.SetOut(&buf)
	require.NoError(t, transcriptNotesCmd.RunE(transcriptNotesCmd, []string{fmt.Sprint(id)}))

	var env struct {
		TranscriptID int64  `json:"transcript_id"`
		NotesMD      string `json:"notes_md"`
	}
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env))
	assert.Equal(t, id, env.TranscriptID)
	assert.Contains(t, env.NotesMD, "## Summary")

	database, err = openDBFromConfig()
	require.NoError(t, err)
	defer database.Close()
	tr, err := database.GetMeetingTranscript(id)
	require.NoError(t, err)
	require.True(t, tr.NotesMD.Valid, "notes_md must be persisted")
	assert.Equal(t, env.NotesMD, tr.NotesMD.String)

	run := findPipelineRun(t, database, "meeting_notes")
	require.NotNil(t, run, "a meeting_notes pipeline run must be recorded")
	assert.Equal(t, "done", run.Status)
}

func TestTranscriptNotesGenerationFailureExitsNonZeroAndStoresNothing(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	stubTranscriptGenerator(t, &transcriptMockGen{err: errors.New("boom")})

	database, err := openDBFromConfig()
	require.NoError(t, err)
	id, err := database.InsertMeetingTranscript(db.MeetingTranscript{
		Title:          "Sync",
		TranscriptText: "we shipped v2",
	})
	require.NoError(t, err)
	database.Close()

	err = transcriptNotesCmd.RunE(transcriptNotesCmd, []string{fmt.Sprint(id)})
	require.Error(t, err, "notes failure must flip the exit code — nothing was persisted")
	assert.Contains(t, err.Error(), "boom")

	database, err = openDBFromConfig()
	require.NoError(t, err)
	defer database.Close()
	tr, err := database.GetMeetingTranscript(id)
	require.NoError(t, err)
	assert.False(t, tr.NotesMD.Valid, "failed generation must not write notes_md")

	run := findPipelineRun(t, database, "meeting_notes")
	require.NotNil(t, run)
	assert.Equal(t, "error", run.Status)
}

func TestTranscriptNotesUnknownIDFails(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	stubTranscriptGenerator(t, &transcriptMockGen{response: "# n"})

	err := transcriptNotesCmd.RunE(transcriptNotesCmd, []string{"9999"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not found")
}

// speakersFixtureJSON matches segmentsFixtureJSON's labels ("Я", "Speaker 1").
const speakersFixtureJSON = `[
	{"speaker":"Я","embedding":[0.6,0.8]},
	{"speaker":"Speaker 1","embedding":[1,0]}
]`

// writeSpeakersFile writes content into a temp speakers file and returns its path.
func writeSpeakersFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "speakers.json")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func TestTranscriptSaveWithSpeakersPersistsColumn(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	stubTranscriptGenerator(t, &transcriptMockGen{response: transcriptMockRecapJSON})

	transcriptSaveFlagFile = writeTranscriptFile(t, segmentsFixtureText)
	transcriptSaveFlagSegments = writeSegmentsFile(t, segmentsFixtureJSON)
	transcriptSaveFlagSpeakers = writeSpeakersFile(t, speakersFixtureJSON)
	transcriptSaveFlagTitle = "With speakers"

	var buf bytes.Buffer
	transcriptSaveCmd.SetOut(&buf)
	require.NoError(t, transcriptSaveCmd.RunE(transcriptSaveCmd, nil))

	var env transcriptEnvelope
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env))
	assert.True(t, env.SpeakersOK, "a fully-valid speakers file must report speakers_ok=true")
	assert.Empty(t, env.SpeakersError)

	database, err := openDBFromConfig()
	require.NoError(t, err)
	defer database.Close()
	tr, err := database.GetMeetingTranscript(env.TranscriptID)
	require.NoError(t, err)
	require.NotNil(t, tr)
	require.True(t, tr.SpeakersJSON.Valid, "speakers_json must be persisted when --speakers-file is valid")
	speakers, err := meeting.ParseSpeakerEmbeddings([]byte(tr.SpeakersJSON.String))
	require.NoError(t, err)
	assert.Equal(t, []string{"Я", "Speaker 1"}, []string{speakers[0].Speaker, speakers[1].Speaker})
}

// aliceSegmentsFixtureJSON/aliceSegmentsFixtureText are the segments-save
// fixtures for tests that need a speaker label the voice registry actually
// enriches (segmentsFixtureJSON's "Я"/"Speaker 1" labels are fine for the
// plain embedding-persistence tests above, but a registry-fields test wants
// an ordinary named speaker).
const aliceSegmentsFixtureJSON = `[
	{"idx":0,"start_sec":0,"end_sec":3,"speaker":"Alice","text":"hello","deleted":false}
]`

const aliceSegmentsFixtureText = "[Alice] hello"

// runTranscriptSaveWithSpeakers runs `transcript save` with a segments file
// whose only utterance is spoken by "Alice" and the given --speakers-file
// content, returning the decoded save envelope and the persisted row.
func runTranscriptSaveWithSpeakers(t *testing.T, speakersJSON string) (transcriptEnvelope, *db.MeetingTranscript) {
	t.Helper()
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	stubTranscriptGenerator(t, &transcriptMockGen{response: transcriptMockRecapJSON})

	transcriptSaveFlagFile = writeTranscriptFile(t, aliceSegmentsFixtureText)
	transcriptSaveFlagSegments = writeSegmentsFile(t, aliceSegmentsFixtureJSON)
	transcriptSaveFlagSpeakers = writeSpeakersFile(t, speakersJSON)
	transcriptSaveFlagTitle = "Registry fields"

	var buf bytes.Buffer
	transcriptSaveCmd.SetOut(&buf)
	require.NoError(t, transcriptSaveCmd.RunE(transcriptSaveCmd, nil))

	var env transcriptEnvelope
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env))

	database, err := openDBFromConfig()
	require.NoError(t, err)
	defer database.Close()
	tr, err := database.GetMeetingTranscript(env.TranscriptID)
	require.NoError(t, err)
	require.NotNil(t, tr)
	return env, tr
}

// TestTranscriptSaveSpeakersKeepsRegistryFields pins the voice registry's
// load-bearing invariant for `transcript save`: a kept speakers_json entry is
// stored byte-for-byte, including fields the Go side never parses (the
// Desktop voice-registry rename flow's original_label/label_source/
// person_id/clips) — the old json.Marshal(kept) round-trip through
// meeting.SpeakerEmbedding silently dropped every field it doesn't declare.
func TestTranscriptSaveSpeakersKeepsRegistryFields(t *testing.T) {
	// A segment speaker "Alice" plus one dropped entry forces the re-encode path.
	speakers := `[{"speaker":"Alice","embedding":[0.1,0.2],"original_label":"Speaker 1","label_source":"auto","person_id":7,"clips":[{"start":1.5,"end":6}]},
	              {"speaker":"Ghost","embedding":[0.3]}]`
	env, row := runTranscriptSaveWithSpeakers(t, speakers)
	if env.SpeakersOK {
		t.Fatal("dropped entry must be reported")
	}
	for _, want := range []string{`"original_label":"Speaker 1"`, `"label_source":"auto"`, `"person_id":7`, `"clips":[{"start":1.5,"end":6}]`} {
		if !strings.Contains(row.SpeakersJSON.String, want) {
			t.Fatalf("speakers_json lost %s: %s", want, row.SpeakersJSON.String)
		}
	}
	if strings.Contains(row.SpeakersJSON.String, "Ghost") {
		t.Fatal("unmatched entry kept")
	}
}

// One diarized cluster that won zero transcript utterances must drop ONLY its
// own embedding — the rest of the payload persists so voice-print learning
// stays available for the recording; the partial drop is surfaced through
// speakers_ok=false (stderr alone is discarded by ProcessCLIRunner on exit 0).
func TestTranscriptSaveOrphanSpeakerDropsOnlyThatEmbedding(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	stubTranscriptGenerator(t, &transcriptMockGen{response: transcriptMockRecapJSON})

	transcriptSaveFlagFile = writeTranscriptFile(t, segmentsFixtureText)
	transcriptSaveFlagSegments = writeSegmentsFile(t, segmentsFixtureJSON)
	transcriptSaveFlagSpeakers = writeSpeakersFile(t, `[
		{"speaker":"Я","embedding":[0.6,0.8]},
		{"speaker":"Speaker 1","embedding":[1,0]},
		{"speaker":"Speaker 7","embedding":[0,1]}
	]`)
	transcriptSaveFlagTitle = "Orphan cluster"

	var buf bytes.Buffer
	transcriptSaveCmd.SetOut(&buf)
	require.NoError(t, transcriptSaveCmd.RunE(transcriptSaveCmd, nil))

	var env transcriptEnvelope
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env))
	assert.False(t, env.SpeakersOK, "a partial drop must be visible in the envelope")
	assert.Contains(t, env.SpeakersError, "Speaker 7")

	database, err := openDBFromConfig()
	require.NoError(t, err)
	defer database.Close()
	tr, err := database.GetMeetingTranscript(env.TranscriptID)
	require.NoError(t, err)
	require.NotNil(t, tr)
	require.True(t, tr.SpeakersJSON.Valid,
		"the surviving embeddings must persist — one orphan label must not disable voice-print learning")
	speakers, err := meeting.ParseSpeakerEmbeddings([]byte(tr.SpeakersJSON.String))
	require.NoError(t, err)
	assert.Equal(t, []string{"Я", "Speaker 1"}, []string{speakers[0].Speaker, speakers[1].Speaker})
}

// A speakers file without a persisted segments column would leave dangling
// labels — the save must degrade to NULL speakers and still succeed.
func TestTranscriptSaveSpeakersWithoutSegmentsLeavesColumnNULL(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	stubTranscriptGenerator(t, &transcriptMockGen{response: transcriptMockRecapJSON})

	transcriptSaveFlagFile = writeTranscriptFile(t, "plain transcript")
	transcriptSaveFlagSpeakers = writeSpeakersFile(t, speakersFixtureJSON)
	transcriptSaveFlagTitle = "Speakers only"

	var buf bytes.Buffer
	transcriptSaveCmd.SetOut(&buf)
	require.NoError(t, transcriptSaveCmd.RunE(transcriptSaveCmd, nil))

	var env transcriptEnvelope
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env))

	database, err := openDBFromConfig()
	require.NoError(t, err)
	defer database.Close()
	tr, err := database.GetMeetingTranscript(env.TranscriptID)
	require.NoError(t, err)
	require.NotNil(t, tr)
	assert.False(t, tr.SpeakersJSON.Valid, "speakers without segments → NULL column")
}

func TestTranscriptSaveBadSpeakersStillPersistsTranscript(t *testing.T) {
	for name, payload := range map[string]string{
		"malformed json": `{not json`,
		"empty array":    `[]`,
		"empty label":    `[{"speaker":"","embedding":[1]}]`,
		"unknown label":  `[{"speaker":"Speaker 7","embedding":[1,0]}]`,
	} {
		t.Run(name, func(t *testing.T) {
			cleanup := setupWatchTestEnv(t)
			defer cleanup()
			resetTranscriptFlags(t)
			stubTranscriptGenerator(t, &transcriptMockGen{response: transcriptMockRecapJSON})

			transcriptSaveFlagFile = writeTranscriptFile(t, segmentsFixtureText)
			transcriptSaveFlagSegments = writeSegmentsFile(t, segmentsFixtureJSON)
			transcriptSaveFlagSpeakers = writeSpeakersFile(t, payload)

			var buf bytes.Buffer
			transcriptSaveCmd.SetOut(&buf)
			require.NoError(t, transcriptSaveCmd.RunE(transcriptSaveCmd, nil),
				"a bad speakers file must never fail the save")

			var env transcriptEnvelope
			require.NoError(t, json.Unmarshal(buf.Bytes(), &env))
			assert.False(t, env.SpeakersOK, "a dropped speakers file must be visible in the envelope")
			assert.NotEmpty(t, env.SpeakersError)

			database, err := openDBFromConfig()
			require.NoError(t, err)
			defer database.Close()
			tr, err := database.GetMeetingTranscript(env.TranscriptID)
			require.NoError(t, err)
			require.NotNil(t, tr)
			assert.True(t, tr.SegmentsJSON.Valid, "segments must persist independently of speakers")
			assert.False(t, tr.SpeakersJSON.Valid, "bad speakers file → NULL column")
		})
	}
}

// An unreadable --speakers-file (here: a directory) degrades exactly like a
// malformed one: transcript + segments persist, speakers stay NULL,
// speakers_ok=false.
func TestTranscriptSaveUnreadableSpeakersFileStillPersistsTranscript(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	stubTranscriptGenerator(t, &transcriptMockGen{response: transcriptMockRecapJSON})

	transcriptSaveFlagFile = writeTranscriptFile(t, segmentsFixtureText)
	transcriptSaveFlagSegments = writeSegmentsFile(t, segmentsFixtureJSON)
	transcriptSaveFlagSpeakers = t.TempDir() // a directory is not readable as a file

	var buf bytes.Buffer
	transcriptSaveCmd.SetOut(&buf)
	require.NoError(t, transcriptSaveCmd.RunE(transcriptSaveCmd, nil),
		"an unreadable speakers file must never fail the save")

	var env transcriptEnvelope
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env))
	assert.False(t, env.SpeakersOK)
	assert.Contains(t, env.SpeakersError, "reading speakers file")

	database, err := openDBFromConfig()
	require.NoError(t, err)
	defer database.Close()
	tr, err := database.GetMeetingTranscript(env.TranscriptID)
	require.NoError(t, err)
	require.NotNil(t, tr)
	assert.True(t, tr.SegmentsJSON.Valid)
	assert.False(t, tr.SpeakersJSON.Valid)
}

func TestTranscriptSaveWithSegmentsAutoGeneratesChapters(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	// Save makes two AI calls in order: recap, then chapters.
	stubTranscriptGenerator(t, &transcriptMockGen{responses: []string{transcriptMockRecapJSON, transcriptMockChaptersJSON}})

	transcriptSaveFlagFile = writeTranscriptFile(t, longSegmentsFixtureText)
	transcriptSaveFlagSegments = writeSegmentsFile(t, longSegmentsFixtureJSON)
	transcriptSaveFlagTitle = "Auto chapters"
	transcriptSaveFlagDuration = 5

	var buf bytes.Buffer
	transcriptSaveCmd.SetOut(&buf)
	require.NoError(t, transcriptSaveCmd.RunE(transcriptSaveCmd, nil))

	var env chaptersEnvelope
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env))
	assert.True(t, env.RecapOK)
	require.NotNil(t, env.ChaptersOK, "chapters_ok must be reported when segments exist")
	assert.True(t, *env.ChaptersOK)
	require.NotNil(t, env.ChaptersError)
	assert.Equal(t, "", *env.ChaptersError)

	database, err := openDBFromConfig()
	require.NoError(t, err)
	defer database.Close()
	tr, err := database.GetMeetingTranscript(env.TranscriptID)
	require.NoError(t, err)
	require.NotNil(t, tr)
	require.True(t, tr.ChaptersJSON.Valid, "chapters_json must be persisted after auto-generation")
	chapters, err := meeting.ParseChapters([]byte(tr.ChaptersJSON.String))
	require.NoError(t, err)
	assert.Equal(t, "Intro", chapters.Chapters[0].Title)

	run := findPipelineRun(t, database, "meeting_chapters")
	require.NotNil(t, run, "a meeting_chapters pipeline run must be recorded")
	assert.Equal(t, "done", run.Status)
}

func TestTranscriptSaveWithoutSegmentsSkipsChapters(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	stubTranscriptGenerator(t, &transcriptMockGen{response: transcriptMockRecapJSON})

	transcriptSaveFlagFile = writeTranscriptFile(t, "plain transcript, no segments")

	var buf bytes.Buffer
	transcriptSaveCmd.SetOut(&buf)
	require.NoError(t, transcriptSaveCmd.RunE(transcriptSaveCmd, nil))

	var env chaptersEnvelope
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env))
	assert.Nil(t, env.ChaptersOK, "no segments → chapters not attempted → no chapters_ok key")
	assert.Nil(t, env.ChaptersError)

	database, err := openDBFromConfig()
	require.NoError(t, err)
	defer database.Close()
	run := findPipelineRun(t, database, "meeting_chapters")
	assert.Nil(t, run, "no meeting_chapters run must be recorded without segments")
}

func TestTranscriptSaveChaptersFailureKeepsExitZero(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	// Recap succeeds; the chapters call returns garbage → chapters fail,
	// but the envelope semantics stay exit-0 (the transcript row persisted).
	stubTranscriptGenerator(t, &transcriptMockGen{responses: []string{transcriptMockRecapJSON, `not json`}})

	transcriptSaveFlagFile = writeTranscriptFile(t, longSegmentsFixtureText)
	transcriptSaveFlagSegments = writeSegmentsFile(t, longSegmentsFixtureJSON)
	transcriptSaveFlagTitle = "Chapters fail"

	var buf bytes.Buffer
	transcriptSaveCmd.SetOut(&buf)
	require.NoError(t, transcriptSaveCmd.RunE(transcriptSaveCmd, nil))

	var env chaptersEnvelope
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env))
	assert.True(t, env.RecapOK)
	require.NotNil(t, env.ChaptersOK)
	assert.False(t, *env.ChaptersOK)
	require.NotNil(t, env.ChaptersError)
	assert.NotEqual(t, "", *env.ChaptersError)

	database, err := openDBFromConfig()
	require.NoError(t, err)
	defer database.Close()
	tr, err := database.GetMeetingTranscript(env.TranscriptID)
	require.NoError(t, err)
	require.NotNil(t, tr)
	assert.True(t, tr.SegmentsJSON.Valid, "segments must survive a chapters failure")
	assert.False(t, tr.ChaptersJSON.Valid, "failed generation must leave chapters_json NULL")
}

func TestTranscriptSaveRecapFailsChaptersSucceed(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	// Recap AI returns garbage; chapters succeed — pins that a recap error
	// cannot short-circuit auto-chapters (no early return between them).
	stubTranscriptGenerator(t, &transcriptMockGen{responses: []string{`not json`, transcriptMockChaptersJSON}})

	transcriptSaveFlagFile = writeTranscriptFile(t, longSegmentsFixtureText)
	transcriptSaveFlagSegments = writeSegmentsFile(t, longSegmentsFixtureJSON)
	transcriptSaveFlagTitle = "Recap fails, chapters fine"
	transcriptSaveFlagDuration = 5

	var buf bytes.Buffer
	transcriptSaveCmd.SetOut(&buf)
	require.NoError(t, transcriptSaveCmd.RunE(transcriptSaveCmd, nil))

	var env chaptersEnvelope
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env))
	assert.False(t, env.RecapOK)
	assert.NotEqual(t, "", env.RecapError)
	require.NotNil(t, env.ChaptersOK)
	assert.True(t, *env.ChaptersOK, "a recap failure must not disable auto-chapters")

	database, err := openDBFromConfig()
	require.NoError(t, err)
	defer database.Close()
	tr, err := database.GetMeetingTranscript(env.TranscriptID)
	require.NoError(t, err)
	require.NotNil(t, tr)
	assert.True(t, tr.ChaptersJSON.Valid, "chapters must persist even when the recap failed")
	assert.False(t, tr.SummaryJSON.Valid, "failed recap must not write summary_json")
}

func TestTranscriptChaptersGeneratesAndStores(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	mock := &transcriptMockGen{response: transcriptMockChaptersJSON}
	stubTranscriptGenerator(t, mock)

	database, err := openDBFromConfig()
	require.NoError(t, err)
	id := insertChapterTestTranscript(t, database)
	database.Close()

	var buf bytes.Buffer
	transcriptChaptersCmd.SetOut(&buf)
	require.NoError(t, transcriptChaptersCmd.RunE(transcriptChaptersCmd, []string{fmt.Sprint(id)}))

	var env struct {
		TranscriptID int64  `json:"transcript_id"`
		ChaptersJSON string `json:"chapters_json"`
	}
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env))
	assert.Equal(t, id, env.TranscriptID)
	assert.Contains(t, env.ChaptersJSON, `"Intro"`)

	// The timecoded transcript (with speakers) travels in the user message.
	assert.Contains(t, mock.lastUserMessage, "[0:00] [Я] привет")

	database, err = openDBFromConfig()
	require.NoError(t, err)
	defer database.Close()
	tr, err := database.GetMeetingTranscript(id)
	require.NoError(t, err)
	require.True(t, tr.ChaptersJSON.Valid, "chapters_json must be persisted")
	assert.Equal(t, env.ChaptersJSON, tr.ChaptersJSON.String)

	run := findPipelineRun(t, database, "meeting_chapters")
	require.NotNil(t, run)
	assert.Equal(t, "done", run.Status)
}

func TestTranscriptChaptersRegenerationPreservesConvertedStamps(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	// Regenerated split: same "a1" item at a shifted position plus a new one.
	regenerated := `{"overall_summary":"o2","chapters":[{"title":"Renamed","start_sec":0,"end_sec":5,"participants":["Я"],"summary":"s2","decisions":[],"action_items":["brand new item","a1"],"open_questions":[]}]}`
	stubTranscriptGenerator(t, &transcriptMockGen{response: regenerated})

	database, err := openDBFromConfig()
	require.NoError(t, err)
	id := insertChapterTestTranscript(t, database)
	// Previous chapters with "a1" already converted to Target 77.
	converted := `{"overall_summary":"o","chapters":[{"title":"Intro","start_sec":0,"end_sec":5,"participants":["Я"],"summary":"s","decisions":["d1"],"action_items":[{"text":"a1","converted_target_id":77}],"open_questions":[]}]}`
	require.NoError(t, database.SetMeetingTranscriptChapters(id, converted))
	database.Close()

	require.NoError(t, transcriptChaptersCmd.RunE(transcriptChaptersCmd, []string{fmt.Sprint(id)}))

	database, err = openDBFromConfig()
	require.NoError(t, err)
	defer database.Close()
	tr, err := database.GetMeetingTranscript(id)
	require.NoError(t, err)
	require.True(t, tr.ChaptersJSON.Valid)
	chapters, err := meeting.ParseChapters([]byte(tr.ChaptersJSON.String))
	require.NoError(t, err)
	items := chapters.Chapters[0].ActionItems
	require.Len(t, items, 2)
	assert.Nil(t, items[0].ConvertedTargetID, "a new action item must not inherit a stamp")
	require.NotNil(t, items[1].ConvertedTargetID, "the surviving 'a1' item must keep its Target link across regeneration")
	assert.Equal(t, int64(77), *items[1].ConvertedTargetID)
}

func TestTranscriptChaptersFailureExitsNonZeroAndStoresNothing(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	stubTranscriptGenerator(t, &transcriptMockGen{err: errors.New("boom")})

	database, err := openDBFromConfig()
	require.NoError(t, err)
	id := insertChapterTestTranscript(t, database)
	database.Close()

	err = transcriptChaptersCmd.RunE(transcriptChaptersCmd, []string{fmt.Sprint(id)})
	require.Error(t, err, "chapters failure must flip the exit code — nothing was persisted")
	assert.Contains(t, err.Error(), "boom")

	database, err = openDBFromConfig()
	require.NoError(t, err)
	defer database.Close()
	tr, err := database.GetMeetingTranscript(id)
	require.NoError(t, err)
	assert.False(t, tr.ChaptersJSON.Valid, "failed generation must not write chapters_json")

	run := findPipelineRun(t, database, "meeting_chapters")
	require.NotNil(t, run)
	assert.Equal(t, "error", run.Status)
}

func TestTranscriptChaptersUnknownIDFails(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	stubTranscriptGenerator(t, &transcriptMockGen{response: transcriptMockChaptersJSON})

	err := transcriptChaptersCmd.RunE(transcriptChaptersCmd, []string{"9999"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not found")
}

func TestTranscriptChaptersWithoutSegmentsFails(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	mock := &transcriptMockGen{response: transcriptMockChaptersJSON}
	stubTranscriptGenerator(t, mock)

	database, err := openDBFromConfig()
	require.NoError(t, err)
	id, err := database.InsertMeetingTranscript(db.MeetingTranscript{
		Title:          "Legacy",
		TranscriptText: "no segments here",
	})
	require.NoError(t, err)
	database.Close()

	err = transcriptChaptersCmd.RunE(transcriptChaptersCmd, []string{fmt.Sprint(id)})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no segments")
	assert.Equal(t, "", mock.lastUserMessage, "the AI must not be called without segments")
}

func TestTranscriptFollowupChapter(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	mock := &transcriptMockGen{response: "Team, per the sync: shipping d1; a1 owned."}
	stubTranscriptGenerator(t, mock)

	database, err := openDBFromConfig()
	require.NoError(t, err)
	id := insertChapteredTranscript(t, database)
	database.Close()

	transcriptFollowupChapter = 0
	var buf bytes.Buffer
	transcriptFollowupCmd.SetOut(&buf)
	require.NoError(t, transcriptFollowupCmd.RunE(transcriptFollowupCmd, []string{fmt.Sprint(id)}))

	var env struct {
		TranscriptID int64  `json:"transcript_id"`
		Chapter      *int   `json:"chapter"`
		Draft        string `json:"draft"`
	}
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env))
	assert.Equal(t, id, env.TranscriptID)
	require.NotNil(t, env.Chapter)
	assert.Equal(t, 0, *env.Chapter)
	assert.Contains(t, env.Draft, "shipping d1")

	// Stated content only — the chapter's decisions and action items.
	assert.Contains(t, mock.lastUserMessage, "d1")
	assert.Contains(t, mock.lastUserMessage, "a1")

	// Nothing is persisted by a followup draft.
	database, err = openDBFromConfig()
	require.NoError(t, err)
	defer database.Close()
	tr, err := database.GetMeetingTranscript(id)
	require.NoError(t, err)
	assert.Equal(t, transcriptMockChaptersJSON, tr.ChaptersJSON.String, "followup must not modify chapters_json")

	run := findPipelineRun(t, database, "meeting_followup")
	require.NotNil(t, run)
	assert.Equal(t, "done", run.Status)
}

func TestTranscriptFollowupWholeMeeting(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	mock := &transcriptMockGen{response: "whole-meeting draft"}
	stubTranscriptGenerator(t, mock)

	database, err := openDBFromConfig()
	require.NoError(t, err)
	id := insertChapteredTranscript(t, database)
	database.Close()

	// No --chapter → whole meeting (chapter null in the envelope).
	var buf bytes.Buffer
	transcriptFollowupCmd.SetOut(&buf)
	require.NoError(t, transcriptFollowupCmd.RunE(transcriptFollowupCmd, []string{fmt.Sprint(id)}))

	var env struct {
		Chapter *int   `json:"chapter"`
		Draft   string `json:"draft"`
	}
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env))
	assert.Nil(t, env.Chapter, "whole-meeting draft must report chapter null")
	assert.Equal(t, "whole-meeting draft", env.Draft)
	assert.Contains(t, mock.lastUserMessage, "d1")
}

func TestTranscriptFollowupNoChaptersFails(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	stubTranscriptGenerator(t, &transcriptMockGen{response: "draft"})

	database, err := openDBFromConfig()
	require.NoError(t, err)
	id := insertChapterTestTranscript(t, database) // segments, but no chapters
	database.Close()

	err = transcriptFollowupCmd.RunE(transcriptFollowupCmd, []string{fmt.Sprint(id)})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no chapters")
}

func TestTranscriptFollowupChapterOutOfRangeFails(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	stubTranscriptGenerator(t, &transcriptMockGen{response: "draft"})

	database, err := openDBFromConfig()
	require.NoError(t, err)
	id := insertChapteredTranscript(t, database)
	database.Close()

	transcriptFollowupChapter = 5
	err = transcriptFollowupCmd.RunE(transcriptFollowupCmd, []string{fmt.Sprint(id)})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "out of range")
}

func TestTranscriptFollowupNegativeChapterFails(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	mock := &transcriptMockGen{response: "draft"}
	stubTranscriptGenerator(t, mock)

	database, err := openDBFromConfig()
	require.NoError(t, err)
	id := insertChapteredTranscript(t, database)
	database.Close()

	// -1 is the whole-meeting sentinel; any other negative is rejected
	// instead of silently meaning "whole meeting".
	transcriptFollowupChapter = -3
	err = transcriptFollowupCmd.RunE(transcriptFollowupCmd, []string{fmt.Sprint(id)})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid --chapter")
	assert.Equal(t, "", mock.lastUserMessage, "the AI must not be called for an invalid --chapter")
}

func TestTranscriptFollowupAIFailureExitsNonZero(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	stubTranscriptGenerator(t, &transcriptMockGen{err: errors.New("boom")})

	database, err := openDBFromConfig()
	require.NoError(t, err)
	id := insertChapteredTranscript(t, database)
	database.Close()

	err = transcriptFollowupCmd.RunE(transcriptFollowupCmd, []string{fmt.Sprint(id)})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "boom")

	database, err = openDBFromConfig()
	require.NoError(t, err)
	defer database.Close()
	run := findPipelineRun(t, database, "meeting_followup")
	require.NotNil(t, run)
	assert.Equal(t, "error", run.Status)
}

func TestFollowupInputWholeMeetingUnionAcrossChapters(t *testing.T) {
	// Two chapters sharing a participant: the whole-meeting union must merge
	// every category across chapters and deduplicate participant labels —
	// pins that a Chapters[:1] refactor or dropped dedupe cannot pass.
	chapters := &meeting.ChaptersResult{Chapters: []meeting.MeetingChapter{
		{
			Title:         "One",
			Participants:  []string{"Я", "Speaker 1"},
			Decisions:     []string{"d1"},
			ActionItems:   []meeting.ChapterActionItem{{Text: "a1"}},
			OpenQuestions: []string{"q1"},
		},
		{
			Title:         "Two",
			Participants:  []string{"Speaker 1", "Speaker 2"},
			Decisions:     []string{"d2"},
			ActionItems:   []meeting.ChapterActionItem{{Text: "a2"}},
			OpenQuestions: []string{"q2"},
		},
	}}
	tr := &db.MeetingTranscript{Title: "Sync", CreatedAt: "2026-01-15T10:00:00Z"}

	input, err := followupInput(tr, chapters, -1)
	require.NoError(t, err)
	assert.Equal(t, "2026-01-15", input.MeetingDate)
	assert.Equal(t, []string{"Я", "Speaker 1", "Speaker 2"}, input.Participants,
		"shared participants must be deduplicated, union preserved")
	assert.Equal(t, []string{"d1", "d2"}, input.Decisions)
	assert.Equal(t, []string{"a1", "a2"}, input.ActionItems)
	assert.Equal(t, []string{"q1", "q2"}, input.OpenQuestions)

	// Single-chapter selection stays scoped to that chapter only.
	single, err := followupInput(tr, chapters, 1)
	require.NoError(t, err)
	assert.Equal(t, []string{"Speaker 1", "Speaker 2"}, single.Participants)
	assert.Equal(t, []string{"d2"}, single.Decisions)
	assert.Equal(t, []string{"a2"}, single.ActionItems)
	assert.Equal(t, []string{"q2"}, single.OpenQuestions)
}

// insertChapterTestTranscript seeds a transcript row with valid segments and
// returns its id.
func insertChapterTestTranscript(t *testing.T, database *db.DB) int64 {
	t.Helper()
	id, err := database.InsertMeetingTranscript(db.MeetingTranscript{
		Title:          "Chaptered",
		DurationSec:    5,
		TranscriptText: segmentsFixtureText,
		SegmentsJSON:   sql.NullString{String: segmentsFixtureJSON, Valid: true},
	})
	require.NoError(t, err)
	return id
}

// insertChapteredTranscript seeds a transcript row that already has chapters.
func insertChapteredTranscript(t *testing.T, database *db.DB) int64 {
	t.Helper()
	id, err := database.InsertMeetingTranscript(db.MeetingTranscript{
		Title:          "Weekly Sync",
		DurationSec:    5,
		TranscriptText: segmentsFixtureText,
		SegmentsJSON:   sql.NullString{String: segmentsFixtureJSON, Valid: true},
	})
	require.NoError(t, err)
	require.NoError(t, database.SetMeetingTranscriptChapters(id, transcriptMockChaptersJSON))
	return id
}

// transcriptMockChaptersJSON stays within the segmentsFixture timecodes
// (0-5s) so duration validation passes for any --duration.
const transcriptMockChaptersJSON = `{"overall_summary":"o","chapters":[{"title":"Intro","start_sec":0,"end_sec":5,"participants":["Я","Speaker 1"],"summary":"s","decisions":["d1"],"action_items":["a1"],"open_questions":[]}]}`

// chaptersEnvelope extends transcriptEnvelope with the additive chapters keys
// (pointers so their absence is distinguishable from false/"").
type chaptersEnvelope struct {
	transcriptEnvelope
	ChaptersOK    *bool   `json:"chapters_ok"`
	ChaptersError *string `json:"chapters_error"`
}

// transcriptMockRecapJSONRegenerated is a second, distinguishable recap for
// the regenerate tests below.
const transcriptMockRecapJSONRegenerated = `{"summary":"regenerated","key_decisions":[],"action_items":[],"open_questions":[]}`

// seedRecapEvent inserts a calendar + event the recap tests can link to.
func seedRecapEvent(t *testing.T, database *db.DB, eventID string) {
	t.Helper()
	require.NoError(t, database.UpsertCalendar(0, db.CalendarCalendar{ID: "primary", Name: "Primary", IsPrimary: true, IsSelected: true}))
	require.NoError(t, database.UpsertCalendarEvent(db.CalendarEvent{
		ID: eventID, CalendarID: "primary", Title: "Sync",
		StartTime: "2026-07-13T10:00:00Z", EndTime: "2026-07-13T10:30:00Z",
	}))
}

// The recap-refresh hint (voice registry, spec §4.1) regenerates an
// event-linked recording's recap through `transcript recap <id>`. The recap
// its Recap tab shows is the event's meeting_recaps row that THIS recording's
// save wrote (transcript_id = id) — so the retry must refresh that row in
// place, bumping its updated_at, instead of hiding the new recap in
// summary_json behind the collision guard.
func TestTranscriptRecapRetryRefreshesTheRecordingsOwnEventRecap(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	gen := &transcriptMockGen{responses: []string{transcriptMockRecapJSON, transcriptMockRecapJSONRegenerated}}
	stubTranscriptGenerator(t, gen)

	database, err := openDBFromConfig()
	require.NoError(t, err)
	seedRecapEvent(t, database, "evt-own")
	database.Close()

	transcriptSaveFlagFile = writeTranscriptFile(t, strings.Repeat("the team walked through the rollout plan in detail. ", 6))
	transcriptSaveFlagEventID = "evt-own"
	var saveOut bytes.Buffer
	transcriptSaveCmd.SetOut(&saveOut)
	require.NoError(t, transcriptSaveCmd.RunE(transcriptSaveCmd, nil))
	var env transcriptEnvelope
	require.NoError(t, json.Unmarshal(saveOut.Bytes(), &env))
	require.True(t, env.RecapOK)

	// A relabel rewrites the transcript text; backdate the recap so the
	// refreshed updated_at is observable within one test second.
	database, err = openDBFromConfig()
	require.NoError(t, err)
	_, err = database.Exec(`UPDATE meeting_transcripts SET transcript_text = 'relabeled text' WHERE id = ?`, env.TranscriptID)
	require.NoError(t, err)
	_, err = database.Exec(`UPDATE meeting_recaps SET updated_at = '2020-01-01T00:00:00Z' WHERE event_id = 'evt-own'`)
	require.NoError(t, err)
	database.Close()

	var retryOut bytes.Buffer
	transcriptRecapCmd.SetOut(&retryOut)
	require.NoError(t, transcriptRecapCmd.RunE(transcriptRecapCmd, []string{fmt.Sprint(env.TranscriptID)}))

	database, err = openDBFromConfig()
	require.NoError(t, err)
	defer database.Close()
	recap, err := database.GetMeetingRecap("evt-own")
	require.NoError(t, err)
	require.NotNil(t, recap)
	assert.Contains(t, recap.RecapJSON, `"summary":"regenerated"`, "the recording's own event recap is regenerated in place")
	assert.Equal(t, "relabeled text", recap.SourceText)
	assert.Greater(t, recap.UpdatedAt, "2020-01-01T00:00:00Z", "updated_at moves, so the hint's comparison clears")
	require.True(t, recap.TranscriptID.Valid)
	assert.Equal(t, env.TranscriptID, recap.TranscriptID.Int64, "the row stays linked to the recording")

	tr, err := database.GetMeetingTranscript(env.TranscriptID)
	require.NoError(t, err)
	assert.False(t, tr.SummaryJSON.Valid, "no summary_json appears when the recording never had one")
}

// The collision guard still holds on the explicit retry: an event recap that
// is NOT this recording's own (pasted, transcript_id NULL) is never
// overwritten; the regenerated recap goes to summary_json.
func TestTranscriptRecapRetryKeepsAForeignEventRecap(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	stubTranscriptGenerator(t, &transcriptMockGen{response: transcriptMockRecapJSONRegenerated})

	const pastedJSON = `{"summary":"pasted","key_decisions":[],"action_items":[],"open_questions":[]}`
	database, err := openDBFromConfig()
	require.NoError(t, err)
	seedRecapEvent(t, database, "evt-pasted")
	require.NoError(t, database.UpsertMeetingRecap("evt-pasted", "pasted notes", pastedJSON, 0))
	id, err := database.InsertMeetingTranscript(db.MeetingTranscript{
		EventID: sql.NullString{String: "evt-pasted", Valid: true}, Title: "t", TranscriptText: "body",
	})
	require.NoError(t, err)
	database.Close()

	var out bytes.Buffer
	transcriptRecapCmd.SetOut(&out)
	require.NoError(t, transcriptRecapCmd.RunE(transcriptRecapCmd, []string{fmt.Sprint(id)}))

	database, err = openDBFromConfig()
	require.NoError(t, err)
	defer database.Close()
	recap, err := database.GetMeetingRecap("evt-pasted")
	require.NoError(t, err)
	assert.Equal(t, pastedJSON, recap.RecapJSON, "a pasted event recap is never overwritten")
	tr, err := database.GetMeetingTranscript(id)
	require.NoError(t, err)
	assert.Contains(t, tr.SummaryJSON.String, `"summary":"regenerated"`)
}

// An ad-hoc (or event-deleted) recording whose recap lives in a
// meeting_recaps row linked only by transcript_id: the retry refreshes that
// row, and also the recording's own summary_json copy (the one linkToEvent
// copied from), so the two never diverge.
func TestTranscriptRecapRetryRefreshesAnOrphanOwnRecapAndItsSummary(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	stubTranscriptGenerator(t, &transcriptMockGen{response: transcriptMockRecapJSONRegenerated})

	database, err := openDBFromConfig()
	require.NoError(t, err)
	id, err := database.InsertMeetingTranscript(db.MeetingTranscript{
		Title: "t", TranscriptText: "body",
		SummaryJSON: sql.NullString{String: transcriptMockRecapJSON, Valid: true},
	})
	require.NoError(t, err)
	_, err = database.Exec(`INSERT INTO meeting_recaps (event_id, transcript_id, source_text, recap_json, updated_at)
		VALUES (NULL, ?, 'body', ?, '2020-01-01T00:00:00Z')`, id, transcriptMockRecapJSON)
	require.NoError(t, err)
	database.Close()

	var out bytes.Buffer
	transcriptRecapCmd.SetOut(&out)
	require.NoError(t, transcriptRecapCmd.RunE(transcriptRecapCmd, []string{fmt.Sprint(id)}))

	database, err = openDBFromConfig()
	require.NoError(t, err)
	defer database.Close()
	recap, err := database.GetMeetingRecapByTranscript(id)
	require.NoError(t, err)
	require.NotNil(t, recap)
	assert.Contains(t, recap.RecapJSON, `"summary":"regenerated"`)
	assert.Greater(t, recap.UpdatedAt, "2020-01-01T00:00:00Z")
	tr, err := database.GetMeetingTranscript(id)
	require.NoError(t, err)
	assert.Contains(t, tr.SummaryJSON.String, `"summary":"regenerated"`, "the summary copy is refreshed too")
}

// seedSaveEvent inserts a calendar + event a save can link to, timed from now
// (no fixed calendar dates).
func seedSaveEvent(t *testing.T, eventID, title string) {
	t.Helper()
	database, err := openDBFromConfig()
	require.NoError(t, err)
	defer database.Close()
	start := time.Now().UTC().Add(-time.Hour).Truncate(time.Minute)
	require.NoError(t, database.UpsertCalendar(0, db.CalendarCalendar{ID: "primary", Name: "Primary", IsPrimary: true, IsSelected: true}))
	require.NoError(t, database.UpsertCalendarEvent(db.CalendarEvent{
		ID: eventID, CalendarID: "primary", Title: title,
		StartTime: start.Format(time.RFC3339), EndTime: start.Add(30 * time.Minute).Format(time.RFC3339),
	}))
}

// runDroppedEventSave runs `transcript save --event-id <eventID>` and returns
// the envelope, the stored row and stderr.
func runDroppedEventSave(t *testing.T, eventID string) (transcriptEnvelope, *db.MeetingTranscript, string) {
	t.Helper()
	transcriptSaveFlagFile = writeTranscriptFile(t, "phone recording body")
	transcriptSaveFlagEventID = eventID
	var out, errOut bytes.Buffer
	transcriptSaveCmd.SetOut(&out)
	transcriptSaveCmd.SetErr(&errOut)
	t.Cleanup(func() { transcriptSaveCmd.SetOut(nil); transcriptSaveCmd.SetErr(nil) })

	require.NoError(t, transcriptSaveCmd.RunE(transcriptSaveCmd, nil))

	var env transcriptEnvelope
	require.NoError(t, json.Unmarshal(out.Bytes(), &env))
	database, err := openDBFromConfig()
	require.NoError(t, err)
	defer database.Close()
	row, err := database.GetMeetingTranscript(env.TranscriptID)
	require.NoError(t, err)
	require.NotNil(t, row, "the transcript must be saved")
	return env, row, errOut.String()
}

// A phone recording queued for an event that calendar sync deleted meanwhile
// is saved as a plain recording instead of failing the event FK (#477).
func TestTranscriptSaveDeletedEventSavesUnlinked(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	stubTranscriptGenerator(t, &transcriptMockGen{response: transcriptMockRecapJSON})

	env, row, stderr := runDroppedEventSave(t, "evt-gone")

	assert.Equal(t, "", env.EventID)
	assert.False(t, row.EventID.Valid, "event_id must be NULL for a gone event")
	assert.True(t, strings.HasPrefix(row.Title, "Recording "), "default title, got %q", row.Title)
	assert.Equal(t, row.Title, env.Title)
	assert.Contains(t, stderr, "evt-gone")
	assert.Equal(t, 1, strings.Count(stderr, "evt-gone"), "one warning naming the dropped event")
}

func TestTranscriptSaveDeletedEventKeepsExplicitTitle(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	stubTranscriptGenerator(t, &transcriptMockGen{response: transcriptMockRecapJSON})
	transcriptSaveFlagTitle = "Standup with colleague A"

	env, row, _ := runDroppedEventSave(t, "evt-gone")

	assert.False(t, row.EventID.Valid)
	assert.Equal(t, "Standup with colleague A", row.Title)
	assert.Equal(t, "", env.EventID)
}

// With --title given, an existing event is still linked (the lookup now runs
// for every --event-id, not only to default the title).
func TestTranscriptSavePresentEventWithTitleStaysLinked(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	stubTranscriptGenerator(t, &transcriptMockGen{response: transcriptMockRecapJSON})
	seedSaveEvent(t, "evt-here", "Acme sync")
	transcriptSaveFlagTitle = "My title"

	env, row, stderr := runDroppedEventSave(t, "evt-here")

	assert.Equal(t, "evt-here", env.EventID)
	require.True(t, row.EventID.Valid)
	assert.Equal(t, "evt-here", row.EventID.String)
	assert.Equal(t, "My title", row.Title)
	assert.NotContains(t, stderr, "evt-here")
}

// The residual window: the event is deleted between the lookup and the
// insert. The insert fails on the event FK and is retried once unlinked.
func TestTranscriptSaveEventDeletedBeforeInsertRetriesUnlinked(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	stubTranscriptGenerator(t, &transcriptMockGen{response: transcriptMockRecapJSON})
	seedSaveEvent(t, "evt-race", "Acme sync")

	old := insertMeetingTranscript
	t.Cleanup(func() { insertMeetingTranscript = old })
	calls := 0
	insertMeetingTranscript = func(database *db.DB, tr db.MeetingTranscript) (int64, error) {
		calls++
		_, err := database.Exec(`DELETE FROM calendar_events WHERE id = ?`, "evt-race")
		require.NoError(t, err)
		return old(database, tr)
	}

	env, row, stderr := runDroppedEventSave(t, "evt-race")

	assert.Equal(t, 2, calls, "one failed linked insert, one unlinked retry")
	assert.Equal(t, "", env.EventID)
	assert.False(t, row.EventID.Valid)
	assert.Equal(t, "Acme sync", row.Title, "the title read at lookup is kept")
	assert.Equal(t, 1, strings.Count(stderr, "evt-race"), "one warning naming the dropped event")
}

// Any other insert failure is not mistaken for a gone event: no retry.
func TestTranscriptSaveNonFKInsertErrorFails(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	seedSaveEvent(t, "evt-here", "Acme sync")

	old := insertMeetingTranscript
	t.Cleanup(func() { insertMeetingTranscript = old })
	calls := 0
	insertMeetingTranscript = func(*db.DB, db.MeetingTranscript) (int64, error) {
		calls++
		return 0, errors.New("disk I/O error")
	}
	transcriptSaveFlagFile = writeTranscriptFile(t, "phone recording body")
	transcriptSaveFlagEventID = "evt-here"

	err := transcriptSaveCmd.RunE(transcriptSaveCmd, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "disk I/O error")
	assert.Equal(t, 1, calls)
}

// A real lookup error never becomes "unlinked": the save fails and nothing
// is persisted.
func TestTranscriptSaveEventLookupErrorFails(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)

	database, err := openDBFromConfig()
	require.NoError(t, err)
	// Breaks the event lookup's SELECT only (the FK target id stays).
	_, err = database.Exec(`ALTER TABLE calendar_events DROP COLUMN raw_json`)
	require.NoError(t, err)
	require.NoError(t, database.Close())

	transcriptSaveFlagFile = writeTranscriptFile(t, "phone recording body")
	transcriptSaveFlagEventID = "evt-any"

	err = transcriptSaveCmd.RunE(transcriptSaveCmd, nil)
	require.Error(t, err)
	// Pins the lookup branch, not a later insert failure naming the id.
	assert.Contains(t, err.Error(), "looking up calendar event evt-any")

	database, err = openDBFromConfig()
	require.NoError(t, err)
	defer database.Close()
	rows, err := database.ListMeetingTranscripts(db.MeetingTranscriptFilter{})
	require.NoError(t, err)
	assert.Empty(t, rows)
}

// saveTranscriptRow runs save and returns the stored row.
func saveTranscriptRow(t *testing.T, stdin string) *db.MeetingTranscript {
	t.Helper()
	var buf bytes.Buffer
	transcriptSaveCmd.SetOut(&buf)
	transcriptSaveCmd.SetIn(strings.NewReader(stdin))
	t.Cleanup(func() { transcriptSaveCmd.SetIn(nil) })
	require.NoError(t, transcriptSaveCmd.RunE(transcriptSaveCmd, nil))
	var env transcriptEnvelope
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env))
	assert.True(t, env.SegmentsOK)
	database, err := openDBFromConfig()
	require.NoError(t, err)
	defer database.Close()
	tr, err := database.GetMeetingTranscript(env.TranscriptID)
	require.NoError(t, err)
	require.NotNil(t, tr)
	return tr
}

// TestTranscriptSave_Stdin (#604 S7): the Desktop pipes one JSON object; the
// row equals the one the --*-file flags save from the same payload.
func TestTranscriptSave_Stdin(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	stubTranscriptGenerator(t, &transcriptMockGen{response: transcriptMockRecapJSON})

	transcriptSaveFlagFile = writeTranscriptFile(t, longSegmentsFixtureText)
	transcriptSaveFlagSegments = writeSegmentsFile(t, longSegmentsFixtureJSON)
	fromFiles := saveTranscriptRow(t, "")

	resetTranscriptFlags(t)
	transcriptSaveFlagStdin = true
	payload, err := json.Marshal(map[string]any{
		"transcript": longSegmentsFixtureText,
		"segments":   json.RawMessage(longSegmentsFixtureJSON),
		"speakers":   nil,
	})
	require.NoError(t, err)
	fromStdin := saveTranscriptRow(t, string(payload))

	assert.Equal(t, fromFiles.TranscriptText, fromStdin.TranscriptText)
	require.True(t, fromStdin.SegmentsJSON.Valid)
	var a, b any
	require.NoError(t, json.Unmarshal([]byte(fromFiles.SegmentsJSON.String), &a))
	require.NoError(t, json.Unmarshal([]byte(fromStdin.SegmentsJSON.String), &b))
	assert.Equal(t, a, b, "the same segments_json")
	assert.Equal(t, fromFiles.SpeakersJSON, fromStdin.SpeakersJSON)
}

func TestTranscriptSave_StdinAndFileRefused(t *testing.T) {
	assert.Equal(t, []string{"stdin transcript-file"},
		transcriptSaveCmd.Flags().Lookup("transcript-file").Annotations["cobra_annotation_mutually_exclusive"])
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	resetTranscriptFlags(t)
	err := transcriptSaveCmd.ParseFlags([]string{"--stdin", "--transcript-file", "/nonexistent"})
	require.NoError(t, err)
	require.Error(t, transcriptSaveCmd.ValidateFlagGroups(), "--stdin and --transcript-file are mutually exclusive")
}
