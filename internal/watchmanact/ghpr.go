package watchmanact

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"watchtower/internal/fsutil"
	"watchtower/internal/logredact"
)

// RunFunc is TwinDeps.Run's type: run name args… in dir, return stdout.
type RunFunc = func(ctx context.Context, dir, name string, args ...string) ([]byte, error)

// PRInfo is the part of a pull request the merge step reads.
type PRInfo struct {
	Number    int
	State     string // OPEN, MERGED, CLOSED
	IsDraft   bool
	BaseRef   string
	HeadOID   string
	Mergeable string // MERGEABLE, CONFLICTING, UNKNOWN
	URL       string
	Title     string
	Checks    []Check
	// EndedAt is when a MERGED or CLOSED PR was merged or closed (RFC 3339,
	// "" when open or unknown).
	EndedAt string
	Fork    bool // its head is in another repository than its base
	// Truncated: the list of checks may be cut; the last of Checks says so.
	Truncated bool
}

// Check is one entry of a PR's status rollup. A StatusContext carries its
// state in Conclusion with Status COMPLETED.
type Check struct {
	Name, Status, Conclusion, URL string
}

// CIState is the verdict over a PR's checks.
type CIState int

const (
	CIGreen CIState = iota
	CIPending
	CIRed
	CINone
)

type rollupEntry struct {
	TypeName     string `json:"__typename"`
	Name         string `json:"name"`
	WorkflowName string `json:"workflowName"`
	Status       string `json:"status"`
	Conclusion   string `json:"conclusion"`
	DetailsURL   string `json:"detailsUrl"`
	StartedAt    string `json:"startedAt"`
	CompletedAt  string `json:"completedAt"`
	Context      string `json:"context"`
	State        string `json:"state"`
	TargetURL    string `json:"targetUrl"`
}

// rollupLimit is how many contexts gh returns for a PR; a rollup of exactly
// that many may be cut short.
const rollupLimit = 100

type prRaw struct {
	Number            int           `json:"number"`
	State             string        `json:"state"`
	IsDraft           bool          `json:"isDraft"`
	BaseRef           string        `json:"baseRefName"`
	HeadOID           string        `json:"headRefOid"`
	Mergeable         string        `json:"mergeable"`
	URL               string        `json:"url"`
	Title             string        `json:"title"`
	CreatedAt         string        `json:"createdAt"`
	MergedAt          string        `json:"mergedAt"`
	ClosedAt          string        `json:"closedAt"`
	IsCrossRepository bool          `json:"isCrossRepository"`
	Rollup            []rollupEntry `json:"statusCheckRollup"`
}

// prFields is the --json field list of the PR lookups.
const prFields = "number,state,isDraft,baseRefName,headRefOid,mergeable,url,title,createdAt,mergedAt,closedAt,isCrossRepository,statusCheckRollup"

// ReadPR reads the PR whose head is branch in dir (looked up by head, so a
// numeric branch name is not a PR number): the open one if any, else the
// most recently created. PRs from forks are skipped. A branch with no PR is
// nil, nil.
func ReadPR(ctx context.Context, run RunFunc, dir, branch string) (*PRInfo, error) {
	for _, state := range []string{"open", "all"} {
		out, err := run(ctx, dir, "gh", "pr", "list", "--head", branch, "--state", state, "--limit", "100", "--json", prFields)
		if err != nil {
			return nil, fmt.Errorf("reading the PR of %s: %w", branch, err)
		}
		var list []prRaw
		if err := json.Unmarshal(out, &list); err != nil {
			return nil, fmt.Errorf("decoding the PR of %s: %w", branch, err)
		}
		var raw *prRaw
		for i := range list {
			c := &list[i]
			if c.IsCrossRepository {
				continue
			}
			if raw == nil || (c.State == "OPEN" && raw.State != "OPEN") ||
				((c.State == "OPEN") == (raw.State == "OPEN") && c.CreatedAt > raw.CreatedAt) {
				raw = c
			}
		}
		if raw == nil {
			continue
		}
		return raw.info(), nil
	}
	return nil, nil
}

// ReadPRNumber reads PR number n in dir (`gh pr view <n>`): the PR a merge
// call named, whatever branch now points where.
func ReadPRNumber(ctx context.Context, run RunFunc, dir string, n int) (*PRInfo, error) {
	return readPRNumberIn(ctx, run, dir, "", n)
}

// readPRNumberIn is ReadPRNumber in repo ([host/]owner/name); "" is the
// repository of dir.
func readPRNumberIn(ctx context.Context, run RunFunc, dir, repo string, n int) (*PRInfo, error) {
	args := []string{"pr", "view", strconv.Itoa(n)}
	if repo != "" {
		args = append(args, "-R", repo)
	}
	out, err := run(ctx, dir, "gh", append(args, "--json", prFields)...)
	if err != nil {
		return nil, fmt.Errorf("reading PR #%d: %w", n, err)
	}
	var raw prRaw
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, fmt.Errorf("decoding PR #%d: %w", n, err)
	}
	if raw.Number != n {
		return nil, fmt.Errorf("gh answered PR #%d for #%d", raw.Number, n)
	}
	return raw.info(), nil
}

// info maps a gh PR record to PRInfo.
func (raw *prRaw) info() *PRInfo {
	pr := &PRInfo{Number: raw.Number, State: raw.State, IsDraft: raw.IsDraft, BaseRef: raw.BaseRef,
		HeadOID: raw.HeadOID, Mergeable: raw.Mergeable, URL: raw.URL, Title: raw.Title, Checks: latestChecks(raw.Rollup), Fork: raw.IsCrossRepository}
	switch raw.State {
	case "MERGED":
		pr.EndedAt = zeroTime(raw.MergedAt)
	case "CLOSED":
		pr.EndedAt = zeroTime(raw.ClosedAt)
	}
	if len(raw.Rollup) >= rollupLimit {
		// Possibly truncated: fail closed so it never reads green.
		pr.Truncated = true
		pr.Checks = append(pr.Checks, Check{Name: "(checks list may be truncated)", Status: "PENDING"})
	}
	return pr
}

// latestChecks maps a rollup to Checks. A workflow job keeps only its
// latest attempt within ONE workflow run (workflow name + name + the run id
// in its details URL; an attempt with no timestamp is a queued rerun and
// counts as newest). Two runs of the same workflow — ci.yml on push and on
// pull_request — are separate checks: a green one never hides a red one.
// Checks without a workflow or a readable run id, and status contexts, are
// all kept.
func latestChecks(rollup []rollupEntry) []Check {
	var out []Check
	seen := map[string]int{} // key -> index in out
	stamp := map[string]string{}
	for _, e := range rollup {
		if e.TypeName == "StatusContext" {
			out = append(out, Check{Name: e.Context, Status: "COMPLETED", Conclusion: e.State, URL: e.TargetURL})
			continue
		}
		c := Check{Name: e.Name, Status: e.Status, Conclusion: e.Conclusion, URL: e.DetailsURL}
		runID := workflowRunID(e.DetailsURL)
		if e.WorkflowName == "" || runID == "" {
			out = append(out, c)
			continue
		}
		key := e.WorkflowName + "\x00" + e.Name + "\x00" + runID
		ts := zeroTime(e.StartedAt)
		if ts == "" {
			ts = zeroTime(e.CompletedAt)
		}
		i, ok := seen[key]
		if !ok {
			seen[key], stamp[key] = len(out), ts
			out = append(out, c)
			continue
		}
		// An untimestamped entry is newest; two of them: the later listed.
		if stamp[key] != "" && (ts == "" || ts >= stamp[key]) || stamp[key] == "" && ts == "" {
			out[i], stamp[key] = c, ts
		}
	}
	return out
}

// workflowRunID is the Actions run id in a check's details URL
// (…/actions/runs/<id>/job/<job>), or "" when the URL has none.
func workflowRunID(detailsURL string) string {
	const marker = "/actions/runs/"
	i := strings.Index(detailsURL, marker)
	if i < 0 {
		return ""
	}
	rest := detailsURL[i+len(marker):]
	n := 0
	for n < len(rest) && rest[n] >= '0' && rest[n] <= '9' {
		n++
	}
	return rest[:n]
}

// ClassifyChecks folds checks into one state and returns the failed ones.
// Green: every check COMPLETED with SUCCESS/SKIPPED/NEUTRAL. Red: any
// FAILURE/CANCELLED/TIMED_OUT/ACTION_REQUIRED/ERROR (it beats pending).
// Anything else is pending. No checks at all is CINone.
func ClassifyChecks(cs []Check) (CIState, []Check) {
	if len(cs) == 0 {
		return CINone, nil
	}
	var failed []Check
	pending := false
	for _, c := range cs {
		if !strings.EqualFold(c.Status, "COMPLETED") {
			pending = true
			continue
		}
		switch strings.ToUpper(c.Conclusion) {
		case "SUCCESS", "SKIPPED", "NEUTRAL":
		case "FAILURE", "CANCELLED", "TIMED_OUT", "ACTION_REQUIRED", "ERROR":
			failed = append(failed, c)
		default:
			pending = true
		}
	}
	switch {
	case len(failed) > 0:
		return CIRed, failed
	case pending:
		return CIPending, nil
	}
	return CIGreen, nil
}

// MergePR merges the PR with a merge commit, only if its head is still head.
func MergePR(ctx context.Context, run RunFunc, dir string, number int, head string) error {
	if _, err := run(ctx, dir, "gh", "pr", "merge", strconv.Itoa(number), "--merge", "--match-head-commit", head); err != nil {
		return fmt.Errorf("merging PR %d: %w", number, err)
	}
	return nil
}

// CreatePR opens a PR from head into base with an explicit title and body
// (never --fill: that reads local history under head's name, which an
// origin-only branch does not have) and returns its number.
func CreatePR(ctx context.Context, run RunFunc, dir, head, base, title, body string) (int, error) {
	// The body goes through a file: one argv entry is capped (128 KiB on
	// Linux) below what 65 536 multibyte runes need.
	f, err := os.CreateTemp("", fsutil.PRBodyTempPrefix+"*") // mode 0600
	if err != nil {
		return 0, fmt.Errorf("creating the PR of %s: %w", head, err)
	}
	// gh runs in dir: a relative TMPDIR would point somewhere else there.
	path, err := filepath.Abs(f.Name())
	if err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return 0, fmt.Errorf("creating the PR of %s: %w", head, err)
	}
	defer os.Remove(path)
	_, werr := f.WriteString(body)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return 0, fmt.Errorf("writing the PR body of %s: %w", head, werr)
	}
	out, err := run(ctx, dir, "gh", "pr", "create", "--head", head, "--base", base, "--title="+title, "--body-file", path)
	if err != nil {
		return 0, fmt.Errorf("creating the PR of %s: %w", head, err)
	}
	// The PR URL is the last line gh prints; its last path segment is the number.
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	url := strings.TrimRight(strings.TrimSpace(lines[len(lines)-1]), "/")
	n, err := strconv.Atoi(url[strings.LastIndex(url, "/")+1:])
	if err != nil || n <= 0 || !strings.Contains(url, "/pull/") {
		return 0, errors.New("gh pr create printed no PR URL")
	}
	return n, nil
}

// RemoteBranchHead reads the commit branch points at on GitHub, in the
// repository gh resolves for dir (the one a PR is opened against), through
// gh's own authentication. ok is false when GitHub has no such branch (HTTP
// 404); any other failure is an error.
func RemoteBranchHead(ctx context.Context, run RunFunc, dir, branch string) (sha string, ok bool, err error) {
	segs := strings.Split(branch, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	out, err := run(ctx, dir, "gh", "api", "repos/{owner}/{repo}/git/ref/heads/"+strings.Join(segs, "/"), "--jq", ".object.sha")
	if err != nil {
		if strings.Contains(commandOutput(err), "HTTP 404") {
			return "", false, nil
		}
		return "", false, fmt.Errorf("reading %s on GitHub: %w", branch, err)
	}
	sha = strings.TrimSpace(string(out))
	if sha == "" || strings.ContainsAny(sha, " \n") {
		return "", false, fmt.Errorf("gh answered no commit for %s", branch)
	}
	return sha, true, nil
}

// CommitMessage reads commit sha's message on GitHub (the commit need not be
// in the local repository).
func CommitMessage(ctx context.Context, run RunFunc, dir, sha string) (string, error) {
	out, err := run(ctx, dir, "gh", "api", "repos/{owner}/{repo}/git/commits/"+url.PathEscape(sha), "--jq", ".message")
	if err != nil {
		return "", fmt.Errorf("reading the message of %s: %w", sha, err)
	}
	return strings.TrimSpace(string(out)), nil
}

// GitHub's limits on a PR's text: the title and body in characters.
const (
	prTitleMax = 256
	prBodyMax  = 65536
)

// PRText is the title and body of a PR opened for commit message msg: its
// subject and the rest, the branch name when the subject is empty, each cut
// to GitHub's limit on a rune boundary.
func PRText(msg, branch string) (title, body string) {
	title, body, _ = strings.Cut(strings.TrimSpace(msg), "\n")
	title = strings.TrimSpace(title)
	if title == "" {
		title = branch
	}
	if r := []rune(title); len(r) > prTitleMax {
		title = string(r[:prTitleMax])
	}
	body = strings.TrimSpace(body)
	if r := []rune(body); len(r) > prBodyMax {
		body = string(r[:prBodyMax])
	}
	return title, body
}

// commandOutput is what a failed command said: its stderr when it exited
// non-zero with some, else the error's text.
func commandOutput(err error) string {
	var ee *exec.ExitError
	if errors.As(err, &ee) && len(bytes.TrimSpace(ee.Stderr)) > 0 {
		return string(ee.Stderr)
	}
	return logredact.Full(err)
}

// ReadyPR takes a PR out of draft.
func ReadyPR(ctx context.Context, run RunFunc, dir string, number int) error {
	if _, err := run(ctx, dir, "gh", "pr", "ready", strconv.Itoa(number)); err != nil {
		return fmt.Errorf("marking PR %d ready: %w", number, err)
	}
	return nil
}

// IsAncestor reports whether commit is an ancestor of ref (exit 1 is false,
// any other failure an error).
func IsAncestor(ctx context.Context, run RunFunc, dir, commit, ref string) (bool, error) {
	_, err := run(ctx, dir, "git", "merge-base", "--is-ancestor", commit, ref)
	if err == nil {
		return true, nil
	}
	var ec interface{ ExitCode() int }
	if errors.As(err, &ec) && ec.ExitCode() == 1 {
		return false, nil
	}
	return false, fmt.Errorf("checking %s against %s: %w", commit, ref, err)
}

// DefaultBranch reads the repository's default branch.
func DefaultBranch(ctx context.Context, run RunFunc, dir string) (string, error) {
	out, err := run(ctx, dir, "gh", "api", "repos/{owner}/{repo}", "--jq", ".default_branch")
	if err != nil {
		return "", fmt.Errorf("reading the default branch: %w", err)
	}
	def := strings.TrimSpace(string(out))
	if def == "" || strings.ContainsAny(def, " \n") {
		return "", errors.New("gh answered something that is not a branch name")
	}
	return def, nil
}

// zeroTime maps gh's serialised unset timestamp to "".
func zeroTime(ts string) string {
	if strings.HasPrefix(ts, "0001-01-01") {
		return ""
	}
	return ts
}
