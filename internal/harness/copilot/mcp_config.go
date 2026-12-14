package copilot

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"watchtower/internal/terminal"
)

// mcpPrefix and mcpSuffix frame a session's MCP file name,
// copilot-mcp-<session>.json, in the runtime folder: the file the launch
// passes with --additional-mcp-config @<path>.
const (
	mcpPrefix = "copilot-mcp-"
	mcpSuffix = ".json"
)

// mcpConfigPath is session's MCP file in runtimeDir.
func mcpConfigPath(runtimeDir, sessionID string) string {
	return filepath.Join(runtimeDir, mcpPrefix+sessionID+mcpSuffix)
}

// writeMCPConfig writes session's MCP file (temp + rename: a launch never
// reads a part) and returns its path. The session id must be a session
// UUID, so the name never leaves runtimeDir.
func writeMCPConfig(runtimeDir, sessionID string, cfg []byte) (string, error) {
	if !terminal.IsSessionID(sessionID) {
		return "", fmt.Errorf("copilot: MCP file for session %q: not a session id", sessionID)
	}
	path := mcpConfigPath(runtimeDir, sessionID)
	if err := writeAtomic(path, cfg); err != nil {
		return "", err
	}
	return path, nil
}

// CleanupFiles removes the MCP file of every session in runtimeDir whose id
// is not in liveIDs (a row deleted while the app was closed) and returns the
// removed paths. Only copilot-mcp-<uuid>.json names are touched; a folder
// that cannot be read removes nothing.
func (Module) CleanupFiles(runtimeDir string, liveIDs map[string]bool) []string {
	entries, err := os.ReadDir(runtimeDir)
	if err != nil {
		return nil
	}
	var removed []string
	for _, e := range entries {
		name := e.Name()
		id, ok := strings.CutPrefix(name, mcpPrefix)
		if !ok || e.IsDir() {
			continue
		}
		id, ok = strings.CutSuffix(id, mcpSuffix)
		if !ok || !terminal.IsSessionID(id) || liveIDs[id] {
			continue
		}
		path := filepath.Join(runtimeDir, name)
		if removeFile(path) == nil {
			removed = append(removed, path)
		}
	}
	return removed
}
