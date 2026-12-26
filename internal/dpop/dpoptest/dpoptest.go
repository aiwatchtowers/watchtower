// Package dpoptest checks DPoP proofs (RFC 9449) in tests: it decodes a
// proof, verifies its ES256 signature against the JWK embedded in its own
// header, and returns the header and claims for assertions. Test-only
// helpers; production code never imports it.
package dpoptest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
)

// Header is a proof's JOSE header.
type Header struct {
	Typ string            `json:"typ"`
	Alg string            `json:"alg"`
	JWK map[string]string `json:"jwk"`
}

// Claims are a proof's claims.
type Claims struct {
	JTI   string `json:"jti"`
	HTM   string `json:"htm"`
	HTU   string `json:"htu"`
	IAT   int64  `json:"iat"`
	Nonce string `json:"nonce,omitempty"`
	ATH   string `json:"ath,omitempty"`
}

// Proof is a decoded, signature-checked proof.
type Proof struct {
	Header Header
	Claims Claims
}

var b64 = base64.RawURLEncoding

// Verify decodes proof and checks its ES256 signature with the public key
// in its jwk header.
func Verify(proof string) (*Proof, error) {
	parts := strings.Split(proof, ".")
	if len(parts) != 3 {
		return nil, fmt.Errorf("proof has %d parts, want 3", len(parts))
	}
	var p Proof
	if err := decodePart(parts[0], &p.Header); err != nil {
		return nil, fmt.Errorf("header: %w", err)
	}
	if err := decodePart(parts[1], &p.Claims); err != nil {
		return nil, fmt.Errorf("claims: %w", err)
	}
	if p.Header.JWK["kty"] != "EC" || p.Header.JWK["crv"] != "P-256" {
		return nil, fmt.Errorf("jwk is not an EC P-256 key: %v", p.Header.JWK)
	}
	if _, ok := p.Header.JWK["d"]; ok {
		return nil, errors.New("jwk carries the private key")
	}
	x, err := b64.DecodeString(p.Header.JWK["x"])
	if err != nil {
		return nil, fmt.Errorf("jwk x: %w", err)
	}
	y, err := b64.DecodeString(p.Header.JWK["y"])
	if err != nil {
		return nil, fmt.Errorf("jwk y: %w", err)
	}
	pub := &ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).SetBytes(x), Y: new(big.Int).SetBytes(y)}
	sig, err := b64.DecodeString(parts[2])
	if err != nil || len(sig) != 64 {
		return nil, fmt.Errorf("signature: %d bytes, err %v", len(sig), err)
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	r, s := new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])
	if !ecdsa.Verify(pub, digest[:], r, s) {
		return nil, errors.New("signature does not verify against the embedded jwk")
	}
	return &p, nil
}

// ATH is the ath claim RFC 9449 expects for accessToken.
func ATH(accessToken string) string {
	sum := sha256.Sum256([]byte(accessToken))
	return b64.EncodeToString(sum[:])
}

func decodePart(s string, v any) error {
	raw, err := b64.DecodeString(s)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, v)
}
