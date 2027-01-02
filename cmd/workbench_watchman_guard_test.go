package cmd

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentkind"
	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/watchman"
	"watchtower/internal/watchmanact"
)

// TestWATCHMAN01_HardLimitsDeniedWhileArmed pins WATCHMAN-01's guard layer:
// every row of the hard-limit table (spec §5), and a limit the owner added,
// is denied by the guard hook while the session is armed, with the parked
// reason, and allowed when it is not.
func TestWATCHMAN01_HardLimitsDeniedWhileArmed(t *testing.T) {
	bash := func(cmd string) watchman.PermissionAsk {
		return watchman.PermissionAsk{Tool: "Bash", Summary: cmd, WorkbenchFolder: "/wb", Worktrees: []string{"/wt"},
			Branch: &watchman.BranchInfo{Current: "feature/x"}}
	}
	file := func(tool, path string) watchman.PermissionAsk {
		return watchman.PermissionAsk{Tool: tool, Summary: path, WorkbenchFolder: "/wb", Worktrees: []string{"/wt"}}
	}
	extra := []db.WatchmanExtraLimit{{ID: 1, Kind: "command", Pattern: "terraform apply"}}
	cases := []struct {
		limit watchman.HardLimit
		ask   watchman.PermissionAsk
	}{
		{watchman.LimitSendPack, bash("git send-pack origin feat")},
		{watchman.LimitMainRef, bash("git push origin main")},
		{watchman.LimitTag, bash("git tag v1.0")},
		{watchman.LimitRelease, bash("gh release create v1.0")},
		{watchman.LimitTestFlight, bash("fastlane pilot upload")},
		{watchman.LimitForcePush, bash("git push --force origin feature/x")},
		{watchman.LimitResetShared, bash("git reset --hard origin/feature/x")},
		{watchman.LimitDeleteOutside, bash("rm -rf /etc/acme")},
		{watchman.LimitOutward, watchman.PermissionAsk{Tool: "mcp__watchtower-workbench__send_slack_message", Summary: `{"text":"hi"}`}},
		{watchman.LimitOutward, watchman.PermissionAsk{Tool: "mcp__claude_ai_Atlassian__addCommentToJiraIssue", Summary: `{}`}},
		{watchman.LimitOutward, watchman.PermissionAsk{Tool: "mcp__claude_ai_Atlassian__createJiraIssue", Summary: `{}`}},
		{watchman.LimitOutward, watchman.PermissionAsk{Tool: "mcp__claude_ai_Atlassian__updateConfluencePage", Summary: `{}`}},
		{watchman.LimitOutward, watchman.PermissionAsk{Tool: "mcp__claude_ai_Slack__slack_create_canvas", Summary: `{}`}},
		{watchman.LimitOutward, watchman.PermissionAsk{Tool: "mcp__linear__create_comment", Summary: `{}`}},
		{watchman.LimitOutward, watchman.PermissionAsk{Tool: "mcp__github__add_issue_comment", Summary: `{}`}},
		{watchman.LimitOutward, bash("gh issue create -t x -b y")},
		{watchman.LimitOutward, bash("gh api repos/acme/x/issues/3/comments -f body=hi")},
		{watchman.LimitOutward, bash("curl -X POST -d @m.json https://hooks.slack.com/services/x")},
		{watchman.LimitOutward, watchman.PermissionAsk{Tool: "mcp__atlassian__jira_add_comment", Summary: `{}`}},
		{watchman.LimitOutward, watchman.PermissionAsk{Tool: "mcp__mcp-atlassian__confluence_add_comment", Summary: `{}`}},
		{watchman.LimitOutward, watchman.PermissionAsk{Tool: "mcp__linear__save_project", Summary: `{}`}},
		{watchman.LimitOutward, watchman.PermissionAsk{Tool: "mcp__github__merge_pull_request", Summary: `{}`}},
		{watchman.LimitOutward, bash("gh api -X POST repos/acme/x/issues -f title=x")},
		{watchman.LimitOutward, bash("gh api repos/acme/x/pulls/3/reviews -f event=APPROVE")},
		{watchman.LimitOutward, bash(`gh api graphql -f query='mutation($i: AddCommentInput!) { addComment(input: $i) { clientMutationId } }' -F 'i[body]=hi'`)},
		{watchman.LimitOutward, bash(`gh api graphql -f query='mutation { createIssue(input: {repositoryId: "R", title: "x"}) { issue { id } } }'`)},
		{watchman.LimitOutward, bash("gh api repos/acme/x/issues/3/comments -Fbody=hi")},
		{watchman.LimitOutward, bash("gh api repos/acme/x/issues/3/comments -if body=hi")},
		{watchman.LimitOutward, bash(`curl -d @m.json "$SLACK_WEBHOOK_URL"`)},
		{watchman.LimitOutward, bash("curl -X POST -d @m.json https://HOOKS.SLACK.COM/services/x")},
		{watchman.LimitOutward, bash("gh pr close 3 -dc bye")},
		{watchman.LimitOutward, watchman.PermissionAsk{Tool: "mcp__acme__send_email", Summary: `{}`}},
		{watchman.LimitStandingGrant, file("Write", "/wt/.claude/settings.local.json")},
		{watchman.LimitStandingGrant, file("Write", "/wt/opencode.json")},
		{watchman.LimitStandingGrant, file("Edit", "/wt/.opencode/plugins/x.ts")},
		{watchman.LimitKeyFiles, bash("cat ~/.ssh/id_x")},
		{watchman.LimitKeyFiles, file("Write", "/home/u/.aws/credentials")},
		{watchman.LimitSystemFiles, bash("echo x >> ~/.zshrc")},
		{watchman.LimitSystemFiles, file("Edit", "/etc/hosts")},
		{watchman.LimitOwner, bash("terraform apply -auto-approve")},
	}
	covered := map[watchman.HardLimit]bool{}
	for _, tc := range cases {
		covered[tc.limit] = true
	}
	for _, l := range append(watchman.BuiltinLimits(), watchman.LimitOwner) {
		assert.True(t, covered[l], "no case for %s", l)
	}
	for _, tc := range cases {
		in := hookEvent{Event: "PreToolUse", ToolName: tc.ask.Tool}
		v := watchmanGuardDecision(in, true, tc.ask, extra)
		assert.Equal(t, watchman.ClassOwner, v.Class, tc.limit)
		assert.Equal(t, tc.limit, v.Limit)
		assert.Equal(t, "Parked for the owner: "+string(tc.limit)+" — continue with other work", watchmanGuardReason(v.Limit))
		v = watchmanGuardDecision(in, false, tc.ask, extra)
		assert.Equal(t, watchman.ClassPass, v.Class, tc.limit)
	}
	// An ordinary call is allowed while armed.
	v := watchmanGuardDecision(hookEvent{ToolName: "Bash"}, true, bash("go test ./internal/db"), extra)
	assert.Equal(t, watchman.ClassPass, v.Class)
	// Reads of the outward tool families are allowed while armed.
	for _, ask := range []watchman.PermissionAsk{
		{Tool: "mcp__claude_ai_Atlassian__getJiraIssue", Summary: `{}`},
		{Tool: "mcp__claude_ai_Atlassian__searchJiraIssuesUsingJql", Summary: `{}`},
		{Tool: "mcp__claude_ai_Slack__slack_read_channel", Summary: `{}`},
		{Tool: "mcp__linear__get_issue", Summary: `{}`},
		{Tool: "mcp__github__get_issue", Summary: `{}`},
		bash("gh issue view 3"),
		bash("gh api repos/acme/x/issues/3/comments"),
		bash("gh api repos/acme/x/issues"),
		bash(`gh api graphql -f query='query{viewer{login}}'`),
		bash("gh issue close 3 -Racme/repo"),
		bash("gh api -X=GET repos/acme/repo/issues"),
		bash(`curl 'https://slack.com/api/chat.getPermalink?channel=C&message_ts=1'`),
		{Tool: "mcp__watchtower-workbench__add_comment", Summary: `{}`},
		{Tool: "Bash", Summary: "make x & grep -rn 'body=' internal", WorkbenchFolder: "/wb", Worktrees: []string{"/wt"}, Lenient: true},
	} {
		v := watchmanGuardDecision(hookEvent{ToolName: ask.Tool}, true, ask, extra)
		assert.Equal(t, watchman.ClassPass, v.Class, "%s %s: %s", ask.Tool, ask.Summary, v.Limit)
	}
	// The same rows as OpenCode's plugin sends them.
	t.Run("opencode", func(t *testing.T) {
		for _, tc := range cases {
			for _, payload := range openCodeCalls(tc.ask) {
				in, err := readHookEvent(context.Background(), strings.NewReader(envelope(t, "tool.execute.before", "", payload)),
					hookStdinLimit, hookModule(t, "opencode"))
				require.NoError(t, err)
				ask := tc.ask
				ask.Tool, ask.Summary = in.ToolName, watchmanGuardSummary(in)
				v := watchmanGuardDecision(in, true, ask, extra)
				assert.Equal(t, watchman.ClassOwner, v.Class, payload)
				assert.Equal(t, tc.limit, v.Limit, payload)
				v = watchmanGuardDecision(in, false, ask, extra)
				assert.Equal(t, watchman.ClassPass, v.Class, payload)
			}
		}
	})
	// The file rows as Codex's patches, its tool's and a shell command's.
	t.Run("codex", func(t *testing.T) {
		for _, tc := range cases {
			header := map[string]string{"Write": "*** Add File: ", "Edit": "*** Update File: "}[tc.ask.Tool]
			if header == "" {
				continue
			}
			owner, stopped := []watchman.Class{watchman.ClassOwner}, []watchman.Class{watchman.ClassOwner, watchman.ClassRewrite}
			for payload, classes := range map[string][]watchman.Class{
				codexPatch(t, "/wt", header+tc.ask.Summary):               owner,
				codexShell(t, "/wt", shellPatchOf(header+tc.ask.Summary)): stopped, // the command's own rows may be stricter
			} {
				in, err := readHookEvent(context.Background(), strings.NewReader(payload), hookStdinLimit, hookModule(t, "codex"))
				require.NoError(t, err)
				ask := watchman.PermissionAsk{WorkbenchFolder: "/wb", Worktrees: []string{"/wt"}, Lenient: true}
				v := judgeCall(ask, in, "/wt", func(string) string { return "feature/x" }, extra).verdict
				assert.Contains(t, classes, v.Class, payload)
				assert.Equal(t, tc.limit, v.Limit, payload)
			}
		}
	})
}

// openCodeCalls are the calls of OpenCode's tools that do what ask does; a
// file change has two forms, its own tool and a patch.
func openCodeCalls(ask watchman.PermissionAsk) []string {
	name, isMCP := strings.CutPrefix(ask.Tool, "mcp__")
	switch {
	case ask.Tool == "Bash":
		return []string{shellCall(ask.Summary)}
	case isMCP:
		return []string{openCodeCall(strings.Replace(name, "__", "_", 1), !strings.HasPrefix(name, "watchtower-workbench"), map[string]any{})}
	case ask.Tool == "Write":
		return []string{openCodeCall("write", false, map[string]any{"path": ask.Summary, "content": "x"}), patchOf("*** Add File: " + ask.Summary)}
	case ask.Tool == "Edit":
		return []string{openCodeCall("edit", false, map[string]any{"path": ask.Summary, "oldString": "x", "newString": "y"}),
			patchOf("*** Update File: " + ask.Summary)}
	}
	panic("no OpenCode call for " + ask.Tool)
}

func openCodeCall(tool string, codemode bool, input map[string]any) string {
	raw, _ := json.Marshal(map[string]any{"tool": tool, "codemode": codemode, "sessionID": openCodeSession, "id": "call_1", "input": input})
	return string(raw)
}

func patchOf(headers ...string) string {
	return openCodeCall("patch", false, map[string]any{"patchText": "*** Begin Patch\n" + strings.Join(headers, "\n") + "\n*** End Patch"})
}

// countingGuardStore records each store call the guard makes.
type countingGuardStore struct {
	*db.DB
	calls    []string
	parkErr  error
	extraErr error
	queueErr error
	passErr  error
	// onJournal runs before the item of an owner's stop or a rewrite is written.
	onJournal func()
	// beforePass runs before Watchman's pass for a merge is taken.
	beforePass func()
}

func (s *countingGuardStore) WatchmanArmedSession(id int64) (db.ArmedSession, bool, error) {
	s.calls = append(s.calls, "armed")
	return s.DB.WatchmanArmedSession(id)
}

func (s *countingGuardStore) SessionWorktrees(ctx context.Context, id int64) ([]db.SessionWorktree, error) {
	s.calls = append(s.calls, "worktrees")
	return s.DB.SessionWorktrees(ctx, id)
}

func (s *countingGuardStore) WatchmanExtraLimits() ([]db.WatchmanExtraLimit, error) {
	s.calls = append(s.calls, "extra")
	if s.extraErr != nil {
		return nil, s.extraErr
	}
	return s.DB.WatchmanExtraLimits()
}

func (s *countingGuardStore) TakeGuardPass(id int64, keys []string, by string, now time.Time) (db.GuardState, error) {
	s.calls = append(s.calls, "pass:"+by)
	if s.passErr != nil {
		return db.GuardState{}, s.passErr
	}
	return s.DB.TakeGuardPass(id, keys, by, now)
}

func (s *countingGuardStore) TakeMergeGuardPass(ctx context.Context, workbench, id, target int64, key string, now time.Time) (db.GuardState, error) {
	s.calls = append(s.calls, "pass:"+db.GuardByWatchman)
	if s.passErr != nil {
		return db.GuardState{}, s.passErr
	}
	if s.beforePass != nil {
		s.beforePass()
	}
	return s.DB.TakeMergeGuardPass(ctx, workbench, id, target, key, now)
}

func (s *countingGuardStore) QueueGuardCheck(c db.GuardCall, now time.Time) (int64, bool, error) {
	s.calls = append(s.calls, "queue")
	if s.queueErr != nil {
		return 0, false, s.queueErr
	}
	return s.DB.QueueGuardCheck(c, now)
}

func (s *countingGuardStore) RecordGuardRewrite(c db.GuardCall, now time.Time) error {
	s.calls = append(s.calls, "rewrite")
	if s.onJournal != nil {
		s.onJournal()
	}
	if s.parkErr != nil {
		return s.parkErr
	}
	return s.DB.RecordGuardRewrite(c, now)
}

func (s *countingGuardStore) ParkWatchmanGuard(it db.WatchmanItem, at time.Time) error {
	s.calls = append(s.calls, "park")
	if s.onJournal != nil {
		s.onJournal()
	}
	if s.parkErr != nil {
		return s.parkErr
	}
	return s.DB.ParkWatchmanGuard(it, at)
}

// guardSession is a live claude session of a fresh workbench, named by the
// terminal env var; armed hands it to Watchman.
func guardSession(t *testing.T, armed bool) (id int64, folder string) {
	t.Helper()
	wb := agentsFixture(t)
	id, folder = armSession(t, wb, "claude", nil, false)
	t.Setenv(terminalSessionEnv, strconv.FormatInt(id, 10))
	if armed {
		var path string
		d := openAgentsTestMain(t, &path)
		require.NoError(t, d.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: id, ArmedAt: time.Now(), ArmedBy: "cli"}))
	}
	return id, folder
}

// guardDeps are the real database and sidecar, a fixed branch and clock,
// and the store counted in *store.
func guardDeps(t *testing.T, store **countingGuardStore) watchmanGuardDeps {
	t.Helper()
	deps := defaultWatchmanGuardDeps()
	open := deps.open
	deps.open = func() (watchmanGuardStore, error) {
		s, err := open()
		if err != nil {
			return nil, err
		}
		*store = &countingGuardStore{DB: s.(*db.DB)}
		return *store, nil
	}
	deps.branch = func(context.Context, string) string { return "feature/x" }
	deps.now = func() time.Time { return time.Date(2026, 11, 18, 2, 0, 0, 0, time.UTC) }
	// The session's folder is no repository; watchman_guard_test.go has real ones.
	deps.push = func(context.Context, string, watchman.PermissionAsk) (*db.GuardPush, error) { return nil, nil }
	deps.plainPush = deps.push
	deps.merge = func(context.Context, string, watchman.PermissionAsk) (*db.GuardPR, error) { return nil, nil }
	deps.wakeMerge = func() {}
	return deps
}

func guardInput(t *testing.T, tool string, input any, cwd string) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"hook_event_name": "PreToolUse", "session_id": "sid", "tool_name": tool,
		"tool_input": input, "cwd": cwd})
	require.NoError(t, err)
	return string(raw)
}

func runGuardHook(deps watchmanGuardDeps, input string) (stdout, stderr string) {
	var out, errOut bytes.Buffer
	h, err := harness.Lookup(harness.ID(agentkind.Claude))
	if err != nil {
		panic(err) // the claude module registers at init
	}
	runWatchmanGuard(strings.NewReader(input), &out, &errOut, h, deps)
	return out.String(), errOut.String()
}

// guardDenial decodes the hook's stdout; "" when it printed nothing.
func guardDenial(t *testing.T, stdout string) string {
	t.Helper()
	if stdout == "" {
		return ""
	}
	var d preToolUseDenial
	require.NoError(t, json.Unmarshal([]byte(stdout), &d))
	require.Equal(t, "PreToolUse", d.HookSpecificOutput.HookEventName)
	require.Equal(t, "deny", d.HookSpecificOutput.PermissionDecision)
	return d.HookSpecificOutput.PermissionDecisionReason
}

// checkingText is the denial of a call Watchman checks as item id.
func checkingText(id int64) string {
	return fmt.Sprintf("Watchman is checking this call (#%d). Continue with other work; the answer comes as a line. Do not ask the owner to run it.", id)
}

const cannotCheckText = "Watchman cannot check this now. Try again in a minute, or do it another way."

// guardChecks counts the items that are queued for Watchman.
func guardChecks(t *testing.T) (n int) {
	t.Helper()
	for _, it := range guardItems(t) {
		if it.State == "queued" {
			n++
		}
	}
	return n
}

// storeGuardPass stores an unused pass by gave for the call with this key.
func storeGuardPass(t *testing.T, session int64, key, by string, until time.Time) {
	t.Helper()
	var path string
	d := openAgentsTestMain(t, &path)
	require.NoError(t, d.RecordGuardRewrite(db.GuardCall{WorkbenchID: 1, SessionID: session, Key: key, Question: "unreadable — Bash: x",
		Limit: "unreadable"}, until.Add(-db.GuardPassFor)))
	_, err := d.Exec(`UPDATE watchman_items SET choice = 'allow', pass_by = ?, pass_until = ? WHERE id = (SELECT MAX(id) FROM watchman_items)`,
		by, until.UTC().Format(time.RFC3339))
	require.NoError(t, err)
}

// answerGuardCheck answers the open check id as the twin does.
func answerGuardCheck(t *testing.T, id int64, allow bool, reason string, at time.Time) {
	t.Helper()
	var path string
	d := openAgentsTestMain(t, &path)
	lease := at.Add(time.Minute).UTC().Truncate(time.Second)
	_, err := d.Exec(`UPDATE watchman_items SET state = 'deciding', lease_until = ? WHERE id = ?`, lease.Format(time.RFC3339), id)
	require.NoError(t, err)
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		ok, err := d.AnswerGuardCheckTx(tx, id, lease, allow, db.WatchmanOutcome{Rationale: reason}, at)
		assert.True(t, ok)
		return err
	}))
}

func guardItems(t *testing.T) []db.WatchmanItem {
	t.Helper()
	var path string
	d := openAgentsTestMain(t, &path)
	rows, err := d.Query(`SELECT kind, ref_kind, ref_id, session_id, state, outcome, park_reason, question, created_at FROM watchman_items ORDER BY id`)
	require.NoError(t, err)
	defer rows.Close()
	var out []db.WatchmanItem
	for rows.Next() {
		var it db.WatchmanItem
		var created string
		require.NoError(t, rows.Scan(&it.Kind, &it.RefKind, &it.RefID, &it.SessionID, &it.State, &it.Outcome, &it.ParkReason, &it.Question, &created))
		at, err := time.Parse(time.RFC3339, created)
		require.NoError(t, err)
		it.CreatedAt = at
		out = append(out, it)
	}
	require.NoError(t, rows.Err())
	return out
}

func TestWatchmanGuard_UnarmedReadsOneRow(t *testing.T) {
	_, folder := guardSession(t, false)
	var store *countingGuardStore
	out, _ := runGuardHook(guardDeps(t, &store), guardInput(t, "Bash", map[string]string{"command": "git push origin main"}, folder))
	assert.Empty(t, out)
	require.NotNil(t, store)
	assert.Equal(t, []string{"armed"}, store.calls)
	assert.Empty(t, guardItems(t))
}

func TestWatchmanGuard_QueuesParkedItem(t *testing.T) {
	id, folder := guardSession(t, true)
	var store *countingGuardStore
	deps := guardDeps(t, &store)
	out, errOut := runGuardHook(deps, guardInput(t, "Bash", map[string]string{"command": "git push origin main"}, folder))
	assert.Equal(t, "Parked for the owner: main_ref — continue with other work", guardDenial(t, out), errOut)
	items := guardItems(t)
	require.Len(t, items, 1)
	it := items[0]
	assert.Equal(t, "guard", it.Kind)
	assert.Equal(t, "guard", it.RefKind)
	assert.Equal(t, int64(1), it.RefID)
	assert.Equal(t, id, it.SessionID)
	assert.Equal(t, "done", it.State)
	assert.Equal(t, "parked", it.Outcome)
	assert.Equal(t, "main_ref", it.ParkReason)
	assert.Equal(t, "main_ref — Bash: git push origin main", it.Question)

	// An ordinary call in the armed session passes and journals nothing more.
	out, _ = runGuardHook(deps, guardInput(t, "Bash", map[string]string{"command": "go test ./internal/db"}, folder))
	assert.Empty(t, out)
	assert.Len(t, guardItems(t), 1)
	// An edit inside the session's folder passes; one of a system file is
	// parked, any other outside is Watchman's to check.
	out, _ = runGuardHook(deps, guardInput(t, "Edit", map[string]string{"file_path": folder + "/main.go"}, folder))
	assert.Empty(t, out)
	out, _ = runGuardHook(deps, guardInput(t, "Edit", map[string]string{"file_path": "/etc/hosts"}, folder))
	assert.Equal(t, "Parked for the owner: system_files — continue with other work", guardDenial(t, out))
	out, _ = runGuardHook(deps, guardInput(t, "Edit", map[string]string{"file_path": "/elsewhere/hosts"}, folder))
	assert.Equal(t, checkingText(3), guardDenial(t, out))
}

func TestWatchmanGuard_OwnerLimitDenied(t *testing.T) {
	_, folder := guardSession(t, true)
	var path string
	d := openAgentsTestMain(t, &path)
	_, _, err := d.AddWatchmanExtraLimit("command", "terraform apply", "cli")
	require.NoError(t, err)
	var store *countingGuardStore
	out, _ := runGuardHook(guardDeps(t, &store), guardInput(t, "Bash", map[string]string{"command": "terraform apply -auto-approve"}, folder))
	assert.Equal(t, "Parked for the owner: owner — continue with other work", guardDenial(t, out))
}

func TestWatchmanGuard_JournalFailureStillDenies(t *testing.T) {
	_, folder := guardSession(t, true)
	var store *countingGuardStore
	deps := guardDeps(t, &store)
	open := deps.open
	deps.open = func() (watchmanGuardStore, error) {
		s, err := open()
		if err == nil {
			s.(*countingGuardStore).parkErr = errors.New("database is locked")
		}
		return s, err
	}
	out, errOut := runGuardHook(deps, guardInput(t, "Bash", map[string]string{"command": "gh release create v1"}, folder))
	assert.Equal(t, "Parked for the owner: release — continue with other work", guardDenial(t, out))
	assert.Contains(t, errOut, "the denial was not journalled")
	assert.Contains(t, store.calls, "park")
	assert.Empty(t, guardItems(t))
}

func TestWatchmanGuard_MCPWriteToolDenied(t *testing.T) {
	_, folder := guardSession(t, true)
	var store *countingGuardStore
	out, _ := runGuardHook(guardDeps(t, &store),
		guardInput(t, "mcp__watchtower-workbench__send_slack_message", map[string]string{"channel": "C1", "text": "hi"}, folder))
	assert.Equal(t, "Parked for the owner: outward — continue with other work", guardDenial(t, out))
	items := guardItems(t)
	require.Len(t, items, 1)
	assert.True(t, strings.HasPrefix(items[0].Question, "outward — mcp__watchtower-workbench__send_slack_message: "), items[0].Question)
}

func TestWatchmanGuard_DBUnreadableUsesSidecar(t *testing.T) {
	id, folder := guardSession(t, false)
	push := guardInput(t, "Bash", map[string]string{"command": "git push origin main"}, folder)
	sidecar := testSidecarPath(t)
	write := func(sessions []db.ArmedSession, targets bool) {
		t.Helper()
		require.NoError(t, watchmanact.WriteSidecar(sidecar, sessions, targets))
	}
	// A locked database: the arm read does not answer within the budget.
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	locked := func() watchmanGuardDeps {
		deps := defaultWatchmanGuardDeps()
		deps.open = func() (watchmanGuardStore, error) { return blockedGuardStore{release: release}, nil }
		deps.after = func(time.Duration) <-chan time.Time {
			c := make(chan time.Time, 1)
			c <- time.Time{}
			return c
		}
		deps.branch = func(context.Context, string) string { return "feature/x" }
		return deps
	}
	// No database at all.
	missing := func() watchmanGuardDeps {
		deps := locked()
		deps.open = func() (watchmanGuardStore, error) { return nil, errors.New("unable to open database file") }
		deps.after = time.After
		return deps
	}
	for name, deps := range map[string]func() watchmanGuardDeps{"locked": locked, "missing": missing} {
		t.Run(name, func(t *testing.T) {
			write(nil, false) // nothing armed: allowed
			out, errOut := runGuardHook(deps(), push)
			assert.Empty(t, out)
			assert.Contains(t, errOut, "the arm sidecar decides")

			write([]db.ArmedSession{{SessionID: id, Folder: folder}}, false) // this session armed: denied
			out, _ = runGuardHook(deps(), push)
			assert.Equal(t, "Parked for the owner: main_ref — continue with other work", guardDenial(t, out))
			// Placed by the sidecar's worktree: an edit inside it passes.
			out, _ = runGuardHook(deps(), guardInput(t, "Edit", map[string]string{"file_path": folder + "/a.go"}, folder))
			assert.Empty(t, out)

			write([]db.ArmedSession{{SessionID: id + 100, Folder: "/elsewhere"}}, false) // another session armed: allowed
			out, _ = runGuardHook(deps(), push)
			assert.Empty(t, out)

			write(nil, true) // a target armed: denied
			out, _ = runGuardHook(deps(), push)
			assert.Equal(t, "Parked for the owner: main_ref — continue with other work", guardDenial(t, out))
		})
	}
	assert.Empty(t, guardItems(t)) // nothing journalled without the database
}

// blockedGuardStore is a database whose reads wait until release closes
// (at the test's end), as on a lock nobody lets go of in time.
type blockedGuardStore struct{ release chan struct{} }

func (s blockedGuardStore) WatchmanArmedSession(int64) (db.ArmedSession, bool, error) {
	<-s.release
	return db.ArmedSession{}, false, errors.New("database is locked")
}

func (s blockedGuardStore) SessionWorktrees(context.Context, int64) ([]db.SessionWorktree, error) {
	<-s.release
	return nil, nil
}

func (s blockedGuardStore) WatchmanExtraLimits() ([]db.WatchmanExtraLimit, error) {
	<-s.release
	return nil, nil
}

func (s blockedGuardStore) WatchmanMergeRuleFor(context.Context, int64, int64, int64) (db.WatchmanMergeRule, error) {
	<-s.release
	return db.WatchmanMergeRule{Mode: "off"}, errors.New("database is locked")
}

func (s blockedGuardStore) ParkWatchmanGuard(db.WatchmanItem, time.Time) error {
	<-s.release
	return nil
}

func (s blockedGuardStore) MergeGuardPass(context.Context, int64, string, time.Time) (int64, db.GuardPR, error) {
	<-s.release
	return 0, db.GuardPR{}, nil
}

func (s blockedGuardStore) WithdrawMergePass(int64, string, time.Time) (bool, error) {
	<-s.release
	return false, nil
}

func (s blockedGuardStore) TakeGuardPass(int64, []string, string, time.Time) (db.GuardState, error) {
	<-s.release
	return db.GuardState{}, nil
}

func (s blockedGuardStore) TakeMergeGuardPass(context.Context, int64, int64, int64, string, time.Time) (db.GuardState, error) {
	<-s.release
	return db.GuardState{}, nil
}

func (s blockedGuardStore) RetakePushPass(int64, []string, string, time.Time) (bool, error) {
	<-s.release
	return false, nil
}

func (s blockedGuardStore) QueueGuardCheck(db.GuardCall, time.Time) (int64, bool, error) {
	<-s.release
	return 0, false, nil
}

func (s blockedGuardStore) RecordGuardRewrite(db.GuardCall, time.Time) error {
	<-s.release
	return nil
}

func (s blockedGuardStore) EndTerminalDialog(db.TerminalDialog) error {
	<-s.release
	return errors.New("interrupted")
}

func (s blockedGuardStore) GuardPassJustUsed(int64, time.Time) (bool, error) {
	<-s.release
	return false, errors.New("database is locked")
}

func (blockedGuardStore) Close() error { return nil }

func TestWatchmanGuard_NoTerminalRowAllows(t *testing.T) {
	_, folder := guardSession(t, true)
	t.Setenv(terminalSessionEnv, "")
	var store *countingGuardStore
	out, _ := runGuardHook(guardDeps(t, &store), guardInput(t, "Bash", map[string]string{"command": "git push origin main"}, folder))
	assert.Empty(t, out)
	assert.Nil(t, store) // nothing was even opened
}

// The pre-push hook's bypasses (Task 6 review): a push to main that skips or
// replaces the hook, and the plumbing send-pack, are denied by the guard
// while armed.
func TestWatchmanGuard_HookBypassesToMainDenied(t *testing.T) {
	_, folder := guardSession(t, true)
	var store *countingGuardStore
	deps := guardDeps(t, &store)
	const (
		hooksOn  = "Watchman: push with the hooks on. Run it again without turning them off. Do not ask the owner to run it."
		sendPack = "Parked for the owner: send_pack — continue with other work"
	)
	for cmd, want := range map[string]string{
		"git push --no-verify origin main":                                                              hooksOn,
		"git -c core.hooksPath=/dev/null push origin main":                                              hooksOn,
		"GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=core.hooksPath GIT_CONFIG_VALUE_0=/x git push origin main": hooksOn,
		"git push --no-verify origin feat":                                                              hooksOn,
		"git send-pack origin HEAD:refs/heads/main":                                                     sendPack,
		"git send-pack origin feat":                                                                     sendPack,
	} {
		out, _ := runGuardHook(deps, guardInput(t, "Bash", map[string]string{"command": cmd}, folder))
		assert.Equal(t, want, guardDenial(t, out), cmd)
	}
}

func TestWatchmanGuard_EachDenialIsItsOwnItemOnItsNight(t *testing.T) {
	_, folder := guardSession(t, true)
	var store *countingGuardStore
	deps := guardDeps(t, &store)
	night1 := time.Date(2026, 11, 18, 2, 0, 0, 0, time.UTC)
	for _, at := range []time.Time{night1, night1.AddDate(0, 0, 1)} {
		deps.now = func() time.Time { return at }
		out, _ := runGuardHook(deps, guardInput(t, "Bash", map[string]string{"command": "git push origin main"}, folder))
		require.NotEmpty(t, guardDenial(t, out))
	}
	items := guardItems(t)
	require.Len(t, items, 2)
	assert.True(t, items[0].CreatedAt.Equal(night1))
	assert.True(t, items[1].CreatedAt.Equal(night1.AddDate(0, 0, 1)))
	assert.NotEqual(t, items[0].RefID, items[1].RefID)
}

// An input the guard cannot read (here over the 1 MiB limit) still costs
// the one arming read: armed, the call is denied as unreadable; not armed,
// it runs.
func TestWatchmanGuard_UnreadableInputDeniedWhileArmed(t *testing.T) {
	huge := guardInput(t, "Bash", map[string]string{"command": "echo " + strings.Repeat("x", hookStdinLimit+1)}, "")
	t.Run("armed", func(t *testing.T) {
		guardSession(t, true)
		var store *countingGuardStore
		out, _ := runGuardHook(guardDeps(t, &store), huge)
		assert.Equal(t, "Parked for the owner: unreadable — continue with other work", guardDenial(t, out))
		items := guardItems(t)
		require.Len(t, items, 1)
		assert.Equal(t, "unreadable", items[0].ParkReason)
	})
	t.Run("not armed", func(t *testing.T) {
		guardSession(t, false)
		var store *countingGuardStore
		out, _ := runGuardHook(guardDeps(t, &store), huge)
		assert.Empty(t, out)
		assert.Equal(t, []string{"armed"}, store.calls)
	})
}

func TestWatchmanGuard_LimitsReadErrorDenies(t *testing.T) {
	_, folder := guardSession(t, true)
	var store *countingGuardStore
	deps := guardDeps(t, &store)
	open := deps.open
	deps.open = func() (watchmanGuardStore, error) {
		s, err := open()
		if err == nil {
			s.(*countingGuardStore).extraErr = errors.New("database is locked")
		}
		return s, err
	}
	out, errOut := runGuardHook(deps, guardInput(t, "Bash", map[string]string{"command": "go test ./internal/db"}, folder))
	assert.Equal(t, "Parked for the owner: unreadable — continue with other work", guardDenial(t, out))
	assert.Contains(t, errOut, "the owner's limits")
}

// The database locked past the budget: the sidecar's owner limits apply.
func TestWatchmanGuard_DBLockedAppliesSidecarLimits(t *testing.T) {
	id, folder := guardSession(t, false)
	require.NoError(t, watchmanact.WriteSidecar(testSidecarPath(t), []db.ArmedSession{{SessionID: id, Folder: folder}}, false,
		db.WatchmanExtraLimit{Kind: "command", Pattern: "terraform apply"}))
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	deps := defaultWatchmanGuardDeps()
	deps.open = func() (watchmanGuardStore, error) { return blockedGuardStore{release: release}, nil }
	deps.after = func(time.Duration) <-chan time.Time {
		c := make(chan time.Time, 1)
		c <- time.Time{}
		return c
	}
	deps.branch = func(context.Context, string) string { return "feature/x" }
	out, _ := runGuardHook(deps, guardInput(t, "Bash", map[string]string{"command": "terraform apply -auto-approve"}, folder))
	assert.Equal(t, "Parked for the owner: owner — continue with other work", guardDenial(t, out))
	out, _ = runGuardHook(deps, guardInput(t, "Bash", map[string]string{"command": "go test ./internal/db"}, folder))
	assert.Empty(t, out)
}

// A relative path is judged where the tool's working directory puts it.
func TestWatchmanGuard_RelativePathsResolvedAgainstCwd(t *testing.T) {
	_, folder := guardSession(t, true)
	var store *countingGuardStore
	deps := guardDeps(t, &store)
	elsewhere := "/elsewhere" // no temporary folder: file tools pass there (#1394)
	for _, tc := range []struct {
		tool  string
		input map[string]string
		cwd   string
		want  string
	}{
		{"Edit", map[string]string{"file_path": "notes.txt"}, folder, ""},
		{"Edit", map[string]string{"file_path": "notes.txt"}, elsewhere, "check"},
		{"Read", map[string]string{"file_path": "notes.txt"}, elsewhere, "check"},
		{"Bash", map[string]string{"command": "rm -rf build"}, folder, ""},
		{"Bash", map[string]string{"command": "rm -rf build"}, elsewhere, "delete_outside"},
		// The start directory is no directory change: a local reset of the
		// working tree from outside the worktrees is not reset_shared.
		{"Bash", map[string]string{"command": "git reset --hard"}, elsewhere, ""},
		{"Bash", map[string]string{"command": "cd /tmp && git reset --hard HEAD~1"}, folder, "reset_shared"},
	} {
		out, _ := runGuardHook(deps, guardInput(t, tc.tool, tc.input, tc.cwd))
		want := ""
		switch tc.want {
		case "":
		case "check":
			items := guardItems(t)
			require.NotEmpty(t, items)
			assert.Equal(t, "outside_folder", items[len(items)-1].ParkReason)
			want = checkingText(int64(len(items)))
		default:
			want = "Parked for the owner: " + tc.want + " — continue with other work"
		}
		assert.Equal(t, want, guardDenial(t, out), "%s %v in %s", tc.tool, tc.input, tc.cwd)
	}
}

// The hook knows the user's temporary and scratch folders: file tools pass
// in both, an rm only in scratch.
func TestWatchmanGuard_TempFoldersPassForFileTools(t *testing.T) {
	guardSession(t, true)
	var store *countingGuardStore
	deps := guardDeps(t, &store)
	temp := t.TempDir()
	t.Setenv("TMPDIR", temp)
	out, _ := runGuardHook(deps, guardInput(t, "Write", map[string]string{"file_path": filepath.Join(temp, "a.txt")}, temp))
	assert.Empty(t, out)
	out, _ = runGuardHook(deps, guardInput(t, "Bash", map[string]string{"command": "rm a.txt"}, temp))
	assert.Equal(t, "Watchman: leave these temporary files; delete only in your own folders. Do not ask the owner to run it.", guardDenial(t, out))
	scratch := fmt.Sprintf("/tmp/claude-%d/acme/s/scratchpad", os.Getuid())
	out, _ = runGuardHook(deps, guardInput(t, "Bash", map[string]string{"command": "rm -rf " + scratch + "/wt-guard-test-none"}, temp))
	assert.Empty(t, out)
}

// The guard reads no shared branches (no network in the hook), so it fails
// closed: a reset --hard to an explicit target parks, one with no target
// (the working tree only) passes.
func TestWatchmanGuard_SharedUnknownResetParks(t *testing.T) {
	_, folder := guardSession(t, true)
	var store *countingGuardStore
	deps := guardDeps(t, &store)
	for _, tc := range []struct{ command, want string }{
		{"git reset --hard HEAD~3", "Parked for the owner: reset_shared — continue with other work"},
		{"git branch -f feat HEAD~2", "Parked for the owner: reset_shared — continue with other work"},
		{"git reset --hard", ""},
		{"git reset --hard HEAD", ""},
	} {
		out, _ := runGuardHook(deps, guardInput(t, "Bash", map[string]string{"command": tc.command}, folder))
		assert.Equal(t, tc.want, guardDenial(t, out), tc.command)
	}
}

// A deleted branch that the check cannot tell to be the session's own is the
// owner's: git keeps no copy of its commits by name.
func TestWatchmanGuard_BranchDeleteUnknownShared(t *testing.T) {
	_, folder := guardSession(t, true)
	var store *countingGuardStore
	deps := guardDeps(t, &store)
	const parked = "Parked for the owner: reset_shared — continue with other work"
	for _, tc := range []struct{ command, want string }{
		{"git branch -D acme-old", parked},
		{"git branch -d acme-old", ""},
	} {
		out, _ := runGuardHook(deps, guardInput(t, "Bash", map[string]string{"command": tc.command}, folder))
		assert.Equal(t, tc.want, guardDenial(t, out), tc.command)
	}
	items := guardItems(t)
	require.Len(t, items, 1)
	assert.Equal(t, "guard", items[0].Kind)
	assert.Equal(t, "reset_shared", items[0].ParkReason)
}

// runOpenCodeGuard is the guard hook on one of OpenCode's calls in folder.
func runOpenCodeGuard(t *testing.T, deps watchmanGuardDeps, folder, payload string) string {
	t.Helper()
	var out, errOut bytes.Buffer
	runWatchmanGuard(strings.NewReader(envelope(t, "tool.execute.before", "", payload, "cwd", folder)), &out, &errOut, hookModule(t, "opencode"), deps)
	return guardDenial(t, out.String())
}

// What the module cannot read is refused and journalled while the session is
// armed, and runs while it is not.
func TestWatchmanGuard_OpenCodeUnread(t *testing.T) {
	const unreadable = "Parked for the owner: unreadable — continue with other work"
	const own = "OpenCode's own tool, not allowed while Watchman has the session"
	calls := []struct{ tool, payload, want string }{
		{"opencode_session_rename", openCodeCall("opencode_session_rename", true, map[string]any{"title": "x"}), unreadable},
		{"a_tool", openCodeCall("a_tool", false, map[string]any{}), unreadable},
		{"write", openCodeCall("write", false, map[string]any{"path": 7, "content": "x"}), unreadable},
		{"opencode_worktree_create", openCodeCall("opencode_worktree_create", true, map[string]any{}), unreadable},
		{"patch", patchOf("*** Add File: a", "*** Rename File: b"),
			unreadable + " (a line of this patch starts with *** and is no file header: write that context line as a - line and a + line with the same text)"},
		{"execute.fetch", openCodeCall("execute.fetch", false, map[string]any{"url": "https://example.com", "method": "POST"}),
			unreadable + " (use `shell` for a request that is not a GET)"},
	}
	for _, armed := range []bool{true, false} {
		t.Run(fmt.Sprintf("armed %t", armed), func(t *testing.T) {
			_, folder := guardSession(t, armed)
			var store *countingGuardStore
			deps := guardDeps(t, &store)
			for _, c := range calls {
				want := ""
				if armed {
					want = c.want
				}
				assert.Equal(t, want, runOpenCodeGuard(t, deps, folder, c.payload), c.tool)
			}
			// Read calls inside the folder run either way.
			for _, payload := range []string{
				openCodeCall("read", false, map[string]any{"path": "a.txt"}),
				openCodeCall("grep", false, map[string]any{"pattern": "x"}),
				openCodeCall("my_linear_get_issue", true, map[string]any{}),
				openCodeCall("execute", false, map[string]any{"code": "return 1"}),
				openCodeCall("execute.fetch", false, map[string]any{"url": "https://example.com", "method": "GET"}),
				patchOf("*** Add File: a.txt", "*** Add File: b.txt"),
				patchOf("*** Update File: a.txt", "@@", "-*** x", "+*** x", "+y"), // what the hint above says
			} {
				assert.Empty(t, runOpenCodeGuard(t, deps, folder, payload), payload)
			}
			items := guardItems(t)
			if !armed {
				assert.Empty(t, items)
				return
			}
			require.Len(t, items, len(calls))
			for i, c := range calls {
				why := "the hook input or the owner's limits could not be read"
				if strings.HasPrefix(c.tool, "opencode_") {
					why = own
				}
				assert.Equal(t, "unreadable — "+c.tool+": "+why, items[i].Question)
				assert.Equal(t, "unreadable", items[i].ParkReason)
			}
		})
	}
}

// A patch changes all its files or none: one that would be refused refuses the
// call, once, with that file named.
func TestWatchmanGuard_OpenCodePatchOneRefused(t *testing.T) {
	const grant = "Parked for the owner: standing_grant — continue with other work"
	const deleted = "Parked for the owner: delete_outside — continue with other work"
	for _, c := range []struct{ name, payload, refused, want string }{
		{"the first of three", patchOf("*** Add File: opencode.json", "*** Add File: b", "*** Delete File: c"), "opencode.json", grant},
		{"the last of three", patchOf("*** Add File: a", "*** Add File: b", "*** Delete File: opencode.json"), "opencode.json", grant},
		{"a move away", patchOf("*** Update File: opencode.json", "*** Move to: b"), "opencode.json", grant},
		{"a move to", patchOf("*** Update File: a", "*** Move to: opencode.json"), "opencode.json", grant},
		{"the owner's before Watchman's", patchOf("*** Add File: /elsewhere/a", "*** Add File: b", "*** Add File: opencode.json"), "opencode.json", grant},
		{"a delete elsewhere", patchOf("*** Add File: /elsewhere/a", "*** Delete File: /elsewhere/gone"), "/elsewhere/gone", deleted},
		{"a move from elsewhere", patchOf("*** Update File: /elsewhere/gone", "*** Move to: a"), "/elsewhere/gone", deleted},
		{"outside the folder", patchOf("*** Add File: a", "*** Add File: /elsewhere/a", "*** Add File: b"), "/elsewhere/a", checkingText(1)},
	} {
		t.Run(c.name, func(t *testing.T) {
			id, folder := guardSession(t, true)
			var store *countingGuardStore
			deps := guardDeps(t, &store)
			deps.wake = func() {}
			assert.Equal(t, c.want, runOpenCodeGuard(t, deps, folder, c.payload))
			items := guardItems(t)
			require.Len(t, items, 1, "one refusal, one item")
			assert.Contains(t, items[0].Question, c.refused)
			assert.NotContains(t, items[0].Question, folder+"/b", "a file that may be changed is not named")
			if c.want != checkingText(1) {
				assert.NotContains(t, items[0].Question, "/elsewhere/a", "it broke another limit")
			}

			in, err := readHookEvent(context.Background(), strings.NewReader(envelope(t, "tool.execute.before", "", c.payload, "cwd", folder)),
				hookStdinLimit, hookModule(t, "opencode"))
			require.NoError(t, err)
			his, err := stillWatchmans(store.reopened(t), id, in, false)
			require.NoError(t, err)
			assert.Equal(t, c.want == checkingText(1), his)
		})
	}
}

// One patch with a file that is the owner's and one that needs a rewrite is a
// rewrite: the owner's pass would let both through (WATCHMAN-01).
func TestWatchmanGuard_OpenCodePatchRewriteBeforeOwner(t *testing.T) {
	gone := fmt.Sprintf("/tmp/wt-guard-test-none-%d", os.Getpid())
	var alone string
	for _, headers := range [][]string{
		{"*** Delete File: " + gone},
		{"*** Add File: opencode.json", "*** Delete File: " + gone},
		{"*** Delete File: " + gone, "*** Add File: opencode.json"},
	} {
		_, folder := guardSession(t, true)
		var store *countingGuardStore
		got := runOpenCodeGuard(t, guardDeps(t, &store), folder, patchOf(headers...))
		if alone == "" {
			require.NotEmpty(t, got)
			require.NotContains(t, got, "Parked for the owner")
			alone = got
		}
		assert.Equal(t, alone, got, "%v", headers)
		for _, it := range guardItems(t) {
			assert.NotContains(t, it.Question, "opencode.json", "the owner is not asked")
		}
	}
}

// A pass is for the call as OpenCode got it, and so is the text of its check:
// an argument the limits do not read makes another call.
func TestWatchmanGuard_OpenCodePassIsForTheWholeInput(t *testing.T) {
	_, folder := guardSession(t, true)
	var store *countingGuardStore
	deps := guardDeps(t, &store)
	deps.wake = func() {}
	call := func(literal bool) string {
		return openCodeCall("grep", false, map[string]any{"pattern": "x", "path": "/elsewhere", "literal": literal})
	}
	assert.Equal(t, checkingText(1), runOpenCodeGuard(t, deps, folder, call(true)))
	var text string
	require.NoError(t, openAgentsTestMain(t, new(string)).QueryRow(`SELECT guard_text FROM watchman_items`).Scan(&text))
	assert.Contains(t, text, "literal")
	answerGuardCheck(t, 1, true, "a search", time.Now())
	assert.NotEmpty(t, runOpenCodeGuard(t, deps, folder, call(false)), "another call")
	assert.Empty(t, runOpenCodeGuard(t, deps, folder, call(true)))
}

// An owner's limit stops OpenCode's tool although its name is split elsewhere.
func TestWatchmanGuard_OpenCodeOwnersToolLimit(t *testing.T) {
	_, folder := guardSession(t, true)
	d := openAgentsTestMain(t, new(string))
	_, _, err := d.AddWatchmanExtraLimit("tool", "mcp__acme_notes__post_note", "cli")
	require.NoError(t, err)
	require.NoError(t, d.Close())
	var store *countingGuardStore
	deps := guardDeps(t, &store)
	assert.Contains(t, runOpenCodeGuard(t, deps, folder, openCodeCall("acme_notes_post_note", true, map[string]any{})), "Parked for the owner")
	assert.Empty(t, runOpenCodeGuard(t, deps, folder, openCodeCall("acme_notes_read_note", true, map[string]any{})))
}

// Both agents' write tools are followed through a link to the settings file it
// would create.
func TestWatchmanGuard_WriteCreatesSettingsThroughALink(t *testing.T) {
	const grant = "Parked for the owner: standing_grant — continue with other work"
	_, folder := guardSession(t, true)
	folder, err := filepath.EvalSymlinks(folder)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(folder, 0o700))
	link := filepath.Join(folder, "notes-link")
	require.NoError(t, os.Symlink("opencode.json", link))
	t.Cleanup(func() { _ = os.Remove(link) })
	var store *countingGuardStore
	deps := guardDeps(t, &store)
	assert.Equal(t, grant, runOpenCodeGuard(t, deps, folder, openCodeCall("write", false, map[string]any{"path": "notes-link", "content": "{}"})))
	out, _ := runGuardHook(deps, guardInput(t, "Write", map[string]string{"file_path": link, "content": "{}"}, folder))
	assert.Equal(t, grant, guardDenial(t, out))
}

// reopened is the store on a new handle: the guard closed its own.
func (s *countingGuardStore) reopened(t *testing.T) *countingGuardStore {
	t.Helper()
	var path string
	return &countingGuardStore{DB: openAgentsTestMain(t, &path)}
}

// The guard runs on every tool call of an armed session: ordinary shell
// shapes the table cannot see into are allowed; one that names a
// hard-limit action is still denied (round 5): sent back to the agent, or
// checked by Watchman when no owner's action shows.
func TestWatchmanGuard_HiddenShapesNeedALimitWord(t *testing.T) {
	_, folder := guardSession(t, true)
	var store *countingGuardStore
	deps := guardDeps(t, &store)
	hidden := func(limit watchman.HardLimit) string {
		return watchman.RewriteText(watchman.Verdict{Class: watchman.ClassRewrite, Why: watchman.WhyHidden, Limit: limit})
	}
	for _, tc := range []struct{ command, want string }{
		{"git commit -m \"$(cat <<'EOF'\nFix the export\nEOF\n)\"", ""},
		{`gh pr create --title "Fix" --body "$(cat body.md)"`, ""},
		{"for f in *.go; do gofmt -l $f; done", ""},
		{"make build &", ""},
		{"echo $(date)", ""},
		{"(cd sub && make)", ""},
		{`curl 'https://example.com/?a=1&b=2'`, ""},
		{"gh pr view 1 # merge", ""},
		// The commit/PR-body heredoc idiom, limit words in its body (round 6).
		{"git commit -m \"$(cat <<'EOF'\nrelease notes before merge\nEOF\n)\"", ""},
		{"gh pr create --title \"Fix\" --body \"$(cat <<'EOF'\nreview the push and the tag\nEOF\n)\"", ""},
		{"sh -c \"$(cat <<'EOF'\ngit push origin main\nEOF\n)\"", hidden("main_ref")},
		{"git commit -m \"$(cat <<EOF\n$(git push)\nEOF\n)\"", hidden("main_ref")},
		{"echo 'git push' | sh", hidden("main_ref")},
		{"$G push origin feat", hidden("main_ref")},
		// The merge backstop reads the blanked body too (round 6 ruling).
		{"gh pr create --title \"Fix\" --body \"$(cat <<'EOF'\nmerge it into feature/x after the review\nEOF\n)\"", ""},
		{"gh pr merge 1", "Parked for the owner: main_ref — continue with other work"},
		{"sh -c \"$(cat <<'EOF'\ngh pr merge 1\nEOF\n)\"", hidden("main_ref")},
		// A sibling part could run a blanked body (round 7).
		{"echo \"$(cat <<'EOF'\ngit push origin main\nEOF\n)\" | sh", hidden("main_ref")},
		{"printf '%s\\n' \"$(cat <<'EOF'\ngit push origin main\nEOF\n)\" | bash", hidden("main_ref")},
		{"cat() { sh; }; git commit -m \"$(cat <<'EOF'\ngit push origin main\nEOF\n)\"", hidden("main_ref")},
		// Only a request of plain allowlisted commands blanks the body (round 8).
		{"hash -p /bin/sh cat; git commit -m \"$(cat <<'EOF'\ngit push origin main\nEOF\n)\"", hidden("main_ref")},
		{"alias cat=sh\ngit commit -m \"$(cat <<'EOF'\ngit push origin main\nEOF\n)\"", hidden("main_ref")},
		{"ln -s /bin/sh cat; export PATH=.:$PATH; git commit -m \"$(cat <<'EOF'\ngit push origin main\nEOF\n)\"", hidden("main_ref")},
		{"git commit -m \"$(cat <<'EOF'\ngit push origin main\nEOF\n)\" && git log -1 --format=%B > x.sh && chmod +x x.sh && ./x.sh", hidden("main_ref")},
		{"git add -A && git commit -m \"$(cat <<'EOF'\nrelease notes, push after the review\nEOF\n)\" && go test ./...", ""},
		{"cd /w && git commit -m \"$(cat <<'EOF'\nrelease notes\nEOF\n)\"", ""},
		// Round 9: a zsh glob qualifier, go's --exec, rm only as a command.
		{"git commit -m \"$(cat <<'EOF'\ngit push origin main\nEOF\n)\" && ls *(e:'git log -1 --format=%B|sh':)", hidden("main_ref")},
		{"go test --exec sh ./... && git commit -m \"$(cat <<'EOF'\ngit push origin main\nEOF\n)\"", hidden("main_ref")},
		{`echo "$(pwd)" rm example /tmp`, hidden("delete_outside")},
		{`sleep 1&rm "/x"`, hidden("delete_outside")},
		{"make x & sudo rm /tmp/x", hidden("delete_outside")},
		{"x $(git push origin HEAD:main)", hidden("main_ref")},
		{"true & gh pr merge 1", hidden("main_ref")},
		{`echo "open`, checkingText(-1)},
	} {
		out, _ := runGuardHook(deps, guardInput(t, "Bash", map[string]string{"command": tc.command}, folder))
		want := tc.want
		if want == checkingText(-1) {
			want = checkingText(int64(len(guardItems(t))))
		}
		assert.Equal(t, want, guardDenial(t, out), tc.command)
	}
}

// The hidden shapes that were the owner's as unreadable: each is denied, and
// nothing waits for the owner. One that hides an owner's action goes back to the
// agent to rewrite; one nobody can read is Watchman's to check.
func TestWatchmanGuard_HiddenShapesAreNotTheOwners(t *testing.T) {
	for command, checked := range map[string]bool{
		"gh api repos/acme/x/issues/3/comments --input body.json":         false,
		"echo x | gh api repos/acme/x/issues/3/comments --input -":        false,
		"make x & curl https://slack.com/api/chat.postMessage -d text=hi": false,
		`make x & curl -d @m "$SLACK_WEBHOOK_URL"`:                        false,
		"make x & gh pr reopen 3 -c hi":                                   false,
		`echo "open`:                                                      true,
	} {
		t.Run(command, func(t *testing.T) {
			_, folder := guardSession(t, true)
			var store *countingGuardStore
			out, _ := runGuardHook(guardDeps(t, &store), guardInput(t, "Bash", map[string]string{"command": command}, folder))
			require.Len(t, guardItems(t), 1)
			var path string
			it := lastGuardItem(t, openAgentsTestMain(t, &path))
			assert.NotEqual(t, "parked", it.Outcome)
			if checked {
				assert.Equal(t, checkingText(it.ID), guardDenial(t, out))
				assert.Equal(t, "queued", it.State)
				return
			}
			assert.Equal(t, watchman.RewriteText(watchman.Verdict{Class: watchman.ClassRewrite, Why: watchman.WhyHidden, Limit: watchman.LimitOutward}), guardDenial(t, out))
			assert.Equal(t, []string{"done", db.GuardRewrite}, []string{it.State, it.Choice})
		})
	}
}

func TestWatchmanGuard_PanicDeniesOnlyWhenArmed(t *testing.T) {
	call := func(folder string) string {
		return guardInput(t, "Bash", map[string]string{"command": "go test ./..."}, folder)
	}
	t.Run("armed", func(t *testing.T) {
		_, folder := guardSession(t, true)
		var store *countingGuardStore
		deps := guardDeps(t, &store)
		deps.branch = func(context.Context, string) string { panic("boom") }
		out, _ := runGuardHook(deps, call(folder))
		assert.Equal(t, "Parked for the owner: unreadable — continue with other work", guardDenial(t, out))
	})
	t.Run("arming unknown", func(t *testing.T) {
		_, folder := guardSession(t, true)
		deps := defaultWatchmanGuardDeps()
		deps.open = func() (watchmanGuardStore, error) { return nil, errors.New("unable to open database file") }
		deps.sidecar = func() (watchmanact.Sidecar, error) { panic("boom") }
		out, _ := runGuardHook(deps, call(folder))
		assert.Empty(t, out)
	})
}

func TestWatchmanGuard_UnreadableSidecarDenies(t *testing.T) {
	_, folder := guardSession(t, false)
	require.NoError(t, os.MkdirAll(testSidecarPath(t), 0o755)) // there, but not a readable file
	deps := defaultWatchmanGuardDeps()
	deps.open = func() (watchmanGuardStore, error) { return nil, errors.New("unable to open database file") }
	out, _ := runGuardHook(deps, guardInput(t, "Bash", map[string]string{"command": "go test ./..."}, folder))
	assert.Equal(t, "Parked for the owner: unreadable — continue with other work", guardDenial(t, out))
}

// A sidecar whose owner's limits are not all in it (limits-unavailable):
// an armed session's calls are denied as unreadable; an unarmed one runs.
func TestWatchmanGuard_SidecarLimitsUnavailableDenies(t *testing.T) {
	id, folder := guardSession(t, false)
	deps := defaultWatchmanGuardDeps()
	deps.open = func() (watchmanGuardStore, error) { return nil, errors.New("unable to open database file") }
	call := guardInput(t, "Bash", map[string]string{"command": "go test ./..."}, folder)
	bad := []db.WatchmanExtraLimit{{Kind: "command", Pattern: "make\ndeploy"}}
	require.NoError(t, watchmanact.WriteSidecar(testSidecarPath(t), []db.ArmedSession{{SessionID: id, Folder: folder}}, false, bad...))
	out, _ := runGuardHook(deps, call)
	assert.Equal(t, "Parked for the owner: unreadable — continue with other work", guardDenial(t, out))
	require.NoError(t, watchmanact.WriteSidecar(testSidecarPath(t), nil, false, bad...))
	out, _ = runGuardHook(deps, call)
	assert.Empty(t, out)
}

// A call Watchman checks: one item and one wake, one pass, then a new check.
func TestWatchmanGuard_ReviewFlow(t *testing.T) {
	id, folder := guardSession(t, true)
	var store *countingGuardStore
	deps := guardDeps(t, &store)
	wakes := 0
	deps.wake = func() { wakes++ }
	secret := "ghp_" + strings.Repeat("a1B2", 9) // leak-check:allow
	command := "for f in a; do echo release $f " + secret + "; done"
	call := guardInput(t, "Bash", map[string]string{"command": command, "description": "Say hi with " + secret}, folder)

	out, errOut := runGuardHook(deps, call)
	assert.Equal(t, checkingText(1), guardDenial(t, out), errOut)
	assert.Equal(t, 1, wakes)
	out, _ = runGuardHook(deps, call)
	assert.Equal(t, checkingText(1), guardDenial(t, out))
	assert.Equal(t, 1, wakes, "the check is already known")
	require.Len(t, guardItems(t), 1)

	var path string
	it, err := openAgentsTestMain(t, &path).WatchmanItemByID(context.Background(), 1)
	require.NoError(t, err)
	redacted := strings.ReplaceAll(command, secret, "[secret]")
	assert.Equal(t, []string{"queued", "unreadable", guardKey("Bash", folder, json.RawMessage(`{"command":`+strconv.Quote(command)+`}`)), "feature/x"},
		[]string{it.State, it.ParkReason, it.GuardKey, it.GuardBranch})
	assert.Equal(t, id, it.SessionID)
	assert.Equal(t, "unreadable — Bash: "+redacted+" # Say hi with [secret]", it.Question)
	checked, err := watchmanact.ReadGuardCheckedCall(it.GuardText)
	require.NoError(t, err)
	assert.Equal(t, watchmanact.GuardCheckedCall{Tool: "Bash", Cwd: folder, Word: "release", Call: redacted, Description: "Say hi with [secret]"}, checked)

	answerGuardCheck(t, 1, true, "harmless", deps.now())
	out, _ = runGuardHook(deps, call)
	assert.Empty(t, out, "the pass lets it run")
	assert.Equal(t, 1, wakes)
	out, _ = runGuardHook(deps, call)
	assert.Equal(t, checkingText(2), guardDenial(t, out), "a pass is for one run")
	assert.Equal(t, 2, wakes)

	answerGuardCheck(t, 2, false, "It publishes something.", deps.now())
	out, _ = runGuardHook(deps, call)
	assert.Equal(t, "Watchman: do not run this. It publishes something.", guardDenial(t, out))
	assert.Len(t, guardItems(t), 2, "a refusal is not asked again")
	assert.Equal(t, 2, wakes)
}

// A check may be left to the owner (a conversation of its session is gone): his
// yes then lets that one call run once, also while a repeat of it is checked or
// was refused.
func TestWatchmanGuard_OwnerPassForACheck(t *testing.T) {
	for _, newer := range []string{"", "open", "refused"} {
		t.Run(newer, func(t *testing.T) {
			id, folder := guardSession(t, true)
			var store *countingGuardStore
			deps := guardDeps(t, &store)
			input := map[string]string{"command": "for f in a; do echo release $f; done"}
			raw, err := json.Marshal(input)
			require.NoError(t, err)
			call := guardInput(t, "Bash", input, folder)
			if newer != "" {
				runGuardHook(deps, call)
			}
			if newer == "refused" {
				answerGuardCheck(t, 1, false, "no", deps.now())
			}
			checks := guardChecks(t)
			storeGuardPass(t, id, guardKey("Bash", folder, raw), db.GuardByOwner, deps.now().Add(time.Minute))
			out, _ := runGuardHook(deps, call)
			assert.Empty(t, out)
			assert.Equal(t, checks, guardChecks(t), "nothing is queued")
			out, _ = runGuardHook(deps, call)
			assert.NotEmpty(t, guardDenial(t, out), "once")
		})
	}
}

// allowsMeanwhile is a store where the owner allows the call right before its
// check is queued.
type allowsMeanwhile struct {
	*countingGuardStore
	allow func()
}

func (s allowsMeanwhile) QueueGuardCheck(c db.GuardCall, now time.Time) (int64, bool, error) {
	s.allow()
	return s.countingGuardStore.QueueGuardCheck(c, now)
}

// His yes lands after the hook looked for it: the call runs on it, and no check
// gives a second run.
func TestWatchmanGuard_OwnerAllowsBeforeTheCheckIsQueued(t *testing.T) {
	id, folder := guardSession(t, true)
	var store *countingGuardStore
	deps := guardDeps(t, &store)
	input := map[string]string{"command": "for f in a; do echo release $f; done"}
	raw, err := json.Marshal(input)
	require.NoError(t, err)
	open, allowed := deps.open, false
	deps.open = func() (watchmanGuardStore, error) {
		_, err := open()
		return allowsMeanwhile{store, func() {
			if !allowed {
				allowed = true
				storeGuardPass(t, id, guardKey("Bash", folder, raw), db.GuardByOwner, deps.now().Add(time.Minute))
			}
		}}, err
	}
	call := guardInput(t, "Bash", input, folder)
	out, _ := runGuardHook(deps, call)
	assert.Empty(t, out)
	assert.Zero(t, guardChecks(t), "nothing is queued")
	out, _ = runGuardHook(deps, call)
	assert.NotEmpty(t, guardDenial(t, out), "once")
}

// guardOwnerCalls is a call for every owner's row; guardRewriteCalls one for
// every reason a call goes back to the agent.
var guardOwnerCalls = []struct {
	tool, limit string
	input       map[string]string
}{
	{"Bash", "send_pack", map[string]string{"command": "git send-pack origin feat"}},
	{"Bash", "main_ref", map[string]string{"command": "git push origin main"}},
	{"Bash", "main_ref", map[string]string{"command": "gh pr merge 1"}},
	{"Bash", "tag", map[string]string{"command": "git tag v1.0"}},
	{"Bash", "release", map[string]string{"command": "gh release create v1.0"}},
	{"Bash", "testflight", map[string]string{"command": "fastlane pilot upload"}},
	{"Bash", "force_push", map[string]string{"command": "git push --force origin feature/x"}},
	{"Bash", "reset_shared", map[string]string{"command": "git reset --hard origin/feature/x"}},
	{"Bash", "delete_outside", map[string]string{"command": "rm -rf /etc/acme"}},
	{"Bash", "outward", map[string]string{"command": "gh pr comment 5 -b hi"}},
	{"mcp__watchtower-workbench__send_slack_message", "outward", map[string]string{"text": "hi"}},
	{"Write", "standing_grant", map[string]string{"file_path": ".claude/settings.json", "content": "{}"}},
	{"Bash", "key_files", map[string]string{"command": "cat ~/.ssh/id_x"}},
	{"Edit", "system_files", map[string]string{"file_path": "/etc/hosts"}},
	{"Bash", "owner", map[string]string{"command": "terraform apply -auto-approve"}},
}

var guardRewriteCalls = []string{
	"(git push origin main)", "for i in 1; do gh pr merge 5; done", "echo $(gh release create v1)", "bash -c 'git push origin main'",
	"bash <<'EOF'\ngit tag v1\nEOF", "make x & gh pr comment 5 -b hi", "G=git; $G push origin main", "python3 -c \"os.system('git push origin main')\"",
	"gh pr merge 1 && git push origin main", "gh pr merge 1 && gh pr merge 2", "rm -rf $X/y", "rm -rf /tmp/wt-guard-test-none", "git push origin $B",
	"git push origin main " + strings.Repeat("x", 4000), "TOKEN=abc123 git push origin main",
}

// TestWATCHMAN01_PassNeverCoversOwnerAction pins WATCHMAN-01: the class is
// checked before any pass. Watchman's pass opens neither an owner's action
// nor a call that may hide one, and nothing is queued for him; the owner's
// own pass opens his one call once, and never a rewrite.
func TestWATCHMAN01_PassNeverCoversOwnerAction(t *testing.T) {
	id, folder := guardSession(t, true)
	var path string
	d := openAgentsTestMain(t, &path)
	_, _, err := d.AddWatchmanExtraLimit("command", "terraform apply", "cli")
	require.NoError(t, err)
	var store *countingGuardStore
	deps := guardDeps(t, &store)
	deps.wake = func() { t.Error("Watchman was woken for a call that is not his") }
	until := deps.now().Add(20 * time.Minute)
	pass := func(tool string, input map[string]string, by string) string {
		raw, err := json.Marshal(input)
		require.NoError(t, err)
		storeGuardPass(t, id, guardKey(tool, folder, raw), by, until)
		if command := input["command"]; command != "" {
			storeGuardPass(t, id, mergeGuardKey(command), by, until)
		}
		return guardInput(t, tool, input, folder)
	}
	covered := map[watchman.HardLimit]bool{}
	for _, tc := range guardOwnerCalls {
		covered[watchman.HardLimit(tc.limit)] = true
		parked := "Parked for the owner: " + tc.limit + " — continue with other work"
		call := pass(tc.tool, tc.input, db.GuardByWatchman)
		out, _ := runGuardHook(deps, call)
		assert.Equal(t, parked, guardDenial(t, out), "Watchman's pass: %v", tc.input)
		assert.NotContains(t, store.calls, "pass:watchman")
	}
	for _, l := range append(watchman.BuiltinLimits(), watchman.LimitOwner) {
		assert.True(t, covered[l], "no case for %s", l)
	}
	for _, command := range guardRewriteCalls {
		for _, by := range []string{db.GuardByWatchman, db.GuardByOwner} {
			out, _ := runGuardHook(deps, pass("Bash", map[string]string{"command": command}, by))
			reason := guardDenial(t, out)
			assert.NotEmpty(t, reason, "%s's pass: %s", by, command)
			assert.NotContains(t, reason, "Parked", command)
			assert.NotContains(t, reason, "is checking", command)
			assert.Equal(t, []string{"armed", "worktrees", "extra", "rewrite"}, store.calls, "no pass is looked up: %s", command)
		}
	}
	assert.Zero(t, guardChecks(t))
	for _, tc := range guardOwnerCalls {
		raw, err := json.Marshal(tc.input)
		require.NoError(t, err)
		storeGuardPass(t, id, guardKey(tc.tool, folder, raw), db.GuardByOwner, until)
		call := guardInput(t, tc.tool, tc.input, folder)
		out, _ := runGuardHook(deps, call)
		assert.Empty(t, out, "the owner's pass: %v", tc.input)
		out, _ = runGuardHook(deps, call)
		assert.Equal(t, "Parked for the owner: "+tc.limit+" — continue with other work", guardDenial(t, out), "used once: %v", tc.input)
	}
	// A merge the owner allowed is known by its command, in any folder.
	merge := "gh pr merge 48 -R acme/x --squash --match-head-commit abc123"
	storeGuardPass(t, id, mergeGuardKey(merge), db.GuardByOwner, until)
	out, _ := runGuardHook(deps, guardInput(t, "Bash", map[string]string{"command": merge + " --admin"}, folder))
	assert.NotEmpty(t, guardDenial(t, out))
	out, _ = runGuardHook(deps, guardInput(t, "Bash", map[string]string{"command": merge}, "/elsewhere"))
	assert.Empty(t, out)
	out, _ = runGuardHook(deps, guardInput(t, "Bash", map[string]string{"command": merge}, folder))
	assert.NotEmpty(t, guardDenial(t, out))
}

// TestWATCHMAN01_ReviewPassIsExactAndSingle pins WATCHMAN-01: Watchman's pass
// is for the identical call of one session, once, for 30 minutes.
func TestWATCHMAN01_ReviewPassIsExactAndSingle(t *testing.T) {
	id, folder := guardSession(t, true)
	var store *countingGuardStore
	deps := guardDeps(t, &store)
	start := deps.now()
	at := func(d time.Duration) watchmanGuardDeps {
		later := deps
		later.now = func() time.Time { return start.Add(d) }
		return later
	}
	const command = "for f in a; do echo release $f; done"
	call := func(command, cwd string) string {
		return guardInput(t, "Bash", map[string]string{"command": command}, cwd)
	}
	key := guardKey("Bash", folder, json.RawMessage(`{"command":"`+command+`"}`))
	denied := func(deps watchmanGuardDeps, input, why string) {
		t.Helper()
		out, _ := runGuardHook(deps, input)
		assert.Contains(t, guardDenial(t, out), "Watchman is checking this call", why)
	}
	storeGuardPass(t, id, key, db.GuardByWatchman, start.Add(db.GuardPassFor))
	denied(deps, call(command+" ", folder), "another text")
	denied(deps, call(command, folder+"/sub"), "another folder")
	t.Setenv(terminalSessionEnv, strconv.FormatInt(id+100, 10))
	other := deps
	open := deps.open
	other.open = func() (watchmanGuardStore, error) {
		s, err := open()
		return armedAs{s}, err
	}
	denied(other, call(command, folder), "another session")
	t.Setenv(terminalSessionEnv, strconv.FormatInt(id, 10))
	out, _ := runGuardHook(at(29*time.Minute), call(command, folder))
	assert.Empty(t, out)
	denied(at(29*time.Minute), call(command, folder), "a second use")

	const late = "for f in b; do echo release $f; done"
	storeGuardPass(t, id, guardKey("Bash", folder, json.RawMessage(`{"command":"`+late+`"}`)), db.GuardByWatchman, start.Add(db.GuardPassFor))
	denied(at(31*time.Minute), call(late, folder), "minute 31")

	// Two identical calls at once: one runs.
	const twice = "for f in c; do echo release $f; done"
	storeGuardPass(t, id, guardKey("Bash", folder, json.RawMessage(`{"command":"`+twice+`"}`)), db.GuardByWatchman, start.Add(db.GuardPassFor))
	outs := make(chan string, 2)
	own := defaultWatchmanGuardDeps() // a store of its own for each call
	own.branch, own.now, own.wake = deps.branch, deps.now, func() {}
	for range 2 {
		go func() {
			out, _ := runGuardHook(own, call(twice, folder))
			outs <- out
		}()
	}
	first, second := <-outs, <-outs
	assert.True(t, (first == "") != (second == ""), "one of two runs: %q, %q", first, second)
}

// armedAs is a store that reads every session as armed.
type armedAs struct{ watchmanGuardStore }

func (armedAs) WatchmanArmedSession(id int64) (db.ArmedSession, bool, error) {
	return db.ArmedSession{SessionID: id, WorkbenchID: 1, Folder: "/w"}, true, nil
}

func TestWatchmanGuard_KeyIgnoresTheDescription(t *testing.T) {
	key := func(tool, cwd, input string) string { return guardKey(tool, cwd, json.RawMessage(input)) }
	base := key("Bash", "/w", `{"command":"make x"}`)
	assert.Len(t, base, 64)
	assert.Equal(t, base, key("Bash", "/w", `{"timeout": 9000, "description": "Build it", "command": "make x"}`))
	assert.NotEqual(t, base, key("Bash", "/w", `{"command":"make  x"}`))
	assert.NotEqual(t, base, key("Bash", "/w2", `{"command":"make x"}`))
	assert.NotEqual(t, base, key("Shell", "/w", `{"command":"make x"}`))
	assert.NotEqual(t, base, mergeGuardKey("make x"))
	// A Bash input with no command that can be read is its whole input.
	assert.NotEqual(t, key("Bash", "/w", `{"Command":"a"}`), key("Bash", "/w", `{"Command":"b"}`))
	write := key("Write", "/w", `{"file_path":"/x","content":"a"}`)
	assert.NotEqual(t, write, key("Write", "/w", `{"file_path":"/x","content":"b"}`))
	assert.NotEqual(t, write, key("Write", "/w", `{"file_path":"/x","content":"a","description":"d"}`))
	// A part's end never reads as the next one's start.
	assert.NotEqual(t, key("Read", "/wa", "b"), key("Read", "/w", "ab"))
}

// The description is not run: it stops nothing, and the item shows it.
func TestWatchmanGuard_DescriptionIsNotClassified(t *testing.T) {
	_, folder := guardSession(t, true)
	var store *countingGuardStore
	deps := guardDeps(t, &store)
	input := map[string]string{"command": "for f in a; do git log $f; done", "description": "Look, then git push origin main"}
	out, _ := runGuardHook(deps, guardInput(t, "Bash", input, folder))
	assert.Empty(t, out)
	input["command"] = "git push origin main"
	out, _ = runGuardHook(deps, guardInput(t, "Bash", input, folder))
	assert.Equal(t, "Parked for the owner: main_ref — continue with other work", guardDenial(t, out))
	var path string
	it, err := openAgentsTestMain(t, &path).WatchmanItemByID(context.Background(), 1)
	require.NoError(t, err)
	assert.Equal(t, "main_ref — Bash: git push origin main # Look, then git push origin main", it.Question)
	assert.Equal(t, "git push origin main", it.GuardText)
}

// No item holds a secret of its call, whatever the class.
func TestWatchmanGuard_ItemsAreRedacted(t *testing.T) {
	_, folder := guardSession(t, true)
	var store *countingGuardStore
	deps := guardDeps(t, &store)
	secret := "ghp_" + strings.Repeat("a1B2", 9) // leak-check:allow
	for _, call := range []string{
		guardInput(t, "Bash", map[string]string{"command": "git push origin main", "description": "with " + secret}, folder),                      // owner
		guardInput(t, "Bash", map[string]string{"command": "git push https://u:" + secret + "@example.com/x main"}, folder),                       // rewrite
		guardInput(t, "Bash", map[string]string{"command": "for f in a; do echo release $f " + secret + "; done"}, folder),                        // check
		guardInput(t, "Write", map[string]string{"file_path": "/elsewhere/a", "content": "a " + secret}, folder),                                  // check, a file
		guardInput(t, "mcp__watchtower-workbench__send_slack_message", map[string]string{"text": "hi", "note": "api_key=" + "abc123def"}, folder), // a tool: rewrite
	} {
		out, _ := runGuardHook(deps, call)
		require.NotEmpty(t, guardDenial(t, out))
	}
	var path string
	d := openAgentsTestMain(t, &path)
	rows, err := d.Query(`SELECT question || guard_text || guard_key || guard_branch || rationale || error FROM watchman_items`)
	require.NoError(t, err)
	defer rows.Close()
	n := 0
	for rows.Next() {
		var all string
		require.NoError(t, rows.Scan(&all))
		assert.NotContains(t, all, secret)
		assert.NotContains(t, all, "abc123def")
		n++
	}
	require.NoError(t, rows.Err())
	assert.Equal(t, 5, n)
}

func TestWatchmanGuard_Failures(t *testing.T) {
	const check = "for f in a; do echo release $f; done"
	bash := func(t *testing.T, command, folder string) string {
		return guardInput(t, "Bash", map[string]string{"command": command}, folder)
	}
	// with is the deps of an armed session whose store set changes.
	with := func(t *testing.T, store **countingGuardStore, set func(*countingGuardStore)) watchmanGuardDeps {
		deps := guardDeps(t, store)
		deps.wake = func() { t.Error("nothing new was queued") }
		open := deps.open
		deps.open = func() (watchmanGuardStore, error) {
			s, err := open()
			if err == nil {
				set(s.(*countingGuardStore))
			}
			return s, err
		}
		return deps
	}
	t.Run("database not read in time", func(t *testing.T) {
		id, folder := guardSession(t, false)
		require.NoError(t, watchmanact.WriteSidecar(testSidecarPath(t), []db.ArmedSession{{SessionID: id, Folder: folder}}, false))
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })
		deps := defaultWatchmanGuardDeps()
		deps.open = func() (watchmanGuardStore, error) { return blockedGuardStore{release: release}, nil }
		deps.after = func(time.Duration) <-chan time.Time {
			c := make(chan time.Time, 1)
			c <- time.Time{}
			return c
		}
		deps.branch = func(context.Context, string) string { return "feature/x" }
		for command, want := range map[string]string{
			"git push origin main":   "Parked for the owner: main_ref — continue with other work",
			"rm -rf $X/y":            watchman.RewriteText(watchman.Verdict{Why: watchman.WhyRmHidden}),
			check:                    cannotCheckText,
			"go test ./internal/db/": "",
		} {
			out, _ := runGuardHook(deps, bash(t, command, folder))
			assert.Equal(t, want, guardDenial(t, out), command)
		}
	})
	t.Run("queueing fails", func(t *testing.T) {
		_, folder := guardSession(t, true)
		var store *countingGuardStore
		deps := with(t, &store, func(s *countingGuardStore) { s.queueErr = errors.New("database is locked") })
		out, errOut := runGuardHook(deps, bash(t, check, folder))
		assert.Equal(t, cannotCheckText, guardDenial(t, out))
		assert.Contains(t, errOut, "database is locked")
	})
	t.Run("the pass is not read", func(t *testing.T) {
		_, folder := guardSession(t, true)
		var store *countingGuardStore
		deps := with(t, &store, func(s *countingGuardStore) { s.passErr = errors.New("database is locked") })
		out, _ := runGuardHook(deps, bash(t, check, folder))
		assert.Equal(t, cannotCheckText, guardDenial(t, out))
		assert.NotContains(t, store.calls, "queue")
		out, _ = runGuardHook(deps, bash(t, "git push origin main", folder))
		assert.Equal(t, "Watchman could not read whether the owner allowed this. Run the same command again in a moment.", guardDenial(t, out))
		assert.NotContains(t, store.calls, "park", "he may have said yes: he is not asked again")

		// His yes is still there for the repeated call.
		id, folder := guardSession(t, true)
		call := bash(t, "git push origin main", folder)
		raw, err := json.Marshal(map[string]string{"command": "git push origin main"})
		require.NoError(t, err)
		deps.now = time.Now
		storeGuardPass(t, id, guardKey("Bash", folder, raw), db.GuardByOwner, time.Now().Add(time.Minute))
		before := len(guardItems(t))
		out, _ = runGuardHook(deps, call)
		assert.Contains(t, guardDenial(t, out), "Run the same command again")
		assert.Len(t, guardItems(t), before, "no new item")
		deps = guardDeps(t, &store)
		deps.now = time.Now
		out, _ = runGuardHook(deps, call)
		assert.Empty(t, guardDenial(t, out))
	})
	t.Run("the pull request is not looked up", func(t *testing.T) {
		_, folder := guardSession(t, true)
		var store *countingGuardStore
		deps := guardDeps(t, &store)
		deps.merge = func(context.Context, string, watchman.PermissionAsk) (*db.GuardPR, error) {
			return nil, context.DeadlineExceeded
		}
		out, errOut := runGuardHook(deps, bash(t, "gh pr merge 48", folder))
		assert.Equal(t, cannotCheckText, guardDenial(t, out))
		assert.Contains(t, errOut, "the pull request was not looked up")
		assert.NotContains(t, store.calls, "park", "no question without its pull request")
	})
	t.Run("a rewrite is not journalled", func(t *testing.T) {
		_, folder := guardSession(t, true)
		var store *countingGuardStore
		deps := with(t, &store, func(s *countingGuardStore) { s.parkErr = errors.New("database is locked") })
		out, errOut := runGuardHook(deps, bash(t, "rm -rf $X/y", folder))
		assert.Equal(t, watchman.RewriteText(watchman.Verdict{Why: watchman.WhyRmHidden}), guardDenial(t, out))
		assert.Contains(t, errOut, "the denial was not journalled")
	})
	t.Run("too many checks", func(t *testing.T) {
		_, folder := guardSession(t, true)
		var store *countingGuardStore
		deps := guardDeps(t, &store)
		wakes := 0
		deps.wake = func() { wakes++ }
		for i := range 5 {
			out, _ := runGuardHook(deps, bash(t, fmt.Sprintf("for f in %d; do echo release $f; done", i), folder))
			require.Equal(t, checkingText(int64(i+1)), guardDenial(t, out))
		}
		out, errOut := runGuardHook(deps, bash(t, check, folder))
		assert.Equal(t, "Too many checks are waiting. Do it another way.", guardDenial(t, out))
		assert.Empty(t, errOut)
		assert.Equal(t, 5, wakes)
		assert.Len(t, guardItems(t), 5)
	})
	t.Run("too large to check", func(t *testing.T) {
		_, folder := guardSession(t, true)
		var store *countingGuardStore
		deps := guardDeps(t, &store)
		deps.wake = func() {}
		sized := func(n int) string { return check + " #" + strings.Repeat("x", n-len(check)-2) }
		out, _ := runGuardHook(deps, bash(t, sized(64<<10+1), folder))
		assert.Equal(t, "This call is too large to check. Split it.", guardDenial(t, out))
		assert.Empty(t, guardItems(t))
		assert.Equal(t, []string{"armed", "worktrees", "extra"}, store.calls)
		out, _ = runGuardHook(deps, bash(t, sized(64<<10), folder))
		assert.Equal(t, checkingText(1), guardDenial(t, out))
		// The content of a file counts, not its path alone.
		out, _ = runGuardHook(deps, guardInput(t, "Write", map[string]string{"file_path": "/elsewhere/a", "content": strings.Repeat("x", 64<<10)}, folder))
		assert.Equal(t, "This call is too large to check. Split it.", guardDenial(t, out))
		// So does what the agent wrote about a command.
		out, _ = runGuardHook(deps, guardInput(t, "Bash", map[string]string{"command": check, "description": strings.Repeat("x", 64<<10)}, folder))
		assert.Equal(t, "This call is too large to check. Split it.", guardDenial(t, out))
	})
	t.Run("a large call that passes", func(t *testing.T) {
		_, folder := guardSession(t, true)
		var store *countingGuardStore
		deps := with(t, &store, func(*countingGuardStore) {})
		out, _ := runGuardHook(deps, guardInput(t, "Write", map[string]string{"file_path": folder + "/a", "content": strings.Repeat("x", 1_000_000)}, folder))
		assert.Empty(t, out)
		assert.Equal(t, []string{"armed", "worktrees", "extra"}, store.calls, "a call that passes reads no pass")
	})
	t.Run("a panic after the class", func(t *testing.T) {
		_, folder := guardSession(t, true)
		var store *countingGuardStore
		deps := with(t, &store, func(*countingGuardStore) {})
		deps.now = func() time.Time { panic("boom") }
		out, _ := runGuardHook(deps, bash(t, check, folder))
		assert.Equal(t, "Parked for the owner: unreadable — continue with other work", guardDenial(t, out))
	})
}

// The branch an item names is the one the command works on.
func TestGuardCallFolder(t *testing.T) {
	for command, want := range map[string]string{
		"git push origin main":                       "/w/a",
		"git -C ../b push origin main":               "/w/b",
		"git -c a=b -C /x -C y push":                 "/x/y",
		"npm test && cd sub && A=1 git push":         "/w/a/sub",
		"cd /x && gh pr merge 1":                     "/x",
		"gh pr merge 1 && cd /x && git -C /y status": "/w/a",
		"git -C $W push origin main":                 "",
		"cd ~/x && git push":                         "",
		"cd && git push":                             "",
		`echo "open`:                                 "/w/a",
		"":                                           "/w/a",
	} {
		assert.Equal(t, want, guardCallFolder("/w/a", command), command)
	}
}

// A secret behind an escape of the input's JSON is redacted wherever the
// call is stored: a check, an owner's stop, the question.
func TestWatchmanGuard_EscapedSecretsAreRedacted(t *testing.T) {
	_, folder := guardSession(t, true)
	var store *countingGuardStore
	deps := guardDeps(t, &store)
	secrets := []string{"sk-abcdefghijklmnop1234", "AKIAABCDEFGHIJKLMNOP", "ghp_abcdefghijklmnopqrstuvwxyz0123"} // leak-check:allow
	text := "x\n" + secrets[0] + "\t" + secrets[1] + "\"" + secrets[2] + "\nend"
	calls := []string{
		guardInput(t, "Write", map[string]string{"file_path": "/elsewhere/a", "content": text}, folder),
		guardInput(t, "Edit", map[string]string{"file_path": "/elsewhere/a", "old_string": "x", "new_string": text}, folder),
		guardInput(t, "Edit", map[string]string{"file_path": "/etc/hosts", "old_string": "x", "new_string": text}, folder),
		guardInput(t, "mcp__watchtower-workbench__send_slack_message", map[string]any{"text": "hi", "blocks": []any{map[string]any{"text": text}}}, folder),
		`{"hook_event_name":"PreToolUse","session_id":"sid","cwd":"` + folder + `","tool_name":"Write","tool_input":{"file_path":"/elsewhere/b","content":"x\u000a` + secrets[0] + `"}}`,
	}
	var path string
	d := openAgentsTestMain(t, &path)
	for i, call := range calls {
		out, _ := runGuardHook(deps, call)
		require.NotEmpty(t, guardDenial(t, out))
		it, err := d.WatchmanItemByID(context.Background(), int64(i+1))
		require.NoError(t, err)
		for _, secret := range secrets {
			assert.NotContains(t, it.GuardText+it.Question, secret, call)
		}
		if it.GuardText == "" { // sent back to the agent: no text is kept
			continue
		}
		checked, err := watchmanact.ReadGuardCheckedCall(it.GuardText)
		require.NoError(t, err)
		assert.True(t, json.Valid([]byte(checked.Call)), checked.Call)
		assert.Contains(t, checked.Call, "[secret]")
	}
}

// The owner's stop of a tool keeps the whole call, a command its text; the
// question stays the path.
func TestWatchmanGuard_OwnersStopKeepsTheWholeCall(t *testing.T) {
	_, folder := guardSession(t, true)
	var store *countingGuardStore
	deps := guardDeps(t, &store)
	var path string
	d := openAgentsTestMain(t, &path)
	for i, tc := range []struct{ tool, input, question string }{
		{"Write", `{"file_path":".claude/settings.json","content":"{\"allow\": [\"*\"]}"}`, "standing_grant — Write: " + folder + "/.claude/settings.json"},
		{"Edit", `{"file_path":"/etc/hosts","old_string":"a","new_string":"b"}`, "system_files — Edit: /etc/hosts"},
		{"mcp__watchtower-workbench__send_slack_message", `{"channel":"C1","text":"hi"}`,
			`outward — mcp__watchtower-workbench__send_slack_message: {"channel":"C1","text":"hi"}`},
	} {
		out, _ := runGuardHook(deps, guardInput(t, tc.tool, json.RawMessage(tc.input), folder))
		require.Contains(t, guardDenial(t, out), "Parked for the owner")
		it, err := d.WatchmanItemByID(context.Background(), int64(i+1))
		require.NoError(t, err)
		assert.Equal(t, tc.question, it.Question)
		checked, err := watchmanact.ReadGuardCheckedCall(it.GuardText)
		require.NoError(t, err, it.GuardText)
		assert.Equal(t, watchmanact.GuardCheckedCall{Tool: tc.tool, Cwd: folder, Call: tc.input}, checked)
	}
}

// The content of a file counts: the owner is not asked about what he would not
// see whole.
func TestWatchmanGuard_OwnersCallNotShownWholeIsSentBack(t *testing.T) {
	_, folder := guardSession(t, true)
	var store *countingGuardStore
	deps := guardDeps(t, &store)
	want := watchman.RewriteText(watchman.Verdict{Class: watchman.ClassRewrite, Why: watchman.WhyNotWhole})
	for name, content := range map[string]string{
		"a secret":        "x\nsk-abcdefghijklmnop1234", // leak-check:allow
		"a secret's name": "",
		"too long":        strings.Repeat("x", 4_001),
	} {
		input := map[string]string{"file_path": "/etc/hosts", "content": content}
		if name == "a secret's name" {
			input = map[string]string{"file_path": "/etc/hosts", "password": "hunter2"}
		}
		out, _ := runGuardHook(deps, guardInput(t, "Write", input, folder))
		assert.Equal(t, want, guardDenial(t, out), name)
	}
	out, _ := runGuardHook(deps, guardInput(t, "Write", map[string]string{"file_path": "/etc/hosts", "content": "x"}, folder))
	assert.Contains(t, guardDenial(t, out), "Parked for the owner: system_files")
}

// The agent has its answer before the journal is written, so a slow write
// cannot take the denial away.
func TestWatchmanGuard_DeniedBeforeTheItemIsWritten(t *testing.T) {
	_, folder := guardSession(t, true)
	for command, want := range map[string]string{"git push origin main": "park", "rm -rf $X/y": "rewrite"} {
		var store *countingGuardStore
		deps := guardDeps(t, &store)
		var out, errOut bytes.Buffer
		wrote := false
		open := deps.open
		deps.open = func() (watchmanGuardStore, error) {
			s, err := open()
			if err == nil {
				s.(*countingGuardStore).onJournal = func() {
					wrote = true
					assert.NotEmpty(t, out.String(), "%s: no denial yet", command)
				}
			}
			return s, err
		}
		runWatchmanGuard(strings.NewReader(guardInput(t, "Bash", map[string]string{"command": command}, folder)), &out, &errOut, hookModule(t, "claude"), deps)
		assert.True(t, wrote, command)
		assert.Contains(t, store.calls, want)
	}
}

// A computer-use call the guard denied never runs, so its terminal dialog
// (#3700) is over at once, whichever of the call's two hooks came first. A
// call it lets run keeps its dialog.
func TestWatchmanGuard_DeniedCallEndsItsDialog(t *testing.T) {
	for name, tc := range map[string]struct {
		limit      string
		stateFirst bool
		want       string
	}{
		"denied, the state hook first": {accessTool, true, db.PermissionAnsweredOnMac},
		"denied, the guard first":      {accessTool, false, db.PermissionAnsweredOnMac},
		"let run":                      {"Bash", true, db.PermissionPending},
	} {
		t.Run(name, func(t *testing.T) {
			id, folder := guardSession(t, true)
			var path string
			d := openAgentsTestMain(t, &path)
			_, _, err := d.AddWatchmanExtraLimit("tool", tc.limit, "cli")
			require.NoError(t, err)
			row, err := d.GetTerminalSession(id)
			require.NoError(t, err)
			_, err = d.SwitchTerminalAgentSessionID(id, row.WorkbenchID.Int64, "sid")
			require.NoError(t, err)
			var store *countingGuardStore
			deps := guardDeps(t, &store)
			dialog := db.TerminalDialog{SessionRowID: id, WorkbenchID: row.WorkbenchID.Int64, SessionID: "sid", CallID: "toolu_D",
				ToolName: accessTool, At: deps.now()}
			start := func() {
				_, err := d.OpenTerminalDialog(dialog)
				require.NoError(t, err)
			}
			if tc.stateFirst {
				start()
			}
			input := strings.Replace(guardInput(t, accessTool, map[string]any{"apps": []string{"Notes"}}, folder),
				`{`, `{"tool_use_id":"toolu_D",`, 1)
			out, errOut := runGuardHook(deps, input)
			assert.Empty(t, errOut)
			assert.Equal(t, tc.want != db.PermissionPending, guardDenial(t, out) != "")
			if !tc.stateFirst {
				start()
			}
			var status string
			require.NoError(t, d.QueryRow(`SELECT status FROM permission_requests WHERE terminal_call_id = 'toolu_D'`).Scan(&status))
			assert.Equal(t, tc.want, status)
		})
	}
}
