# Antigravity CLI as a provider

Part of [model-provider-registry.md](model-provider-registry.md). Id `agy`; the row, capabilities and clients come from the module `internal/harness/agy` (`TestAgyClients`). The harness as a whole is in [agy-harness.md](agy-harness.md). The live facts below were seen on agy 1.5.30.

## Models and routing

- **No default models.** An empty tier is agy's own choice, also when the other tier is pinned (`TestAgyAgentClient`). `ai models` lists none for it and never starts agy, so a missing or broken agy changes no other row (`TestAIModels_AgyNotInstalled`, `TestAIModels_AgyModelsFailIsolated`).
- **A reserve only by the owner's choice.** `quota` is true ([claude-plan-limits.md](claude-plan-limits.md)), yet agy is in no default fallback pair: the owner lists it in `ai.fallback.peers` (`TestFallbackDefaultPairOnly`). A failed agy call never goes silently to another provider (`TestBackgroundAI_NoSilentFallbackForAgy`).
- **Not there:** web search and the chat gate.

## Folders

`SetReadFolder` gives the call one server, `watchtower mcp --read-folder`, instead of the ordinary one. agy starts in its own empty folder, never in the one it reads, and the call has a process of its own, also in a kept chat. When the turn ends, the server must still live (`acpkit.ToolServerAlive`); if not, the turn fails as `transport`, and its tokens are still recorded. Limits: [adding-a-harness.md](adding-a-harness.md). Tests: `internal/harness/agy/folder_test.go`.

## The turn cap of `agent()`

`turn_cap` is `counted` (AUTO-08): a call that needs model response 13 is cancelled and fails as `budget`, also when its answer was already there.

- agy has no flag for it, so `acpkit.TurnLimit` counts. agy sends one `usage_update` with a `turnUsage` per model response, so parallel tools are one turn. A version that sends none is counted from the stream, with the limits of [OpenCode's cap](model-provider-registry-opencode.md#the-turn-cap-of-agent).
- A refusal of the tool guard stays the reason on either side of the cap. The stopped process gets no other call.
- **Limit:** the update comes after the response's text, so a streaming client can show the text of response 13 before the failure. `agent()` does not stream. Other calls have no cap.
- Tests: `TestAgyMaxTurns` and its variants, `TestAgyTurnMarker`, the suite's `turn-cap-*` cells.

## Agy's own tools and long results

- **The tool guard is the last line.** The permission rules in the private root stop file reads, writes and commands. No rule stops web search; the agent file removes it. An agy that does not find or ignores that file says nothing and has the search again. `tool_guard.go` ends the run at any other tool, which can be after a query went out (`TestAgyIgnoresTheAgentAndSearches`).
- **A long tool result is read from a file.** Above about 9 KB agy stores the result in its private root, sends a `file://` path as the result, and reads it with its own `read_file`. The guard allows exactly that read: this place in this call's own root, links resolved, a regular file, and only `Path`, `StartLine` and `EndLine` as input.
- The chat then shows the file's text (1 MiB at most), never the read. A file that cannot be read, or a text that still names the private root, gives "The result was too long to show here.", and the turn goes on.
- **Each stored result costs one more model turn of the cap**, more when the model reads it in parts. Tests: `internal/harness/agy/stored_result_test.go`, `TestFolderTurn_StandIn`.
- **Limit:** a finished tool call carries its result twice, so a result near 4 MiB passes acpkit's 8 MiB line limit, and the call fails as `transport_crashed`.

## Failures

- **A broken agent is a failure.** agy sends "failed to construct executor: …" as a normal answer without usage. It becomes a `capability` failure and is never shown as an answer (`TestAgyExecutorFailureIsNoAnswer`).
- **A lost sign-in** is an `auth` failure, "Sign in to Antigravity CLI", and opens no browser. It was seen once, cause unknown.
