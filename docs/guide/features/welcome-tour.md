# Welcome tour

The welcome tour is one screen that shows what is inside Watchtower, where it runs and how the parts work together. It is for anyone who just finished setup and sees twenty tabs with no idea what ties them together, and for anyone who wants that picture again later.

## Why use it

You finished setup and want to know where to start. In a minute of looking you see the three zones, communication, knowledge and work, around one shared core, and that the app and its background service run on your Mac. From any module you go straight to its tab.

## How it works

### When it opens
<!-- learn: none -->

After setup, the tour opens over the main window when you land, and again at every launch until you press **Don't show again**. An update brings it to existing installs the same way. It never covers another prompt: it waits until What's New is closed, the **Background AI** question and the calendar reconnect window are answered if they come up, and no dialog is open in the main window.

**Start using Watchtower**, **Esc** and opening a module from the tour close it for this launch only. **Don't show again** closes it and stops it opening on its own; **Help → Welcome to Watchtower** still opens it whenever you want.

### What it covers
<!-- learn: none -->

The tour fills the main window; the tabs underneath are off until it closes. The toolbar's three modes:

- **Explore**: the map. Click a zone to list its modules, click a module to see what flows into it, what it gives back and what it can do, then **Open** it.
- **Where it runs**: five chapters, Host, AI, iPhone, Always on and Security; the first four end with what is available today. **←** and **→** move between chapters. What is not released yet carries **Planned**.
- **See it work together**: role stories (developer, product manager, team lead) and shorter ones, each playing a working day across the modules, the sources and the Mac or iPhone. The minutes in **What you saved today** are an illustration, not a measurement.

With **Reduce motion** on in macOS, the map switches steps and layers without animation.

### What it reads and sends
<!-- learn: none -->

The tour is a page bundled with the app. It loads nothing from the network and reads none of your data, only which tabs are hidden. It saves one thing: your **Don't show again** choice, on this Mac.

## Using it

### Open the tour again
<!-- learn
id: welcome-tour-reopen
title: Take the welcome tour again
text: Choose **Help → Welcome to Watchtower** to see how the modules fit and where Watchtower runs.
area: setup
level: basics
kind: feature
since: 0.32.0
-->

1. Choose **Help → Welcome to Watchtower**.
2. Pick a mode in the toolbar, or click a zone on the map.
3. Press **Open** on a module to go to its tab, or **Start using Watchtower** to go back to where you were.

## When it's empty or wrong

- **The tour opens at every launch.** That is the default until you press **Don't show again**.
- **The tour didn't open after setup or an update.** It waits for What's New, the **Background AI** question, the calendar reconnect window and any open dialog, or you pressed **Don't show again** earlier. Open it from **Help → Welcome to Watchtower**.
- **Help → Welcome to Watchtower is greyed out or does nothing.** Another prompt is up: the **Background AI** question, What's New, the calendar reconnect window, the offer to turn on features, or a dialog in the main window. Answer it first.
- **A module is dim and has no Open button.** Its tab is hidden now. The module says why: "Turned off in Settings → Features." or "Shows up once you connect …". See [Turning features on and off](../concepts/features-on-and-off.md).
- **"The interactive map could not load. In short:"** The map did not start within 3 seconds or hit an error, so you get the three ideas in one line each. If it was only slow (right after a restart, say), the map replaces this text as soon as it is ready. Otherwise press **Start using Watchtower**, and try **Help → Welcome to Watchtower** again later.

## Related

[How Watchtower works](../concepts/how-watchtower-works.md), [Privacy](../concepts/privacy.md), [Your first week](../start/first-week.md), [The menu on the left](menu.md).

For developers: [docs/features/welcome-tour.md](../../features/welcome-tour.md)
