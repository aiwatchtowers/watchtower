package daemon

import (
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/link"
	"watchtower/internal/config"
	"watchtower/internal/memory"
)

// TestAOHMemoryPhaseOffOnAOH: the memory phase never runs on the always-on
// host (its vault is the primary's copy), nor on a host whose link cannot
// be read; it runs on the primary (whatever its key store) and on an
// unlinked host.
func TestAOHMemoryPhaseOffOnAOH(t *testing.T) {
	run := func(hubDir string) bool {
		opened := false
		d := &Daemon{logger: log.New(os.Stderr, "", 0), config: &config.Config{}}
		d.config.Memory.Enabled = true
		d.memoryOpen = func() (*memory.Pipeline, error) { opened = true; return nil, errors.New("stop here") }
		d.aoh.hubDir = hubDir
		d.phaseMemory(t.Context())
		return opened
	}
	assert.True(t, run(""), "never linked")
	assert.True(t, run(t.TempDir()), "no link")
	assert.True(t, run(writeLinkFile(t, "", true)), "the primary")
	assert.True(t, run(writeLinkFile(t, "", false)), "the primary without a key store: memory is not the link's business")

	aoh := writeLinkFile(t, "", true)
	setRole(t, aoh, link.RoleAOH)
	assert.False(t, run(aoh), "the always-on host")

	bad := writeLinkFile(t, "", true)
	require.NoError(t, os.WriteFile(filepath.Join(bad, link.StateFileName), []byte("{"), 0o600))
	assert.False(t, run(bad), "an unreadable link fails closed")
}

func setRole(t *testing.T, dir, role string) {
	t.Helper()
	p := filepath.Join(dir, link.StateFileName)
	raw, err := os.ReadFile(p)
	require.NoError(t, err)
	var st link.State
	require.NoError(t, json.Unmarshal(raw, &st))
	st.Role = role
	raw, err = json.Marshal(st)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(p, raw, 0o600))
}
