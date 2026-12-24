package copilot

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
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
// is not in live's answer (a row deleted by the app, or while it was closed;
// an id a row no longer holds) and returns the removed paths. Only
// copilot-mcp-<uuid>.json names are touched; a missing folder has none. The
// folder is listed before live is read: a launch commits its row, then
// writes its file, so a file seen here has its row in live's answer.
func (Module) CleanupFiles(runtimeDir string, live func() (map[string]bool, error)) ([]string, error) {
	entries, err := os.ReadDir(runtimeDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("copilot: reading the session files: %w", err)
	}
	ids := map[string]string{} // file name -> session id
	for _, e := range entries {
		id, ok := strings.CutPrefix(e.Name(), mcpPrefix)
		if !ok || e.IsDir() {
			continue
		}
		if id, ok = strings.CutSuffix(id, mcpSuffix); ok && terminal.IsSessionID(id) {
			ids[e.Name()] = id
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	liveIDs, err := live()
	if err != nil {
		return nil, fmt.Errorf("copilot: session files kept, the live sessions were not read: %w", err)
	}
	var removed []string
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(ids)) {
		if liveIDs[ids[name]] {
			continue
		}
		path := filepath.Join(runtimeDir, name)
		if err := removeFile(path); err != nil {
			errs = append(errs, err)
			continue
		}
		removed = append(removed, path)
	}
	return removed, errors.Join(errs...)
}
