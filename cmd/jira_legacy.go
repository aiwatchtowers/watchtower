package cmd

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/jira"
	"watchtower/internal/purge"
)

// ensureLegacyJiraAccount migrates a pre-multi-account Jira install into
// jira_accounts row #1: it moves the legacy jira_token.json into
// the account's sign-in and lifts the site identity (cloud_id / site_url /
// user_display_name) out of config.yaml onto the row. The config keys are
// left in place but frozen — nothing reads them any more.
//
// The guard is legacy-token-file existence, not row existence (the Google C1
// lesson): migration 00049 seeds row #1 only when synced Jira data exists, so
// a token-only install has a token but no row, while a synced install has a
// row (with empty cloud_id — SQL can't see config) and a token. Keying on the
// file handles both and makes the step naturally retry-able: once the token
// has moved, the step is a no-op forever.
//
// Returns (0, nil) as a clean no-op for an install that never connected Jira.
// Idempotent — called from daemon sync wiring, `jira add` (seed-then-create),
// and the `jira login`/`jira logout` legacy aliases.
func ensureLegacyJiraAccount(cfg *config.Config, database *db.DB, logger *log.Logger) (int64, error) {
	legacyPath := filepath.Join(cfg.WorkspaceDir(), "jira_token.json")
	if _, err := os.Stat(legacyPath); err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, fmt.Errorf("checking legacy jira token: %w", err)
	}

	accounts, err := database.ListJiraAccounts()
	if err != nil {
		return 0, fmt.Errorf("listing jira accounts: %w", err)
	}

	var acctID int64
	if len(accounts) == 0 {
		// Token-only install: the migration had no synced data to seed from.
		// `jira.user_display_name` is a historical misnomer — the legacy login
		// wrote the SITE name into it (`v.Set("jira.user_display_name",
		// site.Name)`), so it is the right source for site_name.
		acctID, err = database.CreateJiraAccount(db.JiraAccount{
			CloudID:  cfg.Jira.CloudID,
			SiteURL:  cfg.Jira.SiteURL,
			SiteName: cfg.Jira.UserDisplayName,
		})
		if err != nil {
			return 0, fmt.Errorf("creating legacy jira account: %w", err)
		}
	} else {
		// Synced install: migration 00049 seeded row #1 with empty identity.
		acctID = accounts[0].ID
		if accounts[0].CloudID == "" && cfg.Jira.CloudID != "" {
			if err := database.UpdateJiraAccountConnection(acctID,
				cfg.Jira.CloudID, cfg.Jira.SiteURL, cfg.Jira.UserDisplayName); err != nil {
				return 0, fmt.Errorf("filling legacy jira account identity: %w", err)
			}
		}
	}

	// Never clobber a per-account token that already exists: a workspace dir
	// restored from backup (or a hand-copied token) can carry both files, and
	// the live grant must win over the legacy leftover (the google_legacy
	// precedent guards the same way). A file with the account's own
	// grant is the rest of a move that was stopped after the save: deleted.
	store := jira.NewTokenStore(cfg.WorkspaceDir(), acctID)
	has, err := store.Exists()
	if err != nil {
		return acctID, fmt.Errorf("moving legacy jira token: %w", err)
	}
	if has {
		legacy := legacyFile(legacyPath)
		if err := legacy.DeleteIfMoved(store.Item); err != nil {
			logger.Printf("jira: account %d: comparing legacy jira_token.json: %v", acctID, err)
		}
		if left, err := legacy.Exists(); err != nil || left {
			logger.Printf("jira: account %d already has a token; leaving legacy jira_token.json in place", acctID)
		}
		return acctID, nil
	}
	if err := moveLegacyJiraToken(database, store, acctID, legacyPath, logger); err != nil {
		return acctID, fmt.Errorf("moving legacy jira token: %w", err)
	}
	return acctID, nil
}

// moveLegacyJiraToken moves the legacy file into store under the account's
// token lock, re-checking there that it has no token yet. An account the
// purge holds gets none: the file then stays, as migrateLegacyGoogleToken
// leaves Google's.
func moveLegacyJiraToken(database *db.DB, store *jira.TokenStore, id int64, legacyPath string, logger *log.Logger) error {
	ctx, cancel := context.WithTimeout(context.Background(), purge.TokenLockTimeout)
	defer cancel()
	unlock, err := store.Lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if has, err := store.Exists(); err != nil || has {
		return err
	}
	held, err := purgeHoldsAccount(ctx, database, "jira", id)
	if err != nil {
		return err
	}
	if held {
		logger.Printf("jira: legacy token left in place: the purge holds account %d", id)
		return nil
	}
	if err := store.ImportFile(legacyPath); err != nil {
		return err
	}
	logger.Printf("jira: migrated legacy single-account install to jira_accounts row %d", id)
	return nil
}
