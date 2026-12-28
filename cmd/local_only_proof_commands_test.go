package cmd

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/automations"
	"watchtower/internal/automations/automationstest"
	"watchtower/internal/db"
	"watchtower/internal/kb"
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
	{"automations show", rowCommand("watch", "automations", "show", "--json"), watchMarks},
	{"automations git-status", func(e *proofEnv) []string {
		return []string{"automations", "git-status", "--compare", e.gitRecipe, "--json"}
	},
		[]string{"slack/gitmine", "email/gitmine", "meetings/gitmine", "slack/gitmain", "email/gitmain", "meetings/gitmain"}},
	{"automations git-status", fixedCommand("automations", "git-status"), []string{"slack/check", "email/check", "meetings/check"}},
	{"reaction-commands list", fixedCommand("reaction-commands", "list"), []string{"slack/reactionerror"}},
}

const printsRunError = "raw text is only in the error it fails with, and a row of printPaths has to succeed; TestLocalOnlyProof_RunErrorUnderAgent runs it"

// printsApart are the guarded commands a test elsewhere runs.
var printsApart = map[string]string{
	"inbox task":        "prints an id only; TestLocalOnly_InboxTaskCopiesNothing proves that no target keeps the text",
	"briefing generate": printsRunError,
	"day-plan generate": printsRunError,
	"tracks generate":   printsRunError,
	"tracks scan":       printsRunError,
	"ideas mine":        printsRunError,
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
	e.exec(t, `INSERT INTO reaction_commands (account_id, channel_id, message_ts, emoji, status, error)
		VALUES (1, 'C1', '1.1', 'eyes', 'failed', ?)`, mark("slack", "reactionerror"))
	seedGitRecipe(t, e)
	e.ids["reader"] = automationstest.SeedAutomation(t, e.d, "---\nname: Reader\ntrigger:\n  manual: true\npermissions:\n"+readsAllPermissions+
		"outputs: [report]\n---\nReads.\n\n```js\n"+readsAll(e)+"output.report({title: \"Reader\", body: seen});\n```\n", automationstest.SeedOptions{Slug: "reader"}).ID
}

// seedGitRecipe adds a recipe with an instruction of unknown origin that the
// repository's check refused, and another version of it on main.
func seedGitRecipe(t *testing.T, e *proofEnv) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	e.gitRecipe = filepath.Join(dir, filepath.FromSlash(choiceRecipe))
	texts := func(place string) string {
		return mark("slack", place) + " " + mark("email", place) + " " + mark("meetings", place)
	}
	mine := "---\nname: Digest\ntrigger: {schedule: \"0 9 * * *\"}\n" + automations.InstructionOriginLine + "\n---\n" + texts("gitmine") + "\n"
	require.NoError(t, os.MkdirAll(filepath.Dir(e.gitRecipe), 0o755))
	require.NoError(t, os.WriteFile(e.gitRecipe, []byte(recipeSaying(texts("gitmain"))), 0o600))
	gitAt(t, dir, "init", "-q", "-b", "main")
	gitAt(t, dir, "remote", "add", "origin", filepath.Join(dir, "none.git"))
	gitAt(t, dir, "add", "-A")
	gitAt(t, dir, "commit", "-q", "-m", "one")
	gitAt(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	require.NoError(t, os.WriteFile(e.gitRecipe, []byte(mine), 0o600))
	bench, err := e.d.CreateWorkbench("acme", dir)
	require.NoError(t, err)
	e.exec(t, `INSERT INTO automations (scope, project_id, slug, path, name, trigger_kind, recipe_text)
		VALUES ('workbench', ?, 'digest', ?, 'Digest', 'schedule', ?)`, bench, e.gitRecipe, mine)
	e.exec(t, `INSERT INTO automation_pushes (path, workbench_id, op, recipe_text, state, detail, queued_at, updated_at)
		VALUES (?, ?, 'write', ?, 'refused_hook', ?, '2026-01-02T03:04:05Z', '2026-01-02T03:04:05Z')`,
		e.gitRecipe, bench, mine, "digest.md: "+texts("check"))
}

// A merge moves an idea's quotes to another one. The idea that got them is
// hidden from an agent at once, before the index has seen the merge, and after.
func TestLocalOnlyProof_MergedIdea(t *testing.T) {
	for _, ticked := range [][]string{nil, {"slack"}} {
		t.Run("ticked "+strings.Join(ticked, "+"), func(t *testing.T) {
			e := newProofEnv(t, proofRun{provider: "claude", ticked: ticked}, nil)
			seedCommands(t, e)
			clean := e.add(t, "clean idea", `INSERT INTO ideas (kind, title, essence, status) VALUES ('idea', 'Clean plan', 'budget', 'active')`)
			e.exec(t, `INSERT INTO idea_mentions (idea_id, source, quote, said_at) VALUES (?, 'jira', 'budget in the tracker', '2026-01-01T00:00:00Z')`, clean)
			e.index(t)
			tx, err := e.d.Begin()
			require.NoError(t, err)
			_, err = db.MergeIdeaTx(tx, int(e.ids["idea slack"]), int(clean))
			require.NoError(t, err)
			require.NoError(t, tx.Commit())

			t.Setenv(agentEnvMarkers[0], "1")
			search := func() []string {
				code, out := e.cli(t, "kb", "search", "budget", "--source", "idea", "--json")
				require.Zero(t, code, "%s", out)
				return marksOf(marksIn(out), "slack")
			}
			before := search()
			_, err = kb.Run(t.Context(), e.d, kb.Options{Sources: []string{"idea"}, Now: time.Now()})
			require.NoError(t, err)
			after := search()
			if len(ticked) > 0 {
				assert.Empty(t, before, "before the index run")
				assert.Empty(t, after, "after it")
				return
			}
			assert.Contains(t, after, "slack/ideaquote", "with nothing ticked the merged idea is found")
		})
	}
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
// with everything ticked, each printing a seeded row.
func TestLocalOnlyProof_NoOtherCommandPrintsRawText(t *testing.T) {
	e := newProofEnv(t, proofRun{provider: "claude", ticked: proofSources}, nil)
	seedCommands(t, e)
	seedProcessed(t, e)
	t.Setenv(agentEnvMarkers[0], "1")
	for _, c := range textlessCommands {
		args := strings.Fields(c.path + " " + c.args)
		if c.row != "" {
			args = append(args, e.id(c.row))
		}
		_, out := e.cli(t, args...)
		assert.Contains(t, out, c.holds, "`watchtower %s` has to print a seeded row", strings.Join(args, " "))
		assert.Empty(t, marksIn(out), "`watchtower %s` printed raw text", strings.Join(args, " "))
	}
	assert.Empty(t, marksIn(joinStarts(e.cloud.starts(t))))
}

// textlessCommand is a command that prints what the AI made or no text at all.
type textlessCommand struct {
	path  string // its key in localOnlyDecisions, when it is there
	args  string
	row   string // the seeded row whose id is the last argument
	holds string // what its output holds, from the row it reads
}

var textlessCommands = []textlessCommand{
	{path: "briefing", holds: processed},
	{path: "briefing list", holds: "1 attention item"},
	{path: "calendar", holds: processed},
	{path: "calendar events", holds: processed},
	{path: "catchup list", holds: "ready"},
	{path: "catchup list", args: "--json", holds: processed},
	{path: "catchup show", row: "catchup", holds: processed},
	{path: "day-plan", holds: processed},
	{path: "day-plan show", holds: processed},
	{path: "day-plan list", holds: "0/1"},
	{path: "decisions", holds: processed},
	{path: "digest", holds: processed},
	{path: "ideas list", holds: processed},
	{path: "jira users", holds: processed},
	{path: "meeting-prep", args: "evt", holds: processed},
	{path: "meeting-prep transcript recap", row: "transcript", holds: "recap"},
	{path: "memory open", args: processed + "-team", holds: "Owns the"},
	{path: "memory recall", args: processed, holds: processed + " plan"},
	{path: "people", holds: processed},
	{path: "profile", holds: processed},
	{path: "targets", holds: processed},
	{path: "targets show", row: "target", holds: processed},
	{path: "targets note list", row: "target", holds: processed + " note"},
	{path: "tracks", holds: processed},
	{path: "tracks events", row: "track", holds: processed},
	{path: "trends", holds: processed},
	{path: "users", holds: processed},
	{path: "workbench spec-review show", args: "--json --ask", row: "spec", holds: processed + " gap"},
	{path: "workbench spec-review thread-context", args: "--item bs:0123456789ab --ask", row: "spec", holds: processed + " gap"},
	{path: "channels", holds: processed},
	{path: "status", holds: processed},
	{path: "automations list", holds: "reader"},
	// These three refuse under an agent: the refusal is their whole answer.
	{path: "actions approve", args: "1", holds: "owner"},
	{path: "actions apply", args: "1", holds: "owner"},
	{path: "actions dismiss", args: "1", holds: "owner"},
}

// quietElsewhere are the commands a path of another table runs: prove looks at
// what each command of a path printed.
var quietElsewhere = map[string]string{
	"catchup run":                      "catchup run",
	"chat title":                       "chat title",
	"meeting-prep recap":               "meeting-prep recap",
	"meeting-prep transcript chapters": "transcript chapters",
	"meeting-prep transcript followup": "transcript followup",
	"meeting-prep transcript notes":    "transcript notes",
	"meeting-prep transcript save":     "transcript save",
	"memory digest-compare":            "memory digest-compare",
	"profile style-sample":             "profile style-sample",
	"targets extract":                  "targets extract from a Slack item",
	"targets next-step":                "next step of a target",
}

// quietNotRun are the commands no table runs, each with its reason.
var quietNotRun = map[string]string{
	"logs":         "TestLocalOnlyProof_DaemonLog runs it on the log of a real cycle",
	"tasks":        "prints one line that the command is gone and exits the program",
	"memory index": "as logs: a consolidation writes the index",
}

// Every command that says it prints no raw text is run somewhere.
func TestLocalOnlyProof_EveryQuietCommandIsRun(t *testing.T) {
	for path, d := range localOnlyDecisions {
		if d.how != rawProcessed {
			continue
		}
		run := slices.ContainsFunc(textlessCommands, func(c textlessCommand) bool { return c.path == path }) ||
			slices.ContainsFunc(processedCommands, func(c string) bool { return c == path || strings.HasPrefix(c, path+" ") })
		elsewhere, named := quietElsewhere[path]
		if named {
			assert.True(t, isProofPath(elsewhere), "%s: no path is called %q", path, elsewhere)
		}
		assert.True(t, run || named || quietNotRun[path] != "", "`watchtower %s` says it prints no raw text: add a row to textlessCommands", path)
		assert.False(t, run && quietNotRun[path] != "", "`watchtower %s` is run: the reason is out of date", path)
	}
	for _, listed := range []map[string]string{quietElsewhere, quietNotRun} {
		for path := range listed {
			assert.Equal(t, rawProcessed, localOnlyDecisions[path].how, "%s is no such command", path)
		}
	}
}

// allProofPaths are the paths prove runs.
func allProofPaths() []proofPath {
	return slices.Concat(callPaths, imagePaths, recipePaths, chatPaths, ownerLinePaths)
}

// isProofPath: a path of that name is proved.
func isProofPath(name string) bool {
	return slices.ContainsFunc(allProofPaths(), func(p proofPath) bool { return p.name == name })
}

// A reason that leans on a path or on another test names one that is there.
func TestLocalOnlyProof_ReasonsNameWhatIsThere(t *testing.T) {
	for tag, why := range processedElsewhere {
		if name, ok := strings.CutPrefix(why, "path: "); ok {
			assert.True(t, slices.ContainsFunc(allProofPaths(), func(p proofPath) bool { return p.name == name && slices.Contains(p.tags, tag) }),
				"%s: no path %q makes that call", tag, name)
		}
	}
	files, err := filepath.Glob("*_test.go")
	require.NoError(t, err)
	var source strings.Builder
	for _, file := range files {
		body, err := os.ReadFile(file)
		require.NoError(t, err)
		source.Write(body)
	}
	testName := regexp.MustCompile(`Test[A-Z]\w+`)
	for _, reasons := range []map[string]string{processedElsewhere, printsApart, quietNotRun, toolsNotSwept, unseenSources} {
		for what, why := range reasons {
			for _, name := range testName.FindAllString(why, -1) {
				assert.Contains(t, source.String(), "\nfunc "+name+"(", "%s: its reason names a test that is gone", what)
			}
		}
	}
}
