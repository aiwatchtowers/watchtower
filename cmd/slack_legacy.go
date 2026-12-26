package cmd

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"

	"watchtower/internal/config"
	"watchtower/internal/db"

	watchtowerslack "watchtower/internal/slack"

	"github.com/spf13/viper"
)

// ensureLegacySlackAccount seeds slack_accounts from a pre-multi-account
// single-workspace Slack connection, whose token lived in config.yaml
// (workspaces.<ws>.slack_token) rather than a file. It is idempotent and
// safe to call from the daemon sync wiring and every alias command.
//
// Two upgrading shapes land here:
//
//   - Token-only install (config token set, Slack never actually synced):
//     migration 00048 could NOT seed a row (it keys on synced current_user_id/
//     team id, which a token-only install lacks), so slack_accounts is empty.
//     This creates account #1.
//   - Synced install (config token set AND Slack data synced): migration 00048
//     already seeded row #1 from the workspace singleton, but the token is
//     still in config — only Go can move it to the store. This reuses the row.
//
// In BOTH shapes the outstanding work is the same: materialize the per-account
// token (the account's sign-in) so wireSlackSyncers finds a usable token,
// and blank the now-migrated config key. The guard for that work is the token's
// existence, not row existence — a row-existence guard would make the synced
// install's token migration unreachable forever (the Google C1 lesson), and
// keying on the token makes the step naturally retry-able if a prior attempt
// failed partway.
//
// A DB that never had any Slack connection (empty table, no config token) is a
// clean no-op returning (0, nil). Team info + the namespaced current_user_id
// are resolved best-effort from the token via auth.test/team.info; that step
// needs the network, so an offline call still migrates the token and just
// leaves team info to fill in on the next online call — it never fails the seed.
func ensureLegacySlackAccount(ctx context.Context, cfg *config.Config, database *db.DB, logger *log.Logger) (int64, error) {
	accounts, err := database.ListSlackAccounts()
	if err != nil {
		return 0, err
	}

	legacyToken := legacySlackConfigToken(cfg)

	var id int64
	if len(accounts) > 0 {
		id = accounts[0].ID
	} else {
		if legacyToken == "" {
			return 0, nil
		}
		id, err = database.CreateSlackAccount(db.SlackAccount{})
		if err != nil {
			return 0, err
		}
	}

	store := watchtowerslack.NewTokenStore(cfg.WorkspaceDir(), id)
	if legacyToken == "" {
		return id, nil // nothing in config to migrate
	}
	if has, err := store.Exists(); err != nil {
		return id, fmt.Errorf("slack account %d: migrating the config token: %w", id, err)
	} else if has {
		blankMovedSlackConfigToken(cfg, store, logger)
		return id, nil // already migrated (steady state / retry no-op)
	}

	// Best-effort identity resolution (network); the token migration
	// below must not depend on it.
	identity, resolveErr := resolveSlackIdentity(ctx, legacyToken)

	// Under the account's token lock (review #1426); another process that
	// migrated the token meanwhile wins, and this one leaves it alone. So
	// does a removal: the token it cleared does not come back.
	migrated := false
	err = withSlackTokenLock(ctx, store, func() error {
		if has, err := store.Exists(); err != nil || has {
			return err
		}
		if gone, err := slackConfigTokenGone(cfg, legacyToken); err != nil || gone {
			return err
		}
		migrated = true
		return store.Save(&watchtowerslack.Token{
			AccessToken: legacyToken,
			TeamID:      identity.TeamID,
			TeamName:    identity.TeamName,
			UserID:      identity.UserID,
		})
	})
	if err != nil {
		// The token wasn't saved -> wireSlackSyncers can't sync this
		// account. Surface the error like Google's failed move; a later
		// call retries since the token still isn't there.
		logger.Printf("slack: account %d: failed to migrate legacy token: %v", id, err)
		return id, err
	}
	if !migrated {
		return id, nil
	}

	if resolveErr == nil {
		if err := database.UpdateSlackAccountConnection(id, identity.TeamID, identity.TeamName, identity.TeamDomain,
			watchtowerslack.Namespace(id, identity.UserID)); err != nil {
			logger.Printf("slack: account %d: failed to record team info: %v", id, err)
		}
	} else {
		logger.Printf("slack: account %d: failed to resolve team info (will retry): %v", id, resolveErr)
	}

	blankSlackConfigToken(cfg, legacyToken, logger)
	return id, nil
}

// legacySlackConfigToken returns the active workspace's config-embedded Slack
// token, or "" when none is set (or the workspace has no config entry).
func legacySlackConfigToken(cfg *config.Config) string {
	ws, err := cfg.GetActiveWorkspace()
	if err != nil || ws == nil {
		return ""
	}
	return ws.SlackToken
}

// blankMovedSlackConfigToken clears the config token when store already holds
// it: a move that was stopped after the save left it, and it would sign the
// account in again after a removal. Any other token stays, one written since
// cfg was read too.
func blankMovedSlackConfigToken(cfg *config.Config, store *watchtowerslack.TokenStore, logger *log.Logger) {
	legacy := legacySlackConfigToken(cfg)
	if legacy == "" {
		return
	}
	token, err := store.Load()
	if err != nil {
		logger.Printf("slack: comparing the token in config.yaml: %v", err)
		return
	}
	if token != nil && token.AccessToken == legacy {
		blankSlackConfigToken(cfg, legacy, logger)
	}
}

// blankLegacySlackConfigToken clears the config token, whatever it is.
// Best-effort: old configs may be read-only, so a failure is logged, never
// fatal.
func blankLegacySlackConfigToken(cfg *config.Config, logger *log.Logger) {
	blankSlackConfigToken(cfg, "", logger)
}

func blankSlackConfigToken(cfg *config.Config, onlyIf string, logger *log.Logger) {
	if err := clearSlackConfigToken(cfg, onlyIf); err != nil {
		logger.Printf("slack: failed to blank legacy config token: %v", err)
	}
}

// readSlackConfigToken returns the active workspace's Slack token as the
// config file has it now, with the config it was read into and the token's
// key. Without a file the config is nil.
func readSlackConfigToken(cfg *config.Config) (token string, v *viper.Viper, key string, err error) {
	if flagConfig == "" {
		return "", nil, "", nil
	}
	if _, err := os.Stat(flagConfig); errors.Is(err, fs.ErrNotExist) {
		return "", nil, "", nil
	}
	v = viper.New()
	v.SetConfigFile(flagConfig)
	v.SetConfigType("yaml")
	if err := v.ReadInConfig(); err != nil {
		return "", nil, "", fmt.Errorf("reading config: %w", err)
	}
	key = "workspaces." + cfg.ActiveWorkspace + ".slack_token"
	return v.GetString(key), v, key, nil
}

// clearSlackConfigToken clears the token in the config file: any token, or
// only onlyIf when that is not empty.
func clearSlackConfigToken(cfg *config.Config, onlyIf string) error {
	keep := func(token string) bool { return token == "" || (onlyIf != "" && token != onlyIf) }
	// Checked once without the lock, so a config with nothing to blank (the
	// usual case, a read-only config dir included) takes no lock; checked
	// again inside it before the write.
	if token, _, _, err := readSlackConfigToken(cfg); err != nil || keep(token) {
		return err
	}
	return config.WithWriteLock(flagConfig, func(lk *config.WriteLock) error {
		token, v, key, err := readSlackConfigToken(cfg)
		if err != nil || keep(token) {
			return err
		}
		v.Set(key, "")
		return writeConfigAtomic(lk, v, flagConfig)
	})
}

// slackConfigTokenGone reports whether the config file no longer has token: a
// removal cleared it after cfg was read. Without a file nothing was cleared, and
// a token from the environment never was in it.
func slackConfigTokenGone(cfg *config.Config, token string) (bool, error) {
	if token == os.Getenv("WATCHTOWER_SLACK_TOKEN") {
		return false, nil
	}
	now, v, _, err := readSlackConfigToken(cfg)
	return v != nil && now != token, err
}
