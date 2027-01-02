# Inbox setup

The owner tells Watchtower in their own words what is important and what is not; Watchtower proposes rules, and the owner confirms them. What the rules then do: [inbox-rules.md](inbox-rules.md). The same screens serve the first setup and **Tune**.

Specs: `docs/superpowers/specs/2026-12-27-quiet-start-design.md` §1.5–1.6, `docs/superpowers/specs/2026-12-30-inbox-setup-mac-design.md`.

## The commands

`internal/inboxsetup` (`Register`, in `commands.RegisterAll`), types in `internal/tower/api/inbox_setup.go`.

- **`inbox.setup.get`** (`Read`): state, words, revision, the one-time clearing, `waiting` (open messages that are not folded), the rules and the guesses. `has_data` is false before anything is synced. Any local caller may read it; the hub gets `unsupported`. Its `ChangeTables` are the setup's own two tables, so a watch on them says nothing about `waiting` or the guesses; a live count is the feed's. Counting runs on the read handle (`BenchmarkSetupGet`).
- **`inbox.setup.save`** (guarded): `rules` replaces the list (an empty one keeps the setup set up and unfolds everything), `skipped` ignores `rules` and touches none. The save and its ledger row are one transaction (`db.SaveInboxSetupTx` inside `Ctx.Write`), so a retry with the same `request_id` gets the first save's answer.

Refusals of a save:

| Case | Answer |
|---|---|
| the hub | `unsupported` |
| any socket caller but the signed Desktop (`Origin.Desktop`, checked before the transaction) | `not_permitted`, so an agent cannot fold people's messages |
| an older revision | `changed` ("The rules changed meanwhile. Look again."); the caller reads again and keeps the owner's words |
| more than 20 rules | `unsupported` ("Up to 20 rules. Remove 1 to go on") |
| an unknown kind, action or origin, an empty value, a key used twice | `unsupported` |

**A rule that cannot be read** comes with `unreadable` and no lists. Sent back by its key it keeps its stored row, only its position follows the list; left out it is deleted. The mark is a hint for the screen: the save looks at what is stored.

## Guesses and candidates

- **Guesses** (`Guesses`): at most one person, channel and project of the last 14 days. A person needs 5 answers of the owner and a channel 3 mentions, each on 2 different local days; a project needs 2 open tickets assigned to the owner and updated in the window.
  - An answer is the owner's first message after somebody's in a direct message or a thread, dated by the answer. It counts once however many messages it answers, so one burst, one thread or one incident gives nothing.
  - What a saved rule names, `top` or `fold`, is left out, and the next largest takes its place. `rule` is what **Important** saves.
- **Names for the draft** (`Candidates`): 50 people from Slack who wrote to the owner; 15 mail addresses, without the owner's own, machine names (`no-reply@…`) and mail the owner only got a copy of; 50 channels, those with mentions first; 30 projects, those with own tickets first.
- Bots, Slackbot, closed accounts, people whose profile is not synced yet (`is_stub`), the owner in every connected account, and accounts turned off or removed are in neither list.
- **Limits:** a direct-message question more than 28 days old (`lead`) is not found, so its answer does not count. Guesses about people read Slack only, since synced mail does not say reliably that the owner answered. The first Slack sync loads a few days only, so guesses may come only with older history.

## The draft: `inbox setup draft --json`

`cmd/inbox_setup_draft.go` over `inboxsetup.MakeDraft` (`draft.go`, `resolve.go`). `{words, important: [{kind, id}]}` on stdin gives `{rules, wishes}`: rules to check, and finished lines saying what is not a rule and why.

One light-tier call (`inbox.setup`), 90 seconds for a cloud provider; a local model's call has its own, longer limits. In the app the 100-second watchdog of `InboxSetupDraftCLI` ends the command with the same line. The command writes nothing to the database (the call itself goes to the usage spool file), opens no transaction and is refused under an agent. It is the owner's gesture, so it needs no background consent. With Slack or mail kept on this Mac only a local model gets it.

- **What is sent:** the words, the names marked Important and the numbered `Candidates`, as one JSON object. No ids. People known only from the Slack roster are never sent.
- **What the model decides:** action, kinds, and for every name its base form, other spellings, the numbers it fits and whether all of that name are meant. Labels are Go's (`db.InboxRuleLabel`).
- **What Go decides** (`Directory`, read before the call): who a name is.
  - Every word of the name, in one of its spellings, must be a whole word of the full or display name; case and accents do not count. A user name, channel or project fits as a whole, and an address only when it stands in the owner's words.
  - The owner's words come first: a channel, project, address or `@name` written in full means only itself. If the owner did not write some word of a person's name (`asWritten`: case forms and both alphabets count) and what they wrote fits somebody else too, there is a line and no rule. A name they did not write at all is only a "may be". A spelling with fewer or more words than the name is not used.
  - Listed people come before the rest of Slack, unless the owner means everybody of that name. One fits → a rule; several → a line naming them; a number nobody's name confirms → "may be …".
  - People with one mail address are one person with several accounts. The address of a Slack profile goes into the rule too, though the label does not count it.
- **Lines, never "any".** A rule keeps the names that were found; with none left there is no rule. A rule that can match nothing is a line (`canMatch`, and `dropDeadFolds` for a fold under a top rule that covers it, held to `inboxrules.Match` by `TestDraft_RuleThatNeverMatches`). If only some of its kinds can never match, the rule stays without them and a line names them. A rule about mail alone keeps only addresses, one about Slack alone only Slack people; a person left with none gets a line.
- **Important:** every mark gives the guess's own rule unless a `top` rule of the draft covers all of it. Without words there is no call.
- **Ending it:** SIGTERM or SIGINT cancels the model call, so ending the command's process group leaves no provider process (`TestInboxSetupDraft_TerminationLeavesNoProviderProcess`, claude and codex). An ACP provider runs in a group of its own, which only the command can end: one deaf to signals is killed after about 2.5 s (`TestInboxSetupDraft_TerminationEndsADeafProvider`), so the app waits 10 s before its SIGKILL (`InboxSetupDraftCLI.terminationGrace`).
- **Failures:** exit 1, empty stdout, and one plain sentence as the last line of stderr, which the app shows: words over 4,000 characters (refused before the call), no answer in time, the provider's own reason, an unreadable answer, words or data that could not be read. The parser's or database's own error stands in a log line above it, never with the owner's words or the AI's answer (`inboxsetup.Reason`, `TestInboxSetupDraft_ReasonsArePlainSentences`).
- **Limits.** Two people named with one shared last name ("Anna and Boris Kravets") and a patronymic in the middle may give a line instead of a rule. If the model invents a last name, or another channel as a spelling, and the words happen to allow it, the rule names somebody the owner did not mean; the label shows the full name or the channel. The draft is not tried on a real local model.

## The setup on the Mac

Nothing is saved before **Looks Right** or **Just show what waits for me** (`testNothingIsSavedBeforeLooksRight`).

- **One model.** `InboxSetupCenter` (`AppState.inboxSetup`, `App/AppState+InboxSetup.swift`) owns one `InboxSetupViewModel` for the first setup and for Tune, so leaving the tab ends neither the words nor the draft. It has a `TowerClient` of its own, bound to the folder of its database: the app's client looks up the active workspace per connection, and the last words of a workspace that was left must not land in the next one. Learned Rules writes through the same one (`rulesTower`).
- **When the tab shows the setup.** Only after `openInboxByItself()` (the menu, a bare `watchtower-nav://inbox` link, **Set Up**, words from a chat) while the feed's state is `new`.
  - Every assignment of `selectedDestination` clears that mark, so any other way in shows the usual Inbox (`testOnlyAPlainOpenShowsTheSetup`). Opening Tune, a pane, a card or a filter clears it too, so a feed that comes late closes nothing (`testALateFeedClosesNothingTheOwnerOpened`).
  - A save refused as `changed` keeps the setup on the screen (`wasRefused`) until a save works or the owner leaves: else the refusal would look like a save.
- **The owner's words** are one row of `chat_queued_drafts`, key `inbox_setup.draft` (`InboxSetupWordsTable`): words and marks as JSON, written half a second after the last change, before a call, and at quit (2 s at most, before the daemon stops).
  - A read that fails is never "no words", and a damaged row goes only by **Start Over**.
  - The row goes after a save that worked, or when the owner empties the field and the marks. What the owner changed since the press stays in it, and so do words too long to send.
- **Saving.** The key of `TowerSending.act` holds a digest of what is sent, since one key reuses its request id. A shown list keeps the revision it was made on, so a change made elsewhere is refused, never overwritten. A new draft keeps the saved rules that came from Important, those that can't be read, and all those the owner has not seen yet.
- **Tune** (`Views/Inbox/Tune/InboxTuneSetupRow.swift`): the row reads `state` and `savedRules`, and Edit puts the same screens in the chat's place. `tuneRequests` opens them for words from a chat (`receiveInboxSetup(words:)`, the **Set Up Inbox** button of [in-app-help.md](in-app-help.md)).
- **Learned Rules:** a trash press saves the state `rules` without that rule at once, also from `skipped`, whose save touches no rules. It is the only way a rule goes on its own.
- **On the iPhone** there is no setup: while the state is `new` the Inbox says "Set up the Inbox on your Mac" below what waits.
