package calendar

import (
	"encoding/json"
	"fmt"

	"watchtower/internal/secretstore"
)

// Credentials holds the OAuth2 client credentials for Google API access.
type Credentials struct {
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
}

// CredentialStore keeps one account's OAuth client, whose secret is not
// public; Exists and Delete are the sign-in store's. The lock that covers it
// is the account's TokenStore.Lock, not its own.
type CredentialStore struct{ secretstore.Item }

// NewCredentialStore creates a CredentialStore for the given workspace directory and account ID.
func NewCredentialStore(workspaceDir string, accountID int64) *CredentialStore {
	return &CredentialStore{secretstore.Item{Dir: workspaceDir, Kind: secretstore.GoogleCredentials, AccountID: accountID}}
}

// Load returns an fs.ErrNotExist error when nothing is saved.
func (s *CredentialStore) Load() (*Credentials, error) {
	data, err := s.Item.Load()
	if err != nil {
		return nil, err
	}
	var creds Credentials
	if err := json.Unmarshal(data, &creds); err != nil {
		return nil, fmt.Errorf("parsing credentials: %w", err)
	}
	return &creds, nil
}

// Save replaces the credentials.
func (s *CredentialStore) Save(creds *Credentials) error {
	data, err := json.MarshalIndent(creds, "", "  ")
	if err != nil {
		return fmt.Errorf("marshaling credentials: %w", err)
	}
	return s.Item.Save(data)
}
