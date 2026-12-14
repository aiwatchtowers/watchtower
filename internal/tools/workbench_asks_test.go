package tools

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/asks"
	"watchtower/internal/db"
	"watchtower/internal/workbenchfiles"
)

// askRegistry is a workbench registry whose tools read the terminal session
// from env instead of the process environment.
func askRegistry(t *testing.T, d *db.DB, env string) *Registry {
	t.Helper()
	return askRegistryWith(t, d, env, nil)
}

// askRegistryWith is askRegistry with a spec-review launcher installed.
func askRegistryWith(t *testing.T, d *db.DB, env string, launch SpecReviewLauncher) *Registry {
	t.Helper()
	reg := New(d)
	for _, tool := range append(workbenchTools(WorkbenchDeps{Files: workbenchfiles.New(t.TempDir()), LaunchSpecReview: launch}, func() string { return env }),
		NewListTargets(), NewGetTarget()) {
		require.NoError(t, reg.Register(tool))
	}
	return reg
}

func seedTerminalSession(t *testing.T, d *db.DB, workbenchID int64) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, claude_session_id)
		VALUES (?, 'claude', 'New session', '/tmp/acme', 'uuid')`, workbenchID)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

const questionAsk = `{"kind":"question","title":"Which store?","questions":[{"question":"Where?",` +
	`"options":[{"label":"SQLite"},{"label":"Files"}]}],"reason":"blocked on a decision"}`

// questionAskTitled is questionAsk under another title: a title the agent
// withdrew cannot be filed again without previous_ask_id.
func questionAskTitled(title string) string {
	return strings.Replace(questionAsk, `"title":"Which store?"`, `"title":`+strconv.Quote(title), 1)
}

// answerAsk writes the owner's answer the way the Desktop does (open -> answered).
func answerAsk(t *testing.T, d *db.DB, id int64, answer string) {
	t.Helper()
	res, err := d.Exec(`UPDATE owner_asks SET status = 'answered', answer = ?,
		answered_at = strftime('%Y-%m-%dT%H:%M:%SZ','now') WHERE id = ? AND status = 'open'`, answer, id)
	require.NoError(t, err)
	n, err := res.RowsAffected()
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
}

func askID(t *testing.T, out map[string]any) int64 {
	t.Helper()
	id, ok := out["ask_id"].(float64)
	require.True(t, ok, "ask_id %T in %v", out["ask_id"], out)
	return int64(id)
}

func storedAsk(t *testing.T, d *db.DB, workbenchID, id int64) *db.OwnerAsk {
	t.Helper()
	a, err := d.GetOwnerAsk(workbenchID, id)
	require.NoError(t, err)
	return a
}

func refusal(t *testing.T, err error) string {
	t.Helper()
	var verr *ValidationError
	require.ErrorAs(t, err, &verr)
	return verr.Msg
}

func TestAskOwner_FilesAnOpenAskWithItsAuditRow(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := askRegistry(t, fx.d, "")
	out := mustApply(t, reg, fx.a, "ask_owner", fmt.Sprintf(`{"kind":"question","title":"  Which store?  ",
		"summary":" Two options. ","questions":[{"question":"Where?","options":[{"label":"SQLite"},{"label":"Files"}]}],
		"target_id":%d,"reason":"blocked on a decision"}`, fx.aTarget))
	id := askID(t, out)
	assert.Equal(t, "open", out["status"])
	assert.Equal(t, false, out["session_bound"])
	assert.NotContains(t, out, "superseded")

	a := storedAsk(t, fx.d, fx.a, id)
	assert.Equal(t, "Which store?", a.Title, "stored trimmed")
	assert.Equal(t, "Two options.", a.Summary)
	assert.Equal(t, fx.aTarget, a.TargetID.Int64)
	assert.False(t, a.SessionID.Valid)
	assert.Contains(t, a.Payload, `"id":"1"`, "the payload stores the filled-in ids")

	var tool, reason, status string
	require.NoError(t, fx.d.QueryRow(`SELECT tool, reason, status FROM agent_actions ORDER BY id DESC LIMIT 1`).
		Scan(&tool, &reason, &status))
	assert.Equal(t, []string{"ask_owner", "blocked on a decision", "applied"}, []string{tool, reason, status})
}

func TestAskOwner_RefusesBadInputWithoutWriting(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := askRegistry(t, fx.d, "")
	for args, want := range map[string]string{
		`{"kind":"poll","title":"x","reason":"r"}`:                                            "kind: must be review, check or question",
		`{"kind":"check","title":"x","checklist":[],"reason":"r"}`:                            "checklist:",
		`{"kind":"question","title":"x","questions":[],"reason":"r"}`:                         "questions:",
		`{"kind":"check","title":"x","target_id":%d,"checklist":[{"text":"a"}],"reason":"r"}`: "target_id: target %d is not in this workbench",
	} {
		if strings.Contains(args, "%d") {
			args, want = fmt.Sprintf(args, fx.bTarget), fmt.Sprintf(want, fx.bTarget)
		}
		_, err := proposeIn(t, reg, fx.a, "ask_owner", args)
		assert.Contains(t, refusal(t, err), want, args)
	}
	var n int
	require.NoError(t, fx.d.QueryRow(`SELECT (SELECT COUNT(*) FROM owner_asks) + (SELECT COUNT(*) FROM agent_actions)`).Scan(&n))
	assert.Zero(t, n, "a refused ask writes neither an ask nor an audit row")
}

// Board #1260: a summary over the bound names the route that holds long
// context — a review of a .md file with questions — on both of the tool's
// checks (its Validate hook and its handler), and nothing is written.
func TestAskOwnerLongSummaryNamesTheReviewRoute(t *testing.T) {
	fx := newWorkbenchFixture(t)
	const want = "summary: at most 2000 characters — put the long context in a .md file of this folder " +
		"and file kind review with doc_path, doc_type other and questions"
	args := fmt.Sprintf(`{"kind":"question","title":"Which store?","summary":%q,`+
		`"questions":[{"question":"Where?","options":[{"label":"SQLite"},{"label":"Files"}]}],"reason":"r"}`,
		strings.Repeat("a", 2001))

	tool := NewAskOwner(func() string { return "" }, nil, nil)
	err := tool.Validate(context.Background(), fx.d, json.RawMessage(args))
	assert.Equal(t, want, refusal(t, err), "the Validate hook")
	_, err = tool.Execute(context.Background(), fx.d, Call{Args: json.RawMessage(args), Binding: directBinding(fx.a)})
	assert.Equal(t, want, refusal(t, err), "the handler")

	_, err = proposeIn(t, askRegistry(t, fx.d, ""), fx.a, "ask_owner", args)
	assert.Equal(t, want, refusal(t, err), "through the registry")

	var n int
	require.NoError(t, fx.d.QueryRow(`SELECT (SELECT COUNT(*) FROM owner_asks) + (SELECT COUNT(*) FROM agent_actions)`).Scan(&n))
	assert.Zero(t, n, "a refused ask writes neither an ask nor an audit row")
}

func TestWithReviewRouteHintLeavesOtherErrorsAlone(t *testing.T) {
	other := errors.New("summary: something else")
	assert.Same(t, other, withReviewRouteHint(asks.KindQuestion, other))
	assert.NoError(t, withReviewRouteHint(asks.KindQuestion, nil))
}

// A review or a check over the summary limit gets the plain error: it is
// already a document or a checklist, so the review route would not help.
func TestAskOwnerLongSummaryOnAReviewOrCheckIsPlain(t *testing.T) {
	fx := newWorkbenchFixture(t)
	long := strings.Repeat("a", 2001)
	tool := NewAskOwner(func() string { return "" }, nil, nil)
	for kind, args := range map[string]string{
		asks.KindReview: fmt.Sprintf(`{"kind":"review","title":"Review the plan","summary":%q,"doc_path":"plan.md","reason":"r"}`, long),
		asks.KindCheck: fmt.Sprintf(`{"kind":"check","title":"Run it","summary":%q,"checklist":[{"text":"open the app"}],"reason":"r"}`,
			long),
	} {
		err := tool.Validate(context.Background(), fx.d, json.RawMessage(args))
		assert.Equal(t, summaryTooLong, refusal(t, err), kind)
	}
}

// Board #1260, spec section 7: the texts that teach an agent the review
// with questions route, byte for byte.
func TestAskOwnerSchemaTeachesTheReviewRoute(t *testing.T) {
	tool := NewAskOwner(func() string { return "" }, nil, nil)
	for prop, want := range map[string]string{
		"kind": "review (the owner reads a document of this folder and approves or requests changes; a review with " +
			"questions and doc_type other is answered by its questions, no verdict), check (the owner runs a " +
			"checklist) or question (the owner picks answers)",
		"summary": "the context the owner needs, at most 2000 characters; longer context goes in a .md file of " +
			"this folder filed as kind review with doc_type other and questions",
		"questions": "up to 4 questions (1-4 for kind question), each with 2-4 options; multi allows several " +
			"labels. On a review with doc_type other they are the decision: answering them is the answer",
		"doc_type": "review only: design | spec | plan | other; design = a mockup or a layout to approve before " +
			"the spec (a Markdown file that links it), named on every round; file them in the order design, spec, " +
			"plan, the next one only after an approval; a spec or plan gets an independent reviewer agent before " +
			"the owner opens it; a design, spec or plan always needs a verdict (default: from the path, never " +
			"design — a file under specs/ or named *-design.md is a spec, so pass other for a decision document)",
	} {
		p := tool.InputSchema.Properties[prop]
		require.NotNil(t, p, prop)
		assert.Equal(t, want, p.Description, prop)
	}
	assert.Equal(t, "Ask the owner for a document review (kind review, doc_path), a check they run (kind check, "+
		"checklist) or a decision (kind question, questions). A decision that needs more context than summary holds "+
		"is a review of a .md file of this folder with doc_type other and questions: the owner reads it and answers "+
		"the questions, without a verdict. Returns at once with the ask id — do not wait: the answer reaches this "+
		"session as a typed line; read it with get_ask. A follow-up round names the earlier ask in previous_ask_id "+
		"(and what changed in changes). Applied immediately.", tool.Description)
}

func TestAskOwner_TheOpenCapIsTheAgentFacingText(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := askRegistry(t, fx.d, "")
	for range 30 {
		mustApply(t, reg, fx.a, "ask_owner", questionAsk)
	}
	var actions int
	require.NoError(t, fx.d.QueryRow(`SELECT COUNT(*) FROM agent_actions`).Scan(&actions))
	_, err := proposeIn(t, reg, fx.a, "ask_owner", questionAsk)
	assert.Equal(t, "too many open asks (30) — withdraw or wait for answers", refusal(t, err))
	var after int
	require.NoError(t, fx.d.QueryRow(`SELECT COUNT(*) FROM agent_actions`).Scan(&after))
	assert.Equal(t, actions, after, "an over-cap ask records no failed action")

	// A follow-up that supersedes an open ask replaces it, so it still fits.
	var last int64
	require.NoError(t, fx.d.QueryRow(`SELECT MAX(id) FROM owner_asks`).Scan(&last))
	out := mustApply(t, reg, fx.a, "ask_owner", fmt.Sprintf(`{"kind":"question","title":"Again",`+
		`"questions":[{"question":"Where?","options":[{"label":"SQLite"},{"label":"Files"}]}],"previous_ask_id":%d,"reason":"r"}`, last))
	assert.EqualValues(t, last, out["superseded"])
}

func TestAskOwner_SessionBinding(t *testing.T) {
	fx := newWorkbenchFixture(t)
	mine := seedTerminalSession(t, fx.d, fx.a)
	theirs := seedTerminalSession(t, fx.d, fx.b)
	for env, want := range map[string]int64{
		strconv.FormatInt(mine, 10):       mine,
		" " + strconv.FormatInt(mine, 10): mine,
		strconv.FormatInt(theirs, 10):     0,
		"999999":                          0,
		"garbage":                         0,
		"-3":                              0,
		"":                                0,
	} {
		reg := askRegistry(t, fx.d, env)
		out := mustApply(t, reg, fx.a, "ask_owner", questionAsk)
		a := storedAsk(t, fx.d, fx.a, askID(t, out))
		assert.Equal(t, want != 0, out["session_bound"], "env %q", env)
		assert.Equal(t, want != 0, a.SessionID.Valid, "env %q", env)
		assert.Equal(t, want, a.SessionID.Int64, "env %q", env)
	}
}

func TestAskOwner_ReviewSnapshotsTheFileExactly(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := askRegistry(t, fx.d, "")
	text := "# Spec ü\n\nLine one.\r\n  trailing space \n"
	writeWorkbenchFile(t, fx.d, fx.a, "docs/spec.markdown", text)
	out := mustApply(t, reg, fx.a, "ask_owner",
		`{"kind":"review","title":"Review the spec","doc_path":"docs/spec.markdown","reason":"spec ready"}`)
	a := storedAsk(t, fx.d, fx.a, askID(t, out))
	assert.Equal(t, "docs/spec.markdown", a.DocPath)
	assert.Equal(t, text, a.DocSnapshot)
	assert.NotContains(t, out, "index_warning")

	var n int
	require.NoError(t, fx.d.QueryRow(`SELECT COUNT(*) FROM kb_documents WHERE source = 'project_doc'`).Scan(&n))
	assert.Equal(t, 1, n, "the reviewed file is indexed")
}

func TestAskOwner_ReviewRefusesAnyFileItMustNotRead(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := askRegistry(t, fx.d, "")
	p, err := fx.d.GetWorkbench(fx.a)
	require.NoError(t, err)
	outside := filepath.Join(t.TempDir(), "secret.md")
	require.NoError(t, os.WriteFile(outside, []byte("secret"), 0o644))
	require.NoError(t, os.Symlink(outside, filepath.Join(p.FolderPath, "link.md")))
	writeWorkbenchFile(t, fx.d, fx.a, "main.go", "package main\n")
	writeWorkbenchFile(t, fx.d, fx.a, "big.md", strings.Repeat("a", 2<<20+1))
	writeWorkbenchFile(t, fx.d, fx.a, "latin1.md", "caf\xe9\n")
	writeWorkbenchFile(t, fx.d, fx.a, "max.md", strings.Repeat("a", 2<<20))

	for name, path := range map[string]string{
		"outside":           outside,
		"dot-dot":           "../secret.md",
		"symlink escaping":  "link.md",
		"a .go file":        "main.go",
		"2 MiB + 1":         "big.md",
		"not UTF-8":         "latin1.md",
		"missing":           "nope.md",
		"the folder itself": ".",
	} {
		_, err := proposeIn(t, reg, fx.a, "ask_owner",
			fmt.Sprintf(`{"kind":"review","title":"Review","doc_path":%q,"reason":"r"}`, path))
		assert.True(t, strings.HasPrefix(refusal(t, err), "doc_path: "), name)
	}
	var n int
	require.NoError(t, fx.d.QueryRow(`SELECT COUNT(*) FROM owner_asks`).Scan(&n))
	assert.Zero(t, n)

	// Exactly 2 MiB passes (checked below the tool: indexing a 2 MiB file
	// through ask_owner costs seconds).
	_, text, err := readReviewDoc(p.FolderPath, "max.md")
	require.NoError(t, err)
	assert.Len(t, text, 2<<20)
}

// TestAskOwner_ReviewDocInTheSessionsFolder (spec §6.11, F9): a relative
// doc_path is read in the filing session's own folder, an absolute one in
// the bench folder holding it; the ask stores that folder's id and a path
// relative to it.
func TestAskOwner_ReviewDocInTheSessionsFolder(t *testing.T) {
	ctx := context.Background()
	fx := newWorkbenchFixture(t)
	hubPath, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	res, err := fx.d.Exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name)
		VALUES (?, ?, 1, 'owner', 'hub')`, fx.a, hubPath)
	require.NoError(t, err)
	hub, err := res.LastInsertId()
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(hubPath, "docs"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(hubPath, "docs", "spec.md"), []byte("# Hub spec\n"), 0o644))
	writeWorkbenchFile(t, fx.d, fx.a, "docs/spec.md", "# Home spec\n")
	session := folderSession(t, fx.d, fx.a, hub, hubPath, 0)
	reg := askRegistry(t, fx.d, strconv.FormatInt(session, 10))

	out := mustApply(t, reg, fx.a, "ask_owner", `{"kind":"review","title":"Hub spec","doc_path":"docs/spec.md","reason":"r"}`)
	a := storedAsk(t, fx.d, fx.a, askID(t, out))
	assert.Equal(t, "docs/spec.md", a.DocPath)
	assert.Equal(t, "# Hub spec\n", a.DocSnapshot, "relative: the session's folder")
	assert.Equal(t, sql.NullInt64{Int64: hub, Valid: true}, a.DocFolderID)

	home, err := fx.d.HomeFolder(ctx, fx.a)
	require.NoError(t, err)
	out = mustApply(t, reg, fx.a, "ask_owner", fmt.Sprintf(`{"kind":"review","title":"Home spec","doc_path":%q,"reason":"r"}`,
		filepath.Join(home.FolderPath, "docs", "spec.md")))
	a = storedAsk(t, fx.d, fx.a, askID(t, out))
	assert.Equal(t, "docs/spec.md", a.DocPath)
	assert.Equal(t, "# Home spec\n", a.DocSnapshot, "absolute: the bench folder holding it")
	assert.Equal(t, sql.NullInt64{Int64: home.ID, Valid: true}, a.DocFolderID)
}

// folderState is every entry of root with its content hash (files) and mtime.
func folderState(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	r, err := os.OpenRoot(root)
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Close() })
	require.NoError(t, fs.WalkDir(r.FS(), ".", func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := r.Lstat(path)
		if err != nil {
			return err
		}
		state := info.ModTime().String() + " " + info.Mode().String()
		if info.Mode().IsRegular() {
			b, err := r.ReadFile(path)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(b)
			state += " " + hex.EncodeToString(sum[:])
		}
		out[path] = state
		return nil
	}))
	return out
}

// PROJ-03 (amended 2026-10-03): no workbench tool writes a file in the
// folder — ask_owner only reads its doc_path, and filing, superseding,
// reading and withdrawing the ask leave the tree byte- and mtime-identical.
func TestProj03_AskOwnerNeverWritesTheFolder(t *testing.T) {
	fx := newWorkbenchFixture(t)
	mine := seedTerminalSession(t, fx.d, fx.a)
	// A launcher is installed; docs/spec.md classifies as other, so the spec
	// ask below is what queues a review and calls it.
	var launched []int64
	reg := askRegistryWith(t, fx.d, strconv.FormatInt(mine, 10), func(id int64) error { launched = append(launched, id); return nil })
	p, err := fx.d.GetWorkbench(fx.a)
	require.NoError(t, err)
	writeWorkbenchFile(t, fx.d, fx.a, "docs/spec.md", "# Spec\n\nBody.\n")
	writeWorkbenchFile(t, fx.d, fx.a, "notes.txt", "notes\n")
	before := folderState(t, p.FolderPath)

	first := askID(t, mustApply(t, reg, fx.a, "ask_owner",
		`{"kind":"review","title":"Review","doc_path":"docs/spec.md","reason":"r"}`))
	second := askID(t, mustApply(t, reg, fx.a, "ask_owner", fmt.Sprintf(
		`{"kind":"review","title":"Review again","doc_path":"docs/spec.md","previous_ask_id":%d,"changes":"tightened","reason":"r"}`, first)))
	answerAsk(t, fx.d, second, `{"verdict":"changes","comments":[{"quote":"Body.","body":"Say more."}]}`)
	callReadIn(t, reg, fx.a, "get_ask", fmt.Sprintf(`{"ask_id":%d}`, second))
	callReadIn(t, reg, fx.a, "list_asks", `{"status":"all"}`)
	third := askID(t, mustApply(t, reg, fx.a, "ask_owner", questionAsk))
	mustApply(t, reg, fx.a, "withdraw_ask", fmt.Sprintf(`{"ask_id":%d,"reason":"moot"}`, third))
	specAsk := askID(t, mustApply(t, reg, fx.a, "ask_owner",
		`{"kind":"review","title":"Spec review","doc_path":"docs/spec.md","doc_type":"spec","reason":"r"}`))
	require.Equal(t, []int64{specAsk}, launched)

	assert.Equal(t, before, folderState(t, p.FolderPath))
}

func TestAskOwner_Supersede(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := askRegistry(t, fx.d, "")
	first := askID(t, mustApply(t, reg, fx.a, "ask_owner", questionAsk))
	out := mustApply(t, reg, fx.a, "ask_owner", fmt.Sprintf(`{"kind":"question","title":"Which store, again?",`+
		`"questions":[{"question":"Where?","options":[{"label":"SQLite"},{"label":"Files"}]}],"previous_ask_id":%d,"reason":"r"}`, first))
	assert.EqualValues(t, first, out["superseded"])
	prev := storedAsk(t, fx.d, fx.a, first)
	assert.Equal(t, []string{"withdrawn", "superseded"}, []string{prev.Status, prev.WithdrawnReason})
	assert.Equal(t, first, storedAsk(t, fx.d, fx.a, askID(t, out)).PreviousAskID.Int64)

	other := askID(t, mustApply(t, askRegistry(t, fx.d, ""), fx.b, "ask_owner", questionAsk))
	for args, want := range map[string]string{
		fmt.Sprintf(`{"kind":"question","title":"x","questions":[{"question":"q","options":[{"label":"a"},{"label":"b"}]}],"previous_ask_id":%d,"reason":"r"}`, other): fmt.Sprintf("previous_ask_id: no ask with id %d", other),
		fmt.Sprintf(`{"kind":"check","title":"x","checklist":[{"text":"a"}],"previous_ask_id":%d,"reason":"r"}`, first):                                                fmt.Sprintf("previous_ask_id: ask %d is a question ask, not a check ask", first),
	} {
		_, err := proposeIn(t, reg, fx.a, "ask_owner", args)
		assert.Equal(t, want, refusal(t, err))
	}
	assert.Equal(t, "open", storedAsk(t, fx.d, fx.b, other).Status, "another workbench's ask is never superseded")
}

func TestGetAsk_OpenAnsweredAndAnotherWorkbench(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := askRegistry(t, fx.d, "")
	id := askID(t, mustApply(t, reg, fx.a, "ask_owner", questionAsk))

	got := callReadIn(t, reg, fx.a, "get_ask", fmt.Sprintf(`{"ask_id":%d}`, id))
	assert.Contains(t, got, `"status":"open"`)
	assert.NotContains(t, got, `"answer"`)
	assert.NotContains(t, got, `"answer_text"`)
	assert.Equal(t, "open", storedAsk(t, fx.d, fx.a, id).Status, "reading an open ask changes nothing")

	answerAsk(t, fx.d, id, `{"answers":[{"id":"1","labels":["SQLite"]}],"note":"keep it simple"}`)
	got = callReadIn(t, reg, fx.a, "get_ask", fmt.Sprintf(`{"ask_id":%d}`, id))
	var view map[string]any
	require.NoError(t, json.Unmarshal([]byte(got), &view))
	assert.Equal(t, "delivered", view["status"])
	assert.Equal(t, "question", view["kind"])
	assert.Equal(t, "Which store?", view["title"])
	answer, ok := view["answer"].(map[string]any)
	require.True(t, ok, "answer is structured JSON: %s", got)
	assert.Equal(t, "keep it simple", answer["note"])
	assert.Contains(t, view["answer_text"], "→ SQLite")
	assert.Contains(t, view["answer_text"], "Note: keep it simple")
	a := storedAsk(t, fx.d, fx.a, id)
	assert.Equal(t, "delivered", a.Status)
	assert.NotEmpty(t, a.DeliveredAt)

	again := callReadIn(t, reg, fx.a, "get_ask", fmt.Sprintf(`{"ask_id":%d}`, id))
	assert.Contains(t, again, `"answer_text"`, "a delivered ask still reads its answer")

	_, err := reg.CallRead(context.Background(), "get_ask", json.RawMessage(fmt.Sprintf(`{"ask_id":%d}`, id)), directBinding(fx.b))
	assert.Equal(t, fmt.Sprintf("no ask with id %d", id), refusal(t, err))
}

func TestGetAsk_AnInvalidStoredAnswerIsAnErrorAndStaysAnswered(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := askRegistry(t, fx.d, "")
	id := askID(t, mustApply(t, reg, fx.a, "ask_owner", questionAsk))
	answerAsk(t, fx.d, id, `{"answers":[{"id":"1","labels":["Postgres"]}]}`)
	_, err := reg.CallRead(context.Background(), "get_ask", json.RawMessage(fmt.Sprintf(`{"ask_id":%d}`, id)), directBinding(fx.a))
	require.Error(t, err)
	assert.Equal(t, "answered", storedAsk(t, fx.d, fx.a, id).Status)
}

// A review with questions and doc_type other answered without a verdict
// reads as its picks and comments, with no Verdict line.
func TestGetAskReadsAVerdictlessReviewAnswer(t *testing.T) {
	fx := newWorkbenchFixture(t)
	writeWorkbenchFile(t, fx.d, fx.a, "docs/decision.md", "# Pick a store\n")
	reg := askRegistry(t, fx.d, "")
	id := askID(t, mustApply(t, reg, fx.a, "ask_owner", `{"kind":"review","title":"Pick a store","doc_path":"docs/decision.md",`+
		`"doc_type":"other","questions":[{"question":"Where?","options":[{"label":"SQLite"},{"label":"Files"}]},`+
		`{"question":"When?","options":[{"label":"Now"},{"label":"Later"}]}],"reason":"r"}`))
	answerAsk(t, fx.d, id, `{"answers":[{"id":"1","labels":["SQLite"]},{"id":"2","labels":["Later"]}],`+
		`"comments":[{"quote":"q","body":"the cost is wrong"}],"verdict":""}`)

	got := callReadIn(t, reg, fx.a, "get_ask", fmt.Sprintf(`{"ask_id":%d}`, id))
	var view map[string]any
	require.NoError(t, json.Unmarshal([]byte(got), &view))
	answer, ok := view["answer"].(map[string]any)
	require.True(t, ok, "answer is structured JSON: %s", got)
	assert.Equal(t, "", answer["verdict"])
	text, _ := view["answer_text"].(string)
	assert.Contains(t, text, "Where? → SQLite")
	assert.Contains(t, text, "When? → Later")
	assert.Contains(t, text, "the cost is wrong")
	assert.NotContains(t, text, "Verdict:")
}

func TestListAsks_DefaultOrderAndFilters(t *testing.T) {
	fx := newWorkbenchFixture(t)
	mine := seedTerminalSession(t, fx.d, fx.a)
	reg := askRegistry(t, fx.d, strconv.FormatInt(mine, 10))
	unbound := askRegistry(t, fx.d, "")
	open1 := askID(t, mustApply(t, reg, fx.a, "ask_owner", questionAsk))
	answered := askID(t, mustApply(t, reg, fx.a, "ask_owner", questionAsk))
	delivered := askID(t, mustApply(t, reg, fx.a, "ask_owner", questionAsk))
	withdrawn := askID(t, mustApply(t, reg, fx.a, "ask_owner", questionAsk))
	open2 := askID(t, mustApply(t, unbound, fx.a, "ask_owner", questionAsk))
	answerAsk(t, fx.d, answered, `{"answers":[{"id":"1","labels":["Files"]}]}`)
	answerAsk(t, fx.d, delivered, `{"answers":[{"id":"1","labels":["Files"]}]}`)
	callReadIn(t, reg, fx.a, "get_ask", fmt.Sprintf(`{"ask_id":%d}`, delivered))
	mustApply(t, reg, fx.a, "withdraw_ask", fmt.Sprintf(`{"ask_id":%d,"reason":"moot"}`, withdrawn))
	mustApply(t, reg, fx.b, "ask_owner", questionAsk)

	ids := func(args string) []int64 {
		var rows []struct {
			AskID int64 `json:"ask_id"`
		}
		require.NoError(t, json.Unmarshal([]byte(callReadIn(t, reg, fx.a, "list_asks", args)), &rows))
		out := []int64{}
		for _, r := range rows {
			out = append(out, r.AskID)
		}
		return out
	}
	assert.Equal(t, []int64{answered, open2, open1}, ids(`{}`), "answered and undelivered first, then open")
	assert.Equal(t, []int64{open2, open1}, ids(`{"status":"open"}`))
	assert.Equal(t, []int64{answered, delivered}, ids(`{"status":"answered"}`))
	assert.Equal(t, []int64{answered, open2, open1, withdrawn, delivered}, ids(`{"status":"all"}`))
	assert.Equal(t, []int64{answered, open1}, ids(`{"session":"mine"}`))

	row := callReadIn(t, reg, fx.a, "list_asks", `{"status":"answered"}`)
	assert.Contains(t, row, fmt.Sprintf(`"session_id":%d`, mine))
	assert.Contains(t, row, `"answered_at":"2`)
	// Every row carries both keys: session_id null when unbound, answered_at
	// empty until answered.
	unboundOpen := callReadIn(t, reg, fx.a, "list_asks", `{"status":"open"}`)
	assert.Contains(t, unboundOpen, fmt.Sprintf(`{"ask_id":%d,"kind":"question","title":"Which store?","status":"open","session_id":null,`, open2))
	assert.Contains(t, unboundOpen, `"answered_at":""`)

	_, err := unbound.CallRead(context.Background(), "list_asks", json.RawMessage(`{"session":"mine"}`), directBinding(fx.a))
	assert.Contains(t, refusal(t, err), "session")
	_, err = reg.CallRead(context.Background(), "list_asks", json.RawMessage(`{"status":"closed"}`), directBinding(fx.a))
	assert.Contains(t, refusal(t, err), "status")
}

func TestWithdrawAsk(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := askRegistry(t, fx.d, "")
	id := askID(t, mustApply(t, reg, fx.a, "ask_owner", questionAsk))
	out := mustApply(t, reg, fx.a, "withdraw_ask", fmt.Sprintf(`{"ask_id":%d,"reason":"found it myself"}`, id))
	assert.Equal(t, map[string]any{"ask_id": float64(id), "status": "withdrawn"}, out)
	a := storedAsk(t, fx.d, fx.a, id)
	assert.Equal(t, []string{"withdrawn", "agent"}, []string{a.Status, a.WithdrawnReason})
	var reason string
	require.NoError(t, fx.d.QueryRow(`SELECT reason FROM agent_actions WHERE tool = 'withdraw_ask'`).Scan(&reason))
	assert.Equal(t, "found it myself", reason, "the free-text reason lands in the audit row")

	answered := askID(t, mustApply(t, reg, fx.a, "ask_owner", questionAskTitled("Which store, then?")))
	answerAsk(t, fx.d, answered, `{"answers":[{"id":"1","labels":["Files"]}]}`)
	for ask, want := range map[int64]string{
		answered: fmt.Sprintf("ask %d is answered", answered),
		id:       fmt.Sprintf("ask %d is withdrawn", id),
	} {
		_, err := proposeIn(t, reg, fx.a, "withdraw_ask", fmt.Sprintf(`{"ask_id":%d,"reason":"r"}`, ask))
		assert.Equal(t, want, refusal(t, err))
	}
	other := askID(t, mustApply(t, reg, fx.b, "ask_owner", questionAsk))
	_, err := proposeIn(t, reg, fx.a, "withdraw_ask", fmt.Sprintf(`{"ask_id":%d,"reason":"r"}`, other))
	assert.Equal(t, fmt.Sprintf("no ask with id %d", other), refusal(t, err))
	assert.Equal(t, "open", storedAsk(t, fx.d, fx.b, other).Status)
}

// Spec 2026-10-03 §4: the four ask tools are workbench tools; ask_owner and
// withdraw_ask write (direct apply, audited), get_ask and list_asks read.
// Since spec 2026-12-03 §1 (asks #2068, #2069, #2078) every chat may call
// them too, naming the workbench by binding or workbench_id.
func TestAskTools_AreWorkbenchTools(t *testing.T) {
	access := map[string]Access{}
	for _, tool := range WorkbenchTools(WorkbenchDeps{}) {
		access[tool.Name] = tool.Access
		switch tool.Name {
		case "ask_owner", "withdraw_ask", "get_ask", "list_asks":
			assert.Equal(t, workbenchSurfaces, tool.Surfaces, tool.Name)
			assert.True(t, tool.AcceptsWorkbenchArg, tool.Name)
		}
	}
	assert.Equal(t, AccessWrite, access["ask_owner"])
	assert.Equal(t, AccessWrite, access["withdraw_ask"])
	assert.Equal(t, AccessRead, access["get_ask"])
	assert.Equal(t, AccessRead, access["list_asks"])
	assert.NotContains(t, access, "attach_document")
}

// The review read goes through an os.Root on the folder: a file that became
// a symlink out of the folder after ResolveWorkbenchDocumentPath checked it
// is still refused (the swap is simulated by reading past the check).
func TestReadInsideFolder_RefusesASymlinkOutOfTheFolder(t *testing.T) {
	folder := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret.md")
	require.NoError(t, os.WriteFile(outside, []byte("secret"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(folder, "real.md"), []byte("real"), 0o644))
	require.NoError(t, os.Symlink(outside, filepath.Join(folder, "spec.md")))
	require.NoError(t, os.Symlink("real.md", filepath.Join(folder, "inside.md")))

	_, err := readInsideFolder(folder, "spec.md", 100)
	require.Error(t, err)
	data, err := readInsideFolder(folder, "inside.md", 100)
	require.NoError(t, err, "a symlink inside the folder still reads")
	assert.Equal(t, "real", string(data))
}

// A FIFO swapped in after checkDocumentFile passed must not block the read
// (and with it the ask_owner call): the open is non-blocking and the opened
// file must be regular.
func TestReadInsideFolder_RefusesAFIFOWithoutBlocking(t *testing.T) {
	folder := t.TempDir()
	require.NoError(t, syscall.Mkfifo(filepath.Join(folder, "spec.md"), 0o600))

	// A blocking open would hang here: go test -timeout reports it.
	_, err := readInsideFolder(folder, "spec.md", 100)
	require.ErrorIs(t, err, errNotRegularFile)

	_, _, err = readReviewDoc(folder, "spec.md")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "doc_path: ")
}

// ---- owner asks v2: level, withdrawn re-filing, series hint -------------

// askStamp is t in owner_asks.created_at/withdrawn_at's format.
func askStamp(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05Z") }

func setAskColumn(t *testing.T, d *db.DB, id int64, col, value string) {
	t.Helper()
	_, err := d.Exec(`UPDATE owner_asks SET `+col+` = ? WHERE id = ?`, value, id)
	require.NoError(t, err)
}

func askRowCount(t *testing.T, d *db.DB) int {
	t.Helper()
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM owner_asks`).Scan(&n))
	return n
}

const reviewAsk = `{"kind":"review","title":"Review","doc_path":"docs/spec.md","reason":"r"}`

const fourOptionAsk = `{"kind":"question","title":"Which store?","questions":[{"question":"Where?",` +
	`"options":[{"label":"SQLite"},{"label":"Files"},{"label":"Postgres"},{"label":"Redis"}]}]%s,"reason":"r"}`

// Spec 2026-10-10, Part 3.1: ask_owner computes the level once and stores it.
func TestAskOwnerStoresTheComputedLevel(t *testing.T) {
	fx := newWorkbenchFixture(t)
	writeWorkbenchFile(t, fx.d, fx.a, "docs/spec.md", "# Spec\n")
	reg := askRegistry(t, fx.d, "")
	for args, want := range map[string]string{
		questionAsk:                    "quick",
		fmt.Sprintf(fourOptionAsk, ""): "full",
		reviewAsk:                      "full",
	} {
		out := mustApply(t, reg, fx.a, "ask_owner", args)
		assert.Equal(t, want, out["level"], args)
		assert.NotContains(t, out, "level_note", "no level asked, no note: %s", args)
		a := storedAsk(t, fx.d, fx.a, askID(t, out))
		assert.Equal(t, []string{want, "agent", ""}, []string{a.Level, a.Origin, a.ChatAskedAt}, args)
	}
}

// E23: a quick hint on a Full shape is not refused; it is stored full and
// the result says which rule failed.
func TestAskOwnerLevelHintDowngradesWithANote(t *testing.T) {
	fx := newWorkbenchFixture(t)
	writeWorkbenchFile(t, fx.d, fx.a, "docs/spec.md", "# Spec\n")
	reg := askRegistry(t, fx.d, "")
	out := mustApply(t, reg, fx.a, "ask_owner", fmt.Sprintf(fourOptionAsk, `,"level":"quick"`))
	assert.Equal(t, "full", out["level"])
	assert.Equal(t, "4 options: a Quick ask has 2-3", out["level_note"])
	assert.Equal(t, "full", storedAsk(t, fx.d, fx.a, askID(t, out)).Level)

	out = mustApply(t, reg, fx.a, "ask_owner", strings.Replace(reviewAsk, `"reason"`, `"level":"quick","reason"`, 1))
	assert.Equal(t, "full", out["level"])
	assert.Equal(t, "a review is always a Full ask", out["level_note"])

	out = mustApply(t, reg, fx.a, "ask_owner", strings.Replace(questionAskTitled("Quick indeed"), `"reason"`, `"level":"quick","reason"`, 1))
	assert.Equal(t, "quick", out["level"])
	assert.NotContains(t, out, "level_note", "a quick shape asked for quick has nothing to note")

	_, err := proposeIn(t, reg, fx.a, "ask_owner", strings.Replace(questionAsk, `"reason"`, `"level":"medium","reason"`, 1))
	assert.Equal(t, "level: must be quick or full", refusal(t, err))
}

// Part 3.3: full always wins, with no note.
func TestAskOwnerFullOverrideWins(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := askRegistry(t, fx.d, "")
	out := mustApply(t, reg, fx.a, "ask_owner", strings.Replace(questionAsk, `"reason"`, `"level":"full","reason"`, 1))
	assert.Equal(t, "full", out["level"])
	assert.NotContains(t, out, "level_note")
	assert.Equal(t, "full", storedAsk(t, fx.d, fx.a, askID(t, out)).Level)
}

// E24/E25: a title the agent withdrew in the last 7 days is refused without
// previous_ask_id, compared normalised; an older or superseded withdrawal and
// another workbench's never refuse.
func TestAskOwnerRefusesARefiledWithdrawnTitle(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := askRegistry(t, fx.d, "")
	withdrawn := askID(t, mustApply(t, reg, fx.a, "ask_owner", questionAsk))
	mustApply(t, reg, fx.a, "withdraw_ask", fmt.Sprintf(`{"ask_id":%d,"reason":"moot"}`, withdrawn))
	setAskColumn(t, fx.d, withdrawn, "withdrawn_at", askStamp(time.Now().Add(-24*time.Hour)))

	want := fmt.Sprintf("title: ask #%d with this title was withdrawn; file it as a revision with previous_ask_id %d and changes", withdrawn, withdrawn)
	before := askRowCount(t, fx.d)
	for _, title := range []string{"Which store?", "which STORE?", "  Which   store  ", "Which store", "Which store?!"} {
		_, err := proposeIn(t, reg, fx.a, "ask_owner", questionAskTitled(title))
		assert.Equal(t, want, refusal(t, err), title)
	}
	assert.Equal(t, before, askRowCount(t, fx.d), "a refused re-filing writes no ask")

	// Another workbench, another title, another kind, a revision: all filed.
	mustApply(t, reg, fx.b, "ask_owner", questionAsk)
	mustApply(t, reg, fx.a, "ask_owner", `{"kind":"check","title":"Which store?","checklist":[{"text":"a"}],"reason":"r"}`)
	mustApply(t, reg, fx.a, "ask_owner", questionAskTitled("Which store for logs?"))
	mustApply(t, reg, fx.a, "ask_owner", fmt.Sprintf(`{"kind":"question","title":"Which store?",`+
		`"questions":[{"question":"Where?","options":[{"label":"SQLite"},{"label":"Files"}]}],`+
		`"previous_ask_id":%d,"changes":"Files now means S3","reason":"r"}`, withdrawn))

	// E25: withdrawn 8 days ago — allowed.
	old := askID(t, mustApply(t, reg, fx.a, "ask_owner", questionAskTitled("Which cache?")))
	mustApply(t, reg, fx.a, "withdraw_ask", fmt.Sprintf(`{"ask_id":%d,"reason":"moot"}`, old))
	setAskColumn(t, fx.d, old, "withdrawn_at", askStamp(time.Now().Add(-8*24*time.Hour)))
	mustApply(t, reg, fx.a, "ask_owner", questionAskTitled("Which cache?"))

	// A superseded ask was withdrawn by Watchtower, not the agent.
	first := askID(t, mustApply(t, reg, fx.a, "ask_owner", questionAskTitled("Which queue?")))
	mustApply(t, reg, fx.a, "ask_owner", fmt.Sprintf(`{"kind":"question","title":"Which queue, round two?",`+
		`"questions":[{"question":"Where?","options":[{"label":"SQLite"},{"label":"Files"}]}],"previous_ask_id":%d,"reason":"r"}`, first))
	require.Equal(t, "superseded", storedAsk(t, fx.d, fx.a, first).WithdrawnReason)
	mustApply(t, reg, fx.a, "ask_owner", questionAskTitled("Which queue?"))

	// A withdrawn review blocks a review of that title, not a question.
	writeWorkbenchFile(t, fx.d, fx.a, "docs/spec.md", "# Spec\n")
	review := askID(t, mustApply(t, reg, fx.a, "ask_owner", reviewAsk))
	mustApply(t, reg, fx.a, "withdraw_ask", fmt.Sprintf(`{"ask_id":%d,"reason":"moot"}`, review))
	_, err := proposeIn(t, reg, fx.a, "ask_owner", reviewAsk)
	assert.Equal(t, fmt.Sprintf("title: ask #%d with this title was withdrawn; file it as a revision with previous_ask_id %d and changes",
		review, review), refusal(t, err))
	mustApply(t, reg, fx.a, "ask_owner", questionAskTitled("Review"))
}

// E26: a revision of a withdrawn ask must say what is new.
func TestAskOwnerRevisionOfAWithdrawnAskNeedsChanges(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := askRegistry(t, fx.d, "")
	withdrawn := askID(t, mustApply(t, reg, fx.a, "ask_owner", questionAsk))
	mustApply(t, reg, fx.a, "withdraw_ask", fmt.Sprintf(`{"ask_id":%d,"reason":"moot"}`, withdrawn))
	superseded := askID(t, mustApply(t, reg, fx.a, "ask_owner", questionAskTitled("Which cache?")))
	mustApply(t, reg, fx.a, "ask_owner", fmt.Sprintf(`{"kind":"question","title":"Which cache, again?",`+
		`"questions":[{"question":"Where?","options":[{"label":"SQLite"},{"label":"Files"}]}],`+
		`"previous_ask_id":%d,"reason":"r"}`, superseded))
	revision := `{"kind":"question","title":"Which store, revised?","questions":[{"question":"Where?",` +
		`"options":[{"label":"SQLite"},{"label":"Files"}]}],"previous_ask_id":%d%s,"reason":"r"}`

	before := askRowCount(t, fx.d)
	for _, prev := range []int64{withdrawn, superseded} {
		for _, changes := range []string{"", `,"changes":"   "`} {
			_, err := proposeIn(t, reg, fx.a, "ask_owner", fmt.Sprintf(revision, prev, changes))
			assert.Equal(t, "changes: required when previous_ask_id names a withdrawn ask — say what is new",
				refusal(t, err), "previous %d, changes %q", prev, changes)
		}
	}
	assert.Equal(t, before, askRowCount(t, fx.d))

	out := mustApply(t, reg, fx.a, "ask_owner", fmt.Sprintf(revision, withdrawn, `,"changes":"Files now means S3"`))
	a := storedAsk(t, fx.d, fx.a, askID(t, out))
	assert.Equal(t, withdrawn, a.PreviousAskID.Int64)
	assert.NotContains(t, out, "superseded", "a withdrawn previous ask has nothing to supersede")
}

// E27: a second open question ask of a session within 10 minutes is filed
// with a hint; never a refusal.
func TestAskOwnerSeriesHint(t *testing.T) {
	fx := newWorkbenchFixture(t)
	writeWorkbenchFile(t, fx.d, fx.a, "docs/spec.md", "# Spec\n")
	mine := seedTerminalSession(t, fx.d, fx.a)
	other := seedTerminalSession(t, fx.d, fx.a)
	reg := askRegistry(t, fx.d, strconv.FormatInt(mine, 10))

	first := mustApply(t, reg, fx.a, "ask_owner", questionAsk)
	assert.NotContains(t, first, "hint", "the first ask of a session has no series")
	second := mustApply(t, reg, fx.a, "ask_owner", questionAskTitled("Which cache?"))
	assert.Equal(t, fmt.Sprintf("ask #%d of this session is still open — put related decisions in one ask (up to 4 questions)",
		askID(t, first)), second["hint"])

	// A check or a review is no series; another session's or an unbound ask
	// has none of this session's.
	assert.NotContains(t, mustApply(t, reg, fx.a, "ask_owner", reviewAsk), "hint")
	assert.NotContains(t, mustApply(t, askRegistry(t, fx.d, strconv.FormatInt(other, 10)), fx.a, "ask_owner",
		questionAskTitled("Which queue?")), "hint")
	assert.NotContains(t, mustApply(t, askRegistry(t, fx.d, ""), fx.a, "ask_owner", questionAskTitled("Which log?")), "hint")

	// The ask the new one supersedes is no longer open.
	solo := seedTerminalSession(t, fx.d, fx.a)
	soloReg := askRegistry(t, fx.d, strconv.FormatInt(solo, 10))
	prev := askID(t, mustApply(t, soloReg, fx.a, "ask_owner", questionAskTitled("Which disk?")))
	out := mustApply(t, soloReg, fx.a, "ask_owner", fmt.Sprintf(`{"kind":"question","title":"Which disk, again?",`+
		`"questions":[{"question":"Where?","options":[{"label":"SQLite"},{"label":"Files"}]}],"previous_ask_id":%d,"reason":"r"}`, prev))
	assert.EqualValues(t, prev, out["superseded"])
	assert.NotContains(t, out, "hint")

	// Two open asks, a revision of the newest: the hint names the older one.
	pair := seedTerminalSession(t, fx.d, fx.a)
	pairReg := askRegistry(t, fx.d, strconv.FormatInt(pair, 10))
	older1 := askID(t, mustApply(t, pairReg, fx.a, "ask_owner", questionAskTitled("Which region?")))
	newer1 := askID(t, mustApply(t, pairReg, fx.a, "ask_owner", questionAskTitled("Which zone?")))
	out = mustApply(t, pairReg, fx.a, "ask_owner", fmt.Sprintf(`{"kind":"question","title":"Which zone, again?",`+
		`"questions":[{"question":"Where?","options":[{"label":"SQLite"},{"label":"Files"}]}],"previous_ask_id":%d,"reason":"r"}`, newer1))
	assert.EqualValues(t, newer1, out["superseded"])
	assert.Equal(t, fmt.Sprintf("ask #%d of this session is still open — put related decisions in one ask (up to 4 questions)",
		older1), out["hint"])

	// 11 minutes ago is outside the series.
	late := seedTerminalSession(t, fx.d, fx.a)
	lateReg := askRegistry(t, fx.d, strconv.FormatInt(late, 10))
	older := askID(t, mustApply(t, lateReg, fx.a, "ask_owner", questionAskTitled("Which host?")))
	setAskColumn(t, fx.d, older, "created_at", askStamp(time.Now().Add(-11*time.Minute)))
	assert.NotContains(t, mustApply(t, lateReg, fx.a, "ask_owner", questionAskTitled("Which port?")), "hint")
}

// Part 8: get_ask and list_asks carry level, origin and chat_asked_at.
func TestGetAsk_ReturnsLevelAndOrigin(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := askRegistry(t, fx.d, "")
	agent := askID(t, mustApply(t, reg, fx.a, "ask_owner", questionAsk))
	const askedAt = "2026-10-10T09:00:00.000Z"
	var chat int64
	require.NoError(t, fx.d.WithTx(func(tx *sql.Tx) error {
		var err error
		chat, _, err = fx.d.InsertOwnerAsk(tx, db.OwnerAsk{
			WorkbenchID: fx.a, Kind: "question", Title: "Go on?",
			Payload: `{"questions":[{"id":"1","question":"Go on?","options":[]}]}`,
			Level:   "quick", Origin: "chat", ChatAskedAt: askedAt,
		})
		return err
	}))

	view := func(id int64) map[string]any {
		var v map[string]any
		require.NoError(t, json.Unmarshal([]byte(callReadIn(t, reg, fx.a, "get_ask", fmt.Sprintf(`{"ask_id":%d}`, id))), &v))
		return v
	}
	a := view(agent)
	assert.Equal(t, []any{"quick", "agent"}, []any{a["level"], a["origin"]})
	assert.NotContains(t, a, "chat_asked_at")
	c := view(chat)
	assert.Equal(t, []any{"quick", "chat", askedAt}, []any{c["level"], c["origin"], c["chat_asked_at"]})

	var rows []map[string]any
	require.NoError(t, json.Unmarshal([]byte(callReadIn(t, reg, fx.a, "list_asks", `{"status":"open"}`)), &rows))
	byID := map[float64]map[string]any{}
	for _, r := range rows {
		byID[r["ask_id"].(float64)] = r
	}
	require.Len(t, byID, 2)
	assert.Equal(t, []any{"quick", "agent", ""}, []any{byID[float64(agent)]["level"], byID[float64(agent)]["origin"], byID[float64(agent)]["chat_asked_at"]})
	assert.Equal(t, []any{"quick", "chat", askedAt}, []any{byID[float64(chat)]["level"], byID[float64(chat)]["origin"], byID[float64(chat)]["chat_asked_at"]})
}
