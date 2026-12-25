# Stream Deck: approve a review

![The deck's screens](boards.png)

Sample data. The keys are drawn by the plugin's own code. Target #3590, direction from ask #3083.

## What the owner does

1. A review waits on the first row, as today.
2. A press on it opens the document on the Mac, as today. The deck shows the title and one **Approve** key.
3. The owner reads the document on the Mac and presses **Approve** on the deck.
4. The key shows **Sending**, then **Approved**. After 2 seconds the main screen returns.

## What the deck approves

A design, a spec, a plan or another document, when the Mac's **Approve** would work with one press.

These reviews show **Open on Mac** and the reason beside it:

| Review | Reason on the deck |
|---|---|
| It has questions | "It has questions to answer." |
| The reviewer stopped early, or its findings are not marked | "The review has open points." |

## What stays on the Mac

- **Request changes**, comments and notes.
- Reviews of code changes. They are not asks and do not appear on the deck.

## Rules

- **Approve** on the deck does what **Approve** on the Mac does. Comments the owner already left on the Mac go to the agent with the approval.
- A press approves only the round on the screen. If the agent files a new round, the key shows **Already closed**.
- One switch in Settings covers answers and approvals. Its label becomes **Answer asks and approve reviews from the Stream Deck**. It stays off by default. The owner who already turned it on does not turn it on again.
- The signature, the Keychain key and the locked-Mac check are the ones that answers use.
