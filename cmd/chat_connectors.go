package cmd

import (
	"encoding/json"
	"fmt"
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
false and the list is empty.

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
		snap, err := chat.ReadConnectorsFile(connectorsFilePath(dbPath))
		if err != nil {
			return err
		}
		fillChatConnectors(&out, snap)
	}
	enc := json.NewEncoder(cmd.OutOrStdout())
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}

func fillChatConnectors(out *chatConnectorsJSON, s chat.ConnectorSnapshot) {
	// The chat stamps every list it writes: a zero time is no file.
	out.Listed = !s.UpdatedAt.IsZero()
	out.UpdatedAt, out.Available, out.UnavailableReason = s.UpdatedAt.UTC(), s.Available, s.UnavailableReason
	for _, srv := range s.Servers {
		row := chatConnectorServer{Name: chat.ConnectorDisplayName(srv.Name), Status: srv.Status, Tools: []chatConnectorTool{}}
		for _, t := range srv.Tools {
			row.Tools = append(row.Tools, chatConnectorTool{Name: t.Name, ReadOnly: t.ReadOnly, Destructive: t.Destructive})
		}
		out.Servers = append(out.Servers, row)
	}
}
