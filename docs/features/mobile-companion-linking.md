# Linking a phone to a tower

How an iPhone and a hub (the Mac, or a headless server) agree on keys with a QR code and a four-digit check, how the phone keeps, ends and loses a link, and how the hub changes its keys. Part of [mobile-companion.md](mobile-companion.md). Keys and envelopes: [mobile-companion-encryption.md](mobile-companion-encryption.md). Several towers on one phone: [mobile-companion-multi-hub.md](mobile-companion-multi-hub.md). Linking over the relay: [relay-client.md](relay-client.md). Contracts E2E4, E2E13, E2E14 and E2E16: spec `docs/superpowers/specs/2026-10-12-mobile-e2e-encryption-research.md`.

Hub code: `internal/hub/link` (`Center`), `internal/hub/identity` (`Keyring`). Mac sheet: `MobilePairingModel`, `PairingGrants`, `MobileSettingsModel`. Phone: `WatchtowerMobile/Sources/Features/Onboarding/` (`LinkingViewModel`, `LinkFailure`, `LinkNotice`, `CloudKitLinkAccess`), host `AppRoot`.

## The steps

1. **The QR** (`LinkPayload`) carries the hub id, a link nonce, expiry, the CloudKit route (owner, share URLs), the relay pairing fields and the hub's public keys `hub_sig` and `hub_kx` (base64url, 32 bytes; an all-zero key is refused). The hub makes its identity before its first code (`link.Center.Issue` on the relay and on a headless host, `IssueCloudKit` with the share URLs on CloudKit).
2. **The phone** checks the code, creates its device identity on first use (only the link flow ever creates one), stores the scan's `HubLinkKeys` without epochs and starts an empty session for the hub. It writes `hello-<device_id>`: a `DeviceHello` (its `DevicePayload` and both public keys) HPKE-sealed to `hub_kx` with info `"wt/hello/v1" ‖ hub_id ‖ link_nonce` and signed with `dev_sig`.
3. **The hub** opens the hello, checks it and keeps it in `pending_devices` with a fresh `confirm_nonce`. The code stays unused.
4. **Both screens show four digits.** The owner compares them and decides on the tower.
5. **The keybox** brings the phone its keys. The phone saves the link only after it has read that keybox.

## How the hub judges a hello

`link.Center.HandleHello` (`HandleCloudKitHello` on CloudKit; the transport hands hellos over still sealed) tries each kept code's nonce, newest first. It checks:

- the frame is the hello its record names;
- the envelope is signed by the enclosed key;
- the device id, the header's sender and the record name all hash to that key;
- the record's creator and, in `shared` scope, that both shares were accepted.

The creator check reads `creatorUserRecordID`, not the last modifier: a shared zone has no per-record ACL, and a record keeps its first creator when another participant overwrites it. That is enough because the record name is bound to the signing key. A participant can only write its own key under its own name, and a copied signed hello is still that phone's (the nonce, the code decision and the `(epoch, seq)` guard make a replay harmless). Overwriting is only a denial of service.

- A hello that opens under no kept code, or fails a check, is logged and dropped. So an unknown code cannot be answered, and that phone ends on its timeout.
- A used or expired code gets a refusal keybox sealed to the hello's key (`link_refusals.agreement_key`).
- **Attempt cap.** One code hands out at most `MaxNoncesPerCode` (3) confirm nonces over all devices (`link_codes.confirm_nonces_drawn`). A known device's key change counts too: `device_id` hashes only `dev_sig`, so a new `dev_kx` would otherwise buy a new code per hello. After that, hellos for the code are refused with `too_many_requests` and never shown. The owner's Refuse gives no try back. So guessing online costs at most three visible tries per code.
- **Unchanged re-send** (same code and keys): draws no nonce, keeps the nonce and code, and ignores a changed name, typing request or start-sessions choice.
- **Refusals are bounded**: `MaxNoncesPerCode + MaxRefusalsPerCode` (3 + 10) answers per code, and at most `MaxLinkRefusals` (50) phones hold a refusal. Past either bound the hello is logged and unanswered. A code pruned during the check has no counter, so only the total cap applies. An already refused phone is rewritten in place. Hellos also count toward the pass budget (`actions.BatchLimit`, 200).
- **Names.** `displayName` (`internal/hub/link/hello.go`) removes control and format characters except the emoji joiner, folds whitespace and clips to 60 grapheme clusters. An empty name reads "iPhone".

## The code

`KeyDerivation.sas` hashes `"wt/sas/v2" ‖ hub_id ‖ link_nonce ‖ hub_sig ‖ hub_kx ‖ dev_sig ‖ dev_kx ‖ confirm_nonce`, takes 4 bytes from HKDF (salt `link_nonce`, info `"wt/sas/v2"`) and reduces them mod 10 000.

**Why the confirm nonce.** The hub draws it (32 random bytes) only after it accepted the hello, when the device keys are fixed. Every other input is in the QR. Without the nonce, someone who photographed the QR and can read the owner's phone could try about 10 000 key pairs offline until one matches the code. With it each try costs a hello and one of three nonces. The waiting keybox brings the nonce to the phone (`DeviceGrant.confirm_nonce`, sealed to `dev_kx`, signed by `hub_sig`). The phone shows no code without a well-formed one, and the hub never offers a request without one.

**Which scan it belongs to.** The waiting keybox also carries `link_code_tag` = base64url(SHA-256(`"wt/link-code/v1"` ‖ link_nonce)[0..<16]) (`KeyDerivation.linkCodeTag`). The phone shows the code only when the tag is its own scan's. So the same QR scanned again still shows the code, a code left from an earlier scan never shows, and a hub that sends no tag shows none.

The Mac sheet reads the `sas` event of `hub pair --stream`: "Link “<name>”?", the code, "Check that your iPhone shows the same code". The phone shows "Check that your tower shows **7342**, then confirm it there."

## The owner's answer

- **Link** runs `link.Center.Confirm(device, code, ok)`. It is bound to the code the sheet showed: if a new hello replaced the request, nothing is linked and the request keeps waiting (`link.ErrCodeChanged`). Otherwise the code is checked again (expired, used), the phone is linked, and every other waiting request is refused with `used_code`.
- **Refuse**, closing the sheet or expiry give `not_confirmed` or `expired_code`. Keys are never wrapped for an unconfirmed device. Two hellos for one code show as two rows with different codes, and only the confirmed one gets keys.
- **Linking again a phone the hub still lists as linked** (it forgot the hub, or was reinstalled). It reads a waiting keybox with the code and no keys until the owner answers. Link links it again. Refuse or expiry answers with a refusal for `RefusalLifetime` (1 h); its link on the hub stays, and its linked keybox comes back when the sweep drops the refusal. Both keyboxes are sealed to the key the hello sent (`state.Store.RelinkKey`), not the old link's key.

### What the phone may do

Spec: `docs/superpowers/specs/2026-12-24-pairing-choose-grants-design.md`. The code step's box "What this phone may do" has four switches: Chat, Typing into sessions, Starting sessions, Permission prompts.

- Starting values come from the `sas` line (`grants`, `linked_before`), not from the phone list: a new phone has Chat alone, a re-linked one its saved access. The phone's typing request (`typing_requested`) is marked and leaves the switch off.
- Typing off turns Starting sessions off and disables it ("Needs typing").
- A `sas` with a new question resets the switches; a reprint of the same one keeps them.
- **Link** sends the four values and locks the step ("Linking…"; a second click sends nothing), and **Done** (Esc) replaces Refuse and only closes the sheet. **Refuse** sends no grants.
- A `sas` without all four grants means an older hub: the sheet fails with "The hub is out of date: restart Watchtower, then link again." and sends nothing.
- An answer without `grants` (terminal pairing, `aoh link`) keeps the stored grants of a re-linked phone.
- The linked step is drawn from the phone's row in `hub phones --json`, never from what the sheet sent, and says "Loading…" until that read succeeds. It names which of typing and permission prompts also need their own switch on the iPhone. `hub status` has counts only.
- Settings → Mobile keeps Allow… and Revoke per phone (`MobilePhoneGrantsView`).

## Keybox

`Keybox` is published from `link.Center.Keyboxes` as `keybox-<device_id>`, HPKE-sealed to `dev_kx` with info `"wt/keybox/v1" ‖ hub_id ‖ device_id` and signed by `hub_sig`. It always has a `DeviceGrant`. Once linked it also has `KeyboxKeys`: the current epoch with `K_data` and `K_alert`, `K_meta`, and the retired epoch's keys (`previous*`) while its grace runs. A waiting keybox reads `awaiting_confirmation: true`; a refusal reads `link_refused`; neither has keys.

## The scan on the phone

`LinkingViewModel.open` serves both the QR reader in `ScanView` and a `watchtower://link` URL from the Camera app. A code that arrives while a link runs is ignored.

1. **Parse** (`LinkPayload.parse`). A version above 4 reads "Update Watchtower on this iPhone", one below 3 "Update Watchtower on this tower"; any other failure "This code can't be used". The code is expired only when `exp < now − 120 s` (`expiryGrace`, so a phone clock ahead of the tower's does not refuse; the hub decides).
2. **Expired code of a linked tower.** No hello is sent and the link stays: "This code expired. This iPhone is already linked to <tower>." (`LinkFailure.expiredButLinked`). The hub would not answer a closed code, so the phone would only wait out the deadline.
3. **Already linked** with a linked grant in the replica: the linked screen, nothing written. Without one the scan is a **re-pair**: once the route below is usable, and before the new link writes anything, that hub's link ends (`endLink`); others stay untouched. So a refused or unanswered re-pair leaves no row whose keys open nothing.
4. **Limit, before anything is accepted or written**: a fifth hub is refused (`LinkFailure.tooManyMacs`). A hub id that is not a plain name was already refused when the code was read (`HubPaths.isValidHubID`).
5. **Route** (`LinkRoutePolicy`): iCloud or a relay pairing slot. On a paying phone a code of an iCloud hub that offers the relay and carries `relay_switch` also takes the relay, and the hub then moves itself. On iCloud, `accountStatus` must be `.available`.
6. **Scope.** `owner_user` equal to the phone's own record name is `private`, and the share URLs are ignored. Otherwise `shared`: `CloudKitLinkAccess.checkShares` requires exactly the zone-wide shares of this `hub_id`'s two zones owned by `owner_user`, then both are accepted. A missing URL, other shares or any failure is "This tower can't share with another Apple ID right now".
7. **Session and baseline.** The hub's session starts on empty files (`prepare(route:hubID:fresh:)`); an old session of that hub is removed first with its recordings held, and the new seqs start above its ceiling. Then the phone reads the keybox that exists now (the baseline), saves the `PendingLink`, and sends the hello.
8. **Wait.** Every 2 s (`grantPollInterval`) until `exp` + 120 s, at most one code lifetime plus the grace from now. The keybox that differs from the baseline is the answer.

### Baseline and direct calls

Neither the baseline nor the hello waits for the new replica's first download. That takes minutes, and the code would close before the hello arrived.

- The baseline is one read of the `keybox-<DEVICE_ID>` record by name (`LinkHost.serverKeybox`), opened but not stored. `KeyboxRead` keeps four outcomes apart: a copy; an absence; an **opaque** record that does not open (sealed to a key the phone no longer has), kept only as a fingerprint (`PendingLink.baselineFingerprint`) and never taken as a grant; or unavailable.
- An unavailable read falls back to one fetch and the replica's copy (`LinkHost.fetchKeybox`). That counts only if the fetch succeeded and polled the data zone to its end (`CloudKitTransport.dataZonePollsCompleted`): a fetch cut short or skipped by a throttle returns normally and would read as an absence. The relay slot has no direct read and always uses the fetch.
- When neither source answers, no hello is written: "Couldn't reach iCloud" or "Couldn't reach Relay".
- `PendingLink.baselineSource` (`server` or `replica`) fixes the source for every read of this wait, a resumed one too. An unavailable poll is skipped and logged once; it never falls back to a fetch.
- The hello is saved outside `CKSyncEngine`'s queue (`CloudKitTransport.saveDirectly(_:)`), which can hold a send behind the launch pull. A failed direct save is queued on the engine.
- Direct calls obey the transport's throttle, unlink, stop and quota pause. A throttle they receive is set on the transport, a shorter one never shortens a longer one, and a success clears only the throttle that stood when the call began.

### What counts as the answer

- `awaiting_confirmation` with this scan's tag: the code is shown.
- Any `link_refused`: "This code can't be used". A repeated refusal has its own `decided_at`, so it is a new answer.
- `linked` with keys and `linked_at` at or after the code's `iat`, both on the hub's clock. An older link's keybox is not this scan's confirmation. `linked` without keys keeps waiting.
- A linked answer **completes only from the replica**, after a fetch that also read the relay zone (`LinkHost.completionKeybox`, `relayZonePollsCompleted`). So the check for a waiting `hub_on_relay` control sees the zone, and the keybox passes `ReplicaStore`'s rollback checks. A refusal or waiting keybox read directly skips those checks: a replayed copy can only stall this scan, which the storage owner can do anyway.
- On completion the keys join the stored ones, the registry row is saved (`LinkHost.linked`), the unlinked Settings choices and held recordings are adopted, and the first-sync screen opens. A fifth hub that raced past the check is refused and its keys go.
- No answer: "Your tower didn't answer". A scan that ends without a link removes its keys, session and files.

### A kill during the scan

- The `PendingLink` survives. `resumePendingLink` recomputes the code from the stored keys and waits for what is left. The phone never shows as linked before a keybox. With locked keys the pending link is kept for the next launch.
- A `PendingLink` whose baseline was not read (`baselineCaptured` false) wrote nothing: the relaunch offers a new scan. A `baselineSource` this build cannot decode reads the same way.
- `helloSent` is set when the save returns. Without it the resumed wait reads first: an answer, or a waiting keybox with this scan's tag, proves the hello landed. Only a read that proves no answer sends the hello again, under the same baseline. An unavailable read never resends.

`LinkFailure` holds every failure's title and hint. A session that cannot be built is `.local` ("Couldn't set up sync on this iPhone"), not an iCloud failure.

## Where the link is kept

- `HubRegistry` has one row per hub with its `LinkRecord`. `LinkStore` (`UserDefaults`) has only the `PendingLink`; its old `link.record` is read by `HubBoot.migrateF1` and nothing else.
- `DeviceIdentity`: the device id is derived from the signing key and read from `PhoneKeyStore.deviceID()` (a non-secret Keychain item, readable while locked). A launch outside the link flow never creates an identity.
- Before the first unlock after a restart the read throws `KeyStoreError.locked` and the boot becomes `Boot.waitingForUnlock` ("Unlock your iPhone to continue"). It boots again on `protectedDataDidBecomeAvailable`, and every 2 s while protected data is available.
- A saved or pending link without a hub signing key (made before encryption) is dropped at launch, before anything else (`dropUnencryptedLinks`, "Watchtower now encrypts your data. Scan the code on your tower again."). Its recordings are held; other hubs are untouched.

## Unlink from the phone

Settings → Towers → Unlink (`AppRoot.removeHub`), or Forget for a tower long offline.

1. The registry row goes before the first await, so a removal or account signal that arrives meanwhile finds no row.
2. The `device` record with `unlinked: true` (the farewell) is sealed and sent through the hub's own transport, with a hard 10 s cap (`FarewellDelivery`).
3. What the outbox still holds is counted ("Not sent: N items were still waiting for your tower"). Recordings with audio are held for their hub.
4. The session closes, its files and keys are deleted. In `shared` scope the two zone-wide shares are left (`CloudKitLinkAccess.leave(route:hubID:)`).

**A farewell still queued at the cap** is kept sealed in the registry's `pending_farewells`, written before the wait so a kill keeps it too. `LinkingViewModel.retryFarewells` sends it at each activation of the app (never on a push launch), one retry at a time, by a direct compare-and-swap save that needs no hub keys. It is dropped unsent after 7 days (`farewellLifetime`), for another iCloud account, or when the hub is linked again. Nothing is retried while a link flow is busy. The state is read again after each resend, so a link begun meanwhile keeps its shares. While a farewell is kept, the shares stay too: the record needs the zones.

Forget and an account change delete a hub's keys. A removal by the tower keeps them, so the frozen replica stays readable.

## Removed by the tower

Three signals lead to `removedByMac(hubID)`, which freezes the hub ("<tower> removed this phone"):

- `TransportEvent.unlinked` (a shared zone vanished);
- a keybox that reads `revoked`, in either scope;
- **a missing linked grant**, the only signal a same-Apple-ID phone gets if it missed the revoked keybox, because its zones never vanish.

A wrong freeze costs the owner data, so the third one needs all of this (`evaluate(hubID:grant:heartbeat:)`, after each successful fetch):

- the row kept its device id and `linked_at`;
- no scan, unlink or pending link runs;
- the hub's heartbeat is newer than `linked_at`;
- no linked grant on two looks at least 30 s apart (`removalConfirmAfter`). The first look is stored on the row (`HubRow.grantMissingSince`). A linked grant clears it in any fetch.

A keybox that is stored but unreadable is **never** judged: unreadable is not absent. (A re-scan is different: there an unreadable keybox counts as not granted.)

**Other notices.** No heartbeat for 24 h on the hub on screen reads "<tower> hasn't synced for a day — if it changed iCloud account, link again" (`LinkNotice.stale`). A switch evaluates it again for the new hub. A stale notice never replaces a report of what a link lost, which stays until it is read.

**Account change.** The phone compares its `userRecordName` with the links' at launch and on an account reset. Another account removes every iCloud hub and carries nothing. A sign-out or a failed check keeps the replicas.

## Rotation and revocation on the hub

`identity.Keyring.Rotate`/`RotateWith` is the only rotation path. Reasons (`hub_epochs.reason`): `unlink` (Remove on the Mac, `hub unlink`, or the phone's farewell), `age` (90 days, `RotationAge`; 7 days on the relay), `cap` (2^28 seqs, `RotationSeqCap`), `transport_switch`, and `manual`, which no UI calls.

- **One transaction**: new `K_data` and `K_alert`, the old epoch retired, the device removed (for `unlink`), and every `slice_state` hash blanked. Blanked, not deleted, so records that left the window are still deleted next cycle. If another process rotated first, or any step fails, nothing is written and the device stays linked.
- A cycle sealed under the old epoch checks the epoch again before it saves, so a removed phone never gets new data under the old key.
- The next cycle republishes the window under the new epoch. Keyboxes carry the new keys and the previous ones. Open ask alerts are resealed without a new signal or push. Relay envelopes of the old epoch are accepted for 7 days.
- **The removed phone** loses its relay keys, so the hub cannot echo to it. For 7 days (`link.RevokedLifetime`, `revoked_devices`) its keybox reads `revoked: true`, sealed to its own key.
- **`K_meta` does not rotate**: a removed phone can still map opaque names of kinds and ids it already knows (metadata only).
- **Keys reach the Keychain by a reconcile.** The hydrator's keybox signal fires once, so `reconcileKeyboxKeys(hubID:)` also runs after every fetch, at unlock and on a re-scan. It merges the epochs the Keychain lacks (comparing numbers, never key material) and has the stored rows opened (`LinkHost.keysMerged(hubID:)`).
- **Hygiene** sweeps old `hello` records from the iCloud mailbox ([mobile-companion-encryption.md](mobile-companion-encryption.md#who-seals-and-who-accepts)). Nothing is lost: the link state lives in the sidecar.

## Decisions to keep

- **Starting sessions is the tower's grant.** A phone can write a target's `intent` without typing access, so a start needs `devices.start_sessions_granted` (off by default) **and** `typing_allowed` (`startGrant`). `start_sessions_allowed` is only the phone's own opt-out and grants nothing (`link.Center.ApplyDeviceRecord`). Board writes stay ungated on purpose: the start is the gate.
- **`typing_allowed` gates typed input, the start brief and session starts**, but not ask answers, which are their own channel under PROJ-12.
- **One zone-wide share per zone.** Every QR reuses it, so an old QR's URL can join while a later code's public link is open; the close sweep then removes it. It opens ciphertext only. A second phone on the same public link reads `used_code` only if its hello comes within 120 s of the close (`DefaultSweep`); after that the sweep has removed it, and its scan times out. A failed close retries with backoff while `share_sweep_pending` is set.

## Limits

- The `shared` scope (another Apple ID) is tested only against fakes.
- A link's completing fetch proves the relay zone was buffered, not that the feed processed a `hub_on_relay` control in it. A control that arrives in that very fetch can be missed.
- A relay pairing completes from the first valid keybox of its slot, with no second pull.
- A data-zone page with per-record failures still advances the poll token, so a replica baseline can miss a record. A replica-baseline wait never reads the server's copy, so a lagging replica ends in "Your tower didn't answer".
- The same grant with an unchanged `decided_at` reads as no answer.
- A re-pair does not tell the tower that the old link ended, and a recording problem during its session reset is only logged.

## Tests

- Hub: `internal/hub/link` and `internal/hub/identity` tests.
- Mac: `MobilePairingModelTests`, `PairingSheetGrantsTests`.
- Phone: `LinkingViewModelTests`, `LinkRoutePolicyTests`, `LinkingRotationTests`, `RelayLinkingTests`, `CloudKitLinkAccessTests`, `AppRootWiringTests`.
- Kit: `LinkPayloadTests`, `KeyboxTests`, `HubKeyboxFixtureTests`, `CloudKitLinkDirectTests`.
