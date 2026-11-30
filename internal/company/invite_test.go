package company

import (
	"flag"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var updateInvitation = flag.Bool("update", false, "rewrite testdata/invitation.txt")

func TestInvitation_Golden(t *testing.T) {
	code := "eyJ2IjoxfQ"
	link := ConnectLink(code)
	without := Invitation("Acme", link, code, "")
	with := Invitation("Acme", link, code, SlackAppLink("T0ACME", "A0ACME"))
	got := "--- without the Slack line ---\n" + without + "\n--- with the Slack line ---\n" + with + "\n"
	path := filepath.Join("testdata", "invitation.txt")
	if *updateInvitation {
		require.NoError(t, os.WriteFile(path, []byte(got), 0o644))
	}
	want, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, string(want), got)
	assert.NotContains(t, without, "slack://")
	assert.NotEqual(t, "\n", with[len(with)-1:], "no trailing newline")
}

func TestSlackAppLink(t *testing.T) {
	assert.Equal(t, "slack://app?team=T0ACME&id=A0ACME&tab=about", SlackAppLink("T0ACME", "A0ACME"))
	assert.Empty(t, SlackAppLink("", "A0ACME"))
	assert.Empty(t, SlackAppLink("T0ACME", ""))
}
