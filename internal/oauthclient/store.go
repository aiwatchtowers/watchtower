// Package oauthclient keeps one account's own OAuth client: the client an
// account added from a company bundle signed in with, so its refresh still
// finds that client when the bundle is gone. Written when an account is added
// from a bundle; token refresh never writes it.
package oauthclient

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"

	"watchtower/internal/secretstore"
)

// Client is one OAuth client. TenantID is Microsoft's only.
type Client struct {
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret,omitempty"`
	TenantID     string `json:"tenant_id,omitempty"`
}

// Store keeps one account's client; Delete is the sign-in store's.
type Store struct{ secretstore.Item }

// NewStore returns the client store of vendor's account accountID.
func NewStore(workspaceDir, vendor string, accountID int64) Store {
	return Store{secretstore.Item{Dir: workspaceDir, Kind: secretstore.Kind(vendor + "_client"), AccountID: accountID}}
}

// Load reads the client; none saved is (Client{}, false, nil). A value that
// does not decode, has unknown fields or no client id is an error.
func (s Store) Load() (Client, bool, error) {
	raw, err := s.Item.Load()
	if errors.Is(err, fs.ErrNotExist) {
		return Client{}, false, nil
	}
	if err != nil {
		return Client{}, false, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var c Client
	if err := dec.Decode(&c); err != nil {
		return Client{}, false, fmt.Errorf("parsing the %s of account %d: %w", s.Kind, s.AccountID, err)
	}
	if c.ClientID == "" {
		return Client{}, false, fmt.Errorf("the %s of account %d has no client id", s.Kind, s.AccountID)
	}
	return c, true, nil
}

// Save replaces the client.
func (s Store) Save(c Client) error {
	if c.ClientID == "" {
		return errors.New("oauth client without a client id")
	}
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return s.Item.Save(data)
}
