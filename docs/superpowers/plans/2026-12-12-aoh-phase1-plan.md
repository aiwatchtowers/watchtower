# Always-on Hub — Phase 1 (self-hosted AOH on a Pi) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A Raspberry Pi the owner installs keeps the briefing and Inbox going while the Mac sleeps, and the Mac's morning state equals a Mac that stayed awake (spec §11 Phase 1 gate).

**Architecture:** The Pi runs main's headless daemon and hub (`service install`, `hub pair`) plus a new `internal/aoh` layer. That layer has four parts:
- a writer lease in a new relay zone `peer/<ws>`, sealed with a workspace key;
- a lease gate in the daemon cycle;
- a hand-back journal: SQLite triggers write `handback_log`, rows are shipped through a column allow-list as sealed batches, and the other host applies them idempotently;
- a `config` record the primary publishes.

The phone gets a "one workspace, two hubs" layer in the Kit that takes briefing and Inbox slices from the holder. Relay changes go in the relay repository as separate tasks.

**Tech Stack:**
- Go 1.26: `database/sql` over the in-repo SQLCipher, goose migrations, `internal/hub/transport` (relay, memfake, relaytest).
- Relay: Cloudflare Workers (TypeScript, vitest) plus its Go client, in `<relay checkout>`.
- Swift: WatchtowerKit (`make kit-test`), WatchtowerMobile (`make mobile-test`) and WatchtowerDesktop. Screens come only after the Phase 1 UI spec.

**Spec:** `docs/superpowers/specs/2026-11-03-always-on-hub-design.md` (approved 2026-12-12). The phase 1 scope is:
- §11 row 1;
- every §11a row whose phase is 1;
- the Pi part of the refresh routing ("1 (Pi: holder always set)").

## Decided points this plan builds on

- **P1 (b):** the phone resends on `not_holder`.
- **P2 (a):** QR through Desktop. That belongs to the hosted option, not Phase 1; a Pi pairs through the terminal `hub pair`.
- **P3 (a):** accept the slots, with no relay change. §13 p. 4 is dropped (ask #2439; spec Decision 38).
- **P4 (a):** a non-holder's insert into a replicated table becomes an owner action to the holder. Edits of existing rows are local and merged by relay order (P17 (a)).
- **P5 (a):** a workspace key, carried in keyboxes.
- **P15** is deferred to the hosted option (ask #2439); not Phase 1.

- **P6 (b):** memory ships as the vault's changed files only, no git history; the AOH reindexes; a recording turned private after its recap shipped gets a journalled drop (ask #2444, Decision 47).
- **P7 (a):** the main AI chat stays on the primary; while the AOH holds the lease the phone's Chats tab says the tower is away (ask #2444, Decision 48).
- **P8 (a):** the owner runs `watchtower ai background allow` on the AOH at setup; the Mac's answer does not travel; no BGAI change (ask #2444, Decision 49).
- **P9 (a):** `slack:live` recipes run only on the primary; their due times pass with no run while the AOH holds the lease (ask #2444, Decision 50).
- **P10 (b):** Desktop sends the account's OAuth client through `peer` only at sign-in, next to the PKCE request (ask #2445, Decision 43).
- **P11 (a):** a Pi is updated by the documented tarball steps; no `watchtower update` verb (ask #2445, Decision 44).
- **P12 (a):** the journal carries a per-account access stamp that moves the receiver's `access_ok_at` forward; a host without the lease runs `phaseAccountPurgeLeases` only once caught up with the journal (ask #2445, Decision 45; spec §6.1).
- **P13 (c):** AOH migrations run as a second goose run with their own embedded directory and version table `aoh_goose_db_version`, after main's `Up` under the same migrate lock (ask #2443, Decision 39).
- **P16 (a):** `automations` by natural key with a local `path`; `automation_runs` host-scoped like `pipeline_runs`; workbench recipes primary-only (ask #2443, Decision 40).
- **P17 (a):** the Mac's edits of existing owner-state rows are local writes merged by relay order; inserts stay owner actions (ask #2443, Decision 41).
- **P18 (a):** a `host` column only on host-scoped tables (ask #2443, Decision 42).
- Contract amendments **approved** (ask #2445, Decision 46): AUTO-10 (lease-away due times of workbench and `slack:live` recipes pass with no run, Task 21), AUTO-08 (a waiting run resumes on the new holder, Task 21), PURGE-01 (the 30-day lease counts the holder's access stamp, Task 19).

## Needs owner

Nothing. Every open point that blocked a task is decided (asks #2438, #2439, #2443, #2444, #2445), and the AUTO-10, AUTO-08 and PURGE-01 amendments are approved. No task waits on the owner; Task 6's mockups still go to the owner for approval as part of that task (Decision 15), and Task 1 waits on the relay's owner session, not on a decision.

P14 (the database key on Linux) does not block Phase 1. A Pi runs with disk encryption only until the Mac's Stage 2 ships its key model; the Task 32 guide says so. P15 is deferred.

The PURGE-01/02 and SRCDEL notes do not change meaning and need no approval.

## Spec corrections

The spec errors found while planning (the gated phase list, the FEAT-01 case count, the vault cause location, chapters as a column, the missing tables, the Swift locations, the LIVE-01 deny rule, record names with the writer host, the new schema items, the P13 goose facts) were applied to the spec on this branch; the open ones became P16–P18, now decided.

## Global Constraints

- **Repo model.**
  - The `.agents/skills/watchtower-*` app copies are never committed.
  - Relay work happens in `<relay checkout>` (Tasks 1–4). Its Go copy is pinned at `internal/hub/transport/relay/VERSION` (`771a99e`) and moved by `make relay-proto RELAY=… REF=…`.
- **Public-repo hygiene still applies.** No real ids, corp domains, names or local absolute paths. Use `acme`, `example.com` and `<owner-slack-id>`. `bash scripts/leak-check.sh` is clean before each merge.
- **Lease timings (spec §6.1).**
  - TTL is 10 min of relay time; the holder renews every 60 s.
  - A host takes the lease only when NTP-synchronised (`timedatectl show -p NTPSynchronized` = `yes` on Linux, the system sync on the Mac) and within 30 s of the relay's time; otherwise it reports `clock_unsynced`.
  - A host never compares its wall clock with an expiry.
- **Journal (spec §6.3).**
  - A batch is ≤ 900 KB: `{format, epoch, baseline_id, seq_from, seq_to, rows}`.
  - A seq gap older than 10 min sends `resend_from`.
  - The relay keeps journal records 30 days.
  - The seed holds 30 days of raw rows plus all derived, context and cursor tables.
  - One `BEGIN IMMEDIATE` transaction per batch apply, with no network inside it.
- **Every journalled table ships through the column allow-list.** Never `SELECT *`. `meeting_recaps.source_text`, transcript text, audio paths, tokens and prompt bodies never ship.
- **Never journalled:**
  - workbench tables;
  - Watchman;
  - meetings' transcripts and audio;
  - agent analytics;
  - `kb_*`, `ext_*`;
  - the memory index;
  - the `chat_` tables;
  - `tower_requests`, `hubstate.db`, `account_purges`;
  - account tokens and auth state.
- **Lease gate position.** It sits at the same early point as FEAT-01 and BGAI-01. A skipped phase writes no `pipeline_runs`/`automation_runs` row and takes no lock.
- **Writes are `BEGIN IMMEDIATE`, short and network-free.** Read-only transactions use `BeginTx(ctx, &sql.TxOptions{ReadOnly: true})`.
- **FILES-01.** AOH logs carry ids and counts, never row text, keys, codes or tokens. Each new package gets a `TestFILES01_*`.
- **Phone strings name a tower, never "Mac"** (`TowerWordGuardTests`).
- **No Desktop or phone screen work before the Phase 1 UI spec (Task 6) is approved.** Go, relay and Kit-model work does not wait. Desktop reads the hub only through `hub … --json` and the control socket (`DesktopNeverOpensTheSidecarTests`).
- **Inner loop per task** (CLAUDE.md "Agent-driven runs"):
  - Go: `go test ./internal/<pkg>` plus `make lint-diff`.
  - Swift: `make test-swift FILTER=…`, `make kit-test FILTER=…` or `make mobile-test MOBILE_FILTER=…`, plus `make lint-swift`. `lint-diff` checks no Swift.
  - Generated interface: `make gen-interface`, then `make gen-interface-check`.
  - The full gate runs only in Task 33 (and per phase by the controller).
- **Tests use no wall-clock waits.** Use synctest, fakes and a test clock; the relay clock is a fake in memfake and relaytest. Tests that spawn processes reap their process group. Git-creating tests call `gittest.DisableBackgroundGit()` in `TestMain`.

## Review Focus

1. **A phone `inbox_act` reaches the holder in the seconds before its lease expires** (the Mac took it after a Pi network blip). Expected: the act is applied exactly once, by the host that holds the lease when it applies, or refused `not_holder` and resent. It is never applied on a host whose writes fencing later voids.
   - Test `TestAOHTowerRefusesActAfterLeaseExpiry` in Task 18.
2. **The owner dismisses an Inbox item on the Mac while the Pi holds the lease, and the Pi edits the same row** (the detector updates it). Expected: the later change in relay order `(zone_seq, pos)` wins on both hosts; on a tie in relay order the primary's (the Mac's) change wins (spec §6.3, Decision 23; `TestAOHMergeTieGoesToPrimary`). A local unshipped edit counts as later than any incoming change, and both hosts converge.
   - Test `TestAOHApplySkipsRowWithNewerLocalChange` in Task 14.
3. **Both hosts ship batch seq 1 under the same baseline** (the holder its rows, the non-holder its host-scoped rows). Expected: both batches are stored and applied; neither overwrites the other.
   - Test `TestAOHRecordNamesCarryWriterHost` in Task 9.
4. **The Mac sleeps mid-cycle while holding the lease and wakes after the TTL** (the Pi has taken over). Expected: the Mac runs no further gated phase and ships nothing under the old epoch.
   - Test `TestAOHWakeRechecksLeaseBeforeNextPhase` in Task 12.
5. **An account is signed in on the Pi only.** Its rows hold every batch that names it on the Mac (§5.1: an unmapped account's batch waits). Expected: the Mac says which account blocks the journal and how to fix it, instead of silently freezing the Inbox.
   - Test `TestAOHUnmappedAccountStallIsReported` in Task 15.

---

## Tasks

### Task 1 (relay repo): `peer` zone kind

**Goal:** Add a `peer/<workspace_link_id>` zone kind (§13 p. 1):
- host hubs are members with conditional writes; phones are readers;
- `ZoneChanged` carries inline records, as for the other kinds;
- the primary creates the zone and adds or removes host members with a one-time invite token the joining hub presents;
- the creator can delete the zone with all its records and can turn a host member into a reader (removing an AOH, spec §6.5; Task 35);
- **readers:** any host member adds and removes phone readers; only the creator adds and removes host members. Reason: the AOH must add a phone paired to it while the Mac sleeps (no queue that waits on the Mac), and a reader cannot write, so a host adding one never widens who writes. A removed reader's next read gets `not_permitted` and it gets no further `ZoneChanged`;
- the account can remove one of its hub devices, freeing its hub slot (P3), if the relay has no such op today.

**Repo:** `<relay checkout>`. Not edited by this plan; its owner session executes this task.

**Files** (verified with `git show origin/main:`):
- `gen/relay/v1/zone.go`: `ZonePeer`, `ParseZone`.
- `proto/relay/v1/relay.proto`.
- `worker/src/do/zone/acl.ts`, `worker/src/do/zone/fanout.ts`, `worker/src/client/zones.ts`.
- Tests: `worker/test/acl.test.ts`, `worker/test/helpers/zones.ts`, plus the Go `gen/relay/v1` tests.

**Depends on:** none.

**Failure cases.**
- A member removed mid-op gets `not_permitted` on its next op.
- A worker restart loses no membership (the members row is in the DO's storage).
- An invite token can be used once and expires after 15 min.

**Writers and races.** Members write records under `expect` preconditions; the relay serialises them per zone (one DO), and the loser of a conditional write gets `conflict`. Only the creator manages host membership; any host member manages phone readers. Two hosts adding the same reader is idempotent; an add racing a remove of one reader is serialised by the DO, and the later op wins.

- [ ] **Step 1:** Write the failing worker tests: a host member saves; a phone reader reads but cannot save (`not_permitted`); a non-member cannot read; an invite is single-use; `ZoneChanged` to a member carries the record inline; a non-creator host member adds a phone reader, which then reads, and removes it, whose next read gets `not_permitted` and who gets no further `ZoneChanged`; a host member cannot add a host member; a reader cannot add a reader; a demoted host member reads but cannot save; the account removes a hub device and its slot is free; a worker restart between an add and its first read keeps the reader; the creator deletes the zone and a member's next op gets `not_permitted`, while a non-creator's delete is refused.
- [ ] **Step 2:** Implement the kind, the ACL and the invite. Run `cd worker && npm run typecheck && npm run lint && npm test`; the Go side runs `make gen && make test && make lint`. All pass.
- [ ] **Step 3:** Commit in the relay repo. Record the commit for Task 5's pin.

### Task 2 (relay repo): relay time

**Goal:** §13 p. 5. Every stored record in every zone kind carries a server-assigned save time, `server_saved_at_ms`, next to the existing `client_modified_at_ms` (proto line 87). Every answer carries `relay_now_ms`.

**Files:**
- `proto/relay/v1/relay.proto`;
- `worker/src/do/zone/records.ts`, `worker/src/do/device/ops.ts`;
- the worker clock (`worker/src/clock`);
- the Go `client/`.

**Depends on:** none.

**Failure cases.** A record saved before the change has no server time; it reads as `0` and clients treat it as "age unknown, treat as expired". Covered by a test.

- [ ] **Step 1:** Write failing tests. Save with a client time an hour ahead: the record's `server_saved_at_ms` equals the fake clock's now. Every op answer has `relay_now_ms`. An old record reads `0`.
- [ ] **Step 2:** Implement. Run the relay commands of Task 1 Step 2. Commit.

### Task 3 (relay repo): 30-day retention for `peer` records

**Goal:** §13 p. 3. In `peer` zones, records not updated for 30 days become tombstones through the normal delete path, the way mailbox-ttl works. The `lease` and `config` records and the `applied/` and `kb/` prefixes are exempt (they live while the link does); the rule covers every other prefix (`jr/`, `act/`, `oauth/`, `mem/`, `reseed/`, `purge/`) as a backstop for the writers' own deletes (spec §6.5).

**Files:** `worker/src/do/zone/retention.ts`, `worker/test/retention.test.ts`.

**Depends on:** Task 1.

- [ ] **Step 1:** Write failing tests. A `jr/…` record and an `act/…` record aged 30 days plus 1 are deleted and clients see the deletion. `lease`, `config`, `applied/<host>` and `kb/<member>/<epoch>` aged 31 days stay. Retention is bounded per step (`RETENTION_BATCH`).
- [ ] **Step 2:** Implement, run, commit.

### Task 4 (relay repo): delete by tag

**Goal:** §13 p. 6. In a `peer` zone, any host member deletes every record whose name ends in `/<tag>`, including other members' records, in one confirmed op. The answer is `{removed: n}`. The op is idempotent: a retry removes 0.

**Files:** `proto/relay/v1/relay.proto`, `worker/src/do/zone/records.ts`, `worker/src/client/zones.ts`, Go `client/`.

**Depends on:** Task 1.

**Failure cases.**
- A worker restart mid-delete leaves a prefix of the records deleted. The op is retried by the client, which is safe because it is idempotent.
- A phone reader is refused.

- [ ] **Step 1:** Write failing tests:
  - delete by tag across two members' records;
  - other tags untouched;
  - a retry returns `removed: 0`;
  - a reader gets `not_permitted`;
  - a tag that is a prefix of another tag does not match it (exact suffix after `/`).
- [ ] **Step 2:** Implement, run, commit.

### Task 5: Go relay transport — `PeerZone`, relay time, delete-by-tag, fakes

**Goal:** The hub transport speaks the `peer` zone, exposes relay time and delete-by-tag, and the fakes model all of it with a controllable relay clock.

**Files:**
- Modify:
  - `internal/hub/transport/zones.go` (add `PeerZone`);
  - `internal/hub/transport/transport.go` (`Stored.SavedAt`, `Outcome.RelayNow`, `DeleteByTag`);
  - `internal/hub/transport/relay/transport.go`, `save.go`, `relayv1/` (regenerated);
  - `internal/hub/transport/relay/VERSION`;
  - `internal/hub/transport/memfake/` (peer kind, relay clock, delete-by-tag);
  - `internal/hub/relaytest/server.go` (peer kind; `DropAfterNext` keeps working);
  - the Kit's `WatchtowerRelayProto` regeneration, if `scripts/relay-proto.sh` writes it.
- Test: `internal/hub/transport/relay/save_test.go`, `internal/hub/transport/memfake/*_test.go`.

**Depends on:** Task 1, Task 2, Task 4.

**Interfaces — Produces:**
- `transport.PeerZone(workspaceLinkID string) Zone`.
- `Stored.SavedAt time.Time`: the relay's save time. The existing `ServerAt` stays and is documented as client-modified on the hosted relay.
- `Outcome.RelayNow time.Time`.
- `Transport.DeleteByTag(ctx, zone Zone, tag string) (removed int, err error)`.
- `memfake.New(…).SetRelayNow(t time.Time)`.

**Failure cases.**
- An answer lost on the socket: an existing path, resent over HTTPS. Test: `DropAfterNext(save)` on a peer save returns a conflict on the host's own record.
- `DeleteByTag` interrupted: retried, idempotent.

- [ ] **Step 1:** Run `make relay-proto RELAY=<relay checkout> REF=<Task 4 commit>`. Expected: regenerated files and a new `VERSION`.
- [ ] **Step 2:** Write the failing tests:
  - `TestPeerZoneSaveCarriesRelayTime`: the memfake relay clock is set; a host save at a skewed client time gives `SavedAt` equal to the relay clock.
  - `TestPeerZoneDeleteByTag`.
  - `TestRelayTransportPeerRoundTrip` against `relaytest`.
- [ ] **Step 3:** Implement. Run `go test ./internal/hub/transport/... ./internal/hub/relaytest/...` and `make lint-diff`. Pass.
- [ ] **Step 4:** Run the guard suites `go test ./internal/hub/...`; the hub kit vectors `kitvectors_test.go` must stay green. If the Kit proto regenerated, also run `make kit-test FILTER=RelayProto`.
- [ ] **Step 5:** Commit.

### Task 6: Phase 1 UI spec with mockups

**Goal:** The owner-approved UI spec that every screen task waits on (Decision 15, §5). It covers:
- Desktop **Always-on host** screen (Settings → Mobile, next to the phones), with "Link a host I set up" and states for empty, linking (code and SAS), linked/standby, holding, error with Retry, busy, narrow scope, "update it" when behind, and the reasons of Task 26 (`clock_unsynced`, relay unavailable since …, `llm_route_refused`, `llm_login_expired`, `needs_relay`, account unmapped, BGAI paused);
- Desktop's sign-in of an account **on the AOH** (§5.1);
- the phone's one-workspace switcher, "Always-on host is keeping things going", the away and needs-you lines, the Inbox across a lease move, the reseed line, and the Chats tab while the AOH holds the lease ("the tower is away", P7 (a));
- the Mac's owner-created rows while the AOH holds the lease (Task 30; amended by ask #2595: no pending state for targets);
- the Inbox item of an effect that ended `outcome_unknown` ("Watchtower could not tell whether this was sent — check and mark it", Task 20) and of an `mcp()` run that ended `connection_unavailable` ("<connection> is not signed in on the always-on host" with "Sign in on the always-on host", Task 21), on the Mac and the phone;
- Desktop's sign-in of a Quick Connection on the AOH, next to the account grants (Task 24);
- Desktop's "Remove always-on host" with its confirm, "Removing…" (waiting for the hand-back or the lease expiry) and the done state, "It is gone for good", the removed host's own line, the AOH's `removed_suspected` state on Desktop, and the phone's removed-hub entry with "Forget" (Tasks 31, 35);
- the phone's "waiting for the always-on host" line for records of an epoch it has no key for yet (Task 34).

**Files:** Create `docs/superpowers/specs/2026-12-13-aoh-phase1-ui-design.md`. Mockups:
- Desktop: `make desktop-shots` with DesignShotCatalog entries, design kit per `docs/design/desktop-style-guide.md`, drawn from the real `MobileSettingsView.swift`;
- iPhone: `make mobile-shots`.

**Depends on:** none. The Chats part follows P7 (a): the tab says the tower is away.

- [ ] **Step 1:** Draft from the real views: `WatchtowerDesktop/Sources/Views/Settings/MobileSettingsView.swift`, `MobileLinkSheet.swift`, and the phone hub switcher under `WatchtowerMobile/Sources/App/Hubs/`. Phone copy names a tower.
- [ ] **Step 2:** Publish the mockups and send the owner one ask with the link. Approval is recorded in the spec header.
- [ ] **Step 3:** Commit.

### Task 7: AOH migration and schema

**Goal:** The AOH's own goose run (P13 (c)) and its first migration, which adds the journal tables and the host-scoped columns (§6.3, §10a Schema, P16 (a), P18 (a)).

**Files:**
- Create:
  - `internal/db/aoh_migrations/00001_aoh_journal.sql` (its own embedded directory, numbered from 1);
  - `internal/db/aoh_migrations.go`: `//go:embed aoh_migrations/*.sql`, a `goose.NewProvider(goose.DialectSQLite3, db, aohFS, goose.WithStore(database.NewStore(goose.DialectSQLite3, "aoh_goose_db_version")))`, and `func (db *DB) migrateAOH(ctx) error` calling its `Up`.
- Modify:
  - `internal/db/schema.sql`;
  - `internal/db/db.go`: `migrate()` calls `migrateAOH` right after main's `goose.Up(db.DB, "migrations")` (`:652`), still under `gooseMu` and the `<db>.migrate.lock` flock; `schemaCurrent` (`:586`) also checks the AOH provider has nothing pending, so a file current for main but behind on AOH takes the lock. Main's `goose.Up` call, `migratedPastBinary` (`internal/db/schema_drift.go:156`) and `internal/diagnostics/lines_db.go:66` are **not** changed: they read only `goose_db_version`;
  - `internal/db/schema_drift.go` `loadMigrations` (`:201`): also reads `aoh_migrations/*.sql`, so a table the AOH run creates is known to the drift check;
  - the schema golden builder: applies both directories;
  - `internal/db/account_purge_steps.go`: PurgeSteps for `handback_log` and `handback_account_map`;
  - `internal/db/db_test.go` (`TestAllTablesExist`);
  - goldens via `go test ./internal/db/ -run 'TestSchemaGolden|TestDesktopTestSchema' -update`, which rewrites `WatchtowerDesktop/Tests/Support/TestDatabase+Schema.swift`.

**Depends on:** none.

**Schema** (columns exact; indexes as named):
- `handback_log(id INTEGER PRIMARY KEY AUTOINCREMENT, tbl TEXT NOT NULL, op TEXT NOT NULL CHECK (op IN ('upsert','delete')), nkey TEXT NOT NULL, account_id INTEGER, account_source TEXT NOT NULL DEFAULT '', baseline_id TEXT NOT NULL DEFAULT '', shipped_seq INTEGER, payload TEXT, created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')))`.
  - Index `(shipped_seq)`.
  - `account_id` and `account_source` name the local account the row belongs to.
  - `payload` is NULL until set aside (Task 17).
- `handback_applying(id INTEGER PRIMARY KEY CHECK (id = 1))`.
- `handback_applied(writer_host TEXT NOT NULL, baseline_id TEXT NOT NULL, applied_seq INTEGER NOT NULL, PRIMARY KEY (writer_host, baseline_id))`.
- `handback_account_map(account_key TEXT PRIMARY KEY, account_source TEXT NOT NULL, account_id INTEGER NOT NULL, generation INTEGER NOT NULL DEFAULT 1, verified_at TEXT NOT NULL)`.
- `handback_row_order(tbl TEXT NOT NULL, nkey TEXT NOT NULL, zone_seq INTEGER NOT NULL, pos INTEGER NOT NULL, PRIMARY KEY (tbl, nkey))`.
- `pipeline_runs`: add `host TEXT NOT NULL DEFAULT ''`, `origin_id INTEGER`, and `CREATE UNIQUE INDEX idx_pipeline_runs_host_origin ON pipeline_runs(host, origin_id)`.
- `llm_calls`: add `host TEXT NOT NULL DEFAULT ''`.
- `automation_runs` (P16): add `host TEXT NOT NULL DEFAULT ''`, `origin_id INTEGER`, and the same unique index.
- Derived tables get **no** `host` column (P18).

**Failure cases.**
- The migration is additive (`ADD COLUMN`, `CREATE TABLE`), so no rebuild dance is needed. A crash mid-migration rolls back under goose's transaction; restart re-runs it.
- A crash between main's `Up` and the AOH `Up`: main's versions are recorded, `aoh_goose_db_version` is not; the next `Open` sees the AOH run pending, takes the lock and applies it.
- An upstream migration added after an AOH one: main's run never sees AOH versions (separate table), so no out-of-order refusal and no `WithAllowMissing`.
- Two openers at once: the same flock serialises both runs, as for main today.

**Writers.** Only the two goose runs, one after the other, under one lock.

- [ ] **Step 1:** Write the failing tests.
  - Add the five tables to `TestAllTablesExist`.
  - `TestAOHMigrationOrderWithUpstream`: apply main and the AOH run, then a synthetic later upstream migration (an `fstest.MapFS` copy of main's directory plus one file); `Up` succeeds and `CheckSchemaDrift` reports no drift.
  - `TestAOHMigrationsLeaveMainReadersAlone`: after both runs, `goose.GetDBVersion` and the diagnostics schema line report main's last version (00212 today), not an AOH one, and `migratedPastBinary` is false.
  - `TestAOHMigrationResumesAfterCrashBetweenRuns`: apply main's `Up` only (simulating a crash before `migrateAOH`); `Open` applies the AOH run, takes the migrate lock, and the five tables exist.
- [ ] **Step 2:** Write the AOH provider and the migration, mirror it in `schema.sql`, wire `migrateAOH` into `migrate()` and `schemaCurrent`, extend `loadMigrations` and the golden builder. Regenerate the goldens.
- [ ] **Step 3:** Run `go test ./internal/db/ ./internal/diagnostics/` and `make lint-diff`. Pass. **Guards:**
  - `TestPurge02_EveryAccountTableCovered` would fail on the new `account_id` columns until the PurgeSteps land. It is a stricter guard, not relaxed.
  - `TestSchemaGolden` and `TestDesktopTestSchema` are regenerated.
  - `make test-swift FILTER=TestDatabase` for the Swift schema consumers, and `PipelineRunQueries`, which must ignore the new columns.
- [ ] **Step 4:** Commit.

### Task 8: Table classification, column allow-list, cursor projection, inventory

**Goal:** One Go table fixes, for every table in `schema.sql`, its class and shipped columns:
- `journal` (holder writes);
- `journal-owner` (owner-state merge);
- `host-scoped`;
- `config`;
- `host-local`;
- `never`.

It also gives the per-account cursor projection. This is the exact list §6.3 says the plan fixes.

**Classification of the tables the spec does not name.** Every row is an agent pick, open to change in review; `TestAOHColumnAllowListCoversSchema` fails on any table missing from `Tables`. Tables the spec names (§6.3: the derived and synced tables, `inbox_items`, `reminders`, `digests`, `tracks`, `targets`, `meeting_recaps`, `meeting_notes`, `owner_instructions`, `prompts`, `prompt_additions`, the Inbox folder tables, the run ledgers, `account_purges`, `tower_requests`, `kb_dirty`, `owner_asks`) take the spec's class (so do `history_backfill*`, which §6.3 lists with the cursors). Rows below that fall under a spec prefix (`jira_*`/`linear_*` data, `track_*`, `people_cards*`, digest children) repeat the spec's class so the owner sees every table once. The spec's prefix rule makes these `Never` without a row: `chat_*`, `memory_*`, `kb_*`, `ext_*`, `review_*`, `spec_review*`, `watchman_*`, `workbench_*`, `terminal_session*`, with their FTS tables (`chat_fts`, `chat_title_fts`, `kb_fts`, `memory_fts`, `watchman_fts`). Every other table:

| Table | Class | Reason |
|---|---|---|
| `agent_session_tombstones` | Never | workbench terminal ledger |
| `automation_draft_cache` | HostLocal | Desktop draft cache |
| `calendar_accounts`, `email_accounts`, `google_accounts`, `jira_accounts`, `linear_accounts`, `slack_accounts` | HostLocal + cursor projection | per-host grants (§5.1); only the projected watermarks travel (Task 15) |
| `slack_app_setups` | HostLocal | Mac-side app creation state |
| `coach_proposals` | Never | agent coach, workbench |
| `codex_plan_usage_samples`, `codex_plan_usage_status`, `plan_usage_samples`, `plan_usage_status` | HostLocal | meters of this host's own logins |
| `db_maintenance` | HostLocal | per-file maintenance state |
| `decision_reads`, `feedback`, `learn_seen` | HostLocal | Desktop marks |
| `digest_participants`, `digest_topics` | Journal | children of `digests` |
| `doc_links` | Never | knowledge links (§6.3 never list) |
| `external_connections`, `external_connection_tools` | HostLocal | each host signs its own Quick Connections in (spec §3 `mcp()`, Task 24) |
| `instruction_chat_lines`, `instruction_suggestions` | Never | chat and coach state; chat stays on the primary (P7) |
| `issue_slack_links`, `reaction_command_map`, `reaction_commands`, `user_interactions` | Journal | derived in the gated phases (`reaction_command_map` is owner-edited on the Desktop: follow-up #3070) |
| `jira_boards`, `jira_comments`, `jira_issue_changelog`, `jira_issue_links`, `jira_issues`, `jira_linked_issues`, `jira_releases`, `jira_sprints`, `jira_user_map` | Journal | Jira data the holder syncs |
| `jira_custom_fields`, `jira_board_field_map` | Journal | discovered and classified by the Jira sync on the holder |
| `linear_comments`, `linear_cycles`, `linear_issue_history`, `linear_issues`, `linear_labels`, `linear_projects`, `linear_relations`, `linear_teams`, `linear_user_map`, `linear_workflow_states` | Journal | Linear data the holder syncs |
| `media_state` | HostLocal | the media phase runs per host |
| `meeting_prep_cache` | HostLocal | cache |
| `meeting_transcripts`, `pending_transcripts`, `transcripts_fts`, `voice_imports`, `voice_label_queue`, `voice_prints`, `voice_samples` | Never | transcripts and audio (MEETPRIV) |
| `messages_fts` | HostLocal | filled by local triggers on apply |
| `owner_presence`, `situations`, `situation_signals`, `skill_pack_overlays`, `tool_trust` | Never | Desktop singletons, dead tables, owner trust |
| `people_card_exclusions` | Config | the owner's exclude list steers the people pipeline (spec §6.3 Settings) |
| `people_card_summaries`, `people_cards` | Journal | derived |
| `permission_requests`, `session_messages`, `session_outside_touches` | Never | workbench sessions and hook prompts |
| `project_comments`, `project_sources`, `project_target_images` | Never | board-only projects (PROJ-01); images are absolute local paths |
| `prompt_history` | HostLocal | written as a side effect by the prompts writer (`internal/db/prompts.go`); the AOH's prompt apply writes its own rows |
| `slack_live_status` | HostLocal | per-host connector state |
| `track_events`, `track_retry_digests`, `track_states` | Journal | children of `tracks` |
| `user_checkpoints` | HostLocal | the Desktop's last catch-up mark |
| `user_profile`, `watch_list` | Config | owner settings that steer the pipelines; in the `config` record (Task 22, spec §6.3 Settings) |
| `workspace` | HostLocal | per-host singleton watermarks (`memory_*` are primary-only) |

**Files:**
- Create:
  - `internal/aoh/journal/tables.go`: `var Tables map[string]TableSpec`, `var Deny []string` (prefixes such as `chat_`, `kb_`, `ext_`, `memory_`, `terminal_`, `review_`, `spec_review`, `watchman_`);
  - `internal/aoh/journal/projection.go`;
  - `docs/inventory/always-on-hub.md` (AOH-01..05);
  - `internal/aoh/journal/tables_test.go`.
- Modify: `docs/inventory/README.md` (module map), `CLAUDE.md` / `docs/features/README.md` (new feature note line `always-on-hub.md`), and create `docs/features/always-on-hub.md`.

**Depends on:** Task 7.

**Interfaces — Produces:**
```go
type Class int // Journal, JournalOwner, HostScoped, Config, HostLocal, Never
type TableSpec struct {
    Class      Class
    NaturalKey []string          // columns; for HostScoped: ("host","origin_id") or ("call_id")
    Columns    []string          // shipped columns, never "*"
    Denied     []string          // columns explicitly never shipped
    Account    *AccountRef       // how a row names its account: column(s) + namespaced-id columns
    Raw30d     string            // timestamp column bounding the seed's 30-day window; "" = whole table
}
type AccountRef struct{ Source, IDColumn string; NamespacedColumns []string }
type Projection struct{ Table, KeyColumns string; Columns []string } // account table → transferable watermark columns
func Spec(table string) (TableSpec, bool)
```

**Writers.** None; static data.

- [ ] **Step 1:** Write the failing tests.
  - `TestAOHColumnAllowListCoversSchema`: for every table and column in `internal/db/schema.sql` (parsed as `TestSchemaGolden` does), a `Journal*`/`HostScoped` table's every column is in `Columns` or `Denied`. Every table is classified. No `Journal*` table matches a `Deny` prefix. `meeting_recaps.source_text` and `chapters_json` are in `Denied`. The test fails on a new unclassified column.
  - `TestAOHCursorProjectionCoversEveryWatermark`: every column of an `*_accounts` table whose name matches `(_last_|watermark|cursor|_ts$|history_)` is in a `Projection` or in a `keepLocal` list with a one-line reason. The `workspace.memory_*` columns are local.
  - `TestAOH03_NothingPrivateOrWorkbenchJournalled`: the classes of the workbench, Watchman, transcript, `kb_*`, `ext_*`, `chat_`-prefixed, `tower_requests` and `account_purges` tables are `Never`/`HostLocal`.
  - `TestAOHClassTableMatchesPlan`: a golden of `(table, class)` pairs for the rows above, so a class change shows in review.
- [ ] **Step 2:** Write `tables.go` from the §6.3 list plus the table above, `projection.go`, the inventory file (AOH-01..05 with guard names), and the feature note.
- [ ] **Step 3:** Run `go test ./internal/aoh/journal/ ./internal/db/` and `make lint-diff`. **Guard:** run `go test ./internal/db -run TestLIVE01`. It stays green only because the deny list uses the `chat_` prefix (spec §6.3).
- [ ] **Step 4:** Commit.

### Task 9: Workspace key and `peer` record codec

**Goal:**
- The primary creates the workspace key (P5) and rotates it with its epochs.
- Records are sealed and opened.
- Record names are fixed (spec §6.3 "Layout": `jr/<baseline_id>/<writer_host>/<seq>/<acct_tag>`).
- `acct_tag` and `K_acct` are derived (§6.3).

**Files:**
- Create `internal/aoh/peer/{key.go,names.go,codec.go,keystore.go}` and tests.
- Reuse `internal/hub/secure` (`SealHPKE`/`OpenHPKE` for keyboxes) and the AEAD the hub uses for data records.
- The key is stored in the hub sidecar dir `<data root>/.hub` as a 0600 file. Keys never go in the database.

**Depends on:** Task 5.

**Interfaces — Produces:**
```go
type WorkspaceKey struct{ ID string; Epoch uint32; Secret [32]byte }
func NewWorkspaceKey() WorkspaceKey
func AcctTag(k WorkspaceKey, accountKey string, generation int) string // HMAC-SHA256 truncated to 16 bytes, hex
func AcctKey(k WorkspaceKey, accountKey string, generation int) [32]byte // HKDF, K_acct
func JournalName(baselineID, host string, seq uint64, acctTag string) string // "jr/<baseline>/<host>/<seq>/<tag>"; tag "none" for no account
func ParseJournalName(name string) (baselineID, host string, seq uint64, acctTag string, err error)
const LeaseName, ConfigName, PurgePrefix, ActionPrefix, OAuthPrefix, AppliedPrefix, MemPrefix, ReseedPrefix, KeyboxPrefix, RotatePrefix, RemovedPrefix, MemManifestPrefix = "lease", "config", "purge/", "act/", "oauth/", "applied/", "mem/", "reseed/", "kb/", "rotate/", "removed/", "mem/manifest/"
func KeyboxName(memberDeviceID string, epoch uint32) string // "kb/<member>/<epoch>"
func Seal(k WorkspaceKey, name string, plain []byte) ([]byte, error)  // name bound as AAD
func Open(keys KeyRing, name string, sealed []byte) ([]byte, error)
type KeyRing interface{ Key(epoch uint32) (WorkspaceKey, bool) }
```

**Failure cases.**
- A record sealed under an older epoch opens while that epoch is in the ring. A dropped epoch gives `ErrUnknownEpoch`.
- A record renamed on the relay fails to open, because the name is in the AAD.

- [ ] **Step 1:** Write the failing tests: `TestAOHRecordNamesCarryWriterHost` (Review Focus 3), `TestAOHAcctTagChangesWithGeneration`, `TestAOHSealBindsName`, `TestAOHKeyRingRotation`, `TestFILES01_AOHPeerLogsNoKeys`.
- [ ] **Step 2:** Implement. Run `go test ./internal/aoh/peer/` and `make lint-diff`. Commit.

### Task 10: Workspace link and `watchtower aoh link`

**Goal:**
- `watchtower aoh link` on the Pi runs `service install` (with `workspace init --headless`, `hub enable`), then `hub pair` (QR plus SAS; the phone vouches the hub), then the workspace link.
- `aoh.json` on the AOH pins the primary hub's `RelayAuth` public key (used to verify a removal record, Task 35).
- `aoh link` ends by telling the owner to run `watchtower ai background allow` on the AOH (P8 (a)); it never runs it itself, so `ai.background_runs` keeps its one writer.
- For the link, the AOH prints a link code. The Mac side `watchtower aoh accept --code <code> --json --stream` (used by Desktop's screen later) runs a hello/keybox exchange through the `peer` invite of Task 1. Both sides show the same four-digit code, and both confirm.
- The primary then creates `peer/<ws>`, adds the AOH as a member, and sends the workspace key in keyboxes to the AOH and to its linked phones.
- After the link, the seed starts (Task 17 hooks in).

**Files:**
- Create: `cmd/aoh.go` (the `aoh` command group), `cmd/aoh_link.go`, `cmd/aoh_link_test.go`, `internal/aoh/link/{link.go,link_test.go}`.
- Reuse: `cmd/service.go`, `cmd/hub_pair_tty.go`, `internal/hub/link` (hello, keybox, `Confirm`).
- The workspace link state (`workspace_link_id`, role primary|aoh, peer host ids) is a small JSON file in `<data root>/.hub/aoh.json`, 0600, written atomically.

**Depends on:** Task 9.

**Failure cases.**
- The host closes mid-link: no `aoh.json` is written until both confirmations, so a re-run starts over. The invite expires (15 min). Test: `TestAOHLinkCrashBeforeConfirmLeavesNoLink`.
- A wrong code is confirmed: refused, and nothing is linked.
- A restart after the link: `aoh.json` is read and the key ring is loaded.
- `service install` refused (no systemd user manager): `aoh link` stops with main's message.
- Slots full (P3 (a)): the relay's refusal is shown as-is.

**Writers.** `aoh.json` is written only by `aoh link`/`aoh accept`. The key file is written by the primary, and by the AOH on keybox receipt.

- [ ] **Step 1:** Write the failing tests:
  - `TestAOHLinkHandshake` (memfake: two hubs, same SAS, key delivered, AOH a member);
  - `TestAOHLinkCrashBeforeConfirmLeavesNoLink`;
  - `TestAOHLinkWrongCodeRefused`;
  - `TestAOHLinkSendsKeyboxToLinkedPhones`;
  - `TestFILES01_AOHLinkLogsNoCodes`.
- [ ] **Step 2:** Implement. Run `go test ./internal/aoh/link/ && go test ./cmd -run 'TestAOHLink|TestService'` and `make lint-diff`. **Guards:** `go test ./internal/hub/link/` and `TestFILES01_HubLogsNoNamesCodesOrKeys`, both unchanged.
- [ ] **Step 3:** Commit.

### Task 11: Writer lease

**Goal:** `internal/aoh/lease` takes, renews, releases and answers `handback_requested`, using relay time only, with fencing and `final_seq` (§6.1).

**Files:** Create `internal/aoh/lease/{lease.go,clock.go,clock_linux.go,clock_darwin.go,lease_test.go}`.

**Depends on:** Task 5, Task 9.

**Interfaces — Produces:**
```go
type Record struct{ Holder string; Epoch uint64; FinalSeq map[string]uint64; LastWriter string; HandbackRequested bool } // FinalSeq keyed by writer host (spec §6.3 "Layout")
type State int // Held, HeldByOther, Free, Unknown (relay unreachable)
type Lease struct{ /* … */ }
func New(t transport.Transport, zone transport.Zone, keys peer.KeyRing, self string, clock ClockCheck) *Lease
func (l *Lease) Tick(ctx context.Context) (State, error)   // read; take if free/expired and allowed; renew if held (60 s cadence)
func (l *Lease) HeldNow() (epoch uint64, ok bool)           // fresh by the last relay-time answer: savedAt + 10 min > relayNow
func (l *Lease) Release(ctx context.Context, finalSeq map[string]uint64) error
func (l *Lease) RequestHandback(ctx context.Context) error
type ClockCheck interface{ Synced() bool }                  // timedatectl / macOS; tests fake it
var ErrClockUnsynced, ErrFenced, ErrRefusedNotAdmitted error
const TTL, Renew, MaxSkew = 10 * time.Minute, 60 * time.Second, 30 * time.Second
```

**Rules:**
- Age = `Outcome.RelayNow − Stored.SavedAt` of the lease record. An unknown save time (`0`) counts as expired.
- Taking the lease is a conditional write on the seq read. It is refused when `!clock.Synced()`, when `|host now − relayNow| > 30 s`, or when the hub is `paused`/`needs_relay`/`vouch_revoked` (`hub/paying.go:37` `PayingWatch`).
- A renewal conflict is resolved by reading the record back. Held only if `holder` and `epoch` are our own; otherwise `ErrFenced`.
- `HeldNow()` is false once relay time says the lease is past TTL, even with no new answer. A wake from sleep with no answer since counts as `Unknown`, which is not held.

**Failure cases.**
- Relay down: `Unknown`, so the host does not hold the lease and nobody writes (Decision 31).
- Host restart: the lease is re-read. If the record is our own and fresh, it is held again at the same epoch (a Pi restart keeps the lease).
- Race between two hosts: the conditional write gives one `saved` and one `conflict`.

- [ ] **Step 1:** Write the failing tests:
  - `TestAOHLeaseIgnoresHostClock` (host clock ±1 h; unsynced Pi refuses a free lease);
  - `TestAOHLeaseTakeRace` (interleaved fake transport; exactly one winner, the loser writes nothing);
  - `TestAOHLeaseRenewalLostAnswerKeepsEpoch` (`relaytest.DropAfterNext(save)`);
  - `TestAOHLeaseFencedOnForeignConflict` (epoch bump mid-phase gives `ErrFenced`);
  - `TestAOHLeaseRefusedWhilePaused` (`PayingWatch` paused gives `ErrRefusedNotAdmitted`);
  - `TestAOHLeaseRestartKeepsOwnFreshLease`;
  - `TestFILES01_AOHLeaseLogsNoRecordText`.
- [ ] **Step 2:** Implement. Run `go test ./internal/aoh/lease/` and `make lint-diff`. **Guard:** `TestBGAI02_HubAndChatEngineMakeNoInProcessModelCall` stays green, because the lease makes no model call and is not in the hub package.
- [ ] **Step 3:** Commit.

### Task 12: Daemon lease gate and CLI refusal

**Goal:** Without the lease, the daemon runs none of the gated phases, and the sync/derive CLI verbs refuse (§6.1, §10 "Writers"). The gated set (spec §6.1) is:
- sync: `phaseSlackSync`, `phaseReactionCommands`, `phaseCalendarSync`, `phaseCalDAVSync`, `phaseGmailSync`, `phaseImapSync`, `phaseJiraSync`, `phaseLinearSync`, `phaseAtlassianPDR`, `phaseHistoryBackfill`;
- derive: `aiPhase("digests")`, `phaseUnsnooze`, `phaseApprovalSweep`, `phaseWatchSlot`, `phaseTrackMyThreads`, `phasePeopleCards`, `autoMarkRead`, `phaseInbox`, `phaseWaitingForMe`, `phaseStreamDigests`, `phaseIdeaFinder`, `phaseNextStep`, `phaseMorningBrief`;
- automations: `flushAutomationEvents` and the scheduler and executor wake (`cmd/automations_daemon.go:38-40`).

Not gated:
- `phaseLLMLedger`, `phaseWatchman*`, `phaseAccountPurge`;
- `phaseAccountPurgeLeases` (not lease-gated; Task 19 adds its journal catch-up gate, P12 (a));
- `phaseExternalSync`, `phaseAgentAnalytics`, `aiPhase("media")`, `phaseKnowledgeIndex`, `phaseMessagesSearchRebuild`, `aiPhase("memory")`, `coachPhases`, `phaseSpecReviewSweep`, `phaseTranscriptAudioCleanup`.

**Files:**
- Create `internal/daemon/aoh_gate.go`: `func (d *Daemon) leasePhase(name string, fn func())` and `d.leaseHeld func() bool`, which is nil when no workspace link exists, so main's behaviour is unchanged.
- Modify `internal/daemon/daemon.go` (`runSync`, about lines 690–860: wrap each gated call) and `cmd/sync.go` (`--now` refuses "the always-on host is writing now" when linked and not held).
- Tests: `internal/daemon/aoh_gate_test.go`, `cmd/sync_test.go`.

**Depends on:** Task 11.

**Rules:**
- The check runs before each gated phase, not once per cycle. A lease lost or expired mid-cycle (a sleep) stops the next phase.
- An AI phase is wrapped as `leasePhase(name, func(){ d.aiPhase(ctx, name, fn) })`.
- A skipped phase writes no `pipeline_runs`/`automation_runs` row and takes no lock.

**Failure cases.** Crash mid-phase: the next start re-checks the lease. Rows written after the last ship are re-derived by the next holder (Task 16 sim).

- [ ] **Step 1:** Write the failing tests:
  - `TestAOH01_NoLeaseNoPhaseWrites`: the 12 lease-gated cases of the FEAT-01 table, with every feature on and no lease; no `pipeline_runs`/`automation_runs` row and no lock file.
  - `TestAOHWakeRechecksLeaseBeforeNextPhase` (Review Focus 4): relay time moved past TTL between two phases, with no new answer; the second phase does not run.
  - `TestAOHUnlinkedDaemonUnchanged`: with no `aoh.json`, every phase runs as in main.
  - `TestAOHRelayDownNobodyWrites`: two daemons on memfake. Relay down for both, then for the Mac only. No gated phase runs on the Mac after its lease expires by relay time. The AOH takes the lease only through the relay. One fake Slack post in total.
  - `TestAOHSyncNowRefusedWithoutLease` (cmd).
- [ ] **Step 2:** Implement. Run `go test ./internal/daemon/ && go test ./cmd -run 'TestAOHSync|TestSync'` and `make lint-diff`. **Guards:**
  - FEAT-01: `TestFeatureGates_DisabledPhaseWritesNoPipelineRun`, `TestRunner_OffWritesNothing`, `TestWatchSlot_StopsWithTracksOrDigestsOff` stay green (a sibling gate, nil when unlinked).
  - BGAI-01 (`go test ./internal/daemon -run TestBGAI01`) stays green.
  - Add a note line in `docs/inventory/features.md` and `background-ai.md` (no change of meaning).
- [ ] **Step 3:** Commit.

### Task 13: Journal triggers, no-echo marker, pack and ship

**Goal:** Generated triggers log every insert, update and delete of the `Journal*` and `HostScoped` tables into `handback_log` unless `handback_applying` has a row. The shipper packs logged rows into stored, immutable seqs (each sealed record within `secure.MaxEnvelopeBytes`, one record per account tag) and ships them after each phase.

**Files:**
- Create:
  - `internal/aoh/journal/triggers.go`: `func TriggerSQL(role Role) []string` and `InstallTriggers`, generated from `Tables`, installed and refreshed at daemon start;
  - `internal/aoh/journal/pack.go`, `ship.go`;
  - `internal/aoh/journal/markers.go`: the startup cleanup of a leftover marker;
  - tests.
- The triggers are generated, not in a migration. Install them in one `BEGIN IMMEDIATE` at startup of a linked host. `DROP TRIGGER IF EXISTS` plus `CREATE`; names `handback_<tbl>_<op>`.
- **Guard:** the Desktop GRDB writers fire the same triggers. No SQL function is needed, because triggers use only the `WHEN NOT EXISTS (SELECT 1 FROM handback_applying)` clause.

**Depends on:** Task 8, Task 9.

**Interfaces — Produces:**
```go
type Row struct{ Table, Op string; NKey json.RawMessage; Cols map[string]any; AcctTag string; Order int }
type Batch struct{ Format int; Epoch uint64; BaselineID, Host string; SeqFrom, SeqTo uint64; Tags []string; Rows []Row }
const Format = 1
const maxRecordBytes = secure.MaxEnvelopeBytes - secure.PeerOverhead // plain record budget
type AccountKeys interface{ Tag(source string, accountID int64) (tag string, ok bool) }
type Fence interface{ HeldNow() bool; VoidAfter() time.Time } // VoidAfter: local time of the last confirmed renewal
type Writer struct{ DB *sql.DB; Host, BaselineID string; Epoch uint64; Role Role; Keys AccountKeys; Fence Fence }
func (w *Writer) Pack(ctx context.Context, from uint64) ([]Batch, error)            // packs unpacked handback_log rows into new stored seqs; returns stored seqs >= from
func (w *Writer) Ship(ctx context.Context, s RecordSaver, seq uint64) error         // one record per stored tag; marks the seq shipped after every save is confirmed
type RecordSaver interface{ SaveRecord(ctx context.Context, name string, plain []byte) error }
type TransportSaver struct{ T transport.Transport; Zone string; Key peer.WorkspaceKey } // seals with peer.SealRecord under peer.JournalName
func Prune(ctx context.Context, db *sql.DB, baselineID string, appliedSeq uint64) error // Task 16 calls it when the peer's applied_seq arrives
```

**Shipping rules.**
- Payloads are read at ship time through `Columns`.
- `meeting_recaps` rows are read only where `db.RecapNotPrivate` holds (`internal/db/meeting_recaps.go:132`).
- A row whose current state is gone ships as `delete`.
- The account tag is read from the row as packed (a delete: its key's latest unpacked log row's, across pages); a row whose account cannot be read waits and is counted once (`handback_skipped` `unresolved_account`); an unresolved delete is dropped and each drop counted once as `unresolved_delete_dropped`, never cleared. A key's latest log row is looked up per page read, for that page's keys only.
- The write stores a group only if every log row it read is still unpacked and an upsert's account, read again in the write transaction, is unchanged (a purge between Pack's read and write wins).
- Read bound: the source row is read only for a key whose latest log row names a keyed account, no account, or an unresolved one not read within `unresolvedRecheck` with no change since.
- Pack and Ship are fenced: without `lease.HeldNow()` no `Journal`-class row ships (for the primary, none outside `primaryUnleased`); `HostScoped`/`JournalOwner` rows ship. On the always-on host every key with a change written after `Fence.VoidAfter` that has not shipped (unpacked, or packed into an unshipped seq) is void as a whole in every unshipped seq (`fenced_void`, once per key and lease loss); Ship voids instead of unpacking such a key, and skips a row a purge took. A seq already shipped is final: its resend ignores the fence and keys.
- Ship reads each tag's rows just before that tag's save, so a purge between saves wins.

**Failure cases.**
- The host closes mid-ship: the save partially lands. `shipped_seq` is not set until every record of the batch is confirmed, so the whole batch is resent and apply is a no-op on repeats. Test: `TestAOHShipDropMidSaveResendsWhole` with `relaytest.DropAfterNext`.
- A crash after the save but before `shipped_seq` is marked: a resend under the same seq. The receiver's natural keys make it a no-op.
- Restart with a leftover marker row: the startup check deletes it and logs a count.

**Writers.** Triggers are the only `handback_log` inserters. Pack pins log rows to a seq (`handback_log.shipped_seq`) and is the only writer of stored seqs and `reserved_seq`; Ship withholds rows of unshipped seqs and marks seqs shipped; `Prune` deletes applied seqs; the account purge deletes an account's rows and wins. Task 14 is the only marker writer.

- [ ] **Step 1:** Write the failing tests:
  - `TestAOHTriggersLogEveryJournalledTable`;
  - `TestAOHJournalCanaryNeverShipsTranscript`: a canary in `meeting_transcripts` text and in the recap `source_text`; decrypt every seed and incremental batch; the canary is absent;
  - `TestMeetPriv02_JournalNeverCarriesPrivate`: a private recording's recap, notes and chapters are in no batch;
  - `TestAOHBatchTinyRowsUnder900KB` (a large row set splits; every record sealed with `peer.Seal` fits `secure.MaxEnvelopeBytes`);
  - `TestAOHShipDropMidSaveResendsWhole`;
  - `TestAOHFencedHostShipsNoHolderRows`, `TestAOHPackVoidIsPerKey`, `TestAOHShipVoidsPackedKeyChangedLater`, `TestAOHPackFencedVoidCountedPerLoss`, `TestAOHPackDroppedDeleteCountedPerDrop`, `TestAOHPackDeleteLatestRowPurgedBetweenReadAndWrite`, `TestAOHPackLatestLookupBoundedToReadPages`, `TestAOHLatestLogQueryUsesKeyIndex`, `TestAOHShipVoidSkipsPurgedBatchRow`, `TestAOHFenceCutOffInLocalClock`, `TestAOHShipResendOfShippedSeqIgnoresFence`, `TestAOHPackVoidKeepsShippedRows`;
  - `TestAOHPackTagsAccountOfPackedRow`, `TestAOHPackUnresolvedCountedOnceThenSuperseded`, `TestAOHPackDroppedUnresolvedDeleteStaysCounted`, `TestAOHPackUnresolvedRereadAfterRecheck`, `TestAOHPackWaitingBacklogNotReread`, `TestAOHPackDeleteTagAcrossPages`, `TestAOHPackPurgeBetweenReadAndWrite`, `TestAOHPackAccountGoneBetweenReadAndWrite`, `TestAOHShipPurgeBetweenTagSaves`, `TestAOHPruneDropsAppliedSeqs`, `TestAOHPackReservedSeqNeverReused`;
  - `TestFILES01_AOHJournalLogsNoRowText`.
- [ ] **Step 2:** Implement. Run `go test ./internal/aoh/journal/` and `make lint-diff`. **Guards:** `go test ./internal/db -run 'TestMeetPriv|TestSRCDEL03|TestLIVE01'` stays green, and MEETPRIV gets a note in `docs/inventory/meetings.md`.
- [ ] **Step 3:** Commit.

### Task 14: Apply — idempotent, crash-safe, host-scoped remap, merge order

**Goal:** Apply a batch in one `BEGIN IMMEDIATE`:
- insert the marker, then upsert or delete by natural key, then remap host-scoped ids, then update `handback_applied` and `handback_row_order`, then delete the marker;
- keep gap handling and `resend_from`;
- merge (`order.go`): an incoming change of a row applies only if its relay order `(zone_seq, pos)` is later than the row's last applied order in `handback_row_order` and the row has no newer local unshipped change; on an equal relay order from different writer hosts the primary's (the Mac's) change wins (spec §6.3).

**Files:** Create `internal/aoh/journal/apply.go`, `remap.go`, `order.go`, `pull.go`, and tests.

**Depends on:** Task 13.

**Interfaces — Produces:**
```go
func Apply(ctx context.Context, db *sql.DB, self string, b Batch, zoneSeq func(tag string) uint64, accts AccountMapper) (ApplyResult, error)
type ApplyResult struct{ Applied bool; Waiting WaitReason } // WaitReason: gap, unmapped account (Task 15), purged tag (Task 19)
func Pull(ctx context.Context, t transport.Transport, zone transport.Zone, keys peer.KeyRing, from map[string]uint64) ([]Batch, error) // per writer host
func RequestResend(ctx context.Context, t transport.Transport, zone transport.Zone, writer string, from uint64) error // "applied/<self>" record carrying resend_from
```

**Rules:**
- `seq_from == applied_seq+1`, else wait. A gap older than 10 min of relay time, measured from the `SavedAt` of the first waiting record, sends `RequestResend`.
- `HostScoped`:
  - `pipeline_runs` is upserted on `(host, origin_id)`. A row whose `host == self` maps back to local `id = origin_id` (a reseed from the other host).
  - `pipeline_steps.run_id` is remapped in the same transaction. A step whose run is absent fails the batch as waiting.
  - `llm_calls` is keyed by `call_id`.
  - `automation_runs` (P16) is handled like `pipeline_runs`, and its children are remapped.
- Merge (spec §6.3 "Owner state", P17 (a), Review Focus 2), for `JournalOwner` rows:
  - skip an incoming row if this host has an unshipped `handback_log` row for the same `(tbl, nkey)`;
  - otherwise skip it if `handback_row_order` holds a later `(zone_seq, pos)`;
  - otherwise apply it and record its order.
  - Ship records the order of its own rows from the save's record seq.

**Failure cases.**
- Crash mid-apply: rolled back with the marker, `applied_seq` unchanged, re-applied on restart.
- The same batch twice: a no-op.
- Restart between pull and apply: re-pulled from `applied_seq`.

**Writers and race.** Apply and local writes are serialised by `BEGIN IMMEDIATE`. Local writes during apply wait on the lock and are logged after (the marker is gone by then).

- [ ] **Step 1:** Write the failing tests:
  - `TestAOHApplyWritesNoHandbackLog` (apply leaves `handback_log` unchanged; a local write right after is logged);
  - `TestAOHApplyCrashLeavesNoMarker` (an injected failure mid-apply; marker absent; `applied_seq` unchanged; re-apply equals a clean run);
  - `TestAOHApplyRepeatIsNoop`;
  - `TestAOHGapWaitsThenResends` (relay clock moved 10 min);
  - `TestAOH02_ApplyMarksKbDirty` (journalled messages and Jira rows produce `kb_dirty` rows with SRCDEL-03's keys);
  - `TestAOHHostScopedRowsNeverCollide`;
  - `TestAOHMergeOrderIgnoresHostClocks`;
  - `TestAOHMergeTieGoesToPrimary` (two changes of one Inbox row with equal relay order `(zone_seq, pos)` from the Mac and the Pi; both hosts end with the Mac's — the merge compares relay order and, on a tie, the primary wins, spec §6.3);
  - `TestAOHApplySkipsRowWithNewerLocalChange`;
  - `TestAOHApplyHoldsWriteLockUnder200ms`, which reads `lockmetrics` for a 900 KB batch.
- [ ] **Step 2:** Implement. Run `go test ./internal/aoh/journal/` and `make lint-diff`. **Guards:** `go test ./internal/db -run 'TestSRCDEL|TestSrcdel'` and `go test ./internal/memory -run TestMemory02` stay green.
- [ ] **Step 3:** Commit.

### Task 15: Account map and cursor projection apply

**Goal:**
- Every journal row names its account by the workspace account key (§5.1: Slack team+user, Google/Outlook address, Atlassian site+account id, Linear org+user).
- Apply rewrites the `account_id` columns and the namespaced ids (`<acct>:<id>`) to local ids through `handback_account_map`.
- The projected watermark columns are applied onto the local account rows.
- A row of an unmapped account makes its batch wait, and the reason is reported.

**Files:**
- Create `internal/aoh/accounts/{key.go,mapper.go,project.go}` and tests.
- Modify `internal/aoh/journal/apply.go` to call the mapper.

**Depends on:** Task 14.

**Interfaces — Produces:**
```go
func AccountKey(db *sql.DB, source string, localID int64) (string, error)
type Mapper struct{ /* reads handback_account_map */ }
func (m *Mapper) Local(source, accountKey string) (id int64, ok bool)
func Verify(ctx context.Context, db *sql.DB, source string, localID int64, providerIdentity string) error // fills handback_account_map; called from sign-in (Task 24) and on the primary for its own accounts at link
func ProjectCursors(tx *sql.Tx, source string, localID int64, cols map[string]any) error
func StalledAccounts(db *sql.DB) ([]string, error) // account keys blocking batches (display form only)
```

**Failure cases.**
- An unmapped account means the batch waits and `applied_seq` does not move.
- A restart keeps the map, which is in the database.
- An account removed on the receiver makes its rows drop with a note: the config record removal arrives, and Task 19 holds it.

**Writers.** `handback_account_map` is written only by `Verify`, and deleted by the purge steps (Task 7).

- [ ] **Step 1:** Write the failing tests:
  - `TestAOHAccountMapReversedSignInOrder` (two Google, two Slack, opposite order; seed and incremental land right, namespaced Slack ids rewritten);
  - `TestAOHCursorProjectionApplies`;
  - `TestAOHUnmappedAccountStallIsReported` (Review Focus 5: `StalledAccounts` returns the key; status reason in Task 26);
  - `TestAOHVaultRunCauseResolves` (a vault commit cause `run:<id>` written by `internal/memory/pipeline.go:950` resolves on the AOH to `(host=primary, origin_id=id)`).
- [ ] **Step 2:** Implement. Run `go test ./internal/aoh/... ./internal/db/` and `make lint-diff`. **Guard:** `TestPurge02_EveryAccountTableCovered`.
- [ ] **Step 3:** Commit.

### Task 16: Host runner — standby, takeover, handover, ship cadence, format check

**UI spec additions** ([UI spec](../specs/2026-12-13-aoh-phase1-ui-design.md) §8): the `applied/<aoh>` record the runner publishes each tick also carries `accounts[]` (source, account key, state) and `connections[]` (id, state), ids and states only; tests `TestAOHAppliedCarriesAccountList`, `TestAOHAppliedAccountListHasNoSecrets`, `TestAOHAppliedAccountListMatchesGrants`. Owner decision D5, ask #2482.

**Goal:** `internal/aoh/host` ties the lease, journal and daemon together. On each cycle tick:
1. `lease.Tick`.
2. Pull and apply every writer's batches.
3. If held, keep gated phases off until `applied_seq[prev] ≥ final_seq[prev]`. For a lease taken by expiry, `final_seq` is the newest batch present after the conditional write.
4. Ship after each gated phase and at cycle end.
5. On `handback_requested`: stop after the current phase, ship the tail, then `Release` with `final_seq`.
6. Publish `applied/<self>` so the writer can prune shipped log rows. The record also carries the highest applied `act/` number per sender and the acknowledged `mem/` versions; on each tick a host deletes its own `peer` records that are done, per spec §6.5: `act/` up to the holder's acknowledgement, the Mac's `oauth/<n>/client` and `/code` once the request shows `redeemed` or `failed`, the AOH's `oauth/<n>` request after that, any `oauth/` flow past 10 min of relay time, `mem/` records the AOH acknowledged, and its own `reseed/` record once the reseed is done. Pruning waits only for linked peers in `aoh.json`; with no peer left (Task 35) it prunes all shipped rows.

A Pi keeps the lease while the Mac is away. The Mac, on start or wake, pulls, applies, takes the lease if free, or requests hand-back.

**Format check (§5).** The batch and lease header carry `Format` and the binary version.
- A primary refuses a hand-back from a newer format and reports it.
- An AOH refuses the lease from a primary whose format it does not read.
- A version skew that changes a built-in's shipped bytes stops built-ins on that host (AUTO-06 unchanged).

**Files:**
- Create `internal/aoh/host/{host.go,handover.go,format.go}` and tests, plus `internal/aoh/simtest/` (a two-host sim on memfake with fake sources and a fake LLM).
- Modify `internal/daemon/daemon.go` (construct the host runner when linked; give `leaseHeld` and a ship hook to `leasePhase`) and `cmd/sync.go` (daemon wiring).

**Depends on:** Task 12, Task 14, Task 15.

**Interfaces — Produces:**
```go
type Host struct{ /* … */ }
func New(cfg Config) *Host
func (h *Host) BeforeCycle(ctx context.Context) (mayWrite bool)
func (h *Host) AfterPhase(ctx context.Context, phase string)
func (h *Host) Status() Status // for Task 26
```

**Failure cases.**
- AOH killed between a write and its ship: the next holder re-derives. Sim test `TestAOHKillBetweenWriteAndShipEqualsUninterrupted`.
- Primary crash mid-apply: covered in Task 14.
- `handback_requested` while the AOH is mid-phase: the current phase finishes and the next does not start.
- AOH unresponsive: the lease is taken by expiry with the `final_seq` rule.
- A format mismatch refuses the lease and both hosts report it.

**Writers.** One holder writes the gated tables. Apply runs on both. Pruning of `handback_log` runs only on the writer, and only below the peer's published `applied_seq`.

**As built (2026-12-14).** The API is `New(Config) (*Host, error)`, `Run`/`RunOnce`, `HeldNow`, and `PhaseStart`/`PhaseEnd`/`CycleEnd`, which the daemon calls through `internal/daemon/aoh_phases.go`, plus `Kick`, `Resume` and `Status`. These replace `BeforeCycle`/`AfterPhase`. The per-prefix deletes of step 6 are a `Cleaner` hook. The `act/` cleaner moves to Task 18, the `mem/` cleaner to Task 23, the `oauth/` cleaner to Task 24, and reseed, including the answer to a resend ask the writer can no longer serve, to Task 17. The `applied/<self>` fields for `act/` and `mem/` are added by those tasks. See `docs/features/always-on-hub.md` "Host runner".

- [ ] **Step 1:** Write the failing tests:
  - `TestAOHHandoverWaitsForFinalSeq`, both directions (a batch published between the taker's pull and the release is applied before the first phase);
  - `TestAOHHandbackRequestedStopsAfterPhase`;
  - `TestAOHKillBetweenWriteAndShipEqualsUninterrupted`;
  - `TestAOHFormatMismatchRefusesHandback`;
  - `TestAOHPrunesOnlyBelowPeerApplied`;
  - `TestAOHPeerPrefixesAreCleaned` (after a sign-in, an owner action, a vault copy and a reseed, only `lease`, `config`, `applied/…`, `kb/…`, live `jr/…` and `purge/…` records remain; a crash between a delete and the next tick deletes the rest on restart);
  - `TestAOHPruneWithoutPeerDropsAll`;
  - `TestAOHKbDirtyBoundedOnHostWithoutIndex`: on an AOH config with Knowledge off, `kb_dirty` does not grow without bound. If main does not already drain it with the feature off, this task adds a prune guarded by the feature switch.
- [ ] **Step 2:** Implement. Run `go test ./internal/aoh/... ./internal/daemon/` and `make lint-diff`. **Guards:** `go test ./internal/daemon -run 'TestFeatureGates|TestBGAI01|TestAOH01'`.
- [ ] **Step 3:** Commit.

### Task 17: Seed, reseed, set-aside replay

**Goal:**
- At the first link, the primary first publishes the `config` record (Task 22), then ships the full vault copy (every vault file as a `mem/` record, Task 23) and a snapshot as ordinary batches from seq 1 under a new `baseline_id`: all `Journal*` tables, cursors and projections, and raw tables bounded by `Raw30d` to 30 days. The AOH runs no gated phase until the `config` record is applied, the vault copy's manifest is applied with every hash matching (Task 23) and the snapshot is applied to its last seq (the seed's end marker in `handback_applied`, writer `seed`). A reseed ships the same three parts.
- A host whose peer's journal is older than 30 days (a `seq` it needs is gone) asks the current holder, or the last writer, for a reseed with a `reseed/<requester>` record.
- The requester:
  1. materialises its unshipped `handback_log` rows' payloads in one transaction (the set-aside);
  2. applies the snapshot;
  3. replays the set-aside under the marker through the merge rule;
  4. ships them under the new baseline.
- It runs no gated phase until that completes. A `reseed_state` row in `handback_applied` (writer `reseed`) makes a crash resume.

**Files:** Create `internal/aoh/seed/{seed.go,reseed.go}` and tests. Modify `internal/aoh/host/host.go` (the gate on seed and reseed).

**Depends on:** Task 16, Task 22, Task 23.

**Failure cases.**
- Crash during the snapshot apply: resumed from `applied_seq` of the new baseline.
- Crash between the snapshot and the replay: the set-aside payloads are in the database, so the replay runs on restart.
- Crash after the replay but before the ship: the rows are unshipped, so they ship on the next tick.

- [ ] **Step 1:** Write the failing tests:
  - `TestAOHSeedThenTakeoverNoRebackfill` (no history backfill run; no dismissed item resurfaces);
  - `TestAOHExpiredJournalReseedsBeforePhases` (a dismissed Inbox item, a waiting replay log and a sent Slack message survive; no phase before the reseed is done);
  - `TestAOHOfflineInboxEditSurvivesReseed`, including the crash-between variant;
  - `TestAOHSeedRawWindowIs30Days`;
  - `TestAOHSeedShipsFullVault` (every vault file arrives, not only changed ones; the manifest lists them all; the AOH's index equals a reindex);
  - `TestAOHSeedGateWaitsForVaultManifest` (snapshot applied, manifest missing: no gated phase);
  - `TestAOHSeedPublishesConfigFirst` (the `config` record exists before the first `jr/` batch; the AOH runs no gated phase until config, vault and snapshot are applied; a crash after config and before the vault resumes with the vault).
- [ ] **Step 2:** Implement. Run `go test ./internal/aoh/...` and `make lint-diff`. Commit.

### Task 18: Owner actions through `peer` and `not_holder`

**Goal:**
- P4 (inserts) and P17 (a) (edits are local and merged by Task 14): on the non-holder, inserts into replicated tables become owner actions `act/<self>/<n>` sealed in `peer`. The holder applies each once through its tower ledger (`tower_requests`, `NonIdempotentFor`, `internal/hub/actions/dispatcher.go:112`) and publishes the result id.
- The inserts covered are:
  - targets from Desktop, phone and chat;
  - chat-born `ideas`;
  - `agent_actions` from chat approvals;
  - reminders and tracks from the Mac UI.
- P1: the tower answers `not_holder` for `inbox.act` and the other replicated-write commands when `lease.HeldNow()` is false at apply time. The check is inside the dispatcher right before the write, not at receipt.

**Files:**
- Modify:
  - `internal/tower/api/envelope.go:50-56` (add `CodeNotHolder = "not_holder"`), then `make gen-interface` (regenerates `WatchtowerInterface/…/Generated/` and `internal/tower/interface_version.go`);
  - `internal/tower/commands/commands.go` (the holder check);
  - `internal/hub/actions/dispatcher.go`;
  - the chat engine's idea and agent-action writers (locate with `grep -rn 'INSERT INTO ideas\|INSERT INTO agent_actions' internal/chat internal/db`);
  - `internal/db` target insert helpers.
- Create: `internal/aoh/actions/{send.go,apply.go}`, `cmd/aoh_act.go` (`watchtower aoh act --json`, which Desktop calls in Task 30; not built, see Task 30's amendment), and tests.

**Depends on:** Task 11, Task 16.

**Interfaces — Produces:**
```go
func Submit(ctx context.Context, h *host.Host, kind string, payload any) (actionID string, err error) // non-holder; waits for the holder's result up to the caller's ctx
func ResultID(ctx context.Context, actionID string) (localID int64, done bool, err error)
```

**Failure cases.**
- Action sent and the holder crashes before applying: the action stays in `peer` and is applied once at the holder's restart (ledger keyed by the action id).
- The holder loses the lease after receiving the action: the new holder applies it, because the actions are in the zone and the ledger lives in the journalled tables. Rows inserted under the old, voided epoch are never shipped.
- Tower apply after expiry: `not_holder`.

**Writers.** Only the holder applies. The non-holder never inserts. An action record is idempotent by its id.

- [ ] **Step 1:** Write the failing tests:
  - `TestAOHTowerRefusesActAfterLeaseExpiry` (Review Focus 1);
  - `TestAOHOwnerActionAppliedOnce` (resent twice, holder restarted in between);
  - `TestAOHOwnerActionSurvivesLeaseMove`;
  - `TestAOHChatBornIdeaGoesToHolder`;
  - the golden round-trip of the regenerated interface.
- [ ] **Step 2:** Implement. Run:
  - `go test ./internal/aoh/... ./internal/tower/... ./internal/hub/actions/ ./internal/chat/`;
  - `make gen-interface && make gen-interface-check`;
  - `make interface-test FILTER=GoldenRoundTrip`;
  - `make lint-diff`.

  **Guards:**
  - `TestLIVE01_ReaderList`: no new reader of the chat tables.
  - `TestBGAI02_HubAndChatEngineMakeNoInProcessModelCall`: the chat engine change adds no model call.
  - `go test ./cmd -run TestTower` for the tower CLI.
- [ ] **Step 3:** Commit.

### Task 19: Purge across hosts and the relay

**Goal (§6.3 purge bullets; backstop decided by ask #2473, answer A):**
- A purge on one host drops that account's pending `handback_log` rows (the PURGE-02 steps of Task 15, unchanged).
- The map row's delete (the purge's `aoh account map` step, or any other delete but Verify's re-key) leaves the account key and generation in `handback_purge_pending` (keyed by key and generation, so two purges before a tick keep both) through a trigger (`aoh_purge_capture`, installed with the journal triggers by `journal.InstallTriggers`, not by the migration: a trigger there would make 00001/00005 non-replayable), in the same statement, so the capture is exactly as durable as the purge step and a purge given up (no longer due) captures nothing. Verify's re-key delete suppresses the trigger with a guard row inside its own transaction.
- The host runner (an offline step, `host.Config.Offline`, run first on every tick whatever the hub, the lease and the relay do; the ticker converts again before its relay work) turns a pending row into opaque tags in one write transaction: `acct_tag` under every epoch of the ring for the purged generation into the relay-delete queue `handback_purge_relay`, the account's id tag (`peer.AcctIDTag`, generation-free) under the current epoch, the generation bump into `handback_purge_generation` (keyed by source and the seen keyed hash; `max(kept, purged + 1)`), and the pending row (the only place the key stayed) deleted. Verify maps a re-signed-in account with `max(kept generation, highest pending generation + 1, 1)`.
- The same ticker writes `purge/<acct_tag>/<self host>` (sealed `{format, id_tag, id_epoch, generation}`, the generation the purge ended; saved absent-only; the host ends the name so `DeleteByTag` never removes it) and runs `DeleteByTag` for each queued tag; a row leaves the queue once both landed. Relay down: the rows wait and every tick retries. The local purge never waits (decision 52).
- The other host's runner (a cleaner, on the zone view) opens each `purge/…` record not its own and not handled yet, finds the mapped account whose id tag matches, and in one write transaction compares its map generation L with the record's G: L > G (it purged and re-signed in the account itself before reading the record) changes nothing; L ≤ G bumps its map and kept generation to G+1, drops its pending `handback_log` and packed rows of that account and queues its own tags of generations L..G for `DeleteByTag` (L always; of the other host's generations above L at most the last 64; a record generation at or past 2^40 is malformed, so the stored G+1 stays below it); then marks the record handled (`handback_purge_peer`, kept 31 days). A record past the relay's change-token window is read by a scan from cursor 0 that goes on across passes. A queue row is never pruned by age: it goes once its record is saved and its delete done; a row the relay refuses alone waits without holding up the next rows.
- Apply drops incoming rows of a purged account until re-login (Task 15, unchanged).
- The rotation the purge asks for is Task 34's; `peer.AcctKey` (the dropped `K_acct`) is removed with its vector.

Access stamp and lease gate (P12 (a), spec §6.1):
- Each host's `applied/<host>` record (rewritten every tick) carries, per workspace account key, that host's latest `access_ok_at` (`HostAccount.AccessOK`, filled by `oauth.HostGrants`; decision 53). The runner, after reading the zone view, moves the local `access_ok_at` of each mapped account forward to the later of the two (`max`, capped at its own now), never back, and never for an account with a live local revocation (`revoked_at` set and not older than `access_ok_at`). A stamp for an unmapped account waits.
- On a host without the lease, `phaseAccountPurgeLeases` runs only when the runner applied the holder's stamps after the cycle's sync start (`StampsSince`); otherwise it is skipped and logged once per change. The holder runs it as main does.
- Writers of `access_ok_at`: the host's own syncs and the stamp apply, both forward-only, so a race leaves the later time.

**Files:**
- Create `internal/db/aoh_migrations/00007_aoh_purge_relay.sql` (`handback_purge_pending`, `handback_purge_generation`, `handback_map_rekey`, `handback_purge_relay`, `handback_purge_peer`; the capture trigger is in `internal/aoh/journal/triggers.go`; mirrored into `schema.sql`) and `internal/aoh/purge/{purge.go,purge_test.go}`.
- Modify `internal/aoh/accounts/mapper.go` (the re-key guard, the generation floor), `internal/aoh/peer/key.go` (`AcctIDTag`, `AcctKey` removed), `internal/daemon/account_purge.go` (the catch-up gate), `internal/db/account_access.go` (forward-only stamp apply), `internal/aoh/journal/` (the stamp in the batch), the runner wiring in `cmd`.

**Depends on:** Task 5, Task 14, Task 15, Task 16.

**Failure cases.**
- Relay unreachable or the holder's applied record not read this cycle: the non-holder skips the lease pass that cycle, never runs it on stale stamps. A refresh that failed at the cycle's start is not tried again by the lease pass that cycle.
- The holder lost access: its stamp stops moving, and both hosts reach the deadline as main would.
- Relay down: the local purge finishes; the pending row and then the queue keep the tags across restarts, and the purge record and the delete land on the first tick that reaches the relay.
- Crash between the map delete and the conversion: the pending row is on disk, the next tick converts it. Crash between the conversion and the relay work: the queue is on disk. Crash between the record save and the delete: the save is absent-only, a repeat finds it and goes on to the delete.
- A purge given up after a crash (access back, `ErrNoLongerDue`) before its map step: nothing captured, the live account's relay records untouched.
- Re-login before the retried delete: the new generation's records are untouched (Verify reads the pending and kept generation).
- The other host asleep: it handles the `purge` record when it wakes, within the record's 30 days; later than that it reseeds anyway (§6.3).

**Writers and races.** `handback_purge_pending`: the trigger (any map delete in a purge pass) and the runner's conversion (deletes); both in write transactions; a second purge of the same generation is a no-op, another generation is its own row. `handback_purge_relay` and `handback_purge_peer`: the runner only. `purge/<tag>/<host>`: one writer per name (the host in it), absent-only. Map and kept generation (`handback_purge_generation`): Verify (keeps it, or raises it from the floor), the conversion and the peer handling (both `max`), so a race leaves the higher generation.

- [ ] **Step 1:** Write the failing tests: `TestAOHPurgedAccountRowsAreDropped`, `TestAOHPurgeDeletesRelayCopies`, `TestAOHPurgeDeleteRetriedAfterRelayDown`, `TestAOHPeerPurgeRecordBumpsGeneration`, `TestAOHPurgeGivenUpCapturesNothing`, `TestAOHPurgeRetryKeepsNewGeneration`, `TestAOHAccessStampAdvancesLease`, `TestAOHAccessStampNeverClearsRevocation`, `TestAOHPurgeLeaseSkippedWhileJournalBehind`, `TestAOHPurgeLeaseSkippedWhenRelayUnreachable`.
- [ ] **Step 2:** Implement. Run `go test ./internal/aoh/purge/ ./internal/purge/ ./internal/db/ ./internal/daemon/` and `make lint-diff`. **Guards:**
  - `TestPurge01_*` and `TestPurge02_*` stay green.
  - Add a note to `docs/inventory/account-purge.md`: the purge reaches the relay copies, meaning unchanged.
  - Update `docs/inventory/account-purge.md` with the approved PURGE-01 amendment (ask #2445): the 30-day lease counts the holder's access stamp; the four new tests are its cases.
- [ ] **Step 3:** Commit.

### Task 20: External effects — `begun` first, idempotency, `outcome_unknown`

**Goal (§6.3 "External effects"):**
- An effecting automation step (Slack post, Jira/Linear write, tool with an outside effect) is recorded `begun` and its batch shipped **before** the effect.
- Slack `chat.postMessage` carries a stored `client_msg_id`, and the run's own message is looked up before a resend.
- Jira and Linear carry a marker property.
- An effect without a key and with a `begun` step but no result is marked `outcome_unknown` by the new holder, and the Inbox asks the owner to check.

**Files:** Modify `internal/automations/executor_run.go` and `executor.go` (the step write before the effect; ship hook via `host.AfterPhase`), plus the Slack, Jira and Linear effect adapters (locate with `grep -rn 'chat.postMessage\|client_msg_id' internal/`). Test: `internal/automations/aoh_effects_test.go`.

**Depends on:** Task 16, Task 21.

**Failure cases.**
- Crash after the effect but before the result ships: with a key, the resend finds the first message and records it; without a key, `outcome_unknown`.
- A ship failure before the effect: the effect is not made, and the step retries next cycle.

- [ ] **Step 1:** Write the failing test `TestAOHEffectBegunIsNeverRepeated`, in both the keyed and unkeyed variants.
- [ ] **Step 2:** Implement. Run `go test ./internal/automations/` and `make lint-diff`. **Guards:** the `TestAuto08_*` and `TestAuto06_*` suites (`go test ./internal/automations/ ./internal/db/ -run 'TestAuto0[68]'`) stay green.
- [ ] **Step 3:** Commit.

### Task 21: Automations across hosts

**UI spec additions** ([UI spec](../specs/2026-12-13-aoh-phase1-ui-design.md) §4): the `connection_unavailable` card carries a `link` action "Sign In on the Always-on Host" to `watchtower-nav://settings/mobile#always-on-host`; Go is unchanged (the link is already Mac-only on the phone); the Mac's `InboxCardLinkPolicy` routes it to Settings → Mobile at a new `SettingsAnchor.alwaysOnHost`; the card's screen set is split from the shared `visibleHelpScreenIDs` into `inboxCardScreenIDs` (+ `settings`, a new `inboxCardNavScreens` environment value for `InboxSplitView`/`ActionStripView`), chat and Markdown keep theirs; tests `InboxCardLinkPolicyTests` settings cases, `AlwaysOnHostSettingsLinkTests`. Owner decision D2, ask #2482.

**Goal:**
- The scheduler, executor and event bus run only on the holder, through Task 12's gate.
- On the non-holder primary, the scheduler runs in workbench-advance mode: a workbench recipe's due time advances `last_scheduled_for` with no run (the `missed: skip` compare-and-set, `internal/automations/scheduler.go:286-315`).
- Workbench button and manual runs run locally (host-scoped, not journalled, P16 (a)).
- A waiting run resumes on the new holder from the replicated `automation_run_replay`, exactly once.
- An `mcp()` recipe on the AOH runs when the connection is signed in on the AOH (Task 24) and ends `connection_unavailable` without it, with an Inbox item that offers the sign-in on the AOH.
- `slack:live` recipes run only on the primary; on the non-holder primary their due times advance with no run, like workbench recipes (P9 (a)).
- Recipe files arrive with the config record (Task 22); `automations.path` is rewritten to the local path.

The AUTO-10 and AUTO-08 amendments are approved (ask #2445).

**Files:** Modify `internal/automations/scheduler.go`, `executor_wait.go`, `replay.go`, `cmd/automations_daemon.go`, `internal/aoh/journal/tables.go` (the automation tables' natural keys). Tests: `internal/automations/scheduler_test.go`, `replay_test.go`.

**Depends on:** Task 12, Task 16, Task 22, Task 24.

**Failure cases.**
- A lease move mid-replay: the old holder is fenced, and the new holder resumes from the replicated replay log once. The resume claim is a conditional update keyed by `(host, origin_id)` and the current epoch.
- Recipe hash mismatch across hosts: not resumed (`TestAuto08_ChangedRecipeIsNotResumed` holds across hosts).

- [ ] **Step 1:** Write the failing tests:
  - `TestAuto10_LeaseAwayWindowNeverCatchesUp`;
  - `TestAuto08_ResumesOnTheNewHolderOnce`;
  - `TestAOHWorkbenchRunOnNonHolderNotJournalled`;
  - `TestAOHMcpWithConnectionRuns` (a fake MCP server; the connection signed in on the AOH; the run calls the tool and succeeds);
  - `TestAOHMcpWithoutConnectionEndsUnavailable` (no connection on the AOH; the run ends `connection_unavailable` and makes no call).
- [ ] **Step 2:** Implement. Run `go test ./internal/automations/ ./internal/db/ ./cmd -run 'Auto|Automation|Builtin'` and `make lint-diff`. **Guards:**
  - Existing guards stay green: `TestAuto10_RestartDoesNotRepeatCatchUp`, `TestAuto10_SkipPolicyRunsNone`, `TestAuto10_SleepAcrossTwoDueTimesRunsOnceCatchUp`, all `TestAuto08_*`, `TestAuto06_*`.
  - Update `docs/inventory/automations.md` with the approved AUTO-10 and AUTO-08 amendment texts (ask #2445).
- [ ] **Step 3:** Commit.

### Task 22: `config` record

**Goal (§6.3 "Settings"):**
- The primary publishes `config` in `peer` on every change. Contents:
  - the subset of `config.yaml` that drives the gated phases: sources and channels, briefing hour, language, feature switches, provider tiers;
  - customised prompts and prompt additions;
  - `owner_instructions`;
  - Inbox folders and routes, with their revision;
  - `user_profile`, `watch_list` and `people_card_exclusions` (Config class, Task 8);
  - personal recipe files and builtin owner copies (`<workspace>/automations/.builtin/<id>.md`);
  - the list of accounts removed by the owner.
- The AOH applies it: it writes config keys through main's config writer, prompts and folders through the existing CAS writers, and recipe files atomically. It never writes back.
- Account credentials are never included.
- The background-AI answer is not in the record (P8 (a)): Task 10's `aoh link` ends by telling the owner to run `watchtower ai background allow` on the AOH.

**Files:**
- Create `internal/aoh/config/{publish.go,apply.go}` and tests.
- Modify the config writer hook (locate with `grep -rn 'func Save\|func (c \*Config) Save' internal/config`).

**Depends on:** Task 9, Task 16.

**Failure cases.**
- Crash mid-apply: each part is written atomically (temp then rename; DB parts in one transaction), and the record's version is stored last, so a restart re-applies it.
- A `config` conflict: never, because the primary is the only writer. An AOH that tries to save is refused by a test.

- [ ] **Step 1:** Write the failing tests: `TestAOHConfigRecordCarriesEveryConfigTable` (every table Task 8 classes `Config` is in the record, and applying it on an empty AOH makes those tables equal to the Mac's), `TestAOHConfigRecordHasNoCredentials`, `TestAOHConfigApplyIsAtomicAndRepeatable`, `TestAOHConfigTurnsOnHeadlessFeatures`, `TestAOHNeverWritesConfigRecord`.
- [ ] **Step 2:** Implement. Run `go test ./internal/aoh/config/ ./internal/config/` and `make lint-diff`. **Guards:** `TestPolicy01_*`/`TestPolicy02_SharedFixture`, because policy-forced keys on the Mac must not be published as owner choices. The Linux AOH has no policy reader, so a note goes in `docs/inventory/policy.md`.
- [ ] **Step 3:** Commit.

### Task 23: Memory vault copy and private-flip drop

**Goal:**
- The primary ships the vault's changed files only, no git history (P6 (b)), one way through `peer` (`mem/…` records); the seed (Task 17) ships every file. A removed file is a `mem/` delete record. Each copy ends with `mem/manifest/<version>`, written last: file list, SHA-256 per file, removed paths. The AOH stages files under `<data root>/.hub/memstage/` and moves them into the vault, in one step per version, only when the manifest is present and every hash matches; a hash mismatch or a missing file past 10 min of relay time asks for the version again (`reseed/<aoh>` with `mem:<version>`). A primary crash mid-copy: on restart it deletes the unfinished version's records and ships the copy again under a new version. The AOH acknowledges the manifest version in `applied/<aoh>`, and the primary then deletes that version's records (spec §6.5). The AOH writes it under `<workspace>/memory` and reindexes (MEM-02); the AOH never writes memory.
- A recording turned private after its recap shipped is followed by a journalled drop of its recap, notes and `chapters_json`.

**Files:**
- Create `internal/aoh/memory/{ship.go,apply.go}` and tests.
- Modify the MEETPRIV-04 flip path (locate with `grep -rn 'private' internal/db/meeting_private*.go cmd/meeting_transcript*.go`) to log a `delete` for the recap rows on a linked primary.

**Depends on:** Task 16.

- [ ] **Step 1:** Write the failing tests:
  - `TestAOHMemoryVaultCopyReindexes` (the AOH's index equals a reindex of the shipped files);
  - `TestAOHFlipPrivateAfterSeedDropsOnAOH`;
  - `TestAOHVaultManifestGatesSeed` (no manifest, no move into the vault and no gated phase), `TestAOHPartialVaultCopyWaits`, `TestAOHVaultCopyCrashMidShipResumes` (primary killed after half the files; the restart ships a new version; the AOH ends with the whole vault once), `TestAOHVaultHashMismatchRefetches`, `TestAOHVaultStageCrashMovesOnce` (AOH killed mid-move; the restart finishes the move);
  - `TestAOHMemRecordDeletedAfterAck` (a crash between the ack and the delete deletes it on the next tick; a removed vault file is removed on the AOH);
  - `TestAOHVaultRunCauseResolves` stays in `internal/aoh/journal` only (amended at Task 23: the AOH's vault copy carries no commit history, so a `run:<id>` cause resolves from the primary's commits, not end to end here).
- [ ] **Step 2:** Implement. Run `go test ./internal/aoh/memory/ ./internal/memory/ ./internal/db/` and `make lint-diff`. **Guards:** `TestMemory02_ReindexEquivalence`, `TestMemory14_*` and `TestMeetPriv0*` stay green.
- [ ] **Step 3:** Commit.

### Task 24: Per-host OAuth over `peer`

**UI spec additions** ([UI spec](../specs/2026-12-13-aoh-phase1-ui-design.md) §8): `watchtower aoh accounts --json` on the Mac (per account and Quick Connection: host grant state `signed_in`/`none`/`revoked`, `as_of`); tests `TestAOHAccountsListHasNoSecrets`, `TestAOHAccountsListCarriesAsOf`. Reads the host's list from `applied/<aoh>` (Task 16). Owner decision D5, ask #2482.

**Goal (§5.1):**
1. The AOH generates the PKCE pair and writes `oauth/<n>` with `{provider, code_challenge (S256), state, redirect}`.
2. On the Mac, `watchtower aoh signin --provider … --json --stream` runs the provider's browser sign-in with that challenge. Loopback redirects land in Desktop's local listener, as today.
3. The Mac writes `{code, state}` back.
4. The AOH checks `state`, redeems the code with its own verifier and the OAuth client Desktop sent with the request (P10 (b): `oauth/<n>/client`, sealed in `peer`, written by the Mac only at sign-in and kept by the AOH with that account's grant), verifies the identity, and calls `accounts.Verify`.

The verifier and tokens never leave the AOH; a client secret travels only Mac to AOH, sealed, at sign-in, and is never in the `config` record.

**Google DPoP (spec §5.1).** The AOH's Google refresh tokens are DPoP-bound:
- At its first Google sign-in the AOH generates an ES256 key pair and stores it 0600 in `<data root>/.hub/dpop_google.json` (never in the database, never in `peer`).
- `internal/gmail/auth.go` (the custom token code at `googleTokenEndpoint`) gains an optional DPoP signer: on the code redeem and on every refresh it adds a `DPoP` header, a JWT with `typ: dpop+jwt`, the public JWK, `htm`, `htu`, `iat` and a random `jti`; a `use_dpop_nonce` answer is retried once with the server's nonce. The Mac keeps main's token kind; the signer is set only on a linked AOH.
- The redeem refuses a response whose `token_type` is not `DPoP` and reports `dpop_unsupported` (the account is not stored), so a bearer token never lands on the Pi.
- Failure cases: the key file lost or unreadable — the refresh fails, the account's reason is "sign in again on the always-on host", nothing is retried in a loop; a crash between the key write and the redeem — the key is written atomically first and reused by the redeem; clock skew past Google's `iat` window — the AOH runs with `clock_unsynced` already (Task 26), and the refresh error names it.

**Quick Connections on the AOH (spec §3 `mcp()`).** Desktop offers "Sign in on the always-on host" for a Quick Connection next to the account grants. `watchtower aoh signin --connection <id> --json --stream` on the Mac writes `oauth/<n>` with `{kind: mcp, url, allowed_tools}`; the AOH runs `internal/mcpoauth` discovery and `Register` itself (a public PKCE client with the Mac's loopback redirect), writes its challenge back into the request, and the flow continues as steps 2–4. The AOH stores the result in its own 0600 `mcp_secret_<id>.json` and its own `external_connections`/`external_connection_tools` rows (HostLocal, Task 8). A server without dynamic registration ends `registration_unsupported`, shown on the screen. A connection removed on the Mac is not removed on the AOH by the flow; the screen lists the AOH's connections with "Remove".

**OAuth grant revoked on the AOH (spec §10).** Main's revoke path runs on the AOH unchanged (`ErrAuthRevoked` per source, PURGE rules); the AOH's status names the account, and Desktop offers to sign the AOH in again. The Mac's grant for the same account is untouched.

**Files:**
- Create `internal/aoh/oauth/{request.go,redeem.go}`, `cmd/aoh_signin.go`, and tests.
- Reuse the existing per-provider auth packages (locate with `ls internal | grep -i auth` and the company-setup client loaders).

**Depends on:** Task 9, Task 15.

**Failure cases.**
- A wrong `state` is refused.
- A request record older than 10 min of relay time is expired.
- AOH crash after the code is received but before the redeem: the code is single-use, so the redeem fails and the screen offers a retry.
- Mac crash mid-flow: the request expires.
- DPoP and Quick Connection failures: above.

**Writers.** `oauth/<n>` is written by the AOH (request, challenge, status) and the Mac (`client`, `code`); each side deletes its own records (spec §6.5, Task 16). The AOH's token files and `mcp_secret_<id>.json` have one writer, the AOH.

- [ ] **Step 1:** Write the failing tests: `TestAOHOAuthPeerPayloadHasNoVerifier` (decode every `peer` record against a fake provider; no verifier or token; a client secret only inside the sealed `oauth/<n>/client` record; a wrong `state` refused), `TestAOHOAuthRequestExpires`, `TestFILES01_AOHOAuthLogsNoCodes`; DPoP against a fake token endpoint: `TestGoogleDPoPProofOnRedeemAndRefresh` (header present, `htm`/`htu` right, fresh `jti` each time, nonce retry once), `TestGoogleDPoPRefusesBearerToken` (`dpop_unsupported`, nothing stored), `TestGoogleDPoPKeyLostAsksSignIn`, `TestGoogleNoDPoPOnMac`; Quick Connections: `TestAOHMcpSigninRegistersOnAOH` (a fake MCP OAuth server; the secret lands in the AOH's file only; no token in `peer`), `TestAOHMcpSigninRegistrationUnsupported`; revoke: `TestAOHRevokedGrantAsksToSignInAgain` (a fake provider answers `invalid_grant`; the AOH's account purges per PURGE and its status names it), `TestAOHRevokedGrantOnAOHKeepsMacGrant`.
- [ ] **Step 2:** Implement. Run `go test ./internal/aoh/oauth/ ./internal/gmail/ ./internal/mcpoauth/ && go test ./cmd -run TestAOHSignin` and `make lint-diff`. **Guards:** the `internal/gmail` token tests and `TestPurge01_*` stay green. Commit.

### Task 25: LLM on the AOH — `aoh llm set-key`

**UI spec additions** ([UI spec](../specs/2026-12-13-aoh-phase1-ui-design.md) §8): `llm_route` (`key`, `plan`, `none`) in the host's heartbeat; test `TestAOHHeartbeatCarriesLLMRoute`.

**Goal (§5.1):**
- `watchtower aoh llm set-key --provider <name>` reads the key from stdin and writes a 0600 file under `<data root>/.aoh/llm/<provider>.key`.
- The daemon passes it into the child's environment. The provider→env-var mapping lives in an adapter package (`internal/providers`), so `internal/aoh` and `cmd` never name a transport.
- `internal/claude/authenv.go:21` `LoginOverride` already prefers `ANTHROPIC_API_KEY`.
- A provider refusal of the background route is classified as `llm_route_refused`, and an expired login as `llm_login_expired`, and exposed to Task 26.

**Files:**
- Create `cmd/aoh_llm.go` and `internal/providers/apikey.go` (`func APIKeyEnv(provider string) (env string, ok bool)`, `func LoadAPIKeys(dir string) []string`).
- Modify the child-env assembly (locate with `grep -rn 'LoginOverride' internal cmd`) and the error classifier (locate with `grep -rn 'login_expired\|ErrLoginExpired' internal`).

**Depends on:** none.

**Failure cases.**
- A missing or unreadable key file: the daemon logs the class only and falls back to the login.
- A key file with the wrong mode: refused, and the user is told to `chmod 600`.

- [ ] **Step 1:** Write the failing tests: `TestAOHSetKeyWrites0600NoEcho`, `TestAOHKeyPassedToChildEnvNeverLogged` (FILES-01), `TestAOHRouteRefusedClassified`.
- [ ] **Step 2:** Implement. Run `go test ./internal/providers/ ./internal/claude/ && go test ./cmd -run "TestAOH|TestRunSyncDaemonChecksAOHKeys"` and `make lint-diff`. **Guards:**
  - `go test ./internal/transporttest/` (LLMTRANSPORT-01): `TestLLMTRANSPORT01_NoTransportNamesOutsideAdapters` and `BaselineOnlyShrinks` stay green with **no** new baseline entry, because the name check is in the adapter dir `internal/providers`. If a new entry turns out to be needed, stop: it needs **[owner]** approval.
  - `TestLLMUSAGE01_LeavesRecord` stays green.
- [ ] **Step 3:** Commit.

### Task 26: AOH status in `hub status` and the heartbeat

**UI spec additions** ([UI spec](../specs/2026-12-13-aoh-phase1-ui-design.md) §8): `peer_name`, `peer_kind`, `linked_at`, `peer_last_seen`, `llm_route`, `unlinking` in the `aoh` block (`TestAOHStatusReasons` rows); `watchtower aoh status --json` without the hub, test `TestAOHStatusWithHubStopped`. The host's `background_ai` in its heartbeat, test `TestAOHHeartbeatCarriesBackgroundAI`. Owner decision D5, ask #2482.

**Goal:** The briefing never stops silently (§11a).
- `hub status --json` gains `aoh: {role, lease: {state, holder, epoch}, reasons[], relay_unavailable_since, version, peer_version, stalled_accounts[]}`.
- The heartbeat carries `aoh_reason` for the phone.
- Reasons: `clock_unsynced`, `relay_unavailable`, `llm_route_refused`, `llm_login_expired`, `needs_relay` (lease refused), `format_mismatch`, `account_unmapped`, `reseeding`. BGAI paused keeps main's `background_ai`.

**Files:**
- Modify:
  - `internal/hub/status.go` (constants next to `ReasonNeedsRelay`, line ~45; `Status` struct, line 93);
  - `internal/hub/runtime.go:580` (heartbeat feed);
  - `internal/hub/wire/payloads.go:150` (`Heartbeat`);
  - the tower API mirror if the heartbeat is in the generated interface (`make gen-interface`).
- The status comes from `aoh/host.Status()` through a file the daemon writes atomically. The hub must not import the daemon, which keeps BGAI-02's boundary.

**Depends on:** Task 11, Task 16, Task 25.

- [ ] **Step 1:** Write the failing tests:
  - `TestAOHStatusReasons`: a table test, one per reason, including `removed_suspected` (Task 35);
  - `TestAOHPausedBGAIStillRenewsLease`: a paused cycle on the AOH config makes no model call, and the lease is still renewed;
  - `TestAOHHeartbeatCarriesReason`.
- [ ] **Step 2:** Implement. Run `go test ./internal/hub/... ./internal/aoh/host/`, `make gen-interface-check` and `make lint-diff`. **Guard:** `TestBGAI02_HubAndChatEngineMakeNoInProcessModelCall`.
- [ ] **Step 3:** Commit.

### Task 27: Pipelines on Linux

**Goal:** The gated pipelines build and pass on linux/arm64, the Pi's target. CI's `go-linux-arm64` job (`.github/workflows/ci.yml:465`) today tests only `./internal/hub/... ./internal/sessionhost/... ./internal/sessionstart/...`; it gains `./internal/aoh/... ./internal/daemon/... ./internal/inbox/... ./internal/automations/...` and the source sync packages. The task fixes any darwin-only assumption it finds there; the `_darwin.go` files are listed by `grep -rln 'go:build darwin' internal`.

**Files:** `.github/workflows/ci.yml` (job `go-linux-arm64`), plus whatever the run exposes.

**Depends on:** Task 16.

- [ ] **Step 1:** Run the extended package list on linux/arm64 (CI runner, or a local arm64 Linux VM if one exists; name it in the report if neither). Fix any failures with tests.
- [ ] **Step 2:** Commit.

### Task 28: Kit — the workspace model

**Goal:** The pure logic of "one workspace, two hubs" (§6.4) in `WatchtowerKit`:
- decode the `lease` record, using the workspace key from the keybox;
- `RefreshRoute`: `holder` set routes to that hub's tower; `holder: none` with `last_writer: aoh` routes to `wake` (Phase 2; on a Pi it is not reachable because the holder is always set); `last_writer: primary` routes to the primary's mailbox;
- `SliceSource`: briefing, Inbox and day-plan slices come from the holder, everything workbench-related from the primary;
- `ResendPolicy`: on `not_holder`, resend once to the current holder with a new `action_seq` for that hub;
- `OverlayMatcher`: an Inbox overlay settles when the effect appears in either hub's replica, else it expires at 600 s (`appliedWait` 30 s);
- **no workspace:** with no lease record, no `peer` zone, or a `removed/<aoh>` record, the model is a single hub (the primary, or the hub that is left): `SliceSource` takes every slice from it, `RefreshRoute` and `ResendPolicy` act as main does today, and the removed AOH's hub is marked `removedFromWorkspace`.

**Files:** Create `WatchtowerKit/Sources/WatchtowerKit/Workspace/{LeaseRecord.swift,RefreshRoute.swift,SliceSource.swift,ResendPolicy.swift,OverlayMatcher.swift}` and `WatchtowerKit/Tests/WatchtowerKitTests/Workspace/*Tests.swift`.

**Depends on:** Task 9 (the record format; shared vectors in `internal/aoh/peer/testdata`), Task 18 (`CodeNotHolder` in the generated interface).

- [ ] **Step 1:** Write the failing tests:
  - `AOHLeaseRecordVectorTests` (decodes Go-produced vectors);
  - `AOHRefreshRoutingByLeaseStateTests` (the three states; the Swift side of `TestAOHRefreshRoutingByLeaseState`);
  - `AOHSliceSourceTests`;
  - `AOHNoLeaseRecordIsSingleHubTests` (no lease record, a deleted zone, a `removed/` record: every slice from the one hub; refresh and resend as without an AOH; a pending overlay settles from that hub);
  - `AOHResendOnNotHolderTests` (a resend goes once, never twice, and never to the old holder);
  - `AOHOverlayAcrossLeaseMoveTests` (act, lease moves, the overlay settles from the new holder's slice; else it expires at 600 s on a test clock).
- [ ] **Step 2:** Implement. Run `make kit-test FILTER='AOH'` and `make lint-swift`. Pass. Commit.

### Task 29: Desktop — Always-on host screen

**Goal:** The screen of the approved UI spec. It runs `watchtower aoh accept --json --stream` for the link, shows the `hub status --json` `aoh` block and the reasons, runs `aoh signin` for an account on the AOH and, next to the account grants, for a Quick Connection on the AOH (with the AOH's connection list and "Remove"), offers "Remove always-on host" (Task 35), and shows "update it" when the AOH is behind. It offers the Relay move first for a CloudKit Mac (#2191).

**Files:** `WatchtowerDesktop/Sources/Views/Settings/AlwaysOnHost*.swift`, a ViewModel, DesignShotCatalog entries, and tests under `WatchtowerDesktop/Tests/`. All are per the UI spec and the `add-desktop-feature` skill.

**Depends on:** Task 6, Task 10, Task 24, Task 26, Task 35.

- [ ] **Step 1:** Write failing ViewModel tests per state, using a stub CLI, including `AlwaysOnHostQuickConnectionSigninTests` (connected, `registration_unsupported`, expired), `AlwaysOnHostRemoveTests` (confirm, "Removing…" while the stub streams waiting, done, error with Retry).
- [ ] **Step 2:** Implement, then run `make test-swift FILTER='AlwaysOnHost|DesktopNeverOpensTheSidecar'`, `make lint-swift` and `make desktop-shots DESKTOP_SHOTS=<dir>`. Compare the shots with the approved mockups.
- [ ] **Step 3:** Commit.

### Task 30: Desktop — owner-created rows through the holder

**Amended 2026-12-14 (owner ask #2595).** Task 18 built owner actions inside Go (no `aoh act` command), and targets are keyed by (host, origin_id) (ask #2469 (a)), so a Desktop target needs no routing: `TargetQueries.create` stays a local insert that ships without the lease. The Desktop inserts no reminder, track or day-plan row itself (`MovedTablesWriteGuardTests`); their way to the holder, and any Desktop pending state for them, is follow-up #3042. Task 30 is closed by tests.

Known gap, not covered here: the Desktop also writes `reaction_command_map` (the reaction dictionary), a `Journal` table outside `primaryUnleased`, so a Mac edit made while the AOH holds the lease waits until the lease comes back. Its class is decided in follow-up target #3070.

**Files:** `internal/aoh/journal/apply_roundtrip_test.go`, `WatchtowerDesktop/Tests/Core/AOHDesktopTargetInsertStaysLocalTests.swift`, UI spec §3.

**Depends on:** Task 6, Task 18.

- [x] **Step 1:** `TestAOHDesktopTargetWhileAOHHoldsShipsOnce` (a Mac target made without the lease ships keyed by the primary, applies once on the host even as a child of the holder's target, a resent batch is a no-op, no duplicate when the lease comes back) and `AOHDesktopTargetInsertStaysLocalTests` (the insert is this Mac's own row next to the holder's targets; no Desktop source writes `targets.host`/`origin_id`).
- [x] **Step 2:** Run `go test ./internal/aoh/journal`, `make test-swift FILTER='AOHDesktop|TargetQueries'` and `make lint-swift`. Commit.

### Task 31: Phone — one-workspace layer glue and screens

**UI spec additions** ([UI spec](../specs/2026-12-13-aoh-phase1-ui-design.md) §8): `TowerText` strings, the state order of the switcher line, `HubListItem` removed-from-the-workspace status and host icon, the Inbox status-line slot, the opened card's sign-in line, Chats without New chat (`AOHWorkspaceSwitcherTests`, `HubListModelTests`).

**Goal:**
- Wire the Kit workspace model into `HubRegistry` and `HubSession` (`WatchtowerMobile/Sources/App/Hubs/`) and into `OverlayBook` (`PendingOverlay.swift`).
- Add the switcher with one workspace and the lines from the UI spec.
- Implement the Chats tab per P7 (a): while the AOH holds the lease it says the tower is away and offers no new chat.
- Pull-to-refresh routes by `RefreshRoute`.
- After an AOH is removed (`removed/<aoh>` read, or the zone gone): the switcher shows the primary as a single hub, and the AOH's hub entry shows "Removed from the workspace" with "Forget" (main's remove-hub path, freeing the phone's registration).
- Phone strings name a tower.

**Files:** the files above, plus `HubSession+Inbox.swift` and `HubSession+Overlays.swift`. Tests go in `WatchtowerMobile/Tests/`.

**Depends on:** Task 6, Task 28.

- [ ] **Step 1:** Write the failing tests: `AOHWorkspaceSwitcherTests`, `AOHInboxFollowsHolderTests`, `AOHNotHolderResendGlueTests`, `AOHZoneGoneFallsBackToSingleHubTests` (zone deleted mid-session; Inbox, briefing and refresh keep working from the primary; "Forget" removes the AOH hub entry).
- [ ] **Step 2:** Implement. Run:
  - `make mobile-test MOBILE_FILTER='AOH|TowerWordGuard|PendingOverlay'` (with `OS=26.4` in `MOBILE_DEST` if StoreKit tests are in the filter);
  - `make lint-swift`;
  - `make mobile-shots`, compared with the mockups.
- [ ] **Step 3:** Commit.

### Task 32: Guide pages

**Goal:** Pages in `docs/guide/` per `docs/guide/WRITING.md`:
- **Set up an always-on host on a Raspberry Pi:** 64-bit Pi OS, the tarball, `aoh link`, the linger hint, updates by the tarball steps (download, check `.sha256`, replace the binary, `watchtower service install`; P11 (a)), allowing background AI on the AOH (`watchtower ai background allow`, P8 (a)), and the P14 note.
- **Give the always-on host an AI key:** the Console API key with `aoh llm set-key`, or a console sign-in with the provider warning line from §5.1. It also says that automation recipes' `agent()` runs never get the stored key (AUTO-07: their environment carries no API key), so a host with only a key runs them only after a console sign-in (ask #2464: document, the guard stays).
- **Sign an account in on the always-on host.**

**Files:** `docs/guide/start/always-on-host.md`, `docs/guide/connect/always-on-host-ai.md`, and the `docs/guide/README.md` index.

**Depends on:** Task 10, Task 24, Task 25.

- [ ] **Step 1:** Write the pages. Run `go test ./docs/guide` (8 KB cap, link check). Commit.

### Task 33: Phase gate and full local CI

**Goal:** The §11 Phase 1 gate. On the two-host sim:
1. A Pi (the AOH config: headless plus the `config` record) keeps the briefing and Inbox going overnight while the Mac sleeps.
2. The Mac wakes, applies the journal and takes the lease.
3. Its morning state (the replicated tables through the allow-list, ignoring host-local columns) equals a Mac that stayed awake through the same fake sources and fake LLM.
4. `llm_calls` counts each call once.

Then the full gate.

**Files:** Create `internal/aoh/simtest/phase1_gate_test.go`.

**Depends on:** Tasks 1–32, Task 34 and Task 35. The screen tasks (29–31) must be merged; Task 6 approval is recorded.

- [ ] **Step 1:** Write `TestAOHPhase1Gate_NightRunEqualsAwakeMac` and run it. Expected: PASS.
- [ ] **Step 2:** Run the full gate, each command to a log with its exit code:
  - `make test`;
  - `go test ./cmd/...`;
  - `make test-swift`, which includes the Kit and the interface;
  - `make lint-all`, which includes `gen-interface-check`;
  - `make mobile-test`;
  - `make test-race`;
  - `bash scripts/leak-check.sh`;
  - the other `.github/workflows/*.yml` jobs: guide-check, go-build-linux, go-linux-arm64 (on an arm64 runner), codeindex, swift-ui-test, mobile-app.

  A job that cannot run locally is named in the report.
- [ ] **Step 3:** On the owner's real Pi, run the gate scenario once. The result goes to the owner as a statement in the umbrella PR and in the session report; the owner forbids check asks, so there is no ask for it.
- [ ] **Step 4:** Commit.

---

### Task 34: Workspace key for later members and on rotation

**Goal (spec §6.5 "Key delivery"):**
- A keybox is the `peer` record `kb/<member_device_id>/<epoch>`, the workspace key of that epoch sealed with HPKE to the member's hub-link public key (`internal/hub/secure`).
- Each host writes the keyboxes of the phones paired to it; the primary also writes the AOH's. A phone paired after the link is added as a reader of `peer/<ws>` by the host it paired with (any host member may add readers, Task 1), then gets a keybox for every epoch in the ring, from that host (hook in the hub's pair-complete path). This works with the Mac asleep. A phone unlinked on either host (`hub unlink`) is removed as a reader by that host at once and loses read access; that host also writes `rotate/<phone>`, and the primary rotates on its next start or tick and deletes the record.
- Rotation is the primary's only: on its epoch schedule, on removing a phone, on removing an AOH (Task 35) and on every account purge (ask #2473, answer A: a `purge/<acct_tag>/<host>` record it has not rotated for — its own or the AOH's — is the request; the primary keeps the names it rotated for in its key file, so a restart does not rotate twice). The old epoch leaves the rings by the drop rule below; with it goes the only key that opens the purged account's copies left on the relay. The primary writes the new epoch to its key file first, then the keyboxes for the AOH and its own phones. The AOH, on opening its keybox, adds the epoch to its ring and writes the keyboxes for its phones. A removed member gets none for the new epoch.
- **Long-lived records are re-encrypted on rotation** (spec §6.5; chosen over keeping old epochs, so a leaked old key opens nothing that lives on). Each record names its epoch in its header. After learning a new epoch, each writer rewrites its own long-lived records under it on its next tick: the lease holder `lease`, the primary `config`, each host its own `applied/<host>`. `kb/` is sealed to member keys and `removed/` is signed, so neither needs it.
- An epoch leaves a host's ring only when it is at least 30 days past being current **and** no long-lived record that host reads names it (a member asleep longer keeps it until its record is rewritten or it is removed); its `kb/` records are then deleted by their writers. On every start a host re-writes any keybox it owes that is missing and re-encrypts any of its long-lived records still on an older epoch.
- Kit: the phone reads `kb/<self>/…`, opens it with its device key and adds the epoch to its ring; a record of an unknown epoch shows "waiting for the always-on host" (Task 6) and opens once the keybox arrives.

**Files:**
- Create `internal/aoh/peer/keybox.go` and tests; modify `internal/aoh/peer/keystore.go`, `internal/aoh/host/host.go` (the start-up re-write), and the hub pair-complete hook (locate with `grep -rn 'func.*[Pp]air.*[Cc]omplete\|PairDone' internal/hub cmd`).
- Kit: `WatchtowerKit/Sources/WatchtowerKit/Workspace/KeyboxReader.swift` and `WatchtowerKit/Tests/WatchtowerKitTests/Workspace/KeyboxReaderTests.swift`.

**Depends on:** Task 1, Task 9, Task 10, Task 16, Task 28.

**Failure cases.**
- The AOH asleep at a rotation: its phones read older records and wait for newer ones; the AOH writes their keyboxes when it wakes.
- A crash between the new epoch and its keyboxes: the epoch is in the key file, so the start-up re-write sends them.
- A phone with an unknown epoch: `ErrUnknownEpoch` on the Go side, the waiting line on the phone; never an error loop.
- A keybox for a removed phone: never written for an epoch after the removal; old ones are deleted.
- A phone paired to the AOH while the Mac sleeps: added as a reader by the AOH and given its keybox; reads at once.
- The reader add fails (relay down) after the pairing: the pairing stays, and the host retries the add on each tick; the phone shows "waiting for the always-on host" until then.
- An unlink while the relay is down: the host keeps the phone in a `reader_remove_pending` list in `aoh.json` and retries; the phone's hub link is already gone, and the next rotation does not include it.
- A crash mid re-encrypt: some records stay on the old epoch, which stays in the ring while referenced; the writer re-encrypts on restart (a conditional write of the same content, so a repeat is harmless).

**Writers and races.** The primary creates epochs; each host adds and removes its own phones as readers and writes keyboxes only for them, and the primary for the AOH. Each long-lived record has one writer at a time (the lease decides `lease`). A keybox for one `(member, epoch)` always carries the same key, so a rewrite by the same writer is idempotent and two hosts never write the same name.

- [ ] **Step 1:** Write the failing tests: `TestAOHKeyboxForPhonePairedAfterLink` (both hosts: a phone paired to the Mac and one paired to the AOH after the link both open a record), `TestAOHRotationReachesEveryMember` (a new keybox per member per epoch), `TestAOHRotationWhileAOHAsleep`, `TestAOHRemovedPhoneGetsNoNewEpoch`, `TestAOHKeyboxRewriteAfterCrash`, `TestAOHPhonePairedToAOHWhileMacAsleepReads`, `TestAOHUnlinkedPhoneLosesReadAtOnce`, `TestAOHReaderAddRetriedAfterRelayDown`, `TestAOHReaderRemoveRetriedAfterRelayDown`, `TestAOHLongLivedRecordsReencryptedOnRotation`, `TestAOHReencryptResumesAfterCrash`, `TestAOHEpochKeptWhileReferenced` (an AOH asleep 40 days: its `applied/` still opens on the Mac; the epoch leaves the ring after the AOH rewrites it), `TestAOHPurgeRotationShredsRelayCopies` (a purge with the relay down: the primary rotates on the `purge` record; after the old epoch's drop no copy left on the relay opens with either host's ring), `TestAOHPurgeRotatesOnce` (a restart after the rotation does not rotate again), `TestFILES01_AOHKeyboxLogsNoKeys`; Kit `AOHKeyboxReaderTests` (Go-produced vectors; unknown epoch waits, then opens).
- [ ] **Step 2:** Implement. Run `go test ./internal/aoh/... ./internal/hub/...`, `make kit-test FILTER='AOH'`, `make lint-diff` and `make lint-swift`. **Guards:** `go test ./internal/hub/link/` and `TestFILES01_HubLogsNoNamesCodesOrKeys` unchanged.
- [ ] **Step 3:** Commit.

### Task 35: Remove an always-on host — `watchtower aoh unlink`

**UI spec additions** ([UI spec](../specs/2026-12-13-aoh-phase1-ui-design.md) §8): `aoh unlink` runs with the hub stopped (Mobile sync off), test `TestAOHUnlinkWithHubStopped`; a `removed` entry in `aoh.json` until the zone is deleted, test `TestAOHRemovedEntrySurvivesRestart`.

**Goal (spec §6.5 "Removing an AOH"):** `watchtower aoh unlink --json --stream` on the primary (Desktop's "Remove always-on host", Task 29):
1. If the AOH holds the lease: write `handback_requested`, wait for its release and apply to its `final_seq`. If it does not answer, wait for the lease to expire in relay time and take it by expiry under the `final_seq` rule (Task 11), streaming "waiting for the always-on host until <time>".
2. With the lease held: write `removed/<aoh>` — `{workspace_link_id, aoh_device_id, relay_time}` signed with the primary hub's `RelayAuth` Ed25519 key (`internal/hub/identity`), whose public half the AOH pinned in `aoh.json` at link (Task 10) — then turn the AOH from a host member into a reader (Task 1) and rotate the workspace key without it (Task 34).
3. Free the AOH's relay places (P3): its hub slot and its phones' registrations are freed by the AOH itself on reading `removed/` (below). For a dead Pi, the primary removes the AOH hub device from the account (Task 1), and each phone frees its registration with "Forget" on the removed hub (Task 31). The zone is deleted when the AOH's hub device is gone from the account (it read `removed/` and left, or the primary removed it), or 30 days after removal, or at once when the owner chooses "It is gone for good" in Desktop.
4. Drop the AOH from `aoh.json`: pruning stops waiting for its `applied_seq` (Task 16); with no peer left, drop the `handback_log` triggers (Task 13) and empty `handback_log`, `handback_applied` and `handback_row_order`.

**On the AOH.** A `not_permitted` or a missing zone alone never wipes anything. The AOH enters `removed_suspected`: no gated phase, keys, grants and `aoh.json` kept, the reason in `hub status` and the heartbeat (Task 26), a retry every tick; when the zone and its membership answer again (a relay ACL glitch, a false `not_permitted`) it returns to standby. It wipes only on a `removed/<aoh>` record whose signature verifies against the pinned key and whose `workspace_link_id` matches, or when the owner runs `watchtower aoh unlink` on the AOH itself. The wipe: unlink its phones with main's `hub unlink` (frees their registrations), revoke its grants through main's revoke path, remove its own hub device from the relay (frees the slot), erase the workspace key ring, the DPoP key and `aoh.json`, and report "This host was removed from the workspace". Each step on either side is recorded in `aoh.json` (`unlinking: <step>`) and is idempotent.

**Files:** Create `cmd/aoh_unlink.go`, `internal/aoh/link/{unlink.go,removal.go}` and tests; modify `internal/aoh/link/link.go` (pin the primary's key in `aoh.json`), `internal/aoh/host/host.go` (`removed_suspected` and the wipe), and `internal/aoh/journal/triggers.go` (drop the triggers).

**Depends on:** Task 1, Task 10, Task 11, Task 13, Task 16, Task 34.

**Failure cases.**
- The Pi dead forever: no answer to the hand-back; the lease is taken at TTL; the primary removes its hub device and the zone goes after that. Test `TestAOHUnlinkDeadHostTakesByExpiry` (also: prune stops waiting, the AOH's slot is free).
- Unlink while the AOH holds the lease and is alive: its tail is applied before removal, no row lost. Test `TestAOHUnlinkWhileHoldingHandsBackFirst`.
- The relay down: the unlink waits in "Removing…"; nothing local is dropped before the lease is the primary's. Test `TestAOHUnlinkWaitsForRelay`.
- A crash mid-unlink on either side: resumed from the recorded step. Tests `TestAOHUnlinkResumesAfterCrash`, `TestAOHWipeResumesAfterCrash`.
- A false `not_permitted` (relay bug, wrong ACL row): `removed_suspected`, nothing erased, standby when access returns. Test `TestAOHFalseNotPermittedKeepsKeys`.
- A relay ACL glitch that hides the zone for a while: the same. Test `TestAOHZoneMissingGlitchRecovers`.
- A forged or foreign `removed/` record (bad signature, other `workspace_link_id`): ignored, logged without content. Test `TestAOHForgedRemovalIgnored`.
- The removed AOH comes back after the zone is deleted: `removed_suspected` until the owner runs `aoh unlink` on it (the guide says so); it writes nothing. Test `TestAOHRemovedAfterZoneGoneWaitsForOwner`.
- The removed AOH comes back while `removed/` is readable: it wipes and frees its slot and its phones' registrations. Test `TestAOHRemovedHostStopsAndErasesKeys`.
- A link right after an unlink: a new `workspace_link_id` and a new zone; nothing of the old one is read.

**Writers and races.** Only the primary writes `removed/`, changes host membership and deletes the zone; during step 1 the lease rules decide who writes. The AOH's wipe has one writer, the AOH. The hub device removal for one AOH can come from the AOH and from the primary; it is idempotent.

- [ ] **Step 1:** Write the failing tests named above, plus `TestAOHPruneWithoutPeerDropsAll` (also in Task 16) and `TestFILES01_AOHUnlinkLogsNoKeys`.
- [ ] **Step 2:** Implement. Run `go test ./internal/aoh/... && go test ./cmd -run TestAOHUnlink` and `make lint-diff`. **Guards:** `TestPurge01_*` (the AOH's revoke runs main's path), `go test ./internal/hub/...` (phone unlink unchanged).
- [ ] **Step 3:** Commit.

## Self-review against the spec

- **Coverage.** Every §11a phase-1 row maps to a task and a test:
  - holder-only: Tasks 12 and 11;
  - fencing: Task 11;
  - no gap or duplicate: Tasks 16 and 33;
  - idempotent apply: Task 14;
  - seed: Task 17;
  - private and workbench: Tasks 8 and 13;
  - AUTO-10 and AUTO-08: Task 21;
  - one workspace: Tasks 28 and 31;
  - per-host grants: Task 24;
  - briefing never silent: Tasks 25 and 26;
  - echo, allow-list and canary: Tasks 8, 13 and 14;
  - clocks: Tasks 11 and 14;
  - handover: Task 16;
  - effects: Task 20;
  - relay down: Task 12;
  - accounts and cursors: Tasks 15 and 8;
  - purge: Task 19;
  - reseed: Task 17;
  - refresh routing (Pi): Task 28;
  - PKCE, Google DPoP, Quick Connections on the AOH: Task 24;
  - keys for later members and rotation: Task 34;
  - removing an AOH: Task 35;
  - `peer` records cleaned per prefix: Tasks 3 and 16.

  Every §10 phase-1 row is covered as well:
  - mid-run stop: Task 16 sim;
  - mid-ship: Task 13;
  - mid-apply: Task 14;
  - lease race: Task 11;
  - lost renewal answer: Task 11;
  - `needs_relay`: Tasks 11 and 26;
  - BGAI paused: Task 26;
  - LLM refusals: Tasks 25 and 26;
  - OAuth revoked: Task 24 (`TestAOHRevokedGrantAsksToSignInAgain`, `TestAOHRevokedGrantOnAOHKeepsMacGrant`);
  - AOH removed or dead forever: Task 35;
  - key rotation while the AOH sleeps: Task 34;
  - action at a host that lost the lease: Task 18;
  - overlay across a lease move: Task 28;
  - private flip: Task 23;
  - format mismatch: Task 16.

  The §10 rows of the hosted option are out of scope. §13 p. 2 (`ssh/…`) is Phase 2, and p. 4 is dropped by P3 (a).
- **Phase 2 items not here:** the hosted option's wake route (`last_writer: aoh` gets only the Kit routing value), `aoh tunnel` and `aoh ssh`.
- **Guards:**
  - FEAT-01 and BGAI-01: Task 12.
  - AUTO-10 and AUTO-08: Task 21 (amendments approved, ask #2445).
  - AUTO-06: Task 20.
  - BGAI-02: Tasks 11, 18 and 26.
  - PURGE: Tasks 7 and 19.
  - SRCDEL: Task 14.
  - MEETPRIV: Tasks 13 and 23.
  - MEM-02: Task 23.
  - LIVE01: Tasks 8 and 18.
  - LLMTRANSPORT: Task 25.
  - FILES-01: every new package.
  - Schema goldens: Task 7.
  - `DesktopNeverOpensTheSidecarTests`: Task 29.
  - `TowerWordGuardTests`: Task 31.
- **Type consistency:**
  - `FinalSeq` and `applied_seq` are per writer host everywhere (spec §6.3 "Layout").
  - `lease.HeldNow()` is used by Tasks 12, 13 and 18.
  - `host.Host` is used by Tasks 18, 20 and 26.
  - `peer.JournalName` is used by Tasks 13 and 19.
