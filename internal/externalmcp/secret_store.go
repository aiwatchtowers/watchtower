// Package externalmcp stores the per-connection secret (env vars for stdio
// servers, headers for http servers) backing an owner-added Quick Connection
// in the sealed sign-in store, never in a readable column or on argv.
package externalmcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"time"

	"watchtower/internal/secretstore"
)

// OAuthGrant is the OAuth 2.1 grant behind an http connection signed in via
// `watchtower connections oauth`. The bearer header is derived from
// AccessToken at chat launch and is never persisted into Headers.
type OAuthGrant struct {
	AccessToken        string    `json:"access_token"`
	RefreshToken       string    `json:"refresh_token,omitempty"`
	ExpiresAt          time.Time `json:"expires_at"` // zero = unknown lifetime; EnsureFresh treats this as "must verify" when a refresh token is present (see mcpoauth.EnsureFresh)
	TokenEndpoint      string    `json:"token_endpoint"`
	ClientID           string    `json:"client_id"`
	ClientSecret       string    `json:"client_secret,omitempty"`
	Scope              string    `json:"scope,omitempty"`
	Resource           string    `json:"resource,omitempty"` // the MCP server URL (RFC 8707)
	RevocationEndpoint string    `json:"revocation_endpoint,omitempty"`
}

// Expiring reports whether the access token is already expired or expires
// within skew of now. A zero ExpiresAt (unknown lifetime) is treated as not
// expiring by THIS predicate — callers that need to distinguish "known
// fresh" from "unknown, must verify" (mcpoauth.EnsureFresh does) check
// ExpiresAt.IsZero() themselves rather than relying on Expiring alone.
func (g *OAuthGrant) Expiring(now time.Time, skew time.Duration) bool {
	return !g.ExpiresAt.IsZero() && !now.Add(skew).Before(g.ExpiresAt)
}

type Secret struct {
	Env     map[string]string `json:"env,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	OAuth   *OAuthGrant       `json:"oauth,omitempty"`
}

// SecretStore keeps one connection's secret; Exists, Delete, Lock and
// CheckWritable are the sign-in store's. Every chat launch is its own
// process, and two of them refreshing with the same rotating refresh token
// burn it: hold the Lock over load, refresh and save, and Load after taking
// it.
type SecretStore struct{ secretstore.Item }

func NewSecretStore(workspaceDir string, connectionID int64) *SecretStore {
	return &SecretStore{secretstore.Item{Dir: workspaceDir, Kind: secretstore.MCPSecret, AccountID: connectionID}}
}

// Load returns nil, nil when no secret is saved.
func (s *SecretStore) Load() (*Secret, error) {
	data, err := s.Item.Load()
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var sec Secret
	if err := json.Unmarshal(data, &sec); err != nil {
		return nil, fmt.Errorf("parsing mcp secret: %w", err)
	}
	return &sec, nil
}

// Save has committed sec when it returns nil, and leaves the previous secret
// as it was when it fails: load-bearing for a just-rotated OAuth token, where
// a half-done write would burn both the old and the new refresh token.
func (s *SecretStore) Save(sec *Secret) error {
	data, err := json.MarshalIndent(sec, "", "  ")
	if err != nil {
		return fmt.Errorf("marshaling mcp secret: %w", err)
	}
	return s.Item.Save(data)
}
