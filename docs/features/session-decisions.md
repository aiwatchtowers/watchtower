# Session decisions journal

Board #2640; spec `docs/superpowers/specs/2026-12-04-session-decisions-design.md` (owner approved in ask #2123). A workbench session reports the calls it makes on the owner's behalf with the `record_decision` tool. The journal is agent-reported, not exhaustive: a decision appears only if the agent calls the tool, and `finish_session` only nudges when a session recorded none. The owner reads those calls live and at the session's end, filters them by who decided, and opens a **Discuss** chat on any one of them. Contracts: SDEC-01 (who decided is derived by Go) and SDEC-02 (append-only) in `docs/inventory/workbench.md`.

## Data

Migration `00219_session_decisions.sql`, table `session_decisions` (mirrored in `schema.sql`, `TestAllTablesExist`, the schema golden and `TestDesktopTestSchema`):

- `workbench_id` → `projects` ON DELETE CASCADE; `session_id`, `target_id`, `ask_id` ON DELETE SET NULL (the journal outlives the session, the target and the ask; a row whose session is gone reads "session removed").
- `decided_by` CHECK IN (`owner`, `watchman`, `agent`); `decision` (1-200 runes, one line), `why` and `if_wrong` (at most 300 each), `owner_quote` (at most 300), `created_at`.
- UNIQUE `(session_id, decision)`; indexes `(workbench_id, created_at DESC)` and `(session_id, created_at)`.
- The folder merge re-keys `workbench_id` (a plain `opMove` entry of `mergeTables`); it never drops or dedupes.

Go side: `internal/db/session_decisions.go` (`InsertSessionDecision`, `FindSessionDecision`, `GetSessionDecision`, `CountSessionDecisions`, `RecordOwnerChatDecision`). There is no update and no delete (SDEC-02); rows leave only with their workbench (cascade), and a deleted session keeps its decisions.

## The writer: `record_decision`

`internal/tools/workbench_decisions.go`. Surface `project`, `AccessWrite`, applied at once, one `agent_actions` row like every write tool. Arguments: `decision`, `why`, `if_wrong`, `ask_id`, `owner_quote`, `target_id`, `reason`. There is no `decided_by`: a call naming it is refused.

- **Session.** The call must come from a session of this workbench ("record_decision works only inside a workbench session").
- **Texts.** Trimmed, whitespace runs (newlines too) collapsed to one space; an over-cap text is refused with its cap, never truncated.
- **Target.** `target_id` if given (checked against the workbench), else the session's bound target, which may be none.
- **Who decided** (derived once at write, SDEC-01):
  - `ask_id`: the ask must be of this workbench (not an automation's) and filed by this very session, and answered. An open ask is refused ("record it after the answer"); so are a withdrawn one and a dismissed one (it settled nothing). `db.WatchmanWroteAskAnswer` true, meaning the twin wrote the answer (a question answered, a review approved or sent back, a park or hand-back text), gives `watchman`; any other answer gives `owner`.
  - `owner_quote`: verified against the owner's messages, see below. Found gives `owner`.
  - Neither gives `agent`. Both together are refused (one source per decision).
- **Duplicate.** A second `(session, decision)` writes nothing and returns the stored row with `duplicate: true` and the stored `decided_by`, without checking its evidence again (a transcript may be gone by then). A retry racing its first attempt hits the UNIQUE key the same way.
- **Result.** `{id, decided_by, duplicate}`.

### The owner quote

`cmd/workbench_session_feed.go` (`sessionOwnerTurns`, `launchTurnDropped`) reads every transcript the tab had (the ids in `terminal_session_agent_sessions`, so a resume or `/clear` loses nothing; Claude and Codex alike) and `internal/sessionfeed/owner_quote.go` matches. Rules:

- Only owner entries count, never agent, Watchtower, brief, peer, event or ask-answer lines, and never a subagent transcript. The lines Watchtower types into a session parse as Watchtower entries by their fixed prefix (`Review round #`, `Spec review of ask #`, `Owner's thread on spec review ask #`, `From a Watchtower code question:`, `Watchman: `, `[Message to `), as do ask answers (`Ask #N answered`) and agent messages (`[Message from`, `[Sub-session`). On this path only (the feed shows them as before), `OwnerTurns` reads each owner entry with its bracketed pastes (`<pasted_content …>`) unwrapped. **A record containing any Watchtower or agent marker anywhere is never owner evidence (false refusals accepted):** a delivered line is pasted at the cursor beside the owner's draft with no line break (PROJ-12), so the check is a substring search over the classifier's own marker table (`watchtowerMarkers`, plus `[Message from #`, `[Sub-session #`, `Ask #N answered `, the brief, notices; `typedByOthers`), a teammate envelope and a `!` command's `<bash-stdout>`/`<bash-stderr>`. The one cut: a record that opens with a Watchman journal correction and holds no other marker keeps only the text after its last `My correction: ` (its question and choice come from an agent's ask); a correction anywhere else drops the record. **A record that carries any harness block (reminder, task notification, teammate message) is never owner evidence; false refusals accepted.** The check runs on the raw record text, before any strip, trim, envelope unwrap or slash-command rewrite, in every dialect (Claude Code, Codex paginated and legacy): any `<system-reminder`, `</system-reminder>`, `<task-notification`, `<teammate-message` or the teammate envelope lead anywhere taints it (`Entry.harnessContent`). No strip can tell the owner's words from a harness block whose quoted body closes it early and reopens it. The feed still shows such a record as before. The launch check below reads the whole text first.
- A quote matches a run of whole words of one owner turn. It needs at least 3 words, or it must equal that whole turn (a bare "ok" counts only when the message was exactly that).
- Words are compared with Unicode case folding (`STRASSE` matches `Straße`). Prose punctuation (opening quotes and brackets, closing marks) is trimmed only from tokens that hold a letter or digit. A token with none (`<`, `>`, `=`, `*?`, `Ⓐ`) is kept verbatim, case included, must match and is no word toward the 3, so `retries > 3` never matches `retries < 3`. A token made only of Unicode dashes (category Pd) or an ellipsis is dropped as prose.
- **Launch prompts never count.** The first owner turn of every conversation, and any turn with the same letters-and-digits fingerprint as one is dropped (three fingerprints, any matching: other runes removed inside words, so `Don't` is `Dont`; turned into spaces, so `A->B` is `A -> B`; or all letters and digits run together, so a replay drifted both ways still matches; words case-folded), whoever wrote it (start sheet, work-on prompt, a parent's sub-session brief, Watchman's next start). Accepted cost: the owner's first message after `/clear`, and any message equal to a launch prompt, cannot be quoted. That is a refusal, never a forged owner.
- A missing transcript is named in the refusal when the quote is not found elsewhere; a quote found wins over a missing file.

**What `owner` means.** Only that the cited evidence came from the owner: an answered ask of this session, or owner words found in this tab's transcripts. It does not prove the owner approved this exact decision text; a row can cite real owner words about a different choice. The row shows the source so the owner can judge.

**Residual.** An agent with a shell can write a user line into its own transcript. The `owner` label is therefore evidence against an agent without a shell, not a security boundary. The row shows its source (the ask link or the quote in quotes), so the owner sees what a claim rests on.

## The second writer: the Watchman chat

`watchman_decision_record` (`internal/watchmangoal/actions.go`, spec `2026-12-29-watchman-manager-design.md` §5.7) records a decision the owner states in a goal's Watchman chat. Arguments: `decision` (200 runes), `owner_quote` (300 runes), `reason`. `RecordOwnerChatDecision` writes the row: no session, the goal's target, `decided_by = 'owner'`, `why` = `OwnerChatDecisionWhy`. That fixed `why` marks the row, because a row of a deleted session has no session either (`OwnerChatDecisionSQL`).

- **Whose words.** The quote must be in the message that opened this turn, at least 3 words in a row or a whole part of it (`sessionfeed.MatchOwnerQuote`). `ownerWords` (`owner_words.go`) first leaves out what the owner did not write: fenced blocks, a `>` block up to the next blank line (under the heading of a commented passage only its `>` lines, because the app puts the owner's comment right below them), inline quotations (see the next rule), the lines the app adds, and a whole message that holds a line of Watchtower's or of another agent. An agent's reply, a channel post or a document is never this turn's message. The check runs at the call and again on Approve.
- **No quotation is stored** (`cutQuotes`, `ownerContext`). What stands in quotation marks is somebody else's words, and the owner's words beside it may mean something else without it. Three rules, with no guess about which side of a mark the quotation is on:
  - `"…"`, backticks, `“…”`, `„…“` and `«…»` are paired in one pass, each kind alone: a mark closes the open quotation of its kind when it can, else it opens one (a straight mark and a run of backticks do both, `“` closes only `„`). A paired quotation is left out with its marks, also over paragraphs and left-out blocks, and the words on its two sides do not join.
  - The text that would be stored (the paragraph, sentence or list text around the quote) is refused when a quotation was left out anywhere in it, before or after the quote: `Do "not" keep it`, `Not "the old plan", keep task 8`, `Keep task 8 "only if the tests pass"`.
  - When one of these marks has no pair (a mark never closed, a closing mark with nothing open, `”…”`, `»…«`, one inch mark), nothing tells where a quotation runs, so the whole message (in a card's reply, that answer) has no owner's words. Every other quotation mark (`'`, `‘ ’`, `‹ ›`, `「 」` and the rest of Unicode's quotation punctuation) is paired with nothing and does the same. An apostrophe or a backtick between two letters or digits (`don't`, `owner's`) is no quotation mark.
- **A paste is not detected.** The chat's composer sends a paste as plain text, so text pasted into this chat counts as the owner's text. Only a paste inside `<pasted_content …>` is left out, and nothing writes that mark in this chat today. The tool's description tells the model not to record what looks pasted.
- **A card's answer.** In a message that starts with "Answers:" only the answers count. Go reads the card from the reply this message answers and takes its questions off in order, exactly as `ChatQuestionAnswer.format` writes them; the first text that does not follow ends the answers. So a line break or an arrow inside the agent's question makes no answer, and an arrow inside the owner's answer cuts nothing. An answer that is exactly one option's label is read whole, also when the label holds "Other: ". Any other answer is split at the app's "Other: " into the picked options and the typed text; the marks of each piece are paired alone, and the app's "Other: " is not stored. A quotation in a label is left out like any other, so a picked label with quotation marks gives no stored quote. Without a card, or when a label of the card has a line break, there are no owner's words.
- **What is stored.** `owner_quote` holds the owner's whole paragraph around the quote on one line, so a "not" that the quote left out is kept. When the paragraph is over 300 runes, it holds the sentence; an abbreviation, an ellipsis or the number of a numbered text ends no sentence (`sentences`).
- **A list item counts without its siblings** (`itemContext`). A line that starts with `-`, `*`, `•` or a number (`1.`, `1)`, `1.1.`) starts an item. `owner_quote` then holds everything up to a blank line on each side, and the one paragraph right after the list ("No, do none of this."), except plain siblings, with "…" wherever some were cut: "Do not do this: … 3. keep task 8 …". A sibling has the same indent (a tab goes to the next multiple of four) and the same kind of marker as the item of the quote or one it is nested in. One that is a heading (ends in a colon), has a list under it, or is followed by a line or a paragraph with no marker is kept, because that text may end its sentence. The text itself is kept too: it may speak of the whole list.
- **An unclear quote is refused** (`ownerContext`). One that stands in two places with different text around it needs a longer quote; two equal paragraphs are one place. One whose sentence, or any line kept with its item, has a question mark is a question, not a decision. A question in a cut item refuses nothing, except in the last one of a list under a kept lead that ends no sentence by the rule of `sentences` ("Should we do these: … 2. drop task 9?"), where the mark may be the lead's (`openLead`); a line of text, a heading and a parent item are leads. One whose sentence, or whose kept list text, is over 300 runes is refused, because a cut text could say the opposite. The refusal tells the model to ask the owner to restate the decision alone in one message.
- **Whose turn.** Any turn of the owner's, a fresh phone turn without a grant included. A check-in is refused twice: the tool is in neither list of a check-in's writes, and the turn's origin is checked. The owner's rerun of a check-in has no message of the owner's, so nothing can be quoted.
- **Live Slack.** A chat marked as built on Live Slack answers records no decision, because the text is the model's wording (LIVE-01).
- **Same decision.** Compared per goal, without case and with whitespace runs as one space; the first row's id comes back with `already_recorded: true`. The read and the insert are one write transaction, because the UNIQUE key does not cover a row without a session: of two calls at once the second finds the first one's row.
- **Failure.** Nothing is shown as recorded: the call's row is `failed` with "the decision was not recorded", and no count moves.
- **Where it shows.** The goal's progress counts it (`Progress.Decisions`) and shows today's as "You: …"; the chat's data block carries the newest 50 as `owner_decisions`, so the model does not record one again.

## `finish_session`

`reportDecisions` in `internal/tools/workbench_finish.go` adds `decisions: {total, owner, watchman, agent}` for the session. With `total = 0` it adds `decisions_hint` ("No decisions recorded in this session — if you chose anything for the owner, record it with record_decision."). The finish is never blocked; a failed count only drops the keys (logged to stderr).

## The skill

Pack v25: `watchtower-workbench/SKILL.md` has a short **Decisions** rule (record at once, one line; after an answered ask pass `ask_id`; for a terminal agreement pass `owner_quote`; not for routine steps), and `watchtower-flow` says an SDD ledger decision is also recorded this way.

## Desktop

`WatchtowerDesktop/Sources/Views/Workbench/Decisions/`: one list, `SessionDecisionsList`, fed by `SessionDecisionsViewModel` (a GRDB observation plus a 5 s reread for writes from other processes), newest first. A row: who chip (**You** / **Watchman** / **Agent**), the decision, a "why:" and an "if wrong:" line, the time, the source, the session (workbench scope) and the target chip, and **Discuss**. Chips: **All**, **With you**, **Watchman**, **Agent itself**, with counts; the workbench scope adds a session picker. Sessions being deleted (PROJ-17) read as "session removed".

Where it shows:

- The Session tab (`WorkbenchSessionReportView`): the line "Decisions: N — agent M" above **On you**, scrolling to the session's section.
- The target panel (`WorkbenchTargetPanel`): that target's decisions. A group target shows only its own, not its children's.
- The workbench page: a **Decisions** button on the sessions panel opens `SessionDecisionsScreen`, a page screen like Clean Up and Agent Settings (`WorkbenchCoveredWorkspace`).

**Presence.** While a page screen (Clean Up, Agent Settings, Decisions) covers the workspace, `ownerPresenceScreen()` reports `.other`, so a question from a session goes out as an ask, not as chat text. Recorded in the PROJ-13 inventory changelog.

## Discuss

Modelled on the "Not clear?" chat (`ask-explain-chat.md`). `context_type = 'session_decision_discuss'` (`db.SessionDecisionDiscussContextType`), `context_id = "<workbench>:<decision>"`, found or created by `chat.new` `reuse: true`; purpose `decision.discuss` ("Decision discussions", Workbench group); `SessionDecisionDiscussSurface` with `.draftOnly`, strong tier. The assistant reads the decision's session folder (else the workbench's first live folder) when the provider reads folders. The system prompt carries the decision, why, if wrong, who decided, the ask's question and answer, and the target as fenced data; a hidden first turn explains it in plain words. `SessionDecisionDiscussCenter` keeps each decision's chat key and open errors app-wide, so leaving the list never stops a reply. The chat replaces the list in place (Back returns).

Deletion and merge: `deleteWorkbenchSessionDecisionDiscussChats` removes the chats and their queued drafts with the workbench (exact `<id>:` prefix); the merge re-keys them. The chat is kept out of chat history, chat artifacts, chat knowledge, memory and `savesKnowledge`. Session decisions never enter the `ideas` registry, knowledge or search.

## Failure modes

- Host dies mid-call: one autocommit INSERT, so the row exists or not; a retry is safe through the UNIQUE key.
- Merge vs insert: both are write transactions; an insert after the merge finds the source workbench gone, the tool errors and the agent retries in the merged workbench.
- A deleted session, ask or target only nulls its link; `decided_by` keeps the truth.
- Unreadable transcript at write: a call with `owner_quote` is refused with the reason; the agent records without it or with the ask.

## Guards

SDEC-01 and SDEC-02 (`docs/inventory/workbench.md`); the tool-registry lists in `cmd/actions_registry_test.go` and `internal/mcp/workbench_test.go`; the pack v25 tests in `internal/devpack`; `TestMergeCoversEveryWorkbenchKeyedTable`; the Discuss exclusion guards listed in `ask-explain-chat.md`; `SwiftDeletingRowsGuardTests` (PROJ-17); the schema golden and `TestDesktopTestSchema`. Mockups: `docs/design/mockups/session-decisions/`.

## Limits (v1)

- Discuss replies are mined for coach instructions, as the owner turns of "Not clear?" chats are (`ListOwnerChatTurnsSince`).
- `chat.new` does not check that the decision belongs to the workbench, the same as for ask explain chats.
- The list polls every 5 s while on screen, besides the observation.
- A group target's panel shows only the group's own decisions.
- No "reverse" action (sending a verdict back to the session, or making a target), and no phone: Mac only.
- The owner label is not a security boundary against an agent with a shell (see the residual above).
- The owner's first message after `/clear` cannot be quoted.
- Slash-command turns count as owner turns.
- The transcripts are parsed up to 3 times per quoted call.
- A park-only answer reads as `watchman`. So does an owner answer to a question ask whose note starts with Watchman's park text (the park check reads `$.note` for every non-review, non-folder ask).
- An A→B→A launch replay is dropped only while B's transcript exists: once Claude Code deletes it, B's launch prompt replayed into the resumed A is not known as a launch (that needs a launch fingerprint stored apart from the transcripts).
- The journal is agent-reported: no decision appears unless the agent records it.
- A Watchman chat's decision in other words is a second row: only case and spacing are ignored.
- Text the owner pastes into the Watchman chat is not detected and counts as the owner's text, unless it stands in a fence, a `>` block or quotation marks. A comment on a passage that itself starts with a wrapped `>` quote loses only the marked lines.
- A reply that quotes anybody in the part that would be stored gets no stored quote: `Not "the old plan", keep task 8`, an emphasis (`Do "not" keep it`), a code span in backticks, a picked option whose label has quotation marks. The model has to ask the owner to restate the decision without the marks. A paired quotation in another paragraph refuses nothing; nor does one in another sentence of a paragraph over 300 runes, of which only the quote's sentence is stored.
- A stray quotation mark anywhere in the message refuses every quote from it: an inch mark (`the 5" screen`), a quotation never closed, `”…”`, `»…«`, and any single mark that is not inside a word, such as `'drop it'`, a plural possessive (`the owners' plan`), a foot mark (`a 5' cable`) or `'tis`. Two inch marks (`5" and 6" screens`) read as one quotation and hide the text between them.
- Marks are paired by order alone. Straight marks inside straight marks (`"the "old" plan"`) read as two quotations with `old` outside them; in one paragraph that is refused all the same, but a paragraph with no mark of its own that stands at such a place inside a quotation of several paragraphs is read as the owner's. An inch mark before a quotation that is never closed shifts the pairs in the same way when the count of marks comes out even. Reported words with no marks at all (`The agent wrote: keep task 8`) are not known as a quotation.
- The owner's two-em dash (`⸺`) must be in the quote where the quote runs over it; every other dash may be left out.
- Nothing refuses a negation: "do not keep task 8" holds the quote "keep task 8". The tool's description says a refusal is no decision to do it, and the stored `owner_quote` shows the "not", but the "You: …" row shows the decision in the model's words. A question with no question mark is not known as one.
- "Keep task 8, ok?" is refused: a sentence with a question mark is a question, whatever its words say.
- Under a lead that ends no sentence ("Do this:"), a question in the last list item refuses a quote from every item, because the question may be the lead's ("Should we do these: … 2. drop task 9?").
- Lines with no list marker are one sentence unless a line ends with a full stop, so a question on one of them refuses a quote from the others, and long ones are refused as too long.
- A lead such as "Do not do this:" is not kept when a fence or a `>` block stands between it and the quote. Before text that is no list item it is not kept after a blank line either, nor when it is another sentence of a paragraph over 300 runes. All the text right before a list is kept, so a question or more than 300 runes there refuses the quote.
- Only a list takes the paragraph after it. After plain text, a next paragraph that turns it round ("Keep task 8 for now.", a blank line, "No, do none of this.") is not stored.
- The paragraph after a list counts as its text: a question there, or more than 300 runes in all, refuses a quote from any item. One behind a fence or a `>` block is not kept.
- A first bullet that turns the others round with no colon ("- do none of these", then "- keep task 8 for now") is a plain sibling and is cut to "…".
- Two false refusals: a lead before a headed list may count as the lead of a later list's question (`openLead`), and an indented paragraph after a blank line is one text with the paragraph above it also when there is no list, so a question there refuses it (`tidy`).
- The Mac's list shows a Watchman chat's decision as one whose session is gone.
