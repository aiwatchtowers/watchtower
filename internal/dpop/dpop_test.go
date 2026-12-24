package dpop_test

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/dpop"
	"watchtower/internal/dpop/dpoptest"
)

func TestDPoPKeyFileCreatedPrivateAndReused(t *testing.T) {
	hub := filepath.Join(t.TempDir(), ".hub")
	s := dpop.NewSigner(hub)
	require.NoError(t, s.EnsureKey())

	path := filepath.Join(hub, dpop.KeyFileName)
	fi, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
	first, err := os.ReadFile(path)
	require.NoError(t, err)

	// A second sign-in (another signer on the same hub dir, as after a
	// restart) reuses the key instead of replacing it.
	require.NoError(t, dpop.NewSigner(hub).EnsureKey())
	second, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, first, second)

	// No temp file is left beside it (written atomically).
	entries, err := os.ReadDir(hub)
	require.NoError(t, err)
	assert.Len(t, entries, 1)

	// Proofs from both signers carry the same public key.
	p1 := proofFor(t, s)
	p2 := proofFor(t, dpop.NewSigner(hub))
	assert.Equal(t, p1.Header.JWK, p2.Header.JWK)
}

func TestDPoPKeyFileCrashBeforeRedeemReusesKey(t *testing.T) {
	// A crash after the key write and before the redeem: the next sign-in
	// finds the key on disk and keeps it.
	hub := t.TempDir()
	require.NoError(t, dpop.NewSigner(hub).EnsureKey())
	before := proofFor(t, dpop.NewSigner(hub)).Header.JWK
	require.NoError(t, dpop.NewSigner(hub).EnsureKey())
	assert.Equal(t, before, proofFor(t, dpop.NewSigner(hub)).Header.JWK)
}

func TestDPoPKeyFileCorruptIsNotReplaced(t *testing.T) {
	hub := t.TempDir()
	path := filepath.Join(hub, dpop.KeyFileName)
	require.NoError(t, os.WriteFile(path, []byte("{not json"), 0o600))
	require.Error(t, dpop.NewSigner(hub).EnsureKey())
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "{not json", string(got))
}

func TestDPoPProofWithoutKeyIsKeyLost(t *testing.T) {
	hub := t.TempDir()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { hits.Add(1) }))
	defer srv.Close()

	hc := &http.Client{Transport: dpop.NewSigner(hub).Transport(nil)}
	resp, err := hc.Post(srv.URL+"/token", "application/x-www-form-urlencoded", strings.NewReader("a=b"))
	if err == nil {
		_ = resp.Body.Close()
	}
	require.Error(t, err)
	assert.True(t, errors.Is(err, dpop.ErrKeyLost))
	assert.Contains(t, err.Error(), "sign in again on the always-on host")
	assert.Zero(t, hits.Load(), "no request leaves without a proof")
	_, statErr := os.Stat(filepath.Join(hub, dpop.KeyFileName))
	assert.True(t, os.IsNotExist(statErr), "a proof never creates a key")
}

func TestDPoPTransportProofClaims(t *testing.T) {
	hub := t.TempDir()
	s := dpop.NewSigner(hub)
	require.NoError(t, s.EnsureKey())

	var proofs []*dpoptest.Proof
	var auths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, err := dpoptest.Verify(r.Header.Get("DPoP"))
		require.NoError(t, err)
		proofs = append(proofs, p)
		auths = append(auths, r.Header.Get("Authorization"))
	}))
	defer srv.Close()

	hc := &http.Client{Transport: s.Transport(nil)}
	resp, err := hc.Post(srv.URL+"/token?x=1#frag", "application/x-www-form-urlencoded", strings.NewReader("a=b"))
	require.NoError(t, err)
	resp.Body.Close()

	req, err := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/items?q=z", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer at-1")
	resp, err = hc.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, "Bearer at-1", req.Header.Get("Authorization"), "the caller's request is not modified")

	require.Len(t, proofs, 2)
	tok, api := proofs[0], proofs[1]
	assert.Equal(t, "dpop+jwt", tok.Header.Typ)
	assert.Equal(t, "ES256", tok.Header.Alg)
	assert.Equal(t, "POST", tok.Claims.HTM)
	assert.Equal(t, srv.URL+"/token", tok.Claims.HTU)
	assert.Empty(t, tok.Claims.ATH)
	assert.Empty(t, auths[0])
	assert.InDelta(t, time.Now().Unix(), tok.Claims.IAT, 5)

	assert.Equal(t, "GET", api.Claims.HTM)
	assert.Equal(t, srv.URL+"/api/v1/items", api.Claims.HTU)
	assert.Equal(t, dpoptest.ATH("at-1"), api.Claims.ATH)
	assert.Equal(t, "DPoP at-1", auths[1])
	assert.NotEqual(t, tok.Claims.JTI, api.Claims.JTI)
	assert.NotEmpty(t, tok.Claims.JTI)
}

func TestDPoPTransportNonceRetryOnce(t *testing.T) {
	hub := t.TempDir()
	s := dpop.NewSigner(hub)
	require.NoError(t, s.EnsureKey())

	var calls []dpoptest.Claims
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, err := dpoptest.Verify(r.Header.Get("DPoP"))
		require.NoError(t, err)
		calls = append(calls, p.Claims)
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(b))
		// Always demands a nonce: the transport retries exactly once.
		w.Header().Set("DPoP-Nonce", "n-"+string(rune('0'+len(calls))))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"use_dpop_nonce"}`))
	}))
	defer srv.Close()

	hc := &http.Client{Transport: s.Transport(nil)}
	resp, err := hc.Post(srv.URL+"/token", "application/x-www-form-urlencoded", strings.NewReader("grant=x"))
	require.NoError(t, err)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
	assert.Contains(t, string(body), "use_dpop_nonce", "the second answer reaches the caller intact")

	require.Len(t, calls, 2)
	assert.Empty(t, calls[0].Nonce)
	assert.Equal(t, "n-1", calls[1].Nonce)
	assert.NotEqual(t, calls[0].JTI, calls[1].JTI)
	assert.Equal(t, []string{"grant=x", "grant=x"}, bodies, "the body is replayed on the retry")

	// The latest nonce is remembered for the next request to that server.
	resp, err = hc.Post(srv.URL+"/token", "application/x-www-form-urlencoded", strings.NewReader("grant=y"))
	require.NoError(t, err)
	resp.Body.Close()
	require.Len(t, calls, 4)
	assert.Equal(t, "n-2", calls[2].Nonce)
}

func TestDPoPTransportResourceNonceRetry(t *testing.T) {
	hub := t.TempDir()
	s := dpop.NewSigner(hub)
	require.NoError(t, s.EnsureKey())
	var nonces []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, err := dpoptest.Verify(r.Header.Get("DPoP"))
		require.NoError(t, err)
		nonces = append(nonces, p.Claims.Nonce)
		if p.Claims.Nonce == "" {
			w.Header().Set("DPoP-Nonce", "rs-1")
			w.Header().Set("WWW-Authenticate", `DPoP error="use_dpop_nonce", error_description="nonce required"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`ok`))
	}))
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/r", nil)
	req.Header.Set("Authorization", "Bearer at")
	resp, err := (&http.Client{Transport: s.Transport(nil)}).Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, []string{"", "rs-1"}, nonces)
}

func TestDPoPTransportClockSkewNamed(t *testing.T) {
	hub := t.TempDir()
	s := dpop.NewSigner(hub)
	require.NoError(t, s.EnsureKey())
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_dpop_proof","error_description":"iat out of range"}`))
	}))
	defer srv.Close()

	resp, err := (&http.Client{Transport: s.Transport(nil)}).Post(srv.URL+"/token", "application/x-www-form-urlencoded", strings.NewReader("a=b"))
	if err == nil {
		_ = resp.Body.Close()
	}
	require.Error(t, err)
	assert.True(t, errors.Is(err, dpop.ErrProofRejected))
	assert.Contains(t, err.Error(), "clock skew")
	assert.EqualValues(t, 1, hits.Load(), "a rejected proof is not retried")
}

func TestDPoPCheckTokenType(t *testing.T) {
	s := dpop.NewSigner(t.TempDir())
	require.NoError(t, s.CheckTokenType("DPoP"))
	require.NoError(t, s.CheckTokenType("dpop"))
	assert.True(t, errors.Is(s.CheckTokenType("Bearer"), dpop.ErrUnsupported))
	assert.True(t, errors.Is(s.CheckTokenType(""), dpop.ErrUnsupported))

	var mac *dpop.Signer
	require.NoError(t, mac.CheckTokenType("Bearer"), "no signer: any token kind, as on main")
	require.NoError(t, mac.EnsureKey())
	assert.Nil(t, mac.Transport(nil))
}

func proofFor(t *testing.T, s *dpop.Signer) *dpoptest.Proof {
	t.Helper()
	var got *dpoptest.Proof
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, err := dpoptest.Verify(r.Header.Get("DPoP"))
		require.NoError(t, err)
		got = p
	}))
	defer srv.Close()
	resp, err := (&http.Client{Transport: s.Transport(nil)}).Get(srv.URL)
	require.NoError(t, err)
	resp.Body.Close()
	require.NotNil(t, got)
	return got
}
