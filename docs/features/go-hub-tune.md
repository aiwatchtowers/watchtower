# Go hub: Inbox Tune from the phone

Part of [go-hub.md](go-hub.md). The phone's Tune sheet runs on the Mac panel's own path, not on the chat engine: each turn is one composed `watchtower ai query --events v2 --persist --compose inbox_tuning` child ([tuning-chat.md](tuning-chat.md), "Turns compose in Go"). The child takes the conversation's turn lock and writes every row of its turn. The hub only spawns it, reads its start from its events and can stop it. It is no engine session, so CHAT-03 does not count it. The same kinds and runner carry the Watchman goal chat ([go-hub-watchman.md](go-hub-watchman.md)).

## Action kinds

`internal/hub/actions/handlers/tune.go`, `tuneKinds`. They are kept apart from `chatKinds`: `relay_ops.json` and the engine's op lists do not cover them. Each is behind `chatGate` (chat on, and the device's chat grant). They act only on `chatstore.ComposedContextTypes`, `inbox_tuning` or `watchman_goal`; any other conversation is `not_found`. `tune_start` takes `inbox_tuning` only.

- **`tune_start {folder_id, new, client_key}`** → `{conversation_id}`. With `new` false it answers the newest Tune chat of any folder (the Mac panel's rule). Otherwise, or with none, it makes one in `folder_id` through the tower's `chat.new`, as the hub.
  - A repeated `client_key` answers the first id. A reuse answer is kept only in the hub's memory (`tuneStarts`), until the hub restarts; a creation goes through the tower, whose ledger keeps the `chat.new` answer by request id.
- **`tune_turn {conversation_id, text, client_key}`** → `{conversation_id, turn_id, owner_message_id, already}`. The turn id is `hub-<client_key>`; the key is a UUID-like token of at most 64 bytes, because it rides on argv.
  - The answer waits for the child's start, judged by its events and never by its exit status. `started` is the turn.
  - Without `started` the turn id is looked up first, because a child can die after its start commit. A row there is the turn (`already: true` when the child said `turn_exists` or busy). Only with no row does the reason decide: `conversation_busy`, `not_found`, else `write_failed`.
  - A resend while the same turn's child still runs never starts a second one (`ErrTuneTurnRunning`): `already: true`, or `outcome_unknown` ("still starting").
- **A `watchman_goal` send** is different: the Mac stores it in `chat_taken_turns` and answers `applied` with `owner_message_id` 0.
  - A text send is stored at once, without a child. So is one with files when the chat is not free at the first check. A send with files that looked free is started, and is stored only after `Tune.Start` answered full or `conversation_busy`.
  - It is refused `conversation_busy` when five messages already wait, or their texts leave no room in the byte budget ([watchman.md](watchman.md), "The goal chat on the iPhone").
- **`tune_turn` modes**: optional `mode` `send` (default), `edit` or `regenerate`, with `message_id`; `watchman_goal` only. A regenerate carries no text and no files. `TuneArgv` maps them to `--edit <id>` and `--regenerate <id>`. An off-branch message, or a branch select that lands before the child's start (`stale_retry`, `branch_moved`), is `conflict`. A regenerate's turn is found by its reply row, whose parent is the owner's message.
- **`tune_branch_select {conversation_id, message_id}`**: `watchman_goal` only, else `not_found`. `chatstore.SelectEmbeddedBranch` moves the leaf to the newest leaf under the message. It is a set, so a replay answers applied again. It nudges `tune_feed`.
- **`tune_cancel {conversation_id, turn_id}`** sends SIGTERM to the hub's own child of that turn, and only from the phone that sent it; the reply ends partial.
  - A reply the Mac runs is "This reply runs on the Mac — stop it there"; another phone's is "This reply was started from another phone — stop it there". Both are `not_permitted`. A turn that no longer holds the conversation is `already: true`.
  - A Stop that lands while the child still forks is held and sent right after the fork: `already: false` when delivered, `already: true` when the child had already ended or never forked, `outcome_unknown` when the signal failed.
  - A child is signalled at most once, whoever stops it.
- **`tune_feed_request {conversation_id, purpose open|prefetch}`** watches the chat's `tune_feed` record, as `chat_feed_request` watches a chat (its own `TuneWatches`).

## The runner

`internal/hub/tune_runner.go`, `hub.Options.Tune`, set by `cmd/sync.go` with the daemon's own binary, `--config` and the resolved workspace. The database is the hub's.

- **Argv.** `TuneArgv` passes the text on stdin only (CHAT-04, `TestChat04_TuneTurnArgvCarriesNoContent`), with `--owner-instructions` and `--purpose inbox_tune.chat`. It mounts the Tune tools (`--tools chat --surface inbox_tuning --context-type inbox_tuning --context-id <folder>`) only on a provider the registry runs as a CLI child (`providers.RunsChild`). On any other provider the turn is draft-only (AGENT-04, `TestTuneTurn_DraftOnlyOnARuntimeBProvider`, `TestTuneRunner_ToolTurnPassesTheRealBindingCheck`).
- **Owner call.** The child is an owner call (BGAI-02, `TestBGAI02_TuneChildIsOwner`) in its own process group, so a hub crash leaves it running to its end. LLMUSAGE-01: `hub.(*tuneRunner).command` is in `knownNonLLMExec`.
- **Limit.** At most 2 children run (`maxTuneChildren`: "Your Mac is answering two Tune chats — try again in a moment"). Children are keyed by conversation and turn.
- **Stop.** The hub's stop sends SIGTERM to every child and waits for their readers. A stopping hub starts none ("Your Mac is stopping Inbox Tune right now — try again in a moment").
- A hub with chat but no runner answers `not_supported` ("Inbox Tune can't run on your Mac right now").

## The `tune_feed-<conversation>` record

`internal/hub/slices/sources/tune_feed.go`: `{feed, running, running_message_id, stoppable, turn_id, started_by, proposals, notice, more}`.

- **`feed`** has `chat_feed`'s shape with full parts. The Watchman rows carry `siblings {index, count, ids}` on the active path, and the record says `"branches": true` (omitted when false) only for a `watchman_goal` chat. That is the phone's signal that this tower takes the modes and the branch select: an older tower sends `siblings {1,1}` without it.
- **`running`** is true while any process holds the turn lock. `running_message_id` is the partial reply of the turn that holds it. The child writes `<pid> <turn id>` into the lock file once it is past its turn-id dedupe, and empties the file before it unlocks. `chatstore.TurnLockHolder` ignores an empty file or a gone process, and `chatengine.RunningReply` names only that turn's reply. So a stopped reply is never taken for the streaming one, and no id is sent before the holder wrote its reply.
- **`stoppable`, `turn_id`, `started_by`** are set while a turn of the hub's own runs. Only that phone shows Stop, and a phone reopened in the middle of a reply can still stop it.
- **`proposals`**: at most 50 of the conversation's actions; the newest 10 pending ones carry their Needs approval `card`. An applied Watchman goal chat row carries its `line`, and a goal or instruction write the `previous` it replaced (`chatengine.ResultPrevious`).
- **`notice`** is the hub child's last `save_error` line, at most 2 000 bytes. The record is capped at `MaxChatFeedBytes`; `more` says something was cut.
- **When it goes out.** It is a database kind through `agent_actions`, so every commit of another process republishes it (a Mac turn's rows, a decision). It is nudged on the child's events at most once a second and always on its exit. The chat timer follows Tune watches and lock states, because a `kill -9`'d child frees the lock with no commit.
- **Who gets it.** It is published only while chat is on and a phone holds the chat grant (`AnyChatPhone`), and dropped with the chat kinds. A gone or foreign conversation is never published. It is a data kind of the sealer (`internal/hub/secure/record.go`, `dataKinds`), sealed with the one data key every phone shares.

## Capability and old versions

The heartbeat's `capabilities.inbox_tune` is `on` from a hub that serves the Tune kinds while chat is on, and absent otherwise. The phone shows Tune only with it. An older hub answers the kinds as unknown.

## Limits

- Each device stops only its own turns. There is no push for a reply that ends after the sheet closed.
- A revoke of one device works as in the main chat: one data key, records published while any phone holds `chat`, actions gated per device. More in [tuning-chat.md](tuning-chat.md), "v1 limits".
- LIVE-01: the hub's Tune readers (`tuneChatFolder`, `newestTuneChat`, `tuneTurnOwner`, `chatengine`'s `tuneWindowTx` and `tuneProposalsTx`) are in `displayOnlyReadersAt` beside the composed turn's: Tune chats carry no Slack connector.

## Tests

`WatchtowerKit/Tests/Fixtures/chat/tune.json` is read by the hub's `TestTuneKinds_MatchTheKitFixture` and `TestTuneFeed_PayloadMatchesTheKitFixture` and by the phone's `TuneWireTests`.
