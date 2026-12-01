package cmd

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/company"
	"watchtower/internal/companybundle"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/policy/policytest"
)

func noShareDB() (*db.DB, error) { return nil, os.ErrNotExist }

func TestCompanyShare_StoredCompany(t *testing.T) {
	policytest.Set(t, nil)
	store := company.NewStore(t.TempDir())
	require.NoError(t, store.Save("acme", companySample("Acme")))
	var warn bytes.Buffer
	res, err := shareCompany(store, "", "acme", noShareDB, &warn)
	require.NoError(t, err)
	assert.Equal(t, "acme", res.Slug)
	assert.Equal(t, "Acme", res.Company)
	assert.Equal(t, company.ConnectLink(res.Code), res.Link)
	b, err := companybundle.Parse(res.Code, companybundle.OriginCode)
	require.NoError(t, err)
	assert.Equal(t, companySample("Acme"), b)
	assert.Equal(t, company.Invitation("Acme", res.Link, res.Code, ""), res.Invitation)
	assert.NotContains(t, res.Invitation, "slack://")
}

func TestCompanyShare_UnknownSlug(t *testing.T) {
	store := company.NewStore(t.TempDir())
	_, err := shareCompany(store, "", "globex", noShareDB, &bytes.Buffer{})
	assert.EqualError(t, err, "no company globex is stored (see 'watchtower company list')")

	require.NoError(t, os.MkdirAll(store.Dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(store.Dir, "beta.json"), []byte("{"), 0o600))
	_, err = shareCompany(store, "", "beta", noShareDB, &bytes.Buffer{})
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "is stored (see", "a damaged file is its own error")
}

func TestCompanyShare_ForcedCompany(t *testing.T) {
	store := company.NewStore(t.TempDir())
	forced := companyWire(t, companySample("Initech"))
	res, err := shareCompany(store, forced, "initech", noShareDB, &bytes.Buffer{})
	require.NoError(t, err)
	assert.Equal(t, forced, res.Code, "the forced wire as delivered")
	assert.Equal(t, "Initech", res.Company)
	entries, _ := os.ReadDir(store.Dir)
	assert.Empty(t, entries, "the forced company gets no stored file")
}

func TestCompanyShare_PersonalIsRefused(t *testing.T) {
	store := company.NewStore(t.TempDir())
	require.NoError(t, store.Save("me", companybundle.Bundle{V: 1, Company: "Me", Personal: true,
		Google: &companybundle.Google{ClientID: "1234-abcd.apps.googleusercontent.com", ClientSecret: "s"}}))
	_, err := shareCompany(store, "", "me", noShareDB, &bytes.Buffer{})
	assert.EqualError(t, err, "a personal Google project is not a company: there is no invitation for it")
}

func TestCompanyShare_SlackAppLinkOnlyWhenKnown(t *testing.T) {
	store := company.NewStore(t.TempDir())
	require.NoError(t, store.Save("acme", companySample("Acme"))) // Slack T0000 / 000.000
	path := filepath.Join(t.TempDir(), "watchtower.db")
	d, err := db.Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	open := func() (*db.DB, error) { return db.OpenExisting(path, time.Second) }

	res, err := shareCompany(store, "", "acme", open, &bytes.Buffer{})
	require.NoError(t, err)
	assert.Empty(t, res.SlackAppLink, "no setup row")
	assert.True(t, res.SlackAppLinkOK, "an unknown app is not a failed read")
	assert.Empty(t, res.SlackAppLinkError)

	require.NoError(t, d.InsertSlackAppSetup(db.SlackAppSetup{TeamID: "T0000", TeamName: "Acme", AppID: "A0ACME", ClientID: "999.999"}))
	res, err = shareCompany(store, "", "acme", open, &bytes.Buffer{})
	require.NoError(t, err)
	assert.Empty(t, res.SlackAppLink, "another client id is another app")

	require.NoError(t, d.SetSlackAppSetupApp("T0000", "A0ACME", "000.000"))
	res, err = shareCompany(store, "", "acme", open, &bytes.Buffer{})
	require.NoError(t, err)
	assert.Equal(t, "slack://app?team=T0000&id=A0ACME&tab=about", res.SlackAppLink)
	assert.Contains(t, res.Invitation, "Watchtower's app in Slack: "+res.SlackAppLink)

	require.NoError(t, d.SetSlackAppSetupApp("T0000", "", "000.000"))
	res, err = shareCompany(store, "", "acme", open, &bytes.Buffer{})
	require.NoError(t, err)
	assert.Empty(t, res.SlackAppLink, "a row without an app id")
}

func TestCompanyShare_DBUnreadableStillShares(t *testing.T) {
	store := company.NewStore(t.TempDir())
	require.NoError(t, store.Save("acme", companySample("Acme")))

	// Missing database.
	var warn bytes.Buffer
	res, err := shareCompany(store, "", "acme", noShareDB, &warn)
	require.NoError(t, err)
	assert.NotEmpty(t, res.Link)
	assert.NotEmpty(t, res.Code)
	assert.Empty(t, res.SlackAppLink)
	assert.Equal(t, 1, strings.Count(warn.String(), "\n"), "one line on stderr")
	assert.False(t, res.SlackAppLinkOK, "the envelope says the lookup failed")
	assert.Equal(t, os.ErrNotExist.Error(), res.SlackAppLinkError)

	// A closed handle: the read fails.
	d := db.OpenTestDB(t)
	require.NoError(t, d.Close())
	warn.Reset()
	res, err = shareCompany(store, "", "acme", func() (*db.DB, error) { return d, nil }, &warn)
	require.NoError(t, err)
	assert.NotEmpty(t, res.Code)
	assert.Empty(t, res.SlackAppLink)
	assert.Equal(t, 1, strings.Count(warn.String(), "\n"))
	assert.False(t, res.SlackAppLinkOK)
	assert.NotEmpty(t, res.SlackAppLinkError)

	// An older schema without the table.
	old := filepath.Join(t.TempDir(), "old.db")
	seed, err := db.Open(old)
	require.NoError(t, err)
	_, err = seed.Exec(`DROP TABLE slack_app_setups`)
	require.NoError(t, err)
	require.NoError(t, seed.Close())
	warn.Reset()
	res, err = shareCompany(store, "", "acme", func() (*db.DB, error) { return db.OpenExisting(old, time.Second) }, &warn)
	require.NoError(t, err)
	assert.NotEmpty(t, res.Code)
	assert.Empty(t, res.SlackAppLink)
	assert.Equal(t, 1, strings.Count(warn.String(), "\n"))
}

func shareCmd(slug string, asJSON bool) (*cobra.Command, *bytes.Buffer, *bytes.Buffer) {
	c := &cobra.Command{}
	c.Flags().Bool("json", asJSON, "")
	c.Flags().String("slug", slug, "")
	out, errOut := &bytes.Buffer{}, &bytes.Buffer{}
	c.SetOut(out)
	c.SetErr(errOut)
	return c, out, errOut
}

// dirSnapshot maps each file directly in dir to its mtime and content.
func dirSnapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	snap := map[string]string{}
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return snap
	}
	require.NoError(t, err)
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		info, err := e.Info()
		require.NoError(t, err)
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		require.NoError(t, err)
		snap[e.Name()] = info.ModTime().String() + "|" + string(raw)
	}
	return snap
}

func TestCompanyShare_WritesNothing(t *testing.T) {
	policytest.Set(t, nil)
	home := t.TempDir()
	t.Setenv("HOME", home)
	writeLegacyConfig(t, "")
	cfg, err := config.Load(flagConfig)
	require.NoError(t, err)
	store := company.NewStore(cfg.WorkspaceDir())
	require.NoError(t, store.Save("acme", companySample("Acme")))

	// No database file: none is created.
	before := dirSnapshot(t, cfg.WorkspaceDir())
	c, out, errOut := shareCmd("acme", true)
	require.NoError(t, runCompanyShare(c, nil))
	var got map[string]any
	require.NoError(t, json.Unmarshal(out.Bytes(), &got))
	assert.Equal(t, "", got["slack_app_link"])
	assert.Equal(t, false, got["slack_app_link_ok"], "the missing database is a failed lookup, not an unknown app")
	assert.NotEmpty(t, got["slack_app_link_error"])
	assert.NotEmpty(t, got["code"])
	assert.NotEmpty(t, errOut.String(), "one stderr line for the missing database")
	assert.Equal(t, before, dirSnapshot(t, cfg.WorkspaceDir()))
	_, statErr := os.Stat(cfg.DBPath())
	assert.True(t, os.IsNotExist(statErr), "no database file created")

	// With a database: bytes and mtime of the file stay, no migrate lock appears.
	d, err := db.Open(cfg.DBPath())
	require.NoError(t, err)
	require.NoError(t, d.InsertSlackAppSetup(db.SlackAppSetup{TeamID: "T0000", TeamName: "Acme", AppID: "A0ACME", ClientID: "000.000"}))
	require.NoError(t, d.Close())
	rawBefore, err := os.ReadFile(cfg.DBPath())
	require.NoError(t, err)
	infoBefore, err := os.Stat(cfg.DBPath())
	require.NoError(t, err)
	storeBefore := dirSnapshot(t, store.Dir)
	locksBefore, err := filepath.Glob(filepath.Join(cfg.WorkspaceDir(), "*.migrate.lock"))
	require.NoError(t, err)

	c, out, errOut = shareCmd("acme", true)
	require.NoError(t, runCompanyShare(c, nil))
	require.NoError(t, json.Unmarshal(out.Bytes(), &got))
	assert.Equal(t, "slack://app?team=T0000&id=A0ACME&tab=about", got["slack_app_link"])
	assert.Equal(t, true, got["slack_app_link_ok"])
	assert.Equal(t, "", got["slack_app_link_error"])
	assert.Empty(t, errOut.String())
	rawAfter, err := os.ReadFile(cfg.DBPath())
	require.NoError(t, err)
	infoAfter, err := os.Stat(cfg.DBPath())
	require.NoError(t, err)
	assert.Equal(t, rawBefore, rawAfter)
	assert.Equal(t, infoBefore.ModTime(), infoAfter.ModTime())
	locksAfter, err := filepath.Glob(filepath.Join(cfg.WorkspaceDir(), "*.migrate.lock"))
	require.NoError(t, err)
	assert.Equal(t, locksBefore, locksAfter, "no new migrate lock")
	assert.Equal(t, storeBefore, dirSnapshot(t, store.Dir), "the store is unchanged")
}

func TestCompanyShare_TextPrintsTheInvitation(t *testing.T) {
	policytest.Set(t, nil)
	t.Setenv("HOME", t.TempDir())
	writeLegacyConfig(t, "")
	cfg, err := config.Load(flagConfig)
	require.NoError(t, err)
	require.NoError(t, company.NewStore(cfg.WorkspaceDir()).Save("acme", companySample("Acme")))
	c, out, _ := shareCmd("acme", false)
	require.NoError(t, runCompanyShare(c, nil))
	assert.True(t, strings.HasPrefix(out.String(), "Connect Watchtower to Acme:\n"))
}

func TestCompanyShareRegistered(t *testing.T) {
	c, _, err := companyCmd.Find([]string{"share"})
	require.NoError(t, err)
	assert.Equal(t, "share", c.Name())
	assert.NotNil(t, c.Flags().Lookup("json"))
	assert.NotNil(t, c.Flags().Lookup("slug"))
}
