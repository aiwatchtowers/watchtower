package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/agentkind"
	"watchtower/internal/db"
	"watchtower/internal/prompts"
	"watchtower/internal/sessionagent"
	"watchtower/internal/terminal"
	"watchtower/internal/watchmangoal"
)

// `watchman goal draft` is the hand-over sheet's "Drafting…": a cheap-tier
// model call turns a target's text, or a session's title and first prompt,
// into a goal and criteria the owner edits. It writes nothing, so it is
// open to agents like `goal get`.

// watchmanDraftTimeout bounds the one model call (the sheet shows "Couldn't
// draft — write them yourself" after it).
const watchmanDraftTimeout = 90 * time.Second

// watchmanDraftWarn is where the draft's warnings go (the process's stderr).
var watchmanDraftWarn io.Writer = os.Stderr

var (
	watchmanGoalDraftFlagTarget  int64
	watchmanGoalDraftFlagSession int64
	watchmanGoalDraftFlagJSON    bool
)

func init() {
	// The session's own words come from its transcript, which only cmd knows
	// how to find.
	watchmangoal.SessionOwnerText = func(ctx context.Context, d *db.DB, sessionID int64) (string, error) {
		sess, err := sessionagent.LoadSession(d, sessionID)
		if err != nil {
			return "", err
		}
		kind, isAgent := agentkind.Parse(sess.Kind)
		if !isAgent || !sess.ClaudeSessionID.Valid {
			return "", nil
		}
		owner, err := readTerminalFirstOwnerText(kind, sess.ClaudeSessionID.String, sess.TranscriptPath.String)
		if errors.Is(err, terminal.ErrNoTranscript) || errors.Is(err, terminal.ErrUnsupportedTranscript) {
			return "", nil // nothing written yet, or a rollout that cannot be read: draft from the title
		}
		if err != nil {
			if strings.TrimSpace(sess.Title) == "" {
				return "", err
			}
			// The title alone still drafts; the warning carries no content.
			fmt.Fprintf(watchmanDraftWarn, "watchman goal draft: the first prompt of session %d could not be read; drafting from its title\n", sessionID)
			return "", nil
		}
		return owner, nil
	}

	draft := &cobra.Command{
		Use:   "draft",
		Short: "Draft a goal and criteria for a target or a session",
		Long: "Asks the model for a goal and a Done-when list drafted from --target N, or from --session N (its target, or " +
			"its title and first prompt when it has none). Prints {goal, criteria}; writes nothing. A failed or unreadable " +
			"draft is an error.",
		Args: cobra.NoArgs,
		RunE: runWatchmanGoalDraft,
	}
	draft.Flags().Int64Var(&watchmanGoalDraftFlagTarget, "target", 0, "target id")
	draft.Flags().Int64Var(&watchmanGoalDraftFlagSession, "session", 0, "session id")
	draft.Flags().BoolVar(&watchmanGoalDraftFlagJSON, "json", false, "print JSON")
	watchmanGoalCmd.AddCommand(draft)
}

// watchmanGoalDraftJSON is `watchman goal draft --json` (keys pinned by
// TestWatchmanGoalDraft_JSON).
type watchmanGoalDraftJSON struct {
	Goal     string   `json:"goal"`
	Criteria []string `json:"criteria"`
}

func runWatchmanGoalDraft(cmd *cobra.Command, _ []string) error {
	if (watchmanGoalDraftFlagTarget == 0) == (watchmanGoalDraftFlagSession == 0) {
		return errors.New("exactly one of --target N and --session N is required")
	}
	cfg, err := workspaceConfigFromFlags()
	if err != nil {
		return err
	}
	// It only reads: it never creates or migrates the database.
	database, err := db.OpenExisting(cfg.DBPath(), watchmanCheckBusy)
	if err != nil {
		return fmt.Errorf("opening database: %w", err)
	}
	defer database.Close()
	ctx, cancel := context.WithTimeout(cmd.Context(), watchmanDraftTimeout)
	defer cancel()
	src, err := watchmangoal.DraftSourceFor(ctx, database, watchmanGoalDraftFlagTarget, watchmanGoalDraftFlagSession)
	if err != nil {
		return err
	}
	goal, criteria, err := watchmangoal.Draft(ctx, watchmanGeneratorFactory(cfg), prompts.New(database, nil), src)
	if err != nil {
		return err
	}
	if watchmanGoalDraftFlagJSON {
		return writeJSON(cmd.OutOrStdout(), watchmanGoalDraftJSON{Goal: goal, Criteria: criteria})
	}
	w := cmd.OutOrStdout()
	fmt.Fprintln(w, goal)
	for _, c := range criteria {
		fmt.Fprintf(w, "  - %s\n", c)
	}
	return nil
}
