package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/automations"
	"watchtower/internal/automations/builtin"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/fsutil"
)

// recipeSlugOf is the slug a recipe file's name gives (its stem).
func recipeSlugOf(path string) string { return automations.RecipeSlugOf(path) }

// validateJSON is `validate --json` — the pinned key set of plan Task 12.
type validateJSON struct {
	OK           bool     `json:"ok"`
	Errors       []string `json:"errors"`
	Slug         string   `json:"slug"`
	Name         string   `json:"name"`
	Scope        string   `json:"scope"`
	ApprovalHash string   `json:"approval_hash"`
	ContentHash  string   `json:"content_hash"`
	Permissions  []string `json:"permissions"`
	Outputs      []string `json:"outputs"`
	Widening     []string `json:"widening"`
	// FeedsSourcesToLLM is Manifest.FeedsSourcesToLLM of the validated text
	// (#559): the Save sheet warns next to "Keep auto for <tool>".
	FeedsSourcesToLLM bool `json:"feeds_sources_to_llm"`
	// Changes lists the hashed fields that differ from the confirmed text, like
	// show's; ChangesKnown is false (and Changes empty) without --against, with
	// no known confirmed text, or when the text does not parse.
	Changes      []automationChangeJSON `json:"changes"`
	ChangesKnown bool                   `json:"changes_known"`
	// Fields is the hashed, non-manifest part of the parsed recipe as owner
	// text (AUTO-06: the panel shows these as Go parsed them); {} when the text
	// does not parse.
	Fields validateFieldsJSON `json:"fields"`
	// AddsLLM is the panel's AI-step warning: the text has more llm() call
	// sites (automations.LLMCallSites) than the confirmed text, or widens to
	// an llm: permission; with no confirmed text (no --against, or none
	// known), any call site or llm: permission. False when the text does not
	// parse.
	AddsLLM bool `json:"adds_llm"`
}

// validateFieldsJSON is the approval hash's non-manifest fields (trigger,
// missed, budget, concurrency, artifacts, inputs; the manifest, scope and script have their own
// keys or are the text itself). Empty values are omitted: inputs, the start
// form as automations.InputsJSON writes it, only when the recipe has one.
type validateFieldsJSON struct {
	Trigger string `json:"trigger,omitempty"`
	// TriggerKind is the parsed trigger's kind (schedule, button, event,
	// manual, sync): Trigger words a sync trigger as "manual", and the
	// Desktop needs it to give a watch recipe no start form.
	TriggerKind string              `json:"trigger_kind,omitempty"`
	Missed      string              `json:"missed,omitempty"`
	Concurrency string              `json:"concurrency,omitempty"`
	Artifacts   string              `json:"artifacts,omitempty"` // "feed" or "living"
	Budget      *validateBudgetJSON `json:"budget,omitempty"`
	Inputs      json.RawMessage     `json:"inputs,omitempty"`
}

type validateBudgetJSON struct {
	Tokens  int `json:"tokens"`
	Minutes int `json:"minutes"`
}

// triggerLine is the trigger in one owner-readable line: the schedule text, an
// event type with its where filters as key=value, a button (noting a confirm
// prompt) or "manual".
func triggerLine(t automations.Trigger) string {
	switch t.Kind {
	case automations.TriggerSchedule:
		return "schedule: " + t.Schedule
	case automations.TriggerEvent:
		if t.Event == nil {
			return "event"
		}
		parts := make([]string, 0, len(t.Event.Where))
		for _, k := range slices.Sorted(maps.Keys(t.Event.Where)) {
			parts = append(parts, fmt.Sprintf("%s=%q", k, t.Event.Where[k]))
		}
		if len(parts) == 0 {
			return "event: " + t.Event.Type
		}
		return "event: " + t.Event.Type + " where " + strings.Join(parts, ", ")
	case automations.TriggerButton:
		if t.Button != nil && t.Button.Confirm {
			return "button (asks before running)"
		}
		return "button"
	default:
		return "manual"
	}
}

// validateRecipe parses data as the recipe slug in scope. A parse error is a
// result (ok:false), not an error. widening is what the normalised
// permissions add to the confirmed recipe's — every one of them for a recipe
// validated on its own (nil confirmed); changes is the confirmed recipe's
// field diff.
//
// lookup finds a Quick Connection by name for the policy check
// (automations.CheckManifestPolicy, #608; nil checks shell: only): a recipe
// the organization's policy forbids is not ok.
func validateRecipe(slug string, data []byte, contentHash string, scope automations.Scope, confirmed *automations.Recipe,
	lookup func(string) (string, string, string, bool)) validateJSON {
	v := validateJSON{Errors: []string{}, Slug: slug, Scope: scope.String(), ContentHash: contentHash,
		Permissions: []string{}, Outputs: []string{}, Widening: []string{}, Changes: []automationChangeJSON{}}
	r, err := automations.ParseRecipe(slug, data, scope)
	if err != nil {
		v.Errors = append(v.Errors, err.Error())
		return v
	}
	m, err := automations.ParseManifest(r.Permissions, r.Outputs, scope)
	if err != nil {
		v.Errors = append(v.Errors, err.Error())
		return v
	}
	v.OK, v.Name, v.ApprovalHash = true, r.Name, automations.ApprovalHash(r)
	v.Fields = validateFieldsJSON{Trigger: triggerLine(r.Trigger), TriggerKind: string(r.Trigger.Kind), Missed: string(r.Missed),
		Concurrency: strconv.Itoa(r.Concurrency), Artifacts: string(r.Artifacts), Budget: &validateBudgetJSON{Tokens: r.Budget.Tokens, Minutes: r.Budget.Minutes}}
	if len(r.Inputs) > 0 {
		v.Fields.Inputs = json.RawMessage(automations.InputsJSON(r.Inputs))
	}
	v.Permissions = append(v.Permissions, m.Normalized()...)
	v.Outputs = append(v.Outputs, slices.Compact(slices.Sorted(slices.Values(r.Outputs)))...)
	var baseline []string
	if confirmed != nil {
		cm, err := automations.ParseManifest(confirmed.Permissions, confirmed.Outputs, confirmed.Scope)
		if err != nil { // ParseRecipe validated the manifest already
			v.OK = false
			v.Errors = append(v.Errors, fmt.Sprintf("confirmed manifest: %v", err))
			return v
		}
		baseline = cm.Normalized()
		v.Changes, v.ChangesKnown = diffApprovalFields(confirmed, r), true
	}
	v.Widening = automations.Covers(baseline, v.Permissions)
	v.FeedsSourcesToLLM = m.FeedsSourcesToLLM()
	v.AddsLLM = addsLLM(r, confirmed, v.Widening)
	if err := automations.CheckManifestPolicy(m, lookup); err != nil {
		v.OK = false
		v.Errors = append(v.Errors, err.Error())
	}
	return v
}

// addsLLM reports whether r adds an AI step to confirmed (nil = a new
// recipe): more llm() call sites, or an llm: entry among widening.
func addsLLM(r, confirmed *automations.Recipe, widening []string) bool {
	before := 0
	if confirmed != nil {
		before = automations.LLMCallSites(confirmed.Script)
	}
	return automations.LLMCallSites(r.Script) > before ||
		slices.ContainsFunc(widening, func(p string) bool { return strings.HasPrefix(p, "llm:") })
}

func runAutomationsValidate(cmd *cobra.Command, args []string) error {
	_, database, err := openAutomationsCmd()
	if err != nil {
		return err
	}
	defer database.Close()
	scope, confirmed, err := validateScope(database)
	if err != nil {
		return err
	}
	data, contentHash, slug, err := readValidateInput(cmd.InOrStdin(), args[0])
	if err != nil {
		return err
	}
	if scope.BuiltinID != "" {
		slug = scope.BuiltinID // --against a built-in: its copy is <id>.md whatever the file is called
	}
	lookup, err := automations.ConnectionLookup(database)
	if err != nil {
		return err
	}
	v := validateRecipe(slug, data, contentHash, scope, confirmed, lookup)
	w := cmd.OutOrStdout()
	if autoFlags.JSON {
		return writeJSON(w, v) // ok:false exits 0: the Desktop decodes it
	}
	if !v.OK {
		return fmt.Errorf("%s: %s", args[0], strings.Join(v.Errors, "; "))
	}
	fmt.Fprintf(w, "%s: ok — %s (%s), approval hash %s\n", args[0], v.Name, v.Scope, v.ApprovalHash)
	fmt.Fprintf(w, "  permissions: %v\n  outputs:     %v\n", v.Permissions, v.Outputs)
	return nil
}

// readValidateInput reads validate's recipe: the file at path, or stdin when
// path is "-" (the Desktop pipes the editor's text, #604 S6), whose slug
// then comes from --slug instead of the file name.
func readValidateInput(in io.Reader, path string) (data []byte, contentHash, slug string, err error) {
	if path != "-" {
		data, contentHash, err = automations.ReadRecipeFile(path)
		return data, contentHash, recipeSlugOf(path), err
	}
	if autoFlags.Slug == "" {
		return nil, "", "", errors.New(`--slug is required when the recipe is read from stdin ("-")`)
	}
	data, contentHash, err = automations.ReadRecipe(in)
	return data, contentHash, autoFlags.Slug, err
}

// validateScope is the scope validate parses in and the recipe its widening
// and changes start from: with --against, that automation's scope and the text
// the owner last confirmed for it (automations.ConfirmedRecipe — never an
// unconfirmed hand edit's; none known → nil, so every permission widens, like
// draft_automation/save_automation); otherwise --workbench's scope (personal
// by default) and nil.
func validateScope(database *db.DB) (automations.Scope, *automations.Recipe, error) {
	if autoFlags.Against == 0 {
		scope, _, err := workbenchScope(database, autoFlags.Workbench)
		return scope, nil, err
	}
	if autoFlags.Workbench != 0 {
		return automations.Scope{}, nil, errors.New("--against and --workbench are mutually exclusive: --against takes the automation's scope")
	}
	if autoFlags.Against < 0 {
		return automations.Scope{}, nil, fmt.Errorf("invalid --against %d: want a positive automation id", autoFlags.Against)
	}
	a, err := database.GetAutomation(autoFlags.Against)
	if err != nil {
		return automations.Scope{}, nil, err
	}
	confirmed, err := automations.ConfirmedRecipe(database, a)
	if err != nil {
		return automations.Scope{}, nil, fmt.Errorf("automation %d: reading its confirmed text: %w", a.ID, err)
	}
	return automationScopeOf(a), confirmed, nil
}

// rescanFolderJSON is one folder of `rescan --json`.
type rescanFolderJSON struct {
	Scope            string           `json:"scope"`
	Folder           string           `json:"folder"`
	Indexed          int              `json:"indexed"`
	Unchanged        int              `json:"unchanged"`
	Removed          int              `json:"removed"`
	Skipped          []rescanSkipJSON `json:"skipped"`
	NeedConfirmation []int64          `json:"need_confirmation"`
}

type rescanSkipJSON struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

func newRescanFolderJSON(scope automations.Scope, folder string, r automations.RescanReport) rescanFolderJSON {
	j := rescanFolderJSON{Scope: scope.String(), Folder: folder, Indexed: r.Indexed, Unchanged: r.Unchanged,
		Removed: r.Removed, Skipped: []rescanSkipJSON{}, NeedConfirmation: []int64{}}
	for _, s := range r.Skipped {
		j.Skipped = append(j.Skipped, rescanSkipJSON{Path: s.Path, Reason: s.Reason})
	}
	j.NeedConfirmation = append(j.NeedConfirmation, r.NeedConfirmation...)
	return j
}

// runAutomationsRescan indexes the personal folder and, with --workbench, the
// recipe folder of every live folder of that workbench too (spec §10: the
// Desktop runs it for folders the daemon may not read; multi-folder
// workbench §6.11).
func runAutomationsRescan(cmd *cobra.Command, _ []string) error {
	cfg, database, err := openAutomationsCmd()
	if err != nil {
		return err
	}
	defer database.Close()
	type scopeDir struct {
		scope automations.Scope
		dir   string
	}
	folders := []scopeDir{{automations.Scope{Kind: automations.ScopePersonal}, automations.PersonalDir(cfg.WorkspaceDir())}}
	if autoFlags.Workbench != 0 {
		scope, dir, err := workbenchScope(database, autoFlags.Workbench)
		if err != nil {
			return err
		}
		live, err := database.WorkbenchFolders(cmd.Context(), scope.WorkbenchID, false)
		if err != nil {
			return err
		}
		if len(live) == 0 {
			folders = append(folders, scopeDir{scope, dir}) // a bench without a live folder row
		}
		for _, f := range live {
			folders = append(folders, scopeDir{scope, automations.WorkbenchDir(f.FolderPath)})
		}
	}
	ix := automations.NewIndexer(database, cfg.WorkspaceDir(), automations.RealClock{})
	out := make([]rescanFolderJSON, 0, len(folders))
	for _, f := range folders {
		r, err := ix.RescanFolder(cmd.Context(), f.scope, f.dir)
		if err != nil {
			return err
		}
		out = append(out, newRescanFolderJSON(f.scope, f.dir, r))
	}
	w := cmd.OutOrStdout()
	if autoFlags.JSON {
		return writeJSON(w, out)
	}
	for _, f := range out {
		fmt.Fprintf(w, "%s (%s): %d indexed, %d unchanged, %d removed\n", f.Scope, f.Folder, f.Indexed, f.Unchanged, f.Removed)
		for _, s := range f.Skipped {
			fmt.Fprintf(w, "  skipped %s: %s\n", s.Path, s.Reason)
		}
		if len(f.NeedConfirmation) > 0 {
			fmt.Fprintf(w, "  needs your confirmation: %v\n", f.NeedConfirmation)
		}
	}
	return nil
}

// The refusals of the verbs a built-in does not take.
const (
	msgBuiltinNoDelete = "built-ins cannot be deleted; turn it off instead"
	msgBuiltinNoAuto   = "built-ins get no auto grants (AUTO-03)"
)

// ownerOnlyAutomationHint ends the refusal of `automations enable` and
// `automations delete` under an AI agent's markers (AGENT-07, ask #293).
const ownerOnlyAutomationHint = "enable and delete are owner-only"

// refuseOwnerOnlyAutomationVerb refuses an owner-only automations verb under
// any AGENT-07 marker, before anything is read or written (ask #293).
func refuseOwnerOnlyAutomationVerb(verb string) error {
	if err := refuseUnderAgent(verb); err != nil {
		return fmt.Errorf("%w; %s", err, ownerOnlyAutomationHint)
	}
	return nil
}

// runAutomationsEnable is owner-only (AGENT-07, ask #293): an agent must not
// switch on the schedule of a recipe it may have written. Disable stays open.
func runAutomationsEnable(cmd *cobra.Command, args []string) error {
	if err := refuseOwnerOnlyAutomationVerb("enable an automation"); err != nil {
		return err
	}
	_, database, err := openAutomationsCmd()
	if err != nil {
		return err
	}
	defer database.Close()
	if err := refuseBuiltinOnOff(database, args[0]); err != nil {
		return err
	}
	if err := confirmWithOwner("enable an automation", automationConfirmDetail(args[0])); err != nil {
		return err
	}
	return setAutomationsEnabled(cmd, database, args[0], true)
}

func runAutomationsDisable(cmd *cobra.Command, args []string) error {
	_, database, err := openAutomationsCmd()
	if err != nil {
		return err
	}
	defer database.Close()
	if err := refuseBuiltinOnOff(database, args[0]); err != nil {
		return err
	}
	return setAutomationsEnabled(cmd, database, args[0], false)
}

// refuseBuiltinOnOff refuses enable/disable of a built-in: its features'
// config keys are its on/off truth (spec 2026-10-22 §5.4).
func refuseBuiltinOnOff(database *db.DB, arg string) error {
	a, err := builtinArg(database, arg)
	if err != nil || a == nil {
		return err
	}
	ids := a.BuiltinID
	if e, ok := builtinLookup(a.BuiltinID); ok {
		ids = strings.Join(e.FeatureIDs, " ")
	}
	return errors.New("A built-in turns on and off with its features: watchtower features enable|disable " + ids)
}

// builtinArg is the automation arg names when it is a built-in's row, nil
// otherwise — also when arg is not an id or names no automation (the
// command reports that itself); any other read error is returned.
func builtinArg(database *db.DB, arg string) (*db.Automation, error) {
	id, perr := parseAutomationID("automation id", arg)
	if perr != nil {
		return nil, nil //nolint:nilerr // not an id: the command reports it itself
	}
	a, err := database.GetAutomation(id)
	switch {
	case errors.Is(err, db.ErrAutomationNotFound):
		return nil, nil
	case err != nil:
		return nil, err
	case !a.IsBuiltin():
		return nil, nil
	}
	return a, nil
}

func setAutomationsEnabled(cmd *cobra.Command, database *db.DB, arg string, on bool) error {
	id, err := parseAutomationID("automation id", arg)
	if err != nil {
		return err
	}
	if err := database.SetAutomationEnabled(id, on, time.Now()); err != nil {
		return err
	}
	state := "disabled"
	if on {
		state = "enabled"
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Automation #%d %s.\n", id, state)
	return nil
}

// contentHashFlag is confirm's and delete's --content-hash: the content hash of
// the text the caller reviewed.
const contentHashFlag = "content-hash"

// runAutomationsConfirm records the owner's confirmation of the recipe at
// --hash (spec §2.5 (c)) and of the text the owner's window shows, so an edit
// made while the window is open is refused. A --content-hash of another text is
// refused before the window: the owner is not asked about a text the caller did
// not review. Refused under an AI agent's markers (AGENT-07): an agent must not
// confirm the manifest it may have written.
func runAutomationsConfirm(cmd *cobra.Command, args []string) error {
	if err := refuseUnderAgent("confirm an automation"); err != nil {
		return err
	}
	id, err := parseAutomationID("automation id", args[0])
	if err != nil {
		return err
	}
	detail, contentHash, err := automationConfirmDetailHash(args[0])
	if err != nil {
		return err
	}
	if cmd.Flags().Changed(contentHashFlag) && autoFlags.ContentHash != contentHash {
		return recipeChangedSinceReview(id, fmt.Errorf("automation %d: %w", id, db.ErrHashMismatch))
	}
	if err := confirmWithOwner("confirm an automation", detail); err != nil {
		return err
	}
	if autoFlags.Hash == "" {
		return errors.New("--hash is required: the approval hash you reviewed (see `watchtower automations show`)")
	}
	_, database, err := openAutomationsCmd()
	if err != nil {
		return err
	}
	defer database.Close()
	if err := refuseAutomationByPolicy(database, id); err != nil {
		return err
	}
	a, err := database.GetAutomation(id)
	if err != nil {
		return err
	}
	seen := db.AutomationSeen{ApprovalHash: autoFlags.Hash, ContentHash: contentHash}
	if err := database.ConfirmAutomation(id, seen, automations.ShownPushBase(cmdContext(cmd), a), time.Now()); err != nil {
		if errors.Is(err, db.ErrHashMismatch) {
			return recipeChangedSinceReview(id, err)
		}
		return err
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Automation #%d confirmed.\n", id)
	return nil
}

func recipeChangedSinceReview(id int64, err error) error {
	return fmt.Errorf("%w — the recipe changed since you reviewed it; check it again with `watchtower automations show %d`", err, id)
}

// refuseAutomationByPolicy refuses confirming automation id while the
// organization's policy forbids its manifest (#608).
func refuseAutomationByPolicy(database *db.DB, id int64) error {
	a, err := database.GetAutomation(id)
	if err != nil {
		return err
	}
	m, err := automationManifest(a)
	if err != nil {
		return nil //nolint:nilerr // a recipe that does not parse has no manifest to check and never runs
	}
	lookup, err := automations.ConnectionLookup(database)
	if err != nil {
		return err
	}
	if err := automations.CheckManifestPolicy(m, lookup); err != nil {
		return fmt.Errorf("not confirmed: %w", err)
	}
	return nil
}

// saveJSON is `save --json` — the pinned key set of plan Task 12.
type saveJSON struct {
	AutomationID int64  `json:"automation_id"`
	Path         string `json:"path"`
	ApprovalHash string `json:"approval_hash"`
	Confirmed    bool   `json:"confirmed"`
}

// saveTarget is where `save` writes: a <slug>.md in a recipe folder.
type saveTarget struct {
	scope     automations.Scope
	dir, path string
	slug      string
}

// resolveSaveTarget checks that target (--path, or the personal folder plus
// the --file's name) is <slug>.md in the personal folder or a known
// workbench's .watchtower/automations folder.
func resolveSaveTarget(cfg *config.Config, database *db.DB, file, target string) (saveTarget, error) {
	if target == "" {
		target = filepath.Join(automations.PersonalDir(cfg.WorkspaceDir()), filepath.Base(file))
	}
	slug := recipeSlugOf(target)
	if filepath.Ext(target) != ".md" || !automations.ValidSlug(slug) {
		return saveTarget{}, fmt.Errorf("cannot save to %s: a recipe file is named <slug>.md, slug matching ^[a-z0-9][a-z0-9-]{0,63}$ (pass --path)", target)
	}
	scope, dir, path, ok, err := recipeFolderOf(cfg, database, target)
	if err != nil {
		return saveTarget{}, err
	}
	if !ok {
		return saveTarget{}, fmt.Errorf("cannot save to %s: a recipe lives in the personal folder (%s) or a workbench's .watchtower/automations folder",
			target, automations.PersonalDir(cfg.WorkspaceDir()))
	}
	if scope.Kind == automations.ScopeWorkbench {
		given, err := filepath.Abs(filepath.Dir(target))
		if err != nil {
			return saveTarget{}, fmt.Errorf("resolving %s: %w", target, err)
		}
		// The bench folder the target lies in (recipeFolderOf matched it).
		_, recipeDir, err := workbenchSpellingRecipeDir(context.Background(), database, given, dir)
		if err != nil {
			return saveTarget{}, err
		}
		if err := automations.RefuseLinkedRecipeDir(recipeDir); err != nil {
			return saveTarget{}, fmt.Errorf("cannot save to %s: %w", target, err)
		}
	}
	return saveTarget{scope: scope, dir: dir, path: path, slug: slug}, nil
}

// runAutomationsSave writes --file's recipe atomically to its recipe folder
// (automations.Indexer.WriteRecipe — the one path P3's save_automation and P6's
// install-template reuse), indexes the folder and, with --confirm-hash,
// confirms it. --confirm-hash is refused under an AI agent's markers
// (AGENT-07) before anything is written, and a hash that is not the saved
// recipe's is refused before the write too.
func runAutomationsSave(cmd *cobra.Command, _ []string) error {
	if autoFlags.ConfirmHash != "" {
		if err := refuseUnderAgent("confirm an automation"); err != nil {
			return err
		}
	}
	builtinID, toBuiltin := strings.CutPrefix(autoFlags.Path, builtinPathPrefix)
	if toBuiltin {
		// An unconfirmed copy stops the built-in, and a built-in is edited
		// from its panel: refused before anything is read.
		if err := refuseUnderAgent("save a built-in's edited copy"); err != nil {
			return err
		}
	}
	if autoFlags.File == "" {
		return errors.New("--file is required: the recipe text to save")
	}
	if autoFlags.File == "-" && autoFlags.Path == "" {
		return errors.New(`--path is required when the recipe is read from stdin ("--file -")`)
	}
	cfg, database, err := openAutomationsCmd()
	if err != nil {
		return err
	}
	defer database.Close()
	var data []byte
	if autoFlags.File == "-" {
		data, _, err = automations.ReadRecipe(cmd.InOrStdin())
	} else {
		data, _, err = automations.ReadRecipeFile(autoFlags.File)
	}
	if err != nil {
		return err
	}
	if toBuiltin {
		return saveBuiltinCopy(cmd, cfg, database, builtinID, data)
	}
	t, err := resolveSaveTarget(cfg, database, autoFlags.File, autoFlags.Path)
	if err != nil {
		return err
	}
	if err := checkConfirmHash(t, data, autoFlags.ConfirmHash); err != nil {
		return err
	}
	// A recipe the organization's policy forbids is not saved (#608); one
	// that does not parse is saved and indexed with its parse error.
	if r, perr := automations.ParseRecipe(t.slug, data, t.scope); perr == nil {
		if err := automations.CheckRecipePolicy(database, r); err != nil {
			return fmt.Errorf("not saved: %w", err)
		}
	}
	base := automations.HeadPushBase(cmdContext(cmd), t.scope.Kind, t.path)
	if cmd.Flags().Changed(expectContentHashFlag) {
		if err := checkExpectedContentHash(t.path, autoFlags.ExpectContentHash); err != nil {
			return err
		}
	}
	if err := confirmSaveWithOwner(t, data); err != nil {
		return err
	}
	a, err := writeAndIndexRecipe(cmd.Context(), cfg, database, t, data)
	if err != nil {
		return err
	}
	out := saveJSON{AutomationID: a.ID, Path: a.Path, ApprovalHash: a.ApprovalHash}
	if autoFlags.ConfirmHash != "" {
		seen := db.AutomationSeen{ApprovalHash: autoFlags.ConfirmHash, ContentHash: automations.ContentHash(data), SavedHere: true}
		if err := database.ConfirmAutomation(a.ID, seen, base, time.Now()); err != nil {
			return fmt.Errorf("saved %s but not confirmed: %w", a.Path, err)
		}
		out.Confirmed = true
	}
	w := cmd.OutOrStdout()
	if autoFlags.JSON {
		return writeJSON(w, out)
	}
	fmt.Fprintf(w, "Saved %s as automation #%d (confirmed: %v).\n", out.Path, out.AutomationID, out.Confirmed)
	return nil
}

// checkConfirmHash refuses, before anything is written, a --confirm-hash
// that the recipe being saved would not carry.
func checkConfirmHash(t saveTarget, data []byte, hash string) error {
	if hash == "" {
		return nil
	}
	r, err := automations.ParseRecipe(t.slug, data, t.scope)
	if err != nil {
		return fmt.Errorf("not saved: cannot confirm a recipe that does not parse: %w", err)
	}
	if got := automations.ApprovalHash(r); got != hash {
		return fmt.Errorf("not saved: the recipe's approval hash is %s, not %s — review it again: %w", got, hash, db.ErrHashMismatch)
	}
	return nil
}

// expectContentHashFlag is save's --expect-content-hash: the content hash of
// the file the Desktop loaded ("" = it had no file), so a recipe changed on
// disk since is refused instead of overwritten.
const expectContentHashFlag = "expect-content-hash"

// errRecipeChangedOnDisk is the refusal of a save whose expected content
// hash is stale.
func errRecipeChangedOnDisk(path string) error {
	return fmt.Errorf("not saved: the recipe changed on disk since you opened it (%s) — reload it and review again", path)
}

// checkExpectedContentHash refuses, before anything is written, a save over
// a target whose current content hash is not want ("" = the target must not
// exist; anything at the path, even a symlink, is a change).
func checkExpectedContentHash(path, want string) error {
	changed := errRecipeChangedOnDisk(path)
	_, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		if want != "" {
			return changed
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("checking %s: %w", path, err)
	}
	if want == "" {
		return changed
	}
	_, got, err := automations.ReadRecipeFile(path)
	if err != nil {
		return fmt.Errorf("not saved: %w", err)
	}
	if got != want {
		return changed
	}
	return nil
}

// writeAndIndexRecipe writes data to t atomically, rescans t's folder and
// returns the file's index row; a file the indexer skipped is an error
// carrying its reason (automations.Indexer.WriteRecipe).
func writeAndIndexRecipe(ctx context.Context, cfg *config.Config, database *db.DB, t saveTarget, data []byte) (*db.Automation, error) {
	ix := automations.NewIndexer(database, cfg.WorkspaceDir(), automations.RealClock{})
	return ix.WriteRecipe(ctx, t.scope, t.dir, t.path, data)
}

// indexedRecipeAt rescans dir under scope and returns the index row of the
// recipe file at path (canonical), or an error naming why it is not indexed.
func indexedRecipeAt(ctx context.Context, cfg *config.Config, database *db.DB, scope automations.Scope, dir, path string) (*db.Automation, error) {
	ix := automations.NewIndexer(database, cfg.WorkspaceDir(), automations.RealClock{})
	return ix.IndexedRecipeAt(ctx, scope, dir, path)
}

// runAutomationsDelete removes an automation's index row — which cascades
// its runs, steps, state and outputs (spec §2.5, §10) — and then its recipe
// file (only a regular file in its own recipe folder). The row delete is one
// statement that holds only while no run is running or waiting (cancel the run
// first), and the file is removed only after it succeeded. P1 has no pending
// proposals or grants, so nothing else is withdrawn. Owner-only (AGENT-07,
// ask #293): refused under an agent's markers before anything is read.
func runAutomationsDelete(cmd *cobra.Command, args []string) error {
	if err := refuseOwnerOnlyAutomationVerb("delete an automation"); err != nil {
		return err
	}
	cfg, database, err := openAutomationsCmd()
	if err != nil {
		return err
	}
	defer database.Close()
	if b, err := builtinArg(database, args[0]); err != nil {
		return err
	} else if b != nil {
		return errors.New(msgBuiltinNoDelete)
	}
	if err := confirmWithOwner("delete an automation", automationConfirmDetail(args[0])); err != nil {
		return err
	}
	id, err := parseAutomationID("automation id", args[0])
	if err != nil {
		return err
	}
	a, err := database.GetAutomation(id)
	if err != nil {
		return err
	}
	removable, err := recipeFileRemovable(cfg, database, a)
	if err != nil {
		return err
	}
	base := automations.ShownPushBase(cmdContext(cmd), a)
	if removable && a.Scope == string(automations.ScopeWorkbench) {
		if err := refuseUnindexedEdit(a); err != nil {
			return err
		}
	}
	if cmd.Flags().Changed(contentHashFlag) {
		err = database.DeleteShownAutomation(id, autoFlags.ContentHash, base, time.Now())
	} else {
		err = database.DeleteIdleAutomation(id, base, time.Now())
	}
	if err != nil {
		if errors.Is(err, db.ErrHashMismatch) {
			return recipeChangedSinceReview(id, err)
		}
		if errors.Is(err, db.ErrAutomationActive) {
			return fmt.Errorf("%w — cancel it first (`watchtower automations cancel <run-id>`)", err)
		}
		return err
	}
	w := cmd.OutOrStdout()
	if !removable {
		fmt.Fprintf(w, "Deleted automation #%d; its recipe file was not removed (none, or not a regular file in its recipe folder: %s).\n", id, a.Path)
		return nil
	}
	if err := os.Remove(a.Path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("deleted automation %d, but not its recipe file (the next rescan indexes it again, unconfirmed): %w", id, err)
	}
	fmt.Fprintf(w, "Deleted automation #%d and %s.\n", id, a.Path)
	return nil
}

// refuseUnindexedEdit refuses deleting the workbench recipe a while its file
// holds a text the index has not read: the deletion queues the indexed text,
// so Restore could not give the newer one back. A file that is gone has nothing
// to lose. An edit made between this read and the file's removal is still lost.
func refuseUnindexedEdit(a *db.Automation) error {
	_, hash, err := automations.ReadRecipeFile(a.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if hash != a.ContentHash {
		rescan := fmt.Sprintf("watchtower automations rescan --workbench %d", a.ProjectID)
		return fmt.Errorf("automation %d was not deleted: the recipe changed on disk since it was last read (%s); check it, run `%s` and try again", a.ID, a.Path, rescan)
	}
	return nil
}

// recipeFileRemovable reports whether delete may remove a's recipe file: a
// regular file at a's path inside a's own recipe folder. Anything else — no
// file, a symlink or special file put in its place, a path no longer inside
// its recipe folder, a workbench that is gone, a folder that left its bench —
// is left alone and the row is still deleted. Only a's own recipe folder is
// touched (never another workbench's or another bench folder's: it may sit
// under a TCC-protected location): among the bench's live folders it is the
// one whose stored recipe folder spells a's folder (the only one, on a
// one-folder bench).
func recipeFileRemovable(cfg *config.Config, database *db.DB, a *db.Automation) (bool, error) {
	folders, ok, err := scopeRecipeDirs(context.Background(), cfg, database, automationScopeOf(a))
	if err != nil || !ok {
		return false, err
	}
	var folder string
	for _, f := range folders {
		if filepath.Clean(f) == filepath.Dir(a.Path) {
			folder = f
		}
	}
	if folder == "" && len(folders) == 1 {
		folder = folders[0] // the personal folder, or a one-folder bench spelled another way
	}
	if folder == "" {
		return false, nil
	}
	want, err := automationsCanonicalDir(folder)
	if err != nil {
		return false, fmt.Errorf("resolving %s: %w", folder, err)
	}
	dir, err := automationsCanonicalDir(filepath.Dir(a.Path))
	if err != nil {
		return false, fmt.Errorf("resolving %s: %w", a.Path, err)
	}
	if dir != want || filepath.Join(dir, filepath.Base(a.Path)) != a.Path {
		return false, nil
	}
	info, err := os.Lstat(a.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("checking %s: %w", a.Path, err)
	}
	return info.Mode().IsRegular(), nil
}

// builtinPathPrefix is save's --path for a built-in's edited copy:
// builtin:<id> (also the built-in row's path).
const builtinPathPrefix = "builtin:"

// saveBuiltinCopy is `save --path builtin:<id>`: data becomes the owner's
// copy of built-in id (builtin.OwnerCopyPath, its .builtin folder created
// 0700), written atomically; the row is synced (the copy is unconfirmed
// until --confirm-hash, or the owner's confirm, unless it equals the shipped
// text) and --confirm-hash confirmed as for any save. --expect-content-hash
// compares with the copy's content hash, or with the shipped text's when
// there is no regular-file copy (the row's content_hash either way); a
// non-regular file there is replaced. The caller refuses it under an
// agent's markers.
func saveBuiltinCopy(cmd *cobra.Command, cfg *config.Config, database *db.DB, id string, data []byte) error {
	e, ok := builtinLookup(id)
	if !ok {
		return fmt.Errorf("cannot save to %s%s: there is no such built-in", builtinPathPrefix, id)
	}
	path := builtin.OwnerCopyPath(cfg.WorkspaceDir(), e.ID)
	t := saveTarget{scope: automations.Scope{Kind: automations.ScopePersonal, BuiltinID: e.ID},
		dir: filepath.Dir(path), path: path, slug: e.ID}
	if err := checkConfirmHash(t, data, autoFlags.ConfirmHash); err != nil {
		return err
	}
	// A recipe the organization's policy forbids is not saved (#608); one
	// that does not parse is saved and indexed with its parse error.
	if r, perr := automations.ParseRecipe(t.slug, data, t.scope); perr == nil {
		if err := automations.CheckRecipePolicy(database, r); err != nil {
			return fmt.Errorf("not saved: %w", err)
		}
	}
	if cmd.Flags().Changed(expectContentHashFlag) {
		if err := checkBuiltinExpectedContentHash(e, path, autoFlags.ExpectContentHash); err != nil {
			return err
		}
	}
	if err := confirmSaveWithOwner(t, data); err != nil {
		return err
	}
	if err := os.MkdirAll(t.dir, 0o700); err != nil {
		return fmt.Errorf("creating %s: %w", t.dir, err)
	}
	if err := requireBuiltinCopyDir(t.dir); err != nil {
		return err
	}
	if err := fsutil.WriteFileAtomic(path, data, 0o600); err != nil {
		return fmt.Errorf("writing %s: %w", path, err)
	}
	a, err := builtin.SyncOne(cmd.Context(), database, cfg.WorkspaceDir(), cfg, e.ID, time.Now())
	if err != nil {
		return err
	}
	out := saveJSON{AutomationID: a.ID, Path: a.Path, ApprovalHash: a.ApprovalHash, Confirmed: a.Confirmed()}
	if autoFlags.ConfirmHash != "" {
		seen := db.AutomationSeen{ApprovalHash: autoFlags.ConfirmHash, ContentHash: automations.ContentHash(data), SavedHere: true}
		if err := database.ConfirmAutomation(a.ID, seen, db.NoPushBase, time.Now()); err != nil {
			return fmt.Errorf("saved %s but not confirmed: %w", path, err)
		}
		out.Confirmed = true
	}
	w := cmd.OutOrStdout()
	if autoFlags.JSON {
		return writeJSON(w, out)
	}
	fmt.Fprintf(w, "Saved %s's edited copy %s (automation #%d, confirmed: %v).\n", e.Name, path, out.AutomationID, out.Confirmed)
	return nil
}

// checkBuiltinExpectedContentHash refuses, before anything is written, a
// save over a built-in whose current text is not want: the copy's content
// hash when a regular-file copy is there, else the shipped text's (a copy
// that is not a regular file is never read: the row holds the shipped text).
func checkBuiltinExpectedContentHash(e builtin.Entry, path, want string) error {
	fi, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist) || (err == nil && !fi.Mode().IsRegular()):
		if want != e.ShippedContentHash() {
			return errRecipeChangedOnDisk(path)
		}
		return nil
	case err != nil:
		return fmt.Errorf("checking %s: %w", path, err)
	}
	return checkExpectedContentHash(path, want)
}

// requireBuiltinCopyDir refuses a built-in copies folder (.builtin) that is
// not a real folder (a symlink, a file): nothing is written or removed
// through it.
func requireBuiltinCopyDir(dir string) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("checking %s: %w", dir, err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a folder; remove it first", dir)
	}
	return nil
}
