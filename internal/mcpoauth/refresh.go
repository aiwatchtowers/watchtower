package mcpoauth

import (
	"context"
	"errors"
	"fmt"
	"time"

	"watchtower/internal/externalmcp"
)

// RefreshSkew is how early before expiry a token is refreshed.
const RefreshSkew = 60 * time.Second

// ErrNoRefreshToken marks a grant that is expiring and has nothing to refresh
// with: like ErrInvalidGrant, only a new sign-in fixes it.
var ErrNoRefreshToken = errors.New("mcpoauth: access token expiring with no refresh token available (sign in again)")

// RefreshDue reports whether EnsureFresh would send a refresh request for g at
// now: the caller first checks that its result can be saved.
func RefreshDue(g *externalmcp.OAuthGrant, now time.Time) bool {
	return g != nil && g.RefreshToken != "" && (g.ExpiresAt.IsZero() || g.Expiring(now, RefreshSkew))
}

// EnsureFresh refreshes g in place when it is expiring (or already expired) and
// reports whether it changed. A grant without a refresh token that is expiring
// is ErrNoRefreshToken (sign in again). Returns ErrInvalidGrant when the
// server revoked it and ErrClientRejected when it no longer accepts the
// client; any other error (network, 5xx) is transient.
//
// A zero ExpiresAt (the server never told us a lifetime) is treated as
// "must verify, not never expires": with a refresh token present, EnsureFresh
// refreshes on every call rather than handing over a token that could have
// silently expired server-side — QC-04 promises fresh-or-visible, and an
// unknown expiry that never gets checked is neither. Only when there is
// also no refresh token do we fall back to handing the token over
// unverified, because nothing better is possible (documented below).
func EnsureFresh(ctx context.Context, g *externalmcp.OAuthGrant, now time.Time) (changed bool, err error) {
	if g == nil {
		return false, fmt.Errorf("mcpoauth: EnsureFresh called with a nil grant")
	}
	if !RefreshDue(g, now) {
		if g.RefreshToken == "" && g.Expiring(now, RefreshSkew) {
			return false, ErrNoRefreshToken
		}
		// Fresh, or unknown expiry and nothing to refresh with: that token is
		// handed over unverified rather than blocking the caller. This is the
		// one case QC-04 cannot make fresh-or-visible — there is no refresh
		// token to verify against and no expiry to check.
		return false, nil
	}

	tok, err := Refresh(ctx, g.TokenEndpoint, g.ClientID, g.ClientSecret, g.RefreshToken, g.Resource)
	if err != nil {
		return false, err
	}

	g.AccessToken = tok.AccessToken
	if tok.RefreshToken != "" {
		g.RefreshToken = tok.RefreshToken
	}
	if tok.ExpiresIn > 0 {
		g.ExpiresAt = now.Add(time.Duration(tok.ExpiresIn) * time.Second)
	} else {
		// Lifetime unknown. Expiring() reads a zero ExpiresAt as "not expiring",
		// so the unknown-expiry rule above (verify on every launch while a refresh
		// token exists) is what keeps such a grant from going silently stale.
		g.ExpiresAt = time.Time{}
	}
	return true, nil
}
