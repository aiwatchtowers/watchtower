# AI chat: a local model's turns stay out of cloud prompts

While a source is ticked under **On This Mac Only** (`ai.local_only`, [local-only-raw-data.md](local-only-raw-data.md)), an answer of a model on this Mac may quote raw text of that source. So every reader that puts chat text into a cloud model's prompt leaves those answers out, each with the owner message it answers.

## The replay

- A turn on a model that is not on this Mac replays without the local turns (`chat_messages.provider`). The reply opens with one line that says so, once for each switch.
- **Dual path:** Go `internal/chat/local_turns.go` for the main chat and the prompts Go builds; Swift `EmbeddedChatReplay.withoutLocalTurns` for the other embedded chats.
- Which provider is local is a capability (LLMTRANSPORT-01): `LocalServer` in `internal/providers/caps`, and the catalog row's `kind` on the Mac (`AIModelCatalog.mayBeLocalAnswer`). On the Mac an unknown provider counts as local, and so does every answer while the catalog is not read. A turn first waits for a catalog read that is running.
- The replay names no artifact version that the tools would refuse. An answer that holds only the line about left-out turns counts as no answer when the turn fails (`HasAnswer`).

## The other readers

`WithoutLocalTurns` (`internal/db/local_turns.go`) filters them too, without a line about it:

- a target's next step (`ListRecentChatTurns`);
- the instructions miner and the coach (`ListOwnerChatTurnsSince`);
- memory's chat statements (`ListOwnerChatTurns`);
- the chat title, which then uses the owner's first message alone;
- `get_chat_history`, `list_chat_artifacts` and `get_chat_artifact`. An artifact goes by the message it names, so the owner's edit of a local one stays out too.

They ask the setting at every read (`db.LeaveOutLocalTurns`; the three tools use `Call.HiddenSources`, so a model on this Mac gets its own turns). A tick reaches a running daemon at once. **A new reader of chat text for a prompt needs the same filter.**

More places with the same rule:

- `artifact_edit` refuses to change a local model's version unless a local model answers, because the new version would belong to a cloud answer. For the same reason the owner's edit of such a version stays with its answer, also after a move to another branch (`editMessageTx`).
- A kept artifact of a local model is left out of `search_knowledge` and `get_knowledge_document` (`notLocalArtifact`).
- The ideas consolidator needs no rule: its own call runs on the local model while anything is ticked.

## Text joined to the turn itself

The replay filter never sees this text, so it follows the rule on its own.

- The block about earlier actions gives a cloud model the id, tool and status of each action, never the result or error (Go `chatstore.OutcomesText`, Swift `AgentToolsContract.actionsSinceLastTurnBlock`).
- In the main chat the daemon sends both forms (`chat.Command` `text` and `local_text`). The session checks the model before each turn and picks one.
- A Watchman chat's proposals lose the result, the error and the arguments a local model wrote (`latestProposals`).

## Inbox cards

- A card of an automation or a proposal goes to a chat or an agent without its title and body while anything is ticked. "Inbox card #5" stands for the title (`InboxCardSubject`), read at the press.
- The card's own buttons may quote a source too. The text of a Chat button goes to the composer: the owner reads it and sends it.
- An Agent button then starts no session (`handInboxCardToAgent`). It makes the task and opens it on the board, and the owner starts it. The task has no parent, so a target handed to Watchman never covers it. This stops only the start: other sessions of that workbench can read the task's text from the board at once.

## Known limits (accepted)

- The Mac cannot check where an Ollama model runs. An embedded chat keeps the turns for any Ollama model, also one that its server passes to the cloud.
- `provider = 'ollama'` does not say where the model ran. An answer of an Ollama model on another machine counts as local, so a chat on such a model forgets its own turns while a source is ticked. A local answer from before the tick is left out too.
- What the owner quotes or comments on is sent as the owner's own words.
- The block about earlier actions is made when the owner sends. A tick between that moment and the start of the turn does not change it.
- A statement in a local turn that memory skipped while a source was ticked is not picked up after the owner unticks.
- A message that starts with `remember:`, `decided:` or `fact:` is the owner's order. Its text is saved whichever model answers, and cloud models may read it.
