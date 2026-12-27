package imap

import (
	"encoding/json"
	"fmt"

	"watchtower/internal/secretstore"
)

// Credentials is the persisted secret for one email_accounts row: a password
// for provider='imap', or an OAuth2 refresh token for provider='outlook'.
// Only one of Password/RefreshToken is set, matching the account's provider.
type Credentials struct {
	Password     string `json:"password,omitempty"`
	RefreshToken string `json:"refresh_token,omitempty"`
}

// CredentialStore keeps one account's credentials; Exists, Delete, Lock and
// CheckWritable are the sign-in store's.
type CredentialStore struct{ secretstore.Item }

// NewCredentialStore creates a CredentialStore for the given workspace directory and account ID.
func NewCredentialStore(workspaceDir string, accountID int64) *CredentialStore {
	return &CredentialStore{secretstore.Item{Dir: workspaceDir, Kind: secretstore.IMAPCredentials, AccountID: accountID}}
}

// Load returns an fs.ErrNotExist error when nothing is saved.
func (s *CredentialStore) Load() (*Credentials, error) {
	data, err := s.Item.Load()
	if err != nil {
		return nil, err
	}
	var creds Credentials
	if err := json.Unmarshal(data, &creds); err != nil {
		return nil, fmt.Errorf("parsing imap credentials: %w", err)
	}
	return &creds, nil
}

// Save replaces the credentials.
func (s *CredentialStore) Save(creds *Credentials) error {
	data, err := json.MarshalIndent(creds, "", "  ")
	if err != nil {
		return fmt.Errorf("marshaling imap credentials: %w", err)
	}
	return s.Item.Save(data)
}
