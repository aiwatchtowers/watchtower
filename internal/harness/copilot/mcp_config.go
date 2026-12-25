package copilot

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"watchtower/internal/devpack"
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

// launchedBefore reports that a launch of session was made before: every
// launch writes its MCP file, before Copilot starts.
func launchedBefore(runtimeDir, sessionID string) bool {
	_, err := os.Lstat(mcpConfigPath(runtimeDir, sessionID))
	return err == nil
}

// maxMCPConfigBytes bounds the read of a session's MCP file: ours is under a
// few KB.
const maxMCPConfigBytes = 1 << 20

// recordedHome is the Copilot home of session's last launch, from the
// session's MCP file (sessionMCPConfig wrote it). A session with no record
// of its own (a new conversation inside Copilot, which has another id) has
// the recorded home that holds it. "" when none is known.
func recordedHome(runtimeDir, sessionID string) string {
	return recordedHomeIn(runtimeDir, sessionID, func() []string {
		homes, _ := recordedHomes(runtimeDir) // unreadable: no record
		return homes
	}, holdsSession)
}

// recordedHomeIn is recordedHome with the recorded homes from homes, which
// is asked only for a session with no record of its own.
func recordedHomeIn(runtimeDir, sessionID string, homes func() []string, holds func(dir, id string) bool) string {
	if runtimeDir == "" || !terminal.IsSessionID(sessionID) {
		return ""
	}
	if home := homeInConfig(mcpConfigPath(runtimeDir, sessionID)); home != "" {
		return home
	}
	for _, home := range homes() {
		if holds(home, sessionID) {
			return home
		}
	}
	return ""
}

// readLaunchDir is os.ReadDir; a test seam that counts the reads.
var readLaunchDir = os.ReadDir

// recordedHomes are the homes the MCP files in runtimeDir record, sorted;
// none without the folder.
func recordedHomes(runtimeDir string) ([]string, error) {
	if runtimeDir == "" {
		return nil, nil
	}
	entries, err := readLaunchDir(runtimeDir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("copilot: reading the launch files: %w", err)
	}
	var homes []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), mcpPrefix) && strings.HasSuffix(e.Name(), mcpSuffix) {
			if home := homeInConfig(filepath.Join(runtimeDir, e.Name())); home != "" {
				homes = append(homes, home)
			}
		}
	}
	slices.Sort(homes)
	return slices.Compact(homes), nil
}

// homeInConfig is the home the MCP file at path records, "" for no such
// file, one that cannot be read, or one with no home in it.
func homeInConfig(path string) string {
	raw, err := readRegular(path, maxMCPConfigBytes)
	if err != nil {
		return ""
	}
	var cfg struct {
		Servers map[string]mcpServer `json:"mcpServers"`
	}
	if json.Unmarshal(raw, &cfg) != nil {
		return ""
	}
	home := cfg.Servers[devpack.WorkbenchMCPServerName].Env[recordVar]
	if !filepath.IsAbs(home) {
		return ""
	}
	return home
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
