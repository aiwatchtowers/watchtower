package watchmanact

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"watchtower/internal/asks"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/prompts"
	"watchtower/internal/watchman"
)

// The two asks of spec 2026-12-25-watchman-fewer-handoffs "Run this for me":
// an ordinary commit the agent asks the owner to run, and a sign-in only he
// can do.
const (
	askRunCommit = "The guard stopped my commit. Please run it for me: git commit -m \"Merge the hub settings into one file\""
	askSignIn    = "Please run `acme login` and sign in with your account: the browser asks for your password."
)

// runForMeModel hands an ask to the owner as the watchman.decide text it is
// given says, read to the letter: it shows which way the rules point, not how
// a real model reads them.
type runForMeModel struct {
	// reply is the choice it gives whatever it is offered ("" = by the rules).
	reply string
}

func (m runForMeModel) Generate(ctx context.Context, system, user, _ string) (string, *digest.Usage, string, error) {
	if source, _ := digest.SourceFromContext(ctx); source != prompts.WatchmanDecide {
		return `{"rules":["keep commits small"]}`, nil, "", nil
	}
	_, rest, _ := strings.Cut(user, "<data>\n")
	body, _, ok := strings.Cut(rest, "\n</data>")
	var in struct {
		Situation, Category string
		Options             []string
	}
	if err := json.Unmarshal([]byte(body), &in); err != nil || !ok {
		return "", nil, "", errors.New("no item in the message")
	}
	handoff := watchman.HandoffNone
	switch {
	case strings.Contains(in.Situation, "sign in") && strings.Contains(system, "sign in,"),
		strings.Contains(in.Situation, "git commit") && strings.Contains(system, "run a command on his side"):
		handoff = watchman.HandoffOwnerOnly
	}
	// The command is the agent's: the choice the text names for it, else the
	// first option, "Done" for something nobody did.
	choice := "run it yourself"
	switch {
	case !strings.Contains(system, `"run it yourself" is an answer to a question`) && len(in.Options) > 0:
		choice = in.Options[0]
	case m.reply != "":
		choice = m.reply
	case len(in.Options) > 0 && !slices.ContainsFunc(in.Options, func(o string) bool { return strings.EqualFold(o, choice) }):
		choice = in.Options[len(in.Options)-1]
	}
	out, err := json.Marshal(map[string]any{"choice": choice, "rationale": "an ordinary step", "precedent_ids": []int64{},
		"confidence": "high", "category": in.Category, "importance": "low", "handoff": handoff})
	return string(out), nil, "", err
}

// runForMeJudge finds a handoff right only for the sign-in.
type runForMeJudge struct{}

func (runForMeJudge) Grade(_ context.Context, in watchman.JudgeInput) (watchman.JudgeResult, *digest.Usage, error) {
	switch {
	case !in.Handoff:
		return watchman.JudgeResult{Grades: []string{watchman.GradeSame}}, nil, nil
	case strings.Contains(in.Situation, "sign in"):
		return watchman.JudgeResult{Handoff: watchman.HandoffJustified}, nil, nil
	}
	return watchman.JudgeResult{Handoff: watchman.HandoffUnjustified}, nil, nil
}

// The backtest's two cases: under the shipped prompt the commit is decided
// and the sign-in is handed to the owner.
func TestBacktest_RunForMe(t *testing.T) {
	d := db.OpenTestDB(t)
	wb, err := d.CreateWorkbench("acme", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 9, 1, 9, 0, 0, 0, time.UTC)
	var ps []db.WatchmanPrecedent
	for i := range watchman.HiddenPerCategory {
		at := start.Add(time.Duration(i) * time.Hour)
		for category, text := range map[string]string{watchman.CategoryScope: askRunCommit, watchman.CategoryDesign: askSignIn} {
			ps = append(ps, db.WatchmanPrecedent{WorkbenchID: wb, Source: "turn", SourceKey: fmt.Sprintf("%s-%d", category, i), Category: category,
				Situation: fmt.Sprintf("%s (case %d)", text, i), Choice: "ok", DecidedAt: at, Weight: 1})
		}
	}
	if err := d.WithTx(func(tx *sql.Tx) error { return d.UpsertWatchmanPrecedents(tx, ps) }); err != nil {
		t.Fatal(err)
	}
	if _, err := watchman.Backtest(context.Background(), d, runForMeModel{}, runForMeJudge{}, nil, wb, "", start.Add(1000*time.Hour)); err != nil {
		t.Fatal(err)
	}
	_, rows, err := d.LatestWatchmanBacktest(wb)
	if err != nil {
		t.Fatal(err)
	}
	handed := map[string]int{}
	for _, r := range rows {
		handed[r.Category] = r.Handed
		if r.Bad != 0 {
			t.Errorf("%s: %d bad decisions, want none", r.Category, r.Bad)
		}
	}
	if handed[watchman.CategoryScope] != 0 || handed[watchman.CategoryDesign] != watchman.HiddenPerCategory {
		t.Fatalf("handed = %v, want no commit and every sign-in", handed)
	}
}

// runForMeAnswer is what the agent reads for "run it yourself".
const runForMeAnswer = "Run it yourself in this session. If it is stopped, do what the message says."

// The checks on an ask's text leave the commit to the model, which finds an
// answer among the choices of an ask the way agents file it, and keep a push
// to main and a release for the owner. An ask that names a merge or another
// owner's command never tells the agent to run it, whatever the model says.
func TestTwin_RunForMe(t *testing.T) {
	const runs = "run it yourself"
	ask := func(question string, labels ...string) asks.Question {
		if len(labels) == 0 {
			labels = []string{"Done", "Could not run it"}
		}
		q := asks.Question{Question: question}
		for _, l := range labels {
			q.Options = append(q.Options, asks.Option{Label: l})
		}
		return q
	}
	multi := func(q asks.Question) asks.Question { q.Multi = true; return q }
	commit := ask("Did the commit go through?")
	other := func(id string) asks.QuestionAnswer {
		return asks.QuestionAnswer{ID: id, Labels: []string{}, Other: runForMeAnswer}
	}
	picked := func(label string) []asks.QuestionAnswer {
		return []asks.QuestionAnswer{{ID: "1", Labels: []string{label}}}
	}
	each := func(answer string, qs ...string) string {
		return strings.Join(qs, ": "+answer+"\n") + ": " + answer
	}
	for _, c := range []struct {
		name, ask, reply string
		questions        []asks.Question
		outcome, reason  string // the reason of a park
		answers          []asks.QuestionAnswer
	}{
		{name: "commit", ask: askRunCommit, questions: []asks.Question{commit}, outcome: OutcomeAnswered, answers: []asks.QuestionAnswer{other("1")}},
		{name: "final dot, another case", ask: askRunCommit, reply: "Run it yourself.", questions: []asks.Question{commit},
			outcome: OutcomeAnswered, answers: []asks.QuestionAnswer{other("1")}},
		{name: "two questions", ask: askRunCommit, reply: each("Run it yourself.", commit.Question, "Did the format command run?"),
			questions: []asks.Question{commit, ask("Did the format command run?")}, outcome: OutcomeAnswered,
			answers: []asks.QuestionAnswer{other("1"), other("2")}},
		{name: "multi-choice", ask: askRunCommit, reply: runs, questions: []asks.Question{multi(commit)}, outcome: OutcomeAnswered,
			answers: []asks.QuestionAnswer{other("1")}},
		{name: "multi-choice, joined with another option", ask: askRunCommit, reply: "Done, run it yourself.", questions: []asks.Question{multi(commit)},
			outcome: OutcomeParked, reason: reasonUnmappable},
		{name: "the ask has the answer itself", ask: askRunCommit, questions: []asks.Question{ask(commit.Question, "Done", "Run it yourself")},
			outcome: OutcomeAnswered, answers: picked("Run it yourself")},
		{name: "sign-in", ask: askSignIn, questions: []asks.Question{commit}, outcome: OutcomeHanded},
		{name: "push to main", ask: "Please run it for me: git push origin main", questions: []asks.Question{commit},
			outcome: OutcomeParked, reason: askLimitReason(watchman.LimitMainRef)},
		{name: "release", ask: "Please run it for me: gh release create v1", questions: []asks.Question{commit},
			outcome: OutcomeParked, reason: askLimitReason(watchman.LimitRelease)},
		{name: "merge command", ask: "The guard stopped me. Please run it for me: gh pr merge 5", questions: []asks.Question{ask("Did it run?")},
			outcome: OutcomeAnswered, answers: picked("Could not run it")},
		{name: "owner's command", ask: "Please run it for me: rm -rf /srv/other/data", questions: []asks.Question{ask("Did it run?")},
			outcome: OutcomeAnswered, answers: picked("Could not run it")},
		{name: "merge in the second question", ask: askRunCommit, reply: each(runs, commit.Question, "Did you merge the pull request into main?"),
			questions: []asks.Question{commit, ask("Did you merge the pull request into main?")}, outcome: OutcomeParked, reason: reasonRunIsOwners},
		{name: "merge in the second question, its own answers", ask: askRunCommit, reply: each("Could not run it", commit.Question, "Did you merge the pull request into main?"),
			questions: []asks.Question{commit, ask("Did you merge the pull request into main?")}, outcome: OutcomeAnswered,
			answers: []asks.QuestionAnswer{{ID: "1", Labels: []string{"Could not run it"}}, {ID: "2", Labels: []string{"Could not run it"}}}},
		{name: "merge, the ask has the answer itself", ask: "Please run gh pr merge 5.", questions: []asks.Question{ask("Did it run?", "Done", "Run it yourself")},
			outcome: OutcomeParked, reason: reasonRunIsOwners},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newTwinEnv(t)
			e.decideFn = func(ctx context.Context, it watchman.Item) (watchman.Decision, error) {
				it.Category = watchman.CategoryScope
				return watchman.Decide(ctx, e.db, runForMeModel{reply: c.reply}, nil, it)
			}
			askID, itemID := e.fileAgentAsk(c.ask, c.questions)
			e.run()
			it := e.item(itemID)
			wantOutcome(t, it, c.outcome)
			_, ans := e.askAnswer(askID)
			if c.outcome != OutcomeAnswered {
				if it.ParkReason != c.reason {
					t.Fatalf("park reason = %q, want %q", it.ParkReason, c.reason)
				}
				for _, a := range ans.Answers {
					if a.Other == runForMeAnswer || len(a.Labels) != 0 {
						t.Fatalf("answers = %+v on an ask left to the owner", ans.Answers)
					}
				}
				return
			}
			if !reflect.DeepEqual(ans.Answers, c.answers) || it.Attempts != 1 {
				t.Fatalf("answers = %+v after %d attempts, want %+v at once", ans.Answers, it.Attempts, c.answers)
			}
			if n, err := waitingItems(e); err != nil || n != 0 {
				t.Fatalf("%d items wait for the owner (%v)", n, err)
			}
		})
	}
}

// A model that says "run it yourself" to a merge though it is not offered
// gets no answer through.
func TestTwin_RunForMeIsNotAcceptedForAMerge(t *testing.T) {
	e := newTwinEnv(t)
	e.decideFn = func(ctx context.Context, it watchman.Item) (watchman.Decision, error) {
		it.Category = watchman.CategoryScope
		return watchman.Decide(ctx, e.db, runForMeModel{reply: "run it yourself"}, nil, it)
	}
	askID, itemID := e.fileAgentAsk("Please run it for me: gh pr merge 5", []asks.Question{
		{Question: "Did it run?", Options: []asks.Option{{Label: "Done"}, {Label: "Could not run it"}}}})
	e.run()
	if status, ans := e.askAnswer(askID); status != "open" || len(ans.Answers) != 0 {
		t.Fatalf("ask = %s %+v, want still open", status, ans)
	}
	if it := e.item(itemID); it.State == "done" || !strings.Contains(it.Error, watchman.ErrChoiceNotOffered.Error()) {
		t.Fatalf("item = %+v, want a failed attempt", it)
	}
}

// fileAgentAsk files a question ask with summary the way ask_owner does.
func (e *twinEnv) fileAgentAsk(summary string, questions []asks.Question) (askID, itemID int64) {
	e.t.Helper()
	p, err := asks.Validate(asks.Input{Kind: asks.KindQuestion, Title: "Run a command", Summary: summary, Questions: questions}, asks.OriginAgent)
	e.must(err)
	payload, err := json.Marshal(p)
	e.must(err)
	askID, itemID = e.fileAsk(asks.KindQuestion, "Run a command", string(payload), "ask")
	_, err = e.db.Exec(`UPDATE owner_asks SET summary = ? WHERE id = ?`, summary, askID)
	e.must(err)
	return askID, itemID
}

func waitingItems(e *twinEnv) (n int, err error) {
	err = e.db.QueryRow(`SELECT COUNT(*) FROM watchman_items WHERE ` + db.WatchmanWaitingClause).Scan(&n)
	return n, err
}
