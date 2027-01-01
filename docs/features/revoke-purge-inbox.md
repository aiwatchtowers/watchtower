# Revoked access: what goes from the Inbox's rules and memory

When an account's data is wiped ([revoke-purge.md](revoke-purge.md)), two tables of the Inbox are cleaned too: what the one-time clearing remembered and the owner's rules. Contract: PURGE-02 in [account-purge.md](../inventory/account-purge.md).

## What the clearing remembered (`inbox_fresh_seen`)

The table: [inbox-clearing.md](inbox-clearing.md).

- A Google, Jira or Linear purge deletes the rows of its account (`source` and `account_id`), so a record fetched again after a Re-login is new.
- Mail and calendar accounts are not purge sources: `DeleteEmailAccount`, `DeleteCalendarAccount` (CalDAV and ICS) and `DeleteGoogleAccount` delete theirs in the transaction that deletes the account.
- The row of a calendar that names no account is always `('google', 0)`; only a `caldav:` or `ics:` calendar gives `calendar`, with its own account. It belongs to no Google account and stays.
- An event kept for a recording keeps its row: the Google purge (the step "fresh start records of kept events", after the events' own delete) and `DeleteGoogleAccount` move it to account 0 first.
- Guards: `TestPurge02_FreshSeenGoesWithItsAccount`, `TestPurge02_KeptEventStaysSeen`.

## The owner's rules (`inbox_rules`)

The rules: [inbox-rules.md](inbox-rules.md). The table has no account column, so its lists are edited, never a row deleted by key (`db.PurgeInboxRules(source, id)`, one transaction).

- **Ids** of the account leave `senders` and `channels` by exact prefix: `<id>:` for Slack, `gmail:<id>:` for Google, `imap:<id>:` for a mail account. `1:` never touches `11:`, and Google account 1 is not mail account 1.
- **Mail addresses**, on a Google or mail wipe: one leaves `senders` unless another mail account (`gmail_messages` or `imap_messages`, any account but the wiped one) holds a message from it, in any letter case. The wiped account's own messages are not asked, so the answer is the same before, during and after they are deleted. It is read before the write transaction (`InboxRuleAddressesElsewhere`).
- **A rule one of whose lists became empty is deleted**, because an empty list means "any". A list that was empty already changes nothing; project keys stay.
- **A rule that lost something and is still there** gets a new `label` made in Go from what is left (`inboxRuleLabel`: the kinds or "Messages", then "from" the people, then "in" the channels and project keys; a person by name, an address as it is, an id with no name only counted, never shown).
- **A rule with a list that is not a JSON array of strings** is left as it is and the wipe goes on; such a rule matches nothing.
- **`inbox_setup.revision`** goes up at every wipe of these three sources, also when no rule changed, so a save from a setup screen opened before is refused. When a rule changed, every open item is matched again in the same transaction. `state` and `words` stay. Jira, Linear and any other source change nothing, the revision included.

**When it runs.** `purge.Run` calls it before its first step, and once more after the verify count and before the sign-ins go, on every run. The second pass cleans a rule saved from a screen opened after the first one, when the account's messages are already deleted. On a second run no rule changes.

- It is not one of `PurgeSteps`, because it edits rows, so the verify count has nothing to ask of it. A failure is recorded on the row like a failed chunk (`MaxChunkFailures` in a row end the row) and the next run repeats it; a shutdown is a pause.
- `DeleteGoogleAccount` and `DeleteEmailAccount` do the same in the transaction that deletes the account. `UndoNewGoogleAccount` and `UndoNewEmailAccount`, which take back an account whose sign-in failed right after its row was made, leave the rules alone.
- **Limit.** A purge that pauses on its time budget moves `revision` on again at each run, so a setup screen opened meanwhile has its save refused and must be read again.
- Guards: `TestPurge02_InboxRulesLoseTheAccount`, `TestPurge02_RunCleansTheInboxRulesTwice`, `TestPurge02_InboxRulesFailureFailsTheRun`.
