package dpop

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDPoPKeyCreateNeverReplaces: a key file another process created
// between our check and our write is kept (the second write loses), so a
// grant bound to the first key is never orphaned.
func TestDPoPKeyCreateNeverReplaces(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, KeyFileName)
	require.NoError(t, createKeyFile(path, []byte("first")))
	require.NoError(t, createKeyFile(path, []byte("second")))
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "first", string(got))
	fi, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
	left, err := filepath.Glob(filepath.Join(dir, ".dpop-key-*"))
	require.NoError(t, err)
	assert.Empty(t, left, "no temporary file stays")
}

// TestDPoPPeekErrorNeedsTheWholeShape: a 400 body with a known error but a
// non-string description is not the OAuth error shape; it is passed on as
// is (no retry, no ErrProofRejected), and the body stays readable.
func TestDPoPPeekErrorNeedsTheWholeShape(t *testing.T) {
	body := `{"error":"use_dpop_nonce","error_description":42}`
	resp := &http.Response{StatusCode: http.StatusBadRequest, Body: io.NopCloser(strings.NewReader(body))}
	code, _, err := peekError(resp)
	require.NoError(t, err)
	assert.Empty(t, code)
	rest, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, body, string(rest))

	resp = &http.Response{StatusCode: http.StatusBadRequest, Body: io.NopCloser(strings.NewReader(`{"error":"use_dpop_nonce"}`))}
	code, _, err = peekError(resp)
	require.NoError(t, err)
	assert.Equal(t, "use_dpop_nonce", code)
}
