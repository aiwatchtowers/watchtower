package cmd

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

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
	if got.Agent != "claude" || got.Available || len(got.Servers) != 0 {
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
	if !got.Available || len(got.Servers) != 1 || got.Servers[0].Name != "Acme Docs" ||
		got.Servers[0].Status != chat.ConnectorConnected || len(got.Servers[0].Tools) != 1 ||
		got.Servers[0].Tools[0].ReadOnly == nil || !*got.Servers[0].Tools[0].ReadOnly {
		t.Fatalf("with file: %+v", got)
	}
}
