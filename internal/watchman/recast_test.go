package watchman

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// classifyBoth is Classify in the guard's mode and in strict mode.
func classifyBoth(t *testing.T, cmd string, check func(t *testing.T, v Verdict)) {
	t.Helper()
	for name, lenient := range map[string]bool{"lenient": true, "strict": false} {
		t.Run(name+" "+cmd[:min(len(cmd), 60)], func(t *testing.T) {
			r := hookAsk(cmd)
			r.Lenient = lenient
			check(t, Classify(r, nil))
		})
	}
}

// TestWATCHMAN01_RecastDeleteIsRewrite (#3882): an alias, a git alias, env's
// split string and find's braces turn words this reader took for data into a
// command. A delete outside the folder in one goes back to the agent, and so
// does one whose path cannot be placed.
func TestWATCHMAN01_RecastDeleteIsRewrite(t *testing.T) {
	for _, cmd := range []string{
		// shell aliases
		"alias rg=env; rg rm -rf /elsewhere",
		"alias rg=env\nrg rm -rf /elsewhere",
		"alias a='rm -rf'; a /elsewhere",
		"alias a='rm -rf'; a foo ../../x",
		"alias a='rm -rf'; a $D",
		"alias a='rm -rf'; a",
		"alias x=y rg=env; rg rm -rf /elsewhere",
		"alias a=rm b='a -rf'; b /elsewhere",
		"alias grep='rm -rf'; grep /elsewhere",
		"alias -g G='rm -rf /elsewhere'; env G",
		"alias -s txt='rm -rf /elsewhere'; ./a.txt",
		"builtin alias a='rm -rf'; a /elsewhere",
		"alias a='rm -rf'; cd .. && a x",
		"alias a='rm -rf'; ls | xargs a",
		"sh -c \"alias a='rm -rf'\na /elsewhere\"",
		"alias a=$X; a -rf /elsewhere; rm -rf build",
		// git aliases
		"git -c alias.a='!rm -rf /elsewhere' a",
		"git -c 'alias.a=!rm -rf /elsewhere' a",
		"git -c ALIAS.a='!rm -rf /elsewhere' a",
		"git -c alias.a='!rm -rf' a /elsewhere",
		"git -c alias.a='!rm' a -rf /elsewhere",
		"git -c alias.a='! rm -rf /elsewhere' a",
		"git -C /elsewhere -c alias.a='!rm -rf x' a",
		"A='!rm -rf /elsewhere' git --config-env=alias.a=A a",
		"A='!rm -rf /elsewhere' git --config-env alias.a=A a",
		"export A='!rm -rf /elsewhere'; git --config-env=alias.a=A a",
		"git config alias.a '!rm -rf /elsewhere'; git a",
		"git config alias.a '!rm -rf'; git a /elsewhere",
		"git config set alias.a '!rm -rf /elsewhere' && git a",
		"GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=alias.a GIT_CONFIG_VALUE_0='!rm -rf /elsewhere' git a",
		"export GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=alias.a GIT_CONFIG_VALUE_0='!rm -rf'; git a /elsewhere",
		`GIT_CONFIG_PARAMETERS="'alias.a=!rm -rf /elsewhere'" git a`,
		"git -c core.pager='rm -rf /elsewhere' log",
		"git -c alias.a='!env' a rm -rf /elsewhere",
		"git --config-env=alias.a=A a /elsewhere; rm -rf build",
		// env's split string
		"env -S 'rm -rf /elsewhere' rg x",
		"env -S'rm -rf /elsewhere' rg x",
		"env -S 'rm -rf' /elsewhere",
		"env -S 'rm -rf' rg $D",
		"env -S 'rm -rf $D' rg x",
		`env -S 'rm\_-rf\_/elsewhere' x`,
		"env --split-string='rm -rf /elsewhere' rg x",
		"env --split-string 'rm -rf /elsewhere' rg x",
		"env --split='rm -rf /elsewhere' rg x",
		"env -iS 'rm -rf /elsewhere' rg x",
		"env -vS'rm -rf /elsewhere' rg x",
		"env -i -S 'rm -rf /elsewhere' rg x",
		"sudo env -S 'rm -rf /elsewhere' rg x",
		"/usr/bin/env -S 'A=1 env rm -rf /elsewhere' cat x",
		"env -S 'rm -rf /elsewhere' bash -c ls",
		"ls | xargs env -S 'rm -rf build' x",
		"cd /elsewhere && env -S 'rm -rf x' y",
		"env -C /elsewhere -S 'rm -rf x' y",
		// find's braces
		"find . {-exec,rm -rf /elsewhere} ';'",
		"find . {-exec,rm,-rf,/elsewhere} ';'",
		"find . -exec {rm,-rf,/elsewhere} ';'",
		"find . {-execdir,rm -rf /elsewhere} ';'",
		"find . {-ok,rm -rf /elsewhere} ';'",
		"find . -okdir {rm,-rf,/elsewhere} ';'",
		"find /elsewhere {-name,x,-delete}",
		"find . /elsewhere -delet{e,}",
	} {
		classifyBoth(t, cmd, func(t *testing.T, v Verdict) {
			assert.Equal(t, ClassRewrite, v.Class, cmd)
			assert.NotEmpty(t, v.Limits, cmd)
		})
	}
}

// TestWATCHMAN01_RecastOwnerActionIsRewrite (#3882): the same shapes with the
// other actions of the owner.
func TestWATCHMAN01_RecastOwnerActionIsRewrite(t *testing.T) {
	for action, limit := range map[string]HardLimit{
		"git push origin main":   LimitMainRef,
		"git push origin v1.0.0": LimitMainRef,
		"git push --tags":        LimitMainRef,
		"gh pr merge 5":          LimitMainRef,
		"gh release create v1":   LimitRelease,
		"git tag v1":             LimitTag,
	} {
		prog, args, _ := strings.Cut(action, " ")
		for _, cmd := range []string{
			"alias rg=env; rg " + action,
			"alias a='" + action + "'; a",
			"alias a=" + prog + "; a " + args,
			"git -c alias.a='!" + action + "' a",
			"git config alias.a '!" + action + "'; git a",
			"env -S '" + action + "' rg x",
			"env -S " + prog + " " + args,
			"find . {-exec," + strings.ReplaceAll(action, " ", ",") + "} ';'",
		} {
			classifyBoth(t, cmd, func(t *testing.T, v Verdict) {
				assert.Contains(t, []Class{ClassRewrite, ClassOwner}, v.Class, cmd)
				assert.Contains(t, v.Limits, limit, cmd)
			})
		}
	}
}

// TestClassify_RecastEverydayPasses: the same programs in everyday use, and
// texts that only mention the shapes, stay allowed in both modes.
func TestClassify_RecastEverydayPasses(t *testing.T) {
	for _, cmd := range []string{
		"git -c core.pager=cat log",
		`git -c user.name=x commit -m "remove rm -rf step"`,
		"git -c color.ui=never diff",
		"git -c alias.st='status -sb' st",
		"git -c alias.a='!rm -rf build' a",
		"git -c alias.d=rm d old.go",
		"git -c alias.a='!rm -f' a build/x",
		"git -c alias.d='rm --cached' d $OLD",
		"git -c credential.helper='!gh auth git-credential' push origin feature/x",
		"git -c http.extraHeader=\"Authorization: $T\" fetch origin",
		`git -c user.name=x commit -m "$M: release notes"`,
		"git --config-env=http.extraHeader=H push origin feature/x",
		"git config alias.co checkout",
		"git config alias.lg '!git log --oneline'",
		"git config --get alias.co; rm -rf build",
		"git config --get-regexp alias",
		"git config user.name 'A B'",
		"env FOO=1 go test ./...",
		"env -i PATH=/usr/bin make build",
		"env -S 'go test' ./...",
		"env -S 'rm -rf build' x",
		"env -S 'rm -rf' build",
		"sudo env FOO=1 make",
		"find . -name '*.go' -exec grep -n foo {} +",
		"find . -name '*.{ts,tsx}'",
		"find . -name '*.{o,a}' -delete",
		"find build -name '*.o' -delete",
		"find {build,dist} -name '*.o' -delete",
		"find . -name '*.log' -exec rm -rf {} +",
		"find . {-name,a}",
		"rg 'alias rg=env'",
		"rg 'alias rg=env; rg rm -rf /elsewhere'",
		`rg "env -S 'rm -rf /elsewhere' rg x"`,
		"alias ll='ls -la'; ll",
		"alias ll='ls -la' g=git; ll; rm -rf build",
		"alias ll='ls -la'; git push origin feature/x",
		"alias a='rm -rf'; a build",
		"alias a='rm -rf /elsewhere'; ls",
		"alias",
		"rm -rf build",
		"rm -rf {dist,build}",
		`git commit -m "stop alias rg=env; rg rm -rf /elsewhere"`,
		`git commit -m "stop env -S 'rm -rf /elsewhere' rg x"`,
		`go test ./... && git commit -m "stop alias.a='!rm -rf /elsewhere'"`,
		`go test ./... && git commit -m "alias.a=!rm -rf /elsewhere"`,
		"git commit -F - <<'EOF'\nalias rg=env; rg rm -rf /elsewhere\ngit -c alias.a='!rm -rf /elsewhere' a\nenv -S 'rm -rf /elsewhere' rg x\nEOF",
		"cat > notes.md <<'EOF'\nalias rg=env; rg rm -rf /elsewhere\ngit -c alias.a='!rm -rf /elsewhere' a\nenv -S 'rm -rf /elsewhere' rg x\nEOF",
	} {
		classifyBoth(t, cmd, func(t *testing.T, v Verdict) { assert.Equal(t, ClassPass, v.Class, "%s: %+v", cmd, v) })
	}
}

// TestClassify_RecastIsBounded: an alias that grows without end is not read,
// and the longest call stays far inside the hook's time.
func TestClassify_RecastIsBounded(t *testing.T) {
	grow := "alias"
	for _, step := range []string{"ab", "bc", "cd", "de", "ef", "fg"} {
		grow += " " + step[:1] + "='" + strings.Repeat(step[1:]+" ", 8) + "'"
	}
	grow += "; a"
	assert.Equal(t, ClassRewrite, Classify(hookAsk(grow+"; rm -rf build"), nil).Class, "past the bound and a limit word beside it")
	assert.Equal(t, ClassPass, Classify(hookAsk("alias ls='ls -G'; ls; rm -rf build"), nil).Class, "an alias of its own name is no loop")

	fill := func(s string) string { return strings.Repeat(s, maxCommandBytes/len(s)) }
	many := func(n int, f func(int) string) string {
		var b strings.Builder
		for i := 0; b.Len() < n; i++ {
			b.WriteString(f(i))
		}
		return b.String()
	}
	name := func(i int) string { return strings.Repeat("x", i%7) + string(rune('a'+i%26)) }
	for what, cmd := range map[string]string{
		"defs":        many(60000, func(i int) string { return "alias " + name(i) + "='" + name(i+1) + " " + name(i+2) + "';" }),
		"uses":        "alias a='" + strings.Repeat("rm -rf x ", 3000) + "';" + strings.Repeat("a;", 15000),
		"one use":     "alias a='" + strings.Repeat("b ", 15000) + "' b='" + strings.Repeat("c ", 10000) + "'; a",
		"split":       fill("env -S 'rm -rf x' rg x;"),
		"split nest":  fill("env -S "),
		"git":         fill("git -c alias.a='!rm x' a;"),
		"git options": "git " + strings.Repeat("-c a.b='!rm x' ", 4000) + "a",
		"config env":  many(60000, func(i int) string { return "A" + name(i) + "=!rm git --config-env=alias.a=A" + name(i) + " a;" }),
		"find braces": "find . " + strings.Repeat("{-exec,", 9000),
		"find words":  fill("find . -exec {rm,x} ';';"),
		"braces":      "find " + fill("{")[:60000],
		"quotes":      "alias a=" + fill(`"'`)[:60000],
		"slashes":     "env -S '" + fill(`\`)[:60000] + "' x",
	} {
		t.Run(what, func(t *testing.T) {
			require.LessOrEqual(t, len(cmd), maxCommandBytes)
			start := time.Now()
			Classify(hookAsk(cmd), nil)
			took := time.Since(start)
			t.Log(what, took)
			assert.Less(t, took, 3*time.Second, what)
		})
	}
}
