package cmd

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/spf13/cobra"

	"watchtower/internal/agentkind"
	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/sessionagent"
	"watchtower/internal/sessionfeed"
	"watchtower/internal/tools"
	"watchtower/internal/watchman"
)

var workbenchSessionFeedCmd = &cobra.Command{
	Use:   "session-feed",
	Short: "Show a workbench session's dialog as a chat: you, the agent, ask answers, subagents",
	Long: "--session S prints the chat of that terminal session, read from the agent's transcript\n" +
		"files (Claude Code only; no AI, nothing stored): your messages, the agent's text, the\n" +
		"answers to its asks, subagent markers, and a separator where the tab started a new\n" +
		"conversation (/clear). --after C returns only what follows cursor C (an entry that\n" +
		"grew keeps its id: upsert by id). --subagent T prints the feed of the subagent started\n" +
		"by tool call T, read whole (its cursor is empty); --after and --subagent exclude each other.\n" +
		"--tail N prints only the last N entries (--before ID: the N before entry ID; the output\n" +
		"carries before for the next older page); the cursor and the subagents list stay those of a\n" +
		"full read; --tail excludes --after and --subagent.\n" +
		"skipped and unknown_records count only what this call read. The database is opened read-only.",
	Args: cobra.NoArgs,
	RunE: runWorkbenchSessionFeed,
}

var (
	workbenchSessionFeedFlagSession  int64
	workbenchSessionFeedFlagAfter    string
	workbenchSessionFeedFlagSubagent string
	workbenchSessionFeedFlagTail     int
	workbenchSessionFeedFlagBefore   string
	workbenchSessionFeedFlagJSON     bool
)

func init() {
	c := workbenchSessionFeedCmd
	fs := c.Flags()
	fs.Int64Var(&workbenchSessionFeedFlagSession, "session", 0, "terminal session id")
	fs.StringVar(&workbenchSessionFeedFlagAfter, "after", "", "cursor from a previous call: print only what follows")
	fs.StringVar(&workbenchSessionFeedFlagSubagent, "subagent", "", "tool_use id of a subagent: print its feed")
	fs.IntVar(&workbenchSessionFeedFlagTail, "tail", 0, "print only the last N entries (N >= 1)")
	fs.StringVar(&workbenchSessionFeedFlagBefore, "before", "", "with --tail: the page before this entry id")
	fs.BoolVar(&workbenchSessionFeedFlagJSON, "json", false, "output JSON")
	_ = c.MarkFlagRequired("session")
	c.MarkFlagsMutuallyExclusive("after", "subagent")
	c.MarkFlagsMutuallyExclusive("tail", "after")
	c.MarkFlagsMutuallyExclusive("tail", "subagent")
	workbenchCmd.AddCommand(c)
}

// sessionFeedJSON is the pinned output of `workbench session-feed --json`.
type sessionFeedJSON struct {
	SessionID      int64                         `json:"session_id"`
	Cursor         string                        `json:"cursor"`
	Entries        []sessionFeedEntryJSON        `json:"entries"`
	Activity       *sessionfeed.Activity         `json:"activity"` // the agent's open tool call, or null
	Live           *sessionfeed.Live             `json:"live"`
	LiveOK         bool                          `json:"live_ok"`
	LiveError      string                        `json:"live_error,omitempty"`
	Before         string                        `json:"before,omitempty"` // with --tail: id of the page's first entry, omitted at entry 0
	Subagents      []sessionFeedSubagentItemJSON `json:"subagents"`
	Skipped        int                           `json:"skipped"`
	UnknownRecords map[string]int                `json:"unknown_records"`
	// TranscriptDirs maps a Claude Code conversation to the directory of the
	// transcript read for it (the folder's or a worktree's project): Open
	// output reads an agent's output only from that project. Codex
	// conversations are absent; omitted when there are none and on a
	// --subagent read.
	TranscriptDirs map[string]string `json:"transcript_dirs,omitempty"`
	// Replaced lists the conversations (with --after) whose entries here are
	// all there are: the reader replaces what it holds of them instead of
	// adding to it. Omitted when there are none; only a PulledFeed sets it.
	Replaced []string `json:"replaced,omitempty"`
}

type sessionFeedEntryJSON struct {
	ID           string                   `json:"id"`
	Kind         sessionfeed.Kind         `json:"kind"`
	At           time.Time                `json:"at"`
	Text         string                   `json:"text"`
	Conversation string                   `json:"conversation"`
	AskID        int64                    `json:"ask_id,omitempty"`
	Title        string                   `json:"title,omitempty"`
	Via          string                   `json:"via,omitempty"`
	EventType    string                   `json:"event_type,omitempty"`
	Subagent     *sessionfeed.SubagentRef `json:"subagent,omitempty"`
	Peer         *sessionfeed.PeerRef     `json:"peer,omitempty"`
	Task         *sessionfeed.TaskRef     `json:"task,omitempty"`
}

func toSessionFeedEntries(es []sessionfeed.Entry) []sessionFeedEntryJSON {
	out := make([]sessionFeedEntryJSON, 0, len(es))
	for _, e := range es {
		out = append(out, sessionFeedEntryJSON{
			ID: e.ID, Kind: e.Kind, At: e.At, Text: e.Text, Conversation: e.Conversation,
			AskID: e.AskID, Title: e.Title, Via: e.Via, EventType: e.EventType, Subagent: e.Subagent, Peer: e.Peer, Task: e.Task,
		})
	}
	return out
}

// sessionFeedSubagentRefJSON is an entry's subagent object plus started_at;
// only `subagents` list items carry it (entries keep the five pinned keys).
type sessionFeedSubagentRefJSON struct {
	ToolUseID   string    `json:"tool_use_id"`
	AgentID     string    `json:"agent_id"`
	Type        string    `json:"type"`
	Description string    `json:"description"`
	Status      string    `json:"status"`
	StartedAt   time.Time `json:"started_at"`
}

// sessionFeedSubagentItemJSON is a `subagents` list item: the entry fields
// with the richer subagent object.
type sessionFeedSubagentItemJSON struct {
	sessionFeedEntryJSON
	Subagent *sessionFeedSubagentRefJSON `json:"subagent,omitempty"`
}

func toSessionFeedSubagentItems(es []sessionfeed.Entry) []sessionFeedSubagentItemJSON {
	out := make([]sessionFeedSubagentItemJSON, 0, len(es))
	for _, e := range es {
		item := sessionFeedSubagentItemJSON{sessionFeedEntryJSON: toSessionFeedEntries([]sessionfeed.Entry{e})[0]}
		item.sessionFeedEntryJSON.Subagent = nil
		if r := e.Subagent; r != nil {
			item.Subagent = &sessionFeedSubagentRefJSON{ToolUseID: r.ToolUseID, AgentID: r.AgentID, Type: r.Type,
				Description: r.Description, Status: r.Status, StartedAt: r.StartedAt}
		}
		out = append(out, item)
	}
	return out
}

// sessionFeedBusyTimeout is how long the read waits out another process's write lock.
const sessionFeedBusyTimeout = 2 * time.Second

func runWorkbenchSessionFeed(cmd *cobra.Command, _ []string) error {
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	id := workbenchSessionFeedFlagSession
	tail := workbenchSessionFeedFlagTail
	if cmd.Flags().Changed("tail") && tail < 1 {
		return errors.New("--tail must be at least 1")
	}
	if workbenchSessionFeedFlagBefore != "" && !cmd.Flags().Changed("tail") {
		return errors.New("--before needs --tail")
	}
	var after *sessionfeed.Cursor
	if workbenchSessionFeedFlagAfter != "" {
		c, err := sessionfeed.ParseCursor(workbenchSessionFeedFlagAfter)
		if err != nil {
			return err
		}
		after = &c
	}
	cfg, err := loadWorkbenchCLIConfig()
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}
	database, err := db.OpenExisting(cfg.DBPath(), sessionFeedBusyTimeout)
	if err != nil {
		return err
	}
	defer database.Close()

	sess, err := sessionagent.LoadSession(database, id)
	if errors.Is(err, db.ErrTerminalSessionNotFound) {
		return fmt.Errorf("session %d not found", id)
	}
	if err != nil {
		return err
	}
	if err := requireAgentSession(sess); err != nil {
		return err
	}
	convs, err := sessionFeedConversations(ctx, database, sess)
	if err != nil {
		return err
	}
	lookup := sessionFeedAskLookup(database, sess.WorkbenchID)

	out, err := buildSessionFeedOutput(ctx, id, convs, after, lookup, workbenchSessionFeedFlagSubagent, tail, workbenchSessionFeedFlagBefore)
	if err != nil {
		return err
	}
	namePeers(ctx, database, out.Entries)
	w := cmd.OutOrStdout()
	if workbenchSessionFeedFlagJSON {
		return writeJSON(w, out)
	}
	printSessionFeed(w, out.Entries)
	return nil
}

// namePeers fills the title and folder of the outgoing peer entries that
// carry only the receiver's id (a send_to_session call): the receiver's row
// names them. A receiver that is gone, or a read that fails, leaves them
// empty and the entry renders with the id.
func namePeers(ctx context.Context, database *db.DB, entries []sessionFeedEntryJSON) {
	for _, e := range entries {
		p := e.Peer
		if p == nil || p.Direction != sessionfeed.PeerOut || p.SessionID <= 0 {
			continue
		}
		// A started sub-session read from its result alone has no title yet.
		if p.Kind == sessionfeed.PeerStarted && p.Title != "" {
			continue
		}
		if s, err := sessionagent.LoadSession(database, p.SessionID); err == nil {
			p.Title = s.Title
		}
		if p.Kind == sessionfeed.PeerStarted {
			continue
		}
		if fid, err := database.SessionFolderID(ctx, p.SessionID); err == nil {
			if f, err := database.WorkbenchFolderByID(ctx, fid); err == nil {
				p.Folder = f.Name
			}
		}
	}
}

// requireAgentSession refuses sessions the feed cannot read: shells.
func requireAgentSession(sess *db.TerminalSession) error {
	if !agentkind.IsAgent(sess.Kind) {
		return fmt.Errorf("session %d is not an agent session", sess.ID)
	}
	return nil
}

// buildSessionFeedOutput reads either one subagent's feed (sub set) or the
// tab's chat after the cursor.
func buildSessionFeedOutput(ctx context.Context, id int64, convs []sessionfeed.Conversation, after *sessionfeed.Cursor, lookup sessionfeed.AskLookup, sub string, tail int, before string) (sessionFeedJSON, error) {
	out := sessionFeedJSON{SessionID: id, Entries: []sessionFeedEntryJSON{}, Subagents: []sessionFeedSubagentItemJSON{}, UnknownRecords: map[string]int{}}
	if sub != "" {
		res, path, err := sessionfeed.FindSubagentContext(ctx, convs, sub)
		if err != nil {
			return out, err
		}
		if path == "" { // a PulledFeed's subagent: no file says what it does now
			out.LiveError = "Activity unavailable"
		} else {
			codex := strings.HasPrefix(sub, "codex:")
			out.Activity = sessionFeedActivity(path, codex, !codex)
			h := harness.ID(agentkind.Claude)
			if codex {
				h = harness.ID(agentkind.Codex)
			}
			setSessionFeedLive(&out, sessionfeed.Conversation{Path: path, Harness: h, AgentSessionID: strings.TrimPrefix(sub, "codex:")}, !codex)
		}
		var markers []sessionfeed.Entry
		for _, e := range res.Entries {
			if e.Kind == sessionfeed.KindSubagent {
				markers = append(markers, e)
			}
		}
		out.Entries, out.Subagents = toSessionFeedEntries(res.Entries), toSessionFeedSubagentItems(markers)
		out.Skipped = res.Skipped
		maps.Copy(out.UnknownRecords, res.Unknown)
		return out, nil
	}
	var feed *sessionfeed.Feed
	var err error
	if tail > 0 {
		feed, out.Before, err = sessionfeed.BuildTailContext(ctx, convs, after, lookup, before, tail)
	} else {
		feed, err = sessionfeed.BuildContext(ctx, convs, after, lookup)
	}
	if err != nil {
		return out, err
	}
	out.TranscriptDirs = transcriptDirs(convs)
	if feed.Cursor.Conv != "" {
		out.Cursor = feed.Cursor.String()
	}
	if len(convs) > 0 {
		last := convs[len(convs)-1]
		setSessionFeedLive(&out, last, false)
		if !last.Pulled() {
			out.Activity = sessionFeedActivity(last.Path, last.Rollout(), false)
		} else if out.Live != nil && out.Live.Current != nil {
			a := out.Live.Current
			out.Activity = &sessionfeed.Activity{Tool: a.Tool, Summary: a.Summary, StartedAt: a.StartedAt, More: a.More}
		}
	}
	out.Entries, out.Subagents = toSessionFeedEntries(feed.Entries), toSessionFeedSubagentItems(feed.Subagents)
	out.Skipped, out.Replaced = feed.Skipped, feed.Replaced
	maps.Copy(out.UnknownRecords, feed.Unknown)
	return out, nil
}

// transcriptDirs is the directory of each Claude Code conversation's
// transcript; nil when there is none.
func transcriptDirs(convs []sessionfeed.Conversation) map[string]string {
	var dirs map[string]string
	for _, c := range convs {
		if c.Rollout() || c.AgentSessionID == "" || c.Path == "" {
			continue
		}
		if dirs == nil {
			dirs = map[string]string{}
		}
		dirs[c.AgentSessionID] = filepath.Dir(c.Path)
	}
	return dirs
}

// The live hint has its own failure envelope: exit-0 feed reads must not
// silently leave a previous tool looking current when the hint failed.
func setSessionFeedLive(out *sessionFeedJSON, c sessionfeed.Conversation, sidechain bool) {
	live, err := sessionfeed.LiveOf(c, sidechain, time.Now())
	if err != nil {
		out.LiveError = "Activity unavailable"
		return
	}
	out.Live, out.LiveOK = live, true
}

// sessionFeedActivity reads the open tool call at the transcript's tail. A
// read error leaves it null: the activity line is a hint, never a failure.
func sessionFeedActivity(path string, codex, sidechain bool) *sessionfeed.Activity {
	a, err := sessionfeed.ActivityOf(path, codex, sidechain)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			fmt.Fprintf(os.Stderr, "session-feed: activity: %v\n", err)
		}
		return nil
	}
	return a
}

// sessionFeedConversations lists the tab's conversations in ledger order
// whose transcripts exist.
func sessionFeedConversations(ctx context.Context, database *db.DB, sess *db.TerminalSession) ([]sessionfeed.Conversation, error) {
	a, ok := sessionagent.Of(sess.Kind)
	if !ok {
		return nil, fmt.Errorf("session %d is not an agent session", sess.ID)
	}
	return a.Conversations(ctx, database, sess.ID, sess.FolderPath, sess.TranscriptPath.String, sessionFeedEnv())
}

// sessionFeedEnv is where this process finds the agents' transcripts: each
// harness's home through this package's test seams (agentsClaudeDir,
// terminalCodexHome), and the CLI a PulledFeed asks by the config
// (agents.<id>.path; a config that does not load leaves the module's lookup).
func sessionFeedEnv() harness.Env {
	cfg, err := loadWorkbenchCLIConfig()
	if err != nil {
		cfg = nil
	}
	return harness.Env{Config: cfg, Overrides: map[harness.ID]harness.Override{
		harness.ID(agentkind.Claude): {Home: func() string { return agentsClaudeDir() }},
		harness.ID(agentkind.Codex):  {Home: func() string { return terminalCodexHome() }},
	}}
}

// sessionOwnerTurns is record_decision's owner_quote reader: the owner's
// messages from every transcript the tab had (its whole ledger, resolved like
// the feed's conversations), naming the ids whose transcript is gone, less
// its launch prompts (launchTurnDropped).
func sessionOwnerTurns(database *db.DB) tools.OwnerTurnsFunc {
	return func(ctx context.Context, sess *db.TerminalSession) ([]string, []string, error) {
		a, ok := sessionagent.Of(sess.Kind)
		if !ok {
			return nil, nil, fmt.Errorf("session %d is not an agent session", sess.ID)
		}
		// The tool's row leaves the stored transcript path unread.
		loaded, err := sessionagent.LoadSession(database, sess.ID)
		if err != nil {
			return nil, nil, fmt.Errorf("loading session %d: %w", sess.ID, err)
		}
		convs, err := a.AllConversations(ctx, database, sess.ID, loaded.FolderPath, loaded.TranscriptPath.String, sessionFeedEnv())
		if err != nil {
			return nil, nil, fmt.Errorf("listing session %d's transcripts: %w", sess.ID, err)
		}
		turns, missing, err := sessionfeed.OwnerTurnsContext(ctx, convs)
		if err != nil {
			return nil, nil, fmt.Errorf("reading session %d's transcripts: %w", sess.ID, err)
		}
		return launchTurnDropped(turns), missing, nil
	}
}

// launchTurnDropped is the turns' evidence (sessionfeed.OwnerTurn.Evidence;
// a turn without any is left out) less every launch prompt: the first owner
// message of each conversation of the tab's ledger, and any other turn whose
// launchKey equals one of theirs — in any order. Launch prompts are keyed on
// the whole text, before any cut to the owner's words (a Watchman correction
// that started the tab is a launch prompt as a whole). Whoever
// launched the tab — the owner's start sheet, a work-on prompt, a parent
// agent's sub-session brief, Watchman's next start — wrote it through the
// first-prompt env, and a resumed conversation another tab started, a fork
// or a replayed history carries that prompt anywhere in any conversation
// (A→B→A: B's launch replayed into resumed A comes before B in turns),
// maybe with drifted case, spacing, quotes or symbols. The accepted cost is a false
// refusal: an owner message equal to any launch prompt, even an earlier
// one, and the owner's first message after a /clear (the row does not
// record whether there was one) cannot be quoted — a refusal at worst,
// never a forged owner.
func launchTurnDropped(turns []sessionfeed.OwnerTurn) []string {
	var launch [3]map[string]bool
	for k := range launch {
		launch[k] = map[string]bool{}
	}
	for _, t := range turns {
		if t.Index == 0 {
			for k, key := range launchKeys(t.Text) {
				launch[k][key] = true
			}
		}
	}
	out := make([]string, 0, len(turns))
	for _, t := range turns {
		if t.Evidence == "" {
			continue
		}
		keys := launchKeys(t.Text)
		if !launch[0][keys[0]] && !launch[1][keys[1]] && !launch[2][keys[2]] {
			out = append(out, t.Evidence)
		}
	}
	return out
}

// launchKeys are a text's three launch fingerprints, letters and digits only,
// words case-folded as the quote matcher folds them
// (sessionfeed.NormalizeQuote) and joined by single spaces. A replay is a
// launch when either matches the same fingerprint of a launch prompt:
//   - [0] drops every other rune inside a word ("Don't" is "dont", "schema."
//     is "schema") and every token with no letter or digit ("schema ." is
//     "schema");
//   - [1] turns every other rune into a space before the split ("A->B" and
//     "A -> B" are both "a b");
//   - [2] is all of them run together, no spaces, so a replay that drifted
//     both ways at once ("Don't … A->B" vs "Dont … A -> B") still matches.
//
// Each is looser than the matcher, so they only drop more.
func launchKeys(s string) [3]string {
	alnum := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }
	var words []string
	for _, w := range strings.Fields(sessionfeed.NormalizeQuote(s)) {
		if w = strings.Map(func(r rune) rune {
			if alnum(r) {
				return r
			}
			return -1
		}, w); w != "" {
			words = append(words, w)
		}
	}
	spaced := strings.Map(func(r rune) rune {
		if alnum(r) {
			return r
		}
		return ' '
	}, s)
	return [3]string{strings.Join(words, " "), sessionfeed.NormalizeQuote(spaced), strings.Join(words, "")}
}

// sessionFeedAskLookup resolves asks of the session's own workbench only
// (sessionfeed.AskLookupFor). Reading never marks an ask delivered.
func sessionFeedAskLookup(database *db.DB, workbench sql.NullInt64) sessionfeed.AskLookup {
	if !workbench.Valid {
		return nil
	}
	return sessionfeed.AskLookupFor(database, workbench.Int64)
}

func printSessionFeed(w io.Writer, entries []sessionFeedEntryJSON) {
	for _, e := range entries {
		at := "--:--"
		if !e.At.IsZero() {
			at = e.At.Local().Format("15:04")
		}
		switch e.Kind {
		case sessionfeed.KindSeparator:
			fmt.Fprintln(w, "── new conversation ──")
		case sessionfeed.KindBrief:
			fmt.Fprintf(w, "%s  Watchtower: brief\n", at)
		case sessionfeed.KindOwner:
			fmt.Fprintf(w, "%s  You:\n%s\n", at, indentFeedText(e.Text))
		case sessionfeed.KindAgent:
			fmt.Fprintf(w, "%s  Agent:\n%s\n", at, indentFeedText(e.Text))
		case sessionfeed.KindWatchtower:
			label := "Watchtower"
			if e.Via != "" {
				label += " (" + e.Via + ")"
			}
			fmt.Fprintf(w, "%s  %s:\n%s\n", at, label, indentFeedText(e.Text))
		case sessionfeed.KindAskAnswer:
			head := fmt.Sprintf("%s  Ask #%d answered", at, e.AskID)
			if e.Title != "" {
				head += " — " + e.Title
			}
			fmt.Fprintln(w, head)
			if e.Text != "" {
				fmt.Fprintln(w, indentFeedText(e.Text))
			}
		case sessionfeed.KindPeer:
			if p := e.Peer; p != nil {
				fmt.Fprintf(w, "%s  Peer %s %s #%d %s\n", at, p.Direction, p.Kind, p.SessionID, p.Title)
				if e.Text != "" {
					fmt.Fprintln(w, indentFeedText(e.Text))
				}
			}
		case sessionfeed.KindEvent:
			fmt.Fprintf(w, "· %s\n", e.Title)
		case sessionfeed.KindSubagent:
			if r := e.Subagent; r != nil {
				fmt.Fprintf(w, "%s  Subagent %s: %s [%s]\n", at, r.Type, r.Description, r.Status)
			}
		}
	}
}

func indentFeedText(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i, l := range lines {
		if l != "" {
			lines[i] = "    " + l
		}
	}
	return strings.Join(lines, "\n")
}

// watchmanSessionFeed reads the last n dialog lines of a session's chat feed
// for the brief of a stall restart: "<who>: <first line, clipped>", owner,
// agent and Watchtower entries only.
func watchmanSessionFeed(database *db.DB) func(ctx context.Context, sessionID int64, n int) ([]string, error) {
	return func(ctx context.Context, sessionID int64, n int) ([]string, error) {
		sess, err := sessionagent.LoadSession(database, sessionID)
		if err != nil {
			return nil, fmt.Errorf("loading session %d: %w", sessionID, err)
		}
		convs, err := sessionFeedConversations(ctx, database, sess)
		if err != nil {
			return nil, err
		}
		feed, err := sessionfeed.BuildContext(ctx, convs, nil, nil)
		if err != nil {
			return nil, fmt.Errorf("reading the feed of session %d: %w", sessionID, err)
		}
		var lines []string
		for _, e := range feed.Entries {
			if e.Kind != sessionfeed.KindOwner && e.Kind != sessionfeed.KindAgent && e.Kind != sessionfeed.KindWatchtower {
				continue
			}
			text := strings.TrimSpace(strings.SplitN(strings.TrimSpace(e.Text), "\n", 2)[0])
			if text == "" {
				continue
			}
			lines = append(lines, string(e.Kind)+": "+watchman.Clip(text, 300))
		}
		if len(lines) > n {
			lines = lines[len(lines)-n:]
		}
		return lines, nil
	}
}

// watchmanTestOutputMax bounds the test output one judge run searches.
const watchmanTestOutputMax = 2 << 20

// watchmanTestOutput reads the test runs of the sessions and their edits, from
// their transcripts (the goal judge checks a test it is told passed). A
// session that is gone is left out; one that cannot be read fails the whole
// read, for it may hold the edit that makes a run stale.
func watchmanTestOutput(database *db.DB) func(ctx context.Context, sessions []int64) (sessionfeed.TestEvidence, error) {
	return func(ctx context.Context, sessions []int64) (sessionfeed.TestEvidence, error) {
		var convs []sessionfeed.Conversation
		for _, id := range sessions {
			sess, err := sessionagent.LoadSession(database, id)
			if err == nil {
				var cs []sessionfeed.Conversation
				if cs, err = sessionFeedConversations(ctx, database, sess); err == nil {
					convs = append(convs, cs...)
				}
			}
			if ctx.Err() != nil {
				return sessionfeed.TestEvidence{}, ctx.Err()
			}
			if err != nil && !errors.Is(err, db.ErrTerminalSessionNotFound) {
				return sessionfeed.TestEvidence{}, fmt.Errorf("session %d: %w", id, err)
			}
		}
		return sessionfeed.TestOutput(ctx, convs, watchman.Redact, watchmanTestOutputMax)
	}
}
