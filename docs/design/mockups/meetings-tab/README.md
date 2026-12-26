# Calendar becomes Meetings: design

Issue #274. Mockup: [index.html](index.html).

## What changes

- The **Calendar** sidebar item is renamed to **Meetings**. No new item is added.
- It is always in the sidebar, also without a connected calendar.
- The tab opens on the current day list, unchanged.
- A small search button next to **Record** opens the search in recordings. Pressing it again, or Esc, goes back to the day list. While it is closed, the search takes no other space.

## Search in recordings

- Nothing typed: all recordings, newest first, by day, with no 200-row limit.
- Typing filters the list at once, on this Mac, without AI. It looks in the title, the transcript, the notes, the speaker names and the people of the linked meeting.
- A word matches by its beginning, so other endings of the same word are found.
- Each row shows the place that matched. A click opens the current recording screen: Recap, Notes, Transcript, Chat.
- One **Filter** button under the field. Inside it:
  - **When:** any time, 7 days, 30 days, pick a day.
  - **Person:** a name from the speakers or the people of the linked meeting, with suggestions.
  - **Only:** with notes, with recap, no meeting (not linked to a calendar event), private.
- Filters that are on show as chips next to the button; × removes one. All filters and the typed text apply together.
- Closing the search clears the text and the filters.
- **Ask AI** opens the normal chat with the text already in the composer. The owner sends it.
- Private recordings are found by this search, because nothing leaves the Mac. The chat still cannot see them.

## Without a calendar

- With recordings: a **Connect** line on top, the recordings below it, the same search button.
- With no recordings: the current connect screen, plus **Record** in the header, no search button.
- The Connect menu has the current two choices: Google Calendar, and iCloud / CalDAV / ICS.
- The sidebar item has no orange warning mark: a missing calendar is not an error.

## What stays

- The word "Calendar" stays where it means the source: "Connect Google Calendar", Settings, Connections.
- Recordings stay in the day list too, as now.

## Not included

- Filters by language or length.
- A separate AI search inside the tab: the chat already searches transcripts.
