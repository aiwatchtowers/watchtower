# Attention detection

`internal/inbox/` finds what waits for the owner (mentions, direct messages, replies, assigned issues, invitations, mail) and closes it when the owner answers at the source. It is mechanical: no AI calls. Daemon phase `phaseInbox`, switch `inbox.enabled` (feature `secretary-inbox`, `CostNone`).

Contracts: [docs/inventory/inbox-pulse.md](../inventory/inbox-pulse.md) (INBOX-02, 05, 09, 10 and 11 are in force; 01, 03, 04, 06 and 07 are retired). Design: [2026-09-14-inbox-demolition-design.md](../superpowers/specs/2026-09-14-inbox-demolition-design.md). The Inbox screen itself: [inbox-core.md](inbox-core.md).

## One run

`Pipeline.Run`, in this order:

1. Dedup.
2. Detectors (`detectAll`): Slack per enabled account (mentions, direct messages, thread replies, reaction requests), Jira, Linear, Calendar, Gmail, IMAP, and Watchtower itself (`briefing_ready`).
3. Auto-resolve by rules (INBOX-02): an answer at the source resolves the item.
4. Archive and unsnooze.
5. Watermark `inbox_last_processed_ts` (INBOX-09). Any detector error, or a Slack sync error, leaves it where it was, so the next run looks at the same period again. One source's error never stops the others.

A run without an owner identity does nothing. A manual run that did not wait for a clean sync leaves the watermark to the daemon's next clean one (`HoldWatermark`).

After the one-time clearing of the Inbox every source detector also asks whether a record was there before it: [inbox-clearing.md](inbox-clearing.md). Each writer that adds a message to an item matches it against the owner's rules in the same transaction: [inbox-rules.md](inbox-rules.md).

## Grouping of Slack messages

`createItemsFromCandidates` first drops a second candidate for the same channel and timestamp (the first detector wins, and mentions come first), then groups by channel and thread.

- **A thread is one conversation.** Its item carries the thread's latest message. A new message folds into the pending item and overwrites its text (`UpdateInboxItemSnippet`).
- **A channel group** (`thread_ts = ''`: plain channel messages, direct messages, reaction requests) is many unrelated messages, so its item keeps a list. A new message folds into the pending item of any age through `AppendInboxMentions`.
- Both folds stamp `mentioned_at`. The check for a closing message is done for each message of a channel group.
- `FindPendingInboxByThread` returns a read error and never reads it as "none" (INBOX-09).

### The list of a channel item

- `mentions`: JSON `[{ts,sender,trigger,text,permalink}]`, oldest first, the 20 newest, text cut to 300 characters (`db.PackInboxMentions`). `mentions_earlier` counts those that fell off.
- A row with no list, or a malformed one (logged), is seeded from its own message.
- A fold skips a timestamp already in the list, and a message older than the oldest kept once some fell off. Only when the list grows does it write `mentioned_at`, unread, and the top-level text of the newest message.
- The detectors also skip a timestamp that any item's `mentions` lists, or one at or before the oldest kept entry once some fell off (`notListedInMentions`). Only items written at or after the message's post time minus one hour are looked at. Malformed JSON reads as empty.
- `watchtower inbox backfill-mentions` (`backfillAccountMentions`) only creates items, with `'[]'`.

## Who reads the items

- **The Inbox's Messages filter and its badge** (`InboxQueries.fetchOpenMessages`, `unreadOpenMessageCount`): open actionable items that no rule folds, the raised ones first, then newest `MAX(created_at, mentioned_at)`, at most 200. Both use Home's clause (`HomeFeedQueries.openMessageClause`) without Home's 72-hour window, over the same rows, so the badge never counts a message the list does not show.
- **Catch-Up** gathers and acknowledges by `MAX(created_at, mentioned_at)` (CATCHUP-01).
- **The daily briefing** lists each message of an accumulated item once, each sender as `Name (id)`.
- **Meeting prep**, **custom tracks** and the **Slack reaction sync** read them as material.

An accumulated item is shown the same way in Go and Swift, so change both: the count (`db.InboxMentionCountLabel`, `InboxItem.mentionCountTitle`), the senders, "Ann, Bob" or "N people" (`InboxMentionSenders`, `mentionSendersLabel`), and the lines, one `Name: text` a message (`InboxMentionLines`, `InboxItem.mentionList`).

## Who writes an item

- The detectors and auto-resolve, in the daemon's phase.
- The owner: opening a card stamps `read_at` when it is empty, and **Done**, **Hide** and **Snooze** set the status. On the Mac and the phone both go through the tower's `inbox.act` (`internal/inboxfeed/act.go`), which refuses a press on an item already closed another way. `watchtower inbox resolve|dismiss|snooze` do the same from a terminal.
- Catch-Up's **I'm caught up** (`read_at`).

## Left in the database on purpose

`situations` and `situation_signals` are read-only history: nothing adds to them. `watchtower profile style-sample` generates `workspace.style_profile`, which meeting follow-ups use.
