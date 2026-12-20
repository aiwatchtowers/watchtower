# Chats — finish: panel, artifacts, helpers, browser

Board: #3245 (umbrella), #3246 (this design), #3247 (stage 2). Mockups: [docs/design/mockups/chat-finish](../../design/mockups/chat-finish/README.md).

## 1. Intent

The owner wants the big AI chat (the Chats tab) to be where documents and artifacts are made. Today four things are in the way:

- A change to one paragraph regenerates the whole artifact. The prompt tells the model to "emit it again in full", so a long document costs minutes of output for a one-line change.
- A chat with several artifacts has no list of them. The owner scrolls the feed to find one.
- Helpers (sub-agents) already run in a chat, but nothing shows them: the stream translator drops their events.
- The chat panel is fixed at 260 pt, closed by default, and poorer than the workbench's sessions panel.

The agent browser is being built by another session (#3215). This design gives it a place in the same view and adds browser tasks started from the chat.

**Success:** changing two paragraphs of a long document takes as long as writing two paragraphs; any artifact of a chat is two clicks away; the owner sees what each helper does without leaving the chat.

### Goals

1. A resizable chat panel that shows what waits for the owner first.
2. A list of the chat's artifacts in the right panel.
3. Artifact edits by passage, not by regeneration.
4. Helpers shown as Workchat shows them, with no Stop button of their own.
5. One right panel for artifacts, sources and the browser.
6. Stage 2: repeat a browser task on a schedule.

### Non-goals

- Artifacts stay in the database. Files, encryption and compression of old versions are separate work that waits for the database key.
- No new iPhone screens. The phone must keep working with the new data (§9).
- No helpers in Codex or Ollama chats: those providers do not offer them. Editing by passage works for every provider that can call Watchtower tools.
- Long coding work is not a helper's job; it belongs to a workbench session. Handing work over from the chat is not changed here.

### Anti-goals

- An edit silently overwrites what the owner typed.
- The panel jumps while the owner reads.
- A helper does something the chat itself would have had to ask for.

## 2. Approaches

### How an artifact is changed

| | Approach | For | Against |
|---|---|---|---|
| A | Keep full regeneration, make the text faster or cheaper | No new code path | Time still grows with the size of the document |
| **B** | **A tool that replaces passages in the stored text** | Output is only the changed passages; same storage, versions and history | The model must quote the old text exactly |
| C | Artifacts as files in the chat's folder, edited with the built-in file tools | Works like code | Two sources of truth, plaintext on disk, Claude only, a sync layer to write |

**Chosen: B.** Correction after approval: this line first said that the owner had picked it in the conversation ("берем B"). Those words were about artifacts as files (C here), which was dropped after the discussion of storage. B was my proposal; the owner approved it with this document (ask #2775). The owner also raised files behind an encrypted store; it needs the database key, which is coming separately, and B does not block it: the tool's interface stays the same if the text moves.

### Where the artifact list lives

| | Approach | Trade-off |
|---|---|---|
| **A** | **The first state of the Artifacts tab on the right** | One place for list and content; needs the panel open |
| B | Nested under each chat in the left panel | Visible at once, but the chat list becomes a long tree |
| C | A popover from the header | Cheap, but it closes on every click |

**Chosen: A** (my call).

### How helpers are shown

| | Approach | Trade-off |
|---|---|---|
| **A** | **Workchat's live line, agents list and in-place feed** | Known look, shared views; needs the helpers' events stored |
| B | A card per helper in the feed | Noisy: three helpers push the answer off the screen |

**Chosen: A.** The owner asked for it to look like Workchat.

## 3. Chat panel (left)

Mockup: `overview-dark.png`, `states-dark.png`.

- Width is dragged with the design kit's `PanelResizeHandle`: 200–480 pt, remembered. The default is 300 pt (my call; it was 260).
- The panel is open by default for someone who never toggled it (my call). A stored choice wins.
- Order: **Waiting for you**, Pinned, Recent, older chats folded. A chat is listed once: one that waits leaves its usual section until it is answered. An empty section is absent.
- A chat waits when an action needs the owner's approval, as today; the browser's grant and sign-in cards count too once #3215 is in. A question written in an answer does not count: the chat shows as unread (my call).
- A waiting row is a small card: title, what is asked, age, **Open**. Approval happens in the chat, where the full content is visible; the panel never approves (my call).
- Every other row keeps its two lines and gains counts at the right: running helpers and artifacts. Zero is not shown. Below 240 pt the project name is dropped from the second line first; the counts stay.
- The row order does not change while the pointer is over the panel. The new order applies when the pointer leaves.
- Search, project switcher, keyboard movement, hover ✕ and Undo stay as they are.

Counts come from the Go chat list: `artifact_count` (distinct artifact keys on the visible branch, the same number as in the chat header) and `agents_running`, both optional on the wire.

## 4. Artifact list (right)

Mockup: `overview-dark.png`, `artifact-dark.png`.

- The chat header gets a button with the number of artifacts. It opens or closes the right panel on the Artifacts tab.
- The tab shows the list first. A row: icon by kind, title, kind and one fact ("48 rows", "edited by you", "changed in the last answer"), version, age. Newest change first.
- A click opens the artifact in the same tab; **‹ All N** goes back. Opening from the feed goes straight to the artifact. With one artifact the button still opens the list, so the behaviour is always the same.
- The list shows the artifacts of the visible branch of the conversation. A variant the owner switched away from does not add rows. Existing artifact actions (edit, comment, versions, copy, export, expand) stay.
- **Show changes** marks the passages that differ from the previous version. For a `document`, `code`, `email` or `slack` artifact it is a line comparison with the changed words marked; for a `table`, changed rows; an `html` or `event` artifact has no such button.
- The open artifact follows new versions only if the owner was viewing the newest one and is not editing it. Otherwise a line says "v5 is ready" with **Show**.
- Empty state: "No artifacts in this chat. Ask for a document, a table or a page. It will be listed here."

Tabs: Artifacts and Sources are always offered when the right panel is open; Browser is added once this chat has used it. The panel still opens itself when an artifact starts being written in the answer, as today, and for the browser's first page (#3215 §9). An edit by the tool does not open it; it only updates what is open.

## 5. Editing an artifact by passage

### The tool

`artifact_edit`, on the main chat surface only, bound to its own conversation:

| Field | Meaning |
|---|---|
| `key` | the artifact |
| `base_version` | the version the model read |
| `edits` | up to 50 pairs `old_text` → `new_text`, applied in order; may be empty when the title or attributes change |
| `title` | optional new title |
| `attributes` | optional changes to the kind's own fields: an event's times and attendees, an email's recipients and subject, a Slack draft's channel; an empty value removes the field |

Each `old_text` must occur exactly once in the text at the moment it is applied. All edits apply or none do. The result gives the new version and the number of changed passages. It works on every artifact kind; the result must pass the same checks as an artifact of that kind written in full (a table still parses, an event still has valid times), or it is refused. A call that changes nothing is refused.

The prompt changes from "emit it again in full" to: new artifact or near-total rewrite → write it in the answer as today; anything smaller → `artifact_edit`; never both for one key in one answer. Owner comments on an artifact are addressed the same way. Chats that do not have the tool (target chats, sessions without tools) keep today's wording. The description of `get_chat_artifact` changes with the prompt.

### Versions

- The first edit in an answer makes a new version that belongs to that answer. Later edits in the same answer update that version. So one answer makes at most one version of an artifact, as today.
- An in-place update is allowed only while the answer runs, that version is the newest, the owner has not edited or commented on it, and it was not kept in Knowledge. Otherwise the edit makes the next version.
- `base_version` must be the newest version on the visible branch. "Newest" counts versions whose answer is on that branch, so a regenerated answer does not build on its sibling's edit.
- Everything that says "current version" follows the same rule: `list_chat_artifacts`, `get_chat_artifact` without a version, the replay note, the artifact list, the counts and the phone's feed. Today the two tools cover every branch; left so, the model would read a sibling's version and be refused in a loop. A version asked for by number is still readable from any branch. Version numbers stay unique in a chat, so a branch may skip numbers.
- An artifact written in the current answer is saved only when the answer ends. The tool says so: "this artifact is being written in this answer; edit it in the next one".
- When replayed history contains an older text of an artifact than the stored one, the replay says which version is current and that `get_chat_artifact` reads it.

### Permission

It is an ordinary write tool with trust `execute`, seeded by a migration, as `create_idea` and `remind_me` are. It still goes through the one propose/apply path and leaves one `agent_actions` row (AGENT-01). It never reaches outside the chat (CHAT-05). The owner can set it to ask or off in the tool settings. With ask, the edit is applied when the owner approves. If the answer has ended by then, it makes the next version, still shown under that answer. If the artifact changed meanwhile, the card fails with "changed since v4" and nothing is written; the owner asks again in the chat.

### In the feed

Under the answer: a card "Q4 report · Updated · v4 · 2 passages changed" with **Open**. It looks like the existing artifact card but has a new source: today's cards are read from the artifact text inside the answer, and an edit leaves no such text. The Go feed therefore sends, beside the message's parts, an optional list of the artifacts this answer edited (key, title, kind, version, passages changed). It is a field of the message, not a new part kind, so CHAT-06 is untouched. Versions the owner saved are excluded, although they point at the same answer. An installed phone app that does not know the field shows the tool step only; an updated one shows the card.

### Writers and races

Three writers touch `chat_artifacts`: the tool, the end of an answer (artifacts written in the text), and the owner's Edit. All write in Go, in one immediate transaction.

| Race | Result |
|---|---|
| The owner saves while the model prepares an edit | The owner wins. The tool refuses: "changed since v4, read v5". The model reads and repeats; the owner's version stays in history |
| The model edits while the owner is typing | Both are kept. The owner's Save makes the next version. Before saving, the editor says "v5 appeared while you were editing" with **Save mine** and **See v5** |
| The same key is both edited and written in full in one answer | The full text wins when the answer ends, replacing that answer's version |
| Two tool calls at once | The write lock orders them; the second one checks `base_version` again. The answer's own version counts as a valid base for its later edits |
| The chat or message is deleted during an edit | The tool refuses; nothing is written |

### Failures

| Failure | Result | Test |
|---|---|---|
| `old_text` is missing or occurs twice | Nothing is written; the error names the edit and how many matches it had | store test per case |
| The process dies before commit | The old version is intact | crash between read and commit |
| The process dies after commit, before the model hears | The version stays. A repeat with the old text does not match, so it is refused and not applied twice | replay of the same call |
| The answer is stopped or fails | Committed edits stay; the card says "answer stopped"; the previous version is in the menu | stopped and failed turn |
| The result is over 1 MB (my call; there is no limit on stored artifacts today) | Refused, nothing written. Only the tool has this limit: full writes and the owner's saves work as before | boundary test |
| The owner approves an edit after the artifact changed | The card fails, nothing is written | approval with a moved base |
| The app restarts | The list, the versions and the card are read from the database | reload test |

## 6. Helpers

Mockup: `agents-dark.png`, `agent-dark.png`, `states-dark.png`.

### What the owner sees

- A 22 pt line above the composer while an answer runs: the current action at the left; the number of helpers and the timer at the right. A click on the action opens the steps above the line.
- A click on the number opens the list: working helpers first with their current action and time, then finished ones, folded.
- A click on a helper opens its feed in place of the chat's, with **‹ chat name** to go back. The feed holds its task, its text and its steps. There is no composer, only "This helper works for the chat. Write in the chat itself."
- No Stop button on a helper. Stopping the answer stops its helpers.
- After the answer ends the line stays only if that answer used helpers, and shows just their number. It clears when the next answer starts; each answer keeps its own helpers, opened from its steps.

The line, steps list and agents list are Workchat's views, moved to a shared place and fed through an adapter. Workchat must look and behave the same.

### How it works

- The chat's Claude process runs with `--forward-subagent-text`, so a helper's messages arrive in the stream marked with the call that started it. The translator stops dropping them and routes them to that helper, never into the chat's answer.
- The process runs with `CLAUDE_CODE_DISABLE_BACKGROUND_TASKS=1`. Helpers still run side by side, but the answer does not end before they do. This closes the known gap where a background helper asks for permission after the answer and is refused with no card. The cost: the chat cannot leave a shell command running after its answer (my call; today such a command has no owner-visible state).
- Both options exist in Claude Code 2.1.353. The oldest CLI version Watchtower accepts must be checked in the plan. Without text forwarding, a helper shows its task, steps and final result.
- Helpers are stored as they run, in two new tables: one row per helper (answer, starting call, type, description, task, status, start, end, result) and one row per event in its feed (text or tool step). Both are deleted with the answer.
- Limits (my call): 500 events and 256 KB of text per helper. Past that the feed says how many events are not shown; the status and result are still kept.
- A helper's tool calls pass the same permission gate as the chat's. The gate's card shows "Asked by: <helper's description>". Cards that Watchtower's own write tools file have no such label in stage 1: that path does not know which helper called (my call).
- A helper that reads Slack through the live connector marks the chat exactly as the chat's own step does, when the step starts and again in the check at the end of the answer. Without this the chat's Slack-derived text could reach ideas, memory and Knowledge (LIVE-01).
- Sources a helper found are listed in the answer's Sources with the chat's own.
- The Go turn store is the only writer. Swift reads (no Swift write to chat tables).

### Failures

| Failure | Result | Test |
|---|---|---|
| The app or host closes while helpers run | The start-up sweep that marks the answer lost also marks its running helpers failed: "the chat stopped before it finished" | extend the session-lost sweep test |
| The owner stops the answer | Running helpers become "stopped"; their feeds stay | stop with two helpers |
| The app closes after a helper's Slack step started | The chat is already marked | guard test: mark on start, and the end-of-answer check reads helper steps |
| A helper fails | Red dot and reason; the chat's answer goes on | failed helper in the stream fixture |
| An event arrives for an unknown helper | A helper row is created with the type "Helper"; the event is not lost | out-of-order fixture |
| Storing an event fails | The same handling as a failed write of a chat step; the answer is not lost | store error injected |
| The limit is reached | The feed is cut, with a count | boundary test |

## 7. Browser

Mockup: `browser-dark.png`. The browser itself, its grant card, sign-in card and panel are #3215 §9 and are not redesigned here.

This work adds, after #3215 is in `main`:

- The browser is the third tab of the same right panel, with the rules in §4.
- While the browser works, the live line shows the site and the action. A click on the line opens the steps as always.
- A browser task's result is an ordinary artifact when the owner asks for a table or a document.
- The browser keeps its own Stop (it belongs to the panel, not to a helper).

**Order.** Both works change the chat's right panel and its tab policy. The owner of #3215 agreed: their change merges first, mine goes on top. The artifact edits, the helpers and the left panel do not wait for it. The artifact list and the right panel (§4) do: they change the same files.

## 8. Stage 2: repeat a browser task

Mockup: `repeat-dark.png`. Board #3247. This section sets the direction; stage 2 gets its own spec.

After an answer that used the browser, **Repeat…** opens a form in the right panel: when, what it does, which sites it may open without asking, where the result goes. Saving makes an ordinary automation, listed with the others, and its result goes to the Inbox with a link to the chat.

- It pauses and asks before it pays, sends, deletes or signs in.
- It runs only while the Watchtower app is open. A run that was missed starts once at the next launch, not once per missed time.
- A site that signed the owner out produces a "Sign in again" card and the run waits.
- It stops when the site list does not cover the page it lands on.

**This needs the owner's explicit yes.** Today a browser grant ends with the browser (BROWSER-01). A scheduled task needs a site grant that lasts until the owner removes it. Approving this design approves the direction; the contract's new wording comes with the stage 2 spec.

## 9. Constraints and contracts

| Contract or guard | Effect |
|---|---|
| AGENT-01, AGENT-03 | Kept. One more tool with seeded `execute` trust |
| CHAT-02 | Kept and extended: a helper's steps are stored as they happen. New guard test beside the existing ones |
| CHAT-05 | Kept. The edit tool is not called from artifact views; their source scan must stay green |
| CHAT-06 | Kept. No new part kind |
| `ChatTablesWriteGuardTests` | Kept. New tables are added to its list |
| LIVE-01 | Kept and extended to helper steps, with a new guard test |
| BROWSER-01 | Not touched in stage 1; stage 2 needs an owner decision |

Tests that will change on purpose, because the behaviour they describe changes: `ChatInspectorPolicyTests` (the panel may be open with nothing selected), `internal/chat/artifacts_contract_test.go` (the "emit it again in full" wording), tool catalog and registry tests (one new tool). None is an inventory guard. If one turns out to be, work stops and the owner is asked.

**Phone.** New list fields are optional and ignored by an older app. Edits appear as a normal tool step, plus the card in an updated app. Helpers are not shown on the phone in stage 1, so their steps must not leak into the chat's own steps there.

**Migrations.** One for the two helper tables, one for the tool's trust. Numbers are claimed when the work starts: 00246 and 00247 (main ends at 00245).

**Privacy.** Helper feeds hold the same kind of content as chat messages. They follow the chat's deletion, and the revoke-purge coverage test must name the new tables.

## 10. Stages

1. **Artifact edits** (§5): tool, prompt, card. The biggest gain; depends on nothing.
2. **Helpers** (§6): storage and stream, then the shared views.
3. **Chat panel** (§3). Depends on 2 only for the helper count.
4. **Artifact list and right panel** (§4, §7), after #3215 merges.
5. **Stage 2** (§8), its own spec.

Parts 1–4 are one umbrella and one pull request. If #3215 is not in `main` when parts 1–3 are ready, parts 1–3 ship, and part 4 becomes its own umbrella. Until then artifacts open from the feed, as today.

## 11. Calls I made

The owner can reject any of these without changing the rest:

- The panel is open by default and 300 pt wide.
- The panel does not approve actions; it only opens the chat.
- The artifact list is only on the right, not under each chat.
- Helpers keep the answer running until they finish; no shell command outlives an answer.
- Helper feeds are stored, with limits of 500 events and 256 KB.
- A passage edit may not make an artifact larger than 1 MB.
- A question in an answer does not put the chat in Waiting for you.
- Only the permission gate's cards name the helper that asked.
- Repeating a browser task is stage 2, with a lasting site grant the owner approves separately.

**Left to the builder:** names of tables and fields, the text comparison used for Show changes, how Workchat's views are shared, exact error texts, and the split into tasks.
