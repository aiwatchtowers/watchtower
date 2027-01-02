# Go hub: the phone's Inbox

Part of [go-hub.md](go-hub.md). The hub publishes the Inbox the Mac draws, and applies the phone's card actions ([spec](../superpowers/specs/2026-11-15-mobile-inbox-design.md), §6). The feed and its writes are in [inbox-core.md](inbox-core.md).

Both go through the daemon's own tower: `runSyncDaemon` builds one `*tower.Tower` (`newDaemonTower`), serves it on the socket and hands it to `startGoHub` (`hub.Options.Tower`).

## Inbox slices

`sources.InboxSource`, only under `MobileSync` `allowed` and only with a tower. It builds one feed per cycle: `inbox.feed` through `Tower.Call` as the hub, `limit: 300` (`PhoneInboxLimit`), `clip: true`, outside any write transaction. The three kinds of one cycle share it; a build older than 5 s is not shared.

- **`inbox_folder-<id>`**: the `api.Folder` JSON plus `more` (the cards the cap left out), `more_waiting` (how many of those wait on the owner; both summed over the folder's `Feed.More` entries, the earlier fold's included) and `card_ids`, its cards' ids in the feed's order. The order lives here because the replica keeps no publish order; card records stay order-free, so a new card changes only its own record and its folder's. Hidden folders are published flagged, and the phone's screen models hide them.
- **`inbox_card-<id>`**: the `api.Card` JSON.
- **`inbox_brief_day-<yyyy-MM-dd>`**: the full day card of each of the root brief card's first 7 (`PhoneBriefDays`) `legacy.history` dates. Today is the root `inbox_card-brief-<date>`, never repeated. Each is an `inbox.feed` `day` request through the same tower (`folder` = the brief card's), and is published like a card. A trimmed brief card keeps its `history` and `history_more`.
- **Too large.** A card past the envelope budget is published as a notice (`inboxfeed.TooLargeSentence`, its ids, title, time and flags; no blocks, actions or approval), so one card never fails the kind.
- **Failures.** A failed root build fails all three kinds for the cycle, which keep their last records (the publisher logs the class). A failed day build fails `inbox_brief_day` alone, whole, so no day leaves on a partial set. No root brief card means no `inbox_brief_day` record.
- **What marks them.** `ChangeTables` maps every table of `inboxfeed.ChangeTables` to the three kinds, and `inbox_act` nudges all three. The day window and `group` move at local midnight with no write: the publisher's 60 s full diff (`FullDiffEvery`) rebuilds them.
- Under `workbench_only` no Inbox kind is built, and the switch deletes their records (POLICY-03).

### The remembered brief days

The seven day cards are remembered, because the daemon's own writes would rebuild them every cycle.

- **The memo holds while** its key is the same (the date of the root build on the hub's clock, the brief card's folder, the seven History rows' dates, read flags, stamps and titles), the build was complete, it is younger than 10 minutes (`briefDaysMaxAge`, the net with no change watch) and the nudges allow.
- **Nudges.** The publisher tells a `slices.NudgedSource` before it marks its kind, so a cycle that takes the mark always sees the count moved. `PublishNow` (an applied `inbox_act`) is a hard nudge and voids the memo at once. `PublishSoon` (the change watch, on any commit, and the republishes) is soft: the memo outlives it while it is younger than 60 s (`briefDaysSoftAge`).
- The sources keep two counters, hard and soft. A build remembers both as it began, so a nudge during it counts against its result and none is lost.
- **Effect.** A Mac edit to a past day shows on the phone within about 2 minutes at worst (60 s plus one full-diff period); a phone action, on the next cycle. An idle full diff costs one root build.

## Legacy cards

A legacy card keeps its typed section (`legacy.items` with UTC `stamp` and `end`: the phone draws plan times in its own zone) and carries it as a block document too. A card past the budget keeps only the document.

`inboxlegacy.Project(section)` makes the document, validated with `blocks.Options{BuiltIn: true, PlanItemRefs: true}` (`PlanItemRefs` admits the `plan_item` ref; hub only, never a script). It covers Morning brief, Track my threads, Idea finder, Thread briefs and Messages. A plan item has no clock time in the document. A list past the caps keeps its first rows and adds "N more on your Mac". A section that does not project carries "Open it on your Mac." (`inboxlegacy.Unprojected`).

## `inbox_act`

- **Params** are the generated `inbox.act` request. The handler checks the grant `inboxfeed.ActGrant` names (`permissions` is `PermissionsAllowed`, `typing` is `TypingAllowed`; refusals worded through `withServerAllowStep`), then calls `inbox.act` with `Origin{Transport: "hub", Device}`, never the socket's signed-Desktop gate.
- **Outcomes.** `ok` is applied with the act's result. `refused` is failed with the tower's sentence and `result.code` (`not_found`; `changed`, `args_changed` and `reply_waiting` are `conflict`; `not_permitted` and `unsupported` are `not_supported`). `unknown` is `outcome_unknown`. Under `workbench_only` or without a tower it is `not_supported`.
- **Exactly once.** `actions.KindOptions.NonIdempotentFor` decides per action from its params. Approve, approve all, retry, every press and Run Now are claimed begun before the handler (`inboxfeed.ActIdempotent`), so a hub stopped in the middle answers `outcome_unknown` and never runs them again. A guarded verb is dispatched again after a restart, and the tower's ledger answers its stored result. The table is pinned in `hub_contract_cases.json` (`inbox_act_idempotency`, read by Go and the Kit).
- **Background applies.** A phone approve answers `applying` after the decision. The tool runs on the daemon's `towerBackground` (`ActDeps.Background`), which the daemon waits for, at most 30 s, after the hub and the socket stopped and before the database closes.

## Capability

The heartbeat's `capabilities.inbox` is `on` under `allowed`, else `policy_off` with `inbox_reason: policy`. A hub without a tower sends no key, as an older hub does.
