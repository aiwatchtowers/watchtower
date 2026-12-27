package linear

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"watchtower/internal/secretstore"
)

// Token is a Linear OAuth2 token response plus its computed expiry.
type Token struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int    `json:"expires_in"`
	Scope        string `json:"scope"`
	Expiry       string `json:"expiry,omitempty"` // RFC 3339, calculated from ExpiresIn
}

// TokenTypeAPIKey marks a personal API key stored in place of an OAuth token.
const TokenTypeAPIKey = "api_key"

// APIKeyToken wraps a personal API key: no refresh token, no expiry.
func APIKeyToken(key string) *Token {
	return &Token{AccessToken: strings.TrimSpace(key), TokenType: TokenTypeAPIKey}
}

// IsAPIKey reports whether the token is a personal API key.
func (t *Token) IsAPIKey() bool {
	return t.TokenType == TokenTypeAPIKey
}

// IsExpired reports whether the token has expired or will within 60 seconds.
// An empty or unparseable Expiry counts as expired.
func (t *Token) IsExpired() bool {
	if t.Expiry == "" {
		return true
	}
	exp, err := time.Parse(time.RFC3339, t.Expiry)
	if err != nil {
		return true
	}
	return time.Now().After(exp.Add(-60 * time.Second))
}

// TokenStore keeps one Linear account's token; Exists, Delete and
// CheckWritable are the sign-in store's. Its Lock serializes this account's
// load→refresh→save across processes: Linear rotates the refresh token on
// every refresh, so two concurrent refreshes would make the loser's
// invalid_grant read as a revoked account.
type TokenStore struct{ secretstore.Item }

// NewTokenStore creates a TokenStore for one Linear account in the given
// workspace directory.
func NewTokenStore(workspaceDir string, accountID int64) *TokenStore {
	return &TokenStore{secretstore.Item{Dir: workspaceDir, Kind: secretstore.LinearToken, AccountID: accountID}}
}

// Load returns an fs.ErrNotExist error when no token is saved.
func (s *TokenStore) Load() (*Token, error) {
	data, err := s.Item.Load()
	if err != nil {
		return nil, err
	}
	var token Token
	if err := json.Unmarshal(data, &token); err != nil {
		return nil, fmt.Errorf("parsing token: %w", err)
	}
	return &token, nil
}

// Save replaces the token; a reader without the lock sees the old one or the
// new one, never a mix.
func (s *TokenStore) Save(token *Token) error {
	data, err := json.MarshalIndent(token, "", "  ")
	if err != nil {
		return fmt.Errorf("marshaling token: %w", err)
	}
	return s.Item.Save(data)
}
