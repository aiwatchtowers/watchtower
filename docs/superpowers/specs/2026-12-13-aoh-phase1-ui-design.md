# Always-on host, Phase 1 — UI spec

**Status:** approved by the owner (ask #2517, after the reviewer loop #2515–#2516; round 1 #2471 asked for changes; decisions D1, D2, D3, D5, D7, D8 in ask #2482). Board #2903, plan Task 6.
**Parent spec:** [2026-11-03-always-on-hub-design.md](2026-11-03-always-on-hub-design.md) ("AOH §N").
**Plan:** [2026-12-12-aoh-phase1-plan.md](../plans/2026-12-12-aoh-phase1-plan.md) ("Task N").
**Mockups:** `docs/design/mockups/aoh-phase1/` (rendered by `make desktop-shots` and `make mobile-shots SHOTS_ONLY=aoh-phase1`)

This document fixes the screens, states and copy of Phase 1 (a self-hosted always-on host, a Pi). Behaviour stays in the parent spec; where a screen needs a behaviour, the row names the task that builds it and the test that checks it. No Desktop or phone screen work of Phase 1 starts before this spec is approved (AOH §5, Decision 15). The hosted option has its own screens and is not drawn here.

## 1. Rules every screen follows

- **Desktop reads the hub only through `watchtower hub … --json`, `watchtower aoh … --json` and the control socket** (`DesktopNeverOpensTheSidecarTests`). No screen opens `aoh.json`, a key file or the sidecar.
- **Desktop screens are built from the design kit** (`docs/design/desktop-style-guide.md`): `SettingsSection`, `SettingRow`, `Chip`, `.kitRow`, `.kitPrimary`/`.kitSecondary`/`.kitQuiet`, `.kitDestructive` (every remove, sign-out and delete, confirmed first), `SignInWaitLine`, `TowerRowState`, `Tone`. At most one prominent button per screen; row actions show on hover; no dividers between rows.
- **Phone copy names a tower, never a Mac**, except Mac-only instructions kept in `TowerText.swift` (`TowerWordGuardTests`). "Always-on host" is the product's name for the second host on both devices.
- **One workspace on the phone.** The phone shows the primary tower; the always-on host is a line under it, never a second hub to switch to (AOH §6.4).
- **Demo data in mockups only:** `acme`, `example.com`, "Work Mac", "Pi at home", "Phone A". No live ids.

## 2. Desktop: the Always-on host section (Task 29)

**Where.** Settings → Mobile, a new `SettingsSection(title: "Always-on host")` between **Phones** and **Recordings**, in the states where the hub runs (`.noPhones`, `.phones`). While a hand-over runs (`.adoption`) it is not shown. While Mobile sync is off (`.off`) it is shown only when a host is linked (row "Linked, Mobile sync off" below), so a linked host never goes out of sight and can always be removed; with no host linked, linking needs a running hub and the section is not shown (Decision D1).

**Sources.** `hub status --json` → its `aoh` block (Task 26): `role`, `lease {state, holder, epoch}`, `reasons[]`, `relay_unavailable_since`, `version`, `peer_version`, `stalled_accounts[]`; main's `background_ai`. The host's name, kind and link date come from the same block (Task 26 adds `peer_name`, `peer_kind`, `linked_at` next to `peer_version`; see §8 "Gaps this spec closes"). Accounts and Quick Connections on the host: `watchtower aoh accounts --json` (Task 24, see §8). With Mobile sync off the hub does not run, so the section reads `watchtower aoh status --json` instead (Task 26: from `aoh.json` and the last status the daemon wrote, no hub needed, with `as_of` = that status's time). Read this way, the host row always carries the warning line "As of 14:05, the host's last report: with Mobile sync off this Mac does not hear from it." (a date when older than today), so an old chip never looks current. Reads repeat with the Mobile screen's own refresh (on screen only), no new timer.

### 2.1 States

| State | What shows | Mockup |
|---|---|---|
| Loading | The section title, a small spinner, "Checking the always-on host…" (the in-section pattern of `MobileSettingsView`'s own `.loading`/`.error`, not a pane-wide `FeatureEmptyState`) | `aoh-loading` |
| Error | `SettingRow(title: <Go's sentence>)` with **Retry** (`.kitSecondary`) | `aoh-error` |
| Empty | Row "No always-on host" with caption "An always-on host keeps the briefing, the Inbox and the automations going while this Mac sleeps. Phase 1 runs on a Raspberry Pi you set up yourself." Under it **Link a Host I Set Up…** (`.kitSecondary`; the screen's prominent button stays Link a Phone…) and **How to set up a Raspberry Pi** (`.kitQuiet`, opens the guide page, Task 32) | `aoh-empty` |
| Empty, Mac on iCloud | As Empty, plus the warning line "Linking moves this Mac from iCloud to Relay: an always-on host works only over Relay. iPhones linked over iCloud without Relay lose their connection until they subscribe." (the second sentence is today's `relayMoveWarning`) (the #2191 Relay move; the move happens inside the link, as for a phone) | `aoh-empty-icloud` |
| Linked, Mobile sync off | The host row with the chip **Mobile sync off** (`Tone.status("gray")`), the "As of …" warning line (§2 Sources) and the line "Mobile sync is off, so this Mac does not take the workspace back: the host keeps going on its own. Turn Mobile sync on to bring it back, or remove the host."; **Remove Always-on Host…** (§2.7, `aoh unlink` runs without the hub, Task 35). Turning Mobile sync off does not unlink the host. | `aoh-off-linked` |
| Linked, standby | The host row (§2.2) with the chip **Standby**, its lines, the accounts (§2.4), Quick Connections (§2.5), AI (§2.6), and **Remove Always-on Host…** | `aoh-standby` |
| Linked, holding | Chip **Keeping things going** (`Tone.success`); line "This Mac is away or asleep: the host runs the briefing, the Inbox and the automations. It hands everything back when this Mac returns." | `aoh-holding` |
| Handing back | Chip **Handing back…** (`Tone.warning`) and a small spinner next to it; line "Bringing back what the host did while this Mac was away." | `aoh-handback` |
| Busy | A write in flight (link, sign-in, remove): `ProgressView().controlSize(.small)` next to the row's chip, the row's buttons disabled | `aoh-busy` |
| Narrow | At 380 pt the chip and the buttons move under the name lines (`ViewThatFits`, as `MobilePhoneRow`) | `aoh-narrow` |

### 2.2 The host row

`.kitRow(isSelected: false)`, like a phone row:
- **Name** (the host's hub name, e.g. "Pi at home").
- **Detail line** (`.caption`, secondary): "Raspberry Pi · linked 3 Dec · version 1.42.0".
- **Chip** on the right: Standby (`Tone.secondary` text colour via `Tone.status("gray")`), Keeping things going (`Tone.success`), Handing back… (`Tone.warning`), Away (`Tone.warning`, the host's heartbeat older than 5 min while it holds the lease, from `lease.state` and the status age), Waiting (`Tone.warning`, `removed_suspected`).
- **Reason lines** under the name, one per `reasons[]` entry, in the order of the table below; each in its tone (`.caption`).

| Reason (Task 26) | Line | Tone | Action on the line |
|---|---|---|---|
| `format_mismatch` / `peer_version` behind | "The always-on host runs 1.40.0, update it. It does not take over until then." (without the second sentence when only the version is behind) | warning | **How to update** (`.kitQuiet`, guide page) |
| `relay_unavailable` | "The host has not reached the relay since 14:05." (`relay_unavailable_since`, local time; a date when older than today) | warning | — |
| `clock_unsynced` | "The host's clock is off, so it waits. Turn on time sync (NTP) on the host." | warning | **How to fix** (guide) |
| `llm_route_refused` | "The always-on host needs an API key." | error | **How to add one** (guide, Task 32) |
| `llm_login_expired` | "The AI sign-in on the always-on host expired. Sign in again in the host's console, or add an API key." | error | **How to add one** (guide) |
| `needs_relay` | "The always-on host can't take over: this Mac's relay account refused the lease." | error | — |
| `account_unmapped` (`stalled_accounts[]`) | "Changes for <account> wait until it is signed in on the always-on host." — one line per account | warning | the account's **Sign In on the Host…** in §2.4 |
| `reseeding` | "Copying the workspace to the host again…" | neutral | — |
| `removed_suspected` | "The host lost access to the workspace and is waiting. If you removed it, run watchtower aoh unlink on the host." | warning | — |
| `background_ai: paused` (the host's own consent, from its heartbeat) | "Background AI is paused on the host: it keeps syncing, the briefing waits. Run watchtower ai background allow on the host." | warning | — |

The reasons are the AOH's own (`hub status` on the primary reads them from the AOH's heartbeat and the lease record, Task 26). No reason line is shown for a healthy host.

### 2.3 Linking a host (sheet)

A sheet like `MobilePairingSheet` (380 pt wide, centred text), over `watchtower aoh accept --code <code> --json --stream` (Task 10). Steps:

| Step | Shows | Buttons | Mockup |
|---|---|---|---|
| Code | Title "Link an always-on host"; "On the host, run watchtower aoh link. It prints a link code — type it here."; a `TextField` (`kitField`), placeholder "Link code" | Cancel · **Continue** (`.kitPrimary`, off while empty) | `aoh-link-code` |
| Connecting | "Reaching the host…" with a small spinner | Cancel | `aoh-link-connecting` |
| SAS | Title "Link “Pi at home”?"; "Check that the host shows the same code."; the warning line of the iCloud Mac (as `relayMoveWarning`); the four digits in `.largeTitle.weight(.semibold)`, `.monospacedDigit()` | Refuse · **Link** | `aoh-link-sas` |
| Linked | Title "Linked “Pi at home”" (`Tone.success`); "The host copies the workspace now — its row shows when it is ready. Then allow background AI on the host: watchtower ai background allow." | **Done** | `aoh-link-done` |
| Refused | One sentence per stream error: wrong or expired code "The code was wrong or has expired. Run watchtower aoh link on the host again."; refused on the host "The host refused the link."; the relay's own sentence as-is (slots full, P3) | Done · Try Again | `aoh-link-refused` |

Closing the sheet at any step cancels the stream; nothing is linked before both confirmations (Task 10 `TestAOHLinkCrashBeforeConfirmLeavesNoLink`).

### 2.4 Accounts on the host (AOH §5.1, Task 24)

A sub-list "Accounts on the host" inside the section, one `SettingRow` per account of this Mac:

| Account state | Caption | Control |
|---|---|---|
| Signed in on the host | "Signed in on the host" | — (hover: **Sign Out on the Host**, `.kitDestructive`) |
| Not signed in on the host | "Not on the host: its changes wait here until it is" | **Sign In on the Host…** (`.kitSecondary`) |
| Waiting for the browser | `SignInWaitLine(line: "Waiting for the browser…", hint: "Finish signing in in your browser. The host keeps the sign-in; this Mac keeps its own.", cancelTitle: "Cancel")` | Cancel |
| Signed in again needed (grant revoked on the host, `ErrAuthRevoked`; Google DPoP key lost) | "The host lost this sign-in. Sign in again on the always-on host." (warning) | **Sign In Again…** |
| Refused (`dpop_unsupported`, wrong `state`, expired request, code already used) | "Google did not give the host a sign-in it can keep. Try again later." / "The sign-in took too long. Try again." / "The host could not finish this sign-in. Try again." (error) | **Try Again** |

The sign-in runs `watchtower aoh signin --provider <p> --account <id> --json --stream` (Task 24). Mockups: `aoh-accounts`, `aoh-signin-wait`.

**The host away or its list stale.** The list is the host's last report (`aoh accounts --json` → `as_of`, Task 24). When the host is Away (§2.2) or `as_of` is older than 10 min (Decision D8), a warning line heads the list — "As of 14:05: the host is away. Sign-ins wait until it is back." — the rows keep their last state and every sign-in button is off (a sign-in needs the host to redeem the code within the request's 10 min). The same holds for §2.5. Mockup: `aoh-accounts-away`.

### 2.5 Quick Connections on the host (Task 24)

Under the accounts, "Quick Connections on the host": the host's own connections (`aoh accounts --json` → `connections[]`), each row with "Signed in on the host" and **Remove** (`.kitDestructive`) on hover; then this Mac's Quick Connections that are not on the host, each with **Sign In on the Host…** (`watchtower aoh signin --connection <id> --json --stream`). Ends:
- connected: the row moves to the host's list;
- `registration_unsupported`: "This server does not let a second host sign in. Its tools work on this Mac only." (warning, no button);
- expired: "The sign-in took too long. Try again." with **Try Again**.
A connection removed on this Mac stays on the host until it is removed here. Mockup: `aoh-connections`.

### 2.6 AI on the host (AOH §5.1, Task 25)

A `SettingRow(title: "AI on the host", caption: …)` with no switch: the key or the sign-in is set in the host's console, never through Desktop. The caption follows the route the host reports (`llm_route`: `key`, `plan` or `none`; the host's heartbeat carries it and Task 26 adds it to the `aoh` block, see §8):

| `llm_route` | Caption | Second line |
|---|---|---|
| `key` | "Uses an API key from your Console organization." | — |
| `plan` | "Uses a plan sign-in." | "Background work on a plan login may be moved to usage credits or stopped by the provider; an API key from your Console organization always works." (warning) |
| `none` or absent | "Set it up in the host's console: an API key from your Console organization (recommended) or a plan sign-in." | — |

Control: **How to set it up** (`.kitQuiet`, guide, Task 32). The reasons `llm_route_refused` and `llm_login_expired` show on the host row (§2.2). Mockups: `aoh-standby` (key), `aoh-holding` (plan).

### 2.7 Removing the host (AOH §6.5, Task 35)

| Step | Shows | Mockup |
|---|---|---|
| Button | **Remove Always-on Host…** (`.kitDestructive`), at the section's end | `aoh-standby` |
| Confirm | `confirmationDialog` "Remove “Pi at home” from the workspace?" message "What it did while this Mac was away and sent to the relay is brought back first. Then it loses its access, its sign-ins and its key." — **Remove** (destructive) · Cancel | `aoh-remove-confirm` |
| Removing… | The host row's chip becomes a spinner with "Removing…"; the stream's line under it: "Bringing back what the host did…", then, if the host does not answer, "Waiting for the always-on host until 15:20." (the lease expiry in relay time, from the stream); the other buttons are off | `aoh-removing` |
| Relay down | "Removing… waiting for the relay." Nothing local is dropped until the lease is this Mac's (`TestAOHUnlinkWaitsForRelay`) | `aoh-removing` (second row) |
| Done | The row: "Removed “Pi at home”. It erases its keys and sign-ins the next time it is online. If it never comes back online, choose It Is Gone for Good; if it comes back without the removal, run watchtower aoh unlink on it." and **It Is Gone for Good** (`.kitDestructive`) with its own confirm "Delete the host's workspace copy on the relay now? Use this when the host is lost or broken; it will not get the removal notice." The row disappears when the relay reports the host's device gone, after 30 days, or after It Is Gone for Good; the section returns to Empty. The 30 days and "It is gone for good" are AOH §6.5 step 3 (approved with the Phase 1 plan, ask #2450); this spec only draws them | `aoh-removed` |
| Error | "Couldn't remove the host: <Go's sentence>" with **Retry** (the unlink resumes from its recorded step, `TestAOHUnlinkResumesAfterCrash`) | `aoh-remove-error` |

**On the removed host itself** (terminal only, no screen): `hub status` says "This host was removed from the workspace" after the wipe, and shows `removed_suspected` while it only suspects (Task 35).

## 3. Desktop: owner-created rows while the host holds the lease (Task 30)

**Amended 2026-12-14 (owner ask #2595, after Task 18 and ask #2469 (a)); no screen.** A target created on this Mac while the host holds the lease is an ordinary local row: targets are keyed by (host, origin_id), so `TargetQueries.create` inserts it as this Mac's own row and the primary's journal ships it without the lease, with no collision with the holder's targets (`TestAOHDesktopTargetWhileAOHHoldsShipsOnce`, `AOHDesktopTargetInsertStaysLocalTests`). It shows at once as a plain row; there is no pending line and no `watchtower aoh act` command. The Desktop writes no reminder, track or day-plan row itself (`MovedTablesWriteGuardTests`): it creates them through Go (`tracks create`, `day-plan generate`), and their way to the holder, with any pending state the Desktop shows for them, is follow-up #3042. Ideas go to the holder as owner actions (Task 18, "Queued for your always-on hub").

## 4. Inbox items from the host (Mac and phone)

Both are automation output cards in the Inbox (`AutomationOutputCard` on the Mac, `InboxCard` on the phone), written by the host that ran the step, synced like every card. They use the cards' existing **Done** and **Dismiss**. `connection_unavailable` adds one action of today's `link` kind (Decision D2): `{"kind": "link", "label": "Sign In on the Always-on Host", "open": "watchtower-nav://settings/mobile#always-on-host", "primary": true}`. Go needs no change: the recipe validator already accepts a `watchtower-nav://` link (`internal/automations/blocks/actions.go` `cardURLSchemes`) and the feed already marks it `api.ActionMacOnly` (`internal/inboxfeed/actions.go` `linkState`), so the phone draws it disabled with today's Mac-only label. The Mac learns one nav host, for Inbox cards only. Today cards, chat answers and Markdown links share one screen set, `AppState.visibleHelpScreenIDs` (read by `perform(.openLink)` in `AppState+Inbox.swift`, by `openNavLink`, and through the `markdownNavScreens` environment value set in `WatchtowerApp.swift`, which `InboxSplitView` and `ActionStripView` read for their buttons). Task 21 splits it: a new `AppState.inboxCardScreenIDs` = `visibleHelpScreenIDs` ∪ {`settings`}, passed to the Inbox views through a new `inboxCardNavScreens` environment value set next to `markdownNavScreens`; `InboxSplitView`, `ActionStripView` and `perform(.openLink)` read it. `visibleHelpScreenIDs`, `markdownNavScreens` and `openNavLink` stay as they are, so a `watchtower-nav://settings` link in a chat answer or in Markdown is still plain text. `InboxCardLinkPolicy.route` returns `.settings(tab: .mobile, anchor: .alwaysOnHost)` for `settings/mobile#always-on-host` (a new `SettingsAnchor.alwaysOnHost`), and the press sets `AppState.settingsTab`, opens Settings and scrolls to the section, the way in-app links open a Settings tab today; it writes nothing, so there is no race. Any other `settings/…` path is refused like an unknown screen (no button). Failures: Settings already open on another tab → it switches tab and scrolls; no host linked any more (removed after the card was made) → Settings opens on the Mobile tab without the section; the card stays until Done or Dismiss. Tests (Task 21): `InboxCardLinkPolicyTests` settings cases (the known path routes, another path is refused), `AlwaysOnHostSettingsLinkTests` (the press sets the tab and the anchor; `visibleHelpScreenIDs` does not contain `settings`, so `openNavLink` of a settings link does nothing; `inboxCardScreenIDs` contains it).

| Item | Title | Body | Buttons | Task / test |
|---|---|---|---|---|
| `outcome_unknown` | "Check: <step's action> — <automation>" e.g. "Check: Slack post — Release notes" | "Watchtower could not tell whether this was sent — check and mark it." + the step's target ("#release in acme") | Done ("it was sent, or I handled it") · Dismiss | Task 20 `TestAOHEffectBegunIsNeverRepeated` (unkeyed) |
| `connection_unavailable` | "<connection> is not signed in on the always-on host" | "<automation> ran on the always-on host and could not reach <connection>." On the phone also the line "Sign in on the always-on host from Watchtower on your tower: Settings → Mobile." | Mac: **Sign In on the Always-on Host** (the card's primary action) · Done · Dismiss. Phone: the same action as today's Mac-only buttons draw it, disabled "Sign In on the Always-on Host — on your Mac", then Done · Dismiss (Decision D2) | Task 21 `TestAOHMcpWithoutConnectionEndsUnavailable` (the card carries the link); `InboxCardLinkPolicyTests` settings cases, `AlwaysOnHostSettingsLinkTests` (21) |

Mockups: `aoh-inbox-unknown` (Mac), `aoh-inbox-connection` (Mac); phone `aoh-phone-inbox-cards`.

## 5. Phone (Task 31)

### 5.1 One workspace in the switcher

The switcher chip (`HubSwitcherChip`) shows the primary tower as today ("Work Mac · asleep · last seen 2 h ago"). Under it, a line in `TypeScale.meta`:

| When | Line | Tone |
|---|---|---|
| The host holds the lease and is online | "Always-on host is keeping things going" | secondary |
| The host holds the lease and its heartbeat is older than 5 min | "The always-on host is away · last seen 25 min ago" | secondary |
| The host's heartbeat carries a reason the owner must act on (`aoh_reason`: `llm_route_refused`, `llm_login_expired`, `clock_unsynced`, `format_mismatch`, `account_unmapped`, `needs_relay`, `removed_suspected`), or its `background_ai` is `paused` (Task 26 puts the host's own consent into the heartbeat) | "The always-on host needs you" + the reason in a second line ("It needs an API key", "Its AI sign-in expired", "Its clock is off", "It needs an update", "An account waits for a sign-in on it", "Its relay account refused it", "Its background AI is paused", "It lost access to the workspace"); both lines in the waiting-for-you tone | waiting-for-you |
| The host is copying the workspace again (`reseeding`) | "The always-on host is catching up" | secondary |
| No host, or the host in standby | nothing | — |

One state shows at a time, the first that applies: **needs you**, then **away**, then **catching up**, then **keeping things going**. A host that is away and carries a reason shows "needs you" (the owner can act on it), and its away age shows only on the Mac (§2.2). `AOHWorkspaceSwitcherTests` has a case per pair and a case per reason line, `background_ai: paused` and `removed_suspected` included. A `removed_suspected` host whose heartbeat no longer reaches the relay shows "away" instead; the Mac's section names the cause (§2.2).

The hub list sheet shows the workspace as one row (the primary), with the line "Always-on host: Pi at home · keeping things going" (or "· standby"); the host is not a row of its own and cannot be switched to. Mockups: `aoh-phone-switcher` (the chip's states), `aoh-phone-hub-list`.

### 5.2 Inbox and briefing across a lease move

- Slices come from the holder (Task 28 `SliceSource`); the phone's Inbox looks the same whoever holds the lease.
- An act from the phone shows at once (optimistic apply) and settles when either host's replica shows the effect (`OverlayMatcher`); a `not_holder` refusal is resent once to the new holder without a visible change (`AOHResendOnNotHolderTests`). An act that never settles expires at 10 min with today's "Didn't confirm" line (`TowerText.didntConfirm`), no new copy.
- **Reseed:** while `reseeding`, the Inbox and the briefing show a status line at their top: "The always-on host is catching up — new items may come in late."
- **Waiting for a key (Task 34):** records of an epoch the phone has no keybox for yet are left out; the Inbox shows the status line "Newer items are waiting for the always-on host." until the keybox arrives.

Mockup: `aoh-phone-inbox` (the two status lines). An optimistic act looks as it does today (the card leaves its list at once), so it has no frame of its own.

### 5.3 Chats while the host holds the lease (P7 (a))

Chat runs only on the primary. While the host holds the lease, the Chats tab keeps the chat list readable and shows today's away line of the tower's state, followed by "The always-on host keeps the Inbox and the briefing going." — e.g. "Your Mac is asleep. You can read chats; sending works when it wakes. The always-on host keeps the Inbox and the briefing going." The **New chat** button (`newChatTitle`) is hidden. Mockup: `aoh-phone-chats`.

### 5.4 The removed host's entry (Task 31, Task 35)

After `removed/<aoh>` is read or the zone is gone, the phone shows the primary as a single hub. Settings → Towers lists the host as its own entry with the status "Removed from the workspace" (no dot) and **Forget** (main's remove-hub path, the swipe action of `MacsView`; it frees the phone's registration on the relay). Today `HubListItem` only knows `removedByMac` ("Removed this phone"), so Task 31 adds a removed-from-the-workspace status and a host icon (the row draws a laptop today). Mockup: `aoh-phone-removed` (drawn with `HubListRow`'s `FlatRow` layout and a host icon, then the same row swiped open on Forget).

## 6. Failure paths of the screens

| Path | What the screen does | Test (task) |
|---|---|---|
| The host closes mid-link | The sheet shows the refusal "The host stopped answering. Run watchtower aoh link on the host again."; nothing linked | `TestAOHLinkCrashBeforeConfirmLeavesNoLink` (10); `AlwaysOnHostLinkTests` stream ends without `linked` (29) |
| Desktop quits mid-link | The stream dies with the sheet; the invite expires in 15 min; the next open starts over | 10 |
| Desktop quits mid-sign-in | The `oauth/<n>` request expires in 10 min; the row shows "Not on the host" again | `TestAOHOAuthRequestExpires` (24) |
| The host crashes after the code, before the redeem | The row shows "The host could not finish this sign-in. Try again." | 24 |
| `hub status` fails | Error state with Retry | `AlwaysOnHostScreenTests` error case (29) |
| The status has no `aoh` block (older hub) or `role` absent | Empty state | 29 |
| Mobile sync turned off while a host is linked | The section stays, read through `aoh status --json`, with the Mobile-sync-off row and Remove | `TestAOHStatusWithHubStopped` (26); `AlwaysOnHostScreenTests` off-linked case (29) |
| Remove while Mobile sync is off | `aoh unlink` runs without the hub; the same Removing… steps | `TestAOHUnlinkWithHubStopped` (35) |
| The host goes away while the accounts list shows | The list keeps the last report under the "As of …" line, sign-in buttons off | `TestAOHAccountsListCarriesAsOf` (24); `AlwaysOnHostScreenTests` stale-list case (29) |
| Desktop quits mid-remove | On the next launch the row shows Removing… again from `aoh status` (`unlinking: <step>`) and **Retry** resumes | `TestAOHUnlinkResumesAfterCrash` (35); `AlwaysOnHostRemoveTests` (29) |
| The relay is down during remove | Removing… waiting for the relay; nothing dropped | `TestAOHUnlinkWaitsForRelay` (35) |
| A Mac target created while the host holds the lease | A plain row at once; it reaches the host keyed by this Mac, no duplicate when the lease comes back | `TestAOHDesktopTargetWhileAOHHoldsShipsOnce`, `AOHDesktopTargetInsertStaysLocalTests` (30) |
| The phone's act crosses a lease move | Resent once, settles from the new holder, else expires visibly | `AOHResendOnNotHolderTests` (28), `AOHNotHolderResendGlueTests` (31) |
| The zone is deleted while the phone shows the workspace | Single hub; the host's entry Removed with Forget | `AOHZoneGoneFallsBackToSingleHubTests` (31) |

## 7. Writers of what the screens show

- The `aoh` status block: written by the primary's daemon into its status file, read by `hub status` (Task 26). One writer.
- Host accounts and connections: the AOH alone writes its grants and `mcp_secret_<id>.json`; Desktop only starts a sign-in and sends the code (Task 24).
- The host's account list (`accounts[]`, `connections[]` in its `applied/<aoh>` record): the AOH alone writes it, from Task 16's host runner on each tick; the Mac only reads it through `aoh accounts --json`. One writer, so no race; the newer record replaces the older (Task 16, Task 24).
- `aoh.json`: `aoh accept` and `aoh unlink` on this Mac; Desktop runs them, never writes the file (Task 10, 35). Two Desktop windows cannot run two removes: the screen's `busy` set holds `.aoh` while a stream runs, and `aoh unlink` takes the file's step lock (Task 35).
- Inbox cards: the host that ran the step. Done/Dismiss: today's Inbox writers (the holder through `inbox_act`, AOH §6.4).
- The phone's workspace line: from the lease record and the host's heartbeat, read only.

## 8. Gaps this spec closes (for the tasks named)

These are additions to the named tasks of the Phase 1 plan, approved by the owner as their own decision (D5, ask #2482); the plan's task text carries them marked "UI spec additions".

- **Task 26** adds to the `aoh` block: `peer_name`, `peer_kind` (`pi`), `linked_at`, `peer_last_seen` (for "Away" and the reasons' age), `llm_route` (from the host's heartbeat, §2.6) and `unlinking` (the remove step, when one runs). Test: `TestAOHStatusReasons` grows a row per field. It also adds `watchtower aoh status --json`, the same block read from `aoh.json` and the last status file without the hub (§2, Mobile sync off). Test: `TestAOHStatusWithHubStopped`.
- **Task 25** puts `llm_route` (`key`, `plan`, `none`) into the host's heartbeat. Test: `TestAOHHeartbeatCarriesLLMRoute`.
- **Task 35** runs `aoh unlink` with the hub stopped (Mobile sync off). Test: `TestAOHUnlinkWithHubStopped`. It keeps a `removed` entry in `aoh.json` (`name`, `removed_at`, zone deletion pending) after step 4 drops the peer, until the zone is deleted; `aoh status --json` reports it, so the Removed row survives a refresh and a restart. Test: `TestAOHRemovedEntrySurvivesRestart`.
- **Task 24** adds `watchtower aoh accounts --json` on the Mac: for each of this Mac's accounts and Quick Connections, whether the host holds a grant and its state (`signed_in`, `none`, `revoked`), read from the host's `applied/<aoh>` record (`accounts[]`, `connections[]`, written by Task 16), with `as_of` = the record's relay time (§2.4). Tests: `TestAOHAccountsListHasNoSecrets`, `TestAOHAccountsListCarriesAsOf`.
- **Task 16** has the host runner add the account list to the `applied/<aoh>` record it already publishes each tick (the record is exempt from the 30-day retention): `accounts[]` (source, account key, state) and `connections[]` (id, state), states `signed_in`, `none`, `revoked`; ids and states only, no token or secret. The list is read from the grants under the grants' lock, so a write racing a sign-in carries either the state before it or after it, never a mix. Failures: the host closes or crashes mid-tick → the next tick (or the next start) publishes the list again, the Mac shows the old one under "As of …" meanwhile; the relay is down → the record waits like every `applied/` write and `as_of` ages. Tests: `TestAOHAppliedCarriesAccountList`, `TestAOHAppliedAccountListHasNoSecrets`, `TestAOHAppliedAccountListMatchesGrants`.
- **Task 26** also puts the host's own `background_ai` (`allowed`, `paused`) into its heartbeat next to `aoh_reason`, for the phone's "needs you" line (§5.1). Test: `TestAOHHeartbeatCarriesBackgroundAI`.
- **Task 31** adds the phone's strings to `TowerText` (`aohKeepingLine`, `aohAwayLine`, `aohNeedsYou`, reason lines, `aohCatchingUp`, `aohWaitingForKey`, `aohRemoved`) and `AOHWorkspaceSwitcherTests` checks each state's line. It also adds `HubListItem`'s removed-from-the-workspace status and its row icon (§5.4), with a `HubListModelTests` case; and the hooks the mockups had to draw around: a status line slot at the Inbox top, the sign-in line on an opened Inbox card, and the Chats list without New chat while the host holds the lease (today `InboxRootScreen`, `InboxCardDetailView` and `ChatsTabView` take none of them).

## 9. Guard tests

| Guard | Reads | Fails? | How it stays green |
|---|---|---|---|
| `DesktopNeverOpensTheSidecarTests` | every literal under `WatchtowerDesktop/Sources` | no | the screen reads through `hub status --json` / `aoh … --json` only |
| `TowerWordGuardTests` | every literal under `WatchtowerMobile/Sources` and ChatUI | no, if Task 31 keeps the copy above | no phone string says Mac outside `TowerText.swift`; the Chats away line reuses `TowerText.asleep`/`offline` |
| `DesignShotsTests` (`testShotNamesAreUnique`, `testEveryShotRenders`) | `DesignShotCatalog.all` | no | the mock shots have unique `aoh-` names and render |
| `MovedTablesWriteGuardTests` | Swift writers of moved tables | no; Task 30 keeps `TargetQueries.create` as the one Desktop insert (amended §3) | — |
| `TowerRowStateTests` | `TowerRowState` | no | used as is |
| `InboxCardLinkPolicyTests` | `InboxCardLinkPolicy.permits`/`route` | no: its `watchtower-nav://settings` refusal passes its own screen set (`["home"]`), which does not gain `settings`; Task 21 adds the settings cases | Task 21 splits the shared `visibleHelpScreenIDs` (§4): the Inbox card's new `inboxCardScreenIDs` gains `settings`; the chat and Markdown set does not |
| `ConnectionsTabTests`, `InboxRouteTests` | `AppState.visibleHelpScreenIDs` | no: it is unchanged; the Inbox views move to `inboxCardScreenIDs`, which is a superset | none |
| `inboxfeed` `actions_test.go`, `blocks` validator tests | link kinds and schemes | no | Go is unchanged |
| `HubSwitcherModelTests`, `TowerTextTests` | the switcher's model and copy | no for this spec; Task 31 adds cases, changes none | — |

This spec's own change adds only test-target mock fixtures (`DesignShotFixtures+AOHPhase1Mock.swift`, the phone's `AOHPhase1MockShots.swift`) and the mockup pages; no production view or model changes.

## 10. Mockups

| Shot | Section |
|---|---|
| `aoh-loading`, `aoh-error`, `aoh-empty`, `aoh-empty-icloud`, `aoh-off-linked` | §2.1 |
| `aoh-standby`, `aoh-holding`, `aoh-handback`, `aoh-busy`, `aoh-narrow` | §2.1, §2.2 |
| `aoh-reasons-1`, `aoh-reasons-2` | §2.2 (every reason line) |
| `aoh-link-code`, `aoh-link-connecting`, `aoh-link-sas`, `aoh-link-done`, `aoh-link-refused` | §2.3 |
| `aoh-accounts`, `aoh-accounts-away`, `aoh-signin-wait`, `aoh-connections` | §2.4, §2.5 |
| `aoh-remove-confirm`, `aoh-removing`, `aoh-removed`, `aoh-remove-error` | §2.7 |
| `aoh-inbox-unknown`, `aoh-inbox-connection` | §4 |
| `aoh-phone-switcher`, `aoh-phone-hub-list`, `aoh-phone-inbox`, `aoh-phone-inbox-cards`, `aoh-phone-chats`, `aoh-phone-removed` | §4, §5 |

## 11. Decisions

| # | Decision | Why | Source |
|---|---|---|---|
| D1 | With Mobile sync off the section shows only when a host is linked; turning Mobile sync off does not unlink the host, and Remove works without the hub | A linked host must never go out of sight; linking a new one needs the hub running | owner, ask #2482 |
| D2 | `connection_unavailable` cards carry **Sign In on the Always-on Host** on the Mac (a `watchtower-nav://settings/mobile#always-on-host` link action that opens Settings → Mobile → Always-on host); the phone shows it as a Mac-only action plus an instruction line | Plan Task 6 promised the button; the phone cannot sign in on the host | owner, ask #2482 |
| D3 | The AI row names the route in use (`llm_route` in the heartbeat); the plan-login warning shows only on a plan route | The owner sees how the host runs AI before a refusal | owner, ask #2482 |
| D4 | On the phone the host is a line under the primary, never a hub of its own | AOH §6.4 "Phone shows one workspace and follows the holder" | AOH §6.4, approved with the AOH spec |
| D5 | The status fields, the `aoh accounts` and `aoh status` commands, the host's account list and `aoh unlink` without the hub that this spec needs are added to Tasks 16, 24, 25, 26, 31 and 35 (§8); D2's settings link adds the Mac's nav host to Task 21 (§4); the host's `background_ai` in its heartbeat (Task 26) carries the phone's "needs you" line the owner asked for in ask #2471 | The screens cannot be built from the status as the plan has it; this is new backend work in the plan | owner, ask #2482 |
| D6 | The removed host's row stays up to 30 days, with "It Is Gone for Good" | AOH §6.5 step 3 | AOH §6.5, ask #2450 |
| D7 | Loading and Error are in-section rows, as `MobileSettingsView` draws its own; no pane-wide empty-state component | The section lives inside the Mobile settings pane, next to sections that do the same | owner, ask #2482 (a deliberate departure from the style guide's empty/loading/error rule) |
| D8 | The host counts as Away after 5 min without a heartbeat; its accounts list counts as stale after 10 min (sign-in buttons off) | 10 min is the life of a sign-in request (§2.4); 5 min is several heartbeats missed | owner, ask #2482 |
