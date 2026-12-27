package coach_test

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/harness"
	_ "watchtower/internal/harness/all" // every module main ships, so every pair is listed
)

var updateDestinations = flag.Bool("update", false, "rewrite testdata/coach_destinations.json")

// coachDestinationsFixture is what the Desktop's CoachProposal.destinationName
// mirrors (WatchtowerDesktop/Tests/Core/CoachDestinationParityTests.swift
// reads it): every harness pair with its name, and the neutral destinations.
type coachDestinationsFixture struct {
	Harness []coachDestinationPair `json:"harness"`
	Neutral []string               `json:"neutral"`
}

type coachDestinationPair struct {
	Destination string `json:"destination"`
	Harness     string `json:"harness"`
	Name        string `json:"name"`
}

// TestCoachDestinationsFixture pins the pair ↔ name mapping the Swift reader
// copies. A module that adds, renames or drops a coach destination changes
// the fixture (go test ./internal/coach -run TestCoachDestinationsFixture
// -update), and the Swift parity test then fails until legacyNames follows.
// A pair named "<destination>:<harness>" (harness.CoachDestinationName) is
// left out: the Swift reader already names every unknown pair so.
func TestCoachDestinationsFixture(t *testing.T) {
	var got coachDestinationsFixture
	generic := 0
	for _, h := range harness.With[harness.Coach]() {
		c, _ := harness.As[harness.Coach](h)
		for dest, name := range c.CoachDestinations() {
			// A pair named in the generic form needs no Swift row: the
			// reader's fallback spells it (testUnknownPairReadsAsDestinationColonHarness).
			if name == harness.CoachDestinationName(dest, h.ID()) {
				generic++
				continue
			}
			got.Harness = append(got.Harness, coachDestinationPair{Destination: dest, Harness: string(h.ID()), Name: name})
		}
	}
	sort.Slice(got.Harness, func(i, j int) bool {
		a, b := got.Harness[i], got.Harness[j]
		if a.Harness != b.Harness {
			return a.Harness < b.Harness
		}
		return a.Destination < b.Destination
	})
	require.Positive(t, generic, "OpenCode's and Copilot's destinations take the generic name")
	got.Neutral = append([]string(nil), db.CoachNeutralDestinations...)
	raw, err := json.MarshalIndent(got, "", "  ")
	require.NoError(t, err)
	raw = append(raw, '\n')

	path := filepath.Join("testdata", "coach_destinations.json")
	if *updateDestinations {
		require.NoError(t, os.WriteFile(path, raw, 0o600))
	}
	want, err := os.ReadFile(path)
	require.NoError(t, err, "run with -update to write the fixture")
	assert.Equal(t, string(want), string(raw),
		"coach destinations changed: rerun with -update and make the Swift legacyNames match")
}
