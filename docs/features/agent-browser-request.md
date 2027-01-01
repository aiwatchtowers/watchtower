# Agent browser: the request for sites

How an agent asks the owner for sites, who answers, and what happens in each race. The browser itself is [agent-browser.md](agent-browser.md); only the owner answers a grant ([BROWSER-04](../inventory/agent-browser.md)).

## `browser_request`

`browser_request(hosts, reason)` (`internal/tools/browser_request.go`, flow in `internal/agentbrowser/request.go`) files the owner's question and waits for the answer. It is a read tool: what it files is the question itself, so there is no proposal before it and no trust to grant.

| Caller | Files | Waits | Nobody answered | Call stopped |
|---|---|---|---|---|
| workbench session | an owner ask | 2 min | "waits for the owner, ask #N"; the next call takes the ask over | the ask stays |
| Claude's big chat | a `browser_grant` card | 15 min (`chat.GateApprovalTimeout`) | the card is closed, "not answered within 15 minutes; ask again when needed" | the card is withdrawn |

- It is always on the workbench surface. Of the chats only the big one has it: surface `main` and no context type (`agentbrowser.BigChat`). The chat's server has it only when started with `mcp --chat --chat-browser`, which `claudeSessionOptions` passes when the chat has its built-ins. A Codex chat has no shell for the verbs, so it has no browser.
- The tool checks the binding, the stored conversation and the switch again at each call. The chat's mcp-config gives the watchtower server a 20 min tool timeout, longer than the card.
- **One open question per instance.** The ask or card and its `browser_grants` row are one transaction. A request that finds this instance's unanswered row waits on that one, and when it does not cover the requested sites the answer says which sites it is for. A row whose answer is dead (declined, withdrawn, Watchman's) is ended first. Only a session of the server's own workbench may ask.

## Cards

`browser_grant` and `browser_signin` (`watchtower browser login` in a chat) are `agent_actions` rows with the args `{"hosts", "reason", "instance_key": "chat:N"}`. Only `internal/agentbrowser` files them (`Tool.OwnerCard`): no surface lists them, `Propose` refuses them, and they can never be trusted.

- The owner answers with `watchtower actions approve <id> --patch '{"answer": <the asks.Answer JSON>}'`. An approve without an answer is refused and the card stays pending; Reject is the refusal.
- **The owner's mark** (`answered_by`) is not optional. The owner's entry points add it (`actions approve`, the Inbox's approve, the linked phone's `chat_action_answer`, all through `Registry.OwnerPatch`). A patch without it is refused, and the reader checks the stored answer again.
- **Who settles a card.** The Mac, the Inbox (`inbox.act`), the phone and the waiting call (withdrawn, timed out, replaced by a newer sign-in) each move the row only from `pending`: the first wins and the others are told. A card its own call closed shows its reason and no buttons.

### On the screens

The cards are one shared view (`ChatUI`, `AgentActionCard+Browser.swift` over `ChatWire.BrowserCardProposal`).

- The grant card shows every site, never clipped, since Allow covers them all; the agent's reason as plain text; an editor for the sites; the four cookie options and **Deny**.
- The sign-in card on the Mac has **Done**, **Cancel** and, where the screen gives the card an open-panel closure (`ChatApprovalServices.openBrowserPanel`), **Open the panel**.

| Screen | Grant | Sign-in |
|---|---|---|
| Mac chat and standalone cards | options, sites, Deny | Open the panel (with a closure), Done, Cancel |
| iPhone chat | options, sites, Deny | Cancel, "Sign in on your Mac" |
| iPhone Inbox | Deny, and where to allow | Cancel |

The phone's option travels as `answer` in `chat_action_answer`. The hub takes it for `browser_grant` only and builds a fresh patch from known fields (`agentbrowser.PhoneGrantAnswer`: 8 KiB at most, one known option, no mark), then adds the owner's mark itself. An approve with no answer, or an older hub that ignores it, leaves the card pending, and the phone keeps the options.

## Who asked

`browser_request` is pre-allowed in a chat, so the gate, which names the helper on every other approval, never sees it. The chat's MCP server finds the helper itself.

- Claude Code gives each MCP call the id of its `tool_use` in `_meta` (`claudecode/toolUseId`), the same id the hub stores the helper's step under, so `db.ChatCaller` finds whose call it is.
- The card's `reason` gets the gate's line at its end (`Asked by: <description>`, `CardChat.WithAsker`). The args keep the agent's own words, and the card shows the line only when the row's reason is the args' reason plus that line.
- The helper's step is marked waiting (`db.MarkChatHelperStepWaiting`), also when it waits on another call's card, which keeps the name of the one that asked first. The chat engine looks for that mark, since another process writes it ([unified-chat.md](unified-chat.md)).
- The step may reach the store after the call, so the lookup repeats for up to 2 s (`askerWait`); then the browser and its grants are read again, since a Stop or an Allow in that time counts. A call whose step is never stored waits the whole 2 s, and its card names nobody.
- A sign-in card names nobody: a shell knows only the chat. No rule of a grant reads any of this.

## The main agent's card reaches the chat by a reader

The gate does not see the main agent's call either, and a running call sends no event, so nothing tells the chat engine that a card was filed. The engine looks for it (`internal/chatengine/card_waits.go`): while a subscribed chat's live turn has the call open, it reads once a second for a pending `browser_grant` row of that conversation newer than the last read's, and wakes the feed once for it.

- The reader writes nothing, so it races with no writer. A card settled before its pass costs no wake, and its call's end is a turn event.
- An engine that restarts watches again from the next subscriber's first read, which already carries the card. A failed read keeps the watch for the next second. A chat nobody has open is not read for.

## While the question waits

- **Watchtower closed or restarted, or the owner's Stop**: the call asks every 10 s with `status`, which opens no browser, then ends with a message that says so and ends the question nobody can use any more; a given answer stays. The wire cannot tell a Stop from a restart, so one message names both. A signature check that did not finish says nothing about the Desktop and is repeated. No check lasts past the question's deadline.
- **The agent's process ends the wait.** `mcp.Server.ServeStdio` cancels the calls that wait for the owner (`tools.Tool.WaitsForOwner`, only `browser_request`) when its stdin ends and on SIGTERM or SIGINT: a chat's card is withdrawn, a session's ask stays. A folder tool's call (`mcp --read-folder`) ends the same way, since it only reads. Every other call runs to its end when stdin ends, so a write in flight still lands; after a signal it has 5 s, and the server leaves at most 2 s later. Only SIGKILL skips this.

## Races

| Race | Who wins |
|---|---|
| two requests of one instance | the first commit files; the other gets its row |
| the card's expiry or a stop, and the owner's answer | whoever settles the pending card first; an answer that was first counts |
| two calls waiting on one card | the newer call takes the card over (its row's `created_at` moves forward, which marks the owner); only its owner may expire or withdraw it, the older one just stops waiting |
| two readers of one answer | one writes the decision (`SetBrowserGrantDecision`) and installs; the other reads it |
| Watchtower closes or restarts during the wait | the call or the Desktop's sweep ends the unanswered row, whichever is first; the agent hears the message either way |
| the chat's process is killed (SIGKILL) | the card and row stay; the next request takes them over |
