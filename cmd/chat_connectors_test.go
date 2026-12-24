package cmd

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"

	"watchtower/internal/chat"
	"watchtower/internal/harness"
)

// runChatConnectorsRaw runs `chat connectors --json` for dbPath and returns
// what it printed and its error.
func runChatConnectorsRaw(t *testing.T, dbPath string) (string, error) {
	t.Helper()
	old := chatConnectorsFlagDBPath
	chatConnectorsFlagDBPath = dbPath
	t.Cleanup(func() { chatConnectorsFlagDBPath = old })
	var buf bytes.Buffer
	chatConnectorsCmd.SetOut(&buf)
	t.Cleanup(func() { chatConnectorsCmd.SetOut(nil) })
	err := runChatConnectors(chatConnectorsCmd, nil)
	return buf.String(), err
}

func runChatConnectorsFor(t *testing.T, dbPath string) chatConnectorsJSON {
	t.Helper()
	out, err := runChatConnectorsRaw(t, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	var got chatConnectorsJSON
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return got
}

// TestChatConnectorsJSON: the list comes from the connector file of the
// harness with assistant connectors; no file is an empty, unavailable list.
func TestChatConnectorsJSON(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "watchtower.db")
	got := runChatConnectorsFor(t, dbPath)
	if got.Agent != "claude" || got.Listed || got.Available || len(got.Servers) != 0 {
		t.Fatalf("no file: %+v", got)
	}
	ro := true
	snap := chat.ConnectorSnapshot{UpdatedAt: time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC), Available: true,
		Servers: []chat.MCPServerStatus{{Name: "claude.ai Acme Docs", Status: chat.ConnectorConnected,
			Source: "claudeai", ConfigType: "claudeai-proxy", Tools: []chat.MCPToolInfo{{Name: "search", ReadOnly: &ro}}}}}
	if err := chat.WriteConnectorsFile(connectorsFilePath(dbPath), snap); err != nil {
		t.Fatal(err)
	}
	got = runChatConnectorsFor(t, dbPath)
	if !got.Listed || !got.Available || len(got.Servers) != 1 || got.Servers[0].Name != "Acme Docs" ||
		got.Servers[0].Status != chat.ConnectorConnected || len(got.Servers[0].Tools) != 1 ||
		got.Servers[0].Tools[0].ReadOnly == nil || !*got.Servers[0].Tools[0].ReadOnly {
		t.Fatalf("with file: %+v", got)
	}
}

// TestChatConnectorsJSONRefusesABrokenFile: a connector file that exists is
// "listed" only when it decodes with its required fields; one without
// updated_at or available, or one that is not JSON, is an error (non-zero
// exit), never an empty unlisted list (review-rules missing vs undecodable).
// So is one without what the writer always emits: the servers list, and
// each server's name, status and tools list, each tool's name.
func TestChatConnectorsJSONRefusesABrokenFile(t *testing.T) {
	for name, body := range map[string]string{
		"empty object":      `{}`,
		"no updated_at":     `{"available": true, "servers": []}`,
		"no available":      `{"updated_at": "2026-12-01T09:30:00Z", "servers": []}`,
		"zero updated_at":   `{"updated_at": "0001-01-01T00:00:00Z", "available": false}`,
		"not JSON":          `not json`,
		"updated_at number": `{"updated_at": 5, "available": true}`,
		"no servers":        `{"updated_at": "2026-12-01T09:30:00Z", "available": true}`,
		"servers null":      `{"updated_at": "2026-12-01T09:30:00Z", "available": true, "servers": null}`,
		"server without name": `{"updated_at": "2026-12-01T09:30:00Z", "available": true,
			"servers": [{"status": "connected", "tools": []}]}`,
		"server with empty name": `{"updated_at": "2026-12-01T09:30:00Z", "available": true,
			"servers": [{"name": "", "status": "connected", "tools": []}]}`,
		"server without status": `{"updated_at": "2026-12-01T09:30:00Z", "available": true,
			"servers": [{"name": "Acme", "tools": []}]}`,
		"server without tools": `{"updated_at": "2026-12-01T09:30:00Z", "available": true,
			"servers": [{"name": "Acme", "status": "connected"}]}`,
		"tool without name": `{"updated_at": "2026-12-01T09:30:00Z", "available": true,
			"servers": [{"name": "Acme", "status": "connected", "tools": [{"read_only": true}]}]}`,
		"tool with empty name": `{"updated_at": "2026-12-01T09:30:00Z", "available": true,
			"servers": [{"name": "Acme", "status": "connected", "tools": [{"name": ""}]}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "watchtower.db")
			require.NoError(t, os.WriteFile(connectorsFilePath(dbPath), []byte(body), 0o600))
			out, err := runChatConnectorsRaw(t, dbPath)
			require.Error(t, err)
			require.Contains(t, err.Error(), chat.ConnectorsFileName)
			require.Empty(t, out, "no document on a broken file")
		})
	}
}

// TestChatConnectorsJSONGolden: the Go connector-file fixture as `chat
// connectors --json` prints it — the document the Desktop's
// AssistantConnectorsListTests decode (cmd/testdata/chat_connectors.golden.json,
// rewritten with -update).
func TestChatConnectorsJSONGolden(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "watchtower.db")
	fixture, err := os.ReadFile(filepath.Join("..", "internal", "chat", "testdata", "claude_ai_connectors.json"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(connectorsFilePath(dbPath), fixture, 0o600))
	old := chatConnectorsFlagDBPath
	chatConnectorsFlagDBPath = dbPath
	t.Cleanup(func() { chatConnectorsFlagDBPath = old })
	var buf bytes.Buffer
	chatConnectorsCmd.SetOut(&buf)
	t.Cleanup(func() { chatConnectorsCmd.SetOut(nil) })
	require.NoError(t, runChatConnectors(chatConnectorsCmd, nil))
	golden := filepath.Join("testdata", "chat_connectors.golden.json")
	if *updateSessionReportGolden {
		require.NoError(t, os.WriteFile(golden, buf.Bytes(), 0o644))
	}
	want, err := os.ReadFile(golden)
	require.NoError(t, err)
	require.Equal(t, string(want), buf.String(), "run go test ./cmd -run TestChatConnectorsJSONGolden -update")
}

// TestChatConnectors_SkipsRootSchemaFormatPreRun: a read the Desktop makes
// on launch never upgrades: with a stale schema_format, `chat connectors`
// through rootCmd leaves the config file and goose_db_version as they were.
func TestChatConnectors_SkipsRootSchemaFormatPreRun(t *testing.T) {
	cfg := setupCompactTestEnv(t)
	configBytes, err := os.ReadFile(flagConfig)
	require.NoError(t, err)
	configBytes = append(configBytes, []byte("db:\n  schema_format: 1\n")...)
	require.NoError(t, os.WriteFile(flagConfig, configBytes, 0o600))
	gooseBefore := compactTableRows(t, cfg.DBPath(), "goose_db_version")

	stdout, _, err := runRootCmd(t, []*cobra.Command{chatConnectorsCmd, chatCmd}, "chat", "connectors", "--json")
	require.NoError(t, err, stdout)

	after, err := os.ReadFile(flagConfig)
	require.NoError(t, err)
	require.Equal(t, string(configBytes), string(after), "chat connectors rewrote the config")
	require.Equal(t, gooseBefore, compactTableRows(t, cfg.DBPath(), "goose_db_version"))
}

// TestConnectorsCopyConfigKeysAreKnown ties every harness's assistant
// connectors copy to `config set`: the Desktop writes
// `<config_key>.connectors` and `<config_key>.disabled_connectors` through
// it, so both must be known keys that it types (a bool, a name list).
func TestConnectorsCopyConfigKeysAreKnown(t *testing.T) {
	found := 0
	for _, h := range harness.All() {
		p, ok := harness.As[harness.Presenter](h)
		if !ok || p.Presentation().Connectors == nil {
			continue
		}
		found++
		key := p.Presentation().Connectors.ConfigKey
		require.True(t, knownConfigKeys[key+".connectors"], "%s: %s.connectors is not a known config key", h.ID(), key)
		require.True(t, knownConfigKeys[key+".disabled_connectors"],
			"%s: %s.disabled_connectors is not a known config key", h.ID(), key)
		_, err := claudeAIConfigValue(key+".connectors", "maybe", "maybe")
		require.Error(t, err, "%s: %s.connectors is not typed as a bool", h.ID(), key)
		names, err := claudeAIConfigValue(key+".disabled_connectors", "A,B", "A,B")
		require.NoError(t, err)
		require.Equal(t, []string{"A", "B"}, names, "%s: %s.disabled_connectors is not typed as a list", h.ID(), key)
	}
	require.Positive(t, found, "no harness has an assistant connectors copy")
}
