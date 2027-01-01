# Go hub: linking a phone

Part of [go-hub.md](go-hub.md). How a phone becomes a linked device: the code, the confirmation, the grants, and what a link over Relay does to an iCloud Mac. `internal/hub/link` owns it; `internal/hub/control.go` serves the pairing streams; `cmd/hub_pair_tty.go` is the terminal's side and `MobilePairingModel` the Mac's sheet. The phone's side is in [relay-client.md](relay-client.md) and [mobile-companion.md](mobile-companion.md).

The steps: the hub issues a code (QR), the phone writes a hello, both show a four-digit code (the SAS), the owner answers, and the hub sends the keys in a keybox.

## Which code `hub pair` issues

- **It follows the active transport.** With CloudKit active and a bridge that can share (`hubRuntime.cloudKitCodes`) it is a CloudKit code (`link.Center.IssueCloudKitFor`): the container, the Mac's iCloud user, the share URLs and the relay identity. Its `transports` name `relay` only when the host has one, so a paying phone is never sent to a relay that is not there. On the relay and on a headless host it is a relay code. So a phone always links where the hub publishes.
- **Every code carries `relay_switch: true`**: this Mac moves itself to Relay once a paying phone links over a pairing slot. A phone takes an iCloud Mac's code over Relay only when it has that field ([relay-client-linking.md](relay-client-linking.md), "The link route rule").
- **A refusal issues nothing** and answers `no_icloud` (no account, restricted, or no entitlement), `icloud_unreachable` (could not be read just now, try again), `icloud_changed`, `hub_off` or `failed`. The CLI words it (`hubAnswerError`) and Settings → Mobile shows its last stderr line.
- The share calls run outside the supervisor's `hubMu`; a stop cancels and waits for them.

### No iCloud: a relay code instead

iCloud is not needed for linking. When the CloudKit code is refused `no_icloud`, which no retry fixes, `hubRuntime.relayCodeFallback` issues a relay code, only when the relay is connected now.

- `icloud_unreachable`, an account change and any other failure keep their refusal ("try again"). A relay code links only a phone with a Relay subscription, so a Mac whose iCloud merely stumbled does not offer one.
- A relay code that replaces a CloudKit code on screen refuses that code's waiting requests `expired_code` and closes it.
- Settings → Mobile keeps **Link a phone…** on a hub paused for `no_icloud` that has a relay (`MobileSettingsModel.canLink`), with one warning line that names the iCloud reason (`noICloudRelayLine`). The sheet shows a Relay-only warning beside such a code, and on a hub already on Relay (`MobilePairingModel.relayOnlyWarning`).

### Closing a code

- **The sheet closed** (or `hub pair` stopped) with its code on screen closes a CloudKit code's link in the background (`link.Center.CloseCode`); waiting phones read `not_confirmed`. A relay code stays valid until it expires or another replaces it. A stream that confirmed leaves the close to `CloseUsed`.
- **Only a closed or ordered-out window, or leaving the tab, ends the Mac's stream** (`WindowPresence`). A covered or minimised window, another Space or a sleeping display does not.
- **The hub stops** with a code on screen: it closes the public link first, while the bridge still runs (`CloseOnStop`, at most 10 s, best effort). The next start's close (`CloseOnStart`) sweeps the participants. It runs one at a time with code issues and never touches a code the new run already issued; cut short, it leaves a deferred sweep due.
- **A pairing slot** (`pair/<slot>` zone) is answered for 600 s. Once the relay refuses it `FORBIDDEN` (the phone promoted it, or it expired there) it is not read or written again (`link.Center.pairClosed`), and that is no error. Only the zone's code (`transport.ErrZoneForbidden`) closes a slot; a refusal of the hub itself (`transport.ErrForbidden` alone) keeps every slot.

## Pairing streams

`hub pair --json --stream` and the Mac's sheet are streams on the control socket. Events are routed, so two open streams never answer for each other.

- Each stream has a token (`pairListener.token`). `qr` and `waiting` go to the asking stream only, which records the code's nonce (at most 50, `link.KeptCodes`). `sas` and `linked` carry the nonce and go to the streams that hold it.
- **`refused`** goes only to the streams that showed that phone's `sas` under that code, or whose newest code it is (`pairListener.refusalFor`). So a stream that asked again is not ended when a phone it never showed scans the replaced code. A refusal no stream matches is sent to none and logged.
- The center emits a code's `qr` under its lock before any hello under it can be decided, so a stream always holds the nonce first.
- An event that names neither token nor nonce goes to every stream.

### An answer is bound to the request shown

A phone may replace its request while the owner decides, and a replacement may draw the same four digits. The `sas` line therefore carries `request` (`link.RequestID`, opaque) and `moves_to_relay`, and it is printed again whenever the request of the phone on screen is replaced (`pairStream`).

- The answer is `{confirm, code, moves_to_relay, request}`. While a single request was printed a yes may leave them out. After a replacement an answer without `request`, a yes or a no, is ambiguous: nothing is sent and the line is printed again.
- The hub checks the answer against the stream's own last `sas` (`hubRuntime.confirm`), and the center checks the request id in the transaction that links or refuses (`Center.ConfirmRequest`, `link.ErrCodeChanged`). A mismatch is `code_changed`: the CLI prints the current line and reads a new answer. A request that moved to another stream's code or is no longer waiting is `no_request`, which the CLI ends as `expired_code`.
- A yes to a hub that sends no request id ends with `errPairHubTooOld` and sends nothing; a no still goes through. Stdin closing before an answer ends with `errPairNoAnswer` and sends nothing.

### Pairing in a terminal

`hub pair` without `--json` prints a half-block QR (`internal/termqr`), the link and its expiry, and the prompt `Confirm code 1234 on your phone? [y/N] `. It needs stdin and stdout terminals (exit 2 otherwise), and phone strings pass `sanitizeForTerminal`.

- y, n, Ctrl-D, Ctrl-C and the code's expiry each send the confirm built from the prompt's `sas` (`pairConfirmRequest`).
- **A replaced request** reprints the prompt. The line read across that reprint may answer the earlier code, so it is not sent. A new name alone is no replacement. A replacement after the answer was sent comes back as `code_changed`; the prompt then asks about the newer request, or waits for its `sas` until the code expires.
- Each fresh read starts only after the prompt is printed and the terminal's unread input (`flushTerminalInput`) and the reader's buffer are dropped. A flush that fails makes the prompt a no.
- A `sas` with `moves_to_relay` prints the Mac sheet's Relay-move warning over the prompt (`hubPairRelayMove`).

## Grants chosen before Link

Spec: [2026-12-24-pairing-choose-grants-design.md](../superpowers/specs/2026-12-24-pairing-choose-grants-design.md). This is a local CLI and socket contract, not the phone's wire.

- **The `sas` line** carries `grants` (`chat`, `typing`, `start_sessions`, `permissions`, four bools) and `linked_before`, read in the transaction that saves the request (`startGrantsTx`). A new phone gets chat alone. A stored one gets its columns, with `start_sessions` only together with typing. Grants that cannot be used read as absent, and the CLI prints the two keys only when the hub sent them.
- **The answer** may carry `grants`. Absent or null keeps the defaults or the stored grants, as terminal pairing and `aoh link` do. A no's grants are ignored.
- **`bad_request`, and nothing changes**: a yes whose `grants` miss a key, have `start_sessions` without `typing` (`link.ErrStartNeedsTyping`), or come without `request` (the fallback to the newest request could save the choice for another one). `hub pair --stream` then ends; on its stdin a malformed line is never a yes.
- **One transaction.** `Center.ConfirmRequest` writes the four grants and `decided_at` with the link (`saveGrantsTx`): a failed write links nothing, and any refusal writes no grant. It also clears `permissions_requested`, which belongs to the old link, so a reset phone's first record is not read as a withdrawal.
- **Who wins.** Link writes what the switches show, even if the phone withdrew a request or `hub allow` changed a grant meanwhile. A later `Allow` or the phone's own withdrawal wins over the link. An unlink meanwhile removes the waiting request, so the yes is `no_request`.
- After the commit, typing that went from on to off reaches the revoke seam, and the runtime republishes `grantKinds` past the retry backoff.
- A yes with `grants` to a hub that sent none ends with `errPairHubTooOld`.

## Which row owns a relay id

`devices.relay_device_id` has three writers:

- **A proven slot hello** at the confirm (`linkPending`) and **a proven `device` record** (`takeRelayID`: an iCloud-linked phone that upgrades names its id with the `relay_auth` key's proof) take the id off any row that holds it, with its admission stamp and lapse (`state.ClearRelayDeviceIDTx`). Only the key's holder can sign, so the later proof wins.
- **An unproven hello's id** is stored only when no other row holds it.
- An unlink drops the row with its id. After a proven record `OnRelayIDNamed` runs the link upkeep (`set_hub_readers`) and reads the account at once.

**A slot hello proves its id** when its `device` part carries the same proof for this hub and device and the proven id equals the hello's (`link.slotRelayIDProof`). Anything less still links and keeps its slot route, with the id as an unproven claim, but it never moves the Mac; a new request logs that once. Route and mark are compared apart (`savePending`), so a change of either replaces the request.

Pinned by `link/slot_relay_proof_test.go`, `link/slot_relay_route_test.go` and the `device_hello` cases of `hub_contract_cases.json` (Go `TestHelloFixtureRelayIDRule`, Kit `testHelloCasesRoundTrip`).

## A Relay link moves a CloudKit Mac to Relay

Spec: [2026-11-24-relay-pairing-on-icloud-mac-design.md](../superpowers/specs/2026-11-24-relay-pairing-on-icloud-mac-design.md); code: `internal/hub/switcher/relaylink.go`. Once a phone linked over a pairing slot pays, the hub accepts a switch to Relay, with `switched_by` that phone, as it would a person's request. iCloud phones without Relay then lose their connection until they subscribe.

- **The warning.** `moves_to_relay` on the `sas` is true when the phone paired over Relay with a proven id, CloudKit is active and another linked phone has an iCloud route (`state.Store.ICloudRoutes`; a failed read answers true). The sheet then shows "Linking this iPhone moves <Mac> to Relay. …" (`MobilePairingModel.relayMoveWarning`). The value is fixed at the `sas`, so a switch before the confirm can leave it stale.
- **`hub_meta.relay_slot_links`** is the positive signal "linked over Relay", because an empty iCloud user cannot tell a slot link from a CloudKit link whose owner was unreadable. Only `internal/hub/link` writes it, in the transaction of each change: a hello writes or clears its pending entry, the confirm promotes a proven entry whose nonce matches, a refusal, expiry or unlink drops it. Every write prunes entries whose row is gone. An undecodable row reads as no candidate; a row without `v` loses its linked marks.
- **The candidate** (`relayLinkCandidates`): its mark equals the row's `link_nonce`, it has a relay id and no iCloud route, and it linked after both `hub_meta.relay_link_since` and the last switch. `relay_link_since` is written once, at the first start of a build with the check (`markRelayLinkSince`), so a phone linked earlier never moves the Mac. A stamp in the future is pulled back, never forward. The comparison starts one second early because `linked_at` holds whole seconds.
- **The check** (`checkRelayLink`) runs from `PollOther`, on CloudKit, with no switch pending and no ask waiting: after a kick, every 5 min (`NoPayerPoll`), after a `too_soon` wait, and first thing after a start, so a restart finishes a switch a crash cut short. It makes one fresh account read outside the switcher's lock. An error, a timeout or a list without the phone never counts as paying.
- **The accept** (`acceptRelayLink`) checks everything again in one transaction; anything changed defers it to the next poll.
- **The kick** (`Switcher.RelayLinkSoon`) comes from a confirm that linked the phone and from an account read that newly lists one. It never skips the anti-flap wait. iCloud dying after the code was shown still switches (`TestRelayPairingWhenICloudDiesAfterTheCodeSwitches`).
- Tests: `sim_relaylink_test.go`, `relay_link_switch_test.go`, `pair_cloudkit_test.go`, `link/relay_slot_links_test.go`, `link/confirm_linked_test.go`, `control_test.go`, `cmd/hub_test.go`.

## Grants and unlinking later

`watchtower hub allow <phone id> typing|permissions|start_sessions|chat` and Settings → Mobile change a grant; `hub unlink` removes the phone. A `device` record asks for typing or withdraws it. Typing turned off reaches the revoke hook.
