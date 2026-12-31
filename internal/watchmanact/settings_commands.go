package watchmanact

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/logredact"
	"watchtower/internal/tower"
	"watchtower/internal/tower/api"
)

// The owner's writes of a project's Watchman setup and his answer to a merge
// that waits for him (spec 2026-12-08-watchman-settings-design §3, §6, §7):
// the CLI verbs (`watchman settings set`, `watchman merged`) and the tower
// commands share them.

// permissionsGrant is the hub grant both commands need: each changes what
// Watchman may do without the owner.
const permissionsGrant = "permissions"

// RegisterCommands registers watchman.settings_set and watchman.merged.
func RegisterCommands(r *tower.Registry) {
	tower.Register(r, "watchman.settings_set", settingsSet, tower.Spec{Idempotent: true, Grant: permissionsGrant,
		ChangeTables: []string{"watchman_project_settings", "watchman_instructions"}, Check: noNullSetting})
	// The pass that serves the gesture settles the target, hence its tables.
	tower.Register(r, "watchman.merged", merged, tower.Spec{Idempotent: true, Grant: permissionsGrant,
		ChangeTables: []string{"watchman_items", "targets", "inbox_items", "target_status_history"}})
}

// ownerAllowed admits the owner: his phone with the permissions grant, or the
// signed Desktop on the socket. Any other caller (an agent's process on the
// socket too) is refused, so it cannot loosen its own guard.
func ownerAllowed(ctx context.Context, o tower.Origin, what string) error {
	if o.Transport == "hub" {
		if slices.Contains(o.Grants, permissionsGrant) {
			return nil
		}
		return tower.Refuse(api.CodeNotPermitted, "Couldn't "+what+": this phone is not allowed to decide for Watchman.")
	}
	if o.Desktop != nil && o.Desktop(ctx) == nil {
		return nil
	}
	return tower.Refuse(api.CodeNotPermitted, "Couldn't "+what+": the owner decides in Watchtower Desktop.")
}

// noNullSetting refuses a null in settings: it decodes to "", which is back to
// the default and would loosen the project on a value a client lost, as a
// missing Value would.
func noNullSetting(params json.RawMessage) error {
	var raw struct {
		Settings map[string]json.RawMessage `json:"settings"`
	}
	if len(params) == 0 {
		return nil
	}
	if err := json.Unmarshal(params, &raw); err != nil {
		return tower.Refuse(api.CodeUnsupported, "Watchtower couldn't read this request.")
	}
	for _, key := range slices.Sorted(maps.Keys(raw.Settings)) {
		if string(raw.Settings[key]) == "null" {
			return tower.Refuse(api.CodeUnsupported, fmt.Sprintf("Couldn't save the Watchman settings: the setting %s has no value.", key))
		}
	}
	return nil
}

func settingsSet(ctx context.Context, c *tower.Ctx, req api.WatchmanSettingsSetRequest) (api.WatchmanSettingsSetResult, error) {
	const what = "save the Watchman settings"
	var res api.WatchmanSettingsSetResult
	if err := ownerAllowed(ctx, c.Origin, what); err != nil {
		return res, err
	}
	// A missing value is not "back to the default": that would loosen the
	// project on a field a client forgot.
	if (req.Key == "") != (req.Value == nil) {
		return res, tower.Refuse(api.CodeUnsupported, "Couldn't "+what+": a setting needs both its name and its value.")
	}
	settings := maps.Clone(req.Settings)
	if req.Key != "" {
		if _, twice := settings[req.Key]; twice {
			return res, tower.Refuse(api.CodeUnsupported, fmt.Sprintf("Couldn't %s: the setting %s is given twice.", what, req.Key))
		}
		if settings == nil {
			settings = map[string]string{}
		}
		settings[req.Key] = *req.Value
	}
	if err := validProjectSetup(settings, req.Goal); err != nil {
		return res, tower.Refuse(api.CodeUnsupported, fmt.Sprintf("Couldn't %s: %s.", what, logredact.Full(err)))
	}
	_, err := c.Write(ctx, func(tx *sql.Tx) (any, error) {
		prev, err := saveProjectSetupTx(tx, req.WorkbenchID, settings, req.Goal, c.Now())
		res.Prev = prev
		return res, err
	})
	if errors.Is(err, db.ErrWorkbenchNotFound) {
		return res, tower.Refuse(api.CodeNotFound, "Couldn't "+what+": this workbench is gone.")
	}
	return res, err
}

// SaveProjectSetup saves a project's setup in one transaction: settings by key
// ("" deletes a key's row, the default returns; a key not named is left alone)
// and the goal (nil leaves it, "" deletes it) all land or none does. prev is what each written one was, by key or "goal" ("" = not set). A
// workbench that is not there is db.ErrWorkbenchNotFound.
func SaveProjectSetup(d *db.DB, workbenchID int64, settings map[string]string, goal *string, now time.Time) (prev map[string]string, err error) {
	if err := validProjectSetup(settings, goal); err != nil {
		return nil, err
	}
	err = d.WithTx(func(tx *sql.Tx) (err error) {
		prev, err = saveProjectSetupTx(tx, workbenchID, settings, goal, now)
		return err
	})
	if err != nil {
		return nil, err
	}
	return prev, nil
}

// validProjectSetup refuses a save that names nothing, an unlisted setting or
// value, or a goal `watchman instruct` would refuse.
func validProjectSetup(settings map[string]string, goal *string) error {
	if len(settings) == 0 && goal == nil {
		return errors.New("there is nothing to save")
	}
	for key, value := range settings {
		if _, listed := db.WatchmanProjectSettingKeys[key]; value != "" || !listed {
			if err := db.ValidWatchmanProjectSetting(key, value); err != nil {
				return err
			}
		}
	}
	if goal != nil {
		return db.ValidWatchmanInstruction(*goal)
	}
	return nil
}

func saveProjectSetupTx(tx *sql.Tx, workbenchID int64, settings map[string]string, goal *string, now time.Time) (map[string]string, error) {
	var exists bool
	if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM projects WHERE id = ?)`, workbenchID).Scan(&exists); err != nil {
		return nil, fmt.Errorf("reading workbench %d: %w", workbenchID, err)
	}
	if !exists {
		return nil, fmt.Errorf("workbench %d: %w", workbenchID, db.ErrWorkbenchNotFound)
	}
	prev := map[string]string{}
	for key, value := range settings {
		was, err := db.SetWatchmanProjectSetting(tx, workbenchID, key, value, now)
		if err != nil {
			return nil, err
		}
		prev[key] = was
	}
	if goal != nil {
		was, err := db.WatchmanInstructionText(tx, "workbench", workbenchID)
		if err != nil {
			return nil, err
		}
		if err := db.SetWatchmanInstructionTx(tx, "workbench", workbenchID, *goal); err != nil {
			return nil, err
		}
		prev["goal"] = was
	}
	return prev, nil
}

func merged(ctx context.Context, c *tower.Ctx, req api.WatchmanMergedRequest) (api.WatchmanMergedResult, error) {
	const what = "tell Watchman about the merge"
	if err := ownerAllowed(ctx, c.Origin, what); err != nil {
		return api.WatchmanMergedResult{}, err
	}
	res := api.WatchmanMergedResult{Requested: true}
	// The gesture commits with its ledger row, so a retried check can never
	// overwrite a later settle.
	if _, err := c.Write(ctx, func(tx *sql.Tx) (any, error) {
		refusal, err := RequestOwnerMerge(ctx, tx, req.Item, req.Anyway, c.Now())
		if err != nil {
			return nil, err
		}
		if refusal != "" {
			return nil, tower.Refuse(api.CodeChanged, "Couldn't "+what+": "+refusal+".")
		}
		return res, nil
	}); err != nil {
		return api.WatchmanMergedResult{}, err
	}
	return res, nil
}

// RequestOwnerMerge stores the owner's "I merged it" (or, anyway, "Settle
// anyway") on item for the next pass to serve. refusal, when not empty, says
// why it does not apply; nothing is written then.
func RequestOwnerMerge(ctx context.Context, q db.Querier, item int64, anyway bool, now time.Time) (refusal string, err error) {
	ask, refusal := "check", "this merge isn't waiting for you"
	if anyway {
		ask, refusal = "settle", "only a task's merge that Watchman looked for and didn't find can be settled anyway"
	}
	ok, err := db.RequestWatchmanOwnerMergeCheckIn(ctx, q, item, ask, now)
	if err != nil {
		return "", err
	}
	if ok {
		return "", nil
	}
	back, err := db.WatchmanOwnerMergeTakenBackIn(ctx, q, item)
	if err != nil {
		return "", err
	}
	if back {
		return "this work is no longer handed to Watchman", nil
	}
	return refusal, nil
}
