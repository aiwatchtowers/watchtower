package cmd

import (
	"encoding/json"
	"os"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func runClaim(t *testing.T, args ...string) (string, error) {
	t.Helper()
	out, _, err := runWorkbench(t, append([]string{"claim"}, args...)...)
	resetSetFlags(workbenchClaimCmd.Commands()...)
	claimFlagWorkbench, claimFlagKey, claimFlagNote, claimFlagJSON = 0, "", "", false
	return out, err
}

func TestClaimCLI_TakeReleaseList(t *testing.T) {
	database := writeActionsConfig(t)
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	s1, s2 := insertCodexSession(t, database, wb), insertCodexSession(t, database, wb)
	wbArg := strconv.FormatInt(wb, 10)

	t.Setenv(terminalSessionEnv, strconv.FormatInt(s1, 10))
	out, err := runClaim(t, "take", "--workbench", wbArg, "--key", " Migration:00232", "--note", "tables", "--json")
	require.NoError(t, err)
	var res claimResult
	require.NoError(t, json.Unmarshal([]byte(out), &res))
	assert.Equal(t, claimResult{Key: "migration:00232", State: "held"}, res)

	t.Setenv(terminalSessionEnv, strconv.FormatInt(s2, 10))
	out, err = runClaim(t, "take", "--workbench", wbArg, "--key", "migration:00232", "--json")
	require.Error(t, err)
	var refusal sessionStartRefusal
	require.NoError(t, json.Unmarshal([]byte(out), &refusal))
	assert.Equal(t, "held_by", refusal.ErrorCode)
	assert.Contains(t, refusal.Error, "#"+strconv.FormatInt(s1, 10))
	assert.Contains(t, refusal.Error, "— tables")

	_, err = runClaim(t, "release", "--workbench", wbArg, "--key", "migration:00232")
	require.Error(t, err, "not the holder's")
	assert.Contains(t, err.Error(), "not_yours")

	out, err = runClaim(t, "list", "--workbench", wbArg, "--json")
	require.NoError(t, err)
	var rows []claimRow
	require.NoError(t, json.Unmarshal([]byte(out), &rows))
	require.Len(t, rows, 1)
	assert.Equal(t, s1, rows[0].SessionID)
	assert.Equal(t, "tables", rows[0].Note)

	t.Setenv(terminalSessionEnv, strconv.FormatInt(s1, 10))
	_, err = runClaim(t, "release", "--workbench", wbArg, "--key", "migration:00232")
	require.NoError(t, err)
	out, err = runClaim(t, "list", "--workbench", wbArg, "--json")
	require.NoError(t, err)
	assert.JSONEq(t, "[]", out)

	t.Setenv(terminalSessionEnv, "")
	_, err = runClaim(t, "take", "--workbench", wbArg, "--key", "k")
	require.Error(t, err, "no terminal session")
	t.Setenv(terminalSessionEnv, strconv.FormatInt(s1, 10))
	_, err = runClaim(t, "take", "--workbench", strconv.FormatInt(wb+99, 10), "--key", "k")
	require.Error(t, err, "a session of another workbench")
}

func TestClaimCLI_ListIsScopedToTheCallersWorkbench(t *testing.T) {
	database := writeActionsConfig(t)
	wbA, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	wbB, err := database.CreateWorkbench("beta", t.TempDir())
	require.NoError(t, err)
	a, b := insertCodexSession(t, database, wbA), insertCodexSession(t, database, wbB)
	t.Setenv(terminalSessionEnv, strconv.FormatInt(b, 10))
	_, err = runClaim(t, "take", "--workbench", strconv.FormatInt(wbB, 10), "--key", "secret", "--note", "private")
	require.NoError(t, err)

	t.Setenv(terminalSessionEnv, strconv.FormatInt(a, 10))
	out, err := runClaim(t, "list", "--workbench", strconv.FormatInt(wbB, 10), "--json")
	require.Error(t, err)
	assert.NotContains(t, out, "secret")
	assert.Contains(t, err.Error(), "only its own workbench's claims")
	_, err = runClaim(t, "list", "--workbench", strconv.FormatInt(wbA, 10), "--json")
	require.NoError(t, err)

	// The owner, with no session, lists any workbench.
	require.NoError(t, os.Unsetenv(terminalSessionEnv))
	out, err = runClaim(t, "list", "--workbench", strconv.FormatInt(wbB, 10), "--json")
	require.NoError(t, err)
	assert.Contains(t, out, "secret")
}

func TestClaimCLI_HumanOutputIsPlainText(t *testing.T) {
	assert.Equal(t, "a[31mbc", plainText("a\x1b[31m\u202eb\x9b\x00c"), "ESC, bidi, C1 and NUL go; the rest stays")
	assert.Equal(t, "ok", plainText("o\xffk"))
}
