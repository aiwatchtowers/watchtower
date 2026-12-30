package tools

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
	"unicode"

	"watchtower/internal/db"
	"watchtower/internal/instructions"
	"watchtower/internal/workbenchfiles"
	"watchtower/internal/workbenchfolders"
)

// ---- create_targets ----------------------------------------------------

type newTargetItem struct {
	Key       string   `json:"key,omitempty" jsonschema:"a handle unique in the call, for a later item's parent_key"`
	Text      string   `json:"text" jsonschema:"the target title, imperative, at most 200 characters"`
	Intent    string   `json:"intent,omitempty" jsonschema:"why it matters / what done means; for a plan task, the plan path and task number"`
	Priority  string   `json:"priority,omitempty" jsonschema:"high | medium | low; default medium"`
	ParentID  int64    `json:"parent_id,omitempty" jsonschema:"an existing target of this workbench to nest under"`
	ParentKey string   `json:"parent_key,omitempty" jsonschema:"the key of an EARLIER item in this call to nest under"`
	Images    []string `json:"images,omitempty" jsonschema:"absolute paths of PNG, JPEG, GIF or WebP files (at most 5 MB each) to attach; Watchtower keeps a copy"`
	Branch    string   `json:"branch,omitempty" jsonschema:"the local git branch of the work (e.g. feature/x, no origin/), if known"`
	PR        string   `json:"pr,omitempty" jsonschema:"the pull request (number or URL), if open"`
	Folder    string   `json:"folder,omitempty" jsonschema:"the bench folder (name or path, from workbench_info); default with a branch or pr: this session's folder"`
}

type createTargetsArgs struct {
	Items  []newTargetItem `json:"items" jsonschema:"the targets to create, parents before their children"`
	Reason string          `json:"reason" jsonschema:"one sentence: why these targets, e.g. the plan they come from"`
}

type createdTarget struct {
	Key      string `json:"key,omitempty"`
	TargetID int64  `json:"target_id"`
}

// NewCreateTargets creates a batch of workbench targets in one transaction —
// a whole plan in one call. Nesting is by parent_id (an existing target of
// the workbench) or parent_key (an earlier item). An item's images are copied
// into store before the transaction. All or nothing. Every created target is
// linked to the terminal session sessionEnv names (linkSession); when that
// session is handed to Watchman with a goal, an item with no parent goes under
// the session's target (nestUnderGoal) and the result says so. planHolds is
// WorkbenchDeps.PlanHolds.
func NewCreateTargets(store workbenchfiles.Store, sessionEnv func() string, planHolds func(ctx context.Context, d *db.DB, created []int64) error) *Tool {
	return &Tool{
		Name: "create_targets",
		Description: "Create targets on this workbench's board in one all-or-nothing call — e.g. a feature " +
			"target plus one sub-target per plan task. Nest with parent_id (an existing target) or parent_key " +
			"(an earlier item's key). Each item may carry a priority (default medium), images to attach, its " +
			"branch and pr, and its bench folder (folder; default this session's). Applied immediately.",
		InputSchema: mustSchema[createTargetsArgs]("create_targets"),
		Access:      AccessWrite,
		Surfaces:    workbenchSurfaces,
		Validate: func(_ context.Context, _ *db.DB, raw json.RawMessage) error {
			var a createTargetsArgs
			if err := decodeStrict(raw, &a); err != nil {
				return err
			}
			return validateTargetItems(a.Items)
		},
		Scope: func(ctx context.Context, d *db.DB, raw json.RawMessage, b Binding) error {
			var a createTargetsArgs
			if err := json.Unmarshal(raw, &a); err != nil {
				return &ValidationError{Msg: "invalid arguments"}
			}
			if err := scopeTargetItems(ctx, d, a.Items, b); err != nil {
				return err
			}
			return checkGoalCreate(ctx, d, b, a)
		},
		Execute: func(ctx context.Context, d *db.DB, call Call) (any, error) {
			var a createTargetsArgs
			if err := json.Unmarshal(call.Args, &a); err != nil {
				return nil, fmt.Errorf("decoding create_targets args: %w", err)
			}
			folders, err := itemFolders(ctx, d, call.Binding.WorkbenchID, callSessionEnv(call.Binding, sessionEnv), a.Items)
			if err != nil {
				return nil, err
			}
			session, err := terminalSessionOf(d, call.Binding.WorkbenchID, callSessionEnv(call.Binding, sessionEnv))
			if err != nil {
				return nil, err
			}
			created, nestedUnder, err := insertTargetItems(ctx, d, store, call.Binding, session, a, folders)
			if err != nil {
				return nil, err
			}
			out := map[string]any{"created": created}
			if nestedUnder != 0 {
				out["note"] = nestedUnderGoalNote(nestedUnder)
			}
			ids := make([]int64, 0, len(created))
			for _, c := range created {
				ids = append(ids, c.TargetID)
			}
			linkSession(d, call.Binding, callSessionEnv(call.Binding, sessionEnv), out, true, ids...)
			if planHolds != nil {
				// The targets stand whatever this says, and a caller that went
				// away does not lose the holds.
				if err := planHolds(context.WithoutCancel(ctx), d, ids); err != nil {
					log.Printf("create_targets: holding the new targets on their plan: %v", err)
				}
			}
			return out, nil
		},
	}
}

// validateTargetItems checks the batch shape without the database: a
// non-empty batch under the cap, every text present, keys unique, at most one
// parent per item, and every parent_key naming an EARLIER item — so the
// insert order is always parents first and a key cycle is impossible.
func validateTargetItems(items []newTargetItem) error {
	if len(items) == 0 || len(items) > maxBatchTargets {
		return &ValidationError{Msg: fmt.Sprintf("items must hold 1 to %d targets", maxBatchTargets)}
	}
	seen := map[string]bool{}
	for i, it := range items {
		if err := validateTargetItem(i, it, seen); err != nil {
			return err
		}
		if it.Key != "" {
			seen[it.Key] = true
		}
	}
	return nil
}

func validateTargetItem(i int, it newTargetItem, earlier map[string]bool) error {
	if err := requireText(fmt.Sprintf("items[%d].text", i), it.Text, 200); err != nil {
		return err
	}
	switch {
	case it.Key != "" && earlier[it.Key]:
		return &ValidationError{Msg: fmt.Sprintf("items[%d].key %q is used twice", i, it.Key)}
	case it.ParentID != 0 && it.ParentKey != "":
		return &ValidationError{Msg: fmt.Sprintf("items[%d] has both parent_id and parent_key; give one", i)}
	case it.ParentKey != "" && !earlier[it.ParentKey]:
		return &ValidationError{Msg: fmt.Sprintf("items[%d].parent_key %q names no earlier item", i, it.ParentKey)}
	}
	if err := validateImagePaths(fmt.Sprintf("items[%d].images", i), it.Images); err != nil {
		return err
	}
	if err := validateGitLinks(fmt.Sprintf("items[%d]", i), it.Branch, it.PR); err != nil {
		return err
	}
	return validateEnum(fmt.Sprintf("items[%d].priority", i), it.Priority, db.TargetPriorities...)
}

// validateGitLinks checks a branch name and a pull request reference: short,
// one token, never an option-looking "-…" (both reach git/gh argv). A branch
// is the bare local name — no "origin/" or "refs/" prefix and no revision
// syntax (`..`, `~`, `^`, `@{`, …), so the drift check (PROJ-07) can only
// ever resolve it as that branch. prefix names the item in an error
// ("items[2]"); "" = the bare field name.
func validateGitLinks(prefix, branch, pr string) error {
	for _, f := range []struct{ name, v string }{{"branch", branch}, {"pr", pr}} {
		v, field := strings.TrimSpace(f.v), f.name
		if prefix != "" {
			field = prefix + "." + f.name
		}
		switch {
		case v == "":
		case len(v) > 300:
			return &ValidationError{Msg: field + " must be at most 300 characters"}
		case strings.HasPrefix(v, "-") || strings.IndexFunc(v, unicode.IsSpace) >= 0 || strings.IndexFunc(v, unicode.IsControl) >= 0:
			return &ValidationError{Msg: field + " must be one token (no spaces) and must not start with '-'"}
		case f.name == "branch" && !validBranchName(v):
			return &ValidationError{Msg: field + ` must be the plain local branch name (e.g. "feature/x"): no "origin/" or "refs/" prefix, no "..", "~", "^", ":", "?", "*", "[", "\" or "@{"`}
		}
	}
	return nil
}

func validBranchName(b string) bool {
	if strings.HasPrefix(b, "origin/") || strings.HasPrefix(b, "refs/") ||
		strings.HasSuffix(b, "/") || strings.HasSuffix(b, ".lock") || strings.HasPrefix(b, ".") {
		return false
	}
	for _, bad := range []string{"..", "~", "^", ":", "?", "*", "[", "\\", "@{", "//"} {
		if strings.Contains(b, bad) {
			return false
		}
	}
	return b != "@"
}

// scopeTargetItems checks every parent_id belongs to the bound workbench
// and every folder is one on its bench.
func scopeTargetItems(ctx context.Context, d *db.DB, items []newTargetItem, b Binding) error {
	if _, err := workbenchOf(ctx, d, b); err != nil {
		return err
	}
	for _, it := range items {
		if _, err := benchFolder(ctx, d, b.WorkbenchID, it.Folder); err != nil {
			return err
		}
		if it.ParentID == 0 {
			continue
		}
		if _, err := targetInWorkbench(d, b.WorkbenchID, it.ParentID); err != nil {
			return err
		}
	}
	return nil
}

// benchFolder resolves ref (a folder's name or path, spec 2026-11-18 §6.10)
// to a live folder of workbench workbenchID; "" is no folder (invalid). A
// folder not on the bench, or removed from it, is the model's error to fix
// ("<code>: <sentence>", D42).
func benchFolder(ctx context.Context, d *db.DB, workbenchID int64, ref string) (sql.NullInt64, error) {
	if strings.TrimSpace(ref) == "" {
		return sql.NullInt64{}, nil
	}
	f, err := workbenchfolders.Resolve(ctx, d, workbenchID, ref)
	var refusal *workbenchfolders.Refusal
	if errors.As(err, &refusal) {
		return sql.NullInt64{}, &ValidationError{Msg: refusal.Error(), Err: refusal}
	}
	if err != nil {
		return sql.NullInt64{}, fmt.Errorf("resolving folder %q: %w", ref, err)
	}
	return sql.NullInt64{Int64: f.ID, Valid: true}, nil
}

// targetFolder is the folder a write stores on a target: ref resolved when
// given; otherwise, when the write links git work (gitLinked), the folder
// of the terminal session sessionEnv names. ok is false when nothing is to
// be stored (the target keeps its folder; a new one is the home folder's).
func targetFolder(ctx context.Context, d *db.DB, workbenchID int64, sessionEnv func() string, ref string, gitLinked bool) (folder sql.NullInt64, ok bool, err error) {
	if strings.TrimSpace(ref) != "" {
		folder, err = benchFolder(ctx, d, workbenchID, ref)
		return folder, err == nil, err
	}
	if !gitLinked || sessionEnv == nil {
		return sql.NullInt64{}, false, nil
	}
	s, err := terminalSessionRow(d, workbenchID, sessionEnv)
	if err != nil || s == nil || !s.WorkbenchFolderID.Valid {
		return sql.NullInt64{}, false, err
	}
	return s.WorkbenchFolderID, true, nil
}

// itemFolders is targetFolder for every item, in order (invalid = none).
func itemFolders(ctx context.Context, d *db.DB, workbenchID int64, sessionEnv func() string, items []newTargetItem) ([]sql.NullInt64, error) {
	out := make([]sql.NullInt64, len(items))
	for i, it := range items {
		f, _, err := targetFolder(ctx, d, workbenchID, sessionEnv, it.Folder,
			strings.TrimSpace(it.Branch) != "" || strings.TrimSpace(it.PR) != "")
		if err != nil {
			return nil, err
		}
		out[i] = f
	}
	return out, nil
}

// insertTargetItems copies every item's images in, then inserts the batch
// and the image rows in one transaction through db.CreateWorkbenchTargetsTx,
// which also rolls progress up into every parent. A parent_key becomes the
// 1-based BatchParent of the earlier item holding that key
// (validateTargetItems guaranteed it is earlier). On a failed write the
// copies no row names are removed again. session is the calling session
// (invalid = none): its arming is read inside the transaction, so a Take back
// committed before it nests nothing, and a failed read writes nothing.
// nestedUnder is the goal the items without a parent went under; 0 = none did.
// In a Watchman goal chat they go under the chat's goal, always (nestedUnder
// stays 0), and checkGoalCreate and withGoalRollup run inside the transaction.
func insertTargetItems(ctx context.Context, d *db.DB, store workbenchfiles.Store, b Binding, session sql.NullInt64, a createTargetsArgs, folders []sql.NullInt64) (created []createdTarget, nestedUnder int64, err error) {
	workbenchID, items := b.WorkbenchID, a.Items
	var paths []string
	for _, it := range items {
		paths = append(paths, it.Images...)
	}
	images, err := ingestImages(d, store, workbenchID, paths)
	if err != nil {
		return nil, 0, err
	}
	if err := b.UnattendedTurnRuns(); err != nil {
		return nil, 0, images.undo(d, workbenchID, err)
	}
	inputs := targetInputs(items, folders)
	var ids []int64
	err = d.WithTx(func(tx *sql.Tx) error {
		if err := checkGoalCreate(ctx, tx, b, a); err != nil {
			return err
		}
		var err error
		if b.Surface == SurfaceWatchman {
			underChatGoal(b.GoalTargetID, inputs)
		} else if nestedUnder, err = nestUnderGoal(context.Background(), tx, session, inputs); err != nil {
			return err
		}
		if err := withGoalRollup(ctx, tx, b, 0, nil, func() (err error) {
			ids, err = d.CreateWorkbenchTargetsTx(tx, workbenchID, db.ActorAgent, inputs)
			return err
		}); err != nil {
			return err
		}
		for i, it := range items {
			if err := images.attach(tx, workbenchID, ids[i], it.Images); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		var verr *ValidationError
		if !errors.As(err, &verr) {
			err = fmt.Errorf("creating targets: %w", err)
		}
		return nil, 0, images.undo(d, workbenchID, err)
	}
	created = make([]createdTarget, 0, len(ids))
	for i, id := range ids {
		created = append(created, createdTarget{Key: items[i].Key, TargetID: id})
	}
	return created, nestedUnder, nil
}

// targetInputs is the db batch of items; folders[i] is item i's folder
// (itemFolders).
func targetInputs(items []newTargetItem, folders []sql.NullInt64) []db.WorkbenchTargetInput {
	position := map[string]int{} // key -> 1-based batch position
	inputs := make([]db.WorkbenchTargetInput, 0, len(items))
	for i, it := range items {
		in := db.WorkbenchTargetInput{Title: strings.TrimSpace(it.Text), Intent: strings.TrimSpace(it.Intent), Priority: it.Priority,
			Branch: it.Branch, PR: it.PR, FolderID: folders[i]}
		if it.ParentKey != "" {
			in.BatchParent = position[it.ParentKey]
		} else if it.ParentID != 0 {
			in.ParentID = sql.NullInt64{Int64: it.ParentID, Valid: true}
		}
		if it.Key != "" {
			position[it.Key] = i + 1
		}
		inputs = append(inputs, in)
	}
	return inputs
}

// ---- update_target -----------------------------------------------------

type updateTargetArgs struct {
	TargetID int64  `json:"target_id" jsonschema:"the workbench target to change"`
	Status   string `json:"status,omitempty" jsonschema:"todo | in_progress | in_review (being reviewed) | blocked | done | dismissed"`
	// Column moves the card to a board column (PROJ-19): nil leaves it.
	Column *string `json:"column,omitempty" jsonschema:"a board column (title from the brief or workbench_info, or id); sets the status to its category; \"\" = first column of its status"`
	// Blocked names the step that unblocks the target (PROJ-19, parseBlock);
	// clearBlocked is a null that empties it (clearsBlock).
	Blocked      *blockedArg `json:"blocked,omitempty" jsonschema:"who can unblock the target and by which step; required with status blocked; null, alone or beside status, empties it"`
	clearBlocked bool
	// filedParent is the parent of a group when its move under a Watchman goal
	// was asked (filedParentOf): never the model's, nil in any other call.
	filedParent *int64
	Progress    *float64 `json:"progress,omitempty" jsonschema:"0.0 to 1.0; set after status (a status change resets a leaf's progress)"`
	Text        string   `json:"text,omitempty" jsonschema:"new title, at most 200 characters"`
	Intent      string   `json:"intent,omitempty" jsonschema:"new intent"`
	Priority    string   `json:"priority,omitempty" jsonschema:"high | medium | low"`
	// ParentID moves the target (board #186): nil leaves it, 0 = top level.
	ParentID *int64 `json:"parent_id,omitempty" jsonschema:"move under this target of the workbench; 0 moves it to the top level"`
	// AddImages / RemoveImageIDs attach and detach images (board target #117).
	AddImages      []string `json:"add_images,omitempty" jsonschema:"absolute paths of PNG, JPEG, GIF or WebP files (at most 5 MB each) to attach; Watchtower keeps a copy"`
	Branch         *string  `json:"branch,omitempty" jsonschema:"the local git branch of the work (e.g. feature/x, no origin/); \"\" clears it"`
	PR             *string  `json:"pr,omitempty" jsonschema:"the pull request (number or URL); \"\" clears it"`
	Folder         string   `json:"folder,omitempty" jsonschema:"the bench folder (name or path, from workbench_info); setting a branch or pr without it stores this session's folder"`
	RemoveImageIDs []int64  `json:"remove_image_ids,omitempty" jsonschema:"ids of this target's images to detach (from get_target)"`
	Reason         string   `json:"reason" jsonschema:"one sentence: why, e.g. 'task 3 passed review'"`
}

// NewUpdateTarget changes one workbench target's status, progress, title,
// intent or priority, and attaches or detaches its images (copied into
// store). The target is linked to the terminal session sessionEnv names
// (linkSession).
func NewUpdateTarget(store workbenchfiles.Store, sessionEnv func() string) *Tool {
	return &Tool{
		Name: "update_target",
		Description: "Change a target on this workbench's board: status, progress, title, intent, priority, images " +
			"(add_images, remove_image_ids), branch, pr and bench folder (folder; a branch or pr set without it takes this session's folder); " +
			"move it under another target (parent_id; 0 = top level — never under itself or one of its sub-targets) or " +
			"to a board column the owner defined (column; it sets the status too). Status or column blocked needs blocked: " +
			"who can unblock it and the step. A step is an action the reader can take (\"Sign in to the test account\"), " +
			"not a state (\"the commit is stopped\"), with no git words unless the task is about git. On a board where blocked " +
			"is turned off, send blocked with the status the task has, and blocked: null (alone or with the status) when you go on. Applied immediately.",
		InputSchema: updateTargetSchema(),
		Access:      AccessWrite,
		Surfaces:    workbenchSurfaces,
		Validate: func(_ context.Context, _ *db.DB, raw json.RawMessage) error {
			var a updateTargetArgs
			if err := decodeStrict(raw, &a); err != nil {
				return err
			}
			a.clearBlocked = clearsBlock(raw, a)
			return validateTargetUpdate(a)
		},
		Scope: func(ctx context.Context, d *db.DB, raw json.RawMessage, b Binding) error {
			var a updateTargetArgs
			if err := json.Unmarshal(raw, &a); err != nil {
				return &ValidationError{Msg: "invalid arguments"}
			}
			a.clearBlocked, a.filedParent = clearsBlock(raw, a), filedParentOf(raw)
			if _, err := workbenchOf(ctx, d, b); err != nil {
				return err
			}
			t, err := targetInWorkbench(d, b.WorkbenchID, a.TargetID)
			if err != nil {
				return err
			}
			move, err := resolveTargetColumn(d, t, a)
			if err != nil {
				return err
			}
			column, err := goalColumn(ctx, d, b, a.TargetID)
			if err != nil {
				return err
			}
			if err := checkGoalUpdate(ctx, d, b, t, column, a, move); err != nil {
				return err
			}
			if err := scopeTargetBlock(ctx, d, t, a, move); err != nil {
				return err
			}
			if err := scopeTargetMove(d, b.WorkbenchID, a); err != nil {
				return err
			}
			if _, err := benchFolder(ctx, d, b.WorkbenchID, a.Folder); err != nil {
				return err
			}
			return scopeImageIDs(d, a.TargetID, a.RemoveImageIDs)
		},
		NormalizeBound: normalizeAdoption,
		AskFirst:       adoptionAsks,
		Execute: func(ctx context.Context, d *db.DB, call Call) (any, error) {
			var a updateTargetArgs
			if err := json.Unmarshal(call.Args, &a); err != nil {
				return nil, fmt.Errorf("decoding update_target args: %w", err)
			}
			a.clearBlocked, a.filedParent = clearsBlock(call.Args, a), filedParentOf(call.Args)
			folder, setFolder, err := targetFolder(ctx, d, call.Binding.WorkbenchID, callSessionEnv(call.Binding, sessionEnv), a.Folder,
				strings.TrimSpace(deref(a.Branch)) != "" || strings.TrimSpace(deref(a.PR)) != "")
			if err != nil {
				return nil, err
			}
			var folderWrite *sql.NullInt64
			if setFolder {
				folderWrite = &folder
			}
			out, statusWritten, err := applyTargetUpdate(ctx, d, store, call.Binding, a, folderWrite)
			if err != nil {
				return nil, err
			}
			addTargetProcedure(d, call.Binding.WorkbenchID, a, out)
			linkSession(d, call.Binding, callSessionEnv(call.Binding, sessionEnv), out, statusWritten, a.TargetID)
			return out, nil
		},
	}
}

// addTargetProcedure adds the owner's target procedure (PROJ-22) to out when
// the call leaves the target in_progress. A failure to read the texts is
// logged and the key omitted: the update itself is already committed.
func addTargetProcedure(d *db.DB, workbenchID int64, a updateTargetArgs, out map[string]any) {
	inProgress := a.Status == "in_progress"
	if !inProgress && a.Column != nil {
		t, err := d.GetTargetByID(int(a.TargetID))
		inProgress = err == nil && t.Status == "in_progress"
	}
	if !inProgress {
		return
	}
	texts, err := instructions.Load(d, workbenchID)
	if err != nil {
		log.Printf("update_target: loading owner instructions: %v", err)
		return
	}
	if p := instructions.Procedure(texts, a.TargetID); p != "" {
		out["procedure"] = p
	}
}

func validateTargetUpdate(a updateTargetArgs) error {
	if nothingToUpdate(a) {
		return &ValidationError{Msg: "give at least one of status, column, blocked, progress, text, intent, priority, parent_id, add_images, remove_image_ids, branch, pr, folder"}
	}
	if a.ParentID != nil && *a.ParentID < 0 {
		return &ValidationError{Msg: "parent_id must be a target id, or 0 for the top level"}
	}
	if a.ParentID != nil && *a.ParentID == a.TargetID {
		return &ValidationError{Msg: "a target cannot be its own parent", Err: db.ErrParentCycle}
	}
	if err := validateImagePaths("add_images", a.AddImages); err != nil {
		return err
	}
	if err := validateGitLinks("", deref(a.Branch), deref(a.PR)); err != nil {
		return err
	}
	if a.Progress != nil && (*a.Progress < 0 || *a.Progress > 1) {
		return &ValidationError{Msg: "progress must be between 0 and 1"}
	}
	if len([]rune(strings.TrimSpace(a.Text))) > 200 {
		return &ValidationError{Msg: "text must be at most 200 characters"}
	}
	if err := validateEnum("priority", a.Priority, db.TargetPriorities...); err != nil {
		return err
	}
	return validateEnum("status", a.Status, "todo", "in_progress", "in_review", "blocked", "done", "dismissed")
}

func nothingToUpdate(a updateTargetArgs) bool {
	return a.Status == "" && a.Column == nil && a.Blocked == nil && !a.clearBlocked && a.Progress == nil && a.Priority == "" && a.ParentID == nil && len(a.AddImages) == 0 && len(a.RemoveImageIDs) == 0 &&
		a.Branch == nil && a.PR == nil && strings.TrimSpace(a.Text) == "" && strings.TrimSpace(a.Intent) == "" && strings.TrimSpace(a.Folder) == ""
}

// applyTargetUpdate copies add_images in, then moves the target, writes
// title/intent and priority, then status, then progress and the blocked step —
// status first because a status change re-derives a leaf's progress and
// empties the step — and the image rows in one
// transaction, so a failure part-way leaves the target untouched. A detached
// image's copy is removed once no row names it. folder, when not nil, is the
// target's new folder (targetFolder). In a Watchman goal chat checkGoalUpdate
// runs again first in the transaction, so an owner's change since the read of
// the target wins.
func applyTargetUpdate(ctx context.Context, d *db.DB, store workbenchfiles.Store, b Binding, a updateTargetArgs, folder *sql.NullInt64) (out map[string]any, statusWritten bool, err error) {
	workbenchID := b.WorkbenchID
	t, err := targetInWorkbench(d, workbenchID, a.TargetID)
	if err != nil {
		return nil, false, err
	}
	column, err := goalColumn(ctx, d, b, a.TargetID)
	if err != nil {
		return nil, false, err
	}
	// Read before the write transaction: the column definition and the
	// target's stored column.
	move, err := resolveTargetColumn(d, t, a)
	if err != nil {
		return nil, false, err
	}
	if err := checkBlockedStatus(d, t, a, move); err != nil {
		return nil, false, err
	}
	images, err := ingestImages(d, store, workbenchID, a.AddImages)
	if err != nil {
		return nil, false, err
	}
	if err := b.UnattendedTurnRuns(); err != nil {
		return nil, false, images.undo(d, workbenchID, err)
	}
	var detached []string
	cardsClosed := func() {}
	err = d.WithTx(func(tx *sql.Tx) error {
		if err := checkGoalUpdate(ctx, tx, b, t, column, a, move); err != nil {
			return err
		}
		if err := checkAdoptsNow(ctx, tx, b, a); err != nil {
			return err
		}
		closable, err := adoptionMayClose(ctx, tx, b, a)
		if err != nil {
			return err
		}
		var written bool
		if err := withGoalRollup(ctx, tx, b, int64(t.ID), closable, func() (err error) {
			written, err = applyTargetFields(d, tx, t, a, move)
			return err
		}); err != nil {
			return err
		}
		if cardsClosed, err = settleAdoptionCards(ctx, d, tx, b, a); err != nil {
			return err
		}
		if folder != nil {
			if err := d.SetTargetFolderTx(tx, int64(t.ID), *folder); err != nil {
				return fmt.Errorf("setting the folder: %w", err)
			}
		}
		statusWritten = written
		for _, id := range a.RemoveImageIDs {
			path, err := db.RemoveWorkbenchTargetImageTx(tx, workbenchID, int64(t.ID), id)
			if err != nil {
				return err
			}
			detached = append(detached, path)
		}
		return images.attach(tx, workbenchID, int64(t.ID), a.AddImages)
	})
	if err != nil {
		return nil, false, images.undo(d, workbenchID, err)
	}
	cardsClosed()
	out = map[string]any{"target_id": a.TargetID}
	// The write is committed; a copy left behind is reported, never undone.
	if err := discardUnreferenced(d, store, workbenchID, detached); err != nil {
		out["cleanup_warning"] = "detached image files could not all be removed: " + err.Error()
	}
	return out, statusWritten, nil
}

// applyTargetFields writes a's fields; move is a resolved column (nil = none),
// written in place of the plain status write. statusWritten reports a changed
// status (the session link's stamp, PROJ-14).
func applyTargetFields(d *db.DB, tx *sql.Tx, t *db.Target, a updateTargetArgs, move *columnMove) (statusWritten bool, err error) {
	if a.Blocked != nil { // before the status write below
		if err := checkStepTarget(tx, t); err != nil {
			return false, err
		}
	}
	if a.Blocked == nil && (a.clearBlocked || move != nil && move.status != t.Status || a.Status != "" && a.Status != t.Status) {
		if err := d.NoteStepGoneTx(tx, int64(t.ID), time.Now()); err != nil {
			return false, err
		}
	}
	if err := applyTargetMove(d, tx, t, a.ParentID); err != nil {
		return false, err
	}
	if err := applyTargetText(d, tx, t, a); err != nil {
		return false, err
	}
	if a.Priority != "" && a.Priority != t.Priority {
		if err := d.UpdateTargetPriorityTx(tx, t.ID, a.Priority); err != nil {
			return false, fmt.Errorf("updating priority: %w", err)
		}
	}
	if err := d.UpdateTargetGitLinksTx(tx, t.ID, trimmed(a.Branch), trimmed(a.PR)); err != nil {
		return false, err
	}
	switch {
	case move != nil:
		if err := applyColumnMove(d, tx, t, move); err != nil {
			return false, err
		}
		statusWritten = move.status != t.Status
	case a.Status != "" && a.Status != t.Status:
		if err := d.UpdateTargetStatusAsTx(tx, t.ID, a.Status, db.ActorAgent); err != nil {
			return false, fmt.Errorf("updating status: %w", err)
		}
		statusWritten = true
	}
	if a.Progress != nil {
		if err := d.SetTargetProgressTx(tx, t.ID, *a.Progress); err != nil {
			return false, fmt.Errorf("updating progress: %w", err)
		}
	}
	if err := applyTargetBlock(d, tx, t, a); err != nil {
		return false, err
	}
	return statusWritten, nil
}

// scopeTargetMove refuses a parent_id outside the workbench or inside the
// target's own subtree before anything is written; applyTargetMove re-checks
// in the write transaction.
func scopeTargetMove(d *db.DB, workbenchID int64, a updateTargetArgs) error {
	if a.ParentID == nil || *a.ParentID == 0 {
		return nil
	}
	if _, err := targetInWorkbench(d, workbenchID, *a.ParentID); err != nil {
		return err
	}
	return cycleRefusal(d.CheckParentCycle(a.TargetID, sql.NullInt64{Int64: *a.ParentID, Valid: true}), a.TargetID, *a.ParentID)
}

// cycleRefusal turns db.ErrParentCycle into the model-facing refusal.
func cycleRefusal(err error, targetID, parentID int64) error {
	if errors.Is(err, db.ErrParentCycle) {
		return &ValidationError{Msg: fmt.Sprintf("target %d cannot move under %d: that is the target itself or one of its sub-targets",
			targetID, parentID), Err: err}
	}
	return err
}

// applyTargetMove re-parents the target (board #186); a cycle or a parent
// that left the workbench since Scope is the model's error to fix.
func applyTargetMove(d *db.DB, tx *sql.Tx, t *db.Target, parentID *int64) error {
	if parentID == nil {
		return nil
	}
	parent := sql.NullInt64{Int64: *parentID, Valid: *parentID != 0}
	err := d.MoveWorkbenchTargetTx(tx, t.WorkbenchID.Int64, int64(t.ID), parent)
	switch {
	case errors.Is(err, db.ErrParentCycle):
		return cycleRefusal(err, int64(t.ID), *parentID)
	case errors.Is(err, db.ErrNotInWorkbench):
		// The db error names the row that left (the target or its new parent).
		return &ValidationError{Msg: err.Error(), Err: err}
	case err != nil:
		return fmt.Errorf("moving target: %w", err)
	}
	return nil
}

// scopeImageIDs refuses a remove_image_ids entry that is not one of the
// target's own images.
func scopeImageIDs(d *db.DB, targetID int64, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	images, err := d.ListWorkbenchTargetImages(targetID)
	if err != nil {
		return err
	}
	own := map[int64]bool{}
	for _, img := range images {
		own[img.ID] = true
	}
	for _, id := range ids {
		if !own[id] {
			return &ValidationError{Msg: fmt.Sprintf("image %d is not an image of target %d", id, targetID), Err: db.ErrNotInWorkbench}
		}
	}
	return nil
}

func applyTargetText(d *db.DB, tx *sql.Tx, t *db.Target, a updateTargetArgs) error {
	text, intent := strings.TrimSpace(a.Text), strings.TrimSpace(a.Intent)
	if text == "" && intent == "" {
		return nil
	}
	if text != "" {
		t.Text = text
	}
	if intent != "" {
		t.Intent = intent
	}
	// A targeted UPDATE (I4): db.UpdateTarget rewrites the whole row and
	// re-derives progress from status for a leaf, which would silently
	// reset a progress set earlier just because the agent renamed the
	// target in the same call that leaves status alone.
	if err := d.UpdateTargetTextTx(tx, t.ID, t.Text, t.Intent); err != nil {
		return fmt.Errorf("updating target: %w", err)
	}
	return nil
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func trimmed(p *string) *string {
	if p == nil {
		return nil
	}
	v := strings.TrimSpace(*p)
	return &v
}
