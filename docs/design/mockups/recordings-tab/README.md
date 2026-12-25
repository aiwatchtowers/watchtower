# Recordings in the sidebar: design

Issue #274. Mockup: [index.html](index.html).

## What changes

- A new sidebar item, **Recordings**, right under Calendar.
- It opens one list of all recordings, newest first, grouped by day. There is no 200-row limit.
- A click opens the recording on the right: the same Recap, Notes, Transcript and Chat as in Calendar.
- The **Record** button is in the header, as in Calendar.
- The item shows when there is at least one recording, also without a connected calendar.
- "Linked to" opens the event in Calendar. Without a connected calendar it is plain text.

## What stays

- Calendar does not change.
- The rows and the detail are the existing views, not new ones.

## Edge case

When the last recording is deleted on this screen, the screen shows an empty state. The sidebar item goes away after you leave.

## Not included

Search and filters in the list: the issue does not ask for them.
