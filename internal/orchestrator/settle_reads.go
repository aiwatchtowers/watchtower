package orchestrator

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"watchtower/internal/db"
)

// The reads AfterInterrupted (settle.go) uses to say what an interrupted
// console setup action left. The console's setup tools were removed
// (#3058); its old action rows still settle and still show.

// withTxContext runs fn in one write transaction opened with ctx: a ctx
// cancelled before the commit rolls it back.
func withTxContext(ctx context.Context, d *db.DB, fn func(tx *sql.Tx) error) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("beginning transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit() //nolint:wrapcheck // the commit's own error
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

// place is a target's board place: its status and column (0 = the status's
// first column); Column is the column's title.
type place struct {
	TargetID int64  `json:"target_id"`
	Status   string `json:"status"`
	ColumnID int64  `json:"column_id"`
	Column   string `json:"column,omitempty"`
}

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

var instructionTitles = map[string]string{"session": "Session instructions", "procedure": "Target procedure"}

func readInstruction(ctx context.Context, q db.Querier, wb int64, field string) (string, error) {
	col := "target_procedure"
	if field == string(db.InstructionSession) {
		col = "session_instructions"
	}
	var text string
	if err := q.QueryRowContext(ctx, `SELECT COALESCE(`+col+`, '') FROM projects WHERE id = ?`, wb).Scan(&text); err != nil {
		return "", fmt.Errorf("reading the project's %s instructions: %w", field, err)
	}
	return text, nil
}

// limitsPlace is where the owner removes a limit by hand.
const limitsPlace = "Project setup → Watchman → Limits"

// diffClip is how many characters of a long text a line shows.
const diffClip = 120

func clipLine(s string) string {
	r := []rune(s)
	if len(r) <= diffClip {
		return s
	}
	return string(r[:diffClip-1]) + "…"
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
