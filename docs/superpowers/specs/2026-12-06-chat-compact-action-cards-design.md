# Chat action cards: compact rows with the agent's own explanation

Board: #1220. Owner approved the shape in the session on 2026-12-06 (option (a) for the pending card).

## Why

In the chat feed (Mac and iPhone, the shared `WatchtowerChat/ChatUI` card) agent actions read badly:

- A built-in call (`builtin_tool_call`, "Run a command") shows the raw command whole; the agent's own explanation
  (the Bash input's `description`) is a small `description: …` field line.
- An answered call closes to `Allowed · <the whole command>` — three lines of `F=/…/tool-results/…; jq …`.
- An answered `remind_me` keeps its whole body and a raw `Remind at: 2026-12-07T10:00:00+01:00`.
- Go orders a message's parts text → steps → approvals (`internal/chatengine/parts.go`, `partOrder`). Once a turn ends,
  the reply's text sits on top and the whole stack of answered cards hangs under it, so the reply reads as written over
  them.

Goal: an action in the feed is one line saying what it does in plain words; its details are one click away.

## Goals

1. **Answered actions fold into "Worked".** On a final message, every approval part whose action is settled (not
   pending, not approved/executing) is drawn as a compact row inside the steps disclosure, after the step lines,
   instead of as a card under the steps. The header counts them: `Worked · 9 steps · 5 actions`. A message with
   settled actions and no steps part gets the same disclosure with only the actions (`Worked · 5 actions`).
2. **Compact row** — `icon · headline · status`, one line, truncated at the tail; click toggles the details, which
   are today's card body (command monospaced, folder, fields, diff, links, error, rule line) without the buttons.
3. **Headline = the agent's explanation.** Built-in call: the input's `description` when present (Bash); else the
   kind and the short object (`Read · Config.swift`, `Edit · Config.swift (+3 −1)`, `Fetch · example.com`; long
   paths cut in the middle). Other actions: the action's `reason` when present (`remind_me`'s italic line), else the
   catalog title. The row's status is the short closed state (`Allowed`, `Denied`, `Expired`, `Done`, `Failed`…).
4. **Remind me date** is shown as a local short date-time (`Mon 7 Dec 10:00`) in the row and the card; the raw ISO
   value is never shown. An unparsable value is shown as it came.
5. **Pending card stays a card**, at the bottom, outlined as today, with buttons as today, but:
   - header title = the headline from goal 3 (kind title kept as the small label before it when it differs);
   - the command (or summary) is limited to 3 lines with **Show all ▸ / Show less**;
   - `description` is no longer repeated as a field (it became the headline);
   - folder, the other fields and the compound/credentials lines are unchanged (the credentials warning stays always
     visible — it is a safety line).
   Allow still pins the digest of the args the card holds (AGENT-07): nothing is hidden that Allow would approve
   without the owner being able to see it — the command is visible (clipped) and one click shows it whole.
6. **A failed or interrupted action** is drawn expanded in the Worked list (its error matters); everything else
   starts collapsed. An action approved/executing on a final message stays a card (it is not settled).
7. **The same on the iPhone**: all of this lives in the shared `ChatUI`; the phone's style hooks
   (`ChatUIStyle`) apply to the row as to the card.

## Non-goals

- No Go change: part order and payloads stay as they are (the grouping is a pure Swift layout over the resolved
  actions). Interleaving actions between steps by time is out — the engine's wire carries no step times.
- Inbox, target chat and automation editor cards (the same `AgentActionCard` outside the feed) keep their look,
  except goal 4 (date) and goal 5's clipped command, which they get for free.
- No change to what Allow / Allow always / Deny do.

## Anti-goals

- An Allow that approves args the owner could not open.
- A running turn whose waiting card is hidden inside a folded disclosure (CHAT-02: a waiting step stays visible until
  the turn ends).

## Design

- `ChatWire`: `ActionHeadline.headline(for: ChatAgentAction, proposal: BuiltinCallProposal?) -> String` (pure) and
  `ActionHeadline.isSettled(_:)`; `BuiltinCallProposal` exposes `description` and drops it from `fields`;
  `ActionSummaryLines` formats `remind_at` via a pure `ActionDates.short(_ iso: String, now:, calendar:, locale:)`.
- `ChatUI`: `ChatFeedLayout`/`ChatMessageParts` gain a pure step that, given the resolved actions, splits a final
  message's approval parts into `settled` (moved into the steps part's view as `ActionRow`s) and the rest (cards as
  today). `StepsPartView` takes the settled actions and draws `ActionRow` after its steps; header text from a pure
  `header(count:actions:running:)`.
- `ActionRow` (new view): disclosure row; details = `AgentActionCard` body in a `compact` mode (no header, no
  buttons).
- Pending card: `BuiltinCallDetails` `.code` line gets `lineLimit(3)` + Show all toggle (pure helper decides whether
  the toggle is needed: > 3 lines or > ~240 characters).

## Failure paths

- Action not loaded yet on the Mac (`resolve` nil): drawn from the payload; settledness from the payload's status;
  a payload with no status stays a card.
- Status changes from settled back to pending cannot happen (Go owns transitions); a row whose action becomes
  pending again would simply draw as a card next render (layout is recomputed per render).
- A turn that ends while a card is pending: the card stays a card (not settled) until answered/expired, then folds.

## Tests

- `ActionHeadline` table tests: Bash with/without description, Read/Edit/WebFetch/Skill, clipped payload, remind_me
  with/without reason, unknown tool.
- `ActionDates.short`: valid ISO with offset, without offset, garbage → unchanged.
- Layout: final message with 2 settled + 1 pending → steps carry 2, 1 card remains; running message → nothing moves;
  no steps part → synthetic disclosure; header strings.
- Show-all helper thresholds; `fields` no longer lists `description`.
- Shots: `make desktop-shots` of a feed with settled + pending actions, expanded and collapsed, before review.

## Left to the builder

Icons per kind (reuse the existing step/header icons), exact spacing, the middle-truncation helper's placement.
