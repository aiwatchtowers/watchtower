# Workchat on the Mac

Workchat is the second mode of a workbench session's pane, beside the terminal: the session's [feed](session-chat-feed.md) with a composer, the permission card and the open asks. The owner can drive the session from it. Nothing it holds is written to the database. For the owner: [the guide page](../guide/features/workbench/workchat.md).

Spec: [Workchat polish](../superpowers/specs/2026-11-24-workchat-polish-design.md). Lines obey PROJ-12 and PROJ-16, answers PROJ-21 ([workbench inventory](../inventory/workbench.md)).

## Where the code is

| Piece | Where |
|---|---|
| Pane | `WatchtowerDesktop/Sources/Views/Workbench/SessionChatView.swift`, `SessionChatSubagentView.swift` |
| Feed rows | `ChatUI` through `WorkchatFeedAdapter` and `WorkchatFeed`; system rows in `Views/Workbench/SessionChatRow.swift`, `AgentFinishedRow.swift` |
| State | `WatchtowerDesktop/Sources/ViewModels/WorkchatModel.swift`, one per session from `WorkbenchesViewModel.workchat(sessionID:)` |
| Composer and cards | `Views/Workbench/WorkchatComposer.swift`, `WorkchatCards.swift` |
| Sending, Stop, answers | `WatchtowerDesktop/Sources/Services/SessionLineDelivery.swift`, `SessionControl.swift` |
| A line on its way | `WatchtowerDesktop/Sources/WatchtowerCore/Services/WorkchatOutgoing.swift` |

The raw names `WorkspacePane.sessionChat` and `WorkspaceView.chat` are kept on purpose: saved layouts hold them.

## Opening and switching

- The strip's button, ⌃` and the View menu swap the pane between Terminal and Workchat in place. Over a report or Branch review the button names the session's remembered mode. It is disabled when that mode already shows in the other pane.
- The mode is remembered in `WorkspaceLayout.workchatSessions`, with the layout in UserDefaults, never in SQLite. The key is decoded with `decodeIfPresent`: an older layout reads as Terminal.
- Every way to open a session puts its remembered mode on screen. A fresh start records Terminal, because a fresh agent may stop at a trust or login prompt that Workchat cannot show. A deleted session leaves the set.
- **Show in Terminal** swaps the slot and records Terminal. A terminal already on screen stays.
- Opening an ask shows its session in the remembered mode. After the answer is delivered, submitted, held or queued keeps the mode; typed or copied goes to the terminal, because the owner must press a key there.

**Codex's first input.** A new Codex session starts in an inline terminal inside the Workchat. `TerminalCenter` owns the marker that it was shown, and the draft; both are cleared on close or on a new run. If a conversation id or a hook arrives while the owner is away, the draft stays in its own terminal until the owner submits or clears it. A host that lets go shows “Closing terminal…” until the close settles. After an app restart the session reads the new state and offers Open Terminal while it waits. `SessionChatViewTests` covers this.

## Reading the feed

`SessionFeedStore.follow` reads once when the pane shows or the state changes, and every 3 s while the agent works or has background subagents.

- `SessionFeedPoller` serialises polls: a refresh asked for during a run becomes exactly one more run. Main and subagent reads wait for each other, so a pane runs at most one CLI process.
- Nothing is read while the window is hidden, minimised or covered. When it comes back after a skipped read, the feed is read at once (`screenChanged`, `ForegroundRefreshGate`).
- Stores are kept per session (`WorkbenchesViewModel.feedStore(sessionID:)`), at most 8, the least recently shown dropped first, one on screen never. A kept store off screen runs no CLI. A reopened pane paints its entries at once and reads after the cursor. A session open in a pane and in Branch review shares one store.
- The first read is `--tail 60`. `WorkchatOpenTrace` signposts each open (category `WorkchatOpen`).
- The pane opens where the reader left it, else at the end ([unified-chat.md](unified-chat.md), "A chat opens where it was left").

**Earlier messages.** Scrolling to the top reads `--before <first entry> --tail 60`. `pageEarlier` reads up to 20 pages that add no dialog, then shows the button **Load earlier messages**.

- A failed page has its own error bar with Retry. There is no bar when only the reading place asked for the page; the loading row stays instead.
- The reader's own ask makes a failure visible at any time: it joins the read under way, or reads the page again. The reading place asks quietly only when no other pane's ask is on its way and no failure is held. So it never hides a page the reader asked for. A failure already told stays told.

**A subagent's screen.** A row of the agents list opens the subagent in place (`SessionChatPath`), with **‹ Back** (also Esc and ⌘[). It opens at the bottom and is read-only. The main feed stops polling; the subagent is read on open and every 3 s while it runs, each read followed by one incremental main read. The status comes from the store's markers, not from the copy that was opened.

## Drawing the feed

- The adapter maps owner entries and ask answers to the user, agent text to the assistant, and Watchtower lines, the brief, events and separators to system rows. Subagent markers and unknown kinds are dropped. Message ids are a stable hash of the entry id.
- `watchtower` entries look like the owner's bubble marked "via Watchtower".
- Each open ask of the session stands at the end of the feed with **Open Ask**.
- Question cards answer through `WorkchatModel.sendLine`.

**A finished agent or command** (`AgentFinishedRow`) offers **Open output**. `TaskOutputFile` opens a regular file read-only in the chat's viewer (first 256 KB; code with a run of 255 or more backticks shows as literal text), else shows it in Finder. It opens only a file that, with every link followed, lies in the row's **own** conversation:

- its Claude Code temp folder `<base>/claude-<uid>/<project>/<session id>/`, where the base is `/tmp`, the system's temp folder or `$CLAUDE_CODE_TMPDIR` (the same bases as Go's `scratchBases`), and a command's output is in `tasks/`; or
- its subagent transcripts under `~/.claude/projects/<project>/<session id>/subagents/`. `<project>` is the directory the feed read that conversation from (`transcript_dirs`).

A conversation not in `transcript_dirs` only reveals in Finder. A path not spelled under these roots, or with `.` or `..`, is refused before anything touches it, so macOS asks for no folder access. `$CLAUDE_CONFIG_DIR` is not read, here as in the feed.

## Sending a line

`send()` goes through `SessionLineDelivery.deliverLine` with the key `.workchat(id)` and PROJ-16's check. Line breaks are kept: `\r\n` becomes `\n`, only the ends are trimmed, and the text goes as one bracketed paste.

- **Agents that take a line while they work** (`AgentSessionCaps.takesLineWhileWorking`: mid-turn input **and** every mid-turn dialog reported) use `workchatLineCheck`. There a working agent does not hold the line; every other condition still does. Today this is Claude Code.
- **All others** use the strict `lineCheck` and wait until the agent is idle (`holdsUntilIdle`). Codex takes a line mid-turn, but an MCP form it opens raises no state, so a line could answer the form. OpenCode is held for the same reason: no capture shows that each of its forms raises a state. Do not lift the hold for them without that proof. The agent is read at each try; an unknown one is held.
- An agent without mid-turn input gets no Return if a turn began meanwhile (`mayReturn`).
- The composer shows only while the session is live and not finished. It grows to 40 % of the pane, at least 120 pt. The draft and the lines on their way survive pane switches, in memory.
- With text in the field the button is Send, else Stop while the agent works. Esc stops exactly when the button is Stop.

### States and reasons

| State | Meaning |
|---|---|
| `sending` | The first try runs |
| `queued` | Held, or behind another line. **Cancel** drops it, unless its retry is already under way |
| `typed`, `copied` | Waits for the owner's Return or paste, with **Show in Terminal** |
| `returnHeld` | Typed; the session host presses Return when the open tool call ends |
| `sent` | Submitted, waits for its echo |
| `notSent` | The session ended first; the text goes back into an empty field |
| `unconfirmed` | The session ended and nobody saw whether the Return went, or the owner pressed his own meanwhile. It may have been sent, so the text is **not** put back |

A queued line's `holdReason` names why it waits:

| Reason | Cause |
|---|---|
| `needsApproval` | A permission prompt is up |
| `eventsLost` | Watchtower lost the agent's events, so a prompt may be up unseen. Nothing is typed until the session starts again |
| `agentBusy` | The agent works, or turns to the line just submitted |
| `promptHasText` | The terminal prompt holds text. The caption shows its line (`TerminalCenter.promptPreview`, display only) |
| `noTurnYet` | No turn began in this run yet, and the agent takes a line only after one ended; the owner starts the first one in the terminal |
| `hooksMissing` | The hooks did not go in at the start, so the line never goes |

The reason comes from the try itself. A failed state read gives none. A `typed` line says to look at the terminal first when the events are lost or a tool call may be open: a Return could answer a prompt nobody here can see.

**Send together** (`promptHasText` only) tries the line once more, past that one check. The host types it beside the text with no Return, and one Return sends both. It goes only into the run it was held for. Its echo is the one owner entry, dated after the try that wrote it, that ends with the line or holds it as whole words. There is no "clear and send": Ctrl+C interrupts Claude Code's working turn.

### Echo

A bubble leaves when the feed shows its owner entry: same text with whitespace collapsed, dated at or after `sentAt`. `claimedEntries` keeps one echo for one line.

- A `sent` line's echo must be dated from 2 s before `deliveredAt` to 90 s after. So the same words typed in the terminal while the line was queued are not its echo. After 90 s it stays as a plain bubble (`/clear` writes no owner entry).
- There is no 90 s limit for a line sent while the agent worked, nor for typed, `returnHeld`, copied and unconfirmed lines.
- Image markers and file paths are ignored in the match.
- A line read as not sent that went after all is taken back out of the field, unless the owner changed it there (`takeBackRestored`).

### The prompt mirror

The Mac mirrors what the terminal prompt holds. It can miss a `\` that the host has: an owner's key fed just before the app's own line, but read by the host after the paste, counts as before it. Another client's line always leaves the `\` unknown, and a Return is then held. The host is the authority and still holds the line.

## Stop and the permission card

- **Stop** sends one Esc (`SessionControl.interrupt`). It is refused while a permission request is pending, because Claude Code draws the prompt before its hook reports it. It is also refused when the session does not run or does not work, when its events are lost, or when the state cannot be read. The refusal shows above the field.
- **The card** is read on each hook write for the session (`PermissionReadKey`), with no timer of its own. **Allow** and **Deny** go through `SessionControl.answerPermission`, PROJ-21's compare-and-set with `decided_by = "Mac"`. A read older than an answer or than a newer read is dropped.
- A request that may only be denied (`PermissionAllowBlock`: a shortened summary, a settings path) shows a note, **Deny** and **Show in Terminal**.
- A failed read shows its error on the card, or above the composer when there is no card. Codex writes no rows, so it has no card.
- Some dialogs have a card without answers: [session-chat-feed-terminal-dialogs.md](session-chat-feed-terminal-dialogs.md).

## Pastes and files

**Tokens.** A pasted image, or text of 15 lines or 2 000 characters (`PasteClassifier.isLong`), becomes `[Image #N]` or `[Pasted text #N +L lines]` in the field (`PasteTokens`, `WatchtowerChatText`). On send a text token expands in place and an image token becomes its quoted path.

- A token is plain text that the field draws as a pill, so the draft and undo never carry a style. It counts only while its number has a payload of that kind and the draft holds the label **once**. A typed copy makes both literal and drops the payload; the error line says "Pasted image #N appears twice — paste it again".
- One Backspace at a token's end removes it whole. Its payload goes as soon as the token leaves the draft, so ⌘Z brings back plain text.
- Send does nothing while a token has not landed in the field yet (`pendingPastes`). A token the field cannot insert is let go (`pasteNotInserted`), so Send is never held for it.
- A token pasted right beside another token gets a line break between them (`PasteTokens.insertion`).
- `typedText` and `sentPastes` keep the draft for **Cancel** and `notSent`. An image gone by send time refuses the line and keeps the draft.

**What ⌘V accepts.** `PastingTextView` adds the image types, PDF and file links to `readablePasteboardTypes`. Without that a plain text field keeps **Paste** disabled for them. PNG, JPEG, GIF and WebP go as they are; any other image, or one over the size limit, becomes a PNG, made smaller when needed (`PastedContent`).

**Files.** Pasted images and PDFs are saved in `<workspace>/workchat-attachments/<session id>/`. Dropped, picked and Finder files keep their own path; they and a PDF are chips above the field. On send each path goes on its own line, in double quotes when it has a space, `"` or `\`. With at least one chip the field can be empty: the paths are then the whole line. A path with a line break is refused. A paste that cannot be saved inserts nothing and shows `attachmentError`.

Saved files older than 7 days are removed at launch, after the session host reattached, except those of the sessions live then. A session that is not running at launch loses its old files even if it is resumed later.

**Images in the bubble.** `WorkchatOwnerImages.shown` shows sent image paths as `[Image #N]`, numbered per message. It reads text only and touches no file.

- A path counts when it lies in a `workchat-attachments` folder or stands on a line of its own. Another image path inside a sentence is prose and stays. A path the owner typed by hand on its own line also becomes `[Image #N]`.
- A label before a colon at the start of a line is escaped, so Markdown does not take it for a link definition.

## Highlights in the agent's text

Only the agent's text is coloured: foreground, no fill or weight. Spec: [chat text highlights](../superpowers/specs/2026-11-26-chat-text-highlights-design.md).

- `AgentTextHighlights` (`WatchtowerChatText`, pure) finds `#N`, hashes (7–40 hex with a digit and a letter), paths, commands, dates and times, `PR #N` and `ask #N`. A code span is read as one token; code with several tokens and branch names stay plain. A ref in code right after `PR` or `ask` takes that kind.
- **Clicks:** `#N` opens the board, a hash or command is copied, a path opens Files. Dates, `PR #N` and `ask #N` are colour only. `ask #990` must never open target `#990`.
- A path is coloured only when it is a file of the session's folders (`WorkchatHighlights`, resolved off the main actor).
- The feed opts in with `ChatFeedContext.agentTextHighlighting`; nil leaves the text as it is. The iPhone and the AI chat do not opt in.

`ChatFeedContext.jumpToEnd` is a counter: each new value takes any feed to its true end and turns following on. The value a feed opens with, and a switch of chat, are no jump. It wins over a focused message; the host must clear `focusMessageID` too, or a feed built anew opens at that message.

## Limits

- A line sent while the agent worked that the agent never reads stays a plain sent bubble.
- An image that Claude Code recorded only as an image block keeps its own `[Image #1]` or `[image]` marker.
