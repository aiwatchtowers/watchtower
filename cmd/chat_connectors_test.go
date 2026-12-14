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
)

func runChatConnectorsFor(t *testing.T, dbPath string) chatConnectorsJSON {
	t.Helper()
	old := chatConnectorsFlagDBPath
	chatConnectorsFlagDBPath = dbPath
	t.Cleanup(func() { chatConnectorsFlagDBPath = old })
	var buf bytes.Buffer
	chatConnectorsCmd.SetOut(&buf)
	t.Cleanup(func() { chatConnectorsCmd.SetOut(nil) })
	if err := runChatConnectors(chatConnectorsCmd, nil); err != nil {
		t.Fatal(err)
	}
	var got chatConnectorsJSON
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("%v: %s", err, buf.String())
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
func TestChatConnectorsJSONRefusesABrokenFile(t *testing.T) {
	for name, body := range map[string]string{
		"empty object":      `{}`,
		"no updated_at":     `{"available": true, "servers": []}`,
		"no available":      `{"updated_at": "2026-12-01T09:30:00Z", "servers": []}`,
		"zero updated_at":   `{"updated_at": "0001-01-01T00:00:00Z", "available": false}`,
		"not JSON":          `not json`,
		"updated_at number": `{"updated_at": 5, "available": true}`,
	} {
		t.Run(name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "watchtower.db")
			require.NoError(t, os.WriteFile(connectorsFilePath(dbPath), []byte(body), 0o600))
			old := chatConnectorsFlagDBPath
			chatConnectorsFlagDBPath = dbPath
			t.Cleanup(func() { chatConnectorsFlagDBPath = old })
			var buf bytes.Buffer
			chatConnectorsCmd.SetOut(&buf)
			t.Cleanup(func() { chatConnectorsCmd.SetOut(nil) })
			err := runChatConnectors(chatConnectorsCmd, nil)
			require.Error(t, err)
			require.Contains(t, err.Error(), chat.ConnectorsFileName)
			require.Empty(t, buf.String(), "no document on a broken file")
		})
	}
}

// TestChatConnectorsJSONGolden: the Go connector-file fixture as `chat
// connectors --json` prints it — the document the Desktop's
// AssistantConnectorsListTests decode (cmd/testdata/chat_connectors.json,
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
	golden := filepath.Join("testdata", "chat_connectors.json")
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
