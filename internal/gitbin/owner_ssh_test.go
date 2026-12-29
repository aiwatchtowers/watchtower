package gitbin

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const quietOptions = " -o BatchMode=yes -o ConnectTimeout=10"

// noSSHSettings leaves the owner's ssh to what the test sets.
func noSSHSettings(t *testing.T) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, name := range []string{"GIT_SSH_COMMAND", "GIT_SSH", "GIT_SSH_VARIANT"} {
		t.Setenv(name, "") // restores the caller's afterwards
		require.NoError(t, os.Unsetenv(name))
	}
}

// Which ssh an owner's push runs, in git's own order, and whether it is given
// the options that keep OpenSSH from asking.
func TestOwnerSSH(t *testing.T) {
	bin, ok := Locate()
	require.True(t, ok)
	for name, c := range map[string]struct {
		env, config map[string]string
		want        string
	}{
		"nothing set":                    {want: "ssh" + quietOptions},
		"config":                         {config: map[string]string{"core.sshCommand": "ssh -i ~/.ssh/acme"}, want: "ssh -i ~/.ssh/acme" + quietOptions},
		"variable over config":           {env: map[string]string{"GIT_SSH_COMMAND": "/opt/bin/ssh -F x"}, config: map[string]string{"core.sshCommand": "ssh -i y"}, want: "/opt/bin/ssh -F x" + quietOptions},
		"config over GIT_SSH":            {env: map[string]string{"GIT_SSH": "/opt/plink"}, config: map[string]string{"core.sshCommand": "ssh -i y"}, want: "ssh -i y" + quietOptions},
		"GIT_SSH is a path":              {env: map[string]string{"GIT_SSH": "/opt/my tools/ssh"}, want: "'/opt/my tools/ssh'" + quietOptions},
		"GIT_SSH of another kind":        {env: map[string]string{"GIT_SSH": "/opt/plink"}, want: "/opt/plink"},
		"another program in the config":  {config: map[string]string{"core.sshCommand": "acme-ssh --fast"}, want: "acme-ssh --fast"},
		"a quoted program":               {config: map[string]string{"core.sshCommand": `"/opt/my tools/SSH" -v`}, want: `"/opt/my tools/SSH" -v` + quietOptions},
		"a setting in front of ssh":      {config: map[string]string{"core.sshCommand": "A=1 ssh"}, want: "A=1 ssh"},
		"ssh.variant names OpenSSH":      {config: map[string]string{"core.sshCommand": "acme-ssh", "ssh.variant": "ssh"}, want: "acme-ssh" + quietOptions},
		"ssh.variant names another kind": {config: map[string]string{"core.sshCommand": "ssh -v", "ssh.variant": "simple"}, want: "ssh -v"},
		"ssh.variant auto":               {config: map[string]string{"core.sshCommand": "ssh -v", "ssh.variant": "auto"}, want: "ssh -v" + quietOptions},
		"variant variable over config": {env: map[string]string{"GIT_SSH_VARIANT": "plink"},
			config: map[string]string{"core.sshCommand": "ssh -v", "ssh.variant": "ssh"}, want: "ssh -v"},
	} {
		t.Run(name, func(t *testing.T) {
			noSSHSettings(t)
			dir := t.TempDir()
			_, _, err := Exec(context.Background(), dir, nil, bin, "init", "-q")
			require.NoError(t, err)
			for key, value := range c.config {
				_, _, err := Exec(context.Background(), dir, nil, bin, "config", key, value)
				require.NoError(t, err)
			}
			for key, value := range c.env {
				t.Setenv(key, value)
			}
			env, _, err := ownerSSH(context.Background(), dir, bin)
			require.NoError(t, err)
			assert.Equal(t, []string{"GIT_SSH_COMMAND=" + c.want}, env)
		})
	}
}

// A config git cannot read stops the call with git's words.
func TestExecOwnerPush_UnreadableConfig(t *testing.T) {
	noSSHSettings(t)
	bin, ok := Locate()
	require.True(t, ok)
	dir := t.TempDir()
	_, _, err := Exec(context.Background(), dir, nil, bin, "init", "-q")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".git", "config"), []byte("[core\n"), 0o644))
	_, stderr, err := ExecOwnerPush(context.Background(), dir, bin, "status")
	require.Error(t, err)
	assert.Contains(t, string(stderr), "bad config")
}
