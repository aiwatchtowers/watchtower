package cmd

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/asks"
	"watchtower/internal/db"
	"watchtower/internal/sessionstate"
)

// The escalation's reasons (spec 2026-10-10-owner-asks-v2 Part 5.2), each
// with the summary line the raised ask carries.
const (
	escalateReasonTimeout = "timeout"
	escalateReasonLeft    = "left"
	escalateReasonAway    = "away"
)

// Outcomes and error codes of `workbench escalate-question` (Part 5.3). The
// Desktop retries busy and open_cap only.
const (
	escalateFiled = "filed"
	escalateGone  = "gone"

	escalateErrBusy     = "busy"
	escalateErrOpenCap  = "open_cap"
	escalateErrNotFound = "not_found"
	escalateErrBadArgs  = "bad_args"
	escalateErrSchema   = "schema" // the database could not take its pragmas or migrations
	escalateErrInternal = "internal"
)

// escalateBusyTimeout is how long the escalation's write transaction waits
// for another process's write lock before it answers busy (the Desktop
// retries). A var for tests.
var escalateBusyTimeout = 5 * time.Second

var workbenchEscalateCmd = &cobra.Command{
	Use:   "escalate-question",
	Short: "Raise a terminal session's unanswered chat question to an owner ask",
	Long: "--workbench N --session S --at <chat_question_at> --reason timeout|left|away: files the chat\n" +
		"question the Stop ask guard recorded on session S as a question ask raised from chat (origin\n" +
		"chat), in one transaction and only while it is still the stored one (chat_question_at equals\n" +
		"--at) and the session still waits on that turn end (agent_state waiting, stamped at most 30 s\n" +
		"after the question); the question is cleared as it is filed. Prints one JSON object:\n" +
		"{\"ok\": true, \"outcome\": \"filed\", \"ask_id\", \"level\"}, {\"ok\": true, \"outcome\": \"gone\"} when\n" +
		"the question is no longer there to raise, or {\"ok\": false, \"error_code\", \"error\"} with\n" +
		"error_code busy, open_cap, not_found, bad_args, schema or internal, nothing written. Always\n" +
		"exits 0. The Desktop runs it; nothing is typed into the terminal.",
	// No root schema/config pre-run: a broken config answers ok: false like
	// any other failure; the DB is opened by the command. Skipping
	// ensureSchemaFormat is safe, as for session-state: the Desktop runs this
	// only over a chat_question_at it read, which only a goose-era database
	// past that legacy upgrade holds.
	PersistentPreRunE: func(*cobra.Command, []string) error { return nil },
	Args:              cobra.ArbitraryArgs,
	RunE: func(cmd *cobra.Command, args []string) (err error) {
		defer func() {
			if r := recover(); r != nil {
				err = writeEscalateResult(cmd.OutOrStdout(), escalateFailure(escalateErrInternal, fmt.Errorf("panic: %v", r)))
			}
		}()
		return writeEscalateResult(cmd.OutOrStdout(), runEscalateQuestion(args))
	},
}

var (
	workbenchEscalateFlagWorkbench int64
	workbenchEscalateFlagSession   int64
	workbenchEscalateFlagAt        string
	workbenchEscalateFlagReason    string
)

func init() {
	c := workbenchEscalateCmd
	c.Flags().Int64Var(&workbenchEscalateFlagWorkbench, workbenchFlag, 0, "workbench id")
	c.Flags().Int64Var(&workbenchEscalateFlagSession, "session", 0, "terminal session id")
	c.Flags().StringVar(&workbenchEscalateFlagAt, "at", "", "the chat_question_at the Desktop read, verbatim")
	c.Flags().StringVar(&workbenchEscalateFlagReason, "reason", "", "timeout, left or away")
	// A flag cobra cannot parse is a bad_args envelope with exit 0, never a
	// usage error: the Desktop reads the envelope.
	c.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error {
		return writeEscalateResult(cmd.OutOrStdout(), escalateFailure(escalateErrBadArgs, err))
	})
	workbenchCmd.AddCommand(c)
}

// escalateResult is the verb's one JSON object.
type escalateResult struct {
	OK        bool   `json:"ok"`
	Outcome   string `json:"outcome,omitempty"`
	AskID     int64  `json:"ask_id,omitempty"`
	Level     string `json:"level,omitempty"`
	ErrorCode string `json:"error_code,omitempty"`
	Error     string `json:"error,omitempty"`
}

func escalateFailure(code string, err error) escalateResult {
	return escalateResult{OK: false, ErrorCode: code, Error: err.Error()}
}

// writeEscalateResult prints res and never fails the command: the exit code
// stays 0 whatever happened (an unwritable stdout has no reader anyway, so
// its error is dropped on purpose).
func writeEscalateResult(w io.Writer, res escalateResult) error {
	_ = writeJSON(w, res)
	return nil
}

// escalateArgs is the parsed command line.
type escalateArgs struct {
	workbenchID, sessionID int64
	at                     string
	asked                  time.Time
	reason                 string
}

func parseEscalateArgs(positional []string) (escalateArgs, error) {
	var a escalateArgs
	if len(positional) > 0 {
		return a, fmt.Errorf("unexpected argument %q", briefClip(positional[0], 40))
	}
	if a.workbenchID = workbenchEscalateFlagWorkbench; a.workbenchID <= 0 {
		return a, errors.New("--workbench takes a positive id")
	}
	if a.sessionID = workbenchEscalateFlagSession; a.sessionID <= 0 {
		return a, errors.New("--session takes a positive id")
	}
	a.at = workbenchEscalateFlagAt
	var ok bool
	if a.asked, ok = db.ParseAgentStateStamp(a.at); !ok {
		return a, fmt.Errorf("--at %q is not a chat_question_at stamp", briefClip(a.at, 40))
	}
	switch a.reason = workbenchEscalateFlagReason; a.reason {
	case escalateReasonTimeout, escalateReasonLeft, escalateReasonAway:
	default:
		return a, fmt.Errorf("--reason must be timeout, left or away, not %q", briefClip(a.reason, 20))
	}
	return a, nil
}

// errEscalateOpenCap is open_cap's fixed text (spec Part 5.3).
var errEscalateOpenCap = errors.New("too many open asks")

// runEscalateQuestion parses, opens the database (migrating it, as every
// writer CLI) and raises the question.
func runEscalateQuestion(positional []string) escalateResult {
	a, err := parseEscalateArgs(positional)
	if err != nil {
		return escalateFailure(escalateErrBadArgs, err)
	}
	cfg, err := loadWorkbenchCLIConfig()
	if err != nil {
		return escalateFailure(escalateErrInternal, fmt.Errorf("loading config: %w", err))
	}
	database, err := db.Open(cfg.DBPath())
	switch {
	case db.IsBusy(err), errors.Is(err, db.ErrMigrationInProgress):
		return escalateFailure(escalateErrBusy, fmt.Errorf("opening database: %w", err))
	case errors.Is(err, db.ErrSchemaSetup):
		return escalateFailure(escalateErrSchema, fmt.Errorf("opening database: %w", err))
	case err != nil:
		return escalateFailure(escalateErrInternal, fmt.Errorf("opening database: %w", err))
	}
	defer database.Close()
	if err := database.SetBusyTimeout(escalateBusyTimeout); err != nil {
		return escalateFailure(escalateErrInternal, err)
	}
	held, err := escalateWaitsForSubSessions(database, a.sessionID, func(ctx context.Context) (map[int64]bool, error) {
		return escalateHostRuns(ctx, cfg)
	})
	switch {
	case db.IsBusy(err), err == nil && held != nil:
		// Live sub-sessions (or a locked read): busy, which the Desktop retries.
		return escalateFailure(escalateErrBusy, errors.Join(held, err))
	case err != nil:
		return escalateFailure(escalateErrInternal, err)
	}
	res, err := escalateQuestion(database, a, hookNow())
	switch {
	case err == nil:
		return res
	case db.IsBusy(err):
		return escalateFailure(escalateErrBusy, err)
	case errors.Is(err, db.ErrTooManyOpenAsks):
		return escalateFailure(escalateErrOpenCap, errEscalateOpenCap)
	case errors.Is(err, db.ErrNotInWorkbench), errors.Is(err, db.ErrTerminalSessionNotFound):
		return escalateFailure(escalateErrNotFound, err)
	}
	return escalateFailure(escalateErrInternal, err)
}

// escalateHostRuns is the session host's runs (hostRuns); a var for tests.
var escalateHostRuns = hostRuns

// escalateHostReadTimeout bounds the host read a parent's escalation makes.
const escalateHostReadTimeout = 2 * time.Second

// escalateWaitsForSubSessions is the PROJ-11 hold (spec 2026-11-18 §6.5): a
// session's question is not raised while a sub-session of it is live — the
// parent waits on its children, not on the owner. held names the live
// sub-sessions (the envelope's busy: the Desktop retries); err is a read that
// failed (the database, or the host for a session that has sub-sessions),
// which the caller maps to busy or internal. A session without sub-sessions
// never reaches the host.
func escalateWaitsForSubSessions(
	database *db.DB, sessionID int64, runs func(context.Context) (map[int64]bool, error),
) (held, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), escalateHostReadTimeout)
	defer cancel()
	children, err := sessionstate.CountLiveChildren(ctx, database, sessionID, func(int64) bool { return true })
	if err != nil || children == 0 {
		return nil, err //nolint:wrapcheck // CountLiveChildren names the session
	}
	live, err := runs(ctx)
	if err != nil {
		return nil, fmt.Errorf("session %d has sub-sessions and the session host could not be read: %w", sessionID, err)
	}
	n, err := sessionstate.CountLiveChildren(ctx, database, sessionID, func(id int64) bool { return live[id] })
	if err != nil {
		return nil, err //nolint:wrapcheck // CountLiveChildren names the session
	}
	if !sessionstate.MayEscalate(sessionstate.Row{LiveChildren: n}) {
		return fmt.Errorf("%d sub-sessions of session %d are still working", n, sessionID), nil
	}
	return nil, nil
}

// escalateQuestion is Part 5.3's compare-and-take: in one write transaction
// it takes session a.sessionID's chat question only while it is still the
// one stored at a.at and the session waits on that turn end
// (db.TakeChatQuestion), and files it as a question ask of origin chat; at
// the open-ask cap the transaction rolls back, so the question stays.
func escalateQuestion(database *db.DB, a escalateArgs, now time.Time) (escalateResult, error) {
	res := escalateResult{OK: true, Outcome: escalateGone}
	err := database.WithTx(func(tx *sql.Tx) error {
		q, err := database.TakeChatQuestion(tx, a.sessionID, a.workbenchID, a.at)
		if err != nil || q == nil {
			return err
		}
		ask, level, err := escalatedAsk(database, tx, a, *q, now)
		if err != nil {
			return err
		}
		id, _, err := database.InsertOwnerAsk(tx, ask)
		if err != nil {
			return err
		}
		res = escalateResult{OK: true, Outcome: escalateFiled, AskID: id, Level: level}
		return nil
	})
	if err != nil {
		return escalateResult{}, err
	}
	return res, nil
}

// escalatedAsk builds the raised ask (Part 5.3 step 2): one question q1 with
// the stored options, the question clipped to the title on one line, the
// summary from escalatedSummary, the session's single linked target (none
// for none or several), origin chat asked at a.at;
// validated with origin chat, its level classified (Full for a recorded full request).
func escalatedAsk(database *db.DB, tx *sql.Tx, a escalateArgs, q db.ChatQuestion, now time.Time) (db.OwnerAsk, string, error) {
	opts := make([]asks.Option, 0, len(q.Options))
	for _, o := range q.Options {
		opts = append(opts, asks.Option{Label: o.Label, Recommended: o.Recommended})
	}
	in := asks.Input{
		Kind:      asks.KindQuestion,
		Title:     escalatedTitle(q),
		Summary:   escalatedSummary(q, escalateReasonLine(a.reason, now.Sub(a.asked))),
		Questions: []asks.Question{{ID: "q1", Question: q.Question, Options: opts}},
	}
	payload, err := asks.Validate(in, asks.OriginChat)
	if err != nil {
		return db.OwnerAsk{}, "", fmt.Errorf("the stored chat question is no valid ask: %w", err)
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return db.OwnerAsk{}, "", fmt.Errorf("encoding the ask: %w", err)
	}
	var target sql.NullInt64
	linked, err := database.SessionLinkedTargetsTx(tx, a.sessionID)
	if err != nil {
		return db.OwnerAsk{}, "", err
	}
	if len(linked) == 1 {
		target = sql.NullInt64{Int64: linked[0], Valid: true}
	}
	level := asks.Level(asks.KindQuestion, payload, asks.OriginChat)
	if q.Level == asks.LevelFull {
		level = asks.LevelFull // a full request the soft guard recorded (spec 2026-10-15 §7.1)
	}
	return db.OwnerAsk{
		WorkbenchID: a.workbenchID,
		SessionID:   sql.NullInt64{Int64: a.sessionID, Valid: true},
		TargetID:    target,
		Kind:        asks.KindQuestion,
		Title:       strings.TrimSpace(in.Title),
		Summary:     in.Summary,
		Payload:     string(body),
		Level:       level,
		Origin:      asks.OriginChat,
		ChatAskedAt: a.at,
	}, level, nil
}

// escalatedTitle is the raised ask's title: the question's start on one
// line, its inline Markdown marks dropped (the drawer header and the phone
// show a title as plain text), clipped to asks.MaxTitleRunes.
func escalatedTitle(q db.ChatQuestion) string {
	return clipRunes(oneLine(plainInline(q.Question)), asks.MaxTitleRunes)
}

// escalatedSummary is the raised ask's summary, reasonLine always its last
// line (the Desktop drawer shows that line apart, as a caption): for a chat
// question the recorded context, a blank line and reasonLine; reasonLine
// alone without a context and for a recorded full request — the question is
// the title and q1, which every reader (the drawer, the phone, the CLI)
// shows, so it is never repeated here. testdata/escalate/summaries.json pins
// these shapes for the Desktop.
func escalatedSummary(q db.ChatQuestion, reasonLine string) string {
	if q.Level != asks.LevelFull && q.Context != "" {
		return q.Context + "\n\n" + reasonLine
	}
	return reasonLine
}

// escalateReasonLine is the summary's last line for reason, waited being how
// long the question has gone unanswered.
func escalateReasonLine(reason string, waited time.Duration) string {
	switch reason {
	case escalateReasonLeft:
		return "Asked in the terminal; you left the session."
	case escalateReasonAway:
		return "Asked in the terminal while you were away."
	}
	return fmt.Sprintf("Asked in the terminal; no answer for %d min.", max(int(waited/time.Minute), 0))
}
