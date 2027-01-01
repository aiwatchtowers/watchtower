# No briefing or day plan today

The Inbox has no **Morning brief** card for today, or today's card has a brief but no plan, though yesterday's was there. Both halves are written once a day by the background sync, not when you open the Inbox.

## What you see

Today's card says "Nothing is ready for today yet." and when each half comes, or "No plan for this day yet." under **Plan**, or "No brief for today yet." under **Brief**.

## Why

Both are made by **Morning brief**, a built-in automation, in one run at or after its **Time** (08:00 unless you changed it on its card), and only when all of these hold:

- **Morning brief** is on (Automations → **Built in**), and an edited copy of it, if you made one, is confirmed.
- Watchtower knows who you are: a connected Slack, Google, Jira, Linear or email account. Without one the Inbox says "Connect Slack, Google, Jira, Linear or an email account so Watchtower knows who you are".
- The sync ran after the hour. A Mac that slept or was off at 08:00 produces it on the first cycle after waking.
- It has not failed three times today. After three failures it waits until tomorrow.

An edited copy that is not confirmed, or has an error, stops both: the card says "Your edited copy is not confirmed yet, so it does not run." or shows the error.

On a new install the first briefing and the first day plan do not wait for the hour.

**On the day an update [cleared the Inbox once](tab-is-empty.md#an-update-cleared-the-inbox-once)**, today's brief went with it and today's plan stayed. If that day's brief was already made, Watchtower doesn't write a second one by itself: Home says "Next brief tomorrow at 8:00 AM" (your hour). **Make today's brief** makes one now. After **Reset & Regenerate…** (**Settings → System**) a new brief comes by itself: at your hour, or on the next cycle if the hour has passed.

## Fix

1. Read the status line on today's card ("Today at 08:00", "Tomorrow at 08:00", "Didn't work yet — retries automatically", **Off — Turn on**). The meanings are in [Turning features on and off](../concepts/features-on-and-off.md).
2. **Open Connections** appears when there is no owner: connect any one source.
3. **Turn on** when the feature is off (or **Turn On** on the **Morning brief** card).
4. **Neither yet:** press **Make today's brief and plan** on today's card. It writes the brief, then the plan; a refusal shows on the card and stops there. With only a plan, press **Make today's brief**.
5. **A brief but no plan:** press **Make today's plan** on today's card.
6. **A plan you dislike:** **Regenerate with feedback…** on today's card rewrites it, and **Reset plan…** deletes it so **Make today's plan** comes back.
7. **Your edited copy** is unconfirmed or broken: open **Morning brief** in Automations → **Built in**, then **Edit in Chat** and **Save**, or **⋯** → **Reset to built-in**. See [Built-in automations](../features/automations-built-in.md).
8. A reason that names the Claude or Codex tool: [The Claude or Codex tool is not found or not signed in](ai-tool-not-found-or-not-signed-in.md).
9. Wanted midnight? **Known issue:** the **Time** list on the Morning brief card offers 00:00, but the brief and plan are made at 08:00. Pick 01:00 or later; see [Known issues](known-issues.md).

## How to check

Today's **Morning brief** is in the Inbox's root. Tomorrow, before the new one, the card says when it comes (your hour).

## If it did not help

Run `watchtower logs` and look for the briefing or day plan step. See [Sync is stuck or slow](sync-stuck-or-slow.md) if no cycle ran. The pages are [Briefings](../features/briefings.md) and [Day Plan](../features/day-plan.md).
