package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
)

const (
	slackMarker   = "zebrafinch-slack"
	mailMarker    = "zebrafinch-mail"
	meetingMarker = "zebrafinch-meeting"
	chatMarker    = "zebrafinch-chat"
	imapMarker    = "zebrafinch-imap"
	watchMarker   = "zebrafinch-watch"
)

// rawFixture is a database where every kept source holds its marker, and a
// registry with the tools that can return one. ticked is what the setting says
// now; a test changes it between calls.
type rawFixture struct {
	reg    *Registry
	ticked []string
}

func newRawFixture(t *testing.T) *rawFixture {
	t.Helper()
	d := db.OpenTestDB(t)
	run := func(q string, args ...any) {
		t.Helper()
		_, err := d.Exec(q, args...)
		require.NoError(t, err, q)
	}
	run(`INSERT INTO channels (id, name, type) VALUES ('1:C1', 'general', 'public')`)
	run(`INSERT INTO users (id, name) VALUES ('1:U1', 'anna')`)
	run(`INSERT INTO messages (channel_id, ts, user_id, text) VALUES ('1:C1', '1750000000.000100', '1:U1', ?)`, slackMarker+" PROJ-1")
	run(`INSERT INTO google_accounts (id, email, gmail_enabled) VALUES (1, 'owner@example.com', 1)`)
	run(`INSERT INTO gmail_messages (id, thread_id, account_id, subject, snippet, body_text, from_email, internal_date)
		VALUES ('g1', 't1', 1, ?, ?, ?, 'anna@example.com', '2026-09-11T10:00:00Z')`, mailMarker, mailMarker, mailMarker)
	run(`INSERT INTO meeting_transcripts (id, title, transcript_text, created_at, updated_at)
		VALUES (7, 'Release sync', ?, '2026-09-11T10:00:00Z', '2026-09-11T10:00:00Z')`, meetingMarker+" PROJ-1 LIN-1")
	run(`INSERT INTO meeting_recaps (id, source_text, recap_json, created_at, updated_at)
		VALUES (3, ?, '{"summary":"recap words"}', '2026-09-11T12:00:00Z', '2026-09-11T12:00:00Z')`, meetingMarker)
	db.SeedTestJiraAccount(t, d)
	seedJiraIssue(t, d, "PROJ-1", "issue words", false)
	run(`INSERT INTO issue_slack_links (tracker, issue_key, channel_id, message_ts, link_type)
		VALUES ('jira', 'PROJ-1', '1:C1', '1750000000.000100', 'mention')`)
	run(`INSERT INTO ideas (id, kind, title, essence, status) VALUES (9, 'idea', 'idea words', 'essence', 'active')`)
	for source, quote := range map[string]string{"slack": slackMarker, "gmail": mailMarker, "meeting": meetingMarker, "chat": chatMarker, "imap": imapMarker, "jira": "jira words"} {
		run(`INSERT INTO idea_mentions (idea_id, source, quote, author) VALUES (9, ?, ?, 'Anna')`, source, quote)
	}
	for trigger, snippet := range map[string]string{"dm": slackMarker, "email_received": mailMarker, "stream": chatMarker, "jira_assigned": "jira words"} {
		run(`INSERT INTO inbox_items (channel_id, message_ts, sender_user_id, trigger_type, snippet, ai_reason)
			VALUES ('1:C1', ?, '1:U1', ?, ?, 'why words')`, trigger, trigger, snippet)
	}
	run(`INSERT INTO tracks (id, text, source_refs) VALUES (5, 'track words', ?)`,
		`[{"ts":"1750000000.000100","author":"anna","text":"`+slackMarker+`"}]`)
	run(`INSERT INTO automations (id, scope, slug, path) VALUES (1, 'personal', 'watch-6', 'watch-6.md'), (2, 'personal', 'watch-8', 'watch-8.md')`)
	run(`INSERT INTO tracks (id, text, origin, instruction, automation_id) VALUES (6, 'watch words', 'custom', ?, 1),
		(8, 'plain words', 'custom', 'watch the refund', 2), (10, 'own words', 'custom', 'watch the invoice', NULL)`, watchMarker)
	for i, doc := range []struct{ id, source, text string }{
		{"slack:1", "slack", slackMarker}, {"gmail:1", "gmail", mailMarker},
		{"transcript:7", "transcript", meetingMarker}, {"recap:3", "recap", "recap words"},
	} {
		run(`INSERT INTO kb_documents (id, source, title, doc_time, doc_time_unix, anchor_json, chunk_count, content_hash)
			VALUES (?, ?, ?, '2026-09-11T10:00:00Z', 1, '{"id":"1"}', 1, 'h')`, doc.id, doc.source, doc.text)
		run(`INSERT INTO kb_chunks (id, doc_id, idx, body, title) VALUES (?, ?, 0, ?, ?)`, i+1, doc.id, doc.text+" quokka", doc.text)
	}

	f := &rawFixture{reg: New(d)}
	f.reg.SetHiddenSources(func() []string { return f.ticked })
	f.reg.SetRecipeSources(func(id int64) []string { // recipe 1 may read mail, recipe 2 nothing raw
		return map[int64][]string{1: {config.LocalOnlyEmail}}[id]
	})
	for _, tool := range []*Tool{
		NewListMessages(), NewListEmails(), NewGetEmail(), NewListTranscripts(), NewGetTranscript(),
		NewGetMeetingRecap(), NewGetTaskContext(), NewGetIdea(), NewListInbox(), NewGetTrack(), NewListTracks(),
		NewSearchKnowledge(), NewGetKnowledgeDocument(),
	} {
		require.NoError(t, f.reg.Register(tool))
	}
	return f
}

// read calls the tool and returns its answer, or its refusal, as the text a
// model gets.
func (f *rawFixture) read(name, args string, b Binding) (string, error) {
	res, err := f.reg.CallRead(context.Background(), name, json.RawMessage(args), b)
	if err != nil {
		return err.Error(), err
	}
	raw, err := json.Marshal(res)
	return string(raw), err
}

// rawCase is one read that returns markers: under which source each hides
// ("" = hidden while anything is ticked), and what must stay readable.
type rawCase struct {
	tool, args string
	markers    map[string]string
	stays      string
	refused    bool
}

func rawCases() []rawCase {
	const slack, email, meetings = config.LocalOnlySlack, config.LocalOnlyEmail, config.LocalOnlyMeetings
	return []rawCase{
		{tool: "list_messages", args: `{"channel":"general"}`, markers: map[string]string{slackMarker: slack}, refused: true},
		{tool: "list_emails", args: `{"account":"owner@example.com"}`, markers: map[string]string{mailMarker: email}, refused: true},
		{tool: "get_email", args: `{"account":"owner@example.com","id":"g1"}`, markers: map[string]string{mailMarker: email}, refused: true},
		{tool: "get_transcript", args: `{"id":7}`, markers: map[string]string{meetingMarker: meetings}, refused: true},
		{tool: "list_transcripts", args: `{"query":"zebrafinch"}`, markers: map[string]string{meetingMarker: meetings}, stays: "Release sync"},
		{tool: "get_meeting_recap", args: `{"id":3}`, markers: map[string]string{meetingMarker: meetings}, stays: "recap words"},
		{tool: "get_task_context", args: `{"key":"PROJ-1"}`, markers: map[string]string{slackMarker: slack, meetingMarker: meetings}, stays: "issue words"},
		{tool: "get_idea", args: `{"id":9}`, markers: map[string]string{slackMarker: slack, mailMarker: email, imapMarker: email, meetingMarker: meetings, chatMarker: ""}, stays: "jira words"},
		{tool: "list_inbox", args: `{}`, markers: map[string]string{slackMarker: slack, mailMarker: email, chatMarker: ""}, stays: "jira words"},
		{tool: "get_track", args: `{"id":5}`, markers: map[string]string{slackMarker: slack}, stays: "track words"},
		{tool: "get_track", args: `{"id":6}`, markers: map[string]string{watchMarker: email}, stays: "watch words"},
		{tool: "list_tracks", args: `{}`, markers: map[string]string{slackMarker: slack, watchMarker: email}, stays: "1750000000.000100"},
		{tool: "search_knowledge", args: `{"queries":["quokka"]}`, markers: map[string]string{slackMarker: slack, mailMarker: email, meetingMarker: meetings}, stays: "recap words"},
		{tool: "search_knowledge", args: `{"queries":["quokka"],"sources":["gmail","imap"]}`, markers: map[string]string{mailMarker: email}, refused: true},
		{tool: "get_knowledge_document", args: `{"ref":"slack:1"}`, markers: map[string]string{slackMarker: slack}, refused: true},
	}
}

// Every tool that can return raw text, with each source ticked, with nothing
// ticked, and for a model on this Mac.
func TestRaw_EveryToolHidesTickedSources(t *testing.T) {
	f := newRawFixture(t)
	for _, tc := range rawCases() {
		for _, ticked := range [][]string{nil, {config.LocalOnlySlack}, {config.LocalOnlyEmail}, {config.LocalOnlyMeetings}, AllLocalSources()} {
			for _, local := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s%s/%v/local=%v", tc.tool, tc.args, ticked, local), func(t *testing.T) {
					f.ticked = ticked
					out, err := f.read(tc.tool, tc.args, Binding{Surface: AutomationSurface, LocalModel: local})
					hid := false
					for marker, source := range tc.markers {
						hides := !local && len(ticked) > 0 && (source == "" || contains(ticked, source))
						hid = hid || hides
						if hides {
							assert.NotContains(t, out, marker)
						} else {
							assert.Contains(t, out, marker)
						}
					}
					if tc.refused && hid {
						assert.ErrorIs(t, err, ErrKeptOnThisMac)
						var ve *ValidationError
						assert.ErrorAs(t, err, &ve)
						assert.Contains(t, out, "kept on this Mac")
						return
					}
					require.NoError(t, err)
					assert.Contains(t, out, tc.stays)
					if hid && tc.tool != "get_track" && tc.tool != "list_tracks" {
						assert.Contains(t, out, "kept on this Mac", "the model learns why something is missing")
					}
				})
			}
		}
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// A watch's instruction is hidden only while its recipe may read a ticked
// source, and the reader is told so. Without the recipes' sources any counts,
// and so does it without the recipe: track 10 may be the track of a deleted one.
func TestRaw_WatchInstruction(t *testing.T) {
	f := newRawFixture(t)
	read := func(id string) string {
		out, err := f.read("get_track", `{"id":`+id+`}`, Binding{})
		require.NoError(t, err)
		return out
	}
	f.ticked = AllLocalSources()
	assert.Contains(t, read("6"), KeptOnThisMac(config.LocalOnlyEmail))
	assert.Contains(t, read("8"), "watch the refund")
	assert.NotContains(t, read("10"), "watch the invoice")
	assert.Contains(t, read("10"), KeptOnThisMac(AllLocalSources()...))
	f.reg.SetRecipeSources(nil)
	assert.NotContains(t, read("8"), "watch the refund")
	assert.NotContains(t, read("10"), "watch the invoice")
	f.ticked = []string{config.LocalOnlyMeetings}
	assert.NotContains(t, read("10"), "watch the invoice", "any one source is enough")
	f.ticked = nil
	assert.Contains(t, read("6"), watchMarker)
	assert.Contains(t, read("10"), "watch the invoice")
}

// Every trigger the Inbox can hold is classified; an unknown one is hidden while
// anything is.
func TestInboxTriggerSource(t *testing.T) {
	for trigger, want := range map[string]string{
		"mention": "slack", "dm": "slack", "thread_reply": "slack", "reaction": "slack",
		"email_received": "email", "email_cc": "email", "stream": "", "teams_message": "",
	} {
		local, raw := inboxTriggerSource(trigger)
		assert.True(t, raw, trigger)
		assert.Equal(t, want, local, trigger)
	}
	for _, trigger := range []string{"jira_assigned", "linear_assigned", "calendar_invite", "decision_made", "briefing_ready", "target_due"} {
		_, raw := inboxTriggerSource(trigger)
		assert.False(t, raw, trigger)
	}
}

// The table the Desktop reads too (LocalOnlySettingsTests.testRawOrigins)
// names every trigger the database takes.
func TestInboxTriggerOrigins(t *testing.T) {
	raw, err := os.ReadFile("testdata/inbox_trigger_origins.json")
	require.NoError(t, err)
	var table struct{ Origins map[string]string }
	require.NoError(t, json.Unmarshal(raw, &table))
	for trigger, want := range table.Origins {
		local, raw := inboxTriggerSource(trigger)
		got := local
		switch {
		case !raw:
			got = "none"
		case local == "":
			got = "any"
		}
		assert.Equal(t, want, got, trigger)
	}

	var ddl string
	require.NoError(t, db.OpenTestDB(t).QueryRow(`SELECT sql FROM sqlite_master WHERE name = 'inbox_items'`).Scan(&ddl))
	check := regexp.MustCompile(`trigger_type IN \(([^)]*)\)`).FindStringSubmatch(ddl)
	require.Len(t, check, 2, ddl)
	triggers := regexp.MustCompile(`'([a-z_]+)'`).FindAllStringSubmatch(check[1], -1)
	require.NotEmpty(t, triggers)
	for _, trigger := range triggers {
		assert.Contains(t, table.Origins, trigger[1])
	}
}

// The refusal and the note name only the kept sources that were asked for.
func TestSearchKnowledge_NamesOnlyTheSourcesAskedFor(t *testing.T) {
	f := newRawFixture(t)
	f.ticked = AllLocalSources()
	out, err := f.read("search_knowledge", `{"queries":["quokka"],"sources":["jira"]}`, Binding{})
	require.NoError(t, err)
	assert.NotContains(t, out, "hidden_note")
	out, err = f.read("search_knowledge", `{"queries":["quokka"],"sources":["jira","gmail"]}`, Binding{})
	require.NoError(t, err)
	assert.Contains(t, out, KeptOnThisMac("email"))
	out, err = f.read("search_knowledge", `{"queries":["quokka"],"sources":["gmail"]}`, Binding{})
	require.ErrorIs(t, err, ErrKeptOnThisMac)
	assert.Equal(t, KeptOnThisMac("email"), out)
}

func TestRawSourcesOf(t *testing.T) {
	search := NewSearchKnowledge()
	for args, want := range map[string][]string{
		`{"sources":["jira","guide"]}`:   nil,
		`{"sources":["slack","jira"]}`:   {"slack"},
		`{"sources":["imap"]}`:           {"email"},
		`{"sources":["idea"]}`:           AllLocalSources(),
		`{"sources":["not_classified"]}`: AllLocalSources(),
		`{"sources":[]}`:                 AllLocalSources(),
		`{"sources":"jira"}`:             AllLocalSources(),
		`{"sources":["jira"],"quer`:      AllLocalSources(),
		``:                               AllLocalSources(),
	} {
		assert.Equal(t, want, search.RawSourcesOf(json.RawMessage(args)), args)
	}
	emails := NewListEmails()
	assert.Equal(t, emails.RawSources, emails.RawSourcesOf(json.RawMessage(`{"sources":["jira"]}`)))
}

// The Linear dossier takes its threads and meetings from the same helpers with
// its own keys.
func TestRaw_LinearTaskContext(t *testing.T) {
	f := newRawFixture(t)
	call := Call{hidden: AllLocalSources()}
	got := linearTaskContext(f.reg.db, &db.LinearIssueDossier{Key: "LIN-1", Title: "issue words"}, call)
	assert.Empty(t, got.Threads)
	for _, m := range got.Meetings {
		assert.NotContains(t, m.Snippet, meetingMarker)
	}
	require.NotEmpty(t, linearTaskContext(f.reg.db, &db.LinearIssueDossier{Key: "LIN-1"}, Call{}).Meetings)
}

// A source ticked while a session is open is hidden from its next call.
func TestRaw_SettingIsReadPerCall(t *testing.T) {
	f := newRawFixture(t)
	b := Binding{Surface: "main", ConversationID: 1}
	out, err := f.read("get_transcript", `{"id":7}`, b)
	require.NoError(t, err)
	require.Contains(t, out, meetingMarker)

	f.ticked = []string{config.LocalOnlyMeetings}
	out, err = f.read("get_transcript", `{"id":7}`, b)
	require.ErrorIs(t, err, ErrKeptOnThisMac)
	assert.Equal(t, "Meetings is kept on this Mac, so its raw content isn't available here. Summaries are."+
		getTranscriptHint, out)

	f.ticked = nil
	_, err = f.read("get_transcript", `{"id":7}`, b)
	require.NoError(t, err)
}

// A refused read spends the budget and writes its one audit line like any other
// failed call (READ-01, READ-02).
func TestRaw_RefusalIsCountedAndAudited(t *testing.T) {
	lines := captureAudit(t)
	f := newRawFixture(t)
	f.reg.SetReadLimits(testLimits(1, 1000))
	f.ticked = []string{config.LocalOnlySlack}
	b := Binding{ConversationID: 1}
	out, err := f.read("list_messages", `{"query":"zebrafinch"}`, b)
	require.ErrorIs(t, err, ErrKeptOnThisMac)
	assert.Equal(t, KeptOnThisMac("slack"), out)
	got := lines()
	require.Len(t, got, 1)
	assert.Equal(t, "error", got[0]["result"])
	_, err = f.read("list_messages", `{"query":"zebrafinch"}`, b)
	require.ErrorIs(t, err, ErrReadLimit)
}

func TestKeptOnThisMac(t *testing.T) {
	assert.Equal(t, "Slack is kept on this Mac, so its raw content isn't available here. Summaries are.", KeptOnThisMac("slack"))
	assert.Equal(t, "Slack, Email and Meetings are kept on this Mac, so their raw content isn't available here. Summaries are.",
		KeptOnThisMac("meetings", "email", "slack"))
}

// The Desktop words the same refusal (LocalOnlySettings.refusal(after:)); its
// test holds the same two texts.
func TestKeptAfterRead(t *testing.T) {
	assert.Equal(t, "Email is kept on this Mac, and this run may have read it with list_emails, so it can no longer use a cloud model. "+
		"Use llm(), which runs on this Mac, or untick Email in Settings → AI → On This Mac Only.",
		KeptAfterRead([]string{"email"}, []string{"list_emails"}))
	assert.Equal(t, "Slack and Meetings are kept on this Mac, and this run may have read them with search_knowledge and agent(), so it can no longer use a cloud model. "+
		"Use llm(), which runs on this Mac, or untick Slack and Meetings in Settings → AI → On This Mac Only.",
		KeptAfterRead([]string{"meetings", "slack"}, []string{"search_knowledge", "agent()"}))
}

// READ-01's second half: a CompanyData tool says what it does with raw text.
func TestRead01_RawMarkRequired(t *testing.T) {
	schema := &jsonschema.Schema{Type: "object"}
	problems := func(tool Tool) []string {
		tool.InputSchema, tool.Access, tool.CompanyData = schema, AccessRead, true
		return UndecidedReadTools([]*Tool{&tool})
	}
	slack := []string{config.LocalOnlySlack}
	assert.NotEmpty(t, problems(Tool{Name: "list_new"}), "no mark")
	assert.NotEmpty(t, problems(Tool{Name: "list_new", RawText: RawProcessed}), "processed without a reason")
	assert.NotEmpty(t, problems(Tool{Name: "list_new", RawText: RawRefuse}), "refuse without sources")
	assert.NotEmpty(t, problems(Tool{Name: "list_new", RawText: RawFilter, RawSources: []string{"jira"}}), "a source that cannot be kept")
	assert.NotEmpty(t, problems(Tool{Name: "get_digest", RawText: RawFilter, RawSources: slack}), "a reason for a tool that is not processed")
	assert.Empty(t, problems(Tool{Name: "list_new", RawText: RawFilter, RawSources: slack}))
	assert.Empty(t, problems(Tool{Name: "get_digest", RawText: RawProcessed}))
}

func TestHideTrackQuotes(t *testing.T) {
	assert.JSONEq(t, `[{"ts":"1.2","author":"anna"},{"digest_id":3,"topic_id":4}]`,
		hideTrackQuotes(`[{"ts":"1.2","author":"anna","text":"secret","quote":"secret"},{"digest_id":3,"topic_id":4}]`))
	assert.Equal(t, "[]", hideTrackQuotes(`secret`))
	assert.Equal(t, "[]", hideTrackQuotes(`["secret"]`))
	assert.Equal(t, "", hideTrackQuotes(""))
}

// OnRawRead gets the sources a call can give raw, whatever is ticked: those
// hidden from it are left out, and a refused call names none.
func TestRaw_OnRawReadNamesWhatTheCallGives(t *testing.T) {
	const slack, email, meetings = config.LocalOnlySlack, config.LocalOnlyEmail, config.LocalOnlyMeetings
	f := newRawFixture(t)
	for _, tc := range []struct {
		tool, args string
		ticked     []string
		local      bool
		want       []string
	}{
		{tool: "get_transcript", args: `{"id":7}`, want: []string{meetings}},
		{tool: "get_transcript", args: `{"id":7}`, ticked: []string{slack}, want: []string{meetings}},
		{tool: "get_transcript", args: `{"id":7}`, ticked: []string{meetings}},
		{tool: "get_transcript", args: `{"id":7}`, ticked: []string{meetings}, local: true, want: []string{meetings}},
		{tool: "get_task_context", args: `{"key":"PROJ-1"}`, ticked: []string{slack}, want: []string{meetings}},
		{tool: "search_knowledge", args: `{"queries":["quokka"],"sources":["gmail"]}`, want: []string{email}},
		{tool: "search_knowledge", args: `{"queries":["quokka"],"sources":["jira"]}`},
	} {
		f.ticked = tc.ticked
		var got []string
		_, _ = f.read(tc.tool, tc.args, Binding{Surface: AutomationSurface, LocalModel: tc.local,
			OnRawRead: func(sources []string) error { got = append(got, sources...); return nil }})
		assert.Equal(t, tc.want, got, "%s%s, ticked %v, local %v", tc.tool, tc.args, tc.ticked, tc.local)
	}

	f.ticked = nil
	out, err := f.read("get_transcript", `{"id":7}`, Binding{Surface: AutomationSurface,
		OnRawRead: func([]string) error { return os.ErrPermission }})
	require.ErrorIs(t, err, os.ErrPermission, "a read that cannot be noted is not made")
	assert.NotContains(t, out, meetingMarker)
}
