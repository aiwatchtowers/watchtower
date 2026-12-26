package gmail

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/dpop"
	"watchtower/internal/dpop/dpoptest"
)

func useFakeGoogle(t *testing.T, g *dpoptest.Google) {
	t.Helper()
	prevAPI, prevTok := gmailAPIBase, googleTokenEndpoint
	gmailAPIBase, googleTokenEndpoint = g.URL+"/gmail/v1", g.TokenURL()
	t.Cleanup(func() { gmailAPIBase, googleTokenEndpoint = prevAPI, prevTok })
}

// The calendar package carries the full DPoP suite; gmail's near-copy of the
// token code is checked for the same wiring.
func TestGmailDPoPProofOnRedeemRefreshAndAPI(t *testing.T) {
	g := dpoptest.NewGoogle(t)
	g.RequireNonce = true
	g.Scope = ScopeGmailReadonly
	useFakeGoogle(t, g)
	cfg := GoogleOAuthConfig{ClientID: "cid", ClientSecret: "secret", DPoP: dpop.NewSigner(t.TempDir())}
	ctx := context.Background()

	tok, err := Complete(ctx, cfg, "code-1", "http://127.0.0.1/cb", "verifier")
	require.NoError(t, err)
	c, err := NewClient(ctx, tok.RefreshToken, cfg)
	require.NoError(t, err)
	_, err = c.doGet(ctx, "/users/me/profile", nil)
	require.NoError(t, err)

	reqs := g.Requests()
	require.Len(t, reqs, 4)
	for i, r := range reqs {
		require.NoError(t, r.ProofErr, "request %d", i)
		require.NotNil(t, r.Proof, "request %d", i)
	}
	assert.Equal(t, "nonce-1", reqs[1].Proof.Claims.Nonce, "nonce retry on the redeem")
	assert.Equal(t, "refresh_token", reqs[2].Grant)
	assert.Equal(t, g.TokenURL(), reqs[2].Proof.Claims.HTU)
	assert.Equal(t, "DPoP at-2", reqs[3].Authorization)
	assert.Equal(t, dpoptest.ATH("at-2"), reqs[3].Proof.Claims.ATH)
	assert.Equal(t, g.URL+"/gmail/v1/users/me/profile", reqs[3].Proof.Claims.HTU)
}

func TestGmailDPoPRefusesBearerToken(t *testing.T) {
	g := dpoptest.NewGoogle(t)
	g.TokenType = "Bearer"
	useFakeGoogle(t, g)
	cfg := GoogleOAuthConfig{ClientID: "cid", ClientSecret: "secret", DPoP: dpop.NewSigner(t.TempDir())}
	tok, err := Complete(context.Background(), cfg, "code-1", "http://127.0.0.1/cb", "verifier")
	assert.True(t, errors.Is(err, dpop.ErrUnsupported), "got %v", err)
	assert.Nil(t, tok)
}

func TestGmailDPoPKeyLostAsksSignIn(t *testing.T) {
	g := dpoptest.NewGoogle(t)
	useFakeGoogle(t, g)
	hub := t.TempDir()
	cfg := GoogleOAuthConfig{ClientID: "cid", ClientSecret: "secret", DPoP: dpop.NewSigner(hub)}
	require.NoError(t, os.WriteFile(filepath.Join(hub, dpop.KeyFileName), []byte("garbage"), 0o600))

	_, err := NewClient(context.Background(), "rt", cfg)
	assert.True(t, errors.Is(err, dpop.ErrKeyLost), "got %v", err)
	assert.Empty(t, g.Requests())
}

func TestGmailNoDPoPOnMac(t *testing.T) {
	g := dpoptest.NewGoogle(t)
	g.TokenType = "Bearer"
	useFakeGoogle(t, g)
	cfg := GoogleOAuthConfig{ClientID: "cid", ClientSecret: "secret"}
	ctx := context.Background()
	tok, err := Complete(ctx, cfg, "code-1", "http://127.0.0.1/cb", "verifier")
	require.NoError(t, err)
	c, err := NewClient(ctx, tok.RefreshToken, cfg)
	require.NoError(t, err)
	_, err = c.doGet(ctx, "/users/me/profile", nil)
	require.NoError(t, err)
	reqs := g.Requests()
	require.Len(t, reqs, 3)
	for _, r := range reqs {
		assert.Empty(t, r.DPoP)
	}
	assert.Equal(t, "Bearer at-2", reqs[2].Authorization)
}
