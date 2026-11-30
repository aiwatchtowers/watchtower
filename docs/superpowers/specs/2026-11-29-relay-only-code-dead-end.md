# Relay-only link code: no dead end for a phone without Relay (#2488)

**Target:** #2488 (under #2187). **Umbrella:** `umbrella/2488-relay-code-dead-end`.

## Problem

A new Mac whose iCloud cannot be used issues a link code for Relay only (#2191 F7, `hubRuntime.relayCodeFallback`).
A brand-new iPhone without a Relay subscription that scans it hits a dead end:

1. **The phone misreports the refusal.** The link's route check reads `get_account_state` through
   `HostedRelayPairing` on a session that never registered (`register()` runs only from
   `HostedRelayAccount.accountID()` and the transport's `start()`). The relay refuses the login of an unknown
   device `UNAUTHENTICATED`; `LinkRoutePolicy.account` maps every unmapped error to `.unreachable`, and a hub on
   Relay then refuses with `.relayUnreachable`: "Couldn't reach Relay — Check your connection and scan again".
   Nothing is wrong with the connection.
2. **Even the right refusal is a dead end.** `.needsRelay` / `.macOnRelay` offer only Scan again and Close.
   **Subscribe** lives in Settings, Now and the Mac screens, all behind an existing link.
3. **The Mac gives no hint.** The QR sheet says nothing about the code needing Relay; Settings → Mobile says
   "A phone with Relay can still link", which a new user does not read as "needs a paid subscription".
4. **A passing iCloud hiccup makes the code Relay-only.** `icloud_unreachable` past the 30 s bridge grace counts as
   "iCloud unusable", so a Mac whose iCloud is only slow hands out a Relay-only code.

## Decisions

- Fix all three: A (Subscribe on the phone's refusal), B (Relay-only code only on `no_icloud`), C (warning on the Mac) — ask #1945.
- Ship fast: one short spec whose sections are the tasks (each with its tests), three parallel lanes, no separate plan document — conversation ("давай побыстрее"); confirmed by this review (ask #1946).
- The phone registers with Relay before the link's account read (problem 1) — proposed by the agent from the code reading, put to the owner in this spec's review (ask #1946). Without it a free phone never reaches `.needsRelay`, so A's Subscribe would never show.
- New copy (the `.needsRelay` hint, the Mac's QR-sheet lines, `relayStillLinks`) — proposed by the agent, put to the owner in this review (ask #1946); the screenshots below stand in for the mockup.

## A — the phone (Task 3)

- **Register before the route's account read.** When the relay is `.available`, the link flow's account read
  (`HostedRelayLinkOps.accountState`, used by `LinkRoutePolicy.account`, the hello-first and slots paths) first
  makes sure the phone is registered: `HostedRelayAccount.accountID()` (registers once with App Attest, a no-op
  when a device id is stored). A registration that fails maps as today (`.unreachable`, `.updateRequired`,
  `.attestationBackoff`); a device that cannot attest stays `RelayAvailability.off(.unsupportedDevice)` and never
  asks. **Only where the account is read today**: `LinkRoutePolicy` asks the account only for a code that offers
  Relay (hub on Relay, or hub on iCloud with `relay_switch`) on an `.available` relay; a plain iCloud code never
  registers. Registration happens once per phone (a stored device id makes `accountID()` a no-op), so App Attest is
  used once, not per scan. **A failed registration never breaks the free iCloud path:** for a hub on iCloud that
  offers Relay it is an account read that failed, which the policy already maps to `.cloudKit` unless the device
  holds a Relay entitlement (table row "none (unreachable, backoff), device not entitled"); a registration that
  answers `.updateRequired` on such a code counts as that failed read too (`.cloudKit` for a non-entitled phone, not
  `.updateApp`: the free path does not need Relay); for a hub on Relay it is `.relayUnreachable` / `.updateApp`, as
  today. Then a free phone reads `paying: false` and the route is `.needsRelay` / `.macOnRelay`, as designed.
- **Subscribe on the refusal.** `LinkFailure.needsRelay` and `.macOnRelay` get a primary **Subscribe** button when
  the relay is `.available` and the app has the Relay account center (product id set). It opens the existing
  `RelaySubscriptionView` as a sheet (same as Now's). The refusal keeps the scanned code (`retryCode`, as
  `.macNotOnRelay` does). When the center reaches `paying` (purchase `.done`, or a restore that found the
  subscription), the sheet closes and the same code is opened again (`retryFailedCode()`), so the route now
  reads paying and links over Relay. A code past its lifetime meanwhile ends on the usual `.expired` screen
  ("Show a new code on the tower"); so does a code the Mac closed meanwhile (the owner closed the QR sheet, #2187:
  a code lives while its sheet is open) — the retry's hello is refused and the existing closed-code screen
  (`LinkingViewModelTests+ClosedCode`) asks for a new code. The owner then scans a new one; the phone, now paying,
  links. Hint text of `.needsRelay` becomes "Subscribe to Relay on this iPhone to link
  it, or turn on iCloud on the tower"; `.macOnRelay` with the button says "Subscribe to Relay on this iPhone to link it, or link it when the tower is back on iCloud"; a dark build keeps both old sentences. Subscribe shows only while a code is kept to reopen; the retry follows the account center reaching paying, whether or not the sheet is still open.
- Dark builds (App Store, no origin): no button; screens unchanged.

**Failures.** App killed mid-purchase: StoreKit's unfinished transaction is confirmed by the center's next pass
(existing `Transaction.unfinished` path); the code is lost, the owner rescans and the route reads paying.
Purchase cancelled / pending (Ask to Buy) / refused: the sheet shows its state, closing it returns to the
refusal with Subscribe still there; no retry fires. Relay unreachable after payment (`boughtNotConfirmed`): no
retry until the center confirms; closing the sheet returns to the refusal; Scan again works once confirmed.
Registration races the center's own registration (a press in Settings at the same moment): both go through
the one shared session, which runs a single registration in flight for every caller; the stored account id wins.

**Writers.** The relay identity / device id in the Keychain: `KeychainRelayIdentity` via `HostedRelayAccount`
(link flow and account center both — one session, serialized by it). `retryCode`: `LinkingViewModel` only.

**Tests (Task 3).** A never-registered phone scanning a hub-on-Relay code gets `.needsRelay` (not
`.relayUnreachable`) against `FakeHostedRelay` (new, `RelayLinkingTests`). Subscribe shows on `.needsRelay` /
`.macOnRelay` only with relay available + center (LinkFailure/LinkingViewModel tests). Reaching paying re-opens
the kept code and links (`RelayLinkingTests`). Cancelled purchase does not retry. Expired code → `.expired`.
Dark build: no Subscribe. Screenshot frames R01/R03 updated (they are the mockup for the
phone's new state; `make mobile-shots` renders them in the full tour) and looked at before review.

**Guard tests that change:** `LinkingViewModelTests.testFailureCopyMatchesTheMockup` (new `.needsRelay` hint —
updated with the new text), `RelayLinkingTests` :863-875 (`relayUnreachable` mapping for an unregistered phone
becomes `needsRelay`; the mapping for a real outage keeps its test), `LinkRoutePolicyTests.testNoRelayFailureOffersLinkOverICloud`
(still passes: no "Link over iCloud" text). `TestRelayGuideSaysNotYet` unaffected (no guide change: App Store
builds stay dark).

## B — the hub (Task 1)

`supervisor.pair` falls back to a Relay code only when the CloudKit code was refused `no_icloud` (an account that
refuses linking: no account, restricted). `icloud_unreachable` (an unreadable account or `link.ErrOwnerUnknown`,
inside or past the bridge grace) keeps its refusal, which the Mac words as "try again". `relayCodeFallback`
drops its unreadable/grace branch (`iCloudStarting` stays for its other callers, if any; removed if none).

**Failures.** A Mac whose iCloud stays unreadable for good (a broken bridge) no longer offers a Relay code; it says
"try again" — accepted by ask #1945 (B). Hub stopping mid-decision: unchanged (`hub_off`).
**Writers.** None new; the decision is read-only over the CloudKit answer.
**Tests (Task 1).** `pair_cloudkit_test.go`'s fallback table: unreadable-past-grace and owner-unknown-past-grace
rows flip to "no relay code"; a `no_icloud` row with the relay connected still falls back; relay down never does.
Doc: go-hub.md "No iCloud: a relay code instead" rewritten.

## C — the Mac (Task 2)

- The QR sheet (`MobileLinkSheet`, `.qr` / `.waiting` steps) shows a warning line when this code is Relay-only:
  "iCloud is off on this Mac, so this code links only an iPhone with a Relay subscription. Turn on iCloud to link
  any iPhone for free." for a hub on CloudKit in `no_icloud` with a relay; "This Mac runs over Relay: only an iPhone
  with a Relay subscription can link it." for a hub whose transport is Relay. Source: the hub status Settings →
  Mobile already reads, handed to `MobilePairingModel` when the sheet opens (no CLI change).
- Settings → Mobile's `relayStillLinks` becomes "Only an iPhone with a Relay subscription can link now; linking
  moves this Mac to Relay."

**Failures.** Status stale when the sheet opens (iCloud came back a second ago): the line may show for a CloudKit
code; harmless, the next open is right. **Writers:** none (read-only copy).
**Look.** A `DesignShotCatalog` frame for the QR sheet with each line, rendered with `make desktop-shots` and
looked at before review (the mockup for this line).
**Tests (Task 2).** `MobileSettingsModelTests` (new `relayStillLinks` text, `noICloudRelayLine` rows updated);
`MobilePairingModel` tests: line present for no_icloud+relay and relay transport, absent otherwise.

## Out of scope

Guide pages (Relay stays dark in App Store builds; `TestRelayGuideSaysNotYet`). Buying from the onboarding
welcome screen before any scan.
