# Notifications

**Notifications** in the sidebar (TOOLS, the bell) is one place to choose where each kind of Watchtower notification goes: this Mac, your iPhone, both or neither. Pause, quiet hours and when the iPhone gets them sit on top. The settings are shared by the Mac and every linked iPhone.

## Why use it
<!-- learn: none -->

You want to hear when a session needs you, but not about every automation run. Here you keep the agent alerts on both devices, send meeting reminders to the phone too, and turn automation runs off on the Mac, kind by kind.

## How it works
<!-- learn: none -->

Every notification belongs to a kind, grouped in six categories: **Agents & Workbench**, **Meetings**, **Briefing & Decisions**, **Automations**, **Targets** and **Account & System**. Each kind has its own **Mac** and **iPhone** switch.

Out of the box the Mac gets every kind and the iPhone gets only the agent alerts: an agent question or ask, a permission request, a session that stopped, finished or failed, and a chat answer. After an update your old switches are carried over, so you get exactly what you got before.

Your Mac decides for the Mac and your tower decides for the iPhone. Notices the Mac app finds, such as meeting reminders, transcripts, briefings and automation runs, reach the iPhone only while the Mac app is open. Agent alerts and chat answers reach it whether the app is open or not.

## Using it

### Choose where each kind goes
<!-- learn
id: notifications-where-each-goes
title: Choose where each notice goes
text: In **Notifications** in the sidebar, switch each kind of notice on or off for the Mac and the iPhone.
area: setup
level: next
kind: feature
since: 0.35.2
action: nav:notifications
-->

1. Open **Notifications** in the sidebar.
2. In a category card, click a row's **Mac** or **iPhone** chip to turn that delivery on or off. Both off means the kind is off.
3. The chips in a card's header switch every row of the card at once. A dashed chip means the rows are mixed.

A dimmed chip is a delivery that does not exist: a chat answer goes only to the iPhone, an update notice only to the Mac. **Always on** replaces the Mac chip of two kinds you cannot silence on the Mac: "Meeting ended — still recording" and data removal after revoked access. **Reset to defaults** puts every kind back where it goes out of the box and keeps the General settings.

### Pause or quiet your notifications
<!-- learn
id: notifications-pause-quiet
title: Pause or quiet every notice
text: **Pause all notifications** silences everything; **Quiet hours** lets only always-on alerts through at night.
area: setup
level: next
kind: tip
since: 0.35.2
action: nav:notifications
replaces: [settings-pause-notifications]
-->

- **Pause all notifications** silences every kind on the Mac and on your iPhones, always-on alerts included, until you turn it off. On the Mac, new decisions and briefings, plan-limit warnings and reminders for meetings still ahead arrive when you turn it off, and an update is announced on a later check; the rest is dropped. On the iPhone nothing arrives late.
- **Quiet hours** (off; 22:00 to 08:00 when you turn it on) lets only the always-on alerts through, every day, in this Mac's time. A notice that falls inside the window is dropped, not sent later.
- **Send Test Notification** posts one notice whatever these settings say.

### Choose when the iPhone gets them

**Send to iPhone** has two choices. **When I'm away from this Mac** sends only while the Mac is locked, its display is asleep or it has been idle for 3 minutes. **Always** sends while you sit at the Mac too, from the moment you switch; anything that was already waiting is not sent. The caption counts your linked iPhones.

**Remind before a meeting** sets how many minutes ahead the meeting reminder comes, 0 to 60; 0 is **Off**. It also moves the in-app meeting banner.

### Change them on the iPhone

<!-- learn
id: notifications-change-on-iphone
title: Choose notices on the iPhone
text: On the phone, **Apps → Settings → Notifications** switches each kind of notice on or off.
area: iphone
level: next
kind: feature
since: 0.35.2
-->

On the phone, open **Apps → Settings → Notifications**.

- **Notifications on this iPhone** (formerly **When work stops**) turns everything off for this phone only. Other phones and your tower are not affected.
- **For all devices** holds **Pause all**, **Quiet hours** and **Send to iPhone**, shared with the Mac: a change here applies there.
- **By kind** shows how many kinds of each category are on, for example "5 of 7". Tap one to switch each kind's iPhone delivery. Mac delivery is set on the Mac.

Changing the shared settings from the phone needs **Permission prompts** allowed for it: turn on **Answer permission prompts from this phone** on the phone, and allow it on the Mac, when linking or in **Settings → Mobile**. Tap a notice on the phone to open Calendar, Inbox or Workbench, wherever it belongs.

## When it's empty or wrong
<!-- learn: none -->

- **"Notifications are disabled for Watchtower in System Settings."** at the top of the screen. Click **Open Settings** and allow notifications for Watchtower.
- **"Paused on this Mac only. Turn off, then on, to pause everywhere."** under **Pause all notifications**. Your old Pause was carried over for the Mac only, so your iPhone still gets its alerts. Turn the switch off, then on, to pause both.
- **"Some notices could not be sent to iPhone · 14:05"** under **Send to iPhone**. Watchtower's background service did not take a notice for the phone; that notice is not sent later. The line goes after the next notice goes through.
- **"Couldn't refresh notification settings."** at the top of the screen. Watchtower couldn't read the settings again, so the screen may be out of date. The line goes after the next good read; if it stays, check that Watchtower's background service is running.
- **No "iPhones linked" line under Send to iPhone.** Your Mac couldn't count the linked iPhones just now. It tries again within a minute.
- **"Your organization limits iPhone notifications to agent alerts."** Your company's policy lets the iPhone get only agent alerts, so the other iPhone switches are off and locked. See [Managed by your organization](../concepts/managed-by-your-organization.md).
- **On the iPhone, "Connect to your Mac to change these."** The phone is not in touch with your Mac, so the shared rows show their last values and are locked. **Notifications on this iPhone** still works.
- **On the iPhone, "This iPhone can view these settings but not change them."** Turn on **Answer permission prompts from this phone**, and allow **Permission prompts** for this phone in the Mac's **Settings → Mobile**.
- **A notice reached the Mac but not the iPhone.** Check its **iPhone** chip, quiet hours, **Send to iPhone**, and that the Mac app was open when the notice came. The iPhone gets nothing older than 5 minutes.
- **Quiet hours look shifted on the iPhone.** They follow the Mac's time zone, and both screens say "In this Mac's time." An always-on host follows the Mac's zone too: the Mac tells it the zone when it starts, when you change the zone and when you save quiet hours.

## Related

- [iPhone: work alerts](iphone-alerts.md)
- [Calendar and meeting prep](calendar-and-meeting-prep.md)
- [Settings](../reference/settings.md)

For developers: [docs/features/notifications.md](../../features/notifications.md)
