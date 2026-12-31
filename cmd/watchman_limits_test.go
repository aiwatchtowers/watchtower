package cmd

import (
	"bytes"
	"encoding/json"
	"log"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/watchman"
)

func resetWatchmanLimitsFlags() {
	watchmanLimitsListFlagJSON = false
	watchmanLimitsAddFlagKind, watchmanLimitsAddFlagPat = "", ""
	watchmanLimitsRemoveFlagID = 0
}

func limitsCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	t.Cleanup(resetWatchmanLimitsFlags)
	out, err := runWatchman(t, append([]string{"limits"}, args...)...)
	resetWatchmanLimitsFlags()
	return out, err
}

func ownerLimits(t *testing.T) []db.WatchmanExtraLimit {
	t.Helper()
	var path string
	d := openAgentsTestMain(t, &path)
	rows, err := d.WatchmanExtraLimits()
	require.NoError(t, err)
	return rows
}

func TestWatchmanLimits_JSONKeysPinned(t *testing.T) {
	agentsFixture(t)
	_, err := limitsCLI(t, "add", "--kind", "command", "--pattern", "terraform apply")
	require.NoError(t, err)
	out, err := limitsCLI(t, "list", "--json")
	require.NoError(t, err, out)
	assert.Equal(t, []string{"builtin", "checked", "ok", "owner"}, jsonKeys(t, out))
	var raw struct {
		OK      bool                         `json:"ok"`
		Builtin []string                     `json:"builtin"`
		Checked []string                     `json:"checked"`
		Owner   []map[string]json.RawMessage `json:"owner"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &raw))
	assert.True(t, raw.OK)
	require.Len(t, raw.Builtin, len(watchman.BuiltinLimits()))
	assert.Equal(t, string(watchman.LimitSendPack), raw.Builtin[0])
	assert.Subset(t, raw.Builtin, []string{"key_files", "system_files"})
	assert.Equal(t, []string{"unreadable", "outside_folder"}, raw.Checked)
	require.Len(t, raw.Owner, 1)
	assert.Equal(t, []string{"id", "kind", "pattern"}, mapKeys(raw.Owner[0]))
	assert.JSONEq(t, `"terraform apply"`, string(raw.Owner[0]["pattern"]))
}

func TestWatchmanLimits_AddListRemove(t *testing.T) {
	agentsFixture(t)
	_, err := limitsCLI(t, "add", "--kind", "tool", "--pattern", "create_jira_issue")
	require.NoError(t, err)
	_, err = limitsCLI(t, "add", "--kind", "tool", "--pattern", "create_jira_issue") // the same again: one row
	require.NoError(t, err)
	rows := ownerLimits(t)
	require.Len(t, rows, 1)
	out, err := limitsCLI(t, "list")
	require.NoError(t, err)
	assert.Contains(t, out, "create_jira_issue")
	assert.Contains(t, out, "main_ref")
	assert.Contains(t, out, "Checked by Watchman: unreadable, outside_folder\n")
	for _, bad := range [][]string{
		{"add", "--kind", "url", "--pattern", "x"},
		{"add", "--kind", "command", "--pattern", "  "},
		{"add", "--kind", "command", "--pattern", `echo "open`},
		{"add", "--kind", "tool", "--pattern", "two words"},
	} {
		_, err := limitsCLI(t, bad...)
		require.Error(t, err, bad)
	}
	_, err = limitsCLI(t, "remove", "--id", strconv.FormatInt(rows[0].ID, 10))
	require.NoError(t, err)
	assert.Empty(t, ownerLimits(t))
}

func TestWatchmanLimits_RemoveUnknownIDFails(t *testing.T) {
	agentsFixture(t)
	_, err := limitsCLI(t, "remove", "--id", "999")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "999")
	_, err = limitsCLI(t, "remove") // a built-in has no id
	require.Error(t, err)
}

func TestWatchmanLimits_RefusedUnderAgent(t *testing.T) {
	agentsFixture(t)
	var path string
	d := openAgentsTestMain(t, &path)
	id, _, err := d.AddWatchmanExtraLimit("command", "terraform apply", "cli")
	require.NoError(t, err)
	for _, marker := range agentEnvMarkers {
		t.Run(marker, func(t *testing.T) {
			t.Setenv(marker, "1")
			for _, args := range [][]string{
				{"add", "--kind", "command", "--pattern", "make deploy"},
				{"remove", "--id", strconv.FormatInt(id, 10)},
			} {
				_, err := limitsCLI(t, args...)
				require.ErrorContains(t, err, marker, args)
			}
		})
	}
	t.Setenv(agentEnvMarkers[0], "1")
	rows := ownerLimits(t)
	require.Len(t, rows, 1)
	assert.Equal(t, "terraform apply", rows[0].Pattern)
	// list only reads: it stays open under an agent.
	out, err := limitsCLI(t, "list", "--json")
	require.NoError(t, err, out)
}

// A bad pattern is refused before the database is opened (and migrated).
func TestWatchmanLimits_BadPatternOpensNoDatabase(t *testing.T) {
	agentsFixture(t)
	require.NoError(t, os.WriteFile(flagConfig, []byte("active_workspace: untouched\n"), 0o600))
	cfg, err := workspaceConfigFromFlags()
	require.NoError(t, err)
	_, err = limitsCLI(t, "add", "--kind", "tool", "--pattern", "two words")
	require.Error(t, err)
	assert.NoFileExists(t, cfg.DBPath())
}

// A sidecar that cannot be rewritten is one warning on stderr: the change
// stands and the verb succeeds.
func TestWatchmanLimits_SidecarFailureIsAWarning(t *testing.T) {
	agentsFixture(t)
	require.NoError(t, os.MkdirAll(testSidecarPath(t)+".lock", 0o755)) // a folder: the lock cannot be taken
	var logged bytes.Buffer                                            // log's stderr, which cobra's does not see
	prev := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(prev) })
	warned := func() {
		t.Helper()
		stderr, ok := rootCmd.ErrOrStderr().(*bytes.Buffer) // runWatchman's
		require.True(t, ok)
		assert.Equal(t, 1, strings.Count(stderr.String(), "warning: the arm sidecar was not rewritten"), stderr.String())
		assert.Contains(t, stderr.String(), testSidecarPath(t)+".lock", "the owner sees which file")
		assert.Empty(t, logged.String(), "shown once")
	}
	out, err := limitsCLI(t, "add", "--kind", "command", "--pattern", "terraform apply")
	require.NoError(t, err)
	rows := ownerLimits(t)
	require.Len(t, rows, 1)
	id := strconv.FormatInt(rows[0].ID, 10)
	assert.Equal(t, "Limit "+id+": Watchman leaves command \"terraform apply\" to you.\n", out)
	warned()
	out, err = limitsCLI(t, "remove", "--id", id)
	require.NoError(t, err)
	assert.Equal(t, "Limit "+id+" removed.\n", out)
	warned()
	assert.Empty(t, ownerLimits(t))
}
