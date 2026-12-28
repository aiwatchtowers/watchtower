package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Whatever stands at the marker's path, or keeps it from being looked at,
// counts as the marker.
func TestLocalOnlyMarker_AnythingAtItsPathHolds(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	lost := "active_workspace: acme\n"
	for name, prepare := range map[string]func(t *testing.T){
		"a folder":         func(t *testing.T) { require.NoError(t, os.Mkdir(flagConfig+markerSuffix, 0o700)) },
		"a broken symlink": func(t *testing.T) { require.NoError(t, os.Symlink("nowhere", flagConfig+markerSuffix)) },
		"lstat fails": func(t *testing.T) { // the marker's name is too long, the file's is not
			flagConfig = filepath.Join(filepath.Dir(flagConfig), strings.Repeat("c", 250))
			require.NoError(t, os.WriteFile(flagConfig, []byte(lost), 0o600))
			_, err := os.Lstat(flagConfig + markerSuffix)
			require.ErrorIs(t, err, syscall.ENAMETOOLONG)
		},
	} {
		t.Run(name, func(t *testing.T) {
			newConfigFile(t, &lost)
			assert.Empty(t, keptRawSources())
			prepare(t)
			assert.Equal(t, []string{"slack", "email", "meetings"}, keptRawSources())
		})
	}
}

func TestAILocalStatus_ASwitchThatIsNoBooleanIsDamage(t *testing.T) {
	aiLocalFixture(t, "  local_only:\n    enabled: \"\"\n    model: qwen\n    sources: [slack]\n")
	localOllama(t, "OK")
	st := aiLocalStatus(t)
	assert.Equal(t, "settings_unread", st.State)
	assert.True(t, st.Enabled)
	require.True(t, aiLocalSet(t, "--enabled=true").Saved)
	assert.Equal(t, "ready", aiLocalStatus(t).State)
}

// The screen shows what a failed write means, without a path; the cause goes
// to stderr.
func TestAILocalSet_AFailedWriteIsSaidPlainly(t *testing.T) {
	const turnOn = "Couldn't turn this on: Watchtower can't write to its settings folder."
	const save = "Couldn't save this: Watchtower can't write to its settings folder."
	const other = "Couldn't save this setting."
	readOnly := func(t *testing.T) {
		dir := filepath.Dir(flagConfig)
		require.NoError(t, os.Chmod(dir, 0o500)) // a folder nothing can be written to
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	}
	withLock := func(t *testing.T) {
		require.NoError(t, os.WriteFile(flagConfig+".lock", nil, 0o600))
		readOnly(t)
	}
	marked := func(t *testing.T) {
		markOn(t)
		withLock(t)
	}
	lockIsFolder := func(t *testing.T) { require.NoError(t, os.Mkdir(flagConfig+".lock", 0o700)) }
	unreadable := func(t *testing.T) { require.NoError(t, os.Chmod(flagConfig, 0)) }
	for name, tc := range map[string]struct {
		on      bool
		prepare func(*testing.T)
		arg     string
		want    string
	}{
		"on, no lock file":       {false, readOnly, "--enabled=true", turnOn},
		"on, no marker":          {false, withLock, "--enabled=true", turnOn},
		"on, marker there":       {false, marked, "--enabled=true", turnOn},
		"on already, no marker":  {true, withLock, "--on-battery=true", save},
		"off":                    {true, withLock, "--enabled=false", save},
		"another cause":          {true, lockIsFolder, "--on-battery=true", other},
		"the file can't be read": {true, unreadable, "--enabled=true", other},
	} {
		t.Run(name, func(t *testing.T) {
			aiLocalFixture(t, section(tc.on, "slack"))
			localOllama(t, "OK")
			tc.prepare(t)
			log, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
			require.NoError(t, err)
			defer log.Close()
			old := os.Stderr
			os.Stderr = log
			_, err = runAILocal(t, "set", tc.arg)
			os.Stderr = old
			require.EqualError(t, err, tc.want)
			cause, err := os.ReadFile(log.Name())
			require.NoError(t, err)
			assert.Contains(t, string(cause), filepath.Dir(flagConfig))
		})
	}
}
