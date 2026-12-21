package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	aohconfig "watchtower/internal/aoh/config"
	"watchtower/internal/aoh/host"
	"watchtower/internal/aoh/link"
	"watchtower/internal/aoh/oauth"
	"watchtower/internal/config"
	"watchtower/internal/db"
)

// The primary's runner publishes the config record and runs no sign-in
// flow; the always-on host's runner applies it and never gets a
// publisher: the primary is the record's only writer.
func TestAOHNeverWritesConfigRecord_RunnerTickers(t *testing.T) {
	d := db.OpenTestDB(t)
	cfg := &config.Config{ActiveWorkspace: "acme", Workspaces: map[string]*config.WorkspaceConfig{"acme": {}}}
	s := &aohRunnerStarter{
		oauth:    func(oauth.Zone) *oauth.Host { return &oauth.Host{} },
		settings: aohSettings(cfg, d, filepath.Join(t.TempDir(), "config.yaml"), t.TempDir(), log.New(io.Discard, "", 0), nil),
	}
	primary := s.tickers(&host.Config{Zone: "peer/x"}, link.RolePrimary, nil)
	require.Len(t, primary, 1)
	require.IsType(t, &aohconfig.Publisher{}, primary[0])

	aoh := s.tickers(&host.Config{Zone: "peer/x"}, link.RoleAOH, nil)
	require.Len(t, aoh, 2)
	require.IsType(t, &aohconfig.Applier{}, aoh[0])
	require.IsType(t, &aohOAuthTicker{}, aoh[1])
	for _, tk := range aoh {
		_, isPub := tk.(*aohconfig.Publisher)
		require.False(t, isPub)
	}

	// A role that is neither carries no settings ticker.
	for _, role := range []string{"", "standby", "phone"} {
		require.Empty(t, s.tickers(&host.Config{Zone: "peer/x"}, role, nil), role)
	}
}

// The applier's restart cancels the daemon's context with its cause, and
// the daemon then exits with the restart code (the systemd unit's
// Restart=on-failure starts it again); a plain shutdown keeps its error.
func TestAOHConfigRestartExit(t *testing.T) {
	ctx, stop := withAOHRestart(t.Context())
	defer stop()
	restart := aohRestartFrom(ctx)
	require.NotNil(t, restart)
	require.NoError(t, aohRestartExit(ctx, nil))

	restart("config changed")
	<-ctx.Done()
	var ec *exitCodeError
	require.ErrorAs(t, aohRestartExit(ctx, nil), &ec)
	require.Equal(t, aohRestartExitCode, ec.code)
	require.ErrorIs(t, ec, errAOHRestart)

	plain, stopPlain := withAOHRestart(t.Context())
	stopPlain()
	boom := errors.New("boom")
	require.ErrorIs(t, aohRestartExit(plain, boom), boom)
	require.Nil(t, aohRestartFrom(context.Background()))
}

// Credentials go before the row: a credential that cannot be deleted
// stops the removal with the row live, so the next apply retries it and a
// removed row never sits beside a usable credential.
func TestAOHRemoveAccount_CredentialsFirst(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	cfg, err := config.Load(flagConfig)
	require.NoError(t, err)
	d, err := db.Open(cfg.DBPath())
	require.NoError(t, err)
	defer d.Close()
	ws := cfg.WorkspaceDir()

	calID, err := d.CreateCalendarAccount(db.CalendarAccount{Provider: "ics"})
	require.NoError(t, err)
	mailID, err := d.CreateEmailAccount(db.EmailAccount{Provider: "imap", EmailAddress: "a@example.com", Security: "ssl"})
	require.NoError(t, err)
	// A non-empty directory where the credential file is: Delete fails.
	stuck := func(name string) string {
		p := filepath.Join(ws, name)
		require.NoError(t, os.MkdirAll(filepath.Join(p, "x"), 0o700))
		return p
	}
	calPath := stuck(fmt.Sprintf("caldav_credentials_%d.json", calID))
	mailPath := stuck(fmt.Sprintf("imap_credentials_%d.json", mailID))

	require.Error(t, aohRemoveAccount(t.Context(), cfg, d, "calendar", calID, io.Discard))
	_, err = d.GetCalendarAccount(calID)
	require.NoError(t, err, "the row went before its credentials")
	require.Error(t, aohRemoveAccount(t.Context(), cfg, d, "imap", mailID, io.Discard))
	_, err = d.GetEmailAccount(mailID)
	require.NoError(t, err, "the row went before its credentials")

	// Fixed: the retry finishes both, and a repeat is a no-op.
	require.NoError(t, os.RemoveAll(calPath))
	require.NoError(t, os.RemoveAll(mailPath))
	for range 2 {
		require.NoError(t, aohRemoveAccount(t.Context(), cfg, d, "calendar", calID, io.Discard))
		require.NoError(t, aohRemoveAccount(t.Context(), cfg, d, "imap", mailID, io.Discard))
	}
	_, err = d.GetCalendarAccount(calID)
	require.Error(t, err)
	_, err = d.GetEmailAccount(mailID)
	require.Error(t, err)
}
