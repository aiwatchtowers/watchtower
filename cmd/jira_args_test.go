package cmd

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestJiraCmd_RejectsUnknownVerbs: `watchtower jira <verb>` with a verb that
// is not a subcommand (the retired workload/blockers/project-map/releases
// dashboards among them) must fail, not fall through to the status screen
// and exit 0. A bare `watchtower jira` still shows the status.
func TestJiraCmd_RejectsUnknownVerbs(t *testing.T) {
	require.NotNil(t, jiraCmd.Args)
	for _, verb := range []string{"workload", "blockers", "project-map", "releases", "nope"} {
		assert.Error(t, jiraCmd.Args(jiraCmd, []string{verb}), verb)
	}
	assert.NoError(t, jiraCmd.Args(jiraCmd, nil))

	// Real subcommands still resolve before Args runs.
	sub, rest, err := rootCmd.Find([]string{"jira", "features"})
	require.NoError(t, err)
	assert.Equal(t, "features", sub.Name())
	assert.Empty(t, rest)
}
