package cmd

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/automations"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/memory"
	"watchtower/internal/ownerconfirm"
)

// localAnswer says what an owner's model command does when the local model it
// needs is not available: it fails at once with the reason, which the app
// shows in shown, or it never needs one (why).
type localAnswer struct{ shown, why string }

// localAnswers holds an answer for every command of model_commands.json.
var localAnswers = map[string]localAnswer{
	"automations dry-run":    {shown: "the run's error"},
	"automations preview":    {shown: "the run's error"},
	"briefing generate":      {shown: "the briefing's error"},
	"catchup feedback":       {shown: "the Catch-Up screen's error"},
	"catchup run":            {shown: "the failed run"},
	"digest generate":        {shown: "the terminal: no button starts it"},
	"inbox setup draft":      {shown: "the reason under the setup's field"},
	"ideas mine":             {shown: "the ideas page's error"},
	"meeting-prep":           {shown: "the prep block's error, the recap sheet's error, the recording page"},
	"memory consolidate":     {shown: "the terminal: no button starts it"},
	"memory digest-compare":  {shown: "the terminal: no button starts it"},
	"people generate":        {shown: "the terminal: no button starts it"},
	"profile style-sample":   {shown: "the profile screen's error"},
	"reaction-commands poll": {shown: "the terminal: no button starts it"},
	"slack backfill":         {shown: "the terminal: no button starts it"},
	"targets extract":        {shown: "the extract sheet's error"},
	"tracks generate":        {shown: "the terminal: no button starts it"},
	"tracks scan":            {shown: "the scan's error"},

	"ai local test":                    {why: "one fixed made-up prompt, and its answer is the reason itself"},
	"ai query":                         {why: "a chat: its prompts and tools leave the raw content of a ticked source out"},
	"ai session":                       {why: "a chat: its prompts and tools leave the raw content of a ticked source out"},
	"ai test":                          {why: "a fixed connection test"},
	"ask":                              {why: "refuses while a source is ticked"},
	"chat title":                       {why: "the first exchange of a chat"},
	"coach run":                        {why: "the owner's instructions and session lines"},
	"day-plan generate":                {why: "briefing items, targets, calendar and issues"},
	"digest summary":                   {why: "finished digests"},
	"inbox generate":                   {why: "detection is by rules; the sync it may start first leaves waiting digests for later"},
	"jira boards analyze":              {why: "Jira data, outside the three sources"},
	"jira fields discover":             {why: "Jira data, outside the three sources"},
	"jira fields map":                  {why: "Jira data, outside the three sources"},
	"targets ai-update":                {why: "a target and the owner's instruction"},
	"targets generate":                 {why: "the owner's request and a track's or a digest's summary"},
	"targets next-step":                {why: "a target with its checklist and notes"},
	"targets suggest-links":            {why: "texts of targets"},
	"terminal title":                   {why: "the owner's messages of a terminal session"},
	"tracks create":                    {why: "the owner's request and the linked target's text"},
	"tune":                             {why: "a prompt template and the owner's feedback"},
	"watchman backtest":                {why: "a session's question and the owner's past decisions"},
	"watchman goal draft":              {why: "a target's text or a session's title"},
	"watchman learn":                   {why: "the owner's past decisions in sessions"},
	"workbench review lessons propose": {why: "the owner's comments on code reviews"},
	"workbench review overview":        {why: "a code diff"},
	"workbench session start":          {why: "starts an agent in a folder"},
	"workbench spec-review run":        {why: "a spec and its folder"},
	"workbench spec-review start":      {why: "a spec and its folder"},
}

func TestLocalOnly_EveryModelCommandHasAnAnswer(t *testing.T) {
	listed := map[string]bool{}
	for _, p := range loadModelCommands(t) {
		path := strings.Join(p, " ")
		listed[path] = true
		a, ok := localAnswers[path]
		if !ok {
			t.Errorf("`watchtower %s` calls a model and has no answer in localAnswers: can its prompt hold raw text of "+
				"Slack, mail or a meeting (digest.RawSourcesFor)? Then name where the app shows the reason and add it to "+
				"localWaitCases; else say why it never does", path)
			continue
		}
		assert.NotEqual(t, a.shown == "", a.why == "", "%q needs exactly one of shown and why", path)
	}
	tested := map[string]bool{}
	for _, c := range localWaitCases {
		tested[c.command] = true
	}
	for path, a := range localAnswers {
		assert.True(t, listed[path], "%q is not in model_commands.json any more", path)
		assert.Equal(t, a.shown != "", tested[path], "%q: a command answered \"shown\", and only one, needs a case in localWaitCases", path)
	}
}

const localDown = "Local server isn't running"

// waitCLI is a workspace whose three sources are kept on this Mac while the
// local server is down. Its cloud provider is a stub that leaves a mark.
type waitCLI struct {
	*c3CLI
	cloudMark  string
	cloudReply string // the file with the stub's reply
}

func newWaitCLI(t *testing.T) *waitCLI {
	t.Helper()
	c := newC3CLI(t)
	cliBuiltinGenerator = cliPooledGenerator // newC3CLI's cleanup puts the original back
	w := &waitCLI{c3CLI: c}
	w.keepOnThisMac(t)
	var err error
	c.cfg, err = config.Load(flagConfig)
	require.NoError(t, err)
	return w
}

// keepOnThisMac writes the config: everything on, the three sources ticked,
// no local server and a marked cloud.
func (w *waitCLI) keepOnThisMac(t *testing.T) {
	t.Helper()
	srv := httptest.NewServer(nil)
	srv.Close()
	t.Setenv("WATCHTOWER_AI_OLLAMA_URL", srv.URL)
	dir := t.TempDir()
	w.cloudMark = filepath.Join(dir, "called")
	stub := filepath.Join(dir, "claude")
	w.cloudReply = filepath.Join(dir, "reply.json")
	w.cloudSays(t, "[]")
	require.NoError(t, os.WriteFile(stub, []byte("#!/bin/sh\necho called >> '"+w.cloudMark+"'\ncat '"+w.cloudReply+"'\n"), 0o700))
	body := fmt.Sprintf(`active_workspace: test
claude_path: %q
digest: {enabled: true, language: English, min_messages: 1}
tracks: {enabled: true}
people: {enabled: true}
ideas: {enabled: true}
streams: {enabled: true}
memory: {enabled: true}
db: {schema_format: %d}
ai:
  provider: claude
  workers: 1
  local_only: {enabled: true, on_battery: true, model: qwen, sources: [slack, email, meetings]}
`, stub, db.CurrentSchemaFormat)
	require.NoError(t, os.WriteFile(flagConfig, []byte(body), 0o600))
}

// cloudSays sets the text the cloud stub answers with.
func (w *waitCLI) cloudSays(t *testing.T, text string) {
	t.Helper()
	reply, err := json.Marshal(map[string]any{"type": "result", "subtype": "success", "result": text, "session_id": "s",
		"usage": map[string]int{"input_tokens": 1, "output_tokens": 1}})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(w.cloudReply, append(reply, '\n'), 0o600))
}

func (w *waitCLI) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	_, err := w.d.Exec(query, args...)
	require.NoError(t, err, query)
}

// messages seeds n of the owner's messages of the last hours.
func (w *waitCLI) messages(t *testing.T, n int) {
	t.Helper()
	for i := range n {
		require.NoError(t, w.d.UpsertMessage(db.Message{ChannelID: "C1", UserID: "U001", Text: "please review the plan <@U002>",
			TS: fmt.Sprintf("%d.000100", time.Now().Add(-3*time.Hour).Unix()+int64(i))}))
	}
}

func (w *waitCLI) transcript(t *testing.T) string {
	t.Helper()
	id, err := w.d.InsertMeetingTranscript(db.MeetingTranscript{Title: "Sync",
		TranscriptText: strings.Repeat("we agreed the budget. ", 30),
		SegmentsJSON:   sql.NullString{Valid: true, String: `[{"start":0,"end":60,"speaker":"A","text":"we agreed the budget"}]`},
	})
	require.NoError(t, err)
	w.exec(t, `UPDATE meeting_transcripts SET chapters_json = ? WHERE id = ?`, `{"chapters":[{"title":"Budget","start_sec":0,"end_sec":60,"participants":["A"],"summary":"agreed","decisions":["the budget"],"action_items":[],"open_questions":[]}]}`, id)
	return fmt.Sprint(id)
}

// localWaitCase runs one command answered "shown". prepare seeds what the
// command needs to reach its call and returns the arguments after command.
type localWaitCase struct {
	command string
	name    string
	prepare func(t *testing.T, w *waitCLI) []string
	stdin   string
	// inOutput: the command succeeds and its output carries the failure, as
	// for any other failure.
	inOutput func(t *testing.T, stdout string) string
	// says is what the output must tell beside the reason.
	says []string
	// cloudCalls counts the run's calls that hold no raw text.
	cloudCalls int
	// stores are the tables the run fills before its model call.
	stores []string
}

func args(a ...string) func(*testing.T, *waitCLI) []string {
	return func(*testing.T, *waitCLI) []string { return a }
}

func progressError(t *testing.T, stdout string) string {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	var last struct {
		Error    string `json:"error"`
		Finished bool   `json:"finished"`
	}
	require.NoError(t, json.Unmarshal([]byte(lines[len(lines)-1]), &last), stdout)
	require.True(t, last.Finished)
	return last.Error
}

var localWaitCases = []localWaitCase{
	{command: "automations dry-run", prepare: func(t *testing.T, w *waitCLI) []string {
		a := (&autoCLI{d: w.d, personal: w.personal}).confirmedRecipe(t, "digest", autoCLIRecipeText(`llm("x"); return 1`))
		return []string{idArg(a.ID), "--json"}
	}, inOutput: func(t *testing.T, stdout string) string {
		var run struct{ Status, Error string }
		require.NoError(t, json.Unmarshal([]byte(stdout), &run), stdout)
		assert.Equal(t, db.RunFailed, run.Status)
		_, reason, _ := strings.Cut(run.Error, automations.ErrNameTool+": the model call failed: ")
		return reason
	}},
	{command: "automations preview", prepare: func(t *testing.T, _ *waitCLI) []string {
		withOwnerDesktop(t, ownerconfirm.Reply{Decision: ownerconfirm.Confirmed}, nil)
		return []string{"--stdin", "--json"}
	}, stdin: previewRecipe, inOutput: func(t *testing.T, stdout string) string {
		var res struct {
			DryRun struct{ Status, Error string } `json:"dry_run"`
		}
		require.NoError(t, json.Unmarshal([]byte(stdout), &res), stdout)
		assert.Equal(t, db.RunFailed, res.DryRun.Status)
		_, reason, _ := strings.Cut(res.DryRun.Error, automations.ErrNameTool+": the model call failed: ")
		return reason
	}},
	{command: "briefing generate", name: "before the move", prepare: func(t *testing.T, w *waitCLI) []string {
		seedTracksDigest(t, w.d)
		return nil
	}},
	{command: "briefing generate", name: "through the recipe", prepare: func(t *testing.T, w *waitCLI) []string {
		seedTracksDigest(t, w.d)
		w.moved(t, morningBriefID)
		return nil
	}},
	{command: "catchup feedback", prepare: func(t *testing.T, w *waitCLI) []string {
		seedTracksDigest(t, w.d)
		now := float64(time.Now().Add(time.Hour).Unix())
		id, err := w.d.InsertCatchupRecap(now-86400, now, 0)
		require.NoError(t, err)
		require.NoError(t, w.d.FinishCatchupRecap(id, "quiet", `{"topics":[{"title":"Plan","narrative":"n","priority":"low","refs":[]}]}`,
			"{}", "", 0, 0, 0))
		w.cloudSays(t, `{"rules":[],"regenerate":true}`)
		return []string{fmt.Sprint(id), "--topic", "0", "--rating", "down", "--comment", "the title is misleading"}
	}, says: []string{"Recorded feedback on recap 1, topic 0."}, cloudCalls: 1, stores: []string{"feedback"}},
	{command: "catchup run", prepare: func(t *testing.T, w *waitCLI) []string {
		seedTracksDigest(t, w.d)
		return []string{"--preset", "today", "--json"}
	}, inOutput: func(t *testing.T, stdout string) string {
		var res struct{ Status, Error string }
		require.NoError(t, json.Unmarshal([]byte(stdout), &res), stdout)
		assert.Equal(t, "failed", res.Status)
		return res.Error
	}},
	{command: "digest generate", prepare: func(t *testing.T, w *waitCLI) []string {
		w.messages(t, 5)
		return nil
	}},
	{command: "digest generate", name: "with progress", prepare: func(t *testing.T, w *waitCLI) []string {
		w.messages(t, 5)
		return []string{"--progress-json"}
	}, inOutput: progressError},
	{command: "ideas mine", name: "mail", prepare: func(t *testing.T, w *waitCLI) []string {
		seedIdeasMail(t, w.c3CLI, time.Now().Add(-3*time.Hour))
		cliBuiltinGenerator = cliPooledGenerator
		return nil
	}},
	{command: "ideas mine", name: "mail, and another pass fails", prepare: func(t *testing.T, w *waitCLI) []string {
		seedIdeasMail(t, w.c3CLI, time.Now().Add(-3*time.Hour))
		cliBuiltinGenerator = cliPooledGenerator
		w.exec(t, `ALTER TABLE linear_accounts RENAME TO linear_accounts_hidden`)
		return nil
	}, says: []string{"proposed=0"}},
	{command: "ideas mine", name: "through the recipe", prepare: func(t *testing.T, w *waitCLI) []string {
		w.ideaTopic(t)
		w.moved(t, ideaFinderID)
		return nil
	}},
	{command: "ideas mine", name: "in the past", prepare: func(t *testing.T, w *waitCLI) []string {
		w.ideaTopic(t)
		return []string{"--from", time.Now().AddDate(0, 0, -2).Format(time.DateOnly)}
	}},
	{command: "inbox setup draft", stdin: `{"words": "anything from Anna"}`, prepare: args("--json")},
	{command: "meeting-prep", prepare: func(t *testing.T, w *waitCLI) []string {
		seedRecapEvent(t, w.d, "evt")
		return []string{"evt"}
	}},
	{command: "meeting-prep", name: "recap", prepare: func(t *testing.T, w *waitCLI) []string {
		seedRecapEvent(t, w.d, "evt")
		return []string{"recap", "--event-id", "evt", "--text", "we agreed the budget"}
	}},
	{command: "meeting-prep", name: "transcript recap", prepare: func(t *testing.T, w *waitCLI) []string {
		return []string{"transcript", "recap", w.transcript(t)}
	}, inOutput: func(t *testing.T, stdout string) string {
		var res struct {
			OK    bool   `json:"recap_ok"`
			Error string `json:"recap_error"`
		}
		require.NoError(t, json.Unmarshal([]byte(stdout), &res), stdout)
		assert.False(t, res.OK)
		return res.Error
	}},
	{command: "meeting-prep", name: "transcript notes", prepare: func(t *testing.T, w *waitCLI) []string {
		return []string{"transcript", "notes", w.transcript(t)}
	}},
	{command: "meeting-prep", name: "transcript chapters", prepare: func(t *testing.T, w *waitCLI) []string {
		return []string{"transcript", "chapters", w.transcript(t)}
	}},
	{command: "meeting-prep", name: "transcript followup", prepare: func(t *testing.T, w *waitCLI) []string {
		return []string{"transcript", "followup", w.transcript(t)}
	}},
	{command: "memory consolidate", prepare: func(t *testing.T, w *waitCLI) []string {
		w.messages(t, 5)
		return nil
	}, stores: []string{"memory_nodes", "memory_aliases"}},
	{command: "memory digest-compare", prepare: func(t *testing.T, w *waitCLI) []string {
		w.messages(t, 1)
		var from, to float64
		var ts string
		require.NoError(t, w.d.QueryRow(`SELECT ts, ts_unix - 1, ts_unix + 1 FROM messages`).Scan(&ts, &from, &to))
		_, err := w.d.UpsertDigest(db.Digest{ChannelID: "C1", Type: "channel", PeriodFrom: from, PeriodTo: to, Summary: "legacy", MessageCount: 1, Model: "m"})
		require.NoError(t, err)
		vault, err := memory.OpenVault(memoryVaultPath(w.cfg))
		require.NoError(t, err)
		_, err = vault.WriteNodes([]memory.Node{{ID: memory.NewID("episode"), Type: "episode", Tier: "short", Status: "active", Title: "Plan",
			Body: "# Plan\n\n## Story\nA review.\n\n## Outcome\nDone.\n\n## Provenance\n- C1 " + ts + "\n"}},
			memory.CommitMsg{Op: "extract", Summary: "ep", Cause: "seed"})
		require.NoError(t, err)
		_, err = memory.Reconcile(vault, w.d, t.Logf)
		require.NoError(t, err)
		return []string{"--out", filepath.Join(t.TempDir(), "report.md")}
	}},
	{command: "people generate", prepare: func(t *testing.T, w *waitCLI) []string {
		w.peopleMessages(t)
		return nil
	}, cloudCalls: 1},
	{command: "people generate", name: "some cards made", prepare: func(t *testing.T, w *waitCLI) []string {
		w.peopleMessages(t)
		w.cloudSays(t, onePeopleCard)
		return nil
	}, says: []string{"Generated 1 people card(s)."}, cloudCalls: 2, stores: []string{"people_cards", "people_card_summaries"}},
	{command: "people generate", name: "with progress", prepare: func(t *testing.T, w *waitCLI) []string {
		w.peopleMessages(t)
		return []string{"--progress-json"}
	}, inOutput: progressError, cloudCalls: 1},
	{command: "profile style-sample", prepare: func(t *testing.T, w *waitCLI) []string {
		w.messages(t, 5)
		return nil
	}},
	{command: "reaction-commands poll", name: "before the move", prepare: func(t *testing.T, w *waitCLI) []string {
		pollReaction(t, w.c3CLI)
		return nil
	}},
	{command: "reaction-commands poll", name: "through the recipe", prepare: func(t *testing.T, w *waitCLI) []string {
		pollReaction(t, w.c3CLI)
		w.moved(t, reactionsID)
		return nil
	}},
	{command: "slack backfill", prepare: func(t *testing.T, w *waitCLI) []string {
		w.d, _ = slackBackfillEnv(t, "T_HOME")
		w.keepOnThisMac(t)
		return []string{"--account", "1", "--from", "2026-03-13", "--to", "2026-03-13"}
	}, says: []string{"the messages are saved", "--to 2026-03-13"}, stores: []string{"channels", "messages", "users"}},
	{command: "targets extract", prepare: args("--text", "please send the report by Friday")},
	{command: "tracks generate", name: "before the move", prepare: func(t *testing.T, w *waitCLI) []string {
		seedTracksDigest(t, w.d)
		return nil
	}},
	{command: "tracks generate", name: "through the recipe", prepare: func(t *testing.T, w *waitCLI) []string {
		seedTracksDigest(t, w.d)
		w.moved(t, trackMyThreadsID)
		return []string{"--progress-json"}
	}},
	{command: "tracks scan", prepare: func(t *testing.T, w *waitCLI) []string {
		w.moved(t, customTracksID)
		id, _ := w.watchedTrack(t, "refunds")
		w.exec(t, `UPDATE tracks SET last_run_at = ? WHERE id = ?`, time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), id)
		seedInbox(t, w.d, "refund approved")
		return []string{fmt.Sprint(id)}
	}},
}

// ideaTopic seeds a digest topic with an idea to consolidate.
func (w *waitCLI) ideaTopic(t *testing.T) {
	t.Helper()
	const ts = "1773403200.000100"
	require.NoError(t, w.d.UpsertMessage(db.Message{ChannelID: "C1", UserID: "U002", Text: "let us try X", TS: ts}))
	seedTracksDigest(t, w.d)
	idea, err := json.Marshal([]digest.IdeaCandidate{{Text: "try X", By: "@bob", MessageTS: ts}})
	require.NoError(t, err)
	w.exec(t, `UPDATE digest_topics SET ideas = ?`, string(idea))
}

// peopleMessages seeds enough of the owner's and a partner's messages of the
// last days for the people batch.
func (w *waitCLI) peopleMessages(t *testing.T) {
	t.Helper()
	base := time.Now().AddDate(0, 0, -2)
	w.exec(t, `UPDATE slack_accounts SET current_user_id = '1:U001'`)
	for _, id := range []string{"1:U001", "1:U002"} {
		require.NoError(t, w.d.UpsertUser(db.User{ID: id, Name: id}))
	}
	for i := range 40 {
		require.NoError(t, w.d.UpsertMessage(db.Message{ChannelID: "C1", UserID: []string{"1:U001", "1:U002"}[i%2],
			Text: "please review <@U001> <@U002>", TS: fmt.Sprintf("%d.000100", base.Unix()+int64(i))}))
	}
}

// onePeopleCard is a people batch reply that leaves the owner out.
const onePeopleCard = `[{"user_id":"1:U002","summary":"s","communication_style":"driver","decision_role":"contributor"}]`

func TestLocalOnly_PeopleGenerateRecordsTheCardsItMade(t *testing.T) {
	w := newWaitCLI(t)
	w.peopleMessages(t)
	w.cloudSays(t, onePeopleCard)
	code, _, _ := execKeyCLI(t, []*cobra.Command{peopleGenerateCmd}, "", "people", "generate")
	require.Equal(t, 1, code)
	var items, tokens int
	var msg string
	require.NoError(t, w.d.QueryRow(`SELECT items_found, input_tokens, error_msg FROM pipeline_runs WHERE pipeline = 'people'`).
		Scan(&items, &tokens, &msg))
	assert.Equal(t, 1, items)
	assert.Positive(t, tokens)
	assert.Contains(t, msg, localDown)
}

// The pipelines after a sync say which work waits, also beside cards that
// were made.
func TestLocalOnly_PostSyncPipelinesSayWhatWaits(t *testing.T) {
	w := newWaitCLI(t)
	w.messages(t, 5)
	w.peopleMessages(t)
	w.cloudSays(t, onePeopleCard)
	w.exec(t, `INSERT INTO digests (channel_id, type, period_from, period_to, summary, message_count, model, situations) VALUES ('C1', 'channel', ?, ?, 's', 5, 'm', '[{"topic":"plan","type":"review","participants":[{"user_id":"1:U002","role":"author"}]}]')`,
		time.Now().AddDate(0, 0, -3).Unix(), time.Now().AddDate(0, 0, -2).Unix())
	out := captureStdout(t, func() { runPostSyncPipelines(context.Background(), w.d, w.cfg, log.New(io.Discard, "", 0)) })
	assert.Contains(t, out, "Digest error: "+localDown)
	assert.Contains(t, out, "Generated 1 people card(s); others wait: "+localDown)
}

// localWaitBookkeeping are the tables a failed run may write to: the runs
// themselves, and what every CLI start syncs.
var localWaitBookkeeping = []string{"pipeline_runs", "pipeline_steps", "automations", "automation_runs", "automation_run_steps",
	"catchup_recaps"}

// Every owner's action that needs the local model fails at once with the
// reason alone: no cloud call, nothing queued, nothing stored.
func TestLocalOnly_OwnerCommandsFailWithTheReason(t *testing.T) {
	for _, c := range localWaitCases {
		t.Run(strings.TrimSpace(c.command+" "+c.name), func(t *testing.T) {
			w := newWaitCLI(t)
			full := append(strings.Fields(c.command), c.prepare(t, w)...)
			before := allTableCounts(t, w.d)
			cmd, _, err := rootCmd.Find(full)
			require.NoError(t, err)
			for p := cmd; p != rootCmd; p = p.Parent() { // another test may have set a command's own writer
				p.SetOut(nil)
				p.SetErr(nil)
			}

			code, stdout, stderr := execKeyCLI(t, []*cobra.Command{cmd}, c.stdin, full...)

			if c.inOutput != nil {
				assert.Equal(t, 0, code, stderr)
				assert.Equal(t, localDown, c.inOutput(t, stdout))
			} else {
				assert.Equal(t, 1, code, "%s\n%s", stdout, stderr)
				lines := strings.Split(strings.TrimSpace(stderr), "\n")
				assert.Equal(t, localDown, lines[len(lines)-1])
				if !strings.HasPrefix(localAnswers[c.command].shown, "the terminal") {
					assert.Contains(t, stderr[:min(len(stderr), 300)], localDown, "the app shows 300 characters of stderr")
				}
			}
			for _, s := range c.says {
				assert.Contains(t, stdout, s)
			}
			calls, err := os.ReadFile(w.cloudMark)
			if !os.IsNotExist(err) {
				require.NoError(t, err)
			}
			assert.Equal(t, c.cloudCalls, strings.Count(string(calls), "called"), "calls to the cloud")
			after := allTableCounts(t, w.d)
			assert.Zero(t, after["ai_local_state"], "an owner's action never waits")
			for _, name := range append(c.stores, localWaitBookkeeping...) {
				delete(before, name)
				delete(after, name)
			}
			for name := range after {
				if strings.Contains(name, "_fts") { // the index of a table counted here
					delete(before, name)
					delete(after, name)
				}
			}
			assert.Equal(t, before, after)
		})
	}
}
