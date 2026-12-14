package tools

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"watchtower/internal/asks"
	"watchtower/internal/db"
	"watchtower/internal/sessionfeed"
)

// ---- record_decision ---------------------------------------------------

// Caps of record_decision's texts, in runes after normalizing.
const (
	maxDecisionRunes       = 200
	maxDecisionDetailRunes = 300
)

// Who decided, as session_decisions.decided_by stores it (SDEC-01: derived
// here, never read from the call).
const (
	decidedByOwner    = "owner"
	decidedByWatchman = "watchman"
	decidedByAgent    = "agent"
)

// OwnerTurnsFunc reads the owner's messages from every transcript terminal
// session sess had; missing names the agent session ids whose transcript is
// gone, err is a failed read of one that exists.
type OwnerTurnsFunc func(ctx context.Context, sess *db.TerminalSession) (turns []string, missing []string, err error)

// recordDecisionArgs has no decided_by: who decided is derived from the
// session's own state, and decodeStrict refuses a call that names it.
type recordDecisionArgs struct {
	Decision   string `json:"decision" jsonschema:"what you chose, one line, at most 200 characters"`
	Why        string `json:"why,omitempty" jsonschema:"why, at most 300 characters"`
	IfWrong    string `json:"if_wrong,omitempty" jsonschema:"what happens or what to redo if this turns out wrong, at most 300 characters"`
	AskID      int64  `json:"ask_id,omitempty" jsonschema:"an answered ask of this session that settled it"`
	OwnerQuote string `json:"owner_quote,omitempty" jsonschema:"the owner's words in this session's terminal that settled it, copied exactly (3 or more words, or a whole short message); at most 300 characters"`
	TargetID   int64  `json:"target_id,omitempty" jsonschema:"the workbench target it concerns (default: the session's target)"`
	Reason     string `json:"reason" jsonschema:"one sentence: why you record it"`
}

// oneLine trims s and collapses every whitespace run, newlines included, to
// one space.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// normalized is a with its texts one-lined, as they are checked and stored.
func (a recordDecisionArgs) normalized() recordDecisionArgs {
	a.Decision, a.Why, a.IfWrong, a.OwnerQuote = oneLine(a.Decision), oneLine(a.Why), oneLine(a.IfWrong), oneLine(a.OwnerQuote)
	return a
}

// validateDecisionArgs checks a's normalized texts against their caps and
// its sources: an over-cap text is refused, never truncated.
func validateDecisionArgs(a recordDecisionArgs) error {
	if err := requireText("decision", a.Decision, maxDecisionRunes); err != nil {
		return err
	}
	for _, f := range []struct{ name, value string }{{"why", a.Why}, {"if_wrong", a.IfWrong}, {"owner_quote", a.OwnerQuote}} {
		if len([]rune(f.value)) > maxDecisionDetailRunes {
			return &ValidationError{Msg: fmt.Sprintf("%s must be at most %d characters", f.name, maxDecisionDetailRunes)}
		}
	}
	switch {
	case a.AskID < 0:
		return &ValidationError{Msg: "ask_id: must be an ask id"}
	case a.TargetID < 0:
		return &ValidationError{Msg: "target_id: must be a target id"}
	case a.AskID != 0 && a.OwnerQuote != "":
		return &ValidationError{Msg: "give ask_id or owner_quote, not both: one source per decision"}
	}
	return nil
}

// NewRecordDecision records a decision of this session in the session
// decisions journal. Who decided is derived (SDEC-01): an answered ask of
// this session → the owner, or Watchman when its twin answered it; an owner
// quote found in the session's transcripts (ownerTurns) → the owner;
// neither → the agent. sessionEnv returns the terminal session env.
func NewRecordDecision(sessionEnv func() string, ownerTurns OwnerTurnsFunc) *Tool {
	return &Tool{
		Name: "record_decision",
		Description: "Record a decision of this session the owner did not spell out — a trade-off, a deferral, a " +
			"scope cut, a default — one line with why and what happens if it is wrong. After an answered ask, " +
			"name it in ask_id; when the owner settled it in the terminal, pass their words as owner_quote. " +
			"Recording the same decision again returns the existing one. Applied immediately.",
		InputSchema: mustSchema[recordDecisionArgs]("record_decision"),
		Access:      AccessWrite,
		Surfaces:    sessionToolSurfaces,
		Validate: func(_ context.Context, _ *db.DB, raw json.RawMessage) error {
			var a recordDecisionArgs
			if err := decodeStrict(raw, &a); err != nil {
				return err
			}
			return validateDecisionArgs(a.normalized())
		},
		Scope: func(ctx context.Context, d *db.DB, raw json.RawMessage, b Binding) error {
			var a recordDecisionArgs
			if err := json.Unmarshal(raw, &a); err != nil {
				return &ValidationError{Msg: "invalid arguments"}
			}
			_, _, err := resolveDecision(ctx, d, b, a.normalized(), sessionEnv, ownerTurns)
			return err
		},
		Execute: func(ctx context.Context, d *db.DB, call Call) (any, error) {
			var a recordDecisionArgs
			if err := json.Unmarshal(call.Args, &a); err != nil {
				return nil, fmt.Errorf("decoding record_decision args: %w", err)
			}
			row, existing, err := resolveDecision(ctx, d, call.Binding, a.normalized(), sessionEnv, ownerTurns)
			if err != nil {
				return nil, err
			}
			if existing != nil {
				return recordDecisionResult{ID: existing.ID, DecidedBy: existing.DecidedBy, Duplicate: true}, nil
			}
			// A first call racing another inserts once; the loser reads the
			// winner's row back.
			id, dup, err := d.InsertSessionDecision(ctx, row)
			if err != nil {
				return nil, err
			}
			if dup {
				// A retry answers the stored row, whatever this call derived.
				stored, err := d.GetSessionDecision(ctx, id)
				if err != nil {
					return nil, err
				}
				if stored == nil {
					return nil, fmt.Errorf("session decision %d vanished after its insert", id)
				}
				row.DecidedBy = stored.DecidedBy
			}
			return recordDecisionResult{ID: id, DecidedBy: row.DecidedBy, Duplicate: dup}, nil
		},
	}
}

type recordDecisionResult struct {
	ID        int64  `json:"id"`
	DecidedBy string `json:"decided_by"`
	Duplicate bool   `json:"duplicate"`
}

// resolveDecision is the row a (normalized) is stored as: the caller's
// session, the target (a's, else the session's) and who decided. When the
// session already recorded this decision, that row comes back as existing
// and nothing is checked again: its evidence was checked at its write (a
// transcript may be gone since). Every refusal is a *ValidationError.
func resolveDecision(ctx context.Context, d *db.DB, b Binding, a recordDecisionArgs, sessionEnv func() string, ownerTurns OwnerTurnsFunc) (db.SessionDecisionInsert, *db.SessionDecision, error) {
	var row db.SessionDecisionInsert
	p, err := workbenchOf(ctx, d, b)
	if err != nil {
		return row, nil, err
	}
	sess, err := terminalSessionRow(d, p.ID, sessionEnv)
	if err != nil {
		return row, nil, err
	}
	if sess == nil {
		return row, nil, &ValidationError{Msg: "record_decision works only inside a workbench session"}
	}
	if err := validateDecisionArgs(a); err != nil {
		return row, nil, err
	}
	existing, err := d.FindSessionDecision(ctx, sess.ID, a.Decision)
	if err != nil || existing != nil {
		return row, existing, err
	}
	row = db.SessionDecisionInsert{WorkbenchID: p.ID, SessionID: sess.ID,
		Decision: a.Decision, Why: a.Why, IfWrong: a.IfWrong, OwnerQuote: a.OwnerQuote}
	switch {
	case a.AskID != 0:
		row.DecidedBy, err = askDecider(ctx, d, p.ID, sess.ID, a.AskID)
		row.AskID = sql.NullInt64{Int64: a.AskID, Valid: true}
	case a.OwnerQuote != "":
		row.DecidedBy, err = quoteDecider(ctx, sess, a.OwnerQuote, ownerTurns)
	default:
		row.DecidedBy = decidedByAgent
	}
	if err != nil {
		return row, nil, err
	}
	if a.TargetID != 0 {
		if _, err := targetInWorkbench(d, p.ID, a.TargetID); err != nil {
			return row, nil, fieldRefusal("target_id", err)
		}
		row.TargetID = sql.NullInt64{Int64: a.TargetID, Valid: true}
	} else {
		ticket, err := d.SessionTicket(sess.ID)
		if err != nil {
			return row, nil, err
		}
		row.TargetID = sql.NullInt64{Int64: ticket, Valid: ticket != 0}
	}
	return row, nil, nil
}

// askDecider is who settled ask askID: it must be an answered, not
// dismissed ask of this workbench (not an automation's) filed by session
// sessionID; an answer the twin wrote is Watchman's, any other the owner's.
func askDecider(ctx context.Context, d *db.DB, workbenchID, sessionID, askID int64) (string, error) {
	ask, err := askInWorkbench(d, workbenchID, askID)
	if err != nil {
		return "", fieldRefusal("ask_id", err)
	}
	if !ask.SessionID.Valid || ask.SessionID.Int64 != sessionID {
		return "", &ValidationError{Msg: fmt.Sprintf("ask_id: ask #%d was not filed by this session", askID)}
	}
	switch ask.Status {
	case "answered", "delivered":
	case "withdrawn":
		return "", &ValidationError{Msg: fmt.Sprintf("ask_id: ask #%d was withdrawn — it settled nothing", askID)}
	default:
		return "", &ValidationError{Msg: fmt.Sprintf("ask #%d is not answered yet — record it after the answer", askID)}
	}
	answer, err := asks.ParseAnswer([]byte(ask.Answer))
	if err != nil {
		return "", &ValidationError{Msg: fmt.Sprintf("ask_id: ask #%d's answer cannot be read", askID), Err: err}
	}
	if answer.Dismissed {
		return "", &ValidationError{Msg: fmt.Sprintf("ask_id: ask #%d was dismissed — it settled nothing", askID)}
	}
	twin, err := d.WatchmanWroteAskAnswer(ctx, askID)
	if err != nil {
		return "", err
	}
	if twin {
		return decidedByWatchman, nil
	}
	return decidedByOwner, nil
}

// quoteDecider is the owner when quote is in their messages of sess. Found
// wins over transcripts that are gone; not found while some are gone names
// them, since the quote may have been in one.
func quoteDecider(ctx context.Context, sess *db.TerminalSession, quote string, ownerTurns OwnerTurnsFunc) (string, error) {
	if ownerTurns == nil {
		return "", &ValidationError{Msg: "owner_quote: this process cannot read the session's transcripts"}
	}
	turns, missing, err := ownerTurns(ctx, sess)
	if err != nil {
		return "", &ValidationError{Msg: "owner_quote: cannot read the session's transcripts: " + err.Error(), Err: err}
	}
	err = sessionfeed.MatchOwnerQuote(quote, turns)
	switch {
	case err == nil:
		return decidedByOwner, nil
	case len(missing) > 0:
		return "", &ValidationError{Msg: fmt.Sprintf("owner_quote not found; transcripts missing for %s (Claude Code may have deleted old transcripts)",
			strings.Join(missing, ", ")), Err: err}
	default: // sessionfeed.ErrQuoteNotFound or ErrQuoteTooShort
		return "", &ValidationError{Msg: err.Error(), Err: err}
	}
}
