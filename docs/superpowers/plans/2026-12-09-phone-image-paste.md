# iPhone images in chat, workchat, session start and new target — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The owner adds images (clipboard, library, camera) on the iPhone in the AI chat, the workchat, the start-session sheet and the new-target sheet, and they reach the Mac.

**Architecture:** The chat keeps its `chat_attachment` path and only gains a Paste source. A new relay upload kind `workbench_upload` (`wbupload-<id>`) mirrors `chat_attachment`: the hub stores the image as `<workspace>/phone_uploads/<id>.<ext>`; `session_input`, `session_start` and `board_target_create` name uploads in `upload_ids` and the hub moves / references / ingests them.

**Tech Stack:** Go hub (`internal/hub/actions`, `handlers`), WatchtowerKit (`WatchtowerSync`, `WatchtowerKit` models), SwiftUI iPhone app (`WatchtowerMobile`).

**Spec:** `docs/superpowers/specs/2026-12-09-phone-image-paste-design.md` (approved, ask #2288)

## Global Constraints

- Images only for the three workbench places: png/jpeg/gif/webp, ≤ 5 MB each after `ChatAttachmentPrep.prepare` (HEIC → JPEG, downsize).
- At most 4 images per send / start / create; the phone refuses a 5th with "Up to 4 images"; the hub refuses `upload_ids` longer than 4 with `invalid_params`.
- Upload files: `<workspace>/phone_uploads/<upload_id>.<ext>`, 0600 in a 0700 folder, written via temp + rename; swept when older than 7 days.
- Workchat files: `<dir of the DB>/workchat-attachments/<sessionID>/<yyyyMMdd-HHmmss UTC>-p<n>.<ext>`, created `O_EXCL`.
- PROJ-16 (amended, ask #2288): the 1–4000 rule applies to the composed line `SanitizeInput(text) + " " + paths`; every grant/hold rule unchanged. Update `docs/inventory/workbench.md` PROJ-16 with an "Amended 2026-12-09 (ask #2288)" note.
- Consumers check their own grant before using a file: `session_input` / `session_start` → `typing_allowed`; `board_target_create` → its existing board grant.
- An upload id is usable only when its ledger row is `applied` for the same device; otherwise `upload_pending` (pending, retryable) or `invalid_params` (unknown / another device's).
- No log line carries a file name, path or key.
- Mac UI unchanged.

## Review Focus

1. Clipboard holds a non-image (text, URL) → the Paste row is disabled (PasteButton with `[.image]`), nothing staged. — Task 1 test.
2. Workchat line with images only and empty text → typed line is just the paths, accepted. — Task 3 test `TestSessionInputImagesOnlyLine`.
3. A held line (agent needs approval) with images, then a hub restart → retried line types the same paths, files still in the session folder. — Task 3 test `TestSessionInputHeldImageLineSurvivesRestart`.
4. A target create that fails after ingest (parent deleted mid-way) → no `project_target_images` row, no copied file, upload file kept for the sweep. — Task 5 test `TestBoardTargetCreateUndoesCopiesOnFailure`.
5. The phone sends the action while an upload echo is `failed` → the phone never does: Send / Start / Create stays disabled until every pill is uploaded or removed. — Task 3/4/5 phone tests `testSendWaitsForEveryUpload`.

---

### Task 1: Chat — Paste in the attach menu (#2762)

Depends on: none.

**Files:**
- Modify: `WatchtowerMobile/Sources/Features/Chats/ChatAttachmentPicker.swift` (`ChatAttachmentMenu`: `Source` gains `.paste`; init gains `imagesOnly: Bool = false` that hides `.files`; a `PasteButton(payloadType: Data.self)` row restricted to images via a `Transferable` wrapper `PastedImage` with `DataRepresentation(importedContentType: .image)`).
- Modify: `WatchtowerMobile/Sources/Features/Chats/ChatConversationView.swift:71-90` (handle `.paste(Data)` → `attach(data:fileName:)` with `"Pasted image.<ext>"`, ext from `ChatAttachmentPrep`).
- Test: `WatchtowerMobile/Tests/ChatAttachmentAndCopyTests.swift`.

**Interfaces — Produces:** `ChatAttachmentMenu(imagesOnly: Bool, onPick: (ChatAttachmentMenu.Pick) -> Void)` where `Pick` is `.camera | .library | .files | .pasted(Data)`; `PastedImage: Transferable { let data: Data }`; `ChatAttachmentMenu.pastedName(for data: Data) -> String` ("Pasted image.png" / ".jpg" / …). Tasks 3–5 reuse the menu with `imagesOnly: true`.

- [ ] Step 1: failing tests `testPastedPNGStagesAsPastedImagePNG` (a PNG `Data` through `pastedName` + `ChatAttachmentPrep.prepare` → name "Pasted image.png", mime image/png) and `testImagesOnlyMenuHasNoFilesRow` (`ChatAttachmentMenu.sources(imagesOnly: true) == [.paste, .library, .camera]`). Run `make mobile-test MOBILE_FILTER=ChatAttachmentAndCopyTests` → FAIL.
- [ ] Step 2: implement; run again → PASS. `make lint-swift` clean.
- [ ] Step 3: commit `feat(phone): paste an image into the chat composer (#2762)`.

### Task 2: `workbench_upload` kind — Kit + hub intake + sweep (#2763)

Depends on: none.

**Files:**
- Create: `WatchtowerKit/Sources/WatchtowerSync/Relay/WorkbenchUpload.swift` — `WorkbenchUploadPayload` (same shape as `ChatAttachmentUploadPayload` with `workbenchID` in place of `conversationID`, no `attachmentID`; prefix `"wbupload-"`); generalize `ChatAttachmentUploader.seal/send` into a generic over a small protocol `SealedUploadPayload` (`recordName`, `uploadID`, record kind) rather than copying it.
- Modify: `WatchtowerKit/Sources/WatchtowerSync/Relay/RelayRecordKind.swift` (+ `workbenchUpload`).
- Create: `internal/hub/actions/workbench_upload.go` — `KindWorkbenchUpload = "workbench_upload"`, `WorkbenchUploadPrefix = "wbupload-"`, `WorkbenchUploadIntake` (as `ChatAttachmentIntake` with `WorkbenchID`), `(*Dispatcher).SetWorkbenchUploads(fn, nudges)`, `(*Processor).workbenchUpload(...)` mirroring `chatAttachment` (same ledger/dedup/device/hub/not-delivered checks).
- Modify: `internal/hub/actions/processor.go:795` route the kind.
- Create: `internal/hub/actions/handlers/workbench_upload.go` — `(*Handlers).IntakeWorkbenchUpload(ctx, in) actions.Outcome` (workbench exists; declared size ≤ `chatstore.ImageLimit`; download+decrypt as `openChatFile`; `chatstore.ValidateAttachment` must give an image kind; write temp `.part` then rename to `<UploadsDir>/<id>.<ext>`; `applied {"upload_id": id}`).
- Create: `internal/hub/actions/handlers/phone_uploads.go` — `ResolveUploads(ledger UploadLedger, dir string, device secure.ID, ids []string) ([]string, error)` returning paths, errors `ErrUploadPending` / `ErrUploadUnknown`; `SweepPhoneUploads(dir string, olderThan time.Time) (int, error)`. `UploadLedger` is the narrow interface over `state.Store.Phase(plain)` the consumers need.
- Modify: `internal/hub/actions/handlers/deps.go:~301` wire `SetWorkbenchUploads`, `UploadsDir = <workspace>/phone_uploads`; `internal/hub/wiring.go` `sweepTemps` adds the dir and calls `SweepPhoneUploads(dir, now-7d)`; housekeeping tick calls it too.
- Modify: `WatchtowerKit/Tests/Fixtures/chat/actions.json` (or a new `workbench/uploads.json` read by both sides) with a `wbupload-` pending/applied/failed case; `internal/hub/actions/handlers/nudge_fixture_test.go` entry (refreshes nothing).
- Tests: `internal/hub/actions/workbench_upload_test.go`, `internal/hub/actions/handlers/workbench_upload_test.go`, Kit `WatchtowerKit/Tests/WatchtowerSyncTests/WorkbenchUploadTests.swift`.

**Interfaces — Produces:** Go `handlers.ResolveUploads(...)`, `handlers.ErrUploadPending`, `handlers.ErrUploadUnknown`, `handlers.MaxUploadsPerAction = 4`, reason string `upload_pending` (add to the closed reason list in Go and Kit `ActionReason`). Kit `WorkbenchUploadPayload`, `WorkbenchUploader.seal/send`.

- [ ] Step 1: failing Go tests: `TestWorkbenchUploadStoresAnImage` (PNG → file 0600 at `<dir>/<id>.png`, outcome applied with upload_id), `TestWorkbenchUploadRefusesANonImage` (PDF → failed invalid_params, no file), `TestWorkbenchUploadTwiceStoresOnce` (same record read twice → one file, same echo), `TestWorkbenchUploadACrashedIntakeLeavesNoFile` (download error → no `.part`, no final file), `TestResolveUploadsRefusesAnotherDevicesUpload`, `TestResolveUploadsPendingIsRetryable`, `TestPhoneUploadsSweepDropsOldFiles` (8-day-old file removed, 1-day-old kept; fake clock, no real time). Run `go test ./internal/hub/actions/...` → FAIL.
- [ ] Step 2: implement Go; run → PASS.
- [ ] Step 3: Kit failing tests `testPayloadRoundTripsTheFixture`, `testRecordNameIsWbuploadPrefixed`; `make kit-test FILTER=WorkbenchUploadTests` → FAIL; implement → PASS. Also `make kit-test FILTER='ChatAttachment|RelayPayloadTests'` (the uploader generalization must not change the chat's bytes).
- [ ] Step 4: `go test ./internal/hub/... ./internal/hub/wire/`, `make lint-diff`, `make lint-swift`.
- [ ] Step 5: commit `feat(hub): workbench_upload — phone images for workbench actions (#2763)`.

### Task 3: Workchat images (#2764)

Depends on: Task 1, Task 2.

**Files:**
- Modify: `WatchtowerKit/Sources/WatchtowerKit/Models/WorkbenchActionParams.swift:188` `SessionInputParams` + `uploadIDs: [String]?` (key `uploadIds`, omitted when nil so existing bytes stay).
- Modify: `internal/hub/actions/handlers/session_input.go` — read `upload_ids` (≤ 4); after the grant check (an unallowed device → `device_not_allowed`, nothing moved), `ResolveUploads`, plan destination names, compose the line, check 1–4000 on the composed line, then `os.Rename` each file into `<workchatRoot>/<sid>/<stamp>-p<n>.<ext>` (`O_EXCL` reservation first); the composed line goes into hold/delivery as today. New dep `WorkchatRoot string` (`filepath.Join(filepath.Dir(dbPath), "workchat-attachments")`).
- Modify: `docs/inventory/workbench.md` PROJ-16 — amended note (Global Constraints).
- Phone: `WatchtowerMobile/Sources/DesignSystem/WorkchatComposerBar.swift` (attach button → `ChatAttachmentMenu(imagesOnly: true)`, thumbnail strip with ✕/Retry), `WorkchatModel.swift` / `SessionInputSender.swift` (stage → upload each via `WorkbenchUploader`, wait for applied echoes, then send `session_input` with `uploadIDs`; Send disabled while any upload is not applied; allow empty text when images are staged).
- Tests: `internal/hub/actions/handlers/session_input_test.go`, `WatchtowerMobile/Tests/SessionInputSenderTests.swift`, `WorkchatWiringTests.swift`.

**Interfaces — Consumes:** Task 2 `ResolveUploads`, `MaxUploadsPerAction`, `WorkbenchUploader`; Task 1 menu. **Produces:** phone `StagedImages` model (`[ComposerAttachment]` + `upload(using:) async -> [String]?` returning upload ids when all applied) in `WatchtowerMobile/Sources/Features/Workbench/StagedImages.swift`, reused by Tasks 4–5.

- [ ] Step 1: failing Go tests: `TestSessionInputTypesImagePaths` (text "look" + 2 uploads → typed line `look <root>/<sid>/<stamp>-p1.png <root>/<sid>/<stamp>-p2.png`, files moved, uploads gone), `TestSessionInputImagesOnlyLine`, `TestSessionInputComposedLineOver4000IsRefused` (nothing moved), `TestSessionInputWithAPendingUploadIsRetryable` (`upload_pending`), `TestSessionInputImageNamesNeverCollideWithTheMacs` (a Mac file `<stamp>-1.png` present → hub writes `-p1`), `TestSessionInputHeldImageLineSurvivesRestart`, `TestProj16_ImagesFromAnUnallowedDeviceTypeNothing`. Run `go test ./internal/hub/actions/handlers -run 'SessionInput|Proj16'` → FAIL.
- [ ] Step 2: implement; run → PASS, including every existing `TestProj16_*` unchanged.
- [ ] Step 3: phone failing tests `testSendWaitsForEveryUpload`, `testImagesOnlySendIsAllowed`, `testSessionInputParamsOmitUploadIdsWhenNone` (Kit, bytes of a text-only line unchanged); implement → `make mobile-test MOBILE_FILTER='SessionInputSenderTests|WorkchatWiringTests'` and `make kit-test FILTER=SessionInputText` PASS.
- [ ] Step 4: `make lint-diff`, `make lint-swift`; commit `feat(workchat): images from the phone typed as file paths (#2764)`.

### Task 4: Start session images (#2765)

Depends on: Task 2, Task 3 (`StagedImages`).

**Files:**
- Modify: `WorkbenchActionParams.swift:151` `SessionStartParams` + `uploadIDs: [String]?`.
- Modify: `internal/hub/actions/handlers/session_start.go` (`startOne`, `startUntargeted`): read `upload_ids`; ignored with the brief when the device lacks `typing_allowed` (target start), refused with it for untargeted (already refused); `ResolveUploads`; brief becomes `brief + "\n\nImages: " + strings.Join(paths, " ")` (just `"Images: …"` when the brief is empty); `StartBriefLimit` counts the text only; files stay in `phone_uploads`.
- Phone: `StartSessionSheet.swift` (attach button + strip under the brief editor), `StartSessionFormModel.swift` / `SessionStarter.swift` (upload before the start; Start disabled while uploads are pending/failed; untargeted start may have empty brief with images).
- Tests: `session_start_test.go`, `WatchtowerMobile/Tests/StartSheetWiringTests.swift`.

- [ ] Step 1: failing Go tests `TestSessionStartAppendsImagePaths` (fake `Sessions.Start` captures `StartRequest.Brief` ending in `Images: <dir>/<id>.png`), `TestSessionStartImagesIgnoredWithoutTyping`, `TestSessionStartImagesOnlyUntargeted` (empty brief + 1 upload → started), `TestSessionStartWithAPendingUploadIsRetryable`. Also run `TestProj16_AnEditedBriefFromAnUnallowedDeviceIsIgnored` unchanged. → FAIL then implement → PASS.
- [ ] Step 2: phone failing tests `testStartWaitsForEveryUpload`, `testStartParamsCarryUploadIds`; implement → `make mobile-test MOBILE_FILTER=StartSheetWiringTests` PASS.
- [ ] Step 3: lint; commit `feat(phone): images in the start-session brief (#2765)`.

### Task 5: New target images (#2766)

Depends on: Task 2, Task 3 (`StagedImages`).

**Files:**
- Move: `ingestImages`, `ingestedImages.attach`, `undo`, `discardUnreferenced` from `internal/tools/workbench_images.go` to `internal/workbenchfiles/attach.go` as exported `Ingest(d *db.DB, store Store, workbenchID int64, paths []string) (*Ingested, error)`, `(*Ingested).Attach(tx, workbenchID, targetID, paths) error`, `(*Ingested).Undo(d, workbenchID, err) error`; `internal/tools` calls them (its `ValidationError` mapping stays in `internal/tools`).
- Modify: `WorkbenchActionParams.swift:123` `BoardTargetCreateParams` + `uploadIDs: [String]?`.
- Modify: `internal/hub/actions/handlers/board.go:201` `createTarget`: `ResolveUploads` → `workbenchfiles.Ingest` before `WithTx` → `Attach` inside it → on error `Undo` → on success remove the upload files.
- Phone: `NewBoardTargetSheet.swift` (attach + strip), `BoardWriter.swift` / `BoardWriteModel.swift` (upload, then create with `uploadIDs`; Create disabled while uploads not applied).
- Tests: `board_test.go`, `internal/workbenchfiles/attach_test.go`, `internal/tools/workbench_targets_test.go` (unchanged, must pass), `WatchtowerMobile/Tests/BoardWriteWiringTests.swift`.

- [ ] Step 1: failing Go tests `TestBoardTargetCreateAttachesUploads` (2 uploads → 2 `project_target_images` rows, copies under `project_files/<wb>/`, upload files removed), `TestBoardTargetCreateUndoesCopiesOnFailure` (parent deleted → no row, no copy, upload files kept), `TestBoardTargetCreateRefusesFiveUploads`. → FAIL; implement → PASS; `go test ./internal/tools/ ./internal/workbenchfiles/` PASS.
- [ ] Step 2: phone failing test `testCreateWaitsForEveryUpload`, `testCreateParamsCarryUploadIds`; implement → `make mobile-test MOBILE_FILTER=BoardWriteWiringTests` PASS.
- [ ] Step 3: lint; commit `feat(phone): images on a new target (#2766)`.

### Task 6: Docs (#2767)

Depends on: Tasks 1–5.

**Files:** `docs/features/iphone-chat.md` (Paste), `docs/features/mobile-companion.md` (workbench_upload, upload_ids, sweep, v1 limits), `docs/features/README.md` summary line, the phone page in `docs/guide/` (follow `docs/guide/WRITING.md`).

- [ ] Step 1: write; `go test ./docs/guide` PASS (8 KB cap).
- [ ] Step 2: commit `docs: iPhone images (#2767)`.

### Phase gate (controller)

`make test`, `make test-swift`, `make lint-all`, `make mobile-test`, `go test ./cmd/...`, `scripts/leak-check.sh`, then the PR into main.
