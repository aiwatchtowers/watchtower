package purge

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"watchtower/internal/fsutil"
	"watchtower/internal/secretstore"
	"watchtower/internal/secretstore/secretstoretest"
)

// putHook runs before once, ahead of the first save.
type putHook struct {
	secretstore.Backend
	before func()
}

func (h *putHook) Put(dir string, k secretstore.Kind, id int64, value []byte, at time.Time) (bool, error) {
	if before := h.before; before != nil {
		h.before = nil
		before()
	}
	return h.Backend.Put(dir, k, id, value, at)
}

// PURGE-02: a purge during the move of a client record's old file leaves
// neither the row nor the file, because the move holds the account's lock.
func TestDeleteTokensDuringTheMoveOfAClientFile(t *testing.T) {
	for _, tc := range []struct {
		source        string
		token, client secretstore.Kind
	}{
		{"google", secretstore.GoogleToken, secretstore.GoogleCredentials},
		{"jira", secretstore.JiraToken, secretstore.JiraClient},
		{"linear", secretstore.LinearToken, secretstore.LinearClient},
	} {
		t.Run(tc.source, func(t *testing.T) {
			hook := &putHook{Backend: secretstoretest.Install(t)}
			previous := secretstore.SetBackend(hook)
			t.Cleanup(func() { secretstore.SetBackend(previous) })

			client := secretstore.Item{Dir: t.TempDir(), Kind: tc.client, AccountID: 7}
			file := filepath.Join(client.Dir, tc.client.FileName(7))
			if err := os.WriteFile(file, []byte(`{"client_id":"acme"}`), 0o600); err != nil {
				t.Fatal(err)
			}
			purged := make(chan error, 1)
			purge := func() { purged <- deleteTokens(t.Context(), client.Dir, tc.source, 7) }
			hook.before = func() {
				// Free, the purge goes through before the save; held, it
				// waits for the move.
				unlock, free, err := fsutil.TryLockFile(filepath.Join(client.Dir, tc.token.FileName(7)+".lock"))
				if err != nil {
					t.Error(err)
				}
				if !free {
					go purge()
					return
				}
				unlock()
				purge()
			}
			if _, err := client.Load(); err != nil {
				t.Fatal(err)
			}
			if err := <-purged; err != nil {
				t.Fatal(err)
			}
			if secretstoretest.Has(t, client) {
				t.Fatal("the client record is back after the purge")
			}
			secretstoretest.NoFiles(t, client.Dir)
		})
	}
}
