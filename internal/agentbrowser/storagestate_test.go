package agentbrowser

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"testing"
	"time"
	"watchtower/internal/db"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func cookieValues(st StorageState) map[string]string {
	out := map[string]string{}
	for _, c := range st.Cookies {
		out[c.Name+"@"+c.Domain] = c.Value
	}
	return out
}

func saveLoginRow(t *testing.T, d *db.DB, domain string, st StorageState) {
	t.Helper()
	raw, err := json.Marshal(st)
	require.NoError(t, err)
	require.NoError(t, d.UpsertBrowserLogin(context.Background(), db.BrowserLogin{Domain: domain, StorageState: string(raw),
		Source: "session", UpdatedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}))
}

// blockingKeychain answers only when its context ends.
type blockingKeychain struct{}

func (blockingKeychain) ChromePassword(ctx context.Context) (string, error) {
	<-ctx.Done()
	return "", ctx.Err()
}

// Item 12: overlapping saved rows merge by age, the newest last, whatever
// order the database reads them in.
func TestSavedLoginsMergeNewestWins(t *testing.T) {
	f := newCLI(t)
	row := func(domain, value string, at time.Time) {
		raw, err := json.Marshal(StorageState{Cookies: []Cookie{{Name: "sid", Value: value, Domain: ".example.com", Path: "/"}}})
		require.NoError(t, err)
		require.NoError(t, f.d.UpsertBrowserLogin(context.Background(), db.BrowserLogin{Domain: domain,
			StorageState: string(raw), Source: "session", UpdatedAt: at}))
	}
	row("app.example.com", "new", time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)) // read first (by name)
	row("example.com", "old", time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	f.granted(t, optSaved, "example.com")
	assert.Equal(t, "new", cookieValues(f.installed(t))["sid@.example.com"])
}

func TestMergeAndCutState(t *testing.T) {
	a := StorageState{Cookies: []Cookie{{Name: "sid", Value: "a", Domain: ".example.com", Path: "/"}}}
	b := StorageState{Cookies: []Cookie{{Name: "sid", Value: "b", Domain: ".example.com", Path: "/"},
		{Name: "sid", Value: "c", Domain: ".example.com", Path: "/x"}}}
	got := mergeState(a, b)
	assert.Equal(t, []string{"b", "c"}, []string{got.Cookies[0].Value, got.Cookies[1].Value})

	st := StorageState{Cookies: []Cookie{
		{Name: "parent", Domain: ".example.com"}, {Name: "sub", Domain: "x.app.example.com"},
		{Name: "suffix", Domain: ".com"}, {Name: "other", Domain: ".notexample.com"}, {Name: "bad", Domain: "exa mple.com"},
	}}
	var names []string
	for _, c := range stateFor(st, []string{"app.example.com"}).Cookies {
		names = append(names, c.Name)
	}
	slices.Sort(names)
	assert.Equal(t, []string{"parent", "sub"}, names)

	// A host-only cookie (no leading dot) goes to its host alone: the
	// parent's is not copied into a subdomain's state.
	st = StorageState{Cookies: []Cookie{
		{Name: "hostonly", Domain: "example.com"}, {Name: "domain", Domain: ".example.com"},
		{Name: "own", Domain: "app.example.com"},
	}}
	names = nil
	for _, c := range stateFor(st, []string{"app.example.com"}).Cookies {
		names = append(names, c.Name)
	}
	slices.Sort(names)
	assert.Equal(t, []string{"domain", "own"}, names)
	assert.Len(t, stateFor(st, []string{"example.com"}).Cookies, 3)
}

// testdata/cookie_domains.json is the one rule for which cookies a grant gets:
// the Desktop's BrowserDomain.takesCookie is checked with the same cases, so a
// cookie the CLI sends is never one the Desktop drops.
func TestCookieFor_SharedFixture(t *testing.T) {
	raw, err := os.ReadFile("testdata/cookie_domains.json")
	require.NoError(t, err)
	var cases []struct {
		Case         string   `json:"case"`
		CookieDomain string   `json:"cookie_domain"`
		Granted      []string `json:"granted"`
		Sent         bool     `json:"sent"`
	}
	require.NoError(t, json.Unmarshal(raw, &cases))
	require.Len(t, cases, 20)
	for _, c := range cases {
		assert.Equal(t, c.Sent, cookieFor(c.CookieDomain, c.Granted), c.Case)
	}
}
