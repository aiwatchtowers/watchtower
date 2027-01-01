# Inbox rules: top and fold

The owner's rules decide which messages come first in the Inbox and which are folded out of the way. The writers of `inbox_items` decide and store the result; the readers only read it. Contract: INBOX-10 in [inbox-pulse.md](../inventory/inbox-pulse.md). How the owner makes the rules: [inbox-setup.md](inbox-setup.md). The feed: [inbox-core.md](inbox-core.md).

Spec: `docs/superpowers/specs/2026-12-27-quiet-start-design.md` §1.1–1.4.

## Data

- `inbox_rules`: at most 20 rules (`inboxrules.MaxRules`), each `top` or `fold`, with four JSON lists: `senders`, `channels`, `projects` (`jira:KEY`, `linear:KEY`) and `kinds`. An empty list means "any"; a rule with all four empty is refused.
- `inbox_setup` is one row: `state`, the owner's `words`, a `revision` for compare-and-set, and the fields of the one-time clearing ([inbox-clearing.md](inbox-clearing.md)).
- `inbox_items` holds the result, `rule_action` (`''`, `top`, `fold`) and `rule_key`, and `unlisted_messages`.

## Matching

`inboxrules.Match(rules, item)` in `internal/inboxrules` is a pure package that imports nothing of Watchtower, so `internal/db` can call it inside its transactions.

- Every list that is not empty must match; inside a list any value is enough. A mail address compares in any letter case, a Slack id exactly, so the same person in a second Slack account is another sender.
- `kinds` come from the trigger (`inboxrules.KindOf`): `mention`, `dm`, `thread_reply` and `reaction` as they are, `jira_assigned` and `linear_assigned` → `assigned`, the two `…_comment_mention` → `comment`, `email_received` → `email`. Only the triggers of `db.InboxFeedTriggers` are matched (`TestRules_MatchedTriggersAreTheFeedTriggers`): a `target_due` row, an approval or a reminder never reaches a rule.
- `projects` compares the source and the key's prefix: `jira:DEMO` is the Jira issue `DEMO-12`, not Linear's `DEMO-12` and not `DEMO2-1`. A ticket carries no sender (its `sender_user_id` holds the issue key), so a rule that names only a person never matches one.
- An item can hold messages of several people. `top` matches when any message matches; `fold` only when all of them do, so nobody's message is folded because of a neighbour's.
- `fold` matches a direct message only when the rule names its sender. A direct message that also @mentions the owner has the kind `mention`, so the item says it is direct by its channel (`Item.Direct`: a Slack id that starts with `D`). A group direct message counts as a channel.
- `top` beats `fold`; among equals the lower `position` gives the `rule_key`.
- A rule one of whose lists is not a JSON array of strings matches nothing. An unreadable list is never taken for an empty one.

## The messages of an item

They come from one function, `itemMessages` (`internal/db/inbox_rules.go`).

- `mentions` lists the 20 newest messages of a channel item and nothing for a thread item, which shows only the thread's last message.
- `unlisted_messages` keeps what matching needs about the others: a JSON array of `{"sender", "kind"}`, each pair once, for every message of a thread item and for the messages that fell off a channel item's list. It holds no text and no screen reads it.
- An item's messages are the entries of `mentions` plus those pairs; when both are empty, the row's own sender and trigger. An entry of `mentions` with an empty text is a deleted message and does not count, unless nothing else is known.
- **The empty pair** stands for messages nobody knows. A rule that names senders or kinds does not match it, one that names only channels does. So a `fold` by person or kind leaves such an item visible, and `top` still works by the known senders. The pair is added when `unlisted_messages` is `''` and the item is a Slack thread or has `mentions_earlier > 0`, and when either column is not valid JSON.
- A writer that adds a message stores in `unlisted_messages` everything `itemMessages` gave that `mentions` does not list, so the empty pair and every known sender stay. That is the only way `''` or a broken value is replaced.

## Who writes the result

Every writer that adds a message to an item reads the rules and writes `rule_action` and `rule_key` in the transaction of its own write, through `applyInboxRules`:

| Writer | What it does besides |
|---|---|
| `CreateInboxItem` | fills `unlisted_messages` when the caller gave none: a Slack thread item gets its own sender and trigger, any other `[]` |
| `UpdateInboxItemSnippet` (a reply folded into a thread item) | takes every message of the detector's group and adds their pairs |
| `AppendInboxMentions` (a message folded into a channel item) | adds the pairs of the entries `PackInboxMentions` drops. A message stored late, older than everything a full list holds, is counted when `unlisted_messages` of the pending item names nobody with its sender and kind |
| `DeduplicateThreadInboxItems` | one transaction: the item that stays takes over the messages of the ones it closes |
| `TombstoneSlackMessages` | matches again the open items whose `mentions` listed the deleted message; a batch that blanks no listed message reads no rule |
| `SaveInboxSetup`, `SaveInboxSetupTx` | replaces the rules, writes `state` and `words`, moves `revision` on and matches every open item again. A save with another `revision` is refused with `*db.ErrInboxRevisionConflict` and writes nothing |
| `SkipInboxSetupTx` | writes `state` = `skipped` and `words` by the same compare-and-set; the rules and their results stay |
| `PurgeInboxRules` (the wipe of an account, [revoke-purge-inbox.md](revoke-purge-inbox.md)) | edits the rules, moves `revision` on and, when a rule changed, matches every open item again |
| `Daemon.RematchInbox` (`RematchOpenInboxItemsFor`) | each time the daemon begins to hold the writer lease, and while it holds it when the rules are not the ones of its last re-match ([always-on-hub-seed.md](always-on-hub-seed.md)) |

**A re-match** takes the open items: `status IN ('pending', 'snoozed') AND archived_at IS NULL`. A snoozed item comes back later and must follow the rules of then (`TestSnoozeEnds_FollowsCurrentRules`); a closed item cannot be reopened and is not matched again. It reads the rules and the items once, matches in memory and writes one `UPDATE` per distinct result and 500 ids, only for the rows whose result changed. It never touches `updated_at` (the clock of the 14-day archiving), `read_at` or anything else. `BenchmarkRematchOpenInboxItems` (5,000 open items, 20 rules, every result changes) must stay under 200 ms, where the lock log counts a transaction as slow.

**The other writers** of `inbox_items` need no matching: they change the status, priority, read mark, target link, snooze or `waiting_user_ids`, clear the text of a record deleted at its source, or write `target_due` rows. `TestInboxWriters_AreAllDecided` lists every `INSERT` and `UPDATE` of `inbox_items` in the Go sources by file and function with its decision, so a new writer fails it until somebody decides. It also fails on SQL that writes `inbox_items` in the Desktop's or the Kit's sources.

**Races.** Write transactions start `BEGIN IMMEDIATE`, so a detector, a save, a wipe and a re-match run one after another and the last one always read the current rules. A failed match rolls the item's own write back (`TestRules_FailedMatchRollsTheItemBack`); the detector's watermark stays (INBOX-09) and the item is found again.

## What the readers do with the result

**Two clauses, one order** (`internal/db/inbox_open.go`):

- `OpenAnyInboxClause` is an open item whatever the rules say: its row is drawn and can be acted on.
- `OpenInboxClause` adds `rule_action != 'fold'`: the item waits on the owner.
- `OpenInboxOrder` puts `top` first, then newest first. Every read that caps the open items cuts by it, so an unread count never holds a message the list leaves out.
- The Desktop's twins are `HomeFeedQueries.openMessageClause` and `openMessageOrder`; both sides answer `internal/inbox/testdata/open_items.json`.

**The feed** (`internal/inboxfeed/rules.go`):

- **The folded card:** id `legacy:folded`, a `legacy` card of kind `messages`, the only card of group `folded`, last in the root. Its items carry `rule`, the rule's label (absent when the rule is gone). It holds the newest `FeedRequest.folded_limit` items (200 by default); `Feed.folded` is the full count. `Limit` and the Earlier fold never cut it. Its rows' facts are `open` and not `waits`.
- **`Feed.setup`:** `state`, the clearing's fields, and `waiting`, every item that waits (no limit, no approvals).
- **`ref_facts.top`** marks a raised item. The root puts a card that holds a waiting one before the other cards that wait, after approvals and reminders. Home gives raised messages the first places messages hold (`HomeWaitingModel`).
- Other automations' cards keep their folded rows, drawn and not counted.

**Waiting for me's card between two runs** (`refreshWaiting`). The stored card is a document of its last run, and rules change at any moment. The feed corrects what it sends and writes nothing:

- When the card lacks an item it should list, or cannot be read, the feed sends the document the next run will write (`builtin.WaitingDocument`, held to the recipe's own output byte for byte by `TestWaitingDocument_SameAsTheShippedRecipe`) and marks the card `unwritten`. Clients draw no Done or Dismiss for it, because those would close the stored row and this one would come straight back. A closed card comes back the same way.
- Otherwise the folded rows leave the stored document and `top` rows go first; the other rows keep their bytes.
- A document with row buttons, which only the owner's edited copy has, keeps its rows in place, because a press names a button by its index: the folded ones are sent as not open.
- `content_hash` stays the stored one. Done and Dismiss store the card as it was drawn, without its folded rows (`keepDrawnWaiting`), so an item unfolded later is one the closed card lacks.
- A card with no rows is never unread and counts nothing.

**Other readers.** The Morning brief's list (`GetInboxItemsForBriefing`) takes no folded item and starts with the raised ones. The header of `watchtower inbox` (`GetInboxCounts`) counts pending and unread without the folded ones, which it names apart ("1 folded").

## On the clients

- **The Mac's reading pane** reads the card's row from the database, so it lays the feed's `blocks` and `body` over it while both have the same `content_hash` (`AutomationOutputCard.showing`). A raised message comes first within its day's section of the Messages entry.
- **The phone** has no record for the feed itself: the root's `inbox_folder` record carries `setup` and `folded`, and `HubTransport.assemble` puts them back.

**Folded by your rules.** `InboxListModel.folded` (`InboxFoldedGroup`) is apart from `groups`: the folded card is in no group of any filter, so nothing that sums `groups` can count it.

- Under `all` only, and nil while `Feed.setup.state` is `new`. `count` is `Feed.folded` less the rows answered on this device, `more` what the feed did not send.
- Both apps draw it last and closed; the open state is view state (`foldedOpen` on `ActionStripViewModel`, `listFoldedOpen` on the phone's `InboxCenter`).
- A row is a session row with the rule's label as its description. It carries its ref, so its presses act on that message.
- The Mac opens the message alone (`InboxFolderEntry.message`). **Show 200 More** raises `foldedLimit`, which every later feed read keeps. The phone gets 200 and says "N more on your Mac".
- A message the owner has open is followed when a rule folds it or lets it go, and asked for again when newer ones push it past the limit (`followsFoldedMessage`). Limit: once followed into the Messages list, whose card is one row, it is not followed further.

## Limits

- Items an always-on host writes while a rule still waits for its account there follow the earlier version of the rule ([always-on-hub-seed.md](always-on-hub-seed.md)).
