package calendar

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/dpop"
	"watchtower/internal/dpop/dpoptest"
)

// useFakeGoogle points the token endpoint and the API at g for one test.
func useFakeGoogle(t *testing.T, g *dpoptest.Google) {
	t.Helper()
	prevAPI, prevTok := calendarAPIBase, googleTokenEndpoint
	calendarAPIBase, googleTokenEndpoint = g.URL+"/calendar/v3", g.TokenURL()
	t.Cleanup(func() { calendarAPIBase, googleTokenEndpoint = prevAPI, prevTok })
}

func TestGoogleDPoPProofOnRedeemAndRefresh(t *testing.T) {
	g := dpoptest.NewGoogle(t)
	g.RequireNonce = true
	useFakeGoogle(t, g)
	hub := filepath.Join(t.TempDir(), ".hub")
	cfg := GoogleOAuthConfig{ClientID: "cid", ClientSecret: "secret", DPoP: dpop.NewSigner(hub)}
	ctx := context.Background()

	tok, err := Complete(ctx, cfg, "code-1", "http://127.0.0.1/cb", "verifier")
	require.NoError(t, err)
	assert.Equal(t, "DPoP", tok.TokenType)
	fi, err := os.Stat(filepath.Join(hub, dpop.KeyFileName))
	require.NoError(t, err, "the sign-in created the key")
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())

	c, err := NewClient(ctx, tok.RefreshToken, cfg)
	require.NoError(t, err)
	_, err = c.doGet(ctx, "/users/me/calendarList", nil)
	require.NoError(t, err)

	reqs := g.Requests()
	// redeem: nonce demanded, retried once; refresh: the nonce is reused;
	// the API call carries its own proof.
	require.Len(t, reqs, 4)
	grants := []string{reqs[0].Grant, reqs[1].Grant, reqs[2].Grant}
	assert.Equal(t, []string{"authorization_code", "authorization_code", "refresh_token"}, grants)
	jtis := map[string]bool{}
	var jwk map[string]string
	for i, r := range reqs {
		require.NoError(t, r.ProofErr, "request %d", i)
		require.NotNil(t, r.Proof, "request %d carries a DPoP proof", i)
		assert.Equal(t, "dpop+jwt", r.Proof.Header.Typ)
		assert.Equal(t, "ES256", r.Proof.Header.Alg)
		assert.InDelta(t, time.Now().Unix(), r.Proof.Claims.IAT, 5)
		assert.False(t, jtis[r.Proof.Claims.JTI], "fresh jti each proof")
		jtis[r.Proof.Claims.JTI] = true
		if jwk == nil {
			jwk = r.Proof.Header.JWK
		}
		assert.Equal(t, jwk, r.Proof.Header.JWK, "one key for redeem, refresh and API")
	}
	for _, r := range reqs[:3] {
		assert.Equal(t, "POST", r.Proof.Claims.HTM)
		assert.Equal(t, g.TokenURL(), r.Proof.Claims.HTU)
		assert.Empty(t, r.Proof.Claims.ATH)
	}
	assert.Empty(t, reqs[0].Proof.Claims.Nonce)
	assert.Equal(t, "nonce-1", reqs[1].Proof.Claims.Nonce)
	assert.Equal(t, "nonce-1", reqs[2].Proof.Claims.Nonce)

	api := reqs[3]
	assert.Equal(t, "GET", api.Proof.Claims.HTM)
	assert.Equal(t, g.URL+"/calendar/v3/users/me/calendarList", api.Proof.Claims.HTU)
	assert.Equal(t, "DPoP at-2", api.Authorization)
	assert.Equal(t, dpoptest.ATH("at-2"), api.Proof.Claims.ATH)
}

func TestGoogleDPoPRefusesBearerToken(t *testing.T) {
	g := dpoptest.NewGoogle(t)
	g.TokenType = "Bearer"
	useFakeGoogle(t, g)
	cfg := GoogleOAuthConfig{ClientID: "cid", ClientSecret: "secret", DPoP: dpop.NewSigner(t.TempDir())}

	tok, err := Complete(context.Background(), cfg, "code-1", "http://127.0.0.1/cb", "verifier")
	require.Error(t, err)
	assert.True(t, errors.Is(err, dpop.ErrUnsupported), "got %v", err)
	assert.Nil(t, tok, "a bearer token is never handed on to be stored")
}

func TestGoogleDPoPKeyLostAsksSignIn(t *testing.T) {
	g := dpoptest.NewGoogle(t)
	useFakeGoogle(t, g)
	hub := t.TempDir()
	cfg := GoogleOAuthConfig{ClientID: "cid", ClientSecret: "secret", DPoP: dpop.NewSigner(hub)}
	ctx := context.Background()
	tok, err := Complete(ctx, cfg, "code-1", "http://127.0.0.1/cb", "verifier")
	require.NoError(t, err)

	keyPath := filepath.Join(hub, dpop.KeyFileName)
	require.NoError(t, os.Remove(keyPath))
	before := len(g.Requests())

	_, err = NewClient(ctx, tok.RefreshToken, cfg)
	require.Error(t, err)
	assert.True(t, errors.Is(err, dpop.ErrKeyLost), "got %v", err)
	assert.Contains(t, err.Error(), "sign in again on the always-on host")
	assert.Len(t, g.Requests(), before, "no unsigned refresh is sent, nothing retried")
	_, statErr := os.Stat(keyPath)
	assert.True(t, os.IsNotExist(statErr), "a refresh never creates a key")
}

func TestGoogleNoDPoPOnMac(t *testing.T) {
	g := dpoptest.NewGoogle(t)
	g.TokenType = "Bearer"
	g.RequireNonce = true // ignored for unsigned requests, as a server would
	useFakeGoogle(t, g)
	cfg := GoogleOAuthConfig{ClientID: "cid", ClientSecret: "secret"}
	ctx := context.Background()

	tok, err := Complete(ctx, cfg, "code-1", "http://127.0.0.1/cb", "verifier")
	require.NoError(t, err)
	assert.Equal(t, "Bearer", tok.TokenType)
	c, err := NewClient(ctx, tok.RefreshToken, cfg)
	require.NoError(t, err)
	_, err = c.doGet(ctx, "/users/me/calendarList", nil)
	require.NoError(t, err)

	reqs := g.Requests()
	require.Len(t, reqs, 3)
	for _, r := range reqs {
		assert.Empty(t, r.DPoP, "no proof on the Mac")
	}
	assert.Equal(t, "Bearer at-2", reqs[2].Authorization)
}
