# Calendar becomes Meetings: design

Issue #274. Mockup: [index.html](index.html).

## What changes

- The **Calendar** sidebar item is renamed to **Meetings**. No new item is added.
- It is always in the sidebar, also without a connected calendar.
- Under the title there is a switch: **Schedule** | **Recordings**.
- **Schedule** is the current day list, unchanged. The tab opens on it.
- **Recordings** lists all recordings, newest first, by day, with no 200-row limit. A click opens the current recording screen: Recap, Notes, Transcript, Chat.

## Without a calendar

- With recordings: a **Connect** line on top, the recordings below it, no switch.
- With no recordings: the current connect screen, plus **Record** in the header.
- The Connect menu has the current two choices: Google Calendar, and iCloud / CalDAV / ICS.
- The sidebar item has no orange warning mark: a missing calendar is not an error.

## What stays

- The word "Calendar" stays where it means the source: "Connect Google Calendar", Settings, Connections.
- Recordings stay in the day list too, as now.

## Not included

Search in the recordings list: the chat already searches transcripts.
