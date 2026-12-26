package db

import (
	"errors"
	"fmt"
	"os"
	"testing"
)

// TestMain initialises the schema template once, then runs all tests.
//
// Why: applying goose migrations to every in-memory DB (hundreds of tests ×
// ~1 s with the -race detector) exceeds Go's default 10-minute test timeout on
// slow CI runners. InitTestTemplate runs goose once, snapshots the migrated
// database, and installs openMemoryHook so every Open(":memory:") call in this
// binary returns a clone deserialized from that snapshot instead.
//
// It calls InitTestFileTemplate, so a file-backed Open of a path that does
// not exist yet starts from the same snapshot written to that file, and the
// tests about locking, file modes, DSNs and down/up cycles do not each pay a
// full migration (~15 s under -race on CI). A test about migrating a fresh
// file opens it with openMigratingFresh instead.
func TestMain(m *testing.M) {
	if path := os.Getenv(lockProbeEnv); path != "" {
		os.Exit(runLockProbe(path))
	}
	if path := os.Getenv(lockHolderEnv); path != "" {
		os.Exit(runLockHolder(path))
	}
	RegisterKindValidator(testKindValidator)
	RegisterCoachDestinationCodec(testCoachCodec)
	RegisterConnectorCallTools(testConnectorCallTools)
	if err := InitTestFileTemplate(); err != nil {
		fmt.Fprintf(os.Stderr, "testmain: %v\n", err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

// testKindValidator stands in for the harness registry's validator
// (internal/harness/all), which this package cannot import: the kinds this
// package's tests write, and claude — the one with the AppSessionID
// capability among them — needs its session id.
func testKindValidator(kind, agentSessionID string) error {
	switch kind {
	case "claude":
		if agentSessionID == "" {
			return errors.New("the agent's session id is the app's to choose")
		}
		return nil
	case "codex", "ollama", "shell":
		return nil
	}
	return errors.New("unknown kind")
}

// openMigratingFresh opens the new file dbPath through Open's real migration
// path, bypassing the template seed: goose applies every migration to an
// empty file.
func openMigratingFresh(t *testing.T, dbPath string) (*DB, error) {
	t.Helper()
	LeaveTestFileUnseeded(dbPath)
	d, err := Open(dbPath)
	if TestFileSeeded(dbPath) {
		if d != nil {
			_ = d.Close()
		}
		t.Fatalf("openMigratingFresh: %s was seeded from the template, so goose never migrated an empty file", dbPath)
	}
	return d, err
}

// openTestDB opens an isolated in-memory database for a test.
// When openMemoryHook is installed (i.e. InitTestTemplate was called) this
// returns a pre-migrated clone; otherwise it falls back to a full Open.
func openTestDB(t *testing.T) *DB {
	t.Helper()
	db, err := Open(":memory:")
	if err != nil {
		t.Fatalf("openTestDB: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// testLegacyCoachPairs stands in for the coach package's codec (built from
// the harness modules' Coach facets): today's names and their 00265 pairs.
var testLegacyCoachPairs = map[string][2]string{
	"claude_settings_allow": {"settings_allow", "claude"},
	"claude_md_user":        {"instructions_user", "claude"},
	"claude_skill_user":     {"skill_user", "claude"},
	"codex_skill_user":      {"skill_user", "codex"},
	"codex_agents_md_user":  {"instructions_user", "codex"},
	"codex_rules_allow":     {"rules_allow", "codex"},
	"repo_claude_md":        {"instructions_repo", "claude"},
	"repo_agents_md":        {"instructions_repo", "codex"},
	"repo_claude_skill":     {"skill_repo", "claude"},
	"repo_codex_skill":      {"skill_repo", "codex"},
}

var testCoachCodec = CoachDestinationCodec{
	Encode: func(name string) (string, string, bool) {
		p, ok := testLegacyCoachPairs[name]
		return p[0], p[1], ok
	},
	Decode: func(dest, harness string) (string, bool) {
		for name, p := range testLegacyCoachPairs {
			if p == [2]string{dest, harness} {
				return name, true
			}
		}
		return "", false
	},
}

// testConnectorCallTools stands in for the harness registry's connector-call
// names (internal/harness/all), which this package cannot import: the one
// stored name today's rows carry.
func testConnectorCallTools() []string { return []string{"claude_ai_connector_call"} }
