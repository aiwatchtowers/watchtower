package oauth

import (
	"context"
	"errors"
	"net/http"

	"watchtower/internal/db"
)

// Env is what a provider needs on the AOH to redeem and store a grant.
type Env struct {
	DB *db.DB
	// WorkspaceDir holds the per-account saved tokens (main's layout).
	WorkspaceDir string
	// HubDir is the AOH's hub directory (<data root>/.hub): the DPoP key.
	HubDir string
	// HTTP is the client for the provider's endpoints; nil: the provider's
	// own default.
	HTTP *http.Client
}

// Redeem is one code to redeem.
type Redeem struct {
	Code, Verifier, Redirect string
	Client                   Client
}

// Grant is a redeemed grant not stored yet: the provider's answer about
// who signed in, and the tokens, held in memory until Store.
type Grant interface {
	// Key is the workspace account key of the identity (the accounts
	// package's format), compared with the Mac's ExpectKey before Store.
	Key() string
	// Display is the account as shown to the owner (no secret).
	Display() string
	// Store writes the account row and its saved token on this host (main's
	// add-account path for the source) and returns the source, the local
	// account id and the identity accounts.Verify takes; source "" (an MCP
	// connection, no account) skips the mapping.
	Store(ctx context.Context, env Env) (source string, localID int64, identity string, err error)
}

// Provider redeems the codes of one provider on the AOH.
type Provider interface {
	Exchange(ctx context.Context, env Env, r Redeem) (Grant, error)
}

// The errors a provider's Exchange classifies into a request's reason.
var (
	// ErrCodeRejected: the provider refused the code (invalid_grant: used,
	// expired, another verifier). Single-use codes make a second redeem
	// after a crash end here; the screen offers a retry.
	ErrCodeRejected = errors.New("aoh oauth: the provider refused the code")
	// ErrDPoPUnsupported: Google answered a token that is not DPoP-bound;
	// it is never stored (spec §5.1).
	ErrDPoPUnsupported = errors.New("aoh oauth: the provider did not bind the token with DPoP")
	// ErrRegistrationUnsupported: an MCP server without dynamic client
	// registration.
	ErrRegistrationUnsupported = errors.New("aoh oauth: the server has no dynamic client registration")
)

// Providers maps a provider name (google, linear, jira, slack, outlook) to
// its redeemer.
type Providers map[string]Provider

// reasonOf is the request reason for a redeem or store error.
func reasonOf(err error) string {
	switch {
	case errors.Is(err, ErrCodeRejected):
		return ReasonCodeRejected
	case errors.Is(err, ErrDPoPUnsupported):
		return ReasonDPoPUnsupported
	case errors.Is(err, ErrRegistrationUnsupported):
		return ReasonRegistrationUnsup
	}
	return ReasonRedeemFailed
}
