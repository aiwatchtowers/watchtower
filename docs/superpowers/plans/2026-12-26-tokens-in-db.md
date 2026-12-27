# Sign-ins in the Database Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Every account sign-in lives sealed in the workspace database, on macOS and Linux, and the old files move over by themselves.

**Architecture:** A leaf package `internal/secretstore` holds one sign-in's read, write, delete, lock and move. `internal/db` supplies its backend: one table, AES-GCM under a key derived from the database key. The nine existing stores keep their constructors and call it. Linux gets the same key file that an unentitled Mac build uses, so its database can be encrypted too.

**Tech Stack:** Go 1.26 standard library (`crypto/aes`, `crypto/cipher`, `crypto/hkdf`), goose SQL migration, in-repo SQLCipher; Swift / GRDB for one query.

**Spec:** [docs/superpowers/specs/2026-12-25-tokens-in-db-design.md](../specs/2026-12-25-tokens-in-db-design.md) (approved, asks #3101 and #3159). F, P and A numbers below are the spec's.

## Global Constraints

- One storage mechanism. Nothing writes a sign-in file any more. With no backend installed every call is an error; there is no fallback to a file.
- Table `account_secrets(kind, account_id, sealed, updated_at)`, primary key `(kind, account_id)`, no foreign key, no CHECK, journal class `Never`. Migration number: 00270, or the next free one at start.
- Seal: version byte `1`, random 12-byte nonce, AES-256-GCM ciphertext with its tag. Key: HKDF-SHA256 of the database key, info `watchtower/account-secrets/v1`. Associated data: `watchtower/account-secrets/v1`, kind, decimal account id, joined by zero bytes.
- Reading uses `KeySource.Existing` and never creates a key. Writing uses `KeySource.ForNew`.
- A key is gone only on `ErrKeyMissing` or `ErrSidecarCorrupt`. A locked Keychain, a missing entitlement or an unreadable file changes no file. The one addition is decision 5.
- The lock file stays `<old file name>.lock`. No store saves inside a database write transaction.
- A value never reaches a log, an error text, argv or an unsealed column.
- Contracts and guard tests change only as the spec's table says. Any other guard that would need weakening: stop and ask the owner.
- Tests never wait on real time and never touch the real Keychain or the live database. Public repo: neutral samples only (`acme`, `example.com`).
- Go passes `make lint-diff`, Swift `make lint-swift`. In a workbench shell run `cmd` tests with `env -u WATCHTOWER_AI_ORIGIN -u WATCHTOWER_AI_ADMITTED`.

## Decisions this plan adds to the spec

1. **The old file name comes from the kind** (`Kind.FileName(id)`), so `Item` needs no `File` argument and the daemon can find every old file by itself.
2. **Two error classes.** `ErrSignInAgain`: the key is gone or the seal does not open. `ErrUnavailable`: anything that may pass (locked Keychain, busy database, full disk). Code that marks an account as signed out or failed skips `ErrUnavailable` (F9).
3. **"Is there a sign-in?" can fail.** Every store's `Exists() bool` becomes `Exists() (bool, error)`, so the compiler names every caller and a busy database never reads as "no sign-in". Task 2 Step 8 says what each caller does with the error. This departs from the spec's goal that the stores' callers stay as they are: the callers of `Exists` (about 28 lines in `cmd`) change; the callers of every other method do not.
4. **An equal time means the row wins.** Before the move deletes a file it checks that the file has not changed since it was read; if it has, the file stays for the next read.
5. **A Mac folder on Linux with a plaintext database** follows the lost-key rule: its key can never load there, so a new sign-in creates a new key. Sign-ins saved on the Mac do not open there, and a recovery phrase does not help without a Keychain: the user signs in to each account again. With an encrypted database nothing changes: it refuses with today's text ("Use the installed app…"), never with the advice to enter a phrase or start fresh.
6. **Spec task T2 is split** into Task 2 (stores and the move) and Task 3 (refresh and removal), because a reviewer can accept one and send back the other.
7. **A removal deletes the sign-in first, the account row second**, in every command, as the always-on config step already does. A failed delete, or a failed check before it, is an error and the account stays, so the command can be run again. Today the Google, CalDAV, IMAP, Outlook and MCP removals delete the row first and only warn.

8. **Tasks 7–9 were added after Tasks 1–6 were done** (asks #3109, #3154). They replace the sentence "an old one is encrypted by a command" of Task 5 and the `headless-host.md` line of Task 6. The spec's A8 and A9 now mean the rules for a lost key and for an exposed key file.
   Two choices of the approved spec (ask #3159) stay as they are: an exposed key file is refused and not repaired (A9), and the daemon does not wait for a confirmation before it encrypts. The owner chose "encrypt and warn" in ask #3154.
9. **`dbkey` enforces A8 with one method, `ForEncryptionKeepingKey`**, not a check in `cmd`: the decision needs the key lock. `dbencrypt` adds the look at `account_secrets`, because `dbkey` does not open databases.
10. **Three data-loss paths found during Task 8 were decided by the owner (ask #3184):** spec D10 (no empty database beside an orphan original, Linux and Mac), D11 (no rollback in the automatic step) and D12 (a kill while the key is being made is left alone).

## Review Focus

- A user restores a backup of the plaintext `watchtower.db` over an install whose key files are still there: the key loads, so the step encrypts with that same key and the sign-ins open (Task 8 `TestDaemonEncryptsWithTheKeyThatIsThere`).
- A backup script copied `dbkey.dev` back with mode 0644: the daemon says what to do and the service starts it again, so it works after `chmod 600` with every account connected, whether the database is encrypted or not (Task 7 `TestDaemonOpenRetriesAnExposedKeyFile`).
- A save meets `db encrypt` in the middle of its file swap: the save fails or lands in the new file, never silently in the old one (Task 5 `TestSecretSaveDuringEncryptSwap`).
- A half-finished encryption left `dbkey.json.pending` beside a plaintext database, then the user signs in: the pending key is used, and the later encryption opens the row (Task 1 `TestForNewUsesThePendingKeyBesideAPlaintextDatabase`).
- The database is busy when a command or the daemon asks "is there a sign-in?": the account is not marked as signed out, and nothing is overwritten or rolled back (Task 2 `TestExistsErrorIsNotSignedOut`, `TestLegacyMoveStopsWhenExistsFails`).
- A file of an account that no longer exists lies in the folder: the daemon moves it and starts normally (Task 2 `TestMoveAllTakesAnOrphanFile`).
- A Mac workspace folder with a plaintext database is copied to Linux: sign-in works (Task 5 `TestForNewOnLinuxReplacesAMacSidecar`).

## Lanes and gates

| Phase | Tasks | Lanes |
|---|---|---|
| A | Task 1, Task 4 | in parallel |
| B | Task 2, Task 5 | in parallel, after Task 1 |
| C | Task 3 | after Task 2 |
| D | Task 6 | after Task 5 (done: PR #1334) |
| E | Task 7 | first of the #3694 addition |
| F | Task 8 | after Task 7 |
| G | Task 9 | last |

- Umbrella branch: `feature/tokens-in-db`, stacked on the branch of PR #1328. When that PR is merged, merge `main` into the umbrella. If its branch changes first, merge that branch in. If it is late, the tasks go on and only the final PR of #994 waits for it. Each task has its own worktree and branch, a Claude reviewer beside `codex-review` on the same range, then a local merge.
- A task runs only the checks it names. Before the single PR into `main`, every job of the CI workflows runs once by its own command. A job that cannot run locally is named in the report.
- Between Task 1 and Task 5 a write on Linux fails with "no key"; the umbrella does not go to `main` in that state.

## File map

| File | Role |
|---|---|
| `internal/secretstore/secretstore.go` | kinds, `Item`, errors, backend registration |
| `internal/secretstore/move.go` | the move of old files, `ImportFile`, `MoveAll` |
| `internal/secretstore/secretstoretest/memory.go` | in-memory backend, keyed by folder |
| `internal/db/migrations/00270_account_secrets.sql` | the table |
| `internal/db/secrets.go` | seal and backend |
| `cmd/signin_lock.go` | removal under the account lock |

---

### Task 1: Table, seal, secretstore, key rule (#3616)

**Depends on:** none. **Weight:** hard. **Promise:** a value is stored sealed, opens only for its kind and account, and a lost key does not block a new sign-in.

**Files:**
- Create: `internal/secretstore/secretstore.go`, `internal/secretstore/secretstoretest/memory.go`, `internal/db/secrets.go`, `internal/db/migrations/00270_account_secrets.sql`
- Modify: `internal/db/schema.sql`, `internal/db/db_test.go` (`TestAllTablesExist`), `internal/aoh/journal/tables.go` and its test, `internal/dbkey/store.go` (`replaceStale`), `cmd/root.go` (`wireKeySource`), `cmd/testmain_test.go`, the table list behind `TestPurge02_EveryAccountTableCovered` (`internal/db/account_purge_steps_test.go`)
- Regenerate: `go test ./internal/db/ -run 'TestSchemaGolden|TestDesktopTestSchema' -update`
- Test: `internal/secretstore/secretstore_test.go`, `internal/db/secrets_test.go`, `internal/dbkey/store_test.go`

**Interfaces — Produces:**

```go
package secretstore

type Kind string
const (
	SlackToken Kind = "slack_token"; GoogleToken Kind = "google_token"
	GoogleCredentials Kind = "google_credentials"; JiraToken Kind = "jira_token"
	LinearToken Kind = "linear_token"; IMAPCredentials Kind = "imap_credentials"
	CalDAVCredentials Kind = "caldav_credentials"; MCPSecret Kind = "mcp_secret"
	JiraClient Kind = "jira_client"; LinearClient Kind = "linear_client"
	OutlookClient Kind = "outlook_client"
)
func Kinds() []Kind
func (k Kind) FileName(id int64) string // "<kind>_<id>.json"

var ErrSignInAgain, ErrUnavailable error

type Backend interface {
	// Get: fs.ErrNotExist when there is no row (or no database file).
	Get(dir string, k Kind, id int64) (value []byte, updatedAt time.Time, err error)
	// Has does not need the key.
	Has(dir string, k Kind, id int64) (bool, error)
	// Put keeps a row newer than or as new as unlessNewer and returns false;
	// the zero time always writes.
	Put(dir string, k Kind, id int64, value []byte, unlessNewer time.Time) (stored bool, err error)
	Delete(dir string, k Kind, id int64) error // nil when absent
}
func SetBackend(b Backend) (previous Backend)

type Item struct{ Dir string; Kind Kind; AccountID int64 }
func (i Item) Load() ([]byte, error)          // fs.ErrNotExist when absent
func (i Item) Save(value []byte) error
func (i Item) Delete() error
func (i Item) Exists() (bool, error)
func (i Item) Lock(ctx context.Context) (unlock func(), err error)
func (i Item) CheckWritable() error           // the caller holds the lock

package secretstoretest
func New() secretstore.Backend                // for TestMain
func Install(t testing.TB) secretstore.Backend // for one test
func Has(t testing.TB, s interface{ Exists() (bool, error) }) bool // an error fails the test

package db
func NewSecretBackend(keys KeySource) secretstore.Backend // nil keys: the installed source
```

- [ ] **Step 1: Write the failing tests.**
  - `TestItemWithoutABackendFails`: `Load`, `Save`, `Delete`, `Exists`, `CheckWritable` all return an error, and the folder stays empty.
  - `TestSealVector`: a fixed key, nonce, kind and id give a fixed hex value, written into the test. It was computed outside the function under test.
  - `TestSecretRoundTrip`: save, load, replace, delete; the row's `updated_at` is UTC with milliseconds; `Has` works with a key source that fails.
  - `TestSecretRowMovedToAnotherAccountOrKind` (F12): copy `sealed` to another id, then to another kind; both loads satisfy `errors.Is(err, ErrSignInAgain)`. The same for one changed byte and for version byte `2`. A new `Save` replaces the row and it loads.
  - `TestSecretErrorsAreClassed`: `dbkey.ErrKeyMissing` and `ErrSidecarCorrupt` give `ErrSignInAgain`; a locked Keychain, a busy database and a missing table give `ErrUnavailable`. No case gives both.
  - `TestSecretPutUnlessNewer`: older row is replaced, newer and equal rows are kept, `stored` says which.
  - `TestForNewReplacesALostKeyBesideAPlaintextDatabase` (F10), with key missing, sidecar damaged, dev key file damaged: old key files end in `.stale-<stamp>`, a new key is returned, `watchtower.db` is byte-identical.
  - `TestForNewKeepsTheKeyFilesWhenTheKeychainIsLocked` (F10) and `TestForNewRefusesBesideAnEncryptedDatabase`: an error, and the folder listing is unchanged.
  - `TestForNewUsesThePendingKeyBesideAPlaintextDatabase`: the returned key equals the pending one.
- [ ] **Step 2: Run them.** `go test ./internal/secretstore/... ./internal/db ./internal/dbkey` — FAIL (package missing).
- [ ] **Step 3: Migration, `schema.sql`, table lists, golden files.** SQL verbatim from the spec, `Down` drops the table.
- [ ] **Step 4: `internal/secretstore` and the memory backend.** Load, Save, Delete and Exists go straight to the backend here; the old files come in Task 2. `CheckWritable` is `Load` then `Save`. The doc comment of `Save` forbids a call inside a database write transaction. The package imports only `fsutil` and the standard library.
- [ ] **Step 5: `internal/db/secrets.go`.** Each call uses `OpenExistingRW` and closes it; `Put` sets `PRAGMA synchronous = FULL` first. Derived and database keys are cleared after use. Map errors to the two classes here.
- [ ] **Step 6: `replaceStale`** asks `encryptedPresent` in place of `databasePresent`; remove `databasePresent` if nothing else uses it. An existing test that expects a refusal beside a plaintext database now expects a new key; list each in the report.
- [ ] **Step 7: Wiring.** `wireKeySource()` also calls `secretstore.SetBackend(secretBackend())`, where `var secretBackend = func() secretstore.Backend { return db.NewSecretBackend(nil) }`. The variable is a test seam like `keyStore`: the wiring runs on every command, so a backend set only once in `TestMain` would be replaced. `cmd`'s `TestMain` points `secretBackend` at `db.NewSecretBackend` with a fixed test key and installs it, so `cmd` tests use the real table without encrypting their databases. `withTestKeyStore` switches it to the installed source and restores it.
- [ ] **Step 8: Run.** `go test ./internal/secretstore/... ./internal/db ./internal/dbkey ./internal/dbencrypt ./internal/aoh/journal ./internal/purge`, `go test ./cmd -run 'Key|Encrypt|Slack01'`, `make lint-diff` — PASS.
- [ ] **Step 9: Measure one `Load`** on an encrypted scratch database (`BenchmarkSecretLoad`, removed or kept as a benchmark). Put the number in the report. Over 10 ms: keep one open handle per process and reopen it when the file's inode changes, with a test that swaps the file.
- [ ] **Step 10: Commit.** `feat(db): sealed account_secrets table and its store (#994)`

---

### Task 2: The stores move over (#3617, part 1)

**Depends on:** Task 1. **Weight:** hard. **Promise:** only the callers of `Exists` and `Path` change; old files move by themselves; an interrupted move loses nothing.

**Files:**
- Create: `internal/secretstore/move.go`, `move_test.go`; `internal/db/secrets_move_test.go`
- Modify the stores: `internal/slack/token_store.go`, `internal/calendar/auth.go`, `internal/calendar/credentials.go`, `internal/gmail/auth.go`, `internal/jira/auth.go`, `internal/linear/token_store.go`, `internal/imap/credentials.go`, `internal/caldav/credentials.go`, `internal/externalmcp/secret_store.go`, `internal/oauthclient/store.go`
- Modify every production caller of `Exists()`: `grep -rn '\.Exists()' cmd --include='*.go'`
- Modify: `cmd/google_legacy.go`, `cmd/jira_legacy.go`, `cmd/sync.go` (daemon start), `cmd/calendar.go:313`, `cmd/gmail.go:302` (drop the "Token file" line), `internal/company/discover.go`, `internal/purge/run.go` (`DeleteSignInFiles`)
- Modify contracts: `docs/inventory/` entries SLACK-01, LINEAR-02, LINEAR-03, QC-01, QC-03, QC-04, PURGE-02, BACKUP-01, FEAT-03, wording from the spec's table, each with a changelog line naming ask #3101
- Test: every test that calls `.Path()` or writes a token file (`grep -rn '\.Path()' cmd internal --include='*_test.go'` limited to these stores); `TestMain` of each store package installs `secretstoretest.New()`

**Interfaces:**
- Consumes: Task 1.
- Produces: all constructors, `Load`, `Save`, `Delete` and `Lock` as today; `Path()` is gone; `Exists() (bool, error)` on every store that has `Exists` today. New: `CheckWritable() error` on the Slack, Jira, Linear, IMAP and MCP stores, `Lock(ctx) (func(), error)` on `imap.CredentialStore` and `caldav.CredentialStore`, `ImportFile(path string) error` on `calendar.TokenStore` and `jira.TokenStore`; `secretstore.MoveAll(dir string, logf func(format string, args ...any)) (moved int)`; `func (i Item) ImportFile(path string) error` (the caller holds the lock).

Keep each store's answer for "nothing saved": Slack and MCP `(nil, nil)`; `oauthclient` `(Client{}, false, nil)` with its strict decoding; the others an error that is `fs.ErrNotExist`.

- [ ] **Step 1: Write the failing move tests** in `internal/db/secrets_move_test.go`, on the real backend. A failing step is injected through a wrapping `Backend`.
  - F1 `TestMoveCrashBeforeCommit`: `Put` fails; the file is untouched and its value returned; the next `Load` moves it.
  - F2 `TestMoveCrashBeforeDelete`: a newer row and the file both exist; `Load` returns the row's value and the file is gone.
  - F3 `TestMoveReadBackMismatch`: `Get` returns other bytes with the same time; the file stays, its value is returned, one log line without the value. A row that became newer meanwhile (a sign-in) is not a mismatch: it wins.
  - F4 `TestMoveUnavailable`: busy, full disk, key unavailable; the file stays and its value is returned.
  - F5 `TestMoveNewerFileWins`: a file with a later modification time replaces the row. Equal time: the row wins.
  - F6 `TestMoveTwoProcesses`: a re-exec'd test binary holds the lock; `Load` returns the value and changes nothing; after release one row, no file.
  - F7 `TestLoadUnderOwnLock`: `Lock`, then `Load`, returns at once; `Save` under it removes the file.
  - `TestMoveKeepsAFileChangedMeanwhile`: the file changes between read and delete; it stays.
  - `TestExistsAndDeleteSeeTheOldFile`: `Exists` is true for the file alone; `Delete` removes row and file.
  - F16 `TestMoveAllEveryKind`: one old file of each of `Kinds()`, one of them unreadable; the rest move, the bad one stays and is logged; a second call moves 0 and changes no row. `TestMoveAllTakesAnOrphanFile`.
  - P2 `TestMarkerIsNowhereOnDisk`: save a marker as every kind, on a plaintext and on an encrypted database; search `watchtower.db`, `-wal` and every file in the folder: no match.
- [ ] **Step 2: Run.** `go test ./internal/db -run 'Move|Marker|Under' ./internal/secretstore` — FAIL.
- [ ] **Step 3: Implement `move.go`** and call it from `Item`. Order as in the spec, "Moving the old files": try-lock, `Put` with the file's modification time, read back, delete, `fsutil.SyncDir`. `MoveAll` matches `^<kind>_(\d+)\.json$`.
- [ ] **Step 4: Run the move tests** — PASS.
- [ ] **Step 5: Convert the stores.** Each holds a `secretstore.Item`; the JSON stays byte for byte what it was. `gmail` and `calendar` share `GoogleToken`; `calendar.CredentialStore` is `GoogleCredentials`. The two old one-account constructors (`calendar.NewTokenStore`, `gmail.NewTokenStore`) read only their legacy file; replace them by a function that reads that file, if their callers allow it.
- [ ] **Step 6: Legacy tests, then code.** `TestLegacyGoogleTokenMovesIntoTheRow`, `TestLegacyJiraTokenMovesIntoTheRow`: after the step the row holds the old content and the file is gone. An existing account token wins; a file held by a purge stays; a second run changes nothing. `TestLegacyMoveStopsWhenExistsFails`, for Google, Jira and the Slack move out of `config.yaml`: `Exists` fails, nothing is written or deleted, and the next run moves the token. The Google and Jira moves use `ImportFile` in place of `os.Rename`.
- [ ] **Step 7: Daemon.** In `cmd/sync.go`, inside the `!syncFlagUsersOnly` block after `ensureLegacySlackAccount`, call `MoveAll`. `TestDaemonStartMovesOldSignIns` runs that step.
- [ ] **Step 8: Not signed out (F9).** `TestLockedKeychainDoesNotMarkTheAccount`, one case per service: `Load` gives `ErrUnavailable`; the row's auth state is unchanged and the text says the key is not available now. Every place that records an auth state after a failed `Load` or `Exists` skips `ErrUnavailable`. `TestExistsErrorIsNotSignedOut`, one case per line of this table, with a backend whose `Has` fails:

  | Caller of `Exists` | On an error |
  |---|---|
  | Sync start, Jira and Linear (`cmd/sync.go`) | log it and wire the account anyway: its client loads the token in each pass, so the next pass tries again; the row does not change |
  | Sync start, Google (`cmd/sync.go`) | log it and leave the row; the account waits for the next start (below the table) |
  | `rollbackNewGoogleRow` (`cmd/google.go`) | keep the row, print a warning |
  | `googleCredentialsFile` (`cmd/oauth_resolve.go`), `replaceGoogleCredentials`, the two callers of `company.IsOwnProject` | return the error; never fall back to another client |
  | `deleteFileStore` (`cmd/google.go`) | return the error, as for a failed delete; Task 3 stops the removal on it |
  | `cmd/media_mail.go` | return the error, not `ErrSourceOff` |
  | Jira, Confluence, Linear, Gmail and Calendar commands and chat tools | return the error, not "run login" |
  | Status lines (`cmd/calendar.go`, `cmd/gmail.go`) | print `unknown`, neither connected nor disconnected |

  Google needs its token at wiring, and most accounts are wired once, at the start. So the daemon waits for a locked key at the start, also beside a plaintext database (`openDaemonDatabase`, `whileLocked`); it does not wire accounts again in later cycles. An account that is skipped for another passing reason waits for the next start.
- [ ] **Step 9: `internal/company/discover.go`** reads through `calendar.CredentialStore` and `oauthclient.Store`; its candidates stay the same in its existing tests.
- [ ] **Step 10: Guards.** SLACK-01: every table except `account_secrets` keeps its count, and `account_secrets` loses exactly the removed account's row. QC-03: `TestSecretStore_RoundTrip` checks that the row exists and does not contain the marker; `TestConnections_AddHTTPWithoutSecretStdinCreatesNoSecretFile` checks no row and no file. LINEAR-02, POLICY-03 and FEAT-03 fixtures read and write through the store. Assertions otherwise stay. Update the inventory text.
- [ ] **Step 11: Run.** `go test ./internal/{secretstore,db,slack,slackauth,calendar,gmail,jira,linear,imap,caldav,externalmcp,oauthclient,company,purge,features,daemon,repl,sync,chat}/...`, full `go test ./cmd -timeout 20m` once at the end (it holds most of the guards), `make lint-diff` — PASS.
- [ ] **Step 12: Commit.** `feat: sign-ins move from files into the database (#994)`

---

### Task 3: Refresh and removal under the lock (#3617, part 2)

**Depends on:** Task 2. **Weight:** hard. **Promise:** a one-use refresh token is not spent when the result cannot be saved; a removed account leaves no token behind.

**Files:**
- Create: `cmd/signin_lock.go`, `cmd/signin_lock_test.go`
- Modify refresh: `internal/slackauth/fresh.go` (`freshLocked`), `internal/jira/client.go` (`getAccessToken`, `refreshIfCurrent`), `internal/linear/client.go` (`refreshAndSave`), `cmd/sync.go` (`outlookAuthenticator`, `persistRotatedOutlookToken`), `cmd/outlook.go` (its save), `cmd/generator.go` (`applyOAuthCredentials`), `internal/mcpoauth` (export the due check that `EnsureFresh` makes)
- Modify removal: `cmd/jira.go` (`removeJiraAccount`), `cmd/imap.go` (`runImapRemove`), `cmd/outlook.go` (`removeOutlookAccountFiles` and its callers), `cmd/caldav.go`, `cmd/google.go`, `cmd/connections.go` (`runConnectionsRemove`), `cmd/connections_import.go:212`, `cmd/aoh_config.go` (`aohRemoveAccount`), `cmd/aoh_unlink.go` (`aohRemoveConnection`), `cmd/linear.go` (use the shared helper)

**Interfaces:**
- Consumes: `CheckWritable`, `Lock` from Task 2.
- Produces: `func removeSignIn(ctx context.Context, lock func(context.Context) (func(), error), del func() error) error` — waits at most `signInLockTimeout` (a `var`, one minute), runs `del` under the lock, and on a timeout returns an error without calling `del`.

- [ ] **Step 1: Write the failing refresh tests** (F8), one per service (Slack, Jira both paths, Linear, Outlook, MCP): the backend's `Put` fails; the fake token server counts 0 requests; the stored token is unchanged. A second case per service: the first save after the refresh fails, the second works, the new token is stored.
- [ ] **Step 2: Write the failing race tests.**
  - F17 `TestOutlookRefreshDoesNotOverwriteANewSignIn`: a refresh is held inside its request; the sign-in's save waits for the lock and is the value that stays.
  - F19 `TestRemovalWinsOverARefreshInFlight` for Jira, Outlook, MCP, both orders: no row and no file is left. A refresh that waited sends no request.
  - `TestRemovalWithABusyLockDeletesNothing` for every removal command in the list: an expired context or a short `signInLockTimeout` with the lock held; the command fails, and the account row and the sign-in are both still there.
  - `TestRemovalKeepsTheRowWhenTheSignInStays` for every removal command in the list: one case where the backend's `Delete` fails, and for Google also one where `Has` fails and one where `Load` gives `ErrUnavailable`; the command fails and the row is still there; a second run removes both.
- [ ] **Step 3: Run.** `go test ./internal/slackauth ./internal/jira ./internal/linear ./internal/mcpoauth`, `go test ./cmd -run 'Refresh|Removal|Outlook'` — FAIL.
- [ ] **Step 4: Refresh.** Under the lock: load, check due, `CheckWritable`, request, save, one retry of the save. MCP calls `CheckWritable` only when a refresh is due. Outlook holds the lock over load, refresh and save; a failed second save keeps today's log line. For MCP a failed `CheckWritable` records `error`, not `revoked`.
- [ ] **Step 5: Removal.** Under the lock: revoke at the service where the command does so today (its failure stays a warning), delete the sign-in, delete the `oauthclient` record; then delete the account row or mark it removed. A timeout leaves the account whole. A failed delete is an error and the row stays: this replaces the warnings in `cmd/google.go`, `cmd/caldav.go`, `cmd/imap.go`, `cmd/outlook.go` and `cmd/connections.go`. `removeGoogleAccount` stops before any change when `Load` gives `ErrUnavailable` (a damaged token still does not block it), moves `DeleteGoogleAccount` after all four sign-in deletes, and revokes the grant after the lock, as today. It revokes whenever the account's token was deleted, whatever failed after that (the credentials or the row), because a second run has no token left to revoke with; it then returns the first error. If the token was not deleted, it does not revoke. `TestGoogleRemovalRevokesOnceTheTokenIsGone`: the credentials' delete fails, then the row's delete fails: one revoke request each, the command fails, a second run removes the rest; when the token's own delete fails there is no revoke request. The clean-up after a sign-in that just failed keeps its warnings, so the first error stays the one shown.
- [ ] **Step 6: P1 `TestMarkerNeverInErrorsOrLogs`:** a marker in every kind; fail in turn the key, the open, the insert, the read-back, the delete, and feed damaged JSON; search the returned errors and the captured log.
- [ ] **Step 7: Run.** The packages of Step 3 in full, `go test ./internal/purge ./internal/externalmcp`, `go test ./cmd -run 'Jira|Outlook|Imap|Caldav|Google|Linear|Connections|Aoh|AOH|Generator|Slack|Marker' -timeout 20m`, `make lint-diff` — PASS.
- [ ] **Step 8: Commit.** `fix: refresh and removal of a sign-in hold its lock (#994)`

---

### Task 4: Desktop asks the database (#3618)

**Depends on:** none. **Weight:** mechanical. **Promise:** the app shows Jira as connected by the accounts table, not by files.

**Files:**
- Modify: `WatchtowerDesktop/Sources/WatchtowerCore/Database/Queries/JiraQueries.swift:62-82`; callers `Sources/ViewModels/TracksViewModel.swift:245`, `Sources/Views/Targets/TargetDetailView.swift:119`, `Sources/Views/Briefings/BriefingSectionsView.swift:70`, `Sources/Views/People/PersonDetailView.swift:222`, `Sources/Views/Digests/DigestDetailView.swift:83`
- Test: `Tests/Core/JiraQueriesTests.swift`, `Tests/Core/DatabaseSettingsModelTests.swift`

**Interfaces — Produces:** `package static func isConnected(_ db: Database) throws -> Bool` in place of `isConnected()`.

- [ ] **Step 1: Write the failing tests.** `testIsConnectedWithAnActiveAccount` true; `testIsConnectedIgnoresRemovedAndPurged` false for each of `removed`, `purged`, and true when a third account is active; `testIsConnectedWithNoAccounts` false; `testIsConnectedIgnoresAnOldTokenFile` false with `jira_token_1.json` beside the database. F20 `testAKeyBesideAPlaintextDatabaseReadsNotEncrypted`: Settings shows the plaintext status when `dbkey.json` exists.
- [ ] **Step 2: Run.** `make test-swift FILTER='JiraQueriesTests|DatabaseSettingsModelTests'` — FAIL (signature). The F20 test passes from the start: it pins today's behaviour.
- [ ] **Step 3: Implement** with one `EXISTS` query on `jira_accounts`. Callers read off the main thread through the database they already hold; a failed read counts as not connected.
- [ ] **Step 4: Run** the same filter plus the callers' existing test classes, then `make lint-swift` — PASS.
- [ ] **Step 5: Commit.** `refactor(desktop): Jira connection comes from the accounts table (#994)`

---

### Task 5: Encryption on Linux (#3620)

**Depends on:** Task 1. **Weight:** hard. **Promise:** a new Linux database is encrypted; an old one is encrypted by a command; the status line tells the truth.

**Files:**
- Modify: `internal/dbkey/errors.go`, `internal/db/secrets.go`, `internal/dbkey/store.go` (`capability`, `load`, `ForNew`, `replaceStale`), `internal/dbkey/recovery.go` (`CreateRecovery`), `internal/dbencrypt/encrypt.go` (`key()`, near line 513), `internal/dbencrypt/check.go` (near line 125), `cmd/db_encrypt.go`, `cmd/db_key.go` (`databaseLine`), `cmd/sync.go` (`logEncryptionDue`)
- Test: `internal/db/keying_offdarwin_test.go`, `internal/dbkey/store_test.go`, `internal/dbkey/recovery_test.go`, `internal/dbencrypt/{check,encrypt}_test.go`, `cmd/db_encrypt_test.go`, `cmd/db_key_test.go`, `cmd/dbkey_errors_test.go`

**Interfaces:**
- Consumes: `db.NewSecretBackend`, `secretstore.Item` from Task 1.
- Produces: `Store.Capability()` returns `KindDev, nil` with no Keychain. `Store.ForNew` never returns a nil key without an error. The skip name `no_keychain` stays in the CLI's answer format, because the app parses it, but a run no longer produces it.

- [ ] **Step 1: Write the failing tests.**
  - `TestForNewWithoutAKeychainMakesADevKey`: `dbkey.dev` has mode 0600, the same key comes back on the second call; `db.Open` on a new file gives `dbfile.Encrypted`.
  - `TestForNewOnLinuxReplacesAMacSidecar`: a `mac` sidecar, no Keychain. Plaintext database: before the new sign-in every load is `ErrSignInAgain`; the save sets the old key files aside and makes a new key. Encrypted database: an error, no file changed; `errors.Is` finds `ErrNoEntitlement`, not `ErrKeyMissing`. A case in `cmd/dbkey_errors_test.go` pins that the CLI then answers `no_entitlement` with `keySentenceNoEntitlement`, so neither a phrase nor Start Fresh is offered. Both cases run again with only `dbkey.json.pending` in the folder (an encryption stopped on the Mac).
  - `TestEncryptWithADevKey`: an old plaintext database is encrypted, `--check` says due before and not due after.
  - `TestEncryptReplacesALostKey`: `dbkey.json` without its key, plaintext database: the run succeeds with a new key. The same on Linux for a folder from a Mac, once with `dbkey.json` and once with only `dbkey.json.pending`, with no sign-in before the run; beside an encrypted database both fail with `ErrNoEntitlement`, not `ErrKeyMissing`, and change no file. A locked Keychain: the run fails and changes nothing.
  - F13 `TestSecretsSurviveEncryption`: rows saved on a plaintext database open after success, and after a run stopped at each existing interruption point and then finished.
  - `TestSecretSaveDuringEncryptSwap`: a save starts before the swap and finishes after it; it returns an error or its row is in the new file.
  - F18 `TestSecretsAfterRestorePlaintext`: every load is `ErrSignInAgain`; a new save works and loads.
  - F14 `TestSecretsOpenAfterUnlockOnANewMac` and F15 `TestPlaintextFolderOnANewMac`: with a second fake Keychain. F15 also checks that `db encrypt` then succeeds.
  - `TestCreateRecoveryRefusesBesideAPlaintextDatabase`: the text contains `encrypt the database first`; no recovery file is written.
  - F11 `TestSecretsAfterStartFresh`: the new workspace takes a new sign-in.
  - F20 `TestKeyStatusDatabaseLine`: plaintext with a key gives `not encrypted, sign-ins are sealed`; plaintext without one gives `not encrypted`; encrypted lines for both kinds stay as they are.
  - `TestLogEncryptionDueForADevKey`: the existing line is logged.
- [ ] **Step 2: Run.** `go test ./internal/dbkey ./internal/dbencrypt ./internal/db`, `go test ./cmd -run 'Encrypt|Key|Recovery'` — FAIL.
- [ ] **Step 3: Implement.** With no Keychain on the platform, `load` of a `mac` sidecar reports a new `dbkey.ErrOtherPlatform` that wraps `ErrNoEntitlement`, so every existing text, code and status stays. One helper in `internal/dbkey` decides whether a load error means a lost key: `ErrKeyMissing` does; `ErrOtherPlatform` does only when no database is encrypted, and beside an encrypted one it is returned as it is, before `dropPending` can turn it into `ErrKeyMissing`. `replaceStale`, `recoverOrMint` and `Resume` (a pending key; `db encrypt` uses it) all ask this helper. `dropPending` skips its Keychain deletes when there is no Keychain. Outside `dbkey` only `internal/db/secrets.go` maps it to `ErrSignInAgain`. An unentitled Mac build still reports plain `ErrNoEntitlement` and changes no file. In `dbencrypt`'s `key()`, a lost key goes through the same rule as `ForNew`: export one method on `Store` rather than copy the rule. `databaseLine` starts from the state of `watchtower.db`. Tests that pinned a plaintext Linux database now expect an encrypted one; list each in the report. `CreateRecovery` refuses for kind `dev` as today.
- [ ] **Step 4: Run** the same commands plus `go test ./internal/secretstore/... ./internal/purge` and `go test ./cmd -run 'Hub|Headless|Sync'` — PASS. Then the Linux build job's own commands from `.github/workflows/linux-build.yml`, as far as they run here; name what does not. `make lint-diff`.
- [ ] **Step 5: Commit.** `feat: encrypt the database on Linux with a key file (#994)`

---

### Task 6: Guide, notes, gate (#3619)

**Depends on:** Tasks 1–5. **Weight:** mechanical (docs), hard (gate). **Promise:** the user knows where sign-ins are, what a lost key costs, and what to do before moving to a new Mac.

**Files:**
- Guide: `docs/guide/concepts/privacy.md`, `docs/guide/concepts/revoked-access.md`, `docs/guide/connect/quick-connections.md`, `docs/guide/features/quick-connections.md`, `docs/guide/features/headless-host.md`, `docs/guide/troubleshooting/database-cannot-be-unlocked.md`
- Legal: `docs/legal/privacy-policy.md` and `.html`
- Notes: `docs/features/` `db-encryption`, `files-outside-db` (Stage B), `google-multi-account`, `jira-multi-account`, `linear`, `quick-connections`, `revoke-purge`, `slack-full`, `slack-multi-account`, `time-machine-exclusion`, and their summaries in `docs/features/README.md`

- [ ] **Step 1: Guide.** Each fact has one home:
  - `privacy.md`: sign-ins are sealed inside the database; AI provider keys and chat connectors stay files; on Linux the key file lies beside the database, so a copied folder is readable (A3). Before moving to a new Mac: let the encryption finish and make a recovery phrase (A7).
  - `database-cannot-be-unlocked.md`: after Start Fresh or Restore Unencrypted Copy, sign in to each account again; with the phrase the accounts keep working (A1).
  - `headless-host.md`: stop the background sync, run `watchtower db encrypt` once; `watchtower db encrypt --check` says whether it is due (A8). A workspace folder copied from a Mac: sign in to each account again; an encrypted one opens only on the Mac.
- [ ] **Step 2: Notes, summaries, legal text.** `grep -rnE '(token|credentials|secret|client)_<id>\.json|token file' docs --include='*.md'` leaves only history (changelogs, old specs and plans) and descriptions of the move. `db-encryption.md` also states A2.
- [ ] **Step 3: Check.** `go test ./docs/guide` — PASS.
- [ ] **Step 4: Commit.** `docs: sign-ins live in the database (#994)`
- [ ] **Step 5: Full gate** on the umbrella, once, after the whole-branch review: every job of the CI workflows by its own command, logs in the plan's workspace.
- [ ] **Step 6: PR** into `main`, "For #994". Pushing and opening it are not covered by asks #3079 and #3098: if a hook parks them, ask the owner.

### Task 7: A key file that others can read is refused (#3694, part 1)

**Depends on:** Tasks 1–6. **Weight:** hard. **Promise:** `dbkey.dev` is used only when nobody else can read or replace it, in Go and Swift alike; a refusal loses nothing.

**Files:**
- Modify: `internal/dbkey/dev.go`, `internal/dbkey/errors.go`, `internal/dbkey/store.go` (`mint`), `cmd/dbkey_errors.go`, `cmd/testdata/dbkey/key_error_sentences.json`, `cmd/db_key.go` (`databaseLine`), `cmd/sync.go` (`whileLocked`)
- Modify: `WatchtowerDesktop/Sources/WatchtowerCore/Database/Key/` `DatabaseKeyStore.swift`, `DatabaseKeyFailure.swift`, `DatabaseKeyCopy.swift`, `RecoveryAnswers.swift`; `Services/DatabaseKeyScreenModel.swift`
- Test: `internal/dbkey/store_test.go`, `cmd/dbkey_errors_test.go`, `cmd/db_key_test.go`, `cmd/db_secrets_test.go`, `cmd/sync_key_test.go`, `WatchtowerDesktop/Tests/Core/DatabaseKeyStoreTests.swift`, `DatabaseKeyCopySentenceTests`

**Interfaces:**
- Produces: `dbkey.ErrKeyFileExposed`; CLI code `key_file_exposed`; `keySentenceKeyFileExposed` with the spec's sentence; `databaseLine(goos string) string`; Swift `DatabaseKeyFailure.keyFileExposed`.

- [ ] **Step 1: Write the failing Go tests.**
  - F27 `TestReadDevKeyRefusesAnExposedFile`: modes 0640, 0604, 0620 and 0660, a symlink to a 0600 file, a directory and a FIFO each give `ErrKeyFileExposed` without blocking; it is neither `ErrKeyMissing` nor `ErrSidecarCorrupt`. Modes 0600 and 0400 load. A missing file is still `ErrKeyFileMissing`.
  - `TestExposedKeyFileChangesNoFile`: `Existing`, `ForNew` and `ForEncryption` beside a plaintext and beside an encrypted database return the error; the folder's names, contents and modes are the same after it. After `chmod 0600` the same key loads.
  - F32 `TestEncryptedDatabaseOnADiskWithoutPermissions`: an exposed key file beside an encrypted database; the error's sentence has the advice to move the folder; copied to another folder with mode 0600 the database opens.
  - F29 `TestMintRefusesADiskWithoutPermissions`: a seam for the read-back reports an exposed file; `ForNew` and `ForEncryption` return `ErrKeyFileExposed`; no `dbkey.dev`, `dbkey.json` or `dbkey.json.pending` is left. The same with an old `dbkey.json` whose key is lost: its set-aside files keep their contents.
  - F35 `TestDaemonOpenRetriesAnExposedKeyFile`, beside an encrypted and beside a plaintext database with a sealed sign-in: `openDaemonDatabase` returns `ErrKeyFileExposed` and leaves no open handle; `daemonOpenFailed` returns an error (exit 1), logs the sentence once and no stop hint. After `chmod 0600` the next call opens the database and the sign-in loads.
  - F36 `TestMintKeepsALoneKeyFile`: `dbkey.dev` without `dbkey.json`, modes 0600 and 0644, beside a plaintext database. `ForNew` and `ForEncryption` make a new key, and the old file is `dbkey.dev.stale-<time>` with its bytes. A failure at each later step of `mintLocked` leaves the set-aside file in place. An encrypted database beside it is still refused with every file in place. Put back with its old `dbkey.json`, the key loads.
  - The sentence golden gains the entry. `classifyKeyError` gives `key_file_exposed`. `db start-fresh` does not count it as a lost key.
  - F30 `TestDBKeyStatus_TextAndJSON`: `databaseLine("linux")` for kind `dev` is `encrypted, key in the file dbkey.dev (keep it and dbkey.json with every backup of the database)`; `databaseLine("darwin")` keeps today's text. The JSON answer does not change.
- [ ] **Step 2: Run.** `go test ./internal/dbkey`, `go test ./cmd -run 'Key|StartFresh|DaemonOpen'` — FAIL.
- [ ] **Step 3: Implement.** `readDevKey` opens with `O_NOFOLLOW|O_NONBLOCK`, then checks the open file (`f.Stat`: regular, `Perm()&0o077 == 0`), as `readKeyFile` in `internal/providers/apikey.go` does; `ELOOP` is the same error. `mint` reads the key back through `readDevKey` after `writeDevKey`; on failure it removes `dbkey.dev` and the pending file that it wrote itself. Before it writes anything, `mintLocked` for kind `dev` renames a `dbkey.dev` that is there to `dbkey.dev.stale-<time>`; when that name is taken it fails and changes nothing. `whileLocked` in `cmd/sync.go` returns `ErrKeyFileExposed` instead of ending the wait, and `openDaemonDatabase` closes the database and returns it.
- [ ] **Step 4: Run** the same commands — PASS. `make lint-diff`.
- [ ] **Step 5: Swift, test first.** F28 in `DatabaseKeyStoreTests`: the same modes and the symlink throw `.keyFileExposed`, 0600 loads. The failure offers Try Again and never Start fresh, like `.sidecarCorrupt`; its text is the golden sentence (`DatabaseKeyCopySentenceTests`). `make test-swift FILTER='DatabaseKey|StartFresh|Recovery'` and `make lint-swift` — PASS.
- [ ] **Step 6: Commit.** `fix: refuse a database key file that others can read (#994)`

---

### Task 8: The daemon encrypts an old Linux database (#3694, part 2)

**Depends on:** Task 7. **Weight:** hard. **Promise:** an old Linux database is encrypted at the next daemon start, with nothing lost when the step fails, is stopped or is killed; a Mac behaves as today.

**Files:**
- Create: `cmd/sync_encrypt.go`, `cmd/sync_encrypt_test.go`
- Modify: `internal/dbkey/store.go`, `internal/dbencrypt/encrypt.go` (`Options`, `key()`), `cmd/sync.go` (`openDaemonDatabase`, `logEncryptionDue`), `internal/db/keying.go`, `internal/dbencrypt/state.go`, `internal/dbencrypt/retire.go`, the sentence in `cmd/db_encrypt.go`, and the Mac app's open path if it can create a database file
- Test: `internal/dbkey/store_test.go`, `internal/dbencrypt/secrets_test.go`, `cmd/db_encrypt_test.go`

**Interfaces:**
- Consumes: `dbkey.ErrKeyFileExposed` from Task 7.
- Produces: `dbencrypt.Options.KeepLostKey bool`; `func (s *Store) ForEncryptionKeepingKey(dir string) ([]byte, *Pending, error)`; `func encryptAtDaemonStart(ctx context.Context, goos, dir string, store *dbkey.Store, logger *log.Logger) error`, which returns only `errStoppedWaitingForKey` or nil.

- [ ] **Step 1: Write the failing tests.** The OS is an argument, so all of them run on a Mac too.
  - F21 `TestDaemonEncryptsAnOldLinuxDatabase`: a plaintext database with rows and a sealed sign-in; `openDaemonDatabase` on `linux` returns a keyed database with the same rows and sign-in, and the file is `dbfile.Encrypted`. The log has the start line and the success line, which names `dbkey.dev`, `dbkey.json` and `watchtower.db` and says that versions without database encryption cannot open it. A second start does nothing and logs nothing.
  - `TestDaemonEncryptsWithTheKeyThatIsThere`: with a loadable key present, the key id is the same after the step.
  - F22 `TestDaemonDoesNotEncryptOnAMac`: kinds `mac` and `dev` on `darwin`, with and without a key file: the file stays plaintext, no step line; `logEncryptionDue` logs today's line.
  - F23 `TestDaemonRunsOnWhenEncryptionIsSkipped`: another open connection, too little disk, no atomic swap, the failure limit, and an ordinary failure. Each logs one line with its reason and with what happens next (the next start; for a file in use: close the other processes and restart the sync; at the limit: the next version, or stop the sync and run `watchtower db encrypt --force`), and the database opens as plaintext. After the cause is gone the next call encrypts. At the limit the version's next start does not try.
  - F33 `TestDaemonWaitsForAFileInUse`, with a fake wait (no real time): the other connection closes after the second try: the database is encrypted, one "in use" line is logged, and the failure counter stays 0. If it never closes, the step gives up after 12 waits of 5 seconds. A context that ends during a wait gives `errStoppedWaitingForKey`.
  - F34 `TestDaemonEncryptsTheDatabaseButNotTheAgentLog`, table: `agentlog.db` in use for all tries; in use for two tries, then free; an ordinary failure on it; the context ends after the first file; `watchtower.db` already encrypted before this start. Each case checks: the warning about `dbkey.dev` is logged once when `watchtower.db` became encrypted in this start (not in the last case); the failure line names `agentlog.db` and never says that the database is unencrypted; `watchtower.db` opens with its rows; the next call encrypts `agentlog.db` and the key id is the same. The kill between the files is a case of F25.
  - F24 `TestDaemonStopDuringEncryption`: the context ends before the export, during it and during the swap: `errStoppedWaitingForKey`, the pid file is removed, and the database opens afterwards.
  - F25 `TestDaemonStartAfterAKilledEncryption`: from each state that the existing crash tests of `dbencrypt` leave, the next daemon start gives an encrypted database with every row. A kill while the key is being made is not a case here: it is the pending-file case of F26 (ask #3184).
  - F26 `TestDaemonKeepsALostKey`, table: `dbkey.json` without `dbkey.dev`; `dbkey.dev` alone; a pending file whose key is gone; no key file but a row in `account_secrets`. The database stays plaintext, no key file appears, moves or changes, and the log has the reason and the ways out, with no promise of a new try. Each line with the old key files first says to stop the background sync and how to see that a new key is in use. Then it has any key file of that name moved out of the folder and kept, also when it was missing, before the old one goes back. Then the old files are put back: sign-ins open, and the next start encrypts with the old key. In a second run a new sign-in is made instead: the next start encrypts with the new key, and an old `dbkey.dev` is still there under its set-aside name. An exposed `dbkey.dev` is a case of its own: the step changes and logs nothing, and `openDaemonDatabase` returns `ErrKeyFileExposed`. A plain `dbencrypt.Run` without the option still replaces the lost key.
  - F37 `TestOpenRefusesBesideAnOrphanOriginal` (`internal/db`), for `watchtower.db` and `agentlog.db`, missing and zero bytes: the error is `ErrOrphanTemp`, no file is created, changed or deleted. An encrypted or absent `.encrypting` file does not refuse. `TestDaemonStopsBesideAnOrphanOriginal` (`cmd`), on `linux` and `darwin`: two starts in a row end with the error, the log names both files, and after the rename every row is there. For an `agentlog.db` orphan the daemon starts, logs the sentence once, creates no `agentlog.db` and leaves the original, also after two starts.
  - F38 `TestDaemonKeepsASwappedDatabaseWithoutItsKeyFile`: the database is swapped, a row is written, `dbkey.json` is taken away: two starts change no file and give the missing-key error. After `dbkey.json` is back the row is there. `dbencrypt.Run` without the option still rolls back.
  - F40 (D13, ask #3191), both files, `linux`, `darwin` and the manual command: a plaintext pair is refused, both files keep their bytes over two starts, no failure is counted, the database opens; the Mac app's launch step opens the database too.
  - F39, Swift: opening the app's database beside an orphan original creates no file. If the open path already refuses a missing file, the test only pins that.
  - F31 `TestDaemonNamesUnencryptedCopies`: with a plaintext `watchtower.db.bak-1` beside the database the log names it and `watchtower db plaintext-copies --delete`; the file stays.
  - `TestLogEncryptionDueForADevKey` takes the platform; on `linux` nothing is logged. `logEncryptionDue` keeps its three arguments. `TestRunSyncDaemon_CallsLogEncryptionDue` is not touched.
- [ ] **Step 2: Run.** `go test ./internal/dbkey ./internal/dbencrypt`, `go test ./cmd -run 'Encrypt|DaemonOpen|DaemonKey|SyncKey'` — FAIL.
- [ ] **Step 3: Implement.** `openDaemonDatabase` calls `encryptAtDaemonStart` between the schema upgrade and `db.Open`. It returns at once when `goos` is not `linux`, the store is nil or `CheckDir` says not due. It logs the start line, calls `dbencrypt.Run` with `KeepLostKey` and no `Force`, then logs the result with the sentences of `cmd/db_encrypt.go`. After every `Run`, also a failed or stopped one, it looks at `Result.Files`: when `watchtower.db` is there, it logs the success line and the copies at once. The failure line takes the names of the files that are still plaintext from `dbencrypt.Inspect`, not from the error. On `dbencrypt.ErrInUse` it waits 5 seconds and runs again, at most 12 times; the wait is a package variable that tests replace and that ends with the context. With `KeepLostKey`, `key()` calls `ForEncryptionKeepingKey`: under the key lock it returns the key or the pending key that loads, mints only when none of `dbkey.json`, `dbkey.json.pending` and `dbkey.dev` exists, and otherwise returns the load error (`ErrKeyFileMissing` when only the key file is gone). Before a mint, `dbencrypt` reads whether `account_secrets` has a row; a database older than that table has none, and any other read error stops the step. A key error does not count toward the failure limit. `keyForFrom` looks for the plaintext original before it asks for a new key; `ErrOrphanTemp` moves to `internal/db`, and `dbencrypt.ErrOrphanTemp` is the same value. With `KeepLostKey`, a swapped file without key files returns `ErrKeyFileMissing` in place of the rollback. Check that Start fresh, `--restore-plaintext` and `db compact` never pass through a state that the new refusal stops.
- [ ] **Step 4: Run** the same commands plus `go test ./cmd -run 'Sync|Hub|Headless|Service|Compact'` — PASS. `make lint-diff`. The Linux build job's commands as far as they run here.
- [ ] **Step 5: Commit.** `feat: encrypt an old Linux database at daemon start (#994)`

---

### Task 9: Guide, notes and the gate again (#3694, part 3)

**Depends on:** Task 8. **Weight:** mechanical (docs), hard (gate). **Promise:** a Linux user knows that the database becomes encrypted by itself and that a backup needs `dbkey.dev` and `dbkey.json`.

- [ ] **Step 1: Guide.** `headless-host.md`: "Encrypt an older database" says that it happens at the next start of the background sync, what the log shows, and that a backup needs `dbkey.dev` and `dbkey.json` with `watchtower.db`; the command stays for doing it by hand with the sync stopped and for a host without the daemon. A new short paragraph "Before you update" says: a version without database encryption cannot open the database afterwards, so stop the sync and copy the workspace folder first. It also says that `watchtower db shell` replaces `sqlite3`. The page stays under the size limit. `privacy.md`: the same fact in its Linux part, with a link. `database-cannot-be-unlocked.md`: the exposed key file with `chmod 600`, the refusal beside an orphan `.encrypting` file with its way out, and no recovery without `dbkey.dev` on Linux. `reference/cli.md` where it names the manual step. `start/always-on-host.md` says that the Pi's database is not encrypted with a key of its own: check that against the code and correct it.
- [ ] **Step 2: Notes.** `db-encryption.md` ("Launch order", O13 (a), the status texts, `ErrKeyFileExposed`), `tray-daemon-lifecycle.md`, and the summaries in `docs/features/README.md`.
- [ ] **Step 3: Check.** `go test ./docs/guide` — PASS. `grep -rn 'db encrypt' docs/guide docs/features` leaves no text that tells a Linux user that the command is the only way.
- [ ] **Step 4: Commit.** `docs: an old Linux database is encrypted by itself (#994)`
- [ ] **Step 5: Full gate** once, after a Claude review and `codex-review` of the range of Tasks 7–9: every job of the CI workflows by its own command.
- [ ] **Step 6: Push and update the text of PR #1334.** The text gets an "Upgrade note" paragraph for the release notes: on Linux the first start encrypts the database, an older version cannot open it afterwards, copy the folder first. The PR is not merged (the owner's words). If a hook parks the push, tell the owner.
- [ ] **Step 7: Wait for green CI on GitHub** at the pushed head, in the background. The new work is for Linux and this Mac cannot run it, so the task is not done before `go-build-linux` and all three shards of `go-test` have passed there. A skipped job is not a pass. `go-test-race` does not run for a push or a PR (nightly or by hand only): the race pass is `make test-race` in Step 5, on the Mac. `linux-build.yml` runs only when its own files change. Read each job's conclusion, and check in the `go-test` log or by its package list that `internal/dbkey`, `internal/dbencrypt` and `cmd` ran and were not skipped. A red job is fixed at its cause and pushed again.

## Coverage

| Spec | Task |
|---|---|
| Table, seal, key rule, F10, F12 | 1 |
| Code, move, legacy files, F1–F7, F9, F16, P2, contracts | 2 |
| One-use refresh tokens, removal, F8, F17, F19, P1 | 3 |
| Desktop, F20 (Settings) | 4 |
| Linux, recovery phrase, status line, F11, F13, F14, F15, F18, F20 (CLI) | 5 |
| Guide, policy, notes, gate | 6 |
| Permission check, kept key file, status text, F27–F30, F32, F35, F36 | 7 |
| Automatic step on Linux, A8, D10–D13, F21–F26, F31, F33, F34, F37–F40 | 8 |
| Guide and notes of the addition, gate | 9 |
