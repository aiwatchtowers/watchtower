# The iPhone is not syncing

The phone shows "<tower> · offline", never finds the Mac, an answered ask stays on **Waiting for your tower**, or the link code is refused.

## What you see

- On **Inbox**: "<tower> · online", "<tower> · offline" or "No tower linked".
- A change that stays at **Waiting for your tower**.
- After **Start session**: "Your tower started it, but it has not shown up here yet — check it on the tower".
- While linking: "This code expired" (with **This iPhone is already linked to <tower>** under it when the phone is linked to that tower), "This code can't be used", "Couldn't reach iCloud — Check the connection and scan again.", or "Sign in to iCloud on this iPhone to use Watchtower".
- In the Mac's link sheet instead of a code: "… not available on this Mac: sign in to iCloud in System Settings to link an iPhone." or "… could not be reached from this Mac: try again in a moment."
- On the Mac, **Settings → Mobile** shows why Mobile is off, **Needs a signed build**, "iCloud is slowing sync down", "Paused until iCloud is available on this Mac." "Waiting for Mobile to move to the new version." or "This Mac has phone data from two Watchtower setups."
- "<tower> hasn't synced for a day" or "<tower> removed this phone".
- "Couldn't read this phone's permissions from <tower>." or "Update Watchtower on this iPhone: your tower uses a newer format." where starting sessions, typing or chat would be.
- A red line under the tower on **Inbox** and **Workbench**: "Updated 15:20 · <tower> is not sending updates", "Updated 8:26 · <tower> is not sending some updates" or "Updated 15:20 · this iPhone can't reach Relay". The time is how fresh the data on screen is.
- A gray line in the same place: "Updated yesterday 18:02 · loading from <tower>".
- On a Mac that runs over Relay, **Settings → Mobile** shows "Relay unavailable for <N> min.", "This Mac's Relay storage is full (5 GB).", "<phone>'s Relay mailbox is full.", "Doesn't get updates: this Mac runs over Relay.", "On this Mac's side, <N> actions from this phone are not applied yet." or "Notifications aren't set up on this iPhone."

## Why

The Mac is the hub. It publishes your data into your iCloud and applies the phone's changes only while Watchtower runs on an awake Mac with **Mobile sync** on. The phone calls the Mac online while its heartbeat, written every 15 minutes, is under 35 minutes old. Quitting Watchtower or sleeping the Mac stops the hub; closing the window does not. Relay isn't in the current version of Watchtower for iPhone. Over Relay, only a phone with a Relay subscription gets updates, and the relay keeps a limited amount of storage for the Mac and for each phone.

## Fix

1. On the Mac, open Watchtower (closing the window is fine), keep the Mac awake and open **Settings → Mobile**. Turn on **Mobile sync**.
2. **Needs a signed build:** the Mac build has no iCloud signing, so it cannot use iCloud. Use the downloaded Developer ID app.
3. Check iCloud: both devices must be signed in to iCloud. A Mac with iCloud off says "Mobile isn't available on this Mac: iCloud is off." A Mac whose iCloud account can't be used for now says "Paused until iCloud is available on this Mac. It goes on by itself.": sign in to iCloud on the Mac, or wait. The link sheet says iCloud is not available when the Mac has no usable iCloud account (sign in in System Settings), or could not be reached when iCloud did not answer just then (press **Try again** in a moment).
4. The phone never sees the Mac: check the build pairing. The downloaded Mac app pairs with a TestFlight or App Store phone. A phone run from Xcode pairs only with a Mac built for the Development environment; mixed pairs fail silently.
5. **Code expired or can't be used:** press **New code** on the Mac and scan again. A code lasts 10 minutes and works for one phone. If it also says **This iPhone is already linked to <tower>**, the phone is already linked: just close the screen. A phone you reinstalled, or one where you tapped **Forget**, links again with a new code while the Mac still lists it: check the four-digit code and click **Link**. **Refuse**, or a code that expires, leaves the Mac's old link to it as it was. **Couldn't reach iCloud:** the phone could not read iCloud before sending its request; check its connection and scan again.
6. **Waiting for your tower:** wake it. Pending changes apply when it wakes and keep showing on the phone until then; a Mac checks for them every 30 seconds. A change with no answer for 24 hours stops waiting: it moves to **Not delivered** on **Inbox** (see [iPhone: changes that are not delivered](../features/iphone-not-delivered.md)).
7. **Hasn't synced for a day:** if the Mac changed its iCloud account, link again.
8. **Removed this phone:** that hub is frozen. Tap **Forget** on the phone and link again with **Add tower**.
9. **iCloud is slowing sync down:** wait; it clears on its own.
10. **"Waiting for Mobile to move to the new version." or "Mobile could not move to the new version.":** an update is handing the iPhone sync over. Keep Watchtower open; if it doesn't move, install the latest Watchtower. The phone keeps its link. **"This Mac has phone data from two Watchtower setups."** means two installs share the Mac: remove one to turn Mobile back on.
11. **Relay unavailable for <N> min.:** the Mac cannot reach the relay. Check the Mac's internet connection; phones keep their changes and send them when it is back.
12. **This Mac's Relay storage is full (5 GB):** the Mac's space on the relay holds what your phones see, including each meeting transcript from the last 30 days. In Watchtower on the Mac, open each recording you no longer need and click **Delete**. The line clears at the Mac's next change that the relay accepts.
13. **<phone>'s Relay mailbox is full:** the Mac's replies to that phone are piling up unread. Open Watchtower on that phone so it reads them.
14. **Doesn't get updates: this Mac runs over Relay:** Relay isn't in the current version of Watchtower for iPhone. That phone has no Relay subscription. Subscribe on it, or switch the Mac to iCloud from a subscribed phone. See [iPhone: Relay](../features/iphone-relay.md).
15. **On this Mac's side, <N> actions from this phone are not applied yet:** the Mac holds them until the phone sends the ones before them. Open Watchtower on the phone and keep it online until the line goes away.
16. **Notifications aren't set up on this iPhone:** open Watchtower on that iPhone once.
17. **Is not sending updates:** the tower has sent nothing for 35 minutes. Wake it and check its connection. On a server, `watchtower hub status` says e.g. "relay unavailable since 15:22 (last saved 15:20)".
18. **Is not sending some updates:** the tower keeps running but one kind of data has failed to publish for 10 minutes or more, so some screens are stale since that time. Its log (`watchtower logs`) names the failing kinds and the reason. Report it if it stays.
19. **Loading from <tower>:** the tower is running and the phone is still catching up on what it missed, e.g. after a night away. Keep Watchtower open; the line goes when the data arrives. If it turns red, nothing arrived for 5 minutes.
20. **This iPhone can't reach Relay:** the phone's own connection fails. Check its network; the line goes once Relay answers.
21. **Has not shown up here yet** after **Start session:** the tower started the session, but its record has not reached the phone within 3 minutes. Look for it on the tower; it opens on the phone once it arrives.
22. **Couldn't read this phone's permissions from <tower>:** the tower's answer about what this phone may do reached it but did not open, so the phone does not guess "not allowed". First update Watchtower on this iPhone. If it stays, change any **Allow…** for the phone on the tower (or run `watchtower hub allow` again on a server) so it writes the answer again; still there, tap **Forget** and link again. With **your tower uses a newer format**, only updating the iPhone app helps.

## How to check

**Inbox** reads "<tower> · online", and a waiting change leaves **Waiting for your tower**. Over Relay, the Mac's **Relay** row reads "Connected · last change delivered <age> ago" (just "Connected" before the first change) and the phone's row shows no warning line.

## If it did not help

A phone on another Apple ID needs the Mac's iCloud share to work; if you see "This tower can't share with another Apple ID right now", show a new code and try again. The full list of messages is on [iPhone](../features/iphone.md).
