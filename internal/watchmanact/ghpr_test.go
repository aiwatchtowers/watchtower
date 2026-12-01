package watchmanact

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

type exitErr struct{ code int }

func (e exitErr) Error() string { return "exit status" }
func (e exitErr) ExitCode() int { return e.code }

// canned returns a RunFunc that records the args and answers out/err.
func canned(out string, err error, got *[]string) RunFunc {
	return func(_ context.Context, _ string, name string, args ...string) ([]byte, error) {
		if got != nil {
			*got = append([]string{name}, args...)
		}
		return []byte(out), err
	}
}

const prJSON = `[{"number":12,"state":"OPEN","isDraft":false,"baseRefName":"main","headRefOid":"abc","mergeable":"MERGEABLE","url":"https://github.com/acme/repo/pull/12",
"statusCheckRollup":[
 {"__typename":"CheckRun","name":"build","status":"COMPLETED","conclusion":"SUCCESS","detailsUrl":"https://ci/1"},
 {"__typename":"CheckRun","name":"test","status":"IN_PROGRESS","conclusion":"","detailsUrl":"https://ci/2"},
 {"__typename":"StatusContext","context":"legacy/ci","state":"FAILURE","targetUrl":"https://ci/3"}]}]`

func TestReadPR_ParsesRollupBothShapes(t *testing.T) {
	var got []string
	pr, err := ReadPR(context.Background(), canned(prJSON, nil, &got), "/d", "feat")
	if err != nil || pr == nil {
		t.Fatalf("pr=%v err=%v", pr, err)
	}
	if strings.Join(got, " ") != "gh pr list --head feat --state all --limit 10 --json number,state,isDraft,baseRefName,headRefOid,mergeable,url,createdAt,statusCheckRollup" {
		t.Fatalf("args: %v", got)
	}
	if pr.Number != 12 || pr.State != "OPEN" || pr.BaseRef != "main" || pr.HeadOID != "abc" || pr.Mergeable != "MERGEABLE" || pr.URL == "" {
		t.Fatalf("pr: %+v", pr)
	}
	want := []Check{
		{"build", "COMPLETED", "SUCCESS", "https://ci/1"},
		{"test", "IN_PROGRESS", "", "https://ci/2"},
		{"legacy/ci", "COMPLETED", "FAILURE", "https://ci/3"},
	}
	if len(pr.Checks) != 3 {
		t.Fatalf("checks: %+v", pr.Checks)
	}
	for i, w := range want {
		if pr.Checks[i] != w {
			t.Errorf("check %d: %+v want %+v", i, pr.Checks[i], w)
		}
	}
}

func TestReadPR_NoPRIsNil(t *testing.T) {
	pr, err := ReadPR(context.Background(), canned("[]", nil, nil), "/d", "feat")
	if pr != nil || err != nil {
		t.Fatalf("pr=%v err=%v", pr, err)
	}
	if _, err := ReadPR(context.Background(), canned("", errors.New("network"), nil), "/d", "feat"); err == nil {
		t.Fatal("errors must surface")
	}
}

func TestReadPR_NumericBranchLooksUpByHead(t *testing.T) {
	var got []string
	if _, err := ReadPR(context.Background(), canned("[]", nil, &got), "/d", "123"); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got[:5], " ") != "gh pr list --head 123" {
		t.Fatalf("args: %v", got)
	}
}

func TestReadPR_OpenPreferredThenNewest(t *testing.T) {
	js := `[{"number":1,"state":"MERGED","createdAt":"2026-01-03T00:00:00Z"},
{"number":2,"state":"OPEN","createdAt":"2026-01-01T00:00:00Z"},
{"number":3,"state":"CLOSED","createdAt":"2026-01-05T00:00:00Z"}]`
	pr, _ := ReadPR(context.Background(), canned(js, nil, nil), "/d", "b")
	if pr == nil || pr.Number != 2 {
		t.Fatalf("want open #2: %+v", pr)
	}
	js = `[{"number":1,"state":"MERGED","createdAt":"2026-01-03T00:00:00Z"},{"number":3,"state":"CLOSED","createdAt":"2026-01-05T00:00:00Z"}]`
	pr, _ = ReadPR(context.Background(), canned(js, nil, nil), "/d", "b")
	if pr == nil || pr.Number != 3 {
		t.Fatalf("want newest #3: %+v", pr)
	}
}

func TestReadPR_RerunSupersedesFailedAttempt(t *testing.T) {
	js := `[{"number":1,"state":"OPEN","statusCheckRollup":[
{"__typename":"CheckRun","name":"test","workflowName":"CI","status":"COMPLETED","conclusion":"FAILURE","startedAt":"2026-01-01T10:00:00Z"},
{"__typename":"CheckRun","name":"test","workflowName":"CI","status":"COMPLETED","conclusion":"SUCCESS","startedAt":"2026-01-01T11:00:00Z"},
{"__typename":"CheckRun","name":"test","workflowName":"Other","status":"COMPLETED","conclusion":"SUCCESS","startedAt":"2026-01-01T09:00:00Z"}]}]`
	pr, _ := ReadPR(context.Background(), canned(js, nil, nil), "/d", "b")
	if st, _ := ClassifyChecks(pr.Checks); st != CIGreen || len(pr.Checks) != 2 {
		t.Fatalf("state %v checks %+v", st, pr.Checks)
	}
	// Order independent: the later attempt listed first still wins.
	js = `[{"number":1,"state":"OPEN","statusCheckRollup":[
{"__typename":"CheckRun","name":"test","workflowName":"CI","status":"COMPLETED","conclusion":"SUCCESS","startedAt":"2026-01-01T11:00:00Z"},
{"__typename":"CheckRun","name":"test","workflowName":"CI","status":"COMPLETED","conclusion":"FAILURE","startedAt":"2026-01-01T10:00:00Z"}]}]`
	pr, _ = ReadPR(context.Background(), canned(js, nil, nil), "/d", "b")
	if st, _ := ClassifyChecks(pr.Checks); st != CIGreen {
		t.Fatalf("state %v", st)
	}
}

func TestReadPR_FullRollupIsNotGreen(t *testing.T) {
	var sb strings.Builder
	sb.WriteString(`[{"number":1,"state":"OPEN","statusCheckRollup":[`)
	for i := 0; i < 100; i++ {
		if i > 0 {
			sb.WriteString(",")
		}
		fmt.Fprintf(&sb, `{"__typename":"CheckRun","name":"c%d","status":"COMPLETED","conclusion":"SUCCESS"}`, i)
	}
	sb.WriteString(`]}]`)
	pr, _ := ReadPR(context.Background(), canned(sb.String(), nil, nil), "/d", "b")
	if st, _ := ClassifyChecks(pr.Checks); st != CIPending {
		t.Fatalf("state %v", st)
	}
}

func TestClassifyChecks(t *testing.T) {
	ok := Check{Name: "a", Status: "COMPLETED", Conclusion: "SUCCESS"}
	cases := []struct {
		name   string
		in     []Check
		want   CIState
		failed int
	}{
		{"all success", []Check{ok, ok}, CIGreen, 0},
		{"in progress", []Check{ok, {Name: "b", Status: "IN_PROGRESS"}}, CIPending, 0},
		{"failure beats pending", []Check{{Name: "b", Status: "IN_PROGRESS"}, {Name: "c", Status: "COMPLETED", Conclusion: "FAILURE"}}, CIRed, 1},
		{"skipped neutral", []Check{{Status: "COMPLETED", Conclusion: "SKIPPED"}, {Status: "COMPLETED", Conclusion: "NEUTRAL"}}, CIGreen, 0},
		{"timed out", []Check{{Name: "t", Status: "COMPLETED", Conclusion: "TIMED_OUT"}}, CIRed, 1},
		{"unknown conclusion is pending", []Check{{Status: "COMPLETED", Conclusion: "STALE"}}, CIPending, 0},
	}
	for _, c := range cases {
		got, failed := ClassifyChecks(c.in)
		if got != c.want || len(failed) != c.failed {
			t.Errorf("%s: got %v/%d want %v/%d", c.name, got, len(failed), c.want, c.failed)
		}
	}
}

func TestClassifyChecks_EmptyIsNone(t *testing.T) {
	if got, failed := ClassifyChecks(nil); got != CINone || failed != nil {
		t.Fatalf("got %v %v", got, failed)
	}
}

func TestMergePR_Args(t *testing.T) {
	var got []string
	if err := MergePR(context.Background(), canned("", nil, &got), "/d", 12, "abc"); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, " ") != "gh pr merge 12 --merge --match-head-commit abc" {
		t.Fatalf("args: %v", got)
	}
}

func TestCreatePR_ParsesNumber(t *testing.T) {
	var got []string
	n, err := CreatePR(context.Background(), canned("Creating pull request\nhttps://github.com/acme/repo/pull/345\n", nil, &got), "/d", "feat", "main")
	if err != nil || n != 345 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if strings.Join(got, " ") != "gh pr create --head feat --base main --fill" {
		t.Fatalf("args: %v", got)
	}
	n, err = CreatePR(context.Background(), canned("https://github.com/acme/42-tools/pull/345\n", nil, nil), "/d", "f", "m")
	if err != nil || n != 345 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if _, err := CreatePR(context.Background(), canned("https://github.com/acme/repo/pull/12x\n", nil, nil), "/d", "f", "m"); err == nil {
		t.Fatal("non-digit number must be an error")
	}
	if _, err := CreatePR(context.Background(), canned("done\n", nil, nil), "/d", "f", "m"); err == nil {
		t.Fatal("no URL must be an error")
	}
}

func TestReadyPR_Args(t *testing.T) {
	var got []string
	if err := ReadyPR(context.Background(), canned("", nil, &got), "/d", 7); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, " ") != "gh pr ready 7" {
		t.Fatalf("args: %v", got)
	}
}

func TestFetchRef_Args(t *testing.T) {
	var got []string
	if err := FetchRef(context.Background(), canned("", nil, &got), "/d", "feat"); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, " ") != "git fetch origin +refs/heads/feat:refs/remotes/origin/feat" {
		t.Fatalf("args: %v", got)
	}
}

func TestIsAncestor_ExitOneIsFalse(t *testing.T) {
	ctx := context.Background()
	if ok, err := IsAncestor(ctx, canned("", nil, nil), "/d", "a", "b"); !ok || err != nil {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if ok, err := IsAncestor(ctx, canned("", exitErr{1}, nil), "/d", "a", "b"); ok || err != nil {
		t.Fatalf("exit 1: ok=%v err=%v", ok, err)
	}
	if _, err := IsAncestor(ctx, canned("", exitErr{128}, nil), "/d", "a", "b"); err == nil {
		t.Fatal("exit 128 must be an error")
	}
	if _, err := IsAncestor(ctx, canned("", errors.New("boom"), nil), "/d", "a", "b"); err == nil {
		t.Fatal("other errors must surface")
	}
}

func TestDefaultBranch(t *testing.T) {
	var got []string
	b, err := DefaultBranch(context.Background(), canned("main\n", nil, &got), "/d")
	if err != nil || b != "main" {
		t.Fatalf("b=%q err=%v", b, err)
	}
	if strings.Join(got, " ") != "gh api repos/{owner}/{repo} --jq .default_branch" {
		t.Fatalf("args: %v", got)
	}
	if _, err := DefaultBranch(context.Background(), canned("a b", nil, nil), "/d"); err == nil {
		t.Fatal("garbage must be an error")
	}
}
