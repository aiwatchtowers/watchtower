# iPhone: first sync

Right after you link an iPhone to your tower, the phone fetches the tower's data for the first time. A screen shows how far it has got; to link a phone, see [iPhone](iphone.md).

## Why use it
<!-- learn: none -->

The first fetch can take a while. The screen tells you whether to wait, check your tower, or open the Inbox while the rest arrives.

## How it works
<!-- learn: none -->

The screen says **Linked to <tower>** and **Getting your data from the tower**, with three rows: **Workbenches and sessions**, **Inbox** and **Calendar and recordings**. On the **Almost everything is here** screen, a row with nothing to show says **Nothing here yet**. There is no **Inbox** row when your organization turns the Inbox off.

Over Relay, the tower says how much to expect, so you see a percent and two numbers such as **1,240 of 2,000**. Until it does, over iCloud, and with an older Watchtower on the tower, the bar only moves. In the last two cases the screen can close before everything has arrived, and the rest comes into the open Inbox.

The screen closes by itself and opens **Inbox** when the data is in. The iPhone does not lock by itself while the screen is loading. If you link a phone to a tower it is already linked to and nothing is left to load, **Linked to <tower>** shows for a second.

## Using it
<!-- learn: none -->

1. Keep Watchtower open on the iPhone. iOS asks once for notifications when the screen comes up after linking.
2. Wait, or tap **Open now**. A strip on **Inbox**, **Getting your data**, then shows the progress; tap it to bring the screen back.

If you close the app during the first sync, it goes on from the same place when you open it again. A tap on a work alert also closes the screen and opens what the alert is about. With two towers, the screen that comes after linking is for the tower you just linked. The strip shows only for the tower on screen, so switch to the other tower to see its progress.

## When it's empty or wrong
<!-- learn: none -->

- **Taking longer than usual. Check that <tower> is awake.** Nothing new has come for 30 seconds. Wake the computer and check that Watchtower runs there.
- **Loading stopped at 62%. It will go on from here.** The last fetch failed. Tap **Try again**, or **Open now**.
- **No internet connection** as the title means iOS reports no network. **Couldn't load your data** means any other failure.
- **Almost everything is here.** The tower could not send some of its data. A row it belongs to gets an orange mark; data outside the three rows marks none, and the screen says **Some data is not loaded yet.** Tap **Open Inbox**; if the tower sends it later, the phone gets it then.
- **Some data is not loaded yet** on the strip is the same case after **Open now**. Tap the strip to open the screen; it names the rows that are affected, when there are any.

## Related
<!-- learn: none -->

- [iPhone](iphone.md)
- [The iPhone is not syncing](../troubleshooting/iphone-not-syncing.md)

For developers: [docs/features/mobile-companion.md](../../features/mobile-companion.md)
