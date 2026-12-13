package sessionfeed

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"watchtower/internal/harness"
)

// TestBuild_UnknownHarnessIsNoDialect: a conversation of a harness with no
// registered module fails with ErrNoDialect; it is never read as a Claude
// Code transcript, and a conversation with no harness still is.
func TestBuild_UnknownHarnessIsNoDialect(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.jsonl")
	rec := `{"type":"user","uuid":"u1","timestamp":"2026-01-01T00:00:00Z","message":{"role":"user","content":"hello"}}` + "\n"
	if err := os.WriteFile(path, []byte(rec), 0o600); err != nil {
		t.Fatal(err)
	}
	c := Conversation{AgentSessionID: "A", Path: path, Harness: harness.ID("no-such-harness")}
	if !c.Rollout() {
		t.Fatal("an unknown harness must not read as Claude Code")
	}
	if _, err := Build([]Conversation{c}, nil, nil); !errors.Is(err, ErrNoDialect) {
		t.Fatalf("Build err = %v, want ErrNoDialect", err)
	}
	c.Harness = ""
	if c.Rollout() {
		t.Fatal("a conversation with no harness reads as Claude Code")
	}
	f, err := Build([]Conversation{c}, nil, nil)
	if err != nil {
		t.Fatalf("Build (no harness): %v", err)
	}
	if len(f.Entries) == 0 {
		t.Fatal("the Claude transcript yielded no entries")
	}
}
