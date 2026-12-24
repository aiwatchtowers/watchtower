package localonly

import (
	"encoding/json"
	"maps"
	"os"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The Desktop finds a reason in a command's stderr by these texts
// (CLIRunnerError.localWaitTexts, held to the same file by CLIRunnerTests).
func TestReasonTextsMatchTheDesktopList(t *testing.T) {
	data, err := os.ReadFile("testdata/reason_texts.json")
	require.NoError(t, err)
	var want []string
	require.NoError(t, json.Unmarshal(data, &want))
	assert.Equal(t, want, slices.Sorted(maps.Values(reasonTexts)))
}
