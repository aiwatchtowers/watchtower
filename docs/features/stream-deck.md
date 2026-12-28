# Stream Deck

A plugin for an Elgato Stream Deck XL shows one workbench at a time: what waits for the owner there, its sessions and its automations. A picker lists every workbench and every automation, and **Others** counts what waits elsewhere. The deck answers Quick asks (press an ask, then one of its options, and the answer is stored and delivered as a click on the card), allows or denies an agent's permission request (press the waiting agent, read the request, press **Allow** or **Deny**), approves a finished review of a design, spec, plan or other document (read it on the Mac, press **Approve** on the deck: the same answer as the drawer's **Approve**) and runs an automation the owner has confirmed. A locked Mac shows an animated logo. Three keys show the Mac's load ([mac-load.md](mac-load.md)).

Specs: `docs/superpowers/specs/2026-12-25-stream-deck-answers-design.md` (ask #3046), `docs/superpowers/specs/2026-12-25-stream-deck-reviews-design.md` (ask #3087), `docs/superpowers/specs/2026-12-26-stream-deck-permissions-design.md` (ask #3126) and `docs/superpowers/specs/2026-12-27-stream-deck-bench-screens-design.md` (ask #3205; "Always Allow", ask #3210). Contracts: AGENT-07 (`docs/inventory/agent-actions.md`), AUTO-09 (`docs/inventory/automations.md`), PROJ-12 and PROJ-21 (`docs/inventory/workbench.md`). No schema, Go, hub or phone change (the Mac's load has its own spec and its own Go side).

## Parts

| Part | Where |
|---|---|
| Plugin (Node, no dependencies) | `streamdeck/com.watchtower.deck.sdPlugin/bin/`: `plugin.js` wiring, `data.js` reads and posts, `screen.js`/`draw.js` keys, `follow.js` which workbench is on the deck, `others.js` what **Others** visits next, `automations.js` which automations have a key, `launch.js` a press on an automation, `request.js` the lines of an agent's request and when there is no **Allow**, `answer.js` states of a press (an option, **Approve**, **Allow** or **Deny**), `load.js` the Mac's load, `key.js` Keychain read, `sign.js` the four messages, `post.jxa` notification, `sleep.js`/`saver.js` the pictures of a locked or sleeping Mac, `watch.jxa` the helper that hears them |
| Key store | `WatchtowerCore/Services/StreamDeckKeyStore.swift` |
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

The plugin is **installed by hand** and is not part of a release: `make deck-plugin` writes `build/Watchtower.streamDeckPlugin`, and opening that file installs it (Stream Deck software 7.1+). `make app` swaps `build/` out, so build the file again after an app build.

The plugin reads through the installed CLI (`db shell`, `usage plans`), the session host's list, `ioreg` (screen lock), `defaults` (the key id and the preferences below) and `pgrep` (is the app running), every 2 s (every 500 ms while a result is unknown: for an answer, an approval or a decision while **Sending** or **Not sent** is shown, for an automation only while **Sending** is). It reads the plan limits only while the Mac is known to be unlocked: at unlock, then every 60 s. The Mac's load is the one thing it asks the daemon itself, over the tower socket: beside the poll, every 2 s once the switch is on and about every 30 s while it is off or was never on, while its keys are drawn and the Mac is known to be unlocked, with no process of its own. The stored permission requests are a query of their own, run only while a session waits for a permission or a request is on the screen or unsettled. It writes nothing. It posts a notification, only while `/Applications/Watchtower.app` is running, and the logo key starts the app (`open -b com.watchtower.desktop`) when it is not.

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

## The message

Four versions under one name, key, key id, switch and 4 KiB limit. An answer is version 1. A distributed notification `com.watchtower.desktop.deck-answer`, posted with immediate delivery (a background app gets no other kind). Its object is JSON: `{v: 1, key, ask, project, option, nonce, at, mac}`.

- `key` is the key id. `option` is the zero-based index in the **stored** order, not the drawn one (the deck draws the recommended option first). `at` is Unix seconds; `nonce` is new per press.
- `mac` is lowercase hex HMAC-SHA256 under the 32 decoded key bytes, over `watchtower-deck-answer`, `v`, `key`, `ask`, `project`, the question's id, `option`, the option's label, `nonce`, `at`, each as `<UTF-8 byte length>:<bytes>`.
- The question id and the label are signed, not sent: no ask text goes on the bus, and an answer cannot land on another option than the one shown. Both sides trim the label the same way (`automations.js` `trim`, the set Swift trims).
- `streamdeck/testdata/answer-mac.json` holds the two time limits and signed examples of all four versions; the Swift and Node tests both read it.

An approval is version 2: `{v: 2, key, ask, project, verdict: "approved", nonce, at, mac}`.

- `mac` is over `watchtower-deck-review`, `v`, `key`, `ask`, `project`, the document type, the title, `verdict`, `nonce`, `at`, encoded the same way. The document type and the title are the stored values, untrimmed, signed and never sent, so a press counts only for the review the deck showed. The first field differs from an answer's, so a MAC of one kind never verifies for the other. Each round of a review is a new ask, so a press for one round cannot approve the next.
- An app that knows only version 1 refuses version 2 as `unreadable`, and the deck shows **Not sent**. An older plugin never sends version 2 and shows **Open on Mac** for a review.

A permission decision is version 3: `{v: 3, key, request, session, behavior: "allow"|"deny", nonce, at, mac}`.

- `request` is the id in `permission_requests`, `session` the id in `terminal_sessions`. There is no `project` field.
- `mac` is over `watchtower-deck-permission`, `v`, `key`, `request`, `session`, the tool name, the summary, `behavior`, `nonce`, `at`, encoded the same way. The tool name and the summary are the stored values, untrimmed, signed and never sent, so a press counts only for the text the deck read. A request row is never changed after it is stored, except for its decision, and its id is never used again.
- An app that knows only versions 1 and 2 refuses version 3 as `unreadable`, and the deck shows **Not sent**. An older plugin never sends version 3.

A start of an automation is version 4: `{v: 4, key, automation, confirmed, nonce, at, mac}`.

- `automation` is the id in `automations`. `confirmed` is 1 after the second press of a recipe that asks first, else 0; any other number makes the message `unreadable`.
- `mac` is over `watchtower-deck-automation`, `v`, `key`, `automation`, the key's label, the recipe's `confirmed_hash`, `confirmed`, `nonce`, `at`, encoded the same way. The label and the hash are signed, never sent, so a press counts only for the label the key showed and the recipe behind it. `streamdeck/testdata/automation-keys.json` holds the label and start rules both sides test.

All four are separate from `NotificationForwarding`, which stays navigation-only.

## The key's life

- **On:** 32 random bytes go to one login keychain item (service `com.watchtower.deck`, account = a new UUID, value = unpadded base64url text), and only then is the key id saved to `UserDefaults` `streamDeck.keyID`. A failed write leaves the switch off.
- **Never rewritten:** a newer build of the app may not change the item, so a new key is a new item under a new id.
- **Off:** the key id is removed first, so every message is refused from then on; then the item is deleted. A failed delete is logged and ignored.
- **App:** reads the item without ever showing a dialog. **Plugin:** runs `/usr/bin/security find-generic-password … -w` on the first press of an option, **Approve**, **Allow**, **Deny** or an automation, and macOS asks. That press is not sent. The key stays in memory only, never in a file, a log or a command's arguments; it is dropped when the key id changes or the plugin stops. Either one also ends a `security` still waiting.
- **Allow, not Always Allow:** Always Allow trusts the `security` tool, which any program can run, so from then on any program could read the key. So `key()` reads the item's access list before the value (`isOpenToOthers`). The key is open when an entry for reading the secret (decrypt, any, or no authorization named, which macOS reads as any) allows every program, or when such entries together name more than one program (the same program in two entries counts once). The list of a fresh item also has an entry that lets every program encrypt; it does not count. The count decides, not the app's path, which an update or a move changes.
- **An open key is replaced, never used:** the store turns the switch off and on (a new item under a new id) and throws `replaced`, so the message is refused as `keyUnreadable`, and the next press makes macOS ask for the new key. If the new key cannot be stored, or the app closes between the two steps, the switch is off. An old item that cannot be deleted stays unused. Opening Settings replaces an open key too, and shows no error.
- **A list that cannot be read** refuses the message and keeps the key. So does a locked keychain (`errSecInteractionNotAllowed`): reading the list then could show macOS's unlock dialog, so the state is checked first. A keychain that locks between the two calls is not covered.
- **Always Allow pressed between the list and the value:** the message checked then was signed before the list was read, so it still counts; the next call sees the open list and replaces the key.
- One Keychain read at a time, whatever ask is on the screen.

## Which reviews are ready

An ask is ready when it is open, its kind is `review`, no author loop hides it, its payload reads and has no questions, and:

- `spec` or `plan`: its `spec_reviews` row has `status = 'done'`, `loop = 'owner'`, `loop_end = 'settled'`, `ledger` and `open_items` are readable (empty, or a JSON list of objects), and every `ledger` entry has the verdict `resolved` (an empty ledger passes). A dispute keeps the review off the deck, also after the owner marked it on the Mac;
- any other document type: it has no `spec_reviews` row.

Otherwise the key is **Open on Mac** with one reason: `It has questions to answer.`; `The review has open points.` (a finished loop that did not settle, even with an unreadable `ledger` or `open_items`, or a ledger entry not `resolved`); else `Look at this review on your Mac.` (skipped, failed, queued, running or plain review, no row, unreadable data). Swift and Node test the same cases, `streamdeck/testdata/review-ready.json`. The Mac also refuses a review whose stored reviewer result it cannot read, whose **Approve** would ask to confirm, or whose answer it could not send (a note too long).

## The receiver's order of checks

A refusal writes no answer, no decision and no run, and logs one line with a reason and the ask's or the request's number, never a text, a tool name, a key or a MAC (`StreamDeckAnswer: press on ask #<id> refused: <reason>`, `… press on request #<id> …`, `… press on automation #<id> …`; `press refused: <reason>` when no id can be read from the message). The app's CLI log keeps the same rule for a start from the deck: a failure or a warning of `automations run` is logged with `automation #<id>, from the Stream Deck` in place of the CLI's words, which can hold the automation's name. Starts from the Mac keep them. The plugin's own log lines hold a fixed reason and at most an exit code, a signal or an error code.

All kinds, in this order:

1. The switch is on (`off`); the message is at most 4 KiB and reads as version 1, as version 2 with the verdict `approved`, as version 3 with the behavior `allow` or `deny`, or as version 4 (`unreadable`); it names the current key id (`otherKey`).
2. `at` is at most 4 s old and 1 s ahead (`old`); the nonce was not used in the last 30 s (`repeated`). The app forgets the nonces when it quits, so for its first 30 s it also refuses a start of an automation whose `at` is before the second it started in (`old`): a copy of an earlier press could start a second run after the first one ended. The other kinds need no such rule: their ask or request is closed by then.
3. The screen is unlocked (`locked`) and the workspace is open: the workbenches, or the quick run for an automation (`notOpenYet`).
4. An answer or an approval: the ask, read from the database, is open in that project (`askClosed`).

Then an answer:

5. The ask has a one-tap row with options (`notQuick`; a review is one) and the index is in range (`badOption`).
6. The key is readable (`keyUnreadable`) and the MAC matches the values just read (`badMAC`). The nonce is checked again and remembered, so only a valid press uses one up.
7. The age and the lock are checked again, because the read may have waited. Then `answerQuick`, the card button's own call.

Or an approval:

5. The ask is a review with a readable payload and no questions (`notApprovable`; a question, a check or another kind lands here).
6. The key and the MAC (`keyUnreadable`, `badMAC`), then the nonce, as above.
7. `approveFromDeck`: `ComposedText.commit()` (text being composed becomes ordinary text), a `SpecReviewModel` on the app's shared thread center loads the review (`readFailed`; `notOpenYet` without the bundled CLI), and it must be ready (`notApprovable`).
8. No comment may be unfinished (`commentOpen`), one whose write was still pending before the load included; the open Fix texts are saved (`commentNotSaved`).
9. The switch and key id, the age and the lock are checked again (`off`, `old`, `locked`), then unfinished text once more, composing included (`commentOpen`), and a Fix draft that still holds words after the saves (`commentNotSaved`). Then `answerQuick` with `model.answer(verdict: .approved)`: the margin comments, the note and the loop's comments go along, as on the Mac.

After a valid MAC, a refusal in steps 7 and 8, or for unfinished text in step 9, also puts one sentence above the review drawer's buttons; the next answer to the ask clears it. A refusal before the MAC check, or for the switch, the age or the lock, shows nothing. The sentences start `The Stream Deck did not approve this:` and end `a comment is not finished.`, `a comment on the document is not finished. Select a passage in the document (Read the spec, if it is not open) and press Comment to see it.` (text in the full document's composer, also after the review screen took the classic view's place; a document other than a spec or a plan has no such button: `… Select a passage and press Comment to see it.`), `a Fix comment could not be saved.`, `open the review here.`, or, when an unsent discussion message is the only unfinished text, `you have an unsent message in the discussion of “<title>”.`

Or a permission decision (after step 3):

4. The workspace has its `SessionControl` (`notOpenYet`).
5. The session's newest pending request, read from the database, has the message's id (`requestClosed`).
6. The key and the MAC over the stored tool name and summary (`keyUnreadable`, `badMAC`), then the nonce, as above.
7. The switch and key id, the age and the lock are checked again, because the reads take time.
8. `SessionControl.answerPermission` with `decidedBy` `Mac`, the Mac card's own function. It checks again that the request is pending, that an allow may be given (also with symlinks resolved) and that the session runs, then does one update guarded by `status = 'pending'`. `notFound`/`notPending` = `requestClosed`, `terminalOnly` (a terminal dialog; only an older plugin offers keys for one) keeps its name, `allowBlocked`, `notRunning`, an error = `writeFailed`.

After step 8, whatever its result, an open Workchat card of that session reads the request again (`refreshPermission`), because it would otherwise wait for the next hook write; none is made for it. A denied agent reads "Denied by the owner at the Mac.". The hook allows or denies that one call and never makes a rule.

Or a start of an automation (after step 3):

4. The automation, read from the database, is there and is the owner's own (`readFailed`, `automationGone`), may start from the deck: runnable and not one that runs only at the next sync (`notRunnable`), and has no active run (`alreadyRunning`).
5. The key and the MAC over the stored label and `confirmed_hash` (`keyUnreadable`, `badMAC`), then the nonce, as above.
6. The switch and key id, the age and the lock are checked again.
7. A recipe that asks first needs `confirmed` 1 (`needsConfirm`), except one with a start form: it takes one press, and the form is the confirmation. While an earlier press of the same automation has not finished starting, another one is `alreadyRunning`, unless a start form is open.
8. `QuickRunCenter.startFromDeck`: the quick run, origin `deck`, with the same finish notice. A recipe with a start form opens the form (the app replies `opened`); a form already open comes forward and nothing starts. A start that fails is `startFailed`. The label and the confirmed recipe are checked when the press is accepted. A recipe edited and confirmed again while its form is open runs as it is at **Run**, as with the app's own Run button.

A failed read is `readFailed`. An answer, an approval and a decision have no reply message: the plugin reads the result from the database. An automation press gets `refused` for every refusal (when the message reads as version 4 and its nonce is a lowercase UUID) and `opened` for a start form; a start without a form gets none, and the plugin sees the run.

## Unfinished comments

Sending closes the drawer, so a press is refused while the review has text the owner typed and did not save or send, though the Mac's own **Approve** is not. The chapter margin composer (`SpecReviewChapterDocument`) and the comment fields of the dispute card, the Fix row, the mark comment and the mark controls report it to `OwnerAsksViewModel` by ask id while they hold more than spaces. The text in the classic view's margin composer (`OwnerAskReviewBody`) is kept there by ask, so it still counts for its own ask while the drawer shows another one. A saved comment counts until it is stored; one whose write failed counts until the owner saves it again or cancels it. A discussion's unsent text is counted from the review screen's model, also with its field hidden. A Fix comment still being drafted counts too. The note, saved margin comments and Fix drafts go with the approval.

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

## Which agents are on the first row

For each session that waits for a permission the plugin takes its newest stored ordinary request. A terminal dialog (computer use, `terminal_call_id` set, `session-chat-feed.md`) is never that request, so no **Allow** or **Deny** is drawn for one and an ordinary prompt beside it is still found:

| Newest request | First row |
|---|---|
| `pending` | The agent waits; its screen has **Deny**, and **Allow** only when it may be offered |
| `allowed` or `denied`, with `created_at` at or after `agent_state_at` | Not on the first row: it is already answered |
| None, older than `agent_state_at`, `answered_on_mac` or `expired` | The agent waits; its screen shows only **Open on Mac** |
| The query failed | As the row above; the rest of the deck works as usual, an open request's screen stays, and the failure is logged |

A terminal dialog open for 3 s or more overrides the second row: the agent waits, with **Open on Mac**. On a database from before migration 00268, which has no such column, the same query takes every request as ordinary.

The second row is there because the session's state stays "approval" until the allowed tool ends. **Limit:** if a second prompt without a stored request appears while that tool still runs (a dialog of an MCP server, or an older prompt of a parallel subagent), it is not on the first row. The session's key in the session row stays orange and opens it.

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
| `Allow on Mac` | The key is not read yet; nothing is sent | The keys are live again when the dialog closes, allowed or denied |
| `Sending` | The message is posted | Up to 8 s |
| `Sent` | An option: the ask is answered with this label | 2 s, then the screen beneath |
| `Approved` | **Approve**: the ask is answered with the verdict `approved`, from the deck or elsewhere | 2 s, then the screen beneath |
| `Allowed` (green) / `Denied` (grey) | The request's stored status is `allowed` / `denied`, whoever decided it | 2 s, then the screen beneath |
| `Already closed` | An ask: answered with another label or verdict, a typed reply or Dismiss; withdrawn or superseded. A request: any other status, or the row is gone | 2 s, then the screen beneath |
| `Not sent` | Still open or pending after 8 s, or the post failed (Watchtower not running). A review shows `Look at this review on your Mac.` beside it | 2 s, then the keys are live again. A write that lands meanwhile still shows its result if a read sees it before the state ends |

While the dialog is open, a key pressed in **another** ask or request shows `Allow on Mac` too and is not sent.

A request's screen belongs to one request id. When that request is closed elsewhere, or a newer one of the agent comes, both keys are dark and **Already closed** shows on key 24, or on the pressed key after a press; then the screen beneath returns, and a newer request waits on the first row. A press never goes to the newer request. A request sent earlier from the deck shows its late result. The states of requests and asks are kept apart, so request 5 and ask 5 never mix.

## The automations

A key is a run of one automation that is enabled, not removed, parsed, confirmed as it is now, the owner's own and not one that runs only at the next sync (`automations.js`, `Automation.isDeckStartable`). Its label is the button's label, else the name, else the slug. Order: by workbench name with Personal last, manual and button recipes first, then by name.

| Press | What happens |
|---|---|
| The automation has an active run | Opens the run on the Mac; needs no switch or key |
| The switch is off | **Turn on in Settings** for 2 s, and the app comes forward |
| The key is not read yet | **Allow on Mac**, nothing is sent |
| Watchtower does not run | **Not sent** |
| `confirm: true` and no start form | **Run? Press again** for 5 s; the second press sends `confirmed` 1 |
| Else | Sends `confirmed` 0; a recipe with a start form opens the form on the Mac |

| Then | The key shows |
|---|---|
| Sent, no answer yet | **Sending**, up to 8 s, then **Not sent** |
| The app replies `refused` | **Not sent** |
| The app replies `opened` | **See Mac** for 2 s |
| A queued or running run | A running light |
| A run that waits | **Waits** |
| A run ends | **Done** or **Failed** for 2 s; the end of a dry run shows nothing |

A sent press is forgotten after 10 minutes: a later run or refusal is not counted as its result. A lock forgets every state but **Allow on Mac**. While **Run? Press again** shows, a press on any other key ends it and does its own work.

## A locked or sleeping Mac

- **Locked:** every key shows a part of an animated logo; after 30 minutes of lock they are black. No ask, session or automation is read, no limit and no load is read, and presses are ignored. The deck sees a lock at its next poll or when the helper says so, so a press in between can happen; the app refuses it. When the helper says so while a read asked for at once is still on its way, the plugin also reads the lock alone, so a slow session host or database does not keep names on the keys.
- **Sleeping:** the helper's `sleep` line stops the polling and puts a still logo on every key. It stays until the lock is read after waking. The deck wakes on the Stream Deck's `systemDidWakeUp`, the helper's `wake` line, or a key pressed 2 s or more after the sleep line (that press does nothing else). A sleep that never came ends after a minute of running.
- **The helper** (`watch.jxa`) listens to macOS's lock, unlock, sleep and wake notifications and prints one line each. It holds sleep for 1 s so the logo gets to the keys, exits when the plugin is gone (checked every 3 s), and is started again 60 s after it ends.
- **Its limits:** any program can post the lock notifications, so a line never changes the screen by itself; it only makes the plugin read the lock. Without the helper the deck works on the 2 s poll, and a sleep is not announced. If the lock cannot be read, the keys show **No data** and no limits, except while the animated logo or the black screen is up: that stays.

## Tests

- `make deck-test` (Node 24+; CI job "Deck Plugin"). `UPDATE_SNAPSHOTS=1 make deck-test` rewrites the SVG screens in `streamdeck/testdata/`.
- `make test-swift FILTER='StreamDeck|UnsavedCommentReport|QuickRunCenter'`: messages, key store, receiver, approval, permission requests, automations, the workbench values, the helper script, unfinished comments, switch, delivery.
- `StreamDeckDeliveryTests` is the one test that puts a press on the real notification bus, from `post.jxa` to the stored answer or decision. It is **skipped when `CI` is set**, so it must pass on a Mac with a login session: `make test-swift FILTER=StreamDeckDeliveryTests`, and check that it reports as passed, not skipped. It uses its own notification name, so a running Watchtower never hears it.

Not checked by hand yet: a real press by the owner on a deck against the installed app, of an option, of **Approve**, of **Allow** or **Deny**, or of an automation. The owner chose to wait for the release (ask #3080).

## v1 limits

- Stream Deck XL only; the plugin is not shipped with a release.
- Answers are for Quick asks with 2 or 3 options, approvals for ready reviews. Asks with four options, approval cards, checks and typed replies are not answered from the deck, and it cannot write **Request changes**, a comment or a note; an approval carries those already on the Mac. Inbox cards (#3589) stay open.
- Permission requests: one request at a time, never a rule, no reason for a denial. Only requests Watchtower stores (not Codex sessions, not other dialogs).
- The answered-agent limit and the Bash limit of the settings rule are described above.
- If the owner answers in the terminal, the row stays `pending` until the hook's next check, about 1 s; a press in that second can store a decision, but the terminal's answer has already counted. The Mac card and the phone have the same gap. A dead hook whose row is still `pending` also lets a decision be stored that nobody reads.
- A settings file behind a symlink: the deck offers **Allow**, the app refuses it, and the deck shows **Not sent**.
- Latin and Cyrillic letters that look alone get **Allow**, as on the Mac card.
- The deck cannot know that the owner read the document.
- The deck approves fewer reviews than the Mac's one press: a skipped review, or a plain review with every finding marked, goes to the Mac.
- A comment box closed by a click outside, with text left in it, still counts as unfinished although no field is visible. For the full document's composer the sentence says how to find it.
- An unsent discussion message whose item was dropped counts until the drawer closes, and the sentence may show a raw key instead of a title.
- Saving an unchanged comment counts as unfinished until that write returns. A press already loading the review still refuses, even if the write returns meanwhile.
- The deck does not check field types inside a ledger, open items, a payload or the reviewer's result. For such a broken row it can show **Approve**; the Mac refuses it.
- A press refused at the last check (switch off, too old, locked) may already have saved the owner's typed Fix comments. No answer is written.
- Age, lock and unfinished text are checked up to the hand-over to the app's own answer path, not again inside it, the same as for a click on the Mac.
- macOS asks for the key once after each start of the Stream Deck software.
- Any local process can post the notification, so it can fill the log and cause Keychain reads; it cannot write an answer, an approval or a decision, or start an automation, without the key.
- It does not protect against a malicious program running as the owner: it can change the plugin's files, read its memory or trick the owner into pressing Allow (AGENT-07's stated limit).
- A press accepted in time whose database write itself takes more than 4 s can be saved after the deck says `Not sent`; once `Not sent` is over, the deck does not show that result, and the ask just leaves it. A second press cannot overwrite it.
- The signed message names no workspace. The app keeps the workspace it opened at launch, and the plugin reads the current `active_workspace`. If that is changed outside the running app, a press is refused unless an open ask in the app's workspace has the same ask id and project, and the same question id and label at that index (a Quick ask) or the same document type and title (a ready review); this lasts until Watchtower restarts. A permission decision is refused then unless the app's workspace has, as the newest pending request of the same session id, the same request id, tool name and summary. An automation starts only if the app's workspace has one with the same id, label and confirmed recipe; the run is then in the app's workspace.
- Wide characters without a measured width (arrows, for example) can run off a key; emoji and Chinese, Japanese and Korean letters are handled.
- An automation with a start form is filled in on the Mac. The deck shows no inputs, no run history and no reason for **Not sent**.
- Personal automations have keys only on the picker.

## Still to check after the release

On a real deck, with the installed app:

- A press of an automation: without a form, with **Run? Press again**, and with a start form.
- A plain **Allow** press keeps `streamDeck.keyID`.
- What the real **Always Allow** button writes to the key's access list.
- A full sleep and a lock.
- Elgato's own sleep timer.

## Keychain check

Checked by hand on 2026-12-25, macOS 27.0.1 (26A434), before any product code (Gate G1 of `docs/superpowers/plans/2026-12-25-stream-deck-answers.md`). A small command-line app signed with the app's Developer ID identity added a login keychain item the way the app does; `/usr/bin/security find-generic-password -w` read it, as the plugin does.

| Read by | The owner pressed | Result |
|---|---|---|
| `security` | Allow, five reads in a row | the key each time, exit 0, after 10–18 s |
| `security` | Deny | no key, exit 128 |
| the app that added the item, no dialog allowed | — | the key |
| a second version of that app, same signature (an app update) | — | the key |
| a program with another signature, no dialog allowed | — | refused, `-25293` |

- Allow is good for one read: `security` was still not in the item's access list after three reads, so macOS asks again each time. Always Allow was not tested here; it would let every process that runs `security` read the key, so the app replaces such a key (see [The key's life](#the-keys-life)).
- The access list was read on 2026-12-27 in a throwaway keychain file, with the calls `LoginKeychain.isOpenToOthers` makes and dialogs switched off. A fresh item: encrypt, every program; decrypt, derive, export, MAC and sign, one program; change the list, none. That is not open. The same with `/usr/bin/security` added: two programs on the second entry, so open. What the **Always Allow** button itself writes was not checked.
- The first four Allow reads were meant to include a Deny; the owner reported pressing Allow in them. The dialogs were seen by the owner, not recorded by the check.
