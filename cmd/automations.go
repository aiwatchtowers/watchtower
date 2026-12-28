package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/automations"
	"watchtower/internal/automations/builtin"
	"watchtower/internal/automations/watch"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/tools"
)

// automationsFlags holds every flag of the automations subcommands. Tests
// reset it between runs (cobra keeps a flag's last value across Execute
// calls); a zero value means "not given" — except ExpectContentHash, where
// "" is a value and the flag's Changed state tells (tests reset it too).
type automationsFlags struct {
	JSON              bool
	Workbench         int64
	File              string
	Path              string
	Hash              string
	ConfirmHash       string
	ExpectContentHash string
	Against           int64
	RerunOf           int64
	Since             string // run --since (a watch recipe's Scan from)
	Input             string // run, dry-run, preview --input (inputFlag: given or not)
	Limit             int
	Kind              string
	Step              int64    // session-launched/-ended
	Session           int64    // session-launched
	Status            string   // session-ended
	Error             string   // session-ended
	Params            []string // install-template --param
	Render            bool     // install-template --render
	Output            int64    // reply --output
	Action            int      // reply --action
	ContentHash       string   // reply, confirm and delete --content-hash (reply: "" = not checked)
	Slug              string   // validate --slug, with "-" (stdin); preview --slug
	Stdin             bool     // preview --stdin
	Builtin           string   // preview --builtin
	RetryNow          bool     // push --retry-now
	Notified          string   // push --notified
	Generation        int64    // push and push-resolve --generation
	Compare           string   // git-status --compare
	Keep              string   // push-resolve --keep
	MainBlob          string   // push-resolve --main-blob
	Restore           bool     // push-resolve --restore
}

var autoFlags automationsFlags

// inputFlagName is the start form's values flag of run, dry-run and preview.
const inputFlagName = "input"

// defaultAutomationsListLimit is how many runs `runs` and outputs `outputs`
// show without --limit.
const defaultAutomationsListLimit = 20

var automationsCmd = &cobra.Command{
	Use:   "automations",
	Short: "Manage automations: recipes the daemon runs on a schedule or on demand",
}

func newAutomationsSubcommand(use, short string, args cobra.PositionalArgs, run func(*cobra.Command, []string) error) *cobra.Command {
	return &cobra.Command{Use: use, Short: short, Args: args, RunE: run}
}

func init() {
	rootCmd.AddCommand(automationsCmd)
	list := newAutomationsSubcommand("list", "List indexed automations", cobra.NoArgs, runAutomationsList)
	show := newAutomationsSubcommand("show <id|slug>", "Show one automation", cobra.ExactArgs(1), runAutomationsShow)
	validate := newAutomationsSubcommand("validate <file>", "Parse a recipe file without writing anything",
		cobra.ExactArgs(1), runAutomationsValidate)
	rescan := newAutomationsSubcommand("rescan", "Index the personal recipe folder (and one workbench's)",
		cobra.NoArgs, runAutomationsRescan)
	run := newAutomationsSubcommand("run <id>", "Queue a run for the daemon", cobra.ExactArgs(1), runAutomationsRun)
	dryRun := newAutomationsSubcommand("dry-run [<id>]", "Run a recipe here without committing anything",
		cobra.MaximumNArgs(1), runAutomationsDryRun)
	cancel := newAutomationsSubcommand("cancel <run-id>", "Cancel a queued or active run", cobra.ExactArgs(1),
		runAutomationsCancel)
	runs := newAutomationsSubcommand("runs <id>", "List an automation's runs", cobra.ExactArgs(1), runAutomationsRuns)
	steps := newAutomationsSubcommand("steps <run-id>", "List a run's steps", cobra.ExactArgs(1), runAutomationsSteps)
	enable := newAutomationsSubcommand("enable <id>", "Enable an automation (owner only)", cobra.ExactArgs(1), runAutomationsEnable)
	disable := newAutomationsSubcommand("disable <id>", "Disable an automation", cobra.ExactArgs(1),
		runAutomationsDisable)
	confirm := newAutomationsSubcommand("confirm <id>", "Confirm a recipe's permissions and script (owner only)",
		cobra.ExactArgs(1), runAutomationsConfirm)
	save := newAutomationsSubcommand("save", "Write a recipe file atomically and index it", cobra.NoArgs,
		runAutomationsSave)
	del := newAutomationsSubcommand("delete <id>", "Delete an automation, its recipe file and its history (owner only)",
		cobra.ExactArgs(1), runAutomationsDelete)
	outputs := newAutomationsSubcommand("outputs", "List automation outputs", cobra.NoArgs, runAutomationsOutputs)
	wake := newAutomationsSubcommand("wake", "Wake the daemon's automation scheduler and executor", cobra.NoArgs,
		runAutomationsWake)
	auto := newAutomationsSubcommand("auto <id|slug> <tool> on|off",
		"Turn a tool's auto grant on (owner only, at the current approval hash) or off", cobra.ExactArgs(3),
		runAutomationsAuto)
	reset := newAutomationsSubcommand("reset <id>", "Put a built-in back on its shipped text (owner only)",
		cobra.ExactArgs(1), runAutomationsReset)
	reply := newAutomationsSubcommand("reply", "Press a Reply button on an Inbox card: queue its run (owner only)",
		cobra.NoArgs, runAutomationsReply)

	preview := newAutomationsSubcommand("preview",
		"Dry-run the recipe text on stdin in memory and print what it would do (owner only; writes nothing)",
		cobra.NoArgs, runAutomationsPreview)

	upgrade := newAutomationsSubcommand("upgrade-builtins",
		"Run the failed one-time moves of built-ins from their old settings again", cobra.NoArgs,
		runAutomationsUpgradeBuiltins)

	for _, c := range []*cobra.Command{list, show, validate, rescan, run, dryRun, runs, steps, save, outputs, auto, reply, reset, upgrade, preview} {
		c.Flags().BoolVar(&autoFlags.JSON, "json", false, "output as JSON")
	}
	for _, c := range []*cobra.Command{list, show, validate, rescan, auto, preview} {
		c.Flags().Int64Var(&autoFlags.Workbench, "workbench", 0, "workbench id (its .watchtower/automations folder)")
	}
	dryRun.Flags().StringVar(&autoFlags.File, "file", "", "a recipe file in a recipe folder (rescanned first)")
	save.Flags().StringVar(&autoFlags.File, "file", "", "the recipe text to write (- = stdin, with --path)")
	save.Flags().StringVar(&autoFlags.Path, "path", "", "where to write it (default: the personal folder, the file's name)")
	save.Flags().StringVar(&autoFlags.ConfirmHash, "confirm-hash", "", "confirm the saved recipe at this approval hash (owner only)")
	save.Flags().StringVar(&autoFlags.ExpectContentHash, expectContentHashFlag, "",
		`refuse unless the target file's content hash is this ("" = the file must not exist)`)
	validate.Flags().StringVar(&autoFlags.Slug, "slug", "", `the recipe's slug when the file is "-" (stdin)`)
	validate.Flags().Int64Var(&autoFlags.Against, "against", 0,
		"compare with this automation: its scope, widening from its current permissions")
	preview.Flags().BoolVar(&autoFlags.Stdin, "stdin", false, "read the recipe text from stdin (required)")
	preview.Flags().StringVar(&autoFlags.Slug, "slug", "", "the saved automation the text edits (omit for a new recipe)")
	preview.Flags().StringVar(&autoFlags.Builtin, "builtin", "", "the built-in the text edits")
	confirm.Flags().StringVar(&autoFlags.Hash, "hash", "", "the approval hash being confirmed (required)")
	confirm.Flags().StringVar(&autoFlags.ContentHash, contentHashFlag, "",
		"the content hash of the recipe text you reviewed; another text is refused (default: the text as it is now)")
	del.Flags().StringVar(&autoFlags.ContentHash, contentHashFlag, "",
		"the content hash of the workbench recipe you were shown; another text is not deleted (default: the text as it is now)")
	auto.Flags().StringVar(&autoFlags.Hash, "hash", "", "the approval hash the grant binds to (required for on)")
	run.Flags().Int64Var(&autoFlags.RerunOf, "rerun-of", 0, "the run this one reruns")
	run.Flags().StringVar(&autoFlags.Since, "since", "", "a watch recipe's run: scan history from this RFC 3339 instant")
	for _, c := range []*cobra.Command{run, dryRun, preview} {
		c.Flags().StringVar(&autoFlags.Input, inputFlagName, "",
			`the start form's values as a JSON object, e.g. '{"project":"OPS"}' (omitted fields take their defaults)`)
	}
	runs.Flags().IntVar(&autoFlags.Limit, "limit", 0, "how many runs (default 20)")
	outputs.Flags().IntVar(&autoFlags.Limit, "limit", 0, "how many outputs (default 20)")
	outputs.Flags().StringVar(&autoFlags.Kind, "kind", "", "only outputs of this kind (inbox, briefing, report)")
	reply.Flags().Int64Var(&autoFlags.Output, "output", 0, "the Inbox card's output id (required)")
	reply.Flags().IntVar(&autoFlags.Action, "action", 0,
		"the 0-based index of the Reply button in the card's flattened action list: the card's own actions, then each block action in document order (required)")
	reply.Flags().StringVar(&autoFlags.ContentHash, "content-hash", "",
		"the content hash of the card as drawn: the press is refused when the card changed since")
	push := newAutomationsPushCmd()
	automationsCmd.AddCommand(list, show, validate, rescan, run, dryRun, cancel, runs, steps, enable, disable,
		confirm, save, del, outputs, wake, auto, reply, reset, upgrade, preview, push,
		newAutomationsGitStatusCmd(), newAutomationsPushResolveCmd())
}

// openAutomationsCmd loads the config and opens the database with the
// owner-write busy timeout (a confirm or save must wait out the daemon's
// write lock, not fail).
func openAutomationsCmd() (*config.Config, *db.DB, error) {
	cfg, err := loadAutomationsConfig()
	if err != nil {
		return nil, nil, err
	}
	database, err := db.Open(cfg.DBPath())
	if err != nil {
		return nil, nil, fmt.Errorf("opening database: %w", err)
	}
	if err := database.SetBusyTimeout(ownerWriteBusyTimeout); err != nil {
		database.Close()
		return nil, nil, err
	}
	return cfg, database, nil
}

// loadAutomationsConfig loads the config with the --workspace and provider
// overrides applied and the workspace validated.
func loadAutomationsConfig() (*config.Config, error) {
	cfg, err := config.Load(flagConfig)
	if err != nil {
		return nil, fmt.Errorf("loading config: %w", err)
	}
	if flagWorkspace != "" {
		cfg.ActiveWorkspace = flagWorkspace
	}
	if err := applyProviderOverride(cfg); err != nil {
		return nil, err
	}
	if err := cfg.ValidateWorkspace(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// parseAutomationID parses a positive automation or run id.
func parseAutomationID(what, arg string) (int64, error) {
	id, err := strconv.ParseInt(arg, 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("invalid %s %q: want a positive number", what, arg)
	}
	return id, nil
}

// automationScopeOf is the recipe scope of an index row (a built-in's
// carries its built-in id).
func automationScopeOf(a *db.Automation) automations.Scope { return automations.ScopeOf(*a) }

// workbenchScope is the scope of --workbench N (personal when 0) and, for a
// workbench, its recipe folder; an unknown workbench is an error.
func workbenchScope(database *db.DB, workbenchID int64) (automations.Scope, string, error) {
	if workbenchID == 0 {
		return automations.Scope{Kind: automations.ScopePersonal}, "", nil
	}
	if workbenchID < 0 {
		return automations.Scope{}, "", fmt.Errorf("invalid --workbench %d: want a positive id", workbenchID)
	}
	w, err := database.GetWorkbench(workbenchID)
	if err != nil {
		return automations.Scope{}, "", err
	}
	return automations.Scope{Kind: automations.ScopeWorkbench, WorkbenchID: w.ID}, automations.WorkbenchDir(w.FolderPath), nil
}

// resolveAutomation finds an automation by slug in the scope of --workbench
// (personal by default), then — personal only — a built-in by its id, and,
// when no slug matches and arg is a number, by id. Slug first: an all-digit slug ("2026") is a valid recipe name, and the
// owner who typed it meant that recipe.
func resolveAutomation(database *db.DB, arg string, workbenchID int64) (*db.Automation, error) {
	scope, _, err := workbenchScope(database, workbenchID)
	if err != nil {
		return nil, err
	}
	a, err := database.GetAutomationBySlug(string(scope.Kind), scope.WorkbenchID, arg)
	if err == nil || !errors.Is(err, db.ErrAutomationNotFound) {
		return a, err
	}
	if _, ok := builtinLookup(arg); ok && workbenchID == 0 {
		return database.GetBuiltinAutomation(arg)
	}
	id, perr := strconv.ParseInt(arg, 10, 64)
	if perr != nil || id <= 0 {
		return nil, err
	}
	return database.GetAutomation(id)
}

// automationConfirmed reports whether the owner confirmed a's current
// approval hash (a parse-error row never is).
func automationConfirmed(a *db.Automation) bool {
	return a.ParseError == "" && a.ConfirmedHash != "" && a.ConfirmedHash == a.ApprovalHash
}

// automationNeedsConfirmation is the "Needs your confirmation" state of
// spec §2.5: a parsed recipe whose approval hash the owner has not confirmed.
func automationNeedsConfirmation(a *db.Automation) bool {
	return a.ParseError == "" && a.ConfirmedHash != a.ApprovalHash
}

// decodeAutomationList decodes a permissions_json/outputs_json column; the
// result is never nil (CLI JSON arrays are [] — the Desktop contract).
func decodeAutomationList(column, raw string) ([]string, error) {
	out := []string{}
	if raw == "" {
		return out, nil
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, fmt.Errorf("decoding %s: %w", column, err)
	}
	if out == nil {
		out = []string{}
	}
	return out, nil
}

// automationJSON is `show --json` — the pinned key set of plan Task 12
// (later phases add keys, never rename or drop one).
//
// Widening (v1 limit): the index keeps only confirmed_hash, not the
// permission list that was confirmed, so widening is [] for a confirmed
// recipe and every current normalised permission otherwise — for an edited
// recipe that lists all its permissions, not only the ones the edit added.
type automationJSON struct {
	ID                int64    `json:"id"`
	Slug              string   `json:"slug"`
	Scope             string   `json:"scope"`
	ProjectID         int64    `json:"project_id"`
	Path              string   `json:"path"`
	Name              string   `json:"name"`
	Description       string   `json:"description"`
	Script            string   `json:"script"`
	RecipeText        string   `json:"recipe_text"`
	TriggerKind       string   `json:"trigger_kind"`
	TriggerSpec       string   `json:"trigger_spec"`
	Permissions       []string `json:"permissions"`
	Outputs           []string `json:"outputs"`
	BudgetTokens      int      `json:"budget_tokens"`
	BudgetMinutes     int      `json:"budget_minutes"`
	Concurrency       int      `json:"concurrency"`
	MissedPolicy      string   `json:"missed_policy"`
	PauseTimeoutHours int      `json:"pause_timeout_hours"`
	Enabled           bool     `json:"enabled"`
	// DisabledReason / DisabledAt: the daemon turned it off by itself (#584).
	DisabledReason    string     `json:"disabled_reason"`
	DisabledAt        *time.Time `json:"disabled_at"`
	Runnable          bool       `json:"runnable"`
	NeedsConfirmation bool       `json:"needs_confirmation"`
	ParseError        string     `json:"parse_error"`
	ContentHash       string     `json:"content_hash"`
	ApprovalHash      string     `json:"approval_hash"`
	ConfirmedHash     string     `json:"confirmed_hash"`
	Widening          []string   `json:"widening"`
	// Grants are the auto grants, inactive ones included (P2, spec §6.4).
	Grants []automationGrantJSON `json:"grants"`
	// AutoTools are the write tools the manifest admits, for the edit form's
	// Auto toggles (P3); never null, empty for a recipe that does not parse.
	AutoTools []automationAutoToolJSON `json:"auto_tools"`
	// LLMAutoWrites are the External tools with an auto grant, active or
	// paused, when the recipe feeds its sources to llm() — the confirmation
	// sheet's warning (#559); never null.
	LLMAutoWrites []string `json:"llm_auto_writes"`
	// FeedsSourcesToLLM is Manifest.FeedsSourcesToLLM (#559): the edit form
	// warns next to the Auto toggles of External tools; false when the
	// recipe does not parse.
	FeedsSourcesToLLM bool `json:"feeds_sources_to_llm"`
	// The confirmation sheet's Changed block (P3, spec §12.2, D26): see
	// automationChanges and automationAuthor.
	Changes      []automationChangeJSON `json:"changes"`
	ChangesKnown bool                   `json:"changes_known"`
	ChangedBy    string                 `json:"changed_by"`
	ChangedAt    *string                `json:"changed_at"`
	// Builtin is a built-in's card (builtin.CardInfo, keys pinned by
	// internal/automations/builtin/testdata/show_morning_brief.json); null
	// for an owner automation.
	Builtin *builtin.CardInfo `json:"builtin"`
	// Watch is a watch recipe's block (watchJSON); null otherwise.
	Watch *watchJSON `json:"watch"`
	// PolicyBlocked is automationPolicyBlocked: "", "shell" or "mcp" (#608).
	PolicyBlocked string `json:"policy_blocked"`
	// Inputs is the recipe's start form, automations.inputs_json as the
	// indexer wrote it (automations.InputsJSON): [] without one.
	Inputs json.RawMessage `json:"inputs"`
}

// watchJSON is `show --json`'s block of a watch recipe: its bound track (0
// before its first scan), its instruction, and whether the recipe still has
// the template's one instruction line (the card's inline Save edits only
// that; otherwise the instruction is the track's mirror and changes only in
// the chat).
type watchJSON struct {
	TrackID        int    `json:"track_id"`
	Instruction    string `json:"instruction"`
	TemplateShaped bool   `json:"template_shaped"`
}

// isWatchRecipe reports whether a is a watch recipe: a Personal recipe at
// the custom_tracks sync slot.
func isWatchRecipe(a *db.Automation) bool { return !a.IsBuiltin() && a.RunsAtSlot() }

// newWatchJSON is a watch recipe's show block, and the sources because of which
// its track's instruction is hidden from the agent that runs the command.
func newWatchJSON(cfg *config.Config, database *db.DB, a *db.Automation) (*watchJSON, []string, error) {
	t, err := database.GetWatchTrack(a.ID)
	if err != nil {
		return nil, nil, err
	}
	var hidden []string
	j := &watchJSON{}
	j.Instruction, j.TemplateShaped = watch.Instruction([]byte(a.RecipeText))
	if t != nil {
		j.TrackID = t.ID
		if !j.TemplateShaped {
			hidden = tools.HideWatchInstruction(t, recipeSourcesFor(cfg, database), rawHiddenFromAgent(cfg))
			j.Instruction = t.Instruction
		}
	}
	return j, hidden, nil
}

// automationChangeJSON is one hashed field that differs from the confirmed
// recipe: old and new in automations.ApprovalFields' text form (the trigger
// spec JSON without a button's label), both "" for the script.
type automationChangeJSON struct {
	Field string `json:"field"`
	Old   string `json:"old"`
	New   string `json:"new"`
}

// automationAutoToolJSON is one entry of show's auto_tools: a write tool the
// manifest admits; always_asks marks one auto can never be turned on for (D14);
// external marks a write outside Watchtower (the #559 warning).
type automationAutoToolJSON struct {
	Tool       string `json:"tool"`
	AlwaysAsks bool   `json:"always_asks"`
	External   bool   `json:"external"`
}

// automationAutoTools lists the write tools of reg the manifest of a admits
// (Manifest.AdmitsWriteTool), sorted by name; [] when a does not parse.
func automationAutoTools(reg *tools.Registry, a *db.Automation) []automationAutoToolJSON {
	out := []automationAutoToolJSON{}
	m, err := automationManifest(a)
	if err != nil {
		return out
	}
	for _, t := range reg.All() {
		if m.AdmitsWriteTool(t) {
			out = append(out, automationAutoToolJSON{Tool: t.Name, AlwaysAsks: t.AlwaysAsk, External: t.External})
		}
	}
	slices.SortFunc(out, func(x, y automationAutoToolJSON) int { return strings.Compare(x.Tool, y.Tool) })
	return out
}

// automationLLMAutoWrites lists, sorted, the External tools of reg holding an
// auto grant of a (active or paused: a paused one comes back with the exact
// granted text or one click) that a's manifest still admits as a write, when
// that manifest feeds the owner's sources to llm()
// (Manifest.FeedsSourcesToLLM): model text written over other people's mail,
// messages or tickets may then reach that tool without a card. [] when a
// does not parse or nothing matches.
func automationLLMAutoWrites(reg *tools.Registry, a *db.Automation, grants []db.AutomationToolGrant) []string {
	out := []string{}
	m, err := automationManifest(a)
	if err != nil || !m.FeedsSourcesToLLM() {
		return out
	}
	for _, g := range grants {
		if t, ok := reg.Get(g.Tool); ok && t.External && m.AdmitsWrite(t) && !slices.Contains(out, g.Tool) {
			out = append(out, g.Tool)
		}
	}
	slices.Sort(out)
	return out
}

// llmAutoWarning is the #559 warning for External tools with auto on in a
// recipe that feeds its sources to llm(); the Desktop's
// AutomationLLMWarning.line says the same.
func llmAutoWarning(tools []string) string {
	return "This recipe passes data from its sources to llm(). With auto on for " + strings.Join(tools, ", ") +
		", text the model writes from other people's messages can be sent without asking you."
}

// changedByAssistant is changed_by when an applied save_automation wrote the
// recipe's current approval hash.
const changedByAssistant = "assistant"

// newAutomationJSON builds show's payload; widening is Covers(nil, current)
// for an unconfirmed recipe (see automationJSON's v1 limit).
func newAutomationJSON(database *db.DB, a *db.Automation, grants []db.AutomationToolGrant) (automationJSON, error) {
	perms, err := decodeAutomationList("permissions_json", a.PermissionsJSON)
	if err != nil {
		return automationJSON{}, fmt.Errorf("automation %d: %w", a.ID, err)
	}
	outs, err := decodeAutomationList("outputs_json", a.OutputsJSON)
	if err != nil {
		return automationJSON{}, fmt.Errorf("automation %d: %w", a.ID, err)
	}
	j := automationJSON{
		ID: a.ID, Slug: a.Slug, Scope: a.Scope, ProjectID: a.ProjectID, Path: a.Path, Name: a.Name,
		RecipeText: a.RecipeText, TriggerKind: a.TriggerKind, TriggerSpec: a.TriggerSpec,
		Permissions: perms, Outputs: outs, BudgetTokens: a.BudgetTokens, BudgetMinutes: a.BudgetMinutes,
		Concurrency: a.Concurrency, MissedPolicy: a.MissedPolicy, PauseTimeoutHours: a.PauseTimeoutHours,
		Enabled: a.Enabled, DisabledReason: a.DisabledReason, DisabledAt: a.DisabledAt,
		Runnable: a.Runnable(), NeedsConfirmation: automationNeedsConfirmation(a),
		ParseError: a.ParseError, ContentHash: a.ContentHash, ApprovalHash: a.ApprovalHash,
		ConfirmedHash: a.ConfirmedHash, Widening: []string{}, Grants: newAutomationGrantsJSON(grants),
		AutoTools: []automationAutoToolJSON{}, Changes: []automationChangeJSON{}, LLMAutoWrites: []string{},
		Inputs: json.RawMessage(a.InputsJSON),
	}
	if j.ChangedBy, j.ChangedAt, err = automationAuthor(database, a); err != nil {
		return automationJSON{}, err
	}
	if a.ParseError != "" {
		return j, nil
	}
	r, err := automations.ParseRecipe(a.Slug, []byte(a.RecipeText), automationScopeOf(a))
	if err != nil {
		return automationJSON{}, fmt.Errorf("automation %d: re-parsing its indexed recipe (run `watchtower automations rescan`): %w", a.ID, err)
	}
	j.Description, j.Script = r.Description, r.Script
	if man, perr := automations.ParseManifest(r.Permissions, r.Outputs, r.Scope); perr == nil {
		j.FeedsSourcesToLLM = man.FeedsSourcesToLLM()
		lookup, err := automations.ConnectionLookup(database)
		if err != nil {
			return automationJSON{}, err
		}
		j.PolicyBlocked = automationPolicyBlocked(a, lookup)
	}
	if !automationConfirmed(a) {
		j.Widening = automations.Covers(nil, perms)
	}
	if j.Changes, j.ChangesKnown, err = automationChanges(database, a, r); err != nil {
		return automationJSON{}, err
	}
	return j, nil
}

// automationChanges is the Changed block's diff of a (parsed as current)
// against the text the owner confirmed (spec §12.2, D26). Confirmed: nothing
// changed, known. Never confirmed: nothing to compare, unknown ("First
// confirmation"). Otherwise the confirmed text is automations.ConfirmedRecipe's
// (the run snapshot or save_automation candidate whose approval hash is
// confirmed_hash); none leaves the diff unknown. changes is never nil.
func automationChanges(database *db.DB, a *db.Automation, current *automations.Recipe) ([]automationChangeJSON, bool, error) {
	if automationConfirmed(a) {
		return []automationChangeJSON{}, true, nil
	}
	if a.ConfirmedHash == "" {
		return []automationChangeJSON{}, false, nil
	}
	confirmed, err := automations.ConfirmedRecipe(database, a)
	if err != nil {
		return nil, false, err
	}
	if confirmed == nil {
		return []automationChangeJSON{}, false, nil
	}
	return diffApprovalFields(confirmed, current), true, nil
}

// diffApprovalFields lists the hashed fields that differ between the
// confirmed and the current recipe, in ApprovalFields' order.
func diffApprovalFields(confirmed, current *automations.Recipe) []automationChangeJSON {
	changes := []automationChangeJSON{}
	before, after := automations.ApprovalFields(confirmed), automations.ApprovalFields(current)
	// A mark that only one of them has is the last field of that one.
	if len(before) < len(after) {
		before = append(before, automations.ApprovalField{})
	} else if len(after) < len(before) {
		after = append(after, automations.ApprovalField{Name: before[len(after)].Name})
	}
	for i, f := range after {
		if before[i].Value == f.Value {
			continue
		}
		c := automationChangeJSON{Field: f.Name, Old: before[i].Value, New: f.Value}
		if f.Name == "script" {
			c.Old, c.New = "", "" // the sheet says "Script changed" and shows the script itself
		}
		changes = append(changes, c)
	}
	return changes
}

// automationAuthor is the Changed block's author line: "assistant" and the
// applied_at of the newest applied save_automation that pinned a's current
// approval hash; otherwise "" and a's updated_at (no author is recorded for a
// plain `save` or a hand edit — v1 limit, spec §12.2). The time is RFC 3339
// UTC, nil when unknown.
func automationAuthor(database *db.DB, a *db.Automation) (string, *string, error) {
	if a.ApprovalHash != "" {
		// A save's scope is its folder's: "personal" for a built-in too.
		scope := automationScopeOf(a)
		folder := automations.Scope{Kind: scope.Kind, WorkbenchID: scope.WorkbenchID}
		save, err := database.LatestAppliedAutomationSave(a.Path, folder.String(), a.ApprovalHash)
		if err != nil {
			return "", nil, err
		}
		if save != nil {
			return changedByAssistant, rfc3339UTC(save.AppliedAt), nil
		}
	}
	if a.UpdatedAt.IsZero() {
		return "", nil, nil
	}
	at := a.UpdatedAt.UTC().Format(time.RFC3339)
	return "", &at, nil
}

// rfc3339UTC normalises a stored timestamp to RFC 3339 UTC; nil when it does
// not parse (an applied row always has one).
func rfc3339UTC(s string) *string {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return nil
	}
	out := t.UTC().Format(time.RFC3339)
	return &out
}

func runAutomationsShow(cmd *cobra.Command, args []string) error {
	cfg, database, err := openAutomationsCmd()
	if err != nil {
		return err
	}
	defer database.Close()
	a, err := resolveAutomation(database, args[0], autoFlags.Workbench)
	if err != nil {
		return err
	}
	grants, err := database.ListAutomationToolGrants(a.ID)
	if err != nil {
		return err
	}
	j, err := newAutomationJSON(database, a, grants)
	if err != nil {
		return err
	}
	if a.IsBuiltin() {
		e, ok := builtin.Lookup(a.BuiltinID)
		if !ok {
			return fmt.Errorf("automation %d is the unknown built-in %q", a.ID, a.BuiltinID)
		}
		card, err := builtin.Card(database, cfg, cfg.WorkspaceDir(), e, a, time.Now())
		if err != nil {
			return err
		}
		j.Builtin = &card
	}
	var hidden []string
	if isWatchRecipe(a) {
		if j.Watch, hidden, err = newWatchJSON(cfg, database, a); err != nil {
			return err
		}
	}
	if kept := rawHiddenFromAgent(cfg); len(kept) > 0 && automations.InstructionOriginUnknown(database, a) {
		hidden = kept
		j.hideRecipe(tools.KeptOnThisMac(kept...))
	}
	if autoFlags.JSON { // the text form prints neither the recipe nor its instruction
		noteRawHidden(cmd, min(len(hidden), 1), hidden)
	}
	reg := buildAutomationRegistry(cfg, database)
	j.AutoTools = automationAutoTools(reg, a)
	j.LLMAutoWrites = automationLLMAutoWrites(reg, a, grants)
	w := cmd.OutOrStdout()
	if autoFlags.JSON {
		return writeJSON(w, j)
	}
	printAutomation(w, j)
	return nil
}

// hideRecipe puts notice in place of the texts that hold the recipe's instruction.
func (j *automationJSON) hideRecipe(notice string) {
	j.RecipeText, j.Script = notice, notice
	if j.Watch != nil {
		j.Watch.Instruction = notice
	}
}

func printAutomation(w io.Writer, j automationJSON) {
	fmt.Fprintf(w, "#%d %s (%s) — %s\n", j.ID, j.Name, j.Slug, j.Scope)
	fmt.Fprintf(w, "  path:        %s\n", j.Path)
	if j.ParseError != "" {
		fmt.Fprintf(w, "  parse error: %s\n", j.ParseError)
	}
	fmt.Fprintf(w, "  trigger:     %s %s\n", j.TriggerKind, j.TriggerSpec)
	fmt.Fprintf(w, "  enabled:     %v, runnable: %v, needs confirmation: %v\n", j.Enabled, j.Runnable, j.NeedsConfirmation)
	fmt.Fprintf(w, "  permissions: %v\n", j.Permissions)
	fmt.Fprintf(w, "  outputs:     %v\n", j.Outputs)
	fmt.Fprintf(w, "  budget:      %d tokens, %d min\n", j.BudgetTokens, j.BudgetMinutes)
	fmt.Fprintf(w, "  approval:    %s (confirmed: %s)\n", j.ApprovalHash, orNone(j.ConfirmedHash))
	if len(j.Widening) > 0 {
		fmt.Fprintf(w, "  not confirmed yet: %v\n", j.Widening)
	}
	for _, g := range j.Grants {
		state := "auto"
		if !g.Active {
			state = "auto paused — the recipe changed"
		}
		fmt.Fprintf(w, "  grant:       %s (%s)\n", g.Tool, state)
	}
	if len(j.LLMAutoWrites) > 0 {
		fmt.Fprintf(w, "  warning:     %s\n", llmAutoWarning(j.LLMAutoWrites))
	}
	if b := j.Builtin; b != nil {
		fmt.Fprintf(w, "  built-in:    %s, on: %v, edited copy: %v, update available: %v\n", b.ID, b.Enabled, b.Overridden, b.UpdateAvailable)
		fmt.Fprintf(w, "  when:        %s\n", b.When)
		if b.CopyError != "" {
			fmt.Fprintf(w, "  copy:        %s\n", b.CopyError)
		}
	}
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

// automationsCanonicalDir is automations.CanonicalDir behind a test seam.
var automationsCanonicalDir = automations.CanonicalDir

// recipeFolderOf resolves the recipe folder file lies in — the personal folder
// or a known workbench's .watchtower/automations — and returns its scope, the
// canonical folder and the file's canonical path (how its index row keys
// it). ok is false when file lies in neither.
//
// It touches only file's own folder, the personal folder and at most one
// workbench folder: workbenches are matched lexically (their stored folder is
// already symlink-resolved), and only the one whose recipe folder spells the
// file's folder — as given or canonical — is canonicalised to confirm. A
// workbench folder may sit under a TCC-protected location (~/Documents,
// iCloud Drive, /Volumes…), and a command about another folder must not stat
// it: the prompt would be attributed to Watchtower.
func recipeFolderOf(cfg *config.Config, database *db.DB, file string) (scope automations.Scope, dir, path string, ok bool, err error) {
	dir, err = automationsCanonicalDir(filepath.Dir(file))
	if err != nil {
		return scope, "", "", false, fmt.Errorf("resolving %s: %w", file, err)
	}
	path = filepath.Join(dir, filepath.Base(file))
	personal, err := automationsCanonicalDir(automations.PersonalDir(cfg.WorkspaceDir()))
	if err != nil {
		return scope, "", "", false, fmt.Errorf("resolving the personal recipe folder: %w", err)
	}
	if dir == personal {
		return automations.Scope{Kind: automations.ScopePersonal}, dir, path, true, nil
	}
	given, err := filepath.Abs(filepath.Dir(file))
	if err != nil {
		return scope, "", "", false, fmt.Errorf("resolving %s: %w", file, err)
	}
	w, wdir, err := workbenchSpellingRecipeDir(context.Background(), database, given, dir)
	if err != nil || w == nil {
		return scope, dir, path, false, err
	}
	if wdir, err = automationsCanonicalDir(wdir); err != nil {
		return scope, "", "", false, fmt.Errorf("resolving workbench %d's recipe folder: %w", w.ID, err)
	}
	if dir != wdir {
		return scope, dir, path, false, nil
	}
	return automations.Scope{Kind: automations.ScopeWorkbench, WorkbenchID: w.ID}, dir, path, true, nil
}

// workbenchSpellingRecipeDir is the workbench one of whose live folders'
// recipe folder, by its stored path alone, is one of dirs, with that recipe
// folder as stored (nil when none) — no filesystem call.
func workbenchSpellingRecipeDir(ctx context.Context, database *db.DB, dirs ...string) (*db.Workbench, string, error) {
	workbenches, err := database.ListWorkbenches()
	if err != nil {
		return nil, "", err
	}
	for i := range workbenches {
		recipeDirs, err := benchRecipeDirs(ctx, database, &workbenches[i])
		if err != nil {
			return nil, "", err
		}
		for _, wdir := range recipeDirs {
			if slices.Contains(dirs, filepath.Clean(wdir)) {
				return &workbenches[i], wdir, nil
			}
		}
	}
	return nil, "", nil
}

// benchRecipeDirs is the recipe folder of every live folder of workbench w,
// as stored (multi-folder workbench, spec §6.11) — the home folder's for a
// bench without a live folder row. No filesystem call.
func benchRecipeDirs(ctx context.Context, database *db.DB, w *db.Workbench) ([]string, error) {
	folders, err := database.WorkbenchFolders(ctx, w.ID, false)
	if err != nil {
		return nil, err
	}
	if len(folders) == 0 {
		return []string{automations.WorkbenchDir(w.FolderPath)}, nil
	}
	out := make([]string, 0, len(folders))
	for _, f := range folders {
		out = append(out, automations.WorkbenchDir(f.FolderPath))
	}
	return out, nil
}

// scopeRecipeDirs is scope's recipe folders as stored (not canonicalised):
// the personal folder, or every live folder's .watchtower/automations of the
// workbench (benchRecipeDirs). ok is false for a workbench that no longer
// exists.
func scopeRecipeDirs(ctx context.Context, cfg *config.Config, database *db.DB, scope automations.Scope) (dirs []string, ok bool, err error) {
	if scope.Kind != automations.ScopeWorkbench {
		return []string{automations.PersonalDir(cfg.WorkspaceDir())}, true, nil
	}
	w, err := database.GetWorkbench(scope.WorkbenchID)
	if errors.Is(err, db.ErrWorkbenchNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	dirs, err = benchRecipeDirs(ctx, database, w)
	return dirs, err == nil, err
}
