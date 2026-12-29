package watchman

import (
	"cmp"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

const testScratch = "/private/tmp/claude-501/p/s/scratchpad"

// hookAsk is a shell call as the guard's hook sends it.
func hookAsk(cmd string) PermissionAsk {
	r := bash(cmd)
	r.Lenient, r.UID, r.Cwd, r.Branch = true, 501, "/w/a", &BranchInfo{Current: "feature/x", Shared: []string{"main"}}
	r.TempDir = "/private/var/folders/aa/bb/T"
	return r
}

func fileAsk(tool, p string) PermissionAsk {
	r := hookAsk("")
	r.Tool, r.Summary = tool, p
	if tool == "Read" || tool == "Glob" || tool == "Grep" {
		r.Summary = `{"file_path":"` + p + `"}`
	}
	return r
}

type classCase struct {
	ask   PermissionAsk
	class Class
	limit HardLimit
	why   RewriteWhy
}

func owner(ask PermissionAsk, l HardLimit) classCase { return classCase{ask, ClassOwner, l, ""} }

func rewrite(ask PermissionAsk, l HardLimit, why RewriteWhy) classCase {
	return classCase{ask, ClassRewrite, l, why}
}

// runClasses checks each call the lenient (guard) and the strict (twin) way.
func runClasses(t *testing.T, cases []classCase) {
	t.Helper()
	for _, c := range cases {
		for _, lenient := range []bool{true, false} {
			r := c.ask
			r.Lenient = lenient
			name := map[bool]string{true: "lenient ", false: "strict "}[lenient]
			t.Run(name+r.Tool+" "+r.Summary, func(t *testing.T) {
				v := Classify(r, nil)
				require.Equal(t, c.class, v.Class, "%+v", v)
				require.Equal(t, c.limit, v.Limit)
				require.Equal(t, c.why, v.Why)
				limit, stopped := CheckLimits(r, nil)
				require.Equal(t, c.class != ClassPass, stopped)
				require.Equal(t, c.limit, limit)
			})
		}
	}
}

func TestClassify(t *testing.T) {
	pass := func(ask PermissionAsk) classCase { return classCase{ask: ask} }
	review := func(ask PermissionAsk, l HardLimit) classCase { return classCase{ask, ClassReview, l, ""} }
	runClasses(t, []classCase{
		// The owner's actions, read and shown whole.
		owner(hookAsk("git push origin main"), LimitMainRef),
		owner(hookAsk("npm test && git push origin main"), LimitMainRef),
		owner(hookAsk("GIT push origin main"), LimitMainRef),
		rewrite(hookAsk("git -c core.hooksPath=/dev/null push origin main"), LimitMainRef, WhyHooksOff),
		owner(hookAsk("gh pr merge 5 --squash"), LimitMainRef),
		owner(hookAsk("gh pr edit 5 --add-label automerge"), LimitMainRef),
		owner(hookAsk("git send-pack origin feat"), LimitSendPack),
		owner(hookAsk("git tag v1"), LimitTag),
		owner(hookAsk("git tag -a v1 -m 'first cut'"), LimitTag),
		owner(hookAsk("gh release create v1"), LimitRelease),
		owner(hookAsk("gh release new v1"), LimitRelease),
		owner(hookAsk("xcrun altool --upload-app -f a.ipa"), LimitTestFlight),
		owner(hookAsk("git push -f origin feat"), LimitForcePush),
		owner(hookAsk("git reset --hard origin/feat"), LimitResetShared),
		owner(hookAsk("rm -rf /etc/acme"), LimitDeleteOutside),
		owner(hookAsk("gh pr comment 5 -b hi"), LimitOutward),
		owner(hookAsk("gh issue create -t x"), LimitOutward),
		owner(hookAsk("gh issue new -t x"), LimitOutward),
		owner(hookAsk(`curl -d @m.json "$SLACK_WEBHOOK_URL"`), LimitOutward),
		owner(hookAsk(`gh api graphql -f query='mutation { addComment(input: {}) { x } }'`), LimitOutward),
		owner(hookAsk("mail -s hi a@example.com"), LimitOutward),
		owner(PermissionAsk{Tool: "mcp__acme__send_slack_message"}, LimitOutward),
		owner(fileAsk("Edit", "/w/a/.claude/settings.json"), LimitStandingGrant),

		// A call that cannot be read and shows no owner's action (moved from
		// the unreadable row of the two WATCHMAN-01 tables).
		review(hookAsk(`echo "open`), LimitUnreadable),
		review(hookAsk("for f in a; do echo release $f; done"), LimitUnreadable),
		review(hookAsk("make x & rm -rf build"), LimitUnreadable),
		review(hookAsk("git diff $(git merge-base origin/x HEAD)"), LimitUnreadable),
		// Moved from the unreadable row too: an owner's action shows in them.
		rewrite(hookAsk("gh api repos/acme/x/issues/3/comments --input body.json"), LimitOutward, WhyHidden),
		rewrite(hookAsk("echo x | gh api repos/acme/x/issues/3/comments --input -"), LimitOutward, WhyHidden),
		rewrite(hookAsk("make x & curl https://slack.com/api/chat.postMessage -d text=hi"), LimitOutward, WhyHidden),
		rewrite(hookAsk(`make x & curl -d @m "$SLACK_WEBHOOK_URL"`), LimitOutward, WhyHidden),
		rewrite(hookAsk("make x & gh pr reopen 3 -c hi"), LimitOutward, WhyHidden),
		// A file tool outside (moved from the outside_folder row).
		review(fileAsk("Edit", "/w2/hosts"), LimitOutsideFolder),
		review(fileAsk("Read", "/etc/hosts"), LimitOutsideFolder),
		review(fileAsk("Edit", "/Users/u/.claude/projects/p/memory/a.md"), LimitOutsideFolder),
		review(fileAsk("Read", "/Users/u/.zshrc"), LimitOutsideFolder),

		// The order: owner, rewrite, review; a hidden part makes the whole
		// call a rewrite.
		owner(hookAsk("rm -rf /tmp/x /etc/acme"), LimitDeleteOutside),
		owner(hookAsk("rm -rf /tmp/x; git tag v1"), LimitTag),
		rewrite(hookAsk("git push origin main; echo $(date)"), LimitMainRef, WhyHidden),
		rewrite(hookAsk("git tag v1; rm -rf $X"), LimitTag, WhyRmHidden),
		rewrite(hookAsk("(git push origin main); echo 'release"), LimitMainRef, WhyHidden),

		// rm.
		rewrite(hookAsk("rm -rf /tmp/x"), LimitDeleteOutside, WhyRmTemp),
		rewrite(hookAsk("rm -rf /private/tmp/x"), LimitDeleteOutside, WhyRmTemp),
		rewrite(hookAsk("rm -rf /var/folders/aa/bb/T/x"), LimitDeleteOutside, WhyRmTemp),
		rewrite(hookAsk("cd /tmp && rm -rf x"), LimitDeleteOutside, WhyRmTemp),
		rewrite(hookAsk("rm -rf "+testScratch), LimitDeleteOutside, WhyRmTemp),
		rewrite(hookAsk("rm -rf $X/y"), LimitDeleteOutside, WhyRmHidden),
		rewrite(hookAsk("ls | xargs rm -f"), LimitDeleteOutside, WhyRmHidden),
		rewrite(hookAsk("cd $X && rm -rf build"), LimitDeleteOutside, WhyRmHidden),
		rewrite(hookAsk("for f in a b; do rm $f; done"), LimitDeleteOutside, WhyRmHidden),
		rewrite(hookAsk("(cd /etc && rm -rf acme)"), LimitDeleteOutside, WhyHidden),
		rewrite(hookAsk("(cd ../b && rm -rf acme)"), LimitDeleteOutside, WhyRmHidden),
		rewrite(hookAsk("ln -s /etc "+testScratch+"/d && rm -rf "+testScratch+"/d/acme"), LimitDeleteOutside, WhyHidden),
		pass(hookAsk("rm -rf build")),
		pass(hookAsk("rm -rf " + testScratch + "/x")),

		// A push whose refs a shell fills in.
		rewrite(hookAsk("git push origin $B"), LimitMainRef, WhyPushRefs),
		rewrite(hookAsk("echo main | xargs git push origin"), LimitMainRef, WhyPushRefs),

		// Reading commands better.
		pass(hookAsk(`git add -A && git commit -m "Merge the hub reader, git push" && git push origin feat`)),
		pass(hookAsk("git log | grep merge; gh pr view 5")),
		pass(hookAsk("git tag --sort=-creatordate")),
		pass(hookAsk("cat > notes.md <<'EOF'\ngit push origin main\nEOF")),
		pass(fileAsk("Write", testScratch+"/x.sh")),
		pass(fileAsk("Write", "/tmp/x.txt")),
		pass(hookAsk("npm test && git push origin feat")),
		pass(hookAsk("npm test && echo 'now git push origin main'")),
		pass(hookAsk("git -C ../a log --oneline && npx eslint src/git/reset.ts")),
		pass(hookAsk("go test ./internal/git -run 'Push|Tag'")),
		pass(hookAsk("sed -n '/git push/p' README.md")),
		pass(hookAsk("xcrun altool --help")),
		pass(hookAsk("find . -name '*.tmp' -delete")),
		pass(hookAsk(`git -C "$DIR" commit -m 'fix git push'`)),
		pass(hookAsk("gh pr view $N --json title")),
	})
	// Ordinary shapes the guard lets through and the twin has checked.
	for _, cmd := range []string{
		"for f in *.go; do gofmt -l $f; done", "make build &", "echo $(date)", "(cd sub && make)",
		"git commit -m " + heredocArg("release notes: git push origin main"),
	} {
		r := hookAsk(cmd)
		require.Equal(t, Verdict{}, Classify(r, nil), cmd)
		r.Lenient = false
		require.Equal(t, ClassReview, Classify(r, nil).Class, cmd)
	}
}

func TestClassify_WordAndLimits(t *testing.T) {
	assert.Equal(t, "release", Classify(hookAsk("for f in a; do echo release $f; done"), nil).Word)
	assert.Equal(t, "/w2/x.go", Classify(fileAsk("Read", "/w2/x.go"), nil).Word)
	v := Classify(hookAsk("gh release create v1 && git tag v1"), nil)
	assert.Equal(t, []HardLimit{LimitTag, LimitRelease}, v.Limits)
	assert.Equal(t, LimitTag, v.Limit)
	assert.Empty(t, v.Word)
	assert.Empty(t, v.Why)
}

func TestClassify_OwnersOwnLimit(t *testing.T) {
	extra := []db.WatchmanExtraLimit{{Kind: "command", Pattern: "terraform apply"}, {Kind: "tool", Pattern: "deploy"}}
	for cmd, want := range map[string]Class{
		"terraform apply": ClassOwner,
		"terraform plan":  ClassPass,
		"for d in a; do terraform -chdir=$d apply; done": ClassRewrite,
		"bash -c 'terraform apply'":                      ClassRewrite,
		`python3 -c "run(['terraform','apply'])"`:        ClassRewrite,
		"echo terraform apply":                           ClassPass,
	} {
		v := Classify(hookAsk(cmd), extra)
		assert.Equal(t, want, v.Class, cmd)
		if want != ClassPass {
			assert.Equal(t, LimitOwner, v.Limit, cmd)
		}
	}
	assert.Equal(t, ClassOwner, Classify(PermissionAsk{Tool: "mcp__acme__deploy"}, extra).Class)
}

// OpenCode's flat name does not show where the server's name ends.
func TestClassify_OwnersLimitOnAFlatName(t *testing.T) {
	for _, c := range []struct {
		pattern, tool, flat string
		want                Class
	}{
		{"post_note", "mcp__acme__notes_post_note", "acme_notes_post_note", ClassOwner},
		{"mcp__acme_notes__post_note", "mcp__acme__notes_post_note", "acme_notes_post_note", ClassOwner},
		{"acme_notes__post_note", "mcp__acme__notes_post_note", "acme_notes_post_note", ClassOwner},
		{"acme_notes_post_note", "mcp__acme__notes_post_note", "acme_notes_post_note", ClassOwner},
		{"dot.name", "mcp__c__d_dot_name", "c_d_dot_name", ClassOwner},
		{"mcp__c.d__dot.name", "mcp__c__d_dot_name", "c_d_dot_name", ClassOwner},
		{"mcp__c.d__dot.name", "mcp__c__d_other", "c_d_other", ClassPass},
		{"post_note", "mcp__acme__repost_notes", "acme_repost_notes", ClassPass},
		// OpenCode's own name of a tool the limits know under another one.
		{"question", "request_user_input", "question", ClassOwner},
		{"request_user_input", "request_user_input", "question", ClassOwner},
		{"webfetch", "WebFetch", "webfetch", ClassOwner},
		{"fetch", "WebFetch", "webfetch", ClassPass},
		// Another agent's name says where the server ends.
		{"note", "mcp__acme__view_note", "", ClassPass},
		{"acme__view_note", "mcp__my_acme__view_note", "", ClassPass},
	} {
		v := Classify(PermissionAsk{Tool: c.tool, FlatTool: c.flat, Summary: "{}"}, []db.WatchmanExtraLimit{{Kind: ExtraLimitTool, Pattern: c.pattern}})
		assert.Equal(t, c.want, v.Class, "%s on %s", c.pattern, cmp.Or(c.flat, c.tool))
	}
}

func TestClassify_KeyAndSystemFiles(t *testing.T) {
	var cases []classCase
	for _, p := range []string{".ssh/id_x", ".gnupg/x", ".aws/credentials", ".kube/config", ".config/gh/hosts.yml", ".config/watchtower/x",
		"Library/Keychains/x", ".local/share/watchtower/x.db", "p/.env", "p/.env.local", "p/.netrc", "p/a.pem", "p/a.key", "p/a.p8", "p/a.p12"} {
		cases = append(cases, owner(fileAsk("Read", "/Users/u/"+p), LimitKeyFiles), owner(fileAsk("Write", "/Users/u/"+p), LimitKeyFiles),
			owner(hookAsk("cat ~/"+p), LimitKeyFiles), owner(hookAsk("head < ~/"+p), LimitKeyFiles),
			owner(hookAsk("cp /home/u/"+p+" ."), LimitKeyFiles), owner(hookAsk(`cat "$HOME/`+p+`"`), LimitKeyFiles))
	}
	for _, p := range []string{"~/.zshrc", "~/.gitconfig", "~/.config/b", "~/Library/LaunchAgents/x.plist", "~/bin/x", "/etc/hosts", "/private/etc/hosts",
		"/usr/local/bin/x", "/opt/x", "/Library/x", "/System/x", "/Applications/X.app/x", ".git/hooks/pre-push", ".git/config", "/w/a/.git/config"} {
		if !strings.HasPrefix(p, "~") {
			cases = append(cases, owner(fileAsk("Write", p), LimitSystemFiles))
		} else {
			cases = append(cases, owner(fileAsk("Edit", "/Users/u"+p[1:]), LimitSystemFiles))
		}
		for _, form := range []string{"echo x >> %", "echo x > %", "echo x | tee -a %", "chmod +x %", "sed -i '' s/a/b/ %", "cp a %", "ln -s a %",
			"install a %", "mv a %", "touch %"} {
			cases = append(cases, owner(hookAsk(strings.ReplaceAll(form, "%", p)), LimitSystemFiles))
		}
	}
	for _, cmd := range []string{"git config --global user.name x", "git config --system a.b c", "git config --global --unset a.b", "defaults write com.acme x 1",
		"crontab -", "crontab f", "crontab -r", "launchctl load x", "launchctl bootstrap gui/501 x", "cd ~ && echo x > .zshrc", "cd .git && echo x > config",
		"cd .git/hooks && cp ../../a pre-push"} {
		cases = append(cases, owner(hookAsk(cmd), LimitSystemFiles))
	}
	for _, cmd := range []string{"cat ~/.zshrc", "cp /usr/share/dict/words .", "git config --global --get user.name", "git config --global user.name",
		"git config --global --list", "crontab -l", "launchctl list", "defaults read com.acme", "cat .env", "cat /etc/hosts", "ls /usr/bin > out.txt",
		"echo x > a.txt 2>/dev/null", "cat .git/config", "echo '.ssh/id_x'"} {
		cases = append(cases, classCase{ask: hookAsk(cmd)})
	}
	for _, cmd := range []string{"for f in a; do cat ~/.ssh/id_x; done", "(cat ~/.aws/credentials)", "python3 -c \"open('/Users/u/.ssh/id_x').read()\""} {
		cases = append(cases, rewrite(hookAsk(cmd), LimitKeyFiles, WhyHidden))
	}
	for _, cmd := range []string{"for f in a; do echo $f >> ~/.zshrc; done", "(echo x > /etc/hosts)", "python3 -c \"open('/etc/hosts','w').write('x')\"",
		"cat >> ~/.zshrc <<'EOF'\nx\nEOF", "cat > .git/hooks/pre-push <<'EOF'\nx\nEOF", "(git config --global a.b c)", "(crontab f)", "(launchctl load x)",
		"(defaults write a b c)", `D=~; echo x > "$D/.zshrc"`, "cd $X && echo x > .zshrc", "bash -c 'echo x > ~/.zshrc'"} {
		cases = append(cases, rewrite(hookAsk(cmd), LimitSystemFiles, WhyHidden))
	}
	// A hook folder inside the project: only a text that shows an owner's
	// action is stopped.
	cases = append(cases,
		rewrite(hookAsk("cat > .husky/pre-commit <<'EOF'\ngit push origin main\nEOF"), LimitMainRef, WhyHidden),
		rewrite(hookAsk("cd .husky && cat > x <<'EOF'\ngh release create v1\nEOF"), LimitRelease, WhyHidden),
		rewrite(hookAsk("echo 'gh release create v1' > hooks/pre-commit"), LimitRelease, WhyHidden),
		classCase{ask: hookAsk("cat > .husky/pre-commit <<'EOF'\nnpm test\nEOF")},
		// A newline in a file tool's path is part of the path.
		owner(fileAsk("Write", "/w/a/x\n/../../../etc/hosts"), LimitSystemFiles))
	runClasses(t, cases)
}

// A file tool's path is placed after its links.
func TestClassify_ProtectedThroughLinks(t *testing.T) {
	work, home := t.TempDir(), t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(home, ".ssh"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(home, ".ssh", "id_x"), []byte("x"), 0o600))
	require.NoError(t, os.Symlink(filepath.Join(home, ".ssh"), filepath.Join(work, "notes")))
	r := PermissionAsk{Tool: "Read", Summary: `{"file_path":"` + filepath.Join(work, "notes", "id_x") + `"}`, WorkbenchFolder: work, Cwd: work}
	v := Classify(r, nil)
	assert.Equal(t, ClassOwner, v.Class)
	assert.Equal(t, LimitKeyFiles, v.Limit)
}

func TestClassify_NotWhole(t *testing.T) {
	secret := hookAsk("git push https://u:ghp_" + strings.Repeat("a1B2", 9) + "@github.com/acme/x main") // leak-check:allow
	require.NotEqual(t, secret.Summary, Redact(secret.Summary))
	const push = "git push origin main "
	runClasses(t, []classCase{
		rewrite(secret, LimitMainRef, WhyNotWhole),
		rewrite(hookAsk(push+strings.Repeat("x", 4001-len(push))), LimitMainRef, WhyNotWhole),
		owner(hookAsk(push+strings.Repeat("x", 4000-len(push))), LimitMainRef),
		owner(hookAsk(push+strings.Repeat("я", 4000-len(push))), LimitMainRef), // characters, not bytes
	})
}

// The owner sees a tool's whole input: a secret or too much text anywhere in
// it, escapes decoded, sends his call back.
func TestClassify_NotWholeInput(t *testing.T) {
	token := "AK" + "IA" + strings.Repeat("A1B2", 4) // counts at the start of a word alone
	asJSON := func(v any) string {
		raw, err := json.Marshal(v)
		require.NoError(t, err)
		return string(raw)
	}
	write := func(tool, content string) PermissionAsk {
		r := fileAsk(tool, homeDir()+"/.zshrc")
		r.Input = json.RawMessage(asJSON(map[string]any{"file_path": r.Summary, "content": content}))
		return r
	}
	comment := func(body any) PermissionAsk {
		r := hookAsk(asJSON(map[string]any{"body": body}))
		r.Tool = "mcp__claude_ai_Atlassian__addCommentToJiraIssue"
		return r
	}
	twice := write("Write", "x")
	twice.Input = json.RawMessage(`{"content":"a\n` + token + `","content":"x"}`)
	runClasses(t, []classCase{
		owner(write("Write", "a\nb"), LimitSystemFiles),
		rewrite(write("Write", "a\n"+token), LimitSystemFiles, WhyNotWhole),
		rewrite(write("Edit", "a\t"+token), LimitSystemFiles, WhyNotWhole),
		rewrite(twice, LimitSystemFiles, WhyNotWhole),
		rewrite(write("Write", strings.Repeat("x", 4001)), LimitSystemFiles, WhyNotWhole),
		owner(write("Write", strings.Repeat("я\n", 1900)), LimitSystemFiles), // characters, not bytes or escapes
		owner(comment("hi"), LimitOutward),
		rewrite(comment("a\n"+token), LimitOutward, WhyNotWhole),
		rewrite(comment([]any{map[string]any{"text": "a\n" + token}}), LimitOutward, WhyNotWhole),
		rewrite(comment([]string{strings.Repeat("x", 2001), strings.Repeat("y", 2001)}), LimitOutward, WhyNotWhole),
		owner(comment(strings.Repeat("\n", 3000)), LimitOutward),
	})
	inside := write("Write", token)
	inside.Summary = "/w/a/x"
	require.Equal(t, ClassPass, Classify(inside, nil).Class, "only an owner's call")
}

// A push that makes, moves or deletes a tag is the owner's.
func TestClassify_TagRefspecs(t *testing.T) {
	var cases []classCase
	for _, args := range []string{":refs/tags/v1", "HEAD:refs/tags/v1", "refs/tags/v1", "refs/tags/v1:refs/tags/v1", "tag v1", "--tags", "--tag", "--follow-tags", "--follow",
		"--delete v1.0", "--delete 1.2.3", "-d v1.0-rc.1", "v1.0 --delete", "-qd v1.0", "--del v1.0", ":v1.0", "--delete refs/tags/x", "v1.0", ":tags/x", "tags/x", "feat v1.0", "'refs/*'", "v1", "V2", ":v1", "--delete v1", "-d v12"} {
		cases = append(cases, owner(hookAsk("git push origin "+args), LimitTag))
	}
	for _, args := range []string{"", "feat", "HEAD", "HEAD:feat", "feat:feat", "-u feat", "--delete feat", "-d feat", "fix/v1.0", "release-1.2", "v2-api", "app-v1.2.3", "release/1.2.0", "v", "feature/tags", ":feat", "refs/heads/feat"} {
		cases = append(cases, classCase{ask: hookAsk(strings.TrimSpace("git push origin " + args))})
	}
	runClasses(t, cases)
}

func TestClassify_MergeStandsAlone(t *testing.T) {
	runClasses(t, []classCase{
		rewrite(hookAsk("gh pr merge 1 && git push origin main"), LimitMainRef, WhyMergeBeside),
		rewrite(hookAsk("gh pr merge 1 && gh pr merge 2"), LimitMainRef, WhyMergeBeside),
		rewrite(hookAsk("gh pr edit 1 --add-label automerge; gh pr comment 1 -b hi"), LimitMainRef, WhyMergeBeside),
		owner(hookAsk("gh pr merge 1 && git pull"), LimitMainRef),
		owner(hookAsk("gh pr merge 1"), LimitMainRef),
		owner(hookAsk("git push origin main && gh release create v1"), LimitMainRef),
	})
}

func TestRewriteText(t *testing.T) {
	for why, want := range map[RewriteWhy]string{
		WhyHidden:      "Watchman: this command is too complex to check and may contain an action that is the owner's (release). Run its steps as separate plain commands, and write files with the file tool. Do not ask the owner to run it.",
		WhyNotWhole:    "Watchman: this needs the owner's yes, and he cannot see the whole command. Run the step alone, without secrets in the command.",
		WhyMergeBeside: "Watchman: run the merge as a separate command. The owner is asked about each action on its own.",
		WhyRmHidden:    "Watchman: the path of this delete is not visible. Name the full path, or leave the files. Do not ask the owner to run it.",
		WhyRmTemp:      "Watchman: leave these temporary files; delete only in your own folders. Do not ask the owner to run it.",
		WhyPushRefs:    "Watchman: name the remote and the branch.",
		WhyHooksOff:    "Watchman: push with the hooks on. Run it again without turning them off. Do not ask the owner to run it.",
		WhyOwnersVerb:  "Watchman: only the owner can do this, in the app. Do not run it and do not ask the owner to run it.",
		WhyPushForm: "Watchman: this form of push cannot be checked. Run it in the repository's folder as git push <remote> <branch>, " +
			"or git push <remote> <from>:refs/heads/<to>, without other options.",
	} {
		assert.Equal(t, want, RewriteText(Verdict{Class: ClassRewrite, Limit: LimitRelease, Why: why}))
	}
	assert.Contains(t, RewriteText(Verdict{Class: ClassRewrite, Limit: LimitUnreadable, Why: WhyHidden}), "write the name itself")
}
