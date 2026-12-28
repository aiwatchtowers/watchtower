# iPhone: Relay

Relay is a paid way for your phone and your Macs to talk without waiting on iCloud. It's for a linked phone ([iPhone](iphone.md)) that wants changes sooner.

## Why use it
<!-- learn: none -->

Answer an ask on the phone and the session goes on: over iCloud in tens of seconds, over Relay in under a second.

## How it works
<!-- learn: none -->

Relay carries the same sealed records as iCloud: our server can't read them. A subscription belongs to one iPhone and holds up to 3 Macs. You choose iCloud or Relay for each Mac, and linking a subscribed iPhone chooses Relay; it applies to every phone of that Mac.

A subscribed iPhone newly linking a Mac on iCloud links over Relay. An older Mac or one without Relay links over iCloud, as does a full subscription (3 other Macs) if iCloud works, else the phone asks you to remove one. Scanning again doesn't move a linked phone: use **Connection** → **Relay**.

If other phones use the Mac over iCloud, it warns first: "Linking this iPhone moves Work Mac to Relay. iPhones linked over iCloud without Relay lose their connection until they subscribe." After **Link**, the Mac moves once Relay confirms the phone pays: in seconds, or up to 5 minutes after a recent switch; until Relay answers it stays on iCloud, and the phone is linked either way. If the Mac's iCloud is off or restricted, only a subscribed iPhone can link it; Settings → **Mobile** and the link code say so.

A phone with no subscription gets no updates from a Mac on Relay. An unreachable Relay never switches a Mac by itself: changes wait on the phone until it's back or you switch (except a phone whose subscription ended, below).

A Mac moves back to iCloud on its own in two ways. When it hears that a subscription ended, it moves if no other subscribed phone holds it, whether or not those phones work over iCloud. If it never hears, it moves only after Relay has listed no subscribed phone for it on two checks 5 minutes apart, and only if every linked phone also works over iCloud; a Relay-only phone keeps it on Relay until the Mac hears after all (a refused write, Relay's notice, or the phone's request); then it moves, and you link that phone again.

A Mac with nothing to send hears nothing and stays. A phone linked over Relay on another Apple ID, or one that lost its iCloud, loses its connection when the Mac moves: link it again, or switch the Mac back to Relay from a subscribed phone.

On the Mac, Settings → **Mobile** shows each phone as **iCloud**, **Relay** or **Waiting for Relay**, and who switched last. Its **Relay** row says whether the Mac is connected.

## Using it
<!-- learn: none -->

### Subscribe
<!-- learn: none -->

1. On the phone, open **Apps → Towers** and tap **Relay** on the Relay card.
2. Press **Subscribe — <price> / month** and confirm in the App Store sheet.
3. When the screen says "Relay is on. Choose it for each tower in Towers.", press **Done**.

Your Macs stay where they are until you choose. A subscription with a payment problem reads "Active. Check your payment in the App Store." and keeps working.

### Choose Relay or iCloud for a Mac
<!-- learn: none -->

Open **Apps → Towers**, tap one, and pick **Relay** or **iCloud** under **Connection**. The row reads "Switching to Relay…" while it runs, and "Waiting for Work Mac. It switches when it's back." if that Mac is closed.

A Mac can go to Relay only 5 minutes after its last switch: "Switching to Relay is possible again in 4 min". "Your subscription already has 3 towers." means one has to leave first: **Manage towers**. After a day with no answer: "Work Mac didn't answer for a day, so nothing changed. Try again when it's back." If the Mac can't reach iCloud: "Work Mac couldn't switch right now. Try again in a minute."

A hub with no iCloud path (a Linux box) says "This hub works over Relay only".

### Remove a tower you no longer use
<!-- learn
id: iphone-relay-remove-tower
title: Free a Relay slot from your iPhone
text: On the Relay card, tap **Towers on this subscription** and press **Remove** next to the old tower.
area: iphone
level: power
kind: feature
since: 0.36.0
-->

On the Relay card (welcome screen too), tap **Towers on this subscription**, then **Remove**. "A tower not on this iPhone" isn't linked here, like an old computer. One linked here is unlinked too.

### Move Relay to a new iPhone
<!-- learn: none -->

1. On the new iPhone, open **Apps → Towers**, tap **Relay** and press **Restore Purchases**.
2. Link each again with **Add tower** and a new code; links don't move with the subscription.

The old iPhone says the subscription moved and goes back to iCloud. After 3 moves in 30 days, the phone says "This subscription moved too many times this month. Try again later."

## When it's empty or wrong
<!-- learn: none -->

### A purchase that didn't finish
<!-- learn: none -->

- **"The App Store didn't finish. Nothing changed; you can try again."** Press **Load the Price** if the price is gone, then subscribe again.
- **"Couldn't reach Relay."** ("You weren't charged." after a purchase) Check your connection, press **Try Again**.
- **"Couldn't verify this iPhone with Apple."** or **"Something went wrong with Relay."** Try again later.
- **"You're subscribed. Relay turns on as soon as Watchtower reaches it."** Relay hasn't confirmed your purchase, or Watchtower couldn't check your subscription after it or a restore. **Try Again** checks now; opening the app retries. No second **Subscribe** shows meanwhile; if Relay hasn't heard of a charge, **Towers** and **Connection** also say "Your purchase isn't confirmed yet."
- **The App Store sheet closed as if you cancelled, but Apple charged you.** It goes on: the screen shows **Confirming with Relay…**, then the answer.
- **"Waiting for approval. Relay turns on when it's approved."** Someone must approve it (such as Ask to Buy).
- **"Relay couldn't confirm this purchase. Try Restore Purchases."** Press it. If it still fails, **Manage Subscription** cancels it at Apple, and [Apple's refund page](https://reportaproblem.apple.com) refunds it.
- **"Relay can't take purchases right now. You're not charged again; try again later."** Or cancel and ask for a refund as above.
- **"No subscription found on this Apple ID."** Check the Apple ID.
- **"Couldn't check your subscription. Check your connection."** Relay didn't answer, so there's no **Subscribe** until it does. Press **Retry**.
- **"Update Watchtower to use Relay."** (or "… from the App Store …") Update the app.

### "Relay unavailable" and Switch to iCloud
<!-- learn: none -->

**Inbox** shows "Relay unavailable for 3 min. Your changes wait on this iPhone." after a minute without an answer. After 10 minutes it adds **Switch Work Mac to iCloud**.

The Mac and all its phones move once it reads the request; the banner says "Switching to iCloud…". A relay-only hub gets no such button.

### "Your Relay subscription ended"
<!-- learn: none -->

When a phone's subscription ends, a Mac moves back to iCloud only if no other subscribed phone holds it in its slots (any phone you added it to while paying, linked or not); otherwise only the phone whose subscription ended leaves. If Relay cannot be reached, that phone asks for the move itself, sometimes without a press, and the Mac moves even if a subscribed phone holds it; switch it back from the Relay row on a subscribed phone. A phone without iCloud loses its connection when the Mac moves, until you link it again; a Mac that never hears of the end uses the slower check in [How it works](#how-it-works).

- **"Your Relay subscription ended. This iPhone is back on iCloud."** **Subscribe** starts again; **OK** closes it.
- **"Your Relay subscription ended. Work Mac moves to iCloud when it's back."** The Mac is closed.
- **"Your Relay subscription moved to another iPhone. This iPhone is back on iCloud."** Someone restored the purchase on another iPhone. **Restore Purchases** takes it back.
- **"Work Mac runs over Relay. This iPhone doesn't get updates from it."** Subscribe, or switch the Mac to iCloud from a subscribed phone. Under it is the time of the last update.
- **"build-box needs Relay."** It has no iCloud path: subscribe or restore.
- **"Update Watchtower from the App Store to keep using Relay."** Update the app.

## Related
<!-- learn: none -->

- [iPhone](iphone.md)
- [iPhone: delete your Relay account](iphone-relay-delete.md)
- [iPhone: work alerts](iphone-alerts.md)
- [iPhone: changes that are not delivered](iphone-not-delivered.md)
- [Headless host](headless-host.md)

For developers: [docs/features/relay-client.md](../../features/relay-client.md)
