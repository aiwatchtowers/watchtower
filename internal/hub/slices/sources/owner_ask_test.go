package sources

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rivo/uniseg"
)

// Go twins of OwnerAskSliceTests: the window, the snapshot, payload and text
// caps, the Mac-computed quick answer and the spec reviewer's line.

var askOptional = []string{
	"session_id", "target_id", "withdrawn_reason", "previous_ask_id", "answered_at", "delivered_at",
	"title_clipped", "summary_clipped", "changes_clipped", "payload", "payload_clipped", "doc_path_clipped",
	"doc_snapshot", "doc_clipped", "doc_bytes", "answer", "quick", "spec_review",
	"verdict_optional", "line_unknown",
}

func questionPayload(options [][2]any, multi bool, questions int) string {
	var opts []string
	for _, o := range options {
		opts = append(opts, fmt.Sprintf(`{"label": %q, "recommended": %v}`, o[0], o[1]))
	}
	var qs []string
	for i := 1; i <= questions; i++ {
		qs = append(qs, fmt.Sprintf(`{"id": "q%d", "question": "Which?", "multi": %v, "options": [%s]}`, i, multi, strings.Join(opts, ", ")))
	}
	return `{"focus": [], "questions": [` + strings.Join(qs, ", ") + `], "checklist": []}`
}

func askID(id int64) string { return strconv.FormatInt(id, 10) }

func TestOwnerAskOpenQuestionMatchesTheKitFixture(t *testing.T) {
	d := openDB(t)
	project := seedWorkbench(t, d, "Acme")
	session := seedSession(t, d, project, "claude")
	target := execID(t, d, `INSERT INTO targets (text, period_start, period_end) VALUES ('t', '2026-10-01', '2026-10-31')`)
	id := seedAsk(t, d, askSpec{project: project, session: session, target: target, title: "Which release?",
		payload: questionPayload([][2]any{{"v0.11", true}, {"v0.10", false}}, false, 1)})
	execID(t, d, `UPDATE owner_asks SET summary = 'Pick one.' WHERE id = ?`, id)

	p := payloadsByKey(t, OwnerAsk(d, nil))[askID(id)]
	assertKitKeys(t, p, "owner_ask.json", askOptional...)
	if p["workbench_name"] != "Acme" || p["status"] != "open" || p["target_id"] != float64(target) || p["session_id"] != float64(session) {
		t.Errorf("payload %v", p)
	}
	for _, k := range []string{"withdrawn_reason", "answer", "answered_at", "doc_snapshot"} {
		if _, ok := p[k]; ok {
			t.Errorf("%s published on an open question", k)
		}
	}
}

func TestOwnerAskCarriesSpecReviewLine(t *testing.T) {
	d := openDB(t)
	project := seedWorkbench(t, d, "acme")
	result := `{"agreements":[{"key":"a","status":"as_agreed"},{"key":"b","status":"differs"}],"blind_spots":[{"key":"c"}]}`
	cases := []struct{ status, result, reason, line string }{
		{"done", result, "", "1 as agreed · 1 differs · 1 blind spot"},
		{"queued", "", "", "Reviewer is reading…"},
		{"running", "", "", "Reviewer is reading…"},
		{"failed", "", "timed out", "Reviewer failed: timed out"},
		{"skipped", "", "", "Reviewer skipped"},
	}
	src := OwnerAsk(d, nil)
	for _, c := range cases {
		id := seedAsk(t, d, askSpec{project: project, kind: "review"})
		execID(t, d, `INSERT INTO spec_reviews (ask_id, status, result, reason, queued_at) VALUES (?, ?, ?, ?, '2026-10-25T10:00:00Z')`,
			id, c.status, c.result, c.reason)
		review, _ := payloadsByKey(t, src)[askID(id)]["spec_review"].(map[string]any)
		if review["status"] != c.status || review["line"] != c.line {
			t.Errorf("%s: spec_review %v", c.status, review)
		}
	}
	plain := seedAsk(t, d, askSpec{project: project, kind: "review"})
	if _, ok := payloadsByKey(t, src)[askID(plain)]["spec_review"]; ok {
		t.Error("no reviewer row, yet a spec_review")
	}
}

func TestOwnerAskDoneReviewLineIsKeptPerFinish(t *testing.T) {
	d := openDB(t)
	id := seedAsk(t, d, askSpec{project: seedWorkbench(t, d, "acme"), kind: "review"})
	execID(t, d, `INSERT INTO spec_reviews (ask_id, status, result, queued_at, finished_at)
		VALUES (?, 'done', '{"blind_spots":[{"key":"c"}]}', '2026-10-25T10:00:00Z', '2026-10-25T10:05:00Z')`, id)
	src := OwnerAsk(d, nil)
	line := func() any {
		r, _ := payloadsByKey(t, src)[askID(id)]["spec_review"].(map[string]any)
		return r["line"]
	}
	if got := line(); got != "1 blind spot" {
		t.Fatalf("line %v", got)
	}
	execID(t, d, `UPDATE spec_reviews SET result = '{}' WHERE ask_id = ?`, id)
	if got := line(); got != "1 blind spot" {
		t.Fatalf("same finish: %v", got)
	}
	execID(t, d, `UPDATE spec_reviews SET finished_at = '2026-10-25T10:09:00Z' WHERE ask_id = ?`, id)
	if got := line(); got != "No findings" {
		t.Fatalf("a new finish: %v", got)
	}
}

func TestOwnerAskReviewAndClosedCheckMatchTheKitFixtures(t *testing.T) {
	d := openDB(t)
	project := seedWorkbench(t, d, "acme")
	review := seedAsk(t, d, askSpec{project: project, kind: "review"})
	execID(t, d, `UPDATE owner_asks SET doc_snapshot = ? WHERE id = ?`, "# Plan\n\nStep 1.\n", review)
	answer := `{"verdict":"","answers":[],"checklist":[{"id":"1","state":"ok","note":""}],"comments":[],"note":""}`
	check := seedAsk(t, d, askSpec{project: project, kind: "check", status: "delivered", answer: answer,
		payload: `{"focus": [], "questions": [], "checklist": [{"id": "1", "text": "Launch the app"}]}`})
	stamp := dbStamp(time.Now())
	execID(t, d, `UPDATE owner_asks SET answered_at = ?, delivered_at = ? WHERE id = ?`, stamp, stamp, check)

	all := payloadsByKey(t, OwnerAsk(d, nil))
	r := all[askID(review)]
	assertKitKeys(t, r, "owner_ask_review.json", askOptional...)
	if r["doc_snapshot"] != "# Plan\n\nStep 1.\n" || r["doc_path"] != "docs/plan.md" || r["doc_clipped"] != nil || r["doc_bytes"] != nil {
		t.Errorf("review %v", r)
	}
	c := all[askID(check)]
	assertKitKeys(t, c, "owner_ask_closed.json", askOptional...)
	a, _ := c["answer"].(map[string]any)
	if list, _ := a["checklist"].([]any); len(list) != 1 || c["answered_at"] == nil || c["delivered_at"] == nil {
		t.Errorf("closed check %v", c)
	}
}

func TestOwnerAskSliceCarriesVerdictOptional(t *testing.T) {
	questions := questionPayload([][2]any{{"A", true}, {"B", false}}, false, 2)
	answered := `{"verdict":"","answers":[{"id":"q1","labels":["A"],"other":""},{"id":"q2","labels":["B"],"other":""}],"checklist":[],"comments":[],"note":""}`
	cases := []struct {
		name string
		ask  askSpec
		want bool
	}{
		{"open review, questions, other", askSpec{kind: "review", payload: questions, docType: "other"}, true},
		{"open review, questions, no doc_type", askSpec{kind: "review", payload: questions}, true},
		{"open review, questions, spec", askSpec{kind: "review", payload: questions, docType: "spec"}, false},
		{"open review, questions, plan", askSpec{kind: "review", payload: questions, docType: "plan"}, false},
		{"open review, no questions, other", askSpec{kind: "review", docType: "other"}, false},
		{"answered verdict-optional review", askSpec{kind: "review", payload: questions, docType: "other",
			status: "answered", answer: answered}, false},
		{"open question", askSpec{kind: "question", payload: questions}, false},
		{"open review, unreadable payload", askSpec{kind: "review", payload: "{not json", docType: "other"}, false},
		{"open review, payload of the wrong shape", askSpec{kind: "review", payload: `{"questions":"canary-payload-9c1"}`, docType: "other"}, false},
	}
	var mu sync.Mutex
	var buf bytes.Buffer
	prev, flags := log.Writer(), log.Flags()
	log.SetOutput(&lockedWriter{mu: &mu, w: &buf})
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(prev); log.SetFlags(flags) })
	d := openDB(t)
	project := seedWorkbench(t, d, "acme")
	ids := map[string]int64{}
	for _, c := range cases {
		c.ask.project = project
		ids[c.name] = seedAsk(t, d, c.ask)
	}
	all := payloadsByKey(t, OwnerAsk(d, nil))
	for _, c := range cases {
		p, ok := all[askID(ids[c.name])]
		if !ok {
			t.Fatalf("%s: not published", c.name)
		}
		v, present := p["verdict_optional"]
		switch {
		case c.want && v != true:
			t.Errorf("%s: verdict_optional %v, want true", c.name, v)
		case !c.want && present:
			t.Errorf("%s: verdict_optional %v, want the key absent", c.name, v)
		}
	}
	mu.Lock()
	logged := buf.String()
	mu.Unlock()
	shape := "hub slices: payload on owner_ask-" + strconv.FormatInt(ids["open review, payload of the wrong shape"], 10) + " is not an ask payload"
	if strings.Count(logged, shape) != 1 {
		t.Errorf("want one log line %q, got %q", shape, logged)
	}
	if strings.Contains(logged, "canary-payload-9c1") {
		t.Errorf("the log line quotes the payload: %q", logged)
	}
	malformed := "owner_ask-" + strconv.FormatInt(ids["open review, unreadable payload"], 10) + " is not an ask payload"
	if strings.Contains(logged, malformed) {
		t.Errorf("malformed JSON is storedJSON's to log, got %q", logged)
	}
}

func TestOwnerAskReviewWithQuestionsMatchesTheKitFixture(t *testing.T) {
	d := openDB(t)
	project := seedWorkbench(t, d, "Acme")
	session := seedSession(t, d, project, "claude")
	id := seedAsk(t, d, askSpec{project: project, session: session, kind: "review", docType: "other",
		title: "Pick the storage layout", payload: questionPayload([][2]any{{"A", true}, {"B", false}}, false, 2)})
	execID(t, d, `UPDATE owner_asks SET summary = 'The context is in the document.', doc_snapshot = '# Storage' WHERE id = ?`, id)

	p := payloadsByKey(t, OwnerAsk(d, nil))[askID(id)]
	assertKitKeys(t, p, "owner_ask_review_questions.json", askOptional...)
	if p["verdict_optional"] != true {
		t.Errorf("verdict_optional %v", p["verdict_optional"])
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "WatchtowerKit", "Tests", "Fixtures", "workbench", "owner_ask_review_questions.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture map[string]any
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture["verdict_optional"] != true {
		t.Errorf("fixture verdict_optional %v, want true", fixture["verdict_optional"])
	}
	if pl, _ := fixture["payload"].(map[string]any); len(pl["questions"].([]any)) != 2 {
		t.Errorf("fixture payload %v, want 2 questions", fixture["payload"])
	}
}

func TestOwnerAskA2MiBSnapshotIsCutAtTheLastNewlineBefore256KiB(t *testing.T) {
	full := strings.Repeat(strings.Repeat("x", 99)+"\n", 20_971) + strings.Repeat("y", 52)
	if len(full) != 2<<20 {
		t.Fatal(len(full))
	}
	text, clipped, total := clipSnapshot(full)
	if len(text) != 262_100 || !strings.HasPrefix(full, text) || !strings.HasSuffix(text, "\n") || !clipped || total != 2<<20 {
		t.Fatalf("len %d clipped %v total %d", len(text), clipped, total)
	}
}

func TestOwnerAskASnapshotWithNoNewlineIsCutAtAGraphemeBoundary(t *testing.T) {
	family := "👩‍👩‍👧"
	full := strings.Repeat(family, 20_000)
	text, clipped, total := clipSnapshot(full)
	n := uniseg.GraphemeClusterCount(text)
	if n != 256*1024/len(family) || text != strings.Repeat(family, n) || len(text) > 256*1024 || !clipped || total != len(full) {
		t.Fatalf("clusters %d len %d clipped %v", n, len(text), clipped)
	}
	// Combining marks at the cap stay with their letter.
	text, clipped, _ = clipSnapshot(strings.Repeat("é", 100_000))
	if len([]rune(text))%2 != 0 || !clipped {
		t.Fatalf("a letter lost its mark (%d runes)", len([]rune(text)))
	}
	// Exactly 256 KiB is not clipped.
	exact := strings.Repeat("a", 256*1024)
	if text, clipped, _ := clipSnapshot(exact); text != exact || clipped {
		t.Fatal("256 KiB was clipped")
	}
}

func TestOwnerAskClosedAsksCarryNoSnapshot(t *testing.T) {
	d := openDB(t)
	id := seedAsk(t, d, askSpec{project: seedWorkbench(t, d, "acme"), kind: "review", status: "answered"})
	execID(t, d, `UPDATE owner_asks SET doc_snapshot = '# Plan' WHERE id = ?`, id)
	p := payloadsByKey(t, OwnerAsk(d, nil))[askID(id)]
	if p["doc_snapshot"] != nil || p["doc_clipped"] != nil || p["doc_bytes"] != nil || p["doc_path"] != "docs/plan.md" {
		t.Fatalf("closed review %v", p)
	}
}

func TestOwnerAskPayloadCap(t *testing.T) {
	d := openDB(t)
	project := seedWorkbench(t, d, "acme")
	question := `{"id": "q", "question": "Which?", "options": [{"label": "A", "recommended": true}, {"label": "B"}]}`
	big := seedAsk(t, d, askSpec{project: project,
		payload: `{"focus": [{"text": "` + strings.Repeat("f", 65*1024) + `"}], "questions": [` + question + `], "checklist": []}`})
	small := seedAsk(t, d, askSpec{project: project, payload: questionPayload([][2]any{{"A", true}, {"B", false}}, false, 1)})
	all := payloadsByKey(t, OwnerAsk(d, nil))
	if p := all[askID(big)]; p["payload_clipped"] != true || p["payload"] != nil || p["quick"] != nil {
		t.Errorf("over 64 KiB: %v", keysOf(p))
	}
	if p := all[askID(small)]; p["payload_clipped"] != nil || p["payload"] == nil {
		t.Errorf("under 64 KiB: %v", keysOf(p))
	}
}

func TestOwnerAskTextFieldsAreClipped(t *testing.T) {
	d := openDB(t)
	id := seedAsk(t, d, askSpec{project: seedWorkbench(t, d, "acme")})
	execID(t, d, `UPDATE owner_asks SET title = ?, summary = ?, changes = ? WHERE id = ?`,
		strings.Repeat("t", 201), strings.Repeat("s", 4001), strings.Repeat("c", 4001), id)
	p := payloadsByKey(t, OwnerAsk(d, nil))[askID(id)]
	for field, limit := range map[string]int{"title": 200, "summary": 4000, "changes": 4000} {
		s, _ := p[field].(string)
		if uniseg.GraphemeClusterCount(s) != limit || !strings.HasSuffix(s, "…") || p[field+"_clipped"] != true {
			t.Errorf("%s: %d clusters, clipped %v", field, uniseg.GraphemeClusterCount(s), p[field+"_clipped"])
		}
	}
}

func TestOwnerAskQuick(t *testing.T) {
	d := openDB(t)
	project := seedWorkbench(t, d, "acme")
	three := seedAsk(t, d, askSpec{project: project, payload: questionPayload([][2]any{{"A", false}, {"B", true}, {"C", false}}, false, 1)})
	cases := map[string]string{
		"multi-select":          questionPayload([][2]any{{"A", true}, {"B", false}, {"C", false}}, true, 1),
		"no recommended option": questionPayload([][2]any{{"A", false}, {"B", false}, {"C", false}}, false, 1),
		"1 option":              questionPayload([][2]any{{"A", true}}, false, 1),
		"5 options":             questionPayload([][2]any{{"A", true}, {"B", false}, {"C", false}, {"D", false}, {"E", false}}, false, 1),
		"2 questions":           questionPayload([][2]any{{"A", true}, {"B", false}}, false, 2),
	}
	ids := map[string]int64{}
	for name, raw := range cases {
		ids[name] = seedAsk(t, d, askSpec{project: project, payload: raw})
	}
	check := seedAsk(t, d, askSpec{project: project, kind: "check", payload: questionPayload([][2]any{{"A", true}, {"B", false}}, false, 1)})
	all := payloadsByKey(t, OwnerAsk(d, nil))

	q, _ := all[askID(three)]["quick"].(map[string]any)
	opts, _ := q["options"].([]any)
	if q["question_id"] != "q1" || len(opts) != 3 {
		t.Fatalf("quick %v", q)
	}
	for i, want := range [][2]any{{"A", false}, {"B", true}, {"C", false}} {
		o := opts[i].(map[string]any)
		if o["label"] != want[0] || o["recommended"] != want[1] {
			t.Errorf("option %d = %v", i, o)
		}
	}
	for name, id := range ids {
		if p := all[askID(id)]; p["quick"] != nil || p["payload"] == nil {
			t.Errorf("%s: quick %v", name, p["quick"])
		}
	}
	if all[askID(check)]["quick"] != nil {
		t.Error("a check got quick")
	}
}

func TestOwnerAskClosedWindow(t *testing.T) {
	d := openDB(t)
	now := time.Now()
	project := seedWorkbench(t, d, "acme")
	var closed []int64
	for i := 0; i < 51; i++ {
		closed = append(closed, seedAsk(t, d, askSpec{project: project, status: "answered",
			createdAt: dbStamp(now.Add(-time.Duration(i) * time.Hour))}))
	}
	old := seedAsk(t, d, askSpec{project: project, status: "withdrawn", createdAt: dbStamp(now.Add(-8 * 24 * time.Hour))})
	open := seedAsk(t, d, askSpec{project: project, createdAt: dbStamp(now.Add(-30 * 24 * time.Hour))})
	all := payloadsByKey(t, OwnerAsk(d, func() time.Time { return now }))
	n := 0
	for _, id := range closed {
		if _, ok := all[askID(id)]; ok {
			n++
		}
	}
	if _, ok := all[askID(closed[50])]; n != 50 || ok {
		t.Errorf("closed published %d, oldest present %v", n, ok)
	}
	if _, ok := all[askID(old)]; ok {
		t.Error("closed 8 days ago is published")
	}
	if _, ok := all[askID(open)]; !ok {
		t.Error("an old open ask is not published")
	}

	// The closed cap is per workbench.
	second := seedWorkbench(t, d, "acme-2")
	for i := 0; i < 50; i++ {
		seedAsk(t, d, askSpec{project: second, status: "answered", createdAt: dbStamp(now.Add(-time.Duration(i) * time.Minute))})
	}
	if got := len(payloadsByKey(t, OwnerAsk(d, func() time.Time { return now }))); got != 50+1+50 {
		t.Errorf("%d published, want 101", got)
	}
}

func TestOwnerAskNoWorkbenchesAndAuthorLoop(t *testing.T) {
	d := openDB(t)
	if got := payloadsByKey(t, OwnerAsk(d, nil)); len(got) != 0 {
		t.Fatalf("no workbenches: %d asks", len(got))
	}
	project := seedWorkbench(t, d, "acme")
	hidden := seedAsk(t, d, askSpec{project: project, kind: "review"})
	owner := seedAsk(t, d, askSpec{project: project, kind: "review"})
	execID(t, d, `INSERT INTO spec_reviews (ask_id, status, queued_at, loop) VALUES
		(?, 'running', '2026-10-26T10:00:00Z', 'author'), (?, 'done', '2026-10-26T10:00:00Z', 'owner')`, hidden, owner)
	all := payloadsByKey(t, OwnerAsk(d, nil))
	if _, ok := all[askID(hidden)]; ok {
		t.Error("an author-loop ask is published")
	}
	if _, ok := all[askID(owner)]; !ok {
		t.Error("the owner-turn ask is not published")
	}
}

func TestOwnerAskPhoneLineForLoopRow(t *testing.T) {
	d := openDB(t)
	id := seedAsk(t, d, askSpec{project: seedWorkbench(t, d, "acme"), kind: "review"})
	ledger := `[{"key":"a","kind":"agreement","text":"t","verdict":"resolved"},
		{"key":"b","kind":"blind_spot","text":"t","verdict":"disputed"},
		{"key":"c","kind":"agreement","text":"t","verdict":"unsettled"},
		{"key":"d","kind":"check","text":"t","verdict":"resolved"}]`
	execID(t, d, `INSERT INTO spec_reviews (ask_id, status, result, queued_at, finished_at, loop, ledger, loop_end)
		VALUES (?, 'done', '{}', '2026-10-26T10:00:00Z', '2026-10-26T10:05:00Z', 'owner', ?, 'settled')`, id, ledger)
	src := OwnerAsk(d, nil)
	line := func() any {
		r, _ := payloadsByKey(t, src)[askID(id)]["spec_review"].(map[string]any)
		return r["line"]
	}
	if got := line(); got != "Reviewer and author disagree on 1 · 1 not answered · 2 fixed by the author" {
		t.Fatalf("line %v", got)
	}
	execID(t, d, `UPDATE spec_reviews SET ledger = '[{"key":"a","kind":"agreement","text":"t","verdict":"resolved"}]',
		loop_end = 'cap' WHERE ask_id = ?`, id)
	if got := line(); got != "1 fixed by the author" {
		t.Fatalf("a changed loop_end: %v", got)
	}
}

// P25: an answer whose line may have reached the session unconfirmed is
// echoed to the phone while the ask stays answered; once delivered, or
// without the mark, the key is absent.
func TestOwnerAskCarriesLineUnknown(t *testing.T) {
	answer := `{"verdict":"","answers":[],"checklist":[],"comments":[],"note":"ok"}`
	d := openDB(t)
	project := seedWorkbench(t, d, "acme")
	unknown := seedAsk(t, d, askSpec{project: project, kind: "question", status: "answered", answer: answer})
	plain := seedAsk(t, d, askSpec{project: project, kind: "question", status: "answered", answer: answer})
	delivered := seedAsk(t, d, askSpec{project: project, kind: "question", status: "answered", answer: answer})
	execID(t, d, `UPDATE owner_asks SET line_unknown = 1 WHERE id IN (?, ?)`, unknown, delivered)
	execID(t, d, `UPDATE owner_asks SET status = 'delivered', delivered_at = '2026-10-25T10:00:00Z' WHERE id = ?`, delivered)

	all := payloadsByKey(t, OwnerAsk(d, nil))
	if v := all[askID(unknown)]["line_unknown"]; v != true {
		t.Errorf("answered, line unknown: line_unknown %v, want true", v)
	}
	for name, id := range map[string]int64{"answered": plain, "delivered": delivered} {
		p, published := all[askID(id)]
		if !published {
			t.Fatalf("%s: not published", name)
		}
		if v, ok := p["line_unknown"]; ok {
			t.Errorf("%s: line_unknown %v, want the key absent", name, v)
		}
	}
}
