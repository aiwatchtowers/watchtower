# AI chat: files, artifacts and the right panel

How the main chat ([chat-redesign.md](chat-redesign.md)) takes files, stores and edits artifacts, and shows them beside the conversation. HTML artifacts have their own rules: [html-artifacts.md](html-artifacts.md). Steps the owner takes: [the guide](../guide/features/ai-chat-artifacts.md).

## Files the owner attaches

- Limits for one file: image (PNG, JPEG, GIF, WebP) 5 MB, PDF 32 MB, text 256 KB. All files of one message: 30 MB as sent, base64 included (`chat.MaxTurnAttachmentEncodedBytes`), so a PDF over about 22 MB is refused before the call, not by the provider.
- Files are stored 0600 under `<workspace>/chat_files/`, one copy per content hash in a conversation. They go to the session as paths on stdin; Go reads and encodes the file.
- Paste (`PasteClassifier`, `PastedContent`) takes file URLs first, then text, then an image, then a PDF. Blank text, or text that is only a link, gives way to an image: a browser's Copy Image puts both on the pasteboard. It does not give way to a PDF. Other image types and large images become a PNG under 5 MB. A folder is refused.

## Artifacts

- The model writes `:::artifact key="…" kind="…" title="…"` fences. Kinds: `document`, `table`, `email`, `slack`, `event`, `code`, `html`. `ArtifactParser` (`WatchtowerChatText`) reads them while the answer streams.
- `chat_artifacts` keeps versions by conversation and key. Version numbers run over the whole conversation, all branches together.
- **The current version** is the highest one whose message is on the visible branch (`db.CurrentChatArtifacts`, `db.CurrentChatArtifact`). With no active leaf, or one that is gone, every message counts.
- **When an answer ends** it replaces the highest version only if `CanReplaceChatArtifact` holds: this answer made it, the owner did not edit it, no comment names it and it is not kept in the knowledge base. Else it adds a version.
- **Dual path:** Go and Swift find the current version with the same rule; both run `internal/db/testdata/current_artifacts_cases.json`.
- Actions of an artifact only open or copy (CHAT-05): a Gmail compose page or `mailto:`, the Slack text to the clipboard and a link, a Google Calendar template. `ArtifactChat05ScanTests` forbids `Process`, `URLSession` and the CLI in those files.
- **Add to Knowledge** pins the version on screen ([knowledge-search.md](knowledge-search.md)).

## `artifact_edit`

The tool changes parts of an artifact without writing it all again. Code: `internal/tools/artifact_edit.go`; the pure half is `internal/chatartifact`. Spec: `docs/superpowers/specs/2026-12-19-chat-finish-spec.md` §2.

- It works only in a main chat without a context (no target, Discuss or Tune chat). A call from another chat is refused before a row exists.
- Arguments: `key`, `base_version`, `edits`, `title`, `attributes`, `reason`. At most 50 edits. Each `old_text` must be in the text exactly once after the edits before it. All edits apply or none.
- `base_version` must be the current version; if not, the answer says which version to read. The same call repeated after a crash answers "already applied" (`edit_request`, a hash of the arguments without the reason).
- The new version belongs to the answer that made it. An edit is refused when that answer is no longer on the visible branch. An artifact written in the same answer can be edited only in the next one.
- While the answer runs, a second edit can go into the same version, by the `CanReplaceChatArtifact` rule. `edit_passages` counts all of them.
- It runs without a card (trust `execute` on `main`): it writes only its own chat's rows. A failure is final at once and never waits for the owner (`Permanent`).
- **The text stays only in the artifact.** The trigger `agent_actions_artifact_edit_settled` reduces a settled row to key, base version and edit count. A process that died in between leaves the text; the daemon's `ScrubStrandedArtifactEdits` reduces that row later. A rebuild of `agent_actions` must create the trigger again.
- The result holds no artifact text. In a Live Slack chat it leaves out the title too.
- A version made by a local model has an extra rule: [chat-redesign-local-turns.md](chat-redesign-local-turns.md).

## The right panel

- One open/closed flag (`ChatViewModel.isInspectorOpen`, `UserDefaults` per database) and the tabs **Artifacts**, **Sources** and, when this chat has a browser, **Browser** (`ChatInspectorPolicy`, `ChatInspectorContent`). The width is 320 to 900 pt.
- Target and embedded chats have no such panel. Left panel, live line and helper view: [unified-chat.md](unified-chat.md).
- **Sources** groups and deduplicates an answer's sources (`ChatSourceGrouping` in `WatchtowerChatText`) by Go's `Source.group`. A row without a group gets one from its title.
- **Expanded**, the panel takes the place of the conversation. It collapses when it closes and on anything only the conversation shows: an error, a turn that did not complete, a search hit, comments sent from the artifact. Another chat never opens expanded.
- **The list** (`ChatArtifactListModel`) holds the current version of each key, newest first. The latest read wins. The Artifacts tab shows the list or one artifact (`ChatArtifactsPlace`, in memory for each chat).

### What opens by itself

- The panel follows a new version only when the newest one was on screen. Otherwise it offers it (`ArtifactPanelModel.readyVersion`), and only a version that arrived while this branch was shown.
- What the owner opens or leaves while an answer runs holds for that answer (`ArtifactAnswerChoice`): an opened artifact stays, a left one does not come back. The next answer starts without a choice.
- An artifact that is not on the new branch gives way to the list (`leaveArtifactNotOnBranch`), but not after a failed read, during a save, or under an open edit while an answer runs.

### Edits of the owner

- Every way out of an artifact (list, branch, chat, tab, closing) keeps an open edit through `KeptArtifactEdits`.
- An edit kept with another answer is named in a line over the list (`keptEditLine`). Until the list is known to be this branch's, the line has no link.

### Show changes

- It compares the version on screen with the one before it on the visible branch (`ArtifactChanges`, `ArtifactDiff`, `ArtifactDiffView`). The work runs off the main actor and is cancelled when a version, the edit or the panel changes.
- Text shows lines and changed words; over 20,000 lines only whole lines (`ArtifactDiff.maxWordLines`). A table compares rows and cells, with columns matched by header name; a table with an open quote is compared as lines. A message shows its fields above the text (`ArtifactField`).
- It is absent for `html` and `event`, for a first version, a draft that is not stored, and while the owner edits.

Tests: `internal/tools/artifact_edit_test.go`, `internal/chatartifact`, `internal/db/chat_artifacts_test.go`, and the Desktop tests named after the types above.
