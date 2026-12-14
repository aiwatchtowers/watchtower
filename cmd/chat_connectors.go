package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/chat"
	"watchtower/internal/config"
	"watchtower/internal/harness"
)

var (
	chatConnectorsFlagJSON   bool
	chatConnectorsFlagDBPath string
)

// A read the Desktop makes: it must not inherit the root's schema upgrade
// hook (ensureSchemaFormat), like `ai models`.
var chatConnectorsCmd = &cobra.Command{
	PersistentPreRunE: func(*cobra.Command, []string) error { return nil },
	Use:               "connectors",
	Short:             "Print the account's assistant connectors (used by the desktop app)",
	Long: `Prints the connectors the main chat's harness reaches on the owner's account
(the harness whose caps carry assistant_connectors), as the chat last saw
them. Reads the connector file beside the database; opens no database and
starts no chat. No file yet, or no such harness: listed and available are
false and the list is empty. A file that is not JSON or lacks updated_at,
available, servers, a server's name, status or tools, or a tool's name is an
error (non-zero exit), never an empty list.

--json is the only output (the flag is accepted for symmetry with the other
data commands):

  {"agent": "<harness id or empty>", "listed": true, "updated_at": "...", "available": true,
   "unavailable_reason": "", "servers": [{"name", "status", "tools": [...]}]}`,
	Args: cobra.NoArgs,
	RunE: runChatConnectors,
}

func init() {
	chatCmd.AddCommand(chatConnectorsCmd)
	chatConnectorsCmd.Flags().BoolVar(&chatConnectorsFlagJSON, "json", true, "print JSON (the only format)")
	chatConnectorsCmd.Flags().StringVar(&chatConnectorsFlagDBPath, "db-path", "", "SQLite database path whose folder holds the connector file (overrides the workspace default)")
}

// chatConnectorsJSON is the sidecar's document plus the harness that owns it.
type chatConnectorsJSON struct {
	Agent string `json:"agent"`
	// Listed: the chat has written the list (false: no connector file yet).
	Listed            bool                  `json:"listed"`
	UpdatedAt         time.Time             `json:"updated_at"`
	Available         bool                  `json:"available"`
	UnavailableReason string                `json:"unavailable_reason"`
	Servers           []chatConnectorServer `json:"servers"`
}

type chatConnectorServer struct {
	Name   string              `json:"name"`
	Status string              `json:"status"`
	Tools  []chatConnectorTool `json:"tools"`
}

type chatConnectorTool struct {
	Name        string `json:"name"`
	ReadOnly    *bool  `json:"read_only,omitempty"`
	Destructive *bool  `json:"destructive,omitempty"`
}

// connectorsHarness is the first registered harness with assistant
// connectors ("" for none).
func connectorsHarness() harness.ID {
	for _, h := range harness.All() {
		if h.Caps().AssistantConnectors {
			return h.ID()
		}
	}
	return ""
}

func runChatConnectors(cmd *cobra.Command, _ []string) error {
	out := chatConnectorsJSON{Agent: string(connectorsHarness()), Servers: []chatConnectorServer{}}
	if out.Agent != "" {
		dbPath := chatConnectorsFlagDBPath
		if dbPath == "" {
			cfg, err := config.Load(flagConfig)
			if err != nil {
				return fmt.Errorf("loading config: %w", err)
			}
			if flagWorkspace != "" {
				cfg.ActiveWorkspace = flagWorkspace
			}
			dbPath = cfg.DBPath()
		}
		data, err := os.ReadFile(connectorsFilePath(dbPath))
		switch {
		case errors.Is(err, fs.ErrNotExist): // not listed yet
		case err != nil:
			return fmt.Errorf("reading %s: %w", chat.ConnectorsFileName, err)
		default:
			snap, err := decodeWrittenConnectors(data)
			if err != nil {
				return err
			}
			fillChatConnectors(&out, snap)
		}
	}
	enc := json.NewEncoder(cmd.OutOrStdout())
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}

// decodeWrittenConnectors decodes a connector file that exists. The chat
// writes updated_at (never zero), available and servers on every list, and
// each server's name, status and tools, each tool's name, so a file without
// one of them is broken, not "not listed yet": an error, as one that is not
// JSON (the Desktop keeps its last list and says so).
func decodeWrittenConnectors(data []byte) (chat.ConnectorSnapshot, error) {
	var required struct {
		UpdatedAt *time.Time `json:"updated_at"`
		Available *bool      `json:"available"`
		Servers   *[]struct {
			Name   string `json:"name"`
			Status string `json:"status"`
			Tools  *[]struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"servers"`
	}
	if err := json.Unmarshal(data, &required); err != nil {
		return chat.ConnectorSnapshot{}, fmt.Errorf("decoding %s: %w", chat.ConnectorsFileName, err)
	}
	broken := func(what string) error {
		return fmt.Errorf("decoding %s: %s", chat.ConnectorsFileName, what)
	}
	if required.UpdatedAt == nil || required.UpdatedAt.IsZero() || required.Available == nil {
		return chat.ConnectorSnapshot{}, broken("updated_at and available are required")
	}
	if required.Servers == nil {
		return chat.ConnectorSnapshot{}, broken("servers is required")
	}
	for i, srv := range *required.Servers {
		if srv.Name == "" || srv.Status == "" || srv.Tools == nil {
			return chat.ConnectorSnapshot{}, broken(fmt.Sprintf("server %d needs a name, a status and tools", i))
		}
		for j, tool := range *srv.Tools {
			if tool.Name == "" {
				return chat.ConnectorSnapshot{}, broken(fmt.Sprintf("tool %d of server %d needs a name", j, i))
			}
		}
	}
	return chat.DecodeConnectorsFile(data)
}

func fillChatConnectors(out *chatConnectorsJSON, s chat.ConnectorSnapshot) {
	out.Listed = true
	out.UpdatedAt, out.Available, out.UnavailableReason = s.UpdatedAt.UTC(), s.Available, s.UnavailableReason
	for _, srv := range s.Servers {
		row := chatConnectorServer{Name: chat.ConnectorDisplayName(srv.Name), Status: srv.Status, Tools: []chatConnectorTool{}}
		for _, t := range srv.Tools {
			row.Tools = append(row.Tools, chatConnectorTool{Name: t.Name, ReadOnly: t.ReadOnly, Destructive: t.Destructive})
		}
		out.Servers = append(out.Servers, row)
	}
}
