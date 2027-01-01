# Always-on hub: accounts, purge and sign-in

How the two hosts agree that a row belongs to "the same account", what a purge on one host does to the other, how the holder's access facts reach the other host, and how the owner signs in on the always-on host from the Mac. Overview: [always-on-hub.md](always-on-hub.md). Purge contracts: [PURGE-01, PURGE-02](../inventory/account-purge.md). User steps: [guide](../guide/start/always-on-host-sign-in.md).

## Account map

Local account ids differ between the hosts, because the owner signs in in any order. So every record carries a directory of the accounts that its rows name, by a key that means the same on both.

| Account | Key |
|---|---|
| Slack | `slack:<team>:<user>` |
| Google | `google:<email>` |
| IMAP | `imap:<provider>:<host>:<port>:<email>:<folder>` |
| Jira | `jira:<cloud>:<owner>` |
| Linear | `linear:<org>:<owner>` |
| CalDAV | `calendar:caldav:<user>@<url>`, without the URL's userinfo, query and fragment |
| ICS feed | `calendar:ics:` and a hash of the feed URL; the URL never leaves the host |

Code: `internal/aoh/accounts` (`key.go`, `mapper.go`, `own.go`, `ics.go`).

### Writers

- **`accounts.Verify`** adds and re-keys `handback_account_map` rows. It compares the provider's identity with the account row and refuses a removed account (`ErrAccountGone`), another identity (`ErrIdentityMismatch`) and a CalDAV account without a username (`ErrNoIdentity`).
- It also writes `handback_account_seen`: a keyed hash of every key that it ever mapped. The HMAC uses a random secret of this host (`handback_host_secret`), so a hash cannot be checked against a guessed email without the database (`TestAOHSeenHashIsKeyedPerHost`). Rows are never deleted and hold no identity, so a purge leaves them.
- The purge steps delete map rows; the purge runner raises a row's generation.
- All of it is `HostLocal`, so two hosts never write the same row.

### Sending: the directory

- **Pack leaves a row unpacked while any account that it names has no key**, also a referenced one or the account behind a calendar event (`TestAOHUnkeyedReferenceHeldUntilVerified`). Records are never overwritten, so none may go out with a key missing.
- Pack stores the directory with the seq (`handback_batch_directory`) and Ship sends the stored one. A key that moves between the two cannot stop Ship, and rows packed under one key never go out under another (`TestAOHKeyMovedBetweenPackAndShip`).
- Pack reads each key again inside its write transaction. An account gone since then is stored as `Gone`. With another key or none, the groups that name it wait for the next Pack (`TestAOHPackRechecksDirectoryAtWrite`, `TestAOHPackRecheckLeavesRekeyedOut`).
- A row whose own account is gone has its log rows dropped. A gone account that a row only refers to goes into the directory as `Gone`, without a key.
- **The same identity added again.** When `Verify` maps a key that another local row held, the key moves to the new row. A reference to the old, removed row still ships the key, and the entry names the new row as `via`, so that a purge of the new row finds it too (`TestAOHReferenceToReAddedIdentityShipsKey`, `TestAOHPurgeStripsAliasEntry`).
- Directory size is budgeted at the largest form that the second read or a purge can give it, so a stored seq always seals (`TestAOHPackedAtLimitSealsAfterRecheck`, `TestAOHLoneRowSealsAfterPurgeRewrite`).

### Receiving: three states

Apply translates inside its write transaction through `AccountMapper.Resolve`: account id columns, namespaced Slack ids, and ids in JSON only at the declared paths. Free text such as `"2:QA checks passed"` stays as it is.

| State | When | What happens |
|---|---|---|
| Mapped | The map row is there, the account lives and its identity still equals the key | The id is rewritten |
| Gone | Removed, purged, deleted or connected to another identity here; or the key was seen but is not mapped; or the directory says `Gone` | The account's own rows are dropped and the seq goes on |
| Unmapped | The key was never mapped here | The batch waits and the stall is recorded |

- All references of a row are resolved first, so the result does not depend on column order. An own account that is gone wins over an unmapped reference (`TestAOHTranslateOwnGoneBeatsUnmapped`).
- A gone account that a row only refers to is removed, never rewritten to another account. Its JSON element goes, a nullable column becomes NULL, and a NOT NULL column drops the row (`TestAOHTranslateGoneNonOwnReference`, `TestAOHGoneReferenceRemovedNotRowDropped`).
- A stall is kept in `handback_account_stall`. `accounts.StalledAccounts` returns the keys in display form, without a secret, and the status block shows `account_unmapped` (`TestAOHUnmappedAccountStallIsReported`). `Verify` or the writer's next applied seq clears it.
- The records of one seq can disagree when a purge ran between two saves. The merged directory keeps one entry for an account and `Gone` wins (`TestAOHMergedDirectoryGoneWins`).
- **Account-key reads go through the caller's querier.** The pool has one connection, so a read through the DB handle while a transaction is open waits for ever.
- A database error in `Resolve` stops Apply. It is never read as "not found".
- `ProjectCursors` writes only the projected columns, forward only. Tokens, status and unknown columns are logged and dropped (`TestAOHCursorProjectionApplies`).

## Purge across hosts

A purge on one host also deletes the account's journal records from the relay, those of both hosts, and tells the other host. The local purge never waits for the relay. Code: `internal/aoh/purge` (`Purger`), run by the host runner on both roles.

1. **Capture.** The trigger `aoh_purge_capture` (after a delete on `handback_account_map`) keeps key, source and generation in `handback_purge_pending`, inside the purge step's own statement. `Verify`'s re-key sets `handback_map_rekey` and so captures nothing. `journal.InstallTriggers` installs the trigger, not a migration, so that the drift repair still works (`TestAOHPurgeCaptureTriggerLifecycle`).
2. **Convert.** First on every tick, without network, each pending row becomes tags under every key epoch in `handback_purge_relay`, and the key's generation goes up by one. The plaintext key lives only until this tick (`TestAOHPurgeConvertsWhileRelayDown`, `TestAOHPurgeConversionKeepsPendingOnFailure`).
3. **Relay work.** The runner saves `purge/<tag>/<self>`, which also asks for a key rotation, then deletes all records with the tag. A row that the relay refuses waits for the next tick and does not stop the next row (`TestAOHPurgeRefusedRowDoesNotBlockTheNext`).
4. **The other host** reads the purge record and compares generations. Its own row is newer: it is a later sign-in, its data stays and the record is only marked (`TestAOHPeerPurgeRecordOfAnOldGenerationKeepsNewData`). Else it raises the generation, deletes the account's unshipped log and batch rows and queues its own tags for deletion (`TestAOHPeerPurgeRecordBumpsGeneration`). It does not delete the account's data.

**Which tags the other host queues.** Its own generation always, and at most the last 64 above it (`maxPeerGenerations`). A record past the kept cursor is looked for by a scan of up to 64 zone pages a pass; the scan's progress is in memory only.

Rules that keep this correct:

- **Generations only go up.** `Verify` maps a key at or above the purge's next generation, so a retried delete names only old tags and an account signed in again keeps its new records (`TestAOHVerifyGenerationFloor`, `TestAOHPurgeRetryKeepsNewGeneration`). A record with a generation of 2^40 or more is ignored.
- **A record under a key epoch not held yet waits** for the keybox (`TestAOHPeerPurgeRecordWaitsForItsEpoch`). One that does not open for another reason is marked handled.
- **Each purge record has one writer**, the host that its name ends in. The purge tables are written by the runner alone, except `handback_purge_pending`, which the trigger fills.
- **The purge also rewrites stored directories** to `Gone` (step "aoh account directories"), so no identity stays in a packed seq (`TestAOHPurgeStripsStoredDirectory`).
- **Later rows of the peer for that account are dropped** through the seen hash until the owner signs in again (`TestAOHPurgedAccountRowsAreDropped`).
- Handled marks go after 31 days, past the relay's own 30. A queued tag never expires by age, however long the relay is away (`TestAOHPurgeUnsavedRecordNotPruned`, `TestAOHPurgeUndeletedRowOutlivesRetention`).

Limits:

- A seq whose records were all deleted leaves a gap until the peer asks for it again. The resent record is without the account's rows but its name still ends in the old tag.
- A record that names the purged account only as a reference carries another account's tag. Only the key rotation makes it unreadable: see [key rotation](always-on-hub-host.md).

## Access stamp: the purge lease on a linked pair

Main purges an account when the install has not reached its source for 30 days (PURGE-01, `access_ok_at`). Only the lease holder syncs, so without more the other host's clocks would go stale and it would purge live accounts.

- **The stamp.** Each host publishes `access_ok_at` of its Slack, Google, Jira and Linear accounts in `applied/<host>` on every tick. IMAP and calendar accounts have no access facts.
- **The apply** (`internal/aoh/host/stamp.go`). The host without the lease moves its own `access_ok_at` forward, never past its own now, and never on a purged, removed or revoked account. So the peer's access never cancels this host's revoke purge (`TestAOHAccessStampNeverClearsRevocation`). The holder applies none.
- A holder of an older build sends lists without `Stamps`. That is no evidence, and nothing counts as applied (`TestAOHAccessStampOldHolderBuild`).
- A stamped key that is not mapped here holds the lease purge of that whole source (`TestAOHAccessStampUnmappedSources`).

**The gate** (`leaseGate`, `internal/daemon/aoh_gate.go`). A linked host without the lease runs a scheduled lease purge of a live account only after stamps landed since the step's start. Revoke purges, removed accounts and a purge already running go as on an unlinked Mac. So a Mac back after weeks never purges before it read the holder's stamps (`TestAOHPurgeLeaseSkippedWhileJournalBehind`, `TestAOHPurgeLeaseWithNoticeWaitsForStamps`, `TestAOHPurgeLeaseGateScope`).

**The refresh** (`RefreshStamps`, at most 60 s) makes the runner do a tick and waits for its stamp result. `Run` stays the only owner of relay I/O; a second reader would race it. There are at most two refreshes in a cycle, and after the first one fails the second step holds at once.

**Failures.** The relay is away, the record is unreadable or an apply fails: both purge steps hold. A restart sets the stamp time to zero, so nothing lease-driven runs until stamps are applied again. When the holder itself lost access, its stamp stops and both hosts reach the deadline as one Mac would.

## Sign-in on the AOH

The owner signs a source account, a Quick Connection or an ICS feed in on the always-on host from the Mac, through the `peer` zone. The always-on host redeems the code and keeps every secret itself.

| Record | Writer | Holds |
|---|---|---|
| `oauth/<n>/client` | Mac | Kind (`provider`, `mcp`, `ics`), the OAuth client with its secret, the redirect, the expected account key, the MCP server or the feed |
| `oauth/<n>` | Always-on host | State, S256 challenge, status, reason, the account's display name |
| `oauth/<n>/code` | Mac | Code and state, or the browser's error |

All are sealed with the record name as extra data. Each side deletes its own records of a finished flow. A flow lives `FlowTTL` (10 minutes of relay time).

**On the Mac** (`cmd/aoh_signin.go`): `watchtower aoh signin --provider google --account <id>`, `--connection <id>`, or `--ics` with the feed URL on stdin; `--json --stream` is for the app.

- The CLI serves the loopback callback (Google ports 18501–18510, MCP 18541–18550). It builds the authorize URL only when it has a state and an S256 challenge.
- A Quick Connection must use https, or http on loopback, and the Mac's managed policy is checked before the CLI listens (`TestAOHSigninMCPPolicyOnTheMac`).
- `watchtower aoh accounts [--json]` lists the Mac's accounts and connections with their state on the always-on host: `none` when it has none, `unknown` when its list was not read. It holds no secret (`TestAOHAccountsListHasNoSecrets`).

**On the always-on host** (`oauth.Host`, built by `cmd/aoh_oauth_google.go`):

- The PKCE verifier, the DPoP key and every token stay there (`TestAOHOAuthPeerPayloadHasNoVerifier`). Logs name a flow by id and error class only (`TestFILES01_AOHOAuthLogsNoCodes`).
- The verifier is saved to `<hub dir>/oauth/<n>.json` (0600) before the request record, so a crash writes the same challenge again.
- **The code goes to the provider at most once.** The file is marked `redeeming` first; a flow found so after a crash ends as `code_rejected` (`TestAOHOAuthInterruptedRedeemNotRetried`). After the grant is stored, a failed `Verify` is retried without a redeem (`TestAOHOAuthVerifyRetryDoesNotRedeemAgain`).
- An identity other than the expected one is refused and not stored (`TestAOHOAuthIdentityMismatchNotStored`).
- A connection is matched by name and URL, so two names at one URL stay two. An empty tool allowlist stays empty and does not become "all" (`TestAOHOAuthEmptyAllowlistSurvivesTheWire`).
- A store retried after a crash finds the row that it added (`TestAOHGoogleStoreTwiceOneRow`, `TestAOHICSStoreTwiceOneAccount`).

**DPoP** (`internal/dpop`). Google tokens on the always-on host are bound to a P-256 key in `<hub dir>/dpop_google.json` (0600, never in the database or the zone). A `Bearer` answer is refused (`TestGoogleDPoPRefusesBearerToken`) and a lost key asks for a new sign-in. The Mac keeps plain bearer tokens (`TestGoogleNoDPoPOnMac`). `cmd/aoh_dpop.go` sets the signer for the process, so every call site that builds a Google config signs. The key is created only when absent, also across processes, and never replaced (`TestDPoPKeyCreateNeverReplaces`).

**Revoked there.** Each tick publishes the grants in `applied/<aoh>`. `journal.RequestResend` writes the same record without lists, which reads as `unknown`, never as an empty list (`TestAOHResendRequestDoesNotEmptyHostList`). A grant revoked on the always-on host asks for a sign-in there and leaves the Mac's grant alone (`TestAOHRevokedGrantOnAOHKeepsMacGrant`).

Limits:

- Slack, Jira, Linear and Outlook have no adapter yet and the CLI refuses them. CalDAV and IMAP use passwords, not this flow.
- The sign-in does not turn on the sync switches that `google login` turns on (`enableGoogleSyncSwitches`).
- A connection that is only on the always-on host has no "Remove".
- A grant that was redeemed and then refused is not revoked at the provider.
- A connection's state comes from `external_connections.status`, not from its secret file.
