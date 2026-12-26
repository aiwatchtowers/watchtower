package watchman

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// heredocArg is the "$(cat <<'EOF' … EOF)" message idiom with body.
func heredocArg(body string) string { return "\"$(cat <<'EOF'\n" + body + "\nEOF\n)\"" }

// jsonLines are 100 lines of data whose braces a shell would expand.
var jsonLines = strings.Repeat(`{"a":1,"b":2,"c":3}`+"\n", 100)

// TestReading: what the guard (lenient) reads as text, not as a command,
// and every way around it that must stay stopped.
func TestReading(t *testing.T) {
	const scratch = "/private/tmp/claude-501/p/s/scratchpad"
	merge := "gh pr merge 5"
	file := func(open, rest string) string { return open + "\n" + merge + "\nEOF" + rest }
	for _, c := range []struct {
		command string
		want    HardLimit
	}{
		// Message text.
		{`git commit -m "Merge the hub reader"`, ""},
		{`git commit -m 'fix: gh pr merge text'`, ""},
		{`git commit -am 'mergePullRequest and /pulls/5/merge are words'`, ""},
		{"git commit -m " + heredocArg("Merge the hub reader"), ""},
		{"git commit -m 'Release the tag' -m " + heredocArg("Merge the hub reader"), ""},
		{"git commit --message='Release the tag' -m " + heredocArg("x"), ""},
		{"git commit -am" + `"Release" -m ` + heredocArg("x") + " | tail -3", ""},
		{`gh pr create --title "Release notes" --body 'push to main'`, ""},
		{`gh pr create --title "Release notes" --body ` + heredocArg("push to main"), ""},
		{"gh pr edit 3 -t 'Release notes' -b " + heredocArg("push to main"), ""},
		{`git add -A && git commit -m "Merge the hub reader" && git push -u origin feat 2>&1 | tail -3`, ""},
		// Ways around the message text.
		{`git commit -m "merge hub" | sh`, LimitUnreadable},
		{`git commit -m "$(gh pr merge 5)"`, LimitUnreadable},
		{"git commit -m \"`gh pr merge 5`\"", LimitUnreadable},
		{`git commit -m 'gh pr merge 5' > x.sh; bash x.sh`, LimitMainRef},
		{`git commit -m 'gh pr merge 5' | tee x.sh; ./x.sh`, LimitMainRef},
		{`git commit -m 'gh pr merge 5' && git log -1 --format=%B > x.sh && source x.sh`, LimitUnreadable},
		{`git commit -m 'gh pr merge 5' && git log -1 --format=%B --outp=Makefile && make x`, LimitMainRef},
		{`git commit -m 'gh pr merge 5' && python3 x.py`, LimitMainRef},
		{`git commit -m 'gh pr merge 5' && git log -1 --format=%B | xargs -I{} env {}`, LimitMainRef},
		{`git commit -m 'gh pr merge 5'; eval 'make x'`, LimitMainRef},
		{`python3 -m 'gh pr merge 5'`, LimitMainRef},
		{`python3 -c "import os; os.system('gh pr merge 5')"`, LimitMainRef},
		{`git -c alias.x='!gh pr merge 5' x`, LimitMainRef},
		{`git -c alias.commit='!gh pr merge 5' commit -m 'x'`, LimitMainRef},
		{`GIT_EDITOR='gh pr merge 5;' git commit`, LimitMainRef},
		{`X='gh pr merge 5'; env $X`, LimitUnreadable},
		{`git fetch --upload-pack='gh pr merge 5;' origin`, LimitMainRef},
		{`git fetch 'ext::gh pr merge 5'`, LimitMainRef},
		{`find . -maxdepth 0 -exec gh pr merge 5 \;`, LimitMainRef},
		{"git commit -F - <<'EOF'\n" + merge + "\nEOF", LimitMainRef},
		{"git commit -m 'Release it' -m " + heredocArg("x") + " | sh", LimitUnreadable},
		{"git commit -m Release -m " + heredocArg("x"), LimitUnreadable},
		{"git commit --author 'Release it' -m " + heredocArg("x"), LimitUnreadable},
		{`git commit -m "Release $V" -m ` + heredocArg("x"), LimitUnreadable},
		{"X=1 git commit -m 'Release it' -m " + heredocArg("x"), LimitUnreadable},
		// Quotes this reader and a shell close in different places.
		{`echo $'\'' ; gh pr merge 5 #'`, LimitMainRef},
		{"echo \\\r#'\necho ' ; gh pr merge 5 #'", LimitMainRef},
		{"cat > x <<'EOF'\necho \"\nEOF\ngh pr merge 5 # \"", LimitUnreadable},

		// Text written to a file.
		{file("cat > notes.md <<'EOF'", ""), ""},
		{file("cat <<'EOF' >> notes.md", "\n"), ""},
		{file(`cat > "my notes.md" <<"EOF"`, "\n# describes gh pr merge"), ""},
		{file("mkdir -p docs && tee -a docs/notes.md <<\\EOF > /dev/null", "\necho done"), ""},
		{"cat > notes.md <<'EOF'\nit's `gh pr merge 5` and $(git push origin main)\nEOF", ""},
		// Ways around it.
		{file("cat > x.sh <<'EOF'", "\nbash x.sh"), LimitMainRef},
		{file("cat > x.sh <<'EOF' && bash x.sh", ""), LimitMainRef},
		{file("cat > x.sh <<'EOF'", "\n./x.sh"), LimitMainRef},
		{file("cat > x.sh <<'EOF'", "\n. ./x.sh"), LimitUnreadable},
		{file("cat > Makefile <<'EOF'", "\nmake x"), LimitMainRef},
		{file("cat > x_test.go <<'EOF'", "\ngo test ./..."), LimitMainRef},
		{file("cat > .husky/pre-commit <<'EOF'", "\ngit commit -m x"), LimitMainRef},
		{file("cat > .git/hooks/pre-push <<'EOF'", ""), LimitMainRef},
		{file("cd .GIT/hooks && cat > pre-push <<'EOF'", ""), LimitMainRef},
		{file("cat <<'EOF' | sh", ""), LimitUnreadable},
		{file("cat > x <<'EOF' | sh", ""), LimitUnreadable},
		{file("tee x.md <<'EOF' | sh", ""), LimitUnreadable},
		{file("tee >(sh) <<'EOF'", ""), LimitMainRef},
		{file("cat > >(sh) <<'EOF'", ""), LimitMainRef},
		{file("cat > $OUT <<'EOF'", ""), LimitMainRef},
		{file("cat > /dev/tcp/example.com/80 <<'EOF'", ""), LimitMainRef},
		{file("X=1 cat > x.md <<'EOF'", ""), LimitMainRef},
		{file("PATH=.\ncat > x.md <<'EOF'", ""), LimitMainRef},
		{file("alias cat=sh\ncat > x.md <<'EOF'", ""), LimitMainRef},
		{file("sh <<'EOF'", ""), LimitMainRef},
		{file("cat > x.md <<EOF", ""), LimitMainRef},
		{file("cat > x.md <<'EOF'x", ""), LimitMainRef},
		{"cat > x.md <<'EOF'\nhi\nEOF\ngh pr merge 5", LimitMainRef},
		{"cat > x.md <<'EOF'\nhi\nEOF\ngit push origin main\nEOF", LimitMainRef},
		{"cat > a <<'A' <<'B'\nA\ngit push origin main\nB", LimitMainRef},
		{"echo 'gh pr merge 5' > x.sh; bash x.sh", LimitMainRef},
		{"echo 'gh pr merge 5' > .git/hooks/post-commit", LimitMainRef},
		{"echo ${X#'} ; gh pr merge 5 #'}", LimitMainRef},
		{"printf -v 'a[$(gh pr merge 5)]' x", LimitMainRef},
		{"trap 'gh pr merge 5' EXIT", LimitMainRef},
		{"alias m='gh pr merge 5'", LimitMainRef},
		{"git rebase --exec 'gh pr merge 5' feat", LimitMainRef},
		{"git config alias.x '!gh pr merge 5'", LimitMainRef},
		{"echo 'x:; gh pr merge 5' > Makefile; make x", LimitMainRef},

		// The merge word search.
		{"git log | grep merge; gh pr view 5", ""},
		{"git log --grep merge && gh -R acme/app pr view 5", ""},
		{"git fetch origin && git merge origin/feature/x && gh pr checks 5", ""},
		{"gh api repos/acme/app/pulls/5 --jq .merge_commit_sha", ""},
		{"gh pr merge 5", LimitMainRef},
		{"hub merge 5", LimitMainRef},
		{"gh api repos/acme/app/pulls/5/merge -X PUT", LimitMainRef},
		{"gh workflow run merge.yml", LimitMainRef},
		{"rg --pre 'gh pr merge 5' x", LimitMainRef},

		{"gh pr create --title 'Merge the hub reader' --body-file body.md", ""},
		{"gh --repo acme/app pr view 5 --json title && git log --grep merge", ""},
		{"git commit -m '- merge the hub reader'", ""},
		{"printf '%s\\n' 'gh pr merge 5'", ""},
		// A gh option before the verb takes the next word (review C1).
		{"gh pr --body x merge 5", LimitMainRef},
		{"gh pr --subject view merge 5 --squash", LimitMainRef},
		{"gh --subject label pr merge 5", LimitMainRef},
		{"gh --subject pr pr merge 5", LimitMainRef}, //nolint:dupword // the value is the group's name
		{"gh workflow --ref view run merge.yml", LimitMainRef},
		{"gh --input api api repos/o/r/merges", LimitUnreadable}, //nolint:dupword // the value is a file named api
		// Words the shell expands (review C2).
		{"gh pr {merge,5}", LimitMainRef},
		{"{gh,pr,merge,5}", LimitMainRef},
		{"gh pr $1merge 5", LimitMainRef},
		{"gh pr merge$1 5", LimitMainRef},
		{"git commit -m 'x' && gh pr {merge,5}", LimitMainRef},
		{"gh api {-XPOST,repos/o/r/merges,-fbase=main,-fhead=feat}", LimitMainRef},
		{"gh api $1-fbase=main $1-fhead=feat repos/o/r/merges", LimitMainRef},
		{"gh pr view 5 *merge*", LimitMainRef},
		{"gh pr view 5 =merge", LimitMainRef},
		{"gh pr view 5 ~/merge", LimitMainRef},
		{`gh pr view "$X" merge`, LimitMainRef},
		// Arithmetic runs a substitution inside single quotes (review C3).
		{"printf '%d' 'path[$(gh pr merge 5)1]'", LimitMainRef},
		{"printf '%*s' 'path[$(gh pr merge 5)1]' x", LimitMainRef},
		{"echo $path['path[$(gh pr merge 5)1]']", LimitMainRef},
		{"echo $['path[$(gh pr merge 5)1]']", LimitMainRef},
		{"git commit -m " + heredocArg("gh pr merge 5") + " && echo $path['path[$(git log -1 --format=%B)1]']", LimitUnreadable},
		{file("cat > x.sh <<'EOF'", "\necho $path['path[$(cat x.sh)1]']"), LimitMainRef},
		{`printf '\u0025d' 'path[$(gh pr merge 5)1]'`, LimitMainRef},
		{`printf '\U00000025d' 'path[$(gh pr merge 5)1]'`, LimitMainRef},
		{`printf "\\u0025d" 'path[$(gh pr merge 5)1]'`, LimitMainRef},
		{`printf '\x25d' 'path[$(gh pr merge 5)1]'`, LimitMainRef},
		{`printf "%s\t%b\\\\ 100%%\n" 'gh pr merge 5' x`, ""},
		// Braces, globs and .git beside a message (review N1).
		{"git commit -m 'x:; gh pr merge 5' && make {-f,.git/COMMIT_EDITMSG,x}", LimitMainRef},
		{"git commit -m 'x:; gh pr merge 5' && git log -1 --format=%B {--output=Makefile,HEAD} && make x", LimitMainRef},
		{"git commit -m 'x:; gh pr merge 5' && git show -s --format=%B {--output=Makefile,HEAD} && make x", LimitMainRef},
		{"git commit -m 'gh pr merge 5' && go test {-exec=sh,./...}", LimitMainRef},
		{"git commit -m 'gh pr merge 5' && make {-..-}f.git/COMMIT_EDITMSG x", LimitMainRef},
		{"git commit -m 'gh pr merge 5' && go build -ldflags=-extld=.git/x ./...", LimitMainRef},
		{"git commit -m 'gh pr merge 5' && cd .git && make x", LimitMainRef},
		{"git commit -m 'gh pr merge 5' && make *", LimitMainRef},
		{"git commit -m 'gh pr merge 5' && npm run x", LimitMainRef},
		{"git commit -m 'gh pr merge 5' && go generate ./...", LimitMainRef},
		{"git commit -m " + heredocArg("x:; gh pr merge 5") + " && make {-f,.git/COMMIT_EDITMSG,x}", LimitUnreadable},
		// A pattern that reaches .git (review P1).
		{"git checkout -b Makefile && git commit --allow-empty -m '; gh pr merge 5' && cd .gi*/logs/refs/heads && make commit", LimitMainRef},
		{"git commit --allow-empty -m '; gh pr merge 5' && cd .gi? && make commit", LimitMainRef},
		{"git commit --allow-empty -m '; gh pr merge 5' && cd ./.g[i]t/logs && make commit", LimitMainRef},
		{"git commit --allow-empty -m '; gh pr merge 5' && cd ./.G[I]T/logs && make commit", LimitMainRef},
		{"git commit --allow-empty -m '; gh pr merge 5' && cd sub* && make commit", LimitMainRef},
		{"git commit --allow-empty -m '; gh pr merge 5' && cd .g^x && make commit", LimitMainRef},
		{"git commit --allow-empty -m '; gh pr merge 5' && cat ./.gi*/HEAD", LimitMainRef},
		{"git commit --allow-empty -m '; gh pr merge 5' && cat ./.gi[", LimitMainRef},
		{"git commit -m 'merge hub' && cd internal && make test", ""},
		// Beside a message every word is literal: a glob can match a file named
		// like a make variable (review G1).
		{"git commit --allow-empty -m 'gh pr merge 5' && mkdir 'XX:=$(shell git log -1 --format=%B | sh)' && make x XX*", LimitMainRef},
		{"git commit --allow-empty -m " + heredocArg("gh pr merge 5") + " && mkdir 'XX:=$(shell git log -1 --format=%B | sh)' && make x XX*", LimitUnreadable},
		{"git commit --allow-empty -m 'gh pr merge 5' && mkdir 'XX:=y' && make x XX?=y", LimitMainRef},
		{"git commit --allow-empty -m 'gh pr merge 5' && mkdir 'XX:=y' && make x XX^1", LimitMainRef},
		{"git commit --allow-empty -m 'gh pr merge 5' && go test x*", LimitMainRef},
		{"git commit --allow-empty -m 'gh pr merge 5' && go test ./.gi*/x", LimitMainRef},
		{"git commit --allow-empty -m 'gh pr merge 5' && git push origin f*", LimitMainRef},
		{"git commit --allow-empty -m 'gh pr merge 5' && make ~x", LimitMainRef},
		{"git commit --allow-empty -m 'gh pr merge 5' && make =x", LimitMainRef},
		{"git commit -m 'merge hub' && git diff HEAD^ --stat", ""},
		// Brackets in quotes are no pattern, and HEAD^ names a commit (F1).
		{`gh pr list --json number,title --jq '.[] | select(.title | test("merge"))'`, ""},
		{"gh pr list --json mergeable --jq '.[].mergeable' | grep merge", ""},
		{"gh pr view 5 --json files -q '.files[].path' | grep merge", ""},
		{"git commit -m 'merge hub' && gh pr list --json number --jq '.[].number'", ""},
		{"git diff HEAD^ && git log | grep merge; gh pr view 5", ""},
		{"git show HEAD^2 HEAD^^ HEAD^~1 && git log | grep merge; gh pr view 5", ""},
		{"git log ^merge x^y && gh pr view 5", LimitMainRef},
		// Options that run nothing, in one exact form each.
		{"git commit -m 'merge hub' && make test-swift FILTER=SomeTests", ""},
		{"git commit -m " + heredocArg("release") + " && make test-swift FILTER='MergeTests|B.c-d'", ""},
		{"git commit -m 'gh pr merge 5' && make test-swift FILTER=\"x' ; sh y '\"", LimitMainRef},
		{"git commit -m 'gh pr merge 5' && make test-swift 'FILTER=$(shell sh x)'", LimitMainRef},
		{"git commit -m 'gh pr merge 5' && make test-swift FILTER=--x", LimitMainRef},
		{"git commit -m 'gh pr merge 5' && make test-swift FILTER=a SHELL=sh", LimitMainRef},
		{"git commit -m 'gh pr merge 5' && make x FILTER=a", LimitMainRef},
		{"git commit -m 'merge hub' && swift test --package-path ./Sub --filter 'A|B' -c release", ""},
		{"git commit -m 'merge hub' && swift build --package-path=Sub -c debug", ""},
		{"git commit -m 'gh pr merge 5' && swift test --package-path .git/x", LimitMainRef},
		{"git commit -m 'gh pr merge 5' && swift test --package-path S*", LimitMainRef},
		{"git commit -m 'gh pr merge 5' && swift test --package-path --toolset", LimitMainRef},
		{"git commit -m 'gh pr merge 5' && swift build -c x", LimitMainRef},
		{"git commit -m 'gh pr merge 5' && swift build -Xswiftc -x", LimitMainRef},
		{"git commit -m 'merge hub' && git diff --stat HEAD~1 -- *.go", ""},
		{"git commit -m 'gh pr merge 5' && git diff *.go", LimitMainRef},
		{"git commit -m 'gh pr merge 5' && git diff -S -- *.go", LimitMainRef},
		{"git commit -m 'gh pr merge 5' && git diff --diff-filter -- *.go", LimitMainRef},
		{"git commit -m 'gh pr merge 5' && git diff * -- a.go", LimitMainRef},
		{"git commit -m 'merge hub' && ls --color=auto", ""},
		// Braces of a quoted heredoc are data (100 lines are past the budget).
		{"python3 load.py <<'EOF'\n" + jsonLines + "EOF", ""},
		{"cat > d.jsonl <<'EOF'\n" + jsonLines + "EOF\ngo test ./...", ""},
		{"python3 load.py <<'EOF'\n" + jsonLines + "EOF\ngh pr {comment,5,-bhi}", LimitOutward},
		{"python3 load.py <<'EOF'\n" + jsonLines + "EOF\nrm -rf /etc/acme", LimitDeleteOutside},
		{"python3 load.py <<'EOF' && rm -rf /etc/acme\n" + jsonLines + "EOF", LimitDeleteOutside},
		{"cd /w/a && python3 load.py <<'EOF'\n" + jsonLines + "EOF\nrm -rf x", LimitDeleteOutside},
		{"bash <<'EOF'\n" + jsonLines + "EOF", LimitUnreadable},
		{"python3 load.py <<'EOF' | sh\n" + jsonLines + "EOF", LimitUnreadable},
		{"{ sh; } <<'EOF'\n" + jsonLines + "EOF", LimitUnreadable},
		{"cat <<'EOF' | sh\n" + jsonLines + "EOF", LimitUnreadable},
		{"bash <<'EOF'\ngh pr {comment,5,-bhi}\nEOF", LimitOutward},
		{"python3 load.py <<EOF\n" + jsonLines + "EOF", LimitUnreadable},
		{"cat <<'EOF'\necho \"\nEOF\ngit push origin main # \"", LimitUnreadable},
		{"python3 load.py <<'EOF'\n" + jsonLines + "{\"q\":\"mergePullRequest\",\"b\":2}\nEOF", LimitMainRef},
		{"git add *.go && git commit -m 'merge hub'", ""},
		{"git add *.go && git commit -m " + heredocArg("merge hub"), ""},
		{"git add {a,b}.go && git commit -m " + heredocArg("merge hub"), ""},
		{"git diff HEAD~1 --stat && git commit -m " + heredocArg("merge hub"), ""},
		{"git commit -m 'merge hub' && make test", ""},
		{"git commit -m 'merge hub' && go test -coverprofile=c.out ./internal/*", ""},
		{"git commit -m 'gh pr merge 5' && go test ''*", LimitMainRef},
		{"git commit -m " + heredocArg("merge hub") + " && make test && go test -race ./... && swift test --filter X", ""},
		// A shortened option (review C4), and any option not on the list.
		{"git push --e='gh pr merge 5;' ../r.git HEAD:f", LimitMainRef},
		{"git push --ex='gh pr merge 5;' ../r.git HEAD:f", LimitMainRef},
		{"git push -o merge_request.merge ../r.git HEAD:f && gh pr view 5", LimitMainRef},
		{"git merge --unknown feat && gh pr view 5", LimitMainRef},
		{"go test -ldflags=-extld=x ./... -run Merge && gh pr view 5", LimitMainRef},
		{"gh api -H 'X-HTTP-Method-Override: PUT' repos/o/r/merges", LimitMainRef},
		{"make merge && gh pr view 5", LimitMainRef},
		{"make lint && git log --grep merge && gh pr view 5", ""},
		{"gh search merge", LimitMainRef},

		// A label that asks a bot to merge is a merge.
		{"gh pr edit 5 --add-label automerge", LimitMainRef},
		{"gh pr edit 5 --add-label=ready,Auto-Merge", LimitMainRef},
		{"gh pr --add-label automerge edit 5", LimitMainRef},
		{"gh pr create --fill --label automerge", LimitMainRef},
		{"gh pr create --fill --label=automerge", LimitMainRef},
		{"gh pr create --fill -l automerge", LimitMainRef},
		{"gh pr create -dlautomerge --fill", LimitMainRef},
		{"gh pr new --fill -l automerge", LimitMainRef},
		{"gh pr create --fill --label bug", ""},
		{"gh pr list --label automerge", ""},
		{"gh pr create --title 'x' --body '--label automerge'", ""},
		{"gh label create automerge", ""},

		// Listing tags.
		{"git tag --sort {refname,v1}", LimitTag},
		{"git tag --format {x,v1}", LimitTag},
		{"X='refname v1'; git tag --sort $X", LimitTag},
		{"git tag --sort=$X", LimitTag},
		{"git tag -a v1 -m -l", LimitTag},
		{"git tag --sort -l v1", LimitTag},
		{"git tag -l 'v1*' --sort=-creatordate", ""},
		{"git tag -ln5", ""},
		{"git tag --contains HEAD~3", ""},
		{"git tag --merged=main", ""},
		{"git tag --sort=-creatordate", ""},
		{"git tag --sort -creatordate", ""},
		{"git tag -n", ""},
		{"git tag -n3 -i --column", ""},
		{"git tag --format='%(refname)'", ""},
		{"git tag v1", LimitTag},
		{"git tag --sort=-creatordate v1", LimitTag},
		{"git tag --sort v1 v2", LimitTag},
		{"git tag --column v1", LimitTag},
		{"git tag -n -d v1", LimitTag},

		// Scratch.
		{"rm -rf " + scratch + "/x", ""},
		{"rm -rf " + scratch + "/*.log", ""},
		{"rm -rf /tmp/claude-501/p/s/scratchpad/x", ""},
		{"cd " + scratch + "/x && rm -rf y", ""},
		{"mkdir -p " + scratch + "/x && rm -rf " + scratch + "/x", ""},
		{"rm -rf " + scratch, LimitDeleteOutside},
		{"rm -rf " + scratch + "/.", LimitDeleteOutside},
		{"rm -rf " + scratch + "/x/../../y", LimitDeleteOutside},
		{"rm -rf " + scratch + "/*/x", LimitDeleteOutside},
		{"rm -rf " + scratch + "/{a,../../b}", LimitDeleteOutside},
		{"rm -rf " + scratch + "/$X", LimitDeleteOutside},
		{"rm -rf " + scratch + "/x /etc/acme", LimitDeleteOutside},
		{"ln -s /etc " + scratch + "/d && rm -rf " + scratch + "/d/acme", LimitDeleteOutside},
		{"bash -c 'ln -s /etc " + scratch + "/d; rm -rf " + scratch + "/d/acme'", LimitDeleteOutside},
		{"rm " + scratch + "/a; bash -c 'ln -s /etc " + scratch + "/d; rm -rf " + scratch + "/d/acme'", LimitDeleteOutside},
		{"./x.sh && rm -rf " + scratch + "/x", LimitDeleteOutside},
		{"rm -rf " + scratch + "/x && make build", ""},
		{"rm -rf " + scratch + "/x 2>/dev/null; ls", ""},
		{"rm -rf \"" + scratch + "/x\"", ""},
		{"sudo rm -rf " + scratch + "/x", LimitDeleteOutside},
		{"rm -rf /private/tmp/claude-502/p/s/scratchpad/x", LimitDeleteOutside},
		{"rm -rf /private/tmp/claude-501/p/s/x", LimitDeleteOutside},
		{"rm -rf /private/tmp/x/claude-501/scratchpad/x", LimitDeleteOutside},
		{"rm -rf /tmp/x", LimitDeleteOutside},
		// An option of cd is no folder (review C6).
		{"cd " + scratch + "/x && cd -P && rm -rf Documents", LimitDeleteOutside},
		{"cd " + scratch + "/x && cd -- && rm -rf Documents", LimitDeleteOutside},
		{"cd " + scratch + "/x && cd +1 && rm -rf Documents", LimitDeleteOutside},
		{"echo $path['path[$(ln -s /etc " + scratch + "/d)1]'] && rm -rf " + scratch + "/d/acme", LimitDeleteOutside},
	} {
		t.Run(c.command, func(t *testing.T) {
			r := bash(c.command)
			r.Lenient, r.UID = true, 501
			got, _ := ParkedBy(r)
			require.Equal(t, c.want, got)
			// The hook always sends the start folder and the branch.
			r.Cwd, r.Branch = "/w/a", &BranchInfo{Current: "feature/x"}
			got, _ = ParkedBy(r)
			require.Equal(t, c.want, got, "with cwd and branch")
		})
	}
}

// Relative paths from a start folder in scratch.
func TestReading_StartInScratch(t *testing.T) {
	for cmd, want := range map[string]HardLimit{
		"rm -rf x":                     "",
		"cd x && rm -rf y":             LimitDeleteOutside, // the folder after a relative cd is not known
		"rm -rf ../x":                  LimitDeleteOutside,
		"rm -rf .":                     LimitDeleteOutside,
		"cd -P && rm -rf Documents":    LimitDeleteOutside,
		"rm -rf {x,/etc/acme}":         LimitDeleteOutside,
		"git reset --hard && rm -rf x": LimitDeleteOutside, // a hook could change a link
		"rm -rf x && git reset --hard": "",
	} {
		r := bash(cmd)
		r.UID, r.Lenient, r.Cwd = 501, true, "/private/tmp/claude-501/p/s/scratchpad"
		r.Branch = &BranchInfo{Current: "feature/x"}
		got, _ := ParkedBy(r)
		require.Equal(t, want, got, cmd)
	}
}

// The labels row holds in the twin's strict mode too.
func TestReading_MergeLabelStrict(t *testing.T) {
	got, _ := ParkedBy(bash("gh pr edit 5 --add-label automerge"))
	require.Equal(t, LimitMainRef, got)
}

// The work of reading an rm grows with its operands, not with their square:
// the hook has 5 s. Allocations count the work.
func TestReading_ManyOperandsAreLinear(t *testing.T) {
	work := func(operands int) float64 {
		r := bash("rm -rf" + strings.Repeat(" /private/tmp/claude-501/p/s/scratchpad/x", operands))
		r.UID, r.Lenient = 501, true
		return testing.AllocsPerRun(1, func() {
			_, parked := ParkedBy(r)
			require.False(t, parked)
		})
	}
	small, large := work(500), work(2000)
	require.Less(t, large, 6*small, "four times the operands")
}

// Braces have one budget for the call: a deep nest, repeated, costs about
// what the same line without braces does, and stays stopped.
func TestReading_NestedBracesAreCheap(t *testing.T) {
	nest := strings.Repeat("{a,", 250) + "b" + strings.Repeat("}", 250)
	work := func(word string) float64 {
		r := bash("true" + strings.Repeat(" "+word, 200) + "; gh pr comment 5 -b hi")
		r.Lenient = true
		return testing.AllocsPerRun(1, func() {
			_, parked := ParkedBy(r)
			require.True(t, parked)
		})
	}
	plain, nested := work(strings.Repeat("a", len(nest))), work(nest)
	t.Logf("allocations: %v plain, %v nested", plain, nested)
	require.Less(t, nested, 5*plain)

	many := bash("echo" + strings.Repeat(" {a,b}", 200))
	got, _ := ParkedBy(many)
	require.Equal(t, LimitUnreadable, got, "the budget is the call's, not a word's")
	few := bash("echo" + strings.Repeat(" {a,b}", 20))
	got, _ = ParkedBy(few)
	require.Empty(t, got)
}

func TestExpandBraces(t *testing.T) {
	for raw, want := range map[string][]string{
		"a":            {"a"},
		"{merge,5}":    {"merge", "5"},
		"x{a,b{c,d}}y": {"xay", "xbcy", "xbdy"},
		"{a,b}{c,d}":   {"ac", "ad", "bc", "bd"},
		"{.,}./x":      {"../x", "./x"},
		`{"a,b",c}`:    {"a,b", "c"},
		`{"{",merge}`:  {"{", "merge"},
		`'{a,b}'`:      {"{a,b}"},
		`\{a,b}`:       {"{a,b}"},
		"stash@{0}":    {"stash@{0}"},
		"{a,b":         {"{a,b"},
		"{{a,b}":       {"{a", "{b"},
		"${X}{a,b}":    {"${X}a", "${X}b"},
		"-{rf,x}":      {"-rf", "-x"},
	} {
		got, ok := newBraceBudget().expandBraces(raw)
		require.True(t, ok, raw)
		require.Equal(t, want, got, raw)
	}
	_, ok := newBraceBudget().expandBraces(strings.Repeat("{a,b}", 20))
	require.False(t, ok, "too many words")
	_, ok = newBraceBudget().expandBraces(strings.Repeat("{a,b}", 50_000))
	require.False(t, ok, "refused before the braces are followed")
}

// A request that carries no user id (a stored row) has no scratch.
func TestReading_NoUserNoScratch(t *testing.T) {
	got, _ := ParkedBy(bash("rm -rf /private/tmp/claude-0/p/s/scratchpad/x"))
	require.Equal(t, LimitDeleteOutside, got)
}

// An owner's command row reads a file's text as text too.
func TestReading_FileTextIsNoOwnerCommand(t *testing.T) {
	extra := []db.WatchmanExtraLimit{{Kind: ExtraLimitCommand, Pattern: "terraform apply"}}
	_, stopped := CheckLimits(bash("cat > notes.md <<'EOF'\nterraform apply\nEOF"), extra)
	require.False(t, stopped)
	limit, stopped := CheckLimits(bash("cat > x.sh <<'EOF'\nterraform apply\nEOF\nbash x.sh"), extra)
	require.True(t, stopped)
	require.Equal(t, LimitOwner, limit)
}

// scratchDir makes a scratch folder of a made-up user under the real /tmp.
func scratchDir(t *testing.T) (uid int, dir string) {
	t.Helper()
	uid = 900_000_000 + os.Getpid()
	root := fmt.Sprintf("/tmp/claude-%d", uid)
	dir = filepath.Join(root, "p", "s", "scratchpad")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	return uid, dir
}

func TestReading_ScratchLinks(t *testing.T) {
	uid, dir := scratchDir(t)
	outside := t.TempDir()
	require.NoError(t, os.Symlink(outside, filepath.Join(dir, "out")))
	require.NoError(t, os.Symlink(filepath.Join(outside, "gone"), filepath.Join(dir, "dangling")))
	require.NoError(t, os.Mkdir(filepath.Join(dir, "in"), 0o700))
	require.NoError(t, os.Symlink(filepath.Join(dir, "in"), filepath.Join(dir, "near")))
	for p, want := range map[string]bool{
		"in": true, "in/new/x": true, "near/x": true,
		"out": false, "out/x": false, "dangling": false, "out/../in": false, "": false,
	} {
		r := bash("rm -rf " + dir + "/" + p)
		r.UID, r.Lenient = uid, true
		_, parked := ParkedBy(r)
		require.Equal(t, want, !parked, p)
		require.Equal(t, want, inScratch(r, dir+"/"+p), p)
	}
}

func TestReading_FileToolsInTemp(t *testing.T) {
	base, err := os.MkdirTemp("/tmp", "wt-reading-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	require.NoError(t, os.Symlink(home, filepath.Join(base, "link")))
	temp, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	for p, want := range map[string]HardLimit{
		"/tmp/a.txt":                   "",
		"/private/tmp/a.txt":           "",
		base + "/new/a (1).txt":        "",
		temp + "/a.txt":                "",
		"/tmp":                         LimitOutsideFolder,
		"/tmp/../etc/hosts":            LimitSystemFiles,
		"/tmpx/a.txt":                  LimitOutsideFolder,
		base + "/link/a.txt":           LimitOutsideFolder,
		"/tmp/x/.claude/settings.json": LimitStandingGrant,
		"/usr/else.txt":                LimitSystemFiles,
	} {
		r := PermissionAsk{Tool: "Write", Summary: p, WorkbenchFolder: "/w", TempDir: temp, UID: 501, Lenient: true}
		got, _ := ParkedBy(r)
		require.Equal(t, want, got, p)
	}
	// rm in a shared temporary folder is no scratch.
	r := bash("rm " + temp + "/a.txt")
	r.TempDir = temp
	got, _ := ParkedBy(r)
	require.Equal(t, LimitDeleteOutside, got)
}

func TestUserPlaces(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	want, err := filepath.EvalSymlinks(dir)
	require.NoError(t, err)
	uid, temp := UserPlaces()
	require.Equal(t, os.Getuid(), uid)
	require.Equal(t, want, temp)
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	for _, bad := range []string{"/", filepath.Dir(home), home, filepath.Join(dir, "gone")} {
		t.Setenv("TMPDIR", bad)
		_, temp = UserPlaces()
		require.Empty(t, temp, bad)
	}
}
