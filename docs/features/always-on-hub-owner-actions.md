# Always-on hub: owner actions and presses

What happens when the owner edits something on a host that may not write: the refusal `not_holder`, the rows that stay local, ideas that are queued for the other host, and the key that makes one tap run once across two hosts. Overview: [always-on-hub.md](always-on-hub.md). Contracts: [AOH-01, AOH-02](../inventory/always-on-hub.md). Spec of the press key: `docs/superpowers/specs/2026-12-22-shared-press-key-design.md`.

Only the lease holder writes the replicated tables. A non-holder that gets an edit refuses it or queues it for the holder. Edits made in the Mac app itself are local and are not refused, with two exceptions: the approval of a tool that inserts a row with a bare id (below), and `reaction_command_map`. Both wait until the Mac holds the lease. The daemon's probe is `Daemon.LeaseHolder`; a host without a link is always the writer.

## The refusal `not_holder`

A command registered with `Spec.Replicated` (today `inbox.act`) is refused with `api.CodeNotHolder` when it comes over the hub (the phone) and this host does not hold the lease.

- The check runs before any ledger row and again inside the write transaction, so a lease lost in between still refuses (`TestAOHTowerRefusesActAfterLeaseExpiry`, `TestPressID_LeaseLostAtBeginWritesNothing`).
- Writes that do not go through `Ctx.Write` ask the same inside their own transaction: approvals through `tools.Registry.Fenced` (the claim included), a reminder's Done and Snooze through `db.DB.WithWriteFence`, and the phone's answer to a chat card through `Tower.HubFence` (`TestInboxAct_LeaseLostBeforeTheWriteWritesNothing`, `TestInboxAct_LeaseLostBeforeTheClaimRunsNoTool`).
- A refusal that wrote nothing is not stored in `tower_requests`, so the same `request_id` runs once the lease is back.
- On the wire the code is in `result.code` and the reason stays `not_supported`. The phone sends such a press once to the hub that holds the lease: [always-on-hub-phone.md](always-on-hub-phone.md).

### Rows that stay on this host

A chat proposal, a workbench or project proposal and a workbench recipe's proposal never ship, so the holder could never take the press. For them approve, reject, retry and dismiss run on the Mac whatever the lease says (`TestInboxAct_KeptLocalActionsRunWithoutTheLease`).

- `journal.AgentActionKeptLocal` (`internal/aoh/journal/kept_local.go`) decides this from the row itself. It is built from the same pieces as the journal's filter and checked against the triggers (`TestAOHAgentActionKeptLocalAgreesWithTheJournal`).
- **It is not simply "not in the filter".** A personal recipe's proposal that lost its run or recipe after it shipped stays fenced, and so does any row that the peer wrote (`TestAOHAgentActionKeptLocalDanglingParentStaysFenced`).
- **Tools that insert a row with a bare id still need the lease** (`tools.Tool.NeedsWriterLease`: `create_track`, `create_idea`, `remind_me`), because both hosts would pick the same ids. Without the lease the press is refused in plain words, nothing is written and the row keeps its state, so a later press works (`TestInboxAct_KeptLocalInsertWaitsForTheLease`, `TestActions_InsertWaitsForTheLease`). Every write tool must declare the flag (`TestActionsWriterLeaseToolsAreClassified`, `TestAOHInsertToolsNeedTheWriterLease`).

Limits:

- `Execute` is not fenced, so a lease lost between the claim and the insert still lets the insert land.
- A retry answers `applying` before its background claim. When the lease goes away in between, the claim is refused and only logged.
- Trusted tools that run without an approval, and the workbench's direct apply, are not covered.
- **By design** the end write of a claimed row (applied or failed) is not fenced. It records what the tool did, and nothing else settles an owner-approved row left `executing` (`TestAOHEffectOwnerApprovedEndLandsAfterTheLeaseMoved`).

## Ideas queued for the holder

A new idea needs an id from the holder. On a non-holder `ideas.create`, `ideas.from_chat` and the chat's knowledge prefix put it in the host-local table `handback_action_outbox` (`db.SubmitIdeaCreateTx`, `db.SubmitChatIdeaTx`). The lease is asked inside the write transaction, so an idea never gets a local id by a race.

The answer is `CreatedResult{PendingAction: n}` with `ID` 0. The Desktop shows the item as "Queued for your always-on hub" and offers no Open or Undo; a reopened chat turns the mark into saved once the idea came back. A payload over `db.MaxOwnerActionPayload` (256 KiB) is refused when queued.

The runner (`internal/aoh/actions.Runner`, on both hosts) has three steps:

- **Send:** each row becomes a sealed record `act/<self>/<n>`. A row that the relay refuses is tried again and does not stop the next ones. An unanswered record is put again every week, before the relay's 30 days end (`TestAOHOwnerActionPutAgainBeforeRetention`).
- **Apply** (holder only, `TestAOHAppliersRunOnlyWhileHeld`): one transaction checks the lease again and writes the idea and the `owner_actions` row. A refusal is recorded and never tried again.
- **Clean:** once the `owner_actions` row came back through the journal, the sender adds the chat mention (which never ships), marks the row done and deletes the record. Done rows are deleted after 30 days.

**Writers.** `handback_action_outbox`: the sender's screens and chat insert, its runner marks. `act/<sender>/*`: the sender. `owner_actions`: the holder's runner, in one transaction with the idea. An action in the ledger is never applied again, after a resend, a restart or a lease move (`TestAOHOwnerActionAppliedOnce`, `TestAOHOwnerActionHolderCrashAfterApply`). A sender that takes the lease applies its own (`TestAOHOwnerActionSurvivesLeaseMove`).

Limits:

- A holder that applies and is then gone for good before it ships leaves no ledger row; the next holder applies again, so one duplicate idea is possible.
- A chat mention added on the sender takes an `idea_mentions` id from its own sequence, which a later mention from the holder can reuse.
- Targets need none of this: they are keyed by host, so a target made in the Desktop is a plain insert that ships without the lease (`TestAOHDesktopTargetWhileAOHHoldsShipsOnce`). Desktop edits of `reaction_command_map` wait for the lease.

## One tap runs once: `press_id`

- `request_id` names one delivery and stays in one host's `tower_requests`.
- `press_id` (a lowercase UUID in `api.WriteParams.PressID`) names one tap. The resend to the other host and a Retry after `not_holder` carry it again. It counts only for a `Spec.Replicated` command with `Spec.PressKeyFor` (today `inbox.act`) over the hub.

**Table** `owner_presses`: `host`, `origin_id`, `press_id`, `command`, `target`, `verb`, `state` (`begun`, `done`, `void`), `result_json`, `request_id`, `at`. It ships without the lease, keyed by `(host, origin_id)`, so the two hosts' rows never collide. A new row of a press replaces only a `void` one (`TestPressRecords_UpsertOnlyOverVoid`).

### Order of a call

1. `tower_requests` by `request_id`, as for any write.
2. The press's rows of both hosts, before the lease check, so a non-holder can answer too. Another command, target or verb gives `unsupported`; `done` gives the stored result; `begun` gives `unknown`; only `void` or nothing goes on.
3. `Spec.LocalFor` (a kept-local call writes no press record) and the lease check.
4. The write:
   - **Guarded verbs** record `done` in the handler's own transaction. A handler that never calls `Write` records it after it returns, so deliveries of one press on a host run one at a time.
   - **Verbs that must not repeat** (approve, retry, approve_all, run_now, press) first commit a `begun` row together with the lease check. Success makes it `done`, a refusal with nothing written `void`. A fault leaves it `begun`, and every later delivery answers `unknown`.

A test that counts `Holder` asks must count the extra one (`towerAsks` in `internal/inboxfeed/act_lease_fence_test.go`).

### Writers and who wins

| Writer | Rows | Marker |
|---|---|---|
| tower ledger (`internal/tower`) | this host's own | none, they ship |
| `journal.Apply` | the peer's | `handback_applying` |
| `journal.Replay` | set-aside rows, back over a reseed snapshot | `handback_applying` |
| `db.PrunePressRecords` | deletes rows of both hosts after 8 days (`actions.LedgerRetention`) | `handback_applying`, so the delete ships nothing |

No host writes over the other's row. A reader of both takes `done` over `begun` (`TestPressID_DoneWinsOverBegunAcrossHosts`). On one host the first commit wins.

**Hand-back.** The new holder applies the old one's journal, press rows included, before it accepts writes. A hub call holds a call window (`Daemon.TowerCall`, `host.CallStart`, `host.CallEnd`), and the release waits for open calls as it does for an open phase (`TestAOHHandbackWaitsForOpenTowerCall`, `TestPressID_GuardedPressHoldsTheSettleWindow`). Only the release waits: a `begun` row can reach the peer while its call still runs, and the peer answers `unknown` until then. A call that gets no window answers `not_holder` and begins nothing.

**Mixed versions.** A hub that knows the key announces `capabilities.press_ids: "on"`. The phone sends a refused press on only when both hubs do.

**The phone** keeps the id while the press is busy, rerouted, refused `not_holder` or not delivered. A success, another refusal or `unknown` drops it, and an edited press is a new one.

### Limits

- The record must have shipped. A press applied on a host that is cut off before it ships, with a second copy on the other host, applies twice.
- A crash between `begun` and the act leaves `unknown` for good. The next tap is a new press, so a crash after the act can lead to a second Run Now.
- A Run Now whose run row was voided after a gap, while its press record shipped, answers `done` on the peer for a dropped run.
- On the phone, an applied echo can remove the outbox row before the refused row is cleared. If the app is killed in between, the refused row ends with the "wasn't applied" notice after 600 s, and the owner can press again under a new id.

## Tests

`internal/aoh/actions`, `internal/tower/holder_test.go`, `internal/tower` `TestPressID_*`, `internal/inboxfeed`, `internal/aoh/journal/owner_presses_test.go`, `internal/db/owner_presses_test.go`, `internal/aoh/simtest/press_test.go`, `cmd/aoh_runner_test.go`. Phone: `InboxPressIDTests`, `AOHNotHolderResendGlueTests`.
