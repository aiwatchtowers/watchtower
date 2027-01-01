# Slack send from the AI chat and the workbench terminal

`send_slack_message` lets an AI chat or a workbench session draft a Slack message in the owner's style. It is a proposal: the message goes out with the owner's own token, and only after the owner approves its card.

Spec: `docs/superpowers/specs/2026-10-02-slack-send-design.md`. Guide: [AI chat actions](../guide/features/ai-chat-actions.md). Related: [agent-actions.md](agent-actions.md).

## The tool

- `internal/tools/slack_send.go`: an External write tool on every chat surface (`tools.AllChatSurfaces()`), in workbench sessions, in automations and on an Inbox row's Reply. Never on the reaction surface or a draft-only one, and never for the Setup assistant (AGENT-04).
- `get_writing_style` (`internal/tools/style.go`) gives the model the owner's style from `workspace.style_profile`. It is registered in `buildToolRegistry` only, so dev-mode MCP does not have it (DEV-01).
- Arguments: `channel` (`#name`, id, or a Slack link; a message link replies in its thread, a reply's link in the parent thread) or `user` (DM: id, handle, display or real name, email), `text` (at most 4000 runes), optional `thread_ts` and `account_id`.
- The actions contract (Go `chat.ActionsContract`, Swift `AgentToolsContract`, fixtures `internal/chat/testdata/actions_contract_*.txt`) carries the tool and its style rule.

## Resolving the recipient

- It is local and happens once, when the proposal is made (Normalize). Execute never resolves again.
- Searched: enabled, non-removed accounts; non-archived public and private channels; non-deleted, non-bot users. Only synced channels and people can be addressed.
- No match, or several inside one workspace: a `ValidationError` and no row.
- One match in each of several workspaces: the row stores `candidates` and no `target`. The card's **Send from** picker and `Ready` gate Approve.
- A DM pins the person's `handle` and `real_name` beside `user_id` and `label`. Anyone can set a display name to look like someone else, so the card shows what the person can set on one line (`@Alice (Alice Example) in Acme`) and only the unforgeable `@alice · U123` on its own line in a secondary monospaced style (`SlackRecipientText`, `SlackSendProposal.Recipient.place`/`identity`). Text-only surfaces use `Recipient.line`.
- A DM with no synced IM is opened at Execute (`conversations.open`).

## Approving

- The owner may edit `text` and pick `candidate`, nothing else: `Tool.Revise`/`Tool.Ready` and `Registry.Approve(ctx, id, patch)`. `watchtower actions approve <id> --patch '{"text":…,"candidate":N}'` saves the edit and the approval in one conditional update (`db.ApproveAgentActionWithArgs`: still pending **and** args unchanged).
- **Approve all skips it.** The owner's edits live on the card (`CardDrafts`) and reach Go only through its own **Approve & send**, so approving the stored draft in bulk would send the wrong text (`AgentActionFeed.bulkApprovable`, ChatUI `ApproveAllRow.turn`).
- A card can be edited only where the host wires `onApproveEdited`: the main chat, the target chat, the Inbox and the Inbox tuning panel. Elsewhere (the automation editor, the iPhone) a send whose workspace is not picked shows `ChatHostText.chooseSlackWorkspace` and offers no Approve.

## Sending

- The pinned account must be enabled and not removed. Namespaced mentions of that account (`<@2:U…>`) are rewritten raw; another account's mention fails the send. Then `chat.postMessage` runs with the user token. Result: `{channel_id, ts, url, label, workspace}`.
- A failure before `chat.postMessage` on every attempt so far, or an outright refusal by Slack (scope, auth, channel codes), carries `tools.SlackNotSentPrefix` ("nothing was sent: "). Its Retry just sends.
- Any other retry of a `failed` row first reads the conversation since the proposal (thread replies, or up to 5 history pages) for the owner's message with the same text, and reuses it (`reused: true`). A lookup that fails or overflows fails the retry instead of posting twice.
- The comparison first undoes Slack's storage form: `<url>` and `<url|label>` links, labelled mentions and special tokens, `&amp;`/`&lt;`/`&gt;`.

## Scope and sign-in

- `chat:write` (`slack.SendScope`) is in `auth.UserScopes`, which is read from `internal/slackmanifest/slack-app-manifest.json`. The live Slack app must list it too.
- The stored token records the granted scopes (`Token.Scope`). A recorded grant without `chat:write` fails at once. A token with no recorded grant is tried, and Slack's `missing_scope` or `not_allowed_token_type` maps to the same error.
- Every such error, and `invalid_auth`, `token_revoked` and `account_inactive`, carries `tools.SlackSendScopeHint` ("sign in again to grant send"). Swift mirrors the text in `SlackSendProposal.scopeHint`; the card then shows **Reconnect Slack** (`AppState.reconnectSlack`).
- A sign-in whose grant still lacks `chat:write` prints a warning: the Slack app or its admin must allow it, and another sign-in will not help.

## In a workbench session (DEV-06 rule 3)

- `Tool.ProposeUnderDirectApply` makes the tool a **pending** proposal bound to the workbench, never an inline write. Trust stays `ask`.
- The Inbox shows its card: a workbench's other direct-apply rows are hidden, an External one is let through (`AgentActionQueries.notWorkbenchRow`, STRIP-01).
- `WorkbenchNotificationPolicy` posts `actionAwaitsApproval` ("Send to Slack awaits your approval", watermark `Snapshot.lastActionID`; an older snapshot baselines silently). A click opens the Inbox.

## Limits

- A failed row cannot be edited before Retry.
- `@name` inside the text does not become a mention.
- The retry lookup knows only Slack's link and entity forms. A message that Slack rewrote otherwise (an emoji shortcode) is not recognised, and a retry posts it again.
- There is no Settings badge for an account that cannot send yet.

## Code and tests

Card: `WatchtowerChat/Sources/ChatWire/Actions/SlackSendProposal.swift` (pure: recipient lines, `canApprove`, `patch`, `reconnectAccountID`), `WatchtowerChat/Sources/ChatUI/Parts/Approval/AgentActionCard+Slack.swift` (`SlackSendEditor`). `ReactionToolCatalog` names the tool "Send to Slack".

Guards: `AgentActionFeedTests.testApproveAllLeavesSlackSendsToTheirOwnCard`, `AgentActionCardModelTests.testApproveAllNeedsTwoBulkApprovableCards`, `TargetChatViewTests.testTargetChatCardsApproveWithTheOwnersEdits`.
