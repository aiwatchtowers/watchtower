// Package oauth is the per-host OAuth sign-in of the always-on host over the
// peer zone (spec §5.1, plan Task 24). Each host holds its own grant of an
// account: the AOH generates the PKCE pair and the state, the Mac runs the
// provider's browser sign-in with the AOH's challenge and sends back only
// the authorization code, and the AOH redeems it with its own verifier.
//
// One flow is three sealed records of the peer zone, under oauth/<n>:
//
//	oauth/<n>/client  written by the Mac: the start (provider, the account's
//	                  OAuth client, the redirect, an MCP server or an ICS feed)
//	oauth/<n>         written by the AOH: the challenge, the state, the status
//	oauth/<n>/code    written by the Mac: the code and the state it came with
//
// Each side deletes its own records; a flow past FlowTTL of relay time is
// cleaned by whichever side sees it expired (spec §6.5). The verifier, the
// tokens and an MCP client the AOH registered never leave the AOH; a client
// secret travels Mac to AOH only, sealed, in the client record.
package oauth

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"watchtower/internal/aoh/peer"
)

// Format is the version of the oauth/ records.
const Format = 1

// FlowTTL is how long a flow may stay open, in relay time from the Mac's
// client record (spec §5.1 "older than 10 min of relay time is expired").
const FlowTTL = 10 * time.Minute

// The flow kinds.
const (
	KindProvider = "provider" // a source account's provider sign-in (PKCE)
	KindMCP      = "mcp"      // a Quick Connection: the AOH registers its own client
	KindICS      = "ics"      // an ICS calendar feed: no OAuth, the feed URL travels sealed
)

// The statuses of a request record.
const (
	StatusPending  = "pending"
	StatusRedeemed = "redeemed"
	StatusFailed   = "failed"
)

// The failure reasons a request record carries: classes only, never a
// provider's message (it can quote the code).
const (
	ReasonExpired           = "expired"
	ReasonStateMismatch     = "state_mismatch"
	ReasonDenied            = "denied"
	ReasonCodeRejected      = "code_rejected" // the provider refused the code (used, expired): sign in again
	ReasonRedeemFailed      = "redeem_failed"
	ReasonIdentityMismatch  = "identity_mismatch"
	ReasonDPoPUnsupported   = "dpop_unsupported"
	ReasonRegistrationUnsup = "registration_unsupported"
	ReasonUnknownProvider   = "unknown_provider"
	ReasonBadRequest        = "bad_request"
	ReasonStoreFailed       = "store_failed"
	ReasonAccountGone       = "account_gone"
)

// ErrBadRecord is an oauth/ record that does not decode or fails its checks.
var ErrBadRecord = errors.New("aoh oauth: malformed record")

// Client is the OAuth client of the account, as the Mac holds it (company
// setup, <source>_client_<id>.json, a built-in default). Secret may be
// empty (a public PKCE client). Extra carries a provider's own fields
// (Microsoft's tenant, the company slug).
type Client struct {
	ID     string            `json:"client_id,omitempty"`
	Secret string            `json:"client_secret,omitempty"`
	Extra  map[string]string `json:"extra,omitempty"`
}

// MCPServer is the Quick Connection the Mac asks the AOH to sign in.
type MCPServer struct {
	URL  string `json:"url"`
	Name string `json:"name,omitempty"`
	// AllowedTools nil: no allowlist (the default policy); empty: no tool
	// allowed. No omitempty: an empty list must not turn into nil.
	AllowedTools []string `json:"allowed_tools"`
}

// ICSFeed is an ICS calendar feed (its URL carries a secret path).
type ICSFeed struct {
	URL  string `json:"url"`
	Name string `json:"name,omitempty"`
}

// ClientRecord is oauth/<n>/client, the Mac's start of a flow.
type ClientRecord struct {
	Format   int    `json:"format"`
	Kind     string `json:"kind"`
	Provider string `json:"provider,omitempty"`
	// ExpectKey is the workspace account key the Mac signs in (accounts
	// key format); "" for an account new to the workspace. A grant of
	// another identity is refused (ReasonIdentityMismatch).
	ExpectKey string     `json:"expect_key,omitempty"`
	Redirect  string     `json:"redirect,omitempty"`
	Client    Client     `json:"client,omitzero"`
	MCP       *MCPServer `json:"mcp,omitempty"`
	ICS       *ICSFeed   `json:"ics,omitempty"`
}

// Authorize is what the Mac needs, besides its own client, to build the
// provider's authorize URL: for an MCP server the AOH's registration.
type Authorize struct {
	Endpoint string `json:"endpoint,omitempty"`
	ClientID string `json:"client_id,omitempty"`
	Scope    string `json:"scope,omitempty"`
	Resource string `json:"resource,omitempty"`
}

// RequestRecord is oauth/<n>, the AOH's side.
type RequestRecord struct {
	Format          int        `json:"format"`
	Kind            string     `json:"kind"`
	Provider        string     `json:"provider,omitempty"`
	State           string     `json:"state,omitempty"`
	CodeChallenge   string     `json:"code_challenge,omitempty"`
	ChallengeMethod string     `json:"code_challenge_method,omitempty"`
	Redirect        string     `json:"redirect,omitempty"`
	Authorize       *Authorize `json:"authorize,omitempty"`
	Status          string     `json:"status"`
	Reason          string     `json:"reason,omitempty"`
	// Account is the signed-in account as shown to the owner (no secret).
	Account string `json:"account,omitempty"`
}

// CodeRecord is oauth/<n>/code, the Mac's answer from the browser: the code
// and the state, or the provider's error class (the owner cancelled).
type CodeRecord struct {
	Format int    `json:"format"`
	Code   string `json:"code,omitempty"`
	State  string `json:"state,omitempty"`
	Error  string `json:"error,omitempty"`
}

// Final reports whether a request has ended.
func (r RequestRecord) Final() bool { return r.Status == StatusRedeemed || r.Status == StatusFailed }

// NewFlowID is a fresh n: 16 random bytes, lowercase hex.
func NewFlowID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("aoh oauth: drawing a flow id: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

// The record parts of a flow.
const (
	PartRequest = ""
	PartClient  = "client"
	PartCode    = "code"
)

// RequestName is the AOH's request record of flow n.
func RequestName(n string) string { return peer.OAuthPrefix + n }

// ClientName is the Mac's client record of flow n.
func ClientName(n string) string { return peer.OAuthPrefix + n + "/" + PartClient }

// CodeName is the Mac's code record of flow n.
func CodeName(n string) string { return peer.OAuthPrefix + n + "/" + PartCode }

// ParseName reads an oauth/ record name: the flow id and the part. A name
// that is not one of the three forms, or whose id is not 32 lowercase hex,
// is refused.
func ParseName(name string) (n, part string, ok bool) {
	rest, ok := strings.CutPrefix(name, peer.OAuthPrefix)
	if !ok {
		return "", "", false
	}
	n, part, _ = strings.Cut(rest, "/")
	if !validFlowID(n) {
		return "", "", false
	}
	switch part {
	case PartRequest, PartClient, PartCode:
		return n, part, true
	}
	return "", "", false
}

func validFlowID(n string) bool {
	if len(n) != 32 {
		return false
	}
	for i := 0; i < len(n); i++ {
		if c := n[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// decode reads a record strictly: known fields only, the format checked.
func decode(plain []byte, v any) error {
	dec := json.NewDecoder(strings.NewReader(string(plain)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("%w: %w", ErrBadRecord, err)
	}
	var format int
	switch r := v.(type) {
	case *ClientRecord:
		format = r.Format
	case *RequestRecord:
		format = r.Format
	case *CodeRecord:
		format = r.Format
	}
	if format != Format {
		return fmt.Errorf("%w: format %d", ErrBadRecord, format)
	}
	return nil
}

// validate checks a client record's shape for its kind.
func (c ClientRecord) validate() error {
	switch c.Kind {
	case KindProvider:
		if c.Provider == "" || c.Redirect == "" || c.MCP != nil || c.ICS != nil {
			return fmt.Errorf("%w: a provider flow needs a provider and a redirect only", ErrBadRecord)
		}
	case KindMCP:
		if c.MCP == nil || strings.TrimSpace(c.MCP.URL) == "" || c.Redirect == "" || c.ICS != nil {
			return fmt.Errorf("%w: an mcp flow needs a server URL and a redirect", ErrBadRecord)
		}
	case KindICS:
		if c.ICS == nil || strings.TrimSpace(c.ICS.URL) == "" || c.MCP != nil {
			return fmt.Errorf("%w: an ics flow needs a feed URL", ErrBadRecord)
		}
	default:
		return fmt.Errorf("%w: unknown kind", ErrBadRecord)
	}
	return nil
}
