# Quiet start — spec

**Design (approved, ask #3265):** [design.md](../../design/mockups/quiet-start/design.md)
**Mockups:** [index.html](../../design/mockups/quiet-start/index.html), screens 1–15, 30 and 31. On every one the "?" is where §4.1 puts it: in the menu, never in a tab's or a list's header. Screens 9–12 were drawn with this spec and are approved together with it; screen 13 comes from the plan's review and is approved with the plan; screen 14 comes from the brainstorm on part 3 (D10–D12) and is approved with this spec's revision (ask #1570); screen 15 shows onboarding with nothing chosen (§2.6) and is approved with the revision for Task 14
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
| D6 | Onboarding goals start unchosen. This reverses the decision of 2026-10-14 (#756) | ask #3264 |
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
| D17 | "?" opens a small card, not the chat. A question from it never goes into a work chat | ask #1548 |
| D18 | "?" stands in the top row of the menu on the left, one place for every tab | ask #1558 |
| D19 | A ready question always works: with no AI tool installed it opens its section of the guide | ask #1564 |
| D20 | One to three questions on a tab, not always three | ask #1571 |
| D21 | In a brainstorm the app writes the proposed text into the chat's reply, above its card. It is read before Approve and stays in the conversation; the card itself still does not survive a restart | ask #1609 |
| D22 | A brainstorm ends when the owner accepts the target's proposed text, or presses End Brainstorm. Another accepted card, such as a due date, does not end it | ask #1612 |
| D23 | The Morning brief does not take folded items | ask #1624 |
| D24 | `top` messages come first on Home too, newest first among themselves | ask #1631 |
| D25 | A guess about a person counts the owner's answers, not the other person's messages; a person or a channel is shown only with 2 different days behind it | ask #1630 |
| D30 | A module that is not set up and that the organization's policy closes is not offered: no row on Home and none in the Inbox line. Its tab says "Turned off by your organization.", without Try, with Remove | ask #1644 |
| D31 | Tracks and Track my threads share one switch. Remove hides the one it is pressed on; the switch goes off only when both are removed | ask #1646 |
| D40 | With no goal chosen, Connect offers every source: Slack, Google, Jira and Linear, except those the organization forbids | ask #1645 |
| D50 | A person the owner names who is not among those who wrote in the last 14 days is looked for among everyone in the connected Slack workspaces, on this Mac | ask #1662 |
| D51 | A name that fits several people makes no rule. The check screen names them and asks for a last name | ask #1667 |
| D70 | A new occurrence of an old, unanswered meeting series still arrives after the fresh start, as it does today | ask #1671 |
| D90 | The explanation of the first workbench says what happens: Watchtower adds its setup files to the folder and starts an agent, which suggests the first tasks. The promise that nothing in the folder changes is gone | ask #1700 |
| D91 | After the last workbench is deleted the tab shows the same explanation, without Remove | ask #1700 |
| D92 | Try of Watchman with no workbench opens the same explanation with one line about Watchman | ask #1700 |

Asks #3261, #3264 and #3265 do not open on this workbench's board (checked 2026-12-29). What they decided is recorded in the approved design, [design.md](../../design/mockups/quiet-start/design.md).

Choices made while writing this spec (the builder's part of the design, or a reading of it):

| # | Choice | Why |
|---|---|---|
| C1 | "Older than the deletion" means **already stored in Watchtower at that moment**, not "posted before it" | A message posted while the Mac was asleep and synced after the update has never been shown. Dropping it would lose it silently, which `INBOX-09` exists to prevent |
| C2 | The deletion is a step at daemon start, not a database migration | A failing migration stops the app from opening. The design wants the old Inbox to stay and the next launch to retry |
| C3 | The rule result is stored on the item, computed in Go in the same transaction that writes the item or the rules | Home, the badge, the feed and the "Waiting for me" automation read items with their own SQL. One column gives all of them the same answer |
| C4 | The short brief is a view over today's brief and the live records, not a new prompt version (D80) | No new cost and no prompt evaluation. The brief alone has no meeting ids and is not asked for due dates |
| C5 | Old `briefings` rows are deleted, not only hidden | The design lists old briefs as deleted. Their history is then gone everywhere: Home, the iPhone, the chat's tools. Today's brief is then written again on its schedule: one extra model call, once |
| C6 | **Remove** also turns the module's switch off when it was on and only lacked a source | Otherwise connecting that source later would start a module nobody can see. **Bring Back** does not turn it on again; Try does |
| C7 | The Inbox watermark is not moved. What was stored at the deletion is remembered row by row where a time cannot tell old from new | Jira, Linear and calendar are scanned by the source's own dates, and mail and calendar sync rewrite `synced_at`. Moving the watermark would lose a ticket updated before the deletion and synced after it |
| C8 | Channel statistics lose the open targets made from old Inbox items | The count finds the channel through the deleted item. Keeping it needs a new column on `targets` for one number; the targets themselves are not touched |
| C9 | Tracks may miss an item deleted before their next scan | Tracks read Inbox items on their own schedule, and what they had not read by `T` is gone, so such an event may be absent from its track. The message, ticket or mail itself stays. Running a tracks scan first would put an AI call before the deletion |
| C10 | An attempt that gave nothing does not make a module used: an empty recap or day plan, a succeeded run with nothing made, Memory's first entity pages (2.2) | The mark is for good and takes Try and Remove away. Someone whose module is off or lacks a source, and who never got anything from it, sees Try and Remove again |
| C11 | Create from a digest stays in the digest and shows "Target created" with **Open** | The owner is reading it. Without the line nothing on that screen says the target was made |
| C12 | Brainstorm always goes to the new target's chat, also from a digest or Add sub-target | Its first question waits for an answer there. A chat started out of sight looks as if nothing happened |
| C13 | A brainstorm's tab is named "Brainstorm", the next one of the same target "Brainstorm 2" and so on | The owner sees which chat asks for Approve, and two brainstorms can be told apart |
| C14 | Help questions share one ordinary chat while it is fresh (2 hours, the window Chats already uses), then a new one starts | The owner left this open (ask #1576). A chat per question would fill Chats in the first hour; a hidden kind of chat needs a migration and rules on both devices |
| C15 | Help has its own chat model beside the one Chats and ⌘/ share | Showing another chat in the shared one sends the messages queued in the work chat back to its box, so "?" would silently stop queued work. With its own model the work chat is not left at all, and stays the last chat |
| C16 | With no AI tool the field for the owner's own question is replaced by **Set Up AI** | Nothing could answer it. The ready questions and **Read the guide** stay |
| C17 | A question that could not be sent stays in the box and is not sent later by itself | The chat behaves so today. An answer that arrives by itself an hour later is about a screen the owner has left |
| C18 | A text proposed in a brainstorm is not written over an Intent that changed meanwhile: Approve fails with the reason, and the text has to be proposed again | The owner may write the Intent by hand while the card waits; losing those words silently is worse than one more reply |
| C19 | When the shipped "Waiting for me" card lacks an item it should list now (`OpenInboxItems`: not folded, first 200), the feed shows the card as its next write would make it: the whole list from the items as they are, within the same size budget. A card closed with Done or Dismiss is shown again in that case. A card shown this way, closed before or not, has no Done and Dismiss of its own until it is written: they would close the stored card, which lacks the item, and it would come straight back. Its rows keep all their buttons. The owner's edited copy is not rebuilt | The card is written only in the sync cycle, 15 minutes apart by default and longer while the Mac sleeps. Until then an item a rule no longer folds would be in neither place. In that card it is in Waiting for you, in the counts and on Home like any other. A write with new content opens a closed card today too. An edited copy decides itself what it lists and runs in every cycle: there the item is in neither place until the next sync |
| C20 | A folded item stays open, it only does not wait: its row can be answered, closed and snoozed | The apps hide a row whose item is not open, so the folded group would draw empty |
| C21 | Folded rows leave only the card of "Waiting for me", its edited copy too. In a card of any other automation the row stays and does not count, so the card's number can be smaller than its rows | The owner asked that automation for exactly those rows; a rule about the Inbox does not rewrite its answer |
| C22 | With "Waiting for me" or attention detection turned off, the folded group is not shown either. `list_inbox` and `watchtower inbox` still return its items, and the group is back when the part is turned on | Turned off, the Inbox lists no messages at all, folded or not: the owner's switch hides them, not a rule |
| C23 | Meeting preparation still sees folded items, and `watchtower inbox` lists them marked `folded` | Preparation is about one person, and what they wrote matters there whatever the rule says. The command shows what is stored |
| C24 | Only the signed Watchtower app on the Mac saves the setup. The iPhone and any other local program, an agent's included, are refused. Reading is open to every local caller of this user, as the Inbox feed already is | An agent that could write rules could fold away people's messages without the owner seeing it. Notification settings refuse local programs the same way; they do let in a phone with permission, but the setup is done on the Mac only (design, Non-goals) |
| C25 | A saved rule that cannot be read is sent to the screen marked `unreadable` and shown with **Remove**. A save that still holds it keeps it exactly as stored, so it stops nothing else | It matches nothing (1.2). Refusing the save would block every other change, and with two such rules neither could be removed in Learned Rules |
| C26 | A guess is left out when any saved rule, `top` or `fold`, already names that person, channel or project | The owner has answered it before. Important on somebody folded would lift them again without a word, because `top` beats `fold` |
| C27 | The names given to the model are everyone who wrote to the owner, not only those answered; up to 50 people from Slack and, beside them, at most 15 mail addresses, automatic senders left out. So these names and addresses reach the AI provider at Set Up Inbox. Guesses about people come from Slack only | A person who is not on the list cannot become a rule, and the owner may well name somebody they have not answered yet. Newsletters write more often than colleagues and would push them out. Mail holds no reliable sign that the owner answered, so with mail alone there is no guess about a person |
| C28 | D23 is about the brief's list of Inbox items. The brief also reads digests and tracks, which see every message, so what a folded message is about may still be told there. The list takes `top` items first. A brief already written is not rewritten when the rules change: a message folded at noon stays in today's brief | Digests and tracks sum up whole channels, not messages addressed to the owner. The list holds at most 20 items, so a raised one could be left out. Writing the brief again is a model call |
| C29 | On Home `top` messages take the first places messages hold. Approvals and reminders keep the places their time gives them, and Older stays as it is, `top` or not (told in ask #1631) | Home shows only as many rows as fit. Raised messages put above everything could push an approval off it, and rules never hide an approval (P5) |
| C30 | Remove turns off only a switch of the module's own. Workbench, Watchman, Meetings, Catch Up and Statistics have none, so for them it writes the mark only | Catch Up reads Slack Digests' readiness today. Turning that switch off would stop Digests, Tracks and People for someone who only hid Catch Up |
| C31 | Waiting for the owner's yes to background AI, or for Slack Digests to be turned on, counts as "not set up"; Try leads there | Nothing will be made until the owner acts, so "getting ready" would promise something that does not come |
| C32 | Nothing is drawn until four reads have succeeded: the features list, the connected sources, readiness and `module_state` | Until the first two are read the app assumes everything is on and connected, so a module that is off would first look as if it were getting ready |
| C33 | Remove turns off the switches of modules that depend on this one only by the owner's second answer in the dialog, which names them. The first answer, "only this one", leaves their switches on; of Digests the dialog says, as today, that Tracks and People stop while Slack Digests is off | `FEAT-04`: the owner sees the consequences and decides. The second answer can stop something that works, such as Memory or Morning brief fed by a calendar, so it is never the default. Knowledge search and Attention detection are always on (2.6): Remove neither names them nor turns them off, because Attention detection fills the Inbox without AI and the Inbox cannot be removed |
| C34 | What a module needs is worked out from its own row in the table of §2.2, not from today's readiness of one feature. `FeatureReadiness` is not changed | Readiness says Idea finder needs Slack and Digests' second part needs Jira or mail; both also work without those. Known difference: Home's "Getting ready" may still name Slack for Ideas while the module itself is getting ready. Changing readiness changes the banners and onboarding too, so it is a separate task |
| C40 | Only a first run starts with no goals. An install that finished onboarding and has no record of saved goals reads as all four, as before. An empty choice saved by Continue is a record: it stays empty. Whether it finished is decided at launch after the database is read, so a new Mac or cleared app settings count as finished too | The saved goals also decide whether the meeting model is downloaded ahead of use and the order of Learn cards. An update must not change either |
| C41 | What is chosen on the goals step, the ticks and the switches of Customize features, is kept at once, under its own key, and is there after the app quits. The step dots and the route of a relaunch still read only the goals saved by Continue | With all four chosen in advance a lost tick hardly showed. From an empty start it loses the owner's whole choice. Keeping the ticks without the switches would turn a feature back on that the owner had switched off |
| C50 | Go writes the label of every draft rule from the rule itself; the model writes none | The owner approves the label, and the rule works by ids. Two texts from two sources could say different things. The label is then always in English, as the rest of the app |
| C51 | A line that is not a rule says why: it can't be a rule, nobody by that name was found, or several people fit | "Can't be a rule yet" is untrue for a misspelt or shared name, and hides what the owner can do about it |
| C52 | A rule that could never match is not offered; its words are shown as "can't be a rule" | By 1.2 it would do nothing, while the screen says it works. Examples: folding direct messages without naming a sender; a person together with a project |
| C53 | A guess marked Important always ends up in the draft: when no `top` rule of the draft lifts everything the guess's own rule would, Go adds that rule. A narrower one, such as only mentions in #release, does not replace it. A `fold` rule from the words that names the same person stays beside it; both are on the check screen, and by 1.2 `top` wins until the owner removes one. With no words at all the draft is made from the guesses without a model call | The owner pressed a button; a model that skips it would lose that silently. With no words there is nothing to interpret |
| C54 | A channel or a mail address the owner names in full is accepted although it is not in the list: the channel by its exact name in the synced channels, the address as written in the words | The list holds only the most active ones. An exact name is not a guess, and P7 holds: nothing comes from the model alone |
| C55 | The words may be at most 4,000 characters. Longer ones are refused before the call, never cut | Cutting would drop wishes silently |
| C56 | A Slack person and the mail address in their profile are one person, and so are two Slack people of different workspaces with the same address in their profiles. The rule names all their accounts, and the label says so: "Boris K (2 accounts)". The same full name alone is not enough: it is a namesake (D51), shown with the address or, without one, the workspace; the owner writes the address, or that both are meant | One person must not look like two namesakes, and two people must not be folded as one |
| C70 | Where old and new cannot be told apart, the thing arrives | The owner sees an old item that came back and closes it. Nobody sees a new one that was dropped |
| C71 | A Slack message whose storing time is not known is not taken for old. Its `synced_at` then equals its post time: the sync writes that for messages posted more than 24 hours before it started, for a first sync, for loaded history and for Sync again | After three days of sleep and the update, two days of messages never shown get their post time, which is before `T`; compared with `T` they would be lost without a word (C1). The Slack sync itself is not changed, so without a fresh start the Inbox finds exactly what it finds today. The price: a message stored that way before `T` and posted after the watermark may come back once |
| C72 | An attention reaction on the owner's own message is not checked against `T` | Reactions are stored without a time. A few old ones, on messages past the watermark, may come back once |
| C73 | What was seen of an event follows the event, not its account | A Google calendar can lose its account and be taken by another one, while its events stay (an event with a recording always does). The event id alone is unique |
| C74 | An event whose time was seen to change after `T` arrives even when it is back at its old time | Moved and moved back, it has the remembered version again, and the second move would be lost |
| C90 | Before the list of workbenches was read, the Workbench tab says nothing about them; a failed read shows its reason with **Try Again** | An empty list that was not read looks like "no workbench", and the explanation would flash for an owner who has some |
| C91 | While the explanation is on screen, the folder button over the list is disabled. When a terminal covers the explanation, the button brings it back instead of opening the panel | One way to the panel, and no press that does nothing |
| C92 | A terminal in a folder (**Shell in Folder…** and the agents' own) still opens its panel with no workbench | It is not a workbench, and its name says what the panel is for |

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

**`inbox_fresh_seen`**: what was already stored at the fresh start (1.7). `source` (the account's kind: `google`, `imap`, `calendar`, `jira`, `linear`), `account_id`, `kind` (`mail`, `event`, `issue`, `comment`, `brief` for the briefs dated yesterday, today and tomorrow, those that exist, C146, and `cleared` for the one marker that holds `T` in `version`), `ref` (the record's own id or key), `version`; the primary key is the first four. A Google event takes `google` and the account of its calendar. A CalDAV or ICS event takes `calendar` and the id inside its `calendar_id` (`caldav:<id>`, `ics:<id>`), because `calendar_calendars.account_id` is NULL for those. A calendar that names no account gets 0; the event id alone is unique, so the check still works. Empty on a new install.

**`track_events`** gets `source_permalink` TEXT, default `''` (1.7, Links).

**`chat_conversations`** gets `brainstorm` TEXT, default `''`, one of `''`, `open`, `accepted` (part 3). Only the Mac changes it, through the command `chat.set_brainstorm`, which refuses any other caller, because Go alone writes the chat tables; Go also reads it before a trusted write tool runs. The plan's Task 16 lists what changes it.

**`module_state`** (part 2): `module_id` TEXT PRIMARY KEY, `set_up_at`, `removed_at`, both nullable.

**Always-on host.** `inbox_rules` and `inbox_setup` are class `Config`: the Mac writes, the host receives. Rule arrays carry namespaced Slack ids, so they need the account mapping `inbox_learned_rules.scope_key` has. The sender ids inside `inbox_items.mentions` and `unlisted_messages` get the account mapping `waiting_user_ids` has; without it a rule that names a person would not match on the other host. `module_state` is `HostLocal`. `inbox_fresh_seen` is class `Journal`, like the `inbox_items` it stands in for, with its account mapped by `source` and a CalDAV or ICS event id in `ref` mapped by the `@calendar_id` remap, as in `calendar_events`: the host must know what is old when it runs the detectors. When an account's data is wiped (`docs/features/revoke-purge.md`), its rows here go too; `DeleteCalendarAccount` and `DeleteEmailAccount` delete theirs in the same transaction. An event that stays because a recording or a recap names it keeps its row, moved to account 0 (C73), on a wipe and on `DeleteGoogleAccount`.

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
- **Order.** In the Inbox's Waiting for you: approvals, reminders, `top` items, the rest. On Home, New stays newest first, with `top` messages first among the messages (D24, C29).
- **"Waiting for me".** `OpenInboxItems` leaves out folded items in SQL, before its limit of 200, and puts `top` first. `WaitingFingerprint` reads through the same function, so a new folded item starts no run and therefore no notification. A card written before a rule changed hides its folded rows when the feed is built, in its rows, its text and its preview, and puts its `top` rows first. An item the rules no longer fold is a row of the card again at once, in its place in the order, waiting and counted, read or not (C19). In the Messages entry, which stands in while the automation has not run or failed, `top` comes first as well, and counting stays as today.
- **Counts.** The folder counts, the Mac badge (Go's count) and Home's Waiting for you leave folded items out. Home's Swift query and its Go twin get the same clause, pinned by `open_items.json`.
- **Morning brief.** Its list of Inbox items leaves out folded ones and puts `top` first, before its limit of 20 (D23, C28). Go collects the list, so an edited copy of the automation gets the same one.
- **iPhone.** The hub sends `setup` and `folded` with the root folder's record. The folded card is never cut by the phone's limit of 300 cards.
- **Unchanged readers.** Catch-Up, tracks, channel statistics, meeting preparation, the check of the owner's Slack reactions and the closing of answered items still see every item. `list_inbox` and `watchtower inbox` return folded items too, marked `folded` (C23).

Answering, closing or snoozing works on a folded item as on any other. Nothing deletes it.

### 1.5 Screens 1 and 2

The Mac's screens in detail, and the owner's decisions D100–D103 (asks #1709, #1714), are in [the Inbox setup on the Mac](2026-12-30-inbox-setup-mac-design.md). This section is changed to match them.

While `state = 'new'` the Inbox shows, top to bottom: open approvals (`APPROVAL-01`), the line about the clearing, the field, the guesses, **Set Up Inbox**, and **Just show what waits for me**. The last one carries the number of items already waiting, so the screen does not hide them silently. Detectors, the badge and notifications work as before during this time.

**The line about the clearing** is shown in every state, above the field or at the top of the list. The clearing can wait for the host or fail, and the owner may set up the Inbox meanwhile; it must not then empty silently. While `pending`: "Watchtower will clear the old Inbox once, with its folders. Your words and rules stay. A folder you make before that is deleted too.", with the last failure's reason when there is one. When `done`: the "starts fresh" line of screen 8, until the owner sets up, skips or closes it. The iPhone shows the same line and closes it for itself (screen 13). The clearing keeps `inbox_rules` and the setup's state, words and revision.

**Guesses.** A tower read, `inbox.setup.get`, counts the last 14 days in SQL:

| Guess | Counted | Shown from |
|---|---|---|
| Person | the owner's answers to them | 5, on at least 2 different days |
| Channel | mentions of the owner | 3, on at least 2 different days |
| Project | open tickets assigned to the owner and updated in these 14 days | 2 |

An answer is the owner's first message in a direct message or a thread after messages of that person. Several messages answered at once are one answer, and in a thread it counts once for each person who wrote since the owner's message before it. So one burst, one long thread or one incident gives no guess (D25). A day is a calendar day on this Mac. With weak data there is simply no guess. The first sync of Slack loads 2 days, so guesses about people and channels may come only as older history arrives.

One per type, the largest; a tie goes to the most recent. People with a bot account, deactivated people, the owner in every connected account, and accounts that are removed or turned off are left out. A guess that any saved rule, `top` or `fold`, already names is not shown (C26). The screen says "You answered them 14 times", "You were mentioned 9 times", "6 open tickets are assigned to you". **Not really** drops the guess from this setup only.

**The model call.** A CLI command, `watchtower inbox setup draft --json`, like `watchman goal draft`: the cheap tier, one call, 90 seconds, prints JSON, writes nothing. The words come on standard input, never in the arguments (`CHAT-04`). The prompt gets the words, the guesses marked Important, and a numbered list of names: up to 50 people from Slack, 15 mail addresses, 50 channels and 30 projects, the most active first in each. People are those who wrote to the owner in these 14 days: in a direct message, a mention, a thread the owner wrote in, or a mail (C27). "Most active" is by the number of different days they wrote, then by the number of messages. The mail addresses have their own 15 places, never more, also when only mail is connected; so mail never takes a place from a person in Slack. An address whose name says it is a machine (`no-reply`, `noreply`, `do-not-reply`, `donotreply`, `mailer-daemon`, `postmaster`, `notifications`, `newsletter`) and Slack bots are left out. The model answers with numbers from that list, so it cannot invent an id. An answer with an unknown number, a wrong action or a broken shape loses that line, and the line is shown as "can't be a rule". The names and the owner's words stand in the prompt as data (JSON); the prompt says that nothing in them is an instruction.

The model's answer is a list of rules (`action`, people, channels, project numbers, `kinds`, and the part of the owner's words the rule comes from) and a list of wishes that cannot be a rule, each in the owner's words. For each person or channel it gives the name in its base form (“от Бориса” → “Борис”), up to eight other ways to write it, in Latin and in Cyrillic letters, full forms of a short name included (Юля → Юлия, Yulia, Yuliya, Julia, Iuliia; Boris → Борис), whether the owner means everybody of that name (“both Borises”), and the numbers that fit. Go turns this into the draft:

- **What "fits" means.** Every word of the name, in one of its spellings, is a whole word of the person's full name or display name; letter case and accents do not count. A full mail address or Slack user name fits its person. Part of a word never fits: “Bor” is not Boris.
- **Who fits in the list** is decided by this comparison in Go, never by the model's number alone. A number of somebody else beside the person Go found makes it "several fit". A number whose name does not compare makes no rule: Go looks in Slack as if nobody fitted, and when nobody is found there either, the line offers that person as a question ("may be", below).
- **One person fits** in the list: that person, with all their accounts (C56).
- **Nobody in the list fits:** Go looks for the name and its spellings among all people in the connected Slack workspaces, bots, deactivated people and the owner left out (D50). No name from there is sent to the provider. One match makes the rule.
- **Several fit,** in the list or, when the list has none, in Slack: no rule for that name (D51). A model that picked one of two is so corrected. Only when the owner says that everybody of that name is meant does the rule name them all. When one person in the list fits, others in Slack who did not write are not asked about, as ask #1667 said; the label shows which one it is. A draft's labels and lines therefore take the full name from the profile (`real_name`) first, not the display name, which may be only “Boris”.
- **Channels** work the same way, by the exact name in the synced channels (C54). Projects come from the list only.
- A rule that names several people keeps those that were found, and the others get a line each. When none was found there is no rule at all: it is never left with an empty list, which would mean "any".

`label` is made by Go (C50), in the wording of screen 2: "Messages to you from Colleague A and Colleague B", "Tickets assigned to you", "Thread replies and reactions in #release". The label after an account's wipe (1.1) is made by the same code and keeps its present wording ("Messages from Colleague A").

What did not become a rule comes as finished lines in English, with the owner's own words in quotes, at most one per name or wish:

| Why | The line |
|---|---|
| Rules cannot do it, the answer's line was broken, or the rule would never match (C52) | “Only when something breaks” can't be a rule yet. You can ask for it later in Tune. |
| No such person | Nobody called “Boris” was found in your Slack and recent mail. Check the name in your words. |
| No such person, but the model pointed at somebody in the list | “Boris” may be Bogdan K. If so, write the name that way in your words. |
| No such person, and the list of people of a connected workspace was never loaded yet | Nobody called “Boris” was found yet: Slack is still loading. Try again later. |
| No such channel or project | No channel called “release” was found. / No project called “DEMO” was found. |
| Several fit | “Boris” fits Boris K and Boris L. Add a last name to your words. With more than three: “… and 2 more”. People with the same full name are shown with the mail address, or the workspace when there is none, and the line ends: Write the address, or say that you mean both |

A draft with lines and no rule is not a failure: screen 2 shows the lines, **Edit My Words** and **Looks Right**.

The command is the owner's gesture: it runs without background consent (`BGAI-02`) and is refused under an agent. It is classified for On This Mac Only (`LOCAL-02`): when Slack or Email is ticked, it goes to the local model or stops with that reason, also when only the other one has names in the list. The search in Slack (D50) runs on this Mac either way.

**Screen 2** shows each rule with **Remove**, the impossible wishes, **Looks Right** and **Edit My Words**. Looks Right calls the tower command `inbox.setup.save` (the Mac app only, C24) with the rules and the revision. With no rules left it still saves, as `rules`. A rule marked `unreadable` shows its label, "This rule can't be read and does nothing", and **Remove**. Looks Right works with it there and leaves it as it is (C25, screen 2). Learned Rules shows it the same way (screen 11).

**Just show what waits for me** saves `skipped` and touches no rules.

**Tune** gets a row "What matters to you" (screen 10). Edit opens screen 2 with the saved words and rules. A new draft replaces the shown list only, and keeps the saved rules that came from Important (D102); the saved list changes at Looks Right.

**Learned Rules** gets a section "Inbox" (screen 11) listing `inbox_rules`, each with its trash button. The present sections keep their data and their effect.

| Failure | What the owner sees | State |
|---|---|---|
| No provider, no network, the provider's limit is reached, timeout, unreadable answer | screen 9: the words stay, the reason under the field, **Try Again**, **Save My Guesses** when at least one is Important | nothing written |
| The owner leaves the Inbox or closes the pane during the call | the call goes on (D101); the list waits on screen 2 when they come back. Cancel ends the call and opens screen 1; the words and the marks Important and Not really are kept as a draft on this Mac until a save | nothing written |
| The words are longer than 4,000 characters (C55) | no call is made: Set Up Inbox is disabled with "Your words are too long: 4,000 characters at most" under the field, in the place of screen 1's other line there. The command refuses them too | nothing written |
| The app quits during the call | screen 1 again; the words and the marks are kept as a draft on this Mac | nothing written; the CLI process ends with the app |
| The save fails | screen 2 stays with the reason and Try Again | rolled back |
| The rules changed since the screen was opened | "The rules changed meanwhile. Look again." The current list is loaded and the owner's words are kept behind **Edit My Words** (screen 2). In the first setup, with no saved rules, screen 1 opens with that line under the field and the words in it (screen 1). A list not saved yet is made again with Set Up Inbox | nothing written |
| The same in Learned Rules: the trash button is pressed on an old list | "The rules changed meanwhile. Look again." above the current list (screen 11) | nothing written |
| No synced data yet | only the field | — |

### 1.6 From any chat

The rules of the main chat and the target chat (C112, 2026-12-31-chat-inbox-setup-button-design.md) teach one more link: `watchtower-nav://inbox-setup?words=…`. It is drawn as a button **Set Up Inbox**. It opens screen 1 with the words in the field, or, when the Inbox is set up, "What matters to you" with the current rules and the words. It sends nothing and saves nothing.

`NavLink` accepts the `words` parameter for this destination only: percent-decoded, control characters removed, at most 1,000 characters. Any other unknown screen or parameter is still rejected. Text from synced messages could make the model offer such a button; the owner sees the words before anything happens, and Looks Right is still needed. On the iPhone the button is drawn as the line "Set up the Inbox on your Mac".

### 1.7 The fresh start after the update

Completed by [the fresh start](2026-12-31-fresh-start-design.md) (ask #1727, C140–C147), which holds where the two differ. Corrected here with it: automation runs, day plans, tracks and ideas, and the Slack sync.

**When.** At daemon start, before `wireBuiltins`, so before any automation, detector or built-in upgrade. It runs only when `fresh_start = 'pending'` and this Mac holds the write lease (`AOH-01`). If the always-on host holds it, the step waits and runs when the handback is finished. The host never runs it.

**What, in one transaction:**

1. Take the moment `T` = now, inside the transaction.
2. Remember what is stored: one `INSERT … SELECT` per source into `inbox_fresh_seen`. Calendar events are read and written by Go code in the same transaction, because one function, `freshstart.EventVersion`, makes the version here and in the detector. The briefs dated yesterday, today and tomorrow, those that exist, are remembered by their dates (C146). The first row of all is a marker with `T`: the always-on host gets it with the deletions, while `inbox_setup` travels apart.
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
| Slack | besides the watermark, a message is skipped when it is known to be first stored before `T`: its `synced_at` is not its post time and is before `T`, or is 0 (from before the column existed). `T` is a whole second, and a message stored in that second arrives (C70). `synced_at` is written at the first storing and never rewritten. The Slack sync does change for this: a search page gets its `synced_at` inside its write transaction, under the write lock, as a history page did already, so a page written after the deletion never passes for an old one (C142 of the newer spec). A message with an unknown storing time arrives when it is posted after the watermark (C71). What the watermark leaves out today stays out: messages of an account that was signed out, for one, come back only with `backfill-mentions`. Reactions are not checked (C72). A message whose row was removed with its account and fetched again counts as new, but only if it is dated after the watermark: Slack rows are not remembered one by one |
| `backfill-mentions` | the same rule: skips a message known to be stored before `T`, and says how many. So it brings history loaded after `T`, and can also bring back mentions loaded that way before `T`. The daemon runs the same step by itself, once, when the Slack history has finished loading (`onSlackBackfillDone`), and may repeat it after a restart. After `T` it goes account by account. An account whose history stopped loading before `T`, finished or turned off, is left out: everything in it is old. For one that finished after `T` the step runs by the rule above, because its mentions have not been in the Inbox yet |
| Gmail, IMAP | a message in `inbox_fresh_seen` is skipped for good. `synced_at` is rewritten when a mail is fetched again, so it cannot be the test. `version` is empty: a mail does not change |
| Calendar | an event in `inbox_fresh_seen` is skipped while its `version` is the same. The version is made from what the event says: start, end, status, and whether the owner is among the attendees. Start and end are compared as moments, an all-day event by its dates. So a moved and a newly addressed event arrive, and one whose stored status changes, and an edited title or an answer does not bring an old invitation back. The version does not use `updated_at`, which can change on every ICS export, or `time_changed_at`, which is lost when an event is stored again. If the owner's email is not known at `T`, that part is written as unknown and matches anything. An event whose `time_changed_at` is in the second of `T` or later (C70) arrives whatever its version (C74). A Google event is looked up by its id under every Google account and under 0 (C73). A new occurrence of a series is an event of its own and arrives (D70). A cancelled meeting usually brings nothing, before this work and after it: the Google and CalDAV syncs do not store cancelled events. This work does not change that |
| Jira, Linear issues | the same with `version` = `updated_at`. A ticket updated before `T` but synced after it is not in the table, or has another version, so it arrives |
| Jira, Linear comments | a comment in `inbox_fresh_seen` is skipped for good; `version` is empty. The detectors pick comments by creation time, so editing an old comment makes no item today either |
| Automation runs that started before the second of `T` | their Inbox cards are dropped at commit; the run ends normally and its journal says why. A run that started in that same second keeps its card: automations start right after the deletion, often within it (C140). Cards Watchtower itself writes about a run stay (C141) |
| Day plans | stay in the feed: today's on its card, past ones in History. They have no other screen (C143) |
| Tracks, ideas | stay in the feed: tracks and ideas have no other list (decisions are in Digests → Decisions too). Those with nothing new since `T` are in a closed group "Older · N" at the end of their card, unmarked and uncounted; one that gets something new goes back up (D140) |

All detectors ask one package, `freshstart`, so the check exists once. It reads a remembered row by its primary key, only for a record that would otherwise become an item, and outside any write transaction. When it cannot be read, the pass fails and the watermark stays. It is a second condition next to the watermark, never instead of it. The rows are written once and never cleaned up, except with their account (so when a Google account is removed and connected again, its unanswered invitations are new, as its mail is; only events kept for a recording stay old, C73): a mail or an event can leave the database and be fetched again (an ICS feed that was short for one sync), and it must still count as old. The cost is one short row per stored record.

Messages stored but not yet turned into items at `T` are not shown either. That is the price of C1. Tracks read new Inbox items on their own schedule, so an item deleted before their next scan is not read by them (C9).

**Races.** The Desktop, the CLI and a run in another process can write at the same time. Whatever commits before the deletion is deleted. Whatever commits after it is kept, except a card from a run that started before the second of `T`. Pressing a button on a card that is gone answers "no longer in the Inbox". An older Desktop or CLI cannot write: the schema is newer than it knows.

| Failure | Result |
|---|---|
| Any statement fails, or the disk is full | rolled back; the old Inbox stays; the error is written in its own transaction and to the log, and the Inbox shows it (1.5); the next daemon start tries again |
| The Mac loses power midway | SQLite rolls back; still `pending`; the next start tries again |
| Power is lost after the commit | `done`; never runs again |
| The error itself cannot be written | log only; still `pending` |
| The daemon does not start | the old Inbox stays until it does |

**Links.** A target made from an Inbox item keeps its text and its link to the original message. An old track event keeps its Slack link: the reader takes the item's link, and `source_permalink` when the item is gone. An open approval that names an Inbox item can still be approved, edited and dismissed. Agent actions work on their own rows. A due-date notice (`target_due`) already delivered is deleted and not sent again; the target and its date stay. Open targets made from old items no longer count in their channel's statistics (C8).

### 1.8 iPhone

The phone draws the same feed: folded group, short brief, approvals. While `setup.state = 'new'` it shows the line from screen 8 below what waits. The line about the clearing (1.5) stands on top in every state. An older phone app does not know the folded group: it lists its card, "Folded by your rules", among the ordinary cards of Today or Earlier. It waits for nothing there and does not count in the badge. The rest is the old layout. Cards deleted on the Mac disappear from the phone with the next slice, as today.

## Part 2. Modules

### 2.1 One table, one component

`TabEmptyState` grows into a module table with one row per module: id, name, one sentence, what it needs, the setup step, the tab. `ModuleNotSetUpView` draws a row in two sizes, compact and full tab.

Modules: Workbench, Watchman, Meetings, Catch Up, Digests, People, Memory, Statistics, Tracks, Morning brief, Idea finder, Track my threads. Inbox, Home, Targets, Connections and Automations have no row and cannot be removed. Chats, Usage, MCP Server, Notifications and Learn are not modules: nothing about them waits for setup.

### 2.2 When a module is "not set up"

Not set up = `set_up_at` is NULL **and** (its switch is off, or it needs a source, a folder or a confirmation).

- The migration sets `set_up_at` for every module that already has output, with one `INSERT … SELECT` per module. It runs before the fresh start deletes briefs and cards, so clearing the Inbox cannot make a used module look new.
- The conditions are written once in the migration's SQL and once in Swift; both are tested on one file, `internal/db/testdata/module_output_cases.json`.
- Output is a real result, not a trace of an attempt: a recap counts when it is `ready` and has at least one topic, decision, meeting or "needs you" line (a period with nothing in it also ends `ready`); a people card when it is `active` (not the `insufficient_data` placeholder). Memory counts by anything but an entity page, because pages for people and channels are made before any reading; Digests by a digest with a summary or a mail or tracker digest with topics; Tracks by any track, the owner's own included. Morning brief counts by a brief or a day plan with at least one item the plan itself proposed (not the owner's own, and not a meeting copied from the calendar), Idea finder by an idea it found (`source = 'mined'`, not one the owner saved from a chat), Track my threads by a track it started (`origin = 'auto'`, not the owner's own), and each of the three also by a card it wrote. A run that succeeded and made nothing does not count. Synced messages count for Statistics and calendar events for Meetings, opened or not: while the source is connected, neither is "not set up" anyway.
- After that the Desktop sets it the first time readiness finds output. For Workbench that is the first folder, for Watchman the first workbench handed to it.
- Once set it never goes back. An empty but used module shows its ordinary empty state.
- Until the features list, the connected sources, readiness and `module_state` have each been read once, nothing about modules is drawn (C32). No flash of Try on a used module. If one of the reads fails, it stays so until a later read succeeds; a tab keeps today's empty state meanwhile.

What each module needs. "Any" means one of them is enough:

| Module | Own switch | Needs |
|---|---|---|
| Workbench | none | a folder |
| Watchman | none | a workbench handed to it |
| Meetings | none | a calendar |
| Catch Up | none | any source |
| Digests | `slack-digests`, `stream-digests` | Slack for the first; mail, Jira or Linear for the second. One part that is on and has its source is enough |
| People | `people-cards` | Slack, and Slack Digests on |
| Memory | `memory` | any source |
| Statistics | none | Slack |
| Tracks, Track my threads | `tracks`, shared (D31) | Slack, and Slack Digests on |
| Morning brief | `briefing`, `day-plan` | any source; one of the two on is enough |
| Idea finder | `ideas` | nothing: it also reads the owner's chats with the assistant, which are always there |

Digests, People, Memory, Tracks, Track my threads, Morning brief and Idea finder also need background AI to be allowed (C31). So on an install where the owner has not allowed it, all of them that have no output yet look not set up, those chosen in onboarding too, and Try on any one opens the same consent screen.

Jira counts as a source only once a board is chosen: without one nothing is synced. When Jira is the only source there is, the module is not set up and Try opens the choice of boards.

Slack Live alone is not a source: it answers in Chats and nothing is synced. A module that needs Slack, or any source with nothing else connected, is then not set up, says "Needs your workspace's Slack app. Live answers in Chats only." under its sentence, and Try opens Slack in Connections, as **Connect workspace app** does today.

**Closed by the organization** (D30): the module is not set up, and the policy forbids every source that would do, or forbids background AI for a module that needs it. If one allowed source is enough, the module is offered as usual and Try leads to that source. A module that is set up is never shown as closed by this rule. Idea finder needs no source, so it is closed only when background AI is.

A module that is on, has its source, and has no output yet is "getting ready", as today.

### 2.3 Try and Remove

**Try** opens the module's setup step: its switch, the missing source in Connections, or an explanation. It never opens a macOS panel directly. With several steps missing it opens the first of: the switch, the source, the choice of Jira boards, Slack Digests, background AI. For Digests the switch is `slack-digests`, or `stream-digests` when the policy forbids Slack; for Morning brief it is both of its switches, as on its card in Automations.

**Remove** is offered only while the module is not set up. If its switch is on, it is turned off first through the Feature Manager, with that manager's own message about dependants (`FEAT-04`): the dialog of Settings → Features, with the same three answers, in the words of screen 31. Cancel changes nothing, and if the list of dependants cannot be read, nothing is changed and the reason is shown. A module with no switch of its own only gets the mark (C30). Of Tracks and Track my threads the first one removed only gets the mark, the second also turns the switch off (D31); while Tracks is on, a removed Track my threads goes on working and comes back with the first track it starts. Then `removed_at` is written. A removed module is gone from Home, the sidebar and the Inbox line. If its tab was open, the app goes to Home.

It comes back from the sidebar's Hidden list and from Settings → Features, which lists every removed module with **Bring Back** (screen 12). Bringing back clears the mark only. The module comes back switched off, with Try, and Try turns it on.

The present sidebar hiding of used tabs stays in `UserDefaults`. The Hidden list shows both kinds, once each.

**Races and failures.** The Desktop is the only writer of `module_state` after the migration. Remove writes only where `set_up_at` is NULL; setting it up also clears `removed_at`. So "set up" always wins. If turning the switch off fails, nothing is marked and the reason is shown. Digests and Morning brief have two switches. The dialog is one, shown before anything is turned off, and names the dependants of both without the module's own switches and without the always-on ones (C33). When Digests would turn off Stream Digests while Jira is connected, the dialog adds "Mentions in Jira comments stop reaching your Inbox.", because the sync of those comments, which needs no AI, runs only with Stream Digests on. This line is there for both answers, and the dialog is shown for it even with no dependants to name; so Cancel always changes nothing. Then the dependants the owner agreed to are turned off, and the module's own switches last, one after the other: if the second fails, the first stays off, the module stays visible and unmarked, and the message names the switch that is still on. Remove again finishes the rest; Try turns both on for Morning brief and `slack-digests` for Digests. If the app quits between the two writes, the module is off and still visible with Try.

### 2.4 Where it shows

- **Home:** at most two compact rows, in the table's order, then "N more", which carries the number and unfolds the rest in place until Home is left. Two is what fits the 15% below. The Home grid closes the gap when Watchman is absent.
- **Inbox:** one line, "Not set up: … Show", for Morning brief, Idea finder and Track my threads. It is drawn by the Mac only and is not part of the feed. It appears only after setup.
- **Tab:** the full size.
- A module closed by the organization is left out of Home, of "N more" and of the Inbox line; its tab says so (D30, screen 30). Tracks, Morning brief, Idea finder and Track my threads have no tab, so nothing is said about them on purpose; what the organization forbids is listed in Settings → System → Privacy, as today.

At the default window size with Inbox set up, rows and lines about modules that are not set up take at most 15% of the height of Home and of the Inbox.

### 2.5 First workbench

With no workbench, the tab, Home's Try and the folder button over the list all lead to the full-size explanation (screen 5), whether there never was one or the last one was deleted (D91). Only **Choose Folder…** there opens the macOS panel. Cancelling the panel, or the warning about a folder such as Documents, returns to the explanation. A create that failed says why there. With one workbench or more, adding another works as today.

The words are "Choose a folder with your project, or make an empty one. Watchtower adds its setup files there, keeps a board of tasks and starts an agent. The agent reads the folder and suggests the first tasks. It creates them only after you agree." (D90)

**Remove** is there only while the module is not set up: not after a deleted workbench, and not when Workbench was removed and is reached through Watchman. A first folder brings a removed Workbench back.

Reached from Watchman's Try or its Turn On on Home, the explanation also says "Watchman answers agents in a workbench. Make one first, then turn Watchman on from Home." The line goes when the explanation leaves the screen or the tab is left (D92).

### 2.6 Onboarding goals

The goals start unchosen. Continue works with none chosen and still goes through Connect; Development alone still skips it, because it needs no source. What is chosen turns on; everything else is off and shows Try. Knowledge search and attention detection stay always on. An existing install keeps its switches. Running onboarding again shows the goals as they are on now, not empty.

With no goal chosen, Connect shows all four cards, Slack, Google, Jira and Linear, without those the organization forbids. Its line under the title is then "Connect what you use. Skip any of them and connect later in the Connections tab."; with a goal chosen the line and the cards stay as today. Connecting a source there turns on no module. When the organization forbids every source the step would show, whatever the goals, there are no cards and the line says "Your organization turned these sources off. Continue without them."

The ticks and the switches of Customize features are kept when the app quits on this step, before Continue too; a kept switch for a feature that no longer exists is ignored. Running onboarding again starts from what is on now and drops such a kept choice; Cancel there changes nothing.

After setup with no goal and no source, Home is not empty: Waiting for you and Day are always drawn, and Day says that the brief is off and where to turn it on.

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

**Brainstorm instructions** are their own block, placed before the ready-answers block that must end the prompt. They say: ask at most three questions, one at a time, with ready answers where they fit; stop at "Enough, write it down"; then propose the text; never apply it; set a due date only if the owner named one. The app does not rely on the wording: in a brainstorm chat an `execute` action is shown as a proposal until the owner accepts the proposed text of this target (D22; a due date, a priority or a sub-target accepted earlier does not count), and until then a write tool the owner had trusted to run without asking waits for Approve too. If the reply marked such a change as already made, a notice under it says "1 change(s) were NOT applied — decide on their cards." The mark is kept with the chat (`chat_conversations.brainstorm`, §1.1), so a restart does not lose it. While it is on, the chat says "Brainstorm: every change waits for your Approve" with an **End Brainstorm** button, for the owner who writes the target without accepting anything; it brings the ordinary behaviour back.

**The proposed text is read before Approve** (D21). The card names only the change and its reason, and Approve replaces the whole Intent. So while the mark is on, the app itself adds the proposed text to the reply, as a quote under "Proposed text:", and stores it with the reply. It is not left to the model's wording. A text is left out only when the reply already holds exactly the same words in the same order (line breaks and spaces aside); a similar text is shown again, because Approve writes the card's one. The Intent of a proposed sub-target is shown the same way, under "Proposed text of “<its title>”:", because its card names only the title. A text for another target of the same tree stands under "Proposed text for #N:". After a restart the card is gone, as in every target chat, but the text is there: the owner asks for the proposal again, or copies the text into the Intent.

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

**The button.** One "?" in the top row of the menu on the left, beside the fold button, on every tab. With the menu folded it stands under the fold button. The row belongs to the window, so no tab's header changes, and a new tab gets the button by itself. While the welcome tour covers the window it does nothing, like ⌘/.

**The card.** "?" opens a small card to its right, over the tab: the title "About <tab>", one to three ready questions, the field "Ask about this screen", and **Read the guide**, which opens the guide in the browser. "?" again, Esc, a click outside or a change of tab closes it. ⌘/ closes it and does what it does today: ⌘/ itself is not changed.

**A question with AI.** Pressing a ready question, or sending the field, closes the card and sends the words at once with the current screen, as ⌘/ does.

- They go to the **help chat**: an ordinary chat in Chats, outside any project. The last help chat is used while its last activity is less than 2 hours old or it is still answering; otherwise, or when it was deleted or archived, a new one starts. The app remembers its id for each database; there is no migration.
- The answer is shown in the panel ⌘/ uses, over any tab, Chats too. Help has its own chat model (C15), so the chat open in Chats is not left: its running reply, its queued messages, its unsent text, quotes and files stay as they are, on the new-chat screen too, and Chats and ⌘/ still open it. What a chat model remembers between launches (its unsent new chat, and the chats it has still to discard) is kept apart for help: a starting model discards the unsent new chat it finds, and must never find the other's.
- The help panel is titled **Help**; the ⌘/ panel keeps "Ask Watchtower". One panel at a time: ⌘/ over the help panel shows the work chat instead, and a help question over the ⌘/ panel shows the help chat.
- **New** in the help panel starts a new help chat, which then is the last one. As today, it is off while an answer runs.
- **Open in Chats** in the help panel opens the help chat in the tab and closes the panel. What was not sent goes along: the text in the box, and the messages still queued, are put into that chat's box in Chats, after any text there. It is off until the help chat exists, that is, before its first question is sent. This is the owner's own switch of chats, so the work chat is left as when another chat is picked in the list: its queued messages go back to its box. Picking the help chat in the list while the panel shows it does the same.
- When the help chat is deleted or archived, here or on the iPhone, while the panel shows it, the panel closes. Text not sent stays in the box of the next help chat. If the delete is undone, the next question uses that chat again.
- One view of a chat at a time: when Chats is on screen with the help chat itself open, the question is sent there and no panel opens. The text in its box stays.
- When the help chat is still answering, the question waits in the queue a chat already has.
- When the chat cannot be reached, the panel opens with the line the chat shows today, and the question stays in the help panel's own box, after any text already there. This is so also when there is no help chat yet, or the old one is no longer fresh: the box is then the help model's new chat, never the work one. It is not sent later by itself. Closing the panel keeps the box; quitting the app before the first send loses it.

**A question without AI.** When the card opens, the app checks that the preferred provider's tool is installed. While the check runs, or if it fails, AI counts as available; so does a provider that needs no tool, such as Ollama.

- With no tool, a ready question opens its section of the guide in the browser and is marked with an arrow. In place of the field the card says "AI isn't set up. Questions open the guide." with **Set Up AI**, which opens Settings → AI.
- A tool that is installed but not signed in is known only after sending. The chat shows today's error, and under it **Read in the guide** opens the section of that question. It is shown only for a ready question that failed because the provider is not signed in or did not start, and is gone after the app restarts.

**Inbox.** The reaction "?" leaves the Inbox header. "Which reactions are commands?" is one of the Inbox's questions and opens the cheat sheet in the Inbox directly, with or without AI. When the Inbox is empty the cheat sheet is drawn in it as today.

**Questions.** One table keyed by `SidebarDestination`. Each question names a section of `docs/guide/`; a test fails when the section does not exist. The test cannot tell whether the section really answers: that is read at review, and a page changed by another task of this work keeps its answer.

| Tab | Question | Guide section |
|---|---|---|
| Home | What is on this page? | `features/home.md#how-it-works` |
|  | What is Waiting for you? | `features/home.md#waiting-for-you` |
|  | What should I try first? | `start/first-week.md` |
| Chats | What can I ask here? | `features/ai-chat.md#why-use-it` |
|  | Where do the answers come from? | `features/ai-chat.md#how-it-works` |
|  | What can it change for me? | `features/ai-chat-actions.md` |
| Catch Up | What is a recap made from? | `features/catch-up.md#how-it-works` |
|  | How do I build one? | `features/catch-up.md#build-a-recap` |
| Inbox | What waits for me here, and what doesn't? | `features/inbox.md#what-waits-and-what-doesnt` |
|  | How do I get fewer cards here? | `features/inbox-tune.md#using-it` |
|  | Which reactions are commands? | `features/inbox.md#reaction-commands` |
| Meetings | Where do these meetings come from? | `features/calendar-and-meeting-prep.md#where-events-come-from` |
|  | How do I record a meeting? | `features/meeting-recording.md#using-it` |
|  | What does Prepare do? | `features/calendar-and-meeting-prep.md#what-prepare-reads` |
| Targets | What is a target for? | `features/targets.md#why-use-it` |
|  | How do I split a target into steps? | `features/targets.md#how-it-works` |
|  | What can the assistant do with it? | `features/targets.md#how-it-works` |
| Workbench | What is a workbench for? | `features/workbench/README.md#why-use-it` |
|  | How do I start one? | `features/workbench/README.md#using-it` |
|  | An agent asked me something. Where do I answer? | `features/workbench/asks.md#find-your-asks` |
| Automations | What can I automate? | `features/automations-recipes.md#the-templates` |
|  | How do I make one? | `features/automations.md#make-one` |
|  | Can it send or change things without asking me? | `features/automations-safety.md#what-a-run-can-write` |
| Digests | What gets a digest, and when? | `features/digests.md#how-it-works` |
|  | How do I leave a channel out? | `features/statistics.md#how-it-works` |
| People | Who gets a card? | `features/people.md#how-it-works` |
|  | How do I stop a card for someone? | `features/people.md#using-it` |
| Memory | What does it remember? | `features/memory.md#how-it-works` |
|  | How do I correct it? | `features/memory.md#using-it` |
| Statistics | What does Mute for AI do? | `features/statistics.md#how-it-works` |
|  | How do I stop syncing a channel? | `features/statistics.md#using-it` |
| Connections | What does each source give me? | `concepts/sources-and-accounts.md#what-each-source-gives` |
|  | What happens if I remove an account? | `concepts/sources-and-accounts.md#what-removing-an-account-does` |
|  | What leaves my Mac? | `concepts/privacy.md` |
| Usage | What do these numbers mean? | `concepts/ai-providers-and-cost.md#where-to-see-usage` |
|  | How do I spend less on AI? | `concepts/ai-providers-and-cost.md#what-drives-cost` |
| MCP Server | What is the MCP server for? | `features/claude-code-integration.md#why-use-it` |
|  | How do I connect Cursor or Codex? | `features/claude-code-integration.md#install-for-another-client` |
|  | Can it change my data? | `features/claude-code-integration.md#let-your-agent-organise-your-targets` |
| Notifications | How do I turn one kind off? | `features/notifications.md#choose-where-each-kind-goes` |
|  | How do I silence everything for a while? | `features/notifications.md#pause-or-quiet-your-notifications` |

**Ways considered.** Opening the ⌘/ chat with the questions inside: less code, but ⌘/ resumes the last chat, so a question would land in a work conversation. A "?" in each tab's header: sixteen edits, and no common place, since the Inbox and Automations have their title over the left list, Home's scrolls away and Statistics has none. A common strip over every tab: one place, but it takes a line of height everywhere.

### 4.2 Short brief

At most three lines about the owner's own work, each with a reason and one action; the rest is behind **What else happened**, unchanged. Go computes them from the stored brief and the live records when it builds the feed, so the Mac and the phone match. The rules, texts, failures and decisions D80–D83 and C80–C83 are in [the short brief's design](2026-12-30-short-brief-design.md).

## Contracts

| Contract | Change | Approval |
|---|---|---|
| `TGT-BRIEF-02` | brief on Brainstorm (in the sheet or on the target's page), not on Enter | asks #3264, #3265, #1556 |
| `TGT-BRIEF-01` | one clause added to axis 3: the owner's trust setting does not apply while the chat's brainstorm is open. The guards are unchanged | ask #1570 |
| `TGT-BRIEF-03` | strengthened: while a chat's brainstorm is open, an `execute` block is a pending card too, and a trusted write tool waits for Approve. Everything else in it and its guards stay | ask #1570 |
| `PURGE-02` | extended, not weakened: a wipe also cleans the Inbox rules (1.1) | ask #1588 |
| `PURGE-02` | note: the remembered row of an event the wipe already keeps stays with it under account 0 (C73) | ask #1683 |
| `FOLDER-01` | one-time exception in the text; the guard is unchanged | ask #3265 |

New contracts, written into `docs/inventory/` with their guards:

- `INBOX-10`: a folded item is counted, can be opened, never notifies, and is never deleted by a rule. `top` wins. A direct message is folded only by its sender's name.
- `INBOX-11`: the fresh start runs once, whole or not at all, and never touches an approval.
- `MODULE-01`: a module that has produced something is never shown as not set up and cannot be removed.

Unchanged and checked: `APPROVAL-01`, `INBOX-02`, `INBOX-05`, `INBOX-09` (the watermark is not written by the fresh start), `BGAI-01`, `BGAI-02`, `LOCAL-01`, `LOCAL-02` (the draft's call and command are classified), `FEAT-01`, `FEAT-02`, `FEAT-04`, `AUTO-04`, `AOH-01`, `CHAT-01`, `CHAT-04`, `LEARN-01`.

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
| `OnboardingStateMachineV2Tests`, `OnboardingConnectPlanTests` | yes | no goal goes through Connect and gets every card (§2.6, D40; ask #1645); the Development cases stay |
| `ComposedTextRedrawTests`, `TargetBriefCenterTests`, `TargetComposerLogicTests` | yes | Enter creates only (D7) |
| `ChatTablesWriteGuardTests` | no | the brainstorm mark is written by `chat.set_brainstorm` in Go |
| `KeyboardShortcutCatalogTests` | only if one of the two lists is left behind | change the catalog and `docs/guide/reference/keyboard-shortcuts.md` together |
| `TargetChatViewModelTests` (the prompt ends with the questions block) | no | the new block goes before it |
| `ActionStripActionsViewTests`, `InboxReadingPaneTests`, `NoOwnerEmptyStateViewTests` | yes | the cheat sheet is opened from the help card |
| `docs/guide` size and link tests | maybe | keep pages under 8 KB |

A guard is never relaxed to pass. If one listed as "no" fails, stop and ask the owner.

## Promises and their tests

Each row becomes at least one task check in the plan. Tests use fake clocks and never wait in real time.

| # | Promise | Part | Test |
|---|---|---|---|
| P1 | Matching follows 1.2 in full | 1 | `internal/inboxrules`: table test with the mixed-sender channel item, the mixed-sender thread item and both direct-message cases |
| P2 | An item always follows the current rules, whoever commits last | 1 | both orders of save and detector write; daemon start repairs a stale result; items written by the host under older rules are re-matched when the handback ends; the host re-matches when new rules reach it |
| P3 | A stale save writes nothing | 1 | two saves with one revision |
| P3b | Weak data gives no guess | 1 | one burst, one thread of five people, one incident hour, 15 days old: none; steady answers on 2 days: shown |
| P3c | A rule that can't be read can be seen and removed, and stops nothing | 1 | `inbox.setup.get` marks it; a save that holds it keeps its lists byte for byte; with two of them each can be removed |
| P3d | Only the Mac app saves the setup | 1 | the hub, a socket caller that is not the app: refused, every table the same; the app: saved |
| P3e | A guess never repeats or contradicts a saved rule | 1 | a `top` and a `fold` rule naming the person, the channel, the project: no guess |
| P3f | Everyone who wrote to the owner can be named in a rule, within the limits | 1 | a person not answered is in the list; 100 mail senders and 50 people in Slack: all 50 people and 15 addresses are there; with mail alone, 15 addresses; `no-reply` addresses are not |
| P2a | Nobody's message is folded because of a neighbour's | 1 | a thread by two people, in one cycle and in two; two items of one thread merged; a channel item of more than 20 messages; an item from before the update that gets a new reply; a rule with an unreadable list |
| P2b | Matching again makes nothing new, unread or younger | 1 | `read_at`, `updated_at` and the archiving after a rule change |
| P3a | The people and channels of a wiped account leave the Inbox rules, and no rule grows wider by it | 1 | accounts 1 and 11; a rule of one account, of two, and one with no names; an address seen in one mailbox and in two; rules with an id and an address saved while the wipe runs, and after half of the messages are gone; not valid JSON; a save from a screen opened before the wipe, with and without saved rules; a second run |
| P4 | Folded: counted, opens, not in badge, no notification, not deleted | 1 | feed, count and fingerprint cases; Home's Swift and Go queries on one fixture |
| P4a | An item the rules no longer fold is in the Inbox the moment the rules are saved, before any sync | 1 | the feed built after a rule is removed, with the card still the old one, for an unread and a read item: one row in the card of "Waiting for me", group `waiting`, counted once in the card, the folder and the badge; the same rows after the next run; the card closed by Done and by Dismiss before that; no Done and Dismiss on the card, open or closed before, until the next run, and both back after it; with 250 open items of the longest texts 200 rows and a document under the 128 KB a card may have; an edited copy is not rebuilt |
| P4b | A `top` message is first among Home's messages and moves no approval or reminder | 1 | `HomeWaitingModelTests`: a mixed list with and without rules; approvals and reminders at the same places, also under the row cap |
| P4c | The brief's list has no folded item and starts with `top` ones | 1 | `GetInboxItemsForBriefing` with 20 newer folded items and one older `top` |
| P4d | Rules leave other automations' cards as written | 1 | a card of the owner's own automation with a folded row: blocks byte-equal, the row not counted |
| P4e | With "Waiting for me" or attention detection off there is no folded group; on again, it is back | 1 | the feed in both states |
| P4f | Folded items are marked where every item is listed | 1 | `list_inbox` and `watchtower inbox`, text and JSON |
| P4g | An older phone draws the folded card with nothing waiting | 1 | a card of an unknown group lands in Today or Earlier, waiting 0, outside the badge |
| P5 | Rules never hide an approval | 1 | `TestApproval01_*` with a rule that would match everything |
| P6 | Setup saves nothing before Looks Right, on every failure in 1.5 | 1 | CLI writes no row; view model per failure; app quit mid-call |
| P7 | The model cannot introduce an unknown person or channel, nor pick one of two namesakes, nor put another listed person in the place of the one named | 1 | draft parsing with foreign numbers and broken JSON; “Boris” with Bogdan's number: nobody else → no rule and the "may be" line, a Boris in Slack → Boris; two people of one name; a name found only in Slack |
| P8 | The setup call respects On This Mac Only and needs no background consent | 1 | CLI tests with the source ticked and with consent off |
| P9 | A chat's button only opens the screen | 1 | `NavLink` cases: long text, control characters, other parameters; no write on open |
| P10 | The fresh start deletes exactly the list | 1 | a database with a row in every table; compare every table before and after |
| P11 | Whole or nothing, once, retried | 1 | a fault at each statement; a second start after success; process killed before commit |
| P12 | Old things do not return; unseen ones arrive | 1 | for each of Slack, Gmail, IMAP, Google calendar, CalDAV, ICS, Jira issue, Jira comment, Linear issue, Linear comment: stored before `T` gives nothing, also after a re-sync that rewrites `synced_at`; dated before `T` (and after the watermark) and stored after it gives an item. For Jira and Linear issues: changed after `T` gives an item. For calendar events: moved or newly addressed to the owner after `T` gives an item, and so does a stored status that became `cancelled` (the detector alone: the syncs store none, §1.7); a new title, a new `updated_at` or the owner's answer gives nothing; an unknown owner email at `T` gives nothing for old events once it is known. For comments: an edit after `T` of one stored before it gives nothing. A calendar with no account does not fail the fresh start. One more with a watermark frozen long before `T`: a Slack message posted 3 days before `T` and stored after it arrives. An event moved after `T` and moved back arrives. A reaction added after `T` arrives. The Slack cases run through a real sync, not only through written rows, one by search and one by a full download. `backfill-mentions` brings a mention that history loading stored after `T`; the daemon's own run of it brings nothing for an account whose history finished loading before `T`, also beside an account that finished after it |
| P13 | A run that started before the second of `T` leaves no card; one that started in that second or later keeps it (changed by C140 of [the fresh start](2026-12-31-fresh-start-design.md)) | 1 | runs committed after the deletion, started one second before `T` and in the second of `T`; a system card |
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
| P23 | Goals start empty; the ticks and the Customize switches survive quitting. With none chosen Connect is still shown with every allowed source, and Home is not empty after it. A second run keeps what is on; a finished install with no record of goals reads as before, and one that saved an empty choice stays empty | 2 | onboarding model, state machine, Connect plan and step, launch, Home |
| P24 | Create keeps every character and calls no AI itself (the page's Next step is D13) | 3 | one line, many lines, a 300-character first line cut at a word; a provider that fails the test if called |
| P25 | Brainstorm creates first and never applies by itself | 3 | an `execute` reply becomes a proposal; a trusted write tool waits for Approve; restart in between; no provider; End Brainstorm brings the ordinary behaviour back, and a failed End keeps the line; the proposed text is in the reply, also after a restart, and is left out only on an exact match; a sub-target's Intent is shown too; a held `execute` shows the "NOT applied" notice; a mark that cannot be read asks, in Go and in Swift; an Intent edited meanwhile is not overwritten |
| P25a | Every other chat, automation and Watchman check-in decides as before | 3 | `resolveTrust` over the same calls with no mark, with `accepted`, with a conversation that has no row, on the automation surface and in a check-in: the answers are those of today; an ordinary target chat's prompt, reply text and `execute` are unchanged |
| P25b | Only the accepted text or End Brainstorm ends it | 3 | an accepted due date or sub-target, or another target's text, keeps the mark, and the next `execute` is still a proposal; the accepted text ends it, alone and inside Approve all |
| P26 | The same "?" in one place on every tab, with one to three questions, each with an existing guide section | 4 | a test over all `SidebarDestination` cases, menu open and folded; every section is looked up in `docs/guide/` |
| P27 | The cheat sheet opens without AI | 4 | no provider connected |
| P28 | At most three lines, each with a reason and a working action | 4 | Go cases: none, many, duplicates, a deleted record; the same fixture on Mac and phone |
| P29 | A record that left the database and came back still counts as old | 1 | delete and store again a mail, a Google event, a Google event whose time was moved before `T`, and an ICS event without LAST-MODIFIED whose DTSTAMP changes on each export; removing one account deletes only its own rows; an event with a recording stays old when its Google account is removed or wiped, and when another account takes the calendar; a CalDAV row maps to the host's account id |
| P30 | More than 20 rules cannot be saved, and the owner sees why | 1 | draft of 22; the save command refuses 21 |
| P31 | The clearing is never silent and keeps what was set up while it waited | 1 | rules saved while `pending`, then the clearing: rules and state equal, the line is shown; a failed one shows its reason |
| P32 | After Create and Brainstorm the owner lands where part 3's table says | 3 | one case per row and column of the table; the list scrolls to the row; a filter that hides it; the digest's line and its Open |
| P33 | Brainstorm is on an open target's page, with or without chats, and sends what is there now | 3 | an open, a done and a dismissed target; an Intent still being typed; a save that fails; disabled while one waits or runs |
| P34 | Brainstorm never enters an existing conversation | 3 | an empty chat is used; beside a conversation a new tab opens, and the old chat's messages, mark and running reply are unchanged; the names of C13; the tab cannot be created |
| P35 | A help question never enters a work chat and never changes a draft | 4 | a work chat open, answering, with messages queued and a draft: the queue goes on by itself; the new-chat screen with a draft, when help is used for the first time in a launch, and after a restart; the help chat fresh, 2 hours old, deleted, open in Chats; Chats and ⌘/ open the work chat afterwards |
| P36 | A ready question gives something with no AI | 4 | no tool: the guide opens and no chat call is made; not signed in: the link under the error; the check fails or is still running; Ollama |
| P37 | A question that cannot be sent is not lost | 4 | the chat unreachable with a fresh help chat, with none, with an old one: the question is in the help box, the work draft is unchanged, nothing is sent on reconnect; Open in Chats with text and with queued messages: both are in the chat's box in the tab; Open in Chats is off with no help chat yet; the help chat deleted, archived and restored under the open panel |
| P40 | A module the organization closed is never offered with Try (D30) | 2 | Slack forbidden, background AI forbidden, one of two sources forbidden; Home, the Inbox line and the tab |
| P41 | Remove never turns off a switch the owner did not agree to (D31, C30, C33) | 2 | Tracks and Track my threads in both orders; Catch Up leaves Slack Digests on; the dialog's three answers; Attention detection stays on after Digests is removed with its dependants; the line about Jira comments, with and without Jira, with Stream Digests already off, and with no dependants; one dialog for two switches, Cancel before the first; a failed list of dependants |
| P42 | "Getting ready" is said only when something will come without the owner, and always when it will (C31, C34) | 2 | no consent; Slack Digests off; Jira without a chosen board; Slack Live only; Idea finder with no source at all; Digests with only mail, only Jira and only Linear |
| P43 | Nothing is drawn from a guess (C32) | 2 | each of the four reads missing in turn, and failing |
| P44 | A Remove that failed half-way says so and can be finished | 2 | the second switch of Digests and of Morning brief fails; Remove again; Try after it |
| P50 | The check screen says exactly what each rule will do, and offers none that does nothing | 1 | labels made from the rule, the model's own ignored; every shape that never matches, tried against `Match` |
| P51 | A name is found however it is written, or the screen says why not | 1 | a declined Russian name, other Latin spellings, a Latin name for a Cyrillic profile, one person in two workspaces, two people of one full name in two workspaces, nobody, people not loaded yet; a channel and an address that are not in the list (C54), and an address the owner did not write |
| P52 | Important is never lost | 1 | the model skips it; a narrower `top` rule names it; the words fold the same person; no words at all |
| P53 | The rules are what the owner meant | 1 | ten neutral phrases, Russian and English, tried by hand on Claude and on Codex with invented names; the table goes with the task's review |
| P54 | Words that are too long are refused, not cut | 1 | 4,000 and 4,001 characters: the command and the screen |

## Documents changed with the code

- `docs/features/`: new `quiet-start.md` with its summary in the README and its line in `CLAUDE.md`; updates to `inbox-core.md`, `inbox-folders.md`, `target-brief-chat.md`, `feature-manager.md`, `first-run.md`, `onboarding-v2.md`, `in-app-help.md`, `always-on-hub.md`, `attention-detection.md`, `revoke-purge.md`, `history-backfill.md`.
- The app's own shortcut list (`KeyboardShortcutCatalog`) and `docs/guide/reference/keyboard-shortcuts.md`: Return is "Create (new target)", ⌘Return is "Brainstorm (new target)".
- `docs/inventory/`: the contracts above, `PURGE-02` in `account-purge.md` among them.
- `docs/guide/`: Inbox, new target, first run, help. The release notes say plainly that the Inbox is cleared.

## Order and gates

Four parts, as in the design. Parts 2, 3 and 4 can start at once on different computers, except what waits for the migration. Shared edges:

- The migration is one task, first, for parts 1, 2 and 3 together. In part 3 the sheet and the target's page do not need it; the brainstorm mark does. No other task adds a migration file. If a later task finds a column missing, it is added to this same file, with the snapshots, before the umbrella is merged to `main`; never after.
- The Inbox's "Not set up" line needs parts 1 and 2.
- The fresh start is the last task of part 1.
- The "?" task removes one button from the Inbox header, which part 1 also touches. Neither waits for the other; whoever merges second keeps both changes.

The umbrella is not merged to `main` in pieces: a release with the fresh start but without setup would leave an empty Inbox. Each task runs only its package's tests. The full set of CI jobs runs once before a task merges into the umbrella, and once on the umbrella before its PR.

The fresh start is tried on a **copy** of a real database before the PR, never with a repo-built binary on the live one.

## Not in this work

New sources or detectors, AI ranking, a user-facing erase, setup from the iPhone, changes to workbenches or to Watchman's decisions, and a rule like "only when something breaks".
