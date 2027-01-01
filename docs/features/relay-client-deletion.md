# Relay client: deleting the Relay account

The phone deletes its own Relay account from the Relay card (`RelayAccountCard`): in Towers, and on onboarding's Welcome and unopened-Macs list while the phone holds a relay key or a deletion is not idle. Apple guideline 5.1.1(v) requires it. With no relay origin there is no card. The demo tour lends the live account center and the live deletion (`AppEnvironment.demo`), so App Review can delete the account it bought in the demo.

Overview: [relay-client.md](relay-client.md). Subscription and the card's other states: [relay-client-subscription.md](relay-client-subscription.md). Guide: [iphone-relay-delete.md](../guide/features/iphone-relay-delete.md).

## Steps

1. **The marker** is written to the Keychain before anything leaves the phone.
2. **Farewells** go to the confirmed relay-only Macs, in parallel. Each one that is out is added to the marker's `toldMacs`. A kill before that write counts as not told.
3. **`delete_account`** is called.
4. **The local wipe** runs on the relay's confirmation.

One run at a time: a second trigger joins it. Resumes happen at launch, on the foreground and on **Try Again**.

## What the relay's answers mean

- `Ok`, or `ACCOUNT_DELETED` (a repeat that meets the tombstone): deleted.
- `FORBIDDEN`: refused; nothing was deleted.
- `UNAUTHENTICATED` from the op itself may be only an expired session, so the phone logs in again and repeats. It decides only as the answer to a fresh login `get_challenge` (the probe). It counts as deleted only on a marker older than 35 days (`tombstoneLifetime`: the relay forgets tombstones then), else as Refused.
- Any other error confirms nothing: the op is sent once more at once; a second error is Refused.
- Unreachable, timeout and a blocked registration are no answer: Waiting.
- `ACCOUNT_DELETED` from any other call (Buy, the claim sweep, push registration) also runs the wipe, marker or not (`accountWasDeleted`). So does the session's own login answering it (a 4403 close, then `HostedRelayEvent.accountDeleted`).
- That answer counts only for the key that asked: the center notes the session's device id when the call starts (`RelayAccountLink.speaker`). An answer that lands after a wipe and a new key is logged and ignored.

## The marker

- Keychain item `relay.deletePending` (`RelayDeletionMarker`: `pressedAt`, `origin`, and the relay ids `toldMacs` and `confirmedUnlinked`). Same service and access class as the keys, so it survives a reinstall with them.
- While it is set nothing registers (`registrationBlocked`: the account id press, the claim sweep, `RelayPushRegistrar`), and only the deletion sends the Macs' farewells: the launch resend skips them.
- A marker for another relay origin (a staging build replaced by the App Store build) is dropped and nothing is sent.
- A marker that does not parse (corrupt, not locked) is written again as a fresh one: this origin, no Macs told, the Macs a press just confirmed kept (none on a resume or Try Again). The op goes out with the kept key. `Ok` and `ACCOUNT_DELETED` wipe, `FORBIDDEN` is Refused, anything else keeps the key.
- When the new marker cannot be written, the state is Not started.

## Who is told

- The confirmation reads the iCloud account once (`confirmationMacs`). Macs on Relay alone are listed as unlinked, and their relay ids go into `confirmedUnlinked`. Macs with an iCloud route stay linked and are never told.
- The farewell is the existing one, with no `remove_slot`: the server revokes slots after its read window.
- A Mac the wipe unlinks that was not told is named on the Deleted card: "remove this iPhone in Watchtower on that Mac".

## The wipe

Order, and why:

1. The untold names are saved, then `relay.accountDeleted` and its time.
2. Relay-only Macs are unlinked; Macs with an iCloud route lapse to iCloud. Their move names the deletion ("your Relay account was deleted") for a lapse at or after the wipe's time.
3. `relay.wasPaying` goes and `relay.holdsSubscription` becomes false, so no renewal is claimed into a new account. Kept farewells and slot removals are dropped.
4. `KeychainRelayIdentity.wipe()` removes `relay.attestkey`, `relay.account`, `relay.auth` and, last, `relay.deletePending`.

- The key goes after the ids and the marker goes last. While the key is there a repeat still reaches the tombstone. A marker without a key means the relay confirmed, or a reset's wipe was interrupted: the wipe is finished with no call, before anything makes a new key.
- A wipe with no marker (an unasked `ACCOUNT_DELETED`) sets `relay.deletionWipeOwed` before it starts and clears it only once the identity is gone.
- A Keychain error, or a row move that is not saved, stops the wipe before the key goes. The marker stays, `relay.deletionWipeOwed` is set (not for a reset), the card shows Finishing with Try Again, and the next foreground finishes it with no relay call.
- The wipe ends a pending entitlement's wait and puts the purchase back to ready or idle, unless a press is running.
- After it the account center reads `.free(ended: false)`: "Relay — Not subscribed". Nothing claims a renewal until Buy or Restore makes a new account (`renewalAfterDeletionIsNotClaimed`).

### A Mac whose session is not running

It has no follower, so the wipe moves its saved row to iCloud itself.

- The row gets `switchedBy` the deletion, no relay mailbox left to drain, and `relayActionsOwed`, in one write. The iCloud account is the one the wipe's own split read: no other read changes it.
- The running set is read with no await before the rows are written, and a session that opens while the wipe awaits another's lapse is asked too. A running session's row is moved by its own follower only.
- Its next session starts with the outbox held (`ActionOutbox` `heldUntilListed`), saves the cutoff (the outbox's next action seq, as `relayActionsBelow`), lists the relay actions below it with no echo as Not delivered, clears the mark and the cutoff, and only then lifts the hold.
- A cutoff, listing or clear that fails keeps the mark and the hold for that session. The next transport start lists again below the saved cutoff, so an action queued after the move is never listed.
- A registry read that fails while the session opened held keeps the hold. A row that changed while the hold was awaited is read again before the cutoff is written; a cutoff another writer saved first wins.

## Refused, Try Again and a reset

- **Refused:** the marker goes and `relay.deletionRefused` is set. Kept farewells of the confirmed, told and relay-only Macs are dropped, but only for a Mac that still has a link row: one the owner unlinked by hand keeps its own farewell. Each told Mac is unlinked, its slot is freed, and it is named on the card. A Mac not told stays linked and unnamed.
- After a Refused the phone probes once per launch: `ACCOUNT_DELETED` runs the wipe, any other answer clears the flag.
- **Try Again** (`tryAgainAsks`): with a wipe owed to this relay it finishes the wipe, with no call and no farewell. With a marker it resumes on the marker's Macs. With no marker (Refused, Not started) it opens the confirmation, so no Mac is told on a read the owner did not see. An unreadable marker counts as set.
- **Reset:** a relay key that does not parse for good cannot sign, so the phone only resets Relay here. The card never says the account was deleted: the data goes 7 days after the subscription ends. Moved Macs are stamped `relay-reset`, and their route line reads "Relay was reset on this iPhone" while `relay.accountReset` is set.

## UserDefaults keys

- `relay.deletedUntold`: names (no ids) of the Macs not told. Shown until the card was seen and left, or Buy or Restore is pressed.
- `relay.accountDeleted`, `relay.accountDeletedAt`: set by the wipe, cleared by the first paying answer of a later account. The session makes no new key unasked while it is set (`RelayAccountDeletion.wipedHere`).
- `relay.accountReset`: set by a reset's wipe in place of `relay.accountDeleted`. Each wipe clears the other's flag.
- `relay.deletionReset`: the card's word that this was a reset; cleared with the untold names.
- `relay.wipeIsReset`: whether the wipe in progress is a reset's. Written at its start, removed once the identity is gone; an interrupted wipe reads this one, not the card's.
- `relay.deletionRefused`: set by Refused, cleared by the probe or a wipe.
- `relay.deletionWipeOwed`: the origin of a relay that confirmed while the wipe could not finish (a locked Keychain, say). The next `resume()` on that origin wipes with no call; another origin drops it unwiped. While it names this relay nothing registers, Buy and Restore included, so no new key is made for the owed wipe to erase.

## The card

- Rows: **Delete Relay Account** (red, every phase while the phone has a relay identity), Deleting, Waiting, Finishing, Refused, Not started, Deleted. Every string is in `RelayAccountDeletionCopy`.
- The app never cancels the subscription. Deleted says "Your Apple subscription is still active." only when StoreKit reads it active, and shows **Manage Subscription** unless StoreKit definitely reads it inactive (a read that timed out still shows it).
- **Manage Subscription** opens `AppStore.showManageSubscriptions`, else the web page.

## What the Mac and the hub see

- There is no hub code for it. The farewell reaches a relay-only Mac while the slot lasts; a Mac closed at the press still reads it inside the relay's 7-day read window and drops the phone as after Forget This Tower.
- The account stops paying at once, as at a subscription end. The hub reads the phone's mailbox through the window; then the relay revokes the slot and `SLOT_REMOVED` makes the hub re-read readers and account state.
- Another paying phone with the Mac in a slot keeps it on Relay. With none left the hub is `vouch_revoked` ("Link a phone with Relay again"), and a desktop host whose phones all have an iCloud route moves to CloudKit by the usual rule.
- A Mac closed for the whole window misses the farewell and shows the phone as not answering until the owner removes it.

## Limits

- A cutoff save that fails makes a later session's cutoff also cover the actions the held session queued. They show Not delivered with Retry: nothing is sent unasked.
- `relay.wipeIsReset` lives in UserDefaults, so a reinstall in the middle of a reset's wipe finishes it as a deletion.
- A kill in the middle of Refused (marker gone, told Macs not yet unlinked) leaves those Macs linked here although they dropped the phone. Forget This Tower removes them.
- After a reset the relay's account record cannot be deleted from the phone: there is no key to sign with.
- A farewell whose answer was lost counts as not sent. If the Mac did read it and Relay then refused, the Mac shows as not answering.
- A Retry of a Not delivered action after the route moved makes a new action id, so a hub that had read the old one may apply it twice, as after a running session's slot loss.

## Code and tests

- `RelayAccountDeletion` (steps) and `RelayDeletionLinks` (the Macs' side over `LinkingViewModel`) in `WatchtowerMobile/Sources/App/Relay/`; `RelayAccountDeletionCopy` and `RelayAccountCard` in `WatchtowerMobile/Sources/Features/Settings/`.
- Kit: `HostedRelayAccount.deleteAccount()`, `KeychainRelayIdentity.wipe()`.
- Hub side: `internal/hub/account_deleted_test.go`, against `relaytest`.
