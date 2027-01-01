# Always-on hub: automations and external effects

Where a recipe runs when there are two hosts, what happens to a run when the lease moves, and why nothing repeats a Slack send or a Jira write by itself. Overview: [always-on-hub.md](always-on-hub.md). Contracts: [AOH-01](../inventory/always-on-hub.md), [AUTO-04, AUTO-06, AUTO-08, AUTO-10](../inventory/automations.md), [AGENT-05](../inventory/agent-actions.md). Automations in general: [automations.md](automations.md).

## Which host runs a recipe

The executor and the scheduler ask `Daemon.AutomationsLease` (`automations.HostLease{Held, Epoch, AOH}`). An unlinked host holds epoch 0 and behaves as if there were no always-on host.

| Recipe | Runs on | On the always-on host |
|---|---|---|
| Personal | the lease holder | runs while it holds the lease |
| Workbench | the Mac only, never journalled | its due time passes, a queued run ends `cancelled` / `not_runnable` |
| `slack:live` | the Mac only | the same |

- On a non-holder primary a workbench recipe's due time passes without a run (AUTO-10).
- On the always-on host the CLI's `automations run`, `dry-run` and `reply`, and a press on such a recipe's card, are refused before anything is queued (`TestAOHMacOnlyRecipesRefusedOnTheAlwaysOnHost`, `TestInboxAct_ReplyPressMacOnlyOnTheAlwaysOnHost`). A waiting run of one is left for the Mac.
- `automations cancel` of a personal run needs the lease, asked before and again inside the transaction (`TestAOHCancelRechecksTheLeaseInItsTransaction`). A workbench run can always be cancelled.
- **A CLI dry run** reads the real lease from files, so it is checked like the daemon's run. When the lease moves during it, its end is refused with an error. Its row then keeps a concurrency slot until the holder ends it, one minute past the run's budget. The holder cannot tell an exited CLI from a live one, which may be on the other host.

## When the lease moves during a run

Runs, steps and replay are `Journal` rows, for personal recipes only. A write after the lease is lost never ships. The primary's copy of a run that the other host resumed is the same row (`TestAOHResumedRunShipsBackToItsOrigin`).

- **Running run.** Each run is tracked with the epoch that it was claimed under. At each poll `fenceLive` cancels it when the lease is lost or the epoch differs. It writes nothing more, and its row stays `running`. The next holder's sweep ends it as `failed` / `interrupted` (`TestAOHRunningRunStopsWhenTheLeaseLeaves`).
- **Waiting run.** It parks while the lease is lost and leaves without a write when the epoch moves. The new holder resumes it once from its replay (`TestAuto08_ResumesOnTheNewHolderOnce`, `TestAOHLiveWaitNeverResumedTwice`). A wait that was not ready when its `pause_timeout_hours` ended while it was parked ends `expired` once the lease is back, even if it is ready by then (`TestExecutor_DeferredExpiryNotResumed`).
- **Workbench run.** The lease never stops it (`TestAOHWorkbenchRunNeverStoppedByTheLease`).
- **The same host takes the lease again** under a new epoch: its runs leave too, because Pack voids what they wrote in the gap.

**The end is fenced twice**: before the transaction and as its first statement (`RunFinish.Fence`). The inner check uses the in-memory gate (`ExecutorOptions.LeaseNow`), because the other probe may itself write and must not run in a transaction. A refused end writes nothing: no usage, no auto-disable, no retry. It marks the runs for a new sweep, so the slot is freed even when the lease comes back at the same epoch (`TestAOHFenceRefusedFinishSweptWhenTheLeaseReturnsAtTheSameEpoch`).

**Sweep.** A new epoch's sweep leaves this executor's own live runs alone (`TestAOHSweepLeavesLiveRuns`). A failed sweep is tried again before anything is claimed (`TestAOHFailedSweepIsRetried`).

**Known window, on purpose.** Outputs ship without the lease (`JournalOwner`), a run's end does not. An end that commits after the last renewal, followed by a lost lease, ships its card but not its end. The new holder then ends the run as `interrupted` and the card stays. If the run row never shipped, the peer skips the card as an orphan. Withdrawing the card too would also drop the owner's later Done, Dismiss and presses on it.

### Ids that work on both hosts

- A script sees `trigger.run_id` as the run's id on the host that queued it. Go code in the run gets this host's own row id in `TriggerInfo.RunID` (`TestAOHTriggerRunIDIsTheOriginsOnBothHosts`, `TestAOHPrimitiveGetsThePeerRowsLocalRunID`).
- A reply run names the pressed card by the pressing host's id. `db.ReplyOutputLocalID` finds it on either host: for a run from the peer first by `output_key`, then by the ids; for a run queued here only by the exact id, so a card that was removed and made again cancels the reply (AUTO-06, `TestAuto06_ReplyRunOnRecreatedCardCancelled`). This assumes exactly two hosts.

### A connection that is not signed in there

An `mcp()` call to such a connection ends the run with `connection_unavailable: <cause>`, which the script cannot catch. In the same transaction it writes one system card, "<connection> is not signed in on the always-on host", with a button to the sign-in (AUTO-04).

- There is one card for each automation and connection, under a key that recipes cannot use (`automations.UnavailableCardKey`, `TestAOHRecipeCannotWriteTheReservedUnavailableKey`).
- A later failure rewrites it. The same text keeps its read state. A card that the owner closed before the run is opened again; one closed during the run stays closed (`TestAOHSystemCardClosedBeforeTheRunReopens`).
- When the card cannot be written the run still ends, as `failed` / `backend` (`TestAOHUnavailableCardWriteFailureStillEndsTheRun`). A dry run writes no card.
- **On the Mac** the button opens `watchtower-nav://settings/mobile#always-on-host`. Inbox cards alone may open this Settings link (`InboxCardLinkPolicy`, `AppState.inboxCardScreenIDs`); in chat answers it stays plain text. Guards: `InboxCardLinkPolicyTests`, `AlwaysOnHostSettingsLinkTests`.

**Writers.** Personal run rows: the lease holder's executor, and the CLI under the same check. If both hosts believe for a moment that they hold the lease, the real holder's copy wins. Workbench run rows: the Mac only. Recipe rows: each host's indexer for its own files.

## External effects: begun first, never repeated

An External tool call (a Slack send, a Jira or Linear write) claims its `agent_actions` row as `executing` before the effect. On a linked host that row and the run row must reach the relay before the effect is made.

**The barrier.** `Registry.apply` calls `Binding.BeforeEffect` between the claim and `Execute`. For a journalled run it checks the lease, waits until both rows shipped (`host.Host.ShipThrough`), and checks the lease again.

- It waits only for the keys of these rows; another row that is stuck does not hold it (`TestAOHShipThroughOnlyItsRows`).
- **It fails closed**, so the effect is not made: a row that is not journalled, a key that Pack set aside, a void since the claim (also when the lease came back under the same epoch), or no runner (`TestAOHShipThroughFailsClosed`, `TestAOHEffectVoidMarkIsReadBeforeTheClaim`).
- With the relay down it waits until the step's time ends. It never reports success (`TestAOHShipThroughRelayDownNeverReturnsNil`).
- Unlinked hosts and workbench runs have no barrier.
- **The slot executor** (built-ins, watch recipes) has the same barrier, but checks the lease for the effect only (`ExecutorOptions.EffectLease`). Its runs are claimed at epoch 0, so the run fence would end every one of them (`TestAOHEffectSlotRunChecksTheEffectLease`).
- An inline apply whose end was not written gives the script a `ToolError`, never a receipt to wait on; `{wait: true}` on it would hold the run and the hand-back.

### Settling a stranded effect

When a host dies between the claim and the result, the row stays `executing`. On a linked host `Executor.settleStrandedEffects` settles such rows after each sweep, and every 5 minutes (`settleRetryGap`) while it holds the lease. An unlinked host keeps the rule of AGENT-05: the row waits for `actions apply --force`.

- It takes only automatic External rows of ended personal runs that no executor of this process still runs and that never finished before (`applied_at = ''`) (`TestAOHStrandedEffectsScope`, `TestAOHEffectPollLeavesALiveSlotRunAlone`).
- It asks the tool's `Tool.Settle` (30 s), which only reads. Found: the row ends `applied`.
- **Not found is not proof**, because the old holder may still be inside `Execute`. Then, and for tools without a lookup, the row ends `failed` with `outcome_unknown: …` and one system card asks the owner to check. Nothing runs the effect again (`TestAOHEffectBegunIsNeverRepeated`).
- The lease is checked again under the write lock of each write. A poll whose settle outlasted the lease claims nothing (`TestAOHEffectNoClaimAfterTheLeaseMovedInTheSettle`).
- The owner can still retry an `outcome_unknown` row. That is the one way an effect without a lookup can be made twice.

### How each tool finds its effect

| Tool | Key | Lookup |
|---|---|---|
| `send_slack_message` | none stored | the owner's own message with the same text, from one minute before the proposal |
| `create_linear_issue` | `issue_uuid`, the issue's id | by id |
| `add_linear_comment` | `comment_uuid`, the comment's id | by id |
| `create_jira_issue` | `effect_key` in the issue property `watchtower.effect` | issues of the project created since the proposal, whatever their summary, type or reporter now |
| `add_jira_comment` | `effect_key` in the comment property | comments since the proposal, newest first |
| `transition_*`, `assign_*` | the pinned target | the issue already has that status id or assignee |
| `update_*` and all others | none | none: always `outcome_unknown` |

- Normalize pins a new key for each proposal and overwrites any value from the model.
- For a transition or an assignment the lookup cannot tell its own write from the same value set by someone else. That is accepted: it is the end state that the owner approved.
- The Jira lookups allow 2 minutes of clock skew (`effectLookupSkew`) and stop after 10 pages with "cannot tell". Comment pages overlap by one; if the overlap does not match, the list changed and the answer is "cannot tell".
- **Jira transitions are pinned by id**: the transition, its destination status and the status at propose time. Execute sends only that transition while it still leads there, and otherwise asks for a new proposal, because another transition into the same status can have other screens and post-functions. When source and target status are equal, the status proves nothing: "cannot tell".
- Rows from before the keys settle as not found, and their retry uses the old path.

### Retries

- The error `tools.EffectNotMadePrefix` ("not made: ") says that this attempt did not reach the effect. `tools.EffectNeverMadePrefix` ("not made: never attempted: ") says that no attempt did.
- **Only "never attempted" skips the lookup.** After a plain "not made" an earlier attempt may have landed, so Slack and the keyed tools look first (`TestAOHEffectBarrierNeverMadeSkipsTheLookup`, `TestAOHEffectSlackRetryAfterARefusedBarrier`).
- The claim requires the error that the retry read (`db.ClaimAgentAction`), so a retry that another apply overtook loses (`TestAOHEffectRetryClaimIsTheReadItDecidedFrom`).
- A duplicate is worse than a refusal. So a Jira comment retry on an issue with more than 10 pages of new comments fails with "cannot tell".

### Writers of an `executing` row

The run's own apply, `actions apply --force`, and the settle pass. Each write is a compare-and-set from `executing`: the first wins and the others write nothing. The settle also requires `applied_at = ''`, so an owner's forced apply wins (`TestAOHStrandedEffectOwnerRetryWins`). `agent_actions` ships without the lease, so a holder that lost the lease during `Execute` of an External tool writes no result (`TestAOHEffectResultFencedAfterTheLeaseMoved`); the other host's settle is what both end with. A tool that is not External is not fenced at its end, because nothing would settle its row.

Limits:

- An old holder still inside `Execute` can land its effect after the new holder settled the row as unknown. The card covers this.
- The lease can lapse between the check and the commit, as for a run's end.
- A Slack text that mentions another host's account id cannot be looked up, so it ends `outcome_unknown`.
- A message with the same text that the owner posted by hand in the window counts as the send.
- `mcp()` calls have no begun record, and a crash during one is not settled.
- Lookups run one after another inside the executor's poll.
- A lease that moved to the other host and was then unlinked, all inside one effect's checks, is not seen.

## Tests

`internal/automations` (`TestAOH*`), `internal/aoh/host` (`TestAOHShipThrough*`), `internal/tools/jira_settle_test.go`, `internal/tools/linear_settle_test.go`, `internal/jira/effect_test.go`, `internal/linear/mutations_test.go`, `cmd` (`TestAOHCLILease*`, `TestAOHDryRun*`). `TestApprovalHook_EveryWriterNotifies` lists every writer of the row.
