package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"

	"watchtower/internal/aoh/accounts"
	aohconfig "watchtower/internal/aoh/config"
	"watchtower/internal/aoh/host"
	"watchtower/internal/aoh/link"
	"watchtower/internal/aoh/oauth"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/linear"
	"watchtower/internal/slack"
)

// aohRestartExitCode is the daemon's exit code when the config record
// asked for a restart: non-zero, so the service manager's on-failure
// restart (the host's systemd unit: Restart=on-failure) starts it again
// and the start re-reads config.yaml, re-syncs the built-ins and rewires
// the syncers. 75 is EX_TEMPFAIL.
const aohRestartExitCode = 75

// errAOHRestart is the cause the daemon's context is cancelled with when
// an apply of the config record changed what the daemon reads at start.
var errAOHRestart = errors.New("aoh: the config record changed settings the daemon reads at start; restarting")

type aohRestartKey struct{}

// withAOHRestart derives the daemon's context the config applier can
// cancel to restart the daemon (aohRestartFrom); stop releases it.
func withAOHRestart(ctx context.Context) (out context.Context, stop context.CancelFunc) {
	c, cancel := context.WithCancelCause(ctx)
	restart := func(reason string) { cancel(fmt.Errorf("%w (%s)", errAOHRestart, reason)) }
	return context.WithValue(c, aohRestartKey{}, restart), func() { cancel(nil) }
}

// aohRestartFrom is ctx's restart (withAOHRestart); nil when it has none.
func aohRestartFrom(ctx context.Context) func(reason string) {
	f, _ := ctx.Value(aohRestartKey{}).(func(string))
	return f
}

// aohRestartExit turns the daemon's return into the restart exit code when
// the config applier stopped it, and passes err on otherwise.
func aohRestartExit(ctx context.Context, err error) error {
	if cause := context.Cause(ctx); errors.Is(cause, errAOHRestart) {
		return &exitCodeError{code: aohRestartExitCode, err: cause}
	}
	return err
}

// aohSettings builds the runner's `config` record ticker (T22) for the
// host's role: the primary publishes its settings, the always-on host
// applies them; any other role carries none (nil). Only the primary writes
// the record. restart (nil: none) restarts the daemon after an apply that
// changed what it reads only at start.
func aohSettings(cfg *config.Config, database *db.DB, configPath, hubDir string, logger *log.Logger, restart func(reason string)) func(role, zone string, ks oauth.Keys) host.Ticker {
	env := aohconfig.Env{DB: database.DB, ConfigPath: configPath, WorkspaceDir: cfg.WorkspaceDir()}
	logf := logger.Printf
	return func(role, zone string, ks oauth.Keys) host.Ticker {
		switch role {
		case link.RoleAOH:
			return &aohconfig.Applier{
				Env: env, HubDir: hubDir, Zone: zone, Keys: ks, Mapper: accounts.Mapper{}, Logf: logf, Restart: restart,
				RemoveAccount: func(ctx context.Context, source string, id int64) error {
					return aohRemoveAccount(ctx, cfg, database, source, id, logger.Writer())
				},
			}
		case link.RolePrimary:
			return &aohconfig.Publisher{Env: env, Zone: zone, Keys: ks, AccountKeys: accounts.Keys{}, Logf: logf}
		}
		return nil
	}
}

// aohRemoveAccount removes this host's account id of source the way the
// owner's remove command for that source does, sign-in first: its token,
// client and credentials go before its row is marked removed (Slack, Jira,
// Linear) or deleted (Google, mail, calendar), and a failed delete of one
// stops the removal, as does a grant to revoke that cannot be read now. So a crash part-way never leaves a
// removed row with a usable credential beside it, and the next apply, which
// still finds the account live, finishes it (every step is idempotent).
func aohRemoveAccount(ctx context.Context, cfg *config.Config, database *db.DB, source string, id int64, w io.Writer) error {
	ws := cfg.WorkspaceDir()
	switch source {
	case "slack":
		if err := signInReadable(slack.NewTokenStore(ws, id).Item); err != nil {
			return err
		}
		return removeSlackAccount(ctx, cfg, database, id, w, w)
	case "jira":
		return removeJiraAccount(ctx, cfg, database, id)
	case "google":
		_, err := removeGoogleAccount(ctx, cfg, database, id, w)
		return err
	case "linear":
		if err := signInReadable(linear.NewTokenStore(ws, id).Item); err != nil {
			return err
		}
		return removeLinearAccount(ctx, ws, database, id, w)
	case "imap":
		return removeEmailAccount(ctx, ws, database, id)
	case "calendar":
		return removeCalendarAccount(ctx, ws, database, id)
	}
	return fmt.Errorf("no removal for %s accounts", source)
}
