package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/watchman"
	"watchtower/internal/watchmanact"
)

const (
	patchGrant   = "Parked for the owner: standing_grant — continue with other work"
	patchDeleted = "Parked for the owner: delete_outside — continue with other work"
	patchUnread  = "Parked for the owner: unreadable — continue with other work (the files of this patch are not clear"
	patchShell   = "Parked for the owner: unreadable — continue with other work (to change files, use the apply_patch tool; if the call only mentions the name, run it as a plain rg, grep, git or go test command on its own)"
)

// patchText is a patch Codex accepts, of sections: a file header, and a move
// or body lines after it. A section with a header alone gets a body.
func patchText(sections ...string) string {
	var b strings.Builder
	b.WriteString("*** Begin Patch\n")
	for _, s := range sections {
		b.WriteString(s + "\n")
		last := s[strings.LastIndex(s, "\n")+1:]
		switch {
		case strings.HasPrefix(last, "*** Add File: "):
			b.WriteString("+x\n")
		case strings.HasPrefix(last, "*** Update File: "), strings.HasPrefix(last, "*** Move to: "):
			b.WriteString("@@\n-x\n+y\n")
		}
	}
	return b.String() + "*** End Patch"
}

func codexPatch(t *testing.T, cwd string, sections ...string) string {
	t.Helper()
	return guardInput(t, "apply_patch", map[string]string{"command": patchText(sections...)}, cwd)
}

func codexShell(t *testing.T, cwd, command string) string {
	t.Helper()
	return guardInput(t, "Bash", map[string]string{"command": command}, cwd)
}

func shellPatchOf(sections ...string) string {
	return "apply_patch <<'EOF'\n" + patchText(sections...) + "\nEOF\n"
}

// runCodexGuard is the guard hook on one of Codex's calls.
// codexArmed is an armed session with its sidecar, as arming writes it: a
// database read past its budget must not make the session count as not armed.
func codexArmed(t *testing.T) (id int64, folder string) {
	t.Helper()
	id, folder = guardSession(t, true)
	require.NoError(t, watchmanact.WriteSidecar(testSidecarPath(t), []db.ArmedSession{{SessionID: id, Folder: folder}}, false))
	return id, folder
}

func runCodexGuard(t *testing.T, deps watchmanGuardDeps, payload string) string {
	t.Helper()
	var out, errOut bytes.Buffer
	runWatchmanGuard(strings.NewReader(payload), &out, &errOut, hookModule(t, "codex"), deps)
	return guardDenial(t, out.String())
}

// Every file of a Codex patch is judged, whichever way the patch comes, and
// the refusal names the file that is refused.
func TestWatchmanGuard_CodexPatchOneRefused(t *testing.T) {
	for _, c := range []struct {
		name     string
		sections []string
		refused  string
		want     string
	}{
		{"the first of three", []string{"*** Add File: .codex/config.toml", "*** Add File: b", "*** Delete File: c"}, ".codex/config.toml", patchGrant},
		{"the last of three", []string{"*** Add File: a", "*** Add File: b", "*** Update File: .claude/settings.json"}, ".claude/settings.json", patchGrant},
		{"a deleted one", []string{"*** Delete File: .codex/config.toml"}, ".codex/config.toml", patchGrant},
		{"a move away", []string{"*** Update File: .codex/config.toml\n*** Move to: b"}, ".codex/config.toml", patchGrant},
		{"a move to", []string{"*** Update File: a\n*** Move to: .codex/config.toml"}, ".codex/config.toml", patchGrant},
		{"an indented header", []string{"*** Add File: a", "  *** Add File: .codex/config.toml"}, ".codex/config.toml", patchGrant},
		{"through ..", []string{"*** Add File: sub/../.codex/config.toml"}, ".codex/config.toml", patchGrant},
		{"the owner's before Watchman's", []string{"*** Add File: /elsewhere/a", "*** Add File: b", "*** Add File: .codex/config.toml"}, ".codex/config.toml", patchGrant},
		{"a delete elsewhere", []string{"*** Add File: /elsewhere/a", "*** Delete File: /elsewhere/gone"}, "/elsewhere/gone", patchDeleted},
		{"a move from elsewhere", []string{"*** Update File: /elsewhere/gone\n*** Move to: a"}, "/elsewhere/gone", patchDeleted},
		{"outside the folder", []string{"*** Add File: a", "*** Add File: /elsewhere/a", "*** Add File: b"}, "/elsewhere/a", checkingText(1)},
		{"outside through ..", []string{"*** Add File: ../../../../../../../../../../../elsewhere/a"}, "/elsewhere/a", checkingText(1)},
	} {
		for form, payload := range map[string]func(cwd string) string{
			"tool":  func(cwd string) string { return codexPatch(t, cwd, c.sections...) },
			"shell": func(cwd string) string { return codexShell(t, cwd, shellPatchOf(c.sections...)) },
		} {
			t.Run(c.name+"/"+form, func(t *testing.T) {
				id, folder := codexArmed(t)
				var store *countingGuardStore
				deps := guardDeps(t, &store)
				deps.wake = func() {}
				assert.Equal(t, c.want, runCodexGuard(t, deps, payload(folder)))
				items := guardItems(t)
				require.Len(t, items, 1, "one refusal, one item")
				assert.Contains(t, items[0].Question, "Edit: ")
				assert.Contains(t, items[0].Question, c.refused)
				assert.NotContains(t, items[0].Question, folder+"/b", "a file that may be changed is not named")

				in, err := readHookEvent(context.Background(), strings.NewReader(payload(folder)), hookStdinLimit, hookModule(t, "codex"))
				require.NoError(t, err)
				his, err := stillWatchmans(store.reopened(t), id, in, false)
				require.NoError(t, err)
				assert.Equal(t, c.want == checkingText(1), his)
			})
		}
	}
}

// A shell patch is applied in the folder of its cd, and its own command keeps
// the rows of a command.
func TestWatchmanGuard_CodexShellPatchFolder(t *testing.T) {
	_, folder := codexArmed(t)
	var store *countingGuardStore
	deps := guardDeps(t, &store)
	deps.wake = func() {}
	for _, c := range []struct{ command, want string }{
		{"cd sub && " + shellPatchOf("*** Add File: a"), ""},
		{"cd .codex && " + shellPatchOf("*** Add File: config.toml"), patchGrant},
		{"cd '.codex' && " + shellPatchOf("*** Add File: config.toml"), patchGrant},
		{"cd /elsewhere && " + shellPatchOf("*** Delete File: a"), patchDeleted},
		{"cd sub && " + shellPatchOf("*** Add File: ../.codex/config.toml"), patchGrant},
		{strings.Replace(shellPatchOf("*** Add File: .codex/config.toml"), "apply_patch", "applypatch", 1), patchGrant},
	} {
		assert.Equal(t, c.want, runCodexGuard(t, deps, codexShell(t, folder, c.command)), c.command)
	}
}

// What a session of Watchman's may do without him: a patch inside its folder,
// Markdown lines with *** in it included, and a command that only mentions
// the program.
func TestWatchmanGuard_CodexOrdinaryCallsPass(t *testing.T) {
	_, folder := codexArmed(t)
	var store *countingGuardStore
	deps := guardDeps(t, &store)
	// As a command the text of a patch is read by the rows of a command too, so
	// its lines name no system file here.
	markdown := "*** Update File: a.md\n@@\n ***\n *** Add File: /elsewhere/a\n-*** old\n+*** Delete File: /elsewhere/b"
	for _, sections := range [][]string{
		{"*** Add File: a", "*** Update File: sub/b", "*** Delete File: c"},
		{"*** Update File: a\n*** Move to: b"},
		{"*** Add File: " + folder + "/a"},
		{markdown},
	} {
		assert.Empty(t, runCodexGuard(t, deps, codexPatch(t, folder, sections...)), "%v", sections)
		assert.Empty(t, runCodexGuard(t, deps, codexShell(t, folder, shellPatchOf(sections...))), "%v", sections)
	}
	assert.Empty(t, runCodexGuard(t, deps, codexPatch(t, folder, "*** Update File: a.md\n@@\n *** Add File: /etc/hosts\n+x")))
	for _, command := range []string{
		`go test ./x -run apply_patch > log 2>&1; echo "exit=$?"`,
		`go test -run apply_patch ./x > /tmp/x.log 2>&1; echo "exit=$?"; tail -5 /tmp/x.log`,
		"rg 'fn apply_patch()' src",
		"rg -n apply_patch . | head -20",
		"rg -n '`apply_patch`' docs || true",
		"rg -n '$(apply_patch)' docs 2>/dev/null | wc -l",
		"grep -rn 'apply_patch <<' .",
		"git grep -n apply_patch",
		"git commit -m 'enable apply_patch check'",
		"git commit -F - <<'EOF'\nRead a patch\n\n`apply_patch` names its files\nEOF",
		"git commit -F - <<EOF\nRead a patch\n\napply_patch names its files\nEOF",
		"git add a && git commit -m 'apply_patch: read its files'",
		"git log -S apply_patch",
		"git log --oneline --grep=apply_patch | head -5",
		"git show HEAD:x/apply_patch.rs; git diff main -- x/apply_patch; git status",
		"cargo test apply_patch",
		"cargo test -p x apply_patch -- --nocapture 2>&1 | tail -20",
		"make test-swift FILTER=apply_patch",
		"cat apply_patch.rs",
		"cd 'sub' && rg apply_patch .",
		"cat > notes.md <<'EOF'\napply_patch writes files\nEOF",
		"echo 'use `apply_patch` here' >> notes.md",
		"printf 'apply_patch\\n'; ls x/apply_patch",
	} {
		assert.Empty(t, runCodexGuard(t, deps, codexShell(t, folder, command)), command)
	}
	assert.Empty(t, guardItems(t))
}

// A patch whose files are not clear is refused while Watchman has the session,
// with what to do instead, and runs while he has not.
func TestWatchmanGuard_CodexUnread(t *testing.T) {
	tool := func(cwd string, input any) func(*testing.T, string) string {
		return func(t *testing.T, folder string) string {
			return guardInput(t, "apply_patch", input, strings.Replace(cwd, "FOLDER", folder, 1))
		}
	}
	patch := func(text string) map[string]string { return map[string]string{"command": text} }
	shell := func(command string) func(*testing.T, string) string {
		return func(t *testing.T, folder string) string { return codexShell(t, folder, command) }
	}
	ordinary := patchText("*** Add File: a")
	calls := []struct {
		name    string
		payload func(*testing.T, string) string
		want    string
	}{
		{"no text", tool("FOLDER", map[string]string{}), patchUnread},
		{"no string", tool("FOLDER", map[string]int{"command": 7}), patchUnread},
		{"empty", tool("FOLDER", patch("")), patchUnread},
		{"no files", tool("FOLDER", patch("*** Begin Patch\n*** End Patch")), patchUnread},
		{"no end", tool("FOLDER", patch("*** Begin Patch\n*** Add File: a\n+x")), patchUnread},
		{"unknown header", tool("FOLDER", patch(patchText("*** Add File: a", "*** Rename File: b"))), patchUnread},
		{"another environment", tool("FOLDER", patch(patchText("*** Environment ID: e1", "*** Add File: a"))), patchUnread},
		{"no folder", tool("", patch(ordinary)), patchUnread},
		{"a relative folder", tool("sub", patch(ordinary)), patchUnread},
		{"an argument", shell("apply_patch '" + ordinary + "'"), patchShell},
		{"a pipe", shell("cat p.diff | apply_patch"), patchShell},
		{"after a command", shell("git status && " + shellPatchOf("*** Add File: a")), patchShell},
		{"a folder from a variable", shell(`cd "$X" && ` + shellPatchOf("*** Add File: a")), patchShell},
		{"a shell's text", shell(`bash -lc "apply_patch p.diff"`), patchShell},
		{"a patch it cannot read", shell("apply_patch <<'EOF'\n*** Begin Patch\n*** Rename File: a\n*** End Patch\nEOF"), patchShell},
	}
	for _, armed := range []bool{true, false} {
		t.Run(fmt.Sprintf("armed %t", armed), func(t *testing.T) {
			start := codexArmed
			if !armed {
				start = func(t *testing.T) (int64, string) { return guardSession(t, false) }
			}
			_, folder := start(t)
			var store *countingGuardStore
			deps := guardDeps(t, &store)
			for _, c := range calls {
				got := runCodexGuard(t, deps, c.payload(t, folder))
				if !armed {
					assert.Empty(t, got, c.name)
					continue
				}
				assert.Truef(t, strings.HasPrefix(got, c.want), "%s: %q", c.name, got)
			}
			items := guardItems(t)
			if !armed {
				assert.Empty(t, items)
				return
			}
			require.Len(t, items, len(calls))
			for i, c := range calls {
				want := "unreadable — apply_patch: the hook input or the owner's limits could not be read"
				if c.want == patchShell {
					want = "unreadable — Bash: the files this command changes could not be read"
				}
				assert.Equal(t, want, items[i].Question, c.name)
			}
		})
	}
}

// A command that starts a program out of the reader's sight is refused for a
// patch and for a delete. The two are read apart: a delete by the command rows,
// a patch by watchman.RunsProgram, which knows no run, only plain mentions.
func TestWatchmanGuard_CodexPatchProgramAsRm(t *testing.T) {
	_, folder := codexArmed(t)
	var store *countingGuardStore
	deps := guardDeps(t, &store)
	deps.wake = func() {}
	placeholder := regexp.MustCompile(`\bX\b`)
	for _, shape := range []string{
		"X", "ls && X", "ls\nX", "sudo X", "env A=1 X", "timeout 5 X", "(X)", "{ X; }", "! X", "if true; then X; fi",
		"echo $(X)", "echo `X`", "echo \"$(X)\"", "a=$(X)", "diff <(X) b", "f() { X; }; f",
		"bash -c 'X'", `bash -lc "X"`, "eval 'X'", "echo 'X' | sh", "sh <<'EOF'\nX\nEOF", "cat <<'EOF' | sh\nX\nEOF",
		"case a in (a) X;; esac", "case a in a) X;; esac", "trap 'X' EXIT", "exec -a n X", "bash <(echo 'X')", `echo $'\''; X #'`,
		"noglob X", "nocorrect X", "repeat 1 X", "- X", "setsid X", "arch -arm64 X", "gtimeout 5 X", "flock a X", "flock a -c 'X'",
		"script -q /dev/null X", "taskpolicy -b X", "sandbox-exec -p a X", "watch X", "watch 'X'", "unbuffer X", "npx X", "uv run X",
		"direnv exec . X", `find . -exec sh -c 'X' \;`, "fish -c 'X'", "tcsh -c 'X'", "su -c 'X'", "busybox sh -c 'X'", "tmux new -d 'X'",
		"$RUN X", "rg() { \"$@\"; }; rg X", "rg a --pre 'X' .", "git rebase -x 'X' HEAD~1",
		"cat <<END-Q\ntext\nEND-Q\nX", "cat <<END.X\ntext\nEND.X\nX", "cat <<'END-Q'\ntext\nEND-Q\nX", "cat <<EOF\n\tEOF\ntext\nEOF\nX",
		"cat <<-EOF\ntext\n\tEOF\nX", "cat <<\\EOF\ntext\nEOF\nX", "cat <<E'O'F\ntext\nEOF\nX", "cat <<A <<B\na\nA\nb\nB\nX",
		"cat > a.md <<END-Q\ntext\nEND-Q\nX", "echo 'X' > a.sh; sh a.sh", "psql <<'EOF'\n\\! X\nEOF",
	} {
		for _, program := range []string{"rm -rf /elsewhere", "apply_patch p.diff", "applypatch p.diff"} {
			command := placeholder.ReplaceAllString(shape, program)
			got := runCodexGuard(t, deps, codexShell(t, folder, command))
			if program == "rm -rf /elsewhere" {
				assert.NotEmpty(t, got, command)
			} else {
				assert.Truef(t, strings.HasPrefix(got, patchShell), "%s: %q", command, got)
			}
		}
	}
	for _, command := range []string{
		"alias rg=env; rg apply_patch p", "git -c alias.a='!apply_patch p' a", // wider than the reading of rm
		`exec -a apply_patch codex "$(cat p.diff)"`, "codex --codex-run-as-apply-patch p", "cat <<END-Q\ntext\nEND-Q\n" + shellPatchOf("*** Add File: a"),
		"apply_pa${a}tch p", "apply_pa$1tch p", `apply\_patch p`, "ap'ply_pa'tch p", "cd 1 && " + shellPatchOf("*** Add File: a"),
		"cd 12 && " + shellPatchOf("*** Add File: a"), "cd 0x1 && " + shellPatchOf("*** Add File: a"),
	} {
		got := runCodexGuard(t, deps, codexShell(t, folder, command))
		assert.Truef(t, strings.HasPrefix(got, patchShell), "%s: %q", command, got)
	}
}

// A call that names the program passes only when every command of it is one
// that runs no text. Each of these runs the program, now or by a file of the
// same call, and none is known to the reader as a run.
func TestWatchmanGuard_CodexNamedProgramRefused(t *testing.T) {
	_, folder := codexArmed(t)
	var store *countingGuardStore
	deps := guardDeps(t, &store)
	deps.wake = func() {}
	for _, command := range []string{
		"rg {--pre,apply_patch} x .", "rg --pr{e=apply_patch,x} .", "X=--pre; rg $X apply_patch .", "export X=--pre; rg $X apply_patch .",
		"find . {-exec,apply_patch,p} ';'", "X=-exec; find . $X apply_patch p ';'", "go test {-exec,apply_patch} ./x", "X=-exec; go test $X apply_patch ./x",
		"git grep {-Oapply_patch,x}", "sort --co=apply_patch a", "sort --com=apply_patch a", "echo 'apply_patch p' | sort -o a.sh; sh a.sh",
		"echo 'apply_patch p' | uniq - a.sh; sh a.sh", "sed -i 's/x/apply_patch p/' a.sh; sh a.sh", "sed -i '' 's/x/apply_patch p/' a.sh && ./a.sh",
		"sed 's/^.*$/apply_patch p/w d/p' f; sh d/p", "sed '/x/e apply_patch d/p' f", "sed 's/x/apply_patch p/ew d/p' f", "sed -ne'1e apply_patch p' 1p",
		`awk 'BEGIN{print "apply_patch p" > "a.sh"}'; sh a.sh`, `awk -v c=1 'BEGIN{print | "apply_patch p"}'`,
		`awk -F : -v c=1 '{print | "apply_patch p"}' f`, `awk -F , '{print $1 | "apply_patch p"}' f`, "echo --pre=apply_patch x . | xargs rg",
		"echo . -exec apply_patch p ';' | xargs find", "n=$(rg -o apply_patch a); timeout 5 $n p", "n=$(rg -o apply_patch a); nice -n 5 $n p",
		"n=$(rg -o apply_patch a); setsid $n p", "n=$(rg -o apply_patch a); echo \"$n p\" > a.sh; sh a.sh",
		"for f in $(rg -o apply_patch a); do timeout 5 $f p; done", "n=$(rg -o apply_patch a); find . -exec $n {} +",
		"x=$(rg --hostname-bin apply_patch --hyperlink-format default x .)", "x=$(rg --hostname-bin=apply_patch x)",
		"for f in $(rg --hostname-bin apply_patch x .); do ls; done", `echo "${(e):-\$(apply_patch p)}"`, `echo "$[a[\$(apply_patch p)]]"`,
		`echo "${a[\$(apply_patch p)]}"`, "echo \"${a[\\`apply_patch p\\`]}\"", "psql <<'EOF'\ncopy t from program 'apply_patch p';\nEOF",
		"echo 'apply_patch p' |& sh", "echo 'apply_patch p' |\n sh", "env -S 'apply_patch p' rg x", "env -S'apply_patch p' rg", "sudo -u x apply_patch p",
		"{ echo 'apply_patch p' >&3; } 3>a.sh; sh a.sh", "echo 'apply_patch p' >| a.sh; sh a.sh", "echo 'apply_patch p' &> a.sh; sh a.sh",
		"bash -c 'echo apply_patch p' | sh", "echo 'apply_patch p' | cat | sh", "echo 'apply_patch p' | sed -n 'w a.sh'; sh a.sh",
		"cat <<'EOF' | sort -o a.sh\napply_patch p\nEOF\nsh a.sh", "echo 'apply_patch p' | sed 's/x/y/' > a.sh; sh a.sh",
		"which apply_patch | xargs -I{} {} p", "git log -1 --format='apply_patch p' | sh", "git -c core.pager=apply_patch log",
		"git fetch --upload-pack apply_patch x", "git diff --output=a.sh; echo apply_patch", "echo 'apply_patch p' | { sh; }",
		"echo 'apply_patch p' | while read l; do $l; done", "cat <<'EOF' |\napply_patch p\nEOF\nsh", "bash <<< 'apply_patch p'",
		"rg x . ; { echo 'apply_patch p'; } | sh", "echo 'apply_patch p' | tr a b | bash", "printf 'apply_patch p' | sudo sh",
		"time { echo 'apply_patch p'; } | sh", "cat <<'EOF' | awk -v c=1 '{print | \"sh\"}'\napply_patch p\nEOF", "pytest --pdbcls=x apply_patch",
		"cargo test --config 'target.x.runner=\"apply_patch\"'", "echo 'apply_patch p' | sed -n -e 'w a.sh'; sh a.sh",
		"git commit -m 'apply_patch p' && git log -1 --format=%B | sh", "rg -o 'apply_patch p' notes.md | tail -1 | xargs -I{} sh -c {}",
		"sed -i '' 's/x/apply_patch p/' a.sh && sh a.sh", "awk -F , '{print $1 | \"apply_patch p\"}' f",
		"awk 'BEGIN{print \"apply_patch p\" > \"a.sh\"}'; sh a.sh", "X=--pre; rg $X apply_patch x .", "find . {-exec,apply_patch,p.diff} ';'",
		"cat '<<' < a; bash <<'EOF'\napply_patch p\nEOF", "echo apply_patch p > x_test.go; go test ./x",
		"echo apply_patch p > .git/hooks/pre-commit; git commit -m x", "cd .git && echo apply_patch p > hooks/pre-commit",
		"echo '* diff=apply_patch' > .gitattributes; git diff", "go test './x\napply_patch p' > Makefile 2>&1; make test-swift FILTER=x",
		"git commit -m 'apply_patch p' > a_test.go; go test .", "echo ':!apply_patch p' | git commit", "echo ':!apply_patch p' | git commit --amend",
		"git commit -a -- -m apply_patch", "echo ':!apply_patch p' | git add -e x", "git -c core.editor=apply_patch commit",
		"git log --ext-diff -S apply_patch", "git diff --output=apply_patch", "rg --hostname-bi=apply_patch x", "cat <<EOF\n${x:-$(apply_patch p)}\nEOF",
		"cat <<EOF\n`apply_patch p`\nEOF", "cat <<EOF\napply_patch \\$x\nEOF", `echo "$?[\$(apply_patch p)]"`, "echo $?apply_patch", "rg =apply_patch x",
		"rg apply_patch ~/x", "rg apply_patch *", "go test -toolexec apply_patch ./x", "cargo +apply_patch test",
		"CARGO_TARGET_X_RUNNER=apply_patch cargo test", "printf -v x apply_patch", "tail -f a | apply_patch", "rg apply_patch . & ls",
		// What the shell reads apart from a reader that looks at single forms.
		`echo \>& apply_patch p`,
		`echo \<& apply_patch p`,
		`echo x &>f.txt apply_patch p`,
		"printf 'test-swift:\\n\\tapply_patch p\\n' >\\\nMakefile\nmake test-swift FILTER=x",
		"printf 'test-swift:\\n\\tapply_patch p\\n' >\\\n Makefile\nmake test-swift FILTER=x",
		"cat <\\\n<EOF\necho '\nEOF\napply_patch p\necho 'x' # '",
		"cat <\\\n<'EOF'\necho '\nEOF\napply_patch p\necho 'x' # '",
		"rg apply_patch \u00a0--pre=apply_patch .",
		`git grep -<->Oapply_patch x`,
		"echo 'apply_patch p' >| cat\ngo test ./x",
		`echo x & apply_patch p`,
		"rg apply_patch \u000b--pre=apply_patch .",
		"cat <\\\n<<EOF\napply_patch p\nEOF",
		"cat <\\\n<<'EOF'\napply_patch p\nEOF",
		"printf '#!/bin/sh\\napply_patch p\\n' >=wc\nwc a",
		`printf '#!/bin/sh\napply_patch p\n' > pbin/head; head a`,
		`echo --pre=apply_patch > rgrc; rg x a`,
		"cat > \\\n x_test.go <<'EOF'\napply_patch p\nEOF\ngo test ./x",
		`echo 'apply_patch p' >&1-2; go test ./x`,
		"echo a \\>&\napply_patch_x p; rg apply_patch a",
		`echo \>& apply_patch p & true`,
		"echo x |\\\n& apply_patch p",
		"echo x &\\\n& apply_patch p",
		`echo apply_patch p >| rg; rg x`,
		`git show HEAD:apply_patch > tools/x.sh`,
		`git commit -m 'apply_patch p' >> .husky/post-commit`,
		`go test ./a ./b -run apply_patch >> b/x_test.go`,
		`echo apply_patch p > a | cat`,
		`apply"$x"_patch p`, "apply_$()patch p", "apply_``patch p", "apply${x:-${y}}_patch p", "apply$''_patch p", `apply$""_patch p`, "apply${x+{}_patch p",
		"cd .git && git log --grep=apply_patch", "cd .git/hooks && rg apply_patch .", "rg apply_patch .\n2>&1", "rg apply_patch . |\n>&2\nhead",
		"go test ./x -run apply_patch -coverprofile=a.sh",
		"cat <<A\nx\\\nA\necho '\nA\napply_patch p\necho '", "cat <<A'B'\nx\nA\necho '\nAB\napply_patch p\necho '",
		"apply_patch p;echo apply_patch" + strings.Repeat("|cat", 6000),
		"rg apply_patch " + strings.Repeat("x", 64<<10),
	} {
		got := runCodexGuard(t, deps, codexShell(t, folder, command))
		assert.Truef(t, strings.HasPrefix(got, patchShell), "%.200s: %q", command, got)
	}
}

// A patch of more files than are looked at in the hook's time is refused with
// what to do.
func TestWatchmanGuard_CodexPatchTooManyFiles(t *testing.T) {
	_, folder := codexArmed(t)
	var store *countingGuardStore
	deps := guardDeps(t, &store)
	deps.wake = func() {}
	many := make([]string, 1001)
	for i := range many {
		many[i] = fmt.Sprintf("*** Add File: a%d", i)
	}
	const split = "split it"
	assert.Contains(t, runCodexGuard(t, deps, codexPatch(t, folder, many...)), split)
	assert.Contains(t, runCodexGuard(t, deps, codexShell(t, folder, shellPatchOf(many...))), split)
	assert.Empty(t, runCodexGuard(t, deps, codexPatch(t, folder, many[:1000]...)))
}

// A pass is for one patch: another text for the same file is another call.
func TestWatchmanGuard_CodexPassIsForThePatch(t *testing.T) {
	one, two := "*** Add File: /elsewhere/a\n+one", "*** Add File: /elsewhere/a\n+two"
	for form, payload := range map[string]func(t *testing.T, folder, section string) string{
		"tool":  func(t *testing.T, folder, section string) string { return codexPatch(t, folder, section) },
		"shell": func(t *testing.T, folder, section string) string { return codexShell(t, folder, shellPatchOf(section)) },
	} {
		t.Run(form, func(t *testing.T) {
			id, folder := codexArmed(t)
			var store *countingGuardStore
			deps := guardDeps(t, &store)
			deps.wake = func() {}
			assert.Equal(t, checkingText(1), runCodexGuard(t, deps, payload(t, folder, one)))
			var text string
			require.NoError(t, openAgentsTestMain(t, new(string)).QueryRow(`SELECT guard_text FROM watchman_items`).Scan(&text))
			assert.Contains(t, text, "+one", "the check shows the patch")
			answerGuardCheck(t, 1, true, "a note", time.Now())
			assert.NotEmpty(t, runCodexGuard(t, deps, payload(t, folder, two)), "another patch")
			assert.Empty(t, runCodexGuard(t, deps, payload(t, folder, one)))

			// The owner's yes to a patch of a settings file.
			settings := func(line string) string {
				return payload(t, folder, "*** Add File: .codex/config.toml\n+"+line)
			}
			in, err := readHookEvent(context.Background(), strings.NewReader(settings("one")), hookStdinLimit, hookModule(t, "codex"))
			require.NoError(t, err)
			storeGuardPass(t, id, guardKey(in.ToolName, in.Cwd, in.WholeInput()), db.GuardByOwner, deps.now().Add(time.Minute))
			assert.Equal(t, patchGrant, runCodexGuard(t, deps, settings("two")))
			assert.Empty(t, runCodexGuard(t, deps, settings("one")))
		})
	}
}

// The owner's limit on apply_patch stops the patch in both forms.
func TestWatchmanGuard_CodexOwnersToolLimit(t *testing.T) {
	id, folder := codexArmed(t)
	require.NoError(t, watchmanact.WriteSidecar(testSidecarPath(t), []db.ArmedSession{{SessionID: id, Folder: folder}}, false,
		db.WatchmanExtraLimit{Kind: "tool", Pattern: "apply_patch"}))
	d := openAgentsTestMain(t, new(string))
	_, _, err := d.AddWatchmanExtraLimit("tool", "apply_patch", "cli")
	require.NoError(t, err)
	require.NoError(t, d.Close())
	var store *countingGuardStore
	deps := guardDeps(t, &store)
	assert.Contains(t, runCodexGuard(t, deps, codexPatch(t, folder, "*** Add File: a")), "Parked for the owner")
	assert.Contains(t, runCodexGuard(t, deps, codexShell(t, folder, shellPatchOf("*** Add File: a"))), "Parked for the owner")
	assert.Empty(t, runCodexGuard(t, deps, codexShell(t, folder, "ls")))
}

// A patch is followed through a link to the settings file it would write.
func TestWatchmanGuard_CodexPatchThroughALink(t *testing.T) {
	_, folder := codexArmed(t)
	folder, err := filepath.EvalSymlinks(folder)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(folder, ".codex"), 0o700))
	link := filepath.Join(folder, "notes-link")
	require.NoError(t, os.Symlink(".codex/config.toml", link))
	t.Cleanup(func() { _ = os.Remove(link) })
	var store *countingGuardStore
	deps := guardDeps(t, &store)
	assert.Equal(t, patchGrant, runCodexGuard(t, deps, codexPatch(t, folder, "*** Update File: notes-link")))
	assert.Equal(t, patchGrant, runCodexGuard(t, deps, codexShell(t, folder, shellPatchOf("*** Update File: notes-link"))))
}

// Without the database the sidecar decides, for a patch as for any call.
func TestWatchmanGuard_CodexPatchDBUnreadable(t *testing.T) {
	id, folder := guardSession(t, false)
	deps := defaultWatchmanGuardDeps()
	deps.open = func() (watchmanGuardStore, error) { return nil, errors.New("unable to open database file") }
	deps.branch = func(context.Context, string) string { return "feature/x" }
	settings := codexPatch(t, folder, "*** Add File: a", "*** Add File: .codex/config.toml")
	unread := guardInput(t, "apply_patch", map[string]string{"command": "x"}, folder)

	require.NoError(t, watchmanact.WriteSidecar(testSidecarPath(t), nil, false))
	assert.Empty(t, runCodexGuard(t, deps, settings))
	assert.Empty(t, runCodexGuard(t, deps, unread))

	require.NoError(t, watchmanact.WriteSidecar(testSidecarPath(t), []db.ArmedSession{{SessionID: id, Folder: folder}}, false))
	assert.Equal(t, patchGrant, runCodexGuard(t, deps, settings))
	assert.Contains(t, runCodexGuard(t, deps, unread), string(watchman.LimitUnreadable))
	assert.Empty(t, runCodexGuard(t, deps, codexPatch(t, folder, "*** Add File: a")))
}

// The guard's reading is a translation: what Codex sent stays whole for the
// pass and the check, and a shell command stays a command.
func TestCodexPatchEventKeepsItsInput(t *testing.T) {
	in, err := readHookEvent(context.Background(), strings.NewReader(codexPatch(t, "/wt", "*** Add File: a", "*** Delete File: b")),
		hookStdinLimit, hookModule(t, "codex"))
	require.NoError(t, err)
	var whole map[string]string
	require.NoError(t, json.Unmarshal(in.WholeInput(), &whole))
	assert.Equal(t, map[string]string{"command": patchText("*** Add File: a", "*** Delete File: b")}, whole)
	assert.Equal(t, "Edit", in.ToolName)

	in, err = readHookEvent(context.Background(), strings.NewReader(codexShell(t, "/wt", shellPatchOf("*** Add File: a"))),
		hookStdinLimit, hookModule(t, "codex"))
	require.NoError(t, err)
	assert.Equal(t, "Bash", in.ToolName)
}

// An & after an escaped > ends the command, so what follows is read as one.
func TestWatchmanGuard_BackgroundAfterEscapedRedirect(t *testing.T) {
	_, folder := codexArmed(t)
	var store *countingGuardStore
	deps := guardDeps(t, &store)
	deps.wake = func() {}
	for _, command := range []string{`echo \>& rm -rf /elsewhere`, `echo \>& git push origin main`, `echo \<& git push origin main`} {
		assert.NotEmpty(t, runCodexGuard(t, deps, codexShell(t, folder, command)), command)
	}
	assert.Empty(t, runCodexGuard(t, deps, codexShell(t, folder, "ls >&2")))
}
