package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentfiles"
	"watchtower/internal/db"
)

// promptChain is an armed session's real repository whose agent has no allow
// rule: a call the guard hook lets run raises Claude Code's permission prompt.
type promptChain struct {
	*guardRepo
	sid  string
	warn string // what the prompt's hook says on stderr
	head string // of pull request 48
}

func newPromptChain(t *testing.T) *promptChain {
	t.Helper()
	c := &promptChain{guardRepo: newGuardRepo(t), sid: briefLaunchID, head: guardHead}
	ghAnswers(t, &c.head)
	_, err := c.d.Exec(`UPDATE terminal_sessions SET agent_session_id = ? WHERE id = ?`, c.sid, c.id)
	require.NoError(t, err)
	// A merge is Watchman's only when the guard has read what the owner wrote in
	// the session: here a transcript with no line of his, for each conversation.
	dir := filepath.Join(agentsClaudeDir(), "projects", agentfiles.Slug(c.work))
	require.NoError(t, os.MkdirAll(dir, 0o755))
	rows, err := c.d.Query(`SELECT agent_session_id FROM terminal_session_agent_sessions WHERE terminal_session_id = ?1
		UNION SELECT agent_session_id FROM terminal_sessions WHERE id = ?1`, c.id)
	require.NoError(t, err)
	defer rows.Close()
	for rows.Next() {
		var conv string
		require.NoError(t, rows.Scan(&conv))
		require.NoError(t, os.WriteFile(filepath.Join(dir, conv+".jsonl"), []byte(`{"type":"assistant","uuid":"a1","timestamp":"2026-12-31T10:00:00.000Z",`+
			`"message":{"role":"assistant","content":[{"type":"text","text":"On it."}]}}`+"\n"), 0o600))
	}
	require.NoError(t, rows.Err())
	fastPermissionPoll(t)
	return c
}

// prompt runs the PermissionRequest hook of a call. No pass answers it when the
// request stays pending: the hook is then stopped and prints nothing.
func (c *promptChain) prompt(tool string, input any) string {
	c.t.Helper()
	raw, err := json.Marshal(map[string]any{"hook_event_name": "PermissionRequest", "session_id": c.sid, "tool_name": tool,
		"tool_input": input, "cwd": c.work})
	require.NoError(c.t, err)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	was := readPermissionRequest
	defer func() { readPermissionRequest = was }()
	readPermissionRequest = func(d *db.DB, id int64) (*db.PermissionRequest, error) {
		stop() // it is pending: nobody else answers here
		return was(d, id)
	}
	var out, errOut bytes.Buffer
	runPermissionWaitHook(ctx, hookModule(c.t, "claude"), bytes.NewReader(raw), &out, &errOut, "1")
	assert.Contains(c.t, errOut.String(), c.warn)
	if c.warn == "" {
		assert.Empty(c.t, errOut.String())
	}
	return out.String()
}

func bashInput(command string) map[string]string { return map[string]string{"command": command} }

// yes stops the call, gives the owner's yes and returns what the agent then has
// to run.
func (c *promptChain) yes(tool string, input any) (run any) {
	c.t.Helper()
	require.Contains(c.t, c.hook(tool, input), "Parked for the owner")
	item := strconv.FormatInt(c.lastItem().ID, 10)
	pinned := ""
	if c.lastItem().MergePR != nil {
		_, err := guardCLI(c.t, "retry", item)
		require.NoError(c.t, err)
		pinned = "gh pr merge 48 -R acme/x --squash --match-head-commit " + c.head
	}
	_, err := guardCLI(c.t, "allow", item)
	require.NoError(c.t, err)
	if pinned != "" {
		return bashInput(pinned)
	}
	return input
}

// hook runs the guard hook on a call; "" lets it run.
func (c *promptChain) hook(tool string, input any) string {
	c.t.Helper()
	out, _ := runGuardHook(c.deps, guardInput(c.t, tool, input, c.work))
	return guardDenial(c.t, out)
}

// TestWATCHMAN01_OwnersYesAnswersThePrompt pins WATCHMAN-01: the owner's yes to
// a stopped call also answers the agent's own permission prompt for that call,
// once and right after the guard let it run; nothing else does.
func TestWATCHMAN01_OwnersYesAnswersThePrompt(t *testing.T) {
	long := "gh release create v1 --notes '" + strings.Repeat("x", permissionSummaryRunes+500) + "'"
	for name, c := range map[string]struct {
		tool  string
		input any
	}{
		"a push":                         {"Bash", bashInput("git push origin HEAD:main")},
		"a release":                      {"Bash", bashInput("gh release create v1")},
		"a delete":                       {"Bash", bashInput("rm -rf /etc/elsewhere")},
		"a pinned merge":                 {"Bash", bashInput("gh pr merge 48 --squash")},
		"a file":                         {"Write", map[string]string{"file_path": "/etc/hosts", "content": "127.0.0.1 acme"}},
		"longer than the prompt's text":  {"Bash", bashInput(long)},
		"with a description beside it":   {"Bash", map[string]string{"command": "gh release create v2", "description": "Release"}},
		"a tool of the GitHub connector": {"mcp__github__merge_pull_request", map[string]any{"owner": "acme", "repo": "x", "pullNumber": 48}},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPromptChain(t)
			setAutoMerge(t, p.d, "off") // the owner's merges
			p.git("remote", "set-url", "origin", p.remote)
			p.commit("one")
			if name == "a pinned merge" {
				p.git("remote", "set-url", "origin", "git@github.com:acme/x.git") // leak-check:allow: test git remote URL, not an email
			}
			run := p.yes(c.tool, c.input)
			tool := c.tool
			if _, pinned := run.(map[string]string)["command"]; pinned {
				tool = "Bash"
			}
			assert.Empty(t, p.prompt(tool, run), "the guard has not let it run yet")
			require.Empty(t, p.hook(tool, run))
			assert.Empty(t, p.prompt("Bash", bashInput("gh release create v9")), "another command")
			assert.Equal(t, permissionAllowJSON, p.prompt(tool, run))
			var status, by string
			require.NoError(t, p.d.QueryRow(`SELECT status, decided_by FROM permission_requests ORDER BY id DESC LIMIT 1`).Scan(&status, &by))
			assert.Equal(t, []string{db.PermissionAllowed, db.PermissionByOwnersPass}, []string{status, by})
			var last int64
			require.NoError(t, p.d.QueryRow(`SELECT MAX(id) FROM permission_requests`).Scan(&last))
			var items int
			require.NoError(t, p.d.QueryRow(`SELECT COUNT(*) FROM watchman_items WHERE kind = 'permission' AND ref_id = ?`, last).Scan(&items))
			assert.Zero(t, items, "nothing for Watchman to decide, judge or learn")
			assert.Empty(t, p.prompt(tool, run), "a second prompt")
		})
	}
}

func TestWATCHMAN01_OwnersYesAnswersOnlyItsPrompt(t *testing.T) {
	const command = "gh release create v1"
	t.Run("another session", func(t *testing.T) {
		p := newPromptChain(t)
		run := p.yes("Bash", bashInput(command))
		require.Empty(t, p.hook("Bash", run))
		other, _ := armSession(t, 1, "claude", nil, false)
		_, err := p.d.Exec(`UPDATE terminal_sessions SET agent_session_id = CASE id WHEN ? THEN ? ELSE 'gone' END`, other, p.sid)
		require.NoError(t, err)
		t.Setenv(terminalSessionEnv, strconv.FormatInt(other, 10))
		assert.Empty(t, p.prompt("Bash", run))
	})
	t.Run("time", func(t *testing.T) {
		p := newPromptChain(t)
		run := p.yes("Bash", bashInput(command))
		require.Empty(t, p.hook("Bash", run))
		was := hookNow
		t.Cleanup(func() { hookNow = was })
		hookNow = func() time.Time { return time.Now().Add(db.PromptPassFor + 2*time.Second) }
		assert.Empty(t, p.prompt("Bash", run), "after the 2 minutes")
		hookNow = func() time.Time { return time.Now().Add(db.PromptPassFor - 10*time.Second) }
		assert.Equal(t, permissionAllowJSON, p.prompt("Bash", run), "within them")
	})
	t.Run("taken back", func(t *testing.T) {
		p := newPromptChain(t)
		run := p.yes("Bash", bashInput(command))
		require.Empty(t, p.hook("Bash", run), "it raised no prompt")
		_, err := p.d.Exec(`DELETE FROM watchman_arming`)
		require.NoError(t, err)
		assert.Empty(t, p.prompt("Bash", run), "the prompt is the owner's own again")
		var status string
		require.NoError(t, p.d.QueryRow(`SELECT status FROM permission_requests ORDER BY id DESC LIMIT 1`).Scan(&status))
		assert.NotEqual(t, db.PermissionAllowed, status)
	})
	t.Run("Watchman's own pass", func(t *testing.T) {
		p := newPromptChain(t)
		raw, err := json.Marshal(bashInput(command))
		require.NoError(t, err)
		storeGuardPass(t, p.id, guardKey("Bash", p.work, raw), db.GuardByWatchman, time.Now().Add(time.Minute))
		_, err = p.d.Exec(`UPDATE watchman_items SET pass_used_at = ?`, time.Now().UTC().Format(time.RFC3339))
		require.NoError(t, err)
		assert.Empty(t, p.prompt("Bash", bashInput(command)))
	})
	t.Run("a push that went out", func(t *testing.T) {
		p := newPromptChain(t)
		p.commit("one")
		p.allow("push", "origin", "HEAD:main")
		p.git("push", "origin", "HEAD:main")
		assert.Empty(t, p.prompt("Bash", bashInput("git push origin HEAD:main")))
	})
	t.Run("two prompts at once", func(t *testing.T) {
		p := newPromptChain(t)
		run := p.yes("Bash", bashInput(command))
		require.Empty(t, p.hook("Bash", run))
		raw, err := json.Marshal(run)
		require.NoError(t, err)
		var wg sync.WaitGroup
		taken := make([]bool, 4)
		errs := make([]error, len(taken))
		for i := range taken {
			wg.Add(1)
			go func() {
				defer wg.Done()
				taken[i], errs[i] = p.d.AnswerPromptByOwnersPass(db.PermissionRequest{TerminalSessionID: p.id, WorkbenchID: 1, ToolName: "Bash", Summary: command},
					[]string{guardKey("Bash", p.work, raw)}, time.Now())
			}()
		}
		wg.Wait()
		require.NoError(t, errors.Join(errs...))
		won := 0
		for _, ok := range taken {
			if ok {
				won++
			}
		}
		assert.Equal(t, 1, won)
	})
}

// TestWATCHMAN01_WatchmansYesAnswersItsPrompt pins WATCHMAN-01: a call Watchman
// allowed is not judged a second time by the agent's own prompt, once, right
// after the guard let it run and only while the call is still his to judge.
func TestWATCHMAN01_WatchmansYesAnswersItsPrompt(t *testing.T) {
	const command = "for f in a b; do echo release $f; done"
	allowed := func(t *testing.T) *promptChain {
		t.Helper()
		p := newPromptChain(t)
		require.Contains(t, p.hook("Bash", bashInput(command)), "Watchman is checking this call")
		answerGuardCheck(t, p.lastItem().ID, true, "", time.Now())
		assert.Empty(t, p.prompt("Bash", bashInput(command)), "the guard has not let it run yet")
		require.Empty(t, p.hook("Bash", bashInput(command)))
		return p
	}
	t.Run("once", func(t *testing.T) {
		p := allowed(t)
		assert.Empty(t, p.prompt("Bash", bashInput("for f in a c; do echo release $f; done")), "another command")
		assert.Equal(t, permissionAllowJSON, p.prompt("Bash", bashInput(command)))
		var status, by string
		var items int
		require.NoError(t, p.d.QueryRow(`SELECT status, decided_by, (SELECT COUNT(*) FROM watchman_items w WHERE w.kind = 'permission' AND w.ref_id = r.id)
			FROM permission_requests r ORDER BY id DESC LIMIT 1`).Scan(&status, &by, &items))
		assert.Equal(t, []string{db.PermissionAllowed, "watchman"}, []string{status, by})
		assert.Zero(t, items, "nothing to decide a second time")
		assert.Empty(t, p.prompt("Bash", bashInput(command)), "a second prompt")
	})
	t.Run("the owner's by now", func(t *testing.T) {
		p := allowed(t)
		_, _, err := p.d.AddWatchmanExtraLimit("tool", "Bash", "cli")
		require.NoError(t, err)
		assert.Empty(t, p.prompt("Bash", bashInput(command)))
	})
	t.Run("the owner's limits are not read", func(t *testing.T) {
		p := allowed(t)
		_, err := p.d.Exec(`ALTER TABLE watchman_extra_limits RENAME TO gone`)
		require.NoError(t, err)
		p.warn = "Watchman's yes does not answer this prompt"
		assert.Empty(t, p.prompt("Bash", bashInput(command)))
	})
	t.Run("taken back", func(t *testing.T) {
		p := allowed(t)
		_, err := p.d.Exec(`DELETE FROM watchman_arming`)
		require.NoError(t, err)
		assert.Empty(t, p.prompt("Bash", bashInput(command)))
	})
	t.Run("time", func(t *testing.T) {
		p := allowed(t)
		was := hookNow
		t.Cleanup(func() { hookNow = was })
		hookNow = func() time.Time { return time.Now().Add(db.PromptPassFor + 2*time.Second) }
		assert.Empty(t, p.prompt("Bash", bashInput(command)))
	})
}
