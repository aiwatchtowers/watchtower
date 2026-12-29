package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/automations"
	"watchtower/internal/automations/automationstest"
	"watchtower/internal/automations/builtin"
	"watchtower/internal/briefing"
	"watchtower/internal/config"
	"watchtower/internal/daemon"
	"watchtower/internal/dayplan"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/llmusage"
	"watchtower/internal/prompts"
)

// TestWireBuiltins_SlotExecutorHasMainBackends: the slot executor runs on
// the main executor's backends (the read tools of automationBackends) plus
// the daemon's primitives and the shipped prompts, and the wiring stands on
// its own — no wireAutomations, as when the owner-recipe upgrade step failed
// (automationsOK == false).
func TestWireBuiltins_SlotExecutorHasMainBackends(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfg := &config.Config{ActiveWorkspace: "acme",
		Briefing: config.BriefingConfig{Enabled: true}, DayPlan: config.DayPlanConfig{Enabled: true}}
	require.NoError(t, os.MkdirAll(cfg.WorkspaceDir(), 0o755))
	database := db.OpenTestDB(t)
	gen := &automationstest.FakeGenerator{}
	logger := log.New(io.Discard, "", 0)
	d := daemon.New(cfg)
	d.SetLogger(logger)
	d.SetDB(database)
	d.SetBriefingPipeline(briefing.New(database, cfg, gen, logger))
	d.SetDayPlanPipeline(dayplan.New(database, cfg, gen, logger))

	b := slotBackends(d, cfg, database, gen)
	require.NotNil(t, b.Registry)
	_, ok := b.Registry.Get("list_targets")
	assert.True(t, ok, "the slot executor has automationBackends' read tools")
	for _, name := range automations.BuiltinPrimitiveNames {
		assert.NotNil(t, b.Primitives[name], name)
	}
	require.NotNil(t, b.DefaultPrompt)
	_, err := b.DefaultPrompt("morning-brief", "brief", "")
	require.NoError(t, err)

	r := wireBuiltins(d, cfg, database, gen, logger)
	require.NotNil(t, r)
	a, err := database.GetBuiltinAutomation("morning-brief")
	require.NoError(t, err)
	assert.True(t, a.Confirmed(), "the shipped text is confirmed by the sync")

	// The runner executes on the slot executor: a manual run on a no-owner
	// install fails with db.ErrNoOwner (OWNER-02), with no model call.
	run, err := r.RunNow(context.Background(), "morning-brief", automations.BuiltinInput{Only: []string{"brief.compose"}})
	require.NoError(t, err)
	assert.Equal(t, db.RunFailed, run.Status)
	assert.Contains(t, run.Error, db.ErrNoOwner.Error())
	assert.Zero(t, gen.CallCount())
}

// TestWireBuiltins_LogsAnUnusedOwnerCopy: an owner copy that is not a
// regular file is not used, and the daemon's start says so.
func TestWireBuiltins_LogsAnUnusedOwnerCopy(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfg := &config.Config{ActiveWorkspace: "acme", Briefing: config.BriefingConfig{Enabled: true}}
	require.NoError(t, os.MkdirAll(builtin.OwnerCopyPath(cfg.WorkspaceDir(), "morning-brief"), 0o755)) // a directory
	database := db.OpenTestDB(t)
	var buf bytes.Buffer
	logger := log.New(&buf, "", 0)
	d := daemon.New(cfg)
	d.SetLogger(logger)
	d.SetDB(database)

	wireBuiltins(d, cfg, database, &automationstest.FakeGenerator{}, logger)
	assert.Contains(t, buf.String(), "built-in morning-brief: the edited copy is not a regular file; using the built-in")
}

// builtinCLI is a temp workspace for the built-in CLI paths: the automations
// CLI fixture's database and config (features as given), an owner, one
// target (data for a brief and a plan) and a FakeGenerator behind the
// built-in runs' generator seam.
type builtinCLI struct {
	d   *db.DB
	cfg *config.Config
	gen *automationstest.FakeGenerator
	ws  string
}

const (
	builtinBriefReply = `{"attention":[],"your_day":[],"what_happened":[],"team_pulse":[],"coaching":[]}`
	builtinPlanReply  = `{"timeblocks":[],"backlog":[{"source_type":"task","source_id":"1","title":"Write tests","description":"d","rationale":"r","priority":"medium"}],"summary":"ok"}`
)

func newBuiltinCLI(t *testing.T, featuresOn bool, replies ...string) *builtinCLI {
	t.Helper()
	d := writeActionsConfig(t)
	on := strconv.FormatBool(featuresOn)
	// schema_format current: executeCLI goes through the root command, whose
	// pre-run would otherwise run the one-time schema upgrade on this database.
	require.NoError(t, os.WriteFile(flagConfig, []byte("active_workspace: test\nbriefing:\n  enabled: "+on+
		"\nday_plan:\n  enabled: "+on+"\ndb:\n  schema_format: "+strconv.Itoa(db.CurrentSchemaFormat)+"\n"), 0o600))
	cfg, err := loadAutomationsConfig()
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(automations.PersonalDir(cfg.WorkspaceDir()), 0o755))
	require.NoError(t, d.UpsertWorkspace(db.Workspace{ID: "T001", Name: "acme", Domain: "acme"}))
	_, err = d.CreateSlackAccount(db.SlackAccount{CurrentUserID: "U001"})
	require.NoError(t, err)
	_, err = d.CreateTarget(db.Target{Text: "Write tests", Level: "day", PeriodStart: "2026-04-23", PeriodEnd: "2026-04-23",
		Priority: "medium", Status: "todo", Ownership: "mine", SourceType: "manual"})
	require.NoError(t, err)
	gen := &automationstest.FakeGenerator{Replies: replies, Usage: []digest.Usage{{Tokens: llmusage.Tokens{Input: 10, Output: 5}}}}
	useBuiltinGenerator(t, gen)
	// The Morning brief has moved to Automations (the daemon's one-time step).
	require.NoError(t, d.RecordBuiltinMigration(morningBriefID, db.BuiltinMigrationDone, "", time.Now()))
	return &builtinCLI{d: d, cfg: cfg, gen: gen, ws: cfg.WorkspaceDir()}
}

// newUnmovedBuiltinCLI is newBuiltinCLI before the Morning brief's one-time
// move: no builtin_migrations row.
func newUnmovedBuiltinCLI(t *testing.T, featuresOn bool, replies ...string) *builtinCLI {
	t.Helper()
	c := newBuiltinCLI(t, featuresOn, replies...)
	_, err := c.d.Exec(`DELETE FROM builtin_migrations`)
	require.NoError(t, err)
	return c
}

// row syncs the Morning brief and returns its row.
func (c *builtinCLI) row(t *testing.T) *db.Automation {
	t.Helper()
	a, err := builtin.SyncOne(context.Background(), c.d, c.ws, c.cfg, morningBriefID, time.Now())
	require.NoError(t, err)
	return a
}

// writeCopy writes the owner's copy of the Morning brief with an edited
// brief prompt and returns the synced row (unconfirmed).
func (c *builtinCLI) writeCopy(t *testing.T, brief string) *db.Automation {
	t.Helper()
	e, ok := builtin.Lookup(morningBriefID)
	require.True(t, ok)
	data, err := builtin.RenderOwnerCopy(e, map[string]string{"brief": brief})
	require.NoError(t, err)
	path := builtin.OwnerCopyPath(c.ws, morningBriefID)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, data, 0o600))
	a := c.row(t)
	require.True(t, a.Overridden)
	return a
}

// executeCLI runs the root command as main does and returns its exit code
// and what it printed on stderr.
func executeCLI(t *testing.T, args ...string) (int, string) {
	t.Helper()
	r, w, err := os.Pipe()
	require.NoError(t, err)
	orig := os.Stderr
	os.Stderr = w
	var out bytes.Buffer
	rootCmd.SetOut(&out)
	// --config explicitly: a parse without it puts the flag's default (the
	// real config path) back into flagConfig.
	cfgPath := flagConfig
	rootCmd.SetArgs(append(args, "--config", cfgPath))
	code := Execute()
	flagConfig = cfgPath
	// The parse marked --config changed: a later runRootCmd's resetSetFlags
	// would then put flagConfig back to the real config path.
	rootCmd.PersistentFlags().Lookup("config").Changed = false
	os.Stderr = orig
	require.NoError(t, w.Close())
	stderr, err := io.ReadAll(r)
	require.NoError(t, err)
	rootCmd.SetArgs(nil)
	rootCmd.SetOut(nil)
	for _, c := range []*cobra.Command{dayPlanGenerateCmd, briefingGenerateCmd} {
		c.LocalFlags().VisitAll(func(f *pflag.Flag) { // never the inherited --config
			_ = f.Value.Set(f.DefValue)
			f.Changed = false
		})
	}
	return code, string(stderr)
}

func TestBriefingGenerate_UsesOwnerCopyPrompt(t *testing.T) {
	c := newBuiltinCLI(t, true, builtinBriefReply)
	e, _ := builtin.Lookup(morningBriefID)
	shipped, err := e.DefaultPrompt("brief", "")
	require.NoError(t, err)
	a := c.writeCopy(t, "OWNER COPY MARKER\n"+shipped)
	require.NoError(t, c.d.ConfirmAutomation(a.ID, db.AutomationSeen{ApprovalHash: a.ApprovalHash, ContentHash: a.ContentHash}, db.NoPushBase, time.Now()))

	code, stderr := executeCLI(t, "briefing", "generate")
	require.Equal(t, 0, code, stderr)
	require.Len(t, c.gen.Calls, 1)
	assert.Contains(t, c.gen.Calls[0].SystemPrompt, "OWNER COPY MARKER", "the prompt is the confirmed copy's")
	b, err := c.d.GetBriefing("U001", time.Now().Format(time.DateOnly))
	require.NoError(t, err)
	require.NotNil(t, b)
	runs := (&autoCLI{d: c.d}).runs(t, a.ID)
	require.Len(t, runs, 1)
	assert.Equal(t, db.TriggerManual, runs[0].Trigger)
	assert.Equal(t, db.RunSucceeded, runs[0].Status)
}

func TestBriefingGenerate_RefusedForUnconfirmedCopy(t *testing.T) {
	c := newBuiltinCLI(t, true, builtinBriefReply)
	c.writeCopy(t, "Edited brief for %s on %s.")
	for _, args := range [][]string{{"briefing", "generate"}, {"day-plan", "generate", "--feedback", "fewer meetings"}} {
		code, stderr := executeCLI(t, args...)
		assert.NotEqual(t, 0, code, args)
		assert.Equal(t, "Morning brief: your edited copy is not confirmed yet — confirm it in Automations → Built in\n", stderr, args)
	}
	assert.Zero(t, c.gen.CallCount())
}

func TestBriefingGenerate_RefusedWhileSlotRuns(t *testing.T) {
	c := newBuiltinCLI(t, true, builtinBriefReply)
	a := c.row(t)
	runID, _, err := c.d.EnqueueAutomationRun(db.EnqueueRequest{AutomationID: a.ID, Trigger: db.TriggerSync, Now: time.Now()})
	require.NoError(t, err)
	ok, err := c.d.ClaimAutomationRun(runID, a.ApprovalHash, a.RecipeText, a.BudgetTokens, a.BudgetMinutes, time.Now())
	require.NoError(t, err)
	require.True(t, ok)
	for _, args := range [][]string{{"briefing", "generate"}, {"day-plan", "generate", "--feedback", "fewer meetings"}} {
		code, stderr := executeCLI(t, args...)
		assert.NotEqual(t, 0, code, args)
		assert.Equal(t, "Morning brief is running now — try again in a minute\n", stderr, args)
	}
	assert.Zero(t, c.gen.CallCount())
}

func TestDayPlanGenerate_FeedbackForcesAndKeepsManualItems(t *testing.T) {
	c := newBuiltinCLI(t, true, builtinPlanReply)
	const date = "2026-04-23"
	code, stderr := executeCLI(t, "day-plan", "generate", "--date", date)
	require.Equal(t, 0, code, stderr)
	plan, err := c.d.GetDayPlan("U001", date)
	require.NoError(t, err)
	require.NotNil(t, plan)
	require.NoError(t, c.d.CreateDayPlanItems(plan.ID, []db.DayPlanItem{{Kind: db.DayPlanItemKindBacklog,
		SourceType: "manual", Title: "Call the plumber", Status: "pending"}}))

	code, stderr = executeCLI(t, "day-plan", "generate", "--date", date, "--feedback", "fewer meetings")
	require.Equal(t, 0, code, stderr)
	require.Equal(t, 2, c.gen.CallCount(), "--feedback regenerates without --force")
	assert.Contains(t, c.gen.Calls[1].SystemPrompt, "fewer meetings")
	again, err := c.d.GetDayPlan("U001", date)
	require.NoError(t, err)
	assert.Equal(t, plan.ID, again.ID)
	assert.Equal(t, 1, again.RegenerateCount)
	items, err := c.d.GetDayPlanItems(again.ID)
	require.NoError(t, err)
	assert.True(t, slices.ContainsFunc(items, func(it db.DayPlanItem) bool { return it.Title == "Call the plumber" }),
		"the manual item is kept")
}

func TestDayPlanGenerate_WorksWithFeatureOff(t *testing.T) {
	c := newBuiltinCLI(t, false, builtinPlanReply)
	code, stderr := executeCLI(t, "day-plan", "generate", "--date", "2026-04-23")
	require.Equal(t, 0, code, stderr)
	plan, err := c.d.GetDayPlan("U001", "2026-04-23")
	require.NoError(t, err)
	require.NotNil(t, plan)
	a, err := c.d.GetBuiltinAutomation(morningBriefID)
	require.NoError(t, err)
	assert.False(t, a.Enabled, "the row keeps mirroring the features' off state")
}

func TestAutomationsRun_BuiltinWithoutRunNowRefused(t *testing.T) {
	c := newBuiltinCLI(t, true)
	a := c.row(t)
	orig := builtinLookup
	builtinLookup = func(id string) (builtin.Entry, bool) {
		e, ok := orig(id)
		e.RunNow, e.NoRunNowNote = false, "Acme runs only at its sync"
		return e, ok
	}
	t.Cleanup(func() { builtinLookup = orig })
	out, err := runAutomations(t, "run", idArg(a.ID))
	require.Error(t, err, out)
	assert.Equal(t, "Acme runs only at its sync", err.Error())
	assert.Empty(t, (&autoCLI{d: c.d}).runs(t, a.ID))
}

// TestAuto09_BuiltinRunNowOnlyQueues: `automations run` of a built-in only
// queues a manual run and asks the daemon for a sync; the CLI executes
// nothing.
func TestAuto09_BuiltinRunNowOnlyQueues(t *testing.T) {
	c := newBuiltinCLI(t, true, builtinBriefReply)
	a := c.row(t)
	signals := 0
	orig := builtinRunSignal
	builtinRunSignal = func(*config.Config) (int, error) { signals++; return 4242, nil }
	t.Cleanup(func() { builtinRunSignal = orig })

	m := runAutomationsJSON(t, "run", idArg(a.ID))
	assert.Equal(t, true, m["at_next_sync"])
	assert.Equal(t, true, m["daemon_running"])
	assert.Equal(t, 1, signals)
	runs := (&autoCLI{d: c.d}).runs(t, a.ID)
	require.Len(t, runs, 1)
	assert.Equal(t, db.RunQueued, runs[0].Status)
	assert.Equal(t, db.TriggerManual, runs[0].Trigger)
	assert.Zero(t, c.gen.CallCount())

	off := newBuiltinCLI(t, false)
	b := off.row(t)
	_, err := runAutomations(t, "run", idArg(b.ID))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "turn it on first")
}

func TestAutomationsReset_RemovesCopyAndConfirmsShipped(t *testing.T) {
	c := newBuiltinCLI(t, true)
	a := c.writeCopy(t, "Edited brief for %s on %s.")
	require.False(t, a.Confirmed())
	m := runAutomationsJSON(t, "reset", idArg(a.ID))
	wantKeys(t, m, "automation_id", "overridden", "approval_hash")
	assert.Equal(t, float64(a.ID), m["automation_id"])
	assert.Equal(t, false, m["overridden"])
	assert.NoFileExists(t, builtin.OwnerCopyPath(c.ws, morningBriefID))
	row, err := c.d.GetBuiltinAutomation(morningBriefID)
	require.NoError(t, err)
	assert.True(t, row.Confirmed(), "the shipped text is confirmed again")
	assert.Equal(t, row.ApprovalHash, m["approval_hash"])

	_, err = runAutomations(t, "reset", idArg((&autoCLI{d: c.d, personal: automations.PersonalDir(c.ws)}).indexRecipe(t, "digest",
		autoCLIRecipeText(`return 1`)).ID))
	require.Error(t, err, "an owner automation is not reset")
}

func TestAutomationsReset_RefusedUnderAgentMarkers(t *testing.T) {
	c := newBuiltinCLI(t, true)
	a := c.writeCopy(t, "Edited brief for %s on %s.")
	for _, marker := range agentEnvMarkers {
		t.Run(marker, func(t *testing.T) {
			t.Setenv(marker, "1")
			_, err := runAutomations(t, "reset", idArg(a.ID))
			require.Error(t, err)
			assert.Contains(t, err.Error(), "under an AI agent")
			assert.FileExists(t, builtin.OwnerCopyPath(c.ws, morningBriefID))
		})
	}
}

func TestAutomationsCLI_BuiltinEnableDisableDeletePointers(t *testing.T) {
	c := newBuiltinCLI(t, true)
	a := c.row(t)
	for _, verb := range []string{"enable", "disable"} {
		_, err := runAutomations(t, verb, idArg(a.ID))
		require.Error(t, err, verb)
		assert.Equal(t, "A built-in turns on and off with its features: watchtower features enable|disable briefing day-plan", err.Error())
	}
	_, err := runAutomations(t, "delete", idArg(a.ID))
	require.Error(t, err)
	assert.Equal(t, "built-ins cannot be deleted; turn it off instead", err.Error())
	row, err := c.d.GetBuiltinAutomation(morningBriefID)
	require.NoError(t, err)
	assert.Equal(t, a.Enabled, row.Enabled)
}

// TestAuto03_BuiltinGetsNoAutoGrant: no auto grant is ever written for a
// built-in, at its current approval hash or otherwise.
func TestAuto03_BuiltinGetsNoAutoGrant(t *testing.T) {
	c := newBuiltinCLI(t, true)
	a := c.row(t)
	for _, state := range []string{"on", "off"} {
		_, err := runAutomations(t, "auto", idArg(a.ID), "create_target", state, "--hash", a.ApprovalHash)
		require.Error(t, err, state)
		assert.Equal(t, "built-ins get no auto grants (AUTO-03)", err.Error())
	}
	grants, err := c.d.ListAutomationToolGrants(a.ID)
	require.NoError(t, err)
	assert.Empty(t, grants)
}

func TestAutomationsSave_BuiltinPathWritesOwnerCopy(t *testing.T) {
	c := newBuiltinCLI(t, true)
	a := c.row(t)
	e, _ := builtin.Lookup(morningBriefID)
	data, err := builtin.RenderOwnerCopy(e, map[string]string{"brief": "Edited brief for %s on %s."})
	require.NoError(t, err)
	file := filepath.Join(t.TempDir(), "draft.md")
	require.NoError(t, os.WriteFile(file, data, 0o600))

	m := runAutomationsJSON(t, "save", "--file", file, "--path", "builtin:morning-brief", "--expect-content-hash", a.ContentHash)
	assert.Equal(t, float64(a.ID), m["automation_id"])
	assert.Equal(t, false, m["confirmed"])
	got, err := os.ReadFile(builtin.OwnerCopyPath(c.ws, morningBriefID))
	require.NoError(t, err)
	assert.Equal(t, data, got)
	fi, err := os.Stat(filepath.Dir(builtin.OwnerCopyPath(c.ws, morningBriefID)))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), fi.Mode().Perm())
	row, err := c.d.GetBuiltinAutomation(morningBriefID)
	require.NoError(t, err)
	assert.True(t, row.Overridden)
	assert.False(t, row.Confirmed())

	// The shipped hash is stale now that a copy exists.
	_, err = runAutomations(t, "save", "--file", file, "--path", "builtin:morning-brief", "--expect-content-hash", a.ContentHash)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "changed on disk")

	// With the copy's hash and --confirm-hash the copy is confirmed.
	m = runAutomationsJSON(t, "save", "--file", file, "--path", "builtin:morning-brief",
		"--expect-content-hash", row.ContentHash, "--confirm-hash", row.ApprovalHash)
	assert.Equal(t, true, m["confirmed"])
	row, err = c.d.GetBuiltinAutomation(morningBriefID)
	require.NoError(t, err)
	assert.True(t, row.Confirmed())
}

func TestAutomationsShow_BuiltinBlockGolden(t *testing.T) {
	c := newBuiltinCLI(t, true)
	a := c.row(t)
	raw, err := os.ReadFile(filepath.Join("..", "internal", "automations", "builtin", "testdata", "show_morning_brief.json"))
	require.NoError(t, err)
	var golden map[string]any
	require.NoError(t, json.Unmarshal(raw, &golden))

	show := runAutomationsJSON(t, "show", idArg(a.ID))
	block, ok := show["builtin"].(map[string]any)
	require.True(t, ok, "show of a built-in has a builtin block: %v", show["builtin"])
	assert.Equal(t, automationJSONKeys(golden), automationJSONKeys(block))
	for _, k := range []string{"costs", "default_prompts"} {
		assert.Equal(t, automationJSONKeys(golden[k].(map[string]any)), automationJSONKeys(block[k].(map[string]any)), k)
	}
	params := block["parameters"].([]any)
	require.Len(t, params, len(golden["parameters"].([]any)))
	assert.Equal(t, automationJSONKeys(golden["parameters"].([]any)[0].(map[string]any)),
		automationJSONKeys(params[0].(map[string]any)))
	assert.Equal(t, "morning-brief", block["id"])
	assert.Equal(t, show, runAutomationsJSON(t, "show", "morning-brief"), "a built-in resolves by its id too")

	list, err := runAutomations(t, "list", "--json")
	require.NoError(t, err)
	var items []map[string]any
	require.NoError(t, json.Unmarshal([]byte(list), &items))
	require.Len(t, items, 1)
	assert.Equal(t, "builtin", items[0]["origin"])
	assert.Equal(t, "morning-brief", items[0]["builtin_id"])
	assert.Equal(t, false, items[0]["overridden"])

	owner := (&autoCLI{d: c.d, personal: automations.PersonalDir(c.ws)}).indexRecipe(t, "digest", autoCLIRecipeText(`return 1`))
	ownerShow := runAutomationsJSON(t, "show", idArg(owner.ID))
	v, present := ownerShow["builtin"]
	assert.True(t, present)
	assert.Nil(t, v, "an owner automation's builtin block is null")
}

// TestAutomationsShow_UnreadableCopyIsCopyError: show reports an owner copy
// it cannot lstat as copy_error instead of failing.
func TestAutomationsShow_UnreadableCopyIsCopyError(t *testing.T) {
	c := newBuiltinCLI(t, true)
	a := c.row(t)
	dir := filepath.Dir(builtin.OwnerCopyPath(c.ws, morningBriefID))
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.Chmod(dir, 0o000))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if _, err := os.Lstat(builtin.OwnerCopyPath(c.ws, morningBriefID)); err == nil || os.IsNotExist(err) {
		t.Skipf("lstat in an unreadable directory gave %v (running as root?)", err)
	}
	show := runAutomationsJSON(t, "show", idArg(a.ID))
	assert.Contains(t, show["builtin"].(map[string]any)["copy_error"], "reading the edited copy")
}

// TestBriefingGenerate_QueuedRunAndBrokenCopyRefusals: a Run Now already
// queued for the next sync and an edited copy that does not parse each get
// their own refusal (not the running / not-confirmed texts).
func TestBriefingGenerate_QueuedRunAndBrokenCopyRefusals(t *testing.T) {
	c := newBuiltinCLI(t, true, builtinBriefReply)
	a := c.row(t)
	_, _, err := c.d.EnqueueAutomationRun(db.EnqueueRequest{AutomationID: a.ID, Trigger: db.TriggerManual, Now: time.Now()})
	require.NoError(t, err)
	code, stderr := executeCLI(t, "briefing", "generate")
	assert.NotEqual(t, 0, code)
	assert.Equal(t, "Morning brief is already queued for the next sync\n", stderr)

	path := builtin.OwnerCopyPath(c.ws, morningBriefID)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte("not a recipe"), 0o600))
	code, stderr = executeCLI(t, "day-plan", "generate", "--feedback", "fewer meetings")
	assert.NotEqual(t, 0, code)
	assert.Equal(t, "Morning brief: your edited copy has an error — fix it in Automations → Built in\n", stderr)
	assert.Zero(t, c.gen.CallCount())
}

func TestAutomationsRun_BuiltinRerunOfRefused(t *testing.T) {
	c := newBuiltinCLI(t, true)
	a := c.row(t)
	orig := builtinRunSignal
	builtinRunSignal = func(*config.Config) (int, error) { return 0, nil }
	t.Cleanup(func() { builtinRunSignal = orig })
	runAutomationsJSON(t, "run", idArg(a.ID))
	first := (&autoCLI{d: c.d}).runs(t, a.ID)
	require.Len(t, first, 1)
	_, err := runAutomations(t, "run", idArg(a.ID), "--rerun-of", idArg(first[0].ID))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--rerun-of")
	assert.Len(t, (&autoCLI{d: c.d}).runs(t, a.ID), 1, "no row carries rerun_of")
}

// A .builtin that is not a real folder is never written or removed through.
func TestAutomationsReset_RefusesLinkedBuiltinFolder(t *testing.T) {
	c := newBuiltinCLI(t, true)
	a := c.row(t)
	elsewhere := t.TempDir()
	victim := filepath.Join(elsewhere, morningBriefID+".md")
	require.NoError(t, os.WriteFile(victim, []byte("keep me"), 0o600))
	require.NoError(t, os.Symlink(elsewhere, filepath.Dir(builtin.OwnerCopyPath(c.ws, morningBriefID))))
	_, err := runAutomations(t, "reset", idArg(a.ID))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is not a folder")
	assert.FileExists(t, victim)
}

func TestAutomationsSave_BuiltinStaleHashWithoutCopyAndOverANonRegularCopy(t *testing.T) {
	c := newBuiltinCLI(t, true)
	a := c.row(t)
	e, _ := builtin.Lookup(morningBriefID)
	data, err := builtin.RenderOwnerCopy(e, map[string]string{"brief": "Edited brief for %s on %s."})
	require.NoError(t, err)
	file := filepath.Join(t.TempDir(), "draft.md")
	require.NoError(t, os.WriteFile(file, data, 0o600))
	path := builtin.OwnerCopyPath(c.ws, morningBriefID)

	_, err = runAutomations(t, "save", "--file", file, "--path", "builtin:morning-brief", "--expect-content-hash", "stale")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "changed on disk", "the same wording as a stale copy hash")
	assert.NoFileExists(t, path)

	// A symlink at the copy path is never read: the row holds the shipped
	// text, so the row's content_hash passes and the save replaces the link.
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	target := filepath.Join(t.TempDir(), "elsewhere.md")
	require.NoError(t, os.WriteFile(target, []byte("other"), 0o600))
	require.NoError(t, os.Symlink(target, path))
	runAutomationsJSON(t, "save", "--file", file, "--path", "builtin:morning-brief", "--expect-content-hash", a.ContentHash)
	fi, err := os.Lstat(path)
	require.NoError(t, err)
	assert.True(t, fi.Mode().IsRegular(), "the link was replaced by the copy")
	got, err := os.ReadFile(target)
	require.NoError(t, err)
	assert.Equal(t, "other", string(got), "nothing was written through the link")
}

func TestAutomationsSave_BuiltinRefusedUnderAgentBeforeReading(t *testing.T) {
	newBuiltinCLI(t, true)
	t.Setenv("CLAUDECODE", "1")
	_, err := runAutomations(t, "save", "--file", filepath.Join(t.TempDir(), "missing.md"), "--path", "builtin:morning-brief")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "under an AI agent", "refused before the missing file is read")
}

// TestBuiltin_RunawayStopStaysUntilTheOwnerTurnsItOn (AUTO-08): a Morning
// brief the daemon stopped after a run that would not end is refused by
// Run Now and the generate commands, stays stopped through a sync, and is
// turned on again only by the owner's `features enable` (the card's Turn
// On) — never under an AI agent's markers.
func TestBuiltin_RunawayStopStaysUntilTheOwnerTurnsItOn(t *testing.T) {
	c := newBuiltinCLI(t, true, builtinBriefReply)
	a := c.row(t)
	require.NoError(t, c.d.DisableRunawayAutomation(a.ID, "runaway script — check and re-enable", time.Now()))

	_, err := runAutomations(t, "run", idArg(a.ID))
	require.Error(t, err)
	assert.Equal(t, "Morning brief was stopped after a run that would not end — turn it on again in Automations → Built in", err.Error())
	code, stderr := executeCLI(t, "briefing", "generate")
	assert.NotEqual(t, 0, code)
	assert.Equal(t, "Morning brief was stopped after a run that would not end — turn it on again in Automations → Built in\n", stderr)
	assert.Zero(t, c.gen.CallCount())
	assert.False(t, c.row(t).Enabled, "a sync never turns a stopped built-in on")

	enable := func() string {
		buf := new(bytes.Buffer)
		featuresEnableCmd.SetOut(buf)
		featuresEnableCmd.SetErr(buf)
		t.Cleanup(func() { featuresEnableCmd.SetOut(nil); featuresEnableCmd.SetErr(nil) })
		require.NoError(t, featuresEnableCmd.RunE(featuresEnableCmd, []string{"briefing"}))
		return buf.String()
	}
	t.Setenv(agentEnvMarkers[0], "1")
	assert.Contains(t, enable(), "Morning brief stays stopped")
	assert.NotEmpty(t, c.row(t).DisabledReason, "an agent cannot turn it on again")
	require.NoError(t, os.Unsetenv(agentEnvMarkers[0]))

	assert.Contains(t, enable(), "Turned Morning brief on again.")
	row := c.row(t)
	assert.True(t, row.Enabled)
	assert.Empty(t, row.DisabledReason)
	code, stderr = executeCLI(t, "briefing", "generate")
	require.Equal(t, 0, code, stderr)
	assert.Equal(t, 1, c.gen.CallCount())
}

// Before the Morning brief moved to Automations (its builtin_migrations row
// is not done), `automations run` queues nothing: nothing would take it.
func TestAutomationsRun_BuiltinRefusedBeforeItsMove(t *testing.T) {
	c := newUnmovedBuiltinCLI(t, true)
	a := c.row(t)
	require.NoError(t, c.d.RecordBuiltinMigration(morningBriefID, db.BuiltinMigrationFailed, "disk full", time.Now()))
	_, err := runAutomations(t, "run", idArg(a.ID))
	require.Error(t, err)
	assert.Equal(t, "Morning brief hasn't moved to Automations yet — use Retry in the Inbox", err.Error())
	assert.Empty(t, (&autoCLI{d: c.d}).runs(t, a.ID))
}

// With no builtin_migrations row (the daemon never started on this
// version) the refusal points at the next daemon start, not at a Retry card.
func TestAutomationsRun_BuiltinRefusedBeforeTheFirstDaemonStart(t *testing.T) {
	c := newUnmovedBuiltinCLI(t, true)
	a := c.row(t)
	_, err := runAutomations(t, "run", idArg(a.ID))
	require.Error(t, err)
	assert.Equal(t, "Morning brief moves to Automations at the next daemon start — try again after it", err.Error())
	assert.Empty(t, (&autoCLI{d: c.d}).runs(t, a.ID))
}

// TestBriefingGenerate_LegacyPathBeforeTheMove: with the move failed, the
// generate commands run the pipelines as before the built-in — the owner's
// customised prompt-store row is the prompt, and no automation run is
// written.
func TestBriefingGenerate_LegacyPathBeforeTheMove(t *testing.T) {
	c := newUnmovedBuiltinCLI(t, true, builtinBriefReply, builtinPlanReply)
	require.NoError(t, c.d.RecordBuiltinMigration(morningBriefID, db.BuiltinMigrationFailed, "disk full", time.Now()))
	for id, marker := range map[string]string{prompts.BriefingDaily: "CUSTOM BRIEF MARKER", prompts.DayPlanGenerate: "CUSTOM PLAN MARKER"} {
		c.customisePrompt(t, id, marker+"\n"+prompts.Defaults[id])
	}
	a := c.row(t)

	code, stderr := executeCLI(t, "briefing", "generate")
	require.Equal(t, 0, code, stderr)
	code, stderr = executeCLI(t, "day-plan", "generate", "--date", "2026-04-23")
	require.Equal(t, 0, code, stderr)
	require.Len(t, c.gen.Calls, 2)
	assert.Contains(t, c.gen.Calls[0].SystemPrompt, "CUSTOM BRIEF MARKER", "the briefing uses the customised store row")
	assert.Contains(t, c.gen.Calls[1].SystemPrompt, "CUSTOM PLAN MARKER", "the day plan uses the customised store row")
	assert.Empty(t, (&autoCLI{d: c.d}).runs(t, a.ID), "no automation run before the move")
	b, err := c.d.GetBriefing("U001", time.Now().Format(time.DateOnly))
	require.NoError(t, err)
	assert.NotNil(t, b)
}

// c3CLI is a temp workspace for the C3 CLI paths (tracks, ideas, reactions):
// digests, tracks and ideas on, an owner (U001), a requester (U002), channel
// C1, the personal recipe folder, and a FakeGenerator behind the built-in
// runs' generator seam.
type c3CLI struct {
	d        *db.DB
	cfg      *config.Config
	gen      *automationstest.FakeGenerator
	ws       string
	personal string
}

func newC3CLI(t *testing.T, replies ...string) *c3CLI {
	t.Helper()
	d := writeActionsConfig(t)
	require.NoError(t, os.WriteFile(flagConfig, []byte("active_workspace: test\ndigest:\n  enabled: true\n  language: English\n"+
		"tracks:\n  enabled: true\nideas:\n  enabled: true\nstreams:\n  enabled: false\nai:\n  workers: 1\n"+
		"db:\n  schema_format: "+strconv.Itoa(db.CurrentSchemaFormat)+"\n"), 0o600))
	cfg, err := loadAutomationsConfig()
	require.NoError(t, err)
	personal := automations.PersonalDir(cfg.WorkspaceDir())
	require.NoError(t, os.MkdirAll(personal, 0o755))
	require.NoError(t, d.UpsertWorkspace(db.Workspace{ID: "T001", Name: "acme", Domain: "acme"}))
	_, err = d.CreateSlackAccount(db.SlackAccount{CurrentUserID: "U001"})
	require.NoError(t, err)
	require.NoError(t, d.UpsertUser(db.User{ID: "U001", Name: "alice", DisplayName: "Alice"}))
	require.NoError(t, d.UpsertUser(db.User{ID: "U002", Name: "bob", DisplayName: "Bob"}))
	require.NoError(t, d.UpsertChannel(db.Channel{ID: "C1", Name: "backend", Type: "public"}))
	gen := &automationstest.FakeGenerator{Replies: replies, Usage: []digest.Usage{{Tokens: llmusage.Tokens{Input: 10, Output: 5}}}}
	useBuiltinGenerator(t, gen)
	return &c3CLI{d: d, cfg: cfg, gen: gen, ws: cfg.WorkspaceDir(), personal: personal}
}

// moved records the one-time moves of ids as done (the daemon's step).
func (c *c3CLI) moved(t *testing.T, ids ...string) {
	t.Helper()
	for _, id := range ids {
		require.NoError(t, c.d.RecordBuiltinMigration(id, db.BuiltinMigrationDone, "", time.Now()))
	}
}

// builtinRow syncs built-in id and returns its row.
func (c *c3CLI) builtinRow(t *testing.T, id string) *db.Automation {
	t.Helper()
	a, err := builtin.SyncOne(context.Background(), c.d, c.ws, c.cfg, id, time.Now())
	require.NoError(t, err)
	return a
}

// writeBuiltinCopy writes built-in id's owner copy with prompt name set to
// marker + the shipped prompt, confirming it when asked; the synced row.
func (c *c3CLI) writeBuiltinCopy(t *testing.T, id, name, marker string, confirm bool) *db.Automation {
	t.Helper()
	e, ok := builtin.Lookup(id)
	require.True(t, ok)
	shipped, err := e.DefaultPrompt(name, "")
	require.NoError(t, err)
	data, err := builtin.RenderOwnerCopy(e, map[string]string{name: marker + "\n" + shipped})
	require.NoError(t, err)
	path := builtin.OwnerCopyPath(c.ws, id)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, data, 0o600))
	a := c.builtinRow(t, id)
	require.True(t, a.Overridden)
	if confirm {
		require.NoError(t, c.d.ConfirmAutomation(a.ID, db.AutomationSeen{ApprovalHash: a.ApprovalHash, ContentHash: a.ContentHash}, db.NoPushBase, time.Now()))
		a = c.builtinRow(t, id)
	}
	return a
}

// runs is automation id's runs.
func (c *c3CLI) runs(t *testing.T, id int64) []db.AutomationRun {
	t.Helper()
	runs, err := c.d.ListAutomationRuns(id, 0)
	require.NoError(t, err)
	return runs
}

// prompts is every model call's system and user text, one string each.
func (c *c3CLI) prompts() []string {
	var out []string
	for _, call := range c.gen.Calls {
		out = append(out, call.SystemPrompt+"\n"+call.UserMessage)
	}
	return out
}

// claim holds a running sync run of automation a, as a slot mid-run does.
func (c *c3CLI) claim(t *testing.T, a *db.Automation) int64 {
	t.Helper()
	runID, _, err := c.d.EnqueueAutomationRun(db.EnqueueRequest{AutomationID: a.ID, Trigger: db.TriggerSync, Now: time.Now()})
	require.NoError(t, err)
	ok, err := c.d.ClaimAutomationRun(runID, a.ApprovalHash, a.RecipeText, a.BudgetTokens, a.BudgetMinutes, time.Now())
	require.NoError(t, err)
	require.True(t, ok)
	return runID
}

// runCLI runs the root command as main does and returns its exit code,
// stdout and stderr; the C3 commands' flags are reset afterwards.
func runCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	cmds := append([]*cobra.Command{tracksCmd, ideasCmd, ideasMineCmd, reactionCommandsCmd, reactionCommandsPollCmd}, tracksCmd.Commands()...)
	for _, c := range cmds { // another test may have set a command's own writer
		c.SetOut(nil)
		c.SetErr(nil)
	}
	r, w, err := os.Pipe()
	require.NoError(t, err)
	orig := os.Stderr
	os.Stderr = w
	restored := false
	restore := func() {
		if !restored {
			os.Stderr = orig
			restored = true
		}
	}
	t.Cleanup(restore) // a panic in the command still gives the test its stderr back
	drained := make(chan []byte, 1)
	go func() { // drained as written: a command that writes much never blocks on the pipe
		b, _ := io.ReadAll(r)
		drained <- b
	}()
	var out bytes.Buffer
	rootCmd.SetOut(&out)
	cfgPath := flagConfig
	rootCmd.SetArgs(append(args, "--config", cfgPath))
	code := Execute()
	flagConfig = cfgPath
	rootCmd.PersistentFlags().Lookup("config").Changed = false
	restore()
	require.NoError(t, w.Close())
	stderr := <-drained
	rootCmd.SetArgs(nil)
	rootCmd.SetOut(nil)
	for _, c := range cmds {
		c.LocalFlags().VisitAll(func(f *pflag.Flag) {
			_ = f.Value.Set(f.DefValue)
			f.Changed = false
		})
	}
	tracksCreateFlagTarget = 0
	return code, out.String(), string(stderr)
}

// TestAuto09_SlotlessBuiltinRunNowWakesThePoll: `automations run` of a
// built-in with no slot (Needs approval) only queues a manual run and wakes
// the executor's poll — no sync is asked for and no at_next_sync promised.
func TestAuto09_SlotlessBuiltinRunNowWakesThePoll(t *testing.T) {
	c := newBuiltinCLI(t, true)
	require.NoError(t, c.d.RecordBuiltinMigration(builtin.NeedsApprovalID, db.BuiltinMigrationDone, "", time.Now()))
	a, err := builtin.SyncOne(context.Background(), c.d, c.ws, c.cfg, builtin.NeedsApprovalID, time.Now())
	require.NoError(t, err)
	require.True(t, a.Runnable())
	signals := 0
	orig := builtinRunSignal
	builtinRunSignal = func(*config.Config) (int, error) { signals++; return 4242, nil }
	t.Cleanup(func() { builtinRunSignal = orig })

	m := runAutomationsJSON(t, "run", idArg(a.ID))
	_, hasNextSync := m["at_next_sync"]
	assert.False(t, hasNextSync, "a slotless built-in's run is not at the next sync")
	assert.Equal(t, false, m["daemon_running"], "no daemon in the test: the run waits for it")
	assert.Zero(t, signals, "no sync is asked for")
	runs := (&autoCLI{d: c.d}).runs(t, a.ID)
	require.Len(t, runs, 1)
	assert.Equal(t, db.RunQueued, runs[0].Status)
	assert.Equal(t, db.TriggerManual, runs[0].Trigger)

	out, err := runAutomations(t, "run", idArg(a.ID))
	require.NoError(t, err)
	assert.Contains(t, out, "was already queued.")
	assert.NotContains(t, out, "next sync")
}

// TestAOHSlotExecutorShipsBeforeAnEffect: the slot executor (built-ins,
// watch recipes) gets the daemon's ship barrier like the daemon executor
// (Task 20): on a linked host with no runner to ship, an effect is refused
// before it is made; with no hub dir there is no barrier.
func TestAOHSlotExecutorShipsBeforeAnEffect(t *testing.T) {
	cfg := &config.Config{ActiveWorkspace: "acme"}
	logger := log.New(io.Discard, "", 0)
	never := slotExecutorOptions(daemon.New(cfg), logger)
	assert.Nil(t, never.ShipThrough, "never linked: no barrier")
	assert.Nil(t, never.EffectLease, "never linked: no effect lease")

	d := daemon.New(cfg)
	d.UseWorkspaceLink(aohHubDir(t, ""))
	opts := slotExecutorOptions(d, logger)
	require.NotNil(t, opts.ShipThrough)
	require.NotNil(t, opts.EffectLease, "linked: an effect checks the lease")
	err := opts.ShipThrough(context.Background(), []db.JournalRow{{Table: "agent_actions", ID: 1}}, 0)
	require.Error(t, err, "linked with no runner: the effect is refused")
}
