package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/agentkind"
	"watchtower/internal/db"
	"watchtower/internal/prompts"
	"watchtower/internal/sessionagent"
	"watchtower/internal/sessionfeed"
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
		if _, isAgent := agentkind.Parse(sess.Kind); !isAgent {
			return "", nil
		}
		owner, err := firstOwnerPrompt(ctx, d, sess)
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
			"its title and first prompt when it has none; its linked targets, plan, latest prompts and last report too). Prints {goal, criteria}; writes nothing. A failed or unreadable " +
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
	wireWatchmanDraft(database)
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

// wireWatchmanDraft lets a goal draft read the prompts and the last report of
// a session of database from its transcripts. Called before the first draft:
// by the command, and by the daemon as it builds the phone's hand-over.
func wireWatchmanDraft(database *db.DB) {
	watchmangoal.SessionOwnerPrompts = func(ctx context.Context, sessionID int64, n int) ([]string, error) {
		var newest []string // newest first
		err := newestFeedEntries(ctx, database, sessionID, func(e sessionfeed.Entry) bool {
			if e.Kind == sessionfeed.KindOwner && isPromptText(e.Text) {
				newest = append(newest, e.Text)
			}
			return len(newest) < n
		})
		if err != nil && len(newest) == 0 {
			return nil, err
		}
		slices.Reverse(newest)
		return newest, nil
	}
	watchmangoal.SessionLastReport = func(ctx context.Context, sessionID int64) (string, error) {
		var last string
		err := newestFeedEntries(ctx, database, sessionID, func(e sessionfeed.Entry) bool {
			if e.Kind == sessionfeed.KindAgent {
				last = strings.TrimSpace(e.Text)
			}
			return last == ""
		})
		return last, err
	}
}

// newestFeedEntries gives visit the entries of an agent session's feed,
// newest first over all its conversations, until it returns false. A session
// that is not an agent's has none.
func newestFeedEntries(ctx context.Context, d *db.DB, sessionID int64, visit func(sessionfeed.Entry) bool) error {
	sess, err := sessionagent.LoadSession(d, sessionID)
	if err != nil {
		return err
	}
	if _, isAgent := agentkind.Parse(sess.Kind); !isAgent {
		return nil
	}
	convs, err := sessionFeedConversations(ctx, d, sess)
	if err != nil {
		return err
	}
	for _, c := range slices.Backward(convs) {
		feed, err := sessionfeed.BuildContext(ctx, []sessionfeed.Conversation{c}, nil, nil)
		if err != nil {
			return err
		}
		for _, e := range slices.Backward(feed.Entries) {
			if !visit(e) {
				return nil
			}
		}
	}
	return nil
}

// firstOwnerPrompt is the text of the first owner entry of the session's feed
// that is a prompt: the feed already sets apart Watchtower's brief, ask
// answers and its own lines, and unwraps pastes; here a "!" shell record and a
// bare slash command are skipped too. The conversations are read oldest first
// and reading stops at the first prompt, so a later conversation's read error
// never loses it. The text is cut to the title reader's rune cap. "" when no
// transcript or no prompt exists yet.
func firstOwnerPrompt(ctx context.Context, d *db.DB, sess *db.TerminalSession) (string, error) {
	convs, err := sessionFeedConversations(ctx, d, sess)
	if err != nil {
		return "", err
	}
	for _, c := range convs {
		feed, err := sessionfeed.BuildContext(ctx, []sessionfeed.Conversation{c}, nil, nil)
		if err != nil {
			return "", err
		}
		for _, e := range feed.Entries {
			if e.Kind != sessionfeed.KindOwner || !isPromptText(e.Text) {
				continue
			}
			r := []rune(strings.TrimSpace(e.Text))
			return string(r[:min(len(r), terminalTitleOwnerChars)]), nil
		}
	}
	return "", nil
}

// isPromptText is false for what the feed shows on the owner's side but the
// owner did not ask the agent: a "!" command and its output, and a slash
// command without arguments (a single word starting with "/", no second "/",
// so a path stays a prompt).
func isPromptText(text string) bool {
	t := strings.TrimSpace(text)
	if t == "" || strings.HasPrefix(t, "<bash-") {
		return false
	}
	return !(strings.HasPrefix(t, "/") && !strings.ContainsAny(t[1:], "/ \t\n"))
}
