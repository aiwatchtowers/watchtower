package api

// The owner's Watchman writes (internal/watchmanact/settings_commands.go).
// Both need the permissions grant.

// WatchmanSettingsSetRequest saves one setting of a project, its goal, or both
// in one transaction (watchman.settings_set).
type WatchmanSettingsSetRequest struct {
	WriteParams
	WorkbenchID int64 `json:"workbench_id"`
	// Key names the setting (auto_merge) and comes with Value; both missing
	// leaves the settings alone.
	Key string `json:"key,omitempty"`
	// Value is one of the key's values (auto_merge: off, umbrella, all); ""
	// goes back to the default.
	Value *string `json:"value,omitempty"`
	// Goal is the project goal: missing leaves it, "" deletes it.
	Goal *string `json:"goal,omitempty"`
}

// WatchmanSettingsSetResult answers watchman.settings_set.
type WatchmanSettingsSetResult struct {
	// Prev is what each saved thing was before, by its key or "goal"; "" =
	// it was not set.
	Prev map[string]string `json:"prev"`
}

// WatchmanMergedRequest is the owner's "I merged it" on a merge that waits for
// him (watchman.merged); Anyway is "Settle anyway", for a task's merge that
// Watchman looked for and did not find.
type WatchmanMergedRequest struct {
	WriteParams
	Item   int64 `json:"item"`
	Anyway bool  `json:"anyway"`
}

// WatchmanMergedResult answers watchman.merged.
type WatchmanMergedResult struct {
	// Requested is true: the next pass serves it. Nothing is settled yet.
	Requested bool `json:"requested"`
}
