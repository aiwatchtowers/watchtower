package cmd

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/policy/policytest"
)

func runPolicyShow(t *testing.T, args ...string) string {
	t.Helper()
	var out bytes.Buffer
	rootCmd.SetOut(&out)
	rootCmd.SetErr(&bytes.Buffer{})
	rootCmd.SetArgs(append([]string{"policy", "show"}, args...))
	err := rootCmd.Execute()
	rootCmd.SetArgs(nil)
	policyShowFlagJSON = false
	require.NoError(t, err, out.String())
	return out.String()
}

func policyShowJSON(t *testing.T) map[string]any {
	t.Helper()
	out := strings.TrimSpace(runPolicyShow(t, "--json"))
	lines := strings.Split(out, "\n")
	var m map[string]any
	require.NoError(t, json.Unmarshal([]byte(lines[len(lines)-1]), &m), out)
	return m
}

func TestPolicyShow_JSONKeys(t *testing.T) {
	policytest.Set(t, map[string]any{"MobileSync": "off", "RetentionDays": int64(30)})
	m := policyShowJSON(t)
	wantKeys(t, m, "managed", "domain", "keys", "reserved_not_enforced", "errors")
	keys, ok := m["keys"].(map[string]any)
	require.True(t, ok)
	wantKeys(t, keys, "AllowedSources", "MobileSync", "AllowedQuickConnections", "AllowAutomationShell",
		"AllowedAIProviders", "AllowClaudeAITools", "PurgeRevokedData", "PurgeGraceHours", "AllowBackgroundAI", "SlackApps",
		"CompanyBundle", "AllowAtlassianAPIToken", "AllowOwnGoogleProject", "AllowAssistantConnectors", "AllowCloudWhenLocalUnavailable")
	assert.Equal(t, true, m["managed"])
	assert.Equal(t, "com.watchtower.desktop", m["domain"])
	assert.Equal(t, "off", keys["MobileSync"])
	assert.Equal(t, []any{"RetentionDays"}, m["reserved_not_enforced"])
}

func TestPolicyShow_NoProfile(t *testing.T) {
	policytest.Set(t, nil)
	m := policyShowJSON(t)
	assert.Equal(t, false, m["managed"])
	assert.Equal(t, []any{}, m["errors"])
	assert.Equal(t, []any{}, m["reserved_not_enforced"])
	keys, ok := m["keys"].(map[string]any)
	require.True(t, ok)
	for k, v := range keys {
		assert.Nil(t, v, k)
	}
}

func TestPolicyShow_Plain(t *testing.T) {
	policytest.Set(t, map[string]any{
		"MobileSync":           "off",
		"AllowedSources":       []any{},
		"AllowedAIProviders":   []any{"claude", "ollama"},
		"AllowAutomationShell": 1,
		"RetentionDays":        int64(30),
		"SlackApps":            []any{map[string]any{"team_id": "T01ABC", "client_id": "1.2"}},
	})
	out := runPolicyShow(t)
	assert.Contains(t, out, "Managed by your organization: yes (domain com.watchtower.desktop)\n")
	assert.Contains(t, out, "MobileSync: off\n")
	assert.Contains(t, out, "AllowedSources: none\n")
	assert.Contains(t, out, "AllowedAIProviders: claude, ollama\n")
	assert.Contains(t, out, "AllowAutomationShell: not allowed\n")
	assert.Contains(t, out, "AllowClaudeAITools: not set\n")
	assert.Contains(t, out, "SlackApps: T01ABC (1.2)\n")
	assert.Contains(t, out, "Not enforced in this version: RetentionDays\n")
	assert.Contains(t, out, "Profile problems: AllowAutomationShell (wrong_type)\n")
}

func TestPolicyShow_PlainNoProfile(t *testing.T) {
	policytest.Set(t, nil)
	out := runPolicyShow(t)
	assert.Contains(t, out, "Managed by your organization: no (domain com.watchtower.desktop)\n")
	assert.Contains(t, out, "PurgeRevokedData: not set\n")
	assert.Contains(t, out, "PurgeGraceHours: not set\n")
	assert.Contains(t, out, "AllowBackgroundAI: not set\n")
	assert.Contains(t, out, "AllowCloudWhenLocalUnavailable: not set\n")
	assert.Contains(t, out, "SlackApps: not set\n")
	assert.NotContains(t, out, "Not enforced")
	assert.NotContains(t, out, "Profile problems")
}

func TestPolicyShow_PlainBackgroundAI(t *testing.T) {
	policytest.Set(t, map[string]any{"AllowBackgroundAI": false})
	assert.Contains(t, runPolicyShow(t), "AllowBackgroundAI: not allowed\n")
	policytest.Set(t, map[string]any{"AllowBackgroundAI": true})
	assert.Contains(t, runPolicyShow(t), "AllowBackgroundAI: allowed\n")
}

func TestPolicyShow_PlainPurgeGraceHours(t *testing.T) {
	policytest.Set(t, map[string]any{"PurgeGraceHours": int64(0)})
	assert.Contains(t, runPolicyShow(t), "PurgeGraceHours: none (after a later sync)\n")
	policytest.Set(t, map[string]any{"PurgeGraceHours": int64(24)})
	assert.Contains(t, runPolicyShow(t), "PurgeGraceHours: 24 hours\n")
	policytest.Set(t, map[string]any{"PurgeGraceHours": int64(1000)})
	out := runPolicyShow(t)
	assert.Contains(t, out, "PurgeGraceHours: 72 hours (profile value ignored)\n")
	assert.Contains(t, out, "Profile problems: PurgeGraceHours (unknown_value)\n")
	policytest.Set(t, map[string]any{"PurgeGraceHours": "24"})
	assert.Contains(t, runPolicyShow(t), "PurgeGraceHours: 72 hours (profile value ignored)\n")
}

// TestPolicyJSONConnectorKeys: the forced claude.ai-tools switch is in the
// JSON under both keys, same value; unset is null under both (P3 shim).
func TestPolicyJSONConnectorKeys(t *testing.T) {
	for _, forced := range []any{false, true, nil} {
		profile := map[string]any{}
		if forced != nil {
			profile["AllowClaudeAITools"] = forced
		}
		policytest.Set(t, profile)
		keys, ok := policyShowJSON(t)["keys"].(map[string]any)
		require.True(t, ok)
		require.Contains(t, keys, "AllowAssistantConnectors")
		assert.Equal(t, forced, keys["AllowClaudeAITools"])
		assert.Equal(t, keys["AllowClaudeAITools"], keys["AllowAssistantConnectors"])
	}
}
