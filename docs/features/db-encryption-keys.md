# Database encryption: the key

How the workspace's key is made, stored and read, and what each caller does when it cannot be had. Overview: [db-encryption.md](db-encryption.md). No goose migration is involved: the key lives in files and the Keychain.

## Kinds, items and files (`internal/dbkey`)

- **`mac`**: macOS with the `com.apple.application-identifier` entitlement. The Keychain access group is that identifier, read at run time from the process's own entitlement, never a constant. Without the entitlement no `SecItem*` call is made at all.
- **`dev`**: macOS without it (`swift run`, `go run`, `go test`, an unsigned build) and every platform with no Keychain. The key is the file `<workspace>/dbkey.dev` (0600); the encrypted code path is the same. Off macOS `dbkey.SystemKeychain()` is nil.
- `Store.Capability()` picks the kind when a key is minted. A `mac` sidecar copied to another platform is refused beside an encrypted database, and is a lost key beside a plaintext one (`dbkey.ErrOtherPlatform`).
- **Two Keychain items** (`attrs.go`, `keychain_darwin.go`), in the data protection keychain, `AfterFirstUnlockThisDeviceOnly`, never synchronizable:
  - the Secure Enclave key: P-256, tag `com.watchtower.dbkey.se.<key_id>`;
  - the wrapped key: a generic password, service `com.watchtower.dbkey`, account = key id, value = ECIES of the 32-byte key.
- **The Keychain is never asked to prompt:** every query sets `kSecUseDataProtectionKeychain` and `kSecUseAuthenticationUIFail`. There is no login-keychain path.
- **Reading `dbkey.dev`** (`readDevKey`, `internal/dbkey/dev.go`): opened with `O_NOFOLLOW|O_NONBLOCK`. A link, a socket, anything not a regular file, or any permission for group or others is `ErrKeyFileExposed`. It is not key loss, and nothing offers Start fresh. Swift's `DatabaseKeyStore` checks the same.
- **One key for both files.** A process caches each loaded key per directory for its life; `Store.Existing` hands out a fresh copy each call, and the engine zeroes it after use.
- A keyed open costs each process about 12 ms: the Secure Enclave unwrap plus two Keychain reads.

## Named failures

`internal/dbkey/errors.go`; every opener surfaces them through `errors.Is`.

| Error | Means |
|---|---|
| `ErrLocked` | before the first login after a boot |
| `ErrKeyMissing` | no item, no Secure Enclave key, a blob another enclave wrapped, or an encrypted file with no sidecar. `ErrKeyFileMissing` is its form for a missing `dbkey.dev` |
| `ErrNoEntitlement` | this build cannot use the Keychain |
| `ErrSidecarCorrupt` | `dbkey.json` does not parse |
| `ErrKeychain` | any other status; `*OSStatusError` unwraps to it |
| `ErrKeyFileExposed` | see above |
| `ErrCreateBusy` | the wait for `dbkey.lock` ran out |
| `db.ErrWrongKey` | the key loads but does not open the file |
| `db.ErrDatabaseDamaged` | no key could open this file, see below |
| `db.ErrNoKeySource` | an encrypted file in a process that installed no key source |

- **Only `ErrUnwrapRejected` and `errSecItemNotFound` mean a lost key.** An unentitled read returns `errSecItemNotFound` too, which is why the entitlement is checked before any Keychain call.
- **A damaged database is not a wrong key** (`internal/db/keying.go`): a file a loaded key does not open is damaged when it is shorter than one page or not a whole number of pages, or when its sibling (`watchtower.db` and `agentlog.db`) opens with the same key. A page-aligned file whose sibling is damaged too stays `ErrWrongKey`, since a damaged sibling proves nothing. Swift mirrors the proof in `DatabaseManager.keyDoesNotOpen(path:key:)`. Opening the sibling may leave empty `-wal`/`-shm` files beside it.

## Creating a key: the pending sidecar

Keys are created by `workspace init`, `db migrate` and any creating `db.Open`, under the `dbkey.lock` flock, re-reading after taking it, so two processes never mint two keys. `Store.ForNew`:

1. for `dev`, sets a `dbkey.dev` that has no `dbkey.json` aside as `dbkey.dev.stale-<stamp>` (it may be the last copy of a key);
2. writes `dbkey.json.pending` (key id and kind);
3. creates the Secure Enclave key, wraps and adds the item, or writes `dbkey.dev` and reads it back;
4. renames the pending file to `dbkey.json` (`Pending.Commit`, directory fsynced).

`Store.Mint` and `Pending.Commit` are the same steps split for the encryption of an existing install. Every crash state is read from the workspace's files, never from a Keychain search, because every workspace on the Mac has its own item in the group.

| Found under the lock, no `dbkey.json` | `ForNew` does |
|---|---|
| no pending file | mints |
| a torn pending file (written before any item) | drops it, mints |
| a pending file whose key loads | commits it |
| a pending file whose key is gone, no encrypted database | deletes the leftover items, drops it, mints |
| a pending file whose key is gone, an encrypted database present | `ErrKeyMissing`; nothing deleted |
| a pending file, `ErrLocked` or `ErrNoEntitlement` | returns that error; nothing deleted, nothing minted |

**A `dbkey.json` whose key is missing or damaged, with no encrypted database beside it** (a crashed onboarding, a deleted folder, a plaintext workspace brought to another machine), is set aside as `dbkey.json.stale-<stamp>` with its `dbkey.recovery` and `dbkey.dev`, and a new key is minted. When the pending key is a dev key, `dbkey.dev` stays where it is, because it is that key's file. Only the sign-ins sealed under the old key are lost. A `dbkey.json.pending` beside it is looked at before any file moves: a key that loads is used, and one that cannot be read now fails the call with every file in place. Beside an encrypted `watchtower.db` or `agentlog.db` the answer is `ErrKeyMissing`. Any other failure leaves everything as it is, so a dev build never takes over a signed workspace.

## `db.KeySource` and the openers

- **`db.KeySource{Existing(dir), ForNew(dir)}`** is installed once per process by `db.SetKeySource`. `cmd` installs `dbkey.Store` in `cobra.OnInitialize` (`wireKeySource`), so commands whose own `PersistentPreRunE` replaces the root's (`db compact`, `diagnostics`, `mcp`, the hooks) get it too. `internal/*` tests install none and stay plaintext.
- **The header is read on every new connection** of `Open`, `OpenExisting*`, `OpenReadOnly` and a keyed `OpenSidecar`, not once per handle. So a process that opened a file as plaintext before the encryption step keys its next connection. One that classified just before the swap and meets `SQLITE_NOTADB` unkeyed classifies and tries once more. Tests: `internal/db/keying_reclassify_test.go`.
- **Openers:** a plaintext file opens unkeyed; an encrypted one asks `Existing`; an absent one asks `ForNew`, only on a creating open. `OpenSidecar(path, migrations, db.Keyed())` keys `agentlog.db` the same way, except that a new `agentlog.db` beside a plaintext `watchtower.db` is created plaintext, so both are encrypted together later.
- `db.VerifyKey(path, key)` opens a private read-only connection as proof. `(*DB).Keyed()` is a latch: true once any connection of the handle opened keyed.
- **Swift** (`WatchtowerCore/Database/Key/`): `DatabaseFileState` has the same header rule, `DatabaseKeyStore.key(forDatabaseAt:)` is nil for a plaintext file. It keeps one descriptor per file open for the app's life, like Go's `dbfile.Classify`: closing one would drop the pool's SQLite locks and let `db encrypt` take the file under it. `classifyTransient` reads the `.encrypting` temp and keeps nothing.
- An unwrapped key that is not 32 bytes is a Keychain error in Swift, never key loss.

## Who sees which failure

Each failure has one sentence for every command (`cmd/dbkey_errors.go`). `cmd/testdata/dbkey/key_error_sentences.json` pins them, and the Desktop's `DatabaseKeyCopySentenceTests` read that file. The guide says what the owner does about each.

| Caller | Locked | Key missing, wrong key, damaged | No entitlement, no key source | Keychain error, damaged sidecar, busy, exposed key file |
|---|---|---|---|---|
| Daemon | waits, retrying every 30 s | logs the sentence and `daemonKeyStopHint`, exits 0 | the same | logs the sentence, exits 1 |
| One-off commands, `watchtower mcp` | exit 1 with the sentence | same | same | same |
| Hooks | fail open; the workbench brief says "is unavailable: <sentence>" | same | same | same |
| `watchtower diagnostics` (DIAG-01) | `unknown (database unreadable: key (locked))` | `key (<code>)` | `key (<code>)` | `key (<code>)` |
| Desktop | key screen | key screen with its variants | key screen | key screen |

- **An exposed key file** makes the daemon exit 1, so systemd starts it again and it works after the `chmod`. It does so beside a plaintext database too, and the encryption step stays out of it.
- **Refusals by file state, not by key.** With `watchtower.db` or `agentlog.db` missing or empty beside a plaintext `<file>.encrypting` (`db.ErrOrphanTemp`), every open refuses to create a database, because that file may be the only copy. For `watchtower.db` the daemon exits 1; for `agentlog.db` it goes on without agent analytics.

## `cache_size`

SQLCipher decrypts a page again on every read the OS cache serves, so keyed connections get a bigger page cache. `db.CacheBudget` (`internal/db/cache.go`) applies to keyed handles only.

| Connection | Budget |
|---|---|
| the daemon's warm connection (`CacheDaemon`) | the file's size, clamped to 64-512 MiB, read when each connection opens |
| `watchtower mcp` and one-off commands (`CacheCommand`) | 64 MiB |
| hooks and point reads (`OpenExisting*`), `agentlog.db` | the engine default (2000 KiB) |
| each Desktop connection (`DatabaseCacheSize.desktopKiB`) | 64 MiB |

- `internal/db/cmd/cachebench` times the hot scans on a plaintext and an encrypted copy at each budget (`-synth` generates the database). Run it on a copy, never on the live file. Full scans of a large encrypted table miss the cache at any sane size, so the hot paths avoid them:
  - **Inbox mentions and linkscan** read only rows past a saved watermark. So an edit that adds a mention or a Confluence link to a message already past it is not picked up.
  - **Channel stats** (Go `GetChannelStats`, Desktop `ChannelStatsQueries.fetchAll`) count from the partial covering index `idx_messages_channel_user_live`; its latest time is an expression over `ts`, since an index holding the generated `ts_unix` cannot be covering. Mentions take a `messages_fts` match as a superset and apply the exact `LIKE` tests to those rows only.
  - **Fallback:** the `LIKE` over every live row, when the search index cannot be trusted (`messagesSearchPending` in Go, `MessagesSearchState.pending` in Swift, shared test cases) or the owner's id is not one plain token. The Desktop's SQL is in `internal/db/testdata/channel_stats_desktop*.sql`; the bench runs it and a Swift test pins it byte for byte.

## The CLI helper bundle and the store

- **Why a bundle:** only a signed bundle with an embedded profile can hold the Keychain entitlement. The CLI ships as `Watchtower.app/Contents/Helpers/Watchtower CLI.app` (`com.watchtower.desktop.cli`, `scripts/WatchtowerCLI-Info.plist.in`). The app's `Contents/MacOS/watchtower` is a relative symlink into it, so old links and the Homebrew cask keep working. `watchtower-ocr` stays in the app's own folder, and `internal/extract` finds it through the outer app.
- **Signing:** `scripts/build-app.sh` embeds the app's Developer ID profile in the helper and signs it with `scripts/WatchtowerCLI.entitlements`, merged at sign time; the team id never enters the repo. Without a profile the helper gets no entitlements and the build warns: that build makes `dev` keys. `scripts/tests/test-build-app-cli-helper.sh` pins layout, order and the zip.
- The CLI-only download `Watchtower-CLI-<v>-arm64.zip` holds a stapled `Watchtower CLI.app`, and `scripts/install.sh` links the binary in it.
- `CLIBinaryStore` copies the whole bundle to `~/Library/Application Support/Watchtower/bin/` and makes `watchtower` there a relative symlink, so hook and MCP command lines keep their path ([tray-daemon-lifecycle.md](tray-daemon-lifecycle.md)).
- `findBridge` (`internal/hub/desktop.go`) takes the outermost `.app` on the executable's path, so the nested CLI finds its own app's bridge ([go-hub.md](go-hub.md)).

## Shared fixtures

`internal/dbkey/testdata/ecies_fixture.json` pins the item names, the sidecar and an ECIES blob (Go `TestECIESFixture`, Swift `DatabaseKeyFixtureTests`).
