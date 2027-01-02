# Agent browser

A workbench session or the main AI Chat works in a real browser on the owner's behalf, with exactly the access the owner granted, and pays few tokens per step. The browser is a `WKWebView` inside the Watchtower Mac app, shown in a panel beside the session or the chat.

| Part | What it covers |
|---|---|
| This note | The parts, the verbs, who may use it, the grant, the wheel, the sign-in, the panel, the writers, the install |
| [agent-browser-request.md](agent-browser-request.md) | `browser_request`: the ask or card, who answers it, its races |
| [agent-browser-page.md](agent-browser-page.md) | What a page may load, where it may go, what the agent sees, the sign-in popup, the script question |
| [agent-browser-failures.md](agent-browser-failures.md) | Failure paths with their tests, and the limits |

Contracts: [BROWSER-01..07](../inventory/agent-browser.md). Specs: [the browser](../superpowers/specs/2026-12-18-webkit-agent-browser-design.md), [open pages, closed agent](../superpowers/specs/2026-12-21-agent-browser-open-page-boundary-design.md) (it replaces §6-§8 of the first). User guide: [agent browser](../guide/features/workbench/agent-browser.md).

## Shape

```
agent ── Bash ──▶ watchtower browser <verb>   (cmd/browser_verbs.go, internal/browserwire client)
                    └─ JSON lines over <workspace db dir>/browser.sock (0600)
                         └─▶ Watchtower.app: BrowserHost ─ one BrowserInstance per session:N / chat:N
                                              └ WKWebView, content rules, navigation delegate, panel, sign-in popup, script question
```

- **Parts.** Go owns the grant rows, the audit and the verbs' text. Desktop owns the web view, the domain boundary, the wheel and the panel. Desktop reads the granted domains from the database, never from the socket. With Watchtower closed there is no browser.
- **Socket** (`internal/browserwire`): JSON lines, protocol `v=2`, at most 1 MiB a line; a hello, then one request and one response. Each end refuses a hello of another version (`bad_hello`), since a version 1 CLI would run a script without the owner's question.
- **Error codes**: `no_desktop bad_hello unknown_key off no_grant outside_grant owner_wheel timeout crashed closed bad_args failed`. A command the Desktop gave up before it ran carries `not_run: true`; a `timeout` without it may have reached the page, and the audit needs the difference.
- **Exit codes**: 0 ok; 2 a refusal the agent can fix (`no_grant`, `outside_grant`, `owner_wheel`); 3 Watchtower is not running; 1 anything else.

### Verbs

- The agent's: `open <url>`, `read [--mode outline|aria|text|tables|links] [--find] [--offset] [--max-chars]`, `act <ref> click|type|press|select [text]`, `eval <js>` (asks the owner each time), `screenshot`, `login <host>`; each also takes `--json`. A verb adds a `page dialog: <kind> "<text>"` line for each dialog that was handled.
- The owner's: `enable|disable --workbench N | --chats` (refused under an agent, AGENT-07), `status [--workbench N]`, all three with `--json`; `log --session N | --chat N`.
- Large results go to `<workspace db dir>/browser/grant-<id>` (0700). Go and Desktop make the folder; Desktop removes it when the grant ends (`BrowserGrantFolders`).

### Time limits

- Hello 5 s. `open` has 30 s; `act`, `read`, `eval` and `screenshot` 15 s; the client waits the budget plus 5 s.
- `eval` first waits for the owner's answer, `browserwire.EvalWait` = 90 s in Go and Swift (pinned by the shared `testdata/waits.json` and `testEvalWaitIsTheFixtures`). The client's limit is then 110 s, under the 120 s default of a harness's shell tool.
- `open`, `act` and `login` first wait up to 60 s for the wheel (`WheelWait`).
- A wait the harness cuts loses nothing: the agent runs the verb again.

## Who may use it

`agentbrowser.ResolveKey` finds the key before dialing, and Desktop checks it again on hello (the session row is live, or the conversation exists with no context type, and the switch is on).

- **A workbench session**, `session:N`: `WATCHTOWER_TERMINAL_SESSION_ID`, trusted only when the cwd lies inside a live folder of that session's workbench.
- **The main chat**, `chat:N`: `WATCHTOWER_CHAT_CONVERSATION_ID`, trusted only when the cwd is that chat's own folder (`chatdir.Place`) and the conversation has no context type (`agentbrowser.BigChat`). Every embedded chat is refused.
- **The session wins** whenever its id passes the folder check, also for a chat that runs in the workbench's folder (`TestBrowserSession_SessionBeforeChat`).
- **The folder check** (`agentbrowser.TerminalSession`) compares the paths as they are, then as `BrowserPlace` (`internal/devpack/browser.go`) maps them: a path in a linked worktree becomes its main checkout, on both sides. So a session in a worktree of the folder's checkout passes, and so does one in the main checkout when the workbench's folder is itself a worktree. With a relative `CLAUDE_CONFIG_DIR` nothing is mapped.

This keeps an agent off another session's browser by mistake. A hostile process of the same macOS user can read other processes' environment; no token is added, since every `watchtower` command has the same limit.

**The switches**: `projects.agent_browser` per workbench (on by default; Project Setup, group Agent) and `agent_browser_settings.chats` for the chats (Settings, Profile). A chat linked to a live workbench follows that workbench's switch only, every other chat the chats' one (`db.ChatSwitchFor`); a switch that cannot be read counts as off. Off closes the open browsers, and the verbs answer `off`. Both are read at each call, so a change needs no new session.

## Grant

- One `browser_grants` row per instance and request: `ask_id` (workbench) or `action_id` (chat card), `instance_key`, `instance_id` (the Desktop instance's UUID), `domains`, `granted_domains`, `cookie_source`, `granted_at`, `ended_at`. Nothing writes `signin_domains` any more; the column and old rows stay.
- A grant lives only as long as the instance it was filed for (BROWSER-01 lists every end). Desktop ends granted rows; Go may end only a never-granted row whose answer is dead.
- **An older grant stays in force** until a newer one is answered. A refused newer one changes nothing; an allowed one replaces the older whole (highest id wins), so the agent lists every site it still needs. The browser is then new and blank (`BrowserHost.installGrant`).
- While the new one is being installed, a verb that names no site (`read`, `act`, `eval`, `screenshot`) answers that the browser is still being set up, so it never runs on the older grant's pages.
- A command that waited and then finds another grant does nothing and answers `failed` (`BrowserCommands.swift`, `checkGrant`).

**Cookies.** The owner's answer picks saved logins, cookies from Chrome, cookies from Firefox, or none (`cookie_source`).

- Logins are kept in `browser_logins`, one row per registrable domain. Cookies go into the instance's non-persistent data store; there is no profile folder.
- The import runs only when the owner picked it, only from the owner's own profiles. The Keychain read asks only for `Chrome Safe Storage` (PLANUSAGE-01's one exemption). Chrome's import reads the profile used last (`Local State`, else `Default`).
- A failed import is told in the answer with its reason; a denial by macOS names the place to allow it (Full Disk Access).

## The wheel

`agent` or `owner` per instance (`BrowserWheel`).

- **The owner takes it** with a click or key in the page or the sign-in popup, or **Take over**. Then `open`, `act` and `login` wait, and `eval` answers `owner_wheel` at once.
- **It returns** with **Give back to agent**, with **Done** or **Cancel** of a sign-in, or 2 minutes after the owner's last input. The timer does not run during a sign-in, on a foreign page or with a popup open (`BrowserWheel.mayReturn`).

What happens to a foreign page then is in [agent-browser-page.md](agent-browser-page.md), "The wheel comes back".

## Sign-in

`login <host>` opens a sign-in for a host the grant covers (`BrowserSignin.swift`).

- `login_open` loads the sign-in address unless the page already shows that host and is not blocked. A page that ended empty (a form's result, say) is loaded again, so the form is not sent again. A page an agent script ran in starts anew.
- **Done** or **Cancel** gives the wheel back and answers the sign-in's ask or card; the first answer wins. **Done** saves nothing by itself: the agent's next `login <host>` finds it done and writes the login (`signin.go`, `saveSignin`). A `login` while the sign-in is open only reports that it waits.
- While it is open the owner may go to any public site. `read` works only on a granted main page and shows "(filled)" for every filled text field in every mode, `contenteditable` and `role=textbox` included; the Desktop says so with each call, the page has no say. `eval` and `screenshot` answer `owner_wheel`; `open` and `act` wait. The panel has no **Stop** and no **Take over** then.

## Panel

- **Code.** Services in `WatchtowerDesktop/Sources/Services/AgentBrowser/`, views in `WatchtowerDesktop/Sources/Views/AgentBrowser/`, the start page in `WatchtowerDesktop/Sources/Resources/AgentBrowser/start.html`.
- **Model.** One `BrowserPanelModel` per instance, held by `BrowserPanelCenter`. `BrowserPageFacts` carries what the web view shows. A session shows the panel beside the terminal, in a drawer with the tabs **Browser** and **Asks** (`BrowserDrawerTabs`). The chat's right panel gets the tab **Browser** once the chat has a browser or its panel was open in this run of the app (`BrowserPanelModel.isOffered`). Closing the right panel does not stop the browser.
- **It opens by itself once per browser**, and never covers an ask: BROWSER-05.
- **Placement** (`BrowserPlacement`). The page stays in the panel while its window is really visible, an inactive app included. Otherwise it sits in a transparent helper window on screen behind the others (alpha 0, ignores the mouse, never hidden), with WebKit's occlusion detection switched off through a guarded private switch (`_setWindowOcclusionDetectionEnabled:`). Without the switch hidden pages sleep.
- **No App Nap during a command** (`BrowserCommands.awake`). A napping app stretches a 2 ms pause to about 0.1 s, so a long text would run out of its time. Each command holds a latency-critical activity from its turn until its run ends; one that only waits holds none. The Mac itself may still sleep.
- **Log.** Every line goes through `BrowserLog` (category `agent-browser`), public in the unified log, so it never carries page text or a cookie's name or value. Tests read it through `BrowserLog.startTapping`, since not every account may open the log archive.

### The chat's live line

It says "<host> · <action>" while the answer's running step is one plain `watchtower browser <verb>` call and the agent has the wheel (`ChatBrowserActivity`, `ChatLiveLine`). It only reads the panel's model (`BrowserPanelCenter.existingModel`) and never makes a browser.

- The engine decides the step: the feed's running step carries `browser`, the verb (`chatengine.browserVerb`, the same reading of the words as the gate's `browserCall`), never for a compound line. It is a label; no right follows from it. A call that waits on a card has none, and neither has a stored step.
- A running step carries no other word of the command. An ended step's summary carries the start of the tool's result, as for every Bash call, and that can hold the page's full address.
- With no site to name (the owner's wheel, a sign-in, no page) the line says the words alone; for `open` always, since the page that shows is the one being left. An older engine sends no verb and the line says "Bash". The phone's feed goes without it.

## Writers and who wins

| Data | Writers | Race |
|---|---|---|
| `browser_grants` insert | Go `browser_request`, one transaction with the ask or card | two requests at once: the second gets the first's question |
| `granted_domains`, `cookie_source`, `granted_at` | Go, the first reader of the answer | guarded `UPDATE … WHERE granted_at='' AND ended_at IS NULL`; the loser re-reads |
| `ended_at` | Desktop for a granted row; Go only for a never-granted row whose answer is dead | the guard means an ended row never becomes granted: the end wins |
| `browser_logins` | Go (`login` after Done) | last write wins, single-row upsert |
| `browser_audit` | Go inserts a row (`ok=NULL`), then updates `ok` and `bytes_out` | one writer per row; Desktop writes none |
| `browser_sign_ins` | Go (`InsertBrowserSigninTx`, with the sign-in's ask; a chat card writes none) | one row per ask, once |
| `agent_actions` card (`browser_grant`, `browser_signin`) | Go files it; the owner, the waiting call and the sweep settle it; when a grant ends Desktop fails its pending cards, the sign-in's too (`BrowserGrantStore.end`) | the first move from `pending` wins |
| `owner_asks` row | Go files it, and withdraws a sign-in's ask; the owner answers; Done and Cancel answer a sign-in's ask; when a grant ends Desktop withdraws its open asks in the same transaction, unless another live grant of the same key was in force when the sign-in was asked | every writer moves the row only from `open`: the first wins, and a given answer stays |
| `projects.agent_browser`, `agent_browser_settings` | `browser enable\|disable`, the Settings switch | last write wins; Desktop re-reads after its write |
| skill files, allow line | the devpack install and **Re-run Setup** (`workbench resync`) | the digest rules; an edited copy is never overwritten |

**Audit.** Every call of a known verb has one `browser_audit` row with no content: BROWSER-03.

## Install

- The skill `watchtower-browser` (`devpack.BrowserSkillName`) and the allow line `Bash('<abs bin>' browser:*)` (`InstallBrowserPermission`) come with the workbench install in each folder. The chats get the skill from `internal/skills/shipped/`.
- **A chat's gate** lets one plain browser verb line run without a card (`connectorpolicy`, `browserCall`): the running binary, one of `open`, `read`, `act`, `eval`, `screenshot` or `login`, no secret; a word after the verb may be one pair of single quotes, and flags are only `--json --mode --find --offset --max-chars`. The step shows the command as the model wrote it, and the shell gets the running binary's path. A binary path with an apostrophe gets a card.
- `UnregisterBrowserMCP` removes an old `watchtower-browser` MCP entry, only if it is ours (a local-scope entry with an absolute `watchtower` binary and the args `mcp --browser…`). A folder or workbench removal and **Re-run Setup** call it. A failure does not fail the resync: its result says `old_browser_removed` and `old_browser_error`, and the Desktop shows both.
