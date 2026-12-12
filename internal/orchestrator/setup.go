package orchestrator

import (
	"context"

	"watchtower/internal/db"
	"watchtower/internal/watchman"
)

// SetupRecord is the Project setup card's read (spec §6.6): the same JSON on
// the Mac and the phone. Every field is always present: "" , false, [] —
// never null.
type SetupRecord struct {
	WorkbenchID  int64         `json:"workbench_id"`
	Instructions string        `json:"instructions"`
	Procedure    string        `json:"procedure"`
	Columns      []SetupColumn `json:"columns"`
	Goal         string        `json:"goal"`
	Watchman     SetupWatchman `json:"watchman"`
}

// SetupColumn is one of the workbench's own board columns.
type SetupColumn struct {
	ID          int64  `json:"id"`
	Title       string `json:"title"`
	Status      string `json:"status"`
	Description string `json:"description"`
}

// SetupWatchman is the Watchman half of the setup card.
type SetupWatchman struct {
	// Settings has every key of watchman.ProjectSettingKeys.
	Settings      map[string]SetupSetting `json:"settings"`
	ReviewPreFill SetupReviewPreFill      `json:"review_pre_fill"`
	LastSaved     string                  `json:"last_saved"`
	Armed         bool                    `json:"armed"`
	PreFill       string                  `json:"pre_fill"`
	PreFillHint   string                  `json:"pre_fill_hint"`
	// Limits are the owner's own (watchman_extra_limits), not the built-in table.
	Limits       []SetupLimit `json:"limits"`
	LearningLine string       `json:"learning_line"`
}

// SetupSetting is a setting's effective value; Source is project or default.
type SetupSetting struct {
	Value  string `json:"value"`
	Source string `json:"source"`
}

// SetupReviewPreFill is the choice each review key is shown with.
type SetupReviewPreFill struct {
	Design string `json:"design"`
	Spec   string `json:"spec"`
	Plan   string `json:"plan"`
	Hint   string `json:"hint"`
}

// SetupLimit is one limit the owner added.
type SetupLimit struct {
	ID      int64  `json:"id"`
	Kind    string `json:"kind"`
	Pattern string `json:"pattern"`
}

// Setup reads workbench wb's setup card. A failed learning line is logged
// through logf and reads as "": the rest of the card still shows.
func Setup(_ context.Context, d *db.DB, wb int64, logf func(string, ...any)) (SetupRecord, error) {
	settings, err := db.WatchmanEffectiveSettings(d, wb)
	if err != nil {
		return SetupRecord{}, err
	}
	instr, err := d.GetWorkbenchInstructions(wb)
	if err != nil {
		return SetupRecord{}, err
	}
	goal, err := db.WatchmanInstructionText(d, "workbench", wb)
	if err != nil {
		return SetupRecord{}, err
	}
	cols, err := d.GetBoardColumns(wb)
	if err != nil {
		return SetupRecord{}, err
	}
	limits, err := d.WatchmanExtraLimits()
	if err != nil {
		return SetupRecord{}, err
	}
	line, err := watchman.LearningLine(d, wb)
	if err != nil {
		logf("orchestrator: learning line of workbench %d: %v", wb, err)
		line = ""
	}

	rec := SetupRecord{
		WorkbenchID:  wb,
		Instructions: instr.Session,
		Procedure:    instr.Procedure,
		Columns:      make([]SetupColumn, 0, len(cols.Columns)),
		Goal:         goal,
		Watchman: SetupWatchman{
			Settings: make(map[string]SetupSetting, len(watchman.ProjectSettingKeys)),
			ReviewPreFill: SetupReviewPreFill{
				Design: settings.ReviewPreFill[db.WatchmanReviewKeys["design"]],
				Spec:   settings.ReviewPreFill[db.WatchmanReviewKeys["spec"]],
				Plan:   settings.ReviewPreFill[db.WatchmanReviewKeys["plan"]],
				Hint:   settings.ReviewPreFillHint,
			},
			LastSaved:    settings.LastSaved,
			Armed:        settings.Armed,
			PreFill:      settings.PreFill,
			PreFillHint:  settings.PreFillHint,
			Limits:       make([]SetupLimit, 0, len(limits)),
			LearningLine: line,
		},
	}
	for _, c := range cols.Columns {
		rec.Columns = append(rec.Columns, SetupColumn{ID: c.ID, Title: c.Title, Status: c.Status, Description: c.Description})
	}
	for key := range watchman.ProjectSettingKeys {
		v := settings.Values[key]
		rec.Watchman.Settings[key] = SetupSetting{Value: v.Value, Source: v.Source}
	}
	for _, l := range limits {
		rec.Watchman.Limits = append(rec.Watchman.Limits, SetupLimit{ID: l.ID, Kind: l.Kind, Pattern: l.Pattern})
	}
	return rec, nil
}
