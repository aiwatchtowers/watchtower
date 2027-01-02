# Accepted security risks

Security findings the owner has already decided. Read this before reporting in the same area: a claim decided here is a new finding only when the code behind it changed, or when the claim goes further than the decision. Say then what is new.

Add an entry when the owner rejects or accepts a finding. Keep the id, the date, the decision and the reason.

## S-3: account sign-ins are not in the Keychain

Decided 2026-08-03. Finding withdrawn.

- The app runs a headless daemon and a standalone CLI. An ad-hoc signature changes with each build, so a Keychain access list breaks the same way macOS privacy grants do.
- The Keychain does not stop the main threat, malware that runs as the user and reads the login keychain.
- No rule we must meet asks for it: RFC 8252 and RFC 9700 do not cover storage on the device.

Since then account sign-ins moved from files into the encrypted database, each sealed on its own ([files-outside-db](../features/files-outside-db.md), [db-encryption](../features/db-encryption.md)). Files the app still writes are readable only by the owner. A new file with wider permissions is a finding.

## D-1: sign-out from Gmail does not delete the mail

Decided 2026-08-02.

- Google asks an app to delete data when the user asks, not each time access ends. Sign-out deletes the tokens at once and leaves the mail.
- Deletion is a separate, explicit action (`ClearGmailData` in `internal/db/gmail.go`). Removing a Google account runs it too.
- It resets no watermark. A reset of the sync watermark would download the deleted mail again; a reset of the memory one would thin out saved episodes; the inbox and composer ones are shared with other sources.
- It keeps knowledge the AI derived, memory included. A reference to a deleted message is safe, because references are checked only when they are written.
- The inbox key keeps the account id, not the mail address. An address can be empty or change, and `_` in it is a wildcard in SQL `LIKE`, so deleting one mailbox could delete rows of another.

Deletion after access is revoked came later and has its own rules: [revoke-purge](../features/revoke-purge.md).

## Requirements that are never accepted risks

Google's policy for restricted scopes asks for both of these, so a gap here is a finding:

- protection against prompt injection;
- encryption of user data at rest.
