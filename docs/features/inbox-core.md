# Inbox core: the feed

The Inbox has one implementation, in Go: `internal/inboxfeed` builds its list, counts and card texts, and carries out its writes. Both clients draw the result: the Mac over the daemon socket (`<workspace>/tower.sock`), the iPhone through the hub.

Specs: `docs/superpowers/specs/2026-11-15-mobile-inbox-design.md` (feed and writes), `docs/superpowers/specs/2026-11-28-inbox-redesign-design.md` (list and card), `docs/superpowers/specs/2026-12-06-home-switches-design.md` (older rows, badge).

- This note: the feed, its options and commands, the shared fixture.
- [inbox-core-cards.md](inbox-core-cards.md): approval cards (APPROVAL-01) and the legacy cards (Morning brief, tracks, ideas, messages, thread briefs, Watchman).
- [inbox-core-writes.md](inbox-core-writes.md): `inbox.act`, the other screens' write commands, who else writes the same rows.
- [inbox-core-clients.md](inbox-core-clients.md): filters, groups, folds and badge on the Mac, the iPhone and Home.
- Folders and Needs approval in the database: [inbox-folders.md](inbox-folders.md). Card layouts: [inbox-card-blocks.md](inbox-card-blocks.md). The hub's Inbox slices: [go-hub.md](go-hub.md).

## Build

`inboxfeed.Build(ctx, d, Options)` reads the Inbox in one `BeginTx(ReadOnly: true)` transaction, so every count and every card comes from one snapshot. It writes nothing (`TestBuild_WritesNothing`). It answers `api.Feed{v, built_at, folders[], cards[], more}` (`internal/tower/api/inbox.go`, `FeedVersion = 1`).

New fields are additive: `omitempty` with `swift:"zero"`, so the generated Swift stays non-optional and reads a key missing from an older tower or a cached hub record as its zero value.

## Folders

Folders come in pre-order: the root, then each folder followed by its children, by `position` and then `id`.

- **`hidden`** is the effective value: the folder or one of its ancestors is hidden (`own_hidden` is the row's own flag). A hidden folder leaves the menu and the badge but is still sent, because the Mac's **Show Hidden Folders** draws it.
- **`count`** is the folder's own count, not its children's:
  - an artifact with no row ref counts 1 while it is unread;
  - an artifact with row refs counts its rows whose record waits on the owner, whatever its read state;
  - Needs approval adds the actions that wait on the owner, the due reminders and the failed built-in moves;
  - the root adds the ideas awaiting a verdict (without the older ones, [inbox-clearing.md](inbox-clearing.md)), the unread open messages while Messages stands in for Waiting for me, and 1 while today's briefing is unread. A past unread day never counts (feed cases `brief_counts_today_only_*`).
- **`waiting`** is the part of `count` that waits on the owner: the open approvals where Needs approval lists them (the root on a tree without it), plus every artifact's rows whose record waits. An unread plain artifact, an idea to judge, an unread message or briefing and a failed built-in move count but do not wait.
- **`waiting_older`** is the part of `waiting` older than the cutoff (see Older).

## Cards in list order

- **Needs approval:** the failed built-in moves (`notice` cards), every open approval (native cards above the recipe's), then the settled rows.
- **Root:** by `group`. In `waiting`, the approvals (on a tree without Needs approval), then the due reminders, then a card with a raised message that waits, then the rest; each newest `stamp` first (`sortRoot`, `groups.go`).
- **Owner folder:** its artifacts by `group`, newest `stamp` first.
- The artifacts of the `needs-approval` built-in are left out of every folder: they are the approvals' cards. Waiting for me's artifacts are left out while Messages stands in for it or while it is off.
- `pinned` stays on the wire; the order does not read it.

**Waiting and group** (`groups.go`, `groups_test.go`):

- A card's `waiting` is its share of its folder's: 1 for an open approval, an artifact's waiting rows, 0 for every other card. A folder's cards sum to its `waiting` on every feed case (`TestFeed_CardWaitingSumsToFolderWaiting`).
- `group` is `waiting` while `waiting > 0`; else `today` when the `stamp`'s date in the client's zone is today's there (dates, not day bounds, so a midnight DST jump moves nothing); else `earlier`, a later day and an unreadable stamp included. Nothing is dropped. The card of messages the owner's rules fold is the only one of group `folded`, last in the root ([inbox-rules.md](inbox-rules.md)).

**Older.** One cutoff per build, `Now − 7 × 24 h`, rolling. Go alone decides it; no client recomputes it.

- `Card.waiting_older` splits by row: an approval or a reminder is older or not as a whole (by `created_at`, `remind_at`), an artifact counts its waiting refs whose `stamp` is older (`RefFacts.stamp`, `RefFacts.older`).
- `Folder.waiting_older` sums its cards. `FolderMore.waiting_older` is the part `Limit` cut; the hub's folder record carries it as `more_waiting_older`.

## What a card carries

- **`stamp`** is UTC, RFC 3339, whole seconds: a living card's last write (`written_at`), any other card's creation. `source_line` names the source only; the time words belong to the clients, in their own zone.
- **`link`** is an artifact's own link (`automation_outputs.link`), the Mac's Open; empty on every other card.
- **Texts** (`texts.go`): `title` is the card's title, or the automation's name without one. `preview` is the body as plain text on one line, clipped to 140 characters. Characters are grapheme clusters (`rivo/uniseg`), as Swift counts them, so an emoji sequence counts once and is never cut. `priority` is high, medium or low; any other value reads as medium.
- **`unread`** is "never opened" for a card without row refs, and "a row waits" for a card with them.
- **`blocks`** is the stored document, or empty for a markdown card. A document past `MaxBlocksBytes` (128 KB) is sent as a `notice` card with `TooLargeSentence`; it keeps its `content_hash`, its waiting rows and its unread state.
- **`ref_facts`** (`reffacts.go`): each row ref of the document once, in document order, closed ones included. `open` is the row shown, `waits` the row counted; they differ for an idea (shown while not merged, superseded or snoozed) and for a message a rule folds. An `action` uses `db.AwaitingOwnerClause`, an `inbox_item` `db.OpenAnyInboxClause` for `open` and `db.OpenInboxClause` for `waits` ([inbox-rules.md](inbox-rules.md)).
  - `title` and `subtitle` are the row's own words from the document, so a client never parses it. `link` is an item's permalink or a reminder's Slack message.
  - `reply` says the item's tool can reply, `reply_waiting` that a Reply proposal is pending, approved or executing. `trigger_type`, `custom`, `linked_target_id`, `idea_kind` and `idea_status` feed the Mac's row buttons.
- **`actions`** (`actions.go`): the card's buttons in press order. An action the Mac cannot draw is left out, and the others keep their `index`.
  - `state`: a web link is `enabled` (`disabled` with no host); a `watchtower-nav://` link, chat and agent are `mac_only`; a Reply is `pressed` once pressed, `disabled` once its recipe is removed; a target button is `pressed` while waiting, creating or created.
  - `detail` is the finer state: a Reply's `ready`, `sent`, `needs_confirmation`, `off`, `unreadable`, `removed`; a target's `idle`, `waiting`, `creating`, `stuck`, `failed`, `created`. `note` is its line.
  - A creating target turns stuck two minutes after its decision (`targetStuckAfter`). Time moves that state, not a write, so `inbox.watch` does not wake for it; the card carries `until` and the client draws it stuck once its own clock passes it.

## Card ids

| Kind | Id | Helper |
|---|---|---|
| artifact | `o<automation_outputs.id>` | `OutputCardID` |
| native approval | `a<agent_actions.id>` | `ActionCardID` |
| due reminder | `r<reminders.id>` | `ReminderCardID` |
| failed built-in move | `n<builtin_migrations rowid>` (the upsert keeps the rowid) | `NoticeCardID` |
| Morning brief day | `brief-<yyyy-MM-dd>` | `BriefCardID` |
| legacy lists | `tracks`, `ideas`, `messages`, `watchman` | constants |
| thread brief | `thread-brief-<agent_actions.id>` | `ThreadBriefCardID` |

`ParseCardID` refuses a malformed id, such as `o0`, `o01` or `brief-2026-13-01`.

## Options

- **`Folder`** narrows the cards to one folder. Every folder and its count are still sent.
- **`Limit`** (300 on the phone, none on the Mac) keeps waiting cards first, then today's, then earlier ones, each newest first, so a waiting card is never cut while another is kept (`TestLimit_WaitingNeverCutBeforeOthers`). `more` counts the cut cards per folder; its `waiting` sums their waiting rows, so kept plus cut equals the folder's `waiting` (`TestLimit_MoreWaitingCountsRows`).
- **`EarlierLimit`** is a fold applied before `Limit` (`FoldEarlier`): the rest of the earlier cards is counted in `more` with `group: "earlier"`. A folder then has up to one `more` entry per group; a reader sums them. Both clients send 0 and fold by themselves.
- **`Clip`** clips each `body` to `ClipBytes` (16 KB) on a rune boundary and sets `body_clipped`; an approval's shown args to `ArgsDisplayClipBytes` (8 KB).
- **`OmitMacOnly`** (the hub's phone feed) leaves out the Watchman journal card before `Limit` counts.
- **`Day`** is a past Morning brief day the client has open: the root lists it at any age while it has a briefing or a plan. **`HistoryBefore`** pages the brief's History.
- **`DisabledFeatures`** are the feature ids the config has off. Four matter: `secretary-inbox` (off: Waiting for me is off whatever its row says, and nothing counts for it, Messages included; the owner's off wins over a stop by the daemon), `approval-cards` (off: every approval draws natively), and `briefing` with `day-plan` (both off: no placeholder day).
- **`Now`** and its zone (the tower's) decide the date-only values the read compares (an idea's snooze day) and Watchman's nights.
- **`TZ`** is the client's zone, used only for what is "today" in groups and for the Morning brief (`TestFeed_ClientZoneOnlyGroups`). Empty or unknown means `Now`'s zone.

## Commands

`inboxfeed.Register(r, disabledFeatures)`, called from `commands.RegisterAll`:

- **`inbox.feed`:** `Spec{Read: true, ChangeTables}`; `api.FeedRequest` to `api.Feed`.
- **`inbox.watch`:** `Spec{Watch: true, ChangeTables}`; it answers ok, then the socket streams `ChangedEvent` frames.
- `inbox.act` and the screen commands are in [inbox-core-writes.md](inbox-core-writes.md).

`ChangeTables` lists every table the feed reads, the tables of the `db` readers it calls included; so are the short brief's sources and `digests`, for a custom watch's news after the clearing. `TestChangeTables_CoverEveryTableBuildReads` checks it against the package's SQL, so the package's own queries must be the feed's; a write's SQL belongs in `internal/db`.

The daemon fills `disabledFeatures` (`towerDisabledFeatures`, `cmd/sync.go`). It re-reads `config.yaml` at each call, because the owner flips features while the daemon runs. If the file cannot be read, that is logged and the daemon's start config answers. The Mac's feature list reads the same keys but also folds in a toggle it has staged and not yet written, so the two can differ until the CLI writes it.

## The shared fixture

`internal/inboxfeed/testdata/inbox_feed_cases.json` holds cases `{name, now, seed: [SQL], opts, expect}`; each seed runs on a fresh migrated file.

- `TestInboxFeedCases` runs it; `go test ./internal/inboxfeed/ -run TestInboxFeedCases -update` rewrites the expects.
- A case marked `"desktop": true` is also a Desktop test scenario: the Swift tests seed its SQL and serve its `expect` through the fake tower (`Tests/Support/FeedCaseTransport`). The Inbox design shots use `desktop_shot_*` cases, so no Swift code builds an Inbox list.
- `approval_text_cases.json`, `target_button_cases.json` and `save_automation_summary_cases.json` pin the approval text, the target button states and the automation summary (`TestApprovalText_SharedCases`, `TestTargetState_SharedCases`, `TestSaveAutomationSummary_SharedCases`).

## Speed

`BenchmarkInboxFeedBuild` runs over `feedtest.SeedGate` (2 000 outputs, 200 approvals, 500 open items, 30 folders, and what the short brief reads). The gate is a median of at most 100 ms, checked over the socket.
