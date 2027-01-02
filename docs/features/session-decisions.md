# Session decisions journal

A workbench session reports the calls it makes on the owner's behalf with the `record_decision` tool. The owner reads them live and at the session's end, filters them by who decided, and can open a **Discuss** chat on any one. The journal is what agents report, not a complete log.

- User view: [session report](../guide/features/workbench/session-report.md). Specs: [session decisions](../superpowers/specs/2026-12-04-session-decisions-design.md); the Watchman chat's writer: [Watchman the manager](../superpowers/specs/2026-12-29-watchman-manager-design.md) §5.7.
- Contracts: **SDEC-01** (who decided is derived by Go) and **SDEC-02** (append-only) in [workbench](../inventory/workbench.md).

## Data

Table `session_decisions`, Go side `internal/db/session_decisions.go`.

- `workbench_id` cascades. `session_id`, `target_id` and `ask_id` become NULL when their row goes, so the journal outlives them; the Desktop then shows "session removed".
- `decided_by` is `owner`, `watchman` or `agent`. `decision` has 1 to 200 runes on one line; `why`, `if_wrong` and `owner_quote` at most 300 each.
- UNIQUE `(session_id, decision)`.
- There is no update and no delete. The folder merge only re-keys `workbench_id`.

## Writer 1: `record_decision`

`internal/tools/workbench_decisions.go`, on the `project` surface, applied at once with one `agent_actions` row.

- The call must come from a session of this workbench. Naming `decided_by` is refused.
- Texts are trimmed and whitespace runs become one space. A text over its cap is refused, never cut.
- The target is `target_id` (checked against the workbench), else the session's bound target, else none.
- **Who decided** is derived once, at write:
  - `ask_id`: the ask must be filed by this session and answered. Open, withdrawn and dismissed asks are refused. It gives `watchman` when the twin wrote the answer (`db.WatchmanWroteAskAnswer`), else `owner`.
  - `owner_quote`: found in the owner's messages (below) gives `owner`; not found is refused.
  - Neither gives `agent`; both together are refused.
- **A repeat** of the same `(session, decision)` writes nothing and returns the stored row with `duplicate: true`. Its evidence is not checked again, because a transcript may be gone by then.

### How a quote is matched

`sessionOwnerTurns` (`cmd/workbench_session_feed.go`) reads every transcript that the tab had, Claude and Codex, so a resume or `/clear` loses nothing. `internal/sessionfeed/owner_quote.go` matches. SDEC-01 holds the exact rules; the ones to keep in mind:

- **A false refusal is accepted, a false `owner` is not.** When you change a rule, keep that side.
- Only the owner's entries count, never a subagent's transcript. A record that holds a Watchtower or agent line **anywhere** is no evidence (`typedByOthers` over the `watchtowerMarkers` table), because a delivered line is pasted beside the owner's draft with no line break. The one exception is a record that opens with a Watchman journal correction: the text after its last `My correction: ` counts.
- A record with any harness block (`<system-reminder`, `<task-notification`, `<teammate-message`) is no evidence (`Entry.harnessContent`). The check reads the raw text before any strip: a quoted body can close a block early and open it again, so no strip can tell the two apart.
- A quote is a run of whole words of one turn: at least 3 words, or the whole turn. Case is folded. Punctuation is trimmed only from tokens with a letter or digit, so `retries > 3` never matches `retries < 3`.
- **Launch prompts never count:** the first owner turn of every conversation and any turn equal to one by any of three letters-and-digits fingerprints (`launchKeys`).
- When the quote is not found, the refusal names a missing transcript.

**What `owner` means here:** the cited evidence came from the owner. It does not prove that he approved this exact text, and an agent with a shell can write a user line into its own transcript. So it is not a security boundary. The row shows its source (the ask link or the quote) for the owner to judge.

## Writer 2: the Watchman chat

`watchman_decision_record` (`internal/watchmangoal/actions.go`) records a decision that the owner states in a goal's chat. `RecordOwnerChatDecision` writes a row with no session, the goal's target, `decided_by = 'owner'` and the fixed `why` `OwnerChatDecisionWhy`. That `why` marks the row (`OwnerChatDecisionSQL`), because a row of a deleted session has no session either.

- **The owner's words: the whole message or nothing** (`ownerQuote` in `owner_words.go`). The quote is stored only when it equals the owner's whole message that opened this turn and that message has at most 300 runes. Equal is exact after trimming the ends and reading CRLF as LF. What is stored is the store's text, not the model's copy.
- **Anything else** (a part, a longer message, a paraphrase, an earlier message) records the decision with an empty `owner_quote`. Nothing is cut out of a message, so no rule has to find a negation or a quotation beside the quote. Only an empty `owner_quote` argument is refused.
- **A card's reply** starts with "Answers:", which is the app's text, so it is never stored whole. Go takes the card's questions off in order, exactly as `ChatQuestionAnswer.format` writes them.
  - A quote equal to one whole answer is stored: exactly one option's label, or the text after the app's "Other: " when no label of that question holds "Other: ".
  - Several picked options, options beside typed text, words added to the reply, a question left out, or a line break in a label or question store nothing.
- **A message with the app's text** (a line of Watchtower's or another agent, a `<pasted_content …>` mark, a skill line, a `REFERENCED:` line, commented passages) stores nothing. A plain-text paste is not detected and counts as the owner's.
- **Whose turn:** any turn that the owner's message opened, from the phone too. A check-in is refused twice: the tool is in neither list of its writes, and the turn's origin is checked. The owner's rerun of a check-in, a message with files only, and a chat built on Live Slack answers (LIVE-01) are refused. The check runs at the call and again on Approve.
- The action's card shows the decision only, never the model's quote, which nothing has checked yet.
- **The same decision** is compared per goal, without case and spacing. The first row's id comes back with `already_recorded: true`, and that row keeps the quote it was written with. The read and the insert are one write transaction, because the UNIQUE key does not cover a row without a session.
- The goal's progress counts these rows and shows today's as "You: …"; the chat's data block carries the newest 50 as `owner_decisions`.

## Around it

- `finish_session` adds `decisions: {total, owner, watchman, agent}` (`reportDecisions`), and `decisions_hint` when there are none. It never blocks the finish; a failed count only drops the keys.
- The `watchtower-workbench` and `watchtower-flow` skills tell the agent when to record.

## Desktop

- `SessionDecisionsList` with `SessionDecisionsViewModel` (a GRDB observation plus a 5 s reread, for writes from other processes), newest first. Code in `WatchtowerDesktop/Sources/Views/Workbench/Decisions/`.
- It shows in the Session tab, in the target panel (a group shows only its own decisions, not its children's), and on the workbench's page `SessionDecisionsScreen`.
- **Presence:** while a page screen covers the workspace, `ownerPresenceScreen()` reports `.other`, so a session's question goes out as an ask, not as chat text (PROJ-13).

## Discuss

- Built like the "Not clear?" chat ([ask-explain-chat.md](ask-explain-chat.md)): `context_type = 'session_decision_discuss'`, `context_id = "<workbench>:<decision>"`, purpose `decision.discuss`, surface `SessionDecisionDiscussSurface` with `.draftOnly`, strong tier.
- It reads the decision's session folder, else the workbench's first live folder, when the provider reads folders. The decision, the ask and the target go into the prompt as fenced data.
- `SessionDecisionDiscussCenter` keeps the chats app-wide, so leaving the list never stops a reply.
- Deleting the workbench removes the chats and their queued drafts (`deleteWorkbenchSessionDecisionDiscussChats`, exact `<id>:` prefix); the folder merge re-keys them.
- The chat stays out of chat history, chat artifacts, chat knowledge and memory. Session decisions never enter the `ideas` registry, knowledge or search.

## Failures

- **Host dies mid-call:** one insert, so the row exists or not. A retry is safe through the UNIQUE key.
- **Merge against insert:** an insert after the merge finds the source workbench gone; the tool errors and the agent retries in the merged workbench.
- **Unreadable transcript:** a call with `owner_quote` is refused with the reason. The agent records without it or with the ask.
- **The Watchman tool fails:** its action row is `failed`, nothing is shown as recorded and no count moves.

## Limits

- The owner's first message after `/clear`, and any message equal to a launch prompt, cannot be quoted. Slash-command turns count as owner turns.
- An answer that only parks an ask reads as `watchman`. So does an owner's answer whose note starts with Watchman's park text.
- A replay of a deleted conversation's launch prompt is not known as a launch: the fingerprints come from the transcripts that still exist.
- The transcripts are parsed up to 3 times per quoted call.
- Discuss replies are mined for coach instructions (`ListOwnerChatTurnsSince`).
- `chat.new` does not check that the decision belongs to the workbench.
- The Mac's list shows a Watchman chat's decision as one whose session is gone. Mac only; no "reverse" action.

## Guards

SDEC-01 and SDEC-02 list their tests. Also `cmd/actions_registry_test.go` and `internal/mcp/workbench_test.go` (the tool lists), `TestMergeCoversEveryWorkbenchKeyedTable`, and `SwiftDeletingRowsGuardTests` (PROJ-17: sessions being deleted read as removed).
