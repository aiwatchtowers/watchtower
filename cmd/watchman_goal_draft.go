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

const (
	// watchmanDraftTimeout bounds the whole draft (the sheet shows "Couldn't
	// draft — write them yourself" after it).
	watchmanDraftTimeout = 90 * time.Second
	// watchmanDraftReadTimeout is the part of it all the transcript reads
	// share. An OpenCode export may take 15 s, so two slow ones fit, and the
	// model call keeps at least a minute.
	watchmanDraftReadTimeout = 30 * time.Second
)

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
			r = newDraftReader(d)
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
	return watchmangoal.DraftSourceFor(context.WithValue(ctx, draftReaderKey{}, newDraftReader(d)), d, targetID, sessionID)
}

type draftReaderKey struct{}

func draftReaderOf(ctx context.Context) *draftReader {
	r, _ := ctx.Value(draftReaderKey{}).(*draftReader)
	return r
}

// draftReader reads the transcripts of one draft's session, each at most once
// (a second whole read of an OpenCode chat may start an export) and none
// after its deadline: the draft goes on with what was read by then. One draft
// uses it from one goroutine.
type draftReader struct {
	db       *db.DB
	deadline time.Time
	sess     *db.TerminalSession // nil until loaded
	loadErr  error
	loaded   bool
	convs    []draftConv
}

func newDraftReader(d *db.DB) *draftReader {
	return &draftReader{db: d, deadline: time.Now().Add(watchmanDraftReadTimeout)}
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
	ctx, cancel := context.WithDeadline(ctx, r.deadline)
	defer cancel()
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
		if c.entries, c.err = r.build(ctx, c.conv); c.err != nil {
			watchmangoal.LogSkipped(r.sess.ID, "one conversation", c.err)
		}
	}
	return c.entries, c.err
}

// build reads one conversation before the deadline; past it, it reads none.
func (r *draftReader) build(ctx context.Context, conv sessionfeed.Conversation) ([]sessionfeed.Entry, error) {
	ctx, cancel := context.WithDeadline(ctx, r.deadline)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	feed, err := draftFeedBuild(ctx, []sessionfeed.Conversation{conv}, nil, nil)
	if err != nil {
		// A program ended by ctx may say only "signal: killed".
		return nil, errors.Join(ctx.Err(), err)
	}
	if feed.Partial {
		watchmangoal.LogSkipped(r.sess.ID, "part of one conversation", sessionfeed.ErrPartial)
	}
	return feed.Entries, nil
}

// readActive reads the conversation the session is in now before any other,
// so that slow older ones cannot use up its time. Its error waits for whoever
// asks for its entries.
func (r *draftReader) readActive(ctx context.Context) {
	for i := range r.convs {
		if r.convs[i].conv.AgentSessionID == r.sess.AgentSessionID.String {
			_, _ = r.entries(ctx, i)
			return
		}
	}
}

// timeline is the entries of every conversation that can be read, by the time
// they were written: a conversation resumed after a later one goes on from
// there. They are read the active one first, then from the newest. The error
// is of a session none of whose conversations can be read.
func (r *draftReader) timeline(ctx context.Context, sessionID int64) ([]sessionfeed.Entry, error) {
	if err := r.load(ctx, sessionID); err != nil {
		return nil, err
	}
	r.readActive(ctx)
	var convs [][]sessionfeed.Entry
	var failed error
	for i := len(r.convs) - 1; i >= 0; i-- {
		entries, err := r.entries(ctx, i)
		if err != nil {
			failed = errors.Join(failed, err)
			continue
		}
		convs = append(convs, slices.Clone(entries))
	}
	if len(convs) == 0 {
		return nil, failed
	}
	slices.Reverse(convs)
	fillEntryTimes(convs)
	all := slices.Concat(convs...)
	slices.SortStableFunc(all, func(a, b sessionfeed.Entry) int { return a.At.Compare(b.At) })
	return all, nil
}

// fillEntryTimes gives each entry without a time one that keeps its place in
// a stable sort: the time of the entry before it in its own transcript, for a
// leading one the first time there is. A transcript without any time takes the
// start of the next one in the ledger, or, after the last, the newest time.
func fillEntryTimes(convs [][]sessionfeed.Entry) {
	var newest time.Time
	starts := make([]time.Time, len(convs))
	for i, entries := range convs {
		for _, e := range entries {
			if starts[i].IsZero() {
				starts[i] = e.At
			}
			if e.At.After(newest) {
				newest = e.At
			}
		}
	}
	next := newest
	for i, entries := range slices.Backward(convs) {
		if !starts[i].IsZero() {
			next = starts[i]
		}
		last := next
		for j := range entries {
			if entries[j].At.IsZero() {
				entries[j].At = last
			}
			last = entries[j].At
		}
	}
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
// bare slash command are skipped too. After the active conversation they are
// read oldest first and reading stops at the first prompt, so a later one's
// read error never loses it. The text is cut to the title reader's rune cap.
// "" when no transcript or no prompt exists yet.
func (r *draftReader) firstPrompt(ctx context.Context, sessionID int64) (string, error) {
	if err := r.load(ctx, sessionID); err != nil {
		return "", err
	}
	r.readActive(ctx)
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
