package agentbrowser

import (
	"context"
	"errors"
	"os/exec"
	"testing"

	"github.com/stretchr/testify/require"
)

// fakeRequirements finds the named tools, reports nodeVersion and, with
// chrome, a Chrome install.
func fakeRequirements(tools []string, nodeVersion string, chrome bool) requirements {
	found := map[string]bool{}
	for _, name := range tools {
		found[name] = true
	}
	return requirements{
		LookPath: func(name string) (string, error) {
			if found[name] {
				return "/fake/bin/" + name, nil
			}
			return "", exec.ErrNotFound
		},
		NodeVersion: func(_ context.Context, node string) (string, error) {
			if node != "/fake/bin/node" {
				return "", errors.New("unexpected node path " + node)
			}
			return nodeVersion + "\n", nil
		},
		ChromeInstalled: func() bool { return chrome },
	}
}

func TestCheckRequirements(t *testing.T) {
	ctx := context.Background()
	both := []string{"node", "npx"}

	require.NoError(t, fakeRequirements(both, "v20.0.0", true).check(ctx), "Node 20 is enough")
	require.NoError(t, fakeRequirements(both, "v22.11.0", true).check(ctx))

	err := fakeRequirements([]string{"npx"}, "", true).check(ctx)
	require.ErrorContains(t, err, "Node.js 20 or newer")
	require.ErrorContains(t, err, "node not found")

	err = fakeRequirements(both, "v18.19.0", true).check(ctx)
	require.ErrorContains(t, err, "Node.js 20 or newer")
	require.ErrorContains(t, err, "v18.19.0")

	err = fakeRequirements([]string{"node"}, "v20.1.0", true).check(ctx)
	require.ErrorContains(t, err, "npx")

	err = fakeRequirements(both, "v20.1.0", false).check(ctx)
	require.ErrorContains(t, err, "Google Chrome")

	err = fakeRequirements(nil, "", false).check(ctx)
	require.ErrorContains(t, err, "Node.js", "every missing one is named")
	require.ErrorContains(t, err, "Google Chrome")

	err = fakeRequirements(both, "garbage", true).check(ctx)
	require.ErrorContains(t, err, "garbage", "an unreadable version is refused, naming it")
}
