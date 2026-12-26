# How long OpenCode and Copilot keep an MCP server

**Question.** Is `watchtower mcp --read-folder … --ready-file F` still running, and so still holding the shared lock on `F`, when the agent's turn is over (`Prompt` returned, the agent not closed yet)? The folder check of a call rests on it.

**Answer.** Yes for both, seen in two runs each on 2026-12-26 (macOS); the table has the second.

| | OpenCode v2.5.1 | Copilot CLI 1.0.125 |
|---|---|---|
| Model | `folderStub`, a scripted local server | the CLI's default, on a signed-in account |
| Ready file there | yes | yes |
| Lock held at the end of the turn | yes | yes |
| Servers started | 1 | 1 |
| From the start of the CLI to the end of the turn (first run; the second counted a `--version` call too) | 16.6 s | 16.0 s |
| Answer | what `folder_read` returned, with the word that only the file has, then 500 filler words | 446 words, with the word that only the file has |

**Limits.**

- OpenCode on its own free model gave no answer: "Free usage limit reached". So the stub called `folder_read` and streamed for ten seconds; OpenCode, its launch flags and our server were the real ones. A turn with a real model was not seen.
- One tool call per turn, turns of about 16 s, no cancelled turn: a limit on an idle or an old server would not show. The server was gone within 10 s of closing the agent; when it ends otherwise is not known.
- `copilot --version` alone can name a newer version than the calls run: they have `--no-auto-update`, and so does the version above.

**Again:** `WATCHTOWER_LIVE_FOLDER=opencode go test ./internal/harness/opencode -run TestFolderLive_ServerLifetime -v -count=1`, and the same with `copilot` for `./internal/harness/copilot` (one request on the account's quota).
