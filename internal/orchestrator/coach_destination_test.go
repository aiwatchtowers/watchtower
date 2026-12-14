package orchestrator

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	_ "watchtower/internal/harness/all" // installs the coach destination codec, as main does
)

// TestOrchestratorFeed_CoachHarnessDestinationReadsItsName: a coach card
// stored as a harness pair (00235) reads as the name the coach's tools use.
// The codec comes from internal/harness/all — the registry line main
// imports — so the feed names the row even in a process that never links
// internal/coach's own code paths. A pair no module knows reads as
// "<destination>:<harness>".
func TestOrchestratorFeed_CoachHarnessDestinationReadsItsName(t *testing.T) {
	d := db.OpenTestDB(t)
	wb := newWorkbench(t, d)
	add := func(title, dest, harness string) int64 {
		return exec(t, d, `INSERT INTO coach_proposals (fingerprint, kind, destination, harness, workbench_id, title, why,
			metric, sources, created_at) VALUES (?, 'add', ?, ?, ?, ?, 'because', 'corrections', 2, ?)`,
			"fp-"+title, dest, harness, wb, title, stamp(time.Now().Add(-time.Hour)))
	}
	known := add("Claude file", "instructions_user", "claude")
	codexRepo := add("Codex repo", "instructions_repo", "codex")
	gone := add("Gone module", "instructions_user", "gemini")

	entries, err := Feed(context.Background(), d, wb, time.Time{})
	require.NoError(t, err)
	got := map[string]string{}
	for _, e := range entries {
		if e.Coach != nil {
			got[e.ID] = e.Coach.Destination
		}
	}
	assert.Equal(t, map[string]string{
		fmt.Sprintf("coach-%d", known):     "claude_md_user",
		fmt.Sprintf("coach-%d", codexRepo): "repo_agents_md",
		fmt.Sprintf("coach-%d", gone):      "instructions_user:gemini",
	}, got)
}
