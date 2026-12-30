package cmd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/db"
	"watchtower/internal/diagnostics"
	"watchtower/internal/logredact"
	"watchtower/internal/sessionagent"
	"watchtower/internal/sessionfeed"
	"watchtower/internal/watchmangoal"
)

var (
	watchmanProgressFlagWorkbench int64
	watchmanProgressFlagSession   int64
	watchmanProgressFlagTarget    int64
	watchmanProgressFlagJSON      bool
)

// watchmanProgressClock is the command's clock; its location is the owner's
// day.
var watchmanProgressClock = time.Now

// watchmanProgressRuns is the command's reader of the live runs.
var watchmanProgressRuns = checkinRunStarts

func init() {
	c := &cobra.Command{
		Use:   "progress",
		Short: "Show how far a session's target is: its tasks, review rounds and today's events",
		Args:  cobra.NoArgs,
		RunE:  runWatchmanProgress,
	}
	c.Flags().Int64Var(&watchmanProgressFlagWorkbench, workbenchFlag, 0, "workbench id")
	c.Flags().Int64Var(&watchmanProgressFlagSession, "session", 0, "terminal session id")
	c.Flags().Int64Var(&watchmanProgressFlagTarget, "target", 0,
		"the goal's target, when it is not the session's own (an inherited goal); default: the session's target")
	c.Flags().BoolVar(&watchmanProgressFlagJSON, "json", false, "print JSON")
	watchmanCmd.AddCommand(c)
}

// watchmanProgressJSON is `watchman progress --json`; Progress is null on an
// error (keys pinned by TestWatchmanProgress_JSON).
type watchmanProgressJSON struct {
	OK       bool                   `json:"ok"`
	Progress *watchmangoal.Progress `json:"progress"`
	Error    string                 `json:"error"`
}

func runWatchmanProgress(cmd *cobra.Command, _ []string) error {
	p, err := loadWatchmanProgress(cmd)
	w := cmd.OutOrStdout()
	if watchmanProgressFlagJSON {
		out := watchmanProgressJSON{OK: err == nil, Progress: p}
		if err != nil {
			out.Error = logredact.Full(err)
		}
		return errors.Join(err, writeJSON(w, out))
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "Criteria %d/%d · tasks merged %d/%d · %d running · review rounds today %d · decisions %d, corrected %d\n",
		p.Met, p.Total, p.Merged, p.Tasks, p.Running, p.RoundsToday, p.Decisions, p.Corrections)
	for _, it := range p.Items {
		mark := ""
		if it.Blocked {
			mark = ", blocked"
		}
		if it.SnoozedUntil != nil {
			mark = ", snoozed until " + it.SnoozedUntil.Format(time.DateOnly)
		}
		fmt.Fprintf(w, "  #%d [%s%s] %s\n", it.TargetID, it.Stage, mark, it.Title)
	}
	for _, ev := range p.Timeline {
		fmt.Fprintf(w, "%s  %s\n", ev.At.Local().Format("15:04"), ev.Text)
	}
	return nil
}

// sessionActivity reads what a session's agent does at the moment in its
// current conversation: the open tool call; in a turn without one, the last
// completed call, else "thinking"; nothing once the turn ended. Since is the
// open call's start in the transcript, TurnAt, in a turn without one, the
// later of the turn's start and the end of its last call. It is a hint,
// never a failure: empty when it cannot be read, and the class of an error
// other than "not found" goes to errOut, never its text (FILES-01).
func sessionActivity(database *db.DB, errOut io.Writer) watchmangoal.ActivityFunc {
	return func(ctx context.Context, sessionID int64) watchmangoal.Activity {
		live, err := sessionCurrentAction(ctx, database, sessionID)
		if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, db.ErrTerminalSessionNotFound) {
			fmt.Fprintf(errOut, "watchtower: activity of session %d: %s\n", sessionID, diagnostics.ErrorClass(err.Error()))
		}
		if err != nil || live == nil {
			return watchmangoal.Activity{} // no log was read: nobody may say that a call ended
		}
		// A tail that holds no record of the turn does not say whether a call
		// is open.
		known := !live.TurnAt.IsZero() || live.LastCompleted() != nil
		summary := func(a *sessionfeed.LiveAction) string { return cmp.Or(strings.TrimSpace(a.Summary), a.Tool) }
		turnAt := live.TurnAt
		// Not Latest: Copilot's log ends the turn after every model step.
		if last := live.LastCompleted(); last != nil && last.CompletedAt.After(turnAt) {
			turnAt = last.CompletedAt
		}
		switch {
		case !live.TurnActive:
			return watchmangoal.Activity{Known: known}
		case live.Current != nil:
			return watchmangoal.Activity{Text: summary(live.Current), Tool: live.Current.Tool, Detail: live.Current.Detail,
				Since: live.Current.StartedAt, CallID: live.Current.ID, Others: otherCalls(live), Known: true}
		case live.Latest != nil:
			return watchmangoal.Activity{Text: "last: " + summary(live.Latest), Tool: live.Latest.Tool, Last: true, TurnAt: turnAt, Known: true}
		}
		// As the tool too: a prompt and the phone never get Text.
		return watchmangoal.Activity{Text: "thinking", Tool: "thinking", TurnAt: turnAt, Known: known}
	}
}

// liveActivity is sessionActivity by the live runs only (ActivityFunc.OfRuns).
// The session host is asked here, once, and not inside the reads' own time. Its
// failure goes to errOut (starts redacts it): then no call counts as open.
func liveActivity(ctx context.Context, database *db.DB, errOut io.Writer,
	starts func(context.Context) (map[int64]time.Time, error)) watchmangoal.ActivityFunc {
	var runs map[int64]time.Time
	if starts != nil {
		var err error
		if runs, err = starts(ctx); err != nil {
			fmt.Fprintf(errOut, "watchtower: %v\n", err)
		}
	}
	return sessionActivity(database, errOut).OfRuns(runs)
}

// otherCalls are the calls open beside live.Current: Steps keeps every open one.
func otherCalls(live *sessionfeed.Live) []watchmangoal.OpenCall {
	var out []watchmangoal.OpenCall
	for _, s := range live.Steps {
		if s.CompletedAt.IsZero() && s.ID != live.Current.ID {
			out = append(out, watchmangoal.OpenCall{ID: s.ID, Since: s.StartedAt})
		}
	}
	return out
}

// sessionReplyList reads what a session's agent wrote, oldest first, in its
// current conversation. None when the row has no conversation: a fresh start
// clears it before the new one is known, and the ledger's last is the old one.
// One read only in part gives the text there is, and is an error when it has
// none: "wrote nothing" would be a guess.
func sessionReplyList(database *db.DB) watchmangoal.RepliesFunc {
	return func(ctx context.Context, sessionID int64) ([]watchmangoal.Reply, error) {
		replies, partly, err := agentReplies(ctx, database, sessionID, true)
		if err == nil && partly && len(replies) == 0 {
			err = fmt.Errorf("reading what session %d wrote: %w", sessionID, sessionfeed.ErrPartial)
		}
		return replies, err
	}
}

// sessionReplies is what the session's agent wrote after a moment, in every
// conversation of the session, for the start turn
// (watchmangoal.SessionReplyText): an answer given before a restart counts.
// Oldest first by time: the ledger is in order of first use, so after a resume
// of an older conversation its order is not the order of what was said. A
// conversation that cannot be read, whole or in part, does not hide the others:
// partly is then true.
func sessionReplies(database *db.DB) func(context.Context, int64, time.Time) (string, bool, error) {
	return func(ctx context.Context, sessionID int64, since time.Time) (string, bool, error) {
		all, partly, err := agentReplies(ctx, database, sessionID, false)
		if err != nil {
			return "", false, err
		}
		slices.SortStableFunc(all, func(a, b watchmangoal.Reply) int { return a.At.Compare(b.At) })
		var texts []string
		for _, r := range all {
			if r.At.After(since) {
				texts = append(texts, r.Text)
			}
		}
		return strings.Join(texts, "\n\n"), partly, nil
	}
}

// agentReplies is the main thread's text of the session's conversations, in
// ledger order, or of its current one only: no tool output, thinking or
// sub-agent. Only the transcripts of the conversations it returns are opened,
// and none of their sub-agents' files (sessionfeed.ReadMain). partly: a part of
// them could not be read. With currentOnly a conversation that cannot be read at
// all is an error; without, it is left out. An ended ctx is always an error.
func agentReplies(ctx context.Context, database *db.DB, sessionID int64, currentOnly bool) (out []watchmangoal.Reply, partly bool, err error) {
	sess, err := sessionagent.LoadSession(database, sessionID)
	if err != nil {
		return nil, false, fmt.Errorf("reading what session %d wrote: %w", sessionID, err)
	}
	if currentOnly && !sess.AgentSessionID.Valid {
		return nil, false, nil
	}
	a, ok := sessionagent.Of(sess.Kind)
	if !ok {
		return nil, false, fmt.Errorf("reading what session %d wrote: %s is not an agent", sessionID, sess.Kind)
	}
	convs, err := a.AllConversations(ctx, database, sess.ID, sess.FolderPath, sess.TranscriptPath.String, sessionFeedEnv())
	if err != nil {
		return nil, false, fmt.Errorf("listing the conversations of session %d: %w", sessionID, err)
	}
	for _, c := range convs {
		if c.Path == "" || (currentOnly && c.AgentSessionID != sess.AgentSessionID.String) {
			continue
		}
		entries, err := sessionfeed.ReadMain(ctx, c)
		c.Drop("")
		if ctx.Err() != nil {
			err = ctx.Err()
		} else if err != nil && (!currentOnly || errors.Is(err, sessionfeed.ErrPartial)) {
			partly, err = true, nil
		}
		if err != nil {
			return nil, false, fmt.Errorf("reading what session %d wrote: %w", sessionID, err)
		}
		for _, e := range entries {
			if e.Kind != sessionfeed.KindAgent || e.Subagent != nil {
				continue
			}
			if text := strings.TrimSpace(e.Text); text != "" {
				out = append(out, watchmangoal.Reply{At: e.At, Text: text})
			}
		}
	}
	return out, partly, nil
}

// sessionCurrentAction is the live state of the session's current
// conversation, nil when it has no transcript.
func sessionCurrentAction(ctx context.Context, database *db.DB, sessionID int64) (*sessionfeed.Live, error) {
	sess, err := sessionagent.LoadSession(database, sessionID)
	if err != nil {
		return nil, err
	}
	a, ok := sessionagent.Of(sess.Kind)
	if !ok {
		return nil, fmt.Errorf("%s is not an agent", sess.Kind)
	}
	// All, not only those with a transcript: until the current conversation
	// has one, an older one's last call is not what the agent does.
	convs, err := a.AllConversations(ctx, database, sess.ID, sess.FolderPath, sess.TranscriptPath.String, sessionFeedEnv())
	if err != nil {
		return nil, err
	}
	// The ledger is in order of first use, so after a resume of an older
	// conversation its last one is not the current one.
	i := len(convs) - 1
	if sess.AgentSessionID.Valid {
		i = slices.IndexFunc(convs, func(c sessionfeed.Conversation) bool { return c.AgentSessionID == sess.AgentSessionID.String })
	}
	if i < 0 || convs[i].Path == "" {
		return nil, nil
	}
	return sessionfeed.LiveOf(convs[i], false, time.Now())
}

func loadWatchmanProgress(cmd *cobra.Command) (*watchmangoal.Progress, error) {
	if watchmanProgressFlagWorkbench == 0 || watchmanProgressFlagSession == 0 {
		return nil, errors.New("--workbench W and --session S are required")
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
	var activity watchmangoal.ActivityFunc // the text output does not show it
	if watchmanProgressFlagJSON {
		// Never a raw shell command: the Desktop prints it as it is.
		activity = liveActivity(cmd.Context(), database, cmd.ErrOrStderr(), func(ctx context.Context) (map[int64]time.Time, error) {
			return watchmanProgressRuns(ctx, cfg)
		}).Redacted()
	}
	var p watchmangoal.Progress
	if watchmanProgressFlagTarget != 0 {
		// The goal a session sees can be an ancestor's (spec §4): its subtree,
		// with the session counted as running when it works under it.
		// Only the session's own target or one above it: a stale or foreign id is refused.
		p, err = watchmangoal.LoadProgressUnder(cmd.Context(), database, watchmanProgressFlagWorkbench, watchmanProgressFlagSession,
			watchmanProgressFlagTarget, watchmanProgressClock(), activity)
	} else {
		p, err = watchmangoal.LoadProgress(cmd.Context(), database, watchmanProgressFlagWorkbench, watchmanProgressFlagSession,
			watchmanProgressClock(), activity)
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}
