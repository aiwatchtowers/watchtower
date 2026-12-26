package watchmanact

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGuardCheckedCall_StoredRedacted(t *testing.T) {
	secret := "ghp_" + strings.Repeat("a1B2", 9) // leak-check:allow
	c := GuardCheckedCall{Tool: "Bash", Cwd: "/w/" + secret, Word: secret, Call: "echo \"" + secret + "\" <a >b && x\n", Description: "uses " + secret}
	text, err := c.StoredText()
	require.NoError(t, err)
	assert.NotContains(t, text, secret)
	got, err := ReadGuardCheckedCall(text)
	require.NoError(t, err)
	assert.Equal(t, GuardCheckedCall{Tool: "Bash", Cwd: "/w/[secret]", Word: "[secret]", Call: "echo \"[secret]\" <a >b && x\n",
		Description: "uses [secret]"}, got)
	_, err = ReadGuardCheckedCall("make deploy")
	assert.Error(t, err)
}
