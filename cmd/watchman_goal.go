package cmd

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/logredact"
	"watchtower/internal/watchmanact"
	"watchtower/internal/watchmangoal"
)

// The goal and the acceptance criteria a target is handed to Watchman with
// (spec 2026-12-09-watchman-mode-design §§1, 2). Reading is open to agents;
// writing is the owner's (AGENT-07): an agent that could edit its own "Done
// when" would judge itself.

var (
	watchmanGoalFlagTarget   int64
	watchmanGoalFlagRevision int
	watchmanGoalFlagFile     string
	watchmanGoalFlagJSON     bool
	watchmanGoalFlagMode     string
)

// watchmanGoalCmd is the `watchman goal` group; the verbs of the other files
// register on it in their own init.
var watchmanGoalCmd = &cobra.Command{Use: "goal", Short: "A target's goal and its acceptance criteria"}

func init() {
	goal := watchmanGoalCmd
	get := &cobra.Command{
		Use:   "get",
		Short: "Show a target's goal and criteria",
		Args:  cobra.NoArgs,
		RunE:  func(cmd *cobra.Command, _ []string) error { return runWatchmanGoal(cmd, watchmanGoalGet) },
	}
	set := &cobra.Command{
		Use:   "set",
		Short: "Set a target's goal and criteria",
		Long: "Sets the goal and the whole criteria list of --target N from --file F (`-` = stdin), JSON " +
			`{"goal": "…", "criteria": ["…"]}. A criterion whose text is unchanged keeps its verdict. --revision is the ` +
			"one `goal get` showed; a goal written since is not overwritten.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return runWatchmanGoal(cmd, watchmanGoalSet) },
	}
	mergeCap := &cobra.Command{
		Use:   "merge-cap",
		Short: "Show or change who merges for a target's goal",
		Long: "Without --mode it shows the goal's own merge rule, what the project allows and what is in force. --mode project " +
			"drops the goal's rule, umbrella leaves the merges into main to you, off leaves you every merge. A goal " +
			"allows no more than its project (`watchman settings`, auto_merge); a wider rule is refused.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return runWatchmanMergeCap(cmd) },
	}
	mergeCap.Flags().StringVar(&watchmanGoalFlagMode, "mode", "", "project, umbrella or off")
	for _, c := range []*cobra.Command{get, set, mergeCap} {
		c.Flags().Int64Var(&watchmanGoalFlagTarget, "target", 0, "target id")
		c.Flags().BoolVar(&watchmanGoalFlagJSON, "json", false, "print JSON")
	}
	set.Flags().StringVar(&watchmanGoalFlagFile, "file", "", "JSON file with the goal and the criteria (- = stdin)")
	set.Flags().IntVar(&watchmanGoalFlagRevision, "revision", 0, "the revision this replaces (0 = the target has no goal yet)")
	goal.AddCommand(get, set, mergeCap)
	watchmanCmd.AddCommand(goal)
}

// watchmanGoalJSON is `watchman goal get|set --json`; Goal is null when the
// target has none (keys pinned by TestWatchmanGoal_GetSetJSON).
type watchmanGoalJSON struct {
	OK    bool               `json:"ok"`
	Goal  *watchmangoal.Goal `json:"goal"`
	Error string             `json:"error"`
}

func runWatchmanGoal(cmd *cobra.Command, run func(*cobra.Command) (*watchmangoal.Goal, error)) error {
	goal, err := run(cmd)
	if watchmanGoalFlagJSON {
		out := watchmanGoalJSON{OK: err == nil, Goal: goal}
		if err != nil {
			out.Error = logredact.Full(err)
		}
		if werr := writeJSON(cmd.OutOrStdout(), out); werr != nil && err == nil {
			err = werr
		}
		return err
	}
	if err != nil {
		return err
	}
	w := cmd.OutOrStdout()
	if goal == nil {
		fmt.Fprintf(w, "Target %d has no goal.\n", watchmanGoalFlagTarget)
		return nil
	}
	fmt.Fprintf(w, "%s (revision %d)\n", goal.Goal, goal.Revision)
	for _, c := range goal.Criteria {
		fmt.Fprintf(w, "  [%s] %s\n", c.Verdict, c.Text)
	}
	return nil
}

func watchmanGoalGet(cmd *cobra.Command) (*watchmangoal.Goal, error) {
	if watchmanGoalFlagTarget == 0 {
		return nil, errors.New("--target N is required")
	}
	cfg, err := workspaceConfigFromFlags()
	if err != nil {
		return nil, err
	}
	// It only reads: it never creates or migrates the database.
	database, err := db.OpenExisting(cfg.DBPath(), watchmanCheckBusy)
	if err != nil {
		return nil, fmt.Errorf("opening database: %w", err)
	}
	defer database.Close()
	return watchmanTargetGoal(cmd.Context(), database, watchmanGoalFlagTarget)
}

func watchmanGoalSet(cmd *cobra.Command) (*watchmangoal.Goal, error) {
	if err := refuseUnderAgent("set a Watchman goal"); err != nil {
		return nil, err
	}
	if watchmanGoalFlagTarget == 0 || watchmanGoalFlagFile == "" {
		return nil, errors.New("--target N and --file F are required")
	}
	var f struct {
		Goal     string   `json:"goal"`
		Criteria []string `json:"criteria"`
	}
	if err := readWatchmanJSON(cmd, watchmanGoalFlagFile, "goal file", &f); err != nil {
		return nil, err
	}
	cfg, err := workspaceConfigFromFlags()
	if err != nil {
		return nil, err
	}
	database, err := db.Open(cfg.DBPath())
	if err != nil {
		return nil, fmt.Errorf("opening database: %w", err)
	}
	defer database.Close()
	goal, err := watchmangoal.Set(cmd.Context(), database, watchmangoal.SetRequest{
		TargetID: watchmanGoalFlagTarget, Goal: f.Goal, Criteria: f.Criteria, By: "owner_ui", Revision: watchmanGoalFlagRevision})
	if err != nil {
		return nil, err
	}
	return &goal, nil
}

// watchmanMergeCapJSON is `watchman goal merge-cap --json`, what the panel's
// menu reads and writes (keys pinned by TestMergeCap_OwnerMenuWritesAnyAllowedMode).
type watchmanMergeCapJSON struct {
	OK       bool  `json:"ok"`
	TargetID int64 `json:"target_id"`
	// Cap is the goal's stored rule, project = it has none; after the project
	// was narrowed it may be one Allowed no longer lists.
	Cap string `json:"cap"`
	// Project is the project's auto_merge and Mode what is in force, the
	// narrower of the two: off, umbrella or all.
	Project string   `json:"project"`
	Mode    string   `json:"mode"`
	Allowed []string `json:"allowed"` // the values --mode takes now, in menu order
	Error   string   `json:"error"`
}

// asProject is how the CLI names a goal without a merge rule of its own.
const asProject = "project"

func mergeCapName(stored string) string {
	if stored == "" {
		return asProject
	}
	return stored
}

func runWatchmanMergeCap(cmd *cobra.Command) error {
	if err := refuseUnderAgent("read or change a goal's merge rule"); err != nil {
		return err
	}
	rule, err := watchmanMergeCap(cmd)
	out := watchmanMergeCapJSON{OK: err == nil, TargetID: watchmanGoalFlagTarget, Project: rule.Project, Mode: rule.Mode, Allowed: []string{}}
	if rule.Project != "" { // the rule was read
		out.Cap = mergeCapName(rule.Cap)
		for _, c := range rule.Allowed() {
			out.Allowed = append(out.Allowed, mergeCapName(c))
		}
	}
	if watchmanGoalFlagJSON {
		if err != nil {
			out.Error = logredact.Full(err)
		}
		if werr := writeJSON(cmd.OutOrStdout(), out); werr != nil && err == nil {
			err = werr
		}
		return err
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Target %d: the goal's merge rule is %s, the project's %s; in force: %s.\n",
		out.TargetID, out.Cap, out.Project, out.Mode)
	return nil
}

// watchmanMergeCap reads the rule, or with --mode writes it; a refused value
// comes back with the rule that stays.
func watchmanMergeCap(cmd *cobra.Command) (db.WatchmanMergeRule, error) {
	var none db.WatchmanMergeRule
	if watchmanGoalFlagTarget == 0 {
		return none, errors.New("--target N is required")
	}
	cfg, err := workspaceConfigFromFlags()
	if err != nil {
		return none, err
	}
	if !cmd.Flags().Changed("mode") {
		database, err := db.OpenExisting(cfg.DBPath(), watchmanCheckBusy)
		if err != nil {
			return none, fmt.Errorf("opening database: %w", err)
		}
		defer database.Close()
		return database.WatchmanGoalMergeRule(cmd.Context(), watchmanGoalFlagTarget)
	}
	mode := watchmanGoalFlagMode
	switch mode {
	case asProject:
		mode = ""
	case "umbrella", "off":
	default:
		return none, fmt.Errorf("--mode is project, umbrella or off, not %q", mode)
	}
	database, err := db.Open(cfg.DBPath())
	if err != nil {
		return none, fmt.Errorf("opening database: %w", err)
	}
	defer database.Close()
	return database.SetWatchmanMergeCap(cmd.Context(), watchmanGoalFlagTarget, mode)
}

// watchmanTargetGoal is target's goal; nil when it has none (target 0: the
// session is on no target).
func watchmanTargetGoal(ctx context.Context, database *db.DB, target int64) (*watchmangoal.Goal, error) {
	goal, err := watchmangoal.Get(ctx, database, target)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &goal, nil
}

// readWatchmanJSON reads the JSON file (`-` = stdin) a goal or a hand-over
// comes in; an unknown key is refused, so a misspelt one is not lost, and so
// is anything after the one JSON value.
func readWatchmanJSON(cmd *cobra.Command, path, what string, into any) error {
	b, err := readWatchmanFile(cmd, path, what)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		return fmt.Errorf("reading the %s: %w", what, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return fmt.Errorf("reading the %s: there is text after the JSON object", what)
	}
	return nil
}

// readWatchmanHandOver is the request `arm --hand-over-file` describes for
// the session; without an instruction the stored one is kept. target_id is
// required: the target the goal was read on, 0 = the session had none. With
// only_armed a session without an arming row of its own is refused. reviews
// is who approves by document type, for the choices the project lacks.
func readWatchmanHandOver(cmd *cobra.Command) (*watchmangoal.HandOverRequest, error) {
	var f struct {
		TargetID    *int64   `json:"target_id"`
		Goal        string   `json:"goal"`
		Criteria    []string `json:"criteria"`
		Instruction *string  `json:"instruction"`
		AutoMerge   *string  `json:"auto_merge"`
		Revision    int      `json:"revision"`
		OnlyArmed   bool     `json:"only_armed"`
		// DraftedFrom: the target whose draft filled the sheet, 0 = typed.
		DraftedFrom int64 `json:"drafted_from"`
		// DraftedCriteria: the criteria the draft wrote; absent = every new one.
		DraftedCriteria []string `json:"drafted_criteria"`

		Reviews map[string]string `json:"reviews"`
	}
	if err := readWatchmanJSON(cmd, watchmanArmFlagHandOverFile, "hand-over file", &f); err != nil {
		return nil, err
	}
	if f.TargetID == nil {
		return nil, errors.New("the hand-over file needs target_id: the session's target, 0 when it has none")
	}
	r := &watchmangoal.HandOverRequest{SessionID: watchmanArmFlagSession, TargetID: *f.TargetID, Goal: f.Goal, Criteria: f.Criteria,
		Instruction: f.Instruction, AutoMerge: f.AutoMerge, Origin: "cli", Revision: f.Revision, OnlyArmed: f.OnlyArmed,
		Reviews: f.Reviews, DraftedFrom: f.DraftedFrom, DraftedCriteria: f.DraftedCriteria}
	return r, r.Validate()
}

// watchmanGoalDeps wires the arming effects to this workspace.
func watchmanGoalDeps(cmd *cobra.Command, cfg *config.Config, database *db.DB) watchmangoal.Deps {
	return watchmangoal.Deps{
		DB:         database,
		Git:        watchmanGit,
		ArmedRoots: func(ctx context.Context) (map[string]bool, error) { return watchmanact.ArmedRoots(ctx, database) },
		PlanHolds: func(ctx context.Context, root int64) (int, error) {
			return watchmanact.SetPlanHolds(ctx, database, root)
		},
		Sync: func(ctx context.Context, before map[string]bool) watchmangoal.SyncResult {
			return watchmanact.SyncArming(ctx, cfg.WorkspaceDir(), database, before, func() { watchmanArmingNudge(cmd, cfg) })
		},
	}
}

// watchmanUndoTakeBack puts the session's Take back named by --taken-at back,
// or the last one.
func watchmanUndoTakeBack(cmd *cobra.Command, out *watchmanArmJSON) error {
	var takenAt time.Time // zero = the last one
	if cmd.Flags().Changed("taken-at") {
		var err error
		if takenAt, err = time.Parse(time.RFC3339Nano, watchmanArmFlagTakenAt); err != nil || takenAt.IsZero() {
			return fmt.Errorf("--taken-at %q is not the taken_at of a Take back", watchmanArmFlagTakenAt)
		}
	}
	cfg, err := workspaceConfigFromFlags()
	if err != nil {
		return err
	}
	database, err := db.Open(cfg.DBPath())
	if err != nil {
		return fmt.Errorf("opening database: %w", err)
	}
	defer database.Close()
	res, err := watchmangoal.UndoTakeBack(cmd.Context(), watchmanGoalDeps(cmd, cfg, database), watchmanArmFlagSession, takenAt)
	if err != nil {
		return err
	}
	out.Sessions = append(out.Sessions, watchmanArmFlagSession)
	out.synced(res.SyncResult)
	out.Restored = res.Restored
	// The session is armed again whatever this read says.
	var target sql.NullInt64
	err = database.QueryRow(`SELECT target_id FROM terminal_sessions WHERE id = ? AND `+db.NotDeletingSQL, watchmanArmFlagSession).Scan(&target)
	if err == nil {
		out.Goal, err = watchmanTargetGoal(cmd.Context(), database, target.Int64)
	}
	if err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: the goal was not read: %s\n", logredact.Full(err))
	}
	return nil
}
