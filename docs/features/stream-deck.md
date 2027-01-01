# Stream Deck

A plugin for an Elgato Stream Deck XL shows one workbench at a time: what waits for the owner there, its sessions and its automations. From the deck the owner answers a Quick ask, allows or denies an agent's permission request, approves a finished review, and runs an automation. A locked Mac shows an animated logo. Three keys show the Mac's load ([mac-load.md](mac-load.md)).

This note covers the screens and what the deck offers. [stream-deck-messages.md](stream-deck-messages.md) covers how a press gets to the app: the signed message, the key and its socket, and the order of the receiver's checks.

Specs in `docs/superpowers/specs/`: `2026-12-25-stream-deck-answers-design.md`, `2026-12-25-stream-deck-reviews-design.md`, `2026-12-26-stream-deck-permissions-design.md`, `2026-12-27-stream-deck-bench-screens-design.md`, `2026-12-29-stream-deck-key-without-dialog-design.md` (the last one wins about the key). Contracts: AGENT-07 ([agent-actions](../inventory/agent-actions.md)), AUTO-09 ([automations](../inventory/automations.md)), PROJ-12 and PROJ-21 ([workbench](../inventory/workbench.md)).

## Parts

| Part | Where |
|---|---|
| Plugin (Node, no dependencies) | `streamdeck/com.watchtower.deck.sdPlugin/bin/`: `plugin.js` wiring, `data.js` reads and posts, `screen.js`/`draw.js` keys, `follow.js` which workbench is on the deck, `others.js` what **Others** visits next, `automations.js` which automations have a key, `launch.js` a press on an automation, `request.js` the lines of an agent's request and when there is no **Allow**, `answer.js` states of a press (an option, **Approve**, **Allow** or **Deny**), `load.js` the Mac's load, `key.js` the key, asked from the app for each press, `sign.js` the four messages, `post.jxa` notification, `sleep.js`/`saver.js` the pictures of a locked or sleeping Mac, `watch.jxa` the helper that hears them |
| Key store | `WatchtowerCore/Services/StreamDeckKeyStore.swift` |
| Key socket and who gets the key | `WatchtowerCore/Services/StreamDeckKeySocket.swift`, `StreamDeckPeerCheck.swift` |
| Messages and MAC | `WatchtowerCore/Services/StreamDeckMessage.swift`, `StreamDeckReviewMessage.swift`, `StreamDeckPermissionMessage.swift`, `StreamDeckAutomationMessage.swift` |
| Receiver | `Sources/Services/StreamDeckAnswerReceiver.swift`, observed by the surviving app instance only |
| Approve | `Sources/ViewModels/WorkbenchesViewModel+DeckApproval.swift` |
| Allow and Deny | the receiver calls `SessionControl.answerPermission`, then `refreshOpenPermissionCard` (`WorkbenchesViewModel+Panel.swift`) |
| Run an automation | the receiver calls `QuickRunCenter.deckAutomation` and `startFromDeck` |
| The app's open workbench and its reply | `WatchtowerCore/Services/StreamDeckWorkbenchPublisher.swift` |
| Which requests may be allowed | `PermissionAllowBlock` (`WatchtowerSync`) and its twin in `request.js`; the plugin's own rule about what it can draw |
| Which reviews are ready | `SpecReviewLoop.readyForDeck` (`WatchtowerCore`) and its SQL twin `REVIEW` in `data.js` |
| Unfinished comments | the view modifier `reportsUnsavedComment` (`UnsavedCommentReport.swift`), `OwnerAsksViewModel.hasUnsavedComment`, `SpecReviewMarkWrites.swift` (comments being written, or whose write failed) |
| Switch | `Sources/Views/Settings/StreamDeckSection.swift` (Settings → General): **Answer asks, approve reviews, allow agents' requests and run automations from the Stream Deck**, one switch for all four, off by default |

The plugin is **installed by hand** and is not in a release: `make deck-plugin` writes `build/Watchtower.streamDeckPlugin`, and opening that file installs it (Stream Deck software 7.1+). `make app` swaps `build/` out, so build the file again after an app build.

### What the plugin reads and writes

- It writes nothing to the database or to files. It posts a notification, and only while `/Applications/Watchtower.app` runs. The logo key starts the app when it does not run.
- It reads through the installed CLI (`db shell`, `usage plans`), the session host's list, `ioreg` (screen lock), `defaults` (the key id and the preferences below) and `pgrep` (is the app running).
- It polls every 2 s, and every 500 ms while the result of a press is unknown: an answer, approval or decision in **Sending** or **Not sent**, an automation only in **Sending**.
- Plan limits: at unlock, then every 60 s, only while the Mac is known to be unlocked.
- The Mac's load comes from the daemon over the tower socket, with no process of its own, while its keys are drawn and the Mac is unlocked: every 2 s with its switch on, about every 30 s with it off.
- Stored permission requests are a separate query, run only while a session waits for a permission or a request is on the screen or unsettled.
- For each press it sends, it asks the app for the key over `deck.sock`.

## The app's preferences

The app writes three values in its `UserDefaults`, next to `streamDeck.keyID`. The plugin reads all three with `defaults`: the first and the last for its screens, `streamDeck.workbenchDatabase` only to find the daemon's socket for the Mac's load (for the first read, then at most once a minute while reads fail).

| Key | Value | Writer |
|---|---|---|
| `streamDeck.workbenchID` | `<id>:<Unix ms>` of the last opening of a workbench | the running app, when its selected workbench changes to another one |
| `streamDeck.workbenchDatabase` | the path of the database the id belongs to | the running app, when it opens a database; on another path it removes the id first |
| `streamDeck.automationReply` | `<nonce>:opened` or `<nonce>:refused` | `StreamDeckAnswerReceiver`, the app's answer to a press of an automation key |

The time in the first value makes the same workbench a new value after a restart of the app. A copy that defers to a running one writes nothing; if two copies both run, the last write wins.

## Which workbench is on the deck

The deck shows the workbench chosen last: on the deck (the picker or **Others**) or in the app (`follow.js`).

- Only a change of the app's string counts, and only one that is not older than the choice on the deck.
- If a value was there and is gone, the app opened another database: the deck shows the picker.
- A workbench that is not in the list shows the picker. If it appears at a later read, the deck opens it.
- A read that failed changes nothing.

## The deck

- **A workbench** (the main screen), one row each, then the bottom row:
  - what waits there: asks, waiting agents, reviews and automation runs that wait for an approval. Eight keys, or seven and **+N**, which turns the row. Pressing one shows it on the deck and opens it on the Mac; an approval of a run only opens the run on the Mac;
  - its sessions, running or active in the last 12 h (shell sessions left out), in Watchtower's state colours. More than eight: seven, and **all** with their number, which opens **All sessions** (23 keys a page, **Back** in the last one). Pressing a session opens it on the Mac;
  - its automations. Eight keys, or seven and **+N**, which turns only this row;
  - bottom row: the logo (opens Watchtower, starting it if needed), **Benches**, **Others**, then **CPU**, **RAM** and **SSD** (a press opens **This Mac**; dark until the daemon has once answered that the switch is on, a dash when it then stops answering), then the **Claude** and **Codex** weekly limits (a press opens plan usage).
- **The picker** (**Benches**; press it again to go back): every workbench on the first two rows (name, live sessions, how many wait), then the approvals of personal automations and every automation, each with its workbench or `Personal`. Pressing a workbench opens its board on the Mac and shows it on the deck. With no workbench chosen the deck shows the picker.
- **Others** counts what waits outside the workbench on screen (on the picker, everything). A press goes to the newest new one, then the others in turn: it shows that workbench and the item, and opens it on the Mac. A personal approval only opens its run on the Mac. The key blinks for 30 s after something new arrives (not at the first read).
- **An ask:** the question on the first row, an option a row with its description beside it, the recommended one first (its description starts with `Best pick.`), `Back` and `On Mac` in the last column.
- **A waiting agent with a request:** a press also opens its session on the Mac. The bottom row is not drawn on an ask or a request. Key 0 has the tool's name, keys 1–7 the session's title, keys 8–22 the request, key 23 **Back**, key 31 **On Mac**, key 24 amber **Allow** (or **Open on Mac**), key 26 red **Deny**, keys 27–30 why there is no **Allow**. With the switch off key 24 shows **Turn on in Settings** and key 26 is empty; the request can still be read.
- **The text of a request:** large letters when all of it fits, else small ones. Every character is drawn and spaces are kept (one is left out where a line wraps). An amber mark on the right: the word was cut and goes on, with no hyphen. A blue mark on the left: a new line of the request starts here. `…` ends a request that does not fit.
- **`Open on Mac`** replaces the options for every item the deck does not answer: a Full ask (four options included), a review that is not ready, a check, a question without options, an approval card, a waiting agent without a stored request. **`Turn on in Settings`** replaces them for a Quick ask, or a ready review, while the switch is off. Both open the item on the Mac.
- **A review:** the title on the first row, then one row: **Approve** with `Spec. Read it on your Mac, then press.` (`Design`, `Plan` or `Document` for the other types), or **Open on Mac** with its reason. A review that stops being ready while its screen is open changes to **Open on Mac** at the next read, unless a press is on its way or its result is showing.
- After a press the pressed key shows the state; an ask's other options are dimmed, a request's other key is dark, and they do nothing:

| State | When | Then |
|---|---|---|
| `Sending` | The key is asked for, then the message posted | Up to 8 s |
| `See Mac` | The app did not give the key; nothing is sent | 2 s, then the keys are live again |
| `Sent` | An option: the ask is answered with this label | 2 s, then the screen beneath |
| `Approved` | **Approve**: the ask is answered with the verdict `approved`, from the deck or elsewhere | 2 s, then the screen beneath |
| `Allowed` (green) / `Denied` (grey) | The request's stored status is `allowed` / `denied`, whoever decided it | 2 s, then the screen beneath |
| `Already closed` | An ask: answered with another label or verdict, a typed reply or Dismiss; withdrawn or superseded. A request: any other status, or the row is gone | 2 s, then the screen beneath |
| `Not sent` | No key came (no socket, a cut line), still open or pending after 8 s, or the post failed (Watchtower not running). A review shows `Look at this review on your Mac.` beside it | 2 s, then the keys are live again. A write that lands meanwhile still shows its result if a read sees it before the state ends |

A press whose key is still being read is not sent when the screen changes under it: it is closed or turned, the Mac locks or sleeps, the deck shows **No data**, the switch goes off, or the ask or request leaves the list.

A request's screen belongs to one request id. When that request is closed elsewhere, or a newer one of the agent comes, both keys are dark and **Already closed** shows on key 24, or on the pressed key after a press; then the screen beneath returns, and a newer request waits on the first row. A press never goes to the newer request. A request sent earlier from the deck shows its late result. The states of requests and asks are kept apart, so request 5 and ask 5 never mix.

## Which agents are on the first row

For each session that waits for a permission the plugin takes its newest stored ordinary request. A terminal dialog (computer use, `terminal_call_id` set, [session-chat-feed-terminal-dialogs.md](session-chat-feed-terminal-dialogs.md)) is never that request, so no **Allow** or **Deny** is drawn for one and an ordinary prompt beside it is still found:

| Newest request | First row |
|---|---|
| `pending` | The agent waits; its screen has **Deny**, and **Allow** only when it may be offered |
| `allowed` or `denied`, with `created_at` at or after `agent_state_at` | Not on the first row: it is already answered |
| None, older than `agent_state_at`, `answered_on_mac` or `expired` | The agent waits; its screen shows only **Open on Mac** |
| The query failed | As the row above; the rest of the deck works as usual, an open request's screen stays, and the failure is logged |

A terminal dialog open for 3 s or more overrides the second row: the agent waits, with **Open on Mac**. A database without that column (before migration 00268) takes every request as ordinary.

The second row is there because the session's state stays "approval" until the allowed tool ends. **Limit:** if a second prompt without a stored request appears while that tool still runs (a dialog of an MCP server, or an older prompt of a parallel subagent), it is not on the first row. The session's key in the session row stays orange and opens it.

## When the deck offers Allow

**Deny** is offered for every stored pending request. **Allow** is offered only when none of these applies; the first one gives the text on keys 27–30:

| The request | Text |
|---|---|
| Watchtower stored only a part of it (`summary_clipped`) | `Too long to read here.` |
| An Edit, Write or NotebookEdit of an agent or shell settings file (`PermissionAllowBlock`) | `It changes agent or shell settings.` |
| The deck cannot show it as it is: a character without a measured width in `widths.json` (a tab, `\r`, an emoji, an invisible or a direction character, a letter outside ASCII and Cyrillic), a request that is empty or only spaces, a space the owner could not see (for example at the end of a line), or a tool name that is empty or has such a character or space | `Read it on your Mac.` |
| It does not fit on 15 keys in small letters, or the tool's name, stepped down to smaller letters, is still not shown whole on key 0 | `Too long to read here.` |

- The app refuses the first two itself. The last two are the plugin's: the app cannot know what the deck drew.
- The settings rule looks only at those three tools. A Bash command that writes to such a file (`echo … >> ~/.zshrc`) gets **Allow**, as on the Mac and the phone; the owner reads the whole command first.
- Latin and Cyrillic letters that look alone get **Allow**, as on the Mac card.
- The deck shows what Watchtower stores: the whole command and its description for Bash, the path for Edit, Write and NotebookEdit (not the change), the address for WebFetch, the input as JSON for other tools.

## Which reviews are ready

An ask is ready when it is open, its kind is `review`, no author loop hides it, its payload reads and has no questions, and:

- `spec` or `plan`: its `spec_reviews` row has `status = 'done'`, `loop = 'owner'`, `loop_end = 'settled'`, `ledger` and `open_items` are readable (empty, or a JSON list of objects), and every `ledger` entry has the verdict `resolved` (an empty ledger passes). A dispute keeps the review off the deck, also after the owner marked it on the Mac;
- any other document type: it has no `spec_reviews` row.

Otherwise the key is **Open on Mac** with one reason: `It has questions to answer.`; `The review has open points.` (a finished loop that did not settle, even with an unreadable `ledger` or `open_items`, or a ledger entry not `resolved`); else `Look at this review on your Mac.` (skipped, failed, queued, running or plain review, no row, unreadable data). Swift and Node test the same cases, `streamdeck/testdata/review-ready.json`. The Mac also refuses a review whose stored reviewer result it cannot read, whose **Approve** would ask to confirm, or whose answer it could not send (a note too long).

## The automations

A key is a run of one automation that is enabled, not removed, parsed, confirmed as it is now, the owner's own and not one that runs only at the next sync (`automations.js`, `Automation.isDeckStartable`). Its label is the button's label, else the name, else the slug. Order: by workbench name with Personal last, manual and button recipes first, then by name.

| Press | What happens |
|---|---|
| The automation has an active run | Opens the run on the Mac; needs no switch or key |
| The switch is off | **Turn on in Settings** for 2 s, and the app comes forward |
| Watchtower does not run | **Not sent** |
| `confirm: true` and no start form | **Run? Press again** for 5 s; the second press sends `confirmed` 1 |
| Else | Sends `confirmed` 0; a recipe with a start form opens the form on the Mac |
| A press that sends, and the app refuses the key (closed with no byte) | **See Mac** for 2 s, nothing is sent, and the app comes forward if it runs |
| A press that sends, and no key comes (no socket, no answer within 1 s, a cut line) | **Not sent**, nothing is posted and the app is not brought forward |

| Then | The key shows |
|---|---|
| Sent, no answer yet | **Sending**, up to 8 s, then **Not sent** |
| The app replies `refused` | **Not sent** |
| The app replies `opened` | **See Mac** for 2 s |
| A queued or running run | A running light |
| A run that waits | **Waits** |
| A run ends | **Done** or **Failed** for 2 s; the end of a dry run shows nothing |

A sent press is forgotten after 10 minutes: a later run or refusal is not counted as its result. A lock forgets every state. While **Run? Press again** shows, a press on any other key ends it and does its own work.

## A locked or sleeping Mac

- **Locked:** every key shows a part of an animated logo; after 30 minutes of lock they are black. No ask, session or automation is read, no limit and no load is read, and presses are ignored. The deck sees a lock at its next poll or when the helper says so, so a press in between can happen; the app refuses it. When the helper says so while a read asked for at once is still on its way, the plugin also reads the lock alone, so a slow session host or database does not keep names on the keys.
- **Sleeping:** the helper's `sleep` line stops the polling and puts a still logo on every key. It stays until the lock is read after waking. The deck wakes on the Stream Deck's `systemDidWakeUp`, the helper's `wake` line, or a key pressed 2 s or more after the sleep line (that press does nothing else). A sleep that never came ends after a minute of running.
- **The helper** (`watch.jxa`) listens to macOS's lock, unlock, sleep and wake notifications and prints one line each. It holds sleep for 1 s so the logo gets to the keys, exits when the plugin is gone (checked every 3 s), and is started again 60 s after it ends.
- **Its limits:** any program can post the lock notifications, so a line never changes the screen by itself; it only makes the plugin read the lock. Without the helper the deck works on the 2 s poll, and a sleep is not announced. If the lock cannot be read, the keys show **No data** and no limits, except while the animated logo or the black screen is up: that stays.

## Limits

- Stream Deck XL only; the plugin is not in a release.
- Answers are for Quick asks with 2 or 3 options, approvals for ready reviews. Asks with four options, approval cards, checks and typed replies are not answered from the deck, and it cannot write **Request changes**, a comment or a note; an approval carries those already on the Mac. Inbox cards stay open.
- Permission requests: one request at a time, never a rule, no reason for a denial. Only requests Watchtower stores (not Codex sessions, not other dialogs).
- If the owner answers in the terminal, the row stays `pending` until the hook's next check, about 1 s; a press in that second can store a decision, but the terminal's answer has already counted. The Mac card and the phone have the same gap. A dead hook whose row is still `pending` also lets a decision be stored that nobody reads.
- A settings file behind a symlink: the deck offers **Allow**, the app refuses it, and the deck shows **Not sent**.
- The deck cannot know that the owner read the document.
- The deck approves fewer reviews than the Mac's one press: a skipped review, or a plain review with every finding marked, goes to the Mac.
- A comment box closed by a click outside, with text left in it, still counts as unfinished although no field is visible. For the full document's composer the sentence says how to find it.
- An unsent discussion message whose item was dropped counts until the drawer closes, and the sentence may show a raw key instead of a title.
- Saving an unchanged comment counts as unfinished until that write returns. A press already loading the review still refuses, even if the write returns meanwhile.
- The deck does not check field types inside a ledger, open items, a payload or the reviewer's result. For such a broken row it can show **Approve**; the Mac refuses it.
- A press refused at the last check (switch off, too old, locked) may already have saved the owner's typed Fix comments. No answer is written.
- Wide characters without a measured width (arrows, for example) can run off a key; emoji and Chinese, Japanese and Korean letters are handled.
- An automation with a start form is filled in on the Mac. The deck shows no inputs, no run history and no reason for **Not sent**.
- Personal automations have keys only on the picker.

## Tests

- `make deck-test` (Node 24+; CI job "Deck Plugin"). `UPDATE_SNAPSHOTS=1 make deck-test` rewrites the SVG screens in `streamdeck/testdata/`.
- `make test-swift FILTER='StreamDeck|UnsavedCommentReport|QuickRunCenter'`: messages, key store, key socket, peer check, receiver, approval, permission requests, automations, the workbench values, the helper script, unfinished comments, switch, delivery.
- `StreamDeckDeliveryTests` is the one test that puts a press on the real notification bus, from `post.jxa` to the stored answer or decision. It is **skipped when `CI` is set**, so it must pass on a Mac with a login session: `make test-swift FILTER=StreamDeckDeliveryTests`, and check that it reports as passed, not skipped. It uses its own notification name, so a running Watchtower never hears it.
