package inboxtune

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"

	"watchtower/internal/db"
	"watchtower/internal/inboxfolders"
	"watchtower/internal/tools"
)

// routeToolName is the tool and the agent_actions.tool of an Inbox route
// proposal (the spec's inbox_route action; agent_actions has no kind
// column).
const routeToolName = "propose_inbox_route"

// routeInput is what the model passes. The schema built from it is closed,
// so a model cannot pass the fields Normalize pins.
type routeInput struct {
	AutomationID   int64  `json:"automation_id" jsonschema:"the automation whose cards move"`
	FolderID       *int64 `json:"folder_id,omitempty" jsonschema:"an existing folder's id (from list_inbox_folders or inbox_overview); or new_folder_title"`
	NewFolderTitle string `json:"new_folder_title,omitempty" jsonschema:"the title of a new folder at the Inbox root to create and route to; or folder_id"`
	Reason         string `json:"reason" jsonschema:"why this route, grounded in the Inbox figures"`
}

// routeArgs are the stored args: the input plus what Normalize pins when the
// proposal is made, so the owner approves exactly this and Execute re-derives
// nothing. ExpectRevision is the folder tree's revision the checks read;
// PastCards, AutomationName and FolderTitle are the card's text.
type routeArgs struct {
	routeInput
	ExpectRevision int64  `json:"expect_revision"`
	PastCards      int    `json:"past_cards"`
	AutomationName string `json:"automation_name"`
	FolderTitle    string `json:"folder_title"`
}

// routeResult is an applied route: the folder and the tree's new revision.
type routeResult struct {
	Revision    int64  `json:"revision"`
	FolderID    int64  `json:"folder_id"`
	FolderTitle string `json:"folder_title"`
	Created     bool   `json:"created"`
}

// RouteTool is propose_inbox_route (FOLDER-02): the inbox Tune chat's
// proposal to send an automation's cards to a folder. The call writes one
// pending agent_actions row and nothing else; the route is written only by
// Apply after the owner's Approve, in the applying process, through
// inboxfolders.Store.Route with the revision the proposal pinned — the same
// compare-and-set as `watchtower inbox folders route`, which stays refused
// under an agent's markers. AlwaysAsk: no trust level ever runs it.
//
// Writers of inbox_folder_routes and inbox_folder_state, and who wins: the
// `inbox folders` CLI (the Desktop's folder menu runs it), this tool's
// apply, the built-in indexer's route seed (db.SeedInboxFolderRoute, a
// missing row only) and a folder delete moving routes up all bump the
// revision in one BEGIN IMMEDIATE transaction; an automation's deletion
// cascades its route row away without a bump. The CLI and this apply
// compare the revision first, so the first commit wins and a stale approve
// fails with the conflict copy, writing nothing. A failed route is never
// retried: the card's Retry is a new proposal, which reads the menu again.
func RouteTool() *tools.Tool {
	return &tools.Tool{
		Name: routeToolName,
		Description: "Propose sending an automation's Inbox cards to a folder: an existing one (folder_id) or a new " +
			"one at the Inbox root (new_folder_title), exactly one of them. Its open past cards move too, except " +
			"those its recipe placed in a folder itself. This only records a proposal: nothing moves until the " +
			"owner approves it on its card. Needs approval holds only its own approvals.",
		InputSchema: routeSchema(),
		Access:      tools.AccessWrite,
		AlwaysAsk:   true,
		Surfaces:    []string{tools.SurfaceInboxTuning},
		// The checks that read the menu run once, in Normalize, against the
		// same tree whose revision they pin.
		Validate: func(_ context.Context, _ *db.DB, raw json.RawMessage) error {
			_, err := decodeRoute(raw)
			return err
		},
		Normalize: func(ctx context.Context, d *db.DB, raw json.RawMessage) (json.RawMessage, error) {
			a, err := resolveRoute(ctx, d, raw)
			if err != nil {
				return nil, err
			}
			return json.Marshal(a)
		},
		Execute: executeRoute,
	}
}

func routeSchema() *jsonschema.Schema {
	schema, err := jsonschema.For[routeInput](nil)
	if err != nil {
		panic(routeToolName + " schema: " + err.Error())
	}
	return schema
}

func invalid(format string, args ...any) error {
	return &tools.ValidationError{Msg: fmt.Sprintf(format, args...)}
}

// decodeRoute reads the model's arguments: exactly one target.
func decodeRoute(raw json.RawMessage) (routeInput, error) {
	var in routeInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return routeInput{}, invalid("invalid arguments: %v", err)
	}
	in.NewFolderTitle = strings.TrimSpace(in.NewFolderTitle)
	if (in.FolderID != nil) == (in.NewFolderTitle != "") {
		return routeInput{}, invalid("name either folder_id or new_folder_title, exactly one of them")
	}
	return in, nil
}

// resolveRoute checks a call against the menu as it is now and returns the
// args to store, with the tree's revision those checks read.
func resolveRoute(ctx context.Context, d *db.DB, raw json.RawMessage) (routeArgs, error) {
	in, err := decodeRoute(raw)
	if err != nil {
		return routeArgs{}, err
	}
	name, builtinID, err := automationOf(ctx, d, in.AutomationID)
	if errors.Is(err, sql.ErrNoRows) {
		return routeArgs{}, invalid("no automation %d", in.AutomationID)
	}
	if err != nil {
		return routeArgs{}, err
	}
	if builtinID == "needs-approval" {
		return routeArgs{}, invalid("%v", inboxfolders.ErrApprovalsRouteFixed)
	}
	tree, err := inboxfolders.NewStore(d).List(ctx)
	if err != nil {
		return routeArgs{}, fmt.Errorf("reading the Inbox folders: %w", err)
	}
	a := routeArgs{routeInput: in, ExpectRevision: tree.Revision, AutomationName: name}
	if in.FolderID != nil {
		if a.FolderTitle, err = existingTarget(tree, *in.FolderID, in.AutomationID); err != nil {
			return routeArgs{}, err
		}
	} else {
		if a.FolderTitle, err = newTarget(tree, in.NewFolderTitle); err != nil {
			return routeArgs{}, err
		}
		a.NewFolderTitle = a.FolderTitle
	}
	if err := d.QueryRowContext(ctx, `SELECT COUNT(*) FROM automation_outputs WHERE automation_id = ? AND kind = 'inbox'
		AND folder_id IS NULL AND done_at IS NULL AND dismissed_at IS NULL`, in.AutomationID).Scan(&a.PastCards); err != nil {
		return routeArgs{}, fmt.Errorf("counting automation %d's cards: %w", in.AutomationID, err)
	}
	return a, nil
}

// automationOf reads an automation's name (its slug when unnamed) and
// built-in id; sql.ErrNoRows when there is none.
func automationOf(ctx context.Context, d *db.DB, id int64) (name, builtinID string, err error) {
	var slug string
	err = d.QueryRowContext(ctx, `SELECT name, slug, COALESCE(builtin_id, '') FROM automations WHERE id = ?`, id).
		Scan(&name, &slug, &builtinID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", "", fmt.Errorf("reading automation %d: %w", id, err)
	}
	if name == "" {
		name = slug
	}
	return name, builtinID, err
}

// existingTarget checks a route to folder id and returns its title.
func existingTarget(tree inboxfolders.Tree, id, automationID int64) (string, error) {
	for _, f := range tree.Folders {
		if f.ID != id {
			continue
		}
		if f.Kind == "approvals" {
			return "", invalid("%v", inboxfolders.ErrApprovalsHoldsNothingElse)
		}
		for _, a := range f.AutomationIDs {
			if a == automationID {
				return "", invalid("automation %d already goes to “%s”", automationID, f.Title)
			}
		}
		return f.Title, nil
	}
	return "", invalid("no folder %d", id)
}

// newTarget checks a new root folder's title and returns it cleaned.
func newTarget(tree inboxfolders.Tree, raw string) (string, error) {
	title, err := inboxfolders.CleanTitle(raw)
	if err != nil {
		return "", invalid("%v", err)
	}
	var root int64
	for _, f := range tree.Folders {
		if f.Kind == "root" {
			root = f.ID
		}
	}
	for _, f := range tree.Folders {
		if f.ParentID != nil && *f.ParentID == root && strings.EqualFold(f.Title, title) {
			return "", invalid("a folder named “%s” already exists: route to it with folder_id %d", f.Title, f.ID)
		}
	}
	return title, nil
}

// executeRoute applies an approved route in this process. A retry of a
// failed row is refused: its revision and text are what the owner saw
// then, so a new proposal reads the menu again.
func executeRoute(ctx context.Context, d *db.DB, call tools.Call) (any, error) {
	if call.Retry {
		return nil, errors.New("a failed route is never retried: ask the Tune chat to propose it again, " +
			"so it reads the Inbox menu as it is now")
	}
	var a routeArgs
	if err := json.Unmarshal(call.Args, &a); err != nil {
		return nil, fmt.Errorf("decoding %s args: %w", routeToolName, err)
	}
	if err := stillThere(ctx, d, a); err != nil {
		return nil, err
	}
	tree, f, created, err := inboxfolders.NewStore(d).Route(ctx, a.AutomationID, inboxfolders.RouteRequest{
		FolderID: a.FolderID, NewTitle: a.NewFolderTitle, ExpectRevision: a.ExpectRevision})
	if err != nil {
		return nil, err
	}
	return routeResult{Revision: tree.Revision, FolderID: f.ID, FolderTitle: f.Title, Created: created}, nil
}

// stillThere names what was deleted since the proposal: the automation or
// the folder. The compare-and-set in Route still decides; this only gives
// the failure its plain reason.
func stillThere(ctx context.Context, d *db.DB, a routeArgs) error {
	exists := func(q string, id int64) (bool, error) {
		var ok bool
		err := d.QueryRowContext(ctx, q, id).Scan(&ok)
		return ok, err
	}
	ok, err := exists(`SELECT EXISTS (SELECT 1 FROM automations WHERE id = ?)`, a.AutomationID)
	if err != nil {
		return fmt.Errorf("reading automation %d: %w", a.AutomationID, err)
	}
	if !ok {
		return fmt.Errorf("the automation “%s” was deleted after this route was proposed; nothing was routed", a.AutomationName)
	}
	if a.FolderID == nil {
		return nil
	}
	if ok, err = exists(`SELECT EXISTS (SELECT 1 FROM inbox_folders WHERE id = ?)`, *a.FolderID); err != nil {
		return fmt.Errorf("reading folder %d: %w", *a.FolderID, err)
	}
	if !ok {
		return fmt.Errorf("the folder “%s” was deleted after this route was proposed; nothing was routed", a.FolderTitle)
	}
	return nil
}
