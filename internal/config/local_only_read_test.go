package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Only a file that never had the switch on may read as "not used"; every other
// doubt is an error, and an error holds the raw text on this Mac.
func TestReadLocalOnly(t *testing.T) {
	const brokenElsewhere = "sync: [1]\n"
	_, err := LoadBytes([]byte(brokenElsewhere))
	require.Error(t, err, "the cases below need a file LoadBytes refuses")

	for _, tc := range []struct {
		name, body        string
		wasOn             bool
		enabled, said, ok bool
	}{
		{name: "on", body: markerOn, enabled: true, said: true, ok: true},
		{name: "on, was on", body: markerOn, wasOn: true, enabled: true, said: true, ok: true},
		{name: "off", body: markerOff, said: true, ok: true},
		{name: "off, was on", body: markerOff, wasOn: true, said: true, ok: true},
		{name: "no section", body: "ai: {}\n", ok: true},
		{name: "no section, was on", body: "ai: {}\n", wasOn: true},
		{name: "on without sources", body: "ai:\n  local_only:\n    enabled: true\n    model: m\n"},
		{name: "broken, never named", body: "ai: [broken\n", ok: true},
		{name: "broken, was on", body: "ai: [broken\n", wasOn: true},
		{name: "broken elsewhere, off", body: brokenElsewhere + markerOff, ok: true},
		{name: "broken elsewhere, on", body: brokenElsewhere + markerOn},
		{name: "the section itself broken", body: "ai:\n  local_only: [enabled\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ai, said, err := ReadLocalOnly(markerFile(t, tc.body), tc.wasOn)
			assert.Equal(t, tc.ok, err == nil, "%v", err)
			assert.Equal(t, tc.said, said)
			assert.Equal(t, tc.enabled, ai.LocalOnly.Enabled)
		})
	}

	missing := filepath.Join(t.TempDir(), "config.yaml")
	_, said, err := ReadLocalOnly(missing, false)
	require.NoError(t, err)
	assert.False(t, said)
	_, _, err = ReadLocalOnly(missing, true)
	require.Error(t, err, "a lost file does not turn the switch off")
}

func TestReadLocalOnlyCopy(t *testing.T) {
	assert.Nil(t, ReadLocalOnlyCopy(markerFile(t, "ai: {}\n")))
	assert.Equal(t, &LocalOnlyCopy{State: LocalOnlyOn, Sources: []string{LocalOnlySlack}, Model: "m"},
		ReadLocalOnlyCopy(markerFile(t, markerOn)))
	assert.Equal(t, LocalOnlyOff, ReadLocalOnlyCopy(markerFile(t, markerOff)).State)

	lost := markerFile(t, markerOn)
	require.NoError(t, KeepLocalOnlyMarker(lost))
	require.NoError(t, os.WriteFile(lost, []byte("ai: {}\n"), 0o600))
	assert.Equal(t, &LocalOnlyCopy{State: LocalOnlyUnread}, ReadLocalOnlyCopy(lost))
}

func TestWriteLocalOnlyCopy(t *testing.T) {
	on := &LocalOnlyCopy{State: LocalOnlyOn, Sources: []string{LocalOnlyEmail}, Model: "m"}
	unread := &LocalOnlyCopy{State: LocalOnlyUnread}
	write := func(t *testing.T, path string, c *LocalOnlyCopy, changes bool) {
		t.Helper()
		changed, err := WriteLocalOnlyCopy(path, c)
		require.NoError(t, err)
		assert.Equal(t, changes, changed)
	}

	t.Run("on, again, off", func(t *testing.T) {
		path := markerFile(t, "ai: {}\n")
		write(t, path, nil, false)
		assert.Nil(t, ReadLocalOnlyCopy(path), "silence changes nothing")
		write(t, path, on, true)
		assert.True(t, LocalOnlyMarked(path))
		assert.Equal(t, on, ReadLocalOnlyCopy(path))
		write(t, path, on, false)
		write(t, path, &LocalOnlyCopy{State: LocalOnlyOff, Sources: []string{LocalOnlyEmail, "newer"}, Model: "m"}, true)
		assert.False(t, LocalOnlyMarked(path))
		assert.Equal(t, &LocalOnlyCopy{State: LocalOnlyOff, Sources: on.Sources, Model: "m"}, ReadLocalOnlyCopy(path))
	})
	t.Run("only the marker was missing", func(t *testing.T) {
		path := markerFile(t, markerOn)
		write(t, path, &LocalOnlyCopy{State: LocalOnlyOn, Sources: []string{LocalOnlySlack}, Model: "m"}, false)
		assert.True(t, LocalOnlyMarked(path))
	})
	t.Run("unread keeps an on and takes an off away", func(t *testing.T) {
		path := markerFile(t, markerOn)
		write(t, path, unread, true)
		assert.Equal(t, LocalOnlyOn, ReadLocalOnlyCopy(path).State)
		path = markerFile(t, markerOff)
		write(t, path, unread, true)
		assert.Equal(t, unread, ReadLocalOnlyCopy(path))
	})
	t.Run("a source this version does not know", func(t *testing.T) {
		path := markerFile(t, markerOff)
		write(t, path, &LocalOnlyCopy{State: LocalOnlyOn, Sources: []string{"newer"}, Model: "m"}, true)
		assert.Equal(t, unread, ReadLocalOnlyCopy(path))
	})
}

// A host whose file could not take the "on" still says off there. It holds the
// raw text all the same until a write succeeds or the primary is gone.
func TestWriteLocalOnlyCopy_FailedOnIsHeld(t *testing.T) {
	path := markerFile(t, markerOff)
	dir := filepath.Dir(path)
	require.NoError(t, os.Chmod(dir, 0o500)) //nolint:gosec // a folder needs its x bit
	t.Cleanup(func() {
		_ = os.Chmod(dir, 0o700) //nolint:gosec // as above
		ReleaseLocalOnly(path)
	})

	_, err := WriteLocalOnlyCopy(path, &LocalOnlyCopy{State: LocalOnlyOn, Sources: []string{LocalOnlySlack}, Model: "m"})
	require.Error(t, err)
	_, _, err = ReadLocalOnly(path, false)
	require.ErrorIs(t, err, errLocalOnlyNotWritten)

	ReleaseLocalOnly(path)
	ai, said, err := ReadLocalOnly(path, false)
	require.NoError(t, err)
	assert.True(t, said)
	assert.False(t, ai.LocalOnly.Enabled, "the file decides again")
}
