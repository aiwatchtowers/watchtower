# Quota routing in chats

How a chat, and every other call with tools, chooses between the preferred provider and the reserve, and how the Mac and the iPhone show it. Overview: [provider-fallback.md](provider-fallback.md). Chat itself: [unified-chat.md](unified-chat.md).

**A started turn is never replayed.** Its tools may already have acted, so a resend could run the actions again. The owner checks the actions and sends a new message.

## Routing state of a conversation

- **`routing_mode`** is `preferred_reserve` for new conversations and `pinned` for an explicit choice. Conversations older than routing stay pinned.
- **`provider`/`model`** are the pin. **`actual_provider`, `actual_model` and `routing_reason`** record what really ran and why. Observing them changes neither the global preference nor the configuration the session pool wants.
- An explicit CLI provider or model flag is a pin, also when it names the default. An automatic session's arguments carry neither `--provider` nor `--model`: Go reads the intent from the row.
- `SetChatRouting` is a manual choice and clears the actual pair.

## Choosing before a turn

- With the fallback on, an automatic session starts its child only when the next turn is known. A pinned session, or any session with the fallback off, starts it at once. `Router.Select` checks policy, then known health, then the candidate's capabilities. A healthy provider that lacks a needed capability fails; it does not cause a switch.
- **Sticky reserve.** A chosen reserve stays across turns and restarts, also after the preferred provider recovers. If the reserve runs out too, a new turn may return to a recovered preferred provider. If both wait, no child starts. A new conversation starts from the preferred one.
- `Router.Run` then wraps exactly one turn that is never retried, with its startup. Quota found in the middle keeps the partial text and the action rows, records the health, and ends the turn as not retryable. The session also reads the event's typed `Cause` when the backend returns nil.
- Between providers the old backend is closed and reaped. Native session ids never cross: the new child gets Watchtower's own history.
- **Attachments, project files and Quick Connections** still go through the capability table and can keep an unfit reserve from starting.
- **claude.ai tools are optional here.** By the owner's decision, an automatic main chat may use the reserve without the claude.ai tools that Watchtower offers by itself, with a visible notice. It does not bypass a pin, a required attachment, Quick Connections or policy (`TestAISessionAutomaticNativeOfferingMayFallBackBeforeTurn`).

`ai query`, embedded chats, the REPL and the Jira analyzer use the same selection and record one call. A native thread id binds later calls to its real provider and model. An unknown id fails before a child starts, and needs an explicit `--provider` or a fresh session (`TestToolRoutingReturnedNativeIDStaysWithActualProviderAndModel`). Stop hooks and the spec reviewer stay outside routing.

**What the new child learns about past actions.** The replay adds up to 200 of the newest action receipts of earlier assistant turns on the active branch, failed empty replies included: id, tool, status and whether a result or error exists. Arguments and results are left out, the normal replay size cap applies, and a receipt never runs an action.

## Protocol

- The ready event of protocol v2 carries `preferred_provider`, `routing_mode` and `reason` beside the actual `provider` and `model`. An automatic session's first ready event names no actual provider; the one of each turn does. Fixture: `internal/chat/testdata/routing_v2.jsonl`.
- The embedded v1 stream has an additional `routing` event and typed errors.
- Quota that stops a started turn is saved as `quota_exhausted` in `error_code`, so Retry, Continue and Regenerate do not come back after a reload, and the tower refuses them too. A short `rate_limit` keeps its normal retry. If the owner presses Stop while the output still drains, the quota code stays.
- A storage failure before the turn stays on the session and shows in the persistence error strip until a write of the actual provider succeeds.

## What the owner sees

Presentation types are in `WatchtowerChat/Sources/ChatWire/Routing`; `ChatRoutingAccessory` and `ChatRoutingModel` in ChatUI serve both apps, and `DesignKitChatStyle` gives the Mac its look.

- **Choices**: **Preferred + reserve · Auto**, or a hard pin with **Only** a provider or a model. On a pinned conversation **Preferred + reserve · Auto model** removes both pins.
- **Use preferred** (`chat_manage use_preferred`, `chatstore.UsePreferred`, main chats only) clears the sticky pair under the conversation's turn lock and retires the idle session. A running turn or a live legacy lease refuses it as `busy`. The composer's Auto choice on a sticky chat sends the same. Drafts stay, and no global preference is written.
- **The missing-tools notice** follows the capability row of the actual provider and stays after a reopen while the chat is sticky. An unknown row claims no difference.
- **The cards claim only what is known.** A different actual provider alone proves neither quota nor recovery: the quota and recovery cards need a saved quota reason, and recovery also needs local health without a block. "Available" means no recorded block, also in a fresh health store.
- **Review actions** opens the saved action rows. It sends no prompt, approves nothing and runs nothing. An empty list does not claim that nothing happened.
- **Sources of status.** The Mac reads `ai models` and `ai routing-status` on entering a chat, on app activation and at turn ends. The phone gets `models[]` and `routing` in the `chat_list` record (`chatengine.RoutingCatalog`, the same `providerrouting.ReadStatus`), so its status is fresh only when that record is rebuilt, and it has no "check again".

## Writers

`ai session` (`SetChatRouting`, `SetChatActual`) and the chat engine write the routing columns. A manual choice clears the sticky pair between turns. The in-memory provider and reason change only after the database write succeeded.

Tests: `TestAISessionRoutingPersistsStickyAcrossRestartAndManualPin`, `TestRoutingBackendPreflightAndNeverReplayStartedQuota`, `testFreshCommandDTOOffersManualChoiceWithoutInventingCompletedWork`, `ChatRoutingModelTests`, `ChatRoutingLinesTests`.
