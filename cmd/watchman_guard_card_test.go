package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/tools"
	"watchtower/internal/watchmanblock"
)

// The whole way of a blocked task: the real hook stops a call, the agent says
// what it waits for through its tool, the card asks the owner about that very
// call, and his yes lets it run.
func TestGuardStop_ToTheCardAndBack(t *testing.T) {
	r := newGuardRepo(t)
	setAutoMerge(t, r.d, "off") // the owner's merges
	head := guardHead
	ghAnswers(t, &head)
	r.git("remote", "set-url", "origin", "git@github.com:acme/x.git") // leak-check:allow
	r.git("tag", "nightly")
	var workbench int64
	require.NoError(t, r.d.QueryRow(`SELECT project_id FROM terminal_sessions WHERE id = ?`, r.id).Scan(&workbench))
	root := plainTarget(t, workbench)
	reg := buildToolRegistry(&config.Config{ActiveWorkspace: "test-ws"}, r.d)
	exec := func(q string, args ...any) {
		t.Helper()
		_, err := r.d.Exec(q, args...)
		require.NoError(t, err)
	}
	// blocked is a task of the session the agent blocks with step.
	blocked := func(t *testing.T, stop func(), step string) int64 {
		t.Helper()
		task := plainTarget(t, workbench)
		exec(`UPDATE targets SET parent_id = ?, status = 'in_progress' WHERE id = ?`, root, task)
		exec(`UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, task, r.id)
		stop()
		rc, err := reg.Propose(context.Background(), "update_target",
			json.RawMessage(fmt.Sprintf(`{"target_id":%d,"status":"blocked","reason":"r","blocked":%s}`, task, step)),
			tools.Binding{Surface: tools.WorkbenchSurface, WorkbenchID: workbench, TerminalSessionID: r.id, DirectApply: true})
		require.NoError(t, err)
		require.Equal(t, "applied", rc.Status, "%+v", rc)
		return task
	}
	// card is the block of task in what the Mac reads, nil for none.
	card := func(t *testing.T, task int64) *watchmanblock.Block {
		t.Helper()
		out, err := progressCLI(t, "--workbench", strconv.FormatInt(workbench, 10), "--session", strconv.FormatInt(r.id, 10), "--target", strconv.FormatInt(root, 10), "--json")
		require.NoError(t, err, out)
		var got watchmanProgressJSON
		require.NoError(t, json.Unmarshal([]byte(out), &got))
		require.NotNil(t, got.Progress)
		for _, item := range got.Progress.Items {
			if item.TargetID == task {
				return item.Block
			}
		}
		t.Fatalf("task %d is not in the progress", task)
		return nil
	}

	bash := func(command string) string {
		return guardInput(t, "Bash", map[string]string{"command": command}, r.work)
	}
	const profile = "/etc/zshrc"
	for name, c := range map[string]struct {
		call, then string // then is what the owner's yes lets run; "" = call
		read       bool   // the pull request is read first
		want       watchmanblock.Block
	}{
		"push to main": {call: bash("git push origin HEAD:main"), want: watchmanblock.Block{
			Lines: []string{"Send this work to the main branch?"}, Command: "git push origin HEAD:main"}},
		"push of a tag only git knows": {call: bash("git push origin nightly"), want: watchmanblock.Block{
			Lines: []string{"Create the version tag nightly?"}, Command: "git push origin nightly"}},
		"merge": {call: bash("gh pr merge 48 --squash"), then: bash("gh pr merge 48 -R acme/x --squash --match-head-commit " + guardHead), read: true,
			want: watchmanblock.Block{Lines: []string{`Merge pull request #48, "Add the export"?`}, Command: "gh pr merge 48 --squash"}},
		"write to a system file": {call: guardInput(t, "Write", map[string]string{"file_path": profile, "content": "x"}, r.work), want: watchmanblock.Block{
			Lines: []string{"Change the system file " + profile + "?"}, Command: "Write\nfile_path: " + profile + "\ncontent: x"}},
	} {
		t.Run(name, func(t *testing.T) {
			task := blocked(t, func() {
				out, _ := runGuardHook(r.deps, c.call)
				require.Contains(t, guardDenial(t, out), "Parked for the owner")
			}, `{"who":"owner","step":"Allow it","why":"w"}`)
			item := strconv.FormatInt(r.lastItem().ID, 10)
			if c.read {
				_, err := guardCLI(t, "retry", item)
				require.NoError(t, err)
			}
			got := card(t, task)
			require.NotNil(t, got)
			assert.Equal(t, watchmanblock.RowStop, got.Row)
			assert.True(t, got.NeedsOwner)
			assert.Equal(t, c.want.Lines, got.Lines)
			assert.Equal(t, c.want.Command, got.Command)
			assert.Equal(t, []watchmanblock.Button{watchmanblock.ButtonAllow, watchmanblock.ButtonDeny}, got.Buttons)
			assert.Equal(t, item, strconv.FormatInt(got.ItemID, 10))

			_, err := guardCLI(t, "allow", item)
			require.NoError(t, err)
			if after := card(t, task); after != nil {
				assert.NotEqual(t, watchmanblock.RowStop, after.Row, "it is settled")
			}
			then := c.then
			if then == "" {
				then = c.call
			}
			out, _ := runGuardHook(r.deps, then)
			assert.Empty(t, guardDenial(t, out), "his yes")
		})
	}

	t.Run("no stop, a step of the owner", func(t *testing.T) {
		task := blocked(t, func() {}, `{"who":"owner","step":"Sign in to the test account","why":"The page needs a login"}`)
		got := card(t, task)
		require.NotNil(t, got)
		assert.Equal(t, watchmanblock.RowStep, got.Row)
		assert.True(t, got.NeedsOwner)
		assert.Equal(t, []string{"Sign in to the test account"}, got.Lines)
		assert.Equal(t, "The page needs a login", got.AgentWords)
		assert.Equal(t, []watchmanblock.Button{watchmanblock.ButtonDone, watchmanblock.ButtonCant}, got.Buttons)
	})
}
