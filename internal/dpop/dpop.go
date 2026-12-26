// Package dpop binds OAuth tokens to a key the host holds (RFC 9449,
// "Demonstrating Proof of Possession"). The always-on host signs every
// Google token request and API call with an ES256 key kept 0600 in its hub
// directory, so a refresh or access token copied off the host is useless
// without that key.
//
// A nil *Signer is the Mac: every method is a no-op there, and callers keep
// main's bearer behaviour by leaving the signer unset.
//
// Nothing here logs: a proof, a token, a nonce or the key never leaves the
// process except in the request it signs.
package dpop

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"watchtower/internal/fsutil"
)

// KeyFileName is the key file's name inside the hub directory.
const KeyFileName = "dpop_google.json"

var (
	// ErrKeyLost: the key file is missing or unreadable when a token is
	// refreshed or used. Every token bound to it is dead; only a new
	// sign-in (which creates a key) recovers. Never retried.
	ErrKeyLost = errors.New("the DPoP key of this host is lost or unreadable — sign in again on the always-on host")
	// ErrUnsupported: the token endpoint answered a token that is not
	// DPoP-bound (token_type other than DPoP). The token is not kept.
	ErrUnsupported = errors.New("dpop_unsupported: the provider did not bind the token to this host's DPoP key")
	// ErrProofRejected: the server refused a proof (invalid_dpop_proof).
	// With a valid key the cause is the host clock outside the server's
	// iat window.
	ErrProofRejected = errors.New("the provider rejected the DPoP proof (invalid_dpop_proof) — likely clock skew: check that the always-on host's clock is synchronised")
)

var b64 = base64.RawURLEncoding

// keyMu serialises EnsureKey in this process, so two sign-ins at once do
// not each write a different key.
var keyMu sync.Mutex

// Signer signs DPoP proofs with the key in <hubDir>/dpop_google.json.
// Safe for concurrent use; one signer may serve several clients.
type Signer struct {
	path string

	mu     sync.Mutex
	nonces map[string]string // origin → latest DPoP-Nonce
}

// NewSigner returns a signer for the key in hubDir. It does no I/O: the key
// is created only by EnsureKey (sign-in) and read for each proof.
func NewSigner(hubDir string) *Signer {
	return &Signer{
		path:   filepath.Join(hubDir, KeyFileName),
		nonces: map[string]string{},
	}
}

// keyFile is the on-disk form: a private EC JWK.
type keyFile struct {
	Kty string `json:"kty"`
	Crv string `json:"crv"`
	D   string `json:"d"`
}

// EnsureKey loads the key, creating it when the file does not exist. Only a
// sign-in calls it, before the code redeem: the key is written atomically
// first, so a crash between the write and the redeem leaves a key the next
// sign-in reuses. An existing file that cannot be read is an error, never
// replaced: other accounts' tokens may be bound to it.
func (s *Signer) EnsureKey() error {
	if s == nil {
		return nil
	}
	keyMu.Lock()
	defer keyMu.Unlock()
	_, err := s.readKey()
	if err == nil {
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("dpop key file %s is unreadable (not replaced; remove it and sign every Google account in again): %w", KeyFileName, err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return fmt.Errorf("generating dpop key: %w", err)
	}
	d, err := key.Bytes()
	if err != nil {
		return fmt.Errorf("encoding dpop key: %w", err)
	}
	data, err := json.Marshal(keyFile{Kty: "EC", Crv: "P-256", D: b64.EncodeToString(d)})
	if err != nil {
		return fmt.Errorf("encoding dpop key file: %w", err)
	}
	if err := fsutil.MakePrivateDir(filepath.Dir(s.path)); err != nil {
		return fmt.Errorf("creating hub directory: %w", err)
	}
	return createKeyFile(s.path, data)
}

// createKeyFile writes the key only when no file exists: the bytes go to a
// temporary file first, which is then hard-linked to the key's name, and a
// link fails when the name exists. Two processes signing in at once (keyMu
// is per process) both draw a key; the first link wins and the other's
// key, never used, is dropped, so a grant bound to the winner's key is
// never orphaned by a second write.
func createKeyFile(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".dpop-key-*")
	if err != nil {
		return fmt.Errorf("writing dpop key: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	err = tmp.Chmod(0o600)
	if err == nil {
		_, err = tmp.Write(data)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("writing dpop key: %w", err)
	}
	if err := os.Link(tmp.Name(), path); err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("writing dpop key: %w", err)
	}
	return nil
}

// readKey reads and parses the key file.
func (s *Signer) readKey() (*ecdsa.PrivateKey, error) {
	data, err := os.ReadFile(s.path)
	if err != nil {
		return nil, err
	}
	var kf keyFile
	if err := json.Unmarshal(data, &kf); err != nil {
		return nil, fmt.Errorf("parsing: %w", err)
	}
	if kf.Kty != "EC" || kf.Crv != "P-256" {
		return nil, fmt.Errorf("unexpected key type %q/%q", kf.Kty, kf.Crv)
	}
	d, err := b64.DecodeString(kf.D)
	if err != nil {
		return nil, fmt.Errorf("decoding: %w", err)
	}
	key, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), d)
	if err != nil {
		return nil, fmt.Errorf("parsing key: %w", err)
	}
	return key, nil
}

// loadKey is readKey for a proof: any failure is ErrKeyLost.
func (s *Signer) loadKey() (*ecdsa.PrivateKey, error) {
	key, err := s.readKey()
	if err != nil {
		return nil, fmt.Errorf("%w (%s: %v)", ErrKeyLost, KeyFileName, err)
	}
	return key, nil
}

// CheckTokenType refuses a token endpoint answer that is not DPoP-bound.
// With no signer (the Mac) any token type passes, as on main.
func (s *Signer) CheckTokenType(tokenType string) error {
	if s == nil || strings.EqualFold(tokenType, "DPoP") {
		return nil
	}
	return ErrUnsupported
}

// proof builds one DPoP proof JWT for method and target. accessToken is
// non-empty on a resource call and adds the ath claim.
func (s *Signer) proof(method string, target *url.URL, accessToken, nonce string) (string, error) {
	key, err := s.loadKey()
	if err != nil {
		return "", err
	}
	pub, err := key.PublicKey.Bytes() // 0x04 || X || Y
	if err != nil || len(pub) != 65 {
		return "", fmt.Errorf("%w (public key encoding)", ErrKeyLost)
	}
	jti := make([]byte, 16)
	if _, err := rand.Read(jti); err != nil {
		return "", fmt.Errorf("dpop jti: %w", err)
	}
	header := map[string]any{
		"typ": "dpop+jwt",
		"alg": "ES256",
		"jwk": map[string]string{
			"kty": "EC",
			"crv": "P-256",
			"x":   b64.EncodeToString(pub[1:33]),
			"y":   b64.EncodeToString(pub[33:]),
		},
	}
	claims := map[string]any{
		"jti": b64.EncodeToString(jti),
		"htm": method,
		"htu": htu(target),
		"iat": time.Now().Unix(),
	}
	if nonce != "" {
		claims["nonce"] = nonce
	}
	if accessToken != "" {
		sum := sha256.Sum256([]byte(accessToken))
		claims["ath"] = b64.EncodeToString(sum[:])
	}
	hj, err := json.Marshal(header)
	if err != nil {
		return "", fmt.Errorf("encoding dpop header: %w", err)
	}
	cj, err := json.Marshal(claims)
	if err != nil {
		return "", fmt.Errorf("encoding dpop claims: %w", err)
	}
	input := b64.EncodeToString(hj) + "." + b64.EncodeToString(cj)
	digest := sha256.Sum256([]byte(input))
	r, sig, err := ecdsa.Sign(rand.Reader, key, digest[:])
	if err != nil {
		return "", fmt.Errorf("signing dpop proof: %w", err)
	}
	raw := make([]byte, 64)
	r.FillBytes(raw[:32])
	sig.FillBytes(raw[32:])
	return input + "." + b64.EncodeToString(raw), nil
}

// htu is the target URI without query and fragment (RFC 9449 §4.2).
func htu(u *url.URL) string {
	c := *u
	c.User = nil
	c.RawQuery = ""
	c.ForceQuery = false
	c.Fragment = ""
	c.RawFragment = ""
	return c.String()
}

func origin(u *url.URL) string { return u.Scheme + "://" + u.Host }

func (s *Signer) nonceFor(u *url.URL) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.nonces[origin(u)]
}

func (s *Signer) setNonce(u *url.URL, nonce string) {
	if nonce == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nonces[origin(u)] = nonce
}
