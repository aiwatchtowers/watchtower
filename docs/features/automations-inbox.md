# Automation cards in the Inbox and Reply

What a recipe puts on an Inbox card, and how a **Reply** button starts the recipe again. Overview: [automations.md](automations.md). Card layouts, living cards and Task buttons: [inbox-card-blocks.md](inbox-card-blocks.md). Folders and routes: [inbox-folders.md](inbox-folders.md). The feed and every write of the Inbox: [inbox-core.md](inbox-core.md).

## `output.inbox({title, body, priority?, link?, actions?, …})`

- `link` and an `open` action take only `http`, `https` or `watchtower-nav://`, at most 2048 bytes. They are checked when written and again when pressed.
- At most 4 `actions`. Each has a `label` (at most 40 characters) and exactly one kind: `open` (a link), `chat` (the first message, at most 4 KB), `agent: {task, workbench?}` (at most 4 KB), or `reply: "<value>"` (at most 100 characters) with an optional `data` object (at most 8 KB). Blocks add `target` ([inbox-card-blocks.md](inbox-card-blocks.md)).
- The first action is the primary one; `primary: false` on it turns that off. A violation is a `ValidationError` that the script can catch.
- **A `chat` message and an `agent` task are instructions, so a recipe writes them as fixed text**, never from mail, Slack, tool or `llm()` output. Untrusted text goes in the card's `body`: the chat gets it attached and the agent gets it after the task, fenced as data (`InboxCardTexts.agentActionTask`). The button's help shows the task and the workbench it goes to.

## `inbox:reply`

- A Reply action without this capability is a `PermissionDenied`. It needs `outputs: [inbox]` and is part of `approval_hash`. It is not a trigger: a recipe keeps its one trigger.
- The executor checks it again against the run's snapshot for every reply run, a resumed one too, before the script runs.

## One press, one run

`db.PressInboxOutputAction` records the press and queues one `trigger = 'reply'` run **in one transaction**. The run is never merged with another and never goes through the event bus.

- A card is pressed once; a second press gets `AlreadyPressedError` with the run's id. A done or dismissed card, an action that is not a Reply, and an output that is not an Inbox card are refused.
- `index` addresses the flattened action list: the card's own actions, then the block actions in document order. `db.FlattenStoredInboxActions` and `blocks.FlattenActions` must agree and share a fixture.
- A `content_hash` that is not the row's is refused with `ErrOutputChanged`. The run carries the hash too: when the card changed or went before the run started, the run ends `cancelled` before its script.
- The script sees `trigger.kind === "reply"` and `trigger.reply = {output_id, action, value, data, card: {title, link}}`. `data` comes from the stored card, never from the client.

Two callers: the tower's `inbox.act` with verb `press` (the Mac and the phone), and `automations reply --output <id> --action <index> [--content-hash <hash>] [--json]`. The CLI is an owner gesture: refused under every agent marker, then confirmed by the owner in the running app (AGENT-07). Both refuse before they write when the automation or its confirmed recipe cannot take the press, both only queue (AUTO-09), and both wake the daemon.

## Card state

Every state write of `automation_outputs` is in Go (`internal/db/inbox_writes.go`, called by `inbox.act`): `read_at` on open, `done_at` on **Done**, `dismissed_at` on **Dismiss**. Each is written once, only on an open card, and only when the `content_hash` is the one that was drawn. A living card that the recipe writes again with **other** content gets them cleared and comes back unread; the same content keeps them. So a Done from a screen that still shows the old content changes nothing.

## Make buttons on the day card

Today's Morning brief card (`InboxDayPane`) offers **Make today's brief and plan** while neither exists, and the missing half when only one does. It runs `briefing generate` and `day-plan generate --date <today>`; the date is fixed, so a day switch meanwhile cannot redirect it. The view models belong to `AppState`, so the work goes on when the owner leaves the Inbox. Without a known owner the pane says so instead (OWNER-02), and a half whose feature is off is not offered.

## Track changes

In the Mac's track and target activity feeds, the button of a proposed change goes through `TrackActionPress`: `actions propose --tool apply_track_action --surface inbox … --approve`, so the change is audited like any other action and the event is claimed in Go. Those rows are left out of Needs approval, because the track's card shows the outcome. `inbox.act` has the same change as `ref` `make_task` ([agent-actions.md](agent-actions.md)).
