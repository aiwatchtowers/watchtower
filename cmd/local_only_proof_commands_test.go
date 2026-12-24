package cmd

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/automations/automationstest"
	"watchtower/internal/db"
)

// printPath is one command that can print raw text, run by a coding agent
// whose model is in the cloud.
type printPath struct {
	path  string // its key in localOnlyDecisions
	args  func(e *proofEnv) []string
	shows []string
}

func fixedCommand(args ...string) func(*proofEnv) []string {
	return func(*proofEnv) []string { return args }
}

func rowCommand(row string, args ...string) func(*proofEnv) []string {
	return func(e *proofEnv) []string { return append(append([]string{}, args...), e.id(row)) }
}

var printPaths = []printPath{
	{"inbox", fixedCommand("inbox"), []string{"slack/snippet", "email/snippet"}},
	{"inbox", fixedCommand("inbox", "--json"), []string{"slack/snippet", "email/snippet"}},
	{"inbox show", rowCommand("inbox slack", "inbox", "show"), []string{"slack/snippet"}},
	{"inbox show", rowCommand("inbox email", "inbox", "show"), []string{"email/snippet"}},
	{"meeting-prep transcript show", rowCommand("transcript", "meeting-prep", "transcript", "show"), []string{"meetings/transcript"}},
	{"meeting-prep transcript export", rowCommand("transcript", "meeting-prep", "transcript", "export", "--format", "txt"), []string{"meetings/segment"}},
	{"automations outputs", fixedCommand("automations", "outputs"), []string{"slack/cardtitle", "email/cardtitle", "meetings/cardtitle"}},
	{"db shell", fixedCommand("db", "shell", "-c", "SELECT text FROM messages UNION ALL SELECT body_text FROM gmail_messages UNION ALL SELECT transcript_text FROM meeting_transcripts"),
		[]string{"slack/message", "email/body", "meetings/transcript"}},
	{"kb search", fixedCommand("kb", "search", "budget", "--source", "slack"), []string{"slack/message"}},
	{"kb search", fixedCommand("kb", "search", "budget", "--source", "gmail"), []string{"email/subject"}},
	{"kb search", fixedCommand("kb", "search", "budget", "--source", "transcript"), []string{"meetings/segment"}},
	{"kb search", fixedCommand("kb", "search", "budget", "--source", "idea", "--json"), []string{"slack/ideaquote", "email/ideaquote", "meetings/ideaquote"}},
	{"meeting-prep transcript list", fixedCommand("meeting-prep", "transcript", "list"), []string{"meetings/transcript"}},
	{"tracks show", rowCommand("track", "tracks", "show"), []string{"slack/trackquote"}},
	{"actions list", fixedCommand("actions", "list", "--json"), []string{"slack/failedaction", "slack/pendingaction", "slack/actionresult"}},
	{"actions show", rowCommand("failed", "actions", "show"), []string{"slack/failedaction", "slack/actionresult", "slack/actionerror"}},
	{"actions reject", rowCommand("pending", "actions", "reject"), []string{"slack/pendingaction"}},
	{"automations runs", rowCommand("automation", "automations", "runs"), []string{"slack/runerror"}},
	{"automations steps", rowCommand("run", "automations", "steps"), []string{"slack/step", "email/step", "meetings/step"}},
	{"automations dry-run", rowCommand("reader", "automations", "dry-run"), []string{"slack/message", "email/body", "meetings/transcript"}},
}

// printsApart are the guarded commands a test elsewhere runs.
var printsApart = map[string]string{
	"inbox task": "prints an id only; TestLocalOnly_InboxTaskCopiesNothing proves that no target keeps the text",
}

func seedCommands(t *testing.T, e *proofEnv) {
	t.Helper()
	seedTools(t, e)
	for _, status := range []string{"failed", "pending"} {
		id, err := e.d.InsertAgentAction(db.AgentAction{Tool: "claude_ai_connector_call", Surface: "main", Status: status,
			ArgsJSON: `{"q":"` + mark("slack", status+"action") + `"}`})
		require.NoError(t, err)
		e.exec(t, `UPDATE agent_actions SET result_json = ?, error = ? WHERE id = ?`, `"`+mark("slack", "actionresult")+`"`, mark("slack", "actionerror"), id)
		e.ids[status] = id
	}
	e.ids["reader"] = automationstest.SeedAutomation(t, e.d, "---\nname: Reader\ntrigger:\n  manual: true\npermissions:\n"+readsAllPermissions+
		"outputs: [report]\n---\nReads.\n\n```js\n"+readsAll(e)+"output.report({title: \"Reader\", body: seen});\n```\n", automationstest.SeedOptions{Slug: "reader"}).ID
}

// Every command an agent may run, with nothing ticked, each source alone and
// everything ticked.
func TestLocalOnlyProof_CommandsUnderAgent(t *testing.T) {
	for _, ticked := range append([][]string{nil, proofSources}, []string{"slack"}, []string{"email"}, []string{"meetings"}) {
		t.Run("ticked "+strings.Join(ticked, "+"), func(t *testing.T) {
			e := newProofEnv(t, proofRun{provider: "claude", ticked: ticked}, nil)
			seedCommands(t, e)
			t.Setenv(agentEnvMarkers[0], "1")
			for _, p := range printPaths {
				args := p.args(e)
				code, out := e.cli(t, args...)
				got := marksIn(out)
				assert.Empty(t, marksOf(got, ticked...), "`watchtower %s` printed raw text of %v to an agent", strings.Join(args, " "), ticked)
				if len(ticked) == 0 {
					require.Zero(t, code, "%v: %s", args, out)
					assert.Subset(t, got, p.shows, "%v: %.400s", args, out)
				}
			}
		})
	}
}

func TestLocalOnlyProof_EveryPrintingCommandHasAPath(t *testing.T) {
	for path, d := range localOnlyDecisions {
		if d.how != rawRefuses && d.how != rawFilters {
			continue
		}
		found := printsApart[path] != ""
		for _, p := range printPaths {
			found = found || p.path == path
		}
		assert.True(t, found, "`watchtower %s` can print raw text: add a row to printPaths", path)
	}
}

// The commands that say they print none, over a workspace full of markers and
// with everything ticked.
func TestLocalOnlyProof_NoOtherCommandPrintsRawText(t *testing.T) {
	e := newProofEnv(t, proofRun{provider: "claude", ticked: proofSources}, nil)
	seedCommands(t, e)
	t.Setenv(agentEnvMarkers[0], "1")
	for _, args := range quietCommands {
		_, out := e.cli(t, strings.Fields(args)...)
		assert.Empty(t, marksIn(out), "`watchtower %s` printed raw text", args)
		t.Logf("%s: %.120q", args, out)
	}
	assert.Empty(t, marksIn(joinStarts(e.cloud.starts(t))))
}

// quietCommands print what the AI made or no text at all.
var quietCommands = []string{
	"briefing", "briefing list", "calendar", "calendar events", "catchup list", "catchup show 1", "day-plan", "day-plan show", "day-plan list",
	"decisions", "digest", "ideas list", "jira users", "meeting-prep", "people", "profile", "reaction-commands list", "targets",
	"tracks", "trends", "users", "channels", "status", "actions approve 1", "actions apply 1", "actions dismiss 1", "automations list",
}
