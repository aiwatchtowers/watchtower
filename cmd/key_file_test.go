package cmd

import (
	"bytes"
	"context"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/dbkey"
	"watchtower/internal/secretstore"
)

// keyFileWorkspace is a workspace on a dbkey.dev key with a sealed sign-in,
// its database encrypted or plaintext. The installed store has nothing cached.
func keyFileWorkspace(t *testing.T, encrypted bool) keyWorkspace {
	t.Helper()
	w := newKeyWorkspace(t)
	if encrypted {
		w.writeEncrypted(t, devKeyStore(), "watchtower.db")
	} else {
		withTestKeyStore(t, nil)
		w.writePlaintext(t)
		key, err := devKeyStore().ForNew(w.dir)
		require.NoError(t, err)
		clear(key)
	}
	withTestKeyStore(t, devKeyStore())
	w.saveSecret(t, keySecretValue)
	withTestKeyStore(t, devKeyStore())
	return w
}

func (w keyWorkspace) chmodKeyFile(t *testing.T, mode os.FileMode) {
	t.Helper()
	require.NoError(t, os.Chmod(filepath.Join(w.dir, dbkey.DevKeyFile), mode))
}

// F35: the daemon starts neither without its sign-ins nor waits in silence
// for an exposed key file: it says why and exits 1, so the service starts it
// again, and the start after the chmod works.
func TestDaemonOpenRetriesAnExposedKeyFile(t *testing.T) {
	for name, encrypted := range map[string]bool{"encrypted": true, "plaintext": false} {
		t.Run(name, func(t *testing.T) {
			setDaemonGOOS(t, "darwin") // Linux encrypts the plaintext one once the file is private
			w := keyFileWorkspace(t, encrypted)
			setDaemonKeyRetry(t, time.Hour) // a wait would hang the test
			w.chmodKeyFile(t, 0o644)

			var buf bytes.Buffer
			logger := log.New(&buf, "", 0)
			database, err := openDaemonDatabase(context.Background(), w.dbPath, logger)
			require.ErrorIs(t, err, dbkey.ErrKeyFileExposed)
			assert.Nil(t, database)
			// SQLite removes the WAL with the last open handle.
			assert.NoFileExists(t, w.dbPath+"-wal")
			assert.NoFileExists(t, w.dbPath+"-shm")
			assert.Empty(t, buf.String(), "no waiting line")

			require.ErrorIs(t, daemonOpenFailed(logger, err), dbkey.ErrKeyFileExposed, "exit 1")
			assert.Equal(t, keySentenceKeyFileExposed+"\n", buf.String(), "the sentence once, no stop hint")
			_, err = w.secret()
			require.ErrorIs(t, err, secretstore.ErrUnavailable)
			require.NotErrorIs(t, err, secretstore.ErrSignInAgain)

			w.chmodKeyFile(t, 0o600)
			database, err = openDaemonDatabase(context.Background(), w.dbPath, logger)
			require.NoError(t, err)
			defer database.Close()
			assert.Equal(t, encrypted, database.Keyed())
			got, err := w.secret()
			require.NoError(t, err)
			assert.Equal(t, keySecretValue, got)
		})
	}
}

// The status text says what to do about an exposed key file; the JSON state
// stays "error".
func TestDBKeyStatus_ExposedKeyFile(t *testing.T) {
	w := keyFileWorkspace(t, true)
	w.chmodKeyFile(t, 0o644)

	text := runDBKeyStatusCLI(t, false)
	assert.Contains(t, text, "Keychain: "+keySentenceKeyFileExposed+"\n")
	assert.NotContains(t, text, "Keychain: error")

	sc := sidecarOf(t, w)
	assert.Equal(t, `{"kind":"dev","key_id":"`+sc.KeyID+`","created_at":"`+sc.CreatedAt+`",`+
		`"files":{"agentlog.db":"absent","watchtower.db":"encrypted"},"keychain":"error","other_keys":[],`+
		`"recovery":"absent","recovery_created_at":"","restored_at":""}`+"\n", runDBKeyStatusCLI(t, true))
}

// F32: an encrypted workspace whose disk keeps no file permissions: chmod
// changes nothing there, so the sentence names the way out, which works.
func TestEncryptedDatabaseOnADiskWithoutPermissions(t *testing.T) {
	w := keyFileWorkspace(t, true)
	w.chmodKeyFile(t, 0o777) // what such a disk shows for every file

	_, err := db.Open(w.dbPath)
	require.ErrorIs(t, err, dbkey.ErrKeyFileExposed)
	msg, ok := explainKeyError(err)
	require.True(t, ok)
	assert.Contains(t, msg, "move the workspace folder to one that does")

	moved := t.TempDir()
	for _, name := range []string{"watchtower.db", dbkey.SidecarFile, dbkey.DevKeyFile} {
		data, err := os.ReadFile(filepath.Join(w.dir, name))
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(moved, name), data, 0o600))
	}
	database, err := db.Open(filepath.Join(moved, "watchtower.db"))
	require.NoError(t, err)
	defer database.Close()
	assert.True(t, database.Keyed())
}

// F30: Linux has no other kind of key, so the line says what to do with the
// file; on a Mac it is a development build's.
func TestDatabaseLine_DevKey(t *testing.T) {
	r := dbKeyReport{status: dbkey.Status{Kind: string(dbkey.KindDev)},
		files: map[string]string{"watchtower.db": "encrypted"}}
	assert.Equal(t, "encrypted, key in the file dbkey.dev (keep it and dbkey.json with every backup of the database)", r.databaseLine("linux"))
	assert.Equal(t, "encrypted, development key (not bound to this Mac)", r.databaseLine("darwin"))
}

// devKeyLine is this platform's line for a database on a dbkey.dev key.
func devKeyLine() string {
	if runtime.GOOS == "darwin" {
		return "encrypted, development key (not bound to this Mac)"
	}
	return "encrypted, key in the file dbkey.dev (keep it and dbkey.json with every backup of the database)"
}
