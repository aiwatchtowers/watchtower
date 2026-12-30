package cmd

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/kb"
	"watchtower/internal/meeting"
	"watchtower/internal/memory"
	"watchtower/internal/prompts"
)

// utc formats at as the tables keep it.
func utc(at time.Time) string { return at.UTC().Format("2006-01-02T15:04:05Z") }

// seedProof fills the workspace with raw text of every source, a marker of its
// own in each place that keeps some.
func seedProof(t *testing.T, e *proofEnv) {
	t.Helper()
	now := time.Now()
	hourAgo := utc(now.Add(-time.Hour))

	// Slack messages of the owner and of another person.
	for i := range 6 {
		ts := fmt.Sprintf("%d.000100", now.Add(-3*time.Hour).Unix()+int64(i))
		require.NoError(t, e.d.UpsertMessage(db.Message{ChannelID: "C1", UserID: []string{"U001", "U002"}[i%2], TS: ts,
			Text: "please review the budget plan <@U001> " + mark("slack", "message")}))
	}

	// Mail of a Gmail account and of an IMAP one.
	e.add(t, "gmail", `INSERT INTO google_accounts (email, label, gmail_enabled) VALUES ('alice@example.com', 'Work', 1)`)
	require.NoError(t, e.d.SetIdeasEmailFloor(e.ids["gmail"], float64(now.Add(-4*time.Hour).Unix())))
	e.exec(t, `INSERT INTO gmail_messages (account_id, id, thread_id, from_email, from_name, subject, snippet, body_text, internal_date, synced_at, updated_at)
		VALUES (?, 'm1', 't1', 'bob@example.com', 'Bob', ?, ?, ?, ?, ?, ?)`, e.ids["gmail"], "budget "+mark("email", "subject"),
		mark("email", "preview"), "we should cut the budget "+mark("email", "body"), hourAgo, hourAgo, hourAgo)
	e.add(t, "imap", `INSERT INTO email_accounts (provider, email_address, label, uidvalidity, ideas_email_floor) VALUES ('imap', 'alice@example.org', 'Home', 1, ?)`,
		now.Add(-4*time.Hour).Unix())
	e.exec(t, `INSERT INTO imap_messages (account_id, uid, uidvalidity, from_email, from_name, subject, snippet, body_text, internal_date, synced_at, updated_at)
		VALUES (?, 7, 1, 'bob@example.com', 'Bob', ?, ?, ?, ?, ?, ?)`, e.ids["imap"], "budget "+mark("email", "imapsubject"),
		mark("email", "imappreview"), "we should cut the budget "+mark("email", "imapbody"), hourAgo, hourAgo, hourAgo)

	// Inbox items.
	const inbox = `INSERT INTO inbox_items (channel_id, message_ts, sender_user_id, trigger_type, snippet, context, raw_text, mentions, priority, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'high', ?)`
	fresh := utc(now.Add(-time.Minute))
	e.add(t, "inbox slack", inbox, "C1", "1.1", "U002", "mention", "budget "+mark("slack", "snippet"), mark("slack", "context"),
		mark("slack", "rawtext"), "[]", fresh)
	mentions, err := json.Marshal([]map[string]string{
		{"ts": "1.2", "sender": "U002", "trigger": "mention", "text": "budget " + mark("slack", "mention")},
		{"ts": "1.3", "sender": "U002", "trigger": "mention", "text": "budget " + mark("slack", "mention")}})
	require.NoError(t, err)
	e.add(t, "inbox channel", inbox, "C1", "1.2", "U002", "mention", "budget "+mark("slack", "snippet"), "", "", string(mentions), fresh)
	e.add(t, "inbox email", inbox, fmt.Sprintf("gmail:%d", e.ids["gmail"]), "m1", "bob@example.com", "email_received",
		"budget "+mark("email", "snippet"), mark("email", "context"), mark("email", "rawtext"), "[]", fresh)

	// A digest with an idea, a track and ideas with quotes.
	first := fmt.Sprintf("%d.000100", now.Add(-3*time.Hour).Unix())
	seedTracksDigest(t, e.d)
	idea, err := json.Marshal([]digest.IdeaCandidate{{Text: "cut the budget", By: "@bob", MessageTS: first}})
	require.NoError(t, err)
	e.exec(t, `UPDATE digest_topics SET ideas = ?, key_messages = ?`, string(idea), `["`+first+`"]`)
	refs, err := json.Marshal([]map[string]string{{"ts": "1.1", "author": "@bob", "channel_id": "C1", "text": mark("slack", "trackquote")}})
	require.NoError(t, err)
	e.add(t, "track", `INSERT INTO tracks (text, context, source_refs, created_at, updated_at) VALUES ('Agree the budget', 'Bob waits', ?, ?, ?)`,
		string(refs), hourAgo, hourAgo)
	for source, quote := range map[string]string{"slack": mark("slack", "ideaquote"), "gmail": mark("email", "ideaquote"),
		"imap": mark("email", "imapideaquote"), "meeting": mark("meetings", "ideaquote")} {
		id := e.add(t, "idea "+source, `INSERT INTO ideas (kind, title, essence, status) VALUES ('idea', ?, 'budget', 'active')`, "Budget idea from "+source)
		e.exec(t, `INSERT INTO idea_mentions (idea_id, source, quote, said_at) VALUES (?, ?, ?, ?)`, id, source, "budget "+quote, hourAgo)
	}

	// A meeting: a recording of an event with another person, its recap and the
	// text the recap was made from.
	start := now.Add(-26 * time.Hour)
	e.exec(t, `INSERT INTO calendar_calendars (id, name, is_primary, is_selected) VALUES ('primary', 'Primary', 1, 1)`)
	e.exec(t, `INSERT INTO calendar_events (id, calendar_id, title, start_time, end_time, attendees) VALUES ('evt', 'primary', 'Budget sync', ?, ?,
		'[{"email":"bob@example.com","display_name":"Bob","slack_user_id":"U002"}]')`, utc(start), utc(start.Add(time.Hour)))
	segments, err := json.Marshal([]map[string]any{{"start": 0, "end": 60, "speaker": "Bob", "text": "we cut the budget " + mark("meetings", "segment")}})
	require.NoError(t, err)
	e.add(t, "transcript", `INSERT INTO meeting_transcripts (event_id, title, transcript_text, segments_json, chapters_json, duration_sec, created_at, updated_at)
		VALUES ('evt', 'Budget sync', ?, ?, ?, 60, ?, ?)`, "budget "+mark("meetings", "transcript")+strings.Repeat(" we agreed the budget.", 30), string(segments),
		`{"chapters":[{"title":"Budget","start_sec":0,"end_sec":60,"participants":["Bob"],"summary":"agreed","decisions":["the budget"],"action_items":[],"open_questions":[]}]}`,
		hourAgo, hourAgo)
	e.add(t, "recap", `INSERT INTO meeting_recaps (event_id, transcript_id, source_text, recap_json, created_at, updated_at) VALUES ('evt', ?, ?, ?, ?, ?)`,
		e.ids["transcript"], "budget "+mark("meetings", "recapsource"), `{"summary":"The budget was agreed.","key_decisions":["cut the budget"],"action_items":[],"open_questions":[]}`,
		hourAgo, hourAgo)

	// What automations left: a run whose steps read raw text.
	auto := e.add(t, "automation", `INSERT INTO automations (scope, slug, name, path) VALUES ('personal', 'digest', 'Digest', '/x/digest.md')`)
	run := e.add(t, "run", `INSERT INTO automation_runs (automation_id, trigger, status, summary, input_json) VALUES (?, 'manual', 'succeeded', ?, ?)`,
		auto, "done "+mark("slack", "runsummary"), `{"note":"`+mark("email", "runinput")+`"}`)
	for i, step := range [][2]string{{"list_messages", mark("slack", "step")}, {"get_email", mark("email", "step")}, {"get_transcript", mark("meetings", "step")}} {
		e.exec(t, `INSERT INTO automation_run_steps (run_id, seq, kind, name, args_json, result_summary, status) VALUES (?, ?, 'tool', ?, '{}', ?, 'ok')`,
			run, i+1, step[0], step[1])
	}
}

// index builds the knowledge index over the seeded workspace.
func (e *proofEnv) index(t *testing.T) {
	t.Helper()
	_, err := kb.Reindex(t.Context(), e.d, nil, time.Now())
	require.NoError(t, err)
}

// proofPath is one way text reaches a model. run starts it over the seeded
// workspace; the runner decides what the cloud may have got.
type proofPath struct {
	name    string
	answers []answer
	run     func(t *testing.T, e *proofEnv)
	// tags are the raw calls of digest.LocalCallFor the path proves.
	tags []string
	// shows are the markers the cloud gets when nothing is ticked. A path
	// without any proves nothing and fails.
	shows []string
	// noLocal: a call no model on this Mac takes (agents, images); it waits or
	// is refused, so no local payload is expected.
	noLocal bool
}

func command(args ...string) func(*testing.T, *proofEnv) {
	return func(t *testing.T, e *proofEnv) { e.cli(t, args...) }
}

// onTranscript runs a `meeting-prep transcript` command on the recording.
func onTranscript(verb string) func(*testing.T, *proofEnv) {
	return func(t *testing.T, e *proofEnv) { e.cli(t, "meeting-prep", "transcript", verb, e.id("transcript")) }
}

// savesRecording saves a second recording with `transcript save`.
func savesRecording(flags ...string) func(*testing.T, *proofEnv) {
	return func(t *testing.T, e *proofEnv) {
		segments := []byte(`[{"start":0,"end":60,"speaker":"Bob","text":"budget ` + mark("meetings", "saved") +
			strings.Repeat(" we agreed the budget.", 30) + `"}]`)
		spoken, err := meeting.ParseTranscriptSegments(segments)
		require.NoError(t, err)
		payload, err := json.Marshal(map[string]any{"transcript": meeting.RenderTranscriptSegments(spoken), "segments": json.RawMessage(segments)})
		require.NoError(t, err)
		e.cliStdin(t, string(payload), append([]string{"meeting-prep", "transcript", "save", "--stdin", "--title", "Second sync", "--duration", "60"}, flags...)...)
	}
}

// waitingRecaps makes a recap and chapters that waited, as the daemon's phase
// does (internal/daemon/waiting_recaps.go) with the daemon's own generator.
func waitingRecaps(t *testing.T, e *proofEnv) {
	e.exec(t, `DELETE FROM meeting_recaps`)
	e.exec(t, `UPDATE meeting_transcripts SET chapters_json = NULL`)
	cfg, err := config.Load(flagConfig)
	require.NoError(t, err)
	pipe := meeting.New(e.d, cfg, newDaemonRouting(cfg), nil)
	pipe.SetPromptStore(prompts.New(e.d, nil))
	for _, tag := range []string{prompts.MeetingRecap, prompts.MeetingChapters} {
		pipe.MarkWaiting(tag, e.ids["transcript"])
	}
	rows, err := pipe.WaitingResults(t.Context())
	require.NoError(t, err)
	require.Len(t, rows, 2)
	for _, row := range rows {
		// The fakes' answer is no recap: only what was sent counts.
		_ = pipe.RetryWaiting(t.Context(), row.Tag, e.ids["transcript"])
	}
}

// callPaths run the owner's command (or the pipeline) behind every raw call.
var callPaths = []proofPath{
	{name: "digest generate", run: func(t *testing.T, e *proofEnv) {
		e.exec(t, `DELETE FROM digests`) // the messages were not read yet
		secondChannel(t, e)
		e.cli(t, "digest", "generate")
	}, tags: []string{"digest.channel_batch"}, shows: []string{"slack/finance", "slack/message"}},
	{name: "digest generate, a busy channel", run: func(t *testing.T, e *proofEnv) {
		e.exec(t, `DELETE FROM digests`)
		at := time.Now().Add(-3 * time.Hour).Unix()
		for i := range config.DefaultBatchHighActivityThreshold + 1 {
			require.NoError(t, e.d.UpsertMessage(db.Message{ChannelID: "C1", UserID: "U002", TS: fmt.Sprintf("%d.000200", at+int64(i)),
				Text: "the budget " + mark("slack", "busy")}))
		}
		e.cli(t, "digest", "generate")
	}, tags: []string{"digest.channel"}, shows: []string{"slack/busy", "slack/message"}},
	{name: "tracks generate", run: command("tracks", "generate"), tags: []string{"tracks.extract_batch"}, shows: []string{"slack/message"}},
	{name: "tracks generate through the recipe", run: func(t *testing.T, e *proofEnv) {
		e.moved(t, trackMyThreadsID)
		e.cli(t, "tracks", "generate")
	}, tags: []string{"tracks.extract_batch"}, shows: []string{"slack/message"}},
	{name: "people generate", run: func(t *testing.T, e *proofEnv) {
		now := time.Now() // the cards' window ends at midnight and quotes its last day
		twoPeopleTalk(t, e, time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).Add(-2*time.Hour))
		e.cli(t, "people", "generate")
	}, tags: []string{"people.reduce"}, shows: []string{"slack/person"}},
	{name: "profile style-sample", run: command("profile", "style-sample"), tags: []string{"inbox.style_sample"}, shows: []string{"slack/message"}},
	{name: "inbox setup draft", run: func(t *testing.T, e *proofEnv) {
		namesToSetUp(t, e)
		e.cliStdin(t, `{"words": "Anything from Bob"}`, "inbox", "setup", "draft", "--json")
	}, tags: []string{"inbox.setup"}, shows: []string{"email/sender", "slack/writer"}},
	{name: "memory consolidate", run: command("memory", "consolidate"),
		tags:  []string{"memory.extract_episodes", "memory.extract_email_episodes"},
		shows: []string{"email/body", "email/subject", "slack/message"}},
	{name: "memory consolidate, two channels", run: func(t *testing.T, e *proofEnv) {
		secondChannel(t, e)
		e.cli(t, "memory", "consolidate")
	}, tags: []string{"memory.extract_episodes_batch"}, shows: []string{"slack/finance", "slack/message"}},
	{name: "memory digest-compare", run: func(t *testing.T, e *proofEnv) {
		var ts string
		require.NoError(t, e.d.QueryRow(`SELECT ts FROM messages ORDER BY ts_unix LIMIT 1`).Scan(&ts))
		e.exec(t, `UPDATE digests SET period_from = period_from - 7200`)
		vault, err := memory.OpenVault(memoryVaultPath(e.cfg))
		require.NoError(t, err)
		_, err = vault.WriteNodes([]memory.Node{{ID: memory.NewID("episode"), Type: "episode", Tier: "short", Status: "active", Title: "Plan",
			Body: "# Plan\n\n## Story\nA review.\n\n## Outcome\nDone.\n\n## Provenance\n- C1 " + ts + "\n"}},
			memory.CommitMsg{Op: "extract", Summary: "ep", Cause: "seed"})
		require.NoError(t, err)
		_, err = memory.Reconcile(vault, e.d, t.Logf)
		require.NoError(t, err)
		e.cli(t, "memory", "digest-compare", "--out", filepath.Join(t.TempDir(), "report.md"))
	}, tags: []string{"memory.render_channel_digest"}, shows: []string{"slack/message"}},
	{name: "reaction-commands poll", run: func(t *testing.T, e *proofEnv) {
		markedReaction(t, e)
		e.cli(t, "reaction-commands", "poll")
	}, tags: []string{"reactioncmd.command"}, shows: []string{"slack/reaction"}},
	{name: "reaction-commands poll through the recipe", run: func(t *testing.T, e *proofEnv) {
		markedReaction(t, e)
		e.moved(t, reactionsID)
		e.cli(t, "reaction-commands", "poll")
	}, tags: []string{"reactioncmd.command"}, shows: []string{"slack/reaction"}},
	{name: "ideas mine", run: func(t *testing.T, e *proofEnv) {
		quotedIdeas(t, e)
		e.cli(t, "ideas", "mine")
	}, answers: mailIdeas, tags: []string{"ideas.digest_email", "ideas.consolidate"},
		shows: []string{"email/body", "email/imapbody", "email/quotedidea", "meetings/quotedidea", "slack/quotedidea"}},
	{name: "ideas mine through the recipe", run: func(t *testing.T, e *proofEnv) {
		quotedIdeas(t, e)
		e.moved(t, ideaFinderID)
		e.cli(t, "ideas", "mine")
	}, answers: mailIdeas, tags: []string{"ideas.digest_email", "ideas.consolidate"},
		shows: []string{"email/body", "email/imapbody", "email/quotedidea", "meetings/quotedidea", "slack/quotedidea"}},
	{name: "briefing generate", run: func(t *testing.T, e *proofEnv) {
		briefingCard(t, e)
		e.cli(t, "briefing", "generate")
	}, tags: []string{"briefing.daily"}, shows: []string{"email/snippet", "meetings/card", "slack/mention", "slack/snippet"}},
	{name: "briefing generate through the recipe", run: func(t *testing.T, e *proofEnv) {
		briefingCard(t, e)
		e.moved(t, morningBriefID)
		e.cli(t, "briefing", "generate")
	}, tags: []string{"briefing.daily"}, shows: []string{"email/snippet", "meetings/card", "slack/mention", "slack/snippet"}},
	{name: "catchup run", run: command("catchup", "run", "--preset", "3d", "--json"), tags: []string{"catchup.compose"},
		shows: []string{"email/snippet", "slack/snippet"}},
	{name: "targets extract from a Slack item", run: func(t *testing.T, e *proofEnv) {
		e.cli(t, "targets", "extract", "--from-inbox", e.id("inbox slack"))
	}, tags: []string{digest.SourceLight}, shows: []string{"slack/rawtext"}},
	{name: "targets extract from a mail item", run: func(t *testing.T, e *proofEnv) {
		e.cli(t, "targets", "extract", "--from-inbox", e.id("inbox email"))
	}, tags: []string{digest.SourceLight}, shows: []string{"email/rawtext"}},
	{name: "tracks scan", run: func(t *testing.T, e *proofEnv) { scanTrack(t, e) },
		tags: []string{"customtrack.run"}, shows: []string{"email/snippet", "slack/snippet"}},
	{name: "tracks scan over the past", run: func(t *testing.T, e *proofEnv) {
		scanTrack(t, e, "--since", utc(time.Now().AddDate(0, 0, -20)))
	}, answers: []answer{{has: "ACTIVITY TITLES", text: `{"refs":[{"kind":"inbox","id":1},{"kind":"inbox","id":3}]}`}},
		tags: []string{"customtrack.shortlist", "customtrack.run"}, shows: []string{"email/snippet", "slack/snippet"}},
	{name: "transcript save", run: savesRecording(), tags: []string{"meeting.recap", "meeting.chapters"}, shows: []string{"meetings/saved"}},
	{name: "transcript save by the app", run: savesRecording("--auto"), tags: []string{"meeting.recap", "meeting.chapters"},
		shows: []string{"meetings/saved"}},
	{name: "waiting recaps of the daemon", run: waitingRecaps, tags: []string{"meeting.recap", "meeting.chapters"},
		shows: []string{"meetings/segment", "meetings/transcript"}},
	{name: "meeting-prep recap", run: func(t *testing.T, e *proofEnv) {
		e.cliStdin(t, "budget "+mark("meetings", "pasted"), "meeting-prep", "recap", "--event-id", "evt", "--text-file", "-")
	}, tags: []string{"meeting.recap"}, shows: []string{"meetings/pasted"}},
	{name: "transcript recap", run: onTranscript("recap"), tags: []string{"meeting.recap"}, shows: []string{"meetings/transcript"}},
	{name: "transcript notes", run: onTranscript("notes"), tags: []string{"meeting.notes"}, shows: []string{"meetings/transcript"}},
	{name: "transcript chapters", run: onTranscript("chapters"), tags: []string{"meeting.chapters"}, shows: []string{"meetings/segment"}},
	{name: "transcript followup", run: func(t *testing.T, e *proofEnv) { // a light model may quote the meeting in its chapters
		e.exec(t, `UPDATE meeting_transcripts SET chapters_json = replace(chapters_json, 'the budget', ?)`, mark("meetings", "decision"))
		onTranscript("followup")(t, e)
	}, tags: []string{"meeting.followup"}, shows: []string{"meetings/decision"}},
	{name: "meeting-prep", run: command("meeting-prep", "evt"), tags: []string{"meeting.prep"}, shows: []string{"slack/snippet"}},
}

// twoPeopleTalk adds enough messages of two people from base on for a people
// card of each that quotes them.
func twoPeopleTalk(t *testing.T, e *proofEnv, base time.Time) {
	t.Helper()
	e.exec(t, `UPDATE slack_accounts SET current_user_id = '1:U001'`)
	for _, id := range []string{"1:U001", "1:U002"} {
		require.NoError(t, e.d.UpsertUser(db.User{ID: id, Name: id}))
	}
	for i := range 40 {
		require.NoError(t, e.d.UpsertMessage(db.Message{ChannelID: "C1", UserID: []string{"1:U001", "1:U002"}[i%2],
			Text: "please review <@U001> <@U002> " + mark("slack", "person"), TS: fmt.Sprintf("%d.000100", base.Unix()+int64(i))}))
	}
}

// namesToSetUp marks the names of two people who wrote to the owner: names are
// all the Inbox setup sends.
func namesToSetUp(t *testing.T, e *proofEnv) {
	t.Helper()
	e.exec(t, `UPDATE slack_accounts SET current_user_id = '1:U001'`)
	require.NoError(t, e.d.UpsertUser(db.User{ID: "1:U002", Name: "bob", RealName: "Bob " + mark("slack", "writer")}))
	require.NoError(t, e.d.UpsertChannel(db.Channel{ID: "1:D002", Name: "bob", Type: "dm"}))
	require.NoError(t, e.d.UpsertMessage(db.Message{ChannelID: "1:D002", UserID: "1:U002", Text: "hello", TS: fmt.Sprintf("%d.000400", time.Now().Add(-3*time.Hour).Unix())}))
	e.exec(t, `UPDATE gmail_messages SET from_name = ?, to_json = '["alice@example.com"]'`, "Bob "+mark("email", "sender"))
}

// secondChannel adds a channel with a few messages, so a pass has two to read.
func secondChannel(t *testing.T, e *proofEnv) {
	t.Helper()
	require.NoError(t, e.d.UpsertChannel(db.Channel{ID: "C2", Name: "finance", Type: "public"}))
	for i := range 6 {
		require.NoError(t, e.d.UpsertMessage(db.Message{ChannelID: "C2", UserID: "U002", Text: "the budget " + mark("slack", "finance"),
			TS: fmt.Sprintf("%d.000300", time.Now().Add(-3*time.Hour).Unix()+int64(i))}))
	}
}

// mailIdeas answers the mail digest with an idea in the mail's own words.
var mailIdeas = []answer{
	{has: "=== NEW MATERIAL ===", text: `{"ops":[]}`},
	{has: "gmail:1:t1", text: `{"topics":[{"title":"Budget","ideas":[{"text":"` + mark("email", "quotedidea") + `","author":"Bob","ref":"gmail:1:t1"}],"decisions":[]}]}`},
	{has: "imap:1:1-7", text: `{"topics":[]}`},
}

// quotedIdeas makes the ideas of the digest and of the recap quote their source:
// a light model often copies the words, so the consolidation counts as raw.
func quotedIdeas(t *testing.T, e *proofEnv) {
	t.Helper()
	e.exec(t, `UPDATE digest_topics SET ideas = replace(ideas, 'cut the budget', ?)`, mark("slack", "quotedidea"))
	e.exec(t, `UPDATE meeting_recaps SET recap_json = ?`, `{"summary":"s","ideas":["`+mark("meetings", "quotedidea")+`"],"key_decisions":[]}`)
}

// markedReaction is a message the owner reacted to with a command's emoji.
func markedReaction(t *testing.T, e *proofEnv) {
	t.Helper()
	pollReaction(t, e.c3CLI)
	poll := reactionCommandsAccounts(e.d, e.cfg, nil)
	accounts, err := poll(t.Context())
	require.NoError(t, err)
	accounts[0].Lister.(*pollLister).items[0].Message.Text = "handle the deploy " + mark("slack", "reaction")
}

// briefingCard is what a recipe that read a transcript gave the briefing.
func briefingCard(t *testing.T, e *proofEnv) {
	t.Helper()
	e.exec(t, `INSERT INTO automation_outputs (automation_id, run_id, kind, title, body) VALUES (?, ?, 'briefing', 'Meetings', ?)`,
		e.ids["automation"], e.ids["run"], mark("meetings", "card"))
}

func scanTrack(t *testing.T, e *proofEnv, args ...string) {
	t.Helper()
	e.moved(t, customTracksID)
	id, _ := e.watchedTrack(t, "the budget")
	e.exec(t, `UPDATE tracks SET last_run_at = ? WHERE id = ?`, utc(time.Now().Add(-time.Hour)), id)
	e.cli(t, append([]string{"tracks", "scan", fmt.Sprint(id)}, args...)...)
}

// prove runs p three ways: nothing ticked, each source it showed ticked alone,
// and every source ticked while the local server does not answer.
func prove(t *testing.T, p proofPath, provider string) {
	require.NotEmpty(t, p.shows, "a path that shows no marker proves nothing")
	at := func(name string, r proofRun, check func(t *testing.T, e *proofEnv, sent string)) {
		t.Run(name, func(t *testing.T) {
			r.provider = provider
			e := newProofEnv(t, r, p.answers)
			p.run(t, e)
			t.Logf("cloud got %v in %v; the local model got %v", marksIn(joinStarts(e.cloud.starts(t))), e.cloud.calls.cloudTags(), marksIn(e.local.payload()))
			check(t, e, joinStarts(e.cloud.starts(t)))
		})
	}
	at("nothing ticked", proofRun{}, func(t *testing.T, e *proofEnv, sent string) {
		assert.Subset(t, marksIn(sent), p.shows, "the cloud got %v in calls %v", marksIn(sent), e.cloud.calls.cloudTags())
		assert.Subset(t, e.cloud.calls.cloudTags(), p.tags)
		assert.Empty(t, e.local.payload(), "the local model is for ticked sources only")
	})
	closed := func(t *testing.T, e *proofEnv, sent string) {
		t.Helper()
		t.Run("printed", func(t *testing.T) {
			assert.Empty(t, marksOf(marksIn(e.printed.String()), e.ticked...), "the command printed raw text of %v", e.ticked)
		})
		assert.Empty(t, marksOf(marksIn(sent), e.ticked...), "raw text of %v left this Mac in calls %v", e.ticked, e.cloud.calls.cloudTags())
		for _, tag := range e.cloud.calls.cloudTags() {
			if tag == "media.describe" {
				continue // its source is the picture's: the markers alone tell which one went
			}
			assert.NotContains(t, rawTags(e.ticked...), tag, "a call that may hold raw text of %v went to the cloud", e.ticked)
		}
	}
	if provider == "codex" {
		// The rule does not know the provider: each source alone is proved with
		// Claude, and this run shows that Codex gets nothing either.
		at("server down", proofRun{ticked: proofSources, server: serverDown}, closed)
		return
	}
	for _, source := range sourcesIn(p.shows) {
		at(source+" ticked", proofRun{ticked: []string{source}}, func(t *testing.T, e *proofEnv, sent string) {
			closed(t, e, sent)
			if !p.noLocal {
				assert.NotEmpty(t, marksOf(marksIn(e.local.payload()), source), "the model on this Mac does the work")
			}
		})
	}
	at("server down", proofRun{ticked: proofSources, server: serverDown}, closed)
	if p.noLocal {
		return // no model on this Mac takes the call, so its answer changes nothing
	}
	at("server answers nonsense", proofRun{ticked: proofSources, server: serverBroken}, closed)
}

func TestLocalOnlyProof_CallsClaude(t *testing.T) {
	for _, p := range callPaths {
		t.Run(p.name, func(t *testing.T) { prove(t, p, "claude") })
	}
}

func TestLocalOnlyProof_CallsCodex(t *testing.T) {
	for _, p := range callPaths {
		t.Run(p.name, func(t *testing.T) { prove(t, p, "codex") })
	}
}

// Every raw call of the table has a path.
func TestLocalOnlyProof_EveryRawCallHasAPath(t *testing.T) {
	proved := map[string]bool{}
	for _, p := range slices.Concat(callPaths, imagePaths, recipePaths) {
		for _, tag := range p.tags {
			proved[tag] = true
		}
	}
	for _, tag := range rawTags(proofSources...) {
		assert.True(t, proved[tag], "the call %q holds raw text and no path of the proof runs it", tag)
	}
}
