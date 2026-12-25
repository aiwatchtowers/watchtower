# Calendar becomes Meetings: design

Issue #274. Mockup: [index.html](index.html).

## What changes

- The **Calendar** sidebar item is renamed to **Meetings**. No new item is added.
- It is always in the sidebar, also without a connected calendar.
- The tab opens on the current day list, unchanged.
- A small waveform icon button next to **Record** (tooltip "All recordings") opens the list of all recordings. While it is open the button is lit and the title is **Recordings**; pressing it again goes back to the day list. There is no full-width switch.
- The list shows all recordings, newest first, by day, with no 200-row limit. A click opens the current recording screen: Recap, Notes, Transcript, Chat.

## Without a calendar

- With recordings: a **Connect** line on top, the recordings below it, no icon button.
- With no recordings: the current connect screen, plus **Record** in the header.
- The Connect menu has the current two choices: Google Calendar, and iCloud / CalDAV / ICS.
- The sidebar item has no orange warning mark: a missing calendar is not an error.

## What stays

- The word "Calendar" stays where it means the source: "Connect Google Calendar", Settings, Connections.
- Recordings stay in the day list too, as now.

## Not included

Search in the recordings list: the chat already searches transcripts.
