# Go hub

The phone hub that the daemon runs (`internal/hub`, `Run`). It links phones, applies their actions in order, publishes what changed in the database to them, and starts, types into and stops workbench sessions through `watchtower session-host`. It is the only hub, on a Mac with the app and on a headless host alike. The map of the whole phone companion is [mobile-companion.md](mobile-companion.md).

Specs: [the hub](../superpowers/specs/2026-10-31-go-hub-design.md) and [the phone ↔ hub protocol](../superpowers/specs/2026-10-31-hub-phone-protocol-design.md).

## The parts

| Note | What it covers |
|---|---|
| [go-hub-hosts.md](go-hub-hosts.md) | Desktop, headless and Linux hosts, `watchtower service`, adoption of a Swift hub, where the keys live |
| [go-hub-linking.md](go-hub-linking.md) | Pairing codes, the confirmation, grants, relay ids, a Relay link that moves an iCloud Mac |
| [go-hub-transports.md](go-hub-transports.md) | The relay and CloudKit transports, admission, the switch between them, key rotation, the iCloud account |
| [go-hub-publishing.md](go-hub-publishing.md) | The publisher: order, batches, retries, pauses, the heartbeat, the first load, the report runners |
| [go-hub-mailbox.md](go-hub-mailbox.md) | How a phone's mailbox is read and answered with the fewest relay operations |
| [go-hub-actions.md](go-hub-actions.md) | Applying actions: failures, late outcomes, restarts, early session start, recordings, the Mac's load |
| [go-hub-inbox.md](go-hub-inbox.md) | The Inbox slices and `inbox_act` |
| [go-hub-tune.md](go-hub-tune.md) | Inbox Tune from the phone |
| [go-hub-watchman.md](go-hub-watchman.md) | Watchman from the phone |
| [go-hub-alerts.md](go-hub-alerts.md) | Pushes over the relay, notification settings, relay health, latency samples |
| [live-link.md](live-link.md) | The one socket between phone, relay and hub, end to end |
| [iphone-chat.md](iphone-chat.md) | The AI chat over the hub |

## Packages

| Package | What it is |
|---|---|
| `internal/hub/secure` | The one sealing choke point: envelopes, wire record names, keyboxes, asset encryption, the four-digit SAS. Everything that leaves the hub is a `secure.Record` from the `Sealer`. The Swift twin is the Kit's `SecureTransport`, pinned by shared vectors (`make e2e-vectors`). |
| `internal/hub/state` | The sidecar `hubstate.db`, its migrations and the hub lock `hub.lock`. |
| `internal/hub/identity` | The hub's keys and the keyring. |
| `internal/hub/transport` | The `Transport` seam, `relay`, `cloudkit` and the in-memory `memfake`. |
| `internal/hub/switcher` | Which transport is active, and who may change it. |
| `internal/hub/link` | Codes, hellos, the confirmation, grants, unlink. |
| `internal/hub/actions`, `actions/handlers` | The processor with its exactly-once ledger, and one handler per action kind. |
| `internal/hub/slices`, `slices/sources` | The publisher, and one source per slice kind. |
| `internal/hub/alerts`, `internal/hub/measure` | Pushes, and content-free latency samples. |
| `internal/hub/platform`, `internal/hub/hostkind` | Owner-away, keep-awake and the peer uid; the kind of host. |
| `internal/hub/adopt` | The hand-over of a Swift hub's state. |
| `internal/hub/hubtest`, `internal/hub/relaytest` | Test only: the Go phone emulator and a hosted relay. |
| `internal/sessionstart` | Sessions created in Go: placement, launch, and `Port`, the hub's `handlers.SessionPort` over the session host. |
| `internal/sessionhost` | `watchtower session-host` (below). |
| `internal/sessionstate` | The session state resolver shared by handlers and sources, pinned to the Swift `SessionControl` by fixtures. |
| `internal/askanswer` | The one answer path of owner asks and permission requests. |

The `aoh_*.go` files in `internal/hub` are the always-on hub's: [always-on-hub.md](always-on-hub.md).

### `internal/askanswer`

`Answerer.Answer` is a guarded `status = 'open'` compare-and-set, with the caller's `Also` writes in the same transaction; then the line is delivered through `SessionPort` under PROJ-12's gates, and held while the session cannot take it. `ClosePermission` is the `status = 'pending'` twin with `decided_by`.

There are two instances, never shared: the hub's (held lines in `hub_meta`) and Watchman's worker's in the daemon (`<workspace>/watchman_held_asks.json`). The compare-and-set prevents a double answer, not a shared instance. Request parsing, scope checks and phone texts stay in the hub's handlers.

## Order of a phone's actions

- Each phone numbers its actions (`action_seq`). The processor holds an action ahead of a gap and asks for the missing ones with one `resend_from`, asked again once it is 10 minutes old and another action is read ahead. The phone answers a number it will never send with `skip_to`.
- Every action has a ledger row and is echoed with its final outcome. Only some kinds (`ReceivedEchoKinds`, or `KindOptions.ReceivedEcho`) are echoed `received` first. A phone that sends no numbers is served unordered.
- **The relay** has one mailbox per phone. **CloudKit** has one shared `RelayZone`, read once per pass: each record goes to the phone its envelope's sender names, a name that names another device is dropped (`sender_mismatch`), and a failed phone's records wait for the next pass with the zone token held back.
- Only a record whose own content fails is struck, and it is passed over after 3 failures over at least 10 minutes. A store or transport error never strikes.
- A phone's `device` record (its facts, its request to type, its relay id) goes through `link.Center.ApplyDeviceRecord` on both routes.

## CLI

`watchtower hub …` (`cmd/hub*.go`). **One write rule**: with the hub lock free the CLI writes the sidecar itself; while a hub holds it the write goes over `<hub dir>/hub.sock` to that hub (peer uid checked), so the sidecar never has two writers. Refusals print classes only.

The verbs work in `WATCHTOWER_HUB_DIR` when it is set, else in the live dir. On a Mac whose Swift hub state still waits for adoption every write is refused with "Mobile on this Mac is run by the Watchtower app." (`hubWriteDir`). The JSON keys are pinned by tests.

| Verb | What it does |
|---|---|
| `hub status` | The running hub's state and why it is off or paused (below) |
| `hub phones` | The linked phones: device facts, grants and requests, `transport`, `paying`, `undelivered` (held actions plus 1 for an open gap), `mailbox_full`, `alerts`, `apns_failure`, `notifications_off`, `work_alerts_off` |
| `hub pair [--stream]` | Pairs a phone: [go-hub-linking.md](go-hub-linking.md) |
| `hub unlink <device>` | Removes a phone |
| `hub allow <device> typing\|permissions\|start_sessions\|chat [--revoke]` | Gives or takes a grant |
| `hub name <name>`, `hub enable`, `hub disable` | The name phones show; the owner's switch |
| `hub recordings on\|off` | Phone recordings; `on` is refused before any Desktop heartbeat (`no_transcriber`, exit 0 with `stored: false` under `--json`) |
| `hub recording claim\|progress\|finish\|list\|discard` | The recording jobs the Desktop works. `discard` takes a `failed` job only: it deletes the row in one write transaction, then the audio, and a claim that came first wins. `list` is refused under an agent marker |
| `hub desktop heartbeat` | The Desktop is running (macOS only) |
| `hub diagnostics [--days 1..7]` | Latency percentiles per step, transport and kind; reads the sidecar with no hub running |
| `hub adopt`, `hub keychain-probe` (hidden) | [go-hub-hosts.md](go-hub-hosts.md) |

### `hub status --json`

- `state` is `off`, `starting`, `running` or `paused`; `reason` is one of the classes in `internal/hub/status.go`.
- Also `hub_id`, `relay_device_id`, `transport`, `dir`, `host`, `mode`, `phones`, `recordings`, `adoption`, `bridge`, `identity`, `switched_at`, `switched_by`, `transcriber`, `cloudkit`, `kept_recordings`, `name`, `relay`, `epoch`, `epoch_age_days` and the always-on fields.
- **Null means unknown**: `paying_phones`, `apns_failures` and, in `hub phones`, `paying`, `undelivered`, `mailbox_full` and `alerts` are null when the read behind them failed or the hub cannot know. `apns_failure` in `hub phones` is null only when the status read failed; an `apns_failures` that is itself null reads there as "", no failure. `notifications_off` is a plain bool, false when unknown.
- The status file names the process that wrote it; a dead writer's live facts are dropped.
- **`off_delete`** follows the owner's off: `ok`, `pending` or `failed`, and the last try.

### What the owner's off does

It deletes the records the hub published (POLICY-03's wipe) through the running transports before the hub stops, and retries while off, 1 min doubling to 1 h. It removes the staged assets, which a plain stop keeps.

It also unlinks every phone (`supervisor.unlinkForOff`: the row and grants, the keybox read, a new epoch) and refuses each waiting one, at every reconcile while the switch is written off; one phone that fails does not stop the rest. So turning on again needs a new pairing. The hub's identity key stays. The policy's off never unlinks.

## The sidecar

`<hub dir>/hubstate.db` belongs to the process that holds `hub.lock`. It is never `watchtower.db`: the hub reads the workspace database through its own read-only handle and writes it only through the handlers' guarded writes.

Migrations are goose files in `internal/hub/state/migrations`, applied on open; each file's header says what it adds and why. What matters for the next one:

- `00001_swift_baseline` is the Swift hub's schema with `IF NOT EXISTS`, so an adopted sidecar opens.
- **No content.** New columns hold ids, counters, timestamps and error classes only. The exceptions are the unsealed device labels (`devices.model`, `devices.app_version`, `pending_devices.app_version`), `held_session_lines.line` (a phone line held behind the owner's draft) and the Swift baseline's own columns. The canary test checks it.
- **Kept work survives a restart** in `control_queue`, `held_actions`, `held_session_lines`, `running_actions`, `late_echoes`, `early_starts`, `alert_pushes` and the recording jobs. A `late_echoes` row (a `SealLocal` blob) is stored in the transaction that removes the held line, one per record and link, and goes once the processor decided it.
- `devices.last_contact_at` is written each daemon cycle and never moves back (`Store.SavePhoneContacts`). A phone's model and version are written at link and refreshed by its `device` record; an empty value keeps the stored one.
- A lapsed phone's relay actions from before the lapse are never applied later (`relay_skip_before`, `relay_skip_seq`).

## `session-host` protocol v2

The host (`internal/sessionhost`) answers v1 and v2 hellos; a v2 client refuses a v1 host and never replaces it. v2's operations never bind the connection to a session, so the hub never takes a run over from the app's window.

- `List`, `InputTo` (bytes into one run and launch: the phone's Interrupt, the Desktop pane's replies; never the owner's draft), `Deliver`, `PromptHint`, and `Stop` (its exit carries `requested`, so no PROJ-18 cleanup follows).
- Every launch of a row gets the next value of a per-row launch counter, and `InputTo`, `Deliver` and `Stop` name it.
- **`Deliver`** is PROJ-12's delivery inside the host: bracketed paste, the settle pause, `DeliverCheck` before the Return, `hold_if_prompt_text` for PROJ-16 lines. Outcomes: `submitted`, `typed`, `held`, `no_paste_mode`, `no_session`, `unknown`. An attached client's `left_typed` event names the request and whether the line ends in a backslash.
- **Native lines.** A host that lists `native_line` also takes `allow_native` and `conversation`: the line may go through the agent's own input channel, so a draft does not hold it and no Return is written. `unknown` means the channel took the line and did not confirm it: it is never sent again, and every caller keeps it as "may have arrived". An older host leaves the field out and gets the paste. See [workbench.md](workbench.md).
- The hub delivers an ask's answer natively, and never a phone's typed, wrap-up or held line (`TestPhoneLinesNeverGoNative`). An answer whose line is `unknown` sets `owner_asks.line_unknown`, and the phone gets its record again.
- One `Deliver` per recipient runs at a time, so a blocked session does not stop the hub's state loop (`TestBlockedAnswerDoesNotStopTheStateLane`).

PROJ-12, PROJ-16, PROJ-20 and PROJ-21 list the Go guards ([workbench contracts](../inventory/workbench.md)).

## Sessions from the CLI

`watchtower workbench session start … --json` answers at once, and a detached hidden `workbench session finish` places and launches the row in the session host.

- The first prompt comes on stdin only (`--brief-stdin`) and reaches the finish over an inherited pipe.
- A missing agent binary exits 3 with `{"error":"agent_not_found"}` and writes no row.
- The finish holds the workbench's placement lock (`<workspace>/workbench-<id>.place.lock`, `sessionstart.PlacementLockPath`; the Desktop's launch path takes the same flock) from the place decision until the run is in the host, at most 60 s. Its whole budget is 3 min (`sessionstart.FinishBudget`).
- It writes the line about the place on the row (`terminal_sessions.start_notice`), fails a row it could not move into its worktree instead of deleting it, and watches the launch 3 s for an exit 127. The Desktop's reasons are pinned by `internal/sessionstart/testdata/desktop_contract.json`.
- `session start` and `session stop` refuse another workbench inside an agent's terminal session.

A phone's start answers before the launch: [go-hub-actions.md](go-hub-actions.md), "Early session start".

## Test workspace

`hub.FromEnv` gives the test mode when `WATCHTOWER_HUB_DIR` is set; it never falls back to live.

| Variable | Meaning |
|---|---|
| `WATCHTOWER_HUB_DIR` | The absolute hub dir. Refused when relative or inside `<app support>/MobileHub` (symlinks resolved) |
| `WATCHTOWER_HUB_TEST_WORKSPACE` | Must equal the daemon's active workspace and start with `hubtest-`, else `not_test_workspace` |
| `WATCHTOWER_RELAY_ORIGIN` | The relay, e.g. a local stand |
| `WATCHTOWER_SESSION_HOST_SOCKET` | The session host to use. Unset, a refusing port answers every start, stop, line and Interrupt, so a test workspace never reaches the Desktop's host |

To run one: make a workspace `hubtest-<name>` with its own config and database (never the live one), point the variables at a temp dir, a local relay and a test session host, run `watchtower sync --daemon`, then `hub enable` and `hub pair --stream`.

## Testing

- `go test ./internal/hub/... ./internal/sessionhost ./internal/sessionstart ./internal/sessionstate`: the Go guards of PROJ-12/16/20/21, FEED-05 and POLICY-03, and the order rules on `memfake` for both transports.
- `TestCanary_NoPlaintextLeavesTheHub` puts a marker in every slice row, action payload, alert and recording. None may appear in a frame, an attachment, a log line or a sidecar cell outside the known plaintext columns.
- `hubtest.Phone` answers `resend_from` as the Swift phone does, with the same bytes as a new version. The hub then reads an identical record again; it is held, applied and echoed once (`TestIdenticalRecordRedeliveredAfterTheCursorMovedIsSame`).
- `relaytest` enforces the relay's size limits, its vouch gate and the order of its refusals; `DropAfterNext` cuts a socket after an operation.
- `make relay-interop RELAY=<relay checkout>` runs the hub and the Go phone against the relay's local stand; `make relay-interop-kit` and `make relay-interop-kit-hub` use the Kit's phone.
- `make hub-smoke` (`cmd/hub_headless_smoke_test.go`): daemon, pairing without a terminal, a stub session, a typed line, the `needs_relay` pause. Live mode on Linux, the test workspace on a Mac.
- A Linux build needs a Linux machine: SQLCipher is cgo, so `GOOS=linux go build` does not work on a Mac.
- Order over real CloudKit and a switch between transports with real phones are covered only by fakes and the local stand.
