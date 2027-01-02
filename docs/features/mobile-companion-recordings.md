# Mobile companion: calendar and recordings on the phone

The phone shows the calendar, records a meeting or a voice note, sends the sound to its tower, and shows the recap the Mac made. Calendar and Recordings open from Apps. Overview: [mobile-companion.md](mobile-companion.md). Specs: `docs/superpowers/specs/2026-10-07-mobile-poc-design.md` (recording, calendar) and `docs/superpowers/specs/2026-10-12-mobile-e2e-encryption-research.md` (sealing). The Mac's half: [mobile-companion-hub.md](mobile-companion-hub.md), "Phone recordings on the Mac", and [meeting-transcriber.md](meeting-transcriber.md).

Code: `WatchtowerMobile/Sources/Features/Calendar/`, `Features/Recording/`, `Features/Recordings/`; the Kit's `RecordingUploader` and `ReplicaStore+PhoneRecordings.swift`.

## Capture

`PhoneRecorderController` belongs to `AppEnvironment`, so a capture survives navigation and Minimize.

- **Format.** `AVAudioCaptureEngine` writes mono AAC, 44.1 kHz, 64 kbps, as an `.m4a` in 10 s MP4 fragments. A capture cut short by a kill therefore plays up to its last fragment. Files are in Application Support, `phone-recordings/<uuid>.m4a`.
- **A pause releases the audio.** The engine stops, the audio session is deactivated and the ticker stops. So a paused capture does not keep the app alive through the `audio` background mode. An interruption (a call, Siri) is a pause into the same file; one that ends without `.shouldResume` stays paused.
- **60 minutes paused** (`PhoneRecorderController.pauseLimit`) finish and save the capture through the normal Stop path, mark the row `auto_finished` and post a local notification. A suspended app's timer cannot fire, so the return to the foreground checks the limit too. A failed save posts its own notification (`onAutoFinishFailed`), because the owner is usually away.
- A change of the audio route (AirPods, CarPlay) ends the capture with a notice and saves what was written.
- The limit is 3 h (`maximumDuration`), with a notice 5 min before. Less than 1 s is thrown away.
- Record on an event ties the capture to that event. A voice note, tied to no event, starts with **Record a voice note** at the bottom of the Recordings list.
- **Marks** (`phone_recording_marks`) stay on the phone and are never uploaded. The recap shows them as jump points.

## Sealing

- A finished recording is sealed once (`RecordingUploader.sealPending`): the sound goes to `<id>.enc` under a fresh `K_asset`, and the sealed `recording_upload` envelope, its wire name and the sealed file's path are stored in one row update. With a locked keychain the row waits with its plain file until the unlock.
- **Both files stay until the tower confirms** with `received`. Then both are deleted.
- The 90 MB cap (`maximumAssetBytes`) is checked on the plain file.
- **A new epoch.** Each pass drops the seal of a row sealed under an older epoch (`unsealStaleEpochs`) and seals it again: same wire name, new envelope, new key. Without this the hub would refuse it for good after its 7-day grace.
- A re-seal writes a **new** file name (`<id>-<n>.enc`), because an older queued save can still point at the old file. The old file goes after the new save replaced that one, or at the next launch. A row whose save is in flight is left alone.
- A seal belongs to one link. Held audio adopted after a new link is registered and sealed again.

## Upload

`RecordingUploader` is the only writer of the `phone_recordings` ledger: `recording` → `waiting` → `uploading` → `delivered`, or `failed` with the hub's message. File names are stored relative to the folder, because iOS may move it between launches.

- **Retry of a failed row** sends the stored envelope unchanged: same record name, same sequence number. The hub's ledger absorbs a duplicate. A local failure (file gone, over 90 MB, no readable sound) has no Retry.
- **Backoff.** The attempt is counted before the save, so one the process dies in still counts. Waits: 1 min, 5 min, 30 min, 2 h, 6 h (`retryDelays`), at most 6 attempts (`uploadAttemptCap`).
- **Stuck.** Past the cap the row reads "Upload stuck" with Retry, which resets the backoff. While the tower's heartbeat is stale or absent the row reads "Waiting for the tower to wake" instead, whatever its attempts (`PhoneUploadStage`).
- **No timer.** Passes run on the return to the foreground, at a capture's finish, at a link and on Retry. They run only while the app is active (`UploadRetryGate`), so a background launch uploads nothing.
- **After a restart.** `recoverOnLaunch` finalizes a `recording` row from its file and deletes files that no row names. An `uploading` row is already in the transport's durable queue. It is saved again only by the first foreground pass that finds the tower online, and only when due: a recording that waits for a sleeping tower never walks toward "stuck".
- Two exceptions save at once: a row this pass sealed again, and `uploading` rows after the transport store was wiped (their queue is gone).

## Calendar

- `CalendarReplicaModel` reads `calendar_event` and `meeting_transcript` in one snapshot, for Apps and the Inbox tab.
- **Agenda**: a seven-day strip from today, then the day: all-day events first, then by start, with the current or next meeting as a card with Record and Prep. Times use the phone's clock; an all-day event uses `localStart(in:)`.
- **Event**: attendees, prep points, linked targets (read-only), the recording's state, Join only with a usable link, and no Record for an all-day event. What the hub cut shows as "N more on your tower". Targets cannot be made here.
- **Next meeting**: the next event that is not all-day and has not ended. It shows in the Inbox under Working and on top of Apps.

## Recordings and the recap

- The list has "In progress" (uploads and the Mac's jobs) and "Earlier" (ready transcripts). A phone recording and its transcript are one entry, matched by `phone_recording_id` or the `recording_job` id. A recap is new when it was made after the app's first launch and not opened yet; this is kept on the phone only.
- `RecapView` has Recap and Transcript, read from the `segments.json` asset. A missing or unreadable asset is said so, never drawn as an empty transcript.
- **Held audio.** A recording held for a tower this phone no longer links offers **Share** and **Delete**. It is never sent to another tower, which may be someone else's. One held for a linked tower offers neither, because that session adopts it.
- **Unreadable audio** (`.held/unreadable`) is one row, "N recordings couldn't be read", with Share and Delete per file. Sealed copies moved there are not listed, and go once no audio is left.
- Every change of the hold runs under `HoldGate`, then each session reads the hold again (`reloadHeldRecordings`). Several towers: [mobile-companion-multi-hub.md](mobile-companion-multi-hub.md), "Recordings across towers".

## Tests

- Phone: `RecorderTests`, `RecordingUploadWiringTests`, `RecordingsWiringTests`, `RecordingHoldTests`, `MultiHubRecordingTests`, `CalendarWiringTests`, `NowWiringTests`.
- Kit: `RecordingUploaderTests`, `RecordingUploadPayloadTests`, `ReplicaSliceAssetTests`.
