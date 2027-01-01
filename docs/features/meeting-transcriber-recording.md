# Meeting Transcriber: recording

How the Mac captures a meeting, keeps the audio safe, and queues it for transcription. Overview: [meeting-transcriber.md](meeting-transcriber.md).

`MeetingRecorderCenter` on `AppState` runs all of it, so a recording survives navigation. `SystemAudioRecorder` does the capture: microphone and system audio through a CoreAudio process tap and a private aggregate device (macOS 14.4+), with no virtual audio driver and no ffmpeg.

## Microphone gain (`MicAGC`)

- Off by default (`transcription.micAGC`), until proved on real recordings. The recorder reads it through `MicAGC.isEnabled`, not through `TranscriptionConfig`.
- The gain is slow and clamped to 1–6x. It acts on the mic term only, before the 0.9-weighted `tanhf` mix. Do not level the whole mix: that drives the signal into clipping.
- **The gate is the ratio of mic to system audio, not the mic level.** A cycle adapts the level only when the mic RMS is above `dominanceFactor` (2, the same test as `RoleAssigner`) times the system RMS and above an absolute floor. Own speech can be quieter than the call bleeding into the mic, so an absolute level cannot tell them apart.
- **The adapt gate and the apply gate are separate.** Applying per ~10 ms cycle modulates the owner's speech at syllable rate. An admitted cycle holds the gain for `holdSec` (1 s); a clearly system-dominant cycle cancels it at once; an unclear cycle coasts on it.
- Time constants are wall-clock (2 s up, 0.2 s back), so the result does not depend on the IO buffer size. The gain ramps across the frames of a cycle.
- The `rec_X.activity` sidecar keeps the raw mic level, so the role check is not changed by the gain. The diarizer does hear the changed mix.

## Mic mute

- The mic icon on the capsule and in the live panel calls `setMicMuted`. It does nothing unless capturing, and resets when the capture ends.
- `AudioRecording.setMicMuted` is required and has no default, so a recorder cannot show a mute it never applied.
- The muted mic feeds the mix, the `.activity` sidecar and the level meter alike: a muted stretch is absent from the file and from the owner's role. `MicMute.ramp` glides to avoid a click. The gain control still judges the raw mic.
- It does not touch the call app's own mute.

## Audio device changes

- A process tap is bound to the devices present when it was made. On a change of the default input or output device the recorder rebuilds the tap, the aggregate device and the IO proc.
- **The new chain is made before the old one breaks.** A failure before the switch leaves the running capture as it was; if the new device does not start, the old proc starts again. Only the time between the two procs is lost.
- The file, the live stream and the `.activity` sidecar go on. Each rebuild makes a new rate converter. A device that cannot report its rate fails the rebuild: do not fall back to 48 kHz. The rate is read again after IO starts, for a Bluetooth headset that switches to its call profile.
- `TapReattachController` (pure, in `WatchtowerCore`) joins a burst into one rebuild after 1 s, retries a failure twice, 2 s apart, then waits for the next change. `stop()` cancels a waiting rebuild and waits for a running one.
- The key is `transcription.reattachSystemAudio` ("Follow audio device changes"), on by default and read at the start. The rebuild never asks for permissions.

## The audio file

- New recordings are ADTS AAC: `rec_<ts>.aac`, 16 kHz mono, 32 kbps (`captureAudioExtension`). Each packet has its own header, so a file that was never closed (a crash, or macOS 14, which has no `AVAudioFile.close()`) still gives every packet that reached the disk.
- Old recordings are AAC in CAF (`.caf`) and phone recordings `.m4a`. All three stay readable everywhere (`recordingAudioExtensions`); nothing is renamed or converted.
- ADTS has no priming metadata. `AudioFileDecoder` skips the encoder's leading frames itself (`adtsPrimingFrames`), so decoded times match the player and the `.activity` bins. It is exact for our own files; an `.aac` from another encoder can be tens of ms off.
- **A file without audio is never read as silence.** A 0-byte `.aac` throws `AudioFileDecoderError.noAudio`; a CAF without its packet table throws `.notFinalized`; an unreadable header fails as `conversionFailed`. Otherwise the owner would read "No speech recognized".
- A CAF is readable only after its writer closed it. There is no automatic repair: the packet table needs the AAC frame boundaries, and Apple's decoder accepts a truncated packet without an error, so they cannot be found by trial. An external decoder can read the raw AAC-LC stream after the 4-byte edit count of the `data` chunk.

### After Stop

- `SystemAudioRecorder.verifyFinalized` reads the header. If frames were written but no packet is listed, stop throws `AudioRecordingError.notFinalized` with the result it would have returned.
- When the capture owns its live pass this is not fatal: the live text is saved as usual, with plain text in place of roles because the decode fails. With empty live text the job takes the batch path and fails there with the decoder's reason.
- Without a live pass the job fails with that message. The file is kept in every case, and Retry decodes it again.

## Playback

- The scrubber (`AudioPlaybackCenter`) and voice clips (`ClipPlayer`) play through `PreciseAudioPlayback`, an `AVPlayer` with precise timing. Do not use `AVAudioPlayer`: it guesses an ADTS duration from the bitrate, and seeks land minutes off.
- The duration loads after the player is made and is 0 until then; `AudioPlayerControlView` uses the stored duration as the range meanwhile.
- `currentTime` reports the target of a seek until the seek lands. A missing file throws at creation; a file found undecodable later comes through `playbackError`.

## Capture slot and job queue

- There is one capture slot and one serial queue (`jobs`), kept in stop order. A new recording can start while earlier ones are processed. Each job carries its own event, title and live output, so a recording is saved against the event it was started for.
- The queue works one job at a time, so saves and voice-registry writes never mix. It starts the oldest job that **can** start.
- **Single-engine invariant.** A job that must transcribe never starts while a capture is active; it is skipped, labelled "Waiting for the recording to stop" (`jobsWaitingForCapture`), and goes first among batch jobs when the capture stops.
- A recording started during a batch job parks its live pass (`liveEngineState = .waiting`) until the engine is free, then catches up from the buffered stream. No audio is lost.
- A job that already has its text (the live result, or a transcript kept by a failed save) needs no engine and runs during the next capture. That costs CPU and memory in the call: the roles need a full decode and the diarizer.
- `activeJobID` is the job being worked. `engineJobID` is only a batch job that holds the engine, from its turn to the end of its transcription; only that one parks a live pass.
- A failed job stays in the queue and can be retried. `RecordingIndicatorView` shows one pill per job.

## Crash recovery

- A `pending_transcripts` row is written at the record start: the event, the title and the private flag. After transcription the text and its metadata go into the same row, so a failed save is retried without transcribing again. The row goes when the save succeeds.
- Keeping that text is best effort: if it fails, a retry transcribes again.
- `restorePendingOnLaunch` runs once the database is open. It offers every row whose audio is still there, and every `rec_*` file with neither a row nor a saved transcript, oldest first. The owner chooses what to transcribe.
- **A file without a row is offered as private**, because its flag is unknown. The pill's lock lets the owner open it first.
- A dismissed recording keeps its row as a tombstone and is never offered again. Rows whose audio is gone are removed at launch.
- Files of an older build (`.meta`, `.txt`, `.json` sidecars, the `recorder.pending*` defaults) are imported once (`LegacyRecordingSidecarImport`).
- An `.aac` recovered after a crash transcribes up to the crash. A `.caf` that was never closed cannot be read.

## Recordings from the iPhone

- The hub puts an upload in its queue, and `PhoneRecordingQueue` in the app claims it and calls `ingestPhoneRecording`. See Recordings in [mobile-companion.md](mobile-companion.md).
- The ingest first checks that the file is audio. It reserves `rec_<ts>[-N].m4a` with an exclusive insert into `pending_transcripts`, copies the file off the main actor, and enqueues a job. It never goes through the recovery list. Without a database it throws `PhoneIngestError.databaseUnavailable`.
- Names come through `RecordingNameClaims`, the same claims that a Mac capture holds until its start resolves, so two recordings of one second never share a name. The claims are in memory only.
- A failed copy removes only what this ingest made. The reservation keeps the `upload_id`, so a crash in the middle finds the recording again and does not ingest it twice.
- The hub's audio is removed only after the transcript is saved. On a failure it stays until the hub's own prune.
- A phone recording has the mic only and no `.activity` sidecar: speakers are separated, but the owner's role from the mic level is skipped. It follows the "private by default" setting.
- Job observers (`addJobObserver`) get every phase and the saved transcript id, by the audio URL.

## The indicator

- The stack of pills floats over the window and reserves no space. An empty strip was judged worse than a rare overlap.
- Its place is a corner (`recordingIndicator.corner`, bottom trailing by default) and an offset (`recordingIndicator.offsetX`, `recordingIndicator.offsetY`). On a drop the anchor is the corner of the quadrant under the stack's centre; within 24 pt of an edge the axis docks.
- The offset is clamped at every draw, so a small window never hides a pill. Only the pill backgrounds start a drag: the buttons keep their clicks, and the live panel keeps text selection.
- While the stack is flush with its edge (`occupiedHeight`), the extract pill moves above it (`extractPillLift`) and the meeting banner below it (`bannerDrop`).
- Stop and the other red main actions use `.kitDestructive`. Do not use the system `.borderedProminent`: it redraws from window state and can draw a blank red plate.

## Code and tests

- `WatchtowerDesktop/Sources/Services/MeetingRecorderCenter.swift` and its `+PhoneIngest`, `+Private`, `+RecordingNames`, `+Support`, `+Upgrade`, `+VoiceRegistry` files; `WatchtowerDesktop/Sources/Services/Transcription/` for the recorder, gain and decoder.
- Tests: `MicAGCTests`, `TapReattachControllerTests`, `AudioFileIntegrityTests`, `AudioFileDecoderTests`, `PreciseAudioPlaybackTests`, `MeetingRecorderLiveJobQueueTests`, `MeetingRecorderPhoneIngestTests`, `MeetingRecorderCancelPhoneJobsTests`, `LegacyRecordingSidecarImportTests`, `RecordingIndicatorViewTests`.
