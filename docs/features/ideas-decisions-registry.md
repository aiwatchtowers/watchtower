# Ideas and decisions registry

Watchtower finds ideas, decisions and facts in Slack, mail, Jira, Linear, meetings and the owner's AI chats, and keeps them in one registry. The owner judges the ideas; decisions are a quiet journal.

Contracts: IDEA-01..05 in [ideas.md](../inventory/ideas.md). Specs: `docs/superpowers/specs/2026-08-07-ideas-registry-design.md`, `docs/superpowers/specs/2026-08-08-ideas-backfill-design.md`, `docs/superpowers/specs/2026-08-12-decisions-split-cross-source-digests-design.md`, `docs/superpowers/specs/2026-10-24-chat-knowledge-design.md`.

## Two stages

Stage 1 is cheap and runs over all material. Stage 2 is one strong-tier call over what stage 1 found.

**Stage 1**

- Slack and meetings cost no call of their own: the prompts `digest.channel` and `meeting.recap` return an optional `ideas` array next to `decisions`.
- `ideas.digest_email` reads each mailbox (Gmail, IMAP, Outlook) and `ideas.digest_jira` reads changed issues with their comments (Jira and Linear). Both are light tier and write rows of `stream_digests`.
- AI chats have no stage 1: their turns go straight to stage 2.

**Stage 2**, `ideas.consolidate` (`internal/ideas/consolidate.go`)

- It reads stage-1 material above the floors, a part of the registry and the owner's earlier verdicts. It returns `new_idea`, `new_decision`, `new_note` and `attach_mention`. Go checks and applies them in one transaction.
- The source of a mention comes from its checked ref, never from what the model says (IDEA-02).
- `new_note` (a fact) is accepted only when all its refs are chat refs.
- A mined decision is born `active`, an idea `proposed`.

## When it runs

- The stream digests are their own daemon phase (`phaseStreamDigests`), on with `streams.enabled` (default on) every `streams.interval_hours` (6). They do not depend on `ideas.enabled`, because the Digests tab shows them too. The sync of Jira comments also follows `streams.enabled` (`jiraCommentSyncEnabled`), and the Inbox's Jira mentions need it.
- Stage 2 is the built-in automation **Idea finder** (`idea-finder`, `phaseIdeaFinder`, after the stream digests). It needs `ideas.enabled` (default on) and runs every `ideas.mine_interval_hours` (6; **Every** on its card, 1–24 h). Its prompt is edited on the card. When the built-in is not active, the older `phaseIdeas` runs instead ([built-in-automations.md](built-in-automations.md)).
- A run that failed before the model call still counts for the interval, so it is not tried again on every cycle (`stampIdeasIfNotRan`). A run that has to wait for the model does not count, and is due again in the next cycle.
- Other settings: `ideas.max_comment_issues_per_sync` (50 issues a sync get their comments fetched) and `ideas.max_prompt_chars` (60,000).

## Floors

A floor is the point up to which a source has been read. A run moves a floor only past rows that were really in the prompt, so a cut prompt loses nothing (IDEA-01).

| Floor | Column | First value |
|---|---|---|
| Slack digests, stream digests, meetings, chats | `workspace`: `ideas_digest_floor`, `ideas_stream_digest_floor`, `ideas_transcript_floor`, `ideas_chat_floor` | The newest row at the migration, so history is not mined |
| Mail | `ideas_email_floor` of `google_accounts` and `email_accounts` | Set on the account's first run, from its newest stored message |
| Jira, Linear | `jira_accounts.ideas_jira_floor`, `linear_accounts.ideas_floor` | Set on the account's first run |

- Turning ideas on again in the Feature Manager moves the chat floor to now.
- An item that the *local* model fails three times is passed over ([local-only-raw-data.md](local-only-raw-data.md)).

## Data

- `ideas`: `kind` is `idea`, `decision` or `note`. Statuses: `proposed`, `active`, `not_now`, `rejected`, `converted`, `dropped`, `merged`, `superseded`, `reversed`. Items are linked (`similar_to_id`, `merged_into_id`, `superseded_by_id`, `converted_target_id`), not deleted by the miner (IDEA-03).
- `idea_mentions`: where an item was said. Go looks a ref up before it writes (`applyConsolidateOps`), so reading the same material again never makes doubles (IDEA-05).
- `stream_digests` (sources `gmail`, `imap`, `jira`, `linear`; `read_at` for unread) and `jira_comments`.
- `chat_knowledge_artifacts`: pages and files the owner kept from chats. They go to search, not to the registry.

**Writers.** The miner in Go; the owner through the tower commands `ideas.*` (`internal/inboxfeed/screens.go`). Add a new owner's write there and not in Swift. What the owner decided wins: new evidence brings a judged item back for review and never changes the verdict by itself (IDEA-04).

## Mail from IMAP and Outlook

- Gmail and IMAP share one pass (`mailbox` in `internal/ideas/email_digest.go`); only the message table and the floor differ.
- IMAP stores no thread id, so each message is its own thread. Its ref is `imap:<account_id>:<uidvalidity>-<uid>`.
- Only messages of the mailbox's current UIDVALIDITY are read (`imapCurrentEpoch`), so a reset on the server does not mine the same mail twice.
- A mailbox whose address is already read through another account is skipped and logged.
- A stored `ideas.digest_email` prompt that does not mention `imap:` gets one line added that explains the ref (`refPrefix`).

## AI chats

`db.ListChatTurnsForIdeas` picks the turns: the owner's and the assistant's, on the active branch. A ref is `chat:<conversation_id>:<message_id>`.

- **Quiet time.** A turn is read 30 minutes after the last message of its chat. The listing stops below the first message that is still inside this window, in any chat, so one busy chat holds the floor for all. An image that has no description yet holds it too, for up to 2 hours.
- **Left out:** replies with an error; private meetings' chats; Slack Live chats; chats whose text is about the tool and not the work (the list of context types is in that function: add a new kind of chat there if it must not be mined). A `partial` reply is read.
- Go sets the author, the time and the quote of a chat mention, not the model. An image's description is data and never a quote.
- **Approve first.** An item whose evidence is chat only is `chat_born` and born `proposed`, decisions too. Until the owner approves it, it is hidden from knowledge search, `list_ideas`, `get_idea`, `get_task_context`, Catch-Up, `watchtower ideas list` and the Decisions ledger (`db.KnowledgeVisibleIdeaCond`, Swift `knowledgeVisibleSQL`). Only the Inbox shows it. The miner's own prompt still sees it, to avoid doubles.
- **The assistant's words do not come back as facts.** A mention said by the assistant is shown to the owner and hidden from every reader for agents (`db.AgentVisibleMentionCond`, Swift `IdeaMention.isAgentVisible`). This matters because a chat mention can join an active item without a press of the owner.
- **Prefixes.** A message that starts with `решили:` or `decided:` is saved as a decision at once, `факт:` or `fact:` as a fact; both are `active`. The message shows **Saved as a decision** or **Saved as a fact** with **Undo** and **Open in Inbox**. Undo is refused once the item changed. The miner skips such messages. A `code_question` chat has no prefixes.

## Mining the past

`watchtower ideas mine --from <date> [--to <date>]`, or **Find Ideas in Past Messages…** in the Inbox, mines a range (`internal/ideas/backfill.go`).

- The lowered floors live in memory only. At the end each stored floor becomes the larger of its old value and the point reached. So a killed run changes no floor, and the daemon does not mine the range again. With `--to`, the stream-digest floor stays below the first unread digest outside the range, so the next run still mines it.
- It drains stage 1, then stage 2, each for at most 50 rounds, so a slow first stage cannot use up the second one's. The chat floor is not lowered.
- An account whose window is already fully covered by stream digests is not digested again; it still runs its ordinary pass from the stored floor.
- It uses the prompt of the Idea finder's current recipe and writes no `automation_runs` row. `ideas mine` without `--from` runs stage 1 and then the built-in itself.
- **Lock.** `ideas_backfill.lock` in the workspace folder (`AcquireBackfillLock`) lets one of them work: the stream digests, stage 2 or a backfill. The holder renews it every 30 minutes; a lock older than 2 hours is taken over. Who loses the race skips, and the run is `skipped`. A holder removes only its own lock.

## On the Mac

- **Inbox, Idea finder folder** (`InboxIdeaPane`, `IdeaDetailPane`, `IdeasViewModel`): every item but the merged ones. What waits for a verdict stands under **Waiting for you**: proposed ideas and facts, `chat_born` decisions, and judged items with new evidence. An ordinary decision never asks.
- These items count in the folder's number but not in the Inbox badge: `waitingCounts` (`internal/inboxfeed/counts.go`) leaves them out ([inbox-core.md](inbox-core.md)).
- The buttons follow kind and status: **Approve**, **Make a Task** (ideas only), **Not now** (1 week, 1 month, no date; not for facts), **Reject**, **Merge…**, **Activate**, **Drop**; for a decision **Supersede** and **Reverse**.
- `snooze_until` is empty, an owner-local `yyyy-MM-dd`, or in old rows a full ISO time; a reader must accept all three. The row state of ideas inside automation artifacts compares it (`ideaSnoozedClause`, `internal/inboxfeed/counts.go`): a snoozed idea is not open there until that day. A value in another form counts as not snoozed, so that the idea is never lost.
- **+** makes an idea or a fact by hand. A decision is added in **Digests → Decisions**, the ledger with its own unread mark (`seen_at`).
- **Digests** shows Slack digests, stream digests and meeting recaps by day.
- **Discuss** is a chat about one item (`IdeaChatSurface`, context type `idea`, [embedded-chat.md](embedded-chat.md)).

## Go and Swift

| Go | Swift |
|---|---|
| `CountIdeasForReview` | `IdeaQueries.fetchForReview`, `countForReview` |
| `KnowledgeVisibleIdeaCond`, `AgentVisibleMentionCond` | `knowledgeVisibleSQL`, `isAgentVisible` |
| `ideas.ParseKnowledgePrefix` | `KnowledgePrefix`; shared cases in `internal/ideas/testdata/knowledge_prefix_cases.json` |

## Code

`internal/ideas/` is the pipeline, `cmd/ideas.go` the commands (`ideas mine`, `ideas list [--kind --status]`), `internal/tools/ideas.go` the agents' tools `list_ideas` and `get_idea`. A chat's marks come from `internal/chatengine/parts.go`.

## Limits

- Mining the past makes no stream digests for Linear.
- Of an issue's new comments only the newest 20 are read. The floor then passes the issue, so the older ones are never read (IDEA-01).
- IMAP messages are not grouped by subject.
- Nothing tells the owner that an item became searchable after a late **Approve**.
- A reply that still streams after 30 minutes may be read before it ends.
