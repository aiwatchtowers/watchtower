package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/agentkind"
	"watchtower/internal/db"
	"watchtower/internal/logredact"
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

// draftFeedBuild reads one conversation of a session (a test counts the reads).
var draftFeedBuild = sessionfeed.BuildContext

var (
	watchmanGoalDraftFlagTarget  int64
	watchmanGoalDraftFlagSession int64
	watchmanGoalDraftFlagJSON    bool
)

func init() {
	// The session's own words come from its transcript, which only cmd knows
	// how to find.
	watchmangoal.SessionOwnerText = func(ctx context.Context, d *db.DB, sessionID int64) (string, error) {
		r := draftReaderOf(ctx)
		if r == nil {
			r = &draftReader{db: d}
		}
		owner, err := r.firstPrompt(ctx, sessionID)
		if err != nil {
			if r.sess == nil || strings.TrimSpace(r.sess.Title) == "" {
				return "", err
			}
			// The title alone still drafts; the warning carries no content.
			fmt.Fprintf(watchmanDraftWarn, "watchman goal draft: the first prompt of session %d could not be read; drafting from its title\n", sessionID)
			return "", nil
		}
		return owner, nil
	}
	watchmangoal.SessionOwnerPrompts = func(ctx context.Context, sessionID int64, n int) ([]string, error) {
		r := draftReaderOf(ctx)
		if r == nil {
			return nil, nil
		}
		return r.lastPrompts(ctx, sessionID, n)
	}
	watchmangoal.SessionLastReport = func(ctx context.Context, sessionID int64) (string, error) {
		r := draftReaderOf(ctx)
		if r == nil {
			return "", nil
		}
		return r.lastReport(ctx, sessionID)
	}

	draft := &cobra.Command{
		Use:   "draft",
		Short: "Draft a goal and criteria for a target or a session",
		Long: "Asks the model for a goal and a Done-when list drafted from --target N, or from --session N (its target, or " +
			"its title and first prompt when it has none; its linked targets, plan, latest prompts and last report too). With " +
			"both, the target gives the text and the session the rest. Prints {goal, criteria}; writes nothing. A failed or unreadable " +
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
	if watchmanGoalDraftFlagTarget == 0 && watchmanGoalDraftFlagSession == 0 {
		return errors.New("--target N, --session N or both are required")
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
	src, err := draftSourceFor(ctx, database, watchmanGoalDraftFlagTarget, watchmanGoalDraftFlagSession)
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

// draftSourceFor is watchmangoal.DraftSourceFor with one reader of the
// session's transcripts for the whole draft (the hooks take it from ctx), so
// the first prompt, the last prompts and the last report come from one read.
func draftSourceFor(ctx context.Context, d *db.DB, targetID, sessionID int64) (watchmangoal.DraftSource, error) {
	return watchmangoal.DraftSourceFor(context.WithValue(ctx, draftReaderKey{}, &draftReader{db: d}), d, targetID, sessionID)
}

type draftReaderKey struct{}

func draftReaderOf(ctx context.Context) *draftReader {
	r, _ := ctx.Value(draftReaderKey{}).(*draftReader)
	return r
}

// draftReader reads the transcripts of one draft's session, each at most once
// (a second whole read of an OpenCode chat may start an export). One draft
// uses it from one goroutine.
type draftReader struct {
	db      *db.DB
	sess    *db.TerminalSession // nil until loaded
	loadErr error
	loaded  bool
	convs   []draftConv
}

// draftConv is one conversation, read when first asked for.
type draftConv struct {
	conv    sessionfeed.Conversation
	read    bool
	entries []sessionfeed.Entry
	err     error
}

// load finds the session and its conversations, in ledger order; a session
// that is not an agent's has none.
func (r *draftReader) load(ctx context.Context, sessionID int64) error {
	if r.loaded {
		return r.loadErr
	}
	r.loaded = true
	if r.sess, r.loadErr = sessionagent.LoadSession(r.db, sessionID); r.loadErr != nil {
		return r.loadErr
	}
	if _, isAgent := agentkind.Parse(r.sess.Kind); !isAgent {
		return nil
	}
	convs, err := sessionFeedConversations(ctx, r.db, r.sess)
	for _, c := range convs {
		r.convs = append(r.convs, draftConv{conv: c})
	}
	r.loadErr = err
	return err
}

func (r *draftReader) entries(ctx context.Context, i int) ([]sessionfeed.Entry, error) {
	c := &r.convs[i]
	if !c.read {
		c.read = true
		feed, err := draftFeedBuild(ctx, []sessionfeed.Conversation{c.conv}, nil, nil)
		if err != nil {
			c.err = err
			log.Printf("watchman draft: session %d: one conversation left out (%s)", r.sess.ID, logredact.Class(err))
		} else {
			c.entries = feed.Entries
		}
	}
	return c.entries, c.err
}

// timeline is the entries of every conversation that can be read, by the time
// they were written: a conversation resumed after a later one goes on from
// there. An entry without a time keeps its place after the one before it. The
// error is of a session none of whose conversations can be read.
func (r *draftReader) timeline(ctx context.Context, sessionID int64) ([]sessionfeed.Entry, error) {
	if err := r.load(ctx, sessionID); err != nil {
		return nil, err
	}
	var all []sessionfeed.Entry
	var failed error
	var last time.Time
	readable := false
	for i := range r.convs {
		entries, err := r.entries(ctx, i)
		if err != nil {
			failed = errors.Join(failed, err)
			continue
		}
		readable = true
		for _, e := range entries {
			if e.At.IsZero() {
				e.At = last
			}
			last = e.At
			all = append(all, e)
		}
	}
	if !readable {
		return nil, failed
	}
	slices.SortStableFunc(all, func(a, b sessionfeed.Entry) int { return a.At.Compare(b.At) })
	return all, nil
}

// lastPrompts is the owner's newest n prompts, oldest first.
func (r *draftReader) lastPrompts(ctx context.Context, sessionID int64, n int) ([]string, error) {
	all, err := r.timeline(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range all {
		if e.Kind == sessionfeed.KindOwner && isPromptText(e.Text) {
			out = append(out, e.Text)
		}
	}
	return out[max(0, len(out)-n):], nil
}

// lastReport is the agent's newest message; "" when it wrote none.
func (r *draftReader) lastReport(ctx context.Context, sessionID int64) (string, error) {
	all, err := r.timeline(ctx, sessionID)
	if err != nil {
		return "", err
	}
	for _, e := range slices.Backward(all) {
		if text := strings.TrimSpace(e.Text); e.Kind == sessionfeed.KindAgent && text != "" {
			return text, nil
		}
	}
	return "", nil
}

// firstPrompt is the text of the first owner entry of the session's feed
// that is a prompt: the feed already sets apart Watchtower's brief, ask
// answers and its own lines, and unwraps pastes; here a "!" shell record and a
// bare slash command are skipped too. The conversations are read oldest first
// and reading stops at the first prompt, so a later conversation's read error
// never loses it. The text is cut to the title reader's rune cap. "" when no
// transcript or no prompt exists yet.
func (r *draftReader) firstPrompt(ctx context.Context, sessionID int64) (string, error) {
	if err := r.load(ctx, sessionID); err != nil {
		return "", err
	}
	for i := range r.convs {
		entries, err := r.entries(ctx, i)
		if err != nil {
			return "", err
		}
		for _, e := range entries {
			if e.Kind != sessionfeed.KindOwner || !isPromptText(e.Text) {
				continue
			}
			text := []rune(strings.TrimSpace(e.Text))
			return string(text[:min(len(text), terminalTitleOwnerChars)]), nil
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
