package orchestrator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"watchtower/internal/db"
	"watchtower/internal/tools"
	"watchtower/internal/watchman"
	"watchtower/internal/watchmanact"
)

// setupResult is what a setup edit returns: Line, the feed's sentence; Diff,
// the one-line change (SettingDiff), which the Mac and the phone show as is.
type setupResult struct {
	Line string `json:"line"`
	Diff string `json:"diff,omitempty"`
}

// faultAt is a test's crash seam: a step whose error is returned stops the
// write there, as a crash would ("undo.insert": the undo row of a
// transactional edit; "undo.before" and "undo.after": around an undo's
// self-committing function). Nil outside tests.
var faultAt func(step string) error

func fault(step string) error {
	if faultAt == nil {
		return nil
	}
	return faultAt(step)
}

// setupWrite runs write and its undo row in one transaction, so the change
// and its undo commit together or not at all. write returns the undo's
// before and after; changed false writes no undo row (nothing changed).
func setupWrite(ctx context.Context, d *db.DB, action int64, kind string,
	write func(tx *sql.Tx) (before, after any, changed bool, err error)) (diff string, changed bool, err error) {
	err = withTxContext(ctx, d, func(tx *sql.Tx) error {
		before, after, ch, err := write(tx)
		if err != nil || !ch {
			return err
		}
		b, err := json.Marshal(before)
		if err != nil {
			return err //nolint:wrapcheck // plain values always marshal
		}
		a, err := json.Marshal(after)
		if err != nil {
			return err //nolint:wrapcheck // as above
		}
		if err := fault("undo.insert"); err != nil {
			return err
		}
		if err := db.InsertOrchestratorUndo(tx, db.OrchestratorUndo{ActionID: action, Kind: kind,
			BeforeJSON: string(b), AfterJSON: string(a)}); err != nil {
			return err //nolint:wrapcheck // names the action
		}
		diff, changed = SettingDiff(kind, string(b), string(a)), true
		return nil
	})
	return diff, changed, err
}

// --- set_watchman_setting ---

type settingArgs struct {
	Key   string `json:"key" jsonschema:"auto_merge (who merges), review_design, review_spec or review_plan (who approves that document), or checkin_every (how often the Watchman posts a progress report in a goal's chat)"`
	Value string `json:"value" jsonschema:"auto_merge: off (the owner merges), umbrella (Watchman merges into the umbrella branch only) or all (Watchman merges, main included); review_*: me or watchman; checkin_every: off, 6h, 4h, 3h, 2h or 1h"`
	From  string `json:"from,omitempty" jsonschema:"filled in by Watchtower with the value it changes from; leave it empty"`
	// Reason is why the chat makes the change.
	Reason string `json:"reason"`
}

// settingState is a setting's undo side: Value "" = no row (the default).
type settingState struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// settingDefault is key's value while its row is missing.
func settingDefault(key string) string {
	rank, _ := db.WatchmanSettingRank(key, "")
	return db.WatchmanProjectSettingKeys[key][rank]
}

// storedSetting is key's stored value for wb, "" = no row.
func storedSetting(ctx context.Context, q db.Querier, wb int64, key string) (string, error) {
	var v string
	err := q.QueryRowContext(ctx, `SELECT value FROM watchman_project_settings WHERE workbench_id = ? AND key = ?`, wb, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("reading Watchman setting %s: %w", key, err)
	}
	return v, nil
}

// settingNeedsConfirm is D20 and D22: a change toward less control, and the
// default written while there is no row (it would answer D22's question for
// the owner), wait for the owner's Confirm.
func settingNeedsConfirm(key, from, to string) bool {
	return watchman.IsLoosening(key, from, to) || (from == "" && to == settingDefault(key))
}

func setWatchmanSettingTool(deps ToolDeps) *tools.Tool {
	t := writeTool("set_watchman_setting",
		"Change one of this project's Watchman settings: who merges (auto_merge) or who approves the design, the spec or the plan (review_design, review_spec, review_plan), or how often the Watchman posts a progress report in a goal's chat (checkin_every: off, 6h, 4h, 3h, 2h, 1h). A change that gives the Watchman more freedom waits for the owner's Confirm.",
		deps,
		func(a *settingArgs) error {
			if err := needReason(&a.Reason); err != nil {
				return err
			}
			a.Key, a.Value = strings.TrimSpace(a.Key), strings.TrimSpace(a.Value)
			if _, ok := db.WatchmanProjectSettingKeys[a.Key]; !ok {
				return fmt.Errorf("%q is not a project setting this chat can change; product settings are the owner's own, in Settings", a.Key)
			}
			return db.ValidWatchmanProjectSetting(a.Key, a.Value) //nolint:wrapcheck // worded for the chat
		},
		func(context.Context, *db.DB, settingArgs, int64) error { return nil },
		func(ctx context.Context, d *db.DB, deps ToolDeps, a settingArgs, call tools.Call) (any, error) {
			wb := call.Binding.WorkbenchID
			diff, changed, err := setupWrite(ctx, d, call.ActionID, "set_watchman_setting", func(tx *sql.Tx) (any, any, bool, error) {
				if a.From == a.Value {
					cur, err := storedSetting(ctx, tx, wb, a.Key)
					if err != nil {
						return nil, nil, false, err
					}
					if cur != a.From {
						return nil, nil, false, settingStale(a.Key)
					}
					return nil, nil, false, nil
				}
				// The value this action was proposed over, compared in the
				// write: an owner's change since wins (the Confirm card's
				// too), so a tightening never lands as a loosening.
				ok, err := db.SetWatchmanProjectSettingIf(tx, wb, a.Key, a.From, a.Value, deps.now())
				if err != nil {
					return nil, nil, false, err //nolint:wrapcheck // names the setting
				}
				if !ok {
					return nil, nil, false, settingStale(a.Key)
				}
				return settingState{a.Key, a.From}, settingState{a.Key, a.Value}, true, nil
			})
			if err != nil {
				return nil, err
			}
			if !changed {
				return setupResult{Line: settingTitles[a.Key] + " is already " + settingLabel(a.Key, a.Value) + " · nothing changed"}, nil
			}
			return setupResult{Line: "Changed " + strings.ToLower(settingTitles[a.Key][:1]) + settingTitles[a.Key][1:], Diff: diff}, nil
		})
	t.NormalizeBound = func(ctx context.Context, d *db.DB, raw json.RawMessage, b tools.Binding) (json.RawMessage, error) {
		var a settingArgs
		if err := json.Unmarshal(raw, &a); err != nil {
			return nil, err //nolint:wrapcheck // Normalize wrote it
		}
		from, err := storedSetting(ctx, d, b.WorkbenchID, a.Key)
		if err != nil {
			return nil, err
		}
		a.From = from // a from the model sent is not taken
		return json.Marshal(a)
	}
	t.AskFirst = func(_ context.Context, _ *db.DB, raw json.RawMessage, _ tools.Binding) (bool, error) {
		var a settingArgs
		if err := json.Unmarshal(raw, &a); err != nil {
			return true, err //nolint:wrapcheck // an unreadable call waits for the owner
		}
		return settingNeedsConfirm(a.Key, a.From, a.Value), nil
	}
	return t
}

func settingStale(key string) *Refusal {
	return &Refusal{Code: RefusedStale, Line: settingTitles[key] + " changed meanwhile — say it again"}
}

// settingTitles name the settings as the owner reads them.
var settingTitles = map[string]string{
	"auto_merge":    "Who merges",
	"review_design": "Who approves the design",
	"review_spec":   "Who approves the spec",
	"review_plan":   "Who approves the plan",
	"checkin_every": "Progress report",
}

// settingLabel is value as the owner reads it; "" is the default's.
func settingLabel(key, value string) string {
	if value == "" {
		value = settingDefault(key)
	}
	if key == "auto_merge" {
		switch value {
		case "off":
			return "you"
		case "umbrella":
			return "Watchman, into the umbrella"
		case "all":
			return "Watchman, main included"
		}
		return value
	}
	if key == "checkin_every" {
		switch value {
		case "off":
			return "off"
		case "1h":
			return "every hour"
		}
		return "every " + strings.TrimSuffix(value, "h") + " h"
	}
	switch value {
	case "me":
		return "you"
	case "watchman":
		return "Watchman"
	}
	return value
}

// --- move_target ---

type moveArgs struct {
	TargetID int64  `json:"target_id" jsonschema:"the project's target"`
	Status   string `json:"status,omitempty" jsonschema:"todo, in_progress, in_review, blocked, done or dismissed; empty = the column's status"`
	ColumnID int64  `json:"column_id,omitempty" jsonschema:"a board column of the project (workbench_board lists them); empty = the status's first column"`
	Reason   string `json:"reason"`
}

// place is a target's board place: its status and column (0 = the status's
// first column); Column is the column's title, for the diff.
type place struct {
	TargetID int64  `json:"target_id"`
	Status   string `json:"status"`
	ColumnID int64  `json:"column_id"`
	Column   string `json:"column,omitempty"`
}

func (p place) same(o place) bool { return p.Status == o.Status && p.ColumnID == o.ColumnID }

func readPlace(ctx context.Context, q db.Querier, target int64) (place, error) {
	p := place{TargetID: target}
	var col sql.NullInt64
	var title sql.NullString
	err := q.QueryRowContext(ctx, `SELECT t.status, t.board_column_id, c.title FROM targets t
		LEFT JOIN workbench_board_columns c ON c.id = t.board_column_id WHERE t.id = ?`, target).Scan(&p.Status, &col, &title)
	if err != nil {
		return place{}, fmt.Errorf("reading target #%d: %w", target, err)
	}
	p.ColumnID, p.Column = col.Int64, title.String
	return p, nil
}

// columnStatus is the status of wb's board column id.
func columnStatus(ctx context.Context, q db.Querier, wb, id int64) (string, error) {
	var status string
	err := q.QueryRowContext(ctx, `SELECT status FROM workbench_board_columns WHERE id = ? AND project_id = ?`, id, wb).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return "", &tools.ValidationError{Msg: fmt.Sprintf("there is no board column #%d in this project", id)}
	}
	if err != nil {
		return "", fmt.Errorf("reading board column #%d: %w", id, err)
	}
	return status, nil
}

// movePlace writes p as the owner's card move (status and column in one
// statement); a column that no longer matches is a validation error.
func movePlace(tx *sql.Tx, p place) error {
	var col *int64
	if p.ColumnID != 0 {
		col = &p.ColumnID
	}
	_, err := db.SetTargetColumnOwnerTx(tx, p.TargetID, p.Status, col)
	if errors.Is(err, db.ErrColumnMismatch) {
		return &tools.ValidationError{Msg: fmt.Sprintf("board column #%d is not a %s column of #%d's project", p.ColumnID, p.Status, p.TargetID)}
	}
	return err //nolint:wrapcheck // names the target
}

func moveTargetTool(deps ToolDeps) *tools.Tool {
	scope := func(ctx context.Context, q db.Querier, a moveArgs, wb int64) (string, error) {
		if err := targetIn(ctx, q, wb, a.TargetID); err != nil {
			return "", err
		}
		status := a.Status
		if a.ColumnID != 0 {
			s, err := columnStatus(ctx, q, wb, a.ColumnID)
			if err != nil {
				return "", err
			}
			if status != "" && status != s {
				return "", &tools.ValidationError{Msg: fmt.Sprintf("board column #%d is a %s column, not %s", a.ColumnID, s, status)}
			}
			status = s
		}
		return status, nil
	}
	return writeTool("move_target",
		"Move a target of this project on its board: a new status, a board column, or both.",
		deps,
		func(a *moveArgs) error {
			if err := needReason(&a.Reason); err != nil {
				return err
			}
			if a.TargetID <= 0 {
				return errors.New("target_id is required")
			}
			a.Status = strings.TrimSpace(a.Status)
			if a.Status == "" && a.ColumnID == 0 {
				return errors.New("give status, column_id or both")
			}
			if a.Status != "" && !slices.Contains(db.BoardStatusOrder, a.Status) {
				return fmt.Errorf("status takes %s, not %q", strings.Join(db.BoardStatusOrder, ", "), a.Status)
			}
			return nil
		},
		func(ctx context.Context, d *db.DB, a moveArgs, wb int64) error {
			_, err := scope(ctx, d, a, wb)
			return err
		},
		func(ctx context.Context, d *db.DB, _ ToolDeps, a moveArgs, call tools.Call) (any, error) {
			diff, changed, err := setupWrite(ctx, d, call.ActionID, "move_target", func(tx *sql.Tx) (any, any, bool, error) {
				status, err := scope(ctx, tx, a, call.Binding.WorkbenchID)
				if err != nil {
					return nil, nil, false, err
				}
				before, err := readPlace(ctx, tx, a.TargetID)
				if err != nil {
					return nil, nil, false, err
				}
				if err := movePlace(tx, place{TargetID: a.TargetID, Status: status, ColumnID: a.ColumnID}); err != nil {
					return nil, nil, false, err
				}
				after, err := readPlace(ctx, tx, a.TargetID)
				if err != nil {
					return nil, nil, false, err
				}
				return before, after, !before.same(after), nil
			})
			if err != nil {
				return nil, err
			}
			if !changed {
				return setupResult{Line: fmt.Sprintf("#%d is already there · nothing changed", a.TargetID)}, nil
			}
			return setupResult{Line: fmt.Sprintf("Moved #%d", a.TargetID), Diff: diff}, nil
		})
}

// --- set_instructions ---

type instructionsArgs struct {
	Field  string `json:"field" jsonschema:"session (what every session of the project is told) or procedure (the target procedure)"`
	Text   string `json:"text" jsonschema:"the whole new text; empty clears it"`
	Reason string `json:"reason"`
}

// textState is a text's undo side; Field names the instruction.
type textState struct {
	Field string `json:"field,omitempty"`
	Text  string `json:"text"`
}

func instructionColumn(field string) string {
	if field == string(db.InstructionSession) {
		return "session_instructions"
	}
	return "target_procedure"
}

func readInstruction(ctx context.Context, q db.Querier, wb int64, field string) (string, error) {
	var text string
	col := instructionColumn(field)
	if err := q.QueryRowContext(ctx, `SELECT COALESCE(`+col+`, '') FROM projects WHERE id = ?`, wb).Scan(&text); err != nil {
		return "", fmt.Errorf("reading the project's %s instructions: %w", field, err)
	}
	return text, nil
}

func setInstructionsTool(deps ToolDeps) *tools.Tool {
	return writeTool("set_instructions",
		"Replace this project's session instructions (field session) or its target procedure (field procedure) with the whole new text.",
		deps,
		func(a *instructionsArgs) error {
			if err := needReason(&a.Reason); err != nil {
				return err
			}
			a.Field = strings.TrimSpace(a.Field)
			if a.Field != string(db.InstructionSession) && a.Field != string(db.InstructionProcedure) {
				return fmt.Errorf("field takes session or procedure, not %q", a.Field)
			}
			return nil
		},
		func(context.Context, *db.DB, instructionsArgs, int64) error { return nil },
		func(ctx context.Context, d *db.DB, _ ToolDeps, a instructionsArgs, call tools.Call) (any, error) {
			wb := call.Binding.WorkbenchID
			diff, changed, err := setupWrite(ctx, d, call.ActionID, "set_instructions", func(tx *sql.Tx) (any, any, bool, error) {
				before, err := readInstruction(ctx, tx, wb, a.Field)
				if err != nil {
					return nil, nil, false, err
				}
				if _, err := db.SwapWorkbenchInstructionTx(tx, wb, db.InstructionField(a.Field), before, a.Text); err != nil {
					return nil, nil, false, err //nolint:wrapcheck // names the workbench
				}
				after, err := readInstruction(ctx, tx, wb, a.Field)
				if err != nil {
					return nil, nil, false, err
				}
				return textState{a.Field, before}, textState{a.Field, after}, before != after, nil
			})
			if err != nil {
				return nil, err
			}
			what := instructionTitles[a.Field]
			if !changed {
				return setupResult{Line: what + " are already this text · nothing changed"}, nil
			}
			return setupResult{Line: "Changed the " + strings.ToLower(what), Diff: diff}, nil
		})
}

var instructionTitles = map[string]string{"session": "Session instructions", "procedure": "Target procedure"}

// --- set_board_columns ---

type boardArgs struct {
	Columns []boardColumnArg `json:"columns" jsonschema:"the whole column set, in order; a column that exists keeps its id"`
	Hidden  []string         `json:"hidden,omitempty" jsonschema:"statuses shown with no column: in_review and blocked only"`
	Reason  string           `json:"reason"`
}

type boardColumnArg struct {
	ID          int64  `json:"id,omitempty" jsonschema:"the column's id (workbench_board lists them); empty = a new column"`
	Status      string `json:"status" jsonschema:"the status the column belongs to"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
}

func (a boardArgs) definition() db.BoardColumns {
	out := db.BoardColumns{Columns: make([]db.BoardColumn, 0, len(a.Columns)), Hidden: a.Hidden}
	for _, c := range a.Columns {
		out.Columns = append(out.Columns, db.BoardColumn{ID: c.ID, Status: c.Status, Title: c.Title, Description: c.Description})
	}
	if out.Hidden == nil {
		out.Hidden = []string{}
	}
	return out
}

// boardState is the board's undo side: Cards, the targets each column held
// (before only), so an undo that brings a deleted column back puts them back.
type boardState struct {
	Columns db.BoardColumns   `json:"columns"`
	Cards   map[int64][]int64 `json:"cards,omitempty"`
}

func setBoardColumnsTool(deps ToolDeps) *tools.Tool {
	return writeTool("set_board_columns",
		"Replace this project's board columns with the whole new set (workbench_board shows the current one with the column ids).",
		deps,
		func(a *boardArgs) error { return needReason(&a.Reason) },
		func(context.Context, *db.DB, boardArgs, int64) error { return nil },
		func(ctx context.Context, d *db.DB, _ ToolDeps, a boardArgs, call tools.Call) (any, error) {
			wb := call.Binding.WorkbenchID
			diff, changed, err := setupWrite(ctx, d, call.ActionID, "set_board_columns", func(tx *sql.Tx) (any, any, bool, error) {
				before, err := db.BoardColumnsTx(tx, wb)
				if err != nil {
					return nil, nil, false, err //nolint:wrapcheck // names the workbench
				}
				cards, err := db.BoardColumnTargetsTx(tx, wb)
				if err != nil {
					return nil, nil, false, err //nolint:wrapcheck // as above
				}
				after, err := db.ReplaceBoardColumnsTx(tx, wb, a.definition())
				var bad *db.BoardColumnsError
				if errors.As(err, &bad) {
					return nil, nil, false, &tools.ValidationError{Msg: bad.Msg}
				}
				if err != nil {
					return nil, nil, false, err //nolint:wrapcheck // as above
				}
				return boardState{before, cards}, boardState{Columns: after}, !before.SameAs(after), nil
			})
			if err != nil {
				return nil, err
			}
			if !changed {
				return setupResult{Line: "The board columns are already these · nothing changed"}, nil
			}
			return setupResult{Line: "Changed the board columns", Diff: diff}, nil
		})
}

// --- set_project_goal ---

type projectGoalArgs struct {
	Text   string `json:"text" jsonschema:"the project's Watchman goal, whole; empty clears it"`
	Reason string `json:"reason"`
}

func setProjectGoalTool(deps ToolDeps) *tools.Tool {
	return writeTool("set_project_goal",
		"Replace this project's Watchman goal (what the Watchman steers every session of the project toward) with the whole new text.",
		deps,
		func(a *projectGoalArgs) error {
			if err := db.ValidWatchmanInstruction(a.Text); err != nil {
				return err //nolint:wrapcheck // says what is wrong with the text
			}
			return needReason(&a.Reason)
		},
		func(context.Context, *db.DB, projectGoalArgs, int64) error { return nil },
		func(ctx context.Context, d *db.DB, _ ToolDeps, a projectGoalArgs, call tools.Call) (any, error) {
			wb := call.Binding.WorkbenchID
			diff, changed, err := setupWrite(ctx, d, call.ActionID, "set_project_goal", func(tx *sql.Tx) (any, any, bool, error) {
				before, err := db.WatchmanInstructionText(tx, "workbench", wb)
				if err != nil {
					return nil, nil, false, err //nolint:wrapcheck // names the workbench
				}
				if err := db.SetWatchmanInstructionTx(tx, "workbench", wb, a.Text); err != nil {
					return nil, nil, false, err //nolint:wrapcheck // as above
				}
				after, err := db.WatchmanInstructionText(tx, "workbench", wb)
				if err != nil {
					return nil, nil, false, err //nolint:wrapcheck // as above
				}
				return textState{Text: before}, textState{Text: after}, before != after, nil
			})
			if err != nil {
				return nil, err
			}
			if !changed {
				return setupResult{Line: "The project goal is already this text · nothing changed"}, nil
			}
			return setupResult{Line: "Changed the project goal", Diff: diff}, nil
		})
}

// --- add_hard_limit ---

type limitArgs struct {
	Kind    string `json:"kind" jsonschema:"command (a shell command's leading words) or tool (an agent tool's name)"`
	Pattern string `json:"pattern" jsonschema:"what the Watchman must never let through on its own; one line"`
	Reason  string `json:"reason"`
}

// limitState is add_hard_limit's undo side: the limit it created.
type limitState struct {
	ID      int64  `json:"id"`
	Kind    string `json:"kind"`
	Pattern string `json:"pattern"`
}

// limitsPlace is where the owner removes a limit by hand.
const limitsPlace = "Project setup → Watchman → Limits"

func addHardLimitTool(deps ToolDeps) *tools.Tool {
	return writeTool("add_hard_limit",
		"Add a hard limit: a command or a tool the Watchman never lets through on its own, in every project. The chat can add limits, never remove or change one.",
		deps,
		func(a *limitArgs) error {
			if err := needReason(&a.Reason); err != nil {
				return err
			}
			a.Kind, a.Pattern = strings.TrimSpace(a.Kind), strings.TrimSpace(a.Pattern)
			return watchman.ValidateLimitPattern(a.Kind, a.Pattern) //nolint:wrapcheck // worded for the chat
		},
		func(context.Context, *db.DB, limitArgs, int64) error { return nil },
		func(ctx context.Context, d *db.DB, deps ToolDeps, a limitArgs, call tools.Call) (any, error) {
			if deps.Workspace == "" {
				return nil, errors.New("this chat has no workspace for the guard's file")
			}
			id, created, err := watchmanact.AddOwnerLimit(ctx, deps.Workspace, d, a.Kind, a.Pattern, "chat")
			var warn *watchmanact.SidecarWarning
			if err != nil && !errors.As(err, &warn) {
				return nil, err //nolint:wrapcheck // worded for the owner
			}
			if !created {
				return setupResult{Line: "Already a limit · nothing changed"}, nil
			}
			line := "Limit added, all projects"
			if warn != nil {
				line += ". The guard's file was not rewritten (" + warn.Error() + "); the daemon rewrites it at its next cycle"
			}
			if err := writeUndo(d, call.ActionID, "add_hard_limit", struct{}{}, limitState{id, a.Kind, a.Pattern}); err != nil {
				line += fmt.Sprintf(". It cannot be undone from the chat (%v); remove it in %s", err, limitsPlace)
			}
			return setupResult{Line: line, Diff: "Hard limits: + " + a.Kind + " " + clipLine(a.Pattern)}, nil
		})
}

// --- SettingDiff ---

// diffClip is how many characters of a long text a diff shows.
const diffClip = 120

func clipLine(s string) string {
	r := []rune(s)
	if len(r) <= diffClip {
		return s
	}
	return string(r[:diffClip-1]) + "…"
}

// SettingDiff is the one-line change of a setup edit's undo row (before and
// after as stored), "" for a kind without one: "Who merges: Watchman, into
// the umbrella → you"; a long text gives its first changed line, clipped to
// 120 characters. It is stored in the action's result as diff, so the Mac
// and the phone show the same text.
func SettingDiff(kind, beforeJSON, afterJSON string) string {
	switch kind {
	case "set_watchman_setting":
		var b, a settingState
		if json.Unmarshal([]byte(beforeJSON), &b) != nil || json.Unmarshal([]byte(afterJSON), &a) != nil {
			return ""
		}
		return settingTitles[a.Key] + ": " + settingLabel(b.Key, b.Value) + " → " + settingLabel(a.Key, a.Value)
	case "set_instructions", "set_project_goal":
		var b, a textState
		if json.Unmarshal([]byte(beforeJSON), &b) != nil || json.Unmarshal([]byte(afterJSON), &a) != nil {
			return ""
		}
		title := "Project goal"
		if kind == "set_instructions" {
			title = instructionTitles[a.Field]
		}
		return title + ": " + textDiff(b.Text, a.Text)
	case "set_board_columns":
		var b, a boardState
		if json.Unmarshal([]byte(beforeJSON), &b) != nil || json.Unmarshal([]byte(afterJSON), &a) != nil {
			return ""
		}
		return "Board columns: " + boardDiff(b.Columns, a.Columns)
	case "move_target":
		var b, a place
		if json.Unmarshal([]byte(beforeJSON), &b) != nil || json.Unmarshal([]byte(afterJSON), &a) != nil {
			return ""
		}
		return fmt.Sprintf("#%d: %s → %s", a.TargetID, placeLabel(b), placeLabel(a))
	}
	return ""
}

// textDiff is the first line after changes, "removed <line>" when after
// only lost lines, or "cleared".
func textDiff(before, after string) string {
	if strings.TrimSpace(after) == "" {
		return "cleared"
	}
	bl, al := strings.Split(before, "\n"), strings.Split(after, "\n")
	i := 0
	for i < len(bl) && i < len(al) && bl[i] == al[i] {
		i++
	}
	if i < len(al) {
		return clipLine(strings.TrimSpace(al[i]))
	}
	return "removed " + clipLine(strings.TrimSpace(bl[i]))
}

// boardDiff is the board's titles before → after; when the titles read
// the same, the first column whose description changed.
func boardDiff(before, after db.BoardColumns) string {
	b, a := columnsLine(before), columnsLine(after)
	if b != a {
		return clipLine(b) + " → " + clipLine(a)
	}
	for _, c := range after.Columns {
		for _, o := range before.Columns {
			if o.ID == c.ID && o.Description != c.Description {
				return c.Title + "'s description: " + textDiff(o.Description, c.Description)
			}
		}
	}
	return clipLine(a)
}

func columnsLine(c db.BoardColumns) string {
	names := make([]string, 0, len(c.Columns)+1)
	for _, col := range c.Columns {
		names = append(names, col.Title)
	}
	if len(names) == 0 {
		names = append(names, "the standard ones")
	}
	s := strings.Join(names, ", ")
	if len(c.Hidden) > 0 {
		hidden := make([]string, 0, len(c.Hidden))
		for _, h := range c.Hidden {
			hidden = append(hidden, db.BoardStatusLabels[h])
		}
		s += " (hidden: " + strings.Join(hidden, ", ") + ")"
	}
	return s
}

func placeLabel(p place) string {
	s := db.BoardStatusLabels[p.Status]
	if s == "" {
		s = p.Status
	}
	if p.Column != "" {
		s += " · " + p.Column
	}
	return s
}
