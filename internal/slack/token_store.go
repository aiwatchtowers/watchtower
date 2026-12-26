package slack

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"time"

	"watchtower/internal/secretstore"
)

type Token struct {
	AccessToken string `json:"access_token"`
	TeamID      string `json:"team_id"`
	TeamName    string `json:"team_name"`
	UserID      string `json:"user_id"`
	// Scope is the comma-separated user scopes Slack granted (authed_user.scope).
	// Empty on a token saved before scopes were recorded: unknown, not none.
	Scope string `json:"scope,omitempty"`
	// RefreshToken, ExpiresAt and RefreshExpiresAt are set only for a token
	// with rotation; a token without them (the retired shared app, a company
	// app without rotation, tokens saved earlier) is used as is.
	RefreshToken     string    `json:"refresh_token,omitempty"`
	ExpiresAt        time.Time `json:"expires_at,omitzero"`
	RefreshExpiresAt time.Time `json:"refresh_expires_at,omitzero"`
	// RefreshedAt is when slackauth last refreshed the token (zero: never);
	// a refresh that left an expiry inside its window is not repeated.
	RefreshedAt time.Time `json:"refreshed_at,omitzero"`
	// ClientID and AppID name the Slack app the token was issued through.
	// When they differ from the account row, the token is the truth (A6);
	// empty on tokens saved before they were recorded.
	ClientID string `json:"client_id,omitempty"`
	AppID    string `json:"app_id,omitempty"`
}

// SendScope is the user scope chat.postMessage needs.
const SendScope = "chat:write"

// HasScope reports whether the token's recorded grant includes scope. A token
// without a recorded grant answers false — callers that must still try such a
// token (it may predate recording) check Scope == "" themselves.
func (t *Token) HasScope(scope string) bool {
	if t == nil {
		return false
	}
	for s := range strings.SplitSeq(t.Scope, ",") {
		if strings.TrimSpace(s) == scope {
			return true
		}
	}
	return false
}

// TokenStore keeps one Slack account's token; Exists, Delete, Lock and
// CheckWritable are the sign-in store's. Every save and every refresh holds
// the Lock, and a waiter loads again after taking it.
type TokenStore struct{ secretstore.Item }

func NewTokenStore(workspaceDir string, accountID int64) *TokenStore {
	return &TokenStore{secretstore.Item{Dir: workspaceDir, Kind: secretstore.SlackToken, AccountID: accountID}}
}

// Load returns nil, nil when no token is saved.
func (s *TokenStore) Load() (*Token, error) {
	data, err := s.Item.Load()
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var token Token
	if err := json.Unmarshal(data, &token); err != nil {
		return nil, fmt.Errorf("parsing slack token: %w", err)
	}
	return &token, nil
}

func (s *TokenStore) Save(t *Token) error {
	data, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return fmt.Errorf("marshaling slack token: %w", err)
	}
	return s.Item.Save(data)
}
