# Quiet start — spec

**Design (approved, ask #3265):** [design.md](../../design/mockups/quiet-start/design.md)
**Mockups:** [index.html](../../design/mockups/quiet-start/index.html), screens 1–14. Screens 9–12 were drawn with this spec and are approved together with it; screen 13 comes from the plan's review and is approved with the plan; screen 14 comes from the brainstorm on part 3 (D10–D12) and is approved with this spec's revision (ask #1570)
**Umbrella branch:** `feature/quiet-start`. Every task merges there; one PR goes from it to `main`.

A new user should see only what is theirs. The Inbox asks what matters, turns the answer into rules the owner can read, and shows the rest as folded. Modules nobody has set up look the same everywhere. A target is created as written. Help is one press away.

This file says what to build and how it fails. The plan splits it into tasks. Someone on another computer must be able to work from this file, the design and the plan alone.

## Decisions

| # | Decision | Source |
|---|---|---|
| D1 | Before setup the Inbox shows one big field and up to three guesses with "is this important?" | ask #3261 |
| D2 | Enter in a new target only creates it. AI is behind a separate Brainstorm button, which asks questions first | ask #3261 |
| D3 | Every module that is not set up only marks its presence, with **Try** and **Remove** | ask #3261 |
| D4 | There is no user-facing "erase" command. The release clears the Inbox once and offers to start afresh | ask #3261 |
| D5 | Everything in the Inbox is deleted. No archive, no undo | ask #3264 |
| D6 | Onboarding goals start unchosen. This reverses ask #756 | ask #3264 |
| D7 | `TGT-BRIEF-02` changes: the assistant gets the brief on Brainstorm, not on Enter | ask #3264 |
| D8 | The lists of what is deleted and kept, open approvals and agent questions kept, and the one-time exception to `FOLDER-01` | ask #3265 |
| D9 | This session writes documents only. The work is an umbrella built on several computers | ask #3261 |
| D10 | After Create in Targets the new target opens on the right. Brainstorm stands in its Details, beside the Intent, for as long as the target is open | asks #1547, #1556 |
| D11 | The sheet has only button names and keys; explanations are tooltips | ask #1561 |
| D12 | Brainstorm on a target that already has a conversation opens a new chat tab | ask #1563 |
| D13 | Create itself calls no AI. The page that opens after it prepares its Next step as every target's page does | ask #1598 |
| D14 | A brainstorm whose text got no reply (no provider, a failed run) stays in the chat as a message with Retry. Brainstorm pressed again with the same text retries it in the same tab | ask #1598 |
| D15 | A Slack thread follows the same rule as a channel: it is folded only when the rule fits every message that reached its item, and `top` needs one | ask #1600 |
| D16 | Wiping an account's data also cleans the Inbox rules: its people and channels leave them | ask #1588 |
| D17 | In a brainstorm the app writes the proposed text into the chat's reply, above its card. It is read before Approve and stays in the conversation; the card itself still does not survive a restart | ask #1609 |
| D18 | A brainstorm ends when the owner accepts the target's proposed text, or presses End Brainstorm. Another accepted card, such as a due date, does not end it | ask #1612 |

Choices made while writing this spec (the builder's part of the design, or a reading of it):

| # | Choice | Why |
|---|---|---|
| C1 | "Older than the deletion" means **already stored in Watchtower at that moment**, not "posted before it" | A message posted while the Mac was asleep and synced after the update has never been shown. Dropping it would lose it silently, which `INBOX-09` exists to prevent |
| C2 | The deletion is a step at daemon start, not a database migration | A failing migration stops the app from opening. The design wants the old Inbox to stay and the next launch to retry |
| C3 | The rule result is stored on the item, computed in Go in the same transaction that writes the item or the rules | Home, the badge, the feed and the "Waiting for me" automation read items with their own SQL. One column gives all of them the same answer |
| C4 | The short brief is a view over today's brief, not a new prompt version | The brief already carries links, due dates and reasons. No new cost and no prompt evaluation |
| C5 | Old `briefings` rows are deleted, not only hidden | The design lists old briefs as deleted. Their history is then gone everywhere: Home, the iPhone, the chat's tools. Today's brief is then written again on its schedule: one extra model call, once |
| C6 | **Remove** also turns the module's switch off when it was on and only lacked a source | Otherwise connecting that source later would start a module nobody can see. **Bring Back** does not turn it on again; Try does |
| C7 | The Inbox watermark is not moved. What was stored at the deletion is remembered row by row where a time cannot tell old from new | Jira, Linear and calendar are scanned by the source's own dates, and mail and calendar sync rewrite `synced_at`. Moving the watermark would lose a ticket updated before the deletion and synced after it |
| C8 | Channel statistics lose the open targets made from old Inbox items | The count finds the channel through the deleted item. Keeping it needs a new column on `targets` for one number; the targets themselves are not touched |
| C9 | Tracks may miss an item deleted before their next scan | Tracks read Inbox items on their own schedule, and what they had not read by `T` is gone, so such an event may be absent from its track. The message, ticket or mail itself stays. Running a tracks scan first would put an AI call before the deletion |
| C10 | An attempt that gave nothing does not make a module used: an empty recap or day plan, a succeeded run with nothing made, Memory's first entity pages (2.2) | The mark is for good and takes Try and Remove away. Someone whose module is off or lacks a source, and who never got anything from it, sees Try and Remove again |
| C11 | Create from a digest stays in the digest and shows "Target created" with **Open** | The owner is reading it. Without the line nothing on that screen says the target was made |
| C12 | Brainstorm always goes to the new target's chat, also from a digest or Add sub-target | Its first question waits for an answer there. A chat started out of sight looks as if nothing happened |
| C13 | A brainstorm's tab is named "Brainstorm", the next one of the same target "Brainstorm 2" and so on | The owner sees which chat asks for Approve, and two brainstorms can be told apart |
| C14 | A text proposed in a brainstorm is not written over an Intent that changed meanwhile: Approve fails with the reason, and the text has to be proposed again | The owner may write the Intent by hand while the card waits; losing those words silently is worse than one more reply |

## Part 1. Inbox

### 1.1 Data

One SQL migration, the next free number (`00274` when this was written), with `schema.sql`, `TestAllTablesExist` and both generated snapshots.

**`inbox_rules`**

| Column | Meaning |
|---|---|
| `rule_key` TEXT PRIMARY KEY | random id; never reused |
| `action` | `top` or `fold` |
| `senders`, `channels`, `projects`, `kinds` | JSON arrays; `[]` = any |
| `label` | the line the owner reads |
| `origin` | `words` or `guess` |
| `position`, `created_at` | order and age |

`kinds` holds `mention`, `dm`, `thread_reply`, `reaction`, `assigned`, `comment`, `email`. A rule with all four arrays empty is refused. At most 20 rules: the draft is told so, and if the list is longer Looks Right is disabled with "Up to 20 rules. Remove 2 to go on". Nothing is dropped silently.

**`inbox_setup`**, one row (`id = 1`)

| Column | Meaning |
|---|---|
| `state` | `new`, `rules` or `skipped` |
| `words` | what the owner wrote |
| `revision` | compare-and-set, as in `inbox_folder_state` |
| `fresh_start` | `none`, `pending` or `done` |
| `fresh_start_at` | the moment of deletion, Unix seconds; 0 = never |
| `fresh_start_error`, `updated_at` | last failure; last write |

The migration inserts the row with `state = 'new'`. `fresh_start` is `pending` when the database already holds an `inbox_items` or `briefings` row, an `automation_outputs` row of kind `inbox`, or an owner folder, else `none`. A new install therefore never sees the "starts fresh" line. A restored backup from an older version is `pending` again, which is right: it holds an old Inbox.

**`inbox_items`** gets `rule_action` TEXT (`''`, `top`, `fold`) and `rule_key` TEXT, both default `''`, and `unlisted_messages` TEXT, default `''`. `mentions` lists the 20 newest messages of a channel item and nothing for a thread item, which shows only the thread's last message. `unlisted_messages` keeps what matching needs about the others: a JSON array of `{"sender", "kind"}`, each pair once, for every message that reached the item and is not in `mentions`. So a thread item has a pair for each of its messages, and a channel item for those that fell off its list. It holds no text and nothing on screen reads it. `''` means the item was written before the update. New items start with `[]` or their pairs. A pair with both values empty stands for messages nobody knows any more. It gets there when an item from before the update takes its first new message or is merged with another, and when a list that cannot be read is made again. It is never taken out, so such an item never looks complete, and the senders that are known stay beside it.

**`inbox_fresh_seen`**: what was already stored at the fresh start (1.7). `source` (the account's kind: `google`, `imap`, `calendar`, `jira`, `linear`), `account_id`, `kind` (`mail`, `event`, `issue`, `comment`), `ref` (the record's own id or key), `version`; the primary key is the first four. A Google event takes `google` and the account of its calendar. A CalDAV or ICS event takes `calendar` and the id inside its `calendar_id` (`caldav:<id>`, `ics:<id>`), because `calendar_calendars.account_id` is NULL for those. A calendar that names no account gets 0; the event id alone is unique, so the check still works. Empty on a new install.

**`track_events`** gets `source_permalink` TEXT, default `''` (1.7, Links).

**`chat_conversations`** gets `brainstorm` TEXT, default `''`, one of `''`, `open`, `accepted` (part 3). Only the Mac changes it, through the command `chat.set_brainstorm`, which refuses any other caller, because Go alone writes the chat tables; Go also reads it before a trusted write tool runs. The plan's Task 16 lists what changes it.

**`module_state`** (part 2): `module_id` TEXT PRIMARY KEY, `set_up_at`, `removed_at`, both nullable.

**Always-on host.** `inbox_rules` and `inbox_setup` are class `Config`: the Mac writes, the host receives. Rule arrays carry namespaced Slack ids, so they need the account mapping `inbox_learned_rules.scope_key` has. The sender ids inside `inbox_items.mentions` and `unlisted_messages` get the account mapping `waiting_user_ids` has; without it a rule that names a person would not match on the other host. `module_state` is `HostLocal`. `inbox_fresh_seen` is class `Journal`, like the `inbox_items` it stands in for, with its account mapped by `source` and a CalDAV or ICS event id in `ref` mapped by the `@calendar_id` remap, as in `calendar_events`: the host must know what is old when it runs the detectors. When an account's data is wiped (`docs/features/revoke-purge.md`), its rows here go too; `DeleteCalendarAccount` and `DeleteEmailAccount` delete theirs in the same transaction.

**The rules when an account's data is wiped.** `inbox_rules` has no account column, so its lists are edited. In one transaction, before the account's inbox items are deleted:

- The account's ids leave `senders` and `channels`: `<id>:…` for Slack, `gmail:<id>:…` for Google, `imap:<id>:…` for a mail account.
- When a Google or mail account is wiped, a mail address leaves `senders` unless another mail account holds a message from it. Someone who also writes to another connected mailbox stays. The wiped account's own messages are not asked, so the answer is the same before, during and after they are deleted, also when the wipe is interrupted and goes on later. An address that no mailbox knows any more goes too. This is read just before the transaction, to keep it short.
- Project keys stay: a key is not a person or a channel, and with its tickets gone such a rule matches nothing.
- A rule whose list became empty is deleted, because an empty list means "any" and the rule would match everybody. A list that was already empty changes nothing.
- A rule that lost something and is still there gets a new `label`, made by Go from what is left ("Mentions from Colleague B in #release"), because the old text may still hold a removed name. The owner's `words` are the owner's own text and stay.
- `revision` goes up at every wipe, also when no rule changed: a setup screen opened before may show the account's people in rules not saved yet, and its save is then refused. The step runs once more after the account's data is deleted, for a screen opened and saved in between: it takes out ids and addresses alike. A screen refused this way keeps the owner's words; the list not saved yet is made again with Set Up Inbox. When a rule changed, every open item is matched again. `state` stays: with no rules left the Inbox shows everything and setup does not open again.
- A list that is not valid JSON is left as it is and the wipe goes on. Such a rule matches nothing (1.2).

A wipe that fails here rolls back this step and is tried again like any other step of it; a second run changes no rule.

### 1.2 How a rule matches

A pure Go function in a new package `internal/inboxrules`: `Match(rules, item) (action, ruleKey)`.

- All non-empty arrays must match; inside an array any value is enough.
- `projects` compares the source (Jira or Linear) and the key's prefix. Jira and Linear items carry no sender, so a rule naming only a person never matches them.
- One Slack channel item can hold messages of several people. `top` matches when **any** of its messages matches. `fold` matches only when **all** of them match, so nobody's message is folded because of a neighbour's. A deleted message no longer counts, unless every message is deleted: then the item keeps matching as before. Messages that fell off its list count through `unlisted_messages`, so a busy channel is folded like a quiet one. They are not known only in an item from before the update, or when a stored list cannot be read. Then a `fold` rule that names people or kinds leaves the item visible, and `top` still works by the messages that are known.
- A Slack thread item works the same way, over `unlisted_messages`. If Boris mentions the owner in a thread and Anna, whom a rule folds, answers there, the thread stays visible; if Boris is `top`, it stays at the top. A noisy thread is therefore visible until the owner closes it. After that a new reply starts a new item, which is matched by itself.
- A message that was deleted after it left the list, or in a thread, still counts, because the pairs do not say which message they came from. This can only leave an item visible, or at the top, longer than needed.
- A rule one of whose lists cannot be read matches nothing. An unreadable list is never taken as an empty one, which would mean "any".
- `fold` matches a direct message only when the rule names its sender.
- `top` beats `fold`. Among equals the lower `position` gives the `rule_key`.
- Only the triggers in `db.InboxFeedTriggers` are matched. Approvals, `agent_actions` reminders and agent questions are not inbox items and never reach the function. `target_due` rows are inbox items, but they are not in that list and the feed does not draw them, so no rule touches them.

### 1.3 Who writes the result

| Writer | When | Transaction |
|---|---|---|
| `CreateInboxItem` and the merge of a new message into a channel or thread item | a detector or `backfill-mentions` stores something | reads the rules and writes the result in the item's own transaction |
| Merging two items of one thread | the detectors' clean-up of duplicates closes the older one | the item that stays takes over the other's `unlisted_messages` and is matched again, in the same transaction |
| Deleting a Slack message at its source | a message listed in a channel item is deleted | matches the item again in the same transaction |
| Saving the rules | Looks Right, Remove in Learned Rules | writes the rules, `state`, `revision` and re-matches every open item in one transaction |
| Wiping an account's data | some rule named its people or channels (1.1) | cleans the rules and re-matches every open item in one transaction |
| Daemon start, and the end of a host handback | self-repair, and items the host wrote under older rules | re-matches every open item in one transaction |
| The always-on host, while it holds the lease | the rules it has are not the ones it matched with last | re-matches every open item in one transaction; the changed items reach the Mac as usual |

An open item is one that is pending or snoozed, and not archived. A closed item cannot be reopened today, so nothing matches it again. Matching again changes only `rule_action` and `rule_key`: the item does not become unread or newer, and its 14 days before archiving do not start over.

These transactions stay short (`docs/features/db-lock-metrics.md`). A detector reads at most 20 short rules and one item. A full re-match reads the open items once, computes in memory and writes only the rows whose result changed. A benchmark over 5,000 open items shows the hold, and it must stay under the 200 ms at which the lock log counts a transaction as slow; if it does not, the task stops and the design of the re-match goes back to the owner.

A rule that waits on the host for an account it is not signed in to is not there, or is there in its earlier version (`docs/features/always-on-hub.md`). Items it would fold may then be visible until the handback ends and the Mac matches them again.

Write transactions start `BEGIN IMMEDIATE`, so they run one after another. If a detector commits first, the save re-matches its item. If the save commits first, the detector reads the new rules. Either way the last state follows the current rules.

Two windows saving at once: the save carries the `revision` it was shown. The second is refused, writes nothing, and reloads the current list with the owner's words kept in the field.

### 1.4 What reads the result

- **Feed.** `inboxfeed.Build` gives folded items a new group `folded`, after Today and Earlier. Each row carries the rule's label. The feed gains optional fields: `setup {state, fresh_start, fresh_start_at, fresh_start_error, waiting}` and `folded` (the count). It carries the newest 200 folded rows; the Mac's **Show 200 More** asks for more, so every one can be opened. The phone shows 200 and says how many more are on the Mac.
- **Order.** In Waiting for you: approvals, reminders, `top` items, the rest.
- **"Waiting for me".** `OpenInboxItems` leaves out folded items in SQL, before its limit of 200, and puts `top` first. `WaitingFingerprint` reads through the same function, so a new folded item starts no run and therefore no notification. A card written before a rule changed hides its folded rows when the feed is built.
- **Counts.** The folder counts, the Mac badge (Go's count) and Home's Waiting for you leave folded items out. Home's Swift query and its Go twin get the same clause, pinned by `open_items.json`.
- **Unchanged readers.** Catch-Up, tracks and channel statistics still see every item. `list_inbox` returns folded items too, marked `folded`.

Answering, closing or snoozing works on a folded item as on any other. Nothing deletes it.

### 1.5 Screens 1 and 2

While `state = 'new'` the Inbox shows, top to bottom: open approvals (`APPROVAL-01`), the line about the clearing, the field, the guesses, **Set Up Inbox**, and **Just show what waits for me**. The last one carries the number of items already waiting, so the screen does not hide them silently. Detectors, the badge and notifications work as before during this time.

**The line about the clearing** is shown in every state, above the field or at the top of the list. The clearing can wait for the host or fail, and the owner may set up the Inbox meanwhile; it must not then empty silently. While `pending`: "Watchtower will clear the old Inbox once, with its folders. Your words and rules stay. A folder you make before that is deleted too.", with the last failure's reason when there is one. When `done`: the "starts fresh" line of screen 8, until the owner sets up, skips or closes it. The iPhone shows the same line and closes it for itself (screen 13). The clearing keeps `inbox_rules` and the setup's state, words and revision.

**Guesses.** A tower read, `inbox.setup.get`, counts the last 14 days in SQL:

| Guess | Counted | Shown from |
|---|---|---|
| Person | messages of theirs the owner answered | 5 |
| Channel | mentions of the owner | 3 |
| Project | open tickets assigned to the owner | 2 |

One per type, the largest; a tie goes to the most recent. People with a bot account and the owner are left out. **Not really** drops the guess from this setup only.

**The model call.** A CLI command, `watchtower inbox setup draft --json`, like `watchman goal draft`: the cheap tier, one call, 90 seconds, prints JSON, writes nothing. The words come on standard input, never in the arguments (`CHAT-04`). The prompt gets the words, the guesses marked Important, and a numbered list of names: up to 50 people, 50 channels and 30 projects, the most active first. The model answers with numbers from that list, so it cannot invent an id. An answer with an unknown number, a wrong action or a broken shape loses that line, and the line is shown as "can't be a rule".

The answer is a list of rules (`action`, numbers, `kinds`, `label`) and a list of wishes that cannot be a rule, each in the owner's words.

The command is the owner's gesture: it runs without background consent (`BGAI-02`) and is refused under an agent. It is classified for On This Mac Only (`LOCAL-02`): when a source whose names are in the list is ticked, it goes to the local model or stops with that reason.

**Screen 2** shows each rule with **Remove**, the impossible wishes, **Looks Right** and **Edit My Words**. Looks Right calls the tower command `inbox.setup.save` (Mac only) with the rules and the revision. With no rules left it still saves, as `rules`.

**Just show what waits for me** saves `skipped` and touches no rules.

**Tune** gets a row "What matters to you" (screen 10). Edit opens screen 2 with the saved words and rules. A new draft replaces the shown list only; the saved one changes at Looks Right.

**Learned Rules** gets a section "Inbox" (screen 11) listing `inbox_rules`, each with its trash button. The present sections keep their data and their effect.

| Failure | What the owner sees | State |
|---|---|---|
| No provider, no network, timeout, unreadable answer | screen 9: the words stay, the reason under the field, **Try Again**, **Save My Guesses** when at least one is Important | nothing written |
| The app quits during the call | screen 1 again; the words are kept as a draft on this Mac | nothing written; the CLI process ends with the app |
| The save fails | screen 2 stays with the reason and Try Again | rolled back |
| No synced data yet | only the field | — |

### 1.6 From any chat

The chat rules on every chat surface teach one more link: `watchtower-nav://inbox-setup?words=…`. It is drawn as a button **Set Up Inbox**. It opens screen 1 with the words in the field, or, when the Inbox is set up, "What matters to you" with the current rules and the words. It sends nothing and saves nothing.

`NavLink` accepts the `words` parameter for this destination only: percent-decoded, control characters removed, at most 1,000 characters. Any other unknown screen or parameter is still rejected. Text from synced messages could make the model offer such a button; the owner sees the words before anything happens, and Looks Right is still needed. On the iPhone the button is drawn as the line "Set up the Inbox on your Mac".

### 1.7 The fresh start after the update

**When.** At daemon start, before `wireBuiltins`, so before any automation, detector or built-in upgrade. It runs only when `fresh_start = 'pending'` and this Mac holds the write lease (`AOH-01`). If the always-on host holds it, the step waits and runs when the handback is finished. The host never runs it.

**What, in one transaction:**

1. Take the moment `T` = now, inside the transaction.
2. Remember what is stored: one `INSERT … SELECT` per source into `inbox_fresh_seen`. Calendar events are read and written by Go code in the same transaction, because one function, `freshstart.EventVersion`, makes the version here and in the detector.
3. Copy the message link of every deleted item into the `track_events` rows that name it.
4. Delete all `inbox_items` (their `situation_signals` go with them).
5. Delete all `automation_outputs` of kind `inbox`, done and dismissed ones included, and all `briefings`. Outputs of kind `report` and `briefing` are not Inbox cards and stay.
6. Delete `inbox_folder_routes`, then owner folders, children before parents. Root and Needs approval stay. Raise the folder revision.
7. Set `fresh_start = 'done'`, `fresh_start_at = T`, `fresh_start_error = ''`.

`inbox_last_processed_ts` is **not** touched. A window left behind by a failed detector pass stays open, as `INBOX-09` requires.

Nothing else is touched: not targets, chats, asks, `agent_actions`, reminders, day plans, tracks, ideas, automations, learned rules or synced data. `day_plans.briefing_id` becomes NULL by its foreign key. Built-in routes to a non-root folder are not planted again, because the folder they named is gone; the automation posts to the main Inbox.

**On screen.** The old Inbox stays until the commit; then the feed reloads by itself. Approvals stay throughout: with their living cards gone, the feed draws the native card.

**Old things must not come back:**

| Source | Rule |
|---|---|
| Slack | besides the watermark, a message must be first stored after `T`. Its `synced_at` is the first storing and is never rewritten. The second of `T` itself counts as before. A message whose row was removed with its account and fetched again counts as new, but only if it is dated after the watermark: Slack rows are not remembered one by one |
| `backfill-mentions` | skips messages stored at or before `T` and says how many |
| Gmail, IMAP | a message in `inbox_fresh_seen` is skipped for good. `synced_at` is rewritten when a mail is fetched again, so it cannot be the test. `version` is empty: a mail does not change |
| Calendar | an event in `inbox_fresh_seen` is skipped while its `version` is the same. The version is made from what the event says: start, end, status, and whether the owner is among the attendees. Start and end are compared as moments, an all-day event by its dates. So a moved, a cancelled and a newly addressed event arrive, and an edited title or an answer does not bring an old invitation back. `updated_at` and `time_changed_at` are not used: the first can change on every ICS export, the second is lost when an event is stored again. If the owner's email is not known at `T`, that part is written as unknown and matches anything |
| Jira, Linear issues | the same with `version` = `updated_at`. A ticket updated before `T` but synced after it is not in the table, or has another version, so it arrives |
| Jira, Linear comments | a comment in `inbox_fresh_seen` is skipped for good; `version` is empty. The detectors pick comments by creation time, so editing an old comment makes no item today either |
| Automation runs that started before `T` | their Inbox cards are dropped at commit; the run ends normally and its journal says why |
| Day plans, tracks, ideas | the feed does not draw those last changed at or before `T`; their own screens do |

All detectors ask one function, `freshstart.Seen`, so the check exists once. It is a second condition next to the watermark, never instead of it. The rows are written once and never cleaned up, except with their account: a mail or an event can leave the database and be fetched again (an ICS feed that was short for one sync), and it must still count as old. The cost is one short row per stored record.

Messages stored but not yet turned into items at `T` are not shown either. That is the price of C1. Tracks read new Inbox items on their own schedule, so an item deleted before their next scan is not read by them (C9).

**Races.** The Desktop, the CLI and a run in another process can write at the same time. Whatever commits before the deletion is deleted. Whatever commits after it is kept, except a card from a run that started before `T`. Pressing a button on a card that is gone answers "no longer in the Inbox". An older Desktop or CLI cannot write: the schema is newer than it knows.

| Failure | Result |
|---|---|
| Any statement fails, or the disk is full | rolled back; the old Inbox stays; the error is written in its own transaction and to the log, and the Inbox shows it (1.5); the next daemon start tries again |
| The Mac loses power midway | SQLite rolls back; still `pending`; the next start tries again |
| Power is lost after the commit | `done`; never runs again |
| The error itself cannot be written | log only; still `pending` |
| The daemon does not start | the old Inbox stays until it does |

**Links.** A target made from an Inbox item keeps its text and its link to the original message. An old track event keeps its Slack link: the reader takes the item's link, and `source_permalink` when the item is gone. An open approval that names an Inbox item can still be approved, edited and dismissed. Agent actions work on their own rows. A due-date notice (`target_due`) already delivered is deleted and not sent again; the target and its date stay. Open targets made from old items no longer count in their channel's statistics (C8).

### 1.8 iPhone

The phone draws the same feed: folded group, short brief, approvals. While `setup.state = 'new'` it shows the line from screen 8 below what waits. The line about the clearing (1.5) stands on top in every state. An older phone app ignores the new fields and shows the old layout. Cards deleted on the Mac disappear from the phone with the next slice, as today.

## Part 2. Modules

### 2.1 One table, one component

`TabEmptyState` grows into a module table with one row per module: id, name, one sentence, what it needs, the setup step, the tab. `ModuleNotSetUpView` draws a row in two sizes, compact and full tab.

Modules: Workbench, Watchman, Meetings, Catch Up, Digests, People, Memory, Statistics, Tracks, Morning brief, Idea finder, Track my threads. Inbox, Home, Targets, Connections and Automations have no row and cannot be removed. Chats, Usage, MCP Server, Notifications and Learn are not modules: nothing about them waits for setup.

### 2.2 When a module is "not set up"

Not set up = `set_up_at` is NULL **and** (its switch is off, or it needs a source, a folder or a confirmation).

- The migration sets `set_up_at` for every module that already has output, with one `INSERT … SELECT` per module. It runs before the fresh start deletes briefs and cards, so clearing the Inbox cannot make a used module look new.
- Output is a real result, not a trace of an attempt: a recap counts when it is `ready` and has at least one topic, decision, meeting or "needs you" line (a period with nothing in it also ends `ready`); a people card when it is `active` (not the `insufficient_data` placeholder). Memory counts by anything but an entity page, because pages for people and channels are made before any reading; Digests by a digest with a summary or a mail or tracker digest with topics; Tracks by any track, the owner's own included. Morning brief counts by a brief or a day plan with at least one item the plan itself proposed (not the owner's own, and not a meeting copied from the calendar), Idea finder by an idea it found (`source = 'mined'`, not one the owner saved from a chat), Track my threads by a track it started (`origin = 'auto'`, not the owner's own), and each of the three also by a card it wrote. A run that succeeded and made nothing does not count. Synced messages count for Statistics and calendar events for Meetings, opened or not: while the source is connected, neither is "not set up" anyway.
- After that the Desktop sets it the first time readiness finds output. For Workbench that is the first folder, for Watchman the first workbench handed to it.
- Once set it never goes back. An empty but used module shows its ordinary empty state.
- Until readiness is known, nothing is drawn. No flash of Try on a used module.

A module that is on, has its source, and has no output yet is "getting ready", as today.

### 2.3 Try and Remove

**Try** opens the module's setup step: its switch, the missing source in Connections, or an explanation. It never opens a macOS panel directly.

**Remove** is offered only while the module is not set up. If its switch is on, it is turned off first through the Feature Manager, with that manager's own message about dependants (`FEAT-04`). Then `removed_at` is written. A removed module is gone from Home, the sidebar and the Inbox line. If its tab was open, the app goes to Home.

It comes back from the sidebar's Hidden list and from Settings → Features, which lists every removed module with **Bring Back** (screen 12). Bringing back clears the mark only. The module comes back switched off, with Try, and Try turns it on.

The present sidebar hiding of used tabs stays in `UserDefaults`. The Hidden list shows both kinds, once each.

**Races and failures.** The Desktop is the only writer of `module_state` after the migration. Remove writes only where `set_up_at` is NULL; setting it up also clears `removed_at`. So "set up" always wins. If turning the switch off fails, nothing is marked and the reason is shown. If the app quits between the two writes, the module is off and still visible with Try.

### 2.4 Where it shows

- **Home:** at most two compact rows, in the table's order, then "N more", which carries the number and unfolds the rest in place until Home is left. Two is what fits the 15% below. The Home grid closes the gap when Watchman is absent.
- **Inbox:** one line, "Not set up: … Show", for Morning brief, Idea finder and Track my threads. It is drawn by the Mac only and is not part of the feed. It appears only after setup.
- **Tab:** the full size.

At the default window size with Inbox set up, rows and lines about modules that are not set up take at most 15% of the height of Home and of the Inbox.

### 2.5 First workbench

With no workbench, the tab, Home's Try and the empty state all lead to the full-size explanation. Only **Choose Folder…** there opens the macOS panel. Cancelling the panel returns to the explanation. With one workbench or more, adding another works as today.

### 2.6 Onboarding goals

The goals start unchosen. Continue works with none chosen and still goes through Connect. What is chosen turns on; everything else is off and shows Try. Knowledge search and attention detection stay always on. An existing install keeps its switches. Running onboarding again shows the goals as they are on now, not empty.

## Part 3. New target

**The sheet** (screen 6)

- **Create** (Enter) is the prominent button. The first non-empty line is the title; everything after it is the target's Intent. A line longer than 120 characters is cut at a word boundary and ends with "…", as today (one unbroken word is cut at 120). The whole line then opens the Intent, so no text is lost. No AI, no due date. The page that opens afterwards prepares its Next step as for any target (D13).
- **Brainstorm** (⌘Enter) creates the target the same way, then opens its chat with the brainstorm instructions.
- **Split into several…** is "Extract with AI" with a new name.
- Shift+Enter is a new line, as now. The iPhone sheet does not change.
- The sheet shows only the button names and their keys, no explanation line (D11). The explanations are tooltips: Create "Save the target as written", Brainstorm "Create the target, then answer up to three questions about it", Split into several… "Propose several targets from this text. You choose which to create". The empty field says "What needs to happen? The first line becomes the title." The old line "Enter — brief the assistant · ⌘Enter — just create" goes away.

**After Create** (screen 14)

| The sheet was opened from | Create | Brainstorm |
|---|---|---|
| Targets | the new target opens on the right, on Details, and the list scrolls to its row. If a filter or a search hides the row, the target still opens and the filter stays | the new target opens on Assistant |
| Add sub-target | the parent stays open and the new target is in its list of sub-targets, as today | goes to the new target, on Assistant |
| a digest | the digest stays and shows "Target created" with **Open** until it is closed or another target is created from it | goes to Targets, the new target, on Assistant |

**Brainstorm on the target's page** (screen 14). The button stands in Details beside the Intent heading and is there while the target is open (not done or dismissed), whether or not it has chats (D10). It saves an Intent still being typed, then sends the current title and Intent. The page switches to Assistant. If that save fails, nothing is sent, and the page stays on Details and shows the reason. While this target's brainstorm is waiting to start or its first reply is being written, the button is disabled.

**Which chat it uses** (D12). If the active chat has no messages, that one. Otherwise a new chat tab, named by C13; the other chats keep their messages, their behaviour and any reply being written. The new chat does not see the old conversations, only the target. An empty chat that is used gets the same name, unless the owner has named it. One case is not a conversation yet (D14): the active chat holds only this same brainstorm text, and no word of a reply. Brainstorm then does what Retry does there, with no new tab and no second copy. If the text has changed since, it goes to a new tab, because the old message would send the old words.

**Brainstorm instructions** are their own block, placed before the ready-answers block that must end the prompt. They say: ask at most three questions, one at a time, with ready answers where they fit; stop at "Enough, write it down"; then propose the text; never apply it; set a due date only if the owner named one. The app does not rely on the wording: in a brainstorm chat an `execute` action is shown as a proposal until the owner accepts the proposed text of this target (D18; a due date, a priority or a sub-target accepted earlier does not count), and until then a write tool the owner had trusted to run without asking waits for Approve too. If the reply marked such a change as already made, a notice under it says "1 change(s) were NOT applied — decide on their cards." The mark is kept with the chat (`chat_conversations.brainstorm`, §1.1), so a restart does not lose it. While it is on, the chat says "Brainstorm: every change waits for your Approve" with an **End Brainstorm** button, for the owner who writes the target without accepting anything; it brings the ordinary behaviour back.

**The proposed text is read before Approve** (D17). The card names only the change and its reason, and Approve replaces the whole Intent. So while the mark is on, the app itself adds the proposed text to the reply, as a quote under "Proposed text:", and stores it with the reply. It is not left to the model's wording. A text is left out only when the reply already holds exactly the same words in the same order (line breaks and spaces aside); a similar text is shown again, because Approve writes the card's one. The Intent of a proposed sub-target is shown the same way, under "Proposed text of “<its title>”:", because its card names only the title. A text for another target of the same tree stands under "Proposed text for #N:". After a restart the card is gone, as in every target chat, but the text is there: the owner asks for the proposal again, or copies the text into the Intent.

**When it ends.** A reply that began in the brainstorm is finished by its rules: its `execute` actions stay proposals even if the owner accepted the text or pressed End Brainstorm while it was being written. A write tool Watchtower already trusts looks at the mark at the moment of its call. After the accepted text the assistant is told that the brainstorm is over and to wait for the owner, not to go on by itself; from the owner's next message the chat is an ordinary one. Until that message a change in any reply waits for Approve too. If the owner ended a brainstorm that got no reply, Brainstorm pressed again opens a new tab, because the old one is an ordinary chat now.

**An Intent changed meanwhile is not overwritten.** A text proposed in a brainstorm is written only if the Intent is still the one the assistant read for that reply. Otherwise nothing is written, the card fails with "The Intent changed after this text was proposed", the chat stays a brainstorm, and the assistant is told, so it can propose again from the new Intent. Other chats keep today's behaviour.

**What the brainstorm does not hold back:** a file edit, a command or a site covered by an "Allow always" rule, given in this chat or in any other, because those rules hold for every chat; and edits inside the chat's own folder. None of them changes a target directly: a rule cannot allow Watchtower's own command. A script that an allowed command starts is outside the app's sight, in a brainstorm as in any chat. "Every change" in the chat's line means the changes of the target and what the assistant's write tools do in Watchtower.

| Failure | Result |
|---|---|
| Creating fails | the sheet stays open with the text and the reason |
| No provider | the target exists; the text stays in the chat as a message with the reason and Retry, and the chat is already a brainstorm, so Retry, or Brainstorm pressed again, goes on with it (D14) |
| The owner writes in the empty chat just before the brainstorm starts in it | that chat stays an ordinary one, and the brainstorm opens in a new tab. If that fails too, nothing is sent, the text is not put into a box, and the chat shows the reason with "Press Brainstorm again" |
| The new chat tab cannot be created | the target and its other chats stay as they were; Assistant shows the reason, and Brainstorm can be pressed again |
| The brainstorm mark cannot be written at the start | nothing is sent, and the text is not put into the chat's box: from there it would go out as an ordinary message, whose reply may change the target by itself. The target keeps the text, the chat shows the reason with "Press Brainstorm again" |
| The target is deleted while its brainstorm waits | nothing is sent |
| The app quits during a reply | the target and the partial reply stay; Retry continues |
| Brainstorm is pressed again after a send that failed | the text goes out once, and no copy of it stays in the chat's box; words the owner added there stay |
| The app quits before the first message is sent | the target stays with its full text; Brainstorm can be opened from it |
| A proposal is applied but the end of the brainstorm cannot be saved | the change stays; the chat keeps asking until the next accepted text or End Brainstorm; the assistant is told to wait, not that the brainstorm is over |
| The app cannot read the mark | the chat behaves as a brainstorm: it asks |
| The app quits while a proposal waits for Approve | the card is gone, the proposed text stays in the conversation, and the chat is still a brainstorm |
| The Intent was edited while a proposed text waited, then Approve is pressed | the edited Intent stays; the card fails with the reason |
| Two quick presses of Enter | one target; the second press is ignored while the first is being saved |

The Desktop is the only writer at creation. Afterwards the owner's edit and an accepted proposal follow the present rules for target edits.

## Part 4. Help and the short brief

### 4.1 Help

`ScreenHelpButton` in the design kit, in the top right corner of every tab's header. It opens the help chat that ⌘/ opens, with the tab's name and three ready questions from one table keyed by `SidebarDestination`. Pressing a question sends it. On Chats the "?" opens the same panel; ⌘/ there still puts the cursor in the composer.

In the Inbox it replaces the reaction "?". "Which reactions are commands?" is one of its three questions and opens the cheat sheet directly, without AI.

With no provider the panel shows the questions disabled and today's reason; the cheat sheet still opens. A chat already running keeps its reply, and the ready question waits in the box.

### 4.2 Short brief

Go computes up to three lines when it builds the feed, so the Mac and the phone match. A brief item qualifies when it is about the owner's own work and has a reason:

- an `attention` item whose source is an Inbox item, a target, a ticket or an event; its reason is the item's own;
- a `your_day` item with a target or a track and a due date; its reason is the date ("Due tomorrow").

Order: overdue or due today, then attention by priority, then the rest. Two items about one record count once. Each line has one action: **Reply** for a message that waits, **Prepare** for an event, else **Open**. An action whose record is gone is not drawn, and that item does not qualify.

Everything else is behind **What else happened**, unchanged. With no line that qualifies, the brief says "Nothing of yours is urgent today" and offers the rest. An old stored brief reads the same way.

## Contracts

| Contract | Change | Approval |
|---|---|---|
| `TGT-BRIEF-02` | brief on Brainstorm (in the sheet or on the target's page), not on Enter | asks #3264, #3265, #1556 |
| `TGT-BRIEF-01` | one clause added to axis 3: the owner's trust setting does not apply while the chat's brainstorm is open. The guards are unchanged | ask #1570 |
| `TGT-BRIEF-03` | strengthened: while a chat's brainstorm is open, an `execute` block is a pending card too, and a trusted write tool waits for Approve. Everything else in it and its guards stay | ask #1570 |
| `PURGE-02` | extended, not weakened: a wipe also cleans the Inbox rules (1.1) | ask #1588 |
| `FOLDER-01` | one-time exception in the text; the guard is unchanged | ask #3265 |

New contracts, written into `docs/inventory/` with their guards:

- `INBOX-10`: a folded item is counted, can be opened, never notifies, and is never deleted by a rule. `top` wins. A direct message is folded only by its sender's name.
- `INBOX-11`: the fresh start runs once, whole or not at all, and never touches an approval.
- `MODULE-01`: a module that has produced something is never shown as not set up and cannot be removed.

Unchanged and checked: `APPROVAL-01`, `INBOX-02`, `INBOX-05`, `INBOX-09` (the watermark is not written by the fresh start), `BGAI-01`, `BGAI-02`, `LOCAL-01`, `FEAT-01`, `FEAT-02`, `AUTO-04`, `AOH-01`, `CHAT-01`, `CHAT-04`, `LEARN-01`.

## Guard tests that read the touched code

Found by search, not by running them. "Fails" means it fails until the named fix, which belongs in the same task.

| Test | Fails? | Fix |
|---|---|---|
| `TestAllTablesExist`, `TestSchemaGolden`, `TestDesktopTestSchema` | yes | add the tables; regenerate with `-update` |
| `TestAOHColumnAllowListCoversSchema`, `TestAOHClassTableMatchesPlan`, `TestAOHNamespacedSlackIDsDeclared` | yes | declare class, columns and account mapping |
| `TestAOHRemapCoversHostLocalIDs` | no | `rule_key` is text, not a local id |
| `TestChangeTables_CoverEveryTableBuildReads` | yes | add `inbox_rules`, `inbox_setup` |
| `TestPurge02_EveryAccountTableCovered` | yes | add `inbox_fresh_seen` to the purge steps, with a case; assertions stay. It looks for account columns, so it does not see `inbox_rules`: those get their own guard, `TestPurge02_InboxRulesLoseTheAccount` |
| Track event and AOH golden rows | maybe: one new column | declare the column; regenerate the fixtures |
| `TestInbox04` in `schema_contracts_test.go` | no | the new columns do not touch its CHECKs |
| `automation_runs_rebuild_test.go` | maybe: it replays late migrations | if so, let it replay the new one; assertions stay |
| `TestInterfaceVersionIsTheOutputHash`, `TestEveryRegisteredTypeHasAGolden` | yes | `make gen-interface`, new goldens |
| `TestBGAI02_HubAndChatEngineMakeNoInProcessModelCall` | no | the model call is a CLI command |
| `TestLocalOnly_EveryCommandDecided`, `TestModelCommands_ExistInCLI`, Swift `ModelCommandsTests` | yes | classify `inbox setup draft`; add it to both maps |
| `internal/prompts` count and pin tests | yes | register the new prompt; `briefing.daily` is not touched |
| `system_prompt_main.golden` | yes | regenerate; only the new link rule may differ |
| `NavLinkTests` | no | unknown screens are still rejected; add cases |
| `TestFolder01_DeleteMovesContentsUp`, `TestFolder02_*` | no | `Store.Delete` and `Route` are not changed |
| `TestApproval01_*` | no | must pass unchanged |
| `TestInbox09_*`, `TestInboxDetectors_ReadARangeNotTheTable` | no | must pass unchanged; the "already seen" check is added after the read, with its own tests |
| `inbox_feed_cases.json`, `strip_test.go`, `open_items.json` | the last one yes | add folded cases; present cases keep their results |
| `builtin/waiting_test.go`, `waiting_for_me_test.go` | no | items without a rule behave as before; add cases |
| `TestLIVE01_ReaderList` | maybe, if a new reader touches a listed table | add the reader to the list |
| `ReplySchema` and `localReplySchemas` tests | yes | add the draft's schema |
| `EmptyStateCopyCoverageTests`, `EmptyStateTabWiringTests`, `FeatureEmptyStateViewTests`, `HomeLinkTests`, `HomeViewTests*`, `InboxDayPaneTests`, `GettingReadyTests`, `WatchmanJournalCopyTests` | yes | new copy and two buttons; each case is kept for the new component |
| `FeatureReadinessTests`, `SidebarSectionTests` | no | readiness and sections keep their meaning; add cases |
| `ViewDatabaseWriteCallSiteTests` | no | writes go through a view model |
| `OnboardingGoalsModelTests`, `OnboardingFeaturePlanTests` | yes | the default is empty (D6) |
| `ComposedTextRedrawTests`, `TargetBriefCenterTests`, `TargetComposerLogicTests` | yes | Enter creates only (D7) |
| `ChatTablesWriteGuardTests` | no | the brainstorm mark is written by `chat.set_brainstorm` in Go |
| `KeyboardShortcutCatalogTests` | only if one of the two lists is left behind | change the catalog and `docs/guide/reference/keyboard-shortcuts.md` together |
| `TargetChatViewModelTests` (the prompt ends with the questions block) | no | the new block goes before it |
| `ActionStripActionsViewTests`, `InboxReadingPaneTests`, `NoOwnerEmptyStateViewTests` | yes | the cheat sheet is opened from the shared "?" |
| `docs/guide` size and link tests | maybe | keep pages under 8 KB |

A guard is never relaxed to pass. If one listed as "no" fails, stop and ask the owner.

## Promises and their tests

Each row becomes at least one task check in the plan. Tests use fake clocks and never wait in real time.

| # | Promise | Part | Test |
|---|---|---|---|
| P1 | Matching follows 1.2 in full | 1 | `internal/inboxrules`: table test with the mixed-sender channel item, the mixed-sender thread item and both direct-message cases |
| P2 | An item always follows the current rules, whoever commits last | 1 | both orders of save and detector write; daemon start repairs a stale result; items written by the host under older rules are re-matched when the handback ends; the host re-matches when new rules reach it |
| P3 | A stale save writes nothing | 1 | two saves with one revision |
| P2a | Nobody's message is folded because of a neighbour's | 1 | a thread by two people, in one cycle and in two; two items of one thread merged; a channel item of more than 20 messages; an item from before the update that gets a new reply; a rule with an unreadable list |
| P2b | Matching again makes nothing new, unread or younger | 1 | `read_at`, `updated_at` and the archiving after a rule change |
| P3a | The people and channels of a wiped account leave the Inbox rules, and no rule grows wider by it | 1 | accounts 1 and 11; a rule of one account, of two, and one with no names; an address seen in one mailbox and in two; rules with an id and an address saved while the wipe runs, and after half of the messages are gone; not valid JSON; a save from a screen opened before the wipe, with and without saved rules; a second run |
| P4 | Folded: counted, opens, not in badge, no notification, not deleted | 1 | feed, count and fingerprint cases; Home's Swift and Go queries on one fixture |
| P5 | Rules never hide an approval | 1 | `TestApproval01_*` with a rule that would match everything |
| P6 | Setup saves nothing before Looks Right, on every failure in 1.5 | 1 | CLI writes no row; view model per failure; app quit mid-call |
| P7 | The model cannot introduce an unknown person or channel | 1 | draft parsing with foreign numbers and broken JSON |
| P8 | The setup call respects On This Mac Only and needs no background consent | 1 | CLI tests with the source ticked and with consent off |
| P9 | A chat's button only opens the screen | 1 | `NavLink` cases: long text, control characters, other parameters; no write on open |
| P10 | The fresh start deletes exactly the list | 1 | a database with a row in every table; compare every table before and after |
| P11 | Whole or nothing, once, retried | 1 | a fault at each statement; a second start after success; process killed before commit |
| P12 | Old things do not return; unseen ones arrive | 1 | for each of Slack, Gmail, IMAP, Google calendar, CalDAV, ICS, Jira issue, Jira comment, Linear issue, Linear comment: stored before `T` gives nothing, also after a re-sync that rewrites `synced_at`; dated before `T` (and after the watermark) and stored after it gives an item. For Jira and Linear issues: changed after `T` gives an item. For calendar events: moved, cancelled or newly addressed to the owner after `T` gives an item; a new title, a new `updated_at` or the owner's answer gives nothing; an unknown owner email at `T` gives nothing for old events once it is known. For comments: an edit after `T` of one stored before it gives nothing. A calendar with no account does not fail the fresh start. One more with a watermark frozen long before `T` |
| P13 | A run that started before `T` leaves no card | 1 | run committed after the deletion |
| P14 | The step waits for the lease | 1 | host holds the lease at start; handback; then it runs once |
| P15 | Open approvals and target links survive | 1 | approve an action that names a deleted item; open the target's link; an old track event still opens its Slack message |
| P16 | A new install does not see the line | 1 | migration on an empty and on a used database |
| P17 | The phone shows the line until setup, and an old phone still decodes | 1 | Kit decoding with and without the fields; view test |
| P18 | A used module is never "not set up", also after the fresh start | 2 | migration plus the fresh start, for every module |
| P18a | An attempt is not output | 2 | a building, a failed and an empty recap, an `insufficient_data` card, an owner's idea and one saved from a chat, an owner's track (for Track my threads), a day plan with no items and one with only copied meetings and the owner's own items, a memory with entity pages only, an empty digest, a succeeded run with nothing made: neither the migration nor the app sets the module up |
| P19 | Remove and Bring Back act on Home, sidebar, Inbox line and Settings together | 2 | view model test for each surface; quit between the two writes; a module that was on comes back off, and Try turns it on |
| P20 | Set up wins over Remove | 2 | both orders |
| P21 | No macOS panel without an explanation | 2 | every first-workbench entry point |
| P22 | Suggestions take at most 15% | 2 | layout test on Home and Inbox at the default size |
| P23 | Goals start empty, Connect is still shown, a second run keeps what is on | 2 | onboarding model and state machine |
| P24 | Create keeps every character and calls no AI itself (the page's Next step is D13) | 3 | one line, many lines, a 300-character first line cut at a word; a provider that fails the test if called |
| P25 | Brainstorm creates first and never applies by itself | 3 | an `execute` reply becomes a proposal; a trusted write tool waits for Approve; restart in between; no provider; End Brainstorm brings the ordinary behaviour back, and a failed End keeps the line; the proposed text is in the reply, also after a restart, and is left out only on an exact match; a sub-target's Intent is shown too; a held `execute` shows the "NOT applied" notice; a mark that cannot be read asks, in Go and in Swift; an Intent edited meanwhile is not overwritten |
| P25a | Every other chat, automation and Watchman check-in decides as before | 3 | `resolveTrust` over the same calls with no mark, with `accepted`, with a conversation that has no row, on the automation surface and in a check-in: the answers are those of today; an ordinary target chat's prompt, reply text and `execute` are unchanged |
| P25b | Only the accepted text or End Brainstorm ends it | 3 | an accepted due date or sub-target, or another target's text, keeps the mark, and the next `execute` is still a proposal; the accepted text ends it, alone and inside Approve all |
| P26 | The same "?" on every tab with three questions | 4 | a test over all `SidebarDestination` cases |
| P27 | The cheat sheet opens without AI | 4 | no provider connected |
| P28 | At most three lines, each with a reason and a working action | 4 | Go cases: none, many, duplicates, a deleted record; the same fixture on Mac and phone |
| P29 | A record that left the database and came back still counts as old | 1 | delete and store again a mail, a Google event, a Google event whose time was moved before `T`, and an ICS event without LAST-MODIFIED whose DTSTAMP changes on each export; removing one account deletes only its own rows; a CalDAV row maps to the host's account id |
| P30 | More than 20 rules cannot be saved, and the owner sees why | 1 | draft of 22; the save command refuses 21 |
| P31 | The clearing is never silent and keeps what was set up while it waited | 1 | rules saved while `pending`, then the clearing: rules and state equal, the line is shown; a failed one shows its reason |
| P32 | After Create and Brainstorm the owner lands where part 3's table says | 3 | one case per row and column of the table; the list scrolls to the row; a filter that hides it; the digest's line and its Open |
| P33 | Brainstorm is on an open target's page, with or without chats, and sends what is there now | 3 | an open, a done and a dismissed target; an Intent still being typed; a save that fails; disabled while one waits or runs |
| P34 | Brainstorm never enters an existing conversation | 3 | an empty chat is used; beside a conversation a new tab opens, and the old chat's messages, mark and running reply are unchanged; the names of C13; the tab cannot be created |

## Documents changed with the code

- `docs/features/`: new `quiet-start.md` with its summary in the README and its line in `CLAUDE.md`; updates to `inbox-core.md`, `inbox-folders.md`, `target-brief-chat.md`, `feature-manager.md`, `first-run.md`, `onboarding-v2.md`, `in-app-help.md`, `always-on-hub.md`.
- `docs/inventory/`: the contracts above.
- The app's own shortcut list (`KeyboardShortcutCatalog`) and `docs/guide/reference/keyboard-shortcuts.md`: Return is "Create (new target)", ⌘Return is "Brainstorm (new target)".
- `docs/inventory/`: the contracts above, `PURGE-02` in `account-purge.md` among them.
- `docs/guide/`: Inbox, new target, first run, help. The release notes say plainly that the Inbox is cleared.

## Order and gates

Four parts, as in the design. Parts 2, 3 and 4 can start at once on different computers, except what waits for the migration. Shared edges:

- The migration is one task, first, for parts 1, 2 and 3 together. In part 3 the sheet and the target's page do not need it; the brainstorm mark does. No other task adds a migration file. If a later task finds a column missing, it is added to this same file, with the snapshots, before the umbrella is merged to `main`; never after.
- The Inbox's "Not set up" line needs parts 1 and 2.
- The fresh start is the last task of part 1.
- Both the "?" and part 1 touch the Inbox header. The "?" task goes first.

The umbrella is not merged to `main` in pieces: a release with the fresh start but without setup would leave an empty Inbox. Each task runs only its package's tests. The full set of CI jobs runs once before a task merges into the umbrella, and once on the umbrella before its PR.

The fresh start is tried on a **copy** of a real database before the PR, never with a repo-built binary on the live one.

## Not in this work

New sources or detectors, AI ranking, a user-facing erase, setup from the iPhone, changes to workbenches or to Watchman's decisions, and a rule like "only when something breaks".
