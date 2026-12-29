# This Mac's load

See how busy your Mac is, now and over the last hour, day, week or year: CPU, memory and disk. The same numbers show in Watchtower, in its bottom bar if you want, in the menu bar popup, on your iPhone and on a Stream Deck. It is for anyone who runs several agent sessions on one Mac.

## Why use it
<!-- learn
id: mac-load-glance
title: See how loaded your Mac is
text: Open **Usage → This Mac** for CPU, memory and disk, now and over time. No setup needed.
area: setup
level: next
kind: feature
since: next
action: nav:usage
replaces: [mac-load-turn-on]
changed: It is on from the start, with a new look and an optional line in the bottom bar.
-->

Five sessions are working and everything feels slow. Open **Usage → This Mac**: memory is full and swap has been growing since noon, so you close two sessions instead of guessing.

## How it works
<!-- learn: none -->

It is on from the start, unless you turned it off. Watchtower's background service takes one sample a minute for the charts, and reads live numbers only while something on screen shows them. It uses no AI.

- **CPU** is the busy share of all cores together.
- **Memory** is what apps and the system use out of what is installed. **swap** is what macOS moved to disk.
- **Disk** is the free space of your Mac's own disk. Finder can show more, because it counts files macOS may delete.
- **Disk speed**, in the charts only, is what all physical drives together read and write.

Samples by minute are kept for a week, averages by hour for a year. The files hold only numbers and times, take about 5 MB at most and stay on your Mac. Your iPhone gets the numbers through [Mobile sync](../concepts/privacy.md#what-goes-to-icloud), encrypted.

Your Mac still falls asleep as usual. Time asleep, or with Watchtower's background service stopped, is a gap in the charts.

## Using it
<!-- learn: none -->

### Turn it on

It is already on. To turn it off, or on again:

1. Open **Settings → General** and switch **Show this Mac's load**, under **This Mac**.
2. Press **Save**. No restart is needed.

Turning it off stops the sampling and removes the numbers everywhere. What was collected stays until it is too old, so the charts are back if you turn it on again.

### On your Mac

- **Usage → This Mac** has a tile each for CPU, memory and disk, with a line of the last hour, and four charts: CPU, memory, free disk space and disk speed. Pick **Hour**, **Day**, **Week** or **Year**, and point at a chart for the value at that time.
- The menu bar popup shows **CPU**, **RAM** and free **SSD** space under your plan limits. Click them to open the tab.
- The main window's bottom bar can show **CPU**, **RAM** and used **SSD**. Turn on **Show it in the bottom bar**, also under **This Mac**; it is off at first and applies at once. A click opens the tab, and a window too narrow for the numbers leaves them out.

### On your iPhone

Open **Apps → Usage**. **This Mac** is under your plan limits, with the same charts. While it is on screen it refreshes about every 5 seconds over [Relay](iphone-relay.md) and every 30 seconds or slower over iCloud. The line below says how old the numbers are.

### On a Stream Deck

**CPU**, **RAM** and **SSD** are in the bottom row of the [Stream Deck](stream-deck.md). They need plugin 0.5.0.0 or newer, which you [install by hand](stream-deck.md#install-the-plugin). They can take up to half a minute to light up after you turn the feature on. CPU and SSD turn orange from 70% and red from 90%. RAM turns orange or red when macOS itself reports that memory is short, because a high percentage alone is normal on a Mac. A grey ring means macOS did not say. Press one to open **This Mac**.

## When it's empty or wrong

- **No This Mac tab.** Turn on **Show this Mac's load** and press **Save**.
- **"History starts now. The first chart appears in a few minutes."** Nothing has been collected yet. Leave Watchtower running.
- **"No live numbers: Watchtower's background service is not running."** The tab asks again by itself. If it stays, see [Sync is stuck or slow](../troubleshooting/sync-stuck-or-slow.md).
- **Nothing in the menu bar popup.** The switch is off, or the background service does not answer.
- **Nothing in the bottom bar.** Turn on **Show it in the bottom bar**, or widen the window. That switch is greyed out while **Show this Mac's load** is off.
- **Dashes in the bottom bar.** The background service does not answer; the numbers come back by themselves.
- **A dash instead of a number.** Your Mac did not give that number this time.
- **No This Mac section on the iPhone.** Turn the switch on, on the Mac. An older Watchtower there and a Linux host have no such section.
- **"Your Mac is not answering."** on the iPhone. The Mac sleeps, is offline or has quit Watchtower; the last numbers stay with their age. If the Mac is up, check that both devices set their clock automatically: a phone more than 2 minutes behind gets no new numbers.
- **The Stream Deck keys are dark.** The switch is off, the plugin is older than this feature, or Watchtower's background service has not answered since the plugin started. Build and install the plugin again if it is old.
- **The Stream Deck keys show a dash.** The background service stopped answering. They fill in again by themselves; after you change the workspace this can take a minute.

## Related

- [Plans and subscription limits](plans.md): the other tabs' numbers.
- [Menu bar and updates](menu-bar-and-updates.md)

For developers: [docs/features/mac-load.md](../../features/mac-load.md)
