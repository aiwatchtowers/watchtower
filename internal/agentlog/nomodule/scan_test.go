package nomodule

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"watchtower/internal/agentkind"
	"watchtower/internal/agentlog"
	"watchtower/internal/agentlogdb"
	"watchtower/internal/db"
	"watchtower/internal/harness"
)

// A Claude transcript read in a binary without the Claude module fails its
// file as an unreadable one does: nothing stored, no offset recorded, so the
// next scan with the module retries it from the start.
func TestScan_NoClaudeModuleLeavesCursor(t *testing.T) {
	if _, err := harness.Lookup(harness.ID(agentkind.Claude)); err == nil {
		t.Fatal("this test binary must not register the claude module")
	}
	dir := t.TempDir()
	d, err := db.Open(filepath.Join(dir, "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	al, err := agentlogdb.Open(filepath.Join(dir, "agentlog.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer al.Close()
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
	rec := `{"type":"user","sessionId":"s1","uuid":"o1","cwd":"` + folder + `","timestamp":"2026-10-01T10:00:00.000Z","message":{"role":"user","content":"hi"}}` + "\n"
	if err := os.WriteFile(transcript, []byte(rec), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := agentlog.Scan(context.Background(), d, al, wb, agentlog.Options{ClaudeDir: claude, CodexHome: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if res.FailedFiles != 1 || !errors.Is(res.FirstFailure, agentlog.ErrNoTranscriptModule) {
		t.Fatalf("Scan = %d failed files, first %v; want 1 failing with ErrNoTranscriptModule", res.FailedFiles, res.FirstFailure)
	}
	if row, err := al.GetAgentLogFile(transcript); err != nil || row != nil {
		t.Fatalf("agent_log_files row = %+v, %v; want none (the cursor is unchanged)", row, err)
	}
}
