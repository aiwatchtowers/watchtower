package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Agent coach storage (00162): proposals to edit the owner's setup, the
// owner-accepted additions to Watchtower prompts, and the first-round counts
// the review_findings metric reads. See
// docs/superpowers/specs/2026-10-26-agent-coach-design.md.

// ErrCoachStateChanged refuses a proposal transition whose current status is
// no longer the one the caller saw.
var ErrCoachStateChanged = errors.New("coach proposal state changed")

// ErrConversationRemoved refuses a chat proposal whose tuning conversation was
// deleted before the proposal was filed.
var ErrConversationRemoved = errors.New("conversation removed")

// ErrCoachTextBusy refuses a chat proposal while another proposal is open for
// the same destination text; wrapped as "<err>: #<open id>".
var ErrCoachTextBusy = errors.New("another proposal is open for this text")

// CoachEvidence is one source a proposal rests on. Kind is
// ask|session|chat|review_round|hint|suggestion (a folded instruction
// suggestion, ref sg:<id>).
type CoachEvidence struct {
	Kind string `json:"kind"`
	Ref  string `json:"ref"`
}

// CoachProposal is one coach_proposals row. WorkbenchID 0 = global; zero
// times mean "not yet"; Baseline and VerdictValue are nil until measured.
// Origin is weekly|chat ("" is written as weekly); Skill names the skill a
// skill or overlay destination edits; ConversationID is the tuning
// conversation that filed a chat proposal (nil for weekly ones and after the
// conversation is deleted).
type CoachProposal struct {
	ID                                                  int64
	Fingerprint, Kind, Destination                      string
	WorkbenchID                                         int64
	PromptID, Title, Why, Metric, BeforeText, AfterText string
	Evidence                                            []CoachEvidence
	Sources                                             int
	Status                                              string
	RevertsID                                           int64
	CreatedAt, DecidedAt                                time.Time
	Baseline                                            *float64
	BaselineN                                           int
	Verdict                                             string
	VerdictValue                                        *float64
	VerdictAt                                           time.Time
	Origin, Skill                                       string
	ConversationID                                      *int64
	// WrittenBranch is the branch a repo_* Accept wrote on ("" otherwise, or
	// when the branch could not be read); MeasureFrom is when the daemon first
	// saw a repo_* edit at the folder's HEAD (zero = not yet, or not repo_*).
	WrittenBranch string
	MeasureFrom   time.Time
	// PRURL is the pull request a repo_* Accept opened ("" = not a PR row);
	// RevertPRURL the one a Rollback opened to undo it.
	PRURL, RevertPRURL string
	// Signal is the per-session signal the edit targets ("" = a row filed
	// before coach v2) and SignalArg its argument (denied: a shell verb or tool name).
	// ContextBaseline and ContextValue are the workbench-wide metric at
	// Accept and at the verdict, kept beside the signal (nil before v2).
	Signal, SignalArg             string
	ContextBaseline, ContextValue *float64
}

// CoachBaseline is what Accept measures: the signal (or, before v2, the
// metric) baseline with the number of observations behind it, and the
// workbench-wide metric beside it. A nil value is stored as NULL.
type CoachBaseline struct {
	Value   *float64
	N       int
	Context *float64
}

// nullableFloat is v as a SQL argument: NULL when nil.
func nullableFloat(v *float64) any {
	if v == nil {
		return nil
	}
	return *v
}

// floatPtr is a scanned nullable REAL as a pointer: nil when NULL.
func floatPtr(v sql.NullFloat64) *float64 {
	if !v.Valid {
		return nil
	}
	f := v.Float64
	return &f
}

// PromptAddition is an owner-accepted addition to a Watchtower prompt.
type PromptAddition struct {
	ID         int64
	PromptID   string
	Text       string
	ProposalID int64
	CreatedAt  time.Time
}

func coachStamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func parseCoachStamp(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	return time.Parse(time.RFC3339, s)
}

const coachCols = `id, fingerprint, kind, destination, COALESCE(workbench_id, 0), prompt_id, title, why, metric,
	before_text, after_text, evidence, sources, status, COALESCE(reverts_id, 0), created_at, decided_at,
	baseline, baseline_n, verdict, verdict_value, verdict_at, origin, skill, conversation_id,
	written_branch, COALESCE(measure_from, ''), pr_url, revert_pr_url,
	signal, signal_arg, context_baseline, context_value, harness`

func scanCoachProposal(row interface{ Scan(...any) error }) (CoachProposal, error) {
	var p CoachProposal
	var evidence, created, decided, verdictAt, measureFrom string
	var baseline, verdictValue, contextBaseline, contextValue sql.NullFloat64
	var conv sql.NullInt64
	var harness sql.NullString
	if err := row.Scan(&p.ID, &p.Fingerprint, &p.Kind, &p.Destination, &p.WorkbenchID, &p.PromptID, &p.Title,
		&p.Why, &p.Metric, &p.BeforeText, &p.AfterText, &evidence, &p.Sources, &p.Status, &p.RevertsID,
		&created, &decided, &baseline, &p.BaselineN, &p.Verdict, &verdictValue, &verdictAt,
		&p.Origin, &p.Skill, &conv, &p.WrittenBranch, &measureFrom, &p.PRURL, &p.RevertPRURL,
		&p.Signal, &p.SignalArg, &contextBaseline, &contextValue, &harness); err != nil {
		return CoachProposal{}, fmt.Errorf("scanning coach proposal: %w", err)
	}
	p.Destination = CoachDestinationName(p.Destination, harness)
	if err := json.Unmarshal([]byte(evidence), &p.Evidence); err != nil {
		return CoachProposal{}, fmt.Errorf("decoding coach proposal evidence: %w", err)
	}
	var err error
	if p.CreatedAt, err = parseCoachStamp(created); err != nil {
		return CoachProposal{}, fmt.Errorf("parsing coach proposal created_at: %w", err)
	}
	if p.DecidedAt, err = parseCoachStamp(decided); err != nil {
		return CoachProposal{}, fmt.Errorf("parsing coach proposal decided_at: %w", err)
	}
	if p.VerdictAt, err = parseCoachStamp(verdictAt); err != nil {
		return CoachProposal{}, fmt.Errorf("parsing coach proposal verdict_at: %w", err)
	}
	if p.MeasureFrom, err = parseCoachStamp(measureFrom); err != nil {
		return CoachProposal{}, fmt.Errorf("parsing coach proposal measure_from: %w", err)
	}
	p.Baseline = floatPtr(baseline)
	p.VerdictValue = floatPtr(verdictValue)
	p.ContextBaseline = floatPtr(contextBaseline)
	p.ContextValue = floatPtr(contextValue)
	if conv.Valid {
		v := conv.Int64
		p.ConversationID = &v
	}
	return p, nil
}

// InsertCoachProposal stores p as open and returns its id; 0 when a proposal
// with the same fingerprint already exists (the existing row is untouched).
func (db *DB) InsertCoachProposal(p CoachProposal, now time.Time) (int64, error) {
	return insertCoachProposal(db, p, now)
}

func insertCoachProposal(x interface {
	Exec(string, ...any) (sql.Result, error)
}, p CoachProposal, now time.Time) (int64, error) {
	evidence, err := json.Marshal(append([]CoachEvidence{}, p.Evidence...))
	if err != nil {
		return 0, fmt.Errorf("encoding coach evidence: %w", err)
	}
	var workbench, reverts, conv any
	if p.WorkbenchID != 0 {
		workbench = p.WorkbenchID
	}
	if p.RevertsID != 0 {
		reverts = p.RevertsID
	}
	if p.ConversationID != nil {
		conv = *p.ConversationID
	}
	origin := p.Origin
	if origin == "" {
		origin = "weekly"
	}
	dest, harness, err := encodeCoachDestination(p.Destination)
	if err != nil {
		return 0, fmt.Errorf("inserting coach proposal: %w", err)
	}
	res, err := x.Exec(`INSERT INTO coach_proposals (fingerprint, kind, destination, harness, workbench_id, prompt_id,
		title, why, metric, before_text, after_text, evidence, sources, reverts_id, created_at,
		origin, skill, conversation_id, signal, signal_arg)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(fingerprint) DO NOTHING`,
		p.Fingerprint, p.Kind, dest, harness, workbench, p.PromptID, p.Title, p.Why, p.Metric,
		p.BeforeText, p.AfterText, string(evidence), p.Sources, reverts, coachStamp(now),
		origin, p.Skill, conv, p.Signal, p.SignalArg)
	if err != nil {
		return 0, fmt.Errorf("inserting coach proposal: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("inserting coach proposal: %w", err)
	}
	if n == 0 {
		return 0, nil
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("inserting coach proposal: %w", err)
	}
	return id, nil
}

// InsertChatCoachProposal files p as an open chat proposal of conversation
// convID (nil = none) in one short write transaction. It refuses with
// ErrCoachTextBusy while another proposal is open for the same destination
// text (destination, workbench, prompt, skill), and with
// ErrConversationRemoved when convID names a deleted conversation. A
// fingerprint that already exists returns 0, nil like InsertCoachProposal,
// before the busy check, so a retry of the open proposal itself is not busy.
// The busy check compares p's fields as given: callers pass them normalised
// to the destination's key (coach keyOf), e.g. Skill only for a skill
// destination. sameText are the other destination names of p's text (coach
// SameText): a proposal open under one of them holds the text too.
func (db *DB) InsertChatCoachProposal(p CoachProposal, convID *int64, now time.Time, sameText ...string) (int64, error) {
	p.Origin = "chat"
	p.ConversationID = convID
	tx, err := db.Begin()
	if err != nil {
		return 0, fmt.Errorf("inserting chat coach proposal: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	// A retry of an existing proposal is a fingerprint conflict (0, nil),
	// even while that proposal is still the open one for its text.
	var exists int
	err = tx.QueryRow(`SELECT 1 FROM coach_proposals WHERE fingerprint = ?`, p.Fingerprint).Scan(&exists)
	switch {
	case err == nil:
		return 0, nil
	case !errors.Is(err, sql.ErrNoRows):
		return 0, fmt.Errorf("checking coach fingerprint: %w", err)
	}
	for _, name := range append([]string{p.Destination}, sameText...) {
		dest, harness, err := encodeCoachDestination(name)
		if err != nil {
			return 0, fmt.Errorf("inserting chat coach proposal: %w", err)
		}
		var open int64
		err = tx.QueryRow(`SELECT id FROM coach_proposals WHERE status = 'open' AND destination = ? AND harness IS ?
			AND COALESCE(workbench_id, 0) = ? AND prompt_id = ? AND skill = ? LIMIT 1`,
			dest, harness, p.WorkbenchID, p.PromptID, p.Skill).Scan(&open)
		switch {
		case err == nil:
			return 0, fmt.Errorf("%w: #%d", ErrCoachTextBusy, open)
		case !errors.Is(err, sql.ErrNoRows):
			return 0, fmt.Errorf("checking open coach proposals: %w", err)
		}
	}
	if convID != nil {
		// Checked under the write lock rather than read off a foreign-key
		// failure: the row has other parents (workbench, reverts_id).
		err = tx.QueryRow(`SELECT 1 FROM chat_conversations WHERE id = ?`, *convID).Scan(&exists)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return 0, ErrConversationRemoved
		case err != nil:
			return 0, fmt.Errorf("checking chat conversation: %w", err)
		}
	}
	id, err := insertCoachProposal(tx, p, now)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("inserting chat coach proposal: %w", err)
	}
	return id, nil
}

// CoachProposalByFingerprint returns the proposal with fingerprint fp; a
// missing one wraps sql.ErrNoRows.
func (db *DB) CoachProposalByFingerprint(fp string) (CoachProposal, error) {
	p, err := scanCoachProposal(db.QueryRow(`SELECT `+coachCols+` FROM coach_proposals WHERE fingerprint = ?`, fp))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return CoachProposal{}, fmt.Errorf("coach proposal by fingerprint: %w", sql.ErrNoRows)
		}
		return CoachProposal{}, err
	}
	return p, nil
}

// ListCoachProposals returns the proposals in the given statuses (all when
// none is given), newest first.
func (db *DB) ListCoachProposals(statuses ...string) ([]CoachProposal, error) {
	q := `SELECT ` + coachCols + ` FROM coach_proposals`
	var args []any
	if len(statuses) > 0 {
		q += ` WHERE status IN (?` + strings.Repeat(`,?`, len(statuses)-1) + `)`
		for _, s := range statuses {
			args = append(args, s)
		}
	}
	return queryCoachProposals(db, q+` ORDER BY id DESC`, args...)
}

func queryCoachProposals(x interface {
	Query(string, ...any) (*sql.Rows, error)
}, q string, args ...any) ([]CoachProposal, error) {
	rows, err := x.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("listing coach proposals: %w", err)
	}
	defer rows.Close()
	var out []CoachProposal
	for rows.Next() {
		p, err := scanCoachProposal(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing coach proposals: %w", err)
	}
	return out, nil
}

// GetCoachProposal returns one proposal; a missing id wraps sql.ErrNoRows.
func (db *DB) GetCoachProposal(id int64) (CoachProposal, error) {
	p, err := scanCoachProposal(db.QueryRow(`SELECT `+coachCols+` FROM coach_proposals WHERE id = ?`, id))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return CoachProposal{}, fmt.Errorf("coach proposal %d: %w", id, sql.ErrNoRows)
		}
		return CoachProposal{}, err
	}
	return p, nil
}

// CountOpenCoachProposals counts the proposals still waiting for the owner.
func (db *DB) CountOpenCoachProposals() (int, error) {
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM coach_proposals WHERE status = 'open'`).Scan(&n); err != nil {
		return 0, fmt.Errorf("counting open coach proposals: %w", err)
	}
	return n, nil
}

// CoachFingerprints maps every proposal's fingerprint to its status.
func (db *DB) CoachFingerprints() (map[string]string, error) {
	rows, err := db.Query(`SELECT fingerprint, status FROM coach_proposals`)
	if err != nil {
		return nil, fmt.Errorf("listing coach fingerprints: %w", err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var fp, st string
		if err := rows.Scan(&fp, &st); err != nil {
			return nil, fmt.Errorf("scanning coach fingerprint: %w", err)
		}
		out[fp] = st
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing coach fingerprints: %w", err)
	}
	return out, nil
}

func coachCAS(res sql.Result, err error, what string) error {
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	if n == 0 {
		return ErrCoachStateChanged
	}
	return nil
}

// DecideCoachProposal moves a proposal from one status to another, only while
// it is still in from; otherwise ErrCoachStateChanged.
func (db *DB) DecideCoachProposal(id int64, from, to string, now time.Time) error {
	res, err := db.Exec(`UPDATE coach_proposals SET status = ?, decided_at = ? WHERE id = ? AND status = ?`,
		to, coachStamp(now), id, from)
	return coachCAS(res, err, "deciding coach proposal")
}

// MarkCoachAccepted accepts an open proposal: it stores the destination text
// as written (after, which may be the owner's edit of the proposed text), the
// branch a workbench repository file was written on ("" for every other
// destination) and the baseline measured at that moment (b: the value with the
// number of observations behind it, and the workbench-wide context metric).
// A nil value (nothing measurable) is stored as NULL. prURL is the pull
// request a repo_* Accept opened ("" otherwise).
func (db *DB) MarkCoachAccepted(id int64, after, branch, prURL string, b CoachBaseline, now time.Time) error {
	res, err := db.Exec(`UPDATE coach_proposals SET status = 'accepted', decided_at = ?, after_text = ?,
		written_branch = ?, pr_url = ?, baseline = ?, baseline_n = ?, context_baseline = ?
		WHERE id = ? AND status = 'open'`,
		coachStamp(now), after, branch, prURL, nullableFloat(b.Value), b.N, nullableFloat(b.Context), id)
	return coachCAS(res, err, "accepting coach proposal")
}

// MarkCoachRolledBack moves an accepted proposal to rolled_back and stores the
// pull request the rollback opened ("" for a row without one); otherwise
// ErrCoachStateChanged.
func (db *DB) MarkCoachRolledBack(id int64, revertPRURL string, now time.Time) error {
	res, err := db.Exec(`UPDATE coach_proposals SET status = 'rolled_back', decided_at = ?, revert_pr_url = ?
		WHERE id = ? AND status = 'accepted'`, coachStamp(now), revertPRURL, id)
	return coachCAS(res, err, "rolling back coach proposal")
}

// SetCoachMeasureFrom starts the verdict window of an accepted repo_* edit:
// the first time the daemon sees it at the folder's HEAD. A compare-and-set on
// measure_from IS NULL and status accepted: false (no error) when it was
// already set, the proposal left accepted or was judged meanwhile (the
// 30-day too_little_data is final), so a second pass is a no-op.
func (db *DB) SetCoachMeasureFrom(id int64, at time.Time) (bool, error) {
	res, err := db.Exec(`UPDATE coach_proposals SET measure_from = ?
		WHERE id = ? AND status = 'accepted' AND measure_from IS NULL AND verdict = ''`, coachStamp(at), id)
	if err != nil {
		return false, fmt.Errorf("setting coach measure_from: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("setting coach measure_from: %w", err)
	}
	return n > 0, nil
}

// ListRepoProposalsAwaitingCommit returns the accepted workbench repository
// edits whose commit has not been seen yet (measure_from NULL) and that have
// no verdict (30 days without the commit is a final too_little_data), oldest
// first. A pull-request row (pr_url set) is not listed: the daemon never
// writes its measure_from.
func (db *DB) ListRepoProposalsAwaitingCommit() ([]CoachProposal, error) {
	return queryCoachProposals(db, `SELECT `+coachCols+` FROM coach_proposals
		WHERE status = 'accepted' AND destination IN ('instructions_repo', 'skill_repo', 'repo_workflow')
		AND pr_url = '' AND measure_from IS NULL AND verdict = '' ORDER BY id`)
}

// ListPRProposalsAwaitingMerge returns the accepted proposals that opened a
// pull request, not yet measured (measure_from NULL) and without a verdict,
// oldest first.
func (db *DB) ListPRProposalsAwaitingMerge() ([]CoachProposal, error) {
	return queryCoachProposals(db, `SELECT `+coachCols+` FROM coach_proposals
		WHERE status = 'accepted' AND pr_url <> '' AND measure_from IS NULL AND verdict = '' ORDER BY id`)
}

// SetCoachVerdict stores the outcome verdict of an accepted proposal with the
// measured value and the workbench-wide context metric beside it (nil =
// NULL). A compare-and-set: only while the proposal is still accepted (a
// rolled-back one keeps no verdict) and not yet decided (no verdict, or a
// retryable too_little_data); otherwise ErrCoachStateChanged.
func (db *DB) SetCoachVerdict(id int64, verdict string, value, context *float64, now time.Time) error {
	res, err := db.Exec(`UPDATE coach_proposals SET verdict = ?, verdict_value = ?, context_value = ?, verdict_at = ?
		WHERE id = ? AND status = 'accepted' AND verdict IN ('', 'too_little_data')`,
		verdict, nullableFloat(value), nullableFloat(context), coachStamp(now), id)
	return coachCAS(res, err, "setting coach verdict")
}

// ListPromptAdditions returns the additions to one prompt, oldest first.
func (db *DB) ListPromptAdditions(promptID string) ([]PromptAddition, error) {
	rows, err := db.Query(`SELECT id, prompt_id, text, COALESCE(proposal_id, 0), created_at
		FROM prompt_additions WHERE prompt_id = ? ORDER BY id`, promptID)
	if err != nil {
		return nil, fmt.Errorf("listing prompt additions: %w", err)
	}
	defer rows.Close()
	var out []PromptAddition
	for rows.Next() {
		var a PromptAddition
		var created string
		if err := rows.Scan(&a.ID, &a.PromptID, &a.Text, &a.ProposalID, &created); err != nil {
			return nil, fmt.Errorf("scanning prompt addition: %w", err)
		}
		if a.CreatedAt, err = parseCoachStamp(created); err != nil {
			return nil, fmt.Errorf("parsing prompt addition created_at: %w", err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing prompt additions: %w", err)
	}
	return out, nil
}

// AddPromptAddition stores an addition to a prompt; proposalID 0 = none.
func (db *DB) AddPromptAddition(promptID, text string, proposalID int64, now time.Time) (int64, error) {
	var pid any
	if proposalID != 0 {
		pid = proposalID
	}
	res, err := db.Exec(`INSERT INTO prompt_additions (prompt_id, text, proposal_id, created_at) VALUES (?, ?, ?, ?)`,
		promptID, text, pid, coachStamp(now))
	if err != nil {
		return 0, fmt.Errorf("adding prompt addition: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("adding prompt addition: %w", err)
	}
	return id, nil
}

// DeletePromptAdditionsOf removes the additions a proposal made (its undo).
func (db *DB) DeletePromptAdditionsOf(proposalID int64) error {
	if _, err := db.Exec(`DELETE FROM prompt_additions WHERE proposal_id = ?`, proposalID); err != nil {
		return fmt.Errorf("deleting prompt additions: %w", err)
	}
	return nil
}

// EditPromptAdditions removes the given rows of one prompt and adds rows, in
// one transaction; each added row keeps its own ProposalID (0 = none). It
// returns the ids of the added rows. A remove id that is not a row of
// promptID refuses the whole edit.
func (db *DB) EditPromptAdditions(promptID string, removeIDs []int64, add []PromptAddition, now time.Time) ([]int64, error) {
	var added []int64
	err := db.WithTx(func(tx *sql.Tx) error {
		for _, id := range removeIDs {
			res, err := tx.Exec(`DELETE FROM prompt_additions WHERE id = ? AND prompt_id = ?`, id, promptID)
			if err != nil {
				return fmt.Errorf("removing prompt addition %d: %w", id, err)
			}
			if err := requireAffected(res, fmt.Errorf("prompt addition %d: %w", id, ErrCoachStateChanged)); err != nil {
				return err
			}
		}
		for _, a := range add {
			var pid any
			if a.ProposalID != 0 {
				pid = a.ProposalID
			}
			res, err := tx.Exec(`INSERT INTO prompt_additions (prompt_id, text, proposal_id, created_at) VALUES (?, ?, ?, ?)`,
				promptID, a.Text, pid, coachStamp(now))
			if err != nil {
				return fmt.Errorf("adding prompt addition: %w", err)
			}
			id, err := res.LastInsertId()
			if err != nil {
				return fmt.Errorf("adding prompt addition: %w", err)
			}
			added = append(added, id)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return added, nil
}

// FirstRoundSpecFindings sums the counted findings (spec_reviews.findings >= 0)
// of first-round review asks (no previous ask) finished in [since, until);
// n is how many reviews were counted. workbenchID 0 = every workbench.
func (db *DB) FirstRoundSpecFindings(workbenchID int64, since, until time.Time) (sum, n int, err error) {
	err = db.QueryRow(`SELECT COALESCE(SUM(r.findings), 0), COUNT(*)
		FROM spec_reviews r JOIN owner_asks a ON a.id = r.ask_id
		WHERE r.findings >= 0 AND r.status = 'done' AND a.previous_ask_id IS NULL
		  AND r.finished_at >= ? AND r.finished_at < ? AND (? = 0 OR a.project_id = ?)`,
		specReviewTime(since), specReviewTime(until), workbenchID, workbenchID).Scan(&sum, &n)
	if err != nil {
		return 0, 0, fmt.Errorf("summing first-round spec findings: %w", err)
	}
	return sum, n, nil
}

// FirstRoundReviewComments counts the comments of first-round diff reviews
// (no previous round) created in [since, until), and those rounds. The comment
// table records no author — every comment is the owner's (the agent answers in
// agent_reply) — so every sent or resolved comment not carried from an earlier
// round counts (drafts and outdated ones do not, as in the coach's signals).
// workbenchID 0 = every workbench.
func (db *DB) FirstRoundReviewComments(workbenchID int64, since, until time.Time) (sum, rounds int, err error) {
	err = db.QueryRow(`SELECT
		(SELECT COUNT(*) FROM review_comments c JOIN review_rounds r ON r.id = c.round_id
		  WHERE c.carried_from IS NULL AND r.prev_round_id IS NULL AND c.status IN ('sent','resolved')
		    AND r.created_at >= ?1 AND r.created_at < ?2 AND (?3 = 0 OR r.project_id = ?3)),
		(SELECT COUNT(*) FROM review_rounds r
		  WHERE r.prev_round_id IS NULL
		    AND r.created_at >= ?1 AND r.created_at < ?2 AND (?3 = 0 OR r.project_id = ?3))`,
		coachStamp(since), coachStamp(until), workbenchID).Scan(&sum, &rounds)
	if err != nil {
		return 0, 0, fmt.Errorf("counting first-round review comments: %w", err)
	}
	return sum, rounds, nil
}

// CoachDecision is one decided coach proposal, as agents history marks it
// (spec §5): WorkbenchID 0 = global.
type CoachDecision struct {
	ID, WorkbenchID int64
	Title, Status   string
	DecidedAt       time.Time
}

// CoachDecisions returns the accepted and rolled-back proposals of the
// workbench and the global ones (workbench_id NULL; workbenchID 0 = the
// global ones only), oldest decided_at first. A row without decided_at is
// left out.
func (db *DB) CoachDecisions(workbenchID int64) ([]CoachDecision, error) {
	rows, err := db.Query(`SELECT id, COALESCE(workbench_id, 0), title, status, decided_at FROM coach_proposals
		WHERE status IN ('accepted', 'rolled_back') AND (workbench_id = ? OR workbench_id IS NULL)`, workbenchID)
	if err != nil {
		return nil, fmt.Errorf("listing coach decisions: %w", err)
	}
	defer rows.Close()
	var out []CoachDecision
	for rows.Next() {
		var c CoachDecision
		var decided string
		if err := rows.Scan(&c.ID, &c.WorkbenchID, &c.Title, &c.Status, &decided); err != nil {
			return nil, fmt.Errorf("listing coach decisions: %w", err)
		}
		if c.DecidedAt, err = parseCoachStamp(decided); err != nil {
			return nil, fmt.Errorf("parsing coach decision %d decided_at: %w", c.ID, err)
		}
		if !c.DecidedAt.IsZero() {
			out = append(out, c)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing coach decisions: %w", err)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].DecidedAt.Equal(out[j].DecidedAt) {
			return out[i].DecidedAt.Before(out[j].DecidedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}
