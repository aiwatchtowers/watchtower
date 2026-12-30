package watchmanact

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"watchtower/internal/db"
	"watchtower/internal/logredact"
	"watchtower/internal/watchman"
	"watchtower/internal/watchmangoal"
)

// What the judge sees, and the check of every reference it gives back.

const (
	judgeFoldersMax  = 4
	judgeBranchesMax = 30
	judgeLogMax      = 60 // commits per git log
	judgeCommitsMax  = 150
	judgeMergesMax   = 10
	judgeStatMax     = 1200
	judgeSessionsMax = 12
	judgeFeedLines   = 6
	judgeReportMax   = 3000
	judgeRoundsMax   = 12
	judgeCommentsMax = 15
	judgeTasksMax    = 200
	judgeTextMax     = 400
)

// judgeInput is the JSON the model reads (prompts.WatchmanGoalJudge names its
// fields).
type judgeInput struct {
	Goal     string           `json:"goal"`
	Criteria []judgeCriterion `json:"criteria"`
	Tasks    []judgeTask      `json:"tasks"`
	Commits  []judgeCommit    `json:"commits"`
	Tests    []judgeTest      `json:"tests"`
	Reviews  []judgeReview    `json:"reviews"`
	Reports  []string         `json:"reports"`
}

type judgeCriterion struct {
	ID   int64  `json:"id"`
	Text string `json:"text"`
}

type judgeTask struct {
	ID     int    `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status"`
}

type judgeCommit struct {
	Hash    string `json:"hash"`
	Date    string `json:"date"`
	Subject string `json:"subject"`
	Stat    string `json:"stat"`
}

type judgeTest struct {
	At      string `json:"at"`
	Dir     string `json:"dir"`
	Command string `json:"command"`
	Output  string `json:"output"`
}

type judgeReview struct {
	ID       int64    `json:"id"`
	Outcome  string   `json:"outcome"`
	Branch   string   `json:"branch"`
	Comments []string `json:"comments"`
}

// judgeFacts is the input and what a reference is looked up in.
type judgeFacts struct {
	input    judgeInput
	hashes   []string
	dirs     []string         // the goal's workbench folders
	runs     []currentRun     // those that count (currentRuns), oldest first
	reviewed map[int64]string // in_review tasks whose review converged
	places   []judgePlace
}

// judgePlace is one repository of the goal and the commits its files are
// looked up at.
type judgePlace struct {
	dir  string
	tips []string
}

// gather reads the judge's input. A repository that cannot be read fails the
// run: judging without it would reopen criteria that are met.
func (r *judgeRun) gather(ctx context.Context, plan planState) (*judgeFacts, error) {
	f := &judgeFacts{reviewed: plan.converged}
	f.input = judgeInput{Goal: watchman.Redact(r.goal.Goal), Tasks: []judgeTask{}, Commits: []judgeCommit{}, Tests: []judgeTest{}, Reviews: []judgeReview{}, Reports: []string{}}
	for _, c := range r.goal.Criteria {
		f.input.Criteria = append(f.input.Criteria, judgeCriterion{ID: c.ID, Text: watchman.Redact(c.Text)})
	}
	for _, tg := range plan.tasks[:min(len(plan.tasks), judgeTasksMax)] {
		f.input.Tasks = append(f.input.Tasks, judgeTask{ID: tg.ID, Title: watchman.OneLine(tg.Text, judgeTextMax), Status: tg.Status})
	}
	if err := r.gatherCommits(ctx, f, plan); err != nil {
		return nil, err
	}
	if err := r.gatherReviews(ctx, f); err != nil {
		return nil, err
	}
	return f, r.gatherSessions(ctx, f, plan)
}

func (r *judgeRun) gatherReviews(ctx context.Context, f *judgeFacts) error {
	rounds, err := r.DB.WatchmanGoalRounds(ctx, r.goal.TargetID, judgeRoundsMax)
	if err != nil {
		return err
	}
	for _, rd := range rounds {
		comments, err := r.DB.ReviewRoundComments(rd.ID)
		if err != nil {
			return err
		}
		v := judgeReview{ID: rd.ID, Outcome: rd.Outcome, Branch: rd.Branch, Comments: []string{}}
		for _, c := range comments[:min(len(comments), judgeCommentsMax)] {
			v.Comments = append(v.Comments, watchman.OneLine(c.Body, judgeTextMax))
		}
		f.input.Reviews = append(f.input.Reviews, v)
	}
	return nil
}

// gatherSessions reads the agents' own words and test output. Words that
// cannot be read are logged and left out; without the test output the goal is
// not judged.
func (r *judgeRun) gatherSessions(ctx context.Context, f *judgeFacts, plan planState) error {
	for _, s := range plan.sessions {
		text := s.FinishSummary
		if strings.TrimSpace(text) == "" && r.Feed != nil {
			lines, err := r.Feed(ctx, s.ID, judgeFeedLines)
			if err != nil {
				log.Printf("watchman judge: reading session %d: %v", s.ID, hidePaths(err))
			}
			text = strings.Join(lines, "\n")
		}
		if text = strings.TrimSpace(text); text != "" {
			f.input.Reports = append(f.input.Reports, watchman.Clip(watchman.Redact(text), judgeReportMax))
		}
	}
	if r.TestOutput != nil && len(plan.workers) > 0 {
		// All the sessions: any of them may have edited after a run.
		var ids []int64
		for _, s := range plan.workers {
			ids = append(ids, s.ID)
		}
		out, err := r.TestOutput(ctx, ids)
		if err != nil {
			return fmt.Errorf("reading the test output of target %d: %w", r.goal.TargetID, err)
		}
		if len(out.Runs) > 0 {
			f.runs = currentRuns(out, r.checkouts(ctx, f.dirs, plan.workers))
		}
		f.input.Tests = shownRuns(f.runs)
	}
	return ctx.Err()
}

// goalFolder is the checkout a target's work lives in.
func goalFolder(ctx context.Context, d *db.DB, workbenchID int64, folder sql.NullInt64) (string, error) {
	return (&Twin{d: TwinDeps{DB: d}}).folderPath(ctx, workbenchID, folder)
}

// gatherCommits reads the goal's commits in each of its repositories: the
// work on the target's and the tasks' branches that is not in the default
// branch, the default branch since the target was made, and the merges
// Watchman made for it.
func (r *judgeRun) gatherCommits(ctx context.Context, f *judgeFacts, plan planState) error {
	if plan.workbench == 0 {
		return nil
	}
	branches := map[string][]string{}
	var dirs []string
	add := func(folder sql.NullInt64, branch string) error {
		dir, err := goalFolder(ctx, r.DB, plan.workbench, folder)
		if err != nil {
			return err
		}
		if _, ok := branches[dir]; !ok {
			branches[dir] = nil
			dirs = append(dirs, dir)
		}
		if b := strings.TrimSpace(branch); b != "" && !slices.Contains(branches[dir], b) {
			branches[dir] = append(branches[dir], b)
		}
		return nil
	}
	for _, tg := range append([]db.Target{plan.target}, plan.tasks...) {
		if err := add(tg.WorkbenchFolderID, tg.Branch); err != nil {
			return err
		}
	}
	for _, s := range plan.sessions {
		if err := add(s.FolderID, s.Branch); err != nil {
			return err
		}
	}
	f.dirs = dirs
	merges, err := r.DB.WatchmanTargetMerges(ctx, r.goal.TargetID)
	if err != nil {
		return err
	}
	for _, dir := range dirs[:min(len(dirs), judgeFoldersMax)] {
		if _, err := r.Read(ctx, dir, "git", "rev-parse", "--git-dir"); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			log.Printf("watchman judge: target %d: a folder is judged without commits: %v", r.goal.TargetID, err)
			continue
		}
		bs := branches[dir]
		if len(bs) > judgeBranchesMax {
			bs = append(bs[:1:1], bs[len(bs)-judgeBranchesMax+1:]...) // the first is the umbrella
		}
		if err := r.repoCommits(ctx, f, plan, dir, bs, merges); err != nil {
			return err
		}
	}
	return nil
}

func (r *judgeRun) repoCommits(ctx context.Context, f *judgeFacts, plan planState, dir string, branches []string, merges []db.WatchmanItem) error {
	def := r.defaultBranch(ctx, dir)
	if r.Fetch != nil {
		for _, b := range append([]string{def}, branches[:min(len(branches), 1)]...) {
			if b == "" {
				continue
			}
			if err := r.Fetch(ctx, dir, b); err != nil {
				log.Printf("watchman judge: target %d: a fetch failed: %v (the local refs are used)", r.goal.TargetID, err)
			}
		}
	}
	resolve := func(ref string) (string, error) {
		sha, ok, err := optionalRef(ctx, r.Read, dir, ref+"^{commit}")
		if err != nil || !ok {
			return "", err
		}
		return sha, nil
	}
	place := judgePlace{dir: dir}
	main := ""
	if def != "" {
		for _, ref := range []string{"refs/remotes/origin/" + def, "refs/heads/" + def} {
			sha, err := resolve(ref)
			if err != nil {
				return err
			}
			if main = sha; main != "" {
				place.tips = append(place.tips, main)
				break
			}
		}
	}
	var work []string
	for _, b := range branches {
		if b == def {
			continue
		}
		for _, ref := range []string{"refs/heads/" + b, "refs/remotes/origin/" + b} {
			sha, err := resolve(ref)
			if err != nil {
				return err
			}
			if sha != "" && !slices.Contains(place.tips, sha) {
				place.tips = append(place.tips, sha)
				work = append(work, sha)
			}
		}
	}
	f.places = append(f.places, place)
	if len(work) > 0 {
		args := append([]string{"-n", strconv.Itoa(judgeLogMax)}, work...)
		if main != "" {
			args = append(args, "--not", main)
		}
		if err := r.addCommits(ctx, f, dir, args...); err != nil {
			return err
		}
	}
	if err := r.addMerges(ctx, f, plan, dir, merges); err != nil {
		return err
	}
	if main == "" {
		return nil
	}
	args := []string{"-n", strconv.Itoa(judgeLogMax)}
	if since := strings.TrimSpace(plan.target.CreatedAt); since != "" {
		args = append(args, "--since="+since)
	}
	return r.addCommits(ctx, f, dir, append(args, main)...)
}

// defaultBranch is GitHub's default branch, else the one origin/HEAD or a
// local main or master names; "" when there is none of them.
func (r *judgeRun) defaultBranch(ctx context.Context, dir string) string {
	if def, err := DefaultBranch(ctx, r.Run, dir); err == nil {
		return def
	}
	if out, err := r.Read(ctx, dir, "git", "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"); err == nil {
		if def := strings.TrimPrefix(strings.TrimSpace(string(out)), "origin/"); def != "" {
			return def
		}
	}
	for _, b := range []string{"main", "master"} {
		if _, ok, err := optionalRef(ctx, r.Read, dir, "refs/heads/"+b); err == nil && ok {
			return b
		}
	}
	return ""
}

// addMerges adds the merge commits of the goal's newest merges in dir.
func (r *judgeRun) addMerges(ctx context.Context, f *judgeFacts, plan planState, dir string, merges []db.WatchmanItem) error {
	added := 0
	for i := len(merges) - 1; i >= 0 && added < judgeMergesMax; i-- {
		n, ok := mergedPRNumber(merges[i])
		if !ok || merges[i].Outcome != OutcomeMerged {
			continue
		}
		folder, err := goalFolder(ctx, r.DB, plan.workbench, sql.NullInt64{Int64: merges[i].WorkbenchFolderID, Valid: merges[i].WorkbenchFolderID != 0})
		if err != nil || folder != dir {
			continue // another repository, or a folder that left the workbench
		}
		added++
		sha := mergeCommit(ctx, r.Run, dir, n)
		if !hexRe.MatchString(sha) {
			continue
		}
		if _, ok, err := optionalRef(ctx, r.Read, dir, sha+"^{commit}"); err != nil || !ok {
			continue // not fetched
		}
		if err := r.addCommits(ctx, f, dir, "-n", "1", sha); err != nil {
			return err
		}
	}
	return nil
}

// addCommits adds what git log args… lists, each commit once.
func (r *judgeRun) addCommits(ctx context.Context, f *judgeFacts, dir string, args ...string) error {
	out, err := r.Read(ctx, dir, "git", append([]string{"log", "--no-color", "--no-ext-diff", "--no-textconv",
		"--format=%x1e%H%x1f%cI%x1f%s%x1f", "--stat=160", "--diff-merges=first-parent"}, args...)...)
	if err != nil {
		return logredact.Errorf("reading the commits in %s: %w", logredact.Text(dir), err)
	}
	for _, rec := range strings.Split(string(out), "\x1e") {
		parts := strings.SplitN(rec, "\x1f", 4)
		if len(parts) != 4 || !hexRe.MatchString(parts[0]) || slices.Contains(f.hashes, parts[0]) || len(f.hashes) >= judgeCommitsMax {
			continue
		}
		f.hashes = append(f.hashes, parts[0])
		f.input.Commits = append(f.input.Commits, judgeCommit{Hash: parts[0], Date: parts[1], Subject: watchman.OneLine(parts[2], judgeTextMax),
			Stat: watchman.Clip(watchman.Redact(strings.TrimSpace(parts[3])), judgeStatMax)})
	}
	return nil
}

// checkRef looks one reference up and returns it as stored. For a met
// criterion the reference must also speak for it: an approved review, a
// finished task, a test that passed last.
func (r *judgeRun) checkRef(ctx context.Context, f *judgeFacts, e watchmangoal.Evidence, met bool) (string, bool) {
	ref := strings.TrimSpace(e.Ref)
	switch e.Kind {
	case "commit":
		return inLog(strings.ToLower(ref), f.hashes)
	case "test":
		return ref, testEvidence(f.runs, ref, met)
	case "file":
		return r.checkFile(ctx, f, ref)
	case "review":
		for _, v := range f.input.Reviews {
			if strconv.FormatInt(v.ID, 10) == ref {
				return ref, !met || v.Outcome == db.ReviewOutcomeApproved
			}
		}
	case "target":
		for _, tg := range f.input.Tasks {
			if strconv.Itoa(tg.ID) == strings.TrimPrefix(ref, "#") {
				return strconv.Itoa(tg.ID), !met || tg.Status == "done" || f.reviewed[int64(tg.ID)] != ""
			}
		}
	}
	return "", false
}

var lineSuffixRe = regexp.MustCompile(`:\d+(-\d+)?$`)

// checkFile finds path (a ":line" suffix dropped) in one of the goal's
// repositories, at the default branch or a branch of the work.
func (r *judgeRun) checkFile(ctx context.Context, f *judgeFacts, path string) (string, bool) {
	path = strings.TrimPrefix(lineSuffixRe.ReplaceAllString(path, ""), "./")
	if path == "" {
		return "", false
	}
	for _, p := range f.places {
		for _, tip := range p.tips {
			out, err := r.Read(ctx, p.dir, "git", "cat-file", "-t", tip+":"+path)
			if err == nil && strings.TrimSpace(string(out)) == "blob" {
				return path, true
			}
		}
	}
	return "", false
}
