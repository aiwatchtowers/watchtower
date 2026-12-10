package cmd

import (
	"database/sql"
	"errors"
	"fmt"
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
	watchmanSettingsSetFlagGoal    string
	watchmanMergedFlagItem         int64
	watchmanMergedFlagAnyway       bool
)

func init() {
	settings := &cobra.Command{
		Use:   "settings",
		Short: "A project's Watchman settings: what it may merge by itself",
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
		Short: "Save a workbench's Watchman setting, its goal, or both",
		Long: "--key auto_merge --value off|umbrella|all says what Watchman merges by itself: nothing, tasks into their\n" +
			"umbrella branch, or everything; --key auto_merge --inherit goes back to the default (all). --goal TEXT saves\n" +
			"the project goal (an empty one clears it, over 2000 characters it is clipped); without --goal it stays.\n" +
			"Both are saved together or not at all. Prints what each was before. --if-unset saves the --value only while the\n" +
			"workbench has none of its own; else it writes nothing and says what stays.",
		Args: cobra.NoArgs,
		RunE: runWatchmanSettingsSet,
	}
	set.Flags().Int64Var(&watchmanSettingsSetFlagBench, "workbench", 0, "workbench id")
	set.Flags().StringVar(&watchmanSettingsSetFlagKey, "key", "", "the setting (auto_merge)")
	set.Flags().StringVar(&watchmanSettingsSetFlagValue, "value", "", "its value (off, umbrella or all)")
	set.Flags().BoolVar(&watchmanSettingsSetFlagInherit, "inherit", false, "go back to the default")
	set.Flags().BoolVar(&watchmanSettingsSetFlagIfUnset, "if-unset", false, "save --value only while the workbench has none of its own")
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
	WorkbenchID int64             `json:"workbench_id"`
	AutoMerge   string            `json:"auto_merge"`
	Sources     map[string]string `json:"sources"` // by key: project | default
	LastSaved   struct {
		AutoMerge string `json:"auto_merge"` // "" = no project saved one yet
	} `json:"last_saved"`
	Armed   bool `json:"armed"`
	PreFill struct {
		AutoMerge string `json:"auto_merge"`
		Hint      string `json:"hint"`
	} `json:"pre_fill"`
	LearningLine string `json:"learning_line"` // watchman.LearningLine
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
	merge := s.Values["auto_merge"]
	if !watchmanSettingsGetFlagJSON {
		fmt.Fprintf(cmd.OutOrStdout(), "auto_merge: %s (%s)\n", merge.Value, merge.Source)
		return nil
	}
	out := watchmanSettingsJSON{WorkbenchID: watchmanSettingsGetFlagBench, AutoMerge: merge.Value,
		Sources: map[string]string{}, Armed: s.Armed}
	for key, v := range s.Values {
		out.Sources[key] = v.Source
	}
	out.LastSaved.AutoMerge = s.LastSaved
	out.PreFill.AutoMerge, out.PreFill.Hint = s.PreFill, s.PreFillHint
	if out.LearningLine, err = watchman.LearningLine(database, watchmanSettingsGetFlagBench); err != nil {
		return err
	}
	return writeJSON(cmd.OutOrStdout(), out)
}

func runWatchmanSettingsSet(cmd *cobra.Command, _ []string) error {
	if err := refuseUnderAgent("change the Watchman settings"); err != nil {
		return err
	}
	key, value := watchmanSettingsSetFlagKey, watchmanSettingsSetFlagValue
	valueGiven := cmd.Flags().Changed("value")
	if key != "" && !exactlyOne(valueGiven, watchmanSettingsSetFlagInherit) {
		return errors.New("--key needs exactly one of --value V or --inherit")
	}
	if key == "" && (valueGiven || watchmanSettingsSetFlagInherit) {
		return errors.New("--value and --inherit need --key")
	}
	if valueGiven && value == "" {
		return errors.New("--value is empty; use --inherit to drop the project's own value")
	}
	var goal *string
	if cmd.Flags().Changed("goal") {
		goal = &watchmanSettingsSetFlagGoal
	}
	if key == "" && goal == nil {
		return errors.New("name what to save: --key with --value or --inherit, --goal, or both")
	}
	if watchmanSettingsSetFlagIfUnset && (!valueGiven || goal != nil) {
		return errors.New("--if-unset goes with --key and --value only")
	}
	_, database, err := openWatchmanLimitsDB()
	if err != nil {
		return err
	}
	defer database.Close()
	if watchmanSettingsSetFlagIfUnset {
		kept, err := setWatchmanSettingIfUnset(database, watchmanSettingsSetFlagBench, key, value)
		if err != nil {
			return noWorkbench(err, watchmanSettingsSetFlagBench)
		}
		if kept != "" {
			fmt.Fprintf(cmd.OutOrStdout(), "Nothing saved: %s of workbench %d is already set and stays %q.\n",
				key, watchmanSettingsSetFlagBench, kept)
			return nil
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Watchman settings of workbench %d saved.\n%s was not set\n", watchmanSettingsSetFlagBench, key)
		return nil
	}
	prev, err := watchmanact.SaveProjectSetup(database, watchmanSettingsSetFlagBench, key, value, goal, time.Now())
	if err != nil {
		return noWorkbench(err, watchmanSettingsSetFlagBench)
	}
	w := cmd.OutOrStdout()
	fmt.Fprintf(w, "Watchman settings of workbench %d saved.\n", watchmanSettingsSetFlagBench)
	for _, name := range []string{key, "goal"} {
		switch was, saved := prev[name]; {
		case !saved:
		case was == "":
			fmt.Fprintf(w, "%s was not set\n", name)
		default:
			fmt.Fprintf(w, "%s was %q\n", name, was)
		}
	}
	return nil
}

// setWatchmanSettingIfUnset stores value only while the workbench has no value
// of its own for key, the read and the write in one write transaction: of two
// first choices the earlier one wins. kept is the value that stays ("" = value
// was stored).
func setWatchmanSettingIfUnset(d *db.DB, workbench int64, key, value string) (kept string, err error) {
	if err := db.ValidWatchmanProjectSetting(key, value); err != nil {
		return "", err
	}
	err = d.WithTx(func(tx *sql.Tx) error {
		s, err := db.WatchmanEffectiveSettings(tx, workbench)
		if err != nil {
			return err
		}
		if now := s.Values[key]; now.Source == "project" {
			kept = now.Value
			return nil
		}
		_, err = db.SetWatchmanProjectSetting(tx, workbench, key, value, time.Now())
		return err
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
