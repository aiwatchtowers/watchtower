package workbenchcheck

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// newFeatureRepo builds main and a feature branch "feature" with one commit
// of its own, and these leaf branches cut from feature:
//
//	wt/merge  — one commit, merged into feature with a merge commit
//	wt/ff     — one commit, merged into feature by a fast-forward
//	wt/squash — two commits, squashed into one commit on feature
//	wt/fresh  — cut from feature's tip, no commits of its own
//	wt/open   — one commit feature lacks
func newFeatureRepo(t *testing.T) string {
	t.Helper()
	gitEnv(t)
	dir := t.TempDir()
	gitRun(t, dir, "init", "-q", "-b", "main")
	commitFile(t, dir, "README.md", "hello\n", "init")
	gitRun(t, dir, "checkout", "-q", "-b", "feature")
	commitFile(t, dir, "feature.txt", "f\n", "feature")

	gitRun(t, dir, "checkout", "-q", "-b", "wt/ff")
	commitFile(t, dir, "ff.txt", "ff\n", "ff")
	gitRun(t, dir, "checkout", "-q", "feature")
	gitRun(t, dir, "merge", "-q", "--ff-only", "wt/ff")

	gitRun(t, dir, "checkout", "-q", "-b", "wt/merge")
	commitFile(t, dir, "m.txt", "m\n", "m")
	gitRun(t, dir, "checkout", "-q", "feature")
	commitFile(t, dir, "feature2.txt", "f2\n", "feature moves on")
	gitRun(t, dir, "merge", "-q", "--no-ff", "-m", "merge m", "wt/merge")

	gitRun(t, dir, "checkout", "-q", "-b", "wt/squash")
	commitFile(t, dir, "s.txt", "s1\n", "s1")
	commitFile(t, dir, "s.txt", "s1\ns2\n", "s2")
	gitRun(t, dir, "checkout", "-q", "feature")
	gitRun(t, dir, "merge", "-q", "--squash", "wt/squash")
	gitRun(t, dir, "commit", "-q", "-m", "squash s")

	gitRun(t, dir, "checkout", "-q", "-b", "wt/open")
	commitFile(t, dir, "o.txt", "o\n", "o")
	gitRun(t, dir, "checkout", "-q", "feature")
	gitRun(t, dir, "branch", "wt/fresh")
	gitRun(t, dir, "checkout", "-q", "main")
	return dir
}

func TestOpenRepositoryAgainst_MergeIntoAFeatureBranch(t *testing.T) {
	dir := newFeatureRepo(t)
	ctx := context.Background()
	repo := OpenRepositoryAgainst(ctx, dir, "feature", nil)
	if len(repo.Notes()) != 0 {
		t.Fatalf("notes %v, want none", repo.Notes())
	}
	for branch, want := range map[string]BranchMerge{
		"wt/merge":  BranchMerged,
		"wt/ff":     BranchMerged,
		"wt/squash": BranchMerged,
		"wt/fresh":  BranchNotMerged, // cut from the base, no work of its own
		"wt/open":   BranchNotMerged,
		"wt/gone":   BranchMissing,
		"feature":   BranchUnknown, // the base itself
		"":          BranchUnknown,
	} {
		if got := repo.BranchMerge(ctx, branch); got != want {
			t.Errorf("%q into feature: %v, want %v", branch, got, want)
		}
	}
	// Against the default branch none of the leaves is merged.
	def := OpenRepository(ctx, dir, nil)
	for _, branch := range []string{"wt/merge", "wt/ff", "wt/squash"} {
		if got := def.BranchMerge(ctx, branch); got != BranchNotMerged {
			t.Errorf("%q into main: %v, want not merged", branch, got)
		}
	}
}

func TestOpenRepositoryAgainst_MissingBaseIsANote(t *testing.T) {
	dir := newFeatureRepo(t)
	ctx := context.Background()
	repo := OpenRepositoryAgainst(ctx, dir, "nope", nil)
	if got := repo.BranchMerge(ctx, "wt/merge"); got != BranchUnknown {
		t.Fatalf("merge into a missing base: %v, want unknown", got)
	}
	if notes := strings.Join(repo.Notes(), "; "); !strings.Contains(notes, "nope") {
		t.Fatalf("notes %q, want the missing base named", notes)
	}
}

func TestOpenRepositoryAgainst_OriginOnlyBase(t *testing.T) {
	dir := newFeatureRepo(t)
	gitRun(t, dir, "update-ref", "refs/remotes/origin/feature", "feature")
	gitRun(t, dir, "branch", "-q", "-D", "feature")
	ctx := context.Background()
	repo := OpenRepositoryAgainst(ctx, dir, "feature", nil)
	if got := repo.BranchMerge(ctx, "wt/merge"); got != BranchMerged {
		t.Fatalf("merge into origin/feature: %v, want merged", got)
	}
}

// A branch left only on origin whose tip the base contains: a fast-forward
// merge and a commit-less push look the same, and BranchMerge says not
// merged; OriginOnlyContained flags the guess.
func TestOpenRepositoryAgainst_OriginOnlyContained(t *testing.T) {
	dir := newFeatureRepo(t)
	gitRun(t, dir, "update-ref", "refs/remotes/origin/wt/ff", "wt/ff")
	gitRun(t, dir, "branch", "-q", "-D", "wt/ff")
	gitRun(t, dir, "update-ref", "refs/remotes/origin/wt/open", "wt/open")
	gitRun(t, dir, "branch", "-q", "-D", "wt/open")
	ctx := context.Background()
	repo := OpenRepositoryAgainst(ctx, dir, "feature", nil)
	if got := repo.BranchMerge(ctx, "wt/ff"); got != BranchNotMerged {
		t.Fatalf("origin-only fast-forward: %v, want not merged (no reflog)", got)
	}
	if !repo.OriginOnlyContained(ctx, "wt/ff") {
		t.Fatal("origin-only contained tip not flagged")
	}
	if repo.OriginOnlyContained(ctx, "wt/open") || repo.OriginOnlyContained(ctx, "wt/merge") ||
		repo.OriginOnlyContained(ctx, "feature") {
		t.Fatal("flagged a tip with own work, a local branch or the base")
	}
}

// stubGit runs git for real except for the subcommands in answers, which
// return the given output (err nil) or fail (err set).
func stubGit(answers map[string]struct {
	out string
	err error
}) Runner {
	return func(ctx context.Context, dir string, stdin []byte, name string, args ...string) ([]byte, int, error) {
		if name == "git" && len(args) > 0 {
			if a, ok := answers[args[0]]; ok {
				if a.err != nil {
					return nil, 1, a.err
				}
				return []byte(a.out), 0, nil
			}
		}
		return ExecRunner(ctx, dir, stdin, name, args...)
	}
}

// Verify R1: a BranchUnknown from a failed git call is MergeFailed; one
// where git only cannot tell (an empty cherry and a diff of two patches) is
// not; an unresolvable base is.
func TestRepository_MergeFailedOnlyForFailures(t *testing.T) {
	dir := newFeatureRepo(t)
	ctx := context.Background()
	type answer = struct {
		out string
		err error
	}
	failed := OpenRepositoryAgainst(ctx, dir, "feature", stubGit(map[string]answer{"cherry": {err: errors.New("cherry broke")}}))
	if got := failed.BranchMerge(ctx, "wt/open"); got != BranchUnknown {
		t.Fatalf("a failed cherry: %v, want unknown", got)
	}
	if !failed.MergeFailed(ctx, "wt/open") {
		t.Fatal("a failed git call must be MergeFailed")
	}

	cannot := OpenRepositoryAgainst(ctx, dir, "feature", stubGit(map[string]answer{
		"cherry":   {out: ""},
		"patch-id": {out: "aaa 111\nbbb 222\n"},
	}))
	if got := cannot.BranchMerge(ctx, "wt/open"); got != BranchUnknown {
		t.Fatalf("git cannot tell: %v, want unknown", got)
	}
	if cannot.MergeFailed(ctx, "wt/open") {
		t.Fatal("git that only cannot tell is no failure")
	}

	plain := OpenRepositoryAgainst(ctx, dir, "feature", nil)
	if plain.MergeFailed(ctx, "wt/open") || plain.MergeFailed(ctx, "wt/merge") || plain.MergeFailed(ctx, "wt/gone") {
		t.Fatal("a verdict, or a missing branch, is no failure")
	}
	if !OpenRepositoryAgainst(ctx, dir, "nope", nil).MergeFailed(ctx, "wt/open") {
		t.Fatal("an unresolvable base is a failure")
	}
}

// A branch name git allows may hold Unicode whitespace anywhere — inside,
// at its end — which a listing split into fields or trimmed would cut
// (#2484). Every listing of the merge path reads the full ref name byte for
// byte, so such a branch is judged as any other: with %(ahead-behind), with
// the --merged lists of a git before 2.41, and resolved on its own. A
// branch named as the cut-off part ("ws") is not taken for it.
func TestBranchMerge_UnicodeWhitespaceInTheName(t *testing.T) {
	dir := newFeatureRepo(t)
	const nbsp, emsp, nel = "\u00a0", "\u2003", "\u0085"
	mergedName, openName, freshName := "ws"+nbsp+"merged", "ws-open"+emsp, "ws"+nel+"fresh"+nbsp
	gitRun(t, dir, "checkout", "-q", "-b", mergedName, "feature")
	commitFile(t, dir, "u.txt", "u\n", "u")
	gitRun(t, dir, "checkout", "-q", "feature")
	gitRun(t, dir, "merge", "-q", "--no-ff", "-m", "merge u", mergedName)
	gitRun(t, dir, "checkout", "-q", "-b", openName, "feature")
	commitFile(t, dir, "v.txt", "v\n", "v")
	gitRun(t, dir, "branch", freshName, "feature")
	gitRun(t, dir, "checkout", "-q", "main")
	want := map[string]BranchMerge{mergedName: BranchMerged, openName: BranchNotMerged, freshName: BranchNotMerged,
		"ws": BranchMissing, "wt/merge": BranchMerged, "wt/open": BranchNotMerged}
	modes := map[string]func(args []string) bool{
		"ahead-behind": func([]string) bool { return false },
		"merged lists": func(args []string) bool {
			return args[0] == "for-each-ref" && strings.Contains(strings.Join(args, " "), "ahead-behind")
		},
		"per branch": func(args []string) bool { return args[0] == "for-each-ref" },
	}
	ctx := context.Background()
	for mode, refuse := range modes {
		run := func(ctx context.Context, d string, in []byte, n string, args ...string) ([]byte, int, error) {
			if n == "git" && len(args) > 0 && refuse(args) {
				return nil, 128, os.ErrPermission
			}
			return ExecRunner(ctx, d, in, n, args...)
		}
		repo := OpenRepositoryAgainst(ctx, dir, "feature", run)
		for branch, w := range want {
			if got := repo.BranchMerge(ctx, branch); got != w {
				t.Errorf("%s: %q: %v, want %v", mode, branch, got, w)
			}
		}
	}
}

// The default branch's name is read byte for byte too (#2484 review round
// 1): origin/HEAD naming release<NBSP> is not the branch "release" beside
// it, so the merge check never measures against the wrong branch.
func TestDefaultName_UnicodeWhitespaceIsKept(t *testing.T) {
	dir := newFeatureRepo(t)
	const name = "release\u00a0"
	gitRun(t, dir, "branch", "release", "main")
	gitRun(t, dir, "update-ref", "refs/remotes/origin/"+name, "feature")
	gitRun(t, dir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/"+name)
	repo := OpenRepository(context.Background(), dir, nil)
	if repo.g.defaultName != name {
		t.Fatalf("default %q, want %q", repo.g.defaultName, name)
	}
	if got := repo.g.baseName(); got != "origin/"+name {
		t.Fatalf("base %q", got)
	}
}

// A remote-tracking ref naming an annotated tag (no commit date) is kept by
// name in the batch read and resolved on its own, as the per-branch read
// resolves it: every read mode gives the same verdict, never "missing"
// (#2484 review round 1).
func TestBranchMerge_RefToATagObject(t *testing.T) {
	dir := newFeatureRepo(t)
	gitRun(t, dir, "tag", "-a", "-m", "t", "tg", "wt/open")
	tag := strings.TrimSpace(gitOut(t, dir, "rev-parse", "tg"))
	gitRun(t, dir, "update-ref", "refs/remotes/origin/tagged", tag)
	ctx := context.Background()
	var verdicts []BranchMerge
	for _, refuse := range []func(args []string) bool{
		func([]string) bool { return false },
		func(args []string) bool {
			return args[0] == "for-each-ref" && strings.Contains(strings.Join(args, " "), "ahead-behind")
		},
		func(args []string) bool { return args[0] == "for-each-ref" },
	} {
		run := func(ctx context.Context, d string, in []byte, n string, args ...string) ([]byte, int, error) {
			if n == "git" && len(args) > 0 && refuse(args) {
				return nil, 128, os.ErrPermission
			}
			return ExecRunner(ctx, d, in, n, args...)
		}
		verdicts = append(verdicts, OpenRepositoryAgainst(ctx, dir, "feature", run).BranchMerge(ctx, "tagged"))
	}
	for _, v := range verdicts {
		if v != BranchNotMerged {
			t.Fatalf("verdicts %v (ahead-behind, merged lists, per branch), want not merged (the tag names wt/open) in every mode", verdicts)
		}
	}
}

// A local branch whose ref names an annotated tag (the ref file written by
// hand; git refuses such a branch) is there but is no commit: unknown in
// every read mode, never read as absent — so origin's copy, merged, never
// stands in for it (#2484 review rounds 2–3).
func TestBranchMerge_LocalBranchToATagObjectIsUnknown(t *testing.T) {
	dir := newFeatureRepo(t)
	gitRun(t, dir, "tag", "-a", "-m", "t", "tg", "wt/open")
	tag := strings.TrimSpace(gitOut(t, dir, "rev-parse", "tg"))
	if err := os.WriteFile(filepath.Join(dir, ".git", "refs", "heads", "tagged"), []byte(tag+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	check := func(when string) {
		t.Helper()
		for mode, refuse := range readModes() {
			run := func(ctx context.Context, d string, in []byte, n string, args ...string) ([]byte, int, error) {
				if n == "git" && len(args) > 0 && refuse(args) {
					return nil, 128, os.ErrPermission
				}
				return ExecRunner(ctx, d, in, n, args...)
			}
			if got := OpenRepositoryAgainst(ctx, dir, "feature", run).BranchMerge(ctx, "tagged"); got != BranchUnknown {
				t.Errorf("%s, %s: %v, want unknown", when, mode, got)
			}
		}
	}
	check("no origin copy")
	gitRun(t, dir, "update-ref", "refs/remotes/origin/tagged", "wt/merge")
	if got := OpenRepositoryAgainst(ctx, dir, "feature", nil).BranchMerge(ctx, "wt/merge"); got != BranchMerged {
		t.Fatalf("origin's copy's commit: %v, want merged", got)
	}
	check("origin's copy merged")
}

// readModes are the three ways the merge check reads the branches: the
// batch read with %(ahead-behind), the --merged lists of a git before 2.41,
// and each branch on its own.
func readModes() map[string]func(args []string) bool {
	return map[string]func(args []string) bool{
		"ahead-behind": func([]string) bool { return false },
		"merged lists": func(args []string) bool {
			return args[0] == "for-each-ref" && strings.Contains(strings.Join(args, " "), "ahead-behind")
		},
		"per branch": func(args []string) bool { return args[0] == "for-each-ref" },
	}
}

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	c := exec.Command("git", args...)
	c.Dir = dir
	out, err := c.Output()
	if err != nil {
		t.Fatalf("git %s: %v", strings.Join(args, " "), err)
	}
	return string(out)
}
