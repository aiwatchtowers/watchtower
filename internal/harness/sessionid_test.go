package harness

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSessionIDFormat(t *testing.T) {
	f := SessionIDFormat{Prefix: "ses_", Random: 26}
	seen := map[string]bool{}
	for range 1000 {
		id := f.New()
		assert.True(t, f.Valid(id), id)
		assert.False(t, seen[id], id)
		seen[id] = true
	}
	good := "ses_" + strings.Repeat("aZ", 13)
	assert.True(t, f.Valid(good))
	for _, bad := range []string{"", "ses_", good + "a", good[:29], good + "\n", "SES_" + good[4:],
		good[:29] + "'", good[:29] + "/", good[:29] + "-", " " + good, "ses_../../../../../../etc/pas",
		"7d3c1e8a-0000-4000-8000-000000000001"} {
		assert.False(t, f.Valid(bad), "%q", bad)
	}
}

// An agent that names no format, and one nobody knows, keep the UUID check.
func TestValidSessionIDDefaultsToUUID(t *testing.T) {
	const uuid = "7d3c1e8a-0000-4000-8000-000000000001"
	assert.True(t, ValidSessionID("nobody", uuid))
	for _, bad := range []string{"", strings.ToUpper(uuid), uuid + "\n", "ses_" + strings.Repeat("a", 26)} {
		assert.False(t, ValidSessionID("nobody", bad), "%q", bad)
	}
}
