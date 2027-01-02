# Relay client: subscription, payer rules, pushes and timings

Who pays for Relay, what the phone and the hub do when that changes, the Relay screens, relay pushes, and the measurements the phone keeps.

Overview: [relay-client.md](relay-client.md). Deleting the account: [relay-client-deletion.md](relay-client-deletion.md). Guide: [iphone-relay.md](../guide/features/iphone-relay.md). Decisions with their sources: `docs/superpowers/plans/2026-11-03-relay-client-phase-4.md`. Shots: `make mobile-shots SHOTS_ONLY=relay-phase4`.

With an empty `WATCHTOWER_RELAY_ORIGIN` there is no StoreKit call, no `Transaction` stream, no `register_push`, and no Relay card, Connection section, subscription screen or banner, except the one that needs `hub_on_relay`. Settings → Diagnostics works without an origin.

## The account on the phone

- **`HostedRelayAccount`** (Kit) runs `get_account_state`, `submit_transaction` and `register_push` over the one `HostedRelaySession`. It keeps the account id in the Keychain item `relay.account`, bound to its relay. An op lost on the socket is not resent. `probe()` is the login `get_challenge` alone. Neither `probe()` nor `deleteAccount()` registers the phone.
- **StoreKit** is behind `RelaySubscriptionStore`; only `StoreKitRelayStore` imports it.
- **`RelayAccountCenter`** is one per process, built only while the relay is available, and is the only reader of `HostedRelaySession.events`. Its `phase` is `checking`, `unknown`, `free(ended:)`, `paying(grace:macs:)` or `moved`.
- It persists `relay.wasPaying` (for the ended and moved banners) and `relay.holdsSubscription` (the claim). Both belong to the origin in `relay.origin`: `init` clears them when it is missing or names another relay.
- The first pass runs from `foreground()`, at most once a minute, never from `start()`, so a push launch stays frugal. A paying read corrects an expiry control; a failed read after an expiry control still lapses.
- A paying read after a non-paying phase calls `lapseEnded()` on every session.

### Transactions

- A transaction comes from StoreKit each time. A current one is finished only on an entitlement answer, once per id.
- A Buy first finishes the expired and revoked rows, once it has the account id: StoreKit answers a buy with a row it holds unfinished instead of selling a new period.
- A raw error is `.notReached`. A definite refusal leaves the row unfinished; the automatic paths send it once per launch, an owner's press always.
- `unconfirmed` is recomputed from `Transaction.unfinished` and counts a row only while its paid period is current.

### Only a press moves the subscription

The relay moves a subscription on any fresh submit, and StoreKit hands a renewal to every phone on the Apple ID. So the automatic paths (the sweep, `updates()`) send by `relay.holdsSubscription`:

- true (a paying read or an entitlement answer): any row;
- unset: only a row whose `appAccountToken` is this account (the killed first purchase);
- false (`moved`, `SUBSCRIPTION_MOVED`): none.

Further rules:

- A press always sends. A skipped row stays unfinished and sets no `unconfirmed`.
- Every claim reads before it sends, on every automatic path. A move stops there and writes false. Otherwise it sends, then reads again if it sent anything, so an unsent renewal cannot lapse Macs. A failed read sends nothing.
- An Ask to Buy row approved while `purchase == .pending` goes as the press's own.
- So does the row of a Buy that StoreKit answered as cancelled but Apple finished after all (a sign-in or a dialog after the payment sheet). The row must be current, carry the account's token, be no renewal, not be refused in this launch and not have been unfinished before the press. The next press drops that token.

## Screens

Text lives in the model of each screen, each with a `*CopyTests`: `RelayCardModel` (the card in Towers), `MacTransportModel` with `MacDetailView` (Connection), `RelaySubscriptionModel` with `RelaySubscriptionView`.

Order of frames on the subscription screen: a running press, paying, `unconfirmed`, `updateRequired`, the result. `updateRequired` stops a sale, never an answer.

- **`unknown` sells nothing** and never says Relay is on. The screen shows "Couldn't check your subscription. Check your connection." with **Retry**. StoreKit's own answers and a Buy's `accountFailed` keep their line, and their button becomes **Retry** too. While the first read is out the frames show "Checking your subscription…".
- **Retry is `recheck()`**: `start()` again when a locked Keychain stopped it (it never creates an identity), then the foreground's claim-aware pass at once. A pass it joined that read no answer is followed by one more.
- **After a press the relay entitled**, `pendingEntitlementSince` is recorded when the answer comes, before the row is finished. Until a later read or a `SUBSCRIPTION_MOVED` control settles it, the press shows `boughtNotConfirmed`, across a close and a reopen, never **Subscribe**: the row is finished, so nothing in `unconfirmed` holds a second sale back.
- Its **Try Again** only runs `recheck()`. Only that settlement and a new press's confirm clear the pending mark. A Restore cancelled after an answer settled it ends on that answer.
- A `.done` screen follows a later non-paying answer or a move control back to the price.

### Banners

`RelayBannerModel` gives at most one, atop the Inbox. First match wins: update the app, relay-only and not paying, moved, ended, free on a relay Mac, relay unavailable (after 60 s, with the offer to switch at 10 min; never an automatic switch).

- "Back on iCloud" shows only once this hub's route moved.
- A charged owner is never told "Subscribe" or "ended".
- The banner is a plain card, because orange means "waiting for you".
- `relayUnansweredSince` is in memory only.
- The Macs' line and the Connection footnote say "your subscription ended" only for a phone whose own phase is `free(ended: true)` or `moved` (`RelayAccountCenter.Phase.subscriptionEnded`). Others read the plain "iCloud".

## Asking a Mac to change transport

`HubSession.requestTransport` (`TransportRequest.swift`):

- One open request per hub; `LinkRecord.transportRequest` is written first.
- A `transport_switch` toward iCloud goes on both transports with one control id; the iCloud copy is written directly.
- `TransportFollowerPolicy` asks for it on a lapse with `reason: entitlement_expired`. A subscription move uses the same word, so a Mac another paying phone uses stays. A lapse leaves `relayUpgrade` and the slot alone.
- An owner's request gives up after 24 h (`macNoAnswer`, withdrawn). Its control id is owed in `LinkRecord.withdrawalsOwed` until the queued row and the iCloud copy are gone. The list lies beside the request, so a later request keeps the debt; it is retried at each activation and launch.
- A lapse's request keeps its copy (`lapseNoAnswer`, "It moves to iCloud when it's back."). A relay-only hub is never asked.

## The hub: when nobody pays

Two rules move a desktop hub from the relay to iCloud. Both go through `Switcher.accept` under the switcher's mutex, like a person's switch: last accepted wins. The five-minute anti-flap still binds the way back to the relay.

**Rule 16, the fast one** (`internal/hub/switcher/entitlement.go`), runs when the hub hears that a phone's subscription ended: the control, the phone's own request, or a write refused `ENTITLEMENT_INACTIVE`.

- The Mac stays on the relay while any phone that holds this Mac in a slot, other than the lapsed one, pays, linked to this Mac or not. Only the lapsed phone leaves, told `hub_on_relay`. A paying phone that never added this Mac does not count: the relay's list does not carry it.
- When nobody pays the Mac moves, whatever the routes: a phone without an iCloud route loses its connection until a re-link.
- The pass only records the lapse (`hub_meta.lapse_pending`, with its time) and kicks. The Step decides over one fresh account read, bounded by the old-side timeout, with no switcher lock held; `othersPay` is the one place that decides over the list. A failed or stale read decides nothing and is retried at every Step, without limit.
- Recording the lapse also deletes that phone's relay keys, before any read (`queueLapse`).
- **The exception:** the phone's own `transport_switch(cloudkit, entitlement_expired)` moves the Mac at once on a read that failed or was not fresh (`moveOnUnreadable`), because a free phone's press must always work. The follower's automatic request counts too. Cost: during a relay outage it can move the Mac off a paying phone, which returns it with the Relay row. A restart forgets that the phone asked; the phone repeats its request.
- **A renewal ends a waiting lapse.** The lapsed phone's own "paying" entry is ignored only while the lapse is fresh and came from the relay (`LapseFresh`, 2 min: a stale snapshot). Past that, or on the phone's own request, it means a renewal and the Mac stays.
- Ending a lapse is never blind: `endLapse` reads the phone's relay mailbox first and raises `relay_skip_seq`, so nothing sent before the lapse ended is applied.

**G2, the slow backstop** (`internal/hub/switcher/nopayer.go`), covers a lost control, slots dropped because a new account is full, a stuck transfer and a wiped old phone. A healthy subscription move needs neither rule: the relay adopts the Mac into the new account's slots.

- `PollOther` runs `checkNoPayer` at most every `NoPayerPoll` (5 min, in memory), only on the relay with no switch pending and no ask waiting.
- It moves on two reads at least one interval apart that both said nobody pays, with the same linked phones. Only a fresh read counts: an answer from the reader's 30 s window is `switcher.ErrNotFresh`, unknown, never a second "nobody pays".
- Reset to zero by: a failed or timed out read, a paying phone, a pending switch, a phone linked within the interval, a changed phone list, no linked phone, a restart.
- **Any linked phone without an iCloud route blocks the move.** The signal is `state.ICloudRoutes`: the phone's row carries an iCloud user, which only a CloudKit link writes. An empty name is never read as a route.

The headless hub's `PayingWatch` pause is separate.

### A pass reads nothing from the relay

A hung account read inside a processor's pass would leave the record unread and starve every mailbox behind it. So `Request` toward the relay and `Stale` only record an ask (`internal/hub/switcher/asks.go`).

- Asks wait in `hub_meta.switch_asks`, oldest first, with the transport they were read on and the phone's link nonce. The Step decides them first, over one account read bounded by the old-side timeout, and answers on that transport.
- A failed or hung read counts as paying. A host that closes during the read decides nothing. A restart keeps the asks. A phone re-linked or unlinked since is dropped.
- A list that does not decode is cleared at the next Step with a log line. A request the switch record cannot take is answered `unavailable`. An answer that does not seal is retried, three tries in all (`maxAnswerTries`), while the asks behind it go on.
- An ask's acceptance and removal are one transaction. A crash between a "where it runs" answer and its removal tells the phone twice, which it reads as one answer.
- **Order:** while any ask waits, a request toward CloudKit waits behind it. Rule 16's lapse is decided right after the asks and supersedes them. G2 skips its tick and keeps its count.

### Creator checks that cannot read the owner

A check that needs the Mac's iCloud user and cannot read it is no refusal. A device record gets `link.ErrOwnerUnreadable` and stays unmarked; so does a private CloudKit hello (`HandleCloudKitHello`). The processor strikes both per record (`MaxRecordStrikes` over `StrikeWindow`, in memory), then passes the hello over with an `owner_unreadable` error line, and the phone must send a fresh one. A readable owner that is not the creator is `ErrHelloDropped`, decided once.

## Pushes

- **Wake:** `RelayPushWake` and `PushRouting` read the relay's two APNs bodies. `hub_id` comes from the envelope's clear header. A broken body, or an envelope past 3021 bytes, is no alert. On a relay route `HubRoute.pushOrigin` is `.hostedRelay`, so a CloudKit push does not wake a relay session.
- **The extension** (`NotificationService`) opens the envelope under `alert-push` with no network and no relay target. Any failure delivers the notification as it arrived.
- **Registration:** `RelayPushRegistrar` holds the hex token in memory only, with a hash in its state. It needs an existing identity (never creates one), `WTPushEnvironment` and a first foreground in this process. It sends once per launch that reaches the foreground and again on a token change. A failure stays owed.
- **A push launch opens no socket.** `startTransport` on a background boot does not call `start()`; `fetchForPush` goes over HTTPS, logging in when it must, and `setActive(true)` starts the transport once. A push fetch that brought nothing while the relay is held is `.failed`. A cold tap launch may connect at activation instead of in the boot.
- **The CloudKit alert subscription across a move:** `HubSession.makeAlertRegistrar` targets `link.cloudKitRoute` on any route of a link that offers CloudKit, so it stays saved and silent on the relay. `AppRoot.performRouteMove` waits for the old registrar to be idle, at most 10 s. A relay session calls `SharedAlertPoster.forgetSeen`, so a return to iCloud posts no burst.

### The Notifications on this iPhone switch and device records

- The switch is `DevicePayload.workAlertsOff` (wire `work_alerts_off`, true or absent, sent only while the relay is available). `AppEnvironment.setWorkAlerts` writes each hub's record. The hub stores it in `devices.work_alerts_off` and `alerts.Eligible` skips the phone. A push already queued finishes. A re-link clears it, so `AppRoot.linked` writes one record when the phone's switch is off.
- On a relay route a saved record is sent at once (`DeviceSettings.sendAfterWrite`, outside the write chain): a save there only queues.
- `link.DeviceRecord.Hosted`: no creator check, because the relay names no creator. The authority is the envelope, sealed under a key only this phone and the hub derive, and the relay's mailbox rule. The record is authenticated, not signed: a compromised hub could forge its phones' records, which gives it nothing, since it holds the grants table.
- Between the two transports' processors the newest version wins. One rollback mark covers both, and a rewrite commits record and mark in one transaction (`Claim`), with the link's nonce.
- **Farewell:** it checks only that the link it was read under still stands (`Stands`, in the unlink's transaction). The relay refuses a Mac's mailbox read once the slot is gone, so a farewell sent over the relay gets `farewellReadPause` (3 s) before `remove_slot`. The removal is already kept in `pending_slot_removals`, so a kill in the pause frees the slot at the next launch. An unsent farewell, an iCloud farewell or a cancelled wait frees the slot at once.

## Timings

Diagnostics on the phone; nothing leaves it, and no sample holds an id or text, only the action kind, a fixed vocabulary. Each table keeps 7 days and 5,000 rows per replica.

- `latency_pending` and `latency_samples`: written (the start of the first save that returned `.saved`), answered (the applied echo), effect (the first slice of a kind in `action_effect_kinds`, which mirrors the hub's `NudgeTable` and is pinned on both sides). A resend, a route move or a failed echo drops the row; the wait is 60 s.
- `latency_wake` (`recordWake`): became active to every zone read, one row per activation that fetched.
- `latency_confirm` (`recordConfirm`, through `HubSession.makeWriters`): tap to the action's `applied` echo.
- Shown in Settings → Diagnostics; see the Measurements section of [mobile-companion.md](mobile-companion.md).

## Limits

- **G2:** a paying phone in the account that is not linked to this Mac keeps the Mac on the relay with no time limit. An empty list cannot be told from a revoked account, so a sustained relay gap can move a paying owner's Mac; the return is by press. The route signal is not liveness: a wiped iCloud phone's row still counts as having a route, so a move can strand that phone. A stale row with no iCloud user keeps the Mac on the relay until the owner removes it.
- With nobody paying and a phone without a route, the hub stays on the relay and serves nobody until someone pays, the owner switches it, or rule 16 hears of a lapse. `FORBIDDEN` on an empty list and an idle hub move nothing.
- A lapsed phone with no relay id cannot be found in the account's list, so any paying phone keeps the Mac on the relay.
- A kept `not_paying` or `too_soon` can reach a new upgrade begun meanwhile: a false refusal that Try Again cures.
- A phone that stays offline through a move, or an answer that fails three tries, leaves the request without an answer.
- An alert raised while the switch is off, or before the hub read the record turning it on, gets no relay push later. `Enqueue` fires only on an alert's first save.
- **At a switch to iCloud:** a phone that got the relay push can get the CloudKit push as well. An alert settled `push_off`, `no_token`, `failed`, `forbidden` or `not_paying` before the switch arrives with no notification: `Publisher.Resignal` covers only pushes the switch dropped. A shared-scope alert raised in the move's window may stay unposted on that phone.
- A `work_alerts_off` write that keeps failing is shown nowhere; it is retried at the next foreground.
- A charged lapsed phone on a relay route has no banner; the card and Connection show it.
- A paid period is compared with the phone's clock: a clock set behind reads an expired row as current; one ahead lets a Buy finish a live row. A Buy also finishes a row in Apple's billing grace (the center does not ask `StoreKitRelayStore.isCurrent`). Restore Purchases sends it, as it reads `Transaction.currentEntitlement`.
- Expired and revoked rows stay unfinished until the next Buy.
- A tab switch counts as closing the subscription screen and clears a finished press. An outage's minute count restarts at relaunch.
- A process never brought forward leaves the relay with the last token, dropped on `BadDeviceToken`; the Desktop then shows the no-token line. The same happens to a build whose `aps-environment` differs from `WTPushEnvironment`.
- A hub left unopened by a failed rebuild, or a link whose offer later drops CloudKit, keeps its saved CloudKit subscription.
- Actions without an `action_seq` are not timed. A slice of the same kind from another cause can end a timing early.
- Now on screen reads one `registry.row` every 5 s on the main actor (`NowRelayBanner`).
- **Test signing:** `make mobile-test` signs the host with `StoreKitTesting.entitlements` (`com.apple.appstored.octane`), without which `storekitd` refuses `SKTestSession`. It never reaches an archive. Recheck the key after an Xcode bump. `storekitd` settles a process's store (sandbox or the local configuration) at its first connection, so `StoreKitRelayStoreTests` makes an `SKTestSession` before its first StoreKit query: a query first leaves the process on the sandbox and every purchase `.unverified` (seen with Xcode 27.3).

## Tests

- Hub: `TestG2*` in `internal/hub/switcher/sim_entitlement_test.go`, `internal/hub/nopayer_wiring_test.go`.
- `FakeHostedRelay+Accounts.swift` follows the relay README's `submit_transaction` rules: at most 3 moves in 30 days, a move refused for age, `billingConfigured`.
- `scripts/relay-interop-kit-hub.sh` measures the farewell's read against the real Worker and fails over 3 s. `relaytest` models the mailbox rule only with `EnforceMailboxRead`.
- The guide's claim that Relay is available is guarded by `TestRelayGuideNoLongerSaysNotYet`.
