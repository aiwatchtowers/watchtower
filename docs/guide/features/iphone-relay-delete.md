# iPhone: delete your Relay account

Relay isn't in the current version of Watchtower for iPhone.

Deleting your Relay account erases it and this iPhone's Relay keys, from the phone. It is for anyone who subscribed to Relay ([iPhone: Relay](iphone-relay.md)) and wants it gone.

## Why use it
<!-- learn: none -->

You stop using Relay and want your account erased, without writing to anyone.

## How it works
<!-- learn: none -->

Relay erases your account, this iPhone's keys and its push token. Each tower that works over Relay alone is told first and unlinked from the iPhone; a tower that also works over iCloud stays linked and goes back to iCloud. Data still waiting for your towers is erased within 14 days, backup copies within 35.

Deleting doesn't cancel your subscription: Apple keeps charging you until you cancel it in Apple's subscriptions. Afterwards the iPhone reads as not subscribed, and a later **Subscribe** or **Restore Purchases** makes a new account.

## Using it
<!-- learn: none -->

1. Open **Apps → Towers** and tap **Delete Relay Account** on the Relay card.
2. Read the list of towers it unlinks, then press **Delete Account**.
3. Press **Manage Subscription** in the dialog, or on the card after "Relay account deleted.", and cancel in Apple's subscriptions.

## When it's empty or wrong
<!-- learn: none -->

- **"Your account will be deleted when Relay is reachable."** Press **Try Again**, or open the app later; it goes on by itself.
- **"Relay account deleted. Finishing on this iPhone…"** The account is gone; the iPhone is still clearing its own data. Press **Try Again**, or open the app later; Relay need not be reachable.
- **"Relay didn't confirm the deletion."** Nothing was deleted, and only the towers named as unlinked were. **Try Again** asks you to confirm again.
- **"Nothing was deleted. Try again."** The iPhone couldn't save the request, so nothing was sent. Press **Try Again**.
- **A tower named as not told after "Relay account deleted."** It wasn't reachable. Open Watchtower on that Mac and remove this iPhone there.
- **"Relay was reset on this iPhone. Its Relay data is erased 7 days after the subscription ends."** The iPhone's Relay keys were damaged, so it couldn't reach your account and only reset Relay here. The account isn't deleted. Cancel in Apple's subscriptions; its data goes 7 days after that. Towers moved to iCloud read "Relay was reset on this iPhone".
- **No Delete Relay Account row.** The iPhone has no Relay account.

## Related
<!-- learn: none -->

- [iPhone: Relay](iphone-relay.md)
- [iPhone](iphone.md)

For developers: [docs/features/relay-client.md](../../features/relay-client.md)
