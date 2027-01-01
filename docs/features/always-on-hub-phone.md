# Always-on hub: the phone's one workspace

How the iPhone shows a tower and its always-on host as one workspace: pairing, reading the lease, which hub serves the Inbox, and sending a refused press to the right hub. Overview: [always-on-hub.md](always-on-hub.md). The Go side of a press: [always-on-hub-owner-actions.md](always-on-hub-owner-actions.md). Other parts of the phone: [mobile-companion.md](mobile-companion.md), [live-link.md](live-link.md).

## Pairing the two hubs

Each hub's heartbeat carries `aoh_link` (`wire.Heartbeat.AOHLink`): the link id, its role, its host id and its peer's. The phone joins two of its hubs only when both heartbeats name each other under one link id (`AOHWorkspacePair.find`). The pair and a seen removal are kept in `UserDefaults` (`AOHWorkspaceMemory`), so they outlive a relaunch and a tower that dropped its link.

## Reading the peer zone

`AOHPeerZoneFetch` reads `peer/<link>` over the phone's relay session and keeps only the lease, `removed/` and `kb/` names.

- It runs on pull to refresh, and at most once a minute when a hub of the workspace fetched (`AppEnvironment.refreshWorkspace`). The lease is stale after `AOHPeerZoneReader.leaseTTL` (600 s) by the relay's save time.
- An expired token reads the whole zone once. Not found means that the zone is gone. A read that is cut, or still has more after 50 pages, keeps its cursor and goes on next time.

**Keys** (`AOHWorkspaceKeys`). Each whole read opens this phone's keyboxes before the lease, so a lease sealed under a new epoch opens in the same read.

- Only the pair's two hubs count as writers, by their signing keys.
- **Only a box that opens moves anything.** A forged record with a high epoch in its name never drops held keys (`AOHKeyboxReaderTests.testAnUnopenableNewerBoxRetiresNothing`).
- An epoch whose box is still in the zone stays, even when that box did not open now, because the host deletes the boxes of dropped epochs (`testAHeldEpochWhoseBoxIsPresentButUnopenedStays`). A held epoch below the oldest box that opened, with no box left in the zone, is dropped.
- The ring is in the Keychain, one item for one link, so a relaunch opens the lease before it reads a box (`testTheRingSurvivesARelaunch`). With the Keychain locked or failing, the ring in memory serves and is saved on a later read (`testAKeychainThatCannotSaveKeepsTheRingInMemory`).
- Writers: each whole read, and Forget. The phone never writes a keybox.

## What the screens show

- **The host is never a hub of its own.** The switcher shows its tower with a line "Always-on host: <name>". The line below (`AOHSwitcherLine`) says keeping, away after 5 minutes, catching up, or needs you with the reason.
- **The Inbox tab shows the holder's Inbox** (`AppEnvironment.inboxSession`). Whether the Inbox is on, Allow always and the away line come from the holder's heartbeat; the name and the phone's grants come from the tower on screen. When the holder changes, the Inbox goes back to its root, because pushed screens hold the old hub's card ids.
- **Chats** has no New chat while the host holds the lease, and says what the host keeps going.
- **Settings → Towers** keeps the host's row, because moving a row needs the list index to equal the registry index.

**Chat proposals stay on their hub.** The approval cards of the Inbox Tune sheet and of a Watchman goal chat are looked up and decided on the tower whose chat it is (`AppEnvironment.proposalChat`), never on the holder. The actions behind them never ship, and the host numbers its own actions, so the same id there is another action. The sheet keeps the hub that it opened with (`AOHProposalsStayOnTheirHubTests`).

## A press refused with `not_holder`

The refusing hub wrote nothing, so the phone sends the press once to the hub that `AOHResendPolicy` names (`AppEnvironment.resendNotHolder`).

- **The same card only.** The holder gets the press only when its feed shows the same card: the same id and `content_hash`, or the same ref for a row (`InboxCenter.carries`).
- **An approval is never sent on.** Each host numbers its own actions, so the holder's action with that id is a different one, and the hash of the arguments does not name the tool. The refusal stays with its Retry on the hub where it was pressed.
- **Both hubs must announce `press_ids`**, so that the two copies count as one tap. With one older hub nothing is sent.
- While the lease still names the refusing hub it is read again every 5 s. Nothing is sent later than 600 s after the tap.
- The resend's `request_id` is the first one plus `:resend`, never a new one. So a second send after a relaunch gets the stored answer, and a Run Now does not run twice (`testARelaunchRerouteAndAnOutboxRetryApplyOnce`).
- **When it counts as sent:** once the holder's outbox queued it. If that write fails, the refused row stays, because it is the press's only record (`testAResendTheHolderCouldNotQueueKeepsTheRefusedRow`).
- After a successful send the refusing hub's failed row is dismissed, so a relaunch does not send it again (`testALiveResendDismissesTheRefusedRowSoARelaunchSendsNothing`). When the holder answers `not_holder` too, the refusing hub keeps its row and the holder's is dismissed (`testAResendRefusedNotHolderKeepsTheRefusedRow`).

**A queued press that nobody waits for** is handled when its `not_holder` arrives (`InboxCenter.reroute`), under the same rules. If it cannot be sent it is dropped with the notice "A press queued for … wasn't applied". The row stays with its Retry and no notice when a copy may already have gone, when a hub is older, or when a heartbeat was not read in time.

Limits:

- A refusal shows on the hub where the press was made, which is not the Inbox on screen once the lease moved.
- A holder that answers after the client gave up (130 s) shows its result on its own Inbox only.
- The hubs already tried are kept in memory only.
- Board overlays (`OverlayBook`) are kept for each tower; the host has no workbench. They share the two 600 s limits of `AOHOverlayMatcher`, and add their own 30 s (`echoGrace`).

## Removal

A `removed/<host>` record or a deleted zone ends the workspace. The tower shows alone, and the host's entry says "Removed from the workspace" with Forget only.

- A record counts only when its signature checks: Ed25519 by the primary's key from the tower's link (`AOHRemovalVerifier`, the dual of Go `link.OpenRemoval`). Any member of the zone could seal one, so an unsigned or wrongly signed record is ignored (`testARemovalSignedByAnotherKeyIsIgnored`).
- While the phone does not know the primary's key, or lacks the epoch, the removal stays pending (`testARemovalWaitsWhileThePrimarysKeyIsUnknown`).
- A removal known only from a missing zone is undone when a later read finds the zone without the record. A confirmed one is remembered and never undone, because the relay drops the record in time.
- A failed read never brings the host back.

Writers: only `refreshWorkspace` and `forgetWorkspace` change this state, on the main actor. A read whose pair changed while it ran writes nothing.

## Tests

Phone: `AOHWorkspaceSwitcherTests`, `AOHInboxFollowsHolderTests`, `AOHProposalsStayOnTheirHubTests`, `AOHNotHolderResendGlueTests`, `AOHWorkspaceKeysTests`, `AOHZoneGoneFallsBackToSingleHubTests`, `AOHPeerZoneFetchTests`. Kit: `AOHPeerZoneReaderTests`, `AOHKeyboxReaderTests`, `AOHKeyRingStoreTests`, `HubContractFixtureTests`.
