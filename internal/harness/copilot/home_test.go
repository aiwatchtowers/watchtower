package copilot

import (
	"path/filepath"
	"testing"

	"watchtower/internal/harness"
)

func TestCopilotHomeDir(t *testing.T) {
	t.Setenv("HOME", "/h")
	t.Setenv("COPILOT_HOME", "")
	if got := homeDir(harness.Env{}); got != filepath.Join("/h", ".copilot") {
		t.Fatalf("default = %q", got)
	}
	t.Setenv("COPILOT_HOME", "relative/dir")
	if got := homeDir(harness.Env{}); got != filepath.Join("/h", ".copilot") {
		t.Fatalf("relative COPILOT_HOME must be ignored, got %q", got)
	}
	t.Setenv("COPILOT_HOME", "/c")
	if got := homeDir(harness.Env{}); got != "/c" {
		t.Fatalf("COPILOT_HOME = %q", got)
	}
	e := harness.Env{Overrides: map[harness.ID]harness.Override{ID: {Home: func() string { return "/o" }}}}
	if got := homeDir(e); got != "/o" {
		t.Fatalf("override = %q", got)
	}
}
