package watchmanact

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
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
	if strings.Join(got, " ") != "gh pr list --head feat --state open --limit 100 --json "+prFields {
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

// seqRun answers successive calls from outs and records every argv.
func seqRun(outs []string, calls *[][]string) RunFunc {
	i := 0
	return func(_ context.Context, _ string, name string, args ...string) ([]byte, error) {
		*calls = append(*calls, append([]string{name}, args...))
		o := outs[i]
		if i < len(outs)-1 {
			i++
		}
		return []byte(o), nil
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

func TestReadPR_OpenFirstThenAllNewest(t *testing.T) {
	var calls [][]string
	open := `[{"number":2,"state":"OPEN","createdAt":"2026-01-01T00:00:00Z"}]`
	pr, _ := ReadPR(context.Background(), seqRun([]string{open}, &calls), "/d", "b")
	if pr == nil || pr.Number != 2 || len(calls) != 1 || calls[0][6] != "open" {
		t.Fatalf("pr=%+v calls=%v", pr, calls)
	}
	calls = nil
	all := `[{"number":1,"state":"MERGED","createdAt":"2026-01-03T00:00:00Z"},{"number":3,"state":"CLOSED","createdAt":"2026-01-05T00:00:00Z"}]`
	pr, _ = ReadPR(context.Background(), seqRun([]string{"[]", all}, &calls), "/d", "b")
	_ = pr
	mixed := `[{"number":5,"state":"CLOSED","createdAt":"2026-03-01T00:00:00Z"},{"number":6,"state":"OPEN","createdAt":"2026-01-01T00:00:00Z"}]`
	if p, _ := ReadPR(context.Background(), seqRun([]string{"[]", mixed}, &[][]string{}), "/d", "b"); p == nil || p.Number != 6 {
		t.Fatalf("open must win in the all fallback: %+v", p)
	}
	calls = nil
	pr, _ = ReadPR(context.Background(), seqRun([]string{"[]", all}, &calls), "/d", "b")
	if pr == nil || pr.Number != 3 || len(calls) != 2 || calls[0][6] != "open" || calls[1][6] != "all" {
		t.Fatalf("pr=%+v calls=%v", pr, calls)
	}
}

func TestReadPR_ForkPRSkipped(t *testing.T) {
	var calls [][]string
	open := `[{"number":9,"state":"OPEN","isCrossRepository":true,"createdAt":"2026-02-01T00:00:00Z"}]`
	all := `[{"number":9,"state":"OPEN","isCrossRepository":true,"createdAt":"2026-02-01T00:00:00Z"},{"number":4,"state":"CLOSED","createdAt":"2026-01-01T00:00:00Z"}]`
	pr, _ := ReadPR(context.Background(), seqRun([]string{open, all}, &calls), "/d", "b")
	if pr == nil || pr.Number != 4 {
		t.Fatalf("want own #4: %+v", pr)
	}
}

func rollupPR(entries ...string) string {
	return `[{"number":1,"state":"OPEN","statusCheckRollup":[` + strings.Join(entries, ",") + `]}]`
}

func run(wf, name, status, concl, started string) string {
	return runIn("7", wf, name, status, concl, started)
}

// runIn is a check of workflow run id (its details URL names the run).
func runIn(id, wf, name, status, concl, started string) string {
	url := "https://github.com/acme/repo/actions/runs/" + id + "/job/" + id + started
	return fmt.Sprintf(`{"__typename":"CheckRun","name":%q,"workflowName":%q,"status":%q,"conclusion":%q,"startedAt":%q,"detailsUrl":%q}`, name, wf, status, concl, started, url)
}

// ci.yml runs on push AND pull_request: two runs of the same workflow with
// the same job names. A green run of one trigger must never hide a red run
// of the other (WATCHMAN-01).
func TestReadPR_OtherTriggerRunDoesNotHideRed(t *testing.T) {
	push := func(c string, at string) string { return runIn("100", "CI", "test", "COMPLETED", c, at) }
	pull := func(c string, at string) string { return runIn("200", "CI", "test", "COMPLETED", c, at) }
	for _, order := range [][]string{
		{push("SUCCESS", "2026-01-01T11:00:00Z"), pull("FAILURE", "2026-01-01T10:00:00Z")},
		{pull("FAILURE", "2026-01-01T10:00:00Z"), push("SUCCESS", "2026-01-01T11:00:00Z")},
		{push("FAILURE", "2026-01-01T10:00:00Z"), pull("SUCCESS", "2026-01-01T11:00:00Z")},
		{pull("SUCCESS", "2026-01-01T11:00:00Z"), push("FAILURE", "2026-01-01T10:00:00Z")},
	} {
		pr, _ := ReadPR(context.Background(), canned(rollupPR(order...), nil, nil), "/d", "b")
		if st, f := ClassifyChecks(pr.Checks); st != CIRed || len(f) != 1 {
			t.Fatalf("state %v checks %+v", st, pr.Checks)
		}
	}
}

func TestReadPR_NoRunIDIsNotCollapsed(t *testing.T) {
	bare := func(c, at string) string {
		return fmt.Sprintf(`{"__typename":"CheckRun","name":"test","workflowName":"CI","status":"COMPLETED","conclusion":%q,"startedAt":%q}`, c, at)
	}
	js := rollupPR(bare("FAILURE", "2026-01-01T10:00:00Z"), bare("SUCCESS", "2026-01-01T11:00:00Z"))
	pr, _ := ReadPR(context.Background(), canned(js, nil, nil), "/d", "b")
	if st, _ := ClassifyChecks(pr.Checks); st != CIRed {
		t.Fatalf("state %v", st)
	}
}

func TestReadPR_RerunSupersedesFailedAttempt(t *testing.T) {
	for _, order := range [][]string{
		{run("CI", "test", "COMPLETED", "FAILURE", "2026-01-01T10:00:00Z"), run("CI", "test", "COMPLETED", "SUCCESS", "2026-01-01T11:00:00Z"), run("Other", "test", "COMPLETED", "SUCCESS", "2026-01-01T09:00:00Z")},
		{run("CI", "test", "COMPLETED", "SUCCESS", "2026-01-01T11:00:00Z"), run("CI", "test", "COMPLETED", "FAILURE", "2026-01-01T10:00:00Z")},
	} {
		pr, _ := ReadPR(context.Background(), canned(rollupPR(order...), nil, nil), "/d", "b")
		if st, _ := ClassifyChecks(pr.Checks); st != CIGreen {
			t.Fatalf("state %v checks %+v", st, pr.Checks)
		}
	}
}

func TestReadPR_SameNameDifferentWorkflowsKept(t *testing.T) {
	js := rollupPR(run("Other", "test", "COMPLETED", "FAILURE", "2026-01-01T10:00:00Z"), run("CI", "test", "COMPLETED", "SUCCESS", "2026-01-01T11:00:00Z"))
	pr, _ := ReadPR(context.Background(), canned(js, nil, nil), "/d", "b")
	if st, f := ClassifyChecks(pr.Checks); st != CIRed || len(f) != 1 {
		t.Fatalf("state %v", st)
	}
}

func TestReadPR_NoWorkflowChecksAreNotCollapsed(t *testing.T) {
	js := rollupPR(run("", "lint", "COMPLETED", "FAILURE", "2026-01-01T10:00:00Z"), run("", "lint", "COMPLETED", "SUCCESS", "2026-01-01T11:00:00Z"))
	pr, _ := ReadPR(context.Background(), canned(js, nil, nil), "/d", "b")
	if st, _ := ClassifyChecks(pr.Checks); st != CIRed {
		t.Fatalf("state %v", st)
	}
}

func TestReadPR_QueuedRerunIsPending(t *testing.T) {
	failed := run("CI", "test", "COMPLETED", "FAILURE", "2026-01-01T10:00:00Z")
	passed := run("CI", "test", "COMPLETED", "SUCCESS", "2026-01-01T11:00:00Z")
	queued := run("CI", "test", "QUEUED", "", "")
	zero := run("CI", "test", "QUEUED", "", "0001-01-01T00:00:00Z")
	for _, order := range [][]string{{failed, passed, queued}, {queued, failed, passed}, {failed, passed, zero}, {zero, failed, passed}} {
		pr, _ := ReadPR(context.Background(), canned(rollupPR(order...), nil, nil), "/d", "b")
		if st, _ := ClassifyChecks(pr.Checks); st != CIPending {
			t.Fatalf("state %v checks %+v", st, pr.Checks)
		}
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
	n, err := CreatePR(context.Background(), canned("Creating pull request\nhttps://github.com/acme/repo/pull/345\n", nil, &got), "/d", "feat", "main", "-t", "")
	if err != nil || n != 345 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if strings.Join(got, " ") != "gh pr create --head feat --base main --title=-t --body-file "+got[len(got)-1] {
		t.Fatalf("args: %v", got)
	}
	n, err = CreatePR(context.Background(), canned("https://github.com/acme/42-tools/pull/345\n", nil, nil), "/d", "f", "m", "t", "b")
	if err != nil || n != 345 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if _, err := CreatePR(context.Background(), canned("https://github.com/acme/repo/pull/12x\n", nil, nil), "/d", "f", "m", "t", "b"); err == nil {
		t.Fatal("non-digit number must be an error")
	}
	if _, err := CreatePR(context.Background(), canned("done\n", nil, nil), "/d", "f", "m", "t", "b"); err == nil {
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

// The branch is read on GitHub by its escaped exact ref; 404 is "not there",
// anything else an error.
func TestRemoteBranchHead(t *testing.T) {
	var got []string
	sha, ok, err := RemoteBranchHead(context.Background(), canned("abc\n", nil, &got), "/d", "feature/a#b")
	if err != nil || !ok || sha != "abc" {
		t.Fatalf("sha=%q ok=%v err=%v", sha, ok, err)
	}
	if strings.Join(got, " ") != "gh api repos/{owner}/{repo}/git/ref/heads/feature/a%23b --jq .object.sha" {
		t.Fatalf("args: %v", got)
	}
	notFound := &exec.ExitError{Stderr: []byte("gh: Not Found (HTTP 404)\n")}
	if _, ok, err := RemoteBranchHead(context.Background(), canned("", notFound, nil), "/d", "x"); ok || err != nil {
		t.Fatalf("404: ok=%v err=%v", ok, err)
	}
	down := &exec.ExitError{Stderr: []byte("error connecting to api.github.com\n")}
	if _, ok, err := RemoteBranchHead(context.Background(), canned("", down, nil), "/d", "x"); ok || err == nil {
		t.Fatalf("network: ok=%v err=%v", ok, err)
	}
}

func TestPRText_BodyCappedByRunes(t *testing.T) {
	_, body := PRText("s\n"+strings.Repeat("a", 65537), "task/x")
	if n := utf8.RuneCountInString(body); n != 65536 || !utf8.ValidString(body) {
		t.Fatalf("body has %d runes (valid=%v), want 65536", n, utf8.ValidString(body))
	}
}

// The --body-file path is absolute even when TMPDIR is relative (gh runs in
// the checkout, not here).
func TestCreatePR_BodyFilePathIsAbsolute(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	if err := os.Mkdir("rel-tmp", 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", "rel-tmp")
	var got []string
	if _, err := CreatePR(context.Background(), canned("https://github.com/acme/repo/pull/7\n", nil, &got), "/d", "f", "m", "t", "b"); err != nil {
		t.Fatal(err)
	}
	if p := got[len(got)-1]; !filepath.IsAbs(p) {
		t.Fatalf("--body-file %q is not absolute", p)
	}
}

// The body travels in a 0600 file, not in argv, and the file is gone after
// the call, whether gh succeeded or not.
func TestCreatePR_BodyThroughFile(t *testing.T) {
	body := strings.Repeat("я", 65536)
	for _, failure := range []error{nil, errors.New("gh failed")} {
		var args []string
		var path, content string
		var mode os.FileMode
		run := func(_ context.Context, _ string, name string, a ...string) ([]byte, error) {
			args = append([]string{name}, a...)
			for i, x := range a {
				if x == "--body-file" {
					path = a[i+1]
					b, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					content = string(b)
					st, _ := os.Stat(path)
					mode = st.Mode().Perm()
				}
			}
			return []byte("https://github.com/acme/repo/pull/7\n"), failure
		}
		_, err := CreatePR(context.Background(), run, "/d", "feat", "main", "t", body)
		if (err != nil) != (failure != nil) {
			t.Fatalf("err = %v, failure %v", err, failure)
		}
		if path == "" || content != body || mode != 0o600 {
			t.Fatalf("file %q: body ok=%v mode %v", path, content == body, mode)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("the body file was left behind: %v", err)
		}
		for _, a := range args {
			if strings.Contains(a, "яяя") || strings.HasPrefix(a, "--body=") {
				t.Fatalf("the body is in argv: %.40q", a)
			}
		}
	}
}

func TestPRText(t *testing.T) {
	for _, c := range []struct{ msg, title, body string }{
		{"Add export\n\nExports the board.\n", "Add export", "Exports the board."},
		{"Subject only", "Subject only", ""},
		{"  \n", "task/x", ""},
		{strings.Repeat("é", 300), strings.Repeat("é", 256), ""},
		{"s\n" + strings.Repeat("a", 65535) + "é", "s", strings.Repeat("a", 65535) + "é"},
		{"s\n" + strings.Repeat("я", 65537), "s", strings.Repeat("я", 65536)},
		{"s\n" + strings.Repeat("b", 70000), "s", strings.Repeat("b", 65536)},
	} {
		title, body := PRText(c.msg, "task/x")
		if title != c.title || body != c.body {
			t.Fatalf("PRText(%.40q…) = %.40q…, %.40q… (len %d, %d)", c.msg, title, body, len(title), len(body))
		}
		if !utf8.ValidString(title) || !utf8.ValidString(body) {
			t.Fatalf("PRText(%.40q…) split a rune", c.msg)
		}
	}
}

// Only GitHub's explicit refusal of a merge reads as refused.
func TestMergeRefused(t *testing.T) {
	for msg, want := range map[string]bool{
		"X Pull request #7 is not mergeable: the base branch policy prohibits the merge.":               true,
		"GraphQL: Required status check \"test\" is expected. (mergePullRequest)":                       true,
		"GraphQL: Head branch was modified. Review and try the merge again.":                            true,
		"GraphQL: Repository rule violations found":                                                     true,
		"error connecting to api.github.com":                                                            false,
		"HTTP 502: Bad Gateway":                                                                         false,
		"context deadline exceeded":                                                                     false,
		"GraphQL: Resource not accessible by integration (mergePullRequest)":                            true,
		"HTTP 403: Must have admin rights to Repository.":                                               true,
		"GraphQL: viewer is not authorized to merge this pull request":                                  true,
		"HTTP 503: Service Unavailable":                                                                 false,
		"read tcp: connection reset by peer":                                                            false,
		"Post \"https://api.github.com/graphql\": net/http: request canceled (Client.Timeout exceeded)": false,
	} {
		if got := mergeRefused(&exec.ExitError{Stderr: []byte(msg)}); got != want {
			t.Fatalf("mergeRefused(%q) = %v", msg, got)
		}
	}
}
