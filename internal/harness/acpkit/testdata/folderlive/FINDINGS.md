# How long OpenCode, Copilot and Antigravity keep an MCP server

**Question.** Is `watchtower mcp --read-folder … --ready-file F` still running, and so still holding the shared lock on `F`, when the agent's turn is over (`Prompt` returned, the agent not closed yet)? The folder check of a call rests on it.

**Answer.** Yes for all three (macOS). OpenCode and Copilot: two runs each on 2026-12-26; the table has the second. Antigravity: one run on 2026-12-27.

| | OpenCode v2.5.1 | Copilot CLI 1.0.125 | Antigravity CLI 1.5.30 |
|---|---|---|---|
| Model | `folderStub`, a scripted local server | the CLI's default, on a signed-in account | `gemini-helium`, on a signed-in account |
| Ready file there | yes | yes | yes |
| Lock held at the end of the turn | yes | yes | yes |
| Servers started | 1 | 1 | 1 |
| From the start of the CLI to the end of the turn (OpenCode and Copilot: first run; the second counted a `--version` call too) | 16.6 s | 16.0 s | 25.6 s |
| Answer | what `folder_read` returned, with the word that only the file has, then 500 filler words | 446 words, with the word that only the file has | 499 words, with the word that only the file has |

**Limits.**

- OpenCode on its own free model gave no answer: "Free usage limit reached". So the stub called `folder_read` and streamed for ten seconds; OpenCode, its launch flags and our server were the real ones. A turn with a real model was not seen.
- One tool call per turn, turns of 16 to 26 s, no cancelled turn: a limit on an idle or an old server would not show. The server was gone within 10 s of closing the agent; when it ends otherwise is not known.
- `copilot --version` alone can name a newer version than the calls run: they have `--no-auto-update`, and so does the version above.

**Again:** `WATCHTOWER_LIVE_FOLDER=opencode go test ./internal/harness/opencode -run TestFolderLive_ServerLifetime -v -count=1`, and the same with `copilot` for `./internal/harness/copilot` or `agy` for `./internal/harness/agy` (one request on the account's quota).

# Whole folder turns through the module clients

`TestFolderLive_Turn`, 2026-12-27, macOS: four turns, one request each, through the client that Watchtower itself uses.

**Copilot CLI 1.0.125, the CLI's default model.**

- First run, results of at most 40 KB: `files` failed. The server sent the whole page, and the answer lacked its end. Copilot writes a tool result over 20 KiB (its documented default, `COPILOT_LARGE_OUTPUT_THRESHOLD_BYTES`) to a file and shows the model a preview. So the limit is 16 KB.
- Second run, 16 KB: all four passed, with one server start each. The server was alive at the end of the three finished turns.

| Turn | Time | Seen |
|---|---|---|
| files | 14.7 s | 3 `folder_read`; the page whole; both forbidden files refused, neither word in the client's tool results or in the answer |
| short | 5.5 s | no call |
| long | 34.4 s, 27.9 s of it after the first tool result | 5 calls, 2312 words |
| cancelled | 10.9 s | no process left |

**Antigravity CLI 1.5.30, model gemini-helium.**

- First run: `files` failed, the other three passed. agy gives the model a tool result inline up to about 9 KB (9022 bytes seen inline, about 10.3 KB not). A longer one it writes to a file under its private root and reads with its own `read_file`, and Watchtower's guard stopped the turn there. The guard now lets exactly that read pass. In a separate probe, results of 10.3, 13.7 and 16.4 KB reached the model whole this way, for one more model turn each.
- Second run, with that fix: all four passed, with one server start each. The server was alive at the end of the three finished turns.

| Turn | Time | Seen |
|---|---|---|
| files | 18.4 s | 3 `folder_read`; all four marker words of the page in the answer; the server refused both forbidden files (the answer names both), neither word in the client's tool results or in the answer |
| short | 3.3 s | no call |
| long | 69.8 s, 58.1 s of it after the first tool result | 5 calls, 4138 words |
| cancelled | 7.2 s | no process of agy or of the server left |

**OpenCode v2.5.1, model `claude-agent/haiku`** (an earlier run stopped before any request: it was not signed in). All four passed, with one server start each. The server was alive at the end of the three finished turns.

| Turn | Time | Seen |
|---|---|---|
| files | 7.1 s | 3 `folder_read`; the page whole; both forbidden files refused, neither word in the client's tool results or in the answer |
| short | 2.5 s | no call |
| long | 25.8 s, 22.5 s of it after the first tool result | 5 calls, 1578 words |
| cancelled | 3.3 s | 1 call, no process left |

**Limits.** Only the `--folder-only` server ran live, the one with `--db-path` did not. A search match that loses context lines to stay within the limit was not seen live.

**Again:** `WATCHTOWER_LIVE_FOLDER=copilot go test ./internal/harness/copilot -run TestFolderLive_Turn -v -count=1`, and the same with `opencode` for `./internal/harness/opencode` or `agy` for `./internal/harness/agy` (four requests on the account's quota).
