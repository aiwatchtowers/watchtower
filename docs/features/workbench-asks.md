# Workbench: owner asks

Everything an agent waits on from the owner (a decision, a manual check, a review of a document, a folder to connect) is one **ask**: a row of `owner_asks`, a card on the Mac and the phone, and one line typed back to the agent. This note covers the three levels, storage and writers, delivery, the Stop guard, questions raised from the terminal, and the drawer. For the owner: [asks](../guide/features/workbench/asks.md), [ask guard](../guide/features/workbench/ask-guard.md). Overview: [workbench.md](workbench.md).

Contracts: PROJ-12 (delivery) and PROJ-13 (guard) in [the inventory](../inventory/workbench.md). Specs: `docs/superpowers/specs/2026-10-03-workbench-owner-asks-design.md`, `docs/superpowers/specs/2026-10-10-owner-asks-v2-design.md`.

Related: [ask-explain-chat.md](ask-explain-chat.md) ("Not clear?"), [spec-review.md](spec-review.md), [stream-deck.md](stream-deck.md), [mobile-companion.md](mobile-companion.md).

## Three levels

| Level | What | Where the owner answers |
|---|---|---|
| **Chat** | a short question in plain terminal text, let through by the Stop guard only while the owner is in that session | the terminal |
| **Quick** | `question` with one single-choice question and 2–3 short options (0 options only when raised from chat) | one tap on the banner or card |
| **Full** | everything else; reviews and checks always | the drawer |

- **Go alone sets the level**, once, when the ask is filed (`asks.Level`), and stores it in `owner_asks.level`. Clients never classify. A `quick` on a wrong shape is stored `full` with `level_note`; `full` always wins.

## Data and writers

- **Kinds:** `review`, `check`, `question`, `folder` (a folder suggestion, [workbench-folders.md](workbench-folders.md)). A review keeps `doc_snapshot`, the text at ask time, so the owner reviews what the agent had.
- **Status:** `open`, `answered`, `delivered`, `withdrawn` (`withdrawn_reason`: `agent` or `superseded`).
- **Go** writes `open`, `withdrawn` and `delivered`. `delivered` is set only when the agent reads the answer with `get_ask`.
- **`answered` has several writers:** the Desktop (`OwnerAskQueries.answer`), the hub for the phone, and Watchman for a session handed to it (`internal/askanswer`). All use one guarded `UPDATE … WHERE status = 'open'`. Zero rows means that another answer or a withdrawal won: nothing is written or typed, and the draft is kept.
- Deleting a session sets `session_id` to NULL. The ask stays, captioned **Session deleted** in the app run that saw it bound and **Outside the app** after a relaunch.
- A row with an unknown kind or broken JSON is never read as another ask. It is left out and named in the error line, and the others show.

## Filing

- `ask_owner` (`internal/tools/workbench_asks.go`) validates in `internal/asks` and names the first broken rule as `field: reason`. It binds the ask to `WATCHTOWER_TERMINAL_SESSION_ID` only when that is a row of this workbench, else it returns `session_bound: false`.
- **Limits:** title 120 runes, 30 open asks per workbench (a supersede at the cap is allowed), a review document inside the folder, `.md`, `.markdown` or `.txt`, at most 2 MiB of valid UTF-8.
- A new round names `previous_ask_id`, of the same kind, with `changes`; an open previous ask is superseded in the same transaction. An ask of the same kind and the same normalized title as one an **agent** withdrew in this workbench in the last 7 days is refused without it; one the owner withdrew does not count.
- A `question` ask filed within 10 minutes of another open question of the **same session** gets a `hint` to put decisions in one ask; it is never a refusal.
- `get_ask` sets `delivered` although it is a read tool, so it writes no audit row (recorded beside DEV-06 and AGENT-06).
- A review with questions whose `doc_type` is not `spec` or `plan` needs no verdict (`asks.VerdictOptional`).

## Answer and delivery

- **The answer is stored first**, then one fixed line is typed into the ask's own session: `Ask #<id> answered (<kind>: <short>) — read it with get_ask <id> using the watchtower-workbench skill.` Rules for the paste, the Return and the holds are PROJ-12; the code path is in [workbench-native-delivery.md](workbench-native-delivery.md).
- With no running session nothing is typed: `workbench brief` lists the answer under "Answered asks for you" until the agent reads it. The brief never marks anything delivered.
- **Dismiss is an answer, not a status:** `"dismissed": true`, with an optional note and nothing else. It is written only when true, so every other answer keeps its canonical JSON. The agent is told to go on with its own default.
- A check item stores `ok`, `broken` or `skipped`; the screen says Works, Doesn't work, Didn't check. A broken item needs a note; an unmarked one goes as skipped.
- **Dual path:** validation, the answer encoding and the line exist in Go (`internal/asks`) and Swift (`OwnerAskAnswer`, `OwnerAskPrompt`), pinned byte for byte by `internal/asks/testdata`. Change both.

## The Stop guard

- `watchtower workbench ask-guard --workbench N --stop` is a Stop command hook. It sends the turn's last message to the light tier (source tag `workbench.ask_guard`, so on Codex the message goes to OpenAI) and decides by a fixed Go table (`decideStop`), with the owner's presence.
- A request left in text goes back to the agent at most once per Stop. Input and model failures let the turn end; a database failure counts as the owner being away.
- The classifier text is `internal/devpack/askguard_classifier.md`, pinned by a golden. It is on purpose **not** an editable prompt of the prompt store: PROJ-13 pins the text.
- The model child runs isolated, in its own process group, without the terminal session variable, with at most the last 32 KiB of the message on stdin.
- The `--pre-tool-use` form denies the agent's own question dialog (`AskUserQuestion`) and says to ask in text or to call `ask_owner`, depending on presence.
- **Mode** (`strict`, `soft`, `off`) and the finish check are the owner's setting per workbench ([workbench-methodology.md](workbench-methodology.md)). Any failure to read them means strict.

## Presence

- `owner_presence` is one row, written only by the Desktop (`OwnerPresenceCenter`, rules in `OwnerPresencePolicy`): app active, key window on the workbench with this session's pane selected, screen unlocked and awake.
- Written on entry and every 30 s. A loss is written after 2 s, a lock or display sleep at once, a quit clears it.
- Go (`db.OwnerPresentIn`) believes a row at most 90 s old; any read error means absent.

## A terminal question raised to an ask

- A question let through is kept in `terminal_sessions.chat_question` with its time. Only Go writes it. It is cleared by the next Stop that records none, the owner's next prompt, a turn the agent starts itself, a new run or conversation, or being raised.
- **The Desktop decides when to raise it** (`ChatQuestionEscalationPolicy`): the owner was already away, or has left for 90 s, or is present and silent for 10 minutes. Text in the prompt defers it, 30 minutes at most.
- **Go files it:** `workbench escalate-question` takes the question and inserts the ask in one transaction, only while that question is still stored and the agent still waits on that turn end. Otherwise it returns `gone`. So it is never raised twice.
- `busy`, `open_cap` and a CLI that could not start are tried again at most once a minute. Any other error stops the runs for that question. It always exits 0; the envelopes are pinned in `cmd/testdata/escalate/` and decoded by Swift too.
- Watchtower never withdraws a raised ask. The skill tells the agent to do so when the owner answered in the terminal.
- **Limits:** questions are raised only while the Desktop runs. The phone shows the stored summary with its reason line, and a raised text over the hub's size cap says to open the ask on the Mac.

## On the Mac

- `OwnerAsksViewModel` belongs to `WorkbenchesViewModel`, so drafts, pending answers and the drawer survive navigation. It polls every 5 s while the Workbench tab is visible. Quitting with unsent drafts asks first.
- **A Full ask opens its drawer by itself**, beside the terminal: only when it fits, only for a session on screen, never over another drawer and never taking the keyboard. × keeps the draft and stops that ask from opening again. A Quick ask, or one filed outside the app, never opens by itself. Splits: [workbench-sessions-panel.md](workbench-sessions-panel.md).
- The closed asks list (**▸ N closed**) is a mode of the same drawer.
- `ask #N` in a session's terminal output is a link when that ask belongs to the workbench (`OwnerAskTerminalLinks`). A plain click waits for the double-click interval, and does nothing while the terminal's program reports the mouse.
- **Links in the agent's text** go through `OwnerAskLinks`: `path:line` opens Files, permitted schemes open in the system, every other scheme is stripped before rendering.

## Keys in the drawer

- ⌘↩ presses the kind's primary button, ⌘⇧↩ a review's **Request changes**. They go through `OwnerAsksViewModel.pressKey` and never act on the draft directly.
- **Never use `.keyboardShortcut` here:** SwiftUI runs it before the focused view, so it would take ⌘↩ from the terminal, Monaco and every comment field. `OwnerAskKeyCatcher` takes keys only when nothing, or the drawer's own read-only text, has the keyboard.
- A click inside the drawer takes the keyboard to it. When the drawer goes, `handBackKeyboard` returns it to the view that had it, unless another drawer remains, that view is hidden, or the owner moved the keyboard since.
- Bare keys (`OwnerAskKeyMap`, by key code, so they work in any layout) act only while the drawer is active. ⌃⌘A, **Show Waiting for You**, is the one key that may take the keyboard from a terminal.

## Asks for other clients

- `watchtower workbench asks --json [--workbench N] [--open]` lists asks read-only and never migrates. Failures are `{"ok": false, "error"}` with exit 0. An ask whose payload does not parse has `payload_error`.
- There is no CLI verb that answers an ask.

## Tests

`internal/asks`, `internal/db/owner_asks_test.go`, `internal/tools/workbench_asks_test.go`, `cmd/workbench_askguard_test.go`, `WatchtowerDesktop/Tests/OwnerAsksViewModelTests.swift`, and the `testProj12_…` and `TestProj13_…` guards.
