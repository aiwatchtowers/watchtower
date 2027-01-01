# Meeting Transcriber: engines

How audio becomes text: the providers, the windows, the live and batch paths, the defence against text over silence, the engine kept warm, and the model downloads. Overview: [meeting-transcriber.md](meeting-transcriber.md).

## Providers

- `TranscriptionProviderRegistry.all` is the one list. A new provider is one line there and one file in `WatchtowerDesktop/Sources/Services/Transcription/Providers/` that conforms to `TranscriptionProvider`.
- Settings has two pickers, Engine (`transcription.provider`, `whisperkit` when absent) and Model (`transcription.model`, `large-v3-v20240930` when absent).

| Provider | Live | Limits |
|---|---|---|
| `WhisperKitProvider` | yes | The default. Sticky language detection for ru, uk, en. |
| `Qwen3Provider` | yes | Apple silicon. `Qwen3Windower` runs live and batch; no sticky language: a forced hint or detection per window; segments are labelled "auto". |
| `ParakeetProvider` | no | Apple silicon, whole recording at once. |
| `AppleProvider` | no | macOS 26 or newer, no Ukrainian. |

## Windows

- A window is `transcription.windowSec` long (30 s). `WindowPlanner` moves each cut to the quietest 20 ms frame within `transcription.boundarySnapSec` (2.5 s; 0 turns it off). Live and batch use the same planner.
- **Cross-window context** (`transcription.contextPrompt`, off by default, WhisperKit only) gives each window the end of the previous speech window's text. Measured quality was the same at about 1.4 times the decode cost, so it ships off.
- A prompted decode can end at once, or throw, on audio that decodes fine without a prompt. `decodeWithPromptFallback` tries such a window once more without it. If the prompted decode threw and the clean one is empty, the first error is thrown again, so an engine failure never looks like silence.

## Live and batch

- With `transcription.liveTranscription` on (the default) the provider loads at the start of the recording and `StreamingTranscriber` decodes the recorder's 16 kHz stream. The live panel shows finished windows.
- On Stop the live result is saved as it is, without a second decode. If the engine or the stream failed, the job decodes the file in batch (`WindowedTranscriber`, or `Qwen3Windower`). Retry and crash recovery use the same path.
- With it off, nothing loads during the call and the file is decoded after Stop. The flag is read once at the start (`captureLiveEnabled`); the live panel follows that value, not Settings.
- A capture without a live pass never owns, awaits or cancels the live tail of an earlier recording (`consumeLivePassOwnership`).
- **Live must equal batch.** Both share `resolveWindowLanguage`, `contextPromptTail` and `decodeGatedWindow`. The tests compare the output and the sequence of prompts: `StreamingTranscriberTests` (`testMatchesBatchOnSameSamples`, `testMatchesBatchAcrossErrorAndSilenceStreak`, `testMatchesBatchWithSnappingOnSameSamples`, `testMatchesBatchWithSpeechGate`) and `Qwen3WindowerTests.testBatchEqualsLiveWithTheGate`.

## Text over silence

Whisper writes text over audio without speech ("Thank you.", «Продолжение следует...»). Five layers remove it. Spec: [silence hallucinations](../superpowers/specs/2026-10-12-transcript-silence-hallucinations-design.md).

- **L1, window gate.** A window with less than 0.3 s of speech is not decoded and no language is detected on it; it counts as a silent window.
- **L2, segment gate (Whisper).** A segment stays if it overlaps speech by 0.2 s or by 30 % of its length. This is generous on purpose: after a pause Whisper can start a segment many seconds early, and in a doubtful case speech is kept.
- **L3, confidence (Whisper, `WhisperSegmentConfidence`).** A segment goes when its compression is above 2.4, when its own mean log-probability is below −1.6, or when no-speech is above 0.6 and the log-probability below −1.0. The last rule sleeps: WhisperKit 0.18 always reports 0 for no-speech. WhisperKit's segment `avgLogprob` belongs to the whole decode pass, so we compute the segment's own.
- **L4, context.** One silent window ends the cross-window context (`ContextPromptState.silenceLimit`); three with the gate off.
- **L5, muting (Parakeet, Apple).** The detector runs over the recording in 30 s chunks that overlap by 2 s, and every sample outside speech becomes 0. A recording with no speech is not decoded; one that is all speech is not copied.
- The phrase filter (`WhisperHallucinationFilter`) also runs on Qwen3, Parakeet and Apple text. It does not list "thank you": when spoken, it is real speech.

### The speech detector

- `SileroSpeechDetector` (threshold 0.5, minimum speech 0.3 s, minimum silence 0.5 s, padding 0.3 s). Its model loads in the background.
- A run waits for it once: 5 s live (`liveModelWait`), 120 s batch (`batchModelWait`). Until it is ready, windows use `EnergySpeechDetector`; later windows look without waiting and go back to Silero when it arrives.
- A failed load is retried at most once a minute. Any other detector error moves the rest of that recording to the energy detector, never to "no gate".
- One caller's cancellation never cancels the shared load.

### Switch, log and bench

- The hidden key `transcription.speechGate` (on when absent) turns off every layer. Only the phrase filter inside the Whisper engine stays.
- Each recording logs one line with counts and no text: `SpeechGate: dropped vad=… outside_speech=… confidence=… phrase=…`. Counts come back from each call, and the engine keeps no counter, so a live tail and a batch job that share an engine do not mix them.
- The bench is local only. `scripts/transcribe-bench-fetch.sh` downloads public speech samples; `WATCHTOWER_TX_BENCH=1 make test-swift FILTER=TranscriptionHallucinationBenchTests` mixes them with synthetic filler and writes the inserted and lost words and the WER. The knobs are in the test's header. Never use the owner's recordings.
- For Qwen3 in the bench, the MLX metallib must be in the test bundle as the resource bundle `mlx-swift_Cmlx.bundle/default.metallib`; a bare file in `Contents/MacOS` breaks the signature.
- **Known leftovers:** short phrases beside speech or in the trailing silence («Спасибо.», «Играет музыка.»). Their confidence overlaps real speech under noise, and both tighter rules tried would remove real short replies.

## The warm engine

- After a successful job the engine stays parked in `warmTranscriber`, so the next recording does not wait for "Loading model…". It is the fourth holder of the one engine, beside a live pass, a draining live tail and a job.
- Every load goes through `takeWarmOrLoad`. It waits for a running prewarm first, so there is one load, and takes the parked engine only if its key (provider and model) still equals the one in Settings. With nothing parked, it takes the engine that a queued job still holds; a stale key drops that engine. A failed transcription never parks its engine.
- A drained live tail gives its engine straight to a recording that waits for it, if the key still equals Settings; otherwise its own job carries the engine.
- `WarmEnginePolicy.decide` is pure and is the only place that unloads. `startWarmPolicy` asks it every 30 s. It never touches a busy engine, and any running job counts as busy.
- It prewarms when the engine is free, the model is on disk, and a meeting that can be recorded is on or starts within 5 min (`prewarmLead`). Such a meeting (`mayBeRecorded`) is timed, not cancelled, an ordinary event, not declined by the calendar's own account, and has a call link or another person. Rooms do not count.
- A prewarm failure is silent; only the load at record time shows an error. A calendar read error counts as "no meetings".
- `transcription.preloadBeforeMeetings` is on when absent. Off means: load for each recording and drop after it. `MeetingRecorderTestCase.isolatedDefaults()` turns it off; `MeetingRecorderWarmEngineTests` turns it on.

## Model downloads

- `TranscriptionModelProvisioner` holds every running or failed download by provider and model. `ensureDownloaded` serves Settings and the Meetings goal; `prepare` serves a first use, which joins a running download. A background request replaces a download of another model, but never one that a first use waits for.
- A finished download is recorded in `transcription.downloadedModels`, so a launch does not ask the network.
- A model counts as downloaded when that mark is set and its files are not known to be gone (`modelFilesMissing`), or when the engine ships no model of ours (`downloadsModel` is false for Apple). So a recording never waits for Apple's assets, but the Meetings goal's background download still installs them once (`isConfirmedOnDisk`). Files are looked at only for a recorded model, so an owner who never transcribed gets no permission prompt for Documents.
- **Automatic download** (`TranscriptionModelAutoDownload.decide`): only with the Meetings goal saved, onboarding complete and the model not on disk. It waits for the first sync, at most 10 min (`firstSyncMaxWait`). The signal is `last_sync.json`, written after the first Slack pass, so a workspace without Slack always waits the full time. `TranscriptionModelAutoDownloader` asks again every 15 s.
- Without the goal nothing downloads before the first recording. A prewarm never downloads.
- **Loading without the network.** `WhisperKitEngine.load` opens a model whose weight files are on disk without `WhisperKit.download`, which always lists the repository first and fails when the host is blocked. If the folder does not open, `openPreferringLocal` downloads once and opens again; a cancellation never downloads.
- Limits: a tokenizer that was never cached still comes from the network on the first load; a local model is not compared with the host, so an updated one arrives only through a repair; progress is counted per file, so the percent and the time left are approximate.
- `ModelDownloadPill` shows progress, Retry and Dismiss; the tray has the same Retry. The full error goes to the log as `[ModelDownload]`; the owner reads `ModelDownloadText.failureMessage`.

## Tests

`StreamingTranscriberTests`, `Qwen3WindowerTests`, `WhisperPromptFallbackTests`, `SpeechGateWiringTests`, `TranscriptionSettingsTests`, `WarmEnginePolicyTests`, `MeetingRecorderWarmEngineTests`, `TranscriptionModelProvisionerTests`, `TranscriptionModelAutoDownloaderTests`, `TranscriptionModelDownloadTests`, `WhisperKitModelFilesTests`.
