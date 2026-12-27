package cmd

import (
	"context"
	"fmt"
	"log"
	"slices"

	"watchtower/internal/calendar"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/gmail"
	"watchtower/internal/policy"
	"watchtower/internal/purge"
	"watchtower/internal/secretstore"
)

// ensureLegacyGoogleAccount seeds google_accounts from a pre-multi-account
// single-user Google connection (google_token.json for Calendar,
// gmail_token.json for Gmail — either or both may exist, since a legacy
// install could have connected just one service via `google login
// --calendar`/`--gmail` alone). It migrates whichever legacy token file(s)
// exist into the first account's sign-in, which Calendar and Gmail share, so
// wireGoogleSyncers picks it up without a re-login.
//
// The migration guard is the token's existence, not the row's: migration
// 00043 itself seeds account #1's row (from calendar_calendars/gmail_messages
// evidence) whenever a real upgrading install has legacy Google data, so by
// the time this Go step runs the row usually already exists — only the
// token's move is still outstanding, since SQL can't touch files. A
// row-existence guard would make that move unreachable forever for every
// such install; keying on "does this account already have a token" instead
// makes the step naturally retry-able too — if a previous attempt failed
// partway, a later call sees the token still missing and tries again. When
// the store cannot tell (a locked Keychain) the move stops with the error:
// nothing is written or deleted, and a later call tries again.
//
// A DB that never had any Google connection (no row, no legacy token file)
// is a no-op returning (0, nil). Once a row exists (seeded by the migration,
// created here, or created by any other caller), it's returned regardless of
// whether a move happened — the "legacy" account this workspace has always
// used.
//
// Either way, before returning a nonzero id it makes a best-effort attempt to
// fill in the account's email via the Gmail profile API when the row doesn't
// have one yet and Gmail is enabled — legacy installs never persisted an
// email onto anything queryable from google_accounts (it lived in
// gmail.account_email, since retired). Failure there never fails the seed.
func ensureLegacyGoogleAccount(ctx context.Context, cfg *config.Config, database *db.DB, logger *log.Logger) (int64, error) {
	accounts, err := database.ListGoogleAccounts()
	if err != nil {
		return 0, err
	}

	calFile := legacyFile(calendar.LegacyTokenFile(cfg.WorkspaceDir()))
	gmFile := legacyFile(gmail.LegacyTokenFile(cfg.WorkspaceDir()))
	calExists, err := calFile.Exists()
	if err != nil {
		return 0, fmt.Errorf("checking the legacy google token: %w", err)
	}
	gmExists, err := gmFile.Exists()
	if err != nil {
		return 0, fmt.Errorf("checking the legacy gmail token: %w", err)
	}

	var id int64
	if len(accounts) > 0 {
		id = accounts[0].ID
	} else {
		if !calExists && !gmExists {
			return 0, nil
		}
		id, err = database.CreateGoogleAccount(db.GoogleAccount{
			CalendarEnabled: calExists,
			GmailEnabled:    gmExists,
		})
		if err != nil {
			return 0, err
		}
	}

	// The account's token comes from whichever legacy file exists —
	// calendar's wins when both are present (same OAuth grant; the other is
	// then a redundant copy and gets deleted). Skipped once the account has
	// its token (nothing left to migrate) or no legacy file remains.
	if calExists || gmExists {
		accountStore := calendar.NewAccountTokenStore(cfg.WorkspaceDir(), id)
		has, err := accountStore.Exists()
		if err != nil {
			return id, fmt.Errorf("migrating the legacy google token: %w", err)
		}
		if !has {
			if err := migrateLegacyGoogleToken(ctx, database, id, accountStore, calFile, gmFile, calExists, logger); err != nil {
				return id, err
			}
		} else {
			if err := finishLegacyGoogleMove(accountStore, calFile, gmFile); err != nil {
				logger.Printf("google: account %d: its old sign-in was not cleaned up: %v", id, err)
			}
		}
	}

	fillLegacyAccountEmail(ctx, cfg, database, id, logger)
	return id, nil
}

// finishLegacyGoogleMove deletes the old files once the account has its token,
// also those a move that was stopped after its save left. The calendar's file
// goes last: while it holds the account's grant, the next start knows the move
// is unfinished and deletes Gmail's too, whatever grant that one holds.
func finishLegacyGoogleMove(accountStore *calendar.TokenStore, calFile, gmFile legacyFile) error {
	cal, err := calFile.moved(accountStore.Item)
	if err != nil {
		return err
	}
	if cal == nil {
		return gmFile.DeleteIfMoved(accountStore.Item)
	}
	if err := cal.unchanged(); err != nil {
		return err
	}
	if err := gmFile.Delete(); err != nil {
		return err
	}
	return cal.delete()
}

// googleAccountEmailFetcher resolves accountID's email via the Gmail profile
// API. It is a package var seam so tests can stub out the live network call
// — fetchGoogleAccountEmail is the real, production implementation.
var googleAccountEmailFetcher = fetchGoogleAccountEmail

// fetchGoogleAccountEmail opens a Gmail client with refreshToken and returns
// the authenticated account's email address.
func fetchGoogleAccountEmail(ctx context.Context, workspaceDir string, account db.GoogleAccount, refreshToken string) (string, error) {
	googleCfg, _, err := resolveGoogleOAuthConfigForAccount(workspaceDir, account)
	if err != nil {
		return "", err
	}
	return googleGrantEmail(ctx, googleCfg, refreshToken)
}

// fillLegacyAccountEmail best-effort fills accountID's email when it is
// still blank and Gmail is enabled — a no-op (no network call) once the
// email is already known, Gmail isn't enabled, or no token is saved yet.
// Never fails the caller: lookup errors are logged and swallowed.
func fillLegacyAccountEmail(ctx context.Context, cfg *config.Config, database *db.DB, id int64, logger *log.Logger) {
	if id == 0 {
		return
	}
	acct, err := database.GetGoogleAccount(id)
	if err != nil || acct.Email != "" || !acct.GmailEnabled {
		return
	}
	if stopped, _ := googleOwnProjectStopped(policy.Current(), cfg.WorkspaceDir(), acct); stopped {
		return // no token refresh through an own project the policy stops
	}
	token, err := gmail.NewAccountTokenStore(cfg.WorkspaceDir(), id).Load()
	if err != nil || token.RefreshToken == "" {
		return
	}
	email, err := googleAccountEmailFetcher(ctx, cfg.WorkspaceDir(), acct, token.RefreshToken)
	if err != nil || email == "" {
		if err != nil {
			logger.Printf("google: account %d: failed to resolve email: %v", id, err)
		}
		return
	}
	if err := database.UpdateGoogleAccountConnection(id, email, acct.CalendarEnabled, acct.GmailEnabled); err != nil {
		logger.Printf("google: account %d: failed to persist resolved email: %v", id, err)
	}
}

// migrateLegacyGoogleToken moves the legacy token file into account id's
// sign-in under the account's token lock (lockGoogleToken),
// re-checking there that the account has no token yet, so it never
// interleaves with a login's save or a purge's delete (#2559). It never
// lands a token on an account the purge holds (purgeHoldsAccount: purged, a
// purge running, or held after a failed verify): the legacy files are then
// left where they are, unused — only this one-time move reads them, and
// `google remove` deletes them; the purge does not, since the legacy files
// map to an account only through this move.
func migrateLegacyGoogleToken(ctx context.Context, database *db.DB, id int64, accountStore *calendar.TokenStore, calFile, gmFile legacyFile, calExists bool, logger *log.Logger) error {
	unlock, err := lockGoogleToken(ctx, accountStore)
	if err != nil {
		return fmt.Errorf("migrating the legacy google token: %w", err)
	}
	defer unlock()
	if has, err := accountStore.Exists(); err != nil {
		return fmt.Errorf("migrating the legacy google token: %w", err)
	} else if has {
		return nil
	}
	held, err := purgeHoldsAccount(ctx, database, "google", id)
	if err != nil {
		return fmt.Errorf("migrating the legacy google token: %w", err)
	}
	if held {
		logger.Printf("google: legacy token left in place: the purge holds account %d", id)
		return nil
	}
	if calExists {
		if err := accountStore.CopyFile(string(calFile)); err != nil {
			logger.Printf("google: failed to migrate legacy calendar token: %v", err)
			return err
		}
		// What cannot be deleted now is deleted at the next start.
		if err := finishLegacyGoogleMove(accountStore, calFile, gmFile); err != nil {
			logger.Printf("google: account %d: its old sign-in was not cleaned up: %v", id, err)
		}
		return nil
	}
	if err := accountStore.ImportFile(string(gmFile)); err != nil {
		logger.Printf("google: failed to migrate legacy gmail token: %v", err)
		return err
	}
	return nil
}

// purgeHoldsAccount reports whether the purge holds the source's account id: status
// purged, a purge running, or a verify failure holding it (purge.Holds over
// one db.PurgeSnapshot, so a purge finishing between two reads is never
// missed); a ledger that cannot be read is ErrUnavailable, so the wiring
// marks nothing; a row gone meanwhile is an error, nothing moves. It differs from
// the daemon's refreshPurgeHold in one way: the verify hold
// (purge.VerifyHeld) counts whatever the purge switch says — the daemon
// applies it only with the purge on — because a token moved onto a held
// account would outlive the hold's reason.
func purgeHoldsAccount(ctx context.Context, database *db.DB, source string, id int64) (bool, error) {
	accounts, ledger, err := database.PurgeSnapshot(ctx)
	if err != nil {
		return false, fmt.Errorf("%w: reading the purge ledger: %w", secretstore.ErrUnavailable, err)
	}
	if !slices.ContainsFunc(accounts, func(a db.PurgeAccount) bool { return a.Source == source && a.ID == id }) {
		return false, fmt.Errorf("%s account %d is gone", source, id)
	}
	return purge.Holds(accounts, ledger, true)(source, id), nil
}
