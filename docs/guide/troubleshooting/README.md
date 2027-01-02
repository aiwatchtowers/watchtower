# Troubleshooting

Find what you see on the screen in the first column; the second column opens the page that fixes it. Each page gives the cause, ordered steps, how to check, and what to try next. Short symptom lists also sit at the end of each feature page, under "When it's empty or wrong".

| What you see | Page |
|---|---|
| A tab or Inbox list says "No tracks yet", "No brief for today yet." or another "No … yet" with a status line | [A tab is empty](tab-is-empty.md) |
| The menu bar says "Sync daemon not running", or "Syncing: …" never ends, or new messages do not arrive | [Sync is stuck or slow](sync-stuck-or-slow.md) |
| The Inbox has no brief or day plan for today | [No briefing or day plan today](no-briefing-or-day-plan.md) |
| "The AI provider isn't signed in", "Claude Code was not found", **Not installed** under the provider in **Settings → System → AI** | [The Claude or Codex tool is not found or not signed in](ai-tool-not-found-or-not-signed-in.md) |
| A red dot on a service in **Connections**, **Re-login**, "Stopped syncing" | [An account needs attention](account-needs-attention.md) |
| "Waiting for the … sign-in in your browser…" that never ends, or the browser shows "Access blocked" | [A sign-in waits in the browser](account-needs-attention.md#a-sign-in-waits-in-the-browser) |
| The **Meetings** tab shows no meetings, or one you expect is not in the list | [Calendar events are missing](calendar-events-missing.md) |
| **Record** does nothing, "Microphone access was denied", "No speech recognized", a failed pill | [Recording or transcript problems](recording-or-transcript-problems.md) |
| An answer to an ask does not reach the agent, or a session shows only a green dot | [A Workbench session or ask is stuck](workbench-session-or-ask-stuck.md) |
| The iPhone shows "<tower> · offline", never finds the Mac, or the code will not link | [The iPhone is not syncing](iphone-not-syncing.md) |
| "Claude plan limit", "rate-limiting requests", or the AI costs more than you expect | [Plan limits and high cost](plan-limits-or-high-cost.md) |
| An automation run says "more than 2000 SDK calls", "already started 10 sessions", "journal is incomplete" or "could not be finished" | [An automation run stopped at a limit](automation-run-limits.md) |
| The app opens with "Encrypting your database", or says it "could not encrypt its database" or that "Claude Code sessions … keep the database open" | [Privacy: your existing database is encrypted once](../concepts/privacy.md#your-existing-database-is-encrypted-once) |
| The app opens with "Optimizing database" or "Updating search index", or says it "could not optimize its database" or "could not update its search index" | [Why the app says "Optimizing database" at launch](../concepts/how-watchtower-works.md#why-the-app-says-optimizing-database-at-launch) |
| "Watchtower can't unlock its database on this Mac.", "Watchtower's database key is not available yet.", "Watchtower couldn't read its database key.", or a command stops with a sentence about the database key | [Watchtower can't unlock its database](database-cannot-be-unlocked.md) |
| The app does something other than what its own screen says | [Known issues](known-issues.md) |

Nothing here? Run `watchtower status` and `watchtower logs` in a terminal ([Command line](../reference/cli.md)) and read the last lines for the failing step.

## Report a problem
<!-- learn
id: troubleshooting-report-a-problem
title: Report a problem from the app
text: Choose **Help → Report a Problem…**, describe it, and review the privacy-safe report before it fills a GitHub bug form.
area: setup
level: basics
kind: tip
since: 0.29.9
-->

Choose **Help → Report a Problem…** (or **Report a Problem…** next to **Open Logs** in **Settings → System**), describe what happened, and press **Open GitHub Issue**. Review the text in Watchtower first: pressing the button puts your description and the report into the link, so GitHub receives them when the form loads in your browser, before you submit. They become public only when you submit the form there, and Watchtower itself sends nothing.

The report carries versions, macOS and the chip, the AI provider, the features you turned on, which kinds of sources are connected and how many, the sync daemon's state, the last 20 failures as time, step and error type, crash counts and file sizes. It never carries names, email addresses, ids, workspace or channel names, file paths, message text, error messages or log lines, except where a crash happened (a function name in Watchtower's code). GitHub issues are public, so read both your words and the report before you submit: the report repeats the app version, step names and that crash location as they are.

- **A question, not a problem?** Ask in [Discussions](https://github.com/aiwatchtowers/watchtower/discussions) instead.
- **The report did not fit in the link:** press **Copy Report** and paste it into **Logs** on GitHub.
- **Your browser did not open:** press **Copy Link** and paste it into a browser.
- **To keep a copy:** **Save Diagnostics…** saves the report as a text file.
- **From a terminal:** run `watchtower diagnostics` and paste its output into **Logs**.
