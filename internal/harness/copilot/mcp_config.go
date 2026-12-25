package copilot

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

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

// staleTempAge is how old a temp file must be before cleanup takes it for
// one a killed launch left: a write lasts well under a second.
const staleTempAge = time.Hour

// tempSessionFile reports a temp file of a session's MCP file: the name
// writeAtomic gives it.
func tempSessionFile(name string) bool {
	name, ok := strings.CutPrefix(name, tempPrefix+mcpPrefix)
	if !ok || !strings.HasSuffix(name, tempSuffix) {
		return false
	}
	id, _, ok := strings.Cut(name, mcpSuffix+".")
	return ok && terminal.IsSessionID(id)
}

// CleanupFiles removes the MCP file of every session in runtimeDir whose id
// is not in live's answer (a row deleted by the app, or while it was closed;
// an id a row no longer holds) and returns the removed paths. Only
// copilot-mcp-<uuid>.json names are touched, and the temp file of such a
// write once it is staleTempAge old (its launch was killed part-way; a
// younger one may be in progress). A missing folder has none. The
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
	var drop []string
	for _, e := range entries {
		if tempSessionFile(e.Name()) {
			info, err := e.Info() // gone meanwhile: its write finished
			if err == nil && info.Mode().IsRegular() && time.Since(info.ModTime()) > staleTempAge {
				drop = append(drop, e.Name())
			}
			continue
		}
		id, ok := strings.CutPrefix(e.Name(), mcpPrefix)
		if !ok || e.IsDir() {
			continue
		}
		if id, ok = strings.CutSuffix(id, mcpSuffix); ok && terminal.IsSessionID(id) {
			ids[e.Name()] = id
		}
	}
	if len(ids) > 0 {
		liveIDs, err := live()
		if err != nil {
			return nil, fmt.Errorf("copilot: session files kept, the live sessions were not read: %w", err)
		}
		for name, id := range ids {
			if !liveIDs[id] {
				drop = append(drop, name)
			}
		}
	}
	var removed []string
	var errs []error
	slices.Sort(drop)
	for _, name := range drop {
		path := filepath.Join(runtimeDir, name)
		if err := removeFile(path); err != nil {
			errs = append(errs, err)
			continue
		}
		removed = append(removed, path)
	}
	return removed, errors.Join(errs...)
}
