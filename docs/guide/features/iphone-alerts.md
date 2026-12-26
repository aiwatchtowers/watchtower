# iPhone: work alerts

The Watchtower iPhone app can tell you when a Workbench session needs you or has stopped, and a tap on the alert takes you to the right place. It is for anyone who already linked a phone (see [iPhone](iphone.md)). Other kinds, such as meeting reminders or briefings, can reach the phone too: you choose them in [Notifications](notifications.md).

## Why use it
<!-- learn: none -->

You leave the Mac while a session works. When it asks a question, needs a permission answer or stops, the phone buzzes, and you answer from the lock screen instead of finding out an hour later.

## How it works
<!-- learn: none -->

Your tower decides when to alert: by default only while you are away from it, and only for the kinds whose **iPhone** switch is on in [Notifications](notifications.md). Its alert travels the way the phone syncs.

While a session runs and the phone has been in touch in the last 24 hours, the Mac does not sleep on its own. A closed lid on battery still sleeps it, so alerts wait until it wakes.

### Alerts over Relay
<!-- learn: none -->

When your Mac runs over Relay, each alert is pushed through the relay to every linked phone with a Relay subscription, once per phone. The push is sealed: the relay and Apple see only the word **Watchtower**, and the phone opens the title and text itself.

A phone gets these pushes only after Watchtower was opened on it once. Very long text is shortened in the push; the ask itself stays complete. An alert that cannot be sent within 5 minutes is dropped rather than arriving late, and none is sent once you are back at the Mac unless **Send to iPhone** is set to **Always**.

Turning **Notifications on this iPhone** off on the phone asks the Mac to stop sending it these pushes. A Mac switch from Relay to iCloud can bring one alert twice.

If the Mac shows "Relay has no notifications configured.", the relay this Mac uses cannot send pushes; the ask or the stopped session still shows in the app. A phone without a Relay subscription gets no alerts while the Mac runs over Relay, and no updates at all: see [The iPhone is not syncing](../troubleshooting/iphone-not-syncing.md). More on [iPhone: Relay](iphone-relay.md).

## Using it

### Get alerts when work stops
<!-- learn
id: iphone-alerts-work-stops
title: Get an alert when work stops
text: Away from the Mac, the phone alerts you when a session asks, needs approval, stops or fails.
area: iphone
level: next
kind: feature
since: 0.26.0
-->

**Apps → Settings → Notifications** → **Notifications on this iPhone** (on by default; formerly **When work stops**) alerts you when a session asks, needs a permission answer, stops or fails, but only while you are away from your tower (locked, display asleep or idle for 3 minutes). **Send to iPhone** → **Always** sends them while you are at the Mac too, from the moment you switch. Pause, quiet hours and each kind's **iPhone** switch apply; an alert they hold back is dropped, never sent later. A Watchman [progress report](watchman.md#get-progress-reports) alerts once per report. A stop alerts once, after 20 seconds. **Task needs you**, a blocked task that waits for you, is off for the iPhone until you turn it on; you answer it [on the Mac](watchman-blocked.md). A finished or stopped session that you left on the Mac alerts when you leave only if it stopped in the last 30 minutes. A phone on another Apple ID than the Mac gets its alerts when it next syncs, so they may come late, or only when you open the app; Settings says so. Unlinking a Mac removes its alerts.

### Open an alert

Tap an alert about an ask to open that ask. Tap an alert about a permission prompt, a stopped session or a failed session to open the session. Any other notice opens Calendar, Inbox or Workbench, wherever it belongs. If the alert came from another tower you linked, the phone switches to it first.

While the app is open, an alert shows as a banner with a sound, except when its own screen is already in front of you.

### Alerts that settle themselves

An alert leaves Notification Center once there is nothing left to do: the ask was answered, the permission prompt was answered, or the session started working again. You do not have to clear them by hand.

## When it's empty or wrong
<!-- learn: none -->

- **No alerts while you sit at the Mac.** By design: alerts come only while you are away from it, unless **Send to iPhone** is **Always**.
- **No alert for a kind you expected.** Check its **iPhone** switch, **Pause all** and **Quiet hours** under **Apps → Settings → Notifications**, or in **Notifications** on the Mac. See [Notifications](notifications.md).
- **The Mac shows "Notifications are off on this iPhone. Turn them on in iOS Settings → Watchtower."** under a phone in Settings → **Mobile**. Open iOS **Settings → Watchtower → Notifications** and allow them. The line goes when you next open Watchtower on the iPhone; until then the Mac cannot know.
- **The Mac shows "Apple refuses alerts to this iPhone (reason) since 12 Dec, 14:05."** Apple turned the last alert down for this iPhone. Check that notifications are on for Watchtower in iOS **Settings**. If the line ends "This is a relay setup problem, not your phone.", nothing is wrong with the iPhone: the relay's Apple key or app setup is wrong, and it applies to every phone. The line goes once Apple accepts a later alert for this iPhone and the relay tells the Mac, or when you unlink the phone. It appears only when the Mac runs over Relay and the relay reports refusals.
- **The iPhone's Settings shows "Notifications are off for Watchtower in iOS Settings, so alerts can't show."** above **Notifications on this iPhone**. Tap **Open Settings** and allow notifications; the Mac's line goes too once you next open the app.
- **The Mac shows "Notifications aren't set up on this iPhone. Open Watchtower on it once."** under a phone in Settings → **Mobile**. Open Watchtower on that iPhone once; the next alert reaches it.

## Related

- [iPhone](iphone.md)
- [Notifications](notifications.md)
- [iPhone: the workchat](iphone-workbench.md)
- [iPhone: permission prompts and interrupts](iphone-agent-prompts.md)

For developers: [docs/features/mobile-companion.md](../../features/mobile-companion.md)
