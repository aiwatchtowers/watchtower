package codex

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/harness"
)

// otherAgent is another registered agent that takes launch hooks too: hooks
// alone must not make a folder codex's.
type otherAgent struct{ module }

func (otherAgent) ID() harness.ID { return "otheragent" }
func (o otherAgent) Info() harness.Info {
	i := o.module.Info()
	i.DisplayName = "Other"
	return i
}

func TestInstallsForCodexAndNoNamedAgentOnly(t *testing.T) {
	t.Cleanup(harness.RegisterTemporary(otherAgent{module{}}))
	bin := filepath.Join(t.TempDir(), "codex")
	require.NoError(t, os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755))
	lookups := 0
	find := func() (string, error) { lookups++; return bin, nil }
	for agent, want := range map[string]bool{"codex": true, "": true, "otheragent": false} {
		lookups = 0
		assert.Equal(t, want, FoundFor(agent, &config.Config{}, find), agent)
		assert.Equal(t, want, lookups == 1, "%s: the lookup runs only when it is needed", agent)
		folder := fakeRepo(t)
		require.NoError(t, InstallFilesFor(context.Background(), codexOpts(folder), agent))
		if want {
			assert.FileExists(t, codexSkillFile(folder), agent)
		} else {
			assert.NoFileExists(t, codexSkillFile(folder), agent)
		}
	}
}
