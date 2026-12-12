package tools

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/askanswer"
	"watchtower/internal/asks"
	"watchtower/internal/db"
	"watchtower/internal/specreview"
)

const (
	orderDesign = "docs/design/mockup.md"
	orderSpec   = "docs/superpowers/specs/a-design.md"
	orderPlan   = "docs/superpowers/plans/a.md"

	approvedAnswer  = `{"verdict":"approved"}`
	changesAnswer   = `{"verdict":"changes","comments":[{"body":"Redo it"}]}`
	dismissedAnswer = `{"dismissed":true}`
)

// docRow is a review ask already on the board: state is open, withdrawn or
// the answer's JSON; prev is the 1-based number of an earlier row.
type docRow struct {
	docType, path string
	prev          int
	state         string
}

// seedDocRow stores r as an ask of session (0 = none).
func seedDocRow(t *testing.T, d *db.DB, workbenchID, session int64, r docRow, prev int64) int64 {
	t.Helper()
	var id int64
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		var err error
		id, _, err = d.InsertOwnerAsk(tx, db.OwnerAsk{WorkbenchID: workbenchID, SessionID: nullID(session), Kind: asks.KindReview,
			Title: "Seeded", DocPath: r.path, DocSnapshot: "# Doc\n", DocType: r.docType, PreviousAskID: nullID(prev)})
		return err
	}))
	switch r.state {
	case "open":
	case "withdrawn":
		_, err := d.Exec(`UPDATE owner_asks SET status = 'withdrawn', withdrawn_reason = 'agent' WHERE id = ?`, id)
		require.NoError(t, err)
	default:
		answerAsk(t, d, id, r.state)
	}
	return id
}

// orderFixture is a workbench with a session and the three documents.
func orderFixture(t *testing.T) (fx loopFixture, session int64) {
	t.Helper()
	fx = newLoopFixture(t, okLauncher)
	require.NoError(t, fx.d.QueryRow(`SELECT id FROM terminal_sessions`).Scan(&session))
	for _, path := range []string{orderDesign, orderSpec, orderPlan} {
		writeWorkbenchFile(t, fx.d, fx.a, path, "# Doc\n")
	}
	return fx, session
}

func countAsks(t *testing.T, d *db.DB) (n int) {
	t.Helper()
	require.NoError(t, d.QueryRow(`SELECT count(*) FROM owner_asks`).Scan(&n))
	return n
}

// typedReview files the document at path as docType.
func typedReview(path, docType string) string {
	return fmt.Sprintf(`{"kind":"review","title":"Review","doc_path":%q,"doc_type":%q,"reason":"r"}`, path, docType)
}

// typedRound is typedReview as the next round of ask prev.
func typedRound(path, docType string, prev int64) string {
	return fmt.Sprintf(`{"kind":"review","title":"Review","doc_path":%q,"doc_type":%q,"previous_ask_id":%d,"changes":"next","reason":"r"}`,
		path, docType, prev)
}

// A design goes straight to the owner (or Watchman): no independent reviewer
// and no author loop, also in a session on a surface that has a reviewer.
func TestAskOwner_DesignHasNoReviewer(t *testing.T) {
	launched := 0
	fx := newLoopFixture(t, func(int64) error { launched++; return nil })
	writeWorkbenchFile(t, fx.d, fx.a, "docs/x-design.md", "# Mockup\n")

	// The same path without a type is a spec, as before.
	out := mustApply(t, fx.reg, fx.a, "ask_owner", fmt.Sprintf(specReviewAsk, "docs/x-design.md"))
	spec := askID(t, out)
	assert.Equal(t, "author_loop", out["spec_review"])
	assert.Equal(t, "spec", storedAsk(t, fx.d, fx.a, spec).DocType)
	assert.Equal(t, 1, launched)
	finishRound(t, fx.d, spec)

	// As a design it takes no review_replies, not even to an open loop.
	rc, err := proposeIn(t, fx.reg, fx.a, "ask_owner", fmt.Sprintf(`{"kind":"review","title":"Review","doc_path":"docs/x-design.md",`+
		`"doc_type":"design","previous_ask_id":%d,"changes":"v2","review_replies":[{"key":"ag:1","reply":"fixed"}],"reason":"r"}`, spec))
	require.NoError(t, err)
	assert.Equal(t, "failed", rc.Status)
	assert.Equal(t, errRepliesNoLoop, rc.Error)
	assert.Equal(t, "open", storedAsk(t, fx.d, fx.a, spec).Status)

	out = mustApply(t, fx.reg, fx.a, "ask_owner", typedRound("docs/x-design.md", "design", spec))
	design := askID(t, out)
	assert.NotContains(t, out, "spec_review")
	assert.Equal(t, "design", storedAsk(t, fx.d, fx.a, design).DocType)
	var rows int
	require.NoError(t, fx.d.QueryRow(`SELECT count(*) FROM spec_reviews WHERE ask_id = ?`, design).Scan(&rows))
	assert.Zero(t, rows)
	assert.Equal(t, 1, launched)
}

// Spec 2026-12-10-watchman-checkpoints §4: design, spec, plan; the next one
// only after an approval. The fixture's session was never handed to Watchman:
// the order is every session's.
func TestAskOwner_DocAfterEarlier(t *testing.T) {
	design := func(state string) docRow { return docRow{docType: "design", path: orderDesign, state: state} }
	spec := func(state string) docRow { return docRow{docType: "spec", path: orderSpec, state: state} }
	round := func(r docRow, prev int) docRow { r.prev = prev; return r }
	at := func(r docRow, path string) docRow { r.path = path; return r }
	toSpec, toPlan, toOther := typedReview(orderSpec, "spec"), typedReview(orderPlan, "plan"), typedReview(orderPlan, "other")

	const (
		designOpenSpec = "doc_type: the design in ask #%d is not answered yet — file the spec for review after it is approved"
		designOpenPlan = "doc_type: the design in ask #%d is not answered yet — file the plan for review after it is approved"
		specOpenPlan   = "doc_type: the spec in ask #%d is not answered yet — file the plan for review after the owner approves the spec"
		designBackSpec = "doc_type: the design in ask #%d was sent back — file its next round, and the spec after that is approved"
		designBackPlan = "doc_type: the design in ask #%d was sent back — file its next round, and the plan after that is approved"
		specBackPlan   = "doc_type: the spec in ask #%d was sent back — file its next round, and the plan after that is approved"
	)
	for _, c := range []struct {
		name string
		rows []docRow
		file string
		want string // the refusal; "" = filed
		by   int    // the 1-based row the refusal names
	}{
		{"spec after an open design", []docRow{design("open")}, toSpec, designOpenSpec, 1},
		{"plan after an open design", []docRow{design("open")}, toPlan, designOpenPlan, 1},
		{"plan after an open spec", []docRow{spec("open")}, toPlan, specOpenPlan, 1},
		{"spec after a design sent back", []docRow{design(changesAnswer)}, toSpec, designBackSpec, 1},
		{"plan after a design sent back", []docRow{design(changesAnswer)}, toPlan, designBackPlan, 1},
		{"plan after a spec sent back", []docRow{spec(changesAnswer)}, toPlan, specBackPlan, 1},
		{"the design is named before the spec", []docRow{spec("open"), design("open")}, toPlan, designOpenPlan, 2},

		{"approved", []docRow{design(approvedAnswer)}, toSpec, "", 0},
		{"approved with comments", []docRow{design(`{"verdict":"approved","comments":[{"body":"Nit"}]}`)}, toSpec, "", 0},
		{"approved after a sent-back round", []docRow{design(changesAnswer), round(design(approvedAnswer), 1)}, toSpec, "", 0},
		{"both earlier ones approved", []docRow{design(approvedAnswer), spec(approvedAnswer)}, toPlan, "", 0},
		{"dismissed", []docRow{design(dismissedAnswer)}, toSpec, "", 0},
		{"dismissed after a sent-back round", []docRow{design(changesAnswer), round(design(dismissedAnswer), 1)}, toSpec, "", 0},
		{"withdrawn", []docRow{design("withdrawn")}, toSpec, "", 0},
		{"the earlier one filed as other", []docRow{{docType: "other", path: orderDesign, state: "open"}}, toSpec, "", 0},
		{"a later one is no earlier one", []docRow{spec(changesAnswer)}, typedReview(orderDesign, "design"), "", 0},
		{"other passes the gate", []docRow{design("open"), spec(changesAnswer)}, toOther, "", 0},

		{"a withdrawn round after a sent-back one", []docRow{design(changesAnswer), round(design("withdrawn"), 1)}, toSpec, designBackSpec, 1},
		{"the same path again without previous_ask_id, sent back", []docRow{design(approvedAnswer), design(changesAnswer)}, toSpec, designBackSpec, 2},
		{"the next round under another path, open", []docRow{design(approvedAnswer), round(at(design("open"), "docs/design/b.md"), 1)}, toSpec, designOpenSpec, 2},
		{"one design approved, a second file open", []docRow{at(design("open"), "docs/design/b.md"), design(approvedAnswer)}, toSpec, designOpenSpec, 1},
		{"linked through a withdrawn round and a path",
			[]docRow{design(changesAnswer), round(at(design("withdrawn"), "docs/design/b.md"), 1), at(design(approvedAnswer), "docs/design/b.md")}, toSpec, "", 0},
		{"a legacy row is typed by its path", []docRow{{path: orderSpec, state: changesAnswer}}, toPlan, specBackPlan, 1},
		{"the new one typed by its path", []docRow{spec("open")}, fmt.Sprintf(specReviewAsk, orderPlan), specOpenPlan, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			fx, session := orderFixture(t)
			ids := []int64{0}
			for _, r := range c.rows {
				ids = append(ids, seedDocRow(t, fx.d, fx.a, session, r, ids[r.prev]))
			}
			if c.want == "" {
				mustApply(t, fx.reg, fx.a, "ask_owner", c.file)
				return
			}
			before := countAsks(t, fx.d)
			_, err := proposeIn(t, fx.reg, fx.a, "ask_owner", c.file)
			assert.Equal(t, fmt.Sprintf(c.want, ids[c.by]), refusal(t, err))
			assert.Equal(t, before, countAsks(t, fx.d))
		})
	}

	t.Run("another session's", func(t *testing.T) {
		fx, _ := orderFixture(t)
		seedDocRow(t, fx.d, fx.a, seedTerminalSession(t, fx.d, fx.a), design("open"), 0)
		mustApply(t, fx.reg, fx.a, "ask_owner", toSpec)
	})
	t.Run("a caller without a session", func(t *testing.T) {
		fx, session := orderFixture(t)
		seedDocRow(t, fx.d, fx.a, session, design("open"), 0)
		seedDocRow(t, fx.d, fx.a, 0, design("open"), 0)
		mustApply(t, askRegistryWith(t, fx.d, "", okLauncher), fx.a, "ask_owner", toSpec)
	})
	t.Run("an answer that does not decode is an error", func(t *testing.T) {
		fx, session := orderFixture(t)
		id := seedDocRow(t, fx.d, fx.a, session, design(`{"verdict":SECRET`), 0)
		_, err := proposeIn(t, fx.reg, fx.a, "ask_owner", toSpec)
		require.ErrorContains(t, err, fmt.Sprintf("ask #%d", id))
		assert.NotContains(t, err.Error(), "SECRET")
		assert.Equal(t, 1, countAsks(t, fx.d))
	})
}

// noLiveSessions is a session host that runs nothing.
type noLiveSessions struct{}

func (noLiveSessions) Live(context.Context, int64) (askanswer.LiveRun, bool, error) {
	return askanswer.LiveRun{}, false, nil
}

func (noLiveSessions) Deliver(context.Context, askanswer.DeliverRequest) (askanswer.DeliverResult, error) {
	return askanswer.DeliverResult{Outcome: askanswer.DeliverNoSession}, nil
}

// Watchman answers through askanswer, as the owner's phone does: its verdicts
// hold and let through like the owner's.
func TestAskOwner_DocAfterEarlierCountsWatchmansAnswer(t *testing.T) {
	for verdict, want := range map[string]string{
		asks.VerdictApproved: "",
		asks.VerdictChanges:  "doc_type: the design in ask #%d was sent back — file its next round, and the spec after that is approved",
	} {
		t.Run(verdict, func(t *testing.T) {
			fx, session := orderFixture(t)
			armSession(t, fx.d, session)
			id := askID(t, mustApply(t, fx.reg, fx.a, "ask_owner", typedReview(orderDesign, "design")))
			_, err := askanswer.New(askanswer.Deps{DB: fx.d, Sessions: noLiveSessions{}}).Answer(context.Background(), askanswer.AnswerRequest{Ask: storedAsk(t, fx.d, fx.a, id),
				Answer: asks.Answer{Verdict: verdict, Note: "checked"}})
			require.NoError(t, err)
			require.NotEqual(t, "open", storedAsk(t, fx.d, fx.a, id).Status)

			if want == "" {
				mustApply(t, fx.reg, fx.a, "ask_owner", typedReview(orderSpec, "spec"))
				return
			}
			_, err = proposeIn(t, fx.reg, fx.a, "ask_owner", typedReview(orderSpec, "spec"))
			assert.Equal(t, fmt.Sprintf(want, id), refusal(t, err))
		})
	}
}

// An earlier document is not filed beside an open later one: nothing later
// may be approved while an earlier one waits.
func TestAskOwner_EarlierDocBesideLater(t *testing.T) {
	const still = "doc_type: the %[1]s in ask #%[3]d is still in review — withdraw it, file the %[2]s, and file the %[1]s again after the %[2]s is approved"
	paths := map[string]string{"design": orderDesign, "spec": orderSpec, "plan": orderPlan}
	for _, c := range []struct{ earlier, later string }{{"design", "spec"}, {"design", "plan"}, {"spec", "plan"}} {
		t.Run(c.earlier+" beside an open "+c.later, func(t *testing.T) {
			for _, then := range []string{"withdrawn", approvedAnswer, changesAnswer, dismissedAnswer} {
				fx, session := orderFixture(t)
				later := seedDocRow(t, fx.d, fx.a, session, docRow{docType: c.later, path: paths[c.later], state: "open"}, 0)
				_, err := proposeIn(t, fx.reg, fx.a, "ask_owner", typedReview(paths[c.earlier], c.earlier))
				assert.Equal(t, fmt.Sprintf(still, c.later, c.earlier, later), refusal(t, err))

				if then == "withdrawn" {
					mustApply(t, fx.reg, fx.a, "withdraw_ask", fmt.Sprintf(`{"ask_id":%d,"reason":"r"}`, later))
				} else {
					answerAsk(t, fx.d, later, then)
				}
				mustApply(t, fx.reg, fx.a, "ask_owner", typedReview(paths[c.earlier], c.earlier))
			}
		})
	}

	t.Run("revision supersedes itself", func(t *testing.T) {
		for _, docType := range []string{"design", "spec", "plan"} {
			fx, session := orderFixture(t)
			prev := seedDocRow(t, fx.d, fx.a, session, docRow{docType: docType, path: paths[docType], state: "open"}, 0)
			out := mustApply(t, fx.reg, fx.a, "ask_owner", typedRound(paths[docType], docType, prev))
			assert.EqualValues(t, prev, out["superseded"])
		}
	})
	t.Run("a later round that becomes an earlier document", func(t *testing.T) {
		fx, session := orderFixture(t)
		prev := seedDocRow(t, fx.d, fx.a, session, docRow{docType: "spec", path: orderSpec, state: "open"}, 0)
		mustApply(t, fx.reg, fx.a, "ask_owner", typedRound(orderSpec, "design", prev))
	})
	t.Run("a revision never moves to a later document", func(t *testing.T) {
		for _, c := range []struct{ from, to string }{{"spec", "plan"}, {"design", "spec"}, {"design", "plan"}} {
			fx, session := orderFixture(t)
			prev := seedDocRow(t, fx.d, fx.a, session, docRow{docType: c.from, path: paths[c.from], state: "open"}, 0)
			before := countAsks(t, fx.d)
			_, err := proposeIn(t, fx.reg, fx.a, "ask_owner", typedRound(paths[c.to], c.to, prev))
			after := "it is approved"
			if c.from == "spec" {
				after = "the owner approves the spec"
			}
			assert.Equal(t, fmt.Sprintf("doc_type: the %s in ask #%d is not answered yet — file the %s for review after %s",
				c.from, prev, c.to, after), refusal(t, err), c.from+"→"+c.to)
			assert.Equal(t, before, countAsks(t, fx.d))
			assert.Equal(t, "open", storedAsk(t, fx.d, fx.a, prev).Status)
		}
	})
	t.Run("a spec named as the next round of an open design after a sent-back one", func(t *testing.T) {
		fx, session := orderFixture(t)
		sentBack := seedDocRow(t, fx.d, fx.a, session, docRow{docType: "design", path: orderDesign, state: changesAnswer}, 0)
		next := seedDocRow(t, fx.d, fx.a, session, docRow{docType: "design", path: orderDesign, state: "open"}, sentBack)
		_, err := proposeIn(t, fx.reg, fx.a, "ask_owner", typedRound(orderSpec, "spec", next))
		assert.Equal(t, fmt.Sprintf("doc_type: the design in ask #%d is not answered yet — file the spec for review after it is approved",
			next), refusal(t, err))
	})
}

// Two filings at once: the spec passed its Scope check, then a design landed
// through another handle. The insert's transaction refuses the spec, and the
// round it was to supersede stays open.
func TestFileAsk_GateInTransaction(t *testing.T) {
	path := filepath.Join(t.TempDir(), "watchtower.db")
	d, err := db.Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	second, err := db.Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = second.Close() })

	wb := seedWorkbench(t, d, "alpha")
	session := seedTerminalSession(t, d, wb)
	writeWorkbenchFile(t, d, wb, orderSpec, "# Spec\n")
	prev := seedDocRow(t, d, wb, session, docRow{docType: "spec", path: orderSpec, state: "open"}, 0)

	tool, ok := askRegistryWith(t, d, strconv.FormatInt(session, 10), okLauncher).Get("ask_owner")
	require.True(t, ok)
	args, b := json.RawMessage(typedRound(orderSpec, "spec", prev)), directBinding(wb)
	require.NoError(t, tool.Scope(context.Background(), d, args, b))

	design := seedDocRow(t, second, wb, session, docRow{docType: "design", path: orderDesign, state: "open"}, 0)
	before := countAsks(t, d)
	_, err = tool.Execute(context.Background(), d, Call{Args: args, Binding: b})
	assert.Equal(t, fmt.Sprintf("doc_type: the design in ask #%d is not answered yet — file the spec for review after it is approved", design),
		refusal(t, err))
	assert.Equal(t, before, countAsks(t, d))
	assert.Equal(t, "open", storedAsk(t, d, wb, prev).Status)
}

// The check reads through the caller's transaction, so it sees what is in it.
func TestDocAfterEarlier_ReadsTheTransaction(t *testing.T) {
	fx, session := orderFixture(t)
	require.NoError(t, fx.d.WithTx(func(tx *sql.Tx) error {
		_, _, err := fx.d.InsertOwnerAsk(tx, db.OwnerAsk{WorkbenchID: fx.a, SessionID: nullID(session), Kind: asks.KindReview,
			Title: "Design", DocPath: orderDesign, DocSnapshot: "# Doc\n", DocType: "design"})
		require.NoError(t, err)
		assert.Error(t, docAfterEarlier(tx, session, specreview.Spec, 0))
		return nil
	}))
}

// A document is its folder plus its path: the same relative path in another
// bench folder is another document, and a row filed before 00209 (no folder)
// is the home folder's.
func TestDocAfterEarlier_FolderIsPartOfTheDocument(t *testing.T) {
	fx, session := orderFixture(t)
	res, err := fx.d.Exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name)
		VALUES (?, ?, 1, 'owner', 'other')`, fx.a, t.TempDir())
	require.NoError(t, err)
	other, err := res.LastInsertId()
	require.NoError(t, err)
	home, err := fx.d.HomeFolderID(context.Background(), fx.a)
	require.NoError(t, err)

	open := seedDocRow(t, fx.d, fx.a, session, docRow{docType: "spec", path: orderSpec, state: "open"}, 0)
	setFolder(t, fx.d, open, home)
	approved := seedDocRow(t, fx.d, fx.a, session, docRow{docType: "spec", path: orderSpec, state: approvedAnswer}, 0)
	setFolder(t, fx.d, approved, other)
	err = docAfterEarlier(fx.d, session, specreview.Plan, 0)
	assert.Equal(t, fmt.Sprintf("doc_type: the spec in ask #%d is not answered yet — file the plan for review after the owner approves the spec", open),
		refusal(t, err))

	// No folder = home: one document with the home folder's approved round.
	_, err = fx.d.Exec(`UPDATE owner_asks SET doc_folder_id = NULL WHERE id = ?`, open)
	require.NoError(t, err)
	setFolder(t, fx.d, approved, home)
	require.NoError(t, docAfterEarlier(fx.d, session, specreview.Plan, 0))
}

func setFolder(t *testing.T, d *db.DB, ask, folder int64) {
	t.Helper()
	_, err := d.Exec(`UPDATE owner_asks SET doc_folder_id = ? WHERE id = ?`, folder, ask)
	require.NoError(t, err)
}

// An unrelated other review of the spec's file is no round of the spec: the
// open spec still holds the plan.
func TestDocAfterEarlier_OtherNeverDecidesADocument(t *testing.T) {
	for _, state := range []string{"open", approvedAnswer} {
		fx, session := orderFixture(t)
		spec := seedDocRow(t, fx.d, fx.a, session, docRow{docType: "spec", path: orderSpec, state: "open"}, 0)
		seedDocRow(t, fx.d, fx.a, session, docRow{docType: "other", path: orderSpec, state: state}, 0)
		_, err := proposeIn(t, fx.reg, fx.a, "ask_owner", typedReview(orderPlan, "plan"))
		assert.Equal(t, fmt.Sprintf("doc_type: the spec in ask #%d is not answered yet — file the plan for review after the owner approves the spec", spec),
			refusal(t, err))
	}
}
