package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/calendar"
	"watchtower/internal/company"
	"watchtower/internal/companybundle"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/gmail"
	"watchtower/internal/policy"
	"watchtower/internal/policy/policytest"
	"watchtower/internal/secretstore/secretstoretest"
)

const ownClientID = "5678-own.apps.googleusercontent.com"

func ownGoogleAddCmd(t *testing.T, secret string) (*cobra.Command, *bytes.Buffer) {
	t.Helper()
	c, out := cmdWithFlags(t, googleAddCmd, map[string]string{
		"client-id": ownClientID, "client-secret-stdin": "true", "gmail": "true", "calendar": "true",
	})
	c.SetIn(strings.NewReader(secret + "\n"))
	return c, out
}

// A policy that forbids own projects while the consent is open stores
// nothing: the tie asks the policy again before SavePersonal.
func TestGoogleAddClientID_PolicyTightenedDuringConsent(t *testing.T) {
	h := newGoogleAddHarness(t, "bob@example.org")
	policytest.Set(t, nil)
	orig := googleOAuthLogin
	googleOAuthLogin = func(ctx context.Context, c calendar.GoogleOAuthConfig, w io.Writer, o ...calendar.LoginOptions) (*calendar.OAuthToken, error) {
		policytest.Set(t, map[string]any{"AllowOwnGoogleProject": false})
		return orig(ctx, c, w, o...)
	}
	c, out := ownGoogleAddCmd(t, "own-secret")

	require.ErrorIs(t, runGoogleAdd(c, nil), policy.ErrNotAllowed, out.String())

	entries, _, err := company.NewStore(h.cfg.WorkspaceDir()).LoadAll("")
	require.NoError(t, err)
	assert.Empty(t, entries)
	accounts, err := h.database.ListGoogleAccounts()
	require.NoError(t, err)
	assert.Empty(t, accounts)
}

// TestGoogleAddClientID_SavesPersonalBundle: `google add --client-id
// --client-secret-stdin` stores the own project as a personal bundle named
// after the signed-in address and ties the new account to it.
func TestGoogleAddClientID_SavesPersonalBundle(t *testing.T) {
	h := newGoogleAddHarness(t, "bob@example.org")
	policytest.Set(t, nil)
	c, out := ownGoogleAddCmd(t, "own-secret")

	require.NoError(t, runGoogleAdd(c, nil), out.String())

	assert.Equal(t, calendar.GoogleOAuthConfig{ClientID: ownClientID, ClientSecret: "own-secret"}, h.loginCfg)
	accounts, err := h.database.ListGoogleAccounts()
	require.NoError(t, err)
	require.Len(t, accounts, 1)
	a := accounts[0]
	assert.Equal(t, "bob-example-org", a.CompanySlug)
	assert.Equal(t, ownClientID, a.ClientID)
	assert.Equal(t, "ok", a.Status)

	ws := h.cfg.WorkspaceDir()
	e, ok, err := company.NewStore(ws).Get(a.CompanySlug, "")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, companybundle.Bundle{V: 1, Company: "bob@example.org", Personal: true,
		Google: &companybundle.Google{ClientID: ownClientID, ClientSecret: "own-secret"}}, e.Bundle)
	got, src, err := resolveGoogleOAuthConfigForAccount(ws, a)
	require.NoError(t, err)
	assert.Equal(t, calendar.GoogleOAuthConfig{ClientID: ownClientID, ClientSecret: "own-secret"}, got)
	assert.Equal(t, clientSourceCompany, src)

	entries, _, err := company.NewStore(ws).LoadAll("")
	require.NoError(t, err)
	assert.True(t, company.IsOwnProject(a, entries, true))
}

// The same Gmail address on the shared client moves onto the own project:
// one row (the shared-Google banner's "Move Gmail to your own project").
func TestGoogleAddClientID_MovesSameAddressRow(t *testing.T) {
	h := newGoogleAddHarness(t, "bob@example.org")
	policytest.Set(t, nil)
	ws := h.cfg.WorkspaceDir()
	id, err := h.database.CreateGoogleAccount(db.GoogleAccount{Email: "Bob@example.org", GmailEnabled: true})
	require.NoError(t, err)
	require.NoError(t, calendar.NewAccountTokenStore(ws, id).Save(&calendar.OAuthToken{RefreshToken: "shared-refresh"}))
	c, out := ownGoogleAddCmd(t, "own-secret")

	require.NoError(t, runGoogleAdd(c, nil), out.String())

	accounts, err := h.database.ListGoogleAccounts()
	require.NoError(t, err)
	require.Len(t, accounts, 1)
	assert.Equal(t, id, accounts[0].ID)
	assert.Equal(t, "bob-example-org", accounts[0].CompanySlug)
	assert.Contains(t, out.String(), "now signs in through bob-example-org")
}

// ownGoogleAccountCmd is ownGoogleAddCmd with --account id and --json.
func ownGoogleAccountCmd(t *testing.T, id int64) (*cobra.Command, *bytes.Buffer) {
	t.Helper()
	c, out := cmdWithFlags(t, googleAddCmd, map[string]string{
		"client-id": ownClientID, "client-secret-stdin": "true", "gmail": "true", "calendar": "true",
		"json": "true", "account": strconv.FormatInt(id, 10),
	})
	c.SetIn(strings.NewReader("own-secret\n"))
	return c, out
}

// lastJSONLine decodes the last stdout line of a `--json` run.
func lastJSONLine(t *testing.T, out *bytes.Buffer) companyCheckResult {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	var res companyCheckResult
	require.NoError(t, json.Unmarshal([]byte(lines[len(lines)-1]), &res), out.String())
	return res
}

// A Calendar-only row has no address on record (#2519): --account names it,
// so moving it onto the own project keeps one row, re-tied, and records the
// signed-in address.
func TestGoogleAddClientID_AccountMovesCalendarOnlyRow(t *testing.T) {
	h := newGoogleAddHarness(t, "bob@example.org")
	policytest.Set(t, nil)
	ws := h.cfg.WorkspaceDir()
	id, err := h.database.CreateGoogleAccount(db.GoogleAccount{CalendarEnabled: true})
	require.NoError(t, err)
	require.NoError(t, calendar.NewAccountTokenStore(ws, id).Save(&calendar.OAuthToken{RefreshToken: "shared-refresh"}))
	c, out := ownGoogleAccountCmd(t, id)

	require.NoError(t, runGoogleAdd(c, nil), out.String())

	res := lastJSONLine(t, out)
	assert.Equal(t, checkOK, res.Result)
	assert.Equal(t, id, res.AccountID)
	accounts, err := h.database.ListGoogleAccounts()
	require.NoError(t, err)
	require.Len(t, accounts, 1, "no new row")
	assert.Equal(t, id, accounts[0].ID)
	assert.Equal(t, "bob-example-org", accounts[0].CompanySlug)
	assert.Equal(t, "bob@example.org", accounts[0].Email)
	tok, err := calendar.NewAccountTokenStore(ws, id).Load()
	require.NoError(t, err)
	assert.Equal(t, "company-refresh", tok.RefreshToken)
}

// --account belongs to --client-id: alone it is a usage error before any
// secret read or browser.
func TestGoogleAddAccount_NeedsClientID(t *testing.T) {
	h := newGoogleAddHarness(t, "bob@example.org")
	policytest.Set(t, nil)
	c, _ := cmdWithFlags(t, googleAddCmd, map[string]string{"gmail": "true", "account": "1"})

	err := runGoogleAdd(c, nil)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "--account is for --client-id")
	assert.Zero(t, h.loginCalls)
}

// A row of another address on record is refused after the consent: a
// rejected result line, the row untouched, no bundle stored.
func TestGoogleAddClientID_AccountOfAnotherLoginRefused(t *testing.T) {
	h := newGoogleAddHarness(t, "bob@example.org")
	policytest.Set(t, nil)
	ws := h.cfg.WorkspaceDir()
	id, err := h.database.CreateGoogleAccount(db.GoogleAccount{Email: "carol@example.org", GmailEnabled: true, CalendarEnabled: true})
	require.NoError(t, err)
	require.NoError(t, calendar.NewAccountTokenStore(ws, id).Save(&calendar.OAuthToken{RefreshToken: "shared-refresh"}))
	c, out := ownGoogleAccountCmd(t, id)

	require.NoError(t, runGoogleAdd(c, nil), out.String())

	res := lastJSONLine(t, out)
	assert.Equal(t, checkRejected, res.Result)
	assert.Equal(t, "other_login", res.Code)
	a, err := h.database.GetGoogleAccount(id)
	require.NoError(t, err)
	assert.Equal(t, "carol@example.org", a.Email)
	assert.Empty(t, a.CompanySlug)
	tok, err := calendar.NewAccountTokenStore(ws, id).Load()
	require.NoError(t, err)
	assert.Equal(t, "shared-refresh", tok.RefreshToken)
	entries, _, err := company.NewStore(ws).LoadAll("")
	require.NoError(t, err)
	assert.Empty(t, entries)
}

// A sign-in whose address another row holds is refused for --account: it
// would make two rows of one login.
func TestGoogleAddClientID_AccountAddressHeldElsewhereRefused(t *testing.T) {
	h := newGoogleAddHarness(t, "bob@example.org")
	policytest.Set(t, nil)
	_, err := h.database.CreateGoogleAccount(db.GoogleAccount{Email: "Bob@example.org", GmailEnabled: true})
	require.NoError(t, err)
	id, err := h.database.CreateGoogleAccount(db.GoogleAccount{CalendarEnabled: true})
	require.NoError(t, err)
	c, out := ownGoogleAccountCmd(t, id)

	require.NoError(t, runGoogleAdd(c, nil), out.String())

	res := lastJSONLine(t, out)
	assert.Equal(t, checkRejected, res.Result)
	assert.Equal(t, "account_exists", res.Code)
	a, err := h.database.GetGoogleAccount(id)
	require.NoError(t, err)
	assert.Empty(t, a.Email)
	assert.Empty(t, a.CompanySlug)
}

// A missing --account fails before the browser and stores nothing.
func TestGoogleAddClientID_MissingAccountRefused(t *testing.T) {
	h := newGoogleAddHarness(t, "bob@example.org")
	policytest.Set(t, nil)
	c, _ := ownGoogleAccountCmd(t, 42)

	err := runGoogleAdd(c, nil)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "google account 42 not found")
	assert.Zero(t, h.loginCalls)
	accounts, err := h.database.ListGoogleAccounts()
	require.NoError(t, err)
	assert.Empty(t, accounts)
	entries, _, err := company.NewStore(h.cfg.WorkspaceDir()).LoadAll("")
	require.NoError(t, err)
	assert.Empty(t, entries)
}

// TestGoogleAddClientID_PolicyRefuses: AllowOwnGoogleProject = false refuses
// the own project before the secret is read: no browser, no row, no file.
func TestGoogleAddClientID_PolicyRefuses(t *testing.T) {
	h := newGoogleAddHarness(t, "bob@example.org")
	policytest.Set(t, map[string]any{"AllowOwnGoogleProject": false})
	c, _ := ownGoogleAddCmd(t, "own-secret")

	err := runGoogleAdd(c, nil)

	require.ErrorIs(t, err, policy.ErrNotAllowed)
	assert.Contains(t, err.Error(), "AllowOwnGoogleProject")
	assert.Zero(t, h.loginCalls)
	accounts, err := h.database.ListGoogleAccounts()
	require.NoError(t, err)
	assert.Empty(t, accounts)
	_, statErr := os.Stat(filepath.Join(h.cfg.WorkspaceDir(), "company"))
	assert.True(t, os.IsNotExist(statErr), "no company directory written")
}

// The company path is not an own project: AllowOwnGoogleProject = false
// leaves `google add --company` alone.
func TestGoogleAddCompany_NotStoppedByOwnProjectPolicy(t *testing.T) {
	h := newGoogleAddHarness(t, "a@example.com")
	policytest.Set(t, map[string]any{"AllowOwnGoogleProject": false})
	saveCompany(t, h.cfg.WorkspaceDir(), companySample("Acme"))
	c, out := cmdWithFlags(t, googleAddCmd, map[string]string{"company": "acme", "gmail": "true"})
	require.NoError(t, runGoogleAdd(c, nil), out.String())
}

// A malformed client fails before the browser and stores nothing; a
// cancelled sign-in stores no personal bundle either.
func TestGoogleAddClientID_NothingStoredOnFailure(t *testing.T) {
	h := newGoogleAddHarness(t, "bob@example.org")
	policytest.Set(t, nil)
	c, _ := ownGoogleAddCmd(t, "bad secret with spaces")
	require.Error(t, runGoogleAdd(c, nil))
	assert.Zero(t, h.loginCalls)

	googleOAuthLogin = func(context.Context, calendar.GoogleOAuthConfig, io.Writer, ...calendar.LoginOptions) (*calendar.OAuthToken, error) {
		return nil, context.Canceled
	}
	c, _ = ownGoogleAddCmd(t, "own-secret")
	require.Error(t, runGoogleAdd(c, nil))

	entries, _, err := company.NewStore(h.cfg.WorkspaceDir()).LoadAll("")
	require.NoError(t, err)
	assert.Empty(t, entries)
	accounts, err := h.database.ListGoogleAccounts()
	require.NoError(t, err)
	assert.Empty(t, accounts)
}

// ownProjectFixture is one account of each kind: on a personal bundle, on
// an untied legacy credentials file, on a company bundle, a bridged corp
// account (company bundle + its credentials file), and on the shared client.
type ownProjectFixture struct {
	cfg                                        *config.Config
	database                                   *db.DB
	personal, legacy, company, bridged, shared int64
}

func newOwnProjectFixture(t *testing.T) ownProjectFixture {
	t.Helper()
	cfg := wiringTestConfig(t)
	cfg.Gmail.Enabled, cfg.Calendar.Enabled = true, true
	database := db.OpenTestDB(t)
	ws := cfg.WorkspaceDir()
	saveCompany(t, ws, companySample("Acme"))
	slug, err := company.SavePersonal(company.NewStore(ws), "", "bob@example.org",
		companybundle.Google{ClientID: ownClientID, ClientSecret: "own-secret"})
	require.NoError(t, err)
	f := ownProjectFixture{cfg: cfg, database: database}
	add := func(label, slug string, creds bool) int64 {
		id, err := database.CreateGoogleAccount(db.GoogleAccount{Label: label, CompanySlug: slug, CalendarEnabled: true, GmailEnabled: true})
		require.NoError(t, err)
		require.NoError(t, calendar.NewAccountTokenStore(ws, id).Save(&calendar.OAuthToken{RefreshToken: "rt-" + label}))
		if creds {
			c := &calendar.Credentials{ClientID: "1234-abcd.apps.googleusercontent.com", ClientSecret: "sample-secret"}
			if slug == "" {
				c = &calendar.Credentials{ClientID: "9999-legacy.apps.googleusercontent.com", ClientSecret: "legacy"}
			} else if slug != "acme" {
				c = &calendar.Credentials{ClientID: ownClientID, ClientSecret: "own-secret"}
			}
			require.NoError(t, calendar.NewCredentialStore(ws, id).Save(c))
		}
		return id
	}
	f.personal = add("personal", slug, true)
	f.legacy = add("legacy", "", true)
	f.company = add("company", "acme", false)
	f.bridged = add("bridged", "acme", true)
	f.shared = add("shared", "", false)
	return f
}

// TestOwnProjectPolicy_StopsPersonalKeepsCompanyAndBridged (POLICY-03,
// D24): AllowOwnGoogleProject = false stops the personal and the untied
// legacy account — not wired, no token refresh, stopped per cycle, purge
// leases held via the daemon verdict — with rows, tokens and credentials
// kept; company, bridged corp and shared-client accounts keep syncing.
// Dropping the policy lets them all through again.
func TestOwnProjectPolicy_StopsPersonalKeepsCompanyAndBridged(t *testing.T) {
	f := newOwnProjectFixture(t)
	ws := f.cfg.WorkspaceDir()
	calSeen, gmSeen := stubGoogleClients(t, nil, nil)
	policytest.Set(t, map[string]any{"AllowOwnGoogleProject": false})

	cal, gm := wireGoogleSyncers(context.Background(), f.cfg, f.database, legacyImport{}, quietTestLogger())

	wired := func() []int64 {
		var ids []int64
		for _, s := range gm {
			ids = append(ids, s.AccountID())
		}
		return ids
	}
	assert.ElementsMatch(t, []int64{f.company, f.bridged, f.shared}, wired())
	assert.Len(t, cal, 3)
	assert.NotContains(t, *gmSeen, "rt-personal", "no token refresh for a stopped account")
	assert.NotContains(t, *calSeen, "rt-legacy")

	all, err := f.database.ListGoogleAccounts()
	require.NoError(t, err)
	unwired := googleAccountsStopped(policy.Current(), ws, all)
	assert.Equal(t, map[int64]bool{f.personal: true, f.legacy: true}, unwired, "the set wiring leaves out")
	allowed := googleAccountSyncAllowed(ws, f.database, nil)
	for id, want := range map[int64]bool{f.personal: false, f.legacy: false, f.company: true, f.bridged: true, f.shared: true} {
		assert.Equal(t, want, allowed("google", id), "account %d", id)
	}
	assert.True(t, allowed("jira", f.personal), "other sources are not this key's")

	for _, id := range []int64{f.personal, f.legacy} {
		a, err := f.database.GetGoogleAccount(id)
		require.NoError(t, err)
		assert.Equal(t, "ok", a.Status, "the row is left as it is")
		assert.Empty(t, a.Error)
		assert.True(t, secretstoretest.Has(t, calendar.NewAccountTokenStore(ws, id)), "token kept")
		assert.True(t, secretstoretest.Has(t, calendar.NewCredentialStore(ws, id)), "credentials kept")
	}

	policytest.Set(t, nil)
	for _, id := range []int64{f.personal, f.legacy, f.company, f.bridged, f.shared} {
		assert.True(t, allowed("google", id), "a wired account syncs again at the next cycle")
	}
	// Unwired at start, they cannot sync until the next start: still stopped,
	// so their purge leases stay held instead of running out unsynced.
	sinceStart := googleAccountSyncAllowed(ws, f.database, unwired)
	assert.False(t, sinceStart("google", f.personal))
	assert.False(t, sinceStart("google", f.legacy))
	assert.True(t, sinceStart("google", f.company))
	_, gm = wireGoogleSyncers(context.Background(), f.cfg, f.database, legacyImport{}, quietTestLogger())
	assert.Len(t, gm, 5, "allowed again: every account wires at the next daemon start")
}

// A re-login (`google login --account`) of a stopped own project is refused
// before the browser, and `gmail sync` / `calendar sync` skip it with the
// policy's reason; a company account still signs in.
func TestOwnProjectPolicy_RefusesReloginAndCLISync(t *testing.T) {
	h := newGoogleAddHarness(t, "bob@example.org")
	ws := h.cfg.WorkspaceDir()
	slug, err := company.SavePersonal(company.NewStore(ws), "", "bob@example.org",
		companybundle.Google{ClientID: ownClientID, ClientSecret: "own-secret"})
	require.NoError(t, err)
	own, err := h.database.CreateGoogleAccount(db.GoogleAccount{Email: "bob@example.org", CompanySlug: slug, CalendarEnabled: true, GmailEnabled: true})
	require.NoError(t, err)
	require.NoError(t, calendar.NewAccountTokenStore(ws, own).Save(&calendar.OAuthToken{RefreshToken: "rt"}))
	policytest.Set(t, map[string]any{"AllowOwnGoogleProject": false})

	c, out := cmdWithFlags(t, googleLoginCmd, map[string]string{"account": strconv.FormatInt(own, 10)})
	require.ErrorIs(t, runGoogleLogin(c, nil), policy.ErrNotAllowed, out.String())
	assert.Zero(t, h.loginCalls)

	c, out = cmdWithFlags(t, gmailSyncCmd, nil)
	require.NoError(t, runGmailSync(c, nil))
	assert.Contains(t, out.String(), "AllowOwnGoogleProject")
	assert.Contains(t, out.String(), "No connected Gmail accounts to sync")
	c, out = cmdWithFlags(t, calendarSyncCmd, nil)
	require.NoError(t, runCalendarSync(c, nil))
	assert.Contains(t, out.String(), "AllowOwnGoogleProject")

	saveCompany(t, ws, companySample("Acme"))
	work, err := h.database.CreateGoogleAccount(db.GoogleAccount{Email: "a@example.com", CompanySlug: "acme", GmailEnabled: true})
	require.NoError(t, err)
	c, out = cmdWithFlags(t, googleLoginCmd, map[string]string{"account": strconv.FormatInt(work, 10)})
	require.NoError(t, runGoogleLogin(c, nil), out.String())
	assert.Equal(t, 1, h.loginCalls)
}

// A company directory that cannot be read stops a tied account while the
// policy forbids own projects (fail closed); with the policy off nothing is
// read and nothing stops.
func TestOwnProjectPolicy_UnreadableStoreFailsClosed(t *testing.T) {
	f := newOwnProjectFixture(t)
	ws := f.cfg.WorkspaceDir()
	dir := company.NewStore(ws).Dir
	require.NoError(t, os.Chmod(dir, 0o000))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	a, err := f.database.GetGoogleAccount(f.company)
	require.NoError(t, err)

	stopped, err := googleOwnProjectStopped(policy.Normalize(nil), ws, a)
	require.NoError(t, err)
	assert.False(t, stopped)
	stopped, err = googleOwnProjectStopped(policy.Normalize(map[string]any{"AllowOwnGoogleProject": false}), ws, a)
	require.Error(t, err, "the real problem, not the policy's text")
	assert.True(t, stopped)

	// The daemon wires it not, and shows the real error on the row.
	policytest.Set(t, map[string]any{"AllowOwnGoogleProject": false})
	stubGoogleClients(t, nil, nil)
	_, gm := wireGoogleSyncers(context.Background(), f.cfg, f.database, legacyImport{}, quietTestLogger())
	for _, s := range gm {
		assert.NotEqual(t, f.company, s.AccountID())
	}
	a, err = f.database.GetGoogleAccount(f.company)
	require.NoError(t, err)
	assert.Equal(t, "error", a.Status)
	assert.Contains(t, a.Error, "reading companies")
}

// A tied account whose company is not stored (a deleted or damaged file)
// counts as stopped while own projects are forbidden: its client could
// otherwise come from the credentials file written at sign-in.
func TestOwnProjectPolicy_UnknownCompanyFailsClosed(t *testing.T) {
	f := newOwnProjectFixture(t)
	ws := f.cfg.WorkspaceDir()
	id, err := f.database.CreateGoogleAccount(db.GoogleAccount{Label: "orphan", CompanySlug: "gone", GmailEnabled: true})
	require.NoError(t, err)
	a, err := f.database.GetGoogleAccount(id)
	require.NoError(t, err)

	stopped, err := googleOwnProjectStopped(policy.Normalize(map[string]any{"AllowOwnGoogleProject": false}), ws, a)
	require.Error(t, err)
	assert.True(t, stopped)
	policytest.Set(t, map[string]any{"AllowOwnGoogleProject": false})
	assert.False(t, googleAccountSyncAllowed(ws, f.database, nil)("google", id))
}

// The daemon verdict: a row it cannot read is stopped for the pass (a
// transient error never lets a stopped account's inactivity purge in); a
// row that is gone is allowed (its removed-account lease runs).
func TestOwnProjectPolicy_UnreadableRowStopsGoneRowAllowed(t *testing.T) {
	f := newOwnProjectFixture(t)
	policytest.Set(t, map[string]any{"AllowOwnGoogleProject": false})
	allowed := googleAccountSyncAllowed(f.cfg.WorkspaceDir(), f.database, nil)
	assert.True(t, allowed("google", 9999), "gone")
	require.NoError(t, f.database.Close())
	assert.False(t, allowed("google", f.company), "unreadable")
}

// `google add --company <personal slug>` is an own project too: refused
// while own projects are forbidden, before the browser.
func TestGoogleAddCompany_PersonalSlugRefusedByPolicy(t *testing.T) {
	h := newGoogleAddHarness(t, "bob@example.org")
	slug, err := company.SavePersonal(company.NewStore(h.cfg.WorkspaceDir()), "", "bob@example.org",
		companybundle.Google{ClientID: ownClientID, ClientSecret: "own-secret"})
	require.NoError(t, err)
	policytest.Set(t, map[string]any{"AllowOwnGoogleProject": false})
	c, out := cmdWithFlags(t, googleAddCmd, map[string]string{"company": slug, "gmail": "true"})

	require.ErrorIs(t, runGoogleAdd(c, nil), policy.ErrNotAllowed, out.String())
	assert.Zero(t, h.loginCalls)
}

// A re-tie the grant does not cover is refused before the personal bundle
// is stored: nothing is left behind.
func TestGoogleAddClientID_RefusedRetieStoresNoBundle(t *testing.T) {
	h := newGoogleAddHarness(t, "bob@example.org")
	policytest.Set(t, nil)
	ws := h.cfg.WorkspaceDir()
	id, err := h.database.CreateGoogleAccount(db.GoogleAccount{Email: "bob@example.org", GmailEnabled: true, CalendarEnabled: true})
	require.NoError(t, err)
	require.NoError(t, calendar.NewAccountTokenStore(ws, id).Save(&calendar.OAuthToken{RefreshToken: "shared-refresh"}))
	c, out := cmdWithFlags(t, googleAddCmd, map[string]string{"client-id": ownClientID, "client-secret-stdin": "true", "gmail": "true"})
	c.SetIn(strings.NewReader("own-secret\n"))

	require.Error(t, runGoogleAdd(c, nil), out.String())

	entries, _, err := company.NewStore(ws).LoadAll("")
	require.NoError(t, err)
	assert.Empty(t, entries)
	a, err := h.database.GetGoogleAccount(id)
	require.NoError(t, err)
	assert.Empty(t, a.CompanySlug)
}

// ownGoogleJSONResult runs `google add --client-id … --json` and decodes its
// last stdout line (the sign-in's own lines come before it).
func ownGoogleJSONResult(t *testing.T) (companyCheckResult, error) {
	t.Helper()
	c, out := cmdWithFlags(t, googleAddCmd, map[string]string{
		"client-id": ownClientID, "client-secret-stdin": "true", "gmail": "true", "calendar": "true", "json": "true",
	})
	c.SetIn(strings.NewReader("own-secret\n"))
	err := runGoogleAdd(c, nil)
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	var res companyCheckResult
	if err == nil {
		require.NoError(t, json.Unmarshal([]byte(lines[len(lines)-1]), &res), out.String())
	}
	return res, err
}

// TestGoogleAddClientIDJSON_OK: the Desktop's own-project page reads one
// result line — the new row and the signed-in address for its done line.
func TestGoogleAddClientIDJSON_OK(t *testing.T) {
	h := newGoogleAddHarness(t, "bob@example.org")
	policytest.Set(t, nil)

	res, err := ownGoogleJSONResult(t)

	require.NoError(t, err)
	accounts, err := h.database.ListGoogleAccounts()
	require.NoError(t, err)
	require.Len(t, accounts, 1)
	assert.Equal(t, checkOK, res.Result)
	assert.Equal(t, accounts[0].ID, res.AccountID)
	assert.Equal(t, "bob@example.org", res.Email)
	assert.Equal(t, "bob-example-org", res.Slug)
	assert.Empty(t, res.NotGranted)
}

// A consent that left Gmail unapproved is still a connection (Calendar),
// and the result line says what was not granted.
func TestGoogleAddClientIDJSON_PartialGrantNamesTheMissingService(t *testing.T) {
	h := newGoogleAddHarness(t, "bob@example.org")
	policytest.Set(t, nil)
	googleOAuthLogin = func(context.Context, calendar.GoogleOAuthConfig, io.Writer, ...calendar.LoginOptions) (*calendar.OAuthToken, error) {
		return &calendar.OAuthToken{AccessToken: "a", RefreshToken: "r", Scope: calendar.ScopeCalendarReadonly}, nil
	}

	res, err := ownGoogleJSONResult(t)

	require.NoError(t, err)
	assert.Equal(t, checkOK, res.Result)
	assert.Equal(t, []string{"gmail"}, res.NotGranted)
	assert.Empty(t, res.Email, "no Gmail, no address")
	accounts, err := h.database.ListGoogleAccounts()
	require.NoError(t, err)
	require.Len(t, accounts, 1)
}

// TestGoogleAddClientIDJSON_FailuresStoreNothing: a refused client, an
// unreachable Google and a stopped sign-in are a result line (rejected with
// Google's code, network, cancelled), never a stored bundle or a row; a
// refused re-tie is rejected with its code and leaves the row as it was.
func TestGoogleAddClientIDJSON_FailuresStoreNothing(t *testing.T) {
	cases := map[string]struct {
		login    error
		result   string
		code     string
		existing bool
	}{
		"rejected":  {login: errors.New(`token exchange failed (401): {"error": "invalid_client"}`), result: checkRejected, code: "invalid_client"},
		"network":   {login: &url.Error{Op: "Post", URL: "https://oauth2.googleapis.com/token", Err: errors.New("timeout")}, result: checkNetwork},
		"cancelled": {login: context.Canceled, result: checkCancelled},
		"narrow":    {result: checkRejected, code: "grant_too_narrow", existing: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h := newGoogleAddHarness(t, "bob@example.org")
			policytest.Set(t, nil)
			if tc.login != nil {
				googleOAuthLogin = func(context.Context, calendar.GoogleOAuthConfig, io.Writer, ...calendar.LoginOptions) (*calendar.OAuthToken, error) {
					return nil, tc.login
				}
			}
			var existing int64
			if tc.existing {
				var err error
				existing, err = h.database.CreateGoogleAccount(db.GoogleAccount{Email: "bob@example.org", GmailEnabled: true, CalendarEnabled: true})
				require.NoError(t, err)
				// The consent grants Gmail only: it cannot replace the row's Calendar.
				googleOAuthLogin = func(context.Context, calendar.GoogleOAuthConfig, io.Writer, ...calendar.LoginOptions) (*calendar.OAuthToken, error) {
					return &calendar.OAuthToken{AccessToken: "a", RefreshToken: "r", Scope: gmail.ScopeGmailReadonly}, nil
				}
			}

			res, err := ownGoogleJSONResult(t)

			require.NoError(t, err)
			assert.Equal(t, tc.result, res.Result)
			assert.Equal(t, tc.code, res.Code)
			assert.Zero(t, res.AccountID)
			entries, _, err := company.NewStore(h.cfg.WorkspaceDir()).LoadAll("")
			require.NoError(t, err)
			assert.Empty(t, entries, "no personal bundle")
			accounts, err := h.database.ListGoogleAccounts()
			require.NoError(t, err)
			if tc.existing {
				require.Len(t, accounts, 1)
				assert.Equal(t, existing, accounts[0].ID)
				assert.Empty(t, accounts[0].CompanySlug)
			} else {
				assert.Empty(t, accounts)
			}
		})
	}
}

// --json is the own-project page's answer: without --client-id it is a
// usage error, before any browser.
func TestGoogleAddJSON_NeedsClientID(t *testing.T) {
	h := newGoogleAddHarness(t, "bob@example.org")
	c, _ := cmdWithFlags(t, googleAddCmd, map[string]string{"json": "true", "gmail": "true"})
	require.Error(t, runGoogleAdd(c, nil))
	assert.Zero(t, h.loginCalls)
}

// TestGoogleAccountsJSON_OwnProject: `own_project` follows
// company.IsOwnProject — the personal bundle's row and the untied legacy
// credentials row, never a company, bridged corp or shared-client row.
func TestGoogleAccountsJSON_OwnProject(t *testing.T) {
	f := newOwnProjectFixture(t)
	all, err := f.database.ListGoogleAccounts()
	require.NoError(t, err)
	var buf bytes.Buffer

	require.NoError(t, writeGoogleAccountsJSON(&buf, f.cfg.WorkspaceDir(), all))

	var rows []googleAccountJSON
	require.NoError(t, json.Unmarshal(buf.Bytes(), &rows))
	own := map[int64]bool{}
	for _, r := range rows {
		own[r.ID] = r.OwnProject
	}
	assert.Equal(t, map[int64]bool{f.personal: true, f.legacy: true, f.company: false, f.bridged: false, f.shared: false}, own)

	// An unreadable company directory is an error, never "not own".
	dir := filepath.Join(f.cfg.WorkspaceDir(), "company")
	require.NoError(t, os.Rename(dir, dir+".moved"))
	require.NoError(t, os.WriteFile(dir, []byte("not a directory"), 0o600))
	buf.Reset()
	require.Error(t, writeGoogleAccountsJSON(&buf, f.cfg.WorkspaceDir(), all))
	assert.Empty(t, buf.String(), "no rows printed")
}

// stubGoogleAccountLogin answers googleAccountLogin from logins by refresh
// token (an unknown token fails) and records each client it was asked
// through.
func stubGoogleAccountLogin(t *testing.T, logins map[string]string) *[]calendar.GoogleOAuthConfig {
	t.Helper()
	var asked []calendar.GoogleOAuthConfig
	orig := googleAccountLogin
	t.Cleanup(func() { googleAccountLogin = orig })
	googleAccountLogin = func(_ context.Context, c calendar.GoogleOAuthConfig, refresh string) (string, error) {
		asked = append(asked, c)
		if login, ok := logins[refresh]; ok {
			return login, nil
		}
		return "", errors.New("invalid_grant")
	}
	return &asked
}

// The detail-level Use my own Google project (no --account, #2522): a
// healthy Calendar-only row has no address on record, but its own token
// signs in as the grant's login, so that row moves onto the own project —
// one row, re-tied, with the address and the new token.
func TestGoogleAddClientID_FindsCalendarOnlyRowByItsLogin(t *testing.T) {
	h := newGoogleAddHarness(t, "bob@example.org")
	policytest.Set(t, nil)
	ws := h.cfg.WorkspaceDir()
	id, err := h.database.CreateGoogleAccount(db.GoogleAccount{CalendarEnabled: true})
	require.NoError(t, err)
	require.NoError(t, calendar.NewAccountTokenStore(ws, id).Save(&calendar.OAuthToken{RefreshToken: "shared-refresh"}))
	asked := stubGoogleAccountLogin(t, map[string]string{"shared-refresh": "Bob@example.org"})

	res, err := ownGoogleJSONResult(t)

	require.NoError(t, err)
	assert.Equal(t, checkOK, res.Result)
	assert.Equal(t, id, res.AccountID)
	assert.Equal(t, []calendar.GoogleOAuthConfig{{ClientID: "shared-google"}}, *asked, "asked through the row's own client")
	accounts, err := h.database.ListGoogleAccounts()
	require.NoError(t, err)
	require.Len(t, accounts, 1, "no second row")
	assert.Equal(t, "bob-example-org", accounts[0].CompanySlug)
	assert.Equal(t, "bob@example.org", accounts[0].Email)
	assert.True(t, accounts[0].CalendarEnabled)
	assert.True(t, accounts[0].GmailEnabled)
	tok, err := calendar.NewAccountTokenStore(ws, id).Load()
	require.NoError(t, err)
	assert.Equal(t, "company-refresh", tok.RefreshToken)
}

// A Calendar-only row of another login stays as it is and the grant adds
// its own row; a row whose token cannot answer is skipped with a warning.
func TestGoogleAddClientID_CalendarOnlyRowOfAnotherLoginKept(t *testing.T) {
	h := newGoogleAddHarness(t, "bob@example.org")
	policytest.Set(t, nil)
	ws := h.cfg.WorkspaceDir()
	carol, err := h.database.CreateGoogleAccount(db.GoogleAccount{CalendarEnabled: true})
	require.NoError(t, err)
	require.NoError(t, calendar.NewAccountTokenStore(ws, carol).Save(&calendar.OAuthToken{RefreshToken: "carol-refresh"}))
	revoked, err := h.database.CreateGoogleAccount(db.GoogleAccount{CalendarEnabled: true})
	require.NoError(t, err)
	require.NoError(t, calendar.NewAccountTokenStore(ws, revoked).Save(&calendar.OAuthToken{RefreshToken: "revoked-refresh"}))
	stubGoogleAccountLogin(t, map[string]string{"carol-refresh": "carol@example.org"})
	c, out := ownGoogleAddCmd(t, "own-secret")

	require.NoError(t, runGoogleAdd(c, nil), out.String())

	assert.Contains(t, out.String(), "could not tell which Google login account "+strconv.FormatInt(revoked, 10)+" is")
	accounts, err := h.database.ListGoogleAccounts()
	require.NoError(t, err)
	require.Len(t, accounts, 3)
	for _, a := range accounts[:2] {
		assert.Empty(t, a.Email)
		assert.Empty(t, a.CompanySlug)
	}
	assert.Equal(t, "bob@example.org", accounts[2].Email)
	tok, err := calendar.NewAccountTokenStore(ws, carol).Load()
	require.NoError(t, err)
	assert.Equal(t, "carol-refresh", tok.RefreshToken)
}

// A row with the grant's address on record is found by it: no row's token
// is asked.
func TestGoogleAddClientID_AddressMatchAsksNoToken(t *testing.T) {
	h := newGoogleAddHarness(t, "bob@example.org")
	policytest.Set(t, nil)
	ws := h.cfg.WorkspaceDir()
	blank, err := h.database.CreateGoogleAccount(db.GoogleAccount{CalendarEnabled: true})
	require.NoError(t, err)
	require.NoError(t, calendar.NewAccountTokenStore(ws, blank).Save(&calendar.OAuthToken{RefreshToken: "blank-refresh"}))
	id, err := h.database.CreateGoogleAccount(db.GoogleAccount{Email: "bob@example.org", GmailEnabled: true})
	require.NoError(t, err)
	asked := stubGoogleAccountLogin(t, map[string]string{"blank-refresh": "bob@example.org"})

	res, err := ownGoogleJSONResult(t)

	require.NoError(t, err)
	assert.Equal(t, id, res.AccountID)
	assert.Empty(t, *asked)
}

// A company sign-in moves a Calendar-only row of the same login too; a
// Calendar-only row on an own project the policy stops is never refreshed
// to ask (POLICY-03).
func TestGoogleAddCompany_FindsCalendarOnlyRowSkipsStoppedOwnProject(t *testing.T) {
	h := newGoogleAddHarness(t, "bob@example.org")
	ws := h.cfg.WorkspaceDir()
	saveCompany(t, ws, companySample("Acme"))
	policytest.Set(t, map[string]any{"AllowOwnGoogleProject": false})
	stopped, err := h.database.CreateGoogleAccount(db.GoogleAccount{CalendarEnabled: true})
	require.NoError(t, err)
	require.NoError(t, calendar.NewAccountTokenStore(ws, stopped).Save(&calendar.OAuthToken{RefreshToken: "own-refresh"}))
	require.NoError(t, calendar.NewCredentialStore(ws, stopped).Save(&calendar.Credentials{ClientID: ownClientID, ClientSecret: "own-secret"}))
	id, err := h.database.CreateGoogleAccount(db.GoogleAccount{CalendarEnabled: true})
	require.NoError(t, err)
	require.NoError(t, calendar.NewAccountTokenStore(ws, id).Save(&calendar.OAuthToken{RefreshToken: "shared-refresh"}))
	asked := stubGoogleAccountLogin(t, map[string]string{"own-refresh": "bob@example.org", "shared-refresh": "bob@example.org"})
	c, out := cmdWithFlags(t, googleAddCmd, map[string]string{"company": "acme", "gmail": "true", "calendar": "true"})

	require.NoError(t, runGoogleAdd(c, nil), out.String())

	assert.Equal(t, []calendar.GoogleOAuthConfig{{ClientID: "shared-google"}}, *asked, "only the shared row was asked")
	accounts, err := h.database.ListGoogleAccounts()
	require.NoError(t, err)
	require.Len(t, accounts, 2, "no new row")
	assert.Empty(t, accounts[0].CompanySlug, "the stopped row is untouched")
	assert.Equal(t, id, accounts[1].ID)
	assert.Equal(t, "acme", accounts[1].CompanySlug)
	assert.Equal(t, "bob@example.org", accounts[1].Email)
}

// A grant without Calendar never moves a Calendar-only row (it could not
// replace that row's grant): it adds a row as before, and no row's token is
// asked (#2522 review).
func TestGoogleAddCompany_GmailOnlyGrantAddsRowAsksNoToken(t *testing.T) {
	h := newGoogleAddHarness(t, "bob@example.org")
	ws := h.cfg.WorkspaceDir()
	saveCompany(t, ws, companySample("Acme"))
	policytest.Set(t, nil)
	id, err := h.database.CreateGoogleAccount(db.GoogleAccount{CalendarEnabled: true})
	require.NoError(t, err)
	require.NoError(t, calendar.NewAccountTokenStore(ws, id).Save(&calendar.OAuthToken{RefreshToken: "shared-refresh"}))
	asked := stubGoogleAccountLogin(t, map[string]string{"shared-refresh": "bob@example.org"})
	googleOAuthLogin = func(context.Context, calendar.GoogleOAuthConfig, io.Writer, ...calendar.LoginOptions) (*calendar.OAuthToken, error) {
		return &calendar.OAuthToken{AccessToken: "a", RefreshToken: "company-refresh", Scope: gmail.ScopeGmailReadonly}, nil
	}
	c, out := cmdWithFlags(t, googleAddCmd, map[string]string{"company": "acme", "gmail": "true"})

	require.NoError(t, runGoogleAdd(c, nil), out.String())

	assert.Empty(t, *asked)
	accounts, err := h.database.ListGoogleAccounts()
	require.NoError(t, err)
	require.Len(t, accounts, 2, "a new row, as before")
	assert.Empty(t, accounts[0].CompanySlug)
	assert.Equal(t, "bob@example.org", accounts[1].Email)
}

// A command stopped during the lookup (SIGTERM) ends with the context's
// error before any write: no row added, no bundle stored.
func TestGoogleAddClientID_CancelledLookupStoresNothing(t *testing.T) {
	h := newGoogleAddHarness(t, "bob@example.org")
	policytest.Set(t, nil)
	ws := h.cfg.WorkspaceDir()
	id, err := h.database.CreateGoogleAccount(db.GoogleAccount{CalendarEnabled: true})
	require.NoError(t, err)
	require.NoError(t, calendar.NewAccountTokenStore(ws, id).Save(&calendar.OAuthToken{RefreshToken: "shared-refresh"}))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	orig := googleAccountLogin
	t.Cleanup(func() { googleAccountLogin = orig })
	googleAccountLogin = func(ctx context.Context, _ calendar.GoogleOAuthConfig, _ string) (string, error) {
		cancel()
		return "", ctx.Err()
	}
	c, out := ownGoogleAddCmd(t, "own-secret")
	c.SetContext(ctx)

	require.ErrorIs(t, runGoogleAdd(c, nil), context.Canceled, out.String())

	accounts, err := h.database.ListGoogleAccounts()
	require.NoError(t, err)
	require.Len(t, accounts, 1)
	assert.Empty(t, accounts[0].CompanySlug)
	entries, _, err := company.NewStore(ws).LoadAll("")
	require.NoError(t, err)
	assert.Empty(t, entries)
}

// A row whose policy verdict cannot be read (its company is not stored
// while own projects are forbidden) is skipped with a warning and never
// asked; purged rows are not asked either.
func TestGoogleAddCompany_UnreadableVerdictAndPurgedRowsNotAsked(t *testing.T) {
	h := newGoogleAddHarness(t, "bob@example.org")
	ws := h.cfg.WorkspaceDir()
	saveCompany(t, ws, companySample("Acme"))
	policytest.Set(t, map[string]any{"AllowOwnGoogleProject": false})
	gone, err := h.database.CreateGoogleAccount(db.GoogleAccount{CalendarEnabled: true, CompanySlug: "gone"})
	require.NoError(t, err)
	require.NoError(t, calendar.NewAccountTokenStore(ws, gone).Save(&calendar.OAuthToken{RefreshToken: "gone-refresh"}))
	purged, err := h.database.CreateGoogleAccount(db.GoogleAccount{CalendarEnabled: true})
	require.NoError(t, err)
	require.NoError(t, calendar.NewAccountTokenStore(ws, purged).Save(&calendar.OAuthToken{RefreshToken: "purged-refresh"}))
	_, err = h.database.Exec(`UPDATE google_accounts SET status = 'purged' WHERE id = ?`, purged)
	require.NoError(t, err)
	asked := stubGoogleAccountLogin(t, map[string]string{"gone-refresh": "bob@example.org", "purged-refresh": "bob@example.org"})
	c, out := cmdWithFlags(t, googleAddCmd, map[string]string{"company": "acme", "gmail": "true", "calendar": "true"})

	require.NoError(t, runGoogleAdd(c, nil), out.String())

	assert.Empty(t, *asked)
	assert.Contains(t, out.String(), "could not tell whether google account "+strconv.FormatInt(gone, 10)+" may sign in")
	accounts, err := h.database.ListGoogleAccounts()
	require.NoError(t, err)
	require.Len(t, accounts, 3)
	assert.Equal(t, "gone", accounts[0].CompanySlug)
}

// The matched Calendar-only row is checked as a named one: while its purge
// runs the grant is refused (purge_running) and no row is added.
func TestGoogleAddClientID_FoundRowPurgeRunningRefused(t *testing.T) {
	h := newGoogleAddHarness(t, "bob@example.org")
	policytest.Set(t, nil)
	ws := h.cfg.WorkspaceDir()
	id, err := h.database.CreateGoogleAccount(db.GoogleAccount{CalendarEnabled: true})
	require.NoError(t, err)
	require.NoError(t, calendar.NewAccountTokenStore(ws, id).Save(&calendar.OAuthToken{RefreshToken: "shared-refresh"}))
	startRunningPurge(t, h.database, "google", id)
	stubGoogleAccountLogin(t, map[string]string{"shared-refresh": "bob@example.org"})

	res, err := ownGoogleJSONResult(t)

	require.NoError(t, err)
	assert.Equal(t, checkRejected, res.Result)
	assert.Equal(t, "purge_running", res.Code)
	accounts, err := h.database.ListGoogleAccounts()
	require.NoError(t, err)
	require.Len(t, accounts, 1, "no row added")
	assert.Empty(t, accounts[0].CompanySlug)
	tok, err := calendar.NewAccountTokenStore(ws, id).Load()
	require.NoError(t, err)
	assert.Equal(t, "shared-refresh", tok.RefreshToken)
}
