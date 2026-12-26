# Stream Deck

A plugin for an Elgato Stream Deck XL shows what waits for the owner and the state of up to 16 workbench sessions (live, or active in the last 12 h; shell sessions left out), answers Quick asks (press an ask, then one of its options, and the answer is stored and delivered as a click on the card) and approves a finished review of a design, spec, plan or other document (read it on the Mac, press **Approve** on the deck: the same answer as the drawer's **Approve**). Specs: `docs/superpowers/specs/2026-12-25-stream-deck-answers-design.md` (ask #3046) and `docs/superpowers/specs/2026-12-25-stream-deck-reviews-design.md` (ask #3087). Contracts: AGENT-07 (`docs/inventory/agent-actions.md`), PROJ-12 (`docs/inventory/workbench.md`). No schema, Go, hub or phone change.

## Parts

| Part | Where |
|---|---|
| Plugin (Node, no dependencies) | `streamdeck/com.watchtower.deck.sdPlugin/bin/`: `plugin.js` wiring, `data.js` reads and posts, `screen.js`/`draw.js` keys, `answer.js` states of a press (an option or **Approve**), `key.js` Keychain read, `sign.js` the two messages, `post.jxa` notification |
| Key store | `WatchtowerCore/Services/StreamDeckKeyStore.swift` |
| Messages and MAC | `WatchtowerCore/Services/StreamDeckMessage.swift` |
| Receiver | `Sources/Services/StreamDeckAnswerReceiver.swift`, observed by the surviving app instance only |
| Approve | `Sources/ViewModels/WorkbenchesViewModel+DeckApproval.swift` |
| Which reviews are ready | `SpecReviewLoop.readyForDeck` (`WatchtowerCore`) and its SQL twin `REVIEW` in `data.js` |
| Unfinished comments | the view modifier `reportsUnsavedComment` (`UnsavedCommentReport.swift`), `OwnerAsksViewModel.hasUnsavedComment`, `SpecReviewMarkWrites.swift` (comments being written, or whose write failed) |
| Switch | `Sources/Views/Settings/StreamDeckSection.swift` (Settings → General): **Answer asks and approve reviews from the Stream Deck**, one switch for both, off by default |

The plugin is **installed by hand** and is not part of a release: `make deck-plugin` writes `build/Watchtower.streamDeckPlugin`, and opening that file installs it (Stream Deck software 7.1+). `make app` swaps `build/` out, so build the file again after an app build.

The plugin reads through the installed CLI (`db shell`, `usage plans`), the session host's list, `ioreg` (screen lock) and `defaults` (key id), every 2 s (every 500 ms while a result is unknown, that is while **Sending** or **Not sent** is shown; the plan limit every 60 s). It writes nothing: it posts a notification, and only while `/Applications/Watchtower.app` is running.

## The message

Two versions under one name, key, key id, switch and 4 KiB limit. An answer is version 1. A distributed notification `com.watchtower.desktop.deck-answer`, posted with immediate delivery (a background app gets no other kind). Its object is JSON: `{v: 1, key, ask, project, option, nonce, at, mac}`.

- `key` is the key id. `option` is the zero-based index in the **stored** order, not the drawn one (the deck draws the recommended option first). `at` is Unix seconds; `nonce` is new per press.
- `mac` is lowercase hex HMAC-SHA256 under the 32 decoded key bytes, over `watchtower-deck-answer`, `v`, `key`, `ask`, `project`, the question's id, `option`, the option's label, `nonce`, `at`, each as `<UTF-8 byte length>:<bytes>`.
- The question id and the label are signed, not sent: no ask text goes on the bus, and an answer cannot land on another option than the one shown. Both sides trim the label the same way (`data.js` `trim`, the set Swift trims).
- `streamdeck/testdata/answer-mac.json` holds the two time limits and signed examples; the Swift and Node tests both read it.

An approval is version 2: `{v: 2, key, ask, project, verdict: "approved", nonce, at, mac}`.

- `mac` is over `watchtower-deck-review`, `v`, `key`, `ask`, `project`, the document type, the title, `verdict`, `nonce`, `at`, encoded the same way. The document type and the title are the stored values, untrimmed, signed and never sent, so a press counts only for the review the deck showed. The first field differs from an answer's, so a MAC of one kind never verifies for the other. Each round of a review is a new ask, so a press for one round cannot approve the next.
- An app that knows only version 1 refuses version 2 as `unreadable`, and the deck shows **Not sent**. An older plugin never sends version 2 and shows **Open on Mac** for a review.

Both are separate from `NotificationForwarding`, which stays navigation-only.

## The key's life

- **On:** 32 random bytes go to one login keychain item (service `com.watchtower.deck`, account = a new UUID, value = unpadded base64url text), and only then is the key id saved to `UserDefaults` `streamDeck.keyID`. A failed write leaves the switch off.
- **Never rewritten:** a newer build of the app may not change the item, so a new key is a new item under a new id.
- **Off:** the key id is removed first, so every message is refused from then on; then the item is deleted. A failed delete is logged and ignored.
- **App:** reads the item without ever showing a dialog. **Plugin:** runs `/usr/bin/security find-generic-password … -w` on the first press of an option or **Approve**, and macOS asks. That press is not sent. The key stays in memory only, never in a file, a log or a command's arguments; it is dropped when the key id changes or the plugin stops. Either one also ends a `security` still waiting.
- **Allow, not Always Allow:** Always Allow trusts the `security` tool, which any program can run. The remedy is to turn the switch off and on.
- One Keychain read at a time, whatever ask is on the screen.

## Which reviews are ready

An ask is ready when it is open, its kind is `review`, no author loop hides it, its payload reads and has no questions, and:

- `spec` or `plan`: its `spec_reviews` row has `status = 'done'`, `loop = 'owner'`, `loop_end = 'settled'`, `ledger` and `open_items` are readable (empty, or a JSON list of objects), and every `ledger` entry has the verdict `resolved` (an empty ledger passes). A dispute keeps the review off the deck, also after the owner marked it on the Mac;
- any other document type: it has no `spec_reviews` row.

Otherwise the key is **Open on Mac** with one reason: `It has questions to answer.`; `The review has open points.` (a finished loop that did not settle, even with an unreadable `ledger` or `open_items`, or a ledger entry not `resolved`); else `Look at this review on your Mac.` (skipped, failed, queued, running or plain review, no row, unreadable data). Swift and Node test the same cases, `streamdeck/testdata/review-ready.json`. The Mac also refuses a review whose stored reviewer result it cannot read, whose **Approve** would ask to confirm, or whose answer it could not send (a note too long).

## The receiver's order of checks

A refusal writes no answer and logs one line with a reason and the ask id, never ask text (`StreamDeckAnswer: press on ask #<id> refused: <reason>`; `press refused: <reason>` when no id can be read from the message).

Both kinds, in this order:

1. The switch is on (`off`); the message is at most 4 KiB and reads as version 1, or as version 2 with the verdict `approved` (`unreadable`); it names the current key id (`otherKey`).
2. `at` is at most 4 s old and 1 s ahead (`old`); the nonce was not used in the last 30 s (`repeated`).
3. The screen is unlocked (`locked`) and the workspace is open (`notOpenYet`).
4. The ask, read from the database, is open in that project (`askClosed`).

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

A failed read is `readFailed`. There is no reply message: the plugin reads the result from the database.

## Unfinished comments

Sending closes the drawer, so a press is refused while the review has text the owner typed and did not save or send, though the Mac's own **Approve** is not. The chapter margin composer (`SpecReviewChapterDocument`) and the comment fields of the dispute card, the Fix row, the mark comment and the mark controls report it to `OwnerAsksViewModel` by ask id while they hold more than spaces. The text in the classic view's margin composer (`OwnerAskReviewBody`) is kept there by ask, so it still counts for its own ask while the drawer shows another one. A saved comment counts until it is stored; one whose write failed counts until the owner saves it again or cancels it. A discussion's unsent text is counted from the review screen's model, also with its field hidden. A Fix comment still being drafted counts too. The note, saved margin comments and Fix drafts go with the approval.

## The deck

- **Main screen:** what waits for the owner on the first row, sessions below in Watchtower's state colours. Pressing a waiting item shows it on the deck and opens it on the Mac.
- **An ask:** the question on the first row, an option a row with its description beside it, the recommended one first (its description starts with `Best pick.`), `Back` and `On Mac` in the last column.
- **`Open on Mac`** replaces the options for every item the deck does not answer: a Full ask (four options included), a review that is not ready, a check, a question without options, an approval card. **`Turn on in Settings`** replaces them for a Quick ask, or a ready review, while the switch is off. Both open the item on the Mac.
- **A review:** the title on the first row, then one row: **Approve** with `Spec. Read it on your Mac, then press.` (`Design`, `Plan` or `Document` for the other types), or **Open on Mac** with its reason. A review that stops being ready while its screen is open changes to **Open on Mac** at the next read, unless a press is on its way or its result is showing.
- A locked Mac blanks every key at the next poll, not at once (about 2 s, longer while a read is slow); an option or **Approve** pressed in between is refused by the app. While the plugin sees the lock, no ask or session is read (the plan limit read goes on) and presses are ignored.

After a press the pressed key shows the state, and an ask's other options are dimmed and do nothing:

| State | When | Then |
|---|---|---|
| `Allow on Mac` | The key is not read yet; nothing is sent | Options or **Approve** live again when the dialog closes, allowed or denied |
| `Sending` | The message is posted | Up to 8 s |
| `Sent` | An option: the ask is answered with this label | 2 s, then the main screen |
| `Approved` | **Approve**: the ask is answered with the verdict `approved`, from the deck or elsewhere | 2 s, then the main screen |
| `Already closed` | Answered with another label or verdict, a typed reply or Dismiss; withdrawn or superseded | 2 s, then the main screen |
| `Not sent` | Still open after 8 s, or the post failed (Watchtower not running). A review shows `Look at this review on your Mac.` beside it | 2 s, then the options or **Approve** are live again. A write that lands meanwhile still turns into `Sent` or `Approved` if a read sees it before the state ends |

While the dialog is open, an option or **Approve** pressed in **another** ask shows `Allow on Mac` too and is not sent.

## Tests

- `make deck-test` (Node 24+; CI job "Deck Plugin"). `UPDATE_SNAPSHOTS=1 make deck-test` rewrites the SVG screens in `streamdeck/testdata/`.
- `make test-swift FILTER='StreamDeck|UnsavedCommentReport'`: messages, key store, receiver, approval, unfinished comments, switch, delivery.
- `StreamDeckDeliveryTests` is the one test that puts a press on the real notification bus, from `post.jxa` to the stored answer. It is **skipped when `CI` is set**, so it must pass on a Mac with a login session: `make test-swift FILTER=StreamDeckDeliveryTests`, and check that it reports as passed, not skipped. It uses its own notification name, so a running Watchtower never hears it.

Not checked by hand yet: a real press by the owner on a deck against the installed app, of an option or of **Approve**. The owner chose to wait for the release (ask #3080).

## v1 limits

- Stream Deck XL only; the plugin is not shipped with a release.
- Answers are for Quick asks with 2 or 3 options, approvals for ready reviews. Asks with four options, approval cards, checks and typed replies are not answered from the deck, and it cannot write **Request changes**, a comment or a note; an approval carries those already on the Mac. Permission requests (#3588) and Inbox cards (#3589) stay open.
- The deck cannot know that the owner read the document.
- The deck approves fewer reviews than the Mac's one press: a skipped review, or a plain review with every finding marked, goes to the Mac.
- A comment box closed by a click outside, with text left in it, still counts as unfinished although no field is visible. For the full document's composer the sentence says how to find it.
- An unsent discussion message whose item was dropped counts until the drawer closes, and the sentence may show a raw key instead of a title.
- Saving an unchanged comment counts as unfinished until that write returns. A press already loading the review still refuses, even if the write returns meanwhile.
- The deck does not check field types inside a ledger, open items, a payload or the reviewer's result. For such a broken row it can show **Approve**; the Mac refuses it.
- A press refused at the last check (switch off, too old, locked) may already have saved the owner's typed Fix comments. No answer is written.
- Age, lock and unfinished text are checked up to the hand-over to the app's own answer path, not again inside it, the same as for a click on the Mac.
- macOS asks for the key once after each start of the Stream Deck software.
- Any local process can post the notification, so it can fill the log and cause Keychain reads; it cannot write an answer or an approval without the key.
- It does not protect against a malicious program running as the owner: it can change the plugin's files, read its memory or trick the owner into pressing Allow (AGENT-07's stated limit).
- A press accepted in time whose database write itself takes more than 4 s can be saved after the deck says `Not sent`; once `Not sent` is over, the deck does not show that result, and the ask just leaves it. A second press cannot overwrite it.
- The signed message names no workspace. The app keeps the workspace it opened at launch, and the plugin reads the current `active_workspace`. If that is changed outside the running app, a press is refused unless an open ask in the app's workspace has the same ask id and project, and the same question id and label at that index (a Quick ask) or the same document type and title (a ready review); this lasts until Watchtower restarts.
- Wide characters without a measured width (Chinese, Japanese, arrows) can run off a key; emoji are handled.

## Keychain check

Checked by hand on 2026-12-25, macOS 27.0.1 (26A434), before any product code (Gate G1 of `docs/superpowers/plans/2026-12-25-stream-deck-answers.md`). A small command-line app signed with the app's Developer ID identity added a login keychain item the way the app does; `/usr/bin/security find-generic-password -w` read it, as the plugin does.

| Read by | The owner pressed | Result |
|---|---|---|
| `security` | Allow, five reads in a row | the key each time, exit 0, after 10–18 s |
| `security` | Deny | no key, exit 128 |
| the app that added the item, no dialog allowed | — | the key |
| a second version of that app, same signature (an app update) | — | the key |
| a program with another signature, no dialog allowed | — | refused, `-25293` |

- Allow is good for one read: `security` was still not in the item's access list after three reads, so macOS asks again each time. Always Allow was not tested; it would let every process that runs `security` read the key.
- The first four Allow reads were meant to include a Deny; the owner reported pressing Allow in them. The dialogs were seen by the owner, not recorded by the check.
