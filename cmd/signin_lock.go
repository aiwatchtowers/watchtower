package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"watchtower/internal/calendar"
	"watchtower/internal/db"
	"watchtower/internal/externalmcp"
	"watchtower/internal/imap"
	"watchtower/internal/oauthclient"
	"watchtower/internal/secretstore"
)

// signInLockTimeout bounds the wait for an account's sign-in lock
// (secretstore.Item.Lock) held by another process, as a rule a refresh. A var
// for the tests.
var signInLockTimeout = time.Minute

// lockSignIn takes an account's sign-in lock, waiting at most
// signInLockTimeout, and returns its release. A command without a context
// waits as long.
func lockSignIn(ctx context.Context, lock func(context.Context) (func(), error)) (func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, signInLockTimeout)
	defer cancel()
	return lock(ctx)
}

// removeSignIn runs del, which deletes a sign-in and then marks or deletes its
// account row, under the account's lock: a refresh in flight ends first and
// its save is deleted with the rest, and one that waited finds no sign-in and
// sends nothing. When the lock is not free in time, del does not run and the
// account stays whole.
func removeSignIn(ctx context.Context, lock func(context.Context) (func(), error), del func() error) error {
	unlock, err := lockSignIn(ctx, lock)
	if err != nil {
		return fmt.Errorf("its sign-in is in use, so nothing was removed (run it again): %w", err)
	}
	defer unlock()
	return del()
}

// signInRevokeTimeout bounds a removal's request to revoke the grant. The
// removal holds the sign-in's lock meanwhile, and a refresh, or a chat launch,
// waits for it.
const signInRevokeTimeout = 10 * time.Second

// revokeContext is ctx (nil: none) for at most signInRevokeTimeout.
func revokeContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithTimeout(ctx, signInRevokeTimeout)
}

// revokeGoogleGrant revokes a grant whose saved token was just deleted. It
// runs although ctx has ended: no later run has the token to revoke it with.
func revokeGoogleGrant(ctx context.Context, refreshToken string) error {
	if ctx != nil {
		ctx = context.WithoutCancel(ctx)
	}
	ctx, cancel := revokeContext(ctx)
	defer cancel()
	return calendar.Revoke(ctx, refreshToken)
}

// strictStop is an error when a strict removal must stop because of loadErr,
// what reading the sign-in under its lock gave: it cannot be read now
// (secretstore.ErrUnavailable). An always-on removal is strict: with no one to
// see a warning, it waits for the next apply rather than delete a grant it
// could not revoke. The owner's own command warns and goes on.
func strictStop(strict bool, loadErr error) error {
	if strict && errors.Is(loadErr, secretstore.ErrUnavailable) {
		return fmt.Errorf("reading its sign-in, so its account stays: %w", loadErr)
	}
	return nil
}

// saveEmailSignIn saves a new mail account's credentials and, when it has
// one, its own Microsoft client, in one hold of the account's lock: a refresh
// reads both or neither, and one in flight cannot write its token over them.
// The account must still be there. When a save fails, what was saved is
// deleted again; a failure of that is a warning.
func saveEmailSignIn(ctx context.Context, database *db.DB, workspaceDir string, id int64, creds *imap.Credentials, client *oauthclient.Client, warnOut io.Writer) error {
	store := imap.NewCredentialStore(workspaceDir, id)
	unlock, err := lockSignIn(ctx, store.Lock)
	if err != nil {
		return fmt.Errorf("saving credentials: %w", err)
	}
	defer unlock()
	if _, err := database.GetEmailAccount(id); err != nil {
		return fmt.Errorf("saving credentials: reading account %d: %w", id, err)
	}
	err = store.Save(creds)
	if err != nil {
		err = fmt.Errorf("saving credentials: %w", err)
	} else if client != nil {
		if err = oauthclient.NewStore(workspaceDir, outlookClientVendor, id).Save(*client); err != nil {
			err = fmt.Errorf("saving the account's Microsoft client: %w", err)
		}
	}
	if err == nil {
		return nil
	}
	if delErr := deleteEmailSignIn(workspaceDir, id); delErr != nil {
		fmt.Fprintf(warnOut, "warning: %v\n", delErr)
	}
	return err
}

// deleteEmailSignIn deletes a mail account's credentials and its Microsoft
// client (Outlook only). The caller holds the account's lock.
func deleteEmailSignIn(workspaceDir string, id int64) error {
	if err := imap.NewCredentialStore(workspaceDir, id).Delete(); err != nil {
		return fmt.Errorf("deleting the account's mail sign-in: %w", err)
	}
	if err := oauthclient.NewStore(workspaceDir, outlookClientVendor, id).Delete(); err != nil {
		return fmt.Errorf("deleting the account's Microsoft client: %w", err)
	}
	return nil
}

// removeEmailAccount deletes mail account id: its sign-in, then its row.
func removeEmailAccount(ctx context.Context, workspaceDir string, database *db.DB, id int64) error {
	return removeSignIn(ctx, imap.NewCredentialStore(workspaceDir, id).Lock, func() error {
		if err := deleteEmailSignIn(workspaceDir, id); err != nil {
			return err
		}
		return database.DeleteEmailAccount(id)
	})
}

// saveConnectionGrant saves grant as connection id's sign-in, keeping the rest
// of its secret. It runs under the secret's lock, so a chat launch mid-refresh
// of the old grant cannot write it back over this one (applyOAuthCredentials),
// and saves nothing for a connection removed meanwhile.
func saveConnectionGrant(ctx context.Context, database *db.DB, workspaceDir string, id int64, grant *externalmcp.OAuthGrant) error {
	store := externalmcp.NewSecretStore(workspaceDir, id)
	lockCtx, cancel := context.WithTimeout(ctx, oauthLockWait)
	defer cancel()
	unlock, err := store.Lock(lockCtx)
	if err != nil {
		return fmt.Errorf("saving the new sign-in (run it again): %w", err)
	}
	defer unlock()
	if _, err := database.GetExternalConnection(id); err != nil {
		return fmt.Errorf("getting connection: %w", err)
	}
	secret, err := loadOrInitSecret(store)
	if err != nil {
		return err
	}
	secret.OAuth = grant
	if err := store.Save(secret); err != nil {
		return fmt.Errorf("saving secret: %w", err)
	}
	return nil
}
