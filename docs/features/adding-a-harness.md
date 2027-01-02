# Adding a harness

A harness is a coding agent or a model server that Watchtower works with. It is an **LLM transport** (a provider Watchtower calls for text, tools and chat: claude, codex, ollama, opencode, agy, copilot), a **Workbench session agent** (a coding agent a terminal session runs: claude, codex, opencode, agy, copilot), or both. Each is one module, `internal/harness/<id>`.

The checklists are short on purpose: their executable form is the completeness tests, which name the harness and what it lacks (`harness X: …`) in both directions, a registered harness with a missing piece and a row that names no registered harness. Run them after each step:

```sh
go test ./internal/agentkind ./internal/sessionagent ./internal/providers/...
go test ./internal/transporttest -run 'TestLLMTRANSPORT01|TestTransportSuite'
go test ./internal/harness/conformance
go test ./cmd -run TestLLMTRANSPORT01
```

The contract is LLMTRANSPORT-01 ([docs/inventory/llm-transport.md](../inventory/llm-transport.md)): consumers decide by capability, never by name, so a new harness needs no consumer change beyond its capability row.

Parts of this note:

- [adding-a-harness-hook-plugin.md](adding-a-harness-hook-plugin.md): an agent that prepares files per session or runs its hooks in a plugin of ours: the run mark, the session host's watch, the held first prompt, lost events.
- [adding-a-harness-registry.md](adding-a-harness-registry.md): `watchtower agents --json`, the Swift side, tool classes, plan usage and the conformance row.
- [adding-a-harness-folder-tools.md](adding-a-harness-folder-tools.md): switching `folder_tools` on and its live tests.
- [adding-a-harness-lessons.md](adding-a-harness-lessons.md): what Copilot, OpenCode and Antigravity taught. Read it before you design a module.

## A Workbench session agent

### 1. The module

- The package registers itself (`harness.Register` in its `init`) and holds all the agent's code: the adapter (`sessionagent.Adapter`, returned from `SessionAdapter()`), its transcript reader, its install and hooks. `internal/harness/codex` and `internal/harness/opencode` are examples.
- `Info()` gives the kind's label and names. `internal/harness` hands every module with a session to `internal/agentkind`, so `Parse`, `SQLKinds`, `Choices` and every refusal text follow. The id is the `terminal_sessions.kind` value; the label is the `agent_label` of its comments.
- Import it in `internal/harness/all`. Go registers modules in dependency order, so `all` sets the display order with `harness.Order`; a module it does not name follows the named ones.
- Host packages never import a module. They reach it through the registry (`harness.Lookup`, `harness.As`) with an interface of their own; a host test that needs it has a `register_test.go` with the module's blank import.
- A kind with no adapter, or an adapter of no kind, fails `sessionagent.Check` at start with its name.
- No migration: `terminal_sessions.kind` names no agent. `internal/harness/all` installs the kind validator (`db.ValidateKind`), which admits every registered module with a session and refuses the rest.
- The agent also needs an LLM provider of the same id: policy and `workbench.default_agent` treat agent kinds as providers.

### 2. Capabilities

- `Caps()` is the source. `make gen-agents` writes `internal/sessionagent/agent_capabilities.json`, the same bytes for the Kit, and the generated Swift files. Never edit one by hand.
- `WatchtowerKit/Tests/Fixtures/workbench/phone_caps.json` is written by hand and pinned on both sides (`TestSessionAgent_PhoneCapsMatchKitFixture`, `AgentSessionCapabilitiesTests`).
- Declare `analytics: false` until an importer reads the agent's transcript.
- Until its hooks map the tool calls the guard judges, set `Caps.Unguarded`: Watchman takes none of its sessions and refuses to start one (`agent_unguarded`). Antigravity has it today. What Watchman does with a request it cannot start is in [watchman-finish.md](watchman-finish.md), "The start path".

### 3. Signals

- The module gives hook specs (`HookSpecs`) that devpack installs, hooks given at launch (`LaunchHooks`), or a pull-only signal (`Watch`).
- A hook runs the generic `watchtower workbench hook --agent <id> <event> [--workbench N]` (`cmd/workbench_hook.go`; the events are `harness.HookEvents()`). A `LaunchHooks` agent finds its row through the terminal's environment and takes no `--workbench`. An unknown id, event or flag is one stderr line and exit 0.
- `SessionAgent.LegacyHookCommands()` lists the older per-verb lines (`workbench session-state --workbench {workbench_id}`, `workbench ask-guard --agent codex --stop`, …) with their events. Claude Code's and Codex's installs still write those lines, because guard WATCHMAN-05, the Desktop's install check and the Codex trust hashes read them exactly. They stay as aliases and find their module only there: a new module declares none, and an old line never changes module.
- An agent whose hooks report the start and end of each tool call says so (`harness.ToolCallReporter`): the Return of a typed line then waits while a call is open.

### 4. Typing into its terminal

- This is data of the module, never a check of its name: `ComposerNewline`, `ComposerExactBackspace` and the `session.input` row (`sessionhost.ProfileFor`, the Desktop's `AgentInputProfile`). Its cases are in `internal/sessionhost/testdata/draft_cases.json`, which Go and Swift both run.
- Every line Watchtower types (an ask's answer, a phone or chat line, `send_to_session`, bus and finish lines) goes through the one host delivery: a bracketed paste, a pause, a Return. Over the owner's draft it adds no Return, and a queued line is held with nothing written.
- `MidturnInput` says that the agent takes a line while it works. Watchtower sends one then only with `Elicitation` too (every form that can open mid-turn raises a state); else the line waits for idle. Codex and OpenCode have the first and not the second.
- For OpenCode the bracketed paste is assumed. In the capture of raw typed bytes CR submits and LF breaks the line; no bracketed paste was captured. The tests prove the bytes the host writes, not what OpenCode does with them.
- A **native route** is optional; with none every line is pasted. Set `Caps.Session.NativeRoute` (`""`, `claude_socket` or `codex_appserver`; a new kind adds a constant in `internal/harness/sessioncaps.go`) and implement the `harness.NativeLines` facet: `LineAddressComplete` and `NewLineRoute`. Its `harness.LineRoute` has `Send(ctx, to, text)`, which returns sent, not sent or unknown, and `LateConfirmed() bool` (`internal/harness/lineroute.go`). `Register` refuses a module with only one of the capability and the facet.
- The host finds the module by kind (`routeFor`, `internal/sessionhost/native.go`) and gives it a `Dial` that opens only a socket of the same user. The address reaches the host through `RegisterRoute` with the run's `WATCHTOWER_RUN_TOKEN` and `WATCHTOWER_RUN_HOST_SOCKET`, from the SessionStart hook (`registerRoute`, `cmd/workbench_register_route.go`) or from a wrapper like `workbench codex-run` when the hook cannot know it. The route's conversation must be the row's, or the line pastes.
- The route's tests follow the two `line_route_test.go` files: confirmation, refusal before any byte, an unconfirmed line (`unknown`), the late confirmation. The delivery rules are in [workbench-native-delivery.md](workbench-native-delivery.md).

### 5. Start and resume

- The adapter gives a launch command, a not-found reason and message, and a wire value for the phone.
- **Session id.** An agent whose id is not a UUID declares its format (`SessionProfile.SessionID`: a prefix and a count of characters). Every check (`harness.ValidSessionID`) and every new id, Go and Swift, follow it.
- **Flags that name a file of the one session** (the app chooses the id, `AppSessionID`): set `LaunchViaCLI` and implement `harness.CLILauncher`. `sessionstart` and `workbench launch-args --session --row` then make the flags right before each start and resume (`harness.PerSessionLaunch`), and call `WorkbenchSetup.InstallUser` for hooks that live in the agent's user folder. `RemoveUser` belongs to `integrate remove`, `CleanupFiles` to `workbench cleanup` and the daemon. `internal/harness/copilot/cli_launch.go` is the example.
- Such a module also implements `harness.UserHooks`, which answers whether those hooks are really in place (Watchman's arming and the ask guard ask it), and recognises every shape of the file it ever shipped as its own.
- **Files of its own before the start**: implement `harness.SessionPreparer`, see [adding-a-harness-hook-plugin.md](adding-a-harness-hook-plugin.md).
- **The agent's home.** When it can differ from this process's, the launch puts it in `LaunchArgs.Env`. If finding it may run a login shell, implement `harness.LaunchHomes`: the caller resolves it once, before its locks and with its own context, and hands it on as `Env.LaunchHome`; nothing after that may ask again. A reader gets the session and the launch folder (`Env.Session`, `Env.LaunchDir`) and looks in the home that launch recorded.
- Rules of the recorded home: keep it under a name of your own, since a child session would take the agent's own variable for the owner's choice. A lookup with no answer changes nothing. A home that is not there is not created. The record is no sign that the session ran; only what the agent itself writes in a turn is.
- **Resume.** `NeverRan` makes a reopen start the session instead of resuming one the agent never created. It stays false when the row knows a run (`SessionLaunch.Ran`), whatever the agent's folders hold. `Unchecked` gives the reason for a notice when they could not be asked.
- An agent whose transcript path comes with Stop, not SessionStart, says so (`harness.StopTranscriptReporter`): the stored path keeps a session whose home was lost on resume.
- **Not built yet**: until the launch exists the module implements `harness.LaunchPending` and every start refuses it. Its row of `integrate status` is then never `ready`: `not_set_up` with its CLI there, the reason as the summary, no `repair_argv`.
- Smaller duties: an agent that signs commits states its trailer's address (`harness.CommitCoAuthor`). One that keeps notes of its own in the owner's home names the files (`harness.OwnNotes`), so Watchman's limits do not take them for system files. Its command name (`Setup.LoginArgv` or the launch recipe) keeps cleanup from ending its processes.

### 6. Transcript lookup and the Desktop

The Desktop needs no code for a new agent: `AgentKind` and the one adapter (`DataSessionAgent`) read the registry row. See [adding-a-harness-registry.md](adding-a-harness-registry.md), "The registry on the Swift side". What the module must get right:

- `session.transcript_lookup` names the lookup the Desktop has for the agent's conversations. `"none"` means "not known", never "no conversation": after a session host restart such a row is relaunched with its valid stored id (`TerminalCenter.hasConversation`, `testAnAgentWithoutATranscriptLookupIsRelaunched`).
- `"stored_path"` (`harness.LookupStoredPath`) is for an agent that mints its own id and whose path comes from a hook: the row's stored path is all there is, on both sides. With no path, or nothing at it, a relaunch or a wake forgets the id and starts fresh with a notice (`conversationToResume`, `rowToLaunch`), said only once the run is up and while the row is still at that launch's `launch_gen`. A path that could not be looked at counts as there.
- When another launch or a hook changed the row meanwhile, nothing is forgotten or said. Another conversation on the row (or the same one with its transcript at another path) is resumed; otherwise this launch starts nothing and leaves the row to the newer one (`ErrRelaunched`, `openedElsewhere`), whose own start may still fail. The conversation found gone is never resumed.
- An open of a row whose open or launch is already under way in this Desktop only focuses it, with no new `launch_gen` (`TerminalCenter.takeOpen`). An open that only adopts the run also moves `launch_gen`; if it comes before the notice is written, the notice is lost.
- With no id the launch leaves the session flag out (`sessionagent.FlagLaunchCommand`, `DataSessionAgent.flagScript`).
- An agent that may ask in its terminal before its first hook (sign-in, folder trust) sets `SessionCaps.StartPrompts`: the Desktop says "May be waiting in the terminal" instead of "Running" until the run's first hook. Lines are held until then for every agent anyway.
- The AI title of a row without a known transcript is asked for once its hooks reported a turn (`TerminalCenter.mayHaveOwnerText`). `Transcript(row).OwnerText` gives the owner's words, from `Row.Dir` (`harness.SessionDir`) when the agent's chat is kept in Watchtower's own folder of the row.

### 7. Smaller facets

Implement one only when the agent has the thing (`internal/harness/`):

- `Account`: the API key variable and how to read a sign-in without a run.
- `ScreenRelay`: its screen starts behind `workbench <verb>`; hooks ask `Active`.
- `GatedChild`: the PATH of a chat child the permission gate answers for. Required with `Caps.LLM.ChatGate`.
- `UserMCP`: its CLI registers MCP servers for the user.
- `sessionfeed.OwnerRecords`: tells for a record the reader could not take whether it may be the owner's line. Without it every such record may be, which only makes Watchman more careful ([watchman-owner-lines.md](watchman-owner-lines.md)).
- `SilentReplier`: its transcript holds a fixed text where the agent ended a turn with nothing to say. Name the text, and the feed shows no such answer. Look for one in real transcripts of a session that a background task woke.
- `CoachFolders`: a `Coach` whose files are plain `AGENTS.md` and `skills/<name>/SKILL.md` in its own folders. Name them (and, with `CoachUserFile`, an owner's file that is not `AGENTS.md`). The coach's and the tuning session's destinations then need no code of their own, but the Desktop's labels and the pinned set of `TestCOACH01_HarnessDestinationsArePinned` do.
- `Analytics.AnalyticsReport`: `TextVariant`, the suffix of report texts that name the agent's own files and tools (add a wording only for a setting that exists; the neutral `.any` one covers the rest); `CountsCompactions` and `CountsDenials`, on only when the import stores those events, else the agent stays out of their rates; the cache rule; and `ListPriceModel` when its calls are not stored under the ids of `internal/pricing`. `TestAnalyticsReport_MeasuredEvents` pins the flags.

### 8. Contract suite

Add a session row in `internal/transporttest` (`adapters` with `Session`, including `installed`), then `go test ./internal/transporttest -update`. Every session scenario is a pass, unsupported (asserted, never skipped) or an open gap. Then add the [conformance row](adding-a-harness-registry.md#the-conformance-row).

## An LLM transport

A new LLM harness writes nothing by hand in `internal/providers`, `internal/providers/transport` or `cmd/transport_wiring.go`: HARNESS-03 keeps its name out of them. (The rows of `claude`, `codex` and `ollama` there are older than this mechanism.)

1. **Provider row.** The module implements `harness.ProviderRow` (display name, kind, default models, report names, subscription). `make gen-agents` writes the rows, each with the module's id and its `Caps().LLM`, into `internal/providers/caps/module_rows.json`. The provider registry and the capability table embed that file, because they sit below the modules and must know every provider in a binary that links none.
   - A stale file fails `TestGenAgentsUpToDate` and `make gen-interface-check`; a broken row, or a second row for an id, stops the program at start. In a merge conflict take either side whole and run `make gen-agents` again.
   - Generated rows come after the older ones and have `RevisionWhenUsed`.
   - A provider whose runs draw on the owner's own plan fills `Subscription` (agent name, plan, usage, limits): the background-AI consent text (`watchtower ai background allow`) reads it. A model server leaves it empty.
2. **Capabilities.** `Caps().LLM` is a literal in the module, never read back from `internal/providers/caps` (that table is generated from it). `ReadFolder` stays `caps.ReadFolderNone` until the steps of "Reading a folder" are done.
3. **Factory.** The module implements `llmclient.Builder` (`internal/harness/llmclient`): `NewGenerator`, `NewQuerier` (also behind the chat's turns) and `NewAgentClient` (an automation's `agent()`, always a background role), each from the neutral `llmclient.Options`. The factory (`transport.constructors`) and cmd's wiring (`wirings`, through `moduleWiring`) take every registered builder. Two transports for one id panic at start; a module without a builder stays `ErrUnwired`. `Options.ConnectionTest` marks `ai test`, which runs before a workspace exists. Examples: `clients.go` in the copilot, opencode and agy modules.
4. **Isolation.** A call must not take in the owner's own MCP servers, hooks or saved approvals of that CLI, nor leave its prompt on disk: Copilot gives every call a home of its own and removes it (`private_home.go`). What a CLI keeps in its own cache counts too: Copilot's tool cache is turned off (`childEnv`, [files-outside-db.md](files-outside-db.md)).
5. **Permissions and tools.** A permission request gets a refusal, and a refused turn is an error, never an empty or half answer. Our MCP server may run unasked, since its write tools only file a proposal for the owner's card (AGENT-01). A CLI can answer without our tools when that server did not start: `watchtower mcp --ready-file <path>` creates the file at the MCP handshake, and Copilot fails a call without it (`tools_not_started`).
6. **Failures.** A classifier types its failures (`providers.Failure` categories, each mapped by `chat.CodeForFailure`); the suite's `fail-*` cells prove it.
7. **Policy.** The organization policy's `AllowedAIProviders` knows the id (`internal/policy`, with its Swift twin over `policy_cases.json`).
8. **Contract suite.** Rows (`adapters` in `internal/transporttest`) whose levels together cover every LLM scenario at batch, stream and chat, then `-update` the golden.
9. **Desktop.** `ai models --json` carries the row, so Settings' picker, the chat's menu and the display names follow. `AIProvider` has no case to add: its values are the registry's `roles.llm` rows (`AgentRegistry.llmRows`), and the tests' constants come from `make gen-agents`. Regenerate `ai_models_capabilities.json` with `go test ./cmd -run TestAIModels_JSONCarriesCapabilities -update`. `AIModelCatalog.fallbackDisplayName` takes a session agent's product name by itself; a harness that is a provider only needs its name there (`ProviderCatalogRegistryTests`, `AIProviderTests`).

### Reading a folder

Code questions, "Not clear?", the decision's Discuss, the Branch reviewer, the spec review and its Discuss threads need a provider that reads a folder. `Caps().LLM.ReadFolder` says how:

| Value | Who | How |
|---|---|---|
| `tools` | Claude | the CLI's own Read, Grep, Glob, LS, cwd = the folder |
| `shell_sandbox` | Codex | its shell under a read-only sandbox |
| `folder_tools` | OpenCode, Antigravity, GitHub Copilot | Watchtower's own `folder_list`, `folder_search`, `folder_read`; the CLI's file and shell tools closed |
| `none` | Ollama | reads no folder |

A new CLI harness takes `folder_tools`, so that our code and not that CLI's rules decides what may be read (LLMTRANSPORT-02). How to switch it on and prove it is in [adding-a-harness-folder-tools.md](adding-a-harness-folder-tools.md).

**What the tools show** (`internal/foldertools` over `codewalk.StrictFiles`): text files of at most 5 MB.

- In a repository the names are git's: tracked, or untracked and not ignored. Elsewhere they are the folder's own.
- Left out: the build and tool names of `codewalk`'s `hiddenNames` (`.git`, `node_modules`, `.build`, `DerivedData`, `.idea`, …), also when tracked; links, though `folder_read` follows one to a listed file; the account's credential files (`chatsandbox`'s list: `~/.ssh`, `~/.aws`, …); and the sign-ins of other coding agents.
- Those sign-ins are `chatsandbox.AgentSignIns`, for these tools only: the sign-in files in `~/.claude`, `~/.codex`, `~/.copilot` and `~/.gemini`, whose skills and instructions stay readable, and all of OpenCode's data folder. A new harness that keeps a sign-in in a file adds it there.
- Other dotfiles show: a `.env` that git does not ignore is readable.
- One result holds at most 16 KB, because Copilot CLI writes a tool result over 20 KiB to a file and shows the model only a preview. `folder_read` cuts a line at 2,000 characters.

**In the chats.** A folder turn on a provider without `chat_gate` has no write tools and no Quick Connections (`ChatSurfaceSpec.turnToolMode` on the Desktop, `folderDropsChatTools` in `cmd/generator.go` for a routed turn). "Not clear?", the Branch reviewer and the spec review's Discuss lose their proposals this way on OpenCode, Antigravity and Copilot, as on Codex; the read-only Watchtower tools stay.

**Known limits:**

- **Nested repositories.** Files of a submodule or a nested repository are neither listed nor readable, also when the opened folder is itself in no repository: in a folder of repositories only the loose files show.
- **Letter case.** Names are compared byte for byte with git's. When the opened folder is below the repository's root and its letter case on disk differs from the one git recorded (`src` on disk, `Src` in git), its tracked files are missing and only new ones show. Opened at the root, the same files are listed under git's spelling, and only that spelling is read (`TestStrict_FolderInAnotherLetterCase`).
- **Swap and restore.** One swap and restore of a file, or of the whole folder, within one call is not seen. It takes write access to the folder or its parent. For a replaced folder the text can then come from an ignored file of the opened folder, never from outside it.
- **Credentials reached by links.** A credential file that lies in the folder because a secret folder links to it (`~/.aws/credentials` as a link into a dotfiles repository) is found and not shown. It is not recognised when the link is more than one level inside the secret folder; when the link spells the name in another Unicode normalisation; or when the target is in a folder macOS protects (`~/Documents`) and the opened folder is not inside that one. Links are not followed there because that would raise a macOS privacy prompt.
- **Protected folders.** With `~/Documents` itself or the home folder opened, such a target in it is not recognised, and neither is one at the end of a chain of links that passes through another folder of `~/Documents` than the opened one.
- **Moved agent folders.** `CODEX_HOME`, `CLAUDE_CONFIG_DIR`, `COPILOT_HOME`, `GEMINI_CLI_HOME`, `OPENCODE_CONFIG_DIR` and the `XDG_*` folders are followed only when the server's environment has the variable, so a harness adds `chatsandbox.MovedAgentFolders` to the server's entry. Watchtower started from the Dock does not have one that is set only in the login shell. A key written into another file of an agent (`opencode.json`, `config.toml`) is not recognised.
