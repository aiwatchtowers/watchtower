package cmd

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/automations"
	"watchtower/internal/automations/automationstest"
	"watchtower/internal/chat"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/instructions"
	"watchtower/internal/policy/policytest"
	"watchtower/internal/sessionfeed"
	"watchtower/internal/tools"
)

// processedCommands make AI calls that the table says hold nothing raw.
var processedCommands = []string{
	"day-plan generate --force",
	"digest summary --days 7",
	"digest generate --since 2",
	"targets suggest-links 1 --json",
	"targets generate --text budget --source-type track --source-id 1",
	"targets ai-update 1 --instruction shorten",
	"tracks create --text budget",
	"meeting-prep extract-topics --text budget",
	"tune digest.channel --instructions shorter",
	"ideas mine",
	"catchup feedback 1 --topic 0 --rating down --comment less",
	"tracks watch 1 --text budget",
	"memory seed",
	"memory retrieve-compare --out OUT",
}

// processedText is what the one cloud call of each processedCommands entry must
// hold of the workspace or of the command, in words that no prompt template has
// ("budget" alone is in two of them). Empty for a command that asks no cloud model
// here.
var processedText = map[string]string{
	"day-plan generate --force":                                        "Agree the budget",
	"digest summary --days 7":                                          "Discussion about API PR review",
	"digest generate --since 2":                                        "",
	"targets suggest-links 1 --json":                                   "Cut the budget",
	"targets generate --text budget --source-type track --source-id 1": "Track #1: Agree the budget",
	"targets ai-update 1 --instruction shorten":                        "Title: Agree the budget",
	"tracks create --text budget":                                      "USER REQUEST (what to watch for):\nbudget",
	"meeting-prep extract-topics --text budget":                        "=== RAW TEXT ===\nbudget",
	"tune digest.channel --instructions shorter":                       "shorter",
	"ideas mine": "",
	"catchup feedback 1 --topic 0 --rating down --comment less": "TOPIC: Budget",
	"tracks watch 1 --text budget":                              "- text: Agree the budget",
	"memory seed":                                               "",
	"memory retrieve-compare --out OUT":                         "",
}

// Every call that says it holds nothing raw, over a workspace whose raw places
// all hold markers, with everything ticked: it goes to the cloud as before,
// and no marker is in it.
func TestLocalOnlyProof_ProcessedCallsHoldNoRawText(t *testing.T) {
	e := newProofEnv(t, proofRun{provider: "claude", ticked: proofSources}, nil)
	seedTools(t, e)
	e.exec(t, `INSERT INTO targets (id, text, level, period_start, period_end, status, priority, ownership, source_type)
		VALUES (1, 'Agree the budget', 'day', '2026-01-02', '2026-01-02', 'todo', 'high', 'mine', 'manual'),
		(2, 'Cut the budget', 'week', '2026-01-02', '2026-01-09', 'todo', 'high', 'mine', 'manual')`)
	e.exec(t, `INSERT INTO catchup_recaps (id, period_from, period_to, status, body_json) VALUES (1, 1, 2, 'ready',
		'{"topics":[{"title":"Budget","narrative":"agreed","refs":[{"area":"inbox","id":1}]}]}')`)
	e.exec(t, `INSERT INTO chat_conversations (id, title, created_at, updated_at) VALUES (1, 'Planning', 1, 1)`)
	report := filepath.Join(t.TempDir(), "report.md")
	seen := 0
	for _, c := range processedCommands {
		_, out := e.cli(t, strings.Fields(strings.Replace(c, "OUT", report, 1))...)
		t.Logf("%s: %.150q", c, out)
		starts := e.cloud.starts(t)
		calls := starts[seen:]
		seen = len(starts)
		sent, listed := processedText[c]
		require.True(t, listed, "%s: give its text in processedText", c)
		if sent == "" {
			assert.Empty(t, calls, "%s: what does it send? Give its text in processedText", c)
			continue
		}
		if assert.Len(t, calls, 1, c) {
			assert.NotEmpty(t, strings.TrimSpace(calls[0].stdin), "%s: an empty message", c)
			assert.Contains(t, calls[0].system+calls[0].stdin, sent, "%s: the prompt without its text proves nothing", c)
		}
	}
	assert.Empty(t, marksIn(joinStarts(e.cloud.starts(t))))
	assert.Empty(t, marksIn(e.printed.String()), "a command printed raw text")
	called := e.cloud.calls.cloudTags()
	for _, tag := range digest.LocalCallTags() {
		call, _ := digest.LocalCallFor(tag)
		if len(call.Raw) > 0 {
			continue
		}
		why, listed := processedElsewhere[tag]
		assert.NotEqual(t, listed, slices.Contains(called, tag), "%s: run it in processedCommands or give the reason in processedElsewhere (%s)", tag, why)
	}
}

// processedElsewhere are the calls without raw text that the test above does
// not make, each with the path that proves it or why nothing raw can be in it.
var processedElsewhere = map[string]string{
	"chat.title":            "path: chat title",
	"targets.next_step":     "path: next step of a target",
	"ask":                   "path: ask",
	"instructions.suggest":  "path: instruction suggestions",
	"coach.propose":         "reads the owner's chat lines through the function ownerLinePaths proves (instructions.CollectOwnerLines)",
	"terminal.title":        "the owner's own messages in a terminal session",
	"people.batch":          "message counts and what digests wrote; people.reduce, in callPaths, runs beside it",
	"people.team":           "finished people cards",
	"digest.daily":          "finished channel digests",
	"digest.weekly":         "finished daily digests",
	"ideas.digest_jira":     "issues and comments of Jira and Linear, which are not sources that can be ticked",
	"memory.render_map":     "pages the AI wrote",
	"memory.revise_beliefs": "statements and episodes the AI wrote",
	"memory.reflect":        "titles and counts",
	"memory.entity_rewrite": "pages and episodes the AI wrote",
	"probe":                 "a fixed text",

	"workbench.ask_guard":      "an agent's last message; it runs outside the guard (askGuardGeneratorFactory) and gets nothing from the database",
	"workbench.spec_review":    "a document of a workbench, its session and files of the folder",
	"workbench.review_lessons": "the owner's comments on code reviews",
	"review.overview":          "a code diff",
	"review.chapters":          "a code diff",
	"review.summary":           "a code diff",
	"watchman.decide":          "a session's question and the owner's decisions",
	"watchman.judge":           "a session's question, or a goal with its commits and reviews",
	"watchman.label":           "the owner's decisions in sessions",
	"watchman.profile":         "the owner's decisions in sessions",
	"watchman.draft":           "a target, or a session's title, prompts, targets and last report",
	"watchman.relevance":       "a target and a git log",
}

// ownerLinePaths: what the instruction miner and the coach read of the owner's
// chats. A question the model on this Mac answered may quote raw text.
var ownerLinePaths = []proofPath{
	{name: "instruction suggestions", answers: []answer{{text: `{"suggestions":[]}`}}, noLocal: true, tags: []string{"instructions.suggest"}, shows: []string{"slack/question", "email/question", "meetings/question"},
		run: func(t *testing.T, e *proofEnv) {
			at := time.Now().Unix()
			for i := range 6 { // half of the chats are answered by the model on this Mac
				conv, provider, text := i+1, "claude", "keep it short"
				if i%2 == 0 {
					provider, text = "ollama", "keep it short "+mark("slack", "question")+" "+mark("email", "question")+" "+mark("meetings", "question")
				}
				e.exec(t, `INSERT INTO chat_conversations (id, title, created_at, updated_at) VALUES (?, 'Chat', ?, ?)`, conv, at, at)
				e.exec(t, `INSERT INTO chat_messages (id, conversation_id, parent_id, role, text, status, created_at, turn_id, provider)
					VALUES (?, ?, NULL, 'user', ?, 'complete', ?, 'a', NULL), (?, ?, ?, 'assistant', 'done', 'complete', ?, 'a', ?)`,
					conv*10, conv, text, at, conv*10+1, conv, conv*10, at, provider)
				e.exec(t, `UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?`, conv*10+1, conv)
			}
			gen, closeGen := cliPooledGenerator(e.cfg)
			defer closeGen()
			miner := instructions.Miner{DB: e.d, Gen: gen, Now: time.Now,
				Read: func(db.RecentWorkbenchSession) ([]sessionfeed.Entry, error) { return nil, nil }}
			_, _, err := miner.Run(t.Context())
			require.NoError(t, err)
		}},
}

func TestLocalOnlyProof_OwnerLines(t *testing.T) {
	for _, p := range ownerLinePaths {
		t.Run(p.name, func(t *testing.T) { prove(t, p, "claude") })
	}
}

// What agent() of a recipe reads by itself. The model is in the cloud behind
// the address of the server on this Mac: the one loop whose reads this program
// answers in its own process.
func TestLocalOnlyProof_AgentOfARecipeReads(t *testing.T) {
	uses := func(e *proofEnv) []toolUse {
		return []toolUse{{"list_messages", `{"channel":"backend"}`}, {"get_idea", rowArgs("idea gmail")(e)}, {"get_transcript", rowArgs("transcript")(e)}}
	}
	for _, ticked := range [][]string{nil, {"slack"}, {"email"}, {"meetings"}, proofSources} {
		t.Run("ticked "+strings.Join(ticked, "+"), func(t *testing.T) {
			e := newProofEnv(t, proofRun{provider: "claude", ticked: ticked}, nil)
			cloudHTTPModel(t, e, uses(e))
			names := []string{"list_messages", "get_idea", "get_transcript"}
			manifest, err := automations.ParseManifest([]string{"tool:list_messages", "tool:get_idea", "tool:get_transcript", "agent:run"}, nil,
				automations.Scope{Kind: automations.ScopePersonal})
			require.NoError(t, err)
			a := automationstest.SeedAutomation(t, e.d, agentRecipeText(`return 1`, ""), automationstest.SeedOptions{Slug: "acme"})
			run, _, err := e.d.EnqueueAutomationRun(db.EnqueueRequest{AutomationID: a.ID, Trigger: db.TriggerManual, Now: time.Now()})
			require.NoError(t, err)
			_, err = e.d.ClaimAutomationRun(run, "h", "snapshot", 50000, 5, time.Now())
			require.NoError(t, err)
			runner := &runtimeBAgentRunner{cfg: e.cfg, database: e.d, reg: buildAutomationRegistry(e.cfg, e.d)}
			_, err = runner.Run(t.Context(), automations.AgentRequest{Instruction: "hi", Deadline: time.Now().Add(time.Minute), Tools: names,
				Manifest: manifest, RunID: run, Binding: tools.Binding{Surface: tools.AutomationSurface}})
			require.NoError(t, err)
			got := marksIn(joinStarts(e.cloud.starts(t)))
			assert.Empty(t, marksOf(got, ticked...))
			if len(ticked) == 0 {
				assert.Subset(t, got, readByServer)
			}
		})
	}
}

// The server of a Claude or a Codex agent() reads the same config file: it is
// given the run's own.
func TestLocalOnlyProof_AgentOfARecipeServer(t *testing.T) {
	for _, provider := range []string{"claude", "codex"} {
		t.Run(provider, func(t *testing.T) {
			e := newProofEnv(t, proofRun{provider: provider}, nil)
			runRecipe(t, e, "  - agent:run\n  - llm:light\n", `return agent("look").text;`, automationstest.SeedOptions{})
			served := 0
			for _, s := range e.cloud.starts(t) {
				args, ok := mcpServerOf(t, s)
				if !ok {
					continue
				}
				served++
				i := slices.Index(args, "--config")
				require.GreaterOrEqual(t, i, 0, "%v", args)
				assert.Equal(t, flagConfig, args[i+1])
			}
			assert.NotZero(t, served)
		})
	}
}

// The owner's claude.ai connectors and the Slack Live connector: their servers
// are the cloud's, so a source is closed by hiding its tools. A tool that is
// not denied would hand over the source.
func TestLocalOnlyProof_Connectors(t *testing.T) {
	denied := map[string]string{"slack": "mcp__claude_ai_Slack", "email": "mcp__claude_ai_Gmail"}
	for _, ticked := range [][]string{nil, {"slack"}, {"email"}, proofSources} {
		t.Run("ticked "+strings.Join(ticked, "+"), func(t *testing.T) {
			e := newProofEnv(t, proofRun{provider: "claude", ticked: ticked}, nil)
			claudeAILoginEnv(t)
			policytest.Set(t, nil)
			e.cfg.AI.ClaudeAI.Connectors = true
			require.NoError(t, e.d.UpsertSlackLiveStatus(liveRow("claude", "ok", "", time.Now())))
			oneTurn(t, e)
			starts := e.cloud.starts(t)
			require.NotEmpty(t, starts)
			for source, tool := range denied {
				if !strings.Contains(starts[0].argv, tool) {
					e.cloud.record(t, mark(source, "connector"))
				}
			}
			got := marksIn(joinStarts(e.cloud.starts(t)))
			assert.Empty(t, marksOf(got, ticked...), fmt.Sprintf("argv: %.2000s", starts[0].argv))
			if len(ticked) == 0 {
				assert.Subset(t, got, []string{"slack/connector", "email/connector"})
			}
		})
	}
}

// oneTurn is a message to a new chat session, as the engine sends it.
func oneTurn(t *testing.T, e *proofEnv) {
	t.Helper()
	conv := e.add(t, "chat", `INSERT INTO chat_conversations (title, created_at, updated_at) VALUES ('', 1, 1)`)
	startSession(t, e, conv, chat.Command{TurnID: "c", Text: "and now"})
}
