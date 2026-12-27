package cmd

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/ai"
	"watchtower/internal/aiconsent"
	"watchtower/internal/aiconsent/aiconsenttest"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/harness/llmclient"
	"watchtower/internal/providers"
	"watchtower/internal/providers/caps"
	"watchtower/internal/providers/transport"
	"watchtower/internal/specreview"
)

type fakeSpecReviewAgent struct {
	out    string
	calls  int
	folder string
}

func (a *fakeSpecReviewAgent) Review(_ context.Context, folder, _, _ string) (string, bool, error) {
	a.calls++
	a.folder = folder
	return a.out, true, nil
}

// useSpecReviewAgent swaps the agent factory: no test reaches claude/codex.
func useSpecReviewAgent(t *testing.T, a *fakeSpecReviewAgent) {
	t.Helper()
	old := specReviewAgentFactory
	specReviewAgentFactory = func(*config.Config, string) specreview.Agent { return a }
	t.Cleanup(func() { specReviewAgentFactory = old })
}

const specReviewDoc = "# Spec\n\nGoal: mute a channel for a day.\n\n## Behaviour\n\nMuting lasts twenty-four hours.\n"

// specReviewAsk files a spec review ask on a fresh workbench, queued.
func specReviewAsk(t *testing.T) (*db.DB, int64, string) {
	t.Helper()
	database, wb, _, repo := reviewFixture(t)
	var id int64
	require.NoError(t, database.WithTx(func(tx *sql.Tx) error {
		var err error
		id, _, err = database.InsertOwnerAsk(tx, db.OwnerAsk{WorkbenchID: wb, Kind: "review", Title: "Spec",
			DocPath: "docs/specs/x-design.md", DocSnapshot: specReviewDoc, DocType: "spec"})
		if err != nil {
			return err
		}
		return database.QueueSpecReview(tx, id, time.Now(), nil)
	}))
	return database, id, repo
}

func runSpecReview(t *testing.T, args ...string) (string, error) {
	t.Helper()
	out, _, err := runWorkbench(t, append([]string{"spec-review"}, args...)...)
	resetSetFlags(workbenchSpecReviewCmd.Commands()...)
	return out, err
}

func TestSpecReviewShow_JSONKeysPinned(t *testing.T) {
	database, id, _ := specReviewAsk(t)
	_, err := database.Exec(`INSERT INTO spec_review_marks (ask_id, item_key, state, body, about, updated_at) VALUES (?, 'ag:0123456789ab', 'comment', 'why?', '', '2026-10-25T10:00:00Z'), (?, 'ag:ba9876543210', 'comment', 'keep', 'Threads stay unmuted', '2026-10-25T10:00:00Z')`, id, id)
	require.NoError(t, err)

	out, err := runSpecReview(t, "show", "--ask", itoa(id), "--json")
	require.NoError(t, err)
	var m map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(out), &m), out)
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	assert.Equal(t, []string{"ask_id", "attempt", "dropped", "finished_at", "ledger", "loop", "loop_end", "marks", "model", "open_items", "provider",
		"queued_at", "reason", "result", "round", "started_at", "status", "thread_findings"}, keys)
	assert.Equal(t, "null", string(m["result"]), "no result yet")
	assert.Equal(t, "[]", string(m["thread_findings"]), "none yet")
	assert.JSONEq(t, `{"ag:0123456789ab":{"state":"comment","body":"why?","updated_at":"2026-10-25T10:00:00Z"},`+
		`"ag:ba9876543210":{"state":"comment","body":"keep","about":"Threads stay unmuted","updated_at":"2026-10-25T10:00:00Z"}}`, string(m["marks"]))
}

func TestSpecReviewShowJSON_ThreadFindings(t *testing.T) {
	database, id, _ := specReviewAsk(t)
	f1 := `{"key":"tf:0123456789ab","kind":"differs","title":"A","thread":"1:2:ag:x"}`
	f2 := `{"key":"tf:ba9876543210","kind":"missing","title":"B","thread":"1:2:ag:y"}`
	for key, js := range map[string]string{"tf:0123456789ab": f1, "tf:ba9876543210": f2} {
		require.NoError(t, database.InsertSpecReviewThreadFinding(db.SpecReviewThreadFinding{
			AskID: id, ItemKey: key, Thread: "1:2:ag:x", Finding: js, CreatedAt: "2026-11-08T10:00:00Z"}))
	}

	out, err := runSpecReview(t, "show", "--ask", itoa(id), "--json")
	require.NoError(t, err)
	var m map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(out), &m), out)
	assert.JSONEq(t, "["+f1+","+f2+"]", string(m["thread_findings"]), "the stored findings, by key")
}

func TestSpecReviewStart_RunningRefused(t *testing.T) {
	database, id, _ := specReviewAsk(t)
	ok, err := database.ClaimSpecReview(id, 99, time.Now())
	require.NoError(t, err)
	require.True(t, ok)

	_, err = runSpecReview(t, "start", "--ask", itoa(id), "--force")
	require.Error(t, err)
	var ec *exitCodeError
	require.True(t, errors.As(err, &ec), "%v", err)
	assert.Equal(t, 3, ec.code)
	assert.Contains(t, err.Error(), "already running")
	row, err := database.GetSpecReview(id)
	require.NoError(t, err)
	assert.Equal(t, "running", row.Status)
	assert.Equal(t, 99, row.PID)
}

func TestSpecReviewStart_ForceRequeuesFinished(t *testing.T) {
	database, id, _ := specReviewAsk(t)
	ok, err := database.ClaimSpecReview(id, 99, time.Now())
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, database.FailSpecReview(id, 99, "boom", time.Now()))

	_, err = runSpecReview(t, "start", "--ask", itoa(id))
	var ec *exitCodeError
	require.True(t, errors.As(err, &ec), "%v", err)
	assert.Equal(t, 3, ec.code)

	_, err = runSpecReview(t, "start", "--ask", itoa(id), "--force")
	require.NoError(t, err) // launches /usr/bin/false (the test exe)
	row, err := database.GetSpecReview(id)
	require.NoError(t, err)
	assert.Equal(t, "queued", row.Status)
	assert.Equal(t, 1, row.Attempt, "the owner's run starts the sweep's launch count over")
}

func TestSpecReviewStart_NotASpecRefused(t *testing.T) {
	database, wb, _, _ := reviewFixture(t)
	var id int64
	require.NoError(t, database.WithTx(func(tx *sql.Tx) error {
		var err error
		id, _, err = database.InsertOwnerAsk(tx, db.OwnerAsk{WorkbenchID: wb, Kind: "review", Title: "Guide",
			DocPath: "docs/guide/a.md", DocSnapshot: "# A\n", DocType: "other"})
		return err
	}))
	_, err := runSpecReview(t, "start", "--ask", itoa(id))
	require.Error(t, err)
	_, err = database.GetSpecReview(id)
	assert.ErrorIs(t, err, db.ErrSpecReviewNotFound)
}

func TestSpecReviewRun_StoresResultThroughTheAgent(t *testing.T) {
	database, id, repo := specReviewAsk(t)
	agent := &fakeSpecReviewAgent{out: `{"summary":"Looks right.","agreements":[],"decided_alone":[],"blind_spots":[],"checks":[],"resolved":[],"notes":[]}`}
	useSpecReviewAgent(t, agent)

	_, err := runSpecReview(t, "run", "--ask", itoa(id))
	require.NoError(t, err)
	assert.Equal(t, 1, agent.calls)
	assert.Equal(t, repo, agent.folder, "no session: the workbench folder")
	row, err := database.GetSpecReview(id)
	require.NoError(t, err)
	assert.Equal(t, "done", row.Status)

	out, err := runSpecReview(t, "show", "--ask", itoa(id), "--json")
	require.NoError(t, err)
	var m struct {
		Result specreview.Result `json:"result"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &m), out)
	assert.Equal(t, "Looks right.", m.Result.Summary)
}

// D20 (#1886): a reviewer the daemon sweep relaunched (background origin,
// not admitted) checks consent before it claims the row: paused, it exits
// cleanly, the row stays queued for the sweep and no reviewer runs.
func TestSpecReviewRun_BackgroundOriginPausedLeavesQueued(t *testing.T) {
	database, id, _ := specReviewAsk(t)
	agent := &fakeSpecReviewAgent{out: `{"summary":"x"}`}
	useSpecReviewAgent(t, agent)
	aiconsenttest.Use(t, "cli", map[string]string{aiconsent.EnvOrigin: "background"}, false)

	_, err := runSpecReview(t, "run", "--ask", itoa(id))
	require.NoError(t, err)
	assert.Equal(t, 0, agent.calls)
	row, err := database.GetSpecReview(id)
	require.NoError(t, err)
	assert.Equal(t, "queued", row.Status)
	assert.Equal(t, 1, row.Attempt)
}

// Ruling 8: the claude reviewer mounts no MCP server and runs read-only in
// the folder within the turn cap.
func TestSpecReviewClaudeClient_NoMCPReadFolder(t *testing.T) {
	folder := t.TempDir()
	// /usr/bin/false: argv building never reaches a real claude.
	args := specReviewClaudeClient(&config.Config{ClaudePath: "/usr/bin/false"}, "strong", folder).ArgsForTest("sys", "user")
	require.NotNil(t, args)
	assert.NotContains(t, args, "--mcp-config")
	assert.Contains(t, args, "--strict-mcp-config")
	turns := slices.Index(args, "--max-turns")
	require.GreaterOrEqual(t, turns, 0)
	assert.Equal(t, strconv.Itoa(specreview.MaxTurns), args[turns+1])
	src := slices.Index(args, "--setting-sources")
	require.GreaterOrEqual(t, src, 0)
	assert.Equal(t, "", args[src+1], "a read-folder run loads no settings")
	tools := slices.Index(args, "--tools")
	require.GreaterOrEqual(t, tools, 0)
	assert.Contains(t, args[tools+1], "Read")
	assert.NotContains(t, args[tools+1], "Bash")
}

// Ruling 8: the codex reviewer disables the owner's servers and mounts none.
func TestSpecReviewCodexClient_NoMCPServers(t *testing.T) {
	home := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(home, "config.toml"), []byte("[mcp_servers.mine]\ncommand = \"npx\"\n"), 0o600))
	t.Setenv("CODEX_HOME", home)
	folder := t.TempDir()
	runHome, removeHome, err := specReviewCodexHome()
	require.NoError(t, err)
	t.Cleanup(removeHome)
	// /usr/bin/false: the version probe never runs a real codex.
	args := specReviewCodexClient(&config.Config{CodexPath: "/usr/bin/false"}, "strong", folder, runHome).ArgsForTest("sys", "user")
	require.NotNil(t, args)
	joined := strings.Join(args, "\x00")
	assert.Contains(t, joined, `"mine"={enabled=false}`, "the owner's server is switched off")
	assert.NotContains(t, joined, "--db-path")
	assert.NotContains(t, joined, "enabled=true")
	sandbox := slices.Index(args, "--sandbox")
	require.GreaterOrEqual(t, sandbox, 0)
	assert.Equal(t, "read-only", args[sandbox+1])
	cd := slices.Index(args, "--cd")
	require.GreaterOrEqual(t, cd, 0)
	assert.Equal(t, folder, args[cd+1])
}

// No run that reads files ever starts without a read folder.
func TestSpecReviewCLIAgent_EmptyFolderRefused(t *testing.T) {
	built := recordModuleBuilds(t, func(llmclient.Options) (ai.Provider, func(), error) { return nil, nil, errors.New("built") })
	defer func() { assert.Empty(t, *built, "no client is built") }()
	for _, p := range append([]string{"claude", "codex"}, folderToolsProviders(t)...) {
		a := &specReviewCLIAgent{cfg: &config.Config{AI: config.AIConfig{Provider: p}}, model: "m"}
		_, codeRead, err := a.Review(context.Background(), "", "sys", "user")
		require.Error(t, err, p)
		assert.False(t, codeRead, p)
	}
}

// folderToolsProviders is every provider that reads a folder through
// Watchtower's own tools.
func folderToolsProviders(t *testing.T) (ids []string) {
	t.Helper()
	for _, p := range providers.All() {
		if p.Caps.ReadFolder == caps.ReadFolderFolderTools {
			ids = append(ids, p.ID)
		}
	}
	require.NotEmpty(t, ids)
	return ids
}

// moduleBuild is one agent client asked of a module.
type moduleBuild struct {
	id      string
	options llmclient.Options
}

type recordingBuilder struct {
	llmclient.Builder
	build func(llmclient.Options) (ai.Provider, func(), error)
}

func (b recordingBuilder) NewAgentClient(o llmclient.Options) (ai.Provider, func(), error) {
	return b.build(o)
}

// recordModuleBuilds has build make every module's agent client, and returns
// what was asked. The real module must exist.
func recordModuleBuilds(t *testing.T, build func(llmclient.Options) (ai.Provider, func(), error)) *[]moduleBuild {
	t.Helper()
	var got []moduleBuild
	old := moduleBuilder
	t.Cleanup(func() { moduleBuilder = old })
	moduleBuilder = func(id string) (llmclient.Builder, bool) {
		module, ok := old(id)
		return recordingBuilder{module, func(o llmclient.Options) (ai.Provider, func(), error) {
			got = append(got, moduleBuild{id, o})
			return build(o)
		}}, ok
	}
	return &got
}

// noOtherReviewer points cfg at a claude and a codex that must never run.
func noOtherReviewer(t *testing.T, cfg *config.Config) {
	t.Helper()
	claude, codex := newClaudeStub(t, "a foreign answer"), newClaudeStub(t, "a foreign answer")
	cfg.ClaudePath, cfg.CodexPath = claude.path, codex.path
	t.Cleanup(func() {
		assert.NoFileExists(t, filepath.Join(claude.dir, "argv"), "claude ran")
		assert.NoFileExists(t, filepath.Join(codex.dir, "argv"), "codex ran")
	})
}

// answeringProvider is a client that answers at once.
type answeringProvider struct {
	ai.Provider
	text string
	err  error
}

func (p answeringProvider) QuerySync(context.Context, string, string, string) (string, *ai.Usage, error) {
	return p.text, nil, p.err
}

// The reviewer on a folder_tools provider is its module's agent client, with
// the folder tools as the only server, and never a claude or codex. Its
// cleanup runs however the review ends.
func TestSpecReviewModuleClient(t *testing.T) {
	boom := errors.New("boom")
	for _, id := range folderToolsProviders(t) {
		for name, tc := range map[string]struct {
			build, call error
			noCleanup   bool
		}{
			"an answer":                     {},
			"a failed call":                 {call: boom},
			"a failed constructor":          {build: boom},
			"a failed one, with no cleanup": {build: boom, noCleanup: true},
		} {
			t.Run(id+"/"+name, func(t *testing.T) {
				cfg := &config.Config{AI: config.AIConfig{Provider: id}}
				noOtherReviewer(t, cfg)
				cleaned := 0
				built := recordModuleBuilds(t, func(llmclient.Options) (ai.Provider, func(), error) {
					if tc.noCleanup {
						return nil, nil, tc.build
					}
					return answeringProvider{text: "ok", err: tc.call}, func() { cleaned++ }, tc.build
				})
				folder := t.TempDir()
				out, codeRead, err := (&specReviewCLIAgent{cfg: cfg, model: "strong"}).Review(t.Context(), folder, "sys", "user")

				require.Len(t, *built, 1)
				assert.Equal(t, moduleBuild{id, llmclient.Options{Config: cfg, Model: "strong", ReadFolder: folder, NoMCP: true, MaxTurns: 40}}, (*built)[0])
				assert.Equal(t, 40, specreview.MaxTurns)
				if !tc.noCleanup {
					assert.Equal(t, 1, cleaned, "the cleanup ran")
				}
				if tc.build == nil && tc.call == nil {
					require.NoError(t, err)
					assert.True(t, codeRead)
					assert.Equal(t, "ok", out)
					return
				}
				require.ErrorIs(t, err, boom)
				assert.ErrorContains(t, err, id+" reviewer: ")
			})
		}
		t.Run(id+"/its own module", func(t *testing.T) {
			c, cleanup, err := specReviewModuleClient(&config.Config{AI: config.AIConfig{Provider: id}}, "strong", t.TempDir())
			require.NoError(t, err)
			require.NotNil(t, c)
			assert.NotPanics(t, cleanup)
		})
	}

	// A provider whose module builds no client is an error, not another provider.
	c, cleanup, err := specReviewModuleClient(&config.Config{AI: config.AIConfig{Provider: "claude"}}, "strong", t.TempDir())
	require.ErrorIs(t, err, transport.ErrUnwired)
	assert.Nil(t, c)
	assert.NotPanics(t, cleanup)
}

// folderToolsStub is the scripted agent of a folderToolsReviewer.
type folderToolsStub struct {
	acpStub
	bin      string
	launches func(*testing.T) int
}

// folderToolsReviewer is a provider that reads a folder through Watchtower's
// tools, and its scripted agent.
type folderToolsReviewer struct {
	name, model string
	says        func(text string) string // an answer of one model turn
	turns       func(n int) string       // an answer of n model turns
	stub        func(t *testing.T, turn, server string) (*folderToolsStub, *config.Config)
}

var folderToolsReviewers = []folderToolsReviewer{
	{"opencode", "acme/large", openCodeSays, openCodeTurns, func(t *testing.T, turn, server string) (*folderToolsStub, *config.Config) {
		t.Helper()
		s, cfg := newOpenCodeFolderStub(t, turn, server)
		return &folderToolsStub{s.acpStub, s.bin, s.launches}, cfg
	}},
	{"copilot", "auto", copilotSays, copilotTurns, func(t *testing.T, turn, server string) (*folderToolsStub, *config.Config) {
		t.Helper()
		s, cfg := newCopilotFolderStub(t, turn, server)
		return &folderToolsStub{s.acpStub, s.bin, s.launches}, cfg
	}},
}

// eachFolderToolsReviewer runs test on every folder_tools provider.
func eachFolderToolsReviewer(t *testing.T, test func(t *testing.T, r folderToolsReviewer)) {
	t.Helper()
	for _, r := range folderToolsReviewers {
		t.Run(r.name, func(t *testing.T) { test(t, r) })
	}
}

func (r folderToolsReviewer) agent(t *testing.T, turn, server string) (*folderToolsStub, *specReviewCLIAgent) {
	t.Helper()
	stub, cfg := r.stub(t, turn, server)
	noOtherReviewer(t, cfg)
	return stub, &specReviewCLIAgent{cfg: cfg, model: r.model}
}

// The reviewer has the folder tools as its one server, with no database, and
// the turn cap of the other reviewers.
func TestSpecReview_FolderToolsReviewerReadsUnderTheTurnCap(t *testing.T) {
	eachFolderToolsReviewer(t, testFolderToolsTurnCap)
}

func testFolderToolsTurnCap(t *testing.T, r folderToolsReviewer) {
	t.Helper()
	stub, agent := r.agent(t, r.turns(specreview.MaxTurns), folderServerLives)
	folder := t.TempDir()
	out, codeRead, err := agent.Review(t.Context(), folder, "sys", "user")
	require.NoError(t, err)
	assert.True(t, codeRead)
	assert.Equal(t, "done", out)
	args := stub.mcpArgs(t)
	require.Len(t, args, 6)
	assert.Equal(t, []string{"mcp", "--read-folder", folder, "--folder-only", "--ready-file"}, args[:5])
	stub.assertGone(t)

	stub, agent = r.agent(t, r.turns(specreview.MaxTurns+1), folderServerLives)
	_, _, err = agent.Review(t.Context(), t.TempDir(), "sys", "user")
	var f *providers.Failure
	require.ErrorAs(t, err, &f)
	assert.Equal(t, providers.Budget, f.Category)
	assert.ErrorContains(t, err, fmt.Sprintf("stopped after %d model turns", specreview.MaxTurns))
	stub.assertGone(t)
}

// A review cancelled in the middle of its answer leaves no process.
func TestSpecReview_FolderToolsCancelledLeavesNoProcess(t *testing.T) {
	eachFolderToolsReviewer(t, testFolderToolsCancelled)
}

func testFolderToolsCancelled(t *testing.T, r folderToolsReviewer) {
	t.Helper()
	stub, agent := r.agent(t, r.says("done"), folderServerSilent)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	prompted, err := os.OpenFile(filepath.Join(stub.dir, "prompted"), os.O_RDWR, 0) // never waits for a writer
	require.NoError(t, err)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_, _ = prompted.Read(make([]byte, 1))
		cancel()
	}()
	_, _, err = agent.Review(ctx, t.TempDir(), "sys", "user")
	assert.ErrorIs(t, ctx.Err(), context.Canceled, "it waited for the answer: %v", err)
	_, _ = prompted.WriteString("x") // the reader ends when no prompt came
	<-ended
	require.NoError(t, prompted.Close())
	var f *providers.Failure
	require.ErrorAs(t, err, &f)
	assert.Equal(t, providers.Cancelled, f.Category)
	stub.assertGone(t)
}

// ask is a queued spec review ask whose `spec-review run` uses the scripted
// agent.
func (r folderToolsReviewer) ask(t *testing.T, turn, server string) (d *db.DB, askID int64, repo string, stub *folderToolsStub) {
	t.Helper()
	stub, cfg := r.stub(t, turn, server)
	noOtherReviewer(t, cfg)
	d, askID, repo = specReviewAsk(t)
	raw, err := json.Marshal(map[string]any{ // YAML too
		"active_workspace": "test", "claude_path": cfg.ClaudePath, "codex_path": cfg.CodexPath,
		"ai":     map[string]any{"provider": cfg.AI.Provider},
		"agents": map[string]any{cfg.AI.Provider: map[string]any{"path": stub.bin}},
	})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(flagConfig, raw, 0o600))
	return d, askID, repo, stub
}

const specReviewReply = `{"summary":"Looks right.","agreements":[],"decided_alone":[],"blind_spots":[],"checks":[],"resolved":[],"notes":[]}`

// A reviewer whose tool server never came, or died before the answer, marks
// the run failed: an answer from the prompt alone is never stored as a review.
func TestSpecReview_ToolsStoppedMarksFailed(t *testing.T) {
	eachFolderToolsReviewer(t, testFolderToolsStopped)
}

func testFolderToolsStopped(t *testing.T, r folderToolsReviewer) {
	t.Helper()
	for name, tc := range map[string]struct{ server, reason string }{
		"it never started":   {folderServerNever, "tools did not start"},
		"it died on the way": {folderServerDies, "tools stopped during the answer"},
	} {
		t.Run(name, func(t *testing.T) {
			d, id, _, stub := r.ask(t, r.says(specReviewReply), tc.server)
			_, err := runSpecReview(t, "run", "--ask", itoa(id))
			require.ErrorContains(t, err, tc.reason)
			row, err := d.GetSpecReview(id)
			require.NoError(t, err)
			assert.Equal(t, "failed", row.Status)
			assert.Contains(t, row.Reason, r.name+" reviewer")
			assert.Contains(t, row.Reason, tc.reason)
			assert.Empty(t, row.Result)
			assert.Equal(t, 1, stub.launches(t), "no second try")
			stub.assertGone(t)
		})
	}
}

// BEHAVIOR SPECREVIEW-01 on a folder_tools provider: the run writes its own
// spec_reviews row, and neither another table nor the folder.
func TestSpecReview01_FolderToolsRunWritesOnlyItsRow(t *testing.T) {
	eachFolderToolsReviewer(t, testFolderToolsRunWritesOnlyItsRow)
}

func testFolderToolsRunWritesOnlyItsRow(t *testing.T, r folderToolsReviewer) {
	t.Helper()
	for name, server := range map[string]string{"done": folderServerLives, "failed": folderServerDies} {
		t.Run(name, func(t *testing.T) {
			d, id, repo, stub := r.ask(t, r.says(specReviewReply), server)
			tables := func() map[string][]string {
				out := map[string][]string{}
				for _, table := range queryValues(t, d, `SELECT name FROM sqlite_master WHERE type = 'table' AND name != 'spec_reviews'`) {
					out[table] = queryValues(t, d, fmt.Sprintf(`SELECT * FROM %q`, table))
				}
				return out
			}
			folder := func() (out []string) {
				require.NoError(t, filepath.Walk(repo, func(p string, info os.FileInfo, err error) error {
					if err == nil {
						out = append(out, fmt.Sprint(p, info.Mode(), info.Size(), info.ModTime().UnixNano()))
					}
					return err
				}))
				return out
			}
			_, err := d.Exec(`INSERT INTO owner_asks (project_id, kind, title, doc_path) SELECT project_id, kind, 'Another', doc_path FROM owner_asks WHERE id = ?`, id)
			require.NoError(t, err)
			_, err = d.Exec(`INSERT INTO spec_reviews (ask_id, status, queued_at) SELECT max(id), 'queued', '2026-12-01T00:00:00Z' FROM owner_asks`)
			require.NoError(t, err)
			others := func() []string {
				return queryValues(t, d, fmt.Sprintf(`SELECT * FROM spec_reviews WHERE ask_id != %d`, id))
			}
			beforeOthers := others()
			require.NotEmpty(t, beforeOthers)
			beforeTables, beforeFolder := tables(), folder()
			require.NotEmpty(t, beforeTables["owner_asks"])

			_, err = runSpecReview(t, "run", "--ask", itoa(id))
			require.Equal(t, name == "done", err == nil, "%v", err)
			row, err := d.GetSpecReview(id)
			require.NoError(t, err)
			require.Equal(t, name, row.Status)
			assert.Equal(t, repo, stub.mcpArgs(t)[2])
			assert.Equal(t, beforeTables, tables(), "no table but spec_reviews changes")
			assert.Equal(t, beforeOthers, others(), "nor another ask's review")
			assert.Equal(t, beforeFolder, folder(), "the folder is untouched")
		})
	}
}

func TestSpecReviewReveal_CLI(t *testing.T) {
	database, id, _ := specReviewAsk(t)
	_, err := database.Exec(`UPDATE spec_reviews SET loop = 'author', round = 1 WHERE ask_id = ?`, id)
	require.NoError(t, err)

	_, err = runSpecReview(t, "reveal", "--ask", itoa(id), "--reason", "timeout")
	require.Error(t, err, "only session_gone and owner are accepted")
	row, err := database.GetSpecReview(id)
	require.NoError(t, err)
	assert.Equal(t, "author", row.Loop)

	_, err = runSpecReview(t, "reveal", "--ask", itoa(id), "--reason", "session_gone")
	require.NoError(t, err)
	row, err = database.GetSpecReview(id)
	require.NoError(t, err)
	assert.Equal(t, "owner", row.Loop)
	assert.Equal(t, "session_gone", row.LoopEnd)

	_, err = runSpecReview(t, "reveal", "--ask", itoa(id), "--reason", "session_gone")
	require.NoError(t, err, "an already revealed row is fine")

	out, err := runSpecReview(t, "show", "--ask", itoa(id), "--json")
	require.NoError(t, err)
	var m map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(out), &m))
	assert.Equal(t, `"owner"`, string(m["loop"]))
	assert.Equal(t, `"session_gone"`, string(m["loop_end"]))
	assert.JSONEq(t, `[]`, string(m["open_items"]))

	// Show Now: reason owner.
	database2, id2, _ := specReviewAsk(t)
	_, err = database2.Exec(`UPDATE spec_reviews SET loop = 'author', round = 1, status = 'done', open_items = '[]' WHERE ask_id = ?`, id2)
	require.NoError(t, err)
	_, err = runSpecReview(t, "reveal", "--ask", itoa(id2), "--reason", "owner")
	require.NoError(t, err)
	row, err = database2.GetSpecReview(id2)
	require.NoError(t, err)
	assert.Equal(t, "owner", row.LoopEnd)
}

// codexReviewer is the codex spec reviewer over a codex stub playing
// stream, with rollout ("" = none) written to the run's home first; the
// owner's codex home holds a sign-in and a config.
func codexReviewer(t *testing.T, stream, rollout string) (*claudeStub, *specReviewCLIAgent, string) {
	t.Helper()
	stub := newClaudeStub(t, stream)
	if rollout != "" {
		require.NoError(t, os.WriteFile(filepath.Join(stub.dir, "rollout"), []byte(rollout), 0o600))
	}
	owner := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(owner, "auth.json"), []byte(`{"fake":true}`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(owner, "config.toml"), []byte("model = \"acme\"\n"), 0o600))
	t.Setenv("CODEX_HOME", owner)
	cfg := &config.Config{CodexPath: stub.path, AI: config.AIConfig{Provider: "codex"}}
	return stub, &specReviewCLIAgent{cfg: cfg, model: "strong"}, owner
}

// SPECREVIEW-01 note / AUTO-08's unit: the codex reviewer is capped at
// specreview.MaxTurns model turns, as claude's --max-turns caps the claude
// reviewer; a stream past the cap fails with a budget failure.
func TestSpecReview_CodexReviewerHasTheTurnCap(t *testing.T) {
	stub, agent, _ := codexReviewer(t, codexResponses(specreview.MaxTurns+1), "")
	_, _, err := agent.Review(context.Background(), t.TempDir(), "sys", "user")
	require.Error(t, err)
	var f *providers.Failure
	require.True(t, errors.As(err, &f), "a typed failure: %v", err)
	assert.Equal(t, providers.Budget, f.Category)
	assert.Contains(t, err.Error(), fmt.Sprintf("stopped after %d model turns", specreview.MaxTurns))
	assert.NotContains(t, stub.argv(t), "--ephemeral", "the run counts its rollout")

	_, agent, _ = codexReviewer(t, codexResponses(specreview.MaxTurns), "")
	out, codeRead, err := agent.Review(context.Background(), t.TempDir(), "sys", "user")
	require.NoError(t, err)
	assert.True(t, codeRead)
	assert.Equal(t, "done", out)
}

// N5 (ask #522): the reviewer counts its rollout, which lives in a private
// home with the owner's sign-in and config linked, and is removed with it.
func TestCodexSpecReview_StopsAtMaxTurnsFromRollout(t *testing.T) {
	stub, agent, owner := codexReviewer(t, codexResponses(1), codexRollout(specreview.MaxTurns+1))
	_, _, err := agent.Review(context.Background(), t.TempDir(), "sys", "user")
	require.Error(t, err)
	assert.Contains(t, err.Error(), fmt.Sprintf("stopped after %d model turns", specreview.MaxTurns))

	home := strings.TrimSpace(string(readFile(t, filepath.Join(stub.dir, "codex-home"))))
	assert.NotEqual(t, owner, home, "never the owner's codex home")
	assert.Equal(t, filepath.Join(owner, "auth.json"), strings.TrimSpace(string(readFile(t, filepath.Join(stub.dir, "codex-auth-link")))))
	assert.Equal(t, "model = \"acme\"\n", string(readFile(t, filepath.Join(stub.dir, "codex-home.toml"))), "the owner's config is linked")
	assert.Contains(t, string(readFile(t, filepath.Join(stub.dir, "home-ls"))), "rollout-")
	_, err = os.Stat(home)
	assert.True(t, os.IsNotExist(err), "the home, rollout included, is removed")
	assert.FileExists(t, filepath.Join(owner, "auth.json"), "the owner's sign-in is untouched")
	assert.FileExists(t, filepath.Join(owner, "config.toml"))
}

// An owner signed in without an auth.json (the keyring store, tied to the
// codex home) keeps the reviewer in their own home, --ephemeral as before,
// its cap counted from the stream.
func TestCodexSpecReview_KeyringSignInKeepsTheOwnersHome(t *testing.T) {
	stub, agent, owner := codexReviewer(t, codexResponses(specreview.MaxTurns+1), "")
	require.NoError(t, os.Remove(filepath.Join(owner, "auth.json")))
	_, _, err := agent.Review(context.Background(), t.TempDir(), "sys", "user")
	require.ErrorContains(t, err, fmt.Sprintf("stopped after %d model turns", specreview.MaxTurns))
	assert.Equal(t, owner, strings.TrimSpace(string(readFile(t, filepath.Join(stub.dir, "codex-home")))))
	assert.Contains(t, stub.argv(t), "--ephemeral")
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return data
}
