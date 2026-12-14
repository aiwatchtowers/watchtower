package nomodule

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"watchtower/internal/agentkind"
	"watchtower/internal/agentlog"
	"watchtower/internal/agentlogdb"
	"watchtower/internal/db"
	"watchtower/internal/harness"
)

// scanWithoutModule scans a workbench whose Claude transcript holds rec, in a
// binary without the Claude module, and returns the transcript's path with the
// ledger the scan ran against. seed, when set, stores a ledger row for the
// transcript before the scan.
func scanWithoutModule(t *testing.T, seed *agentlogdb.AgentLogFile) (string, *agentlogdb.DB, *agentlog.Result) {
	t.Helper()
	if _, err := harness.Lookup(harness.ID(agentkind.Claude)); err == nil {
		t.Fatal("this test binary must not register the claude module")
	}
	dir := t.TempDir()
	d, err := db.Open(filepath.Join(dir, "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	al, err := agentlogdb.Open(filepath.Join(dir, "agentlog.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { al.Close() })
	if _, err := agentlogdb.MoveFromMain(context.Background(), d, al, filepath.Join(dir, "agentlog.db.move.lock")); err != nil {
		t.Fatal(err)
	}
	folder, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	wb, err := d.CreateWorkbench("app", folder)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.SetWorkbenchAgentAnalytics(wb, true); err != nil {
		t.Fatal(err)
	}
	claude := t.TempDir()
	transcript := filepath.Join(claude, "projects", agentlog.Slug(folder), "s1.jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0o755); err != nil {
		t.Fatal(err)
	}
	rec, err := json.Marshal(map[string]any{"type": "user", "sessionId": "s1", "uuid": "o1", "cwd": folder,
		"timestamp": "2026-10-01T10:00:00.000Z", "message": map[string]any{"role": "user", "content": "hi"}})
	if err != nil {
		t.Fatal(err)
	}
	line := append(rec, '\n')
	if seed != nil { // the file was read once, then grew by one more line
		seed.Path = transcript
		if err := os.WriteFile(transcript, line, 0o600); err != nil {
			t.Fatal(err)
		}
		fi, err := os.Stat(transcript)
		if err != nil {
			t.Fatal(err)
		}
		seed.ReadOffset, seed.Size = fi.Size(), fi.Size()
		if _, err := al.Exec(`INSERT INTO agent_log_files (path, agent, size, mtime, read_offset, parser_version) VALUES (?, ?, ?, ?, ?, ?)`,
			seed.Path, seed.Agent, seed.Size, seed.MTime, seed.ReadOffset, seed.ParserVersion); err != nil {
			t.Fatal(err)
		}
	}
	f, err := os.OpenFile(transcript, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(line); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	res, err := agentlog.Scan(context.Background(), d, al, wb, agentlog.Options{ClaudeDir: claude, CodexHome: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if res.FailedFiles != 1 || !errors.Is(res.FirstFailure, agentlog.ErrNoTranscriptModule) || !strings.Contains(res.FirstFailure.Error(), transcript) {
		t.Fatalf("Scan = %d failed files, first %v; want 1 naming %s and failing with ErrNoTranscriptModule", res.FailedFiles, res.FirstFailure, transcript)
	}
	return transcript, al, res
}

// A Claude transcript read in a binary without the Claude module fails its
// file as an unreadable one does: nothing stored, no offset recorded, so the
// next scan with the module retries it from the start.
func TestScan_NoClaudeModuleLeavesCursor(t *testing.T) {
	t.Run("first seen", func(t *testing.T) {
		transcript, al, _ := scanWithoutModule(t, nil)
		if row, err := al.GetAgentLogFile(transcript); err != nil || row != nil {
			t.Fatalf("agent_log_files row = %+v, %v; want none (the cursor is unchanged)", row, err)
		}
	})
	t.Run("grown after a stored read", func(t *testing.T) {
		stored := &agentlogdb.AgentLogFile{Agent: agentlog.AgentClaude, MTime: "2026-10-01T09:00:00Z", ParserVersion: agentlog.ParserVersion}
		transcript, al, _ := scanWithoutModule(t, stored)
		row, err := al.GetAgentLogFile(transcript)
		if err != nil || row == nil {
			t.Fatalf("agent_log_files row = %+v, %v; want the stored one", row, err)
		}
		if row.ReadOffset != stored.ReadOffset || row.ReadOffset == 0 || row.Size != stored.Size {
			t.Fatalf("stored row = %+v, want offset %d and size %d unchanged", row, stored.ReadOffset, stored.Size)
		}
	})
}
