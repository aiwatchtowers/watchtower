package cmd

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/db"
	"watchtower/internal/watchman"
	"watchtower/internal/watchmanact"
)

// A project's Watchman settings and the owner's answer to a merge that waits
// for him (spec 2026-12-08-watchman-settings-design §3, §7). `settings set`
// and `merged` are owner verbs (AGENT-07); the Desktop runs all three.

var (
	watchmanSettingsGetFlagBench   int64
	watchmanSettingsGetFlagJSON    bool
	watchmanSettingsSetFlagBench   int64
	watchmanSettingsSetFlagKey     string
	watchmanSettingsSetFlagValue   string
	watchmanSettingsSetFlagInherit bool
	watchmanSettingsSetFlagIfUnset bool
	watchmanSettingsSetFlagSet     []string
	watchmanSettingsSetFlagGoal    string
	watchmanSettingsSetFlagJSON    bool
	watchmanMergedFlagItem         int64
	watchmanMergedFlagAnyway       bool
)

func init() {
	settings := &cobra.Command{
		Use:   "settings",
		Short: "A project's Watchman settings: what it may merge by itself and which documents it approves",
	}
	get := &cobra.Command{
		Use:   "get",
		Short: "Show a workbench's Watchman settings and where each comes from",
		Args:  cobra.NoArgs,
		RunE:  runWatchmanSettingsGet,
	}
	get.Flags().Int64Var(&watchmanSettingsGetFlagBench, "workbench", 0, "workbench id")
	get.Flags().BoolVar(&watchmanSettingsGetFlagJSON, "json", false, "print JSON")
	_ = get.MarkFlagRequired("workbench")
	set := &cobra.Command{
		Use:   "set",
		Short: "Save a workbench's Watchman settings, its goal, or both",
		Long: "--key auto_merge --value off|umbrella|all says what Watchman merges by itself: nothing, tasks into their\n" +
			"umbrella branch, or everything; --key auto_merge --inherit goes back to the default (all). --set KEY=VALUE\n" +
			"(repeatable) saves one setting more: review_design, review_spec and review_plan say who approves the design, the\n" +
			"spec and the plan (me or watchman); checkin_every says how often Watchman reports on a goal (off, 6h, 4h, 3h, 2h,\n" +
			"1h, 30m or 15m; 30m by default); parallel_sessions says how many sessions of one goal may run when Watchman starts another\n" +
			"(1 to 6; 3 by default; running sessions are never stopped by it). --goal TEXT saves the project goal (an empty one clears it, over 2000\n" +
			"characters it is clipped); without --goal it stays. All are saved together or not at all. Prints what each was\n" +
			"before. --if-unset saves each value only while the workbench has none of its own for that setting, and says what\n" +
			"stays. --json prints what was saved (stored) and, with --if-unset, the values that stay (kept).",
		Args: cobra.NoArgs,
		RunE: runWatchmanSettingsSet,
	}
	set.Flags().Int64Var(&watchmanSettingsSetFlagBench, "workbench", 0, "workbench id")
	set.Flags().StringVar(&watchmanSettingsSetFlagKey, "key", "", "the setting (auto_merge, review_design, review_spec, review_plan, checkin_every or parallel_sessions)")
	set.Flags().StringVar(&watchmanSettingsSetFlagValue, "value", "", "its value (auto_merge: off, umbrella or all; review_*: me or watchman; checkin_every: off, 6h, 4h, 3h, 2h, 1h, 30m or 15m; parallel_sessions: 1 to 6)")
	set.Flags().BoolVar(&watchmanSettingsSetFlagInherit, "inherit", false, "go back to the default")
	set.Flags().BoolVar(&watchmanSettingsSetFlagIfUnset, "if-unset", false, "save each value only while the workbench has none of its own")
	set.Flags().StringArrayVar(&watchmanSettingsSetFlagSet, "set", nil, "a setting as KEY=VALUE (repeatable)")
	set.Flags().BoolVar(&watchmanSettingsSetFlagJSON, "json", false, "print JSON")
	set.Flags().StringVar(&watchmanSettingsSetFlagGoal, "goal", "", "the project goal (empty = clear)")
	_ = set.MarkFlagRequired("workbench")
	settings.AddCommand(get, set)
	merged := &cobra.Command{
		Use:   "merged",
		Short: "Tell Watchman you merged what it left to you",
		Long: "Watchman looks for the merge on its next pass and finishes the target when it is there. --anyway finishes a\n" +
			"task whose merge it looked for and did not find; a pull request is never finished that way.",
		Args: cobra.NoArgs,
		RunE: runWatchmanMerged,
	}
	merged.Flags().Int64Var(&watchmanMergedFlagItem, "item", 0, "the Watchman item's id")
	merged.Flags().BoolVar(&watchmanMergedFlagAnyway, "anyway", false, "finish a task although its merge was not found")
	_ = merged.MarkFlagRequired("item")
	watchmanCmd.AddCommand(settings, merged)
}

// watchmanSettingsJSON is `watchman settings get --json` (keys pinned by
// TestWatchmanSettings_JSONKeysPinned; the Desktop's setup card reads it).
type watchmanSettingsJSON struct {
	WorkbenchID      int64             `json:"workbench_id"`
	AutoMerge        string            `json:"auto_merge"`
	CheckinEvery     string            `json:"checkin_every"`     // off, 15m, 30m, 1h, 2h, 3h, 4h or 6h
	ParallelSessions string            `json:"parallel_sessions"` // 1 to 6
	Sources          map[string]string `json:"sources"`           // by key: project | default
	LastSaved        map[string]string `json:"last_saved"`        // by key; "" = no project saved one yet
	Armed            bool              `json:"armed"`
	PreFill          struct {
		AutoMerge string `json:"auto_merge"`
		Hint      string `json:"hint"`
	} `json:"pre_fill"`
	Reviews       watchmanReviewsJSON `json:"reviews"`
	ReviewPreFill struct {
		watchmanReviewsJSON
		Hint string `json:"hint"` // "" when all three are stored
	} `json:"review_pre_fill"`
	LearningLine string `json:"learning_line"` // watchman.LearningLine
}

// watchmanReviewsJSON says who approves each document: me or watchman.
type watchmanReviewsJSON struct {
	Design string `json:"design"`
	Spec   string `json:"spec"`
	Plan   string `json:"plan"`
}

func runWatchmanSettingsGet(cmd *cobra.Command, _ []string) error {
	_, database, err := openWatchmanLimitsDB()
	if err != nil {
		return err
	}
	defer database.Close()
	s, err := db.WatchmanEffectiveSettings(database, watchmanSettingsGetFlagBench)
	if err != nil {
		return noWorkbench(err, watchmanSettingsGetFlagBench)
	}
	if !watchmanSettingsGetFlagJSON {
		for _, key := range []string{"auto_merge", "review_design", "review_spec", "review_plan", "checkin_every", "parallel_sessions"} {
			fmt.Fprintf(cmd.OutOrStdout(), "%s: %s (%s)\n", key, s.Values[key].Value, s.Values[key].Source)
		}
		return nil
	}
	out := watchmanSettingsJSON{WorkbenchID: watchmanSettingsGetFlagBench, AutoMerge: s.Values["auto_merge"].Value, CheckinEvery: s.Values["checkin_every"].Value,
		ParallelSessions: s.Values["parallel_sessions"].Value,
		Sources:          map[string]string{}, LastSaved: map[string]string{"auto_merge": s.LastSaved}, Armed: s.Armed}
	for key, v := range s.Values {
		out.Sources[key] = v.Source
	}
	for _, key := range db.WatchmanReviewKeys {
		out.LastSaved[key] = s.ReviewLastSaved[key]
	}
	out.Reviews = watchmanReviewsJSON{Design: s.Values["review_design"].Value, Spec: s.Values["review_spec"].Value, Plan: s.Values["review_plan"].Value}
	out.ReviewPreFill.watchmanReviewsJSON = watchmanReviewsJSON{Design: s.ReviewPreFill["review_design"], Spec: s.ReviewPreFill["review_spec"],
		Plan: s.ReviewPreFill["review_plan"]}
	out.ReviewPreFill.Hint = s.ReviewPreFillHint
	out.PreFill.AutoMerge, out.PreFill.Hint = s.PreFill, s.PreFillHint
	if out.LearningLine, err = watchman.LearningLine(database, watchmanSettingsGetFlagBench); err != nil {
		return err
	}
	return writeJSON(cmd.OutOrStdout(), out)
}

// watchmanSettingsToSet folds --key with --value or --inherit and every --set
// into one map; keys is the order they were given in.
func watchmanSettingsToSet(valueGiven bool) (settings map[string]string, keys []string, err error) {
	key, value := watchmanSettingsSetFlagKey, watchmanSettingsSetFlagValue
	if key != "" && !exactlyOne(valueGiven, watchmanSettingsSetFlagInherit) {
		return nil, nil, errors.New("--key needs exactly one of --value V or --inherit")
	}
	if key == "" && (valueGiven || watchmanSettingsSetFlagInherit) {
		return nil, nil, errors.New("--value and --inherit need --key")
	}
	if valueGiven && value == "" {
		return nil, nil, errors.New("--value is empty; use --inherit to drop the project's own value")
	}
	settings = map[string]string{}
	if key != "" {
		settings[key], keys = value, []string{key}
	}
	for _, pair := range watchmanSettingsSetFlagSet {
		key, value, _ := strings.Cut(pair, "=")
		if key == "" || value == "" {
			return nil, nil, fmt.Errorf("--set takes KEY=VALUE, not %q", pair)
		}
		if _, twice := settings[key]; twice {
			return nil, nil, fmt.Errorf("the setting %s is given twice", key)
		}
		settings[key], keys = value, append(keys, key)
	}
	return settings, keys, nil
}

// watchmanSettingsSetJSON is `watchman settings set --json`.
type watchmanSettingsSetJSON struct {
	Stored []string          `json:"stored"`        // the keys saved, and "goal"
	Kept   map[string]string `json:"kept,omitzero"` // with --if-unset only: the project's own values, by key
}

func runWatchmanSettingsSet(cmd *cobra.Command, _ []string) error {
	if err := refuseUnderAgent("change the Watchman settings"); err != nil {
		return err
	}
	settings, keys, err := watchmanSettingsToSet(cmd.Flags().Changed("value"))
	if err != nil {
		return err
	}
	var goal *string
	if cmd.Flags().Changed("goal") {
		goal = &watchmanSettingsSetFlagGoal
	}
	if len(settings) == 0 && goal == nil {
		return errors.New("name what to save: --key with --value or --inherit, --set, --goal, or several of them")
	}
	if watchmanSettingsSetFlagIfUnset && (len(settings) == 0 || watchmanSettingsSetFlagInherit || goal != nil) {
		return errors.New("--if-unset goes with --key and --value and with --set only")
	}
	_, database, err := openWatchmanLimitsDB()
	if err != nil {
		return err
	}
	defer database.Close()
	out := watchmanSettingsSetJSON{Stored: []string{}}
	var prev map[string]string
	if watchmanSettingsSetFlagIfUnset {
		out.Kept, err = setWatchmanSettingsIfUnset(database, watchmanSettingsSetFlagBench, settings)
	} else {
		prev, err = watchmanact.SaveProjectSetup(database, watchmanSettingsSetFlagBench, settings, goal, time.Now())
	}
	if err != nil {
		return noWorkbench(err, watchmanSettingsSetFlagBench)
	}
	for _, key := range keys {
		if _, kept := out.Kept[key]; !kept {
			out.Stored = append(out.Stored, key)
		}
	}
	if goal != nil {
		out.Stored = append(out.Stored, "goal")
	}
	if watchmanSettingsSetFlagJSON {
		return writeJSON(cmd.OutOrStdout(), out)
	}
	printWatchmanSettingsSet(cmd.OutOrStdout(), keys, out, prev)
	return nil
}

// printWatchmanSettingsSet says what was saved, with the value before from
// prev, and what --if-unset left alone.
func printWatchmanSettingsSet(w io.Writer, keys []string, out watchmanSettingsSetJSON, prev map[string]string) {
	left := "Nothing saved"
	if len(out.Stored) > 0 {
		left = "Not saved"
		fmt.Fprintf(w, "Watchman settings of workbench %d saved.\n", watchmanSettingsSetFlagBench)
	}
	for _, name := range out.Stored {
		if was := prev[name]; was != "" {
			fmt.Fprintf(w, "%s was %q\n", name, was)
		} else {
			fmt.Fprintf(w, "%s was not set\n", name)
		}
	}
	for _, key := range keys {
		if value, kept := out.Kept[key]; kept {
			fmt.Fprintf(w, "%s: %s of workbench %d is already set and stays %q.\n", left, key, watchmanSettingsSetFlagBench, value)
		}
	}
}

// setWatchmanSettingsIfUnset stores each setting only while the workbench has
// no value of its own for that key, the read and the writes in one write
// transaction: of two first choices the earlier one wins. kept is the values
// that stay, by key; every other one was stored.
func setWatchmanSettingsIfUnset(d *db.DB, workbench int64, settings map[string]string) (kept map[string]string, err error) {
	for key, value := range settings {
		if err := db.ValidWatchmanProjectSetting(key, value); err != nil {
			return nil, err
		}
	}
	kept = map[string]string{}
	err = d.WithTx(func(tx *sql.Tx) error {
		s, err := db.WatchmanEffectiveSettings(tx, workbench)
		if err != nil {
			return err
		}
		for key, value := range settings {
			if now := s.Values[key]; now.Source == "project" {
				kept[key] = now.Value
				continue
			}
			if _, err := db.SetWatchmanProjectSetting(tx, workbench, key, value, time.Now()); err != nil {
				return err
			}
		}
		return nil
	})
	return kept, err
}

// noWorkbench words db.ErrWorkbenchNotFound for the owner; any other error
// stays.
func noWorkbench(err error, id int64) error {
	if errors.Is(err, db.ErrWorkbenchNotFound) {
		return fmt.Errorf("there is no workbench %d", id)
	}
	return err
}

func runWatchmanMerged(cmd *cobra.Command, _ []string) error {
	if err := refuseUnderAgent("answer a merge for Watchman"); err != nil {
		return err
	}
	_, database, err := openWatchmanLimitsDB()
	if err != nil {
		return err
	}
	defer database.Close()
	refusal, err := watchmanact.RequestOwnerMerge(cmd.Context(), database, watchmanMergedFlagItem, watchmanMergedFlagAnyway, time.Now())
	if err != nil {
		return err
	}
	if refusal != "" {
		return fmt.Errorf("item %d: %s", watchmanMergedFlagItem, refusal)
	}
	if watchmanMergedFlagAnyway {
		fmt.Fprintf(cmd.OutOrStdout(), "Item %d: Watchman finishes it on its next pass.\n", watchmanMergedFlagItem)
	} else {
		fmt.Fprintf(cmd.OutOrStdout(), "Item %d: Watchman looks for the merge on its next pass.\n", watchmanMergedFlagItem)
	}
	return nil
}
