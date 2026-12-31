# Privacy

Watchtower has no account, no cloud service and no analytics of its own. Three things leave your Mac: requests to the sources you connect (never to the pages their links point to), the text sent to your AI provider, and, only if you turn it on, encrypted data for your iPhone through your own iCloud. If you link an [always-on host](../start/always-on-host.md), your workspace also goes to that machine, end-to-end encrypted on the way. This page answers each in turn.

## What stays on your Mac

- **All synced data and AI results.** The database lives in `~/.local/share/watchtower/<workspace>/watchtower.db`, encrypted ([below](#your-database-is-locked-to-this-mac)), next to Memory's notes and the search index. Meeting recordings are in `~/Library/Application Support/Watchtower/recordings`.
- **Sign-ins.** Your sign-ins to Slack, Google, Jira, Linear and mail, Atlassian API tokens, calendar passwords and Quick Connection secrets are sealed inside the database, with its key. AI provider keys and chat connectors stay files, readable only by your user. So do [company setups](../start/company-setup.md) (folder `company/`), which hold your company's app ids and the Google and Atlassian app secrets but no one's sign-in.
- **Meeting transcription.** Audio is captured and transcribed on the Mac. The speech models are downloaded once, on first use, then run locally. Recording audio is deleted after 30 days (**Settings → Meetings → Delete audio after N days**); transcript text is kept.
- **Knowledge search.** The index is local; only its image descriptions use AI (below).
- **Mechanical features.** Attention detection and Subscription plan limits make no AI calls.

Removing an account deletes its sign-in. **Delete an account's data when its access ends** (**Settings → System**, under **Privacy**) is off by default. Turned on, a revoked account's synced data is deleted after a notice (72 hours unless your organization sets another), and so is a removed Slack workspace's. Turned off, synced data stays on this Mac until you delete it with **Reset All Data…**. Either way, briefings, recaps, ideas, memory, chats and meeting transcripts are kept: they mix several sources. See [Revoked access deletes an account's data](revoked-access.md).

In **Settings → System**, **Reset & Regenerate…** deletes the AI-generated data (raw Slack data, config and profile stay) and **Reset All Data…** removes the config, the database folder, preferences and caches, then quits.

Reset All Data leaves your meeting recordings in `~/Library/Application Support/Watchtower/recordings`, an older version's iPhone-sync folder next to them (`MobileHub`, with any `set-aside-<time>` folder in it) and anything already in iCloud. The Mac's iPhone-sync keys go with the database folder. If an older version's keys were not handed over yet, they stay in your Keychain under `com.watchtower` until the hand-over finishes; Reset All Data does not remove them. The key of the deleted database stays in your Keychain too; it opens nothing but copies of that database. Delete the recordings by hand. To clear iPhone data, turn off **Mobile sync** and remove the phone before you reset.

## Your database is locked to this Mac
<!-- learn
id: privacy-database-encrypted
title: Your database is locked to this Mac
text: Watchtower's database is encrypted with a key that stays in this Mac's Keychain, so a copied folder shows nothing.
area: setup
level: next
kind: feature
since: 0.35.0
-->

Your database is encrypted, `watchtower.db` and `agentlog.db` alike: a new one from the start, one from an earlier version once, at the first launch after the update ([below](#your-existing-database-is-encrypted-once)). The key lives in this Mac's Keychain, wrapped by the Mac's Secure Enclave: it never leaves the Mac, is not in iCloud, and Watchtower keeps no copy. **Settings → System → Database** says **Encrypted · the key stays on this Mac**.

- **What a copy shows.** A copy of the folder on a USB stick, in a synced folder, in a support bundle or made by an agent is ciphertext; `sqlite3` cannot open it either. To look inside on this Mac, use `watchtower db shell` ([Command line](../reference/cli.md#database-and-its-key)).
- **What it does not cover.** Until that first launch, a database from an earlier version and its sign-in files stay unencrypted. If the step was skipped or failed (**Not encrypted yet.**), only the sign-ins are sealed. A sign-in file that could not be moved stays until a later try succeeds. Files beside the database, such as logs, recordings and Memory's notes, are as [below](#what-watchtower-keeps-outside-its-database), and copies made earlier, such as backups or folders you copied, keep what they held.
- **Getting it back.** The only way to open the database on another Mac is a **recovery phrase**, and only if you made one. There is no escrow, no iCloud copy and no key file Watchtower writes on its own. A copy of the folder **with** the phrase is readable, so keep the phrase like a password. Without one, a lost key (a new Mac, an erased macOS, a deleted Keychain item) means starting fresh and signing in to each account again: see [Watchtower can't unlock its database](../troubleshooting/database-cannot-be-unlocked.md).

### Your existing database is encrypted once
<!-- learn
id: privacy-existing-database-encrypted
title: Your existing database gets encrypted
text: After the update Watchtower encrypts your database once at launch; then delete the unencrypted backups it lists.
area: setup
level: next
kind: feature
since: 0.35.0
-->

The first time the app opens after this update, it encrypts a database an earlier version made. The splash says **Encrypting your database — <size>, <m:ss>** and **This happens once, after this update.** Watchtower writes an encrypted copy, checks it, and swaps it in; the unencrypted file is made unreadable and deleted only after the copy opens with its key.

**Skip for now** appears after 15 seconds: Watchtower opens unencrypted and tries again at the next launch. Once the database is encrypted, older versions of Watchtower can't read it. Going back to an older version also means signing in to each account again.

When it is done, a notice at the top of the window says **Your database is now encrypted, and its key stays on this Mac. Before you replace this Mac, prepare to move to the new one.** **Prepare to move to a new Mac…** opens the recovery phrase sheet ([Move Watchtower to a new Mac](#move-watchtower-to-a-new-mac)). The notice comes back at each launch until you choose it or close it with ✕.

- **Plaintext backups.** Older unencrypted copies of the database in its folder, such as a `watchtower.db.bak-…` you made, stay readable. The notice lists them (**Older unencrypted copies of your database are still in its folder: …**) and offers **Delete N plaintext backups (<size>)…**, which asks first (**Cancel** is the default) and deletes them from this Mac for good. In a terminal: `watchtower db plaintext-copies` lists them, `watchtower db plaintext-copies --delete <name>` deletes one.
- **History is not scrubbed.** Time Machine backups made earlier, APFS local snapshots, freed disk blocks and copies of the folder you made keep the unencrypted data they held. To delete Time Machine's copies, see [Watchtower stays out of Time Machine](#watchtower-stays-out-of-time-machine).
- **When it can't finish**, the app opens unencrypted and a notice says why: not enough free disk space (**… it needs <N> free, <M> available.**), **Some Claude Code sessions started before this update keep the database open; restart them to finish encryption.**, a disk that **can't swap files safely**, or a failure, which it tries again at the next launch (after 3 failed attempts, after the next update).
- **On a Mac without the app**, run `watchtower db encrypt` once yourself. On a Linux host the background sync does it at its next start. See [Headless host](../features/headless-host.md#encrypt-an-older-database).

### The recovery phrase card on Home
<!-- learn: none -->

Right after onboarding on a new install, a card at the top of Home says **Your Watchtower data is locked to this Mac. Create a recovery phrase so you can move it to a new Mac.** **Create Recovery Phrase…** opens **Settings → System → Database** with the phrase sheet open; **Not Now** hides it for good. It never shows once a recovery phrase exists, after an unlock with one, or on an install from before encryption; only a new key after Start fresh brings it back once.

### Move Watchtower to a new Mac
<!-- learn
id: privacy-move-to-new-mac
title: Move Watchtower to a new Mac
text: Make a recovery phrase on the old Mac, move with Migration Assistant, then enter the phrase on the new one.
area: setup
level: next
kind: tip
since: 0.35.0
-->
<!-- learn
id: privacy-save-recovery-file
title: Save the database recovery file
text: In **Settings → System → Database**, **Save Recovery File…** keeps the file your new Mac needs with the phrase.
area: setup
level: next
kind: feature
since: 0.35.2
-->

Migration Assistant carries your Watchtower data, sign-ins included; the recovery phrase carries the key. Before you move, let the encryption finish: **Settings → System → Database** says **Encrypted · the key stays on this Mac**. An unencrypted database has no recovery phrase, and its sign-ins don't open on the new Mac.

1. On the old Mac, open **Settings → System → Database**, choose **Prepare to move to a new Mac…**, then **Create Recovery Phrase**. Write the phrase down or save it in your password manager: Watchtower shows it once. **Copy** marks it private on the clipboard and clears it after two minutes if it is still there.
2. Move with Migration Assistant, Mac to Mac. It carries the recovery file too. If you copy the Watchtower folder another way and the new Mac says it has no recovery file, choose **Save Recovery File…** on the old Mac and **Choose recovery file…** on the new one. Keep the file apart from the phrase. Not from a Time Machine backup: it holds no Watchtower data.
3. Open Watchtower on the new Mac. It says **Watchtower can't unlock its database on this Mac.** Choose **Enter recovery phrase…**, type the phrase, press **Unlock**, then **Continue**. Your accounts keep working; nothing syncs again.
4. Pair your iPhone again in **Settings → Mobile**.
5. Back in **Settings → System → Database**, make a new phrase (**Prepare to move to a new Mac…** → **Replace Recovery Phrase**) or choose **Forget Recovery Phrase…**. The old phrase still opens copies of the folder made before.

## Watchtower stays out of Time Machine
<!-- learn
id: privacy-time-machine
title: Your data stays out of Time Machine
text: Time Machine skips Watchtower's data folders; backups made earlier still hold them, so delete those copies.
area: setup
level: next
kind: tip
since: 0.25.0
-->

Time Machine skips two folders: `~/.local/share/watchtower` (the database, Memory, logs, sign-ins) and `~/Library/Application Support/Watchtower` (recordings, iPhone sync). The app marks them again at every launch and daemon start. `~/.config/watchtower` is still backed up: mostly settings, though an old config may still hold a Slack token.

Backups made earlier still hold the two folders. To delete those copies:

1. In Finder, press **⌘⇧G** and go to the folder's parent (or press **⌘⇧.** to show hidden folders).
2. Open Time Machine, Control-click the folder and choose **Delete All Backups of "…"**.

An APFS backup disk (the default since macOS 11) has no such item and deletes only whole backups. Find them with `tmutil destinationinfo` and `tmutil listbackups`, then run `sudo tmutil delete -d <disk> -t <timestamp>` (Terminal needs Full Disk Access), or erase the disk and back up again.

If a folder sits on a disk that cannot hold the flag (exFAT, a network share), Time Machine still backs it up; `watchtower logs` shows a `backup exclusion:` line.

Other backup tools may ignore Time Machine's flag: exclude the two folders there by hand.

## What Watchtower keeps outside its database

Most of what Watchtower knows lives in the database; a few things are files beside it.

- **Logs** name channels, people and meetings by id and record counts and errors, never message text, titles or AI answers. Log files from an earlier version may hold text until they rotate out.
- **AI calls leave no session files.** Watchtower's own Claude, Codex, Copilot and Antigravity calls write nothing to the agent's history folder; a chat picks up again from its saved messages. Antigravity works in a temporary folder of Watchtower's, which holds the prompts and answers while it exists: until the call ends, or for a chat until Watchtower lets its process go. If that process dies by itself, the folder stays until your next message there or until the chat closes. One left after Watchtower stops or a removal fails goes at the next Antigravity call. OpenCode saves every conversation in its own database; Watchtower asks it to delete ours when the call or the chat ends. The text can still stay in OpenCode's database files until OpenCode writes over it, and a call is not deleted when OpenCode or Watchtower stops before it ends. Workbench sessions are the agent's own and keep their history.
- **Still files:** meeting recordings, chat attachments, target images, Memory's notes, AI provider keys and chat connectors, readable only by your user. FileVault protects them at rest; when it is off, Settings → Privacy and Connections → Slack say so and open its settings.
- **What you paste into a session's Workchat** is deleted when that session ends.

## What goes to your AI provider

Every AI feature sends the relevant text to the provider you chose in [AI providers, models and cost](ai-providers-and-cost.md), and it arrives under the terms of your own Claude, Codex, GitHub Copilot, Google (Antigravity) or other account. With OpenCode it goes to the provider you signed in to in OpenCode, or to one you [defined in your `opencode.json`](ai-providers-and-cost.md#use-a-provider-from-your-opencodejson); Watchtower copies such a definition without its key. Watchtower does not control that provider's retention.

- **Digests, tracks, people and rollups:** message text of the channels that are not muted for AI.
- **Mail and Jira digests:** the text of new mail and changed issues and comments.
- **Briefing, day plan, Catch Up:** your calendar, targets, digests and attention items.
- **Inbox setup:** your words, and the names of the people (with mail addresses), channels and projects you deal with, when you press **Set Up Inbox**.
- **Meeting recaps and the meeting chat:** the transcript, unless the recording is [private](../features/meeting-recording-private-and-export.md).
- **Chats:** your question plus whatever the assistant reads to answer it, such as messages, mail, tickets or memory notes. It reads them through Watchtower's local tools, and what a tool returns is sent to the provider. With [Live Slack](sources-and-accounts.md#live-slack-through-your-claude-or-chatgpt-account) on, the assistant can also read Slack through your Claude or ChatGPT account's own Slack connector; what it reads that way stays in that chat and is not kept anywhere else.
- **Asking with ⌘/ or ?:** the same as Chats, plus a short note on the tab you are on, its empty-state status line and the selected item's title. The note is sent with that message only and is not stored.
- **Automations:** a confirmed automation sends data to the provider on its own schedule whenever its recipe calls `llm()` or `agent()`.
- **Knowledge search:** new images (strong model). Links are never opened, so no page behind a link is sent. See [Images](../features/search-and-knowledge.md#images).
- **Agent coach:** the numbers from a workbench's **Analytics**, your Watchtower prompts, skills, instruction files and allow rules, your spec and code review findings and comments, and the lines you sent to agents and chats.
- **Tuning session:** a workbench session, so the **Workbench sessions** entry below covers it.
- **Workbench sessions:** run by Claude Code, Codex, OpenCode, Antigravity or GitHub Copilot in your folder, so they go to that agent's provider. Anything that agent reads or writes is its provider's concern.

To keep the raw text of Slack, mail or meetings away from Claude and Codex, tick them in **On This Mac Only** ([below](#keep-raw-text-on-this-mac)).

With **Ollama / Local** as the provider and a server on your own machine, the text stays on it, unless the model you chose is one that Ollama runs in the cloud. Point it at a remote server and the text goes there.

**Mute for AI** in Statistics keeps a channel out of digests, tracks and the briefing. It does not stop the chat, Catch Up or Memory from reading it. To stop a kind of data going to the provider, switch the feature off in **Settings → Features**; an off feature sends nothing.

Slack is read-only. The assistant sends or edits something only after you approve it, unless you gave a confirmed automation an automatic grant for that action. A Quick Connection (an outside tool server you add) receives what the assistant sends it when you use it in chat, and what a confirmed automation sends it through `mcp()` on its schedule.

Other network traffic: calls to each source's own service (Watchtower never opens a link found in your messages or pages), a version check against GitHub every 6 hours, a read of your Claude plan limits from Anthropic using Claude Code's sign-in, and a read of your Codex limits through the Codex tool's own sign-in.

## Keep raw text on this Mac
<!-- learn: none -->

In **Settings → System → AI → On This Mac Only** you can tick **Slack**, **Email** and **Meetings**. AI work that reads the raw messages, mail or transcripts of a ticked source then runs on a model on this Mac, or waits until that model can run. It goes to Claude or Codex only if you choose that for the times when the model is missing: [When the local model is unavailable](ai-providers-and-cost.md#when-the-local-model-is-unavailable). Your company can lock that choice on **Wait**. How to set it up: [AI providers, models and cost](ai-providers-and-cost.md#keep-slack-mail-or-meetings-on-this-mac).

Chats, workbench agents and automation agents stay on Claude or Codex, so they stop getting the raw text of ticked sources. They still read summaries, digests, tracks, ideas and recaps. Live Slack is off while Slack is ticked, and so are the claude.ai tools for Slack or for mail; Microsoft 365 goes off as a whole, its calendar and files too.

### Ollama's own cache
<!-- learn: none -->

Ollama may keep working data from the texts it processes in a cache on this Mac, in the folder `~/Library/Caches/ollama`. By its own rules it drops what was not used for 24 hours, but only while Ollama runs, and uses up to 10% of the disk. In our test one text of about 4,600 tokens, a few pages, took about 350 MB.

To turn the cache off for the Ollama app:

1. In Terminal, run `launchctl setenv OLLAMA_KV_CACHE_DISK_SIZE 0`.
2. Quit Ollama and open it again.

After you restart the Mac, do both steps again: we have not tested whether the setting survives a restart.

If you start Ollama yourself with `ollama serve`, set `OLLAMA_KV_CACHE_DISK_SIZE=0` for that command.

From then on Ollama writes no new cache files. Do not count on it to remove the files that are already there: in our test they stayed. To remove them, quit Ollama first, then delete the folder `~/Library/Caches/ollama`. Your models are in another folder, `~/.ollama/models`.

### What this does not protect
<!-- learn: none -->

The switch covers raw text from the moment you tick a source. Text can still leave this Mac in these ways:

- **What is already made.** Summaries, digests, tracks, ideas and recaps may quote a message. A target made from a message keeps its text. Titles of meetings stay visible.
- **Who wrote to you.** The name or address of a mail's sender stays visible to assistants and agents. The subject and the text do not.
- **What was already sent.** Old chats and sessions keep what they read before. A chat answer, an AI call or an agent session that is running when you tick a source finishes as it started. A session that got its first prompt before you ticked the source, but could not start then, still gets that prompt when it starts.
- **What you allowed for the times without a local model.** With **Send to Claude or Codex** chosen, raw text of ticked sources goes there while the local model is missing. What was sent can't be taken back. Watchtower keeps a list of these calls for 30 days, without the text: **Show** in the same section, or `watchtower ai local sent`.
- **What you give yourself.** Text you type or paste, notes you ask Watchtower to remember, your comments on artifacts, and what you hand over with a button, such as starting an agent on a task. Your own sent messages can still be used to learn your writing style.
- **Quick Connections and connectors.** A Quick Connection gets what an assistant or an automation sends it; a local model can send it raw text too. Meeting-notes tools on claude.ai are not switched off.
- **Automations.** What a recipe sends with `mcp()` or `shell()` goes where the recipe says. Text it saved or put on a card before you ticked the source stays there. What a recipe itself writes into an idea, a track, a task, a reminder or a question to you can be read by assistants later, also when the recipe copied a message word for word. Numbers, dates and yes/no values a recipe keeps between runs can reach an agent it starts.
- **Hints from search.** An assistant that finds an idea or a recording by a word learns that the word is in it.
- **An agent that works around the rules.** An agent in a terminal runs with your rights. Watchtower's commands refuse it raw text, but they do not stop one that sets out to get it, for example by opening the database itself.
- **An always-on host.** Raw Slack messages and mail are still copied to an [always-on host](../start/always-on-host.md) you linked, ticked or not; transcripts never are. "On this Mac" then means "on your own computers": the host follows the ticks you set on the Mac and never sends that text to Claude or Codex, also if you allowed it on the Mac. Two gaps: a host with an older Watchtower ignores the ticks, so update it first; and a tick you set while the Mac is offline, or just before it sleeps, reaches the host only when the Mac is back. To keep the text on the Mac alone, remove the host.
- **Other sources.** Jira, Linear, Confluence and calendars have no checkbox.

When you untick a source, its waiting work goes to Claude or Codex; the app asks first.

## What goes to iCloud
<!-- learn
id: privacy-iphone-encrypted
title: iPhone sync is end-to-end encrypted
text: **Mobile sync** goes through your own iCloud, sealed with keys only your Mac and paired phones hold.
area: iphone
level: next
kind: feature
since: 0.24.0
-->

Nothing, unless you turn on **Mobile sync** in **Settings → Mobile**. It is off by default.

When it is on, your Mac publishes a trimmed view of its data to your own iCloud (CloudKit) for your iPhone app: Workbench boards with their targets and comments, sessions and their reports, asks, a session's chat (only while the phone has it open), calendar events, meeting transcripts and recaps, the status of phone recordings (never tokens), and your Mac's CPU, memory and disk numbers (only with [Show this Mac's load](../features/mac-load.md) on, refreshed while the phone shows them). The phone sends back actions and recordings.

It is end-to-end encrypted.

Records are sealed with keys held only by your Mac and your paired phones, so iCloud holds ciphertext. A few payload-free alert signals are the exception. Relay is the paid alternative to iCloud: it carries the same sealed records in under a second. Over Relay, a work alert reaches the phone as a push that carries only an encrypted envelope: the relay and Apple's push service see the word **Watchtower**, never the alert's title or text. The Mac keeps its keys in a file readable only by your user, `~/.local/share/watchtower/.hub/identity.key`. An older version kept them in the Keychain; the update moves them into that file and then deletes the Keychain items.

**Diagnostics** in **Settings → Mobile** shows how long the Mac took to apply phone actions. Those timings hold no content, are kept for 7 days on the Mac and never leave it.

A phone pairs only after you confirm it on the Mac with a four-digit code. An iPhone on another Apple ID joins through shares your Mac creates. **Unlink** or **Forget** on the phone (**Apps → Towers**) deletes its data from the phone. Removing the phone on the Mac freezes it there: what it already synced stays readable until you tap **Forget**. Turning off **Mobile sync** deletes the records your Mac published and unlinks every phone; after you turn it back on, link each phone again. If the delete fails, **Settings → Mobile** says so and the Mac tries again while sync stays off. To unlink one phone only, remove it.

## How much an assistant can read in one session
<!-- learn
id: privacy-read-limit
title: Start fresh after the read limit
text: An assistant reads at most 300 times or 5,000 rows per session; past that, start a new chat or session.
area: assistant
level: power
kind: tip
since: 0.25.0
-->
<!-- learn
id: privacy-audit-log
title: Audit what assistants read
text: Every read leaves one content-free line in the Mac's system log, under `com.watchtower.audit`.
area: setup
level: power
kind: feature
since: 0.25.0
-->

An assistant can read your synced data at most 300 times, or 5,000 rows, in one session. One read returns at most 256 KB, and a list at most 200 rows. The limit holds for the main chat, workbench agents, automation runs and any app connected to `watchtower mcp`. Past it the read is refused with **this session's read limit is reached (300 calls / 5000 rows); the owner can start a new session**; a new chat, session or run starts a fresh count. A chat built into a screen counts per message, and each `watchtower tools call` on its own. Your own board, asks and skills do not count.

Every such read leaves one line in the Mac's system log: the tool, the session and the row count, never the text. Your company's security tools can collect it; to look yourself, run `log show --last 1h --predicate 'subsystem == "com.watchtower.audit"'`. The system keeps it a few days, and Watchtower sends it nowhere. A `watchtower` command an agent runs in a workbench terminal or an automation that prints your data (`digest`, `inbox`, `kb search`, …) leaves a line too, without a limit.

## When something is deleted at the source
<!-- learn
id: privacy-source-deletions
title: Deleted at the source, gone here
text: Delete a Slack message, mail or Jira comment at its source and Watchtower removes it too, search included.
area: setup
level: next
kind: feature
since: 0.24.0
-->

A message, mail, comment or Jira issue you delete at its source disappears from Watchtower too, and from search.

- **Slack:** a message deleted today disappears within a sync cycle or two (the newest two hours are not checked yet). Older days are checked one stored day per sync cycle, so a deletion in an older message can take longer to show. If Slack still returns the message later, it comes back.
- **Gmail:** mail you delete or trash disappears within a day. Archived mail stays.
- **IMAP:** mail you delete or move out of the synced folder disappears on the next sync.
- **Jira:** a deleted comment disappears the next time that issue is synced. A deleted issue, or one moved to a project you do not sync, disappears within about a day. If you lose access to a single issue, it disappears too; if you lose access to a whole project, its issues stay.

Inbox items made from a deleted message or mail stay, with their text removed. If you leave a Slack channel or lose access to it, its messages stay in Watchtower: only a deletion counts. Summaries, memory notes, ideas and briefings already written from the text are kept as they are. A safety check skips a deletion when the source returns an empty or suspiciously short list, so nothing vanishes because of a bad response.

## When someone closes their Atlassian account
<!-- learn: none -->

Every 7 days Watchtower asks Atlassian which of the people it stored from a connected Jira site have closed their account (a site that needs a Re-login, or that your organization stops, waits until it syncs again) (a site connected with an API token looks their profiles up instead). For each closed account it erases what it got from Atlassian about that person: their Jira and Confluence user entries with name, email and Slack match, and their name on issues and comments, which then show no name. Search documents built from those issues and pages are rebuilt.

Memory is not touched: it keys people by Slack, not Atlassian. Text the AI already wrote, such as digests, briefings, chats and inbox card text, is not rewritten; it ages out under its own retention. If Atlassian cannot answer, nothing is erased and Watchtower asks again next time.

## When your company manages the Mac

A company's configuration profile can restrict sources, iPhone sync, Quick Connections, AI providers, claude.ai tools, Atlassian API tokens and own Google projects, and can set your company's apps. Such controls show **Managed by your organization**; nothing is deleted because of a rule. See [Managed by your organization](managed-by-your-organization.md).

## On a Linux host or a Mac without the app
<!-- learn: none -->

A [headless host](../features/headless-host.md) keeps the same promise: everything it sends your phone is end-to-end encrypted, and the relay carries only ciphertext. Its key is a file in `~/.local/share/watchtower/.hub`, readable only by your user, as on the Mac: keep the box's disk and your account to yourself. A few things differ from the Mac app.

- **No audit line in a system log on Linux.** There the content-free read line described above is not written. The read limits still hold.
- **The database key is a file on Linux.** The database is encrypted, but its key, `dbkey.dev`, lies beside it, so a copied folder is readable: keep the box's disk to yourself. The background sync [encrypts a database from an earlier version](../features/headless-host.md#encrypt-an-older-database) at its next start. To back up, [stop every writer](../troubleshooting/database-cannot-be-unlocked.md#stop-every-writer) and copy the whole workspace folder: it holds `dbkey.dev`, `dbkey.json` and the database's `-wal` file.
- **No organization policy on Linux.** A configuration profile exists only on macOS, so nothing is managed on a Linux host.
- **The service holds no secret.** Its logs carry ids, counts and errors, as Watchtower's logs do on the Mac.
- **An always-on host holds a copy of your workspace.** An [always-on host](../start/always-on-host.md) keeps its own sign-ins; no token is copied from the Mac. On Linux the database key is a file beside the database, so keep the machine somewhere you trust, or encrypt its disk. Removing it erases its keys and sign-ins, not the data it synced.

## Related

- [Sources and accounts](sources-and-accounts.md)
- [Revoked access deletes an account's data](revoked-access.md)
- [Features: iPhone](../features/iphone.md)
- [Meeting recording](../features/meeting-recording.md)

For developers: [docs/features/mobile-companion.md](../../features/mobile-companion.md)
