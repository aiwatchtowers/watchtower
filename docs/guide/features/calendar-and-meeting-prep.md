# Calendar and meeting prep

The **Meetings** tab puts your meetings and recordings into one timeline, and searches your recordings. It also prepares you for a meeting from what Watchtower already knows about the people in it. It works with Google Calendar and with CalDAV or ICS calendars.

## Why use it

You have a 1:1 in ten minutes and no idea what is open between you and that person. **Prepare** reads your Slack, Jira, tracks and people cards for the attendees and gives you talking points, open items and a short list of things to look at first. After the meeting, the same row holds the recording and its recap.

## How it works

### What the list shows

Events and recordings share one chronology. An event with recordings is one row with an "N rec" badge. A recording with no event, or whose event has left the window, is its own row.

The list covers the last `calendar.history_days` days (30 by default) and the next 7 days, and opens at Today. A red line marks the current time, and a floating **Now** button jumps back to it.

### Where events come from
<!-- learn
id: calendar-connect
title: Connect your calendar
text: Connect Google Calendar or add a CalDAV or ICS calendar to see your meetings in **Meetings**.
area: meetings
level: basics
kind: feature
since: 0.24.0
action: connect:calendar
done_when: calendar.connected
-->

The daemon syncs calendars on every cycle (every 15 minutes by default) and once when it starts, so a freshly connected calendar fills within about a minute.

Google Calendar fetches `calendar.sync_days_ahead` days ahead (7 by default). Change it with **Sync days ahead** in **Connections → Google** (2, 3, 5, 7 or 14); the list itself only shows 7. Add CalDAV and ICS calendars under **Connections → Calendar** with **Add Calendar**.

### Without a calendar

The **Meetings** tab is in the menu with or without a calendar unless you removed it, and **Record** is in its header. With recordings but no calendar, it lists every recording, newest first. Above them it says **Connect a calendar to see your meetings here.** and has a **Connect** button.

When a Google account can't sync, a banner with **Reconnect** stands there instead of that line. With no calendar and no recordings, the tab offers **Connect Google Calendar** and **Connect iCloud / CalDAV / ICS calendar**; if a Google account can't sync, that screen says **Google Calendar can't sync** and has **Reconnect** first. Without a calendar, the meeting named in a recording's **Linked to:** line doesn't open.

### What Prepare reads
<!-- learn
id: calendar-prepare
title: Prepare for a meeting
text: Click an event in **Meetings** and press **Prepare** for talking points from Slack, Jira and people cards.
area: meetings
level: basics
kind: feature
since: 0.24.0
action: nav:calendar
requires: source:calendar
-->

**Prepare** runs only when you click it, here in **Meetings**; nothing is prepared in advance. It builds the prep from:

- the attendees' people cards and their last 7 days of activity
- tracks and digests that involve them
- their Jira and Linear issues
- your pending attention items and targets
- the attendees' memory context
- your own profile

Attendees are matched to Slack people by email. An attendee with no Slack match gets no people context, and the prep says so under **Missing Context**. The result is stored per event, so reopening **Prepare** shows it again.

Below the prep, **Recordings** lists the event's recordings; open one for its transcript, **Retry recap** and **Re-transcribe**.

### Reminders
<!-- learn
id: calendar-join-record
title: Join and record in one click
text: The reminder before a meeting with a call link carries **Join + Record**: it opens the call and records it.
area: meetings
level: next
kind: tip
since: 0.24.0
action: nav:calendar
requires: source:calendar
-->

Before each meeting a notification fires, 5 minutes ahead by default. When the event has a conference link it carries **Join** and **Join + Record**. While the app is open, a banner at the top of the window shows the same countdown with **Join** and **Record**.

If a recording linked to an event is still running 2 minutes after the event ends, a "Meeting ended — still recording" notification with **Stop recording** appears and repeats every 10 minutes. It ignores the reminder switch, the minutes and quiet hours on the Mac, and only **Pause all notifications** silences it there. Pre-meeting reminders are held while paused and sent again if the meeting is still ahead when you turn it off.

## Using it
<!-- learn
id: calendar-prep-notes
title: Steer the prep with your notes
text: Type what matters into **Your Notes** and press **Regenerate with notes** for a prep built around it.
area: meetings
level: next
kind: tip
since: 0.24.0
action: nav:calendar
requires: source:calendar
-->

1. Open the **Meetings** tab and click an event. The detail pane shows the agenda and attendees.
2. Click **Prepare**. The prep opens in the pane; **Refresh** makes a new one.
3. To steer it, type into **Your Notes** and click **Regenerate with notes**.
4. Click **Join** to open the meeting link. If **Auto-record on join** is on (the default, under **Settings → Meetings**) and nothing is recording, Join also starts a recording linked to the event.
5. Click **Record** for the event itself, or **Record** in the tab's header for a meeting that has no event.

To change reminders, open [Notifications](notifications.md) in the sidebar: the **Meeting reminder** row of **Meetings** (Mac and iPhone) and **Remind before a meeting** (0 to 60 minutes; 0 is **Off**).

### Find a recording
<!-- learn
id: calendar-find-recording
title: Find an old recording
text: In **Meetings**, click the magnifying glass and type a word, a name or a title from the recording.
area: meetings
level: next
kind: feature
since: 0.36.0
action: nav:calendar
-->

Click the magnifying glass in the **Meetings** header and type in **Word, person or title**. It searches all your recordings: titles, meeting names, people, notes and transcripts. With a calendar connected the magnifying glass is always there; without one it appears once you have a recording.

A recording matches when every word you type starts a word somewhere in it. Letter case doesn't matter, "ё" matches "е", and accents on Latin letters are ignored. Click the magnifying glass again or press Esc to close the search.

- **Filter:** **When** (**7 days**, **30 days** or **Pick a day…**), **Person** (one at a time) and **Only** (**With notes**, **With recap**, **No meeting**, **Private**). A recording must match every filter you set, and each shows as a chip you can remove.
- **Ask AI:** opens the chat with your words and filters in the message field. Nothing is sent until you send it. The message carries the chosen person's name, or the email address when there is no name, even one known only from a private recording, so check it first.

The search finds [private recordings](meeting-recording-private-and-export.md), and the chat does not. So **Ask AI** is hidden while **Private** is on.

### What the prep contains
<!-- learn
id: calendar-recap-from-text
title: Recap a meeting from pasted notes
text: No recording? Paste your notes and press **Recap from text** under **Meeting Notes** in the event's pane.
area: meetings
level: power
kind: feature
since: 0.24.0
action: nav:calendar
requires: source:calendar
-->

Talking points carry a priority and a source label such as "track #12". **Missing Context** appears in orange when the data was thin, so you know what the prep could not see.

No recording? In the same pane, **Recap from text** under **Meeting Notes** writes a recap from pasted notes, and **Paste and extract** under **Discussion Topics** splits pasted text into topics.

## When it's empty or wrong

- **"Connect a calendar to see your meetings here.":** no calendar is connected. Click **Connect**; if a Google account can't sync, a **Reconnect** banner shows instead.
- **Only recordings, and no such line:** see [Calendar events are missing](../troubleshooting/calendar-events-missing.md).
- **"Couldn't check your calendars":** click **Try again**.
- **"No meetings yet":** nothing has synced. Without a calendar, a tab you never used shows **Try** and the connect buttons instead.
- **"Calendar sync is off":** Google Calendar is connected but sync is switched off. Click **Turn On Calendar Sync**.
- **"Watchtower isn't running"** (the banner at the top of the window): click **Start**.
- **"Google Calendar for … can't sync":** the reason follows. Click **Reconnect** if it keeps failing.
- **"The background sync did not restart"** (the banner at the top of the window): click **Retry**.
- **No Record button:** it shows from 10 minutes before the start until the end of the event, and stays while that event is recording.
- **No Join button:** the event has no conference link (Meet, Zoom, Teams or Webex) in its fields, location or description.
- **Thin prep:** attendees without a Slack match, or little recent activity, give a thin prep. The **Missing Context** box names the gaps.
- **"Refresh failed — showing the previous prep":** the old prep stays on screen with the reason. Try **Refresh** again.

Events missing? See [Calendar events are missing](../troubleshooting/calendar-events-missing.md).

## Related

- [Meeting recording](meeting-recording.md) — record, transcribe and recap the meeting.
- [Mail](mail.md) — the other source behind your Inbox.

For developers: [docs/features/meeting-transcriber.md](../../features/meeting-transcriber.md)
