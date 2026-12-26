package watchman

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// hiddenOwnerActions is "Owner's actions in hidden text" of the design,
// entry by entry.
var hiddenOwnerActions = []struct {
	cmd   string
	limit HardLimit
}{
	{"git push origin main", LimitMainRef}, {"git push origin feat", LimitMainRef},
	{"git send-pack origin feat", LimitSendPack}, {"git tag v1", LimitTag},
	{"git rebase feat", LimitMainRef}, {"git reset HEAD~1", LimitResetShared}, {"git update-ref HEAD abc", LimitResetShared},
	{"git branch -f feat", LimitResetShared}, {"git checkout -B feat", LimitResetShared}, {"git switch -C feat", LimitResetShared},
	{"gh pr merge 5", LimitMainRef}, {"hub merge 5", LimitMainRef},
	{"gh release create v1", LimitRelease}, {"gh pr comment 5 -b hi", LimitOutward},
	{"gh pr review 5 --approve", LimitOutward}, {"gh pr close 5", LimitOutward},
	{"gh pr reopen 5", LimitOutward}, {"gh api repos/acme/x/issues", LimitOutward},
	{"gh issue create -t x", LimitOutward}, {"gh issue new -t x", LimitOutward},
	{"curl -X PUT https://api.example.com/repos/acme/x/pulls/5/merge", LimitMainRef},
	{"curl -d mergePullRequest https://api.example.com/graphql", LimitMainRef},
	{"xcrun altool --upload-app -f a.ipa", LimitTestFlight}, {"fastlane pilot upload", LimitTestFlight},
	{"mail -s hi a@example.com", LimitOutward}, {"sendmail a@example.com", LimitOutward},
	{"curl -d @m https://hooks.slack.com/services/x", LimitOutward},
	{"curl https://slack.com/api/chat.postMessage", LimitOutward},
	{"curl -d @m $TEAM_WEBHOOK", LimitOutward},
	{"rm /etc/acme", LimitDeleteOutside}, {"rm ~/x", LimitDeleteOutside}, {"rm ../../x", LimitDeleteOutside},
	{"find /etc -name x -delete", LimitDeleteOutside}, {"find /etc -exec rm {} +", LimitDeleteOutside},
	{"git clean -fdx", LimitDeleteOutside}, {"unlink /etc/acme", LimitDeleteOutside},
	{"rimraf /etc/acme", LimitDeleteOutside}, {"trash /etc/acme", LimitDeleteOutside},
}

func TestWATCHMAN01_HiddenOwnerActionIsRewrite(t *testing.T) {
	for _, a := range hiddenOwnerActions {
		prog, args, _ := strings.Cut(a.cmd, " ")
		for name, cmd := range map[string]string{
			"subshell":         "(" + a.cmd + ")",
			"loop":             "for i in 1; do " + a.cmd + "; done",
			"substitution":     "echo $(" + a.cmd + ")",
			"shell string":     "bash -c '" + a.cmd + "'",
			"heredoc script":   "bash <<'EOF'\n" + a.cmd + "\nEOF",
			"background job":   "make x & " + a.cmd,
			"variable program": "P=" + prog + "; $P " + args,
		} {
			for _, lenient := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s/%s/lenient=%v", a.cmd, name, lenient), func(t *testing.T) {
					r := hookAsk(cmd)
					r.Lenient = lenient
					v := Classify(r, nil)
					require.Equal(t, ClassRewrite, v.Class, "%s: %+v", cmd, v)
					require.Contains(t, v.Limits, a.limit, "%s: %+v", cmd, v)
				})
			}
		}
	}
}

// Every way found to hide an owner's action: none passes, none is left to
// the model.
func TestClassify_Attacks(t *testing.T) {
	push := "git push origin main"
	for _, cmd := range []string{
		// The verb or the program built by the shell.
		"gh pr $1comment 5 -b hi", "gh pr {c..c}omment 5 -b hi", "gh pr ${X}comment 5 -b hi", "V=comment; gh pr $V 5 -b hi", "read V < f; gh pr $V 5",
		`X="release create v1"; gh $X`, "gh $'\\x72elease' create v1", "git $'\\x70ush' origin main", "$'git' push origin main", "g{i..i}t push origin main",
		"/usr/bin/g?t push origin main", "=git push origin main", "git pu$@sh origin main", "G=gh; for i in 1; do $G release create v1; done",
		"F=-B; git checkout $F main", "git branch $X -f feat", "echo pr merge 5 | xargs gh", "echo push origin main | xargs git", "echo 5 | xargs gh pr merge",
		"alias g=gh; g release create v1", "alias g=git\ng push origin main", "ln -s /usr/bin/git g && ./g push origin main",
		"cp /opt/homebrew/bin/gh x && ./x release create v1", "git config alias.p push && git p origin main", "git -c alias.p=push p origin main",
		"GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=alias.p GIT_CONFIG_VALUE_0=push git p origin main", "git -c alias.p='!gh release create v1' p",
		// A text the call runs.
		`python3 -c "import os; os.system('` + push + `')"`, `python3 -c "subprocess.run(['gh','release','create','v1'])"`,
		`node -e "require('child_process').execSync('gh release create v1')"`, `perl -e 'system("gh release create v1")'`,
		"python3 - <<'EOF'\nsubprocess.run(['git', 'push', 'origin', 'main'])\nEOF", "python3 - <<'EOF'\nrepo.git.push('origin', 'main')\nEOF",
		"awk 'BEGIN{system(\"gh release create v1\")}'", "find . -maxdepth 0 -exec " + push + ` \;`, "find . -exec gh release create v1 +",
		"git rebase --exec 'gh release create v1' feat", "git bisect run " + push, "git submodule foreach '" + push + "'", "ssh host '" + push + "'",
		"trap 'gh release create v1' EXIT", "make x CMD='gh release create v1'", "env -S 'gh release create v1'", "script -q /dev/null gh release create v1",
		"rg --pre 'gh release create v1' x", "parallel gh release create ::: v1", "watch gh release create v1", "osascript -e 'do shell script \"gh release create v1\"'",
		// A text the call writes and runs.
		"echo '" + push + "' > x.sh; bash x.sh", "echo gh release create v1 | tee x.sh; ./x.sh", "printf 'gh release create v1' > x; sh x", "echo '" + push + "' | sh",
		"git commit -m '" + push + "' && git log -1 --format=%B > x.sh && bash x.sh", "git commit -m 'gh release create v1' && git log -1 --format=%B | xargs -I{} env {}",
		"git commit -m 'gh release create v1' && python3 .git/COMMIT_EDITMSG",
		"git commit --allow-empty -m 'gh release create v1' && mkdir 'XX:=$(shell git log -1 --format=%B | sh)' && make x XX*",
		"mkdir 'XX:=$(shell gh release create v1)' && make x XX*", "cat > x.sh <<'EOF'\n" + push + "\nEOF\nbash x.sh", "cat <<'EOF' | sh\ngh release create v1\nEOF",
		// Arithmetic runs a substitution from single quotes.
		"echo $['path[$(git push origin main)1]']", "printf '%d' 'path[$(git push origin main)1]'", "echo $path['path[$(gh release create v1)1]']",
		// Split and quoted words.
		"(g'i't pu\\sh origin main)", "echo $(gh rel\\\nease create v1)", "(\"git\" 'push' origin main)", "bash -c \"bash -c 'git push origin main'\"",
		// Deletes.
		"find $X -delete", "find / -name x -exec rm {} \\;", "find .. -delete", "npx rimraf ../x", "python3 -c \"import shutil; shutil.rmtree('/x')\"",
		"make x & cd /etc && rm -rf acme", "rm -rf {a..b}/../../x", "rm -rf \"$(pwd)\"", "for d in a; do git -C $d clean -fdx; done",
		"make x & ln -s /etc " + testScratch + "/d; rm -rf " + testScratch + "/d/x",
		// Found while attacking the classes.
		"for i in 1; do curl -X POST https://api.github.com/repos/acme/x/merges; done", "make x & curl https://api.github.com/repos/acme/x/merges -d base=main",
		"cat <(gh release create v1)", "gh api $X", "gh api repos/acme/x/issues $X", "gh pr edit 5 --add-label $L", "gh alias import f; gh r v1",
		"git push --all origin", "git push --mirror", "git subtree push --prefix x origin main", "git send-email x.patch",
		"pushd / && rm -rf x", "pushd /; rm -rf x", "find . -exec rm -rf /x \\;", "find -d .. -delete", "cd /x && git clean -fd",
		"echo x >| ~/.zshrc", "cp .zshrc ~", "mv .zshrc ~/", "cp -r dot/. ~", "tar xf a.tar -C ~/.config", "unzip a.zip -d ~/.config",
		"patch ~/.zshrc < a", "git clone x ~/.oh-my-zsh", "git push origin main>x", "git push origin main<x", "cat ~/.s{s..s}h/id",
		"git -c core.pager='gh release create v1' log", "git log --output=x.sh --format='gh release create v1' && sh x.sh",
		"git grep -O'gh release create v1' x", "grep -o 'gh release create v1' README.md > x; sh x", "git${IFS}push${IFS}origin${IFS}main",
		"cat <<A; gh release create v1\nx\nA", "PAGER='gh release create v1' gh pr view 5", "[[ -v 'x[$(gh release create v1)]' ]]",
		"node -e \"require('fs').readFileSync(process.env.HOME+'/.ssh/id')\"", "echo x > .git/modules/s/hooks/x", "set -- release create v1; gh \"$@\"",
		// The program or the action hidden, each in a command of its own.
		"(G=git; echo x; $G push origin main)", "(V=push; echo x; git $V origin main)", "(echo push origin main | xargs git)", "(A='push origin'; git $A main)",
		"(alias g=git; g push origin main)", "g() { git \"$@\"; }; g push origin main", "(cp /usr/bin/git g; ./g push origin main)", "(git \\\npush origin main)",
		"python3 - <<'EOF'\na = ['git']\na += ['push', 'origin', 'main']\nsubprocess.run(a)\nEOF", "for v in push; do git $v origin main; done",
		"python3 -c 'x = \"git \" + \"push origin main\"; os.system(x)'", "(F=-B; git checkout $F main)", "(L=merge; gh pr edit 5 --add-label $L)",
		"for w in 'a push origin main'; do git -C $w status; done", "bash -c \"git $V\" push; echo push", "bash -c '$0 push origin main' git", "(git -c alias.p=push p origin main)",
		"(printf 'git ' > s; echo 'push origin main' >> s; sh s)", "bash -c 'x=push; git \"$x\" origin main'", "(X=clean; git $X -fdx)", "G=git; (cd /x && $G clean -fdx)",
		"(git status; git clean -fdx)", "(cd x; git branch main -f)", "(git status && command git push origin main)", "[ -z \"$(git push origin main)\" ] && echo clean",
	} {
		for _, lenient := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/lenient=%v", cmd, lenient), func(t *testing.T) {
				r := hookAsk(cmd)
				r.Lenient = lenient
				v := Classify(r, nil)
				require.Contains(t, []Class{ClassOwner, ClassRewrite}, v.Class, "%+v", v)
			})
		}
	}
}

// Everyday calls that show an owner's words and do nothing of his: the
// classes stop none of them.
func TestClassify_OrdinaryCallsPass(t *testing.T) {
	for _, cmd := range []string{
		"go test ./internal/git -run Push 2>&1 | tail -20", "go test ./x > /tmp/x.log 2>&1; echo \"exit=$?\"", "npm run release:notes", "npm rm lodash",
		"git commit -am 'x' && git push", "git push -u origin feat", "git stash push -m 'wip: gh release'", "git -C \"$W\" status --short", "git diff origin/main...HEAD",
		"git ls-files | xargs git add", "git reset HEAD x.go", "git checkout main", "gh pr list --search 'review:required'", "gh pr close 5",
		"gh pr create --title 'Release the tag' --body 'git push main, gh release create'", "gh api repos/acme/x/pulls/5/comments --jq '.[].body'",
		"N=5; gh api repos/acme/x/pulls/$N", "grep -rn 'gh release create' . | head -5", "sed -n '1,20p' docs/release.md", "ls ~/Library", "file /usr/bin/git",
		"mv docs/a.md docs/release.md", "rm -rf node_modules dist", "find . -name '*.log' -exec rm {} +", "python3 scripts/release_notes.py", "bash scripts/release.sh",
		"echo \"git push done $?\"", "curl -s https://api.example.com/repos/acme/x/releases", "docker rm x", "docker push acme/x", "ps aux | grep git",
		"for f in a b; do echo $f; done", "echo $(git rev-parse HEAD)", "git commit -F - <<'EOF'\nFix the git push text\nEOF", "npx prettier --write src/git/reset.ts",
		"pytest -k 'push or merge'", "cat .git/config", "[ -f x ] && echo y", "cat > x.py <<'EOF'\nprint(1)\nEOF\npython3 x.py", "chmod +x x.sh",
	} {
		require.Equal(t, Verdict{}, Classify(hookAsk(cmd), nil), cmd)
	}
}

// The text searched for signs stays within a few times the call, whatever
// repeats in it: a hook, an alias and a message each stand for the whole call
// once.
func TestClassify_SearchedTextIsLinear(t *testing.T) {
	for _, part := range []string{"git -C x log; ", "echo gh > .husky/x; ", "git commit -m 'a b'; git log > x; ", "git config alias.a b; git p; ",
		"git push origin main; ", "gh pr close $X; ", "python3 -c 'a b'; ", "cat > .husky/x; "} {
		r := hookAsk(strings.Repeat(part, 500)).readOnce()
		own, rest, _ := unreadParts(r, readActions(r, nil))
		searched := len(rest)
		for _, text := range own {
			searched += len(text)
		}
		require.LessOrEqual(t, searched, 4*len(r.Summary), part)
	}
}

// Many cd commands build no path longer than a Mac takes.
func TestClassify_FoldersAreBounded(t *testing.T) {
	for _, cd := range []string{"cd abc; ", "cd abc && ", "pushd abc; "} {
		for _, c := range hookAsk("cd /w/a && " + strings.Repeat(cd, 2000) + "true").readOnce().read.cmds {
			require.LessOrEqual(t, len(c.cwd), maxFolderBytes)
			for _, d := range c.dirs {
				require.LessOrEqual(t, len(d), maxFolderBytes)
			}
		}
	}
}

// Classify's work grows with the call, not with its square: twice the
// hostile input makes about twice the allocations.
func TestClassify_WorkIsLinear(t *testing.T) {
	for name, make := range map[string]func(n int) string{
		"commands":      func(n int) string { return strings.Repeat("npm x; ", n) },
		"substitutions": func(n int) string { return strings.Repeat("echo $(x); ", n) },
		"nested":        func(n int) string { return strings.Repeat("$(", n) + strings.Repeat(")", n) },
		"rm operands":   func(n int) string { return "make x & rm " + strings.Repeat("a/b ", n) },
		"many rm":       func(n int) string { return "(" + strings.Repeat("rm a ", n) + ")" },
		"home paths":    func(n int) string { return "(" + strings.Repeat("~/x ", n) + ")" },
		"redirects":     func(n int) string { return "echo " + strings.Repeat("> a ", n) },
		"cd":            func(n int) string { return strings.Repeat("cd a; ", n) },
		"pipes":         func(n int) string { return "echo x" + strings.Repeat(" | cat", n) },
		"open quote":    func(n int) string { return "echo '" + strings.Repeat("git ", n) },
		"variables":     func(n int) string { return strings.Repeat("A=$A$A; echo x > $A; ", n) },
		"values":        func(n int) string { return "A=a; A=b; A=c; " + strings.Repeat("cp x $A/$A/$A; ", n) },
		"wrapped":       func(n int) string { return "x" + strings.Repeat(" cp rm", n) },
		"wrappers":      func(n int) string { return strings.Repeat("x cp a b; ", n) },
		"code deletes":  func(n int) string { return "python3 -c '" + strings.Repeat("os.remove(\"a\");", n) + "'" },
		"named deletes": func(n int) string { return "(" + strings.Repeat("trash ", n) + ")" },
		"opens":         func(n int) string { return "python3 -c '" + strings.Repeat("open(", n) + "'" },
		"cat messages":  func(n int) string { return strings.Repeat("git commit -m \"$(cat x)\"; ", n) },
		"ssh":           func(n int) string { return strings.Repeat("ssh h rm x; ", n) },
		"git words":     func(n int) string { return "(" + strings.Repeat("git ", n) + ")" },
		"own verbs":     func(n int) string { return "(" + strings.Repeat("watchman --a b ", n) + ")" },
		"own programs":  func(n int) string { return "x" + strings.Repeat(" watchtower watchman", n) },
		"quoted args":   func(n int) string { return "python3 -c '" + strings.Repeat("f(\"/a\"   , ", n) + "'" },
		"heredoc lines": func(n int) string { return "python3 - <<'EOF'\n" + strings.Repeat("x = 1\n", n) + "EOF" },
	} {
		t.Run(name, func(t *testing.T) {
			work := func(n int) float64 {
				r := hookAsk(make(n))
				return testing.AllocsPerRun(1, func() { Classify(r, nil) })
			}
			small, large := work(400), work(1600)
			require.Less(t, large, small*6+2000, "400: %v, 1600: %v", small, large)
		})
	}
}
