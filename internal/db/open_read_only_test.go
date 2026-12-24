package db

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// OpenReadOnly writes nothing to the file: no row, and no pager-level
// pragma such as journal_mode, which query_only alone lets through.
func TestOpenReadOnly_WritesNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "watchtower.db")
	d, err := Open(path)
	require.NoError(t, err)
	require.NoError(t, d.Close())
	header := func() []byte {
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		return data[18:20]
	}
	require.Equal(t, []byte{2, 2}, header(), "WAL")

	ro, err := OpenReadOnly(path, time.Second)
	require.NoError(t, err)
	defer ro.Close()
	_, err = ro.Exec(`CREATE TABLE zz (a)`)
	assert.ErrorContains(t, err, "readonly database")
	_, _ = ro.Exec(`PRAGMA journal_mode=DELETE`)
	assert.Equal(t, []byte{2, 2}, header(), "journal_mode is unchanged")
	var n int
	require.NoError(t, ro.QueryRow(`SELECT count(*) FROM sqlite_schema WHERE name = 'messages'`).Scan(&n))
	assert.Equal(t, 1, n)
}

func TestOpenReadOnly_NeverCreates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "none.db")
	_, err := OpenReadOnly(path, time.Second)
	require.Error(t, err)
	_, err = os.Stat(path)
	assert.ErrorIs(t, err, os.ErrNotExist)
}
