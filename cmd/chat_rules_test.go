package cmd

import (
	"bytes"
	"encoding/json"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func chatRulesCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	reset := func() {
		chatRulesListFlagJSON = false
		rootCmd.SetArgs(nil)
	}
	t.Cleanup(reset)
	var out, errOut bytes.Buffer
	rootCmd.SetOut(&out)
	rootCmd.SetErr(&errOut)
	rootCmd.SetArgs(append([]string{"chat-rules"}, args...))
	err := rootCmd.Execute()
	reset()
	return out.String(), err
}

func TestChatRulesCLI_ListRemoveJSON(t *testing.T) {
	database := writeActionsConfig(t)
	out, err := chatRulesCLI(t, "list", "--json")
	require.NoError(t, err, out)
	assert.JSONEq(t, `{"ok":true,"rules":[]}`, out, "an empty list is [], never null")

	// The CLI's writers are the owner's presses; seed as they would.
	require.NoError(t, database.AddChatToolRule("Bash", "git log"))
	require.NoError(t, database.AddChatToolRule("WebFetch", "example.com"))

	out, err = chatRulesCLI(t, "list", "--json")
	require.NoError(t, err, out)
	assert.Equal(t, []string{"ok", "rules"}, jsonKeys(t, out))
	var raw struct {
		Rules []map[string]json.RawMessage `json:"rules"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &raw))
	require.Len(t, raw.Rules, 2)
	assert.Equal(t, []string{"created_at", "id", "pattern", "tool"}, mapKeys(raw.Rules[0]))
	assert.JSONEq(t, `"Bash"`, string(raw.Rules[0]["tool"]))
	assert.JSONEq(t, `"git log"`, string(raw.Rules[0]["pattern"]))
	var id int64
	require.NoError(t, json.Unmarshal(raw.Rules[0]["id"], &id))

	out, err = chatRulesCLI(t, "list")
	require.NoError(t, err)
	assert.Contains(t, out, "git log")
	assert.Contains(t, out, "example.com")

	out, err = chatRulesCLI(t, "remove", strconv.FormatInt(id, 10))
	require.NoError(t, err, out)
	assert.Contains(t, out, "removed")
	rules, err := database.ListChatToolRules()
	require.NoError(t, err)
	require.Len(t, rules, 1)
	assert.Equal(t, "example.com", rules[0].Pattern)

	// Removed twice (two Settings windows): not an error.
	out, err = chatRulesCLI(t, "remove", strconv.FormatInt(id, 10))
	require.NoError(t, err, out)
	assert.Contains(t, out, "already gone")

	for _, bad := range []string{"0", "-1", "x"} {
		_, err := chatRulesCLI(t, "remove", bad)
		assert.Error(t, err, bad)
	}
	// No add verb: only an owner press on a card writes a rule.
	_, _ = chatRulesCLI(t, "add", "Bash", "curl")
	group, _, err := rootCmd.Find([]string{"chat-rules"})
	require.NoError(t, err)
	for _, sub := range group.Commands() {
		assert.Contains(t, []string{"list", "remove"}, sub.Name())
	}
	rules, err = database.ListChatToolRules()
	require.NoError(t, err)
	assert.Len(t, rules, 1)
}
