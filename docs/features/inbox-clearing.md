# The one-time clearing of the Inbox

On the first start of a version with the owner's Inbox rules the daemon clears the old Inbox once, folders included. Targets, chats, automations and synced messages stay. Contract: INBOX-11 in [inbox-pulse.md](../inventory/inbox-pulse.md).

Specs: `docs/superpowers/specs/2026-12-27-quiet-start-design.md` §1.7, `docs/superpowers/specs/2026-12-31-fresh-start-design.md`. Mockup: `docs/design/mockups/quiet-start-fresh-start/`.

## The moment T

T is the moment of the clearing, 0 when there was none. It is read in one place, `db.FreshStartMoment` (`freshstart.Load` for the detectors, the brief's gate and the feed's older rows; a finishing automation run asks it directly). It is `inbox_setup.fresh_start_at`, or the marker's moment while that is 0. At T = 0 nothing is ever old.

## The run

- `freshstart.Run` (`internal/freshstart`) is one transaction of at most 4 seconds, run by `Daemon.FreshStart` (`internal/daemon/fresh_start.go`): the step of a new hold of the writer lease, one try per process, never on the always-on host.
- A failure stores its reason in `inbox_setup.fresh_start_error` and the next daemon start tries again. A lease lost inside is no try: that gate check answers "not held" (`leaseHeldStep`'s `owed`), and the next one clears before anything gated runs.
- Only `freshstart.Reason(err)` may be logged or shown: the error itself can quote the owner's data.
- **The marker** is the clearing's first row in `inbox_fresh_seen`: `('google', 0, 'cleared', 'inbox')`, T in `version` (`db.MarkFreshStartTx`). The setup row reaches the always-on host in the settings record, the deletions and what is remembered go in the journal, so a host that takes over with the journal alone knows T from the marker (`TestAOH_ClearedBetweenSettingsAndJournal`). Its account is 0: no removal of an account takes it. The feed's `setup.fresh_start_at` stays the setup row's own value: it is the notice's, not a comparison.
- **Reset AI data** (`db.WipeLLMData`) also deletes the remembered dates of the briefs, so that the brief is made again: at once after its hour, before it at its hour. The marker and the other rows stay, so the Inbox it empties does not bring back what was stored before T.

## What was there before T stays out

Every source detector and `BackfillMentions` ask `internal/freshstart` about a record that would otherwise become an item. It is a second condition next to the watermark, never instead of it.

- **Mail, events, issues and comments:** `Snapshot.Seen`, one primary-key read of `inbox_fresh_seen`. A mail or a comment is seen for good, an issue until its `updated_at` changes, an event until its `EventVersion` changes (start, end, status, whether the owner is invited) or its time moves after T (`MovedSince`). A Google event is looked up under every connected Google account and under 0.
- **Slack:** `Snapshot.MessageSeen` compares `messages.synced_at` with T. A `synced_at` equal to the post time says that the storing time is not known (a message older than the sync's 24 h lookback, a first sync, loaded history); such a message is not taken for old and may come back once. Reactions are not checked.
- **In doubt a record arrives:** one that comes back is seen, one that is lost is not. The second of T counts as new.
- `Load` runs after the detector's own read. When T or a row cannot be read the pass fails and the watermark stays (INBOX-09).
- Search and history pages both get `synced_at` inside their write transaction, after the write lock is taken (`upsertSearchPage`, `upsertMessagePage`), and T is taken under the same lock. So a page a sync writes after the clearing is new whatever moment it was fetched, whichever process on this Mac syncs or clears.

## What else knows about the clearing

- **Automation runs** that started before T commit without their Inbox cards: [automations-runs.md](automations-runs.md).
- **The Morning brief** is not made twice on the day of the clearing: [built-in-automations-recipes.md](built-in-automations-recipes.md). A cleared install is not a new one: [first-run.md](first-run.md).
- **History loading** adds no mentions from before T: [history-backfill.md](history-backfill.md).
- **A wiped account** takes its remembered rows with it: [revoke-purge-inbox.md](revoke-purge-inbox.md).

## "Older" tracks and ideas

`LegacyItem.older` (omitted when false). Tracks, ideas and decisions are not deleted; one with nothing new since T is older. Go decides; before a clearing and on a new install no row is. This is not the 7-day Older fold of the waiting group ([inbox-core.md](inbox-core.md)).

- **News** of a track Watchtower found is its last update or event; of an idea or decision its last update. Of a custom watch it is the latest of its creation, its newest event and the newest `created_at` among its `related_digest_ids`, because each scan moves `updated_at` and content folded into a watch writes no event (`TestFeed_OlderTracksAndIdeas`, `TestFeed_FoldedDigestIsNews`). News in the second of T is new, and so is a time that cannot be read. After a clearing a custom watch's `stamp` is that news time too, so an empty scan moves neither the row nor the card.
- An older row is never `unread`, a track's has no "N new", and "N unread", "N to judge" and the root's `count` leave it out. Its verbs work as for any other. A stopped track is never older.
- A card with only older rows (stopped tracks aside) stays listed, in `earlier` whatever its `stamp` (`TestFeed_OnlyOlderRowsIsEarlier`).
- The Mac draws "Older · N" last and closed; opening a link to an older row opens the group, and leaving the card closes it. On the iPhone it is the card's last section, always open (`inboxlegacy.OlderTitle`).
- Day plans are never older: today's stays on its card and past ones in History (`TestFeed_DayPlansStayAfterT`).
- **Limits.** A digest from before T folded into a watch after it is not news; an old digest that is made again gets a new `created_at` and lifts its watch out of Older.

## The line about the clearing

`InboxFreshStartNotice.line(setup:closedAt:)` (`WatchtowerInterface`) is the one table of its words. Each app keeps its own `closedAt`, the `fresh_start_at` it was closed for, so another clearing shows again.

- **Mac:** in the setup screen and, until it is closed, as a bar above the list (`InboxFreshStartLine`).
- **iPhone:** on top of its Inbox while there is one to show. `closedAt` is per hub; a Mac and its always-on hub share it, their Inbox is one.

## Limits

- A pass in another process (`watchtower inbox` by hand) that loaded T just before the clearing can still add an old item after it.
- The Slack and comment check looks at when the row was first stored, so the owner's name added by an edit after T to a message or comment stored before T makes no item.
- **With an always-on host that syncs Slack itself** (`watchtower aoh signin` offers no Slack, so the ordinary setup cannot make one):
  - A message `journal.Apply` writes keeps the `synced_at` of the host that stored it. A normal hand-back applies the known tail before the Mac holds the lease, so before the clearing. After an expired lease, a tail that reaches the relay later can bring a message stored before T, which is taken for old and missed if that host had made no Inbox item of it yet (`TestAOH_LateTailAfterFreshStart`). Mail is looked up by id and not affected.
  - When the Mac clears and goes away before the clearing ships, the host goes on with the old Inbox. A Slack message it joins to an old card is not shown after the hand-back, unless it was stored in the last half hour before the host's pass (`TestAOH_MessageInAnOldCardAfterFreshStart`).
- The journal ships the marker, then what is remembered, then the deletions (`TestFreshStart_SeenBeforeDeletesInEveryBatch`), so a host with any part of them knows T. The one exception is the deletion of a card with a change that had not shipped yet: it takes that change's earlier place and can leave before the marker. A host that takes over with only part of the clearing's batches can then lack the memory of that card's record, or T itself.
- **A host that does not know `inbox_fresh_seen`** applies the deletions and drops those rows, and it may take the lease, because `journal.Format` is the same. Then a second brief of the day and old invites can come back; nothing is lost. Updating the host after the clearing does not bring the dropped rows back. So the order of updates is the always-on host first, then the Mac.
