# Mobile companion: the workbench on the phone

The Workbench tab: sessions, the board, asks, starting and closing sessions, typing, images and permission answers. Overview: [mobile-companion.md](mobile-companion.md). What the hub does with each action: [go-hub.md](go-hub.md). The workbench itself: [workbench.md](workbench.md); contracts PROJ-16, PROJ-17, PROJ-18, PROJ-21 in `docs/inventory/workbench.md`. The live dialog: [session-chat-feed.md](session-chat-feed.md).

Code: `WatchtowerMobile/Sources/Features/Workbench/` and `Features/Asks/`.

## Common rules of a write

- Every write is an action in the outbox ([mobile-companion-kit.md](mobile-companion-kit.md)). `SendGuard` allows one in flight per subject: one answer per ask, one start per target, one line per session.
- An `applied` echo removes the pending row and hands its `result` to the applied observer (`HubSession.appliedObserver`). A `received` or `held` echo only marks the row (`echo_status`, `reason`, `answered_at`). A row reads "Received by your tower" after that, not "running": a hold does not prove that the work runs.
- A refusal shows the tower's own sentence with Dismiss. Nothing is sent again by itself; only a tap sends, as a new action.
- **Shown at tap time.** A status, priority, comment, reply or new top-level target shows at once as a `PendingOverlay` until the replica shows the effect. The echo alone never clears it; a refusal drops it. Rules, writers and winners: [live-link.md](live-link.md).
- Sending without the tower awake reads "Waiting for your tower" (`MacStatus`), else "Sending…".

## Sessions as the record gives them

- The hub publishes at most 100 workbenches, the first ones by name (`maxWorkbenches`).
- The dot, the ring and the caption come from the `terminal_session` record. The phone adds only an age: the time in the current state from `state_at`, or `last_active_at` for a session that is not live. `state_at` does not move when a state repeats, so it is not the time of the last tool call.
- The merged share ("· 25 merged", "(unchecked)", "· merged not checked") is worded by the Kit's `MergedShareText`, the twin of Core's `SessionReportPresentation`, pinned by `merged_share_cases.json`.
- `WorkbenchMenuModel.sections` has Waiting for you, Working, Ended (24 h) and a folded "N older". An open ask whose session is not listed shows on top.
- `MacReachability` has three values: online (heartbeat under 2100 s old), asleep (older, linked), offline (none or unlinked). It feeds the chip, the away banner, the "as of" labels and the composer's note.
- What a phone may send to a session is in the record's `phone` key (`TerminalSessionState.takesFromPhone`). A record from an older tower without the key uses the Kit's bundled Claude Code row: a Claude Code session takes everything, any other agent nothing.

## Session screen

- `SessionScreen` draws the workchat (`WorkchatView`), or the Watchman chat when the session has a `watchman_session` record. The report and the timeline are in `SessionReportView`, behind the actions menu.
- **Report card.** Done and total targets with one segment a target (one per run above 24). In-progress segments are not orange: orange is for waiting.
- On open the phone asks for a fresh report (`session_report_request`), at most once per session per 60 s. A failed send does not hold that throttle.
- **No transcript leaves the tower, with one exception**: `session_chat`, the dialog entries, only while the phone has that session's chat open (FEED-02, FEED-05). The phone keeps the last 20 chats for 7 days as ciphertext (`kept_chats`, FEED-06). `SessionDetailWiringTests` pins the exact field lists of the session mirrors (`testTheSessionMirrorsHaveNoTranscriptField`): a new field fails until it is reviewed.

## Board

- Progress is `done_targets / (open_targets + done_targets)`. Session counts are the hub's `session_counts`.
- Quick filters: Waiting for me, Sessions running, High, Blocked, All, Done, Archive. The board opens on the first of Waiting for me, Sessions running and All that has something. Search covers the whole board, archived targets too.
- Lanes follow the workbench record's `board_columns`; an old hub falls back to status order. Folds are kept per hub and workbench (`BoardFolds`) and go with the hub.
- **Sibling order is a triple path**: the phone's `BoardModel.boardOrder`, Core's `WorkbenchBoardOrder` and Go's `boardSiblingOrder` (priority, then status, then id). Change all three together.
- **Writes** (`BoardWriter`): `board_target_status`, `board_target_priority`, `board_comment_add`, `board_comment_reply` (the entity is the root comment), `board_target_create`. `from_status` and `from_priority` are always the values the phone shows.
- **Conflict.** A `conflict` with a `current` value asks "Changed on your tower to <label> — apply anyway?". Yes sends a new action with `from_*` = current. Without `current` it is an ordinary failure.
- A posted comment stays drawn (`PostedComment`, in memory) until the replica has its id, 10 min at most.
- A group's status follows its sub-tasks, so its picker is off; its priority is not. Archived targets are read-only on the phone.
- A new target's title is cut to 200 Unicode scalars on a grapheme boundary, because the hub counts Go runes. Intent, notes and comments take 4000 characters.

## Asks

- **Drafts** (`AskDraftStore`) are in memory, so they survive navigation but not a relaunch. Send is off until `AskDraft.isAnswerable`, with the Mac's rules.
- **Review comments** are anchored in the plain text of the document. The Kit's `PlainTextRendering` gives the same text as Core's `DocumentRendering`, and `CommentAnchorBuilder` ports `CommentAnchor.make`. Both read the shared `anchor-fixtures.json`, so a change goes to both. Known limits: reference links stay literal and raw HTML stays as text. The Mac finds every anchor again.
- **After sending** the form closes. A later refusal is not lost: the ask is still open, its draft stays, and the form opened again shows the refusal. An answer the outbox did not take keeps the form open.
- The delivery line says where the answer went: to the session, typed and waiting for Return, held, queued, the tower's clipboard, or saved with no session running. Once the agent read it, a cached held or queued line goes.
- **A newer round.** On `ask_not_open` the phone follows the `previous_ask_id` chain. If the newest round is open, the screen moves to it and the old draft's free text goes into the new note. Labels, anchors and the verdict do not carry over.
- An ask with `payload_clipped` can only be answered on the tower. A cut document says how much of it the phone has.

## Starting a session

- `SessionStarter` enqueues `session_start` (entity: the target, or none for a start without a target) and `session_stop`. It keeps each `StartAttempt` for the app's lifetime, so the sheet opened again shows the stage.
- **Stages** (`StartStage`): "Sent to your tower" → "Starting <agent>" → open. With `early: true` the hub answers `applied` once the session's row is written, before the agent runs. So a record that is not live, `not_started` and `starting` still means starting.
- No record 180 s after the echo (`StartStage.recordWait`) turns the start `unconfirmed`: waiting, not failed. A record that comes later still opens it. A start past the hub's 30 s deadline is echoed `held` and its own outcome follows, so Try again never makes a second session.
- The sheet that sent the start opens the session by itself, once. After Cancel or Close nothing opens.
- **The brief** is on the wire only from a phone with the typing grant, and only when edited. So an unedited, possibly shortened prompt never replaces the tower's full one.
- A start without a target needs a task text. The hub names it with the AI title (`Deps.NameSession`), only over `title_source = 'auto'`: the owner's rename wins, and between the hub and the Mac's title poll the first title stays. There is no retry.
- A target that already has a session offers **Open it** and **Start a new one**. Open it on a stopped session sends `mode: open_existing`.
- Limits: `session_stop` while the session is still being placed is not handled; a list row whose start went stale while the hub is away keeps "Starting". Tests: `StartSheetWiringTests`.

## Closing a session

**Close Session…** stops the agent, runs the PROJ-18 cleanup and removes the row. Spec: `docs/superpowers/specs/2026-12-12-phone-session-close-design.md`. Hub code: `internal/hub/actions/handlers/session_close.go`.

- The action `session_close` carries `stop`: true when the owner confirmed the text for a live session. It needs the typing grant.
- The hub refuses, and changes nothing, when the agent started working after the confirmation, when the agent does not stop in 15 s, or when another close of this row runs.
- Then it marks the row (`delete_requested_at` with a unique stamp) and runs `sessioncleanup.ApplyClose` (10 min, 5 min for the repository lock). Nothing kept → the row is deleted, `closed`, and the Desktop gets the `session_closed` event, unless a run appeared during the cleanup or the session host cannot answer: then the row stays (`kept`). Anything kept → the mark is cleared and the outcome is `kept` with the reasons. A cleanup error clears the mark and refuses.
- **Who wins.** Whoever deletes the row first: if the Desktop's recovery of marked rows did it, the answer is still `closed`. A Resume on the Mac takes the mark back, and the row stays as `reopened`. Resume refuses a row the phone is closing.
- `closeGroups` (`internal/sessioncleanup/close.go`) mirrors the Desktop's `SessionAutoCleanupOutcome.evaluate`. Both read `internal/sessioncleanup/testdata/outcome_groups.json`: a new reason code needs a group in both.
- On the Desktop, `WorkbenchesViewModel.dropClosedElsewhere` removes the row. After a dropped control connection it queues its marked rows again.
- Limits: a hub restarted through the Desktop's settings is not seen as a reconnect, so marked rows are checked again only at the next reconnect or launch. A list load that read before the mark can show a closed row until the next reload; any action on it answers that it was closed.
- Tests: `session_close_test.go`, `testHubReconnectRequeuesMarkedRows`, `testSessionClosedEventDropsTheRow`.

## Typing into a session

- `SessionInputSender` sends `session_input` (trimmed, 1–4000 characters), `session_finish_request` and, for a held line, `session_input_cancel`.
- `SessionInputModel` shows the composer only when the phone's toggle is on, the grant says `typing_allowed`, and the live session takes input. Otherwise a hint takes its place. A session that needs approval shows the notice and no Send.
- A held line says why: the agent works, approval is needed, text is typed on the tower, or the state cannot be read. Cancel takes it back. A cancel that overtakes its line does nothing, and the line is then handled as usual.
- `delivery: "typed"` means that the text waits for Return on the tower. With `return_held: true` it goes by itself when the tool ends (PROJ-12). The echo is not updated later.
- The field counts laid-out lines (`laidOutLineHeight`) and scrolls only after an edit or a resize, never after the owner's own scroll. The AI chat's composer shares it.
- Tests: `SessionInputWiringTests`, `ActionOutboxTests` (Kit).

## Images

For a session line, a first prompt or a new target. The AI chat has its own path ([iphone-chat.md](iphone-chat.md)).

- Each image is uploaded as soon as it is added (record `wbupload-<upload_id>`, kind `workbench_upload`). The action then names up to 4 in `upload_ids`.
- `IntakeWorkbenchUpload` checks the id, the workbench, the size (5 MB) and the kind from the bytes (png, jpeg, gif, webp). It stores the file **in plaintext**, so that an agent can read it, in `<workspace>/phone_uploads/`, and answers once per upload. Files go after 7 days (`PhoneUploadsKeptFor`).
- `ResolveUploads` takes only an applied upload of the same phone. One the hub has not applied yet answers `upload_pending`. No action moves an upload, so a resend names the same ids.
- On the phone, `StagedImages` holds 4 a draft. HEIC becomes JPEG, a large image is made smaller. No answer in 120 s shows as failed with Retry. Send waits until every image is uploaded.
- **A line**: the hub types the text, then the paths; the 4000 limit counts both. The line stays in the composer until the hub answers. **A start**: the paths are the prompt's last paragraph, only with the typing grant. **A new target**: the files are copied into the workbench's `project_files` and attached in the same transaction; a failure removes the copies.
- Limits: leaving the workchat before the answer drops the staged images. A hub without `workbench_upload` looks like a sleeping tower. A hub crash between the copy and the save can leave an unused copy. The feed shows paths, not previews.

## Permission answers and Interrupt

- `PermissionCardModel` draws the tool, the command and **Allow once** / **Deny** for a pending request. The buttons are live only with the phone's own toggle and the grant's `permissions_allowed`, never with the typing grant.
- **Deny only** (`PermissionAllowBlock`, the hub's own rule) for a shortened request and for an edit of a settings file. Allow on `Bash` asks once more.
- After the tower applied the answer the phone says "Sent to the session", **never "Allowed"**: an answer on the tower that came first wins.
- **Interrupt** is for a working session that takes it, with the typing grant and no pending request.
- Limits: the tower learns of an answer given at its own terminal only when the tool ends, so the phone can show a request that is already allowed. A phone clock more than 2 min behind makes every interrupt `expired`. In the few milliseconds between the prompt and its row, an Interrupt can still hit the prompt. Full contract: PROJ-21.
- Tests: `PermissionCardTests`, `PermissionAnswerWiringTests`.

## Watchman

`WatchmanSessionCenter` reads the `watchman_session` record. Handing a session over, the Watchman chat, its taken messages and starting with Watchman: [watchman.md](watchman.md). A tower that sends no record shows the workchat with no Watchman entry. Tests: `WatchmanSheetTests`, `HandOverSheetTests`, `WatchmanSessionScreenTests`, `NotDeliveredModelTests`.
