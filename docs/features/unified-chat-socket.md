# Unified chat: chat.sock, operations and message parts

How clients talk to the chat engine and what a message looks like on the wire. Overview: [unified-chat.md](unified-chat.md). The wire format itself is documented in `internal/chatengine/server.go`.

## chat.sock

- `<workspace>/chat.sock`, 0600 in a 0700 folder, one listener under `chat.sock.lock`. The daemon alone creates and removes it.
- Newline-delimited JSON. A request line is at most 2 MiB (`MaxRequestBytes`); attachments travel by path.
- **The server speaks first** (`{"event":"ready","protocol":1}`); a client byte before that is `forbidden` and the connection closes. The client's first request is `hello{protocol, client, part_kinds}` (the app says `mac`); the answer carries the protocol version and the operation list.
- Each request has an `id`, which the answer echoes; pushed events have none. Errors: `busy`, `not_found`, `invalid`, `forbidden`, `closed`, `internal`.
- **Only the signed app.** The peer is verified by the audit token read at accept (`ownerconfirm.VerifyDesktopPeer`, with its dev-build rule). The same-team `watchtower` CLI may send exactly `hello` and `chat_shutdown`. Every other peer or operation is `forbidden` and nothing is written.
- **There is no approval operation**, on purpose: the Mac approves through `actions approve|reject` with owner-confirm, the phone through the hub's `chat_action_answer`.
- **Backpressure.** 256 events per subscription queue. A subscriber that falls behind gets one `resync` and a fresh snapshot, so the end of a turn is never missed. At most 32 operations in flight per connection; one more is `busy`.
- **Reconnect.** The Mac client backs off from 100 ms, doubling to 2 s, and resubscribes. "Unavailable" shows after 10 s without a connection.

### The path when the workspace's is too long

- A path over darwin's `sun_path` falls back to `<temp>/wtchat-<12 hex>/chat.sock`, with session sockets in its `sessions/`. Go and Swift compute the same path (`socket_paths.json`).
- `<temp>` is the Desktop's temp folder. Go reads it through `platform.SocketTempDir()`: `$TMPDIR`, else the per-user folder (`confstr(_CS_DARWIN_USER_TEMP_DIR)`, which `NSTemporaryDirectory()` also falls back to), and `os.TempDir()` only when confstr gives nothing (logged once per process). So a daemon or `chat shutdown` started from a hosted agent session or a LaunchAgent, which have no TMPDIR, lands on the Desktop's socket. Do not replace it with `os.TempDir()`. The session host's sockets and the tower socket's fallback use the same helper.
- A process given an explicit TMPDIR other than the per-user folder disagrees with one that has none.
- The engine and `chat shutdown` also list session sockets under `/tmp/wtchat-…`, where an older daemon without TMPDIR put them, so its turns are reattached or reaped. That folder is read only when it and its `sessions/` are real 0700 folders of this user, since `/tmp` is shared. A conversation with a socket in both has each dialled until one answers. An old `/tmp/…/chat.sock` is never dialled.
- `chat shutdown`'s direct reap uses the pgid files in the workspace, so it does not depend on the socket folder.

## Events

- **Lease and reply in step.** The engine writes no `pending` message. A running turn's reply is `partial` under the conversation's lease; `partial` is also the final status of a stopped reply. Start (lease and reply) is one transaction, and so is the end (`chatstore.Turn.finalize` writes the final status and releases the lease).
- `Subscription.update` orders one read's changes so that every state a client passes through matches that read: with a lease held, `conversation_update` goes before the `message_upsert`s; with none, after them. So a live reply is never seen without its lease, and a client that sees the lease gone already has the final status. Guard: `TestChatengine_TurnEventsKeepTheLeaseAndTheReplyInStep`. The phone gets whole `chat_feed` records, each one read.
- A stop whose final text equals the streamed one sends no further upsert: the reply stays `partial`.
- **A step's `browser` verb.** A flat live step that runs one plain `watchtower browser <verb>` call carries `browser`: `open`, `read`, `act`, `eval`, `screenshot` or `login`, and no other word of the command. The Mac's live line uses it to name the site and action ([agent-browser.md](agent-browser.md)); the site needs the chat's browser panel model, so the chat must have been opened in this run of the app. A step that waits on a card, was approved on one, has ended or is stored carries none. It is not in the `steps` part, and `WithoutHelpers` strips it for the phone.
- **Edits of artifacts.** A message's `edited_artifacts` (omitted when empty, at most 20) are the versions that answer made through `artifact_edit`, not the owner's. They are read from `chat_artifacts`, so a stopped answer and a restarted engine show them too. It is a field, not a part. A phone record over its size cap drops these cards before it cuts a text (`sources.fitFeed`, `encodeChatPage`).
- **An interrupted edit.** An `artifact_edit` action still `approved` or `executing` 10 minutes after its decision (`db.StrandedArtifactEditAge`) carries `interrupted`, also in its approval payload, since an older page has no flat actions. The fallback says "interrupted".
- **A refused or clipped edit.** Go settles a refused edit with `dismissed_at` in the same write, so the card has no button and says "Ask the chat to edit the artifact again." (`ChatAgentAction.editWasRefused`). An `artifact_edit` whose args the feed clips carries an empty `args_sha256`, so the phone never offers Approve on text it cannot show whole (AGENT-07); the Mac hashes its own row.

## Operations

`hello`, `chat_new`, `chat_turn`, `chat_cancel`, `subscribe`/`unsubscribe` (the list or a conversation, with `before_message_id` for an older page), `chat_page` (60 messages), `chat_search`, `chat_read`, `chat_branch_select`, `chat_helper`, `chat_manage`, `chat_warm`, `chat_sessions_retire`, `project_manage`, `artifact_manage`, `attach`, `attach_discard`, `entity_search`, `skills_list`, `chat_shutdown`.

- **`chat_manage`:** `pin`, `unpin`, `rename`, `delete`, `move`, `archive`, `discard`, `use_preferred`.
  - `discard` deletes the chat only while it is an untouched draft with no message and no attachment.
  - `use_preferred` (main chats only) writes `routing_mode='preferred_reserve'` under the turn lock, with provider, model, actual pair and reason cleared (`chatstore.UsePreferred`), then retires the idle session. A running turn or a live lease refuses it `busy`; a gone or embedded chat is `not_found`.
- **`chat_warm`** starts a conversation's session before its first turn. It takes only a free slot, never one a turn needs. **`chat_sessions_retire`** retires warm sessions after a claude.ai connector switch.
- **`attach`** on the Mac takes a path only (a paste goes through a temporary file); the engine validates and stores. `attach_discard` is the composer's remove button.
- **`chat_turn`** carries `mode send|regenerate|edit|retry|continue`, `compose {skill, mentions, quotes}`, `screen_context` (prefixed to the provider's text, never stored), `artifact_comment_ids` (composed into the owner message and marked sent in the start transaction) and `client_key`. Both paths decode it with `chatengine.DecodeTurn`, so every field the engine knows reaches it from the phone too; the hub keeps only its own text cap (`MaxChatText`).
- `watchtower chat shutdown [--socket-timeout D]`: default 15 s for the `chat.sock` step. The app passes `1s`, so the direct reap still runs inside its 12 s watchdog.

### Over the relay

- `internal/chatengine/testdata/relay_ops.json` says which operation travels (`relay`, with the hub's action kind), which `chat_manage` verbs the phone may send (`chat_manage_ops`) and which the phone answers itself (`not_on_relay`). **A new engine operation goes in one of the two lists.** Guards: Go `TestChatRelayOps_EveryEngineOpIsRoutedOrListed`, `TestChatRelayOps_TurnParamsReachTheEngine`; phone `RelayChatClientTests.testRelayOpsContract`.
- The subscription is `chat_feed_request`; an attachment is the sealed `chat_attachment` upload; an approval is `chat_action_answer`. The pickers' `chat_entity_search` and `chat_skills_list` are idempotent and return results in the `applied` echo.
- The phone's `ChatTurnParams` carries every key of `ChatTurnRequest` except the Mac-only `screen_context` and `artifact_comment_ids` (`ChatActionParamsTests.testRelayTurnParamsCarryEveryChatSockTurnKey`).
- The relay accepts every mode, but the phone sends a retry as `regenerate` and answers `continue` itself with `unsupported`, like `move`, `archive`, `discard` and everything in `not_on_relay`.

### A list row

- `id`, `title`, `pinned`, `updated_at`, `project`, `state` (waiting > answering > unread > read), `last_line`, and `lease_owner` with `turn_id` while a turn runs.
- Optional, absent from an older engine, so a decoder defaults them: `last_answer_at`; `pending_tool`, `pending_at` and `pending_title` of the oldest pending approval (`pending_title` is the card's title, else the tool's; empty when the tool has none, and the Mac then shows its own line, never the raw id); `unread` (whatever `state` shows first); `artifact_count` (length of `db.CurrentChatArtifacts`); `agents_running` (working helpers of an answer under a live lease). The last two are left out at 0.
- The `chat_list` record also carries `models[]` and `routing`: `providers[]` (allowed by policy, with `reserve_peer`, `images`, `pdfs`, `read_folder`, `chat_gate`, and `assistant_connectors`, also written under its old key `claude_ai_tools`), `status` (the `ai routing-status` DTO without the command's application fields, stored health only, `providerrouting.ReadStatus`) and `error` (a fixed sentence, never the cause). Without `routing` the phone offers the model choice only; an undecodable `status` decodes as nil, never an undecodable list.
- The feed's conversation carries `routing_reason`: the live session's, else the row's.

## Repeated sends

- `chat_turn.client_key` is stored on the owner row (`chat_messages.client_key`, unique per conversation). A repeated key is answered with the turn it already started, also after a daemon restart, so a send whose echo was lost is neither lost nor doubled.
- A regenerate stores the key on the new reply row, since the owner row is reused.
- Clients keep the text in the composer until the engine's echo is `applied`.

## Parts and fallbacks

A feed message carries `parts[]` beside its flat fields (`text`, `steps`, `artifacts`, …). Kinds (`PartKinds` in `internal/chatengine/parts.go`): `text`, `steps`, `sources`, `artifact`, `approval`, `question`, `error`, `remember_mark`, `knowledge_mark`, `published_link`, `attachment`, `routing_note`.

- **Who builds what.** The engine builds every part that does not live in the answer's text. The client splits `artifact` and `question` out of the `text` part with `WatchtowerChatText` only (`ArtifactParser`, `ChatQuestionParser`); the text is their fallback. Go keeps twins only for fallbacks and artifact rows.
- **Every part has a payload and a non-empty fallback** `{text, actions[]}` (CHAT-06: `TestCHAT06_EveryPartKindHasFallback`, `testChat06EveryFixtureKindIsRegistered`). A fallback's actions are only `chat_turn` (a fixed text from `FallbackTurnTexts`), `open_url` (the CHAT-05 rules: a `https://claude.ai/<page>` the turn published) or `none`.
- A client that did not list a kind in `hello.part_kinds` gets the fallback only. An unknown kind or an unreadable payload renders `FallbackPartView`. The relay always gets both. `ChatWire` builds parts from the flat fields when a feed carries none (an older Mac, embedded chats).
- `remember_mark` may carry `outcome`, an Inbox Tune turn's recorded outcome (`instruction_chat_outcomes`): absent or `added` reads "Remembering for all chats: <rule>", anything else shows the fallback sentence. ChatUI has no Undo for it; the Mac's Tune panel draws its own ([tuning-chat.md](tuning-chat.md)).
- The remember and knowledge marks are not built at or after a conversation's first Live Slack message (LIVE-01).

## Approval payload

- Fields: `id`, `tool`, `title`, `args_display` (indented, clipped at 4000 characters), `args_sha256`, `status`, `reason`; optional for an older client: `external`, `error`, `result` (only `url`, `label`, `key`, `target_id`, `board_name`, `version`, `warning`, each at most 512 bytes), `turn_id`, `args_complete` (false when clipped: no editor and no Confluence diff).
- `state_text` with `state_kind` (`waiting`, `done`, `failed`) is only for an applied `watchman_agent_line`: what became of the queued line, read from its `session_messages` row at each feed read ("waiting: the agent is busy", "delivered 12:31", "not delivered: the session is closed", or "delivery not confirmed" when it may have gone in). The card shows it in place of "Done".
- The Watchman goal chat does not use this feed. There the Mac reads `agent_actions` and the message row itself (`AgentActionFeed`, every 5 s while a line waits; `AgentLineState` mirrors the words of `line_state.go`, so change both), and the phone gets `state_text` on the proposals of `tune_feed`.
- Both devices build `ChatWire.ChatAgentAction` (`init(payload:)`); the Mac builds the same model from its `agent_actions` row. Titles, summary lines, Slack, connector and Confluence proposals and the outcome link live in `WatchtowerChat/Sources/ChatWire/Actions/`.
- **One card view**, `AgentActionCard`, serves the Mac chat, the Inbox, the target chat, the automation editor (as `MacAgentActionCard` outside the chat) and the phone. The screen injects `ChatApprovalServices`; a nil capability hides its control.
- Approve pins `ChatAgentAction.approveDigest`; a card with no digest offers no Approve. A clipped Confluence edit may still be approved from the phone, pinned to `args_sha256`, by the owner's decision; the one switch is `ConfluenceEdit.allowsApproveWhenClipped`.
- A Slack send whose workspace is not picked, on a card without the editor, says where to pick it (`ChatHostText.chooseSlackWorkspace`) and offers only Reject. The card the running turn waits on is outlined. **Approve all** shows under a reply with two or more bulk-approvable cards.
- **Always.** `chat_action_answer` takes `always` with an approval only, pinned to the shown digest, and refuses it on a card that offers no rule. The Inbox press carries it as `api.ActParams.Always`; the answer says `RuleSaved`/`RuleError`. The phone shows Allow / Allow always / Deny, and "Approve on the Mac" (or "your tower") without the `permissions` grant. What a built-in's card means is in [chat-workbench-parity.md](chat-workbench-parity.md).
