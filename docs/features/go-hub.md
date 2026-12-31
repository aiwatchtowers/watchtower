# Go hub (phase 1 core on the relay, phase 2 headless hosts, phase 3 the Mac, phase 4 pushes and measurements)

The phone hub rewritten in Go and run by the daemon: it links phones, applies their actions in order, publishes the
slices on change and starts, types into and stops workbench sessions through `watchtower session-host`. In phase 1 it
runs **only** in a separate `hubtest-*` test workspace behind environment variables. Phase 2 runs it live on headless
hosts — Linux and a Mac without the app ("Phase 2 — headless hosts" below). Phase 3 moves the Mac onto it ("Phase 3 —
the Mac on the Go hub" below) and deletes the Swift hub that lived in the Desktop: since go hub plan 3 Task 24 the Go
hub is the only hub. Phase 4 adds pushes over the relay, the Desktop's Relay indicators and hub-side latency samples
("Phase 4 — pushes, indicators, measurements" below). The phone-facing map of all of it is
[mobile-companion.md](mobile-companion.md).

- Spec: [`docs/superpowers/specs/2026-10-31-go-hub-design.md`](../superpowers/specs/2026-10-31-go-hub-design.md)
  (approved, ask #819). Phone ↔ hub protocol:
  [`docs/superpowers/specs/2026-10-31-hub-phone-protocol-design.md`](../superpowers/specs/2026-10-31-hub-phone-protocol-design.md)
  (approved, ask #834).
- Plans: phase 1 [1a](../superpowers/plans/2026-10-31-go-hub-phase-1.md) and
  [1b](../superpowers/plans/2026-10-31-go-hub-phase-1b.md); phase 2 — headless hosts
  ([`2026-10-31-go-hub-phase-2.md`](../superpowers/plans/2026-10-31-go-hub-phase-2.md), approved ask #838); phase 3 —
  the Mac on the Go hub ([`2026-10-31-go-hub-phase-3.md`](../superpowers/plans/2026-10-31-go-hub-phase-3.md), approved
  ask #856); phase 4 — pushes and measurements ([`2026-10-31-go-hub-phase-4.md`](../superpowers/plans/2026-10-31-go-hub-phase-4.md);
  owner decisions ask #864, review asks #866/#872/#875/#877, answers #966/#968/#970).
- Board: umbrella #1284, phase 1 #1285.

## Architecture

One runtime (`internal/hub`, `Run`) inside the daemon joins these packages:

| Package | What it is |
|---|---|
| `internal/hub/secure` | The one sealing choke point: envelopes (X25519/Ed25519/HKDF/ChaCha20-Poly1305/HPKE, the Swift `SecureTransport`'s twin), wire record names, keyboxes, asset encryption, the four-digit SAS. Everything that leaves the hub is a `secure.Record` from the `Sealer`; the transports refuse anything else. Pinned by the shared Kit E2E vectors (`make e2e-vectors`). |
| `internal/hub/state` | The sidecar `hubstate.db` (own goose migrations, below), the hub lock `hub.lock`, the stored rows (devices, ledger, control queue, held actions, zone tokens, slice hashes, milestones, recording jobs). |
| `internal/hub/identity` | The hub's keys (`hub_sig`, `hub_kx`, wrap key) in a 0600 file `<hub dir>/identity.key` in phase 1; the keyring (epochs, `K_data`/`K_alert`, the per-phone relay keys), wiped when the hub stops. |
| `internal/hub/transport` | The `Transport` seam (`Write`/`Changes`/`Delete`, `Expect` preconditions, zones), `relay` — the hosted relay client (the relay's Go client and generated proto vendored by `make relay-go`, pinned in `transport/relay/VERSION`, at relay `d573502` (carries `delete_account`, local changes put back after the re-pin); local changes not in the relay repository sit on the copy and must be put back after a re-pin, which overwrites them: `Conn.Connected` in `client/ws.go`, the non-200-without-an-error rule of `post` in `client/client.go` with its two tests (#1872), `Error.RelayNowMs` filled by `errorOf` in `client/client.go` (read by `relay/errors.go`, so a re-pin without it fails to compile), and the fake-clock timing tests in `client/client_test.go` — `diff` the copy against the relay checkout of the old pin before re-pinning) — `memfake`, the in-memory relay/CloudKit stand-in for tests, and `cloudkit` (phase 3) — the client of `WatchtowerCloudBridge.app` over `<hub dir>/bridge.sock` (`bridge.proto`/`bridgepb`, frames pinned by `testdata/frames.json` for the Swift bridge; runtime zone names mapped onto `DataZone-<hub_id>`/`RelayZone-<hub_id>`, every phone on the one shared mailbox `relay/<relay id>/*`; the bridge's generation in `<hub dir>/bridge.generation` so a lost `bridge.db` resets cursors and refuses old tags), its `Supervisor` and the `bridgefake` test bridge. |
| `internal/hub/link` | Linking: link codes, the pair zone hello, the awaiting keybox, the SAS confirmation (`Confirm(device, code, ok)`), grants (`typing`, `permissions`, `start_sessions`), unlink and the revoke hook; a linked phone's `device` record naming its relay id with the `relay_auth` key's proof (`VerifyRelayIDProof`, relay client Phase 3b Task 23) sets `devices.relay_device_id`, takes the id (with its admission stamp and any relay lapse) off any other row (ask #1005; a hello's unproven id is stored only when no other row holds it), clears the phone's own admission stamp, and `OnRelayIDNamed` makes the runtime run the link upkeep (`set_hub_readers`) and read the account state at once. |
| `internal/hub/actions` | The processor (ordered actions per phone by `action_seq`: hold ahead of a gap, one `resend_from` per gap (asked again once the ask is 10 minutes old and another action is read ahead of it, #1498), `skip_to`, the exactly-once ledger, `received`/final echoes, the legacy unordered path, controls, and the phone's `device-<id>` record through `link.Center.ApplyDeviceRecord`, on CloudKit's shared `RelayZone` and, since G1, in its relay mailbox with no creator check, see `relay-client.md`) and the dispatcher; the hosted relay keeps one mailbox per phone, read drain-then-read per phone as in phase 1 (a zone event reads only the mailbox it names, see Phase 4 → Relay ops per action), while the shared `RelayZone` (`actions/shared.go`) is read once per pass with every record routed to the phone its envelope's sender names (every linked phone with or without a relay id; a name naming another device than its sender is dropped as `sender_mismatch`; the hub's own records go to the phone whose key opens them; `control_queue` keyed `<zone>@<device>`, moved when a phone's mailbox changes shape; a failed phone's records wait for the next pass with the zone token held back; only a record whose own content fails is struck, and it is passed over after `MaxRecordStrikes` = 3 failures over at least `StrikeWindow` = 10 min — a store or transport error never strikes); `actions/handlers` holds every action handler (asks, board, session start/stop, session input and Interrupt, permission answers, chat/report requests, recording uploads). |
| `internal/hub/slices` | The publisher (hash per record, debounced saves with a 60 s full diff — on the relay the debounce (150 ms, at most 1 s) is the urgent kinds' (`UrgentKinds`) only: the others are collected for a fixed 1 s from the first one marked and their changed records go out in one Save (`batch.go`), after the heartbeat, the urgent kinds and the nudged ones, at most 768 KiB each so a batch is one relay request; hashes, outcomes, retries and deletes stay per kind, a refusal that depends on what was sent (not cycle-wide, or `hub_quota`) falls back to one Save per kind in the same cycle, a kind whose last Save (its own, or a batch with it) failed with `ErrUnavailable` or `hub_quota` goes on its own after the batch until it is saved, nudged again or not (a failing heartbeat too; the urgent kinds keep their place), the longest-failed first (`Publisher.alone`), so one kind whose content always fails starves no other, records sealed under an epoch retired meanwhile are not sent, and a newly linked phone's first cycle and CloudKit are not batched; only the kinds an applied phone action nudges (`PublishNow`) skip the debounce; one that arrives while a cycle runs is taken between its kinds and saved next, not after the cycle; they are still held by the transport spacing and by a failed save's retry (the backoff, or the relay's `retry_after_s` after RATE_LIMITED, capped at `RetryRateLimitedMax` 60 s); a held kind keeps its time across the periodic full diff and Resume's full diff, which cover only the kinds not held, except that a Resume after a transport switch drops the retries (and backoffs) of the old transport, spacing holds kept; one kind's failed save does not stop the cycle (#1761): the later kinds still go and only the failed one is retried, on its own backoff (1 s doubling to 10 s, to 5 min for `record_too_large`/`unsupported_version`), while a transport- or zone-wide refusal (`unavailable`, `hub_quota`, `rate_limited`, `forbidden`, `not_vouched`, `unsupported_version`, `entitlement_inactive`; a save, a delete or a save of alert signals whose every record is refused `unavailable` in its outcome counts as such, and the failure line names the first record refused, while a write with any record done or refused for another reason skips the refused records and goes on, so a batch is judged over all its kinds' records: one refused whole ends the cycle and its kinds go on their own from then on, one that took any record leaves the refused ones as their kinds' skips, #3866), ctx, a pause and an epoch rotation still end the cycle (on the relay `hub_quota` does not, except in a newly linked phone's first cycle: a kind that does not fit must not hold back the others; there a refused kind's backoff doubles up to `RetryQuotaMax` 60 s, not 10 s, except an urgent kind's and the heartbeat's) (the kinds it never tried back off by the stopping failure's class, by the plain backoff after an epoch rotation, not at all after a pause); `last_publish_at` moves unless the cycle tried kinds and finished none —, the 900 KB guard, heartbeat), the change watch (`data_version` poll: 250 ms while a phone was in touch within the last 10 min (`ActiveWindow`), else 1 s; nudges from handlers and the session-state lane) and `slices/sources`, one source per slice kind. |
| `internal/hub/alerts` (phase 4) | The pusher: work alerts to the paying phones over the relay's `send_alert`, at most once per (alert key, phone), with the `alert_pushes` ledger (below). |
| `internal/hub/measure` (phase 4) | `Recorder`: content-free latency samples (read → applied → slice handled) into `latency_samples`. |
| `internal/hub/platform` | Darwin/Linux specifics: the owner-away signal, keeping the machine awake, and `PeerUID` (the unix-socket peer check of the control socket and the bridge client). |
| `WatchtowerDesktop/Sources/CloudBridgeCore` + `WatchtowerCloudBridge` (phase 3) | `WatchtowerCloudBridge.app`, the signed `LSUIElement` helper at `Watchtower.app/Contents/Helpers/` (bundle id `com.watchtower.desktop.cloudbridge`, its own provisioning profile `WATCHTOWER_BRIDGE_PROFILE` — required by a release build, left out with a warning otherwise — checked by `scripts/check-bridge-signing.sh`): serves `--socket <hub dir>/bridge.sock` (0600, peer uid checked, Hello first, the hub's two zones only, assets read from `<hub dir>/assets` and downloads written under `<hub dir>/downloads` only, a refused frame answered `bad_request` and the connection closed, a late answer to a closed connection dropped), hand-coded frames (`BridgeFrames.swift`, pinned by `frames.json`), `BridgeTagMap` in `<hub dir>/cloudkit/bridge.db` (change tag → `tag_seq`, server change token → cursor, the `generation` minted with the file; another generation's cursor or tag is `token_expired`), the private database through the `BridgeDatabase` seam: conditional saves as `.ifServerRecordUnchanged` with the last known system fields (a conflict carries the server copy), conditional deletes checked against one read of the batch (not atomic — the hub deletes conditionally only write-once records and its own echoes), change feeds without assets (a relay record's name is its `asset_id`; `Download` fetches the asset) and failed whole when one record fails; the share code moved from the Swift hub's `ShareService` (`CloudKitZoneShares`, which `CloudKitShareService` wraps until the Swift hub goes; `EnsureShares` creates the zones first); silent pushes → `Event{pull_now}` through its own database subscription `watchtower-bridge-db-<hub_id>` (the phone's `ask-alert-<hub_id>` is never touched); exit after 10 minutes without the daemon. It links `WatchtowerSync` and GRDB only and references no sealing, opening or key type nor an entry point that reaches one (`CloudBridgeTests.testBridgeNeverOpensEnvelopes`). |
| `internal/hub/hubtest` | Test-only: the Go phone emulator (`Phone`) and its hosted-relay store. Never imported by production code. |
| `internal/sessionstart` | Sessions created in Go: `Begin`/`Finish`/`Start`, placement (folder or own worktree), `Launch` (the Swift `TerminalLaunch` twin) and `Port`, the hub's `handlers.SessionPort` over `session-host`. |
| `internal/sessionhost` | `watchtower session-host`, protocol v2 (below). |
| `internal/sessionstate` | The session state resolver shared by the hub's handlers and sources (`Resolve`, `IsIdle(row, state)`, `IsWorking`, `NeedsApproval`, `HooksReported`), pinned to the Swift `SessionControl` by fixtures. |
| `internal/askanswer` (2026-11-18, Watchman phase 2 Task 4) | The one answer path of owner asks and permission requests, moved out of the hub's handlers (spec `2026-11-16-watchman-design` D17): `Answerer.Answer` (the guarded `status = 'open'` compare-and-set, the caller's `Also` writes in the same transaction, then the line typed through `SessionPort` under PROJ-12's gates, held while the session cannot take it), `ClosePermission` (the `status = 'pending'` CAS with `decided_by`; `ByWatchman` = `watchman`) and `DeliverLine`. The hub's request parsing, scope checks, refusals and phone texts stay in its handlers, and its phone behaviour is unchanged. Two instances, never shared: the hub's (held lines in `hub_meta`, `HeldMetaKey`) and Watchman's twin worker's in the daemon (its own `HeldKey`, held lines in `<workspace>/watchman_held_asks.json`); a double answer is prevented by the CAS, not by a shared instance. |

Seams: `transport.Transport` (relay in production, memfake in tests), `handlers.SessionPort` (the real
`sessionstart.Port`, or a refusing port — below), `slices.Source`, and the `Options` test seams in `internal/hub/hub.go`.

## The dev flag and the test workspace

The daemon (`runSyncDaemon` → `startGoHub` in `cmd/sync.go`) starts the hub only when `hub.FromEnv` accepts all of:

| Variable | Meaning |
|---|---|
| `WATCHTOWER_HUB_DIR` | Absolute hub state dir (sidecar, lock, control socket `hub.sock`, status file, `recordings/`). Refused when relative or inside the Swift hub's `<AppSupportDir>/MobileHub` (symlinks resolved). Every `watchtower hub …` verb needs it too; phase 1 has no default. |
| `WATCHTOWER_HUB_TEST_WORKSPACE` | Must equal the daemon's active workspace and start with `hubtest-`; anything else is `not_test_workspace` and the hub stays off. |
| `WATCHTOWER_RELAY_ORIGIN` | The relay origin (`http(s)://host[:port]`), e.g. the local stand from `make relay-interop`. |
| `WATCHTOWER_SESSION_HOST_SOCKET` | The session host the hub may use. Unset: the hub has no session host and every session action is refused (below). Phase 1 never reaches the Desktop's host on its own. |

How to run it: create a workspace named `hubtest-<name>` with its own config and database (never the live one), point
the four variables at a temp dir, the local relay stand and a test `session-host` socket, run `watchtower sync --daemon`
for that workspace, then `watchtower hub enable` and `watchtower hub pair --stream`. The interop run
(`make relay-interop RELAY=<relay checkout>`, `internal/hub/interop_test.go`) does exactly this with the Go phone
emulator: `wrangler dev` from `<relay>/worker` in its own process group, App Attest off, a hub per test on a temp
`hubtest-*` dir.

## CLI

`watchtower hub …` (`cmd/hub.go`, `cmd/hub_link.go`, `cmd/hub_recording.go`). One write rule: with the hub lock free
the CLI writes the sidecar itself; while a hub holds it the write goes over `<dir>/hub.sock` to that hub (peer uid
checked), so the sidecar never has two writers. Refusals print classes only.

| Verb | `--json` keys (pinned) |
|---|---|
| `hub status` | `state` (`off`, `starting`, `running`, `paused`), `reason` (`disabled`, `policy_off`, `locked`, `not_test_workspace`, `sidecar_unreadable`, `not_admitted`, `relay_unreachable`, `start_failed`; phase 2: `desktop_host`, `no_relay_origin`, `run_dir_unusable`, `needs_relay`, `not_vouched`, `vouch_revoked`; phase 3: `no_icloud` with `paused` on a CloudKit desktop host), `hub_id`, `relay_device_id`, `transport`, `impl`, `dir`, `phones`, `host` (`desktop`/`headless`), `mode` (`test`/`live`, empty = off), `recordings` (`on`/`off`); phase 3: `adoption` (`none`, `in_progress`, `failed`, `done`), `bridge` (`running`, `restarting`, `unavailable`; "" off a desktop host), `identity` (`keychain`/`file`, "" = not known), `switched_at` (RFC 3339, "" = never), `switched_by` (a device id or `entitlement_expired`), `off_delete` {`state` (`ok`/`pending`/`failed` while the owner's switch is off, "" while on: the owner's off deletes the records the hub published, as POLICY-03's wipe, through the running transports before the hub stops, then retried while off from 1 min doubling to 1 h while records stay; it removes the staged assets (`<hub dir>/assets` and the `slice_assets` descriptors an adoption brought, also on an iCloud account change; a plain stop keeps them); and it unlinks every phone, as the Swift hub's off did (owner, ask #956): `supervisor.unlinkForOff` runs `hub unlink`'s offline path for each linked phone (row and grants gone, keybox read revoked, epoch rotated) and refuses each waiting one, at every reconcile while the switch is written off (`0`; read again under the lock `hub enable` also takes; one phone failing does not stop the rest), so turning on again needs a fresh pairing; the hub's identity key stays, as the Swift hub's Keychain identity did. The policy's off never unlinks), `at` (last try, RFC 3339)}, `transcriber` (a Desktop heartbeat ever arrived: recordings can go on), `cloudkit` {`account` (bridge account state, "" = not read), `throttled_since` (RFC 3339, "" = not throttled), `signed` (a desktop host's build has the bridge and its entitlement)}, `kept_recordings` (absent at 0), `name` (the name phones show: `hub name`'s value, else the short host name; Settings → Mobile's Mac name row); phase 4: `relay` (below), `paying_phones`, `mailbox_full_phones`, `apns_failures` (#2837: device id to {`reason`, `at`}, only phones APNs refuses; `{}` off the relay, null = unknown, like `paying_phones`; dropped by `ReadStatus` when the writing process is dead) |
| `hub phones` | `device_id`, `name`, `scope`, `linked_at`, `typing_allowed`, `typing_requested`, `permissions_allowed`, `permissions_requested`, `start_sessions_allowed`, `start_sessions_granted`, `ordered`, `last_applied_action_seq`, `transport`, `model`, `app_version`, `last_contact_at` (RFC 3339; each omitted when unknown) and `work_alerts_off` (always present) (#2865); phase 4: `paying` (true, false, or null unless the hub runs on the relay and knows the account state), `undelivered` (this Mac's side: held actions plus 1 for an open gap), `mailbox_full`, `alerts` ("" or the last outcome class of 7 days); #2837: `apns_failure` and `apns_failure_at` ("" = none, also when `apns_failures` is unknown; null only when the status file read failed), `notifications_off` (the phone's iOS permission is denied; a plain bool, never null, false when unknown) — `undelivered`, `mailbox_full`, `alerts`, `apns_failure` and `apns_failure_at` are null when the read behind them failed (a stderr warning; the phones are still listed) |
| `hub diagnostics [--days 1..7]` (phase 4, `cmd/hub_diagnostics.go`; reads the sidecar through `state.OpenReadOnly`, no hub needed; no sidecar = no rows) | `window_days`, `rows` [{`step` (`read_applied`, `applied_saved`, `read_saved`, `event_read`, `nudge_saved`), `transport` (`cloudkit`, `relay`), `kind` (additive, #1992: '' = the all-kinds row, listed first for each step and transport, then one row per action kind), `p50_ms`, `p90_ms`, `samples`}] (nearest rank), `push_overflow_expired` |
| `hub unlink <device>` | `device_id`, `unlinked` |
| `hub allow <device> typing\|permissions\|start_sessions [--revoke]` | `device_id`, `grant`, `allowed` |
| `hub name <name>` | `name` |
| `hub enable` / `hub disable` | `enabled` |
| `hub pair [--stream]` | JSON lines: `{event: qr, url, expires_at}`, `{event: waiting}`, `{event: sas, device_id, name, code, moves_to_relay, request, typing_requested, grants, linked_before}` (#3547: `grants` and `linked_before`, see "Grants chosen before Link" below; #2191: `moves_to_relay` always present; `request` names the waiting request), `{event: linked, device_id}`, `{event: refused, reason}`; the owner's `{confirm: true\|false, code?, moves_to_relay?, request?, grants?}` on stdin (a line without `confirm`, or not JSON, is a no, `readPairConfirm`; the contract is in "`hub pair --json --stream` and a replaced request" below) |
| `hub desktop heartbeat` (darwin only) | `desktop_at` (the socket op's answer also carries `phone_contact_at`, RFC 3339, when a hub runs and a phone was ever in touch: this run's last admitted phone contact (an action past the gates, or a linked phone's device record at its `seen_at`, never later than now; a refused action or an unlink is none), else `hub_meta.phone_contact_at` stored each daemon cycle — Desktop's keep-awake input, Task 23) |
| `hub recordings on\|off` (owner; `on` refused "this host has no transcriber" before any Desktop heartbeat — with `--json` the refusal is exit 0 with `stored: false` and `error: no_transcriber`) | `recordings`, `stored`, `error` (refusals only) |
| `hub recording claim --upload <id>` (a failed job claims again for the owner's Retry; `done` and `hub_moved` never) | `upload_id`, `audio_path`, `status` |
| `hub recording list` (read only; refused under an agent marker) | `ready` (false: no queue to read yet) and `jobs`, each `upload_id`, `status`, `phase`, `percent`, `audio_path`, `event_id`, `started_at`, `error_class` |
| `hub recording finish --upload <id> [--transcript N] [--error <class>]` | `upload_id`, `status`, `transcript_id` |
| `hub recording discard --upload <id>` (owner; phase 3 Task 23: a `failed` job only, else `job_state`; checks the status and deletes the row in one write transaction, then removes `<recordings>/<upload_id>.m4a` (a claim that came first wins), through the running hub's `recording_discard` op so the phone's `recording_job` slice drops it) | `upload_id`, `discarded` |
| `hub recording progress --upload <id> --phase transcribing\|diarizing\|summarizing [--percent N]` (tests and the lock-free path; Desktop uses the socket op) | `upload_id`, `status`, `phase`, `percent` |
| `service install\|uninstall\|status` (phase 2, `cmd/service.go`; install/uninstall are owner verbs) | `manager`, `installed`, `running`, `linger` (null on darwin or without `loginctl`) |

`watchtower workbench session start --workbench N [--target T] [--agent claude|codex|opencode|copilot] [--place folder|worktree|auto]
[--title T] [--automation-run R] [--brief-stdin] --json` answers at once (instant start, `session_id`, `state`,
`folder_path`, `worktree_branch`) and a detached hidden `workbench session finish` places and launches the row in
`session-host`. The first prompt comes on stdin only (`--brief-stdin`) and reaches the finish over an inherited pipe. A
missing agent binary answers exit 3 with `{"error":"agent_not_found","agent":"…"}` and writes no row. The finish holds
the workbench's placement lock (`<workspace>/workbench-<id>.place.lock`, `sessionstart.PlacementLockPath`; the
Desktop's own launch path takes the same flock) from the place decision until the run is in the host, at most 60 s
(then the row fails with "another start of this workbench is still placing"). It writes the owner's line about the
place on the row (`terminal_sessions.start_notice`, migration 00184), fails a row it could not move into its worktree
with `Could not move the session into its worktree: …` instead of deleting it, and watches the launch 3 s for an
exit 127 (`<agent> was not found`). The Desktop's reasons are pinned by `internal/sessionstart/testdata/desktop_contract.json`.
The finish's budget is `sessionstart.FinishBudget` (3 min), shared with the phone's early start
([Early session start](#early-session-start-4097)), which reports a missing binary the same way: refused before the row
when the hub can detect it (the agents with `harness.Caps.LaunchViaCLI`), while an exit 127 after the answer is only
on the row.
**Migration numbers (merges of main, 2026-11-09 and 2026-11-10).** The branch's `start_notice` and `upload_id`
migrations were first numbered 00169/00170, then 00179/00180; main took both pairs (`llm_call_attempts`/
`daily_digest_attempt`, then `review_overview_parts`/`review_reviewer_threads`), so they are now 00184/00185. A dev
database that ran a branch build with an old pair recorded that pair under the branch's names, so main's migrations
of those numbers are skipped and 00184 fails with "duplicate column". Repair (on a backup copy, then reopen with a
current build; a fresh database works too): `ALTER TABLE terminal_sessions DROP COLUMN start_notice; ALTER TABLE
pending_transcripts DROP COLUMN upload_id;` then `DELETE FROM goose_db_version WHERE version_id IN (169, 170);` for
a database from the first branch build, or `IN (179, 180)` for one from the second. No release tag ever shipped the
old numbers.
`workbench session stop --session N` is the host's Stop request (`session_id`, `stopped`). Both refuse another workbench
inside an agent's terminal session.

## Sidecar ownership and migrations

`<hub dir>/hubstate.db` belongs to the hub process holding `hub.lock` (the CLI only while it holds the lock itself). It
is never `watchtower.db`: the hub reads the workspace database through its own read-only handle and writes it only
through the handlers' guarded writes. Migrations (`internal/hub/state/migrations`, goose, applied on open):

- `00001_swift_baseline` — the Swift hub's `hubstate.db` as it is today (every statement `IF NOT EXISTS`, so an adopted
  Swift sidecar opens; adoption itself is phase 3).
- `00002_go_hub` — ordered actions per device (`last_applied_action_seq`, `ordered`, `relay_device_id`,
  `resend_requested_from`), `control_queue`, `held_actions`, `zone_tokens`.
- `00003_pending_relay_id` — the relay device id a hello names, on the waiting request.
- `00004_epoch_ack` — `devices.acked_epoch`.
- `00005_recording_jobs` — the phone-recording job queue Desktop claims and finishes.
- `00006_held_uploads` — held recording uploads (ids, first hold, outcome class), so the 7-day expiry and the
  switch-off failure survive a restart.
- `00007_relay_admission` — `devices.relay_admitted_at` (REAL, NULL until the relay lists the phone holding the hub in
  a slot; a re-link clears it).
- `00008_desktop_recordings` — `recording_jobs.phase` (`transcribing|diarizing|summarizing`) and `percent` (0–100,
  transcribing only) of a claimed job, as Desktop reports them; no file name.
- `00009_recording_origin` — `recording_jobs.event_id` (the calendar event the phone recorded for, an opaque id) and
  `started_at` (REAL), so Desktop links the transcript and rebuilds the phone's title (phase 3 Task 17); never the
  upload's `title_hint` (content).
- `00010_switch_epochs` — `hub_epochs.reason` (`age`, `cap`, `unlink`, `manual`, `transport_switch`) and
  `retire_after`; `devices.relay_lapsed_at`, `relay_skip_before`, `relay_skip_seq` (a lapsed phone's pre-lapse relay
  actions are never applied later, sim rule 16).
- `00011_latency_samples` (phase 4) — `latency_samples(at, transport, step, ms)` and its `at` index: a time, two
  enums and a duration, no id or kind.
- `00012_alert_pushes` (phase 4) — `alert_pushes(alert_key, device_id, outcome, reason, attempts, first_at,
  settled_at)`, primary key (alert key, device): ids, counters, timestamps and classes only.
- `00013_alert_pushes_settled_index` (phase 4) — index on `alert_pushes.settled_at` for the status reads.
- `00015_resend_requested_at` — `devices.resend_requested_at` (REAL, NULL when not known; a re-link clears it): when the
  gap was last asked, so an ask lost for good is asked again (#1498).
- `00018_latency_steps` (live link R7, #1992) — `latency_samples` rebuilt in one transaction: `step` gains
  `event_read` and `nudge_saved`, and a `kind` column (`TEXT NOT NULL DEFAULT ''`, the action's kind name such as
  `board_target_create`; '' for `event_read` and for older rows) — still no id and no content.
- `00019_late_echoes` (#2573) — `late_echoes(id AUTOINCREMENT, record_name, linked_at, echo)`: a held phone line's
  later echo, owed in the transaction that removes its `held_session_lines` row (or stores its new reason) and removed
  once the processor decided it (or refused it for good, `ErrNotDecided`; `ErrNoMailbox` keeps it). One per record
  and link (a newer echo replaces it); written only between `StartRunning` and `StopRunning`, a failed write retried
  on `DeliverHeld` passes after a 1 s–5 min backoff. `echo` is a `SealLocal` blob of the action's identity and outcome.
- `00020_running_actions` (#2572) — `running_actions(record_name, linked_at, device_id, action_id, kind, entity_id,
  action_seq, created_at)`, primary key (record name, link): a phone action running past its handler's deadline,
  its identity only (no params, no result), until its late echo is written.
- `00021_device_facts` (#2865) — `devices.model`, `devices.app_version`, `devices.last_contact_at` (REAL, NULL = never) and
  `pending_devices.app_version`. Model and version are written at link (the pending row carries the hello's) and
  refreshed by the phone's device record (an empty value keeps the stored one); `Store.SavePhoneContacts(hubWide,
  devices)` writes each phone's `last_contact_at` (never moving it back) with `hub_meta`'s hub-wide contact each daemon
  cycle, and `Config.Contact(device, at)` feeds it. A re-link keeps the phone's stored grants unless the confirm carries `grants` ("Grants chosen before Link" below).
- `00022_device_notifications_off` (#2837) — `devices.notifications_off INTEGER NOT NULL DEFAULT 0`, written only from the
  phone's `device` record.
- `00023_running_actions_session` (#3675) — nullable `running_actions.session_id`: the session an action still running
  has started (`watchman_start`; an early `session_start` too), still never its params.
- `00024_latency_taken_steps` (#3950) — `latency_samples` also takes the steps `taken_started` and `started_text` with the
  transport `mac`: a message the Mac took from a phone for a Watchman chat, up to the first text of its reply.
- `00025_early_starts` (#4097) — `early_starts(session_id PRIMARY KEY, started_at)`: early phone starts not yet settled
  ([Early session start](#early-session-start-4097)).

New columns hold ids, counters, timestamps and error classes only, except 00021's `devices.model`, `devices.app_version` and `pending_devices.app_version`: unsealed TEXT device labels the phone's hello and record carry (payload content stays sealed). The only plaintext the
sidecar keeps is today's: `held_session_lines.line` (a phone line held behind the owner's draft) and the Swift
baseline's own columns, checked by the canary test.

## `session-host` protocol v2

The host (`internal/sessionhost`) answers v1 and v2 hellos; a v2 client refuses a v1 host and never replaces it. v2 adds
operations that never bind the connection to a session, so the hub never takes a run over from the app's window:
`List`, `InputTo` (bytes into one run and launch — the phone's Interrupt Esc, the Desktop pane's terminal replies and app input (#1743); never the owner's draft), `Deliver`
(PROJ-12's typed-never-submitted delivery inside the host: bracketed paste, the settle pause, `DeliverCheck` before
the Return, `hold_if_prompt_text` for PROJ-16 lines; outcomes `submitted`, `typed`, `held`, `no_paste_mode`,
`no_session`; the attached client's `DeliveryEvent` `left_typed` names the request `id` and the line's
`ends_in_backslash`, both absent from an older host), `PromptHint` and `Stop` (the exit carries `requested`, so no PROJ-18 cleanup follows). Every launch of a
row gets the next value of a per-row launch counter; `InputTo`, `Deliver` and `Stop` name it. PROJ-12, PROJ-16, PROJ-20
and PROJ-21 list the Go guards (`docs/inventory/workbench.md`).

**Native lines (2026-12-22, #3436; `docs/features/workbench.md`, "Native session delivery").** A v2 host that lists `native_line` in `HelloOK` also takes `DeliverReq.allow_native` and `conversation`: with them a line may go through the agent's own input channel (a registered `RegisterRoute` address, `route_thread` for `codex-run`'s relay) with nothing typed, so a draft does not hold it and no Return is written. A new outcome `unknown` means the channel took the line and did not confirm it: the line is never sent again, the route is off for the run, and every caller (the daemon's deliverer, the hub's answerer, the Desktop) keeps it as "may have arrived", never `no_session` or `typed`. The hub's handlers deliver an ask answer natively and never a phone's typed line, its wrap-up line or a held phone line (`TestPhoneLinesNeverGoNative`); an answered ask whose line is `unknown` carries `owner_asks.line_unknown` (migration `00254`) and the phone gets its record again. One `Deliver` per recipient runs at a time, so a blocked session does not stop the hub's state loop (`TestBlockedAnswerDoesNotStopTheStateLane`). An old host or client leaves the field out and gets today's paste.

## v1 limits (phase 1)

- Relay only: no CloudKit bridge, no adoption of the Swift hub's sidecar or keys, no transport switch, no pushes, no
  terminal pairing UI and no Desktop wiring until phases 2–4. The Swift hub is the live hub.
- Keys live in a 0600 file in the hub dir (the daemon-owned Keychain items are phase 3).
- The hub runs inside `watchtower sync --daemon` only (on a headless host under `watchtower service install`, phase 2).
- Recording jobs are queued for Desktop (`hub recording claim|finish`). The owner's recording switch (`hub_meta`
  `recordings`, default on iff `desktop_seen_at` — the first Desktop heartbeat — is set) is published as the
  heartbeat's `capabilities.recordings`; off answers an upload the final `failed`/`not_supported`, a held upload gets
  `failed`/`expired` 7 days after its first hold, and the upload echo carries `reason` on a failure (protocol §7.7, §9).

## Linux behaviour

Every darwin-only piece on the daemon path and what a Linux host does instead (phase 2, Task 1 audit; each line
checked against the code named).

| Piece | darwin | Linux |
|---|---|---|
| `internal/sessionhost` socket (`DefaultSocket` → `socketDirFor`) | the per-user `confstr(_CS_DARWIN_USER_TEMP_DIR)` folder, never TMPDIR (`/tmp` only when it cannot be read; board #3134, ask #2687; Swift twin `SessionHostPaths.hostSocketPath`, pinned by `testdata/paths.json`); the hub's session port also asks an earlier host on `/tmp`'s or TMPDIR's socket (`sessionstart.Deps.LegacySockets`): a live run there is refused, stopped by Stop/Start fresh and counted live, see `workbench.md` "Earlier hosts" | `/run/user/<uid>` when it is a real folder owned by the uid with mode 0700, else `<data root>/.run` (created 0700, checked and tightened through one `O_NOFOLLOW` descriptor; a symlink, a file, another owner or a socket path too long for `sockaddr_un` → `run_dir_unusable`; a data root that cannot be determined fails before `/run/user` is tried); computed from the uid alone, no `XDG_RUNTIME_DIR`, never `/tmp` |
| `config.AppSupportDir` (`appSupportDirFor`) | `~/Library/Application Support/Watchtower` | `<data root>/.support`; `RecordingsDir`'s default follows (`<data root>/.support/recordings`, where a Linux host keeps none) |
| Hub control socket and bridge client peer check (`platform/peer_darwin.go` / `platform/peer_linux.go`) | `LOCAL_PEERCRED` | `SO_PEERCRED`; a failed read closes the connection before any request (`TestControlSocketClosesWhenPeerCredentialsFail`); other OSes refuse every client (`platform/peer_other.go`) |
| Live hub dir (`hub.DefaultDir`) | `<data root>/.hub` | the same; `.hub` is never a workspace name (`ValidWorkspaceRe`) |
| `internal/policy` (`reader_other.go`) | MDM managed preferences | no reader: no profile, no restriction (POLICY-01) |
| `internal/backupexclude` (`backupexclude_other.go`) | Time Machine exclusion attribute | no-op |
| `internal/auditlog` (`oslog_other.go`) | unified-log line | no unified-log line (READ-02: a no-op off darwin) |
| `internal/ownerconfirm` (`peer_other.go`) | the Desktop confirms owner gestures | no Desktop: every peer is refused, so AGENT-07 confirmation gestures are refused |
| `internal/sessioncleanup` birth time (`birth_other.go`) | the worktree admin dir's birth time | unknown → a worktree not owned by record is kept |
| `internal/workbenchgit` `.worktreeinclude` (`clone_other.go`) | `clonefile` | plain copy |
| `internal/hub/platform` (`away_linux.go`, `awake_linux.go`) | console lock, input idle and display sleep; keep-awake | always away, no keep-awake (`Hold` does nothing) |
| `internal/chat` sandbox (`NewChildSandbox`) | `sandbox-exec` profile | refused ("needs macOS"), so claude.ai mode stays off |
| `internal/daemon` process identity (`procident_other.go`) | `kern.proc.pid` sysctl start time | `ps -o lstart=` under `LC_ALL=C` |
| Phone line or ask answer the session cannot take (`internal/hub/actions/handlers`: `deps.go` `Clipboard`/`DesktopHost`, `session_input.go`, `ask.go`) | a line: copied to the clipboard (pbcopy) while the Desktop heartbeat is fresh, echo `failed(cannot_type)` saying so; an ask answer: saved, `failed(cannot_type)` | no Desktop heartbeat, so no clipboard: `failed(cannot_type)` with `CannotTypeMessage` (an ask answer still saved) |
| `internal/sqlcipher` crypto (`wt_cgo.go`) | CommonCrypto | OpenSSL `libcrypto` (dynamic) |

## Measured cost

An idle hub (one linked phone, a file database, production cadences: 1 s idle `data_version` poll, 5 s state-lane
backstop, 30 s mailbox pass, no writes) used **0.068 % CPU** — 205 ms of CPU over 300 s from `getrusage`, measured for
5 minutes after a 10 s settle (plan 1b Task 10).

## Deviations from the spec

Recorded for the owner; each was a review ruling during phase 1.

1. **The bare probe is applied.** A `probe` action without a `nonce` is applied (its result names the hub); the Swift
   hub failed it `invalid_params`. A phone or a test can check the lane with a bare action (plan 1a Task 10).
2. **Quota and entitlement controls stay queued.** An echo or control the relay refuses for a lapsed entitlement, a
   quota or an outdated protocol waits in `control_queue` and is retried each pass; only a record too large or a
   forbidden mailbox is dropped. The relay sim's rule 7a drops them; the entitlement case is revisited in phase 3
   (sim rule 16).
3. **The Desktop→hub inputs arrive in phase 3.** Since plan 3 Task 5 the control socket takes:
   - `desktop_view`: `hidden` (session ids in the Desktop's PROJ-17 Undo batch: not published, not alerted, no
     window slot, never reopened by an `open_existing` start) and `display_over` (`[{id, run, reported_at}]`, the background counts the Desktop shows over,
     #411; a count reads Stopped only while the row still holds that run start — null = not live — and that
     `agent_background_at`, as the Swift `ShownOverCount`), each at most 10 000 (`too_many_ids` beyond). In memory
     only; ignored while the Desktop heartbeat is stale (> 90 s), dropped when it was sent before that. The
     `desktop_heartbeat` answer carries `view_needed: true` while the hub holds no current view (never sent, or
     dropped); Desktop sends the view at its start, on every change and on `view_needed`. A stale → fresh heartbeat,
     and a heartbeat going stale, republish the view's slices.
   - `recording_progress` (`upload`, `phase`, `percent`): the `recording_job` slice then reads `transcribing` with its
     percent, `diarizing` or `summarizing`, as the Swift slice; a claimed job with no phase yet reads `queued` (it
     waits in the Mac's transcriber queue, as the Swift hub's job did).
   - `recording_claim`'s answer carries `audio_path` (Desktop never derives it) and the job's origin, `event_id` and
     `started_at` (Unix seconds).

   **Done (phase 3 Task 17): the Desktop recording queue.** `PhoneRecordingQueue` (beside the Swift hub's
   `PhoneRecordingJobs` until Task 24) claims a job on `recording_queued` and on a rescan of `hub recording list
   --json` (`{ready, jobs}`; a not-ready answer is skipped, an empty one erases nothing) at every watch snapshot,
   ingests the audio through `MeetingRecorderCenter.ingestPhoneRecording`, follows the transcriber through
   `addJobObserver` into `recording_progress` and finishes with the transcript or a class: `no_speech`,
   `transcription_failed`, `not_audio`, `unreadable`, `ingest_failed`, `missing_audio`. **The hub's audio is the only
   copy** (the phone deleted its own on `received`): Desktop removes it only after the transcript is saved; every
   failure keeps it until the hub's 31-day prune, which now also removes it for a job failed with one of these
   classes. `unreadable` and `ingest_failed` (disk full, a failed copy, cancellation) are reported and tried again
   with a backoff (30 s doubling to 30 min); a database not open yet and a calendar read error are tried again
   unreported (never saved ad-hoc on an error); `not_audio` keeps the file for the owner (a Mac-side Retry/discard
   control is Task 23's). The phone's texts (`failureTexts`, pinned by `TestRecordingFailureTextsPinned`; Swift
   `testFailureClassesPinned` pins the classes) never ask it to send the recording again. Only a job failed with one
   of these classes claims again (`state.DesktopFailureClasses`); `hub_moved`, an adopted Swift failure and `done`
   stay terminal. **Exactly once:** the upload is remembered as `ingesting` before the ingest starts, and the
   ingest's reservation keeps the upload id (`pending_transcripts.upload_id`, migration 00185), so after a crash a
   claimed job is matched to its reservation (`phoneRecording(forUpload:)`) instead of being ingested again;
   unreadable bookkeeping matches claimed jobs by upload id only and leaves an unmatched one alone. The uploads it
   took (ids, the Mac's recording path, the hub's audio path, an unsent finish) are remembered in the app's
   defaults. The title comes back
   from the origin, never stored: an `event_id` this Mac's calendar has links the transcript and takes the event's
   title (the phone's meeting title); one it lacks saves ad-hoc and untitled (the Swift hub dropped the event too but
   kept `title_hint` — the one remaining gap); no event is the phone's voice note, `Voice note — d MMM, HH:mm` from
   `started_at` (`PhoneRecordingQueue.voiceNoteTitle`, pinned), formatted in the Mac's time zone (the phone uses its
   own; they differ only when the two are set to different zones). An `event_id` is stored only in a calendar id's
   shape (`[A-Za-z0-9_.:@-]`, at most 256 bytes), so it cannot carry free text.
   - `desktop_watch`: the answer (`{op, ok, state, reason}`, the current status as a snapshot) is the stream's first
     line, then `{event: status, state, reason}`, `{event: recording_queued, upload_id}`, `{event: pair, pair,
     device_id}` (never a URL or a code) and, from the transport switch on, `{event: switched}` lines.

   **Done (phase 3 Task 9): the owner-write notice.** Desktop announces a target's done only when the newest
   `target_status_history` row is not `owner` (`WorkbenchOwnerNoticePolicy`, filled by
   `WorkbenchQueries.activitySnapshot`); a rollup (`system`) row written in the same statement as a child's change
   takes that change's actor. **Accepted effect:** an unclaimed CLI status write (`watchtower targets done N`) is
   recorded as `owner` too and is no longer announced on the Mac.
4. **Test mode is a `hubtest-*` test workspace** (`WATCHTOWER_HUB_TEST_WORKSPACE`). Since phase 2 a headless host also
   runs the live mode (see "Phase 2 — headless hosts"); a desktop host gets the Go hub only in phase 3.
5. **The refusing session port (test mode only).** In test mode, unless `WATCHTOWER_SESSION_HOST_SOCKET` is set, the hub
   uses a port that refuses every session start, stop, line and Interrupt (no session host), so a test workspace never
   reaches the Desktop's host. The live mode (phase 2) uses `sessionhost.DefaultSocket()` (the override still wins
   when set).

## Testing

- `go test ./internal/hub/...`, `./internal/sessionhost`, `./internal/sessionstart`, `./internal/sessionstate` — the
  handlers' Go guards (PROJ-12/16/20/21, FEED-05, POLICY-03), the relay sim's order rules on memfake (both relay and
  CloudKit kinds), and `TestCanary_NoPlaintextLeavesTheHub` (a marker in every slice row, action payload, alert and
  recording; none appears in a frame, attachment, log line or sidecar cell but the known plaintext columns).
- `hubtest.Phone` answers `resend_from` the way the Swift phone does: each requeued action's same bytes are written as
  a new version under the last `record_seq` the phone knows at that name (its own write or the hub's echo over it). The
  hub then reads an identical record again after its cursor moved; it is the same action — held once, applied once,
  re-echoed once (`TestIdenticalRecordRedeliveredAfterTheCursorMovedIsSame`).
- `make relay-interop RELAY=<relay checkout>` — the hub and the Go phone against the relay's local stand: linking over a
  pairing slot, ordered actions with echoes, reconnect and resubscribe after a stand restart, no plaintext on the wire.
- Linux: the Go Test job of the PR's CI runs on ubuntu, and `go-linux-arm64` on `ubuntu-24.04-arm` (phase 2). A local
  `GOOS=linux go build` cannot run on a Mac (SQLCipher is cgo); every Linux build runs on a native Linux runner.
- `make hub-smoke` (phase 2: `go test -tags smoke ./cmd -run TestHeadlessSmoke -timeout 5m`,
  `cmd/hub_headless_smoke_test.go`) — the headless smoke test: daemon, terminal-free pairing, a stub session, a typed
  line, the `needs_relay` pause; live mode on Linux, the test workspace on darwin. CI runs it in the Go Test job and in
  `go-linux-arm64`.

## Phase 2 — headless hosts

Plan [`2026-10-31-go-hub-phase-2.md`](../superpowers/plans/2026-10-31-go-hub-phase-2.md) (approved ask #838; owner
rulings asks #827, #881, #883). The hub leaves the test workspace for real data on a **headless host**: Linux
(arm64, amd64) or a Mac with only the CLI. Guide: [`docs/guide/features/headless-host.md`](../guide/features/headless-host.md).

- **Live mode beside the test mode.** `hub.Resolve(cfg, db, probe)` is the daemon's only entry: `WATCHTOWER_HUB_DIR`
  set → Plan 1a's test mode, unchanged; else `hostkind.Detect` — Linux is always headless; a Mac is a desktop host when
  `/Applications` or `~/Applications` holds `Watchtower.app` with bundle id `com.watchtower.desktop`, or
  `config.AppSupportDir()/MobileHub` exists. A desktop host stays off with reason `desktop_host` and nothing under the
  hub dir or `MobileHub/` is created, opened or read (existence checks only). The check runs once, at hub start
  (ask #827): no stop or hand-over when the app is installed later. Headless → `<data root>/.hub` (0700, files 0600,
  the 0600 `identity.key`), live only after `hub enable`; off reasons `disabled`, `policy_off`, `no_relay_origin`,
  `run_dir_unusable`. Daemon log lines `hub: started (live, headless)`, `hub: started (test workspace)`,
  `hub: off (<reason>)`. The CLI verbs resolve their dir through `hub.Dir`; on a desktop host every verb but `status`
  exits 1 with "Mobile on this Mac is run by the Watchtower app.". `hub status --json` gains `host` and `mode`.
- **Relay origin**: `WATCHTOWER_RELAY_ORIGIN` > config `hub.relay_origin` > ldflags `hub.DefaultRelayOrigin` (release
  builds: `scripts/build-linux.sh` from `RELAY_ORIGIN`, `scripts/build-app.sh` from `WATCHTOWER_RELAY_ORIGIN_DEFAULT`;
  a release tag with it empty refuses to build). `https://host[:port]` only, `http://` for loopback; `hub status`
  prints "Set the relay: watchtower config set hub.relay_origin <origin>" for `no_relay_origin`.
- **Relay only** (spec §7.3): `transports: ["relay"]` in the QR and every `device_grant`, no shares, no CloudKit bridge,
  `transport_switch_rejected`. `PayingWatch` (`internal/hub/paying.go`): with no phone `paying` in
  `get_account_state` the hub is `paused`/`needs_relay` — `Publisher.Pause`, `Processor.SetPaused(true)`, state kept,
  no handler run, sessions untouched; re-read every 5 min (`NeedsRelayPoll`) and at once on `ENTITLEMENT_EXPIRED`,
  `SLOT_REMOVED` or `ENTITLEMENT_INACTIVE`; pairing is never paused. Resume publishes one full diff.
  Any publisher pause (`PauseFor`: this one, a transport switch, no iCloud, a CloudKit reset, staged assets) ends a
  cycle already running. Its reads are cancelled at once and no further kind is read. The one Save or
  Delete call in progress gets up to `pauseWriteGrace` (10 s): all its requests (its chunks, the relay's asset
  uploads) may still go out within the grace, and once it answers it is recorded in `slice_state` as usual. No other
  Save or Delete call begins, except the one for an alert's signals, which follow their alert within the same grace.
  A call that outlives the grace, be it by a later chunk, is cancelled and unrecorded as a whole. `PauseFor` returns once the cycle has ended (a call that ignores its context holds it longer). Such a
  cycle is no failure: no error, no retry backoff, no `stuck_since` for the kinds it cut off (unless a record of the
  kind was refused before), which the full diff after Resume covers; a kind that failed before the pause, or a refusal that arrives with it, keeps its error and its
  backoff. Known limit: a write cancelled after the grace has an unknown outcome and records nothing, as when the
  daemon stops in one, and the next full diff saves the record again. So a new record whose save landed and whose item
  then leaves its source stays in the zone; a record whose delete landed and whose item then returns unchanged stays
  absent until its payload changes; the CloudKit bridge has no cancel, so it may still finish the request after
  `PauseFor` returned. A relay batch is one such Save for all its kinds: answered within the grace it is recorded for
  each of them, cancelled it is recorded for none, and a pause while it is still collected sends nothing. Tests:
  `slices/pause_midcycle_test.go`, `slices/batch_pause_test.go`.
- **A closed pairing slot is dropped** (#1127): the hub answers in a `pair/<slot>` zone for `pairSlotLifetime` (600 s)
  after it heard of it, rewriting the slot's keyboxes on every link upkeep. Once the relay refuses the slot
  `FORBIDDEN` (the phone promoted it, or it expired there), the first refused read or write marks the slot closed
  (`link.Center.pairClosed`, one log line): it is not written or read again, a resync marker or zone event does not
  open it again, and the refusal is no error. Only the zone's `FORBIDDEN` code (`transport.ErrZoneForbidden`) closes a slot; a refusal of the hub itself (`UNAUTHENTICATED`, attestation: `transport.ErrForbidden` alone) is returned and logged as before and keeps every slot.
- **Vouched admission** (spec §7, §12a; relay `bcca870` "Vouched hubs"; `internal/hub/admission.go`): the hub registers
  as `DEVICE_KIND_HUB` with an empty attestation in test and live mode alike (the relay treats `DEVICE_KIND_MAC` as the
  same hub kind, so a sidecar an older build registered as a Mac keeps its device) and logs in by Ed25519 only. Until
  `get_account_state` lists a phone holding it in a slot (`relay.Transport.Vouched`) the hub writes only its
  `pair/<slot>` zones: the publisher and the processor hold with the relay-only pause (`applyGate`), no
  `set_hub_readers`, no data-zone or mailbox op, no wipe; status reason `not_vouched` (state `running` in test mode,
  `paused` live). `HUB_NOT_VOUCHED` (`transport.ErrNotVouched`) on any op clears the transport's slots and closes the
  gate — no re-register, no retry. `CONTROL_KIND_SLOT_ADDED` (`transport.SlotAdded`): the transport reads the account
  state before handing the event on, the gate opens at once and the listed phones get `devices.relay_admitted_at`
  (sidecar `00007`). Every account-state read — the one `Connect` made at start, `SLOT_ADDED`'s, the readers sync,
  the polls — goes through one door (`readAccount`/`followAccount`: stamps, then the gate), and while unvouched
  `accountReader` makes at most one `get_account_state` per `unvouchedPoll` (30 s, the relay's limit) of the hub's
  clock — the short link retry's 2 s ticks and the PayingWatch read the last answer in between; the link backstop
  (`linkEvery`) polls only with a phone linked (the hub expects a slot). Unvouched after a phone had been admitted
  is `vouch_revoked`: nothing published, the sidecar kept, also across a restart; a new vouch and slot (a new
  `hub pair`, or the phone's `add_slot`) admit it again. `hub phones` shows `transport` `pending` for a relay phone
  without `relay_admitted_at`, `relay` with it. `hubtest.Phone.VouchLink` (the copied client's `VouchHub`: VOUCH challenge, then
  `vouch_hub` with no attestation) and `relaytest`'s vouch model (gate incl. open sockets, the relay's refusal order,
  10-minute pending vouch consumed by `promote_pairing`/`add_slot`, best-effort `SLOT_ADDED`, `RemoveSlot`).
- **Relay ops over the open socket** (live link R2, #1992; `relay.Transport.send`). Once `Connect` opened the
  WebSocket every op goes over it (`client.Conn.Send`); HTTPS only before `Connect`, after `Close`, and for a request
  the socket refused before writing it (`client.ErrNotSent`, no socket while it reconnects) or the relay answered
  `UNAUTHENTICATED` — any op then. A socket lost after the frame went out leaves the outcome unknown: reads
  (`changes`, `get_account_state`, `get_download`) and saves/deletes whose every item is conditional are sent again
  over HTTPS (a landed item comes back as a conflict on the hub's own record); any other op returns
  `transport.ErrUnavailable` and its caller's retry re-reads. An op unanswered for 30 s (`socketOpTimeout`, the HTTPS
  client's timeout) is such an unknown outcome too; a read or fully conditional write whose caller has a deadline
  waits on the socket at most half of what is left of it (`socketBound`: the pump's account read, 30 s, gives the
  socket 15 s), so a socket that never answers `get_account_state` still leaves the HTTPS resend its turn and
  `SLOT_ADDED` goes out with a fresh account state. A ctx that expires while its frame is being written closes the
  whole socket (coder/websocket), so the live link reconnects and re-reads its zones. `ErrNotSent` comes from the
  relay's client (relay PR #10, `771a99e`; set only when no attempt of a `Send` was written). `relaytest` serves every WebSocket request as over HTTPS
  (`Requests` lists both; `Ops` marks the socket's `ws:<op>`), and `DropAfterNext(op)` cuts a socket after running
  the op, unanswered.
- **Relay saves in requests under the relay's cap** (#1760; `relay.Transport.Save`, `transport/relay/save.go`). The
  relay refuses a record over 1 MiB and an op body over 1 MiB + 64 KiB as a whole (`RECORD_TOO_LARGE`), and the
  publisher saves a whole kind per call (a thousand-target board failed every cycle). `Save` packs the items, in
  order, into requests of at most `saveRequestBudget` (960 KiB estimated, 128 KiB under the cap); an envelope over
  1 MiB is refused alone (`record_too_large`) and never sent; per request the assets are uploaded first (an
  attachment over the limit refuses its item alone). A request the relay still refuses `RECORD_TOO_LARGE` is halved
  and each half sent again; a record refused alone gets `record_too_large`. Any other failure — the relay's answer,
  a dropped connection, the host stopping (ctx) — fails the whole call at any point, as the CloudKit client does:
  items of the requests that went through before it may already be in the zone, and the next try re-sends the whole
  batch (a restart leaves the same state). v1 limit, shared with CloudKit: the publisher records none of a failed
  call's items, so an item removed (or publishing turned off) before the retry leaves its saved record in the zone
  until the zone is recreated (no sweep lists a zone). Conflict indexes are per request
  and mapped back to the items; a refused request re-reads its zones. `relaytest` enforces the same two limits
  (`MaxRecordBytes`, `MaxBodyBytes`).
- **Zone subscriptions** (`watchZones`, link upkeep): a zone the relay refuses (FORBIDDEN: no phone holds the hub
  in a slot for it yet) waits `linkEvery` (1 min) doubling to `maxSubBackoff`; the hub turning vouched clears the
  waits. A phone newly admitted while the hub was already vouched (a new `relay_admitted_at` stamp, or
  `SLOT_ADDED`) makes the refused zones due at once and kicks a link upkeep (`retryZonesNow`, #1761: a phone that
  named its relay id had its mailbox, and its `transport_switch`, read a minute late); the failure count stays, so a
  refusal after that waits the doubled time. A refusal by design while the hub is unvouched (`FORBIDDEN` on the zone,
  `HUB_NOT_VOUCHED`) is not logged; any other failure logs once per streak (#2192).
- **Session host under a service manager** (PROJ-20 amended for Linux, ask #827): socket dir `/run/user/<uid>` or
  `<data root>/.run` (see Linux behaviour); on Linux `sessionhost.Ensure` always starts the host as the transient unit
  `watchtower-session-host` (`systemd-run --user --collect --quiet --property=UMask=0077`, `--setenv` of `PATH` and the
  socket override only), never a detached child; a failure is `ErrNoUserManager` with class `no_user_bus` |
  `not_found` | `exit_<code>`, and `session start` fails "the session host is not running: no systemd user manager
  (<class>)". darwin keeps Plan 1b's detached spawn (the LaunchAgent sets `AbandonProcessGroup`).
- **`watchtower service install|uninstall|status`** (`internal/service`): systemd user unit `watchtower.service`
  (`ExecStart=<exe> sync --daemon`, `Restart=on-failure`, `UMask=0077`, only `PATH`) or the LaunchAgent
  `com.watchtower.daemon` (stdout/stderr `/dev/null`, `gui/<uid>` else `user/<uid>`); goldens in
  `internal/service/testdata`. Install: agent marker refused, desktop host refused, `systemctl --user show-environment`
  must work, `initWorkspace(…, headless)`, `hub enable`, unit written only when it differs, linger hint (never runs
  `sudo`). `--json` keys `manager`, `installed`, `running`, `linger` (null on darwin or without `loginctl`).
  `workspace init --headless` turns off every non-core feature with a `ConfigKey` in a config it creates.
- **Terminal pairing**: `hub pair` without `--json` (`cmd/hub_pair_tty.go`, `internal/termqr` over
  `github.com/skip2/go-qrcode`, ask #881) prints a half-block QR, the link and expiry, the pinned SAS prompt
  `Confirm code 1234 on your phone? [y/N] `; needs stdin and stdout terminals (exit 2 otherwise); phone strings pass
  `sanitizeForTerminal`. Copy reviewed in `docs/design/mockups/go-hub/hub-pair-terminal.html` (ask #883).
  The answer is bound to the request shown (#2384, the terminal side of #2191): a y, an n, Ctrl-D, Ctrl-C and the
  code's expiry each send the confirm `pairConfirmRequest` builds from the prompt's `sas` (code, `moves_to_relay`,
  `request`), so the hub refuses it `code_changed` when the phone's request moved on. A prompt whose `sas` has
  `moves_to_relay` prints the Mac sheet's Relay-move warning over it (`hubPairRelayMove`). A replaced request (another
  code, `moves_to_relay` or `request`; a new name alone is not one) prints `The phone sent a new code.` and the prompt
  again while the prompt is open; the line read across that reprint may answer the earlier code, so it is not sent
  (`The code changed, so that answer was not sent. Check the code on your phone and answer again.`) and the prompt is
  printed again. A replacement after the answer was sent waits for the hub's `code_changed` (`The phone sent a new code
  before your answer reached the hub. Nothing was linked.`), which asks about the newer request, or, when its `sas`
  has not come yet, prints `Waiting for the phone's new code…` with no prompt open until it does (its read deadline is the code's
  expiry plus `hubPairGrace`, not the after-confirm bound; the code expiring meanwhile ends the pairing expired). Each fresh read starts only after its prompt is printed and the terminal's
  unread input (`flushTerminalInput`, TCIFLUSH) and the reader's buffer are dropped, so the line it returns was typed
  after that prompt; a flush that fails prints `Could not clear what was typed before this question, so no answer can
  be taken.` and the prompt is a no. Ctrl-D is a no whichever code was on screen, bound to the request shown last.
  `no_request` ends as an expired code; a yes on a hub that names no request ends with `errPairHubTooOld`, nothing sent
  (a no still goes through).
- **Recording switch** (protocol §7.7, §9): see v1 limits; a Linux host never has `desktop_seen_at`, so it always
  publishes `capabilities.recordings: "off"` (`hub desktop heartbeat` is refused off darwin).
- **Builds**: `.github/workflows/linux-build.yml` on native `ubuntu-22.04` / `ubuntu-22.04-arm` (glibc floor 2.35,
  `scripts/check-glibc.sh`, `libcrypto.so.3`) → `watchtower-<v>-linux-<arch>.tar.gz` + `.sha256`; `build-app.sh` adds
  `Watchtower-CLI-<v>-arm64.zip` after notarization. Since database encryption Stage 2 that zip holds the stapled
  helper bundle `Watchtower CLI.app` (the CLI needs its embedded profile for the Keychain access group): the owner links
  `Watchtower CLI.app/Contents/MacOS/watchtower` onto `PATH`. On Linux the database is encrypted with a `dev` key file beside it (#994, [db-encryption.md](db-encryption.md)); the daemon encrypts an older plaintext one at its start. Supported Linux: 64-bit, glibc ≥ 2.35, `libssl3`.
- **Short link retry after pairing** (`internal/hub/runtime.go`): a link change (a phone linked or unlinked) opens a
  window in which the link check runs every 2 s (`linkSoonEvery`) for at most 2 min (`linkSoonFor`) until every linked
  phone holds the hub in a slot — `SLOT_ADDED` is best effort, so otherwise a missed one waited for the next
  minute-long `linkEvery`. Each tick reads `get_account_state` first — while the hub is unvouched through
  `accountReader`, so at most one real read per 30 s (`unvouchedPoll`); once vouched (a second phone joining) the 2 s
  reads are allowed. The full link check (keyboxes, readers, subscriptions, a pass) runs only on the window's first
  tick and when the slotted set changed. When the window settles or runs out, `PayingWatch` re-reads, so a paused
  headless hub resumes as soon as a paying phone is there. A first admission normally comes by `SLOT_ADDED` at once.
- **Owner verbs** (AGENT-07 changelog, ask #827): `hub …` and `service …` writes are refused under every agent marker
  and confirmed by the terminal; the Desktop-confirmed gestures stay refused on Linux.

### Known limits (phase 2)

- Desktop detection looks only at the two app paths and `MobileHub/`: an app elsewhere, or installed but never run, is
  not seen (owner ruling after ask #827).
- Phase 3 does not migrate a CLI-only Mac's `<data root>/.hub` into the desktop hub; its phones link again.
- A Linux host without a systemd user manager is not supported (`service install` refuses, `session start` fails).
- A CLI-only Mac runs the daemon only after a GUI login (LaunchAgent; no linger equivalent without sudo, ask #881).
- The Kit phone's `vouch_hub` (App Attest assertion) is the relay client spec's; the Go phone emulator sends none
  (the stand runs with attestation off), so a real phone vouching is first checked at the Task 13 device gate.
- `SLOT_ADDED` is best effort: a hub whose socket was closed at that moment learns of its slot from a poll, at most
  every 30 s during the short link retry and about once a minute after it (the link backstop).

## Phase 3 — the Mac on the Go hub

Plan [`2026-10-31-go-hub-phase-3.md`](../superpowers/plans/2026-10-31-go-hub-phase-3.md) (approved ask #856; owner
decisions asks #843, #851, #956; the plan's Global Constraints are the contract).

- **Desktop live mode.** On a desktop host the daemon runs the hub in `<config.DataRoot()>/.hub` (0700, files 0600).
  Never two hubs: it starts on real data only once adoption finished (`hub_meta.adopted_at`) or when the Mac had no
  Swift hub state and the owner turned Mobile on. A `MobileHub/` that appears after `adopted_at` is logged and never
  read, imported or deleted.
- **CloudKit bridge.** `WatchtowerCloudBridge.app` (an `LSUIElement` helper the daemon launches directly and restarts
  with backoff 1 s → 60 s; `findBridge` in `internal/hub/desktop.go` looks in the outermost `.app` on the daemon's
  executable path first, so a CLI in the nested helper `Watchtower.app/Contents/Helpers/Watchtower CLI.app` finds its
  own app's bridge, then in `/Applications` and `~/Applications`) carries sealed envelopes and metadata over `<hub dir>/bridge.sock` (0600, peer UID
  checked, u32 BE length ‖ protobuf, 4 MiB max); assets travel as file paths only. It holds no hub key and opens no
  envelope. Its CloudKit state is `<hub dir>/cloudkit/`. It keeps running while the hub is on the relay, to poll the
  CloudKit mailboxes for a switch back (decision 4). One frame's saves or deletes reach CloudKit in modify requests of
  at most 200 records and about 1 MiB (`CloudKitBridgeCloud.batches`); a request CloudKit still refuses as a whole
  (`limitExceeded`) is halved and each half sent again, and only a record refused alone is answered
  `record_too_large`, for that item alone (#1745: a 4 MiB frame in one request failed every publish cycle). A
  request that fails otherwise after earlier ones went through keeps their results and refuses the rest with its
  class; a failure before anything went through still fails the whole call. An error with no class of its own (a
  `CKError` code the mapping does not list, or no `CKError` at all) is answered `unavailable`. One
  record's own result has one more rule (`recordFailureClass`): the codes about that record's asset
  (`assetFileNotFound`, `assetFileModified`, `assetNotAvailable`) are `bad_request`, as is a save whose reply is no
  record of the hub's, because a write refused `unavailable` whole stops the publisher's cycle and one bad record
  would starve every later kind. A failed call or change page keeps `unavailable` for these codes. For both
  the bridge logs the domain and numeric code, nothing else: one line per call for the records refused that way, with
  a count of each domain and code (#3866).
- **Adoption** (`hub adopt`). Desktop's `HubAdoptionDriver` reads the state only through `hub adopt --status --json`,
  hands the settings over on stdin (`--settings-stdin`), then the keys on stdin (`--keys-stdin`, a separate call),
  deletes its Keychain items, and confirms (`--confirm-deleted`). Go derives the Swift directory itself and leaves
  `MobileHub/` empty but for `MOVED` (`hub_impl=go\nmoved_to=<hub dir>\n`). A phone recording mid-transcription
  becomes one `failed` job with class `hub_moved` (decision 3). Until `--confirm-deleted`, the Swift identity stays in
  the Desktop's Keychain items, which Reset All Data does not remove (the guide's privacy page says so).
  **Set up Mobile again** (`hub adopt --set-aside`, after `no_keys`) writes `MOVED` and moves the Swift files into
  `MobileHub/set-aside-<UTC time>/`: kept, never imported or deleted.
- **`hub_id` keeps its stored spelling** (#1746). The Swift hub stored `UUID().uuidString.lowercased()`; the Go
  hub makes an uppercase one. CloudKit zone names are case-sensitive and phones compare a grant's and a heartbeat's
  `hub_id` with their link's as text, so everything that names the hub in text — the bridge's `DataZone-<hub_id>` /
  `RelayZone-<hub_id>`, link codes, grants, the heartbeat, switch markers — uses `Keyring.HubIDText()` (hub_id as
  stored), never `HubID().String()` (controls such as `resend_from` keep `HubID().String()`: a phone parses their
  `hub_id` as a UUID). Releases up to v0.28.0 used the uppercase form, so an adopted hub published into
  two new, empty zones its phones never read and read a mailbox no phone wrote: no phone action arrived and phones
  kept the Swift hub's last grant. At start the hub compares `hub_meta.cloudkit_zones_hub_id` (absent = the uppercase
  form) with the stored spelling; when they differ it runs the account-change reset once (published state forgotten,
  CloudKit's mailbox read again from the start, the exactly-once ledger answering repeats) and records the mark.
  **The uppercase zones are deleted once** (#1750): after that mark, while the iCloud account is available,
  housekeeping (`retireOldCloudKitZones`) sends the bridge `RetireZones{hub_id: <UPPERCASE>}`, which deletes
  `DataZone-`/`RelayZone-<UPPERCASE>` and the bridge's `watchtower-bridge-db-<UPPERCASE>` database subscription
  (the extra silent push per private-database change ends) and forgets its tags and cursors of those zones; zones or
  a subscription already gone count as done. Only another spelling of the hub's id can be named: the Go client
  (`cloudkit.OtherSpelling`) and the bridge (`BridgeService.otherSpelling`) both refuse the stored spelling itself or
  any id that differs other than by ASCII case, before CloudKit is called, and zone names are used exactly as given
  (CloudKit compares them case-sensitively), so the phones' lowercase zones are never touched. A Go-made hub (stored
  uppercase) has nothing to retire and never asks. `hub_meta.cloudkit_retired_zones_hub_id` records the deletion only
  after the bridge answered done; a failure (bridge down, an older bridge that answers `bad_request`, iCloud
  unavailable) never holds the hub, is logged once per class and run, and is retried after a backoff (10 min doubling
  to 12 h, and at every start). Writers of those zones: only builds up to v0.28.0 (this Mac, before the update) and a
  phone that linked to an adopted hub while it ran v0.28.0 — it got an uppercase code and lives in those zones; the
  deletion wins over such a phone for good (its writes then fail with the zone gone) and it must link again, which it
  already needed. v1 limits: an iCloud account change before the deletion leaves the uppercase zones in the old
  account (the deletion then runs in the new one, finds nothing and is recorded).
- **Transport switch.** Only a person switches: a paying phone's `transport_switch`, `entitlement_expired`, or the
  owner's **Link** of a paying phone that paired over a Relay pairing slot (#2191, below). A switch
  toward the relay waits at least 5 minutes after the previous one; a switch toward CloudKit is immediate. Every
  accepted switch rotates the keyring. A notice is left in the transport being left (decision 1), and old keys are
  kept for 7 days (decision 2). `hub_meta.transport` is `cloudkit|relay`.
- **A person's switch to a silent CloudKit is refused** (#3866). `Switcher.PollOther` polls the inactive transport
  on every turn of `Run`'s loop (30 s apart at most, sooner after a kick or during a backoff) and counts its failed
  polls in a row, per transport, in memory (`failed`, under `s.mu`). After `silentAfter` (3) of them, which can take
  seconds, a person's request toward CloudKit is answered `transport_switch_rejected`, `unavailable` with
  `retry_after_s` 60; the hub stays on the relay and nothing is recorded. The next good poll accepts requests again.
  A switch for `entitlement_expired` still goes, a request toward the relay never reads the count, and a hub already
  on CloudKit or heading there answers with where it runs, as before.
  - Counts as a failure only what speaks about the transport (`PassReport.Reach`): a mailbox read that failed with
    `transport.ErrUnavailable` (a later page included), a poll that used up the old-side timeout even if it returned
    no error, and a pass held because the Mac's iCloud account cannot be used (`actions.PauseNoICloud`).
    Starts the count over: any other pass whose mailbox read was answered, even one that ended with an error of its
    own (one phone's record, a held-back hello), and the hub moving to that transport. Changes nothing: a pass that
    read nothing (the hub's own store failing first, a read refused with another transport error, a hold for another
    reason such as a CloudKit reset), one cut off by the host closing, and one that ended after the hub moved to the
    transport it polled.
  - A request read on iCloud proves iCloud answers, so it is never refused as silent (`requestToCloudKit`). The iCloud
    copy of a request already refused over the relay is dropped as a repeat of the same control: the phone has its
    answer, and asks again with a new request.
  - A restart starts at zero, so the first request is accepted however CloudKit is doing.
  - "In a row" means with no answered poll between: a pass that changes nothing (a read refused `forbidden` or
    rate-limited, for one) neither adds to the count nor clears it. A CloudKit that answers only such errors never
    reads as silent, so a request toward it is accepted.
  - Known limit: the bridge refuses a whole change page as `unavailable` when one record fails with an unlisted
    CKError, so such a page counts as a failed poll. The page does not go away, so every poll of that mailbox fails
    and requests toward CloudKit read on the relay are refused for every phone, until that record is gone or the
    daemon restarts (the count starts at zero).
- **The code `hub pair` issues follows the active transport** (#1127). On a host whose active transport is CloudKit
  (`hubRuntime.cloudKitCodes`: the switch on CloudKit and the bridge's `transport.Shares`) `OpPair` issues a CloudKit
  code (`link.Center.IssueCloudKitFor`: v4, `transport: cloudkit`, `transports: ["cloudkit"]` plus `relay` only when
  the host has a relay, `HostInfo.Transports`, so a Mac without one never sends a paying phone to a relay that is not
  there (#2191), the container,
  the Mac's iCloud user, the share URLs, the relay identity kept), so the phone links where the hub publishes; on
  the relay, and on a headless host, it issues a relay code (`Issue`). Every code also carries `relay_switch: true`
  (#2191; older Macs never send it, unsigned like the rest of the code): this Mac moves itself to Relay once a
  paying phone links over a pairing slot (`switcher.checkRelayLink`, `hub_meta.relay_slot_links`). Until #1127 every code was a relay code, and
  a paying phone that scanned one on a CloudKit Mac linked through a pairing slot onto the relay, where the hub
  wrote no heartbeat, so the phone showed the Mac offline. The share calls run outside the supervisor's `hubMu`,
  the hub held by its wait group (stop cancels and waits for them); the `qr` and `waiting` events reach the pair
  stream that asked for the code as with `Issue`. A refusal answers `no_icloud` (no iCloud account, restricted, or no entitlement),
  `icloud_unreachable` (the account or the Mac's iCloud user could not be read just now: the bridge failed or timed
  out, iCloud temporarily unavailable; try again), `icloud_changed` (the account changed while the code was made),
  `hub_off` (the hub stopped meanwhile) or `failed` (the code could not be stored), worded by the CLI
  (`hubAnswerError`), whose last stderr line Settings → Mobile shows; nothing is issued. A hub stopped with such a code on screen (Mobile off, the daemon stopping) closes its public link first, while the bridge still runs (`link.Center.CloseOnStop`, bounded 10 s, best effort); the participants' sweep is the next start's close. That start's close (`link.Center.CloseOnStart`, `CloseRestart`) runs one at a time with code issues and never touches a code the new run already issued (a pairing answered before the worker reached it): it refuses (`not_confirmed`, in the keybox only: no pair event, since a `hub pair` stream with no phone bound ends at any refusal) only the requests waiting under the earlier run's codes, and closes the public link and sweeps unless the new run opened that link itself (a code issued without share URLs leaves the inherited link to it). Cut short (the run stopping while an issue holds it, or a failed sweep), it leaves a deferred sweep due. A pairing stream that ends with its code still on screen (the sheet closed, `hub pair` stopped) closes that code's link in the background (`link.Center.CloseCode`, `CloseSheetClosed`: waiting phones read `not_confirmed`); a newer stream's code stays open, and a stream that confirmed leaves the close to `CloseUsed`. The Mac's sheet therefore outlives an occluded Settings window (another app in front, another Space, the display asleep, the window minimised, the app hidden with Cmd-H; #2188): only a closed or ordered-out window, or the tab leaving, ends the stream (`WindowPresence`, WatchtowerCore, read by the Settings view's window observer).
- **No iCloud: a relay code instead** (#2191, F7: iCloud is not needed for linking, ask #1743). When the CloudKit
  code is refused `no_icloud` (an account that refuses linking: no account, restricted, no entitlement; no retry
  fixes it), `hubRuntime.relayCodeFallback` lets the Mac issue a relay code (`Issue`, under `hubMu`, on the hub that
  refused; a hub replaced meanwhile answers `hub_off`), only when the hub's relay is connected now (`relayConnected`:
  the hosted relay's own `Connected()`, else the link upkeep's `relDown` false). `icloud_unreachable` (an unreadable
  account, the Mac's iCloud user not read: `link.ErrOwnerUnknown`, an account reported temporarily unavailable), an
  account change and any other failure keep their refusal, which the Mac words as "try again" (#2488: a relay code
  links only a phone with a Relay subscription, so a Mac whose iCloud merely stumbled, or whose bridge is broken,
  does not offer one; there is no bridge start grace any more). Log line: `hub: no iCloud code (<class>): a Relay
  code instead`. A hub without a relay keeps the old refusal. A relay code that replaces a CloudKit code on screen refuses that code's waiting requests `expired_code`
  (under the old code's nonce, so only its stream hears it) and closes it as an answering close (the public link at the
  next pass, the participants after the answer grace, `closeAtStop`). The Mac's side: Settings → Mobile keeps **Link a
  phone…** on a hub `paused`/`no_icloud` that has a relay (`MobileSettingsModel.canLink`, `accountAllowsLinking(…,
  hasRelay:)`), and one warning line replaces the hub line and the account line, naming the iCloud reason (ask #1829,
  `MobileSettingsModel.noICloudRelayLine`): "iCloud is off on this Mac." / "iCloud is restricted by your organization
  on this Mac." / "iCloud can't be used by this build of Watchtower.", then "Only an iPhone with a Relay subscription can
  link now; linking moves this Mac to Relay." Only a connected relay and an account the hub refuses (`no_account`,
  `restricted`, `no_entitlement`) count (the hub answers `icloud_unreachable`, never a Relay code, for an unread or
  temporarily unavailable account); otherwise it is the plain pause with Link off.
  The link sheet's QR and waiting steps carry a Relay-only warning
  (#2488 C, `MobilePairingModel.relayOnlyWarning`, read from the hub status at each `start()`, shown with a code on
  screen) when the code is Relay-only: that no_icloud fallback, or a hub on the Relay transport.
- **Pairing events are routed per stream** (#2191). Each pairing stream on the control socket gets a token
  (`pairListener.token`, `stream-<n>`); every issue path runs for the asking stream's token (`IssueFor`,
  `IssueCloudKitFor`). The `qr` and `waiting` events carry the token and the code's nonce and go to that stream only,
  which records the nonce (at most `link.KeptCodes`); a phone's `sas`, `linked` and `refused` carry the nonce of the
  code its hello came in under. `sas` and `linked` go only to the streams holding it. `refused` (a hello under an old
  code, `used_code` after another phone linked, an expired or declined request) goes only to the streams that showed
  that phone's `sas` under that code, or whose newest code it is (`pairListener.refusalFor`, #2385): a stream that asked
  again (a relay code after its iCloud code) is not ended when a phone it never showed scans the replaced code. A
  refusal no stream matches, or one without a nonce, is sent to none (logged while a pairing stream is open). Any other
  event naming neither token nor nonce (an issue no stream asked for) goes to every stream. The center emits a code's
  `qr` under its lock before any hello under that code can be decided, so a stream always holds the nonce first. A hello
  under a replaced code is decided after the new code's `qr`, so its refusal finds the asking stream's newest code moved
  on: it reaches the streams that showed the phone, and any other stream that still shows the replaced code as its
  newest. The issue of a relay code itself refuses the requests waiting under the CloudKit code it replaces before it emits
  the new `qr`; those phones had a `sas`, so the stream that showed it hears the refusal, the asking stream included
  when it asked for both codes.
- **`hub pair --json --stream` and a replaced request** (#2191). The `sas` line carries `moves_to_relay` (below) and
  `request` (`link.RequestID`, opaque; a replacement has a new one even when it drew the same four digits). The CLI
  reads the stream while the owner decides (`pairStream`) and prints the `sas` line again whenever the request of the
  phone on screen is replaced (a new code, `moves_to_relay` or `request`). The owner's answer may name the line it
  answers: `{confirm, code, moves_to_relay, request}`. While a single request was printed a yes may leave them out
  (that line stands in); after a replacement an answer, a yes or a no, without `request` is ambiguous: nothing is sent,
  the current line is printed again and the owner answers again. The hub binds every answer to the stream's own last
  `sas` for the phone (`hubRuntime.confirm`): a `code`, `request` or `moves_to_relay` that is not that line's is
  `code_changed`, and the link center checks that line's request id in the transaction that links or refuses
  (`Center.ConfirmRequest`, `link.ErrCodeChanged`). The CLI answers `code_changed` by printing the current line again
  and reading a new answer. A request that moved to another stream's code, or is no longer waiting, is `no_request`
  (like `no_code`): the CLI prints `{event: refused, reason: expired_code}` and ends. A yes on a running hub that sends
  no request id (older than the CLI) ends with `errPairHubTooOld` ("the hub is out of date: restart Watchtower, then
  link again"); a no still goes through. Stdin closing before any answer ends with `errPairNoAnswer` and sends nothing.
  The stream's end then retires only a CloudKit code it issued (`pairListener.ckNonce`, `hubRuntime.abandonCode`:
  its link closes, its waiting phones read `not_confirmed`); a relay code is not retired when its stream closes and
  stays valid until it expires or another code replaces it.
- **Grants chosen before Link** (#3547; spec
  `docs/superpowers/specs/2026-12-24-pairing-choose-grants-design.md`; local CLI and socket contract, not the phone
  wire). The `sas` line, `hub.ControlAnswer` and the CLI's JSON, carries `grants`
  (`{chat, typing, start_sessions, permissions}`, four bools) and `linked_before`. `Center.decideHello` reads them in
  the transaction that saves the request (`startGrantsTx`): a new phone gets chat alone, `linked_before` false; a
  stored one its columns, with `start_sessions` = `start_sessions_granted AND typing_allowed`. Grants on a `sas` that
  cannot be used (a missing or null key, not an object) are read as absent (`ControlAnswer.UnmarshalJSON`). The CLI
  prints the two keys only when the hub sent them.
  - **The answer** (stdin and the socket's `confirm`) may carry `grants`. Absent or null: the defaults or the stored
    grants stay, as for terminal pairing and `aoh link`. A yes needs all four keys. A no's grants are ignored, whatever
    they hold. A yes with a missing key is refused by the hub as `bad_request` (`ControlRequest.UnmarshalJSON`); on the
    CLI's stdin such a line is never a yes (`readPairConfirm` reads it as any malformed line, a no).
    A yes with `grants` must also name the `request` they were chosen for: without it the hub answers `bad_request`
    (`hubRuntime.confirm`), because its fallback to the stream's newest request could save the choice for a request that
    replaced the one shown. The CLI fills `request` from its last `sas` line, or, after a replacement, sends
    nothing for an answer that names none (`pairConfirmRequest`). A no, and a yes without `grants`, may still leave it out.
    `start_sessions` without `typing` is `bad_request` too (`link.ErrStartNeedsTyping`). A refusal as `bad_request`
    changes nothing; a socket client whose stream stays open may answer again. `hub pair --stream` does not: `pairStream` ends
    with "the hub refused the request as malformed", and the closing stream retires a CloudKit code it issued
    (`hubRuntime.abandonCode`: its waiting phones read `not_confirmed`), while a request under a relay code waits until
    the code expires or another replaces it.
  - **One transaction.** `Center.ConfirmRequest` writes the four grants and `decided_at` in the transaction that links
    (`saveGrantsTx`): a failed write links nothing, and a refusal, `code_changed`, an expired or used code and a
    repeated confirm write none. It also clears `permissions_requested`, which belongs to the old link, so a reset
    phone's first record is not read as a withdrawal. A later `Allow`, or the phone's own withdrawal, wins.
    Link writes what the switches show even if, after the code appeared, the phone withdrew a request or `hub allow`
    changed a grant: neither is compared with the starting values on the `sas` line. An unlink in that time removes the
    waiting request too, so the yes is `no_request` and creates no phone.
  - **After the commit:** typing that went from on to off reaches the revoke seam; no typing ask is raised; the runtime
    republishes `grantKinds` past the retry backoff.
  - **Old hub:** a yes with `grants` to a `sas` line without them ends the CLI with `errPairHubTooOld` and sends
    nothing; a no still goes through. The Mac's pairing sheet reads absent grants the same way and fails with that text.
- **`moves_to_relay` on the `sas` line** (#2191, Q6; local CLI contract, not the phone wire). `link.PairEvent.OverRelay`:
  the hello came through a Relay pairing slot and proves the relay id it names (#2387). The runtime sets `MovesToRelay`
  (`hubRuntime.movesToRelay`, on the event goroutine, outside the supervisor's `pairMu`) when the phone paired over
  Relay, the active transport is CloudKit and another linked phone has an iCloud route (`state.Store.ICloudRoutes`); a
  failed route read answers true (warn when unsure). The value is fixed at the `sas`: a switch between the `sas` and
  the confirm can leave it stale (known limit). The Mac's pairing sheet (`MobilePairingModel.relayMoveWarning`,
  approved copy, ask #1829) shows "Linking this iPhone moves <Mac> to Relay. iPhones linked over iCloud without Relay
  lose their connection until they subscribe." ("this Mac" for an empty name) under the code, and its **Link** and
  **Refuse** answer the line drawn (`confirm(_:answering:)`), naming its code, `moves_to_relay` and request.
- **A Relay link moves a CloudKit Mac to Relay** (#2191; spec
  `docs/superpowers/specs/2026-11-24-relay-pairing-on-icloud-mac-design.md`; `internal/hub/switcher/relaylink.go`).
  Every code carries `relay_switch: true` (above); a phone takes an iCloud Mac's code over Relay only when it has that
  field (relay-client.md, "The link route rule"). Once a phone linked over a pairing slot pays, the hub accepts a switch
  to Relay through `Switcher.accept`'s path with `by` = that phone (`switched_by` its device id), like a person's
  request; iCloud phones without Relay then lose their connection until they subscribe.
  - **`hub_meta.relay_slot_links`** (`internal/hub/state/relay_slot_links.go`, ask #1827) is the positive "linked over
    Relay" signal, since an empty iCloud user alone cannot tell a slot link from a CloudKit link whose owner was
    unreadable: JSON `{"v": 2, "linked": {id: devices.link_nonce}, "pending": {id: {"nonce": code nonce, "proven":
    bool}}}`, ids uppercase (`v` since #2387: a row without it, written by the builds between #2191 and #2387 whose
    marks never proved a relay id, keeps its pending entries as unproven slot requests, so their route still counts,
    and loses its linked marks; the next write stores v2 and logs the drop once). Its writers
    are `internal/hub/link` only, each in the transaction of the change, under the center's lock: a saved hello writes or
    clears its pending entry, the confirm promotes a proven entry whose nonce matches the linked request (any other link,
    a CloudKit re-link or an unproven slot link, drops the phone from `linked`), a refusal or expiry drops the pending entry, an unlink both. Every
    write prunes entries whose `devices`/`pending_devices` row is gone or names another nonce; an undecodable row reads
    as an error (no candidate) and a writer replaces it with an empty one plus its change. Only phones in `linked` can
    move the Mac. No migration.
  - **A slot hello proves its relay id (#2387).** A slot hello is marked (`proven`) only when its `device` part
    proves the relay id the hello names (`relay_device_id`, `relay_auth_pub`, `relay_id_sig`, the device record's
    `RelayIDProof` for this hub and device; `link.slotRelayIDProof` = `checkRelayIDProof` plus the proven id equal to
    the hello's, run for slot hellos only). Anything less (an older phone's hello without a proof, a proof of another
    id, of another hub or device, a bad signature, no relay id at all) still keeps its slot route in the pending entry
    and waits and links, keeping a named id as an unproven claim, but it is never a candidate and its `sas` event's
    `OverRelay` (so `moves_to_relay`) stays false; a newly saved request logs it once by class (`proves no relay id
    (…): not a Relay link`). Route and mark are apart: `savePending` compares both, so a route change (an unproven
    slot hello then the same hello over CloudKit, which keeps its verified iCloud user, or the other way round) and a
    gained or lost proof each replace the request. Released phones (v0.29.3 and earlier) send no proof, but they
    take a slot only for a code of a Mac already on Relay (their `LinkRoutePolicy` predates #2191), where the mark
    changes nothing, so they lose nothing user-visible.
  - **Who writes `devices.relay_device_id` and who wins (#2387).** A proven slot hello at the confirm
    (`linkPending`, the proven flag read from the request's pending entry) and a proven device record
    (`takeRelayID`) take the id off any row that holds it (`state.ClearRelayDeviceIDTx`, with its admission stamp
    and lapse; only the `relay_auth` key's holder can sign, so between two proofs the later one wins). An unproven
    hello's id is stored only when no other row holds it. An unlink drops the row with its id. Pinned by
    `link/slot_relay_proof_test.go`, `link/slot_relay_route_test.go`, `switcher`'s
    `TestRelayLinkALegacySlotRowIsNoCandidate` and the `device_hello` cases' `slot_relay_link` in
    `hub_contract_cases.json` (Go `TestHelloFixtureRelayIDRule`, Kit `testHelloCasesRoundTrip`).
  - **The candidate** (`relayLinkCandidates`, in `devices` order): `relay_slot_links.linked[id]` equals the row's
    `link_nonce`, the row has a relay id and no iCloud route, and `linked_at > max(stored relay_link_since,
    relayLinkSince(switched_at))`. `relayLinkSince(t)` is the second before `t`'s whole second, and the stored
    `relay_link_since` was already written as `relayLinkSince(start)`: `linked_at` is written at whole seconds, so a
    link confirmed in the start's or the switch's second counts. An unset `relay_link_since` means no candidate.
  - **`hub_meta.relay_link_since`** (spec Q5; RFC 3339, the `switched_at` stamp format) is written once, at the first
    start of a build with the check (`markRelayLinkSince`, only when unset), so a phone linked over a slot before the
    update never moves the Mac (only this build writes `relay_slot_links` either). A failed write is logged (`store`)
    and leaves it unset until a later start. A stamp in the future (the clock ran ahead) is pulled back to
    `relayLinkSince(now)`, never forward; known limit: a phone linked before the update while the clock ran ahead can
    count.
  - **The check** (`checkRelayLink`) runs from `PollOther` (every 30 s, after `checkNoPayer`) only when the switcher
    has `AccountPhones`, the relay and CloudKit, on CloudKit, with no switch pending and no ask waiting. Its throttle
    is in memory: due once a `too_soon` wait has ended and either `RelayLinkSoon` asked, `NoPayerPoll` (5 min) has
    passed since the last read, or a `too_soon` wait ended since it; the first check after a start reads, so a restart
    finishes a switch a crash cut short. With a candidate it makes one fresh account read (`AccountPhones`, bounded by
    the old side's timeout). The check's own `rlMu` is held across the read (one check at a time); the switcher's `s.mu`
    is not, and is taken only for the accept. `ErrNotFresh` is no read and is tried at the next poll; an error, a
    timeout or a list without the phone never counts as paying and moves nothing. A paying candidate (the first in
    `devices` order) is accepted in one transaction (`acceptRelayLink`) that checks again: still on CloudKit, no switch
    pending, no ask, the row still the same link (link nonce, `linked_at`, relay id), still in `relay_slot_links` and
    after the last switch; anything changed defers it to the next poll. `too_soon` retries once its wait ends. Logs,
    classes only: `hub: a phone linked over Relay pays: transport switch to relay accepted`, `hub: a phone linked over
    Relay: switch waits (<class>)` (once per class change).
  - **The kick** (`Switcher.RelayLinkSoon`: marks the next check due, skipping the `NoPayerPoll` throttle but never an
    anti-flap wait, then `Kick`). The runtime calls it on a confirm that linked the phone (`afterConfirm(device,
    linkedNow)`; a refusal or an expired or used code does not) and when an account read newly stamps a linked phone as
    listed (`admission.go`: a slot-linked phone is listed only after its promote). The iCloud account dying after the
    code was shown still switches, with CloudKit held (`applyICloudHold`;
    `TestRelayPairingWhenICloudDiesAfterTheCodeSwitches`).
  - Tests: `sim_relaylink_test.go` (switcher), `relay_link_switch_test.go`, `pair_cloudkit_test.go`,
    `link/relay_slot_links_test.go`, `link/confirm_linked_test.go`, `control_test.go`, `cmd/hub_test.go`.
- **A phone's relay id from its `device` record** (relay client Phase 3b Task 23, R22). An iCloud-linked phone that
  upgrades names its `relay_device_id` in its own `device` record with the `relay_auth` key's proof; the hub stores it
  only when the proof holds, moves the id off any other row that holds it (ask #1005), then counts the phone as paying
  and a reader. See
  [relay-client.md](relay-client.md), "Phase 3b".
- **Desktop's watch events** (`desktop_watch`, besides `status`, `recording_queued`, `pair` and `switched`):
  `typing_request` (`device_id`, `name`: a linked phone newly asks to type, once per request; Desktop posts the
  PROJ-16 notice "Allow "<name>" to type into Claude Code sessions?" while the app is in the background),
  `bring_forward` (`workbench_id`, `session_id`: an applied phone start with `bring_forward`; Desktop brings the
  workbench forward and shows the session) and `devices_changed` (no fields: a link, an unlink from either side or a
  grant changed; Desktop reads `hub status` again, Learn's "iPhone paired"). A headless host has no Desktop
  watching: these events reach nobody and `bring_forward` moves nothing.
- **Desktop never opens `hubstate.db`** (decision 5): every Desktop read is `hub … --json` or the control socket
  (`HubCenter`, `MobileSettingsModel`, `PhoneRecordingQueue`, `HubKeepAwake`). Guard:
  `WatchtowerDesktop/Tests/Core/DesktopNeverOpensTheSidecarTests.swift` refuses every Swift string literal under
  `WatchtowerDesktop/Sources` that names `hubstate.db` or `MobileHub`, with no exception.
- **The Swift hub is deleted** (Task 24). `Services/MobileHub/`, `MobileHubMovedGuard`, `OwnerAwayCenter`/`OwnerAwayPolicy`
  (Go: `internal/hub/platform`, `TestAwayFromThePolicy`) and the tray's CloudKit push forwarding are gone. Each Swift
  hub test is mapped in the Task 24 PR (spec §13 "Ported guards"): most have a Go twin, the obsolete ones are listed
  with their reasons. The two POLICY-03 guards on the `MobileSync = off` wipe of a Swift state not yet handed over
  (`testRetiredOffWipesAPendingSwiftStateAndKeepsSetting`, `testRetiredWipeNeverCreatesOrRepairsKeys`) are retired with no
  Go twin (owner decision, ask #969 Q1): nothing wipes what the Swift hub published to iCloud before the hand-over; those
  records stay in iCloud until the owner handles them (v1 limit). `HubKeyringVectorTests` stays as a standalone ChaChaPoly check of the Swift
  vector `internal/hub/identity/testdata/swift-keyring.json`. Learn's "iPhone paired" signal reads `phones` from
  `hub status --json`.

### The identity store on a desktop host

`identity.ForDesktopHost(st, dir, identity.KeychainUsable)` picks the store once and records it in `hub_meta`
`identity_store` (`keychain` | `file`); later starts follow the record and never re-decide. `KeychainStore` keeps the whole
identity as one generic-password item (service `com.watchtower.hub`, account `identity`; the staged copy is a second item,
`identity.staged`), its data one blob in the identity file's format (`WTHUBID` + version byte, then the four raw keys),
never synchronizable, with every query set to fail instead of prompting. Save, SaveStaged and the promote's write are
each one `SecItemAdd`/`SecItemUpdate`; promote = write the live item from the staged blob, then delete the staged item,
so a crash in between leaves two equal items and a repeat finishes. A staged item that is missing or not a valid blob
reads as nothing staged (SaveStaged overwrites it) and `PromoteStaged` answers `identity.ErrNothingStaged` (wraps
`ErrNoIdentity`) without touching the live item; Task 16 treats it as done when the identity is already adopted. Items
are requested `AfterFirstUnlockThisDeviceOnly`, but the file-based login keychain keeps no accessibility class, so
nothing relies on it. `FileStore` gained the same staged trio (`identity.staged.key`, 0600; promote = one rename; a
malformed staged file is nothing staged too). The probe refuses every service starting with `com.watchtower` (any
case). `KeychainUsable` comes from the string ldflag
`identity.KeychainBuildFlag` (`-X` sets strings only); a plain `go build` defaults to the Keychain.

#### Keychain check (2026-11-01, Task 1 Step 1)

`scripts/hub-keychain-check.sh` (run from a plain Terminal; refuses under an agent marker) builds two `watchtower`
binaries of different versions, signs both as `scripts/build-app.sh` signs `Contents/MacOS/watchtower` (same identity
selection, identifier `watchtower`, hardened runtime, no entitlements), and runs the hidden owner-only
`hub keychain-probe write|read|delete` on a throwaway service: the older build writes, the newer build reads and
deletes, in Terminal and in a temporary user LaunchAgent.

Result on a real Mac (Developer ID identity, unlocked login keychain), both contexts:

| Step | Result |
|---|---|
| older build: write | ok |
| newer build: read | ok, no prompt |
| newer build: delete | `errSecInvalidOwnerEdit` (-25244) |

**Result: fail → file store.** The newer build may read the items (the login keychain's partition list trusts the
team id) but it is not their owner, so it cannot delete them: a hand-over finished by an updated build, an unlink-all
or a reset could not remove the old keys. The data-protection keychain, where `kSecAttrAccessible` would apply, is not
reachable: a binary without a `keychain-access-groups` entitlement gets `errSecMissingEntitlement` (-34018), and the
CLI has no provisioning profile of its own. Both `scripts/build-app.sh` and the `Makefile` therefore pass
`-X watchtower/internal/hub/identity.KeychainBuildFlag=false` (pinned by `scripts/tests/test-build-app-relay.sh`), so a
desktop host keeps its identity in `<hub dir>/identity.key` (0600), like a headless host (owner, ask #807). The guide's
privacy page says so.

## Phase 3 — the iCloud account (ask #969 Q3: as the Swift hub)

- **No usable account** (`no_account`, `restricted`, `temporarily_unavailable`, `no_entitlement`, as the bridge's
  `AccountStatus` reads it at start, each daemon cycle, every 10 minutes and on `Event{account_changed}`) holds the
  CloudKit side (`icloud.go`, hold reason `no_icloud`): CloudKit's processor reads nothing and, while CloudKit is the
  active transport, the publisher publishes nothing and no mailbox pass or share sweep runs. A desktop host on the relay
  goes on publishing there; only CloudKit's mailbox (the switch's standby poll) waits. The next read that finds the
  account available releases it: one full diff and one pass. An account not read yet holds nothing (the bridge
  starts after the hub, so each pass reads it again until a first answer). The reads log once per run of failures
  (again on a class change, and once when an answer ends it); before the first answer a read that finds no bridge
  listening is silent until the second `houseEvery` tick after the bridge's launch (a relaunch starts that over;
  a dropped connection logs at once) (#2192). While
  CloudKit is the active transport the status reads `state: paused`, `reason: no_icloud` (the Swift hub showed itself
  unavailable, "No iCloud account is signed in"): `hub status` adds a line saying so and Settings → Mobile shows
  "Paused until iCloud is available on this Mac. It goes on by itself." above the account's own line. On the relay
  the status keeps `state: running`; the account shows in the `cloudkit` block either way.
- **An account change** (`Event{account_changed}`) and **a zone deleted on the server** (the bridge saw
  `zoneNotFound`/`userDeletedZone`, created the hub's zones again and sends `Event{zones_recreated}`, `frames.json`
  case `event_zones_recreated`) run `resetCloudKit` with CloudKit's processor and the publisher held (reason
  `cloudkit_reset`): `state.WipeSyncState` (the Swift `wipeSyncState`) deletes every `slice_state` row, forgets the
  unpublished work alerts of the current generation within the alert lifetime, bumps `sync_generation` and, for an
  account change only, deletes CloudKit's mailbox token (`zone_tokens` of `relay/<relay id>/*`; a zone deletion keeps
  it, the relay buffer survived); the staged assets go (`forgetStagedAssets`) and the resumed full diff republishes
  and restages everything. The exactly-once ledger, the hub id, `enabled_at` and the keys stay. On a desktop host
  whose active transport is the relay only the mailbox token is reset: the published state is the relay's, and a
  switch to CloudKit republishes under a new epoch anyway; a zone recreated there keeps the staged assets too (an
  account change still removes them). A wipe that fails keeps both held and is retried at each housekeeping run
  (daemon cycle, `houseEvery`) until it succeeds: released unwiped, the full diff would match the old hashes and
  publish nothing into the new zone (in memory: a restart in between forgets it). On an account change the wipe runs
  before the account is read again, and a pass follows at once. The account change still closes the old user's link
  (`link.Center.AccountChanged`). The bridge cannot tell which zone was missing, so a deleted RelayZone alone also
  republishes the data zone once. The bridge creates the zones lazily (on the first `zoneNotFound`), so the
  first-ever CloudKit save of a hub — and the first save into a new account's zones — also reads as a recreation and
  costs one extra full publish (v1 limit; telling a first creation apart needs state the bridge does not keep). No
  sidecar migration: the tables were all there.

### Phase 3 gate record (2026-11-03)

- **Automated (Task 25 Step 1), on `feature/go-hub`:** `make test`, `make lint-all`, `make kit-test`,
  `make mobile-test` (777 tests) and `make relay-interop` (5/5, relay at the pinned `VERSION`) pass. `make test-swift`
  passes class by class after two test-isolation fixes (#646: a pair test reset the inherited `--config` flag; #648:
  `HubDesktopEventsTests` wrote layouts to the runner's defaults). The Task 20 `/dev/entitlement` scenarios move to
  Task 27 with the rest of the switch.
- **Manual (Step 2, M1–M5 + the no-iCloud pause):** not run. The owner closed the check ask (#972) as not a priority
  now; the default taken is to run them on the owner's Mac before `feature/go-hub` merges into main. Until then
  adoption on a real Mac, the downgrade guard and the bridge with Desktop quit are covered by tests only.

## Phase 4 — pushes, indicators, measurements

Plan [`2026-10-31-go-hub-phase-4.md`](../superpowers/plans/2026-10-31-go-hub-phase-4.md) (relay pinned at `bcca870`,
re-checked in its Task 0; the plan's Global Constraints, Decisions and Known limits are the contract).

- **The push envelope** (`internal/hub/secure`, protocol §4.8). `Sealer.AlertPush(key, WorkAlertFields)` seals the
  `ask_alert-<key>` frame as class `alert` under `K_alert[current]`, signed, AAD wire name `alert-push`
  (`AlertPushWireName`) in the data zone. The frame is padded to the 1 KiB bucket (a 1172-byte envelope); a payload
  whose frame does not fit 1024 bytes has its body, then title, then workbench name (ask #968) clipped one grapheme
  cluster at a time with "…", `ErrAlertTooLarge` only when all three are empty and it still does not fit. The final
  bound is `AlertPushMaxEnvelope` = 3021 bytes (relay `MAX_PAYLOAD_BYTES` 4096 − the 67-byte APNs body, base64). The data-zone record keeps the full text (ask #864).
  `secure.WorkAlertFields` is the one JSON shape of the record and the push (the Kit's `WorkAlertPayload` keys).
- **The `chat_answer` push** (iPhone chat, #1791 T7; `internal/hub/chat_turn_watch.go`). Event `chat_answer`
  with the optional `conversation_id` field of `WorkAlertFields`; no ask_alert zone record, the push goes straight
  to `alerts.Pusher.Enqueue` (relay only). Ledger key `chat:<turn_id>:<answer|stopped|approval>`, so each
  (turn, event) is pushed at most once per phone, across restarts. Title = the conversation title clipped at 60;
  body fixed (`Answer ready`, `The answer stopped`, `Waiting for your approval`), never answer text. Sources:
  the runner's `OnTurnEnd` for the hub's own turns (`complete` = answer, `partial`/`error` = stopped), and a
  check on every `data_version` change (plus the chat timer's 5 s backstop) for the Mac's: a `chat_turn_leases`
  row with `owner='desktop'` (main chats only, `context_type IS NULL`, as for every chat push) that disappeared with the turn's assistant row present, and a newly pending
  `agent_actions` row (`trust_at_create='ask'`, chat turn) as the approval case. The first look only records
  (nothing pushes for what happened before the hub started). No push when an `open` `chat_feed_request` for the
  conversation arrived in the last 90 s (`ChatWatches.Open`; a prefetch never counts). The pusher's owner-away and
  paying-slot rules apply as to every work alert.
  `secure.Push` has no exported constructor: only `AlertPush` makes one. Pinned by `go-sealed.json` case `alertPush`
  and the Kit's `GoSealedEnvelopeTests.testGoSealedAlertPushOpensWithAlertOpener`.
- **`send_alert`** (`transport.Alerts`, implemented by the relay transport only; `memfake` and `cloudkit` have none).
  `relay.Transport.SendAlert(ctx, phoneRelayID, secure.Push)` refuses an unsealed push before any I/O and sends the
  envelope only. On this op `NOT_FOUND` is `transport.ErrNoPushToken` and `UNSPECIFIED` "not implemented"
  `transport.ErrPushOff`; the rest maps through `MapError`; `relay.RetryAfter(err)` reads `retry_after_s`.
- **Relay answers `MapError` has no code class for** (#1872). `UNSPECIFIED` "internal error" (the relay failed the
  op: a 200 from the device object's catch around one op, a 500 when the call to the device object threw, a 200 on
  a public op such as login) is `relay.ErrRelayInternal`, which is `transport.ErrUnavailable` (a mailbox pass and
  `set_hub_readers` retry later) with two exceptions: the publisher does not take it as cycle-wide (one op may throw
  alone, so the other kinds still go, #1761), and the alert pusher settles it `expired` (`in_flight`), never resent
  (the push may already be queued). An HTTP status other than 200 whose body carries no protocol error (an empty 5xx
  from the edge) is no answer (`client.Do` fails; unavailable), never a success. The publisher's, the hub's, the
  mailbox processor's and the pusher's log classes name the former `relay_internal` and any other unclassed code
  `relay_<code>` (`relay.CodeClass`) instead of a bare `error`/`other`.
- **The pusher** (`internal/hub/alerts`, wired in `alerts_wiring.go`). The publisher calls
  `slices.Config.OnAlertSaved` once per alert key after its first successful save, only while the relay is the active
  transport (republishes and rotations never; on CloudKit the `sig-` signal path runs instead). `Pusher.Enqueue`
  writes a `pending` row for every target in one short transaction, then queues the sealed push in memory (64 per
  phone, `QueuePerPhone`; more settle `expired`/`overflow`); one sender per phone, the publisher never waits. Targets
  (`pushTargets`, `alerts.Eligible`): linked phones with a relay device id that the last account state holds in a
  paying slot and that the last accepted `set_hub_readers` names. Before every send, retries included, the owner-away
  input is read again (`platform.Away`; back at the Mac → `expired`/`owner_back`). Freshness 5 minutes from the first
  save (`Freshness`). `RATE_LIMITED`/`TRAFFIC_LIMIT_EXCEEDED` retry after `retry_after_s` (1 s default, 60 s cap), a
  relay-coded `UNAVAILABLE` on the next connect (`Pusher.Reconnected`) or after 30 s; `not_paying` and `forbidden`
  run one shared account refresh; `HUB_NOT_VOUCHED` is `forbidden` and the runtime's `noteNotVouched`. A request that
  may have reached the relay with no answer heard (interrupted by `Abandon`/`Stop`, the window's deadline, or a
  transport failure with no relay code) settles `expired`/`in_flight`: never resent, counted as received (ask #970).
  At start every `pending` row settles `expired`/`restart`. A switch toward CloudKit runs `Pusher.Abandon("switched")`
  and `Publisher.Resignal` with the keys it returns: unless the owner is back, each alert still open that some phone
  has not received is saved on CloudKit with its signal. Ledger rows are pruned after 7 days.
- **Outcome classes** (ledger, `hub phones` `alerts`, logs): `accepted` (the relay's `Ok`, not an APNs delivery),
  `no_token`, `not_paying`, `forbidden`, `push_off`, `too_large`, `expired` (reasons `freshness`, `owner_back`,
  `restart`, `switched`, `overflow`, `stopped`, `in_flight`), `failed`. Logs carry ids and classes only (FILES-01).
- **Relay health in the status file** (`relayhealth.go`, through `setStatus`, so every change emits the existing
  `status` watch event). `hub status --json` gains `relay` (absent with no relay origin): `state` `connected`,
  `connecting` or `unavailable` (no connection for 60 s, RC §9's threshold), `since`, `quota_hub` (set by a data-zone
  save refused as over quota, cleared by the next good one), `push_off` (case B: the relay has no push-config signal,
  so the line is set by a `push_off` answer and cleared only by a later `accepted`, `not_paying`, `too_large` or
  `no_token` for any phone, read from the ledger), `last_saved_at` (RFC 3339 rounded down to the minute, or ""). Also
  `paying_phones` (empty unless the relay is active; null = unknown — no hub, no account state yet, or forgotten after
  `HUB_NOT_VOUCHED`; never read as "nobody pays") and `mailbox_full_phones` (per phone, set by a refused write to that
  phone's mailbox and cleared only by a good write to it or by unlinking it, kept in `hub_meta` key
  `mailbox_full_phones`).
- **APNs refusals** (#2837, `docs/superpowers/specs/2026-12-12-push-failure-visible-design.md`). The relay keeps the last
  alert-push APNs outcome per phone (`push_failure`, `push_failure_at` on the account state's `SlotHolder`) and sends
  `CONTROL_KIND_PUSH_HEALTH_CHANGED` when it changes; the transport maps it to `transport.PushHealthChanged` (control
  kind 7) and the runtime re-reads the account state. `relayhealth.go` `apnsFailures` builds `status.json`'s
  `apns_failures` from that read (the time rounded down to the minute); a change fires the Desktop `status` watch event.
  `accepted` in `alert_pushes` still means only that the relay took the push. An older relay sends no such control and
  no field: the map stays empty and nothing is shown. `devices.notifications_off` (hubstate migration 00022) is written
  only from the phone's `device` record (`link/device_record.go`); a flip fires the same watch event. A hub that has not
  migrated to 00022 reads it as 0.
  `apns_failure_at` can be "" while `apns_failure` is set (the relay sent no time: `push_failure_at` 0); the Desktop then
  drops " since …". A refusal clears when Apple accepts the next alert push for that phone: the relay stores an empty
  failure and sends `PUSH_HEALTH_CHANGED`, and the hub rebuilds `apns_failures` on each account-state read, dropping
  empty entries. It also goes when the phone is unlinked, when the hub is off the relay, and while the account state is unknown (`apns_failures` null reads as "" in `hub phones`). It never expires by time, and a new
  reason replaces the old one.
- **Latency samples** (`internal/hub/measure`, RC §10). `Recorder.Applied` for an action applied on its first read
  (a held action measures the phone's gap, not the hub) writes `read_applied`, per record: from the time the processor
  reached the record, not its page. Every sample of an action carries its kind (`latency_samples.kind`). The publisher
  calls `Recorder.Handled` for each kind it handled and each record of it, written or not; the first handling that
  shows a waiting apply writes `nudge_saved` (apply → handling done) and, only when it wrote, `applied_saved` and
  `read_saved`; then the wait is gone. Which handling shows it, the `KindOptions.Measure` rules of the two session
  actions and the known limits are in live-link.md → R7. Waiting applies are in memory (256 at most). `Recorder.EventRead` writes `event_read`
  (`transport.Event.ArrivedAt`, stamped by each transport's `emit`, → the start of the read it triggers: the
  processor's `PassEvent` stamps it after the own-echo check, so the hub's own echoes are not timed, and only when
  that read reached the mailbox — a page, maybe empty, or the inline record it applies without a read; an event an
  earlier read already took reads nothing and gives no sample. An event the processor does not narrow to one phone's
  own mailbox — another zone, or a transport that is not an `EventPuller` — is stamped as its full pass starts). `hub diagnostics` reads both groupings in one read-only transaction; a
  sidecar not yet at 00018 gives the all-kinds rows only. An
  apply stops waiting once a handling closed it, or after `SaveWait` (60 s). Batched once a second, never
  inside a pass transaction; pruned once a minute to 7 days and 20 000 rows. Nothing leaves the device; the 500 ms
  line reads the relay p50 of `read_saved` (the all-kinds row).
- **Desktop.** Settings → Mobile shows the Relay row (connection, push-off, storage-full lines) and per-phone lines
  (mailbox full, free phone on a relay hub, not applied on this Mac's side, notifications not set up / last alert sent
  to relay) from `hub status|phones --json` (`MobileHubCLI`, `MobileSettingsModel+Indicators.swift`), and
  **Diagnostics**, a read-only sheet over `hub diagnostics --days 7 --json` (`MobileDiagnosticsModel`). The strings
  and their tones are in mobile-companion.md → Hub → Desktop over the hub.

### Relay ops per action (ask #976)

The relay limits each device to 50 ops/s (burst 100). A full pass per mailbox event read every linked phone's mailbox,
and the hub's own echoes came back as events (the relay tells the writer too), so an applied action cost about six ops
and a burst of 8–10 actions/s ran into `rate_limited`. Now:

- **One mailbox per event.** `actions.Processor.PassEvent` reads only the phone's own mailbox the event names (its held
  actions next in line first, as Pass does), then writes the queues; an event for any other zone, the shared
  `RelayZone` or a transport that is not an `EventPuller` runs `Pass`. The runtime's 30 s backstop still runs `Pass`
  over every mailbox, and an event pass does not move its timer. So a phone whose mailbox read failed is read again at
  its own next event or the next backstop pass, not at another phone's event as before. An event pass the batch
  limit stopped goes on with its own mailbox only (`runPass` runs the same event again, which reads on from the
  stored token, up to 10 times) and kicks the worker's `Pass` for the other mailboxes and queues at once, so the
  event lane never reads every mailbox and a slow unrelated phone does not delay later mailbox events.
- **Mailbox events on their own lane (live link R4).** The runtime's `eventLane` goroutine reads the transports'
  events: a mailbox zone's write (no error, control, resync or CloudKit bridge flag) runs its `PassEvent` there at
  once, and any other plain zone write (the hub's own data-zone echoes, one per slice save) ends there; the lane
  also sets the relay's reachability from every event in arrival order (`noteReach`: an error not tied to a zone
  → unreachable, a zone write or `PullNow` → reachable), so an error still waiting for `work()` never overrides a
  later write. Link upkeep's resubscription clears an outage only when the relay confirmed it: one the relay
  client only queued while disconnected (`transport.ErrWatchQueued`) marks the zone watched and says nothing of
  reach; errors, controls, resyncs, pairing and the bridge's events go to `work()` in order (a
  64-event hand-off), which keeps the backstop pass, link upkeep, the soon tick and housekeeping. A mailbox write may
  overtake an event still waiting in the hand-off (a pass reads the current links, so nothing it decides depends on
  that order). The CloudKit account read and `SweepShares` run with `work()`'s passes only (the sweep acts on its due
  marks outside its lock); `laneMu` guards `lastPass`, the one runtime field both write. Passes may now run at once,
  so the processor's locks are split: a mailbox zone's read → apply → token move holds that zone's own lock
  (`boxLock`), so the lane and the backstop never read one mailbox together and its token only moves forward, while
  another mailbox's read goes on; `Processor.mu` is held only while a page's records (and the held actions) are
  applied, never across a mailbox write, nor across a read but the read back of held recording uploads after a
  restart (`recoverHeld`); each control queue's writes hold that queue's own flush lock (`flushLock`), so one mailbox's
  write never waits for another's, and an event pass writes its own mailbox's queue only (the passes write the
  rest). `LateEcho` decides under `mu` and writes with `mu` released but `run` held shared, so `PauseFor` returns
  only after a late echo already past its pause check has written; that write is bounded by
  `LateEchoWriteTimeout` (30 s, the transports' per-op bound: a held line's writer has no deadline), an unwritten
  echo staying queued for the next pass. Lock order: `run` (shared by passes and `FlushControls`, exclusive for
  `Hygiene` and `PauseFor`'s wait), a mailbox's lock, `mu`, a queue's flush lock. A pass nudges the slice kinds it
  applied (`PublishNow`) before it writes the queued echoes, so the slices' save starts ahead of the applied echo's.
  v1 limits: the daily `Hygiene` holds every pass, the lane's included, while it runs (on CloudKit, its RelayZone
  sweep); CloudKit's shared `RelayZone` is read under one lock for every phone. A claim's `received` echo is
  written with `mu` released (the action is begun in the ledger and its mailbox's lock is held, so nothing else
  decides it; the handler still runs after the write), so another mailbox's apply never waits for that write.
- **No read when the event says it all** (`relay.Transport.PullEvent`; zone seqs grow by one per write, so the seqs
  between the stored token and the event's `seq` are exactly the writes not read yet). Already read (`seq` ≤ token):
  nothing. Every seq after the token is one the hub's own `Save` got (`OwnWrites`; kept per zone in memory, at most
  256, forgotten once the token passes them; a restart forgets them and the hub reads again): the event pass does
  nothing at all (`PassReport.OwnEcho`: no read, no queue write, and the runtime neither stamps a phone contact nor
  kicks the other transport's poll); the token passes those seqs with the next read. The event carries records inline
  (live link R3, #1992: relay `ZoneChanged.records`, every record of a save within a 256 KiB framed budget, split by
  record into several events above it; from a relay without the `records_inline` capability only the old single
  `record`, one-record saves ≤ 64 KiB) and they run without a gap up to its seq from at or before the first seq after
  the token that is not the hub's own: one page of those records is applied (the hub's own and already read ones left
  out), then the token moves. Anything else — a seq the records do not cover (an event lost before this one), no
  inline records (a delete, a merged event, a record over the budget), the resync marker (seq 0), a zone never read
  (token 0) — is `Pull` of that zone. The hub does not look at `HelloOk.capabilities`: an event without records reads,
  whichever relay sent it. An own
  write never stands for a write it may hide, and one whose event overtakes its `Save`'s answer is read, never
  skipped. A mailbox whose last read stopped on an error (a claim whose done transaction failed among them) is read
  with `Pull` at its next event, its own writes not skipped (`Processor.unread`), so the hub's own `received` echo of
  a begun action is read back and settled `outcome_unknown`. `transport.Event` carries `Seq` and `Inline`.
- **One save per mailbox.** `flushMailbox` writes the mailbox's queued echoes and controls in one `Save` (in queue
  order, at most 50 rows per call) and settles each row by its outcome as before. The queued echoes of one record (a
  held echo and the final one, a received echo and the final one) are folded into one row first — the last echo's
  content at its place, under the last one's precondition when it names a record version, else the latest one an
  earlier echo names — so one batch never writes a record twice and a partly written batch cannot leave an older echo
  over a newer one; the folded rows leave the queue with it. An echo that meets the hub's own older record is
  written over it in one more `Save`, together with every row after it that landed, so the phone's feed keeps the
  queue order; a conflict with the hub's own identical record means it landed in an earlier, partly written batch
  (done). A `Save` refused as a whole may have written part of the batch: nothing is settled, the first row is marked
  failed, and the next pass reads the mailbox before it writes again. A whole-batch refusal for good is retried row
  by row so only the refused row is dropped. The `received` echo of a claim still goes out before its handler runs.
- **relaytest** announces each write call per zone as the relay does (relay `zone.ts` `announce`), to the writer too:
  the saved records go in `records`, split by record where their framed sizes pass 256 KiB, a record over that alone
  in a bare event at its seq, a delete as one bare event at the zone's last seq; the old single `record` with an event
  of one record ≤ 64 KiB; `HelloOk.capabilities` = `records_inline`. The relay's merging of a slow recipient's waiting
  changes is not modelled. `DisableRecordsInline` makes it a relay before the capability (no capability, only the
  single `record` of a one-record call).

Measured with `TestMeasure_HubLatencyOverTheStand` (200 actions, local stand, hub ops counted on its HTTP client; the
1 s run includes the test's 1 s link and backstop cadence, about three reads and two other ops per second):

| Run | ops/action before → after | `changes` | `save` | `rate_limited` lines | failed passes | p50/p90 `read_saved` |
|---|---|---|---|---|---|---|
| back to back | 5.87 → 2.83 | 3.71 → 1.19 | 1.98 → 1.50 | 299 → 0 | 147 → 0 | 90/257 → 83/144 ms |
| back to back | 5.51 → 2.84 | 3.56 → 1.20 | 1.79 → 1.50 | 225 → 0 | 107 → 0 | 94/510 → 75/139 ms |
| 1 s gap | 11.44 → 9.40 | 6.22 → 4.19 | 3.07 → 3.07 | 0 → 0 | 0 → 0 | 10/11 → 9/11 ms |

### Known limits (phase 4)

- The push-off line appears only after a first `send_alert` and leaves with the 7-day prune.
- The local stand has no APNs: CI and local runs see only `push_off`; a real push needs relay staging with APNs and
  the phone's `register_push` and inline open (relay client spec Phase 4, plan Task 12).
- `accepted` is not a delivery: the relay keeps at most 4 alerts in flight per phone and cancels the oldest, and APNs
  may drop one.
- A save the relay refuses whole names every zone in its batch; the hub's mailbox writes save one mailbox's queue per
  call, so in practice only the refused phone is flagged.
- An alert raised before the first readers sync succeeded, or between a phone's admission and the next readers sync,
  is not pushed to that phone (it still reaches the replica).
- A crash during a switch toward CloudKit leaves queued pushes `pending`: they settle `expired`/`restart` at the next
  start and get no CloudKit signal.
- An alert sealed in an epoch the phone's alert material no longer holds does not open; the notification extension
  shows the generic notification.

## Relay key rotation (relay client Phase 5, ask #1066/#1067)

On a relay route the keyring rotates every 7 days (`relayRotationAge`; 90 days on iCloud). A phone's `epoch_ack.next_kx` is stored as `devices.kx_offer`/`kx_offer_epoch` (only on the relay, only while not lapsed); at the rotation the hub draws `hub_eph` per offering phone, seals the derived keys as `epoch_relay_keys`, clears `hub_eph`, and sends a keybox sealed to the offer (`KeyboxRecipient`, `relay_kx`/`previous_relay_kx`), in the data zone for timer rotations. A free phone gets a grant and no keys on the relay. Erasure runs only on epochs that began on the relay (`hub_epochs.on_relay`). Each republish after a rotation logs `hub: rotation republish: complete|interrupted|resumed, N records, B asset bytes, E envelope bytes, D s`. Limits: see relay-client.md "Phase 5 limits".

## Hub kind and board columns (2026-11-15, #1783, #1781)

- The heartbeat carries an optional `hub_kind` (`wire.HubKindMac` = `mac` in a desktop host's live mode, else
  `server`). The phone reads it to word its allow steps: the Mac app's Settings → Mobile for `mac` or a hub that sends
  no kind, `watchtower hub allow <phone id> typing|start_sessions|permissions` otherwise. A `device_not_allowed`
  refusal follows the same kind (`handlers.Deps.ServerHost`, from `hubKindOf`). Phone-facing hub messages call the hub
  "your tower" ("Answered on your tower", "Too late — answer on your tower"; PROJ-21 amended, ask #1322).
- The workbench record carries an optional `board_columns` (the workbench's Kanban column titles in order, from
  `workbench_board_columns`) for the phone's board lanes; an older phone ignores it.

## iPhone chat (2026-11-15, board #1791)

**Superseded in part (unified chat, 2026-11-16, [unified-chat.md](unified-chat.md)):** the runner `internal/hub/chatrun` and its pool of 2 are now the daemon's chat engine (`internal/chatengine`, one pool of 3 for the Mac and the phone), the hub calls it in-process as an adapter (`hub.Options.ChatEngine`) and no longer watches `chat_*` tables, and the lease watch, `desktop_too_old` and the heartbeat's `chat_lease` flag are gone (the flag is accepted and ignored for one release). The text below describes the 2026-11-15 design.

The hub runs phone-started chat turns: `internal/chatstore` (the Go turn store) and `internal/hub/chatrun` (a pool of 2 `ai session` processes, started at hub start with a sweep of orphan groups and dead leases, closed first at hub stop). A turn's rows are written by the lease holder's store, Swift or Go (`chat_turn_leases`, migration 00189). The ten `chat_*` kinds and the `chat_attachment` frame are registered in `handlers.Register`; the `chat` grant (`hub allow <device> chat [--revoke]`, sidecar migration 00017) is on by default; the heartbeat carries `capabilities.chat` and `chat_reason`; `hub desktop heartbeat --chat-lease 0|1` and the control socket's `chat_lease` tell the hub the Desktop honours the lease. Full note: [iphone-chat.md](iphone-chat.md); push: the `chat_answer` paragraph in Phase 4 above.

## Phone Inbox (2026-11-16, #1170)

The hub publishes the Inbox the Mac draws (mobile Inbox spec §6; `docs/features/inbox-core.md` for the feed and its writes), through the daemon's own tower: `runSyncDaemon` builds one `*tower.Tower` (`newDaemonTower`), serves it on the socket and hands it to `startGoHub` (`hub.Options.Tower`).

- **Slices.** `sources.InboxSource` (only under `MobileSync` `allowed`, and only with a tower) builds one feed per cycle — `inbox.feed` through `Tower.Call` as the hub, `limit: 300` (`PhoneInboxLimit`), `clip: true` — outside any write transaction, shared by the three kinds of one cycle (a build older than 5 s is not shared): `inbox_folder-<id>` (the `api.Folder` JSON plus `more`, the cards the cap left out, `more_waiting`, how many of those wait on the owner — both summed over the folder's `Feed.More` entries, the earlier fold's included —, and `card_ids`, its cards' ids in the feed's order — the replica keeps no publish order, and card records stay order-free so a new card changes only its own record and its folder's; hidden folders flagged, the phone's screen models hide them), `inbox_card-<id>` (the `api.Card` JSON) and `inbox_brief_day-<yyyy-MM-dd>` (#2427): the full day card of each of the root brief card's first `PhoneBriefDays` (7) `legacy.history` dates — today's day is the root `inbox_card-brief-<date>`, never repeated — each an `inbox.feed` `day` request through the same tower (`folder` = the brief card's, clipped, no Mac-only card, the tower reading at its own clock and zone for the root and the days alike), published like a card (projected legacy section, budget, fallback; a trimmed brief card keeps its `history` and `history_more`, so the root still lists the days the records hold). A card whose payload is past the envelope budget is published as a too-large notice (`inboxfeed.TooLargeSentence`, its ids, title, time and flags; no blocks, actions or approval), so one card never fails the kind. A failed root build fails all three kinds for the cycle, which keep their last records (the publisher logs the class); a failed day build fails `inbox_brief_day` alone, whole, so no day leaves on a partial set. No root brief card (no day left) means no `inbox_brief_day` record; the brief's feature switches only drop today's placeholder, so the days the tower still lists stay, as on the Mac. The day window and `group` move at local midnight with no write: the publisher's 60 s full diff (`FullDiffEvery`) rebuilds them. The day items are remembered while their key holds — the date of the root build on the hub's clock, the brief card's folder and the seven History rows' dates, read flags, stamps and titles —, the build was complete (one item per date asked), they are younger than 10 minutes (`briefDaysMaxAge`, the net with no change watch: about 10 minutes plus one full-diff period) and the nudges allow. The publisher tells a `slices.NudgedSource` before it marks its kind: `PublishNow` (an applied `inbox_act`'s nudges) is a hard nudge, which voids the memo at once; `PublishSoon` (the change watch, which marks every database kind on any commit, and the republishes) is soft, which the memo outlives while it is younger than 60 s (`briefDaysSoftAge`), so the daemon's own writes do not rebuild the seven every cycle. A Mac or other-process edit to a past day therefore shows on the phone within about 60 s plus up to one full-diff period (`FullDiffEvery`, so about 2 minutes at worst); a phone action, on the next cycle. The three Inbox sources keep two counters (hard, soft); a build remembers both as it began, so a nudge during it counts against its result (a hard one voids it, a soft one after 60 s) and none is lost. Telling before marking means a cycle that takes the mark always sees the count moved. A key change, a hard nudge, a soft one past 60 s, the age or a failed build builds the seven again; an idle full diff costs one root build. `ChangeTables` maps every table of `inboxfeed.ChangeTables` to the three kinds, and `inbox_act` nudges all three. Under `workbench_only` no Inbox kind is built and the switch deletes their records (POLICY-03).
- **Legacy cards.** A legacy card keeps its typed section (`legacy.items` with UTC `stamp`/`end`: the phone draws plan times in its own zone) and carries it as a block document too; a card past the budget keeps only the document. `inboxlegacy.Project(section)` turns a legacy section into a block document validated with `blocks.Options{BuiltIn: true, PlanItemRefs: true}` (`PlanItemRefs` admits the `plan_item` ref, hub only, never a script): Morning brief as a "Plan · done of all" heading with its items (`plan_item` refs, "✓ " on a done one, no clock time) and an "Attention" heading with its lines (danger when high); Track my threads as the active tracks (`track` refs, "N new" as an accent badge) and a "Stopped · N" list; Idea finder as "To judge · N" and "Recent"; Thread briefs as one row per brief (its `action` ref); Messages as "N waiting · Mentions, DMs and replies" and "On your Mac". A list past the caps keeps its first rows and adds "N more on your Mac"; a section that does not project carries "Open it on your Mac." (`inboxlegacy.Unprojected`).
- **Capability.** The heartbeat's `capabilities.inbox` is `on` under `allowed`, else `policy_off` with `inbox_reason: policy`; a hub without a tower sends no key (an older hub).
- **`inbox_act`.** Params are the generated `inbox.act` request. The handler checks the grant `inboxfeed.ActGrant` names (`permissions` → `PermissionsAllowed`, `typing` → `TypingAllowed`, refusals worded through `withServerAllowStep`), then calls `inbox.act` with `Origin{Transport: "hub", Device}` — never the socket's signed-Desktop gate. `ok` is applied with the act's result; `refused` is failed with the tower's sentence and `result.code` (`not_found`; `changed`/`args_changed`/`reply_waiting` → `conflict`; `not_permitted`/`unsupported` → `not_supported`); `unknown` is `outcome_unknown`. It nudges `inbox_card`, `inbox_folder` and `inbox_brief_day`, and is refused `not_supported` under `workbench_only` or without a tower.
- **Exactly once.** `actions.KindOptions.NonIdempotentFor` decides per action from its params: `inbox_act` claims approve, approve_all, retry, every press and Run Now begun before the handler (`inboxfeed.ActIdempotent`), so a hub stopped mid-apply answers `outcome_unknown` and never runs them again; a guarded verb is dispatched again after a restart and the tower's ledger answers its stored result. The table is pinned in `hub_contract_cases.json` (`inbox_act_idempotency`, read by Go and the Kit).
- **Background applies.** A phone approve answers `applying` after the decision; the tool runs on the daemon's `towerBackground` (`ActDeps.Background`), which the daemon waits for, at most 30 s, after the hub and the socket stopped and before the database closes.

## Watchman from the phone: `watchman_act` (2026-12-10, #2730)

One action kind carries Watchman's tower commands (`handlers/watchman_act.go`): params `{command, params}`, `params` being
the command's generated request. `watchmanCommands` is a closed table command → grant (`permissions` or `chat`) and
idempotency; `watchman.settings_set` and `watchman.merged` are in it, both `permissions` and idempotent, and a new command
is one more row. The handler reads the device row at each call and passes the grants it holds in `tower.Origin.Grants`.
The console chat's four taps (#2811: `orchestrator.undo`, `.confirm`, `.clear`, `.now_refresh`) were removed by #3058, with
the `orchestrator_chat` slice and the six `orchestrator.*` tower commands: a tap from an older phone answers `unsupported`
("The project console was removed — talk to Watchman in a session's goal chat on your Mac"), as does a `tune_turn`
in the `orchestrator` context. `watchman.merged` stays, and the hub still publishes `orchestrator_feed` (watchman and merge entries only, through a record allowlist) and
`orchestrator_setup`. A phone ignores a leftover `orchestrator_chat` record: the Kit has no such kind, so it is stored and
never shown.

- **Refusals**, nothing written: a missing grant `device_not_allowed`; an unreadable device row `write_failed`; a command
  outside the table, no tower or `MobileSync` `off` `not_supported`; unreadable params `invalid_params`. The tower's own
  refusal maps as for `inbox_act` (its sentence, `result.code`). `workbench_only` keeps the kind for the `watchman.*`
  rows.
- **No result when applied.** The processor repeats a stored outcome without asking the handler, so after a revoke it would
  still hand out what the result held (`prev`, the old goal).
- **A 10-minute window** (`watchmanActMaxAge`, the whole kind): a save made while the Mac was away is answered `expired`
  instead of overriding a newer choice made on the Mac. The phone stops waiting after the same time
  (`WatchmanSettingsModel.answerWindow`; change both together) and withdraws the action from its outbox if it can. A Retry
  is a new action dated at its tap. The age is counted from the phone's clock, which may run `MaxClockSkew` (300 s) ahead:
  a save that could not be withdrawn (already sent, or sent without ordered actions) can still be applied up to that long
  after the phone gave up.

## Notification settings from the phone: `notification_settings` and `notifications_act` (2026-12-20)

- **Slice `notification_settings`**, one record `notification_settings-tower` (`sources/notification_settings.go`): the
  payload is the `notifications.get` result read through the daemon's tower as the hub (`api.NotificationsState`: the
  catalog with every kind's routes, the global rules, `linked_phones`, `phone_limited_to_agents`). Published under both
  MobileSync modes (it is in `WorkbenchOnlyKinds`), rebuilt on every read (no gap), dirtied by `notification_routes` and
  `notification_settings` (`ChangeTables`). No tower, no source.
- **Phone facts.** The daemon's `notify.PhoneCounter` and `notify.PhoneScope` (`Options.PhoneCounter`/`PhoneScope`, the
  ones `cmd/sync.go` hands its tower) are set by a starting hub before its publisher runs: the count reads the sidecar's
  linked devices, the scope is `true` under `workbench_only`. A stopped hub sets 0 and `false`. A mode change restarts the
  hub, so the new run's first cycle republishes the record with the new scope.
- **Action `notifications_act`** (`handlers/notifications_act.go`, the `watchman_act` pattern): params `{command,
  params}`; listed are `notifications.set_route`, `notifications.set_category` and `notifications.set_settings`, all
  `permissions` and idempotent (`notifications.reset` is the Mac's). Hub refusals: a command outside the list
  `not_supported` "Update Watchtower on your tower to do this from the phone"; no grant `device_not_allowed` "This iPhone
  is not allowed to change notification settings"; unreadable params `invalid_params`; `MobileSync` `off` or no tower
  `not_supported`. The tower checks the grant again and keeps the phone to its own routes and the global rules; its
  refusals pass through as for `inbox_act`. The window is `watchmanActMaxAge` (10 min); the applied echo has no result
  and the kind nudges `notification_settings`.
- **`linked_phones` in the `notification_settings` record refreshes on a settings change or a hub restart** (a link or
  unlink alone does not republish it).
- **The phone rules** (`internal/hub/notify_rule.go`, `sources.NotifyRule`): `Phone(kind, now)` is `notify.Resolve` for
  the phone in the Mac's local time, `Mode` the settings' `phone_mode`, `Snapshot` both read once for a whole pass. The
  tables are read on every call, so a change on the Mac or the phone applies to the next alert; an unreadable store
  answers the defaults (deliver, mode `away`) and logs once per run.
- **`phone_mode` in the away gates.** `always` skips all three: the `ask_alert` slice's `awaySince` (the owner reads
  away from the mode's first pass, `hub_meta` `notify_always_since`, so only stops beginning at or after it push — not
  retroactive), the 30-minute departure window of `pushesWhileAway`, and the pusher's `owner_back` re-check (the
  pusher's and `Publisher.Resignal`'s `Away` is `modeAway`, which reads the mode at each send). A pass in mode `away`
  removes `notify_always_since`, so the next switch is not retroactive either; back in `away` while away, still-open
  never-muted asks push as on a normal departure.
- **The muted ledger.** An alert `Resolve` refuses when it would push (`paused`, `route_off`, `quiet`) is noted in the
  `work_alerts` ledger as `muted-<key>` (seen, never pushed) and is never pushed later; `agent.chat_answer` is gated the
  same way in `chatPushWatch` before `Pusher.Enqueue`. `WipeSyncState` keeps `muted-` rows.
- **The notice input** (`sources/notice_input.go`, the `ask_alert` source's second input; the publisher works per slice
  kind, so it is not a source of its own): reads `notification_events` page by page (200 rows) after the watermark
  `hub_meta` `notice_watermark` = `(created_at, key)` (rowids can be reused after the 7-day prune), from 5 minutes
  before it (`noticeLookback` = `alerts.Freshness`: a row committed late by another process is still read; the ledger
  keeps each `ntc-<key>` decided once). At first sight a row is skipped when its kind is unknown, not phone-capable, or
  not of category `agents` under `workbench_only`; noted seen-only when older than 5 minutes, refused by the phone
  rules, or met while the owner is at the Mac in mode `away`; else pushed. Pushed rows within 7 days of the current
  generation are records `ask_alert-ntc-<key>`, event `notice`. An unreadable watermark restarts at now less the
  lookback (logged once); a failing notice input keeps the published `ntc-` records (`keptNotices`) instead of
  withdrawing them. `WipeSyncState` moves a `ntc-` row pushed within the freshness window before the wipe and never
  saved into the new generation; older ones stay.

## A failing publish is visible (2026-11-16, #1873, asks #1396/#1398)

- **The log names the reason.** A failed publish cycle, a kind's source read, a phone's mailbox read and the relay readers sync log a
  content-free reason after their class (`internal/hub/logreason`): the relay's error code when the chain carries one
  (`other: relay code CONFLICT`), else the deepest typed Go error (`unavailable: *net.OpError`), else `untyped` —
  never the error's text. The cycle line lists the kinds it retries (`kinds retried: owner_ask, target`), not those a
  pause cut off. Each of the
  lines goes through a `logreason.Limiter` (one per publisher, processor and hub runtime): the first copy is logged,
  then at most one per `logreason.RepeatEvery` (10 min) with "(repeated N more times over 10m0s)"; a different line
  logs at once. The cycle line is keyed by its reason alone (the kinds retried vary through one outage), the mailbox
  line by device and reason, the source line by kind and reason; a line that stops repeating loses its held-back count.
- **`hub status` text** shows a relay that is not connected: `hub: running, relay unavailable since 15:22 (last saved
  15:20), 1 phone(s)` (local time, the date when not today; "never saved since the hub started" before the first
  save). `--json` already carried `relay.state`/`since`/`last_saved_at`; Settings → Mobile's Relay row already reads
  them ("Relay unavailable for <N> min.", "Connected · last change delivered … ago").
- **Heartbeat `background_ai`** (optional string, #1886): `allowed`, `paused` (the owner's answer, or none yet) or
  `organization` (paused by the AllowBackgroundAI policy). `runtime.go`'s `backgroundAIValue(aiconsent.Current())`
  feeds `HeartbeatFacts.BackgroundAI` (nil or empty = absent); a change restamps the heartbeat at once, as `caps`
  does. The Kit's `HeartbeatPayload.backgroundAI` is `BackgroundAIStatus?`; an absent key (an older hub) and an
  unknown value read as nil.
- **Heartbeat `stuck_since`** (optional Unix seconds): when the oldest kind whose last attempt did not go through
  whole first failed — a failed save or source read, or a record the cycle skipped (oversized, unsealable, refused by
  the transport). `Publisher.StuckSince` keeps it per kind (`slices/stuck.go`) until an attempt goes through whole; an
  epoch rotation's abort counts neither way, and a source's `ErrKeepPublished` is no failure. The heartbeat restamps at
  once when the value changes. `last_publish_at` keeps its meaning (moves when any kind finished). The phone's use of
  it is in [mobile-companion.md](mobile-companion.md) ("The data's age").
- **The heartbeat's stamp does not wait** (#3865). The heartbeat is the first kind of `publishOrder`, ahead of the
  urgent kinds, so no other kind's slow read or save delays its stamp; it is not one of `UrgentKinds`, and a newly
  linked phone's cycle still publishes the urgent kinds before it (`fillOrder`). Its accounts read of the main database
  ends after `heartbeatAccountsTimeout` (5 s). On a timeout, as on a read error, the stamp goes out with the accounts
  last read (none on a hub that has not read them since its start), logged once per streak, and the next good read
  restamps with the new ones. A pause or a stop during the read stamps nothing. A kind that turns stuck later in the
  cycle marks the heartbeat for the next one.
  - **A failing heartbeat on the relay goes last.** It is first only while it is healthy. When its own save failed
    with `unavailable` (the call, or its one record's outcome) or `hub_quota`, it takes the place of any failing kind
    (`Publisher.alone`): after the urgent kinds and the batch, until it is saved once. So only the first cycle that
    meets the failure stops before the other kinds. Tests: `internal/hub/slices/batch_pause_test.go`.
  - Known limit: CloudKit cycles and a newly linked phone's cycles do not reorder. A phone stays newly linked until
    one cycle completes with no error, so a heartbeat that keeps failing keeps its cycles newly linked; the other
    kinds then go only in the cycles `Run` runs while the heartbeat waits out its retry. If CloudKit refuses the
    heartbeat's record alone as `unavailable` every time (an error with no class of its own), the write counts as
    refused whole and the cycle stops before every other kind, the urgent ones included; in a newly linked phone's
    cycle it stops after the urgent kinds. The log names the record and the code.
  - **End of the cycle.** When the restamp falls due while the later kinds run, the same cycle publishes the heartbeat
    once more at its end (`heartbeatDueAgain`; it reads the clock and the always-on link state, not the main
    database, so a cycle with no restamp due reads the accounts once). That stamp carries this cycle's
    `last_publish_at`, which stays moved if a pause or a stop then cuts the end's own try. A cycle that a pause, a
    stop, a rotation or a refusal of the whole transport ends early does not, nor does one whose first try was
    deferred, failed or refused (its record alone too): that waits for its own time.
  - **Writers.** The publisher's cycle is the only one that stamps, and cycles run one at a time, so the later stamp
    wins: the end's over the start's. A nudge cycle between two full diffs stamps only if it was asked for the
    heartbeat.
  - **Cost and limits.** While the main database is starved every full diff spends up to 5 s on the accounts read
    before the first urgent kind (an ask nudged in that window waits up to 5 s more), and up to 5 s more at its end
    when it stamps there. The 5 s cover the wait for the connection, not a block inside the preparation of a statement:
    the driver's prepare does not observe the context. That is a known limit.
  - Tests: `internal/hub/slices/heartbeat_first_test.go`.
- **Heartbeat copy** (board #2771, first-load hint #3549). The data zone's `heartbeat` is restamped all night, so in
  a long log it sits near the end and a phone coming back reads it at the tail of its pull. The publisher's `OnSaved` (composed in `runtime.go`,
  `onSavedWith`; the session chat's callback still runs first) calls `HeartbeatCopier.Notify(stamp)` with
  `HeartbeatSource.Stamped()`, the saved payload's `UpdatedAt`, after each saved restamp. `HeartbeatCopier.Refresh()`
  sends one more copy of that saved stamp when only the hint moved (none before a first saved heartbeat): the count is
  taken, `ready` turns true or `missing` changes (`OnFirstLoad`), a `device_grant` is saved (a second phone), the
  hub's gate is released, or a transport switch ends without a rotation (`OnKept`). Neither call blocks (both run under
  the publisher's cycle lock); whatever is asked while a copy runs folds into one more copy with the newest stamp.
  `HeartbeatCopier.Run`, one goroutine on the hub's context and the only writer of the copies, calls
  `Processor.CopyHeartbeat`: for every linked relay phone it seals one record, plain name `heartbeat`, kind
  `heartbeat`, payload `wire.HeartbeatStamp` (`{"updated_at", "first_load"?}`), hub -> phone in the epoch the phone is
  known to open (`Config.HeldEpoch`), and saves it into that phone's mailbox as an upsert (`ExpectNone`: one live record
  per mailbox), one bounded save per phone (`HeartbeatCopyWriteTimeout`). The hint is read at copy time and gets that
  phone's own link nonce; a mailbox with no link nonce gets no hint. A phone known to open no epoch is skipped, and so
  is one whose approved epoch left retention before the seal (`ErrEpochNotAccepted`: a phone built before the copy's
  exception would hold its relay feed on a record it cannot open yet; a current one drops such a copy). Only on the
  relay route: a paused or standby processor, CloudKit and CloudKit's shared `RelayZone` get no copy.
  A copy that missed a phone is tried again after 5 s, 30 s and 2 min, for the failed and skipped phones only; a copy
  that failed as a whole, or went without its hint, goes to every phone again. Then it waits for the next notify or
  refresh (at least every `HeartbeatInterval`, 15 min), which wins over a waiting retry. Failures are logged once per
  streak; a restarted hub copies at its first restamp. A save refused with `ErrEntitlementInactive` is reported to the
  switcher, as a queued mailbox write's is. `secure.relayKinds` gains `heartbeat`. The phone's side is in
  [relay-client.md](relay-client.md) ("Heartbeat copy in the mailbox"). Tests: `internal/hub/heartbeat_copier_test.go`,
  `internal/hub/actions/heartbeat_copy_test.go`, `internal/hub/heartbeat_copy_runtime_test.go`.
- **First-load hint** (#3549, spec `docs/superpowers/specs/2026-12-24-phone-first-sync-design.md`,
  `internal/hub/slices/first_load.go`). While no phone is linked only the unlinked kinds are published, so the first
  linked cycle fills the zone while the phone already pulls it. The heartbeat carries `capabilities.first_load: "on"`,
  and each copy carries `first_load: {link, epoch, ready, kinds?, missing?}`. The fill lives in memory, written by the
  publisher's cycle only.
  - **Count.** A newly linked cycle publishes the urgent kinds and the heartbeat first, reads the sources of the other
    kinds once and counts the items, then publishes the rest. A source whose read fails is left out. The urgent kinds
    and the heartbeat are counted from `slice_state` (`Store.SliceCounts`), and so is every kind once ready, or in a
    fill that a rotation began after a ready one. `device_grant` is never counted: the zone holds a keybox per phone and
    a phone stores only its own, so two phones would never reach the total. Another transport's zone sends no count until
    it is full.
  - **Ready.** Cleared by a cycle with no phone linked, a key rotation or a changed transport; right after a rotation
    or a switch `FirstLoad()` already says false. A kind goes through, or holds `ready`:

    | Outcome of a kind | Holds `ready` |
    |---|---|
    | Published (single records skipped or refused for good do not matter) | no |
    | Source read, record build or save failed for this kind only | up to 2 min from the start of the fill (`firstLoadHold`), then the kind is named in `missing` |
    | The source answers `ErrKeepPublished` (only `mac_load`) | no |
    | The whole transport refuses, a pause or rotation cut the cycle | until a cycle gets through |

    A kind leaves `missing` when it goes through later. A refusal of the whole transport also drops the own failures
    of the kinds it stopped.
  - **A held hub.** A fresh hub is held until its first phone vouches for it; `noteLinkWhileHeld` remembers that it saw
    no phone, so the first cycle after the hold is a newly linked one.
  - **Limit.** The count and that memory do not survive a restart. A hub restarted after the link and before `ready`
    sends no count until `ready`; the full diff still publishes everything and sets `ready`, so the load ends.
  - Tests: `internal/hub/slices/first_load_test.go`, plus the copy tests above.

## Live link (2026-11-18, #1992)

The hub's half of the live link — relay ops over the open socket (R2), inline records applied without a read (R3),
the mailbox event lane, the early nudge and the in-cycle `PublishNow` (R4), and the `event_read`/`nudge_saved`
timings (R7) — is described in place above; how the parts fit with the relay and the phone, the failure behaviour
and the stand numbers are in [live-link.md](live-link.md).

## Runners on request (2026-11-19, #1996)

A phone request no longer waits for a runner's background floor. `session_report_request` wakes the report runner
with `runnerWake.signalNow`, which ends the wait, or the gap a background signal started, at once
(`TestAnUrgentSignalEndsTheWaitWithoutTheGap`, `TestAnUrgentSignalCutsTheGapABackgroundSignalStarted`,
`TestSessionReportAPhoneRequestStartsAPassWithoutTheGap`); the requested run already skipped the per-session state
spacing. A stored requested report also runs its workbench's summaries in the same pass, skipping `SummarySpacing`
once for that workbench only (`cadence.requestNow`; `TestCadenceAnUrgentRequestSkipsTheSpacingOnceForThatWorkbenchOnly`,
`TestSessionReportARequestedRunRefreshesTheWorkbenchSummariesInsideTheirSpacing`): gh refreshed the PR cache they read.
`session_chat_request` opens its watch through `SessionChatSource.RequestWatches`, which wakes the chat loop instead
of its 2 s tick (`TestSessionChatARequestWakesTheLoopAtOnce`). A background signal — a session state change
(`SessionStateChanged` of the report runner and the git refresher) — keeps the 5 s minimum gap and the spacings (the
existing `runner_test.go` twins); a deferred run is no signal, it shortens the wait itself. The other kinds the research
note lists are not runner-fed: `permission_answer`, `session_input` and `session_start` move
`permission_request`/`terminal_session`/`session_timeline` through the state lane (kicked by the `data_version` watch,
nudging at once), and `chat_turn` through the chat engine. After a phone `session_start` or `session_input` the
record shows at once, but its report fields — `terminal_session`'s `report_*` (`SessionReportRunner.Summary`) and the
report milestones of `session_timeline` — still follow the state change's `signal()`, with the 5 s gap and
`SummarySpacing`. That is deliberate: input is frequent and report runs are costly, so these stay background.

- **Bursts.** Requests sent while a pass runs cost exactly one follow-up pass, started at once: the wait that ends
  takes every pending signal of both kinds (`TestABurstOfUrgentSignalsDuringAPassMakesOneFollowUpPass`). Report
  requests start passes at most once per 60 s per session (`RequestSpacing`; a refused request sends no signal); a
  chat pass reads only watches that are due (`Every` 3 s per watch), so a burst of chat requests reads nothing more.
  A report pass in flight is not interrupted: the request waits for it to end (up to its runs' timeouts, 30 s per report). A chat pass takes a newly requested feed after the read in flight ("Session chat: read order and feed cache" below).
- **Failure modes.** The host closing mid-pass (the runner's ctx ends): the run in flight stores nothing and the
  request stays due with the network for the next pass (`TestSessionReportARequestCutByStopStaysDue`); the ended ctx
  ends the runner's loop, so signals still pending do not matter (a wait entered with ctx already ended consumes
  none, `TestAWaitEnteredWithAnEndedContextConsumesNoUrgentSignal`). A
  requested run that fails or times out keeps the stored report, consumes the request (the phone may ask again after
  60 s) and leaves the summaries to their cadence (`TestSessionReportAFailedRequestedRunLeavesTheSummariesToTheirCadence`,
  `TestSessionReportAHungRunTimesOutAndStoresNothing`). A hub restart with a request pending loses it — the wake, the
  request flags and the chat watches are memory only, and the action is already applied, so it is not replayed: the
  first pass after the start runs every live session and every session without a stored report (offline, no gh) and
  republishes the stored reports (`TestSessionReportAChangeWhileTheHubWasOffRunsOnTheFirstPass`); the phone repeats
  `session_chat_request` every minute and may repeat a report request.
- **Runs given up on.** The main database's pool has one connection, so a run whose reads ignore its timeout keeps
  waiting for it while the next run queues behind. The board reads behind the report, its summaries and the git
  refresher therefore take the run's ctx (`GetWorkbenchBoardContext`, `SessionLinkedTargetsContext`,
  `GetWorkbenchContext` and their siblings in `internal/db`): a timed-out read leaves the queue
  (`TestTimedOutReportReadLeavesNoWaiter`, `TestContextReadsLeaveTheConnectionQueue`, and for every later statement
  `TestReportReadsRunEveryStatementUnderTheRunsContext`, `TestContextReadsRunEveryStatementUnderTheirContext`). A run
  given up on that has not returned yet (still unwinding, or in a call that takes no ctx) is tracked per session
  (reports) or workbench (summaries, git status) by `inflight` in `runner.go`: no second run starts for that key until
  it returns, the stored value stays, one line is logged, and the skipped run stays due
  (`TestNoSecondRunWhileAnAbandonedOneLives`, `TestARunSkippedForAnAbandonedOneStaysDue`). Its return wakes the runner
  when a run was skipped for it, so that one starts at once, not after `Idle`
  (`TestTheSkippedRunStartsWhenTheAbandonedOneReturns`). Known limits: the tracker lives in the runner, so a hub
  restarted inside the same daemon (`reconcile` in `internal/hub/hub.go`) starts with an empty one. The stop cancels
  the old runs' ctx, so only a call that ignores it can overlap a new run, at most one extra run per key per restart.
  The session chat runner is not covered.
- **Writers.** The cached report (sidecar `session_reports`) is written only by the report runner's loop
  (`save`, pruned by `RunDue`), and the session chat payloads only by the chat loop's `run`: background and requested
  passes are the same loop, serial, so the later pass's value wins. The request state (`reportEntry.networkRequested`,
  the summary cadence's `requested`/`urgent`) is written by the handler (`RequestReport`), the state lane
  (`SessionStateChanged`) and the loop (`takeDue`/`restore`/`requestNow`) under the runner's or the cadence's mutex;
  `restore` ORs a cut run's flags back and skips a run a later pass stamped, so a request that lands during a pass is
  never lost. The wake tokens are lock-free one-slot channels.

## Session chat: read order and feed cache (2026-12-31, #4098)

The `session_chat` source still reads one feed at a time. A pass takes held full payloads first, then feeds no pass
took yet, then feeds whose first read failed, then the rest; after every turn the held full payloads that became
storable and the feeds requested mid-pass go ahead of the queue (`takeJoined`), one read per feed per pass (storing a held full payload is not a read). A main feed
is read through `sessionagent.FeedCache`, which parses only appended bytes, and a keep-warm round beside `Run` reads
the held feeds on about once a minute without publishing. The bounds, the drop rules and the waits that remain:
[session-chat-feed.md](session-chat-feed.md), "Session open speed". Tests:
`internal/hub/slices/sources/session_chat_order_test.go`, `session_chat_cache_test.go`.

## Inbox Tune from the phone (2026-12-02, #2427, ask #1997)

The phone's Tune sheet runs on the Mac panel's embedded path, not on the chat engine: each turn is one composed `watchtower ai query --events v2 --persist --compose inbox_tuning` child ([tuning-chat.md](tuning-chat.md) "Turns compose in Go"), which takes the conversation's turn lock and writes every row of its turn. The hub only spawns it, reads its start from its events and can stop it; it is no engine session, so CHAT-03 does not count it.

- **Kinds** (`internal/hub/actions/handlers/tune.go`, `tuneKinds`, kept apart from `chatKinds`: `relay_ops.json` and the engine's op lists do not cover them), each behind `chatGate` (chat on, the device's chat grant), and acting only on an `inbox_tuning` or, but for `tune_start`, a `watchman_goal` conversation (`chatstore.ComposedContextTypes`; any other is `not_found`; the second is in "Watchman from the phone" below):
  - `tune_start {folder_id, new, client_key}`: with `new` false the newest Tune chat of any folder (the Mac panel's rule), else (or with none) a new one in `folder_id` through the tower's `chat.new` as the hub. A repeated `client_key` answers the first id: a reuse answer is kept in the hub's memory (`tuneStarts`) until the hub restarts, and only a creation goes through the tower, whose ledger keeps the `chat.new` answer by request id. Result `{conversation_id}`.
  - `tune_turn {conversation_id, text, client_key}`: turn id `hub-<client_key>` (a UUID-like token of at most 64 bytes). The answer waits for the child's start, judged by its events, never its exit status: `started` is the turn; without it the turn id is looked up first (a child can die after its start commit), so a row there is the turn (`already: true` when the child said `turn_exists` or busy); only with no row does the reason decide (`conversation_busy`, `not_found`, else `write_failed`). A resend while the same turn's child still runs never starts a second one (`ErrTuneTurnRunning`: `already: true`, else `outcome_unknown` "still starting"). Result `{conversation_id, turn_id, owner_message_id, already}`. The exception is a `watchman_goal` `send`, stored in `chat_taken_turns` and answered `applied` with `owner_message_id` 0: at once, without a child, for a text one and for one with files when the chat is not free at the first check; a send with files that looked free is started, and is stored only after `Tune.Start` answered full or `conversation_busy`. It is refused `conversation_busy` instead when five messages already wait or their texts leave no room in the byte budget ([watchman.md](watchman.md) "The goal chat on the iPhone"). Optional `mode` `send` (default) `|edit|regenerate` with `message_id` (#3014, `watchman_goal` only, never the by-context form; a regenerate carries no text or files): `TuneArgv` maps it to `--edit <id>` / `--regenerate <id>`; an off-branch message, or a select landing before the child's start (`stale_retry`, `branch_moved`), is `conflict`; a regenerate's turn is found by its reply row, whose parent is the owner.
  - `tune_branch_select {conversation_id, message_id}` (#3014, `watchman_goal` only, else `not_found`): `chatstore.SelectEmbeddedBranch` moves the leaf to the newest leaf under the message; a set, so a replay answers applied again. Nudges `tune_feed`, whose Watchman rows carry `siblings {index, count, ids}` on the active path, and whose record says `"branches": true` (omitempty) only for a `watchman_goal` chat: the phone's signal that this tower takes the modes and the select (older towers already sent `siblings {1,1}`).
  - `tune_cancel {conversation_id, turn_id}`: SIGTERM to the hub's own child of that turn, only from the phone that sent it (its reply ends partial). A reply the Mac runs is "This reply runs on the Mac — stop it there", another phone's "This reply was started from another phone — stop it there" (both `not_permitted`); a turn no longer holding the conversation is `already: true`. A Stop that lands while the child is still forking is held and sent right after the fork: `already: false` when delivered, `already: true` when the child had already ended (or never forked), `outcome_unknown` when the signal failed. A child is signalled at most once, whoever stops it (the phone, the hub's stop, a stop during the fork).
  - `tune_feed_request {conversation_id, purpose open|prefetch}`: watches the chat's `tune_feed` record as `chat_feed_request` watches a chat (its own `TuneWatches`).
- **Runner** (`internal/hub/tune_runner.go`, `hub.Options.Tune`, set by `cmd/sync.go` with the daemon's own binary, `--config` and resolved workspace; the database is the hub's). `TuneArgv` passes the text on stdin only (CHAT-04, `TestChat04_TuneTurnArgvCarriesNoContent`), `--owner-instructions`, `--purpose inbox_tune.chat`, and mounts the Tune tools (`--tools chat --surface inbox_tuning --context-type inbox_tuning --context-id <folder>`) only on a provider the registry runs as a CLI child (`providers.RunsChild`), else the turn is draft-only (AGENT-04, `TestTuneTurn_DraftOnlyOnARuntimeBProvider`, `TestTuneRunner_ToolTurnPassesTheRealBindingCheck`). The child is an owner call (BGAI-02, `TestBGAI02_TuneChildIsOwner`) in its own process group (a hub crash leaves it running to its end). At most 2 children run (`maxTuneChildren`: "Your Mac is answering two Tune chats — try again in a moment"); children are keyed by (conversation, turn). The hub's stop sends SIGTERM to every child and waits for their readers; a stopping hub starts none ("Your Mac is stopping Inbox Tune right now — try again in a moment"). A hub with chat but no runner answers `not_supported` ("Inbox Tune can't run on your Mac right now"). LLMUSAGE-01: `hub.(*tuneRunner).command` is in `knownNonLLMExec`.
- **`tune_feed-<conversation>` record** (`internal/hub/slices/sources/tune_feed.go`): `{feed, running, running_message_id, stoppable, turn_id, started_by, proposals, notice, more}` — the feed in `chat_feed`'s shape with full parts, `running` while the turn lock is held by any process, `running_message_id` (omitted unless set) the partial reply of the turn that holds the lock — the composed `ai query` child writes `<pid> <turn id>` into the lock file once past its turn-id dedupe and empties it before it unlocks; `chatstore.TurnLockHolder` ignores an empty file or a gone process, and `chatengine.RunningReply` names only that turn's reply (#3014), so a stopped reply is never taken for the streaming one, and no id is sent before the holder wrote its reply, `stoppable`/`turn_id`/`started_by` while a turn of the hub's own runs (only that phone shows Stop; a phone reopening mid-reply can stop it), the conversation's proposals (at most 50; the newest 10 pending carry their Needs approval `card`; an applied Watchman goal chat row carries its `line`, and a goal or instruction write the `previous` it replaced, `chatengine.ResultPrevious`), the hub child's last `save_error` line (at most 2 000 bytes) and `more`. Capped at `MaxChatFeedBytes`. It is a database kind through `agent_actions` (every commit of another process republishes it: a Mac turn's rows, a decision), nudged on the child's events at most once a second and always on its exit; it is dropped with the chat kinds; the chat timer follows Tune watches and lock states (a `kill -9`'d child frees the lock with no commit). Published only while chat is on and a phone holds the chat grant (`AnyChatPhone`); a gone or non-Tune conversation is never published. A data kind of the sealer (`secure/record.go` `dataKinds`), sealed with the one data key every phone shares.
- **Heartbeat** `capabilities.inbox_tune`: `on` from a hub that serves the Tune kinds while chat is on; absent otherwise and from an older hub, which answers the kinds as unknown. The phone shows Tune only with it.
- **LIVE-01.** The hub's Tune readers (`tuneChatFolder`, `newestTuneChat`, `tuneTurnOwner`, `chatengine` `tuneWindowTx`/`tuneProposalsTx`) join `displayOnlyReadersAt` beside the composed turn's (Tune chats carry no Slack connector).
- **v1 limits.** Each device stops only its own turns; no push for a reply that ends after the sheet closed; per-device revoke as in the main chat (one data key, records publish while any phone holds `chat`, actions gated per device). See [tuning-chat.md](tuning-chat.md) "v1 limits".
- Fixtures: `WatchtowerKit/Tests/Fixtures/chat/tune.json`, read by the hub's `TestTuneKinds_MatchTheKitFixture` / `TestTuneFeed_PayloadMatchesTheKitFixture` and the phone's `TuneWireTests`.

## Watchman from the phone (2026-12-10, #2732)

The phone hands a session to Watchman, takes it back and writes its goal. The writes are `internal/watchmangoal`'s, the
ones the CLI and the Mac use, with origin `owner_phone` (`armed_by` `phone`); the sidecar, the git hooks and the
daemon's wake-up follow the commit through `watchmanact.SyncArming`. `cmd/sync.go` (`phoneWatchmanDeps`) gives the hub
its `Options.Watchman`; without it every kind is `not_supported`.

- **`watchman_session-<session>` record** (`internal/hub/slices/sources/watchman_session.go`), one per unfinished
  session of the `terminal_session` window, handed over or not: `{session_id, target_id, armed, since, armed_by,
  armed_target_id, armed_session_id, instruction, goal{target_id, text, revision, reached_at, criteria[{id, text, verdict, why,
  evidence, history[{at, verdict, why, by, drafted_from}]}], drafted_from, decisions[{item_id, message_id, session_id,
  kind, outcome, question, choice, decided_at, feedback, feedback_text, judgeable}]}, merging{value, source},
  reviews{design, spec, plan}, reviews_hint, progress, journal}`. Each `reviews`
  entry is `{value, source, pre_fill}` (`value` `me` or `watchman`, `source` `project` or `default`, `pre_fill` what the
  sheet starts from while the project has no row); `reviews_hint` says where the pre-fill comes from, `""` when the
  project stored all three. `target_id` (0 = none) and the goal's `revision` (0 = no goal) go back
  in the actions. `armed_target_id` is set when the session is armed only through a target, which the phone cannot take
  back. `instruction` is the session's own text, absent when empty. `reached_at` is set once every criterion was met and
  goes away with the next goal edit (`TestWatchmanSessionSlice_PublishesOnInstructionChange`, `_GoalReached`).
- **The goal's detail** (#2732 Task 10b, `watchmangoal.HistoryTx`, `DecisionsTx`; nothing new is stored). A criterion's
  `history` is its `watchman_criterion_events`, oldest first, the first and the newest 19 kept. `drafted_from` (on the
  goal and on an `owner_edit` history row) is the target the hand-over's draft came from, written as that event's
  evidence `{kind: "target", label: "drafted"}` only for a new goal (`SetRequest.DraftedFrom`, the hand-over's
  `drafted_from` param); 0 or absent = typed, or an older tower. `decisions` are the newest 40 decision lines of the
  goal's Watchman chat (`client_key` `watchman:item:N`), newest first, each with its item's judgement, `correction_sent_at` (a correction that reached a session) and `correction_problem`
  (why the Mac's courier did not send it, absent once sent or from an older Mac) or `correction_unconfirmed` (it may have
  been sent, nothing confirmed it; `correction_problem` is absent then); `judgeable` is
  the Desktop's own predicate (`db.WatchmanTwinDecisionSQL`). A line whose item is gone is left out. An older tower
  sends none of them; the phone then shows no History, tag or buttons.
- **`progress`** (`watchman_progress.go`, from `watchmangoal.LoadProgressOf`; absent for a session with no target that is
  not armed): `{target_id, met, total, merged, tasks, running, rounds_today, decisions, corrections, items[{target_id,
  title, stage, blocked, snoozed_until, now, changed_at, session_id, rounds[{start, end, sent_back}], serves,
  changes{pr, pr_state, branch, additions, deletions, commits}, number}], timeline[{at, kind, text, ref}],
  criteria[{id, tasks, merged, waits_for, uncheckable, judged_after_merge, waits_for_numbers}], held_by_rewrite}`. `criteria` is one per
  criterion in the goal's order, with the tasks Watchman named for it (`watchman.md`, "The tasks a criterion waits
  for"); `uncheckable`, `judged_after_merge` and `held_by_rewrite` are left out when false. `serves` is the
  criteria (ids, goal order) whose judge evidence names the task, its review rounds or their head commits, in the
  current verdict or a past judge event; `changes` is the PR cache (`workbench_pr_states`) and the newest 5 round
  heads. File and test counts are not stored, so the phone does not show them (`progress_changes.go`). It holds times and no spans, so time alone republishes nothing. At most 60 `items` (merged ones
  leave first; `tasks` is the whole count; `number` and `waits_for_numbers` are places in the whole plan, set before the cut,
  so a blocker that was cut is still named; without them, from an older Mac, the phone counts the places in `items`), the newest 10 rounds of each and 50 events.
  A guard denial in the timeline is its limit and the tool's name, never the command.
- **`progress` reads are bounded** because they run under the publish cycle's lock. A build reads once per (workbench,
  target), whatever number of sessions is on it; a session with no target has its own read. A target with an armed
  session is read on every build, so its change goes out at once; any other at most once in 30 s, so there `progress`
  can be older than the record's `goal`, and with no commit it stays so until the next cycle
  (`TestWatchmanSessionSlice_ReadsProgressOncePerTarget`, `_BoundsTheReadsOfUnarmedProgress`). A failed read leaves
  `progress` out of that target's records only, and is logged once until a read succeeds.
- **`now` is bounded** because one read is a `git worktree list` and a transcript's tail, and almost every commit builds
  the slice. Only a build reads, only for a task whose agent works and while a phone is linked: each agent at most once
  in 30 s (at once after a move to another target), at most 10 in a build and none started after 1 s; between reads the
  last answer stands (`TestWatchmanSessionSlice_BoundsTheActivityReads`). With no commit `now` stays as it was until the
  next cycle. The phone gets what the Watchman chat's prompt gets (`ActivityFunc.Redacted`): the call's redacted detail
  or the tool's name, never a shell command. An unreadable transcript is an empty `now`, and the record goes out.
- **Kinds** (`internal/hub/actions/handlers/watchman.go`):

  | Kind | Entity, params | Grant | Result |
  |---|---|---|---|
  | `watchman_hand_over` | session; `target_id`, `goal`, `criteria`, `revision`, optional `instruction`, `auto_merge`, `reviews` (`{design, spec, plan}` of `me`/`watchman`, the choices the project lacks), `only_armed`, `drafted_from`, `drafted_criteria` (string list: the criteria the draft wrote; absent or null marks every new criterion drafted, a non-list is `invalid_params`) | `permissions` | `target_id`, `target_created`, `revision`, `warning` |
  | `watchman_goal_edit` | session; `target_id`, `goal`, `criteria`, `revision`, optional `auto_merge`, optional `drafted_from` (as on a hand-over: a legacy session's first goal drafted from its target), optional `drafted_criteria` (as on a hand-over) | `permissions` | `target_id`, `target_created`, `revision`, `warning` |
  | `watchman_instruction_edit` | session; `instruction` (empty clears it) | `permissions` | none |
  | `watchman_take_back` | session | none | `taken_at`, `warning` |
  | `watchman_undo_take_back` | session; `taken_at` | `permissions` | `warning` |
  | `watchman_goal_set` | target; `goal`, `criteria`, `revision` | `typing` | `revision` |
  | `watchman_goal_draft` | session | none | `target_id`, `goal`, `criteria`; writes nothing |
  | `watchman_chat_start` | session; `target_id` | `chat` | `conversation_id` |
  | `watchman_feedback` | `watchman_item-<id>`; `verdict` (`ok`/`corrected`), `text` (the correction) | `permissions` | `feedback`, `feedback_text` |
  | `watchman_start` (#3675) | target or none; `workbench_id`, `brief`, `upload_ids`, `goal`, `criteria`, `revision`, optional `auto_merge`, `reviews`, `drafted_from`, `drafted_criteria` | start grants (typing included) and `permissions` | `session_id`, `target_id`, `warning` |
  | `watchman_start_draft` (#3675) | target or none; `workbench_id`, `text` without a target, optional `redraft` | the same | `goal`, `criteria`, `revision`, `stored`, `reached`, `clipped`, or `{reached: true, revision}`; writes nothing |

- **Start with Watchman (#3675).** `watchman_start` checks in order: a Watchman (`not_supported`), the grants, the
  params, then `startPlace` with `watchmangoal.Preflight` (before any session: the start's own refusals
  `watchman_working` and `goal_reached`, and the hand-over's `stale`, `merge_unset`, `reviews_unset`, `reviews_changed`), then the uploads.
  It launches with `StartRequest.ForWatchman`: a default agent Watchman cannot take (`Caps.Unguarded`, no shipped one) is
  refused before any row, `not_supported` with the agent named. It launches without plan-first, checks Take back again, nudges, names an untargeted session from its brief,
  waits for the plugin of an agent whose hooks run in one (OpenCode) to report, 30 s at most from the run's own mark (`awaitHookPlugin`, #3542;
  a login profile and a worktree's setup come before it and do not count, a run without a mark is waited for 30 min; a silent plugin is refused by the hand-over, `conflict` `not_agent`, a run that
  ended meanwhile is `session_not_running`; a session whose target is already with Watchman stays covered either way), and hands the session over through the hand-over's own path (the phone's origin). The phone's answer: a failed echo
  **with** `session_id` (plus `code` on a `conflict`) means the session runs without Watchman (`session_not_running`: it ended); `outcome_unknown` with
  an id means the hand-over was not confirmed, without one that a session may have started; a failed echo without an
  id means nothing started. It is claimed begun (`NonIdempotentKinds`), echoes `received`, and both kinds expire
  after 24 h (`sessionRequestKinds`). The heartbeat carries `capabilities.watchman_start: "on"` when the hub has a
  Watchman; without it the phone says "Update Watchtower on your tower".
- **`watchman_feedback`** (Task 10b) is the phone's **OK** / **Correct…** on a decision line: `db.WatchmanItemFeedback`,
  the compare-and-set the Desktop's `WatchmanFeedbackQueries` runs (same predicate, `TestWatchmanItemFeedback_SamePredicateAsTheDesktop`),
  so the first judgement wins wherever it was made. The same judgement again is `applied` (a replay after a lost echo);
  another one stored is `conflict` / `judged` ("You already judged this decision"); an item that is not a finished
  twin decision is `conflict` / `not_judgeable`; a gone item `not_found`; a blank correction `invalid_params`. It nudges
  `watchman_session`, is idempotent (not claimed begun) and waits queued while the Mac sleeps. A correction from the
  phone is only stored here, with the sending device in `feedback_device` (00229; '' for the Mac's journal). The Mac
  app's courier types it into the item's session only while that session runs on the Mac with bracketed paste and the
  phone still holds the typing grant (PROJ-16), read right before the try; it never starts a session or copies
  (watchman.md, Correct…). The slice's decision then carries `correction_sent_at` ("Sent to the session"), or
  `correction_problem` ("Not sent — <reason>. Retry it in the journal on your tower."), or `correction_unconfirmed`
  ("The session did not confirm it: it may have been sent. Look at its terminal on your tower."); with none the phone says only
  "Saved. Your tower sends it to the session when it can." (an older Mac never reports). A corrected text over 4000 characters (or 16000 bytes) is `invalid_params`,
  and the text a result echoes is clipped to the same limit. Learning reads it like a Mac judgement (`TestJournalSource_PhoneJudgementBecomesPrecedent`).

- **`only_armed`** is an edit of a session Watchman has (its instruction, or the first goal of one armed without it): a
  session taken back meanwhile is `conflict` / `taken_back` and nothing is written, so an edit never hands over again
  (`TestHubWatchmanHandOver_OnlyArmed`). An edit of an existing goal is `watchman_goal_set`, which arms nothing.
  The phone no longer sends it: a tower that predates the flag would read it as a hand-over and arm the session
  again. It sends **`watchman_goal_edit`** (the first goal of a session armed without one; `HandOver` with
  `OnlyArmed`, an `instruction` param is `invalid_params`, `TestHubWatchmanGoalEdit_NeverArms`) and
  **`watchman_instruction_edit`** (`watchmangoal.SetSessionInstruction`: the session's instruction row only, under the
  session's own arming in the same transaction; the goal, its revision, `reached_at` and `judge_due_at` stay,
  `TestHubWatchmanInstructionEdit_LeavesTheGoal`). An older tower refuses both as unknown kinds, so nothing arms.
  The instruction is last-writer-wins; the goal edit is refused `stale` on an old revision. Both edits are claimed
  begun (`NonIdempotentKinds`): one cut off mid-apply is `outcome_unknown`, never replayed over a newer edit from the
  Mac or the terminal (`TestWatchmanActions_Replay`).
- **Draft** is one model call the owner asked for (at most 90 s; past the 30 s deadline it is `held`). It fails with
  "Couldn't draft — write them yourself"; a process stop in the middle is `outcome_unknown`, and the phone asks again.
- **The Watchman chat** is the `watchman_goal` conversation of the goal the record shows
  (`watchmangoal.ShownGoalTarget`: the nearest goal from the session's target up when the session is handed
  over, itself or through a target above, or that goal is reached; else its own target's), the Mac's own.
  `watchman_chat_start` opens it (`conflict` / `stale` when the shown goal is another target's by now,
  `TestHubWatchmanChat_StartsTheShownGoalsChat`); the record's `progress` is that goal's too; from there it is
  the Tune path: `tune_turn`, `tune_cancel`, `tune_feed_request` and the `tune_feed` record. Its child runs
  `--compose watchman_goal --tools chat --surface watchman` bound to the target, so it has the surface's ten tools (three cards and the session tools, `watchman.md` "Goal chat session control") and
  nothing else, always `--turn-origin phone` with the device's grants, and no `--purpose` (`composedChats` in `tune_runner.go`, `TestTuneRunner_WatchmanTurnArgv`,
  `TestTuneRunner_WatchmanTurnMountsItsSurface`). A resend with the
  same `client_key` is the same turn, after a hub restart too (`TestHubWatchmanChat_RetrySameClientKeyOneTurn`).
- **The chat's cards.** The three cards and the session tools run in the turn with no card (ask #2543); `tune_feed` lists the
  conversation's actions, and a card exists only for an owner's `ask` trust row. That card is the Inbox's
  (`a<action id>`). Each of the newest 10 pending proposals also carries that card (`card`, the Go `inbox.Card` JSON
  as a string, `folder_id` 0; `inboxfeed.ProposalCards`), so the phone can answer it before its `inbox_card` record
  arrives: `tune_feed` publishes ahead of the Inbox kinds (#2985). Only a row Needs approval shows
  (`db.AwaitingOwnerClause`), clipped as the phone's Inbox clips it. Past the budget the cards are dropped first, oldest
  first, before any of the chat (`TestTuneFeed_PendingProposalCarriesItsCard`, `_CardsDropBeforeTheChat`). The phone answers it with `inbox_act`'s approval, the Inbox's own path: the `permissions` grant,
  the digest of the args the owner saw, and for `watchman_agent_line` the daemon that can type it. While its Watchman
  worker does not run, the approve is refused with that sentence and the card stays
  (`TestInboxAct_WatchmanChatRowNeedsPermissions`, `_WatchmanChatCardRunsOnce`, `_WatchmanChatApproveNeedsItsOwnDigest`,
  `TestInboxAct_WatchmanLineNeedsDelivery`). A done row carries `surface` and, for the six session tools, a fixed result `line`.
- **`session_closed` (control op, `hub.OpSessionClosed`).** The goal chat's `close_session` runs in the CLI's child, which tells
  the hub which session it dropped (`WorkbenchID`, `SessionID`). The hub writes nothing: it relays `EventSessionClosed` to the
  Desktop only after its own database confirms the row is gone; a row still there is refused (`ErrClassBadRequest`), and no database or a failed read is `ErrClassFailed`, so the Desktop never drops a live row.
- **Grants** are read when the action is applied, not when it was sent, and again right before the write, after the
  slow preparation (the learning estimate, the worktree lookups): a grant taken away, or a phone unlinked or linked
  anew, in between refuses it `not_permitted` and nothing is written (`TestHubWatchmanHandOver_NoGrantNotPermitted`,
  `TestWatchmanActGrant`, `TestHubWatchman_GrantReadAgainBeforeWrite`). An ordinary hub
  restart keeps the sidecar open (the supervisor owns it), so a held hand-over may still finish, after the same second
  read. Once the supervisor has stopped the grant cannot be read, and the action is `write_failed`.
- **Refusals.** `conflict` names its cause in `result.code`: `stale` (the goal or the session's target changed since
  the phone read them, or the undo names an older Take back), `finished`, `not_agent`, `too_late`, `already_armed`,
  `through_target`, `taken_back` (below), `merge_unset` (a new hand-over while the project has not chosen who
  merges and the request brings no `auto_merge`), `reviews_unset` (a new hand-over while the project has not chosen who
  approves the design, the spec and the plan, and `reviews` does not bring the missing ones), `reviews_changed` (a
  choice sent differs from one stored since the phone read it: read again; WATCHMAN-09). A refused hand-over
  writes nothing, the first-time turn-on of Watchman included.
- **Sub-sessions** ([watchman.md](watchman.md), "Sub-sessions of a handed session"). `armed_session_id` in the record
  is the session a sub-session is armed through; it is set only when the session is not armed in its own right, and the
  phone then offers no Take back. An older phone still offers it: the hub refuses with `through_target`, "This session
  was handed to Watchman with session 12 — take that session back". A Take back that released replaced sessions names
  them in `warning` ("Released with it: session 12"), its Undo too ("Back with Watchman too: session 12").
- **After the commit.** A sidecar or git hook failure does not undo a hand-over: the echo is `applied` with a
  `warning` sentence, and the daemon's upkeep repairs both at its next cycle, as it does when the hub stops between
  the commit and the effects (`TestHubWatchmanHandOver_WarnsWhenEffectsFail`). The effects cover every armed session;
  the hook warnings are only those of the session acted on (`SyncResult.Hooks`,
  `TestHubWatchmanHandOver_WarnsOnlyAboutItsOwnHooks`). A folder outside any git repository needs no hooks; one whose
  checkout git cannot inspect counts as failed. Work that outlives the 30 s deadline is `held`, then echoed late.
- **Undo names its Take back.** `taken_at` in the Take back's result goes back in the undo as it is; a newer Take back
  (the Mac's) is `stale` and stays. A Take back that found nothing to take back has no `taken_at`, so no undo.
- **A Take back supersedes what the hub accepted before it.** A hand-over or an undo still preparing (past its deadline
  too) does not arm a session taken back since: it ends `conflict` / `taken_back` and writes nothing, also when that
  Take back found nothing armed. `Running.takeBacks` counts the Take backs per session; a hand-over remembers the count
  it was accepted at and compares it inside its `BEGIN IMMEDIATE` transaction. A Take back counts itself before it asks
  for the write lock, so either the check sees it, or it waits for the hand-over's commit and removes the row. The
  count is per process, as the late work is: it outlives a hub restarted in the process, and after a process stop
  nothing held is left to arm (`TestHubWatchmanTakeBack_Supersedes*`, `TestHubWatchmanTakeBack_RacesHandOver`). A Take back on
  the Mac or in the CLI does not raise the count: there `HandOver` compares the arming it read when it began with the
  one in its transaction, so a session armed then and taken back since is `taken_back` too
  (`TestHubWatchmanHandOver_TakenBackElsewhere`). One made before that first read is not seen.
- **Replay** (`TestWatchmanActions_Replay`). A second delivery gets the stored echo. A hub that stopped before the
  outcome was stored answers a hand-over, an undo and a goal `outcome_unknown` and never runs them again; it runs a
  Take back again, which ends in the same state and keeps the first undo copy. A hand-over and an undo older than 24 h
  expire (`sessionRequestKinds`); a Take back and a goal live the usual 7 days.
- **Races.** The Mac, the CLI and the phone write the same rows in `BEGIN IMMEDIATE` transactions. For a goal the first
  writer wins and the later one is `stale`; for arming the last one wins, and a Take back is never refused as stale.

## Every failed echo carries a sentence (2026-12-02, #2570)

A failed or expired echo always carries a message the phone can show as it is: a handler's empty message becomes
`actions.FallbackMessage(reason)` (`failed`), an expiry `expiredOutcome()` ("Your tower did not get this in time —
send it again"), an unknown or refused kind its own sentence, and a refusal that names nothing more specific
`actions.RefusedMessage`. `outcome_unknown` never says the action did not happen; an `inbox_act` result the hub cannot
decode is answered `outcome_unknown`, not `write_failed`. The Kit's `ActionReason.failureText` mirrors these
sentences for an older hub (pinned by `TestFallbackMessagesMatchThePhone`), and `PendingAction.hubMessage` /
`failureText(fallback:)` give a screen the hub's sentence, else its reason's, else the screen's own.

## Honest replies for session_stop, trimmed replays and write failures (2026-12-02, #2577)

- **`session_stop`** needs the typing grant, as `session_interrupt` does (whoever may type Esc into a session may stop
  it; the start grant is not asked for): a device not linked or without typing is `device_not_allowed` with "This
  phone is not allowed to stop sessions" (plus `watchtower hub allow <device> typing` on a server hub); grants that
  cannot be read are `write_failed` with "Your tower could not read this phone's permissions — try again" (as are a
  start's, which no longer read as `device_not_allowed`). The phone mirrors it: `SessionActionsModel.canStop` takes
  the same typing terms as `canInterrupt` (the tower's Allow and the phone's typing toggle), so Stop is not offered
  where it would be refused.
- **The Stop is launch-bound.** The handler reads the session's live run, then sends `StopLaunch(session, run)`
  (`handlers.SessionPort`; `handlers.ErrRunChanged` is `sessionstart.ErrRunChanged`), so a session that relaunched
  between the read and the Stop is never stopped in its place. On `ErrRunChanged` it reads the run again: nothing
  running is `applied`; a new launch is `conflict` "This session restarted on your tower — stop it again if you mean
  to".
- **An ended session stays `applied`.** On a tower with a session host, a board session that has already ended (a
  stop racing the session's own exit, or a Retry of a stop that worked) answers `applied` with no Stop sent — what the
  phone asked for holds. Only a tower with no session host (`noSessionHost`, marked by `handlers.Hostless`), where
  nothing can run, answers `session_not_running` ("This session is not running on your tower").
- **A repeat whose ledger row is gone** (pruned after 8 days, a skip's row included, or a stored echo that cannot be
  read) is answered `outcome_unknown` with its fallback sentence, no longer `applied`: its first answer may have
  been a refusal (`Processor.repeat`).
- **A write or read failure never shows its error text.** The handlers answer `write_failed` through `writeFailed(step,
  err, sentence)`: the log line names the error by its class only (`failureClass`: a SQLite error's code and extended
  code, `context canceled` / `context deadline exceeded`, else `logreason.With`), the phone gets a sentence ("Your
  tower could not read this session — try again", …, or `FallbackMessage`). No new reason. An `ask_answer` re-run
  whose answer is saved but whose kept delivery cannot be read is `applied` with no delivery, never `write_failed`.

## Work past a handler's deadline (2026-12-02, #2572)

- **Held, then the real outcome.** `session_start`/`session_stop`, the board kinds and `automation_run` run through
  `withLateOutcome`: when their work outlasts the handlers' 30 s `DefaultTimeout` (a start placing a worktree and
  waiting for its launch check, a write waiting on the database lock) the phone is answered `held` with no reason
  (the Kit leaves the row as it was: a start stays on "Starting <agent>"), the work runs on, and its own outcome —
  `applied` with `session_id`, or failed with its message — goes through `Processor.LateEcho` into the same record,
  replacing the ledger's stored `held`. A late `applied` nudges the kind's `NudgeTable` slices first, as a pass does.
  Before, the deadline answered `outcome_unknown` while the start went on, and the phone's Try again started a
  second session. A phone start with `early` rarely gets that far: it answers as soon as its row is written
  ([Early session start](#early-session-start-4097)).
- **Early `held` with the session (`withStartedSession`, #3675).** `watchman_start` starts a session and then goes
  on, so as soon as the launch returns it stores the id in its `running_actions` row and in the begun ledger record
  (one transaction) and answers `held` `{session_id}`; every later outcome carries the id. A launch slower than the
  handler deadline is the exception: `held` has already gone without `session_id`, no second `held` follows, and the
  late final echo carries the id, only if the launch made a session
  (`TestWatchmanStart_LateLaunchKeepsTheSession`). A process that stops after the launch returned answers
  `outcome_unknown` with the id; one that stops during the launch answers without it
  (`TestWatchmanStart_RestartAtTheLaunchIsOutcomeUnknown`). Without a late-echo writer or a stored row there is no early answer,
  and a passed deadline is `outcome_unknown` with the id.
- **Kept until echoed.** From the deadline until that late echo is written the action is kept in sidecar
  `running_actions` (00020: identity columns under the phone's link, never params). `Request.LinkedAt` carries the
  link: `LateEcho` refuses (`ErrNotDecided`) an action of an earlier link, so after a re-link old work never settles
  the new link's action of the same record name.
- **Hub restarts.** `handlers.Running` (one per supervisor, so per process) holds the actions not yet decided in
  this process (`live`: from the deadline until the late echo was written or kept) and the outcomes that ended while
  no hub was attached (`done`); an action moves between them under one lock, so a new hub never takes live work for a
  dead process's. The runtime attaches the hub with `StartRunning` once its write gate is set (`applyGate`), before
  its passes run, and settles every kept row there, in the background (each write may take up to
  `LateEchoWriteTimeout`; a paused hub queues it and writes nothing): live work goes on and echoes through the new hub
  when it ends, an outcome that ended while detached is echoed as it was, and anything else — work of a process that
  stopped — is echoed `outcome_unknown` ("Your tower restarted while applying this — check it there", params `{}`:
  the Kit decodes params as an object). The rows are read before the kept outcomes are taken, so a failed read
  loses none. `StopRunning`, in `wiring.close` after the passes stopped and before the processor goes, detaches both
  late-echo writers (the running actions' and the held lines' `late_echoes`) and waits at most 2 s in all
  (`stopRunningWait`, one deadline) for the echoes being written (each up to `LateEchoWriteTimeout`; a write past the
  bound blocks no lock — it is counted, not locked — so the next hub's `StartRunning` never waits for it;
  `stopHub` holds no `hubMu` there, but the supervisor's loop waits for the stop); a write still under way stays
  live, so the next hub leaves it alone, and if it fails it is tried again through the hub attached since. A row
  whose ledger never committed `held` (the hub stopped between the deadline and the apply's commit: the next pass
  answers the begun action with its stored echo itself, `outcome_unknown`, with a started session's id) gets `ErrNotDecided` and is dropped silently. A late echo that
  fails otherwise keeps its row; while the hub stays attached it is tried again by `Running.RetryDone` on the
  `DeliverHeld` passes after a 1 s → 5 min backoff, else at the next `StartRunning`.
- **Who wins.** One echo replaces a `held` ledger entry (`decideLate` under `Processor.mu`, and the ledger read again
  inside the deciding write transaction, so a writer of a stopped hub that outlived the stop bound never overwrites a
  final the next hub decided): the work's own echo or a later process's `outcome_unknown`, whichever comes first; the other gets
  `ErrNotDecided`. A deadline answered without a late-echo writer, or whose row cannot be stored, stays
  `outcome_unknown` as before.

## Early session start (#4097)

Spec: `docs/superpowers/specs/2026-12-31-early-session-start-echo-design.md`. `session_start` takes `early: true`
(sent by the phone); without it (an older phone, `watchman_start`, the orchestrator) a start is synchronous, as
before, and the CLI's `Begin`/`Finish` are unchanged.

- **New session.** The port writes the row, calls `handlers.EarlyStart.Started` (one sidecar transaction: the
  `early_starts` marker, and the session id in the action's `running_actions` row and begun ledger record) and answers,
  so the phone gets `applied {session_id, stage: "starting"}`. Placement, launch and the launch watch go on under the
  port's own context (`sessionstart.FinishBudget`), and `Finished` then deletes the marker, nudges `terminal_session`
  and, on success, brings the window forward if asked. If `Started` fails (no sidecar) or the port is closing, the
  start is finished before the answer. The target stays in flight until the finish ends: a second start is `conflict`.
- **Reopen (`open_existing`).** Answered once the session host holds the launch; only the launch watch (about 3 s)
  runs behind the answer. No marker. A session that already runs is answered at once.
- **What `applied` means.** The session exists and its launch is under way, not that the agent runs. A refusal before
  the row (validation, a start in flight, a missing agent binary the hub can detect before the row: that of the agents
  with `harness.Caps.LaunchViaCLI`, which are Codex, Copilot, Antigravity and OpenCode; a missing Claude shows as exit
  127 after the answer) is still a failed echo with no row. A failure after the answer is written on the row: the
  agent's "was not found" line (exit 127), "Watchtower could not record the session's launch" (a run never marked),
  "another start of this workbench is still placing" (the placement lock), "the session host is not running" or "could
  not be read", a placement's own reason, else, for a finish that ended with an error without having launched (not
  when another client had already launched the row), "The start did not finish — start it again" (only while the row
  has no `agent_state` and nobody launched it since). A wait for the lock or the host that the finish's own context
  cut (the port's close, its budget) writes none of the lock's and host's reasons, only that last line.
- **The failure on `terminal_session`.** A session that is not live and whose failure is still its row's last state
  (`agent_failed_at = agent_state_at`) is published `failed` with its `agent_error` (`resolveState` in
  `internal/hub/slices/sources`), for a failed launch and for a run that exited after a failed turn. A finished
  session, one with a later state and one with an open ask or review read as before. Only this record says so:
  `sessionstate.Resolve` keeps hook states run-scoped (PROJ-11), and the Mac shows "Not running". `state_at` stays
  empty, as for every session that is not live, so no work alert follows from it.
- **`starting` on `terminal_session`.** True while this hub process holds the start in flight
  (`sessionstart.Starting`): every new session it creates, early or synchronous, from the row's insert until the finish
  ends. False for a reopen and for a row another process started.
- **Marker and recovery.** `early_starts(session_id, started_at)` (sidecar 00025) says an early start has not settled.
  A finish that could not say how it ended (`handlers.ErrStartNotSettled`: cut off, the host unreadable, the failure
  not written, a panic) keeps it, and the attached hub settles it at once. `StartRunning` settles, in the background,
  the starts that ended with no hub attached and every marker whose start is not in flight in this process:
  `FailInterruptedStart`, then the marker goes. A live run (also one in an earlier session host) is left alone. With no
  run in the host the row gets "The tower restarted before this session started". With an exited run it gets the
  run-never-marked line, else the "was not found" line (exit 127), else "The start did not finish — start it again".
  The write only lands on a row with no `agent_state` that nobody launched since its start (`launch_gen` still the new
  row's 0, checked in the writing statement): a reopen or a Desktop open between the look at the host and the write
  keeps its row as it is, and the marker still goes. An unreadable host or a failed write keeps the marker.
- **Hub restart before the echo.** Once `Started` has saved the session id, the action answers `outcome_unknown` with it.
- **Close.** `Port.Close` cancels the background finishes and waits at most 2 s; a finish outliving that records its
  reason without the host.
- **v1 limits.**
  - A `session_stop` while the session is still being placed is not handled.
  - A reopen has no marker: a hub stopping during its watch settles nothing.
  - A hub dying between the row's write and `Started` leaves a plain `outcome_unknown` with no id and no marker, and
    the row stays without a reason.

## Automation start form (2026-12, #2683)

- **Slice.** Each `workbenchAutomation` in the `workbench` slice carries `inputs`, the recipe's `automations.inputs_json` array as is (`[]` for none, a built-in or a watch recipe). A runnable automation whose forms would pass 256 KiB of wire bytes in one workbench record publishes no form and reads state `form_on_mac` (an older phone shows its unknown state as "Open on the tower").
- **`automation_run` param `input`** (JSON object, omitted when absent). `applyAutomationRun` validates it with `automations.ValidateInput` and enqueues with it; a recipe with a form never returns the already-active run (a run with input is never coalesced, AUTO-09) and queues a new one. No `input` where a required field has no default: refused `conflict`, "This automation now needs its start form — refresh and try again, or update Watchtower on the iPhone"; values the form no longer takes: `invalid_params` with the validator's message. An offline action is validated when the hub applies it. Guard: `TestAutomationRunWithInputQueuesWhileOneIsActive`. Details: [automations.md](automations.md) "Start form".

## The Mac's load on the phone: `mac_load` and `mac_load_request` (2026-12-28)

- **Slice `mac_load`** (`sources/mac_load.go`), under both MobileSync modes: `mac_load-now` is the `mac_load.get` result, `mac_load-history-<period>` (`hour`, `day`, `week`, `year`) the `mac_load.history` result plus `period`, at most 120 points. `Items` never measures; it returns the last payloads.
- **Action `mac_load_request`** `{period}`: read-only, no grant. It counts for 2 minutes from the action's `created_at`, so one that arrives later is applied and starts nothing. An unknown period is `invalid_params`; with the switch off, `not_supported`.
- **Timer** (`mac_load_timer.go`), only while a request counts: `now` every 5 s on the relay and every 30 s over iCloud, each asked chart at once and then every minute. When the last request runs out it stops, and the last records stay with their `at` and `end`.
- **Restart.** The published payloads are kept in `<workspace>/macload/phone.json` (0600; written once a minute while a phone looks, when it stops looking and when the hub stops), so the first cycle finds the same bytes and sends nothing. Without a readable file `now` is the newest collected minute, with that minute's time, and there are no charts. When the history cannot be read either, the source returns `slices.ErrKeepPublished`: the phone keeps its last records, and the kind counts neither for `stuck_since` nor for the first load. It is read again at the next full diff.
- **Switch.** Heartbeat capability `mac_load: "on"` while `mac_load.enabled` is on and the machine can be read; absent otherwise. The supervisor's 5 s `reconcile` compares it (`followMacLoad`) and republishes the heartbeat and the slice on a change: off deletes the records and the file.
