package cmd

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/automations"
	"watchtower/internal/automations/automationstest"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/kb"
	"watchtower/internal/tools"
)

// rawDecision is what a command does with the raw text of a ticked source
// while an AI agent runs it.
type rawDecision struct {
	how rawHow
	why string
}

type rawHow int

const (
	rawRefuses   rawHow = iota + 1 // an error, nothing printed
	rawFilters                     // the row stays, its raw text does not
	rawOwnerOnly                   // refused under every agent marker already (AGENT-07)
	rawElsewhere                   // guarded by another part of On This Mac Only
	rawProcessed                   // prints text, none of it raw text of a source
)

// localOnlyDecisions decides every command that prints text taken or made from
// synced data. The commands that print none (settings, counts, names, the
// owner's boards and agent sessions) are in
// testdata/local_only_silent_commands.txt. A command in neither fails
// TestLocalOnly_EveryCommandDecided.
var localOnlyDecisions = map[string]rawDecision{
	"inbox":                          {rawRefuses, "message and mail snippets"},
	"inbox show":                     {rawRefuses, "snippet and thread context"},
	"inbox task":                     {rawRefuses, "copies the snippet into a target, which stays readable"},
	"meeting-prep transcript show":   {rawRefuses, "transcript text"},
	"meeting-prep transcript export": {rawRefuses, "transcript text, to stdout or a file"},
	"automations outputs":            {rawRefuses, "cards a script may fill with message text"},
	"db shell":                       {rawRefuses, "any table"},

	"kb search":                    {rawFilters, "documents of messages, mail and transcripts; ideas with a quote"},
	"meeting-prep transcript list": {rawFilters, "the first 200 characters of each transcript"},
	"tracks show":                  {rawFilters, "source_refs quotes"},
	"actions list":                 {rawFilters, "arguments, and the messages a connector call returned"},
	"actions show":                 {rawFilters, "as actions list"},
	"actions reject":               {rawFilters, "prints the row, as actions show"},
	"automations runs":             {rawFilters, "error, summary and start-form values"},
	"automations steps":            {rawFilters, "arguments, results and errors of each step"},
	"automations dry-run":          {rawFilters, "error and step results"},
	"automations show":             {rawFilters, "the instruction a watch gave its track, or a recipe with one of unknown origin (--json)"},
	"automations git-status":       {rawFilters, "both recipe texts of --compare; the output of the repository's check, which can quote a recipe"},
	"briefing generate":            {rawFilters, "the error of the recipe's run"},
	"day-plan generate":            {rawFilters, "the error of the recipe's run"},
	"tracks generate":              {rawFilters, "the error of the recipe's run"},
	"tracks scan":                  {rawFilters, "the error of the recipe's run"},
	"ideas mine":                   {rawFilters, "the error of the recipe's run"},
	"reaction-commands list":       {rawFilters, "the error of the recipe's run"},

	"actions approve":          {rawOwnerOnly, "the owner's decision"},
	"actions apply":            {rawOwnerOnly, "the owner's decision"},
	"actions dismiss":          {rawOwnerOnly, "the owner's decision"},
	"actions propose":          {rawOwnerOnly, "the owner's Inbox press"},
	"actions settle-draft":     {rawOwnerOnly, "the owner's save"},
	"automations preview":      {rawOwnerOnly, "the owner's dry run of a draft"},
	"automations push":         {rawOwnerOnly, "the Desktop's push; detail is the output of git and the repository's check"},
	"automations push-resolve": {rawOwnerOnly, "the owner's choice"},

	"":                {rawElsewhere, "the REPL refuses while a source is ticked, as ask does"},
	"ask":             {rawElsewhere, "refuses while a source is ticked, whoever runs it"},
	"ai query":        {rawElsewhere, "its reads pass the tool registry"},
	"ai session":      {rawElsewhere, "its reads pass the tool registry"},
	"mcp":             {rawElsewhere, "its reads pass the tool registry"},
	"tools call":      {rawElsewhere, "its reads pass the tool registry"},
	"workbench brief": {rawElsewhere, "its recent documents use the knowledge search filter"},
	"workbench hook":  {rawElsewhere, "its brief is workbench brief's; the other hooks print no synced text"},

	"briefing":                             {rawProcessed, "the AI's briefing"},
	"briefing list":                        {rawProcessed, "dates and counts"},
	"calendar":                             {rawProcessed, "calendar events are not a source that can be ticked"},
	"calendar events":                      {rawProcessed, "calendar events are not a source that can be ticked"},
	"catchup list":                         {rawProcessed, "as catchup show; --json prints the stored recaps"},
	"catchup run":                          {rawProcessed, "as catchup show"},
	"catchup show":                         {rawProcessed, "the AI's recap; an inbox ref is labelled with its trigger type, not its text"},
	"chat title":                           {rawProcessed, "a title the AI wrote"},
	"catchup feedback":                     {rawProcessed, "ids and the status of a new recap"},
	"day-plan":                             {rawProcessed, "the AI's plan"},
	"day-plan list":                        {rawProcessed, "dates and counts"},
	"day-plan show":                        {rawProcessed, "the AI's plan"},
	"decisions":                            {rawProcessed, "digest decisions, written by the AI"},
	"digest":                               {rawProcessed, "the AI's digests"},
	"digest generate":                      {rawProcessed, "progress and counts"},
	"digest summary":                       {rawProcessed, "the AI's summary"},
	"ideas list":                           {rawProcessed, "titles only, no quotes"},
	"jira users":                           {rawProcessed, "names only"},
	"logs":                                 {rawProcessed, "the log holds ids, counts and errors, no message text"},
	"meeting-prep":                         {rawProcessed, "the AI's preparation"},
	"meeting-prep extract-topics":          {rawProcessed, "topics from the caller's own text"},
	"meeting-prep recap":                   {rawProcessed, "the AI's recap"},
	"meeting-prep transcript chapters":     {rawProcessed, "the AI's chapters"},
	"meeting-prep transcript followup":     {rawProcessed, "the AI's draft"},
	"meeting-prep transcript notes":        {rawProcessed, "the AI's notes"},
	"meeting-prep transcript recap":        {rawProcessed, "ids, title and outcome"},
	"meeting-prep transcript save":         {rawProcessed, "ids, title and outcome"},
	"memory digest-compare":                {rawProcessed, "two AI renderings of a digest"},
	"memory index":                         {rawProcessed, "memory pages, written by the AI"},
	"memory open":                          {rawProcessed, "memory pages, written by the AI"},
	"memory recall":                        {rawProcessed, "memory pages, written by the AI"},
	"memory retrieve-compare":              {rawProcessed, "ids and counts of memory pages"},
	"memory seed":                          {rawProcessed, "names of people, channels and projects"},
	"people":                               {rawProcessed, "the AI's cards"},
	"profile":                              {rawProcessed, "the owner's own profile"},
	"profile style-sample":                 {rawProcessed, "one line saying it is done"},
	"targets":                              {rawProcessed, "targets stay readable"},
	"targets extract":                      {rawProcessed, "targets the AI wrote"},
	"targets generate":                     {rawProcessed, "details the AI wrote"},
	"targets next-step":                    {rawProcessed, "a step the AI wrote"},
	"targets note list":                    {rawProcessed, "the owner's notes"},
	"targets show":                         {rawProcessed, "targets stay readable"},
	"targets suggest-links":                {rawProcessed, "links the AI proposed"},
	"targets ai-update":                    {rawProcessed, "an update the AI wrote"},
	"tasks":                                {rawProcessed, "targets stay readable"},
	"tracks":                               {rawProcessed, "the tracks' own text"},
	"tracks create":                        {rawProcessed, "a title the AI wrote"},
	"tracks events":                        {rawProcessed, "summaries the AI wrote; source_refs are links"},
	"tracks watch":                         {rawProcessed, "a title the AI wrote"},
	"trends":                               {rawProcessed, "digest topics and decisions"},
	"tune":                                 {rawProcessed, "prompt changes the AI wrote"},
	"users":                                {rawProcessed, "names only"},
	"workbench spec-review show":           {rawProcessed, "a review of the workbench's own document"},
	"workbench spec-review thread-context": {rawProcessed, "the workbench's own document and session"},
}

// localOnlySilentCommands reads the commands decided to print no text of
// synced data.
func localOnlySilentCommands(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "local_only_silent_commands.txt"))
	require.NoError(t, err)
	var out []string
	for line := range strings.Lines(string(data)) {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			out = append(out, line)
		}
	}
	return out
}

// runnableCommands lists the paths of every command that runs something, the
// ones cobra adds by itself left out.
func runnableCommands() []string {
	var out []string
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		path := strings.TrimSpace(strings.TrimPrefix(c.CommandPath(), rootCmd.Name()))
		if path == "help" || path == "completion" || strings.HasPrefix(path, "__") {
			return
		}
		if c.Runnable() {
			out = append(out, path)
		}
		for _, sub := range c.Commands() {
			walk(sub)
		}
	}
	walk(rootCmd)
	return out
}

func TestLocalOnly_EveryCommandDecided(t *testing.T) {
	silent := localOnlySilentCommands(t)
	commands := runnableCommands()
	for _, path := range commands {
		_, decided := localOnlyDecisions[path]
		isSilent := slices.Contains(silent, path)
		assert.True(t, decided || isSilent, "`watchtower %s` has no decision: may it print the raw text of a message, "+
			"a mail or a transcript to an AI agent? Guard it (cmd/local_only_guard.go) and add it to localOnlyDecisions, "+
			"or, when it prints nothing taken from synced data, to testdata/local_only_silent_commands.txt", path)
		assert.False(t, decided && isSilent, "%q is decided twice", path)
	}
	for path, d := range localOnlyDecisions {
		assert.Contains(t, commands, path, "a decision for a command that is gone")
		assert.NotEmpty(t, d.why, path)
	}
	for _, path := range silent {
		assert.Contains(t, commands, path, "a silent command that is gone")
	}
	for path := range cliContentCommands {
		if path != "zz-audit-probe" {
			assert.Contains(t, localOnlyDecisions, path, "the audit log counts it as printing company content")
		}
	}
}

// Raw text of each source as the fixture seeds it.
const (
	rawSlack   = "zuluslack"
	rawEmail   = "zuluemail"
	rawMeeting = "zulumeeting"
)

// rawFixture is a workspace with raw text of every source wherever a command
// prints it.
type rawFixture struct {
	c      *autoCLI
	ids    map[string]string
	config string
}

func newRawFixture(t *testing.T) *rawFixture {
	t.Helper()
	c := newAutoCLI(t)
	f := &rawFixture{c: c, ids: map[string]string{}, config: flagConfig}
	insert := func(name, query string, args ...any) {
		var id int64
		require.NoError(t, c.d.QueryRow(query+" RETURNING rowid", args...).Scan(&id), name)
		f.ids[name] = fmt.Sprint(id)
	}
	exec := func(query string, args ...any) {
		_, err := c.d.Exec(query, args...)
		require.NoError(t, err, query)
	}
	exec(`INSERT INTO channels (id, name, type) VALUES ('1:C1', 'general', 'public')`)
	exec(`INSERT INTO users (id, name, display_name) VALUES ('1:U2', 'bob', 'Bob')`)
	exec(`INSERT INTO messages (channel_id, ts, user_id, text) VALUES ('1:C1', '1758000000.000100', '1:U2', 'budget ` + rawSlack + `')`)
	exec(`INSERT INTO google_accounts (id, email) VALUES (1, 'alice@example.com')`)
	exec(`INSERT INTO gmail_messages (account_id, id, thread_id, from_email, subject, body_text, internal_date, updated_at)
		VALUES (1, 'm1', 't1', 'bob@example.com', 'budget', 'budget ` + rawEmail + `', '2026-01-02T03:04:05Z', '2026-01-02T03:04:05Z')`)
	insert("inbox slack", `INSERT INTO inbox_items (channel_id, message_ts, sender_user_id, trigger_type, snippet, context, raw_text)
		VALUES ('1:C1', '1.1', '1:U2', 'mention', ?, ?, ?)`, rawSlack, rawSlack, rawSlack)
	insert("inbox email", `INSERT INTO inbox_items (channel_id, message_ts, sender_user_id, trigger_type, snippet)
		VALUES ('gmail:1', '1.2', 'bob@example.com', 'email_received', ?)`, rawEmail)

	id, err := c.d.InsertMeetingTranscript(db.MeetingTranscript{Title: "Budget call", TranscriptText: "budget " + rawMeeting,
		SummaryJSON: sql.NullString{}})
	require.NoError(t, err)
	f.ids["transcript"] = fmt.Sprint(id)
	insert("track", `INSERT INTO tracks (text, source_refs) VALUES ('Agree the budget',
		'[{"ts":"1.1","author":"@bob","channel_id":"1:C1","text":"`+rawSlack+`"}]')`)

	idea := func(title, source, quote string) {
		insert(title, `INSERT INTO ideas (kind, title, essence, status) VALUES ('idea', ?, 'budget', 'active')`, title)
		exec(`INSERT INTO idea_mentions (idea_id, source, quote) VALUES (?, ?, ?)`, f.ids[title], source, quote)
	}
	idea("Idea from chat", "slack", "budget "+rawSlack)
	idea("Idea from mail", "gmail", "budget "+rawEmail)
	idea("Idea of the owner", "owner", "")

	exec(`INSERT INTO chat_conversations (id, title, created_at, updated_at) VALUES (1, 'Planning', 1, 1)`)
	for i, a := range [][3]string{{"claude", "Cloud plan", "roadmap"}, {"ollama", "Local plan", "roadmap " + rawSlack}} {
		exec(`INSERT INTO chat_messages (id, conversation_id, role, text, provider, created_at) VALUES (?, 1, 'assistant', 'x', ?, 1)`, i+1, a[0])
		exec(`INSERT INTO chat_artifacts (conversation_id, message_id, artifact_key, version, kind, title, content, created_at)
			VALUES (1, ?, ?, 1, 'document', ?, ?, 1)`, i+1, a[0], a[1], a[2])
		exec(`INSERT INTO chat_knowledge_artifacts (conversation_id, artifact_key, version, kept_at) VALUES (1, ?, 1, '2026-01-02T03:04:05Z')`, a[0])
	}

	c.gen.Replies = []string{rawSlack}
	a := c.confirmedRecipe(t, "digest", autoCLIRecipeText(`llm("x"); return 1`))
	f.ids["automation"] = idArg(a.ID)
	insert("run", `INSERT INTO automation_runs (automation_id, trigger, status, error, summary, input_json)
		VALUES (?, 'manual', 'failed', ?, ?, ?)`, a.ID, rawSlack, rawSlack, `{"note":"`+rawSlack+`"}`)
	insert("done run", `INSERT INTO automation_runs (automation_id, trigger, status, summary)
		VALUES (?, 'manual', 'succeeded', ?)`, a.ID, rawSlack)
	exec(`INSERT INTO automation_run_steps (run_id, seq, kind, name, args_json, result_summary, status)
		VALUES (?, 1, 'tool', 'list_messages', ?, ?, 'ok')`, f.ids["run"], `{"q":"`+rawSlack+`"}`, rawSlack)
	exec(`INSERT INTO automation_run_steps (run_id, seq, kind, name, status, error)
		VALUES (?, 2, 'tool', 'get_email', 'error', ?)`, f.ids["run"], rawSlack)
	// tool(name) and mcp(server, tool) journal what the script gave them.
	exec(`INSERT INTO automation_run_steps (run_id, seq, kind, name, status, permission) VALUES (?, 3, 'mcp', ?, 'denied', ?)`,
		f.ids["run"], rawSlack+"/x", "mcp:"+rawSlack+"/x")
	exec(`INSERT INTO automation_outputs (automation_id, run_id, kind, title, body) VALUES (?, ?, 'inbox', ?, ?)`,
		a.ID, f.ids["run"], rawSlack, rawSlack)

	w := c.confirmedRecipe(t, "mail-watch", "---\nname: Mail watch\ntrigger: {sync: custom_tracks}\npermissions:\n  - track:scan\n  - tool:list_emails\n"+
		"---\nWatches.\n\n```js\ntrack.scan({ instruction: String(state.get(\"seen\")) });\n```\n")
	f.ids["watch"] = idArg(w.ID)
	insert("watch track", `INSERT INTO tracks (text, origin, instruction, automation_id) VALUES ('Mail watch', 'custom', ?, ?)`, rawEmail, w.ID)
	exec(`INSERT INTO reaction_commands (account_id, channel_id, message_ts, emoji, status, error)
		VALUES (1, '1:C1', '1.1', 'eyes', 'failed', ?)`, rawSlack)

	action, err := c.d.InsertAgentAction(db.AgentAction{Tool: "claude_ai_connector_call", Surface: "main", Reason: rawSlack,
		ArgsJSON: `{"q":"` + rawSlack + `"}`, ResultJSON: `"` + rawSlack + `"`, Error: rawSlack, Status: "failed"})
	require.NoError(t, err)
	f.ids["action"] = fmt.Sprint(action)

	_, err = kb.Reindex(context.Background(), c.d, nil, time.Now())
	require.NoError(t, err)
	return f
}

// tick writes ai.local_only with sources ticked; enabled is the main switch.
// The commands that follow run as new processes would on a Mac without the
// earlier settings, so their marker goes too.
func (f *rawFixture) tick(t *testing.T, enabled bool, sources ...string) {
	t.Helper()
	localOnlySeenOn.Delete(f.config)
	_ = os.Remove(f.config + markerSuffix)
	body := fmt.Sprintf("active_workspace: test\ndb:\n  schema_format: %d\n", db.CurrentSchemaFormat)
	if len(sources) > 0 {
		body += fmt.Sprintf("ai:\n  local_only:\n    enabled: %v\n    model: qwen\n    sources: [%s]\n", enabled, strings.Join(sources, ", "))
	}
	require.NoError(t, os.WriteFile(f.config, []byte(body), 0o600))
}

// run runs a command through the real Execute.
func (f *rawFixture) run(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	cmd, _, err := rootCmd.Find(args)
	require.NoError(t, err)
	for c := cmd; c != rootCmd; c = c.Parent() { // another test may have set a command's own writer
		c.SetOut(nil)
		c.SetErr(nil)
	}
	// Or left a filter in a flag's variable.
	cmd.LocalFlags().VisitAll(func(fl *pflag.Flag) { require.NoError(t, resetFlag(fl), fl.Name) })
	return execKeyCLI(t, []*cobra.Command{cmd}, "", args...)
}

type rawCase struct {
	args   []string
	source string // the source whose tick closes it
	raw    string // the raw text it prints today
	keep   string // what a filtering command still prints
	hidden int    // the count a filtering command reports
}

func (f *rawFixture) cases() []rawCase {
	slack, email, meetings := config.LocalOnlySlack, config.LocalOnlyEmail, config.LocalOnlyMeetings
	id := f.ids
	return []rawCase{
		{args: []string{"inbox"}, source: slack, raw: rawSlack},
		{args: []string{"inbox", "--json"}, source: email, raw: rawEmail},
		{args: []string{"inbox", "show", id["inbox slack"]}, source: slack, raw: rawSlack},
		{args: []string{"inbox", "show", id["inbox email"]}, source: email, raw: rawEmail},
		{args: []string{"meeting-prep", "transcript", "show", id["transcript"]}, source: meetings, raw: rawMeeting},
		{args: []string{"meeting-prep", "transcript", "export", id["transcript"], "--format", "txt"}, source: meetings, raw: rawMeeting},
		{args: []string{"automations", "outputs"}, source: slack, raw: rawSlack},
		{args: []string{"automations", "outputs", "--json"}, source: email, raw: rawSlack},
		{args: []string{"db", "shell", "-c", "SELECT snippet FROM inbox_items"}, source: meetings, raw: rawSlack},
		{args: []string{"kb", "search", "budget", "--source", "slack"}, source: slack, raw: rawSlack},

		{args: []string{"kb", "search", "budget"}, source: slack, raw: rawSlack, keep: "Idea from mail", hidden: 2},
		{args: []string{"kb", "search", "budget", "--json"}, source: email, raw: rawEmail, keep: "Idea from chat", hidden: 2},
		{args: []string{"kb", "search", "budget"}, source: meetings, raw: rawMeeting, keep: "Idea of the owner", hidden: 1},
		{args: []string{"kb", "search", "roadmap"}, source: meetings, raw: rawSlack, keep: "Cloud plan", hidden: 1},
		{args: []string{"meeting-prep", "transcript", "list"}, source: meetings, raw: rawMeeting, keep: "Budget call", hidden: 1},
		{args: []string{"tracks", "show", id["track"]}, source: slack, raw: rawSlack, keep: "Agree the budget", hidden: 1},
		{args: []string{"actions", "list"}, source: slack, raw: rawSlack, keep: "claude_ai_connector_call", hidden: 1},
		{args: []string{"actions", "list", "--json"}, source: email, raw: rawSlack, keep: "claude_ai_connector_call", hidden: 1},
		{args: []string{"actions", "show", id["action"]}, source: slack, raw: rawSlack, keep: "claude_ai_connector_call", hidden: 1},
		{args: []string{"actions", "show", id["action"], "--json"}, source: slack, raw: rawSlack, keep: "claude_ai_connector_call", hidden: 1},
		{args: []string{"automations", "runs", id["automation"]}, source: slack, raw: rawSlack, keep: "failed", hidden: 2},
		{args: []string{"automations", "runs", id["automation"], "--json"}, source: slack, raw: rawSlack, keep: `"succeeded"`, hidden: 2},
		{args: []string{"automations", "steps", id["run"]}, source: slack, raw: rawSlack, keep: "list_messages", hidden: 3},
		{args: []string{"automations", "steps", id["run"], "--json"}, source: meetings, raw: rawSlack, keep: "get_email", hidden: 3},
		{args: []string{"automations", "dry-run", id["automation"]}, source: slack, raw: rawSlack, keep: "succeeded", hidden: 1},
		{args: []string{"automations", "show", id["watch"], "--json"}, source: email, raw: rawEmail, keep: "Mail watch", hidden: 1},
		{args: []string{"reaction-commands", "list"}, source: slack, raw: rawSlack, keep: "eyes", hidden: 1},
	}
}

// Every refusing and filtering command is run by a case below, or by the test
// given here.
var rawProvedApart = map[string]func(*testing.T){
	"inbox task":             TestLocalOnly_InboxTaskCopiesNothing,
	"actions reject":         TestLocalOnly_ActionsRejectHidesTheRow,
	"automations git-status": TestLocalOnly_GitStatusOfARecipe,
	"briefing generate":      TestLocalOnlyProof_RunErrorUnderAgent,
	"day-plan generate":      TestLocalOnlyProof_RunErrorUnderAgent,
	"tracks generate":        TestLocalOnlyProof_RunErrorUnderAgent,
	"tracks scan":            TestLocalOnlyProof_RunErrorUnderAgent,
	"ideas mine":             TestLocalOnlyProof_RunErrorUnderAgent,
}

func TestLocalOnly_EveryGuardedCommandHasACase(t *testing.T) {
	proved := map[string]bool{}
	for _, c := range (&rawFixture{ids: map[string]string{}}).cases() {
		cmd, _, err := rootCmd.Find(c.args)
		require.NoError(t, err)
		proved[strings.TrimSpace(strings.TrimPrefix(cmd.CommandPath(), rootCmd.Name()))] = true
	}
	for path, d := range localOnlyDecisions {
		if d.how == rawRefuses || d.how == rawFilters {
			assert.True(t, proved[path] || rawProvedApart[path] != nil, "%q is guarded but no case runs it", path)
		}
	}
}

// newRunID is the one part of an output that differs from run to run: each dry
// run gets a new row.
var newRunID = regexp.MustCompile(`Dry run #\d+`)

func TestLocalOnly_PrintingCommandsUnderAgent(t *testing.T) {
	f := newRawFixture(t)
	everything := []string{config.LocalOnlySlack, config.LocalOnlyEmail, config.LocalOnlyMeetings}
	underAgent := func(t *testing.T) { t.Setenv(agentEnvMarkers[0], "1") }
	for _, c := range f.cases() {
		t.Run(strings.Join(c.args, " ")+" "+c.source, func(t *testing.T) {
			same := func(t *testing.T, want, got string) {
				t.Helper()
				assert.Equal(t, newRunID.ReplaceAllString(want, ""), newRunID.ReplaceAllString(got, ""))
			}
			f.tick(t, true)
			code, today, stderr := f.run(t, c.args...)
			require.Equal(t, 0, code, stderr)
			require.Contains(t, today, c.raw, "the case must print raw text, or it proves nothing")

			t.Run("owner, everything ticked", func(t *testing.T) {
				f.tick(t, true, everything...)
				code, out, errOut := f.run(t, c.args...)
				require.Equal(t, 0, code, errOut)
				assert.Contains(t, out, c.raw)
				same(t, today, out)
				same(t, stderr, errOut)
			})
			t.Run("agent, nothing ticked", func(t *testing.T) {
				underAgent(t)
				f.tick(t, true)
				code, out, errOut := f.run(t, c.args...)
				require.Equal(t, 0, code, errOut)
				assert.Contains(t, out, c.raw)
				same(t, today, out)
				same(t, stderr, errOut)
			})
			t.Run("agent, main switch off", func(t *testing.T) {
				underAgent(t)
				f.tick(t, false, everything...)
				code, out, errOut := f.run(t, c.args...)
				require.Equal(t, 0, code, errOut)
				assert.Contains(t, out, c.raw)
				same(t, today, out)
				same(t, stderr, errOut)
			})
			t.Run("agent, ticked", func(t *testing.T) {
				underAgent(t)
				f.tick(t, true, c.source)
				code, out, errOut := f.run(t, c.args...)
				assert.NotContains(t, out+errOut, c.raw)
				assert.Contains(t, errOut, tools.KeptOnThisMac(c.source))
				if c.keep == "" {
					assert.NotZero(t, code)
					assert.Empty(t, out)
					return
				}
				require.Equal(t, 0, code, errOut)
				assert.Contains(t, out, c.keep)
				assert.Contains(t, errOut, fmt.Sprintf("%d hidden: ", c.hidden))
				if slices.Contains(c.args, "--json") {
					assert.True(t, json.Valid([]byte(out)), out)
				}
			})
			t.Run("agent, unreadable config", func(t *testing.T) {
				underAgent(t)
				require.NoError(t, os.WriteFile(f.config, []byte("ai: [broken\n"), 0o600))
				code, out, errOut := f.run(t, c.args...)
				assert.NotZero(t, code)
				assert.NotContains(t, out+errOut, c.raw)
			})
		})
	}
}

// Only the ticked source closes a command tied to one.
func TestLocalOnly_AnotherSourceTickedLeavesACommandOpen(t *testing.T) {
	f := newRawFixture(t)
	t.Setenv(agentEnvMarkers[0], "1")
	for _, c := range []struct {
		args   []string
		ticked string
		raw    string
	}{
		{[]string{"inbox"}, config.LocalOnlyMeetings, rawSlack},
		{[]string{"meeting-prep", "transcript", "show", f.ids["transcript"]}, config.LocalOnlySlack, rawMeeting},
		{[]string{"meeting-prep", "transcript", "list"}, config.LocalOnlyEmail, rawMeeting},
		{[]string{"tracks", "show", f.ids["track"]}, config.LocalOnlyEmail, rawSlack},
		{[]string{"kb", "search", "budget"}, config.LocalOnlyMeetings, rawEmail},
	} {
		f.tick(t, true, c.ticked)
		code, out, errOut := f.run(t, c.args...)
		require.Equal(t, 0, code, errOut)
		assert.Contains(t, out, c.raw, "%v with %s ticked", c.args, c.ticked)
	}
}

func TestLocalOnly_EveryMarkerRefuses(t *testing.T) {
	f := newRawFixture(t)
	f.tick(t, true, config.LocalOnlySlack)
	for _, marker := range agentEnvMarkers {
		t.Run(marker, func(t *testing.T) {
			t.Setenv(marker, "1")
			code, out, errOut := f.run(t, "inbox")
			assert.Equal(t, 1, code)
			assert.Empty(t, out)
			assert.Contains(t, errOut, "Slack is kept on this Mac, so its raw content isn't available here. Summaries are.")
		})
	}
}

// An export under an agent writes no file; the Desktop's own export, whose
// child carries no marker, does.
func TestLocalOnly_TranscriptExportToAFile(t *testing.T) {
	f := newRawFixture(t)
	f.tick(t, true, config.LocalOnlyMeetings)
	path := filepath.Join(t.TempDir(), "call.txt")
	args := []string{"meeting-prep", "transcript", "export", f.ids["transcript"], "--format", "txt", "--output", path}

	t.Run("agent", func(t *testing.T) {
		t.Setenv(agentEnvMarkers[0], "1")
		code, _, _ := f.run(t, args...)
		assert.Equal(t, 1, code)
		assert.NoFileExists(t, path)
	})
	code, _, errOut := f.run(t, args...)
	require.Equal(t, 0, code, errOut)
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(data), rawMeeting)
}

// `db shell --file` reads no workspace, but still asks the setting.
func TestLocalOnly_DBShellFileUnderAgent(t *testing.T) {
	f := newRawFixture(t)
	path := filepath.Join(t.TempDir(), "copy.db")
	_, err := f.c.d.Exec(`VACUUM INTO ?`, path)
	require.NoError(t, err)
	args := []string{"db", "shell", "--file", path, "-c", "SELECT snippet FROM inbox_items"}
	t.Setenv(agentEnvMarkers[0], "1")

	f.tick(t, true)
	code, out, errOut := f.run(t, args...)
	require.Equal(t, 0, code, errOut)
	require.Contains(t, out, rawSlack)

	f.tick(t, true, config.LocalOnlyEmail)
	code, out, _ = f.run(t, args...)
	assert.Equal(t, 1, code)
	assert.Empty(t, out)

	require.NoError(t, os.WriteFile(f.config, []byte("ai: [broken\n"), 0o600))
	code, out, _ = f.run(t, args...)
	assert.Equal(t, 1, code)
	assert.Empty(t, out)
}

// A target's text stays readable, so an agent must not turn a snippet into one.
func TestLocalOnly_InboxTaskCopiesNothing(t *testing.T) {
	f := newRawFixture(t)
	f.tick(t, true, config.LocalOnlySlack)
	t.Setenv(agentEnvMarkers[0], "1")
	code, _, errOut := f.run(t, "inbox", "task", f.ids["inbox slack"])
	assert.Equal(t, 1, code)
	assert.Contains(t, errOut, "Slack is kept on this Mac")
	var n int
	require.NoError(t, f.c.d.QueryRow(`SELECT COUNT(*) FROM targets`).Scan(&n))
	assert.Zero(t, n)
}

// The owner's own `inbox task` makes the task, without the words of a source
// kept on this Mac: the task's chat and an agent's brief read its text.
func TestLocalOnly_OwnersInboxTaskLeavesTheMessageOut(t *testing.T) {
	for _, tc := range []struct {
		item, raw string
		ticked    []string
		kept      bool
	}{
		{item: "inbox slack", raw: rawSlack},
		{item: "inbox slack", raw: rawSlack, ticked: []string{config.LocalOnlySlack}, kept: true},
		{item: "inbox slack", raw: rawSlack, ticked: []string{config.LocalOnlyEmail}},
		{item: "inbox email", raw: rawEmail, ticked: []string{config.LocalOnlyEmail}, kept: true},
	} {
		t.Run(fmt.Sprint(tc.item, " ", tc.ticked), func(t *testing.T) {
			f := newRawFixture(t)
			f.tick(t, true, tc.ticked...)
			clearAgentMarkers(t)
			code, _, errOut := f.run(t, "inbox", "task", f.ids[tc.item])
			require.Equal(t, 0, code, errOut)
			var text string
			require.NoError(t, f.c.d.QueryRow(`SELECT text FROM targets`).Scan(&text))
			if tc.kept {
				assert.Equal(t, "Inbox message #"+f.ids[tc.item], text)
			} else {
				assert.Equal(t, tc.raw, text)
			}
		})
	}
}

func TestLocalOnly_ActionsRejectHidesTheRow(t *testing.T) {
	f := newRawFixture(t)
	f.tick(t, true, config.LocalOnlySlack)
	t.Setenv(agentEnvMarkers[0], "1")
	for _, flags := range [][]string{nil, {"--json"}} {
		id, err := f.c.d.InsertAgentAction(db.AgentAction{Tool: "create_target", Surface: tools.AutomationSurface,
			Reason: rawSlack, ArgsJSON: `{"text":"` + rawSlack + `"}`})
		require.NoError(t, err)
		code, out, errOut := f.run(t, append([]string{"actions", "reject", idArg(id)}, flags...)...)
		require.Equal(t, 0, code, errOut)
		assert.Contains(t, out, "rejected")
		assert.NotContains(t, out+errOut, rawSlack)
	}
}

// An agent session still reads its own proposals.
func TestLocalOnly_AgentsOwnProposalsStayReadable(t *testing.T) {
	f := newRawFixture(t)
	f.tick(t, true, config.LocalOnlySlack)
	t.Setenv(agentEnvMarkers[0], "1")
	for _, surface := range []string{tools.WorkbenchSurface, tools.TargetsSurface} {
		id, err := f.c.d.InsertAgentAction(db.AgentAction{Tool: "create_targets", Surface: surface, ArgsJSON: `{"text":"my own words"}`})
		require.NoError(t, err)
		code, out, errOut := f.run(t, "actions", "show", idArg(id))
		require.Equal(t, 0, code, errOut)
		assert.Contains(t, out, "my own words")
		assert.NotContains(t, errOut, "hidden")
	}
}

// A recipe's shell() starts its command with the run's marker, so `watchtower`
// refuses there too and the script gets no raw text to pass on.
func TestLocalOnly_ShellStepGetsNoRawText(t *testing.T) {
	f := newRawFixture(t)
	folder, err := filepath.EvalSymlinks(t.TempDir()) // shell() refuses a symlinked folder
	require.NoError(t, err)
	exe, err := os.Executable()
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(folder, "read.sh"), fmt.Appendf(nil,
		"%s=1 GORACE=atexit_sleep_ms=0 exec '%s' inbox --config '%s'\n", runCLIEnv, exe, f.config), 0o600))
	wb, err := f.c.d.CreateWorkbench("acme", folder)
	require.NoError(t, err)
	a := automationstest.SeedAutomation(t, f.c.d, "---\nname: Read\ntrigger:\n  manual: true\npermissions:\n"+
		"  - 'shell:\"sh read.sh\"'\noutputs: [inbox]\n---\nRuns a command.\n\n```js\nreturn JSON.stringify(shell(\"sh read.sh\"));\n```\n",
		automationstest.SeedOptions{Slug: "read", Scope: automations.Scope{Kind: automations.ScopeWorkbench, WorkbenchID: wb}})
	shell := func() string {
		cfg, err := config.Load(f.config)
		require.NoError(t, err)
		id, _, err := f.c.d.EnqueueAutomationRun(db.EnqueueRequest{AutomationID: a.ID, Trigger: db.TriggerManual, Now: time.Now()})
		require.NoError(t, err)
		run, err := automations.NewExecutor(f.c.d, automationBackends(cfg, f.c.d, f.c.gen), automations.ExecutorOptions{}).
			ExecuteInline(context.Background(), id)
		require.NoError(t, err)
		require.Equal(t, db.RunSucceeded, run.Status, run.Error)
		return run.Summary
	}
	f.tick(t, true)
	assert.Contains(t, shell(), rawSlack, "the command must print raw text, or the test proves nothing")
	f.tick(t, true, config.LocalOnlySlack)
	out := shell()
	assert.NotContains(t, out, rawSlack)
	assert.Contains(t, out, "Slack is kept on this Mac")
}

func TestLocalOnly_NoticeNamesEverySource(t *testing.T) {
	assert.Equal(t, "Email is kept on this Mac, so its raw content isn't available here. Summaries are.",
		tools.KeptOnThisMac("email"))
	assert.Equal(t, "Slack, Email and Meetings are kept on this Mac, so their raw content isn't available here. Summaries are.",
		tools.KeptOnThisMac("meetings", "email", "slack"))
	var buf bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetErr(&buf)
	noteRawHidden(cmd, 0, []string{"slack"})
	assert.Empty(t, buf.String())
}

// A recap composed from an Inbox message carries none of its text, so `catchup`
// stays open: the ref's label is the trigger type. A fake local server answers.
func TestLocalOnly_CatchupRunPrintsNoSnippet(t *testing.T) {
	f := newRawFixture(t)
	day := func(hours int) string {
		return time.Now().Add(time.Duration(-hours) * time.Hour).UTC().Format(time.RFC3339)
	}
	_, err := f.c.d.Exec(`UPDATE inbox_items SET created_at = ? WHERE id = ?`, day(36), f.ids["inbox slack"])
	require.NoError(t, err)
	chats := localOllama(t, `{"tldr":"One question","topics":[],"decisions":[],"meetings":[],"needs_you":[`+
		`{"text":"Answer Bob","kind":"mention","refs":["inbox#`+f.ids["inbox slack"]+`"]}]}`)
	cloudCalled := filepath.Join(t.TempDir(), "called")
	stub := filepath.Join(t.TempDir(), "claude")
	require.NoError(t, os.WriteFile(stub, fmt.Appendf(nil, "#!/bin/sh\ntouch %q\nexit 1\n", cloudCalled), 0o755))
	f.tick(t, true, config.LocalOnlySlack)
	cfg, err := os.ReadFile(f.config)
	require.NoError(t, err)
	cfg = bytes.Replace(cfg, []byte("    model: qwen\n"), []byte("    model: qwen\n    on_battery: true\n"), 1)
	require.NoError(t, os.WriteFile(f.config, fmt.Appendf(cfg, "claude_path: %q\n", stub), 0o600))
	t.Setenv(agentEnvMarkers[0], "1")

	code, out, errOut := f.run(t, "catchup", "run", "--from", day(48), "--to", day(24), "--json")
	require.Equal(t, 0, code, errOut)
	var got catchupRunEnvelope
	require.NoError(t, json.Unmarshal([]byte(out), &got), out)
	assert.EqualValues(t, 1, chats.Load(), "the local model wrote the recap")
	assert.NoFileExists(t, cloudCalled, "no cloud model was started")
	require.Len(t, got.Body.NeedsYou, 1, "%s\n%s", out, errOut)
	assert.Equal(t, "Answer Bob", got.Body.NeedsYou[0].Text)
	require.Len(t, got.Body.NeedsYou[0].Refs, 1)
	assert.Equal(t, "mention", got.Body.NeedsYou[0].Refs[0].Label)
	assert.NotContains(t, out+errOut, rawSlack)
	assert.NotContains(t, errOut, "hidden")

	for _, args := range [][]string{{"catchup", "show", fmt.Sprint(got.RecapID)}, {"catchup", "list", "--json"}} {
		code, out, errOut := f.run(t, args...)
		require.Equal(t, 0, code, errOut)
		assert.Contains(t, out, "Answer Bob")
		assert.NotContains(t, out+errOut, rawSlack)
	}
}
