# Meeting Transcriber: speakers and voices

How a transcript gets the names of its speakers: roles from the audio, and a registry of known voices. Overview: [meeting-transcriber.md](meeting-transcriber.md).

## Roles

- After Stop, `FluidAudioDiarizer` (behind `SpeakerDiarizing`) separates the speakers, and `RoleAssigner` (pure) maps the timed segments to them. It writes `[Я]`, `[Speaker N]` or a person's name as a line prefix of `transcript_text`.
- `transcription.diarization` is on by default. **Any failure saves the plain transcript; it never fails the job.**
- `transcription.diarizationThreshold` (0.6, accepted in 0.3–0.9) sets the strictness: lower gives more speakers.
- «Я» comes from the `rec_X.activity` sidecar: mic and system level per 100 ms, written by `SystemAudioRecorder` and swept with the other `rec_*` files.
- The owner's voice refines «Я» in a meeting room. The owner is known by the emails of `google_accounts`. A tie goes to the mic-dominant speaker that matches the owner; a winner who is clearly a colleague is refused. With no known owner the mic level decides alone. The rule is in the doc comment of `RoleAssigner.clusterLabels`.
- The `meeting.recap` and `meeting.notes` prompts describe both cases: a line with a `[label]` prefix and a line without one (diarization off, or notes the owner pasted). Keep both, or the model invents speakers (`TestMeetingPromptsSpeakerAttribution`).

## Voice registry

Each known voice is a set of samples in `voice_samples`, matched by the nearest sample. Spec: [voice registry](../superpowers/specs/2026-09-28-voice-registry-design.md). The setting is `transcription.voiceRecognition` (on).

- Every threshold and cap is in `VoiceRegistryPolicy` (`WatchtowerCore`).
- **Confident** names the speaker by itself (`label_source: auto`): best score 0.70 or more (0.75 without an event), 0.10 ahead of the next person, and the person is invited or is the owner.
- Otherwise the voice goes to `voice_label_queue`, and the owner names it in the Voices window ("Who spoke"), opened from the tray, from the notification after the meeting, or from "Listen to samples" on a speaker label.

Invariants, guarded by `VoiceMatcherTests` and `VoiceRetroRelabelerTests`:

- An `auto` sample is made only against an owner `anchor` sample of the same person.
- An import never creates samples of the owner or of a reserved label (`Я`, `Speaker N`).
- Every match, relabel and self-training read takes only `status = 'active'` at the current `model_version`.
- An export has only active `owner` and `auto` samples, never `imported` ones.
- A retro relabel (after an owner's answer, an import activation or a launch) touches only speakers with `label_source: none`. «Я» and named speakers never change.

More rules:

- An imported sample is `pending`: it only suggests (`import_confirm`) until one answer of the owner activates it.
- Export and import use an encrypted `.wtvoices` file (AES-GCM, key from a password by PBKDF2; the password travels apart). It has embeddings only: no audio, text or meeting data.
- **Dual path:** the model version is a literal in migration `00080` and in `VoiceRegistryPolicy.embeddingModelVersion`. They must be equal.

## Code and tests

- `WatchtowerDesktop/Sources/Services/Transcription/RoleAssigner.swift`, `WatchtowerDesktop/Sources/Services/VoiceRegistryCenter.swift`, `WatchtowerDesktop/Sources/Services/MeetingRecorderCenter+VoiceRegistry.swift`, `WatchtowerDesktop/Sources/WatchtowerCore/Services/VoiceRegistry/`.
- Tests: the two above, `VoiceRegistryCenterTests`, `VoiceRegistryQueriesTests`, `MeetingRecorderVoiceRegistryTests`.
