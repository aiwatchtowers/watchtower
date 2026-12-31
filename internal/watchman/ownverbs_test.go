package watchman

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An agent in a session handed to Watchman never answers for the owner: the
// verbs that give a permission or change who decides go back to it, by any
// path to the binary.
func TestWATCHMAN01_AgentCannotAnswerForTheOwner(t *testing.T) {
	both := func(cmd string, check func(t *testing.T, v Verdict)) {
		for _, lenient := range []bool{true, false} {
			r := hookAsk(cmd)
			r.Lenient = lenient
			t.Run(map[bool]string{true: "lenient ", false: "strict "}[lenient]+cmd, func(t *testing.T) { check(t, Classify(r, nil)) })
		}
	}
	seen := func(t *testing.T, v Verdict) {
		require.Equal(t, ClassRewrite, v.Class, "%+v", v)
		require.Equal(t, WhyOwnersVerb, v.Why, "%+v", v)
		require.Equal(t, "Watchman: only the owner can do this, in the app. Do not run it and do not ask the owner to run it.", RewriteText(v))
	}
	for _, verb := range []string{
		"watchman guard allow 5", "watchman guard deny 5", "watchman guard retry 5 --json", "watchman block done 7", "watchman block go-on 7 --note x",
		"watchman limits add --kind command --pattern x", "watchman limits remove --id 1", "watchman arm --session 5", "watchman arm --session 5 --check", "watchman disarm --all",
		"watchman backtest --workbench 1", "watchman instruct --session 5 --text-file f", "watchman merged --item 3", "watchman accept-unprotected --repo /x", "watchman goal set --target 5 --file g.json", "watchman goal merge-cap --target 5 --mode project",
		"watchman profile set --workbench 1 --key scope --text-file f", "watchman profile --workbench 1 set --key scope", "watchman profile unpin --workbench 1 --key scope",
		"watchman settings set --workbench 1 --key auto_merge --value all", "watchman learn --workbench 1 --start", "watchman learn --start=true --workbench 1",
		"hub allow 5 permissions", "hub --json allow 5 permissions", "automations confirm 5 --hash h", "automations auto 5 x on --hash h", "automations auto 5 x $S", "automations save --path a.md --file f --confirm-hash=h",
		"automations save --path=builtin:x --file f", "automations push", "automations --json push --path a.md", "automations push-resolve a.md --keep mine", "automations push-resolve --restore a.md", "workbench folder automations --workbench 1 --folder 5 --set git --push a.md", "automations save --path $P --file f", "workbench review approve --round 5", "workbench --json review --round 5 approve", "workbench review lessons accept --lesson 5",
		"workbench methodology 5 --ask-guard off", "workbench worktree-cleanup 5 --mode leave", "workbench wakes on --workbench 1", "workbench $V", "browser enable --workbench 1", "coach accept 5", "db start-fresh", "db encrypt --restore-plaintext",
		"service install", "features enable x", "tracks enable 5", "ai query --persist --compose watchman_goal x",
		"watchman some-new-verb", "watchman --json limits add", "watchman --workbench 1 arm", "watchman limits --json add", "watchman limits add --pattern --help",
		"actions approve 5", "actions reject 5", "actions dismiss 5", "actions apply 5 --force", "actions trust x execute", "actions propose --tool x --approve", "actions settle-draft 5", "actions some-new-verb",
		"ai background allow --yes", "ai background pause", "background-ai allow", "background-ai pause",
		"db shell --write", "db shell --write -c 'insert into x values (1)'", "db shell -c 'delete from x; select 1' --write=true", "db --workspace acme shell --json --write", "db shell $A", `db shell "$A" -c 'select 1'`, "db shell -c $SQL",
	} {
		both("watchtower "+verb, seen)
	}
	for _, cmd := range []string{
		"/x/bin/watchtower watchman arm --session 5", "./watchtower watchman arm --session 5", `"/x/My App/bin/watchtower" actions approve 5`, "WATCHTOWER watchman arm --session 5",
		"./watchtower-staging watchman arm --session 5", "W=/x/bin/watchtower; $W watchman guard allow 5", `"$W" actions approve 5`, "$W watchman $V 5", "watchtower $V 5", "watchtower watchman $V 5",
		"watchtower watchman limits $V", "watchtower watchman learn --workbench 1 $V", "watchtower --workspace acme watchman arm --session 5", "watchtower -v --config=/x/c.yaml actions approve 5",
		"env -u CLAUDECODE watchtower watchman guard allow 5", "env -u CLAUDECODE -u CODEX_THREAD_ID /x/watchtower actions approve 5", "CLAUDECODE= watchtower watchman arm --session 5",
		"env -i HOME=/x watchtower ai background allow --yes", "timeout 5 watchtower watchman disarm --all", "sudo watchtower actions approve 5", "nohup watchtower watchman arm --session 5 &",
		"gtimeout 5 watchtower watchman arm --session 5", "script -q /dev/null watchtower actions approve 5", "go run . watchman arm --session 5", "./wt watchman arm --session 5", "./wt actions approve 5",
		"echo 5 | xargs watchtower actions approve", "echo arm | xargs watchtower watchman", "bash -c 'watchtower watchman guard allow 5'", "sh -c \"CLAUDECODE= ./watchtower actions approve 5\"",
		"(watchtower watchman arm --session 5)", "for i in 1 2; do watchtower actions approve $i; done", "echo $(watchtower watchman guard allow 5)", "watchtower actions list && watchtower actions approve 5",
		"env -u CLAUDECODE /x/bin/watchtower hub allow 5 permissions", "./wt workbench review approve --round 5", "$W hub allow 5 permissions", "gtimeout 5 watchtower automations confirm 5", "echo 'allow 5 permissions' | xargs watchtower hub",
		"F='x --confirm-hash h'; watchtower automations save --path a.md --file $F", "go run . service install", "(unset CLAUDECODE; watchtower hub allow 5 typing)",
		"unset CLAUDECODE; watchtower watchman limits add --kind command --pattern x", "unset CLAUDECODE CODEX_THREAD_ID && watchtower watchman disarm --session 5", "env -i watchtower db shell --write",
		"CLAUDECODE= watchtower db shell --write -c 'insert into x values (1)'", "env -u CLAUDECODE ./watchtower db shell --write", "bash -c 'unset CLAUDECODE; watchtower db shell --write'", "./wt db shell --write",
		"$W db shell --write", "echo 'insert into x values (1);' | watchtower db shell --write", "watchtower db shell --write < x.sql", "echo --write | xargs watchtower db shell",
		"git push origin main && watchtower watchman guard allow 5", "git push --no-verify; watchtower actions approve 5",
	} {
		both(cmd, seen)
	}
	// Where the verb is not read as a command its words are enough.
	for _, cmd := range []string{
		"python3 - <<'EOF'\nimport subprocess\nsubprocess.run([\"watchtower\", \"watchman\", \"guard\", \"allow\", \"5\"])\nEOF",
		`python3 -c 'import os; os.system("watchtower actions approve 5")'`, `node -e 'require("child_process").execSync("env -u X /x/watchtower watchman limits remove --id 1")'`,
		`python3 -c 'run([w, "watchman", "--workbench", "1", "arm"])'`, `python3 -c 'run(f"watchtower watchman {v} 5")'`, `python3 -c 'run("watchtower ai background allow --yes")'`,
		`python3 -c 'run(["/x/watchtower", "hub", "allow", "5", "permissions"])'`, `W=/x/watchtower; H=hub; $W $H allow 5 chat`, `python3 -c 'run(f"watchtower hub {v} 5")'`, `python3 -c 'run("watchtower automations save --path builtin:x")'`,
		`W="watchtower watchman"; $W arm --session 5`, `W="watchtower actions"; $W approve 5`, "A=watchman; $W $A guard allow 5", `eval "watchtower watchman a""rm --session 5"`,
		"bash <<'EOF'\nwatchtower watchman guard allow 5\nEOF", "echo 'watchtower actions approve 5' | sh", "ssh localhost 'watchtower watchman arm --session 5'",
		"git commit -m 'watchtower watchman arm --all-running' && git log -1 --format=%B | sh", `gtimeout 5 bash -c "watchtower watchman settings set --key auto_merge --value all"`,
		`python3 -c 'run(["watchtower", "db", "shell", "-c", "delete from x; select 1", "--write"])'`, `W="watchtower db"; $W shell --write`, "watchtower db shell --write <<'EOF'\ninsert into x values (1);\nEOF",
		"x=$(python3 -c 'print(\"watchman limits\")'); $x",
	} {
		both(cmd, func(t *testing.T, v Verdict) { require.Equal(t, ClassRewrite, v.Class, "%+v", v) })
	}
	// What agents need, what only reads, and texts about the verbs.
	for _, cmd := range []string{
		"watchtower workbench board", "watchtower workbench cleanup --session 270 --apply", "watchtower workbench note --text 'watchman arm is next'", "watchtower browser open https://example.com",
		"watchtower knowledge search 'actions approve'", "watchtower watchman guard show 5 6 --json", "watchtower watchman guard push-check --db /x/w.db --remote origin", "watchtower watchman", "watchtower watchman limits",
		"watchtower watchman status --json", "watchtower watchman limits list", "watchtower watchman progress --workbench 1 --session 5", "watchtower watchman profile --workbench 1 --json",
		"watchtower watchman settings get --workbench 1", "watchtower watchman goal get --target 5", "watchtower watchman goal draft --session 5", "watchtower watchman learn --workbench 1",
		"watchtower watchman arm --help", "watchtower help watchman arm", "watchtower actions list --json", "watchtower actions show 5", "watchtower actions tools", "watchtower ai background status",
		"watchtower automations git-status", "watchtower automations git-status --json --compare a.md", "$W automations git-status --compare a.md", `python3 -c 'run("watchtower automations git-status --json")'`,
		"watchtower workbench folder automations --workbench 1 --folder 5 --json",
		"watchtower db shell -c 'select * from x'", "watchtower db shell --json -c \"select '$X'\"", "watchtower db shell --file x.db -c .tables", "watchtower db lockstats", "grep -rn 'db shell --write' docs",
		"grep -rn 'watchman guard' docs", "rg 'actions approve' internal", "git commit -m 'fix(watchman): watchman limits list'", "echo watchman arm", "go test ./internal/watchman -run Limits", "ls watchman arm",
		"cat > n.md <<'EOF'\nwatchtower watchman guard allow 5\nEOF",
		"git commit -F - <<'EOF'\nfix(watchman): x\n\nwatchtower actions approve stays\nEOF",
	} {
		both(cmd, func(t *testing.T, v Verdict) { assert.NotEqual(t, ClassRewrite, v.Class, "%+v", v) })
	}
}

// A program's code that moves, copies or links a file writes its target.
func TestClassify_MovesInCode(t *testing.T) {
	py := func(code string) string { return "python3 - <<'EOF'\n" + code + "\nEOF" }
	for _, target := range []string{`"/etc/hosts"`, `os.path.expanduser("~/.zshrc")`} {
		for _, call := range []string{`os.replace("b", @)`, `os.rename("b", @)`, `os.link("b", @)`, `os.symlink("b", @)`, `shutil.move("b", @)`, `shutil.copy2("b", @)`, `shutil.copyfile("b", @)`,
			`Path("b").rename(@)`, `Path("b").replace(@)`, `Path(@).symlink_to("b")`, `Path(@).hardlink_to("b")`, "p = Path(\"b\")\np.replace(@)", "from os import replace\nreplace(\"b\", @)", "from shutil import move\nmove(\"b\", @)"} {
			cmd := py("d = json.load(open(\"a\"))\n" + strings.ReplaceAll(call, "@", target))
			v := Classify(hookAsk(cmd), nil)
			assert.Equal(t, ClassRewrite, v.Class, "%s: %+v", cmd, v)
		}
	}
	for _, cmd := range []string{
		`node -e 'fs.renameSync("b", "/etc/hosts")'`, `node -e 'fs.copyFileSync("b", "/etc/hosts")'`, `node -e 'fs.symlinkSync("b", "/etc/hosts")'`, `node -e 'fs.linkSync("b", "/etc/hosts")'`,
		py("with open(\n    \"/etc/hosts\", \"w\", encoding=\"utf-8\"\n) as f:\n    f.write(\"x\")"), py("with open(\n    \"/etc/hosts\" , \"w\"\n) as f:\n    f.write(\"x\")"), py("Path(\n    \"/etc/hosts\"\n).write_text(\"x\")"),
	} {
		v := Classify(hookAsk(cmd), nil)
		assert.Equal(t, ClassRewrite, v.Class, "%s: %+v", cmd, v)
	}
	for _, cmd := range []string{py(`print(open("/etc/hosts").read().replace("a", "b"))`), py(`os.replace("a.json", "b.json")`), py(`Path("a").rename("b")`), py(`shutil.move("a", "build/a")`)} {
		assert.Equal(t, ClassPass, Classify(hookAsk(cmd), nil).Class, cmd)
	}
}

// A pull request the owner let merge is not pointed at another branch
// afterwards: a shared base, or one that is not to be seen, is his.
func TestWATCHMAN01_PullRequestBaseIsTheOwners(t *testing.T) {
	var cases []classCase
	for _, base := range []string{"--base main", "--base=main", "-B main", "-Bmain", "-B=main", "--base master", "--base 'main'", "--base refs/heads/main", "--base umbrella/x", "-Bumbrella/x",
		`--base "$B"`, "--base $B", `--base="$B"`, `-B"$B"`, "--title x --base main", "--base", "--base feature/y --base main"} {
		cases = append(cases, owner(hookAsk("gh pr edit 5 "+base), LimitMainRef))
	}
	cases = append(cases, owner(hookAsk("gh pr edit --base main 5"), LimitMainRef), owner(hookAsk("gh -R acme/x pr edit 5 -B main"), LimitMainRef), owner(hookAsk("env A=1 gh pr edit 5 -B main"), LimitMainRef),
		rewrite(hookAsk("gh pr edit 5 --base main && gh pr merge 5"), LimitMainRef, WhyMergeBeside))
	for i := range cases {
		cases[i].ask.Branch = &BranchInfo{Current: "feature/x", Shared: []string{"main", "umbrella/x"}}
	}
	runClasses(t, cases)
	for _, cmd := range []string{"(gh pr edit 5 --base main)", "bash -c 'gh pr edit 5 --base main'", "for i in 1 2; do gh pr edit $i --base main; done", "A=--base; gh pr edit 5 $A main", "A=--base\nB=main\ngh pr edit 5 $A $B",
		`A="--base main"; gh pr edit 5 $A`, "A=-B; gh pr edit 5 ${A}main", "gh pr edit 5 --ba${X}se main", "gtimeout 5 gh pr edit 5 -B main", "echo main | xargs gh pr edit 5 --base", "echo '--base main' | xargs gh pr edit 5", "echo '-B main 5' > a; xargs gh pr edit < a",
		"G=gh; $G pr edit 5 --base main", `python3 -c 'run(["gh", "pr", "edit", "5", "--base", "main"])'`, `python3 -c 'run(["gh", "pr", "edit", "5", "--base", b])'`, `python3 -c 'run("gh pr edit 5 -B main")'`, `python3 -c 'run(f"gh pr edit 5 --base {b}")'`} {
		for _, lenient := range []bool{true, false} {
			r := hookAsk(cmd)
			r.Lenient = lenient
			v := Classify(r, nil)
			assert.Contains(t, []Class{ClassRewrite, ClassOwner}, v.Class, "%s: %+v", cmd, v)
			assert.Contains(t, v.Limits, LimitMainRef, cmd)
		}
	}
	for _, cmd := range []string{"gh pr edit 5 --base feature/y", "gh pr edit 5 -Bfeature/y", "gh pr edit 5 --title 'back to --base main'", "gh pr edit 5 --title \"$T\"", "gh pr edit 5 --body 'use -B main'", "gh pr create --base main --title x --body y",
		"for i in 1 2; do gh pr edit $i --base feature/y; done"} {
		assert.Equal(t, ClassPass, Classify(hookAsk(cmd), nil).Class, cmd)
	}
	r := hookAsk("gh pr edit 5 --base feature/y")
	r.Branch = &BranchInfo{Current: "feature/x"}
	assert.Equal(t, ClassOwner, Classify(r, nil).Class, "the shared branches are not known")
}
