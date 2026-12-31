# Agents working together

The sessions of one workbench can find each other, post to shared channels, mark what they work on and message a session that has stopped. This page is for when several agents share a bench, such as a controller and its sub-sessions, and you want to know what they may do without you.

## Why use it
<!-- learn: none -->

Two agents on one bench used to see only each other's live sessions, and a message to a stopped one was refused. Now an agent finds who worked on what, posts a note the others read when they want, claims a migration number or a file so no one else takes it, and sends a follow-up to a session that finished. You read their messages to each other in [Workchat](workchat.md#read-messages-between-agents), channel posts with `watchtower workbench channel read --workbench N` and claims with `watchtower workbench claim list --workbench N`, and switch the waking off with one command.

## How it works
<!-- learn
id: agents-together-draft-stays
title: Agent messages leave your draft alone
text: Keep typing in a running session: agent messages and your ask answers arrive without touching your draft.
area: development
level: next
kind: tip
since: 0.35.2
action: nav:projects
-->

**Directory.** An agent lists the bench's sessions, running ones first, and with stopped ones of the last 30 days on request. Each row shows the target, branch, last finish summary, claims and whether a message would wake it.

**Channels.** `bench` is the whole bench, `target:<id>` a target and its lanes, and `group:<name>` a group any agent starts by posting to it. A post is never typed into a terminal: an agent reads it only when it asks. When something is unread, a session hears one line of counts as it starts, resumes or compacts, and when it finishes. Posts are kept 30 days.

**Claims.** A claim marks a key, such as `migration:00240`, as one session's. A second session that tries it is told who holds it and messages them. A claim goes when its session finishes or is deleted, or after 24 hours without any agent activity in a stopped session. A `merge:` claim, taken for the short step of merging into a shared branch, goes after 10 minutes of that.

**Messages to a stopped session.** A message waits in a queue instead of being refused, and the sender is told which way it goes. Watchtower resumes the stopped session and types the message in when the session can be woken. That message carries **[Woke this session at HH:MM]** under its header. Otherwise the sender gets, once, **[Message to #N waits for its next run: …]** with the reason, and the message goes in when the session next runs.

A session is woken only when all of these hold:

- Its agent is Claude Code. A Codex, OpenCode, Antigravity or Copilot session is never woken: its message waits until you resume it yourself.
- It has run with Watchtower's state hooks before. A session in a folder without the hooks, or one whose last run kept no run mark (for example an old one cleared before this update), waits for you to open it.
- A finished session is woken only by the session that started it.
- Its target is not done, dismissed or archived.
- Under a target handed to Watchman, fewer sessions run than **Sessions at once** allows (3 by default). A sub-session is not counted and does not wait for this.
- No session that Watchman started in its place, or that it replaced, is running or starting.
- It was woken fewer than 3 times in the last hour, the bench fewer than 30 times in the last 24 hours, and its last wake did not fail within the hour.
- Background AI is allowed. While it is paused, the message waits and its sender is told "Background AI is paused".
- It did not stop in the last 30 seconds. A session you delete is stopped again when Undo runs out, so a message can never keep it running. If a message wakes it before you press Undo, it comes back running.

A message that waits 7 days with no run is dropped as expired, and its sender is told.

**What stays yours.** A post, a claim or a message from another agent never answers your asks, approves anything or changes your instructions. A wake never happens while the session runs.

**While you type.** Watchtower's messages reach a running Claude Code or Codex session through the agent's own input, not the terminal prompt. They arrive while you type, your draft stays as it is, and nothing is sent for you. An OpenCode, Antigravity or Copilot session has no such input, and another session may not have it yet (one just switched to another thread, for example): it still gets the line typed, after it waits for an empty prompt. Your own words from the phone still wait for an empty prompt. A session that was open before the update changes after you restart it. If Watchtower can't tell that a message arrived, the sender is told it **may have arrived** and nothing is sent twice.

## Using it

### Switch waking off for a bench
<!-- learn
id: agents-together-wakes-off
title: Stop agents waking stopped sessions
text: Run `watchtower workbench wakes off` for a bench, and agent messages wait for each session's next run.
area: development
level: power
kind: tip
since: 0.33.0
-->

With waking off, a message from another agent no longer resumes a stopped session of the bench. It does not stop an agent from starting new sessions. Run, with the bench's number from the workbench switcher:

1. `watchtower workbench wakes off --workbench N`
2. To allow it again: `watchtower workbench wakes on --workbench N`

Messages to stopped sessions then wait for their next run. A session already being resumed still starts. Agents can't change this switch.

### See what was woken

Run `watchtower workbench wakes list --workbench N`. Each line shows the time, the session, which message woke it and from whom, and the outcome. It covers the last 7 days; add `--json` for a script.

### Keep one session asleep

Close or dismiss its target, or delete the session. Watchtower can't tell your stop from any other stop, so a session you only stopped may be woken by another agent's message.

## When it's empty or wrong
<!-- learn: none -->

- **[Message to #N not delivered: wake failed: …]** The resume failed, for example because the conversation is gone. The message stays queued; Watchtower tries again after an hour at the earliest, or you open the session.
- **[Message to #N not delivered: its folder is gone (…)]** The session's worktree was removed, so it can never run there again. Start a new session.
- **…waits for its next run: the session host is outdated…** The helper that runs sessions predates this update and can't be trusted with a wake. The session is woken once Watchtower restarts that helper; until then, open it yourself.
- **…waits for its next run: not_started** The session never ran with the state hooks. Open it once yourself.
- **…waits for its next run: Background AI is paused** Waking a session runs AI on its own. Allow background AI again, and the message goes on.
- Nothing is woken at all. Waking may be off for the bench, or background sync is not running: messages need it.

## Related
<!-- learn: none -->

- [Folders and sub-sessions](folders.md), [Workchat](workchat.md), [Sessions](sessions.md), [Watchman](../watchman-view.md)

For developers: [docs/features/agent-bus.md](../../../features/agent-bus.md)
