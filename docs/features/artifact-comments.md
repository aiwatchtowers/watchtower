# Comments on a chat artifact

The owner selects passages of an artifact in the chat's side panel, writes a comment on each, and **Send N comments** sends them together as one ordinary chat message. Contract CHAT-05 in [docs/inventory/chat.md](../inventory/chat.md): adding a comment sends nothing. Use: [guide](../guide/features/ai-chat-artifacts.md).

## How it works

- Table `chat_artifact_comments`. Only the chat engine writes it (`internal/chatengine/artifacts.go`); the panel reads it. The assistant sees only the sent message.
- **The place of a comment is worked out on every panel reload and never stored** (`ArtifactCommentReanchor.places`). `artifact_version` stays the version it was made on.
- A comment is followed from its own version to the last one on the visible branch. Found in each: live. Missing in one: outdated, also when the same text comes back later, so an old comment never attaches itself again without a word. Made on a version of another answer: hidden until that answer is shown.
- An outdated comment is not sent. It offers **Delete** when it was never sent, **Resolve** when it was. A row that is stored as `outdated` (from older builds) stays outdated.
- The engine refuses a batch with a comment on a hidden version (the branch changed between the read and the Send) and leaves every comment unsent.
- The artifacts contract in the system prompt (`internal/chat/artifacts_contract.go`) tells the assistant to answer with a new version under the same key.

A passage of a chat answer (**Ask about this**) uses the same batch rule: see [chat-redesign.md](chat-redesign.md).

## Code and tests

- `WatchtowerDesktop/Sources/WatchtowerCore/Services/Chat/`: `ArtifactCommentReanchor.swift`, `ArtifactCommentMessage.swift`, `ArtifactCommentsModel.swift`.
- `ArtifactCommentReanchorTests`, `ArtifactCommentMessageTests`, `TestChatengine_ArtifactCommentsMarkedSentInStartTx`.
