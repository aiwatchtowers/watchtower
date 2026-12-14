package cmd

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"log"
	"reflect"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
)

// loadJiraFeatures reads configPath through the real config.Load — the only
// reader that matters, and the half of the round trip every pre-existing test
// skipped by asserting on a struct it had built itself.
func loadJiraFeatures(t *testing.T, configPath string) config.JiraFeatureToggles {
	t.Helper()
	cfg, err := config.Load(configPath)
	require.NoError(t, err)
	return cfg.Jira.Features
}

// TestJiraFeaturesEnable_RoundTripsThroughConfigLoad is the test that did not
// exist in either language: write a toggle through the real CLI writer, read
// it back through the real config.Load. Before the scalar-key fix the writer
// emitted `jira.features.iterationprogress` (yaml.v3's lowercased Go field name,
// the struct carries no yaml tags) while the reader's mapstructure tag is
// `iteration_progress`, so every toggle the product ever wrote decoded as false.
//
// iteration_progress and without_jira_detection are both OFF in the IC defaults, so this
// asserts the write, not a default.
func TestJiraFeaturesEnable_RoundTripsThroughConfigLoad(t *testing.T) {
	configPath := writeFeaturesConfig(t, "")

	require.NoError(t, setJiraFeatureToggle(newJiraFeaturesTestCmd(), "iteration_progress", true))

	features := loadJiraFeatures(t, configPath)
	assert.True(t, features.IterationProgress, "an enabled toggle must read back true through config.Load")
	assert.False(t, features.WithoutJiraDetection, "enabling one toggle must not touch its siblings")

	// The key on disk is the mapstructure long name — the spelling the two
	// Swift readers of the raw yaml (JiraKeyExtractor, ConfigService) expect.
	v := viper.New()
	v.SetConfigFile(configPath)
	require.NoError(t, v.ReadInConfig())
	assert.True(t, v.IsSet("jira.features.iteration_progress"), "the canonical snake_case key must be on disk")
	assert.False(t, v.IsSet("jira.features.iterationprogress"), "the squashed key must never be written again")
}

// TestJiraFeaturesEnable_AcceptsLongName pins that the long spelling the
// Desktop shells out with (`jira features enable my_issues_in_briefing`,
// JiraFeaturesSettingsView) resolves to the same canonical key as the short
// CLI name.
func TestJiraFeaturesEnable_AcceptsLongName(t *testing.T) {
	configPath := writeFeaturesConfig(t, "")

	require.NoError(t, setJiraFeatureToggle(newJiraFeaturesTestCmd(), "epic_progress", true))
	require.NoError(t, setJiraFeatureToggle(newJiraFeaturesTestCmd(), "without_jira_detection", true))

	features := loadJiraFeatures(t, configPath)
	assert.True(t, features.EpicProgress)
	assert.True(t, features.WithoutJiraDetection, "the long spelling must write the same key as the short one")
}

// TestJiraFeaturesDisable_RoundTripsThroughConfigLoad pins the other
// direction: a disable must land as an explicit false, not as a key the
// reader cannot see.
func TestJiraFeaturesDisable_RoundTripsThroughConfigLoad(t *testing.T) {
	configPath := writeFeaturesConfig(t, "")

	require.NoError(t, setJiraFeatureToggle(newJiraFeaturesTestCmd(), "iteration_progress", true))
	require.True(t, loadJiraFeatures(t, configPath).IterationProgress)

	require.NoError(t, setJiraFeatureToggle(newJiraFeaturesTestCmd(), "iteration_progress", false))
	assert.False(t, loadJiraFeatures(t, configPath).IterationProgress, "a disabled toggle must read back false")

	v := viper.New()
	v.SetConfigFile(configPath)
	require.NoError(t, v.ReadInConfig())
	assert.True(t, v.IsSet("jira.features.iteration_progress"), "disable writes an explicit false, not an absent key")
	assert.False(t, v.GetBool("jira.features.iteration_progress"))
}

// TestJiraFeaturesReset_RoundTripsThroughConfigLoad pins the reset writer,
// which wrote the same unreadable struct. After a reset to the IC baseline,
// my_issues_in_briefing is on and iteration_progress — enabled beforehand — is
// off, both observed through config.Load.
func TestJiraFeaturesReset_RoundTripsThroughConfigLoad(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	configPath := writeFeaturesConfig(t, "")

	require.NoError(t, setJiraFeatureToggle(newJiraFeaturesTestCmd(), "iteration_progress", true))
	require.True(t, loadJiraFeatures(t, configPath).IterationProgress)

	require.NoError(t, runJiraFeaturesReset(newJiraFeaturesTestCmd(), nil))

	features := loadJiraFeatures(t, configPath)
	ic := config.DefaultJiraFeatures(config.DefaultJiraFeaturesRole)
	assert.Equal(t, ic, features, "reset must write every toggle at the role default, readably")

	v := viper.New()
	v.SetConfigFile(configPath)
	require.NoError(t, v.ReadInConfig())
	for _, name := range featureNames {
		assert.True(t, v.IsSet("jira.features."+jiraFeatureConfigKeys[name]),
			"reset must write %s explicitly", name)
	}
}

// TestJiraFeaturesEnable_UnknownNameIsRejected pins that an unknown feature
// is refused before anything is written.
func TestJiraFeaturesEnable_UnknownNameIsRejected(t *testing.T) {
	configPath := writeFeaturesConfig(t, "")

	err := setJiraFeatureToggle(newJiraFeaturesTestCmd(), "not_a_feature", true)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown feature")

	v := viper.New()
	v.SetConfigFile(configPath)
	require.NoError(t, v.ReadInConfig())
	assert.False(t, v.IsSet("jira.features"), "a rejected name must not create the features block")
}

// TestJiraFeatureConfigKeys_MatchStructAndToggleRef keeps the three
// vocabularies in step: every canonical key must be a real
// config.JiraFeatureToggles mapstructure tag, every struct field must be
// reachable, and every name the table accepts must also be accepted by
// featureToggleRef.
func TestJiraFeatureConfigKeys_MatchStructAndToggleRef(t *testing.T) {
	tags := map[string]bool{}
	typ := reflect.TypeFor[config.JiraFeatureToggles]()
	for field := range typ.Fields() {
		tags[field.Tag.Get("mapstructure")] = true
	}
	require.Len(t, tags, typ.NumField(), "every field needs its own mapstructure tag")

	seen := map[string]bool{}
	for name, key := range jiraFeatureConfigKeys {
		assert.True(t, tags[key], "key %q (for %q) is not a JiraFeatureToggles mapstructure tag", key, name)
		seen[key] = true

		var toggles config.JiraFeatureToggles
		_, ok := featureToggleRef(&toggles, name)
		assert.True(t, ok, "featureToggleRef does not accept %q", name)
	}
	assert.Len(t, seen, typ.NumField(), "every toggle must have a canonical key")

	// featureNames drives both `jira features reset` and the display table,
	// and is the one table nothing else checks: a new toggle added to the
	// struct and to jiraFeatureConfigKeys but forgotten here would be left
	// out of reset and omit a row, silently.
	assert.Len(t, featureNames, typ.NumField(), "featureNames must list every toggle exactly once")
	for _, name := range featureNames {
		assert.NotEmpty(t, jiraFeatureConfigKeys[name], "short name %q has no canonical key", name)
	}
}

// TestMigrateJiraFeatureKeys_DaemonHelperReturnsRepairedConfig covers the
// daemon's own repair path, including its reload branch: the returned config
// must carry the repaired values, not the pre-repair ones the caller loaded.
func TestMigrateJiraFeatureKeys_DaemonHelperReturnsRepairedConfig(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	configPath := writeFeaturesConfig(t, "jira:\n  features:\n    iterationprogress: true\n")

	before, err := config.Load(configPath)
	require.NoError(t, err)
	require.False(t, before.Jira.Features.IterationProgress, "fixture check: unreadable before the repair")

	logger := log.New(&bytes.Buffer{}, "", 0)
	after := migrateJiraFeatureKeys(before, logger)
	assert.True(t, after.Jira.Features.IterationProgress, "the daemon must run with the repaired values")

	// A second call has nothing to repair and must hand the same config back
	// untouched rather than reload for nothing.
	same := migrateJiraFeatureKeys(after, logger)
	assert.Same(t, after, same, "a no-op repair must not swap the daemon's config")
}

// TestRunSyncDaemon_CallsTheJiraFeatureKeyMigration closes the hole the
// helper test cannot: daemon start is the only caller that reaches an
// install which never opens `jira features` — every Desktop-only owner — and
// deleting the one line from runSyncDaemon leaves every other test green
// while those installs keep their squashed keys and inert enables forever.
// runSyncDaemon cannot be invoked from a test (it builds and runs a daemon
// until ctx is cancelled), so the call site is asserted on the source.
//
// Parsed, not string-matched. A text search fails both ways: splitting the
// call across lines is gofmt-clean yet reads as missing, and — the one that
// matters — commenting the call out while leaving the text in place reads as
// present, which is exactly the "someone disabled it while debugging daemon
// start" case this test exists for. Parsing with comments discarded and
// walking only runSyncDaemon's body also pins that the call is in THAT
// function rather than anywhere in the file.
func TestRunSyncDaemon_CallsTheJiraFeatureKeyMigration(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "sync.go", nil, 0)
	require.NoError(t, err)

	var runSyncDaemonDecl *ast.FuncDecl
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if ok && fn.Recv == nil && fn.Name.Name == "runSyncDaemon" {
			runSyncDaemonDecl = fn
			break
		}
	}
	require.NotNil(t, runSyncDaemonDecl, "runSyncDaemon must exist in cmd/sync.go")

	var called bool
	ast.Inspect(runSyncDaemonDecl.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if fun, ok := call.Fun.(*ast.Ident); ok && fun.Name == "migrateJiraFeatureKeys" {
			called = true
		}
		return true
	})
	assert.True(t, called,
		"runSyncDaemon must call migrateJiraFeatureKeys — the jira.features key repair "+
			"never reaches an install that only ever runs the daemon")
}

// TestJiraFeaturesCmd_PersistentPreRunMigratesAndRunsRootHook pins both
// halves of the `jira features` hook. The migration must run BEFORE any
// subcommand reads or writes — without it `jira features` prints false for a
// toggle the owner enabled before the key repair, and the enable/disable
// writers act on a file they have not repaired yet. And cobra runs only the
// CLOSEST PersistentPreRunE in the chain, so declaring one here must not
// shadow rootCmd's ensureSchemaFormat: both effects are asserted on the file.
func TestJiraFeaturesCmd_PersistentPreRunMigratesAndRunsRootHook(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	configPath := writeFeaturesConfig(t, "jira:\n  features:\n    iterationprogress: true\n")

	require.NoError(t, jiraFeaturesCmd.PersistentPreRunE(jiraFeaturesCmd, nil))

	assert.True(t, loadJiraFeatures(t, configPath).IterationProgress,
		"a pre-repair enable must be readable by the time any subcommand runs")

	v := viper.New()
	v.SetConfigFile(configPath)
	require.NoError(t, v.ReadInConfig())
	assert.Equal(t, db.CurrentSchemaFormat, v.GetInt("db.schema_format"), "rootCmd's ensureSchemaFormat must still run")
	assert.True(t, v.IsSet(config.JiraFeaturesMigratedKey), "the jira hook's own migration must run too")
}

// newJiraFeaturesTestCmd returns a cobra command whose output is discarded,
// so the writers under test can print their confirmation lines.
func newJiraFeaturesTestCmd() *cobra.Command {
	cmd := &cobra.Command{}
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	return cmd
}
