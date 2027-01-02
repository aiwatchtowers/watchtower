package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"watchtower/internal/aoh/oauth"
	"watchtower/internal/calendar"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/dpop"
	"watchtower/internal/gmail"
)

// aohGoogle redeems a Google sign-in on the AOH (Task 24): the code with
// the AOH's verifier and the client the Mac sent, under the AOH's DPoP key,
// so the refresh token on this host is bound to it (spec §5.1).
type aohGoogle struct{}

func (aohGoogle) Exchange(ctx context.Context, env oauth.Env, r oauth.Redeem) (oauth.Grant, error) {
	signer := dpop.NewSigner(env.HubDir)
	cfg := calendar.GoogleOAuthConfig{ClientID: r.Client.ID, ClientSecret: r.Client.Secret, DPoP: signer}
	tok, err := aohGoogleComplete(ctx, cfg, r.Code, r.Redirect, r.Verifier)
	switch {
	case errors.Is(err, dpop.ErrUnsupported):
		return nil, oauth.ErrDPoPUnsupported
	case err != nil && strings.Contains(err.Error(), "invalid_grant"):
		return nil, oauth.ErrCodeRejected
	case err != nil:
		return nil, err
	}
	g := aohGoogleGrant{cfg: cfg, token: tok,
		cal: tok.GrantsScope(calendar.ScopeCalendarReadonly), gm: tok.GrantsScope(gmail.ScopeGmailReadonly)}
	if g.email, err = aohGoogleEmail(ctx, cfg, tok.RefreshToken, g.gm); err != nil {
		return nil, fmt.Errorf("reading the account's address: %w", err)
	}
	return g, nil
}

// aohGoogleComplete redeems the code (a test seam).
var aohGoogleComplete = calendar.Complete

// aohGoogleEmail is the signed-in address: Gmail's profile when Gmail was
// granted, else the primary calendar's id (the address too). Both calls
// refresh through the DPoP signer.
var aohGoogleEmail = func(ctx context.Context, cfg calendar.GoogleOAuthConfig, refresh string, gm bool) (string, error) {
	if gm {
		c, err := gmail.NewClient(ctx, refresh, gmail.GoogleOAuthConfig{ClientID: cfg.ClientID, ClientSecret: cfg.ClientSecret, DPoP: cfg.DPoP})
		if err != nil {
			return "", err
		}
		p, err := c.GetProfile(ctx)
		if err != nil {
			return "", err
		}
		return p.EmailAddress, nil
	}
	c, err := calendar.NewClient(ctx, refresh, cfg)
	if err != nil {
		return "", err
	}
	cals, err := c.FetchCalendars(ctx)
	if err != nil {
		return "", err
	}
	for _, ci := range cals {
		if ci.Primary {
			return ci.ID, nil
		}
	}
	return "", errors.New("no primary calendar")
}

type aohGoogleGrant struct {
	cfg     calendar.GoogleOAuthConfig
	token   *calendar.OAuthToken
	email   string
	cal, gm bool
}

func (g aohGoogleGrant) Key() string     { return "google:" + strings.ToLower(g.email) }
func (g aohGoogleGrant) Display() string { return g.email }

// Store lands the grant on the row of the same address (a re-sign-in, or a
// Store retried after a crash) or a new one, as `google login` does: one
// token-lock hold (lockedGoogleLogin) saves the client and the token, ties
// the row to the client, and writes its services and ok only while no purge
// of the account runs or started since the check (#2521); refused, what it
// saved is deleted and a row it created is rolled back.
func (g aohGoogleGrant) Store(ctx context.Context, env oauth.Env) (string, int64, string, error) {
	accts, err := env.DB.ListGoogleAccounts()
	if err != nil {
		return "", 0, "", err
	}
	var id int64
	var slug, checkedAt string
	for _, a := range accts {
		if strings.EqualFold(a.Email, g.email) {
			id, slug = a.ID, a.CompanySlug
			break
		}
	}
	newRow := id == 0
	if !newRow {
		if checkedAt, err = refuseLoginDuringPurge(env.DB, "google", id); err != nil {
			return "", 0, "", err
		}
	} else if id, err = env.DB.CreateGoogleAccount(db.GoogleAccount{Email: g.email, ClientID: g.cfg.ClientID}); err != nil {
		return "", 0, "", err
	}
	l := googleLogin{
		cfg: g.cfg, token: g.token, recordClient: true, newRow: newRow,
		// The row refreshes with the client its new grant was issued to
		// (main's re-login records it too); its company tie stays.
		afterSave: func() error { return env.DB.SetGoogleAccountClient(id, g.cfg.ClientID, slug) },
	}
	r := googleConnectResult{calEnabled: g.cal, gmEnabled: g.gm, email: g.email}
	if err := lockedGoogleLogin(ctx, env.WorkspaceDir, env.DB, id, checkedAt, l, r, os.Stderr); err != nil {
		return "", 0, "", err
	}
	return "google", id, g.email, nil
}

// aohOAuthHost is the AOH's sign-in host the runner ticks: every provider
// this build signs in on the AOH, the Quick Connection signer and the ICS
// adder. Slack, Jira, Linear and Outlook are not wired yet (see
// docs/features/always-on-hub-accounts.md, "Sign-in on the AOH").
func aohOAuthHost(cfg *config.Config, database *db.DB, hubDir string, zone oauth.Zone) *oauth.Host {
	return &oauth.Host{
		Env:       oauth.Env{DB: database, WorkspaceDir: cfg.WorkspaceDir(), HubDir: hubDir},
		Zone:      zone,
		Providers: oauth.Providers{"google": aohGoogle{}},
		MCP:       aohMCPSigner{cfg: cfg},
		ICS:       aohICSAdder{},
	}
}
