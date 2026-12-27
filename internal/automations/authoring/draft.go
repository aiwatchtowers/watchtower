package authoring

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"watchtower/internal/automations"
	"watchtower/internal/automations/builtin"
	"watchtower/internal/db"
	"watchtower/internal/tools"
)

// Draft dry-run bounds (spec §11): the dry run spends at most
// min(budget.tokens, draftMaxTokens) tokens and min(budget.minutes,
// draftMaxMinutes) minutes.
const (
	draftMaxTokens  = 50000
	draftMaxMinutes = 5
)

// draftSlug parses a draft the chat named no slug for; ParseRecipe needs a
// valid one.
const draftSlug = "draft"

// Messages the chat model sees verbatim.
const (
	msgUnconfirmedRecipe = "This recipe is not confirmed yet; only you can dry-run it, from its card in Automations"
)

// dryRunRefused is DraftDryRun.Status when the draft is an indexed
// unconfirmed recipe (D16, ask #271).
const dryRunRefused = "refused"

type draftArgs struct {
	RecipeText  string `json:"recipe_text" jsonschema:"the whole recipe file: frontmatter, description and one js block"`
	Slug        string `json:"slug,omitempty" jsonschema:"the slug of the saved automation this draft edits; omit for a new recipe"`
	WorkbenchID int64  `json:"workbench_id,omitempty" jsonschema:"the workbench the recipe belongs to; omit for a personal recipe"`
	BuiltinID   string `json:"builtin_id,omitempty" jsonschema:"the built-in this draft edits"`
	// Folder is the editor chat's suggestion of the Inbox folder the saved
	// automation's artifacts go to. Placement, not part of the recipe: it is
	// cached with the draft for the editor's Changed row and never reaches
	// the evaluation or the approval hash.
	Folder *FolderSuggestion `json:"folder,omitempty" jsonschema:"only when the owner asked for an Inbox folder: the folder the saved automation's cards go to; pass it again on every later draft_automation call (the newest draft's folder is the one shown)"`
}

// DraftResult is draft_automation's result. Every slice is [] when empty,
// never null; DryRun is null only when the recipe does not parse.
type DraftResult struct {
	OK       bool          `json:"ok"`
	Errors   []string      `json:"errors"`
	Manifest DraftManifest `json:"manifest"`
	Widening []string      `json:"widening"`
	DryRun   *DraftDryRun  `json:"dry_run"`
}

// DraftManifest is what the draft declares. Trigger is a short text of the
// trigger: the cron expression, the button label, the event type, or
// "manual".
type DraftManifest struct {
	Name          string   `json:"name"`
	Slug          string   `json:"slug"`
	Scope         string   `json:"scope"`
	TriggerKind   string   `json:"trigger_kind"`
	Trigger       string   `json:"trigger"`
	Permissions   []string `json:"permissions"`
	Outputs       []string `json:"outputs"`
	BudgetTokens  int      `json:"budget_tokens"`
	BudgetMinutes int      `json:"budget_minutes"`
	ApprovalHash  string   `json:"approval_hash"`
}

// DraftDryRun is the in-memory dry run: its journal, its would-be outputs,
// the tokens it spent and how it ended (Status "refused" for an indexed
// unconfirmed recipe, automations.DryRunStopped at its first mcp() call, else
// the run status).
type DraftDryRun struct {
	Steps   []DraftStep   `json:"steps"`
	Outputs []DraftOutput `json:"outputs"`
	Tokens  int64         `json:"tokens"`
	Status  string        `json:"status"`
	Error   string        `json:"error"`
}

// DraftStep is one journal step; Args and Result are clipped by the journal
// (automations.StepClipBytes each).
type DraftStep struct {
	Seq        int    `json:"seq"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	Args       string `json:"args"`
	Result     string `json:"result"`
	Permission string `json:"permission"`
	Error      string `json:"error"`
	Tokens     int64  `json:"tokens"`
}

// DraftOutput is one output the run would have committed. Blocks is its
// canonical block document, JSON null when it has none (a markdown body;
// Body is then the markdown, else the blocks' plain text); Key a living
// artifact's key ("" for a feed output); ContentHash the card's content hash
// (blocks.ContentHash; "" for an output other than inbox); Actions the
// card's own buttons as automation_outputs.actions stores them (`[]` when
// none), so the Look preview draws the card as the Inbox will. Folder is the
// slug output.inbox({folder}) named ("" = none: the card follows its
// automation's route) and FolderTitle that folder's title, read at the dry
// run for the preview only ("" when no folder takes the slug: the run would
// show the card on its route and journal a line).
type DraftOutput struct {
	Kind        string          `json:"kind"`
	Title       string          `json:"title"`
	Body        string          `json:"body"`
	Priority    string          `json:"priority"`
	Blocks      json.RawMessage `json:"blocks"`
	Key         string          `json:"key"`
	ContentHash string          `json:"content_hash"`
	Actions     json.RawMessage `json:"actions"`
	Folder      string          `json:"folder"`
	FolderTitle string          `json:"folder_title"`
}

// noBlocks is DraftOutput.Blocks of an output without a block document.
var noBlocks = json.RawMessage("null")

// NewDraftAutomation is draft_automation (spec §11): validate a recipe the
// chat is writing, compute its widening, and dry-run it in memory. It writes
// nothing (AGENT-06): writes in the dry run answer {status:"dry_run"}, and the
// journal comes back in the result — clipped mail of list_emails/get_email
// steps included (D18, ask #272). A draft equal to an indexed unconfirmed
// recipe is not dry-run (D16, ask #271).
func NewDraftAutomation(d Deps) *tools.Tool {
	return &tools.Tool{
		Name: "draft_automation",
		Description: "Validate an automation recipe draft and dry-run it in memory before proposing save_automation. " +
			"Returns parse errors, the normalised manifest, the permissions the draft widens (pass slug when editing a " +
			"saved automation), and the dry run's steps, would-be outputs and tokens. Writes nothing: write tools, " +
			"state and outputs answer {status:\"dry_run\"}. Reads and llm() run for real; agent() and mcp() are never " +
			"called: agent() answers {status:\"dry_run\"}, and the first mcp() call ends the dry run with " +
			"status \"stopped\" (not a failure; dry-run the saved recipe from its card to see the rest).",
		InputSchema: draftSchema(),
		Access:      tools.AccessRead,
		// The dry run reads for real: its journal and outputs may quote any source.
		RawText:    tools.RawFilter,
		RawSources: tools.AllLocalSources(),
		Surfaces:   tools.AllChatSurfaces(),
		Execute: func(ctx context.Context, _ *db.DB, call tools.Call) (any, error) {
			return draft(ctx, d, call)
		},
	}
}

func draftSchema() *jsonschema.Schema {
	s, err := jsonschema.For[draftArgs](nil)
	if err != nil {
		panic("draft_automation schema: " + err.Error())
	}
	return s
}

// DraftTarget is what a draft edits: the saved automation's slug ("" = a
// new recipe), its workbench (0 = personal) or the built-in it overrides.
type DraftTarget struct {
	Slug        string
	WorkbenchID int64
	BuiltinID   string
}

// EvaluateDraft is draft_automation's evaluation for the owner's preview
// (`watchtower automations preview`, ask #445): validate text, compute its
// widening and dry-run it in memory with the draft bounds, writing nothing
// (AUTO-12). Unlike the chat tool it dry-runs an indexed unconfirmed recipe
// too: the D16 refusal guards the chat path only, and the CLI refuses
// under every agent marker before it gets here (AUTO-06). input is the
// start form's values for the dry run (the CLI's --input; nil = the form's
// defaults): values the draft's form refuses are the call's error, before
// any model call.
func EvaluateDraft(ctx context.Context, d Deps, text string, target DraftTarget, input json.RawMessage) (*DraftResult, error) {
	a := draftArgs{RecipeText: text, Slug: target.Slug, WorkbenchID: target.WorkbenchID, BuiltinID: target.BuiltinID}
	return evaluate(ctx, d, a, evalOptions{allowUnconfirmed: true, input: input})
}

// evalOptions tunes evaluate: the chat conversation whose read budget the
// dry run spends (READ-01; 0 = none), whether a draft equal to an indexed
// unconfirmed recipe may be dry-run — the zero value refuses it (D16, the
// chat path); only the owner's preview, EvaluateDraft, allows it — and the
// dry run's start-form values (nil = the defaults).
type evalOptions struct {
	conversation     int64
	allowUnconfirmed bool
	input            json.RawMessage
}

// draft runs evaluate and, on the editor surface, caches its result — or its
// error, so an older draft never stays the newest — for the Desktop's Draft
// panel (draftcache.go).
func draft(ctx context.Context, d Deps, call tools.Call) (*DraftResult, error) {
	var a draftArgs
	if err := json.Unmarshal(call.Args, &a); err != nil {
		return nil, &tools.ValidationError{Msg: "invalid arguments"}
	}
	folder, err := a.Folder.clean()
	if err != nil {
		return nil, err
	}
	res, err := evaluate(ctx, d, a, evalOptions{conversation: call.Binding.ConversationID})
	d.cacheDraft(call.Binding, a.RecipeText, folder, res, err)
	if err != nil {
		return nil, err
	}
	hideDryRun(d, call, res.DryRun)
	return res, nil
}

// hideDryRun drops from the dry run what the chat's model may not read: all the
// text the script produced, whose source is not known. The Draft panel keeps it
// (cacheDraft ran before): the owner reads it, not a model. A step's name and
// permission stay only when a tool or a primitive has them.
func hideDryRun(d Deps, call tools.Call, run *DraftDryRun) {
	if run == nil || len(call.HiddenSources()) == 0 || run.Status == dryRunRefused {
		return // a refused draft did not run; its error is a fixed text
	}
	call.HideRaw(&run.Error, "")
	reg := d.backends().Registry
	for i := range run.Steps {
		s := &run.Steps[i]
		for _, text := range []*string{&s.Args, &s.Result, &s.Error} {
			call.HideRaw(text, "")
		}
		if !automations.KnownStepName(s.Name, reg) {
			call.HideRaw(&s.Name, "")
		}
		if !automations.KnownStepPermission(s.Permission, reg) {
			call.HideRaw(&s.Permission, "")
		}
	}
	for i := range run.Outputs {
		o := &run.Outputs[i]
		for _, text := range []*string{&o.Title, &o.Body, &o.Key, &o.Folder} {
			call.HideRaw(text, "")
		}
		o.Blocks, o.Actions = noBlocks, json.RawMessage("[]")
	}
}

// evaluate validates a draft, computes its widening and dry-runs it; the dry
// run's reads spend opts.conversation's read budget (READ-01).
func evaluate(ctx context.Context, d Deps, a draftArgs, opts evalOptions) (*DraftResult, error) {
	if strings.TrimSpace(a.RecipeText) == "" {
		return nil, &tools.ValidationError{Msg: "recipe_text is required"}
	}
	if a.WorkbenchID < 0 {
		return nil, &tools.ValidationError{Msg: "workbench_id must be a workbench id"}
	}
	scope := automations.Scope{Kind: automations.ScopePersonal}
	if a.WorkbenchID > 0 {
		scope = automations.Scope{Kind: automations.ScopeWorkbench, WorkbenchID: a.WorkbenchID}
	}
	if a.BuiltinID != "" {
		if err := checkBuiltinDraft(a); err != nil {
			return nil, err
		}
		scope.BuiltinID, a.Slug = a.BuiltinID, a.BuiltinID
	}
	res := &DraftResult{
		Errors: []string{}, Widening: []string{},
		Manifest: DraftManifest{Slug: a.Slug, Scope: scope.String(), Permissions: []string{}, Outputs: []string{}},
	}
	slug := a.Slug
	if slug == "" {
		slug = draftSlug
	}
	r, err := automations.ParseRecipe(slug, []byte(a.RecipeText), scope)
	if err != nil {
		res.Errors = append(res.Errors, err.Error())
		return res, nil
	}
	m, err := automations.ParseManifest(r.Permissions, r.Outputs, r.Scope)
	if err != nil { // ParseRecipe validated the manifest already
		res.Errors = append(res.Errors, err.Error())
		return res, nil
	}
	switch {
	case opts.input == nil:
	case scope.BuiltinID == "" && r.Trigger.Kind == automations.TriggerSync: // a watch (custom_tracks slot)
		return nil, errors.New(automations.MsgWatchTakesNoInput)
	case len(r.Inputs) == 0:
		return nil, noStartForm(r.Name)
	}
	res.OK = true
	res.Manifest = manifestOf(r, m, a.Slug)
	if res.Widening, err = draftWidening(d.DB, scope, a.Slug, res.Manifest.Permissions); err != nil {
		return nil, err
	}
	if !opts.allowUnconfirmed {
		refused, err := isUnconfirmedRecipe(d.DB, scope, res.Manifest.ApprovalHash)
		if err != nil {
			return nil, err
		}
		if refused {
			res.DryRun = &DraftDryRun{Steps: []DraftStep{}, Outputs: []DraftOutput{}, Status: dryRunRefused, Error: msgUnconfirmedRecipe}
			return res, nil
		}
	}
	b := d.backends()
	if scope.BuiltinID != "" {
		if b.DefaultPrompt == nil {
			b.DefaultPrompt = builtin.DefaultPromptFunc // builtin.defaultPrompt(name) in the dry run
		}
		b.Primitives = withReadPrimitives(b.Primitives, d.DB) // a dry run calls the read primitives
	}
	rep, err := automations.DryRunInMemory(ctx, b, r, automations.DryRunOptions{
		Budget: draftBudget(r.Budget), ConversationID: opts.conversation, Input: opts.input,
	})
	var inputErr *automations.InputError
	if errors.As(err, &inputErr) {
		return nil, inputErr // the values the form refuses, worded as `automations run` words them
	}
	if err != nil {
		return nil, fmt.Errorf("draft_automation: %w", err)
	}
	if res.DryRun, err = dryRunOf(ctx, d.DB, rep); err != nil {
		return nil, err
	}
	return res, nil
}

// noStartForm refuses start-form values for a draft without a form, worded
// as `automations run` refuses them ("<Name> has no start form").
func noStartForm(name string) error {
	if name == "" {
		name = "this automation"
	}
	return fmt.Errorf("%s has no start form", name)
}

// draftBudget bounds a draft's dry run by the recipe's budget and
// draftMaxTokens / draftMaxMinutes, whichever is lower.
func draftBudget(recipe automations.Budget) automations.Budget {
	return automations.Budget{Tokens: min(recipe.Tokens, draftMaxTokens), Minutes: min(recipe.Minutes, draftMaxMinutes)}
}

func manifestOf(r *automations.Recipe, m *automations.Manifest, slug string) DraftManifest {
	return DraftManifest{
		Name: r.Name, Slug: slug, Scope: r.Scope.String(),
		TriggerKind: string(r.Trigger.Kind), Trigger: triggerText(r.Trigger),
		Permissions: nonNil(m.Normalized()), Outputs: nonNil(m.Outputs()),
		BudgetTokens: r.Budget.Tokens, BudgetMinutes: r.Budget.Minutes,
		ApprovalHash: automations.ApprovalHash(r),
	}
}

func triggerText(t automations.Trigger) string {
	switch {
	case t.Kind == automations.TriggerSchedule:
		return t.Schedule
	case t.Kind == automations.TriggerButton && t.Button != nil:
		return t.Button.Label
	case t.Kind == automations.TriggerEvent && t.Event != nil:
		return t.Event.Type
	}
	return string(t.Kind)
}

// checkBuiltinDraft refuses a built-in draft that names no known built-in,
// a workbench, or another slug.
func checkBuiltinDraft(a draftArgs) error {
	switch _, ok := builtin.Lookup(a.BuiltinID); {
	case !ok:
		return &tools.ValidationError{Msg: fmt.Sprintf("there is no built-in %q", a.BuiltinID)}
	case a.WorkbenchID != 0:
		return &tools.ValidationError{Msg: "a built-in is personal: omit workbench_id"}
	case a.Slug != "" && a.Slug != a.BuiltinID:
		return &tools.ValidationError{Msg: "a built-in's slug is its builtin_id: omit slug"}
	}
	return nil
}

// draftWidening is widening, over the built-in's row for a built-in draft
// (its confirmed text: the shipped one, or the owner's confirmed copy).
func draftWidening(d *db.DB, scope automations.Scope, slug string, perms []string) ([]string, error) {
	if scope.BuiltinID == "" {
		return widening(d, scope, slug, perms)
	}
	saved, err := d.GetBuiltinAutomation(scope.BuiltinID)
	if errors.Is(err, db.ErrAutomationNotFound) {
		return automations.Covers(nil, perms), nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading built-in %s: %w", scope.BuiltinID, err)
	}
	return wideningFrom(d, saved, perms)
}

// widening is what perms add over the permissions the owner last confirmed
// for the saved automation at (scope, slug) (R-P3-1,
// automations.ConfirmedRecipe) — never over an unconfirmed edit's. With no
// slug, no saved (or only a removed) automation there, one never confirmed,
// or one whose confirmed text is unknown, a draft widens from nothing: every
// permission.
func widening(d *db.DB, scope automations.Scope, slug string, perms []string) ([]string, error) {
	if slug == "" {
		return automations.Covers(nil, perms), nil
	}
	saved, err := d.GetAutomationBySlug(string(scope.Kind), scope.WorkbenchID, slug)
	if errors.Is(err, db.ErrAutomationNotFound) {
		return automations.Covers(nil, perms), nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading the saved automation %s: %w", slug, err)
	}
	if saved.RemovedAt != nil {
		return automations.Covers(nil, perms), nil
	}
	return wideningFrom(d, saved, perms)
}

// wideningFrom is what perms add over the permissions the owner last
// confirmed for saved (every permission when that text is unknown).
func wideningFrom(d *db.DB, saved *db.Automation, perms []string) ([]string, error) {
	confirmed, err := automations.ConfirmedRecipe(d, saved)
	if err != nil {
		return nil, fmt.Errorf("reading the confirmed text of automation %d: %w", saved.ID, err)
	}
	if confirmed == nil {
		return automations.Covers(nil, perms), nil
	}
	m, err := automations.ParseManifest(confirmed.Permissions, confirmed.Outputs, confirmed.Scope)
	if err != nil { // ParseRecipe validated the manifest already
		return nil, fmt.Errorf("automation %d confirmed manifest: %w", saved.ID, err)
	}
	return automations.Covers(m.Normalized(), perms), nil
}

// isUnconfirmedRecipe reports whether hash is the approval hash of an
// indexed, not removed automation of scope the owner has not confirmed
// (D16). The hash covers the scope, so other scopes cannot match.
func isUnconfirmedRecipe(d *db.DB, scope automations.Scope, hash string) (bool, error) {
	rows, err := d.ListAutomations(db.AutomationFilter{Scope: string(scope.Kind), ProjectID: scope.WorkbenchID})
	if err != nil {
		return false, fmt.Errorf("draft_automation: %w", err)
	}
	for _, a := range rows {
		if a.RemovedAt == nil && a.ApprovalHash == hash && a.ConfirmedHash != a.ApprovalHash {
			return true, nil
		}
	}
	return false, nil
}

func dryRunOf(ctx context.Context, d *db.DB, rep *automations.DryRunReport) (*DraftDryRun, error) {
	out := &DraftDryRun{
		Steps: make([]DraftStep, 0, len(rep.Steps)), Outputs: make([]DraftOutput, 0, len(rep.Outputs)),
		Tokens: rep.InputTokens + rep.OutputTokens, Status: rep.Status, Error: rep.Error,
	}
	for _, s := range rep.Steps {
		out.Steps = append(out.Steps, DraftStep{
			Seq: s.Seq, Kind: s.Kind, Name: s.Name, Status: s.Status, Args: s.ArgsJSON, Result: automations.ShownStepResult(s),
			Permission: s.Permission, Error: s.Error, Tokens: s.InputTokens + s.OutputTokens,
		})
	}
	for _, o := range rep.Outputs {
		doc := noBlocks
		if o.BlocksJSON != "" {
			doc = json.RawMessage(o.BlocksJSON)
		}
		actions := o.Actions
		if actions == nil {
			actions = []db.InboxAction{}
		}
		actionsJSON, err := json.Marshal(actions) // the form CommitAutomationRun stores
		if err != nil {
			return nil, fmt.Errorf("draft_automation: encoding output %d's actions: %w", len(out.Outputs), err)
		}
		var folderTitle string
		if o.FolderSlug != "" {
			// A draft has no automation id: Needs approval never takes the slug here.
			if _, folderTitle, _, err = d.InboxFolderForOutput(ctx, 0, o.FolderSlug); err != nil {
				return nil, fmt.Errorf("draft_automation: %w", err)
			}
		}
		out.Outputs = append(out.Outputs, DraftOutput{
			Kind: o.Kind, Title: o.Title, Body: o.Body, Priority: o.Priority,
			Blocks: doc, Key: o.OutputKey, ContentHash: o.ContentHash, Actions: actionsJSON,
			Folder: o.FolderSlug, FolderTitle: folderTitle,
		})
	}
	return out, nil
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// withReadPrimitives is prims plus every read primitive it lacks
// (builtin.ReadPrimitives over database), in a new map.
func withReadPrimitives(prims map[string]automations.PrimitiveFunc, database *db.DB) map[string]automations.PrimitiveFunc {
	out := maps.Clone(prims)
	if out == nil {
		out = map[string]automations.PrimitiveFunc{}
	}
	for name, fn := range builtin.ReadPrimitives(database, time.Now) {
		if out[name] == nil {
			out[name] = fn
		}
	}
	return out
}
