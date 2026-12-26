package cmd

import (
	"encoding/json"
	"os"
	"strconv"
	"strings"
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

func TestClaimCLI_HumanOutputEscapesInsteadOfDeleting(t *testing.T) {
	assert.Equal(t, `a\u001b[31m\u202eb\u009b\u0000c`, plainText("a\x1b[31m\u202eb\u009b\x00c"))
	assert.Equal(t, `o\xffk`, plainText("o\xffk"))
	assert.Equal(t, `a\u200db`, plainText(`a\u200db`), "a literal backslash prints as stored")

	database := writeActionsConfig(t)
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	s := insertCodexSession(t, database, wb)
	t.Setenv(terminalSessionEnv, strconv.FormatInt(s, 10))
	wbArg := strconv.FormatInt(wb, 10)
	for _, k := range []string{"ab", "a\u200db"} {
		_, err := runClaim(t, "take", "--workbench", wbArg, "--key", k)
		require.NoError(t, err)
	}
	out, err := runClaim(t, "list", "--workbench", wbArg)
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	require.Len(t, lines, 2)
	assert.NotEqual(t, lines[0], lines[1], "keys that differ by a zero-width joiner print differently")
	assert.Contains(t, out, `a\u200db`, "the escape is visible")
}

func TestClaimCLI_InvalidUTF8KeyIsRefusedOnTakeAndRelease(t *testing.T) {
	database := writeActionsConfig(t)
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	s := insertCodexSession(t, database, wb)
	t.Setenv(terminalSessionEnv, strconv.FormatInt(s, 10))
	wbArg := strconv.FormatInt(wb, 10)
	for _, verb := range []string{"take", "release"} {
		_, err := runClaim(t, verb, "--workbench", wbArg, "--key", "k\xff")
		require.Error(t, err, verb)
		assert.Contains(t, err.Error(), "invalid_key", verb)
	}
	var n int
	require.NoError(t, database.QueryRow(`SELECT count(*) FROM session_claims`).Scan(&n))
	assert.Zero(t, n, "nothing stored")
}

func TestClaimCLI_ListedBackslashKeyReleases(t *testing.T) {
	database := writeActionsConfig(t)
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	s := insertCodexSession(t, database, wb)
	t.Setenv(terminalSessionEnv, strconv.FormatInt(s, 10))
	wbArg := strconv.FormatInt(wb, 10)
	_, err = runClaim(t, "take", "--workbench", wbArg, "--key", `a\b`)
	require.NoError(t, err)
	out, err := runClaim(t, "list", "--workbench", wbArg)
	require.NoError(t, err)
	listed := strings.SplitN(strings.TrimSpace(out), "\t", 2)[0]
	assert.Equal(t, `a\b`, listed)
	_, err = runClaim(t, "release", "--workbench", wbArg, "--key", listed)
	require.NoError(t, err)
	var n int
	require.NoError(t, database.QueryRow(`SELECT count(*) FROM session_claims`).Scan(&n))
	assert.Zero(t, n, "the listed key released the claim")
}
