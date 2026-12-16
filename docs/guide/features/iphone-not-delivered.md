# iPhone: changes that are not delivered

For a linked hub that supports ordered delivery, the iPhone shows changes that have not reached it on **Inbox**. A held change holds the ones after it. The current Mac app's iCloud hub does not enable ordered delivery, so these lists do not appear for that hub; see [iPhone](iphone.md).

## Why use it
<!-- learn: none -->

You answer an ask away from your desk. With ordered delivery, you can see whether that answer is still queued or needs another try.

## How it works
<!-- learn: none -->

Ordered delivery starts when the linked hub supports it. Until then, your phone keeps its existing delivery behavior.

### Over Relay
<!-- learn: none -->

Relay isn't in the current version of Watchtower for iPhone.

While the relay gives no answer, **Inbox** shows "Relay unavailable for 3 min. Your changes wait on this iPhone." above **Waiting to send**. The rows stay queued and go out in order when the relay is back, or over iCloud after **Switch Work Mac to iCloud**, which appears at 10 minutes.

When your subscription ends and the Mac moves to iCloud, changes the Mac had not confirmed go out again over iCloud. If the Mac stays on Relay because another subscribed phone uses it, they land under **Not delivered** with "Work Mac runs over Relay now". See [iPhone: Relay](iphone-relay.md).

After the Mac's weekly key change, a phone that has not yet received the new keys waits for them. Your changes stay queued; nothing is lost.

If your Mac moved on without this iPhone, **Inbox** and **Apps → Towers** show a banner with a date. After that date, if Relay still refuses this iPhone when you open the app, the link ends: its history on this iPhone and unsent changes go, and you link it again.

Another tower Relay refuses gets a quiet row with its name in **Inbox**; tap it to open **Apps → Settings → Towers**.

## Using it
<!-- learn: none -->

### Read Waiting to send and Not delivered
<!-- learn
id: iphone-not-delivered
title: See what did not reach your tower
text: With an ordered-delivery hub, open **Not delivered** on **Inbox** and press **Retry** to send a change again.
area: iphone
level: next
kind: feature
since: 0.26.4
-->

- **Waiting to send** lists the oldest changes still queued, each with the time you made it, with a count and "2 more" past the first three. It shows while the phone is holding changes back, and they go out in order as soon as the Mac can take them.
- **Not delivered · 2** appears when a change never reached the Mac: iCloud refused to carry it for good, or the Mac gave no answer for 24 hours ("No answer from Work Mac for 24 hours"). Tap it to open the list, oldest first.

### Retry or dismiss
<!-- learn: none -->
Most rows in the **Not delivered** list have **Retry**, which sends that change again, after anything you did since. While it runs the button is off. If it fails, the reason shows under that row: "Unlock your iPhone to retry." or "Couldn't retry. Try again."

A row that can't be sent again has its own **Dismiss** instead, which removes only that row. That is a session close ("Close it again from the session") or a message to the retired Watchman chat ("The Watchman chat is gone — dismiss it"). If your tower answered that change in the meantime, Dismiss leaves its answer alone: the row leaves the list and the answer shows where you made the change. If dismissing fails, "Couldn't dismiss. Try again." shows under that row.

**Dismiss All** drops every listed change for good, after you confirm ("Dismiss 2 actions? They won't be sent."). If that fails, the phone says "Couldn't dismiss. Try again."

## When it's empty or wrong
<!-- learn: none -->

- **No delivery lists on Inbox.** Your hub does not enable ordered delivery, or there are no queued or undelivered changes.
- **Unlock your iPhone to retry.** Unlock the phone, then press **Retry** again.
- **A row you no longer use, or no banner though the Mac moved.** Open **Apps → Towers**, press **Forget This Tower**, then link it again by QR code. This also applies when this iPhone pays for Relay but the Mac moved to iCloud.

## Related
<!-- learn: none -->

- [iPhone](iphone.md)
- [iPhone: permission prompts and interrupts](iphone-agent-prompts.md)

For developers: [docs/features/mobile-companion.md](../../features/mobile-companion.md)
