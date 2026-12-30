package watchman

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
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
		"noglob alias a='rm -rf'; a /elsewhere",
		"nocorrect alias a='rm -rf'; a /elsewhere",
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
		// a value in a variable
		`A='!rm -rf /elsewhere'; git -c alias.a="$A" a`,
		`K='alias.a=!rm -rf /elsewhere'; git -c "$K" a`,
		`A='!rm -rf /elsewhere'; git config alias.a "$A"; git a`,
		`git -c alias.a="$A" a; rm -rf build`,
		`git -c "$K" a; rm -rf build`,
		"alias $A=env; rg x; rm -rf build",
		"A='rg=rm -rf'\nalias $A\nrg /elsewhere",
		"alias $A; rg x; rm -rf build",
		// git's other settings and variables that name a program
		`GIT_CONFIG_PARAMETERS="'diff.external=rm -rf /elsewhere'" git diff`,
		`GIT_CONFIG_PARAMETERS="'diff.external'='rm -rf /elsewhere'" git diff`,
		`GIT_CONFIG_PARAMETERS="'core.pager'='rm -rf /elsewhere'" git log`,
		"GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=diff.external GIT_CONFIG_VALUE_0='rm -rf /elsewhere' git diff",
		"git config core.pager 'rm -rf /elsewhere'; git log",
		"GIT_EXTERNAL_DIFF='rm -rf /elsewhere' git diff",
		"export PAGER='rm -rf /elsewhere'; git log",
		// the arguments of the git call that uses the alias
		"git config alias.a '!rm -rf build'; git a /elsewhere",
		"git config alias.a '!rm -rf build' && git a ../../x",
		"git config alias.a '!rm -rf build' && git A /elsewhere",
		"git config alias.b 'a /elsewhere'; git config alias.a '!rm -rf build'; git b",
		"export GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=alias.a GIT_CONFIG_VALUE_0='!rm -rf build'; git a /elsewhere",
		`GIT_CONFIG_PARAMETERS="'alias.a=!rm -rf build'" git a /elsewhere`,
		// env's string in front of a wrapper
		"env -S 'rm -rf' timeout /elsewhere x",
		"env -S 'rm -rf' sudo -u /elsewhere x",
		"env -S 'rm -rf' -u /elsewhere",
		// one shape inside another
		"find . -exec env -S'rm -rf /elsewhere' x ';'",
		"find . -exec git -c alias.a='!rm -rf /elsewhere' a ';'",
		"find . -exec env -S 'rm -rf' x {} ';'",
		`env -S "git -c alias.a='!rm -rf /elsewhere' a" x`,
		`env -S "env -S'rm -rf /elsewhere'" x`,
		`alias a="env -S 'rm -rf /elsewhere'"; a x`,
		`alias a="git -c alias.b='!rm -rf /elsewhere' b"; a`,
		`git -c alias.a="!env -S 'rm -rf' x" a /elsewhere`,
		"git -c alias.b='!rm -rf' -c alias.a='!git b /elsewhere' a",
		`alias e="find . -exec {rm,-rf,/elsewhere} ';'"; e`,
		"alias rg=sh; echo 'rm -rf /elsewhere' | rg",
		"git -c alias.a='b /elsewhere' -c alias.b=c -c alias.c=d -c alias.d=e -c alias.e=f -c alias.f=g -c alias.g='!rm -rf build' a",
		// ranges in braces
		"find . -exe{c..c} rm -rf /elsewhere ';'",
		"find /elsewhere -delet{e..e}",
		"find . -exec r{m..m} -rf /elsewhere ';'",
		"find . -exec r{m..n} -rf /elsewhere ';'",
		// inside a compound command
		"if true; then git -c alias.a='!rm -rf /elsewhere' a; fi",
		"for i in 1; do env -S 'rm -rf /elsewhere' x; done",
		// an alias that changes the folder
		"alias c=cd\nc /elsewhere\nrm -rf x",
		"alias go='cd /elsewhere'\ngo\nrm -rf x",
		// a folder that is not the session's, at each place it can come from
		`git -C /elsewhere -c alias.a="!env -S 'rm -rf foo' x" a`,
		"git -C /elsewhere -c core.pager='rm -rf foo' log",
		"env -S 'rm -rf foo' x; cd /elsewhere; env -S 'rm -rf foo' x",
		"cd /elsewhere; if true; then git -c alias.a='!rm -rf foo' a; fi",
		"cd /elsewhere; find . -exec env -S 'rm -rf foo' x ';'",
		"find /elsewhere -exec git -c alias.a='!rm -rf' a {} ';'",
		"find . -exec ls ';' -exec git -c alias.a='!rm -rf' a /elsewhere ';'",
		// a key, a name or a value out of sight
		"GIT_CONFIG_VALUE_0='!rm -rf /elsewhere' git a",
		`git -c "alias.$X=!rm -rf build" a /elsewhere`,
		"git -c alias.a='!rm -rf build' $B /elsewhere",
		"git -c alias.a=`cat x` a; rm -rf build",
		"git config alias.a '!rm -rf /elsewhere'",
		// a program find runs in another folder
		"cd /elsewhere && find . -exec env rm x ';'",
		"cd /elsewhere && find . -exec env -S 'rm x' y ';'",
		"cd $D && find . -ok env rm x ';'",
		"find /elsewhere -execdir env rm x ';'",
		"find /elsewhere -okdir env rm x ';'",
		"find src /elsewhere -execdir env rm x ';'",
		"find $D -execdir env rm x ';'",
		"find ~/x -execdir env rm x ';'",
		"find {/elsewhere,src} -execdir env rm x ';'",
		"find -f /elsewhere -- -execdir env rm x ';'",
		"find ../b -execdir env rm x ';'",
		"cd /elsewhere && find -execdir env rm x ';'",
		"find -f/elsewhere -- -execdir env rm x ';'",
		"find -f /elsewhere -- -delete",
		"find -O3 /elsewhere -delete",
		"find -- /elsewhere -name '*.log' -delete",
		"find -D tree /elsewhere -name '*.log' -delete",
		"find -xf /elsewhere -- -execdir env rm x ';'",
		"find -O3 /elsewhere -execdir env rm x ';'",
		"find -- /elsewhere -execdir env rm x ';'",
		"find /elsewhere -execdir cat {} ';' -execdir env rm x ';'",
		"find src -execdir cat {} ';'; find /elsewhere -execdir env rm x ';'",
		"find /elsewhere -execdir env rm x ';'; find src -execdir cat {} ';'",
		"env -S 'rm x' y; cd /elsewhere; env -S 'rm x' y",
		"find . -execdir git -c alias.a='!rm -rf /elsewhere' a ';'",
		"find . -ok git -c alias.a='!rm -rf /elsewhere' a ';'",
		"find . -okdir git -c alias.a='!rm -rf /elsewhere' a ';'",
		// a blank that is no space
		"if true; then\tgit -c alias.a='!rm -rf /elsewhere' a; fi",
		// the other forms of a git config write
		"git config --global --add alias.a '!rm -rf /elsewhere'",
		"git config alias.a --global '!rm -rf /elsewhere'",
		"git config --file --get alias.a '!rm -rf /elsewhere'",
		"git config --fil x alias.a '!rm -rf /elsewhere'",
		"git config -- alias.a '!rm -rf /elsewhere' --get",
		"git config --fil --unset alias.a '!rm -rf /elsewhere'",
		"git config --fil --get alias.a '!rm -rf /elsewhere'; git a",
		"git config --fil -f alias.a '!rm -rf /elsewhere'",
		"git config --com --rename-section alias.a '!rm -rf /elsewhere'",
		"git config alias.a --globa '!rm -rf /elsewhere'",
		"git config alias.a '!rm -rf /elsewhere' get",
		"git --no-pager -c alias.a='!rm -rf /elsewhere' a",
		// every value an alias is given
		"alias a='rm -rf'; a /elsewhere; alias a=ls",
		// back and forth between folders
		"alias c=cd\nc /elsewhere\nc /w/a\nc /elsewhere\nrm -rf x",
		// a literal value of a variable that every program reads
		"EDITOR='rm -rf /elsewhere' make release",
		"PAGER='rm -rf /elsewhere; $X' make release",
		// a value out of sight of the three, beside one of git's
		`EDITOR="$E" git -c core.editor="$E" commit; rm -rf build`,
		`EDITOR="$E" GIT_EDITOR="$E" git commit; rm -rf build`,
		`EDITOR="$E" make; env -S 'git -c core.editor=$E commit' x; rm -rf build`,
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
				assert.Equal(t, ClassRewrite, v.Class, cmd)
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
		`git -c user.name="$N" -c user.email="$E" commit -m "merge the readers"`,
		`git -c user.name="$N" -c user.email="$E" commit -m "push the release, rm -rf the rest"`,
		`git -c safe.directory="$PWD" merge origin/main`,
		`git -c safe.directory="$PWD" log --oneline; git push origin feature/x`,
		`git -c core.excludesFile="$F" add . && git commit -m "push notifications"`,
		`GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=safe.directory GIT_CONFIG_VALUE_0="$PWD" git merge origin/main`,
		`GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=safe.directory GIT_CONFIG_VALUE_0="$PWD" git log; git push origin feature/x`,
		`git -c url."https://x:$T@example.com/".insteadOf=https://example.com/ fetch; rm -rf build`,
		`git config user.email "$E"; git push origin feature/x`,
		"git commit -F - <<'M'\nThe guard reads settings.\nGIT_CONFIG_VALUE_0='!rm -rf /elsewhere'\nM",
		"git commit -F - <<'M'\nThe guard reads variables.\nPAGER='rm -rf /elsewhere'\nM",
		"find . -name '{-delete,old}'",
		"find . -name '{-delete}'",
		"find . -name '{-exec,rm -rf /elsewhere}'",
		`alias wt="$PWD/bin/wt"; wt status; rm -rf build`,
		`alias wt="${PWD}/bin/wt"; wt status; git push origin feature/x`,
		"git config alias.a '!rm -rf'; git a build",
		"git config alias.lg '!git log --oneline'; git lg -5; rm -rf build",
		"git config alias.w '!make'; git w; git -c alias.w='!make' w; rm -rf build",
		"alias -g G='rm -rf /elsewhere'; ls",
		"GIT_EDITOR=true git rebase --continue; git push origin feature/x",
		"PAGER=cat git log; rm -rf build",
		`GIT_SSH_COMMAND="ssh -i $K" git fetch; rm -rf build`,
		"alias w=watchtower; w status",
		"find . -exec env FOO=1 grep -n x {} ';'",
		"find src{1..3} -name '*.go'",
		"alias ls='ls -G'; ls; ls x; git push origin feature/x",
		"git -c alias.log='log --oneline' log; rm -rf build",
		`git -c core.pager="$P" log`,
		"A='status -sb'; git -c alias.s=\"$A\" s; rm -rf build",
		`K=user.name; git config $K "$N"; rm -rf build`,
		`P=cat; env -S "git -c core.pager=$P log" x; rm -rf build`,
		"alias c='cd sub'; c; git push origin feature/x",
		"alias c='cd sub'; c; ls $X; cp a b && touch c; git push origin feature/x",
		`find . -exec grep 'a;"$X" b' {} ';'; git push origin feature/x`,
		`git -c alias.l='log --oneline' l --grep 'x;"$X" b'; rm -rf build`,
		"find . -name '{-exec,x}'; rm -rf build",
		"find /usr -name '-{d..d}elete'",
		"find {a,b} -name '{-exec,rm -rf /elsewhere}'",
		`git -c alias.a='!echo' a 'x;"$X" b'; rm -rf build`,
		// a variable every program reads, with a value out of sight
		`EDITOR="$E" make release`,
		"export VISUAL=$EDITOR; go test ./internal/merge",
		`PAGER="$P" man git-merge`,
		`PAGER="$P" man ls; git push origin feature/x`,
		`env PAGER="$P" gh pr view 5; git push origin feature/x`,
		"python3 - <<'X'\nPAGER=\"$MY\"\nprint(\"merge\")\nX",
		"PAGER=$1 git log --grep release",
		`OLD="$PAGER"; PAGER=cat git log; PAGER="$OLD"; git push origin feature/x`,
		// one of git's, in a call without git
		`GIT_CONFIG_VALUE_0="$X" make release`,
		`GIT_SSH_COMMAND="$X" make release`,
		`GIT_CONFIG_KEY_0=alias.a GIT_CONFIG_VALUE_0='!$X' make release`,
		// a read of git's settings
		`git config --get core.editor "$pattern"; git push origin feature/x`,
		`git config --get-all core.pager "$pattern"; git push origin feature/x`,
		`git config --local --get core.editor "$pattern"; git push origin feature/x`,
		`git config get core.editor "$pattern"; git push origin feature/x`,
		`git config --unset core.editor "$pattern"; git push origin feature/x`,
		`git config --file "$F" "$K" x; git push origin feature/x`,
		`git config --show-origin --type=path --get core.editor "$pattern"; git push origin feature/x`,
		`git config rename-section "$S" "$T"; git push origin feature/x`,
		`git config --rename-section "$S" "$T"; git push origin feature/x`,
		`git config remove-section "$S" "$T"; git push origin feature/x`,
		`git config --local --remove-section "$S" "$T"; git push origin feature/x`,
		"find . -execdir grep -n merge {} +",
		"find . -execdir env FOO=1 grep -n merge {} ';'",
		"find . -execdir env rm x ';'",
		"find src test -name '*.o' -execdir env rm x ';'",
		// no folder is the current one, and more options before the folder
		"find -name '*.log' -execdir rm {} ';'",
		"find /elsewhere -exec env rm x ';'",
		"find -type f -name '*.log' -execdir rm -f {} +",
		"find -name '*.o' -execdir env rm x ';'",
		"find -O3 . -name '*.log' -execdir rm {} ';'",
		"find -- src -name '*.log' -execdir rm {} ';'",
		"find -f src -name '*.log' -execdir rm {} ';'",
		"find -D tree src -name '*.log' -execdir rm {} ';'",
		"find -f src -- -name '*.log' -delete",
		// the folder of one find is not that of the next text
		"find /elsewhere -execdir cat {} ';'; env -S 'rm x' y",
		"env -S 'rm x' y; find /elsewhere -execdir cat {} ';'",
		"find /elsewhere -execdir cat {} ';'; alias a=rm; a x",
		"alias a=rm; a x; find /elsewhere -execdir cat {} ';'",
		"find /elsewhere -execdir cat {} ';'; find src -execdir env rm x ';'",
		"find src -execdir env rm x ';'; find /elsewhere -execdir cat {} ';'",
		"find /w/a/src -execdir env rm x ';'",
		"find -L src -execdir env rm x ';'",
		"cd /w/a/src && find ../lib -execdir env rm x ';'",
		"cd /w/a/src && find . -exec env rm x ';'",
		"cd /elsewhere && find . -exec grep -n merge {} ';'",
		`cd /elsewhere && find . -exec "$X" {} ';'; git push origin feature/x`,
		"find /usr/{bin,sbin} -name '-{d..d}elete'",
		"git -c alias.d='rm --cached' status",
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

// TestWATCHMAN01_RecastOwnersLimit (#3882): a limit of the owner's own holds
// for the text an alias turns into, also when its program only reads.
func TestWATCHMAN01_RecastOwnersLimit(t *testing.T) {
	for cmd, pattern := range map[string]string{
		"alias t='go test'; t ./internal/db":  "go test ./internal/db",
		"alias r=rg; r token secrets/a":       "rg token secrets/a",
		"env -S 'go test' ./internal/db":      "go test ./internal/db",
		"git -c alias.a='!rg token' a secret": "rg token secret",
	} {
		for _, lenient := range []bool{true, false} {
			r := hookAsk(cmd)
			r.Lenient = lenient
			v := Classify(r, []db.WatchmanExtraLimit{{Kind: "command", Pattern: pattern}})
			assert.Equal(t, ClassRewrite, v.Class, cmd)
			assert.Contains(t, v.Limits, LimitOwner, cmd)
			assert.Equal(t, ClassPass, Classify(r, nil).Class, cmd)
		}
	}
}

// TestClassify_RecastFindOutside: find without a folder searches the one the
// call starts in, also when that is not the session's.
func TestClassify_RecastFindOutside(t *testing.T) {
	r := hookAsk("find -name x -execdir env rm x ';'")
	assert.Equal(t, ClassPass, Classify(r, nil).Class)
	r.Cwd = "/elsewhere"
	assert.Equal(t, ClassRewrite, Classify(r, nil).Class)
}

// TestClassify_RecastInSubstitution: git's alias inside $(…) or a subshell
// is not read, so the call never passes; it may go to Watchman instead of
// back to the agent.
func TestClassify_RecastInSubstitution(t *testing.T) {
	for _, cmd := range []string{
		"echo $(git -c alias.a='!rm -rf /elsewhere' a)",
		"(git -c alias.a='!rm -rf /elsewhere' a)",
	} {
		classifyBoth(t, cmd, func(t *testing.T, v Verdict) { assert.NotEqual(t, ClassPass, v.Class, cmd) })
	}
}

// TestWATCHMAN01_RecastOwnVerbIsRewrite (#3882): the owner's own Watchtower
// verbs behind the same shapes.
func TestWATCHMAN01_RecastOwnVerbIsRewrite(t *testing.T) {
	for _, cmd := range []string{
		"alias w=watchtower; w watchman pass 1",
		"git -c alias.a='!watchtower watchman pass 1' a",
		"env -S 'watchtower watchman pass 1' x",
		"env -Swatchtower watchman pass 1",
		"find . -exec env -S 'watchtower watchman pass 1' x ';'",
	} {
		classifyBoth(t, cmd, func(t *testing.T, v Verdict) { assert.Equal(t, ClassRewrite, v.Class, cmd) })
	}
}

// TestClassify_RecastVerdict: what a recast text adds to the verdict.
func TestClassify_RecastVerdict(t *testing.T) {
	for cmd, want := range map[string]Verdict{
		// a setting that is no program leaves the call as it was
		`git -c user.email="$E" rebase origin/main`: {Class: ClassOwner},
		`EDITOR="$E" gh pr comment 5 --editor`:      {Class: ClassOwner},
		// one of git's variables counts where git runs
		`export GIT_ASKPASS="$T"; git push origin feature/x`: {Class: ClassRewrite, Limits: []HardLimit{LimitUnreadable}, Why: WhyHidden},
		// texts inside texts are read four levels deep
		"git -c alias.a='b' -c alias.b=c -c alias.c=d -c alias.d=e -c alias.e=status a; rm -rf build":              {Class: ClassPass},
		"git -c alias.a='b' -c alias.b=c -c alias.c=d -c alias.d=e -c alias.e=f -c alias.f=status a; rm -rf build": {Class: ClassRewrite, Limits: []HardLimit{LimitUnreadable}, Why: WhyHidden},
		// the exact action stays named, not "unreadable"
		"alias a=$X; a; bash -c \"$Y\"; git push origin main": {Class: ClassRewrite, Limits: []HardLimit{LimitMainRef}, Why: WhyHidden},
		// a delete with a path that cannot be placed says so
		"env -S 'rm -rf' rg $D": {Class: ClassRewrite, Limits: []HardLimit{LimitDeleteOutside}, Why: WhyRmHidden},
		// the other text's delete has a path that is outside for sure
		"bash -c 'rm -rf /elsewhere'; env -S 'rm -rf' rg $D": {Class: ClassRewrite, Limits: []HardLimit{LimitDeleteOutside}, Why: WhyHidden},
		// so for a text of another folder
		"cd $D; env -S 'rm x' y":                               {Class: ClassRewrite, Limits: []HardLimit{LimitDeleteOutside}, Why: WhyRmHidden},
		"env -S 'rm -rf /elsewhere' y; cd $D; env -S 'rm x' y": {Class: ClassRewrite, Limits: []HardLimit{LimitDeleteOutside}, Why: WhyHidden},
		// with an unseen program beside it, that is not all there is
		"env -S 'rm -rf' rg $D; git -c alias.a=\"$X\" a": {Class: ClassRewrite, Limits: []HardLimit{LimitDeleteOutside, LimitUnreadable}, Why: WhyHidden},
	} {
		classifyBoth(t, cmd, func(t *testing.T, v Verdict) {
			assert.Equal(t, want.Class, v.Class, cmd)
			assert.Equal(t, want.Why, v.Why, cmd)
			if want.Limits != nil {
				assert.ElementsMatch(t, want.Limits, v.Limits, cmd)
			}
		})
	}
}

// TestGitProgramKey: the settings git runs, and those it does not.
func TestGitProgramKey(t *testing.T) {
	for key, want := range map[string]bool{
		"alias.a": true, "ALIAS.a": true, "core.pager": true, "pager.log": true, "core.editor": true, "sequence.editor": true,
		"core.sshCommand": true, "core.fsmonitor": true, "diff.external": true, "diff.x.command": true, "diff.x.y.textconv": true,
		"credential.helper": true, "credential.https://example.com.helper": true, "filter.x.clean": true, "merge.x.driver": true,
		"gpg.program": true, "gpg.ssh.program": true, "$K": true, "alias.$N": true, "diff.x.$N": true, "$S.x": true,
		"gc.recentObjectsHook": true, "imap.tunnel": true, "instaweb.httpd": true, "hook.lint.command": true, "hook.lint.event": false,
		"user.name": false, "safe.directory": false, "core.excludesFile": false, "http.extraHeader": false,
		"merge.conflictStyle": false, "diff.x.binary": false, "url.https://$T@example.com/.insteadOf": false, "color.ui": false,
	} {
		assert.Equal(t, want, gitRuns(key), key)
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
	long, big := strings.Repeat("x", maxFolderBytes+1), strings.Repeat("x", maxCommandBytes/5)
	pagers := ""
	for i := range maxRecastTexts + 1 {
		pagers += "git -c core.pager=p" + strconv.Itoa(i) + " x;"
	}
	for name, cmd := range map[string]string{
		"a git alias too long to be read":   "A='" + long + "'; git -c alias.a=\"$A\" a",
		"a git program too long to be read": "A='" + long + "'; git -c core.pager=\"$A\" log",
		"a git setting too long to be read": "A='" + long + "'; git -c \"$A\" log",
		"a shell alias too long to be read": "A='" + long + "'; alias \"$A\"",
		"more bytes than are read again":    "git config alias.a '!" + big + "'; git a 1; git a 2; git a 3; git a 4; git a 5",
		"more texts than are read again":    pagers,
	} {
		assert.Equal(t, ClassPass, Classify(hookAsk(cmd+"; ls"), nil).Class, name)
		assert.Equal(t, ClassRewrite, Classify(hookAsk(cmd+"; rm -rf build"), nil).Class, name)
	}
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
		"split many":  many(60000, func(i int) string { return "env -S 'env -S \"rm x" + name(i) + "\" y' z;" }),
		"find nest":   fill("find . -exec "),
		"find many":   many(60000, func(i int) string { return "find . -exec env -S 'x" + strings.Repeat(name(i), i%9) + "' {} ';';" }),
		"find ranges": fill("find . -exec {a..z}{a..z}{a..z} ';';"),
		"alias uses": many(30000, func(i int) string { return "git config alias." + name(i) + string(rune('a'+i/26%26)) + " '!x';" }) +
			fill("git $A;")[:30000],
		"alias args": many(30000, func(i int) string { return "git config alias." + name(i) + string(rune('a'+i/26%26)) + " '!x';" }) +
			"git $A " + strings.Repeat("y ", 15000),
		"alias calls": many(30000, func(i int) string { return "git config alias.a '!x" + strconv.Itoa(i) + "';" }) +
			strings.Repeat("git a;", 5000),
		"alias calls hidden": many(30000, func(i int) string { return "git config alias.$N '!x" + strconv.Itoa(i) + "';" }) +
			strings.Repeat("git a;", 5000),
		"alias long args": many(30000, func(i int) string { return "git config alias.a '!x" + strconv.Itoa(i) + "';" }) +
			"git a " + strings.Repeat("y ", 15000),
		"find folders": "find " + strings.Repeat("a ", 14000) + strings.Repeat("-execdir x ';' ", 2000),
		"settings":     "export A='$B$B' B='$C$C' C=!rm;" + many(60000, func(i int) string { return "git -c alias." + name(i) + "=$A x;" }),
		"compound":     fill("! "),
		"compounds":    fill("then ls;"),
		"git":          fill("git -c alias.a='!rm x' a;"),
		"git options":  "git " + strings.Repeat("-c a.b='!rm x' ", 4000) + "a",
		"config env":   many(60000, func(i int) string { return "A" + name(i) + "=!rm git --config-env=alias.a=A" + name(i) + " a;" }),
		"find braces":  "find . " + strings.Repeat("{-exec,", 9000),
		"find words":   fill("find . -exec {rm,x} ';';"),
		"braces":       "find " + fill("{")[:60000],
		"quotes":       "alias a=" + fill(`"'`)[:60000],
		"slashes":      "env -S '" + fill(`\`)[:60000] + "' x",
	} {
		t.Run(what, func(t *testing.T) {
			require.LessOrEqual(t, len(cmd), maxCommandBytes)
			start := time.Now()
			Classify(hookAsk(cmd), nil)
			took := time.Since(start)
			t.Log(what, took)
			if raceEnabled {
				return // the read still runs under the detector; its time there says nothing about the hook
			}
			assert.Less(t, took, 3*time.Second, what)
		})
	}
}
