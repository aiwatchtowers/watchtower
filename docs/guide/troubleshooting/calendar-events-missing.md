# Calendar events are missing

The **Meetings** tab shows no meetings, it says "No meetings yet", or one meeting you expect is not listed.

## What you see

- Only recordings, under "Connect a calendar to see your meetings here." (**Connect**), or the screen with **Connect Google Calendar**.
- "Checking your calendars…", or "Couldn't check your calendars" (**Try again**).
- A banner above the list: "Calendar sync is off — your Google Calendar is connected, but Watchtower isn't syncing it." (**Turn On Calendar Sync**) or "Google Calendar for <name> can't sync …" (**Reconnect**).
- At the top of the window: "Watchtower isn't running, so nothing new arrives." (**Start**).
- "No upcoming events", or a single meeting absent.

## Why

The tab is there unless you removed it, but it shows meetings only once a calendar is connected. Events come from the sync, which fetches the last 30 days and the next 7 by default and only from the calendars that are selected. A calendar you hid in Google starts unselected, and a hidden one is not synced until you select it.

## Fix

1. No calendar: click **Connect**, or connect one in **Connections**: **Google** with Calendar switched on, or **Calendar** for a CalDAV account or an ICS feed. If the check failed, click **Try again**.
2. Press the button on the banner. The banner names the problem, and **Reconnect** signs the Google account in again.
3. A banner "Syncing your calendar — events appear within a minute" is normal after connecting. Wait a minute.
4. One calendar is missing: in **Connections → Calendar** find the section **Calendars · <account name>** and switch the calendar on. Calendars of a CalDAV or ICS account are under **Calendars · CalDAV/ICS**.
5. An event is far away: the list shows the next 7 days. With Google, **Sync days ahead** in **Connections → Google** (2, 3, 5, 7 or 14) fetches ahead, but the list still shows 7 days.
6. A cancelled event is not listed by design.
7. Still empty: choose **Sync Now** in the menu bar.

## How to check

The events appear in the list within one sync cycle, and the banner disappears.

## If it did not help

If the account row has a red dot, follow [An account needs attention](account-needs-attention.md). If no cycle runs at all, see [Sync is stuck or slow](sync-stuck-or-slow.md). Missing **Record** or **Join** buttons are covered on [Calendar and meeting prep](../features/calendar-and-meeting-prep.md).
