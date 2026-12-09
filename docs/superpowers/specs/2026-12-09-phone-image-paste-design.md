# iPhone: images in chat, workchat, session start and new target

**Target:** #2761 (tasks #2762–#2767) · **Status:** draft for owner review

## Goal

On the iPhone the owner can add an image — pasted from the clipboard, picked from the photo library, or taken with the camera — in four places, and the image reaches the Mac:

| Place | Today | After |
|---|---|---|
| AI chat composer | camera / library / files, no clipboard | + **Paste** |
| Workchat (session terminal chat) | text only | images → file paths typed with the line, as the Mac's Workchat does |
| Start session sheet | brief text only | images → file paths appended to the first prompt |
| New target sheet | title / intent / priority only | images → the target's images (`project_target_images`) |

The Mac is not changed (no image field in the Mac's new-target sheet).

## Decisions

- Sources everywhere: clipboard + photo library + camera — ask #2286.
- Clipboard the iOS way: long-press in the text field → the system **Paste**, the image lands inside the field as a thumbnail (as in Messages); a user-initiated Paste shows no "Allow Paste?" prompt. Replaces the `PasteButton` row of ask #2286 after the owner rejected the first mockups ("не iPhone way") — conversation 2026-12-09, mockups ask #2293 round 2.
- Photo Library and Camera from a round **+** left of the field (a system menu); the chat's + keeps Files — conversation 2026-12-09.
- Start session: image paths go into the first prompt — ask #2286.
- Phone only; the Mac's sheets are not touched — ask #2286.
- One new upload kind shared by workchat, start and target (not three) — conversation (plan on #2761, approved with ask #2286).

## 1. Phone UI (all four places)

- **Paste:** a new iOS text view `PastingTextView` (`WatchtowerChat/Sources/ChatUI/Platform/iOS/`, a `UITextView` subclass, the phone twin of the Mac's `PastingTextView`). Its edit menu offers Paste when the pasteboard has an image or text (`hasImages`/`hasStrings`, which read no content and show no prompt); Paste with an image hands each image's bytes to `onPasteData` — the shared composer's existing hook — and inserts no text; a text-only Paste stays the system's. The phone's chat composer field, the workchat field, the start sheet's brief and the target sheet's intent all use it.
- **+ button** left of the field: a system `Menu` with Photo Library (`PhotosPicker`, `maxSelectionCount` = 4 minus the images already in) and Camera; the chat's + also keeps Files. The three workbench places are images only.
- Picked or pasted bytes go through `ChatAttachmentPrep.prepare` (HEIC → JPEG, an image over 5 MB downsized), then into the field as rounded thumbnails above the text: ✕ removes; uploading shows a ring; a failed upload shows a red badge, a tap gives Retry / Remove. Send / Start / Add stays disabled until every image is uploaded.
- At most 4 images per send / start / target create: at 4 the + (and the sheets' photo/camera buttons) are disabled and "Up to 4 images" shows; a paste that would pass 4 takes the first ones that fit and shows the same line.
- The chat (§2) needs nothing else. The three workbench places use the new upload (§3).

## 2. Chat: Paste only

The phone's `ChatComposerTextInput` becomes the iOS `PastingTextView`; `ChatConversationView` passes `onPasteData` → `attach(data:fileName: "Pasted image.<ext>")`. The chat's pills are already thumbnails with ✕. Wire and Go are unchanged.

## 3. New upload kind `workbench_upload`

Modelled on `chat_attachment` (`internal/hub/actions/chat_attachment.go`, `handlers/chat_attachment.go`, Kit `ChatAttachmentUpload.swift`).

- **Record:** plain name `wbupload-<upload_id>`, payload `{upload_id, workbench_id, name, mime, size, device_id, hub_id?, status: "pending"}`, the image as the record's sealed asset.
- **Hub intake** (`handlers.IntakeWorkbenchUpload`): the device must be linked (the processor's check, as for the chat); each consumer applies its own grant before it uses a file (§4, §5: `typing_allowed`; §6: the board grant), and an upload from a device that may not use it is only ever swept; the workbench must exist; the declared size ≤ 5 MB; download, decrypt in memory, validate as an image (`chatstore.ValidateAttachment`, png/jpeg/gif/webp, ≤ 5 MB); write `<workspace>/phone_uploads/<upload_id>.<ext>` 0600 in a 0700 folder, via temp file + rename (a crash never leaves a half file under the final name). Answer `applied {upload_id}`, or `failed` with the reason. Ledgered under the plain name like the chat: the same upload read twice is stored once.
- **Consumers** name uploads by id in `upload_ids` (≤ 4). The hub resolves an id to `<workspace>/phone_uploads/<id>.*`, and only when the upload's ledger row says `applied` for **the same device** — another phone's upload id is `invalid_params`.
- **Lifetime:** a consumer moves (workchat, target) or keeps (start) the file. `sweepTemps` and the hub's housekeeping tick remove a `phone_uploads` file older than 7 days (start images, §5, are kept that long; uploads whose action never came are orphans).

### Failure modes

| Failure | What happens | Test |
|---|---|---|
| Hub dies mid-download | temp `.sealed` and `.part` removed by `sweepTemps` at the next start; the upload stays `pending`, is processed again | `TestWorkbenchUploadACrashedIntakeLeavesNoFile` |
| Upload applied, action never sent (phone killed) | file orphaned; removed after 7 days | `TestPhoneUploadsSweepDropsOldFiles` |
| Action arrives before its upload is applied | consumer answers `failed` `upload_pending` (retryable); phone sends uploads first and enqueues the action only after every upload echo is `applied`, so this is the out-of-order relay case only | `TestSessionInputWithAPendingUploadIsRetryable` |
| Upload refused (not an image, too large) | `failed` with the message; phone's pill shows it with Retry/✕; Send stays disabled while a pill is failed | Kit `WorkbenchUploadTests`, phone `WorkbenchImageStripTests` |
| Hub restarts between upload and action | the file and the ledger row survive; the action finds it | `TestAnUploadSurvivesAHubRestart` |
| Hub stops mid-apply of the consumer action | `outcome_unknown` (the three kinds are non-idempotent, never replayed); the files may already be moved, so the phone marks every image of the draft for re-upload and the next Send uploads them again under new ids | phone `testOutcomeUnknownReuploadsBeforeResend` |

**Writers of `phone_uploads/`:** only the hub's intake (create) and the consumers/sweep (move/remove). A consumer claims a file by `os.Rename` into its destination: two actions naming one id (phone resend) — the first rename wins, the second sees the file gone and answers from the ledger of its own action (resends of the same action are already deduplicated by the action ledger, so this is a different action reusing an id → `invalid_params`).

## 4. Workchat: `session_input` with `upload_ids`

- `SessionInputParams` gains `uploadIds: [String]?` (Kit `WorkbenchActionParams.swift:188`).
- `handlers/session_input.go`, at accept time (before verdict / hold): for each id, rename the file into `<dir of the DB>/workchat-attachments/<sessionID>/<yyyyMMdd-HHmmss>-<n>.<ext>` — the Mac's `WorkchatAttachmentStore` layout, so its session-exit removal and launch sweep cover these files. The typed line is `SanitizeInput(text)` + `" "` + the paths joined by spaces. An empty text is allowed when there is at least one upload. The 1–4000 rule (`MaxInputLength`) applies to the composed line; over it is `invalid_params` "The message with its images is too long" and the files stay in `phone_uploads` (nothing moved before the check: lengths are computed from the planned paths first).
- The composed line is what `held_session_lines` keeps, so a held line retried after a hub restart types the same paths.
- Phone bubble: the phone's pending line shows the thumbnails it sent; the session feed shows the agent's transcript, where the line carries the paths (v1 limit: no image preview from the feed).

**Writers of `workchat-attachments/<sid>/`:** the Mac Desktop's paste (`WorkchatAttachmentStore.save`, names `<stamp>-<n>`, check-then-create) and the hub. The hub names its files `<stamp>-p<n>` and creates them with `O_EXCL`, so the two writers never pick the same name and neither overwrites the other. Removal: only the Mac (session exit, launch sweep) — unchanged; a file the hub moves in after the session exited is removed by the next launch sweep. Test `TestSessionInputImageNamesNeverCollideWithTheMacs`.

**PROJ-16 (inventory `workbench.md`):** its "one sanitised line, 1–4000 characters" now reads for the composed line (text + paths); every grant, state and hold rule is unchanged. This is an amendment of a locked contract's wording and needs the owner's approval (asked with this spec). Guard tests: all `TestProj16_*` in `internal/hub/actions/handlers/session_input_test.go` send text-only lines and keep passing unchanged; a new supporting test `TestProj16_ImagesFromAnUnallowedDeviceTypeNothing` (no grant → `device_not_allowed`, no file moved).

## 5. Start session: `session_start` with `upload_ids`

- `SessionStartParams` gains `uploadIds: [String]?`.
- `handlers/session_start.go` (`startOne`, `startUntargeted`): uploads need `typing_allowed` (same rule as the edited brief; without it a target start ignores them, like the brief — PROJ-16 unchanged). The hub resolves the paths (kept in `phone_uploads`, not moved: the session id does not exist yet when the prompt is built at `sessionstart/start.go:682`) and appends to the brief: `\n\nImages: <path1> <path2>`. An untargeted start may then have an empty brief text when it carries images. `StartBriefLimit` (4000) counts the text only; paths are extra (≤ 4 × ~120 chars).
- The files live 7 days (§3 sweep). v1 limit: an agent reading the image after 7 days finds it gone.
- Failure: the start fails after the paths were added → nothing moved, the files stay for the sweep. Test `TestSessionStartAppendsImagePaths`, `TestSessionStartImagesIgnoredWithoutTyping`.

## 6. New target: `board_target_create` with `upload_ids`

- `BoardTargetCreateParams` gains `uploadIds: [String]?`.
- `ingestImages` / `attach` / `undo` move from `internal/tools/workbench_images.go` to an exported helper in `internal/workbenchfiles` (or `internal/tools` exports them) — the MCP `create_targets` keeps its behaviour, same tests.
- `createTarget` ingests the upload files before its transaction (copy into `project_files/<workbench>/`, dedup by sha256), attaches them inside the same `WithTx` as the target row, `undo` on a failed write; on success the `phone_uploads` files are removed. A crash after the commit and before the removal leaves the upload file for the 7-day sweep (the target already has its copy).
- Grant: the one `board_target_create` already needs; nothing new.
- Limit 20 images per target (`MaxTargetImages`), 4 per create.
- Test `TestBoardTargetCreateAttachesUploads`, `TestBoardTargetCreateUndoesCopiesOnFailure`. Guard tests for `create_targets images` (`internal/tools/workbench_targets_test.go`) keep passing after the move.

## 7. Contract and fixtures

- `wbupload-` record + three params fields go into `WatchtowerKit/Tests/Fixtures/link/hub_contract_cases.json` (read by `internal/hub/wire/contract_test.go` and Kit `RelayPayloadTests`), and the nudge fixture (`nudge_fixture_test.go`): a stored upload refreshes nothing; a consumer refreshes what it refreshes today (+ the target images slice for §6).
- `dispatcher.go` / `processor.go` route `KindWorkbenchUpload` like `KindChatAttachment`.

## 8. Tasks

| Task | Board | Spec | Tests (beyond the named ones) |
|---|---|---|---|
| 1 Chat Paste | #2762 | §1, §2 | phone `ChatAttachmentAndCopyTests` (+ paste case) |
| 2 Upload kind | #2763 | §3, §7 | Go `handlers`, `actions`, `wire` contract; Kit `WorkbenchUploadTests` |
| 3 Workchat | #2764 | §1, §4 | `session_input_test.go` incl. all `TestProj16_*`; phone `SessionInputSender` tests |
| 4 Start | #2765 | §1, §5 | `session_start_test.go`; phone `StartSessionFormModel` tests |
| 5 Target | #2766 | §1, §6 | `board_test.go`, `internal/tools` targets tests; phone `BoardWriter` tests |
| 6 Docs | #2767 | all | `go test ./docs/guide` |

Task 1 is independent; 3–5 depend on 2 and are parallel to each other.

## v1 limits

- The workchat feed shows paths, not previews, for images sent from the phone.
- Start-session images live 7 days.
- No long-press paste into the text fields.
