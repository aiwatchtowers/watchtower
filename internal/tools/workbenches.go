package tools

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"

	"watchtower/internal/db"
	"watchtower/internal/devpack"
	"watchtower/internal/workbenchfiles"
	"watchtower/internal/workbenchmethod"
)

// WorkbenchSurface is the registry surface of `watchtower mcp --workbench N`.
// Every workbench tool is visible there. The value is the pre-rename
// "project": it is persisted as agent_actions.surface (spec 2026-10-02 A1).
const WorkbenchSurface = "project"

// workbenchSurfaces are the surfaces of a workbench tool a chat may call too
// (spec 2026-12-03-chat-workbench-parity-design §1, D1): the workbench and
// every chat. In a chat it is a proposal like any chat write (never
// DirectApply) and names its workbench by the chat's binding or by its
// workbench_id argument (AcceptsWorkbenchArg).
var workbenchSurfaces = append([]string{WorkbenchSurface}, AllChatSurfaces()...)

// sessionToolSurfaces are the surfaces of a workbench tool that acts for the
// calling terminal session (finish_session, record_decision, start_session, send_to_session,
// …): it refuses any caller without one, so no chat is offered it.
var sessionToolSurfaces = []string{WorkbenchSurface}

// maxBatchTargets caps one create_targets call — a whole plan, not a backlog.
const maxBatchTargets = 100

// WorkbenchDeps is what the workbench tools need from their process.
type WorkbenchDeps struct {
	// Files stores the images attached to targets.
	Files workbenchfiles.Store
	// LaunchSpecReview starts a spec review's reviewer; nil = none.
	LaunchSpecReview SpecReviewLauncher
	// WakeWatchman asks the daemon to run the Watchman twin now, after a
	// wait point queued its item; nil = no wake (the daemon's cycle scan).
	WakeWatchman func()
	// Sessions reaches the session host, the daemon and the CLI for agent
	// messages and sub-sessions.
	Sessions SessionDeps
	// OwnerTurns reads the owner's messages of a session for
	// record_decision's owner_quote; nil = an owner_quote is refused.
	OwnerTurns OwnerTurnsFunc
	// CacheFolders is the worktree cleanup's cache folder rules for
	// set_cache_folder; incomplete = every call refused.
	CacheFolders CacheFolderRules
	// PlanHolds holds the targets a create_targets call made, and the others
	// of their goal, on the tasks their plan names
	// (watchmanact.SetPlanHoldsOver). It runs after the commit and its error
	// is only logged; nil = none.
	PlanHolds func(ctx context.Context, d *db.DB, created []int64) error
}

// WorkbenchTools returns every workbench tool (surface "project"), in the order
// buildToolRegistry registers them.
func WorkbenchTools(deps WorkbenchDeps) []*Tool {
	return workbenchTools(deps, processTerminalSession)
}

// workbenchTools is WorkbenchTools with the terminal session env read through
// sessionEnv — tests inject their own.
func workbenchTools(deps WorkbenchDeps, sessionEnv func() string) []*Tool {
	files, wake, sessions := deps.Files, deps.WakeWatchman, deps.Sessions
	ts := []*Tool{
		NewWorkbenchInfo(), NewWorkbenchBoard(), NewUpdateWorkbench(),
		NewAddWorkbenchSource(), NewRemoveWorkbenchSource(),
		NewCreateTargets(files, sessionEnv, deps.PlanHolds), NewUpdateTarget(files, sessionEnv),
		NewListComments(), NewAddComment(sessionEnv), NewResolveComment(sessionEnv),
		NewAskOwner(sessionEnv, deps.LaunchSpecReview, wake), NewGetAsk(), NewGetReview(), NewGetSpecReview(),
		NewAnnotateChanges(sessionEnv), NewReplyReviewComment(), NewAnswerReviewQuestion(sessionEnv),
		NewListAsks(sessionEnv), NewWithdrawAsk(),
		NewFinishSession(sessionEnv, wake, sessions), NewRecordDecision(sessionEnv, deps.OwnerTurns), NewSetSessionTarget(sessionEnv),
		NewSendToSession(sessionEnv, sessions), NewStartSession(sessionEnv, sessions), NewListSessions(sessionEnv, sessions),
		NewSuggestWorkbenchFolder(sessionEnv), NewSetCacheFolder(deps.CacheFolders), NewClaim(sessionEnv),
		NewPostToChannel(sessionEnv), NewReadChannel(sessionEnv),
	}
	for _, t := range ts {
		t.needsWorkbench = true
		if !slices.Equal(t.Surfaces, sessionToolSurfaces) {
			acceptWorkbenchArg(t)
		}
	}
	return ts
}

// NeedsWorkbench marks a tool another package builds as working only in the
// binding's workbench, and returns it: a chat with none is not offered it
// (ListFor).
func NeedsWorkbench(t *Tool) *Tool {
	t.needsWorkbench = true
	return t
}

// workbenchIDArg is the optional argument naming the workbench a chat's
// workbench tool call acts in (AcceptsWorkbenchArg).
const workbenchIDArg = "workbench_id"

// RequireWorkbench marks t, a tool built outside WorkbenchTools, as working
// only in a workbench: a binding with none is not offered it (ListFor).
func RequireWorkbench(t *Tool) *Tool {
	t.needsWorkbench = true
	return t
}

// acceptWorkbenchArg marks t as taking the workbench_id argument and adds it
// to t's schema; the registry resolves, checks and strips it before the
// tool's own Validate sees the args (workbenchArgOf).
func acceptWorkbenchArg(t *Tool) {
	t.AcceptsWorkbenchArg = true
	if chat := chatWording.Replace(t.Description); chat != t.Description {
		t.chatDescription = chat
	}
	if t.InputSchema.Properties == nil {
		t.InputSchema.Properties = map[string]*jsonschema.Schema{}
	}
	t.InputSchema.Properties[workbenchIDArg] = &jsonschema.Schema{
		Type: "integer", Minimum: jsonschema.Ptr(1.0),
		Description: "The workbench id (list_workbenches); omit it in a workbench session or a chat bound to a workbench.",
	}
	// Last: the chat copy carries workbench_id too.
	t.chatSchema = chatSchemaOf(t.InputSchema)
}

// chatWording turns a workbench tool's session wording into a chat's: in a
// chat a write is a proposal the owner approves, and there is no terminal
// session for an answer to reach or a folder to default to.
var chatWording = strings.NewReplacer(
	"Applied immediately.", "In a chat this records a proposal the owner approves on its card; when the owner "+
		"pre-approved this tool on this surface it applies at once and the receipt says \"applied\".",
	"Returns at once with the ask id — do not wait: the answer reaches this session as a typed line; read it with get_ask.",
	"The ask is filed once the owner approves the card; read its answer later with get_ask.",
	" (folder; default this session's)", " (folder)",
	"; a branch or pr set without it takes this session's folder)", ")",
)

// chatParamWording is chatWording for parameter descriptions: a chat has
// no terminal session whose folder a write could default to.
var chatParamWording = strings.NewReplacer(
	"; default with a branch or pr: this session's folder", "; omitted, a new target gets the home folder",
	"; setting a branch or pr without it stores this session's folder", "; omitted, the target keeps its folder",
)

// chatSchemaOf is s as a chat lists it: a copy whose parameter descriptions
// read chatParamWording, nested properties and array items included; nil
// when no description changes. s itself (what calls are validated against)
// is never modified.
func chatSchemaOf(s *jsonschema.Schema) *jsonschema.Schema {
	if s == nil {
		return nil
	}
	var out *jsonschema.Schema
	edit := func() *jsonschema.Schema {
		if out == nil {
			c := *s
			out = &c
		}
		return out
	}
	if d := chatParamWording.Replace(s.Description); d != s.Description {
		edit().Description = d
	}
	if items := chatSchemaOf(s.Items); items != nil {
		edit().Items = items
	}
	var props map[string]*jsonschema.Schema
	for name, p := range s.Properties {
		if chat := chatSchemaOf(p); chat != nil {
			if props == nil {
				props = maps.Clone(s.Properties)
			}
			props[name] = chat
		}
	}
	if props != nil {
		edit().Properties = props
	}
	return out
}

// targetInWorkbench loads a target and fails unless it belongs to workbenchID —
// a target of another workbench, of no workbench, or a missing one all read as
// "not in this workbench" (wrapping db.ErrNotInWorkbench), never as a different
// error that would confirm it exists.
func targetInWorkbench(d *db.DB, workbenchID, targetID int64) (*db.Target, error) {
	notHere := notInWorkbench("target", targetID)
	if workbenchID <= 0 || targetID <= 0 {
		return nil, notHere
	}
	t, err := d.GetTargetByID(int(targetID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, notHere
	}
	if err != nil {
		return nil, fmt.Errorf("loading target %d: %w", targetID, err)
	}
	if t.WorkbenchID.Int64 != workbenchID {
		return nil, notHere
	}
	return t, nil
}

// notInWorkbench is the model-facing refusal for a row outside the bound
// workbench; it wraps db.ErrNotInWorkbench.
func notInWorkbench(noun string, id int64) error {
	return &ValidationError{Msg: fmt.Sprintf("%s %d is not in this workbench", noun, id), Err: db.ErrNotInWorkbench}
}

// workbenchScope is the Scope of a workbench tool that touches no existing row:
// the binding must name a live workbench.
func workbenchScope(ctx context.Context, d *db.DB, _ json.RawMessage, b Binding) error {
	_, err := workbenchOf(ctx, d, b)
	return err
}

// requireText checks s, trimmed, is non-empty and at most limit runes. The
// tool's Execute stores that trimmed value.
func requireText(field, s string, limit int) error {
	s = strings.TrimSpace(s)
	switch {
	case s == "":
		return &ValidationError{Msg: field + " is required"}
	case len([]rune(s)) > limit:
		return &ValidationError{Msg: fmt.Sprintf("%s must be at most %d characters", field, limit)}
	}
	return nil
}

type emptyArgs struct{}

// ---- workbench_info ----------------------------------------------------

type sourceView struct {
	ID    int64  `json:"id"`
	Kind  string `json:"kind"`
	Ref   string `json:"ref"`
	Label string `json:"label,omitempty"`
}

// methodologyView is the effective methodology and where each value comes
// from (default, personal or file); Error names why the settings could not
// be read, and the built-in defaults are shown then.
type methodologyView struct {
	Preset      string             `json:"preset"`
	AskGuard    string             `json:"ask_guard"`
	FinishCheck string             `json:"finish_check"`
	Sources     methodologySources `json:"sources"`
	Error       string             `json:"error,omitempty"`
}

type methodologySources struct {
	Preset      string `json:"preset"`
	AskGuard    string `json:"ask_guard"`
	FinishCheck string `json:"finish_check"`
}

func methodologyOf(e workbenchmethod.Effective) methodologyView {
	v := methodologyView{Preset: e.Preset, AskGuard: e.AskGuard, FinishCheck: e.FinishCheck,
		Sources: methodologySources{Preset: string(e.Sources.Preset), AskGuard: string(e.Sources.AskGuard),
			FinishCheck: string(e.Sources.FinishCheck)}}
	if e.Err != nil {
		v.Error = "reading the methodology: " + e.Err.Error()
	}
	return v
}

type workbenchInfoView struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Folder      string `json:"folder"`
	Description string `json:"description"`
	// BoardLanguageRule is the sentence the agent follows (BoardLanguageLine).
	BoardLanguageRule string         `json:"board_language_rule"`
	Sources           []sourceView   `json:"sources"`
	Targets           map[string]int `json:"targets_by_status"` // the whole board, archived targets included
	Archived          int            `json:"archived"`          // archived targets (PROJ-15)
	NewComments       int            `json:"comments_new_for_agent"`
	// Methodology is what this workbench's sessions run under (spec
	// 2026-10-15 §8), read-only: no tool changes the agent's own checks.
	Methodology methodologyView `json:"methodology"`
	// Columns and HiddenStatuses are the owner's board columns (PROJ-19),
	// left out when the board defines none and hides nothing.
	Columns        []db.BoardColumn `json:"columns,omitempty"`
	HiddenStatuses []string         `json:"hidden_statuses,omitempty"`
	// Folders are the bench's folders by position (spec 2026-11-18 §5); never
	// null.
	Folders []folderView `json:"folders"`
}

// folderView is one bench folder: its stored name (what start_session,
// create_targets and update_target take), its path, whether it is the home
// folder and whether Watchtower's install for this workbench is in it.
type folderView struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	Home      bool   `json:"home"`
	Installed bool   `json:"installed"`
}

// NewWorkbenchInfo describes the bound workbench: what it is, its sources and
// how much is on its board.
func NewWorkbenchInfo() *Tool {
	return &Tool{
		Name: WorkbenchInfoTool,
		Description: "Describe this workbench: name, folder, description (empty = not set up yet), board language, " +
			"sources, target counts by status (whole board), the archived count, owner comments waiting for you, " +
			"the methodology (preset, ask guard, finish check and where each comes from; only the owner changes " +
			"it), the owner's board columns (columns, each with when a card goes there) and statuses turned off " +
			"(hidden_statuses), and the bench's folders (name, path, home or not, Watchtower installed or not; " +
			"start_session takes a name).",
		InputSchema: mustSchema[emptyArgs](WorkbenchInfoTool),
		Access:      AccessRead,
		Surfaces:    workbenchSurfaces,
		Execute: func(ctx context.Context, d *db.DB, call Call) (any, error) {
			p, err := workbenchOf(ctx, d, call.Binding)
			if err != nil {
				return nil, err
			}
			return buildWorkbenchInfo(ctx, d, p)
		},
	}
}

func buildWorkbenchInfo(ctx context.Context, d *db.DB, p *db.Workbench) (*workbenchInfoView, error) {
	sources, err := d.ListWorkbenchSources(p.ID)
	if err != nil {
		return nil, fmt.Errorf("listing sources: %w", err)
	}
	board, err := d.GetWorkbenchBoard(p.ID)
	if err != nil {
		return nil, fmt.Errorf("loading board: %w", err)
	}
	fresh, err := d.ListWorkbenchComments(db.WorkbenchCommentFilter{WorkbenchID: p.ID, NewForAgent: true})
	if err != nil {
		return nil, fmt.Errorf("listing comments: %w", err)
	}
	v := &workbenchInfoView{
		ID: p.ID, Name: p.Name, Folder: p.FolderPath, Description: p.Description,
		BoardLanguageRule: BoardLanguageLine, Sources: make([]sourceView, 0, len(sources)),
		Targets: map[string]int{}, Archived: db.CountArchived(board), NewComments: len(fresh),
		// An unreadable setting shows the defaults the hooks then run under.
		Methodology: methodologyOf(workbenchmethod.Resolve(d, p.ID, p.FolderPath)),
	}
	for _, s := range sources {
		v.Sources = append(v.Sources, sourceView{ID: s.ID, Kind: s.Kind, Ref: s.Ref, Label: s.Label})
	}
	countStatuses(board, v.Targets)
	columns, err := d.GetBoardColumns(p.ID)
	if err != nil {
		return nil, fmt.Errorf("reading board columns: %w", err)
	}
	v.Columns, v.HiddenStatuses = columns.Columns, columns.Hidden // empty ones are left out
	if v.Folders, err = benchFolders(ctx, d, p); err != nil {
		return nil, err
	}
	return v, nil
}

// benchFolders is workbench p's folders on the bench, by position; never
// nil. Unreadable install settings read as not installed.
func benchFolders(ctx context.Context, d *db.DB, p *db.Workbench) ([]folderView, error) {
	folders, err := d.WorkbenchFolders(ctx, p.ID, false)
	if err != nil {
		return nil, fmt.Errorf("listing folders: %w", err)
	}
	out := make([]folderView, 0, len(folders))
	for _, f := range folders {
		installed, _ := devpack.HasCoreStateHooks(f.FolderPath, p.ID)
		out = append(out, folderView{Name: f.Name, Path: f.FolderPath,
			Home: strings.EqualFold(f.FolderPath, p.FolderPath), Installed: installed})
	}
	return out, nil
}

func countStatuses(nodes []db.BoardNode, into map[string]int) {
	for _, n := range nodes {
		into[n.Target.Status]++
		countStatuses(n.Children, into)
	}
}

// ---- update_workbench --------------------------------------------------

type updateWorkbenchArgs struct {
	Description string `json:"description" jsonschema:"what the workbench is, a few sentences; replaces the current description"`
	Reason      string `json:"reason" jsonschema:"one sentence: why you make this change"`
}

// NewUpdateWorkbench sets the bound workbench's description.
func NewUpdateWorkbench() *Tool {
	return &Tool{
		Name:        UpdateWorkbenchTool,
		Description: "Set this workbench's description (what it is, a few sentences). Applied immediately.",
		InputSchema: mustSchema[updateWorkbenchArgs](UpdateWorkbenchTool),
		Access:      AccessWrite,
		Surfaces:    workbenchSurfaces,
		Validate: func(_ context.Context, _ *db.DB, raw json.RawMessage) error {
			var a updateWorkbenchArgs
			if err := decodeStrict(raw, &a); err != nil {
				return err
			}
			return requireText("description", a.Description, 4000)
		},
		Scope: workbenchScope,
		Execute: func(_ context.Context, d *db.DB, call Call) (any, error) {
			var a updateWorkbenchArgs
			if err := json.Unmarshal(call.Args, &a); err != nil {
				return nil, fmt.Errorf("decoding update_workbench args: %w", err)
			}
			if err := d.UpdateWorkbenchDescription(call.Binding.WorkbenchID, a.Description); err != nil {
				return nil, fmt.Errorf("updating workbench: %w", err)
			}
			// "project_id" stays: this result is persisted in
			// agent_actions.result_json (spec 2026-10-02 A1).
			return map[string]any{"project_id": call.Binding.WorkbenchID}, nil
		},
	}
}

// BoardLanguageLine is the one line every session reads (workbench brief,
// workbench_info) to know which language the board is written in: always the
// session's (board item #153 retired the per-workbench override; the
// projects.board_language column is no longer read).
const BoardLanguageLine = "Board language: follow the session language (write targets, intents and comments in the language the owner uses with you)."

// ---- add_workbench_source / remove_workbench_source ---------------------

type addWorkbenchSourceArgs struct {
	Kind   string `json:"kind" jsonschema:"slack_channel | jira_project | confluence_space | person | link"`
	Ref    string `json:"ref" jsonschema:"channel id or name, Jira project key, space key, person email or URL"`
	Label  string `json:"label,omitempty" jsonschema:"short human label"`
	Reason string `json:"reason" jsonschema:"one sentence: why this source belongs to the workbench"`
}

// NewAddWorkbenchSource records a source (channel, Jira project, space, person,
// link) as belonging to the bound workbench. Idempotent on (kind, ref).
func NewAddWorkbenchSource() *Tool {
	return &Tool{
		Name: AddWorkbenchSourceTool,
		Description: "Record a source that belongs to this workbench (a Slack channel, Jira project, Confluence " +
			"space, person or link); add only sources the workbench's docs clearly name. Applied immediately.",
		InputSchema: mustSchema[addWorkbenchSourceArgs](AddWorkbenchSourceTool),
		Access:      AccessWrite,
		Surfaces:    workbenchSurfaces,
		Validate: func(_ context.Context, _ *db.DB, raw json.RawMessage) error {
			var a addWorkbenchSourceArgs
			if err := decodeStrict(raw, &a); err != nil {
				return err
			}
			if a.Kind == "" {
				return &ValidationError{Msg: "kind is required"}
			}
			if err := validateEnum("kind", a.Kind, "slack_channel", "jira_project", "confluence_space", "person", "link"); err != nil {
				return err
			}
			return requireText("ref", a.Ref, 500)
		},
		Scope: workbenchScope,
		Execute: func(_ context.Context, d *db.DB, call Call) (any, error) {
			var a addWorkbenchSourceArgs
			if err := json.Unmarshal(call.Args, &a); err != nil {
				return nil, fmt.Errorf("decoding add_workbench_source args: %w", err)
			}
			id, err := d.AddWorkbenchSource(db.WorkbenchSource{
				WorkbenchID: call.Binding.WorkbenchID, Kind: a.Kind,
				Ref: strings.TrimSpace(a.Ref), Label: strings.TrimSpace(a.Label),
			})
			if err != nil {
				return nil, fmt.Errorf("adding source: %w", err)
			}
			return map[string]any{"source_id": id}, nil
		},
	}
}

type removeWorkbenchSourceArgs struct {
	SourceID int64  `json:"source_id" jsonschema:"the source id from workbench_info"`
	Reason   string `json:"reason" jsonschema:"one sentence: why the source no longer belongs"`
}

// NewRemoveWorkbenchSource drops one of the bound workbench's sources.
func NewRemoveWorkbenchSource() *Tool {
	return &Tool{
		Name:        RemoveWorkbenchSourceTool,
		Description: "Remove a source from this workbench (id from workbench_info). Applied immediately.",
		InputSchema: mustSchema[removeWorkbenchSourceArgs](RemoveWorkbenchSourceTool),
		Access:      AccessWrite,
		Surfaces:    workbenchSurfaces,
		Validate: func(_ context.Context, _ *db.DB, raw json.RawMessage) error {
			var a removeWorkbenchSourceArgs
			return decodeStrict(raw, &a)
		},
		Scope: func(_ context.Context, d *db.DB, raw json.RawMessage, b Binding) error {
			var a removeWorkbenchSourceArgs
			if err := json.Unmarshal(raw, &a); err != nil {
				return &ValidationError{Msg: "invalid arguments"}
			}
			return sourceInWorkbench(d, b.WorkbenchID, a.SourceID)
		},
		Execute: func(_ context.Context, d *db.DB, call Call) (any, error) {
			var a removeWorkbenchSourceArgs
			if err := json.Unmarshal(call.Args, &a); err != nil {
				return nil, fmt.Errorf("decoding remove_workbench_source args: %w", err)
			}
			if err := d.RemoveWorkbenchSource(call.Binding.WorkbenchID, a.SourceID); err != nil {
				return nil, fmt.Errorf("removing source: %w", err)
			}
			return map[string]any{"source_id": a.SourceID, "removed": true}, nil
		},
	}
}

func sourceInWorkbench(d *db.DB, workbenchID, sourceID int64) error {
	sources, err := d.ListWorkbenchSources(workbenchID)
	if err != nil {
		return fmt.Errorf("listing sources: %w", err)
	}
	for _, s := range sources {
		if s.ID == sourceID {
			return nil
		}
	}
	return notInWorkbench("source", sourceID)
}
