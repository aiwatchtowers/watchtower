package watchman

import (
	"database/sql"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"watchtower/internal/asks"
	"watchtower/internal/db"
)

func TestRunYourselfFits(t *testing.T) {
	d, wb := btDB(t)
	_, _, err := d.AddWatchmanExtraLimit("command", "make deploy", "cli")
	require.NoError(t, err)
	for _, c := range []struct {
		text string
		fits bool
	}{
		// The word alone names no merge of a pull request.
		{`Please run it for me: git commit -m "Merge the hub settings into one file"`, true},
		{"Merge the two helpers. Then open the PR.", true},
		{"Did the format command run?", true},
		{"Run git push -u origin feature/x for me", true},
		{"The PR is open. Please run `make test`.", true},
		{"The migration landed in the wrong folder, please run make gen", true},
		// Main brought into the session's own branch is an ordinary step.
		{"git merge main", true},
		{"The PR is behind, please run `git merge --no-edit origin/main`", true},
		{"git fetch && git merge origin/main && make test", true},
		{"Did you merge main into my branch?", true},
		{"The PR conflicts. Merge the latest `main` into feature/x, please", true},
		{"Merge the main settings into one file", true},
		{"Влей main в мою ветку", true},
		// A number or a pull request in the commit's message.
		{`git commit -m "Merge the parser (#12)"`, true},
		{`Please run git commit -am 'Merge PR 12 parser' for me`, true},
		{"See #12. Did the tables get merged?", true},
		// Main in the name of a file, a path or a function is no branch.
		{"Merge conflict in main.go is fixed, please run git add main.go && git commit", true},
		{"Merge conflict in cmd/main.go is fixed, please run git add cmd/main.go", true},
		{"Merge the helpers into main_test.go", true},
		{"Merge both loops into `func main` and run make test", true},
		{"Merge the notes into trunk-notes/list.md", true},
		{"Fast-forward my branch to main", true},
		{"Merge the parser into main.", false},
		{"Merge the fix from main.go into origin/main", false},
		{"Merge it into main/master", false},
		{"Fast-forward main to feature/x", false},
		{"fast forward `origin/main` to my branch", false},
		{"Fast-forward my branch into main", false},
		// The same words with main or a pull request as what is merged into.
		{"merge main into master", false},
		{"Merge main into my branch, then merge my branch into main", false},
		{"Merge the parser to main", false},
		{"Land it in trunk", false},
		{"git merge main, then merge the PR", false},
		{"Merge the main PR into the release", false},
		{`git commit -m "Merge the parser (#12)" and squash #12`, false},
		{`git commit -m "x" && gh pr merge 5 -m "Merge it"`, false},
		{"git merge origin/main-fix into main", false},
		// Which way cannot be told.
		{"Please merge main", false},
		{"git checkout main && git merge feature/x", false},
		// A merge by its command.
		{"gh pr merge 5", false},
		{"Please run `gh pr -R acme/app merge 5 --squash`", false},
		{"for i in 1 2; do gh pr merge $i; done", false},
		{"glab mr merge 5", false},
		// A merge in words.
		{"Did you merge the pull request into main?", false},
		{"Squash and merge PR 12, please", false},
		{"Is #12 merged?", false},
		{"Can you land this on `master`?", false},
		{"merge https://example.com/acme/app/pull/5", false},
		{"git checkout trunk && git merge feature/x", false},
		{"The PR is green. Did you merge it?", false},
		{"PR 5 is green.\nMerged?", false},
		{"Смержи PR 12", false},
		{"Влей ветку в main", false},
		// Another command that is only the owner's, wherever it stands.
		{"Run this for me: rm -rf /srv/other/data. I can't.", false},
		{"Please run `gh release create v1`; it's ready", false},
		{"It didn't work (git tag v1), run it", false},
		{"Run make deploy, please", false},
		// A rebase onto main is a hard limit (WATCHMAN-01): the guard gives it to the owner.
		{"git rebase origin/main", false},
	} {
		t.Run(c.text, func(t *testing.T) {
			for name, in := range map[string]struct {
				a db.OwnerAsk
				p asks.Payload
			}{
				"title":    {a: db.OwnerAsk{Title: c.text}},
				"summary":  {a: db.OwnerAsk{Summary: c.text}},
				"question": {p: asks.Payload{Questions: []asks.Question{{Question: "Did it run?"}, {Question: c.text}}}},
				"option":   {p: asks.Payload{Questions: []asks.Question{{Question: "Did it run?", Options: []asks.Option{{Label: "Done"}, {Label: "x", Description: c.text}}}}}},
			} {
				in.a.WorkbenchID = wb
				fits, err := RunYourselfFits(t.Context(), d, in.a, in.p)
				require.NoError(t, err)
				require.Equal(t, c.fits, fits, name)
			}
		})
	}
	// What is merged may stand in another field.
	fits, err := RunYourselfFits(t.Context(), d, db.OwnerAsk{WorkbenchID: wb, Title: "PR 5 is green"},
		asks.Payload{Questions: []asks.Question{{Question: "What now?", Options: []asks.Option{{Label: "Merged"}, {Label: "Wait"}}}}})
	require.NoError(t, err)
	require.False(t, fits)
	// A folder that cannot be read is an error, never a yes.
	fits, err = RunYourselfFits(t.Context(), d, db.OwnerAsk{WorkbenchID: 999, Title: "x"}, asks.Payload{})
	require.Error(t, err)
	require.False(t, fits)
	// A session that is gone leaves the workbench's folder.
	fits, err = RunYourselfFits(t.Context(), d, db.OwnerAsk{WorkbenchID: wb, SessionID: sql.NullInt64{Int64: 999, Valid: true}, Title: "Run make test"}, asks.Payload{})
	require.NoError(t, err)
	require.True(t, fits)
	// The longest texts an ask can have.
	fits, err = RunYourselfFits(t.Context(), d, db.OwnerAsk{WorkbenchID: wb, Summary: strings.Repeat("a b ", 500)}, asks.Payload{})
	require.NoError(t, err)
	require.True(t, fits)
	fits, err = RunYourselfFits(t.Context(), d, db.OwnerAsk{WorkbenchID: wb, Summary: strings.Repeat("a b ", 480) + "gh release create v1"}, asks.Payload{})
	require.NoError(t, err)
	require.False(t, fits)
}

func TestIsRunYourself(t *testing.T) {
	for text, want := range map[string]bool{"run it yourself": true, " Run it yourself. ": true, "RUN IT YOURSELF": true,
		"I run it myself": false, "Done, run it yourself": false, "": false} {
		require.Equal(t, want, IsRunYourself(text), text)
	}
}
