# Recording or transcript problems

**Record** does nothing, the pill shows a failure, the transcript holds only your voice, or no recap appears.

## What you see

- An error under the pill: "Microphone access was denied. Enable it in System Settings → Privacy & Security → Microphone." or "System audio recording was denied. Enable it in System Settings → Privacy & Security → Screen & System Audio Recording."
- "Meeting recording requires macOS 14.4 or newer."
- An orange **No call audio** during the call, or a note "No call audio from 15:29 to the end".
- A failed pill with the message "No speech recognized", and **Retry** and **Dismiss**.
- A failed pill with "The recording file was not finalized — the audio is kept for recovery." or "The recording file is not finalized — its audio could not be read. The file is kept for recovery."
- A failed pill with "The recording file contains no audio — nothing reached the disk. The file is kept for recovery."
- A recording with a transcript but no recap.
- A model download pill with **Retry**.
- A pill reading "Waiting for the recording to stop" while another meeting records.
- An old recording that is not in the **Meetings** list.

## Why

Recording needs two macOS permissions, microphone and system audio, and macOS 14.4 or newer. The call's audio is lost when the output device changes mid-call. Transcription runs on your Mac with a speech model that downloads once; the recap is written by your AI provider afterwards.

## Fix

1. **Permission denied:** open the System Settings page named in the message, switch Watchtower on, then start the recording again.
2. **No call audio:** check which output device the call uses. Keep **Follow audio device changes** on in **Settings → Meetings** so the capture follows headphones. Audio already lost cannot be recovered; the transcript will hold only your side.
3. **"No speech recognized":** the note says whether call audio was missing. Fix the device, then press **Retry** on the pill. The audio is kept.
4. **"The recording file was not finalized", "…is not finalized" or "…contains no audio":** Watchtower cannot read any audio from the recording file (for "contains no audio", nothing reached the disk at all), so **Retry** fails the same way. Recordings are saved in a format that stays readable even when the file is never closed properly, so this mostly concerns recordings made by an older Watchtower. "Contains no audio" also appears when a recording stopped before any sound was captured. With live transcription on, the text heard during the call is still saved, without speaker names. The file stays on your Mac until the audio cleanup; if this happens to a new recording after a normal Stop, report it.
5. **Model download failed:** press **Retry** on the download pill once the network is back. A model already downloaded needs no network.
6. **"Waiting for the recording to stop":** nothing is wrong. That recording has to be transcribed from its audio, and transcription waits until the recording in progress stops. It then starts on its own.
7. **No recap:** open the recording and use **Generate recap** on the **Recap** tab, or **Retry recap** under the transcript. A transcript under 200 characters gets no recap by design. With **Meetings** ticked under [On This Mac Only](../concepts/ai-providers-and-cost.md#keep-slack-mail-or-meetings-on-this-mac), the recap area may say more:
   - **"Recap is waiting for the local model"** needs nothing from you. The recap is made once the model is back, or by Claude or Codex if you [allowed that](../concepts/ai-providers-and-cost.md#when-the-local-model-is-unavailable); **Retry recap** tries now and shows what is wrong.
   - **"This meeting is too long for the local model"**: choose a local model with a larger context, or raise the context length in Ollama, then click **Retry recap**.
8. **Wrong transcript:** **Re-transcribe** under the transcript runs it again while the audio file exists. Audio is deleted after 30 days (**Delete audio after N days** in **Settings → Meetings**).
9. **The app quit mid-recording:** at the next launch the pill offers **Transcribe recovered recording**. It transcribes the audio up to the quit; the very end may be missing. A recording an older Watchtower was making when it quit fails instead with "The recording file is not finalized — its audio could not be read." The live text shown during the call is not kept after a quit.
10. **Can't find an old recording:** click the magnifying glass on the **Meetings** tab. With a calendar connected, the timeline shows only your newest 200 recordings. [The search](../features/calendar-and-meeting-prep.md#find-a-recording) looks in every recording, however old. On **No recordings match**, try fewer words and remove filter chips. On **Couldn't load recordings** or **Couldn't search recordings**, click **Try again**.
11. A recap error that names the Claude or Codex tool: [The Claude or Codex tool is not found or not signed in](ai-tool-not-found-or-not-signed-in.md).

## How to check

The pill clears and the recording opens with a transcript and a recap. For the permission, a new test recording shows both voices.

## If it did not help

Two speakers merged into one "Speaker N", or the wrong names, are voice-naming issues on [Meeting recording](../features/meeting-recording.md). A busy transcription queue holds new jobs: "Waiting for previous transcription…" clears on its own.
