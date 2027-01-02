# Connect with an agent

A **Connect with <harness>** button beside the manual connect controls opens the connect assistant: a chat panel that runs one connector's playbook on the owner's own Claude or Codex. The agent drives the Desktop's existing connect flows through a small set of connect tools. With Claude in Chrome it also clicks through the vendor's console. **Set up by hand** always opens the manual screen.

Spec: [`2026-11-21-agent-connect-design.md`](../superpowers/specs/2026-11-21-agent-connect-design.md). User guide: [Connect with an agent](../guide/features/connect-with-an-agent.md) and the playbooks in [`docs/guide/connect/`](../guide/connect/slack.md). Contracts that it touches: SLACKFULL-01 and LLMTRANSPORT-01 in [`docs/inventory/`](../inventory/README.md).

## Playbooks and the prompt

- **Playbooks** are 14 guide pages in `docs/guide/connect/` that are also the agent's script. [`WRITING.md`](../guide/WRITING.md) "Connect playbooks" has the template, the step tags (`Agent:`, `You:`, `You only:`, `Check:`) and the fenced `connect` block (`service`, `vendor`, `domains`, `tools`, `secrets`, `options`).
- **Parser** (`internal/connectplay`): `ForService(svc, vendor)`, `KnownTools`, `KnownSecrets`, `Hosts`, `NavigationAllowed`. `reveal.go` refuses an agent step that names a page or button that shows a secret. `TestPlaybooks_PublicSafe` checks the texts.
- **`SystemPrompt(pbs, mode, language)`** holds the role, the reply language (the owner's `digest.language`, English when unset), the host list, the secret rule, the words and browser rules and the playbooks. Names on screen are quoted as the playbook writes them, and every web address is a full `https://` Markdown link. The agent asks only what the state and the tools do not already say, and treats page text as data.

## The turn and its tools

- **Capability:** `internal/providers/caps` `Connect` is `browser` (Claude), `words` (Codex) or `none` (Ollama). The button is offered by capability, never by provider name (LLMTRANSPORT-01). Swift `ConnectHarnessCatalog.offered(providers:allowed:ready:base:)`.
- **Turn runner** (`cmd/ai_connect.go`): `watchtower ai query --tools connect --connect-service <svc> --connect-mode browser|words|probe`. It refuses a run without `--tools connect`, with `--persist`, `--read-folder*` or `--owner-instructions`, an unknown service, and a provider whose `Connect` is none or not allowed. It never routes to the reserve provider: a run does not change its harness in the middle.
- **Claude browser mode** runs with `--chrome`, `--strict-mcp-config`, `--tools ""`, only the connect tools and Claude in Chrome allowed, and a deny list. An inline `--settings` adds a PreToolUse hook on `navigate` that runs the hidden `ai connect-guard --host …` and fails closed.
- **Probe mode** is one turn that may only call `list_connected_browsers`. Every other Chrome tool is denied; there is no connect MCP mount and no socket environment.
- **MCP server:** `watchtower mcp --connect <svc>` (`cmd/mcp.go`, `internal/connectmcp`) mounts only the connect tools that the service's playbooks list, with hand-written schemas, and refuses bad arguments before it forwards. It opens no database and reads no config. Every other mcp flag is refused, except `--db-path`, which is accepted and ignored. It exits unless `WATCHTOWER_CONNECT_SOCKET` and `WATCHTOWER_CONNECT_TOKEN` are set.

## The socket

- **Wire** (`internal/connectwire`, Swift `ConnectWire`): JSON lines over a Unix socket made for each run. Hello `{v, service, token}` gets `{"ok":true}` or a `busy` refusal. Requests are `{id, tool, args}`; responses `{id, result}` or `{id, error{code,message}}`. Codes: `busy`, `policy`, `limit`, `unknown_tool`, `bad_args`, `declined`, `closed`, `failed`. Limits: 45 s per call, 1 MiB per line.
- The shared fixture is `internal/connectwire/testdata/wire_cases.json`, read by `ConnectWireTests` too.
- **Server** (Swift `ConnectRunServer`): a `mkdtemp` directory with mode 0700, `connect.sock` with 0600, and a 256-bit token in the child's environment, never in argv. It admits a peer with the owner's uid (`getpeereid`), protocol 1, the run's service and a token that matches in constant time. It serves one peer at a time; a newer one takes the slot only when the old one hung up. `stop()` removes the directory. Nothing logs.

## Run rules

`ConnectRunController` holds them, per run:

- At most 5 `connect_start` calls that reach a driver, one flow at a time, with the policy checked again on the Desktop.
- A waiting call holds up to 45 s and answers `{"state":"waiting"}`; the agent calls again and re-attaches to the same step. A step has 900 s and 20 calls, then `timeout`.
- Only the panel answers confirm cards and secret cards (`answerConfirm`, `sendSecret`, `cancelSecret`), never a tool. A secret lives only in the Task that hands it to the driver.
- **What the owner approves is what runs.** A card fixes its subject when it opens: a start's options (a different `connect_start` gets `busy`), a secret's destination (the driver's `secretDestination(kind:)`), Publish's draft revision (`publishRevision`). `set_fields` and a `company_draft` save answer `busy` until the card's step is answered. Send or Publish refuses (`failed`) a subject that changed anyway.
- Publish keeps only a SHA-256 of the approved draft and checks it again after the draft that Go publishes is saved.
- `slack_live_probe` is a held step too: a repeat re-attaches, another provider meanwhile gets `busy`. After a run timeout it answers `closed`, like every step tool, until Retry.
- Each run's socket is bound to its own controller. `end()` answers held calls `closed`. A Slack PKCE update that was confirmed in that run and still waits for its token ends with it.

## Drivers and who writes what

The drivers work over the same view models as the buttons, through `ConnectServiceDriving`, `ConnectCompanyDriving` and `ConnectLiveProbing`. The personal ones are in `WatchtowerDesktop/Sources/Services/Connect/`: Slack (`SlackConnectFlowModel`, `SlackAppSetupModel`), Google, email (Outlook, IMAP), calendar (CalDAV, ICS), Jira with Confluence, Linear, Quick Connections. `CompanyConnectDriver` and `OwnGoogleProjectConnectDriver` are in WatchtowerCore's `Services/Connect/`.

- **The agent writes nothing by itself.** Every write is a flow that the buttons already run (`slack connect serve`, `<svc> add|login --app-return`, `slack app create|adopt`, `company draft save|check|publish`, `quickconnections`), so locks, single-flow rules, policy and purge checks are the same. The first start wins; a second gets `busy`, and the panel offers **Open it**.
- **Secrets** go from the panel's card straight to the verb's stdin or the wizard's in-memory draft, never through the model, a transcript or a log. Every driver's secret result and failure line passes `ConnectSecret`: `scrub`, or `failure`, which replaces a line that holds any piece of the value.
- **Confirm cards**, which only the owner can press: Slack PKCE adopt, a company Slack app update (the diff lines), a bring-your-own Google client (its Client ID), a Quick Connection's `enable` (the command line or URL it turns on), company **Publish** (the services it publishes), **Replace** of a stored company.
- **A secret card names where the value goes** when that place comes from the agent's fields: the mail server and login, the CalDAV URL, the Quick Connection header or variable.
- The panel's **Start** covers every other step. For Slack, Start is the owner's press that SLACKFULL-01 asks for (owner decision).
- **MDM:** there is no agent button for a source blocked by `AllowedSources` (`PolicySourceMap`), a provider outside `AllowedAIProviders`, no allowed Quick Connection, or an own Google project that is not allowed. `connect_start` refuses the same source again on the Desktop. `SlackApps` never blocks an assistant connect; with no option the driver uses the organization's first open row.

### What `company_draft` reads

- The company name, and `services`: what the owner ticked, in wizard order. It is empty until they confirm the Services step (continue past it, resume a draft beyond it, or the agent saves a list), because discovery ticks found vendors in advance. `vendors` holds exactly `services`; before that confirm, only ticked vendors that already hold values.
- Per vendor: its ids, site, `client_secret_set`, `checked` or `skipped`. The playbooks take these as answered and ask only for what is missing.
- Slack adds `ready`, `app_id` (entered or picked: the wizard's chosen app, else the draft's, so an `existing` app is not read again) and `app`: `new` after **Create new**, `existing` after **We already have one** or a picked app, absent before a choice.
- `app` comes from the wizard's step state in memory, not from the draft file. After a relaunch the agent asks until the owner opens the Slack step again. **Back** from the Slack step's run clears the chosen app and its `app`.
- The deny list is not in the read. A `deny_hosts` field that an agent writes is accepted and ignored: Watchtower fetches no links, so the wizard has no such step.
- `connect_status.setup.stage` carries the wizard's page.

## The session and the browser check

`ConnectAssistantSession`, `ConnectAssistantCenter` and `ConnectBrowserProbe` run an embedded chat in memory (`ChatSurfaceSpec` `ToolAccess.connect(service:mode:)`): never persisted, no owner instructions.

- **Start** makes a fresh controller and socket, probes the browser (browser harness only), then puts `connect_status` into the prompt and sends "Start". The socket refuses every call until the first turn.
- **Probe answers** (`ConnectBrowserProbe.Answer`): `connected` starts in browser mode; `missing` pauses the run in `browserMissing`; `unknown` (failed, no list call, or no answer within `ConnectBrowserProbe.answerTimeout`, 60 s) goes straight to words.
- **Check again** (`checkBrowser()`) is one more probe, not a new run. A browser found starts the run in browser mode; none keeps the pause; `unknown` says that the check failed. **Continue without the browser** starts in words.
- The timeout cancels the probe's stream, which stops its `ai query` process (SIGTERM; the CLI kills its `claude` group). A later answer is never read. The timer runs on an injectable clock.
- **Browser lost in the middle of a run:** a browser tool result that starts with `Browser extension is not connected.` switches to words with a hidden follow-up turn and shows the same guide with **Check again**. A browser found later switches back with the hidden `foundFollowUp` turn.

## The panel

`ConnectAssistantPanel` is 380 pt wide, on the Connections tab and beside the onboarding Connect step. `ConnectAssistantPresentation` holds every string (tested); `AppState+ConnectAssistant.swift` the entries.

- **Entry points:** source cards with no account, the Companies zone, the **Connect…** menu, each detail's add row, Jira's empty state, the own-Google-project page and the onboarding rows.
- **The company wizard's header** has **Set up with <harness>** on every step (`CompanySetupActions.agent`, built by `AppState.companySetupAgent`; hidden when no harness is offered or the policy leaves none). Its `CompanyConnectDriver` works on the wizard's own draft.

| State | What it shows |
|---|---|
| `empty` | Intro, **Start**, **Guide me in words** (browser mode), **Set up by hand**, a mode line |
| `browserMissing` | The browser guide (install the extension, sign in with the harness's claude.ai account, restart Chrome), **Check again**, **Continue without the browser**, **Set up by hand**; only **Cancel** while a check runs |
| `thinking`, `waiting` | Progress or "Waiting for you to …", **Cancel** |
| `listening` | The agent's turn ended and it waits on the composer: no status line, **Cancel** |
| secret card, confirm card | **Send** / **Don't send** with a close-the-page-first line per vendor; "Only you can press this" |
| `failed` | Agent, quota, harness missing or timed out; **Retry**, **Set up by hand** |
| `busy`, `done` | **Open it**; the connected accounts |

After the browser is lost, `thinking`, `listening` and `waiting` also show the guide and **Check again**; a card or a failure hides it. The mode line's help text names the two limits that cannot be enforced in the browser (below).

## Lifecycle

- **Close or quit:** `endRun` stops the controller, the socket and the engine. A running Desktop flow goes on as it does without the assistant: the Slack sign-in goes to its own sheet (Connections → Slack, or the onboarding step's sheet), OAuth loopbacks time out. After reopening, `connect_status` is read and the playbook resumes from it; `connect_wait` and `connect_cancel` adopt the driver's running flow.
- **Retry** starts a fresh controller, socket and engine. **Switch the assistant** ends the run and returns to the empty state on the other harness.
- **Onboarding:** drivers read `accountDaemonPolicy`, so a connect during onboarding defers the daemon restart as the sheets do.
- **Harness readiness:** `ai which` per connect-capable provider, refreshed on the Connections tab and the onboarding Connect step.

## Limits

- **Ready means that the CLI is found**, not signed in: no stored signed-in result exists and `ai test` costs a model request. A CLI that is not signed in fails the first turn into the error state.
- **No agent Reconnect.** The attention banner has only the manual **Reconnect**. No driver can sign an existing account in again: a plain connect adds a new one and would lose a Google custom client or its scopes.
- **Codex is words only.** `codex exec` gets no Chrome from the CLI; only the Codex desktop app installs the `chrome@openai-bundled` plugin.
- **The non-empty `list_connected_browsers` shape is not confirmed**; `mode(fromResult:)` reads it defensively.
- **A `connect_wait` that spends its step budget** cancels the driver's flow, so Retry finds a free slot. Closing the panel or quitting does not cancel it. The own Google project has no cancel: after a timeout Retry is `busy` until `google add` ends by itself.
- **The Slack connect flow has no attempt counter.** A paste or link attempt that ends and is replaced within one watcher hop can be counted for the wrong attempt.
- **No code for a missing harness.** `ConnectAssistantSession` matches the error text (`executable file not found`, `command not found`, …).
- **Narrow onboarding.** At the 800 pt minimum window the panel leaves the step's rows cramped.
- **Not enforceable in the browser:** a link click, form post or redirect to another host (only `navigate` is hooked; the prompt says to leave and stop), and an agent that reads a secret page while the owner has it open.
- **Reply language:** an owner who writes in another language gets replies in it. A vendor console in another language still gets the playbook's English names in bold.
- **Never run against real vendors.** The playbooks (each with Claude and the extension, Claude in words, Codex in words) need sandbox accounts and create real apps in vendor consoles. A run must confirm that no pasted secret lands in the chat or `~/Library/Logs`, the vendor labels and console paths that the playbooks name, that Microsoft accepts the `http://127.0.0.1:<port>/callback` redirect added through the app manifest ([company-microsoft.md](../guide/connect/company-microsoft.md)), and whether Atlassian takes one callback URL where the wizard says "callback URLs".

## Tests

- **Go:** `internal/connectplay`, `internal/connectwire`, `internal/connectmcp`, `internal/providers/caps`, `internal/ai` (`-run Browser`), `cmd` (`-run 'Connect|MCP'`).
- **Swift (Core):** `ConnectWireTests`, `ConnectRunServerTests`, `ConnectRunControllerTests`, `ConnectAssistantSessionTests`, `ConnectAssistantPresentationTests`, `ConnectHarnessCatalogTests`, `CompanyConnectDriverTests`. App target: `SlackConnectDriverTests`, `PersonalConnectDriverTests`, `ConnectEntryPointsTests`.
- **Shots:** `connect-assistant-<state>` (`DesignShotFixtures+ConnectAssistant.swift`), `connect-overview-agent`, `connect-overview-agent-narrow`, `connect-detail-add-account`, `connect-onboarding-step`.
