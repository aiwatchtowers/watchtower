package agy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/harness/acpkit"
)

// A folder beside the private root whose name begins with the root's name is
// not in it.
func TestAgyGuardRootIsAFolderNotAPrefix(t *testing.T) {
	root := filepath.Join(t.TempDir(), "root")
	for beside, allowed := range map[string]bool{root: true, root + "-other": false} {
		file := filepath.Join(beside, "mcp", serverName, "x.json")
		require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o700))
		require.NoError(t, os.WriteFile(file, []byte("{}"), 0o600))
		input, err := json.Marshal(map[string]string{"Path": file})
		require.NoError(t, err)
		killed := false
		g := newToolGuard(true, root, func() { killed = true })
		yes, _ := g.Decide(t.Context(), acpkit.PermissionRequest{Name: readTool, RawInput: input})
		assert.Equal(t, allowed, yes, beside)
		assert.Equal(t, !allowed, killed, beside)
	}
}
