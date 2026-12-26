package cmd

import (
	"context"
	"log"
	"slices"
	gosync "sync"

	"watchtower/internal/calendar"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/gmail"
	"watchtower/internal/policy"
)

// googleRetry wires the Google accounts daemon start skipped because the
// sign-in store was not available (wireGoogleSyncers).
type googleRetry struct {
	cfg      *config.Config
	database *db.DB
	logger   *log.Logger
	stopped  gosync.Map // ids the policy dropped from the retry, never wired
}

// wire is the daemon's GoogleWirer. The rows are read again: an account
// removed meanwhile drops out, and so does one the policy stops now. When
// they cannot be read, every id waits for the next cycle.
func (r *googleRetry) wire(ctx context.Context, ids []int64) ([]*calendar.Syncer, []*gmail.Syncer, []int64) {
	// The first account's token may still be in the old single-account file:
	// its move needs the store too, so it failed at daemon start as well.
	if _, err := ensureLegacyGoogleAccount(ctx, r.cfg, r.database, r.logger); err != nil {
		r.logger.Printf("google: failed to seed legacy account: %v", err)
		return nil, nil, ids
	}
	accounts, err := r.database.ListGoogleAccounts()
	if err != nil {
		r.logger.Printf("google: failed to list accounts: %v", err)
		return nil, nil, ids
	}
	accounts = slices.DeleteFunc(accounts, func(a db.GoogleAccount) bool { return !slices.Contains(ids, a.ID) })
	for id := range googleAccountsStopped(policy.Current(), r.cfg.WorkspaceDir(), accounts) {
		r.stopped.Store(id, true)
	}
	return wireGoogleAccounts(ctx, r.cfg, r.database, accounts, r.logger)
}

// allowed is next, and false for an account the policy dropped from the
// retry: it is not wired, so it stays stopped (its purge leases held) until
// the next start wires it, as googleAccountSyncAllowed's unwired ones.
func (r *googleRetry) allowed(next func(source string, id int64) bool) func(source string, id int64) bool {
	return func(source string, id int64) bool {
		if _, stopped := r.stopped.Load(id); stopped && source == "google" {
			return false
		}
		return next(source, id)
	}
}

// googleSignInState is a Google account's sign-in in the status commands.
func googleSignInState(has bool, err error) string {
	switch {
	case err != nil:
		return "unknown"
	case has:
		return "connected"
	}
	return "token missing"
}
