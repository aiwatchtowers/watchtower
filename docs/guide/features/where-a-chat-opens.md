# Where a chat opens

A chat opens where you left it, on the Mac and on the iPhone, not at its newest message. A subagent's chat on the iPhone has no place and always opens at its newest entry. This page covers when the rest hold and when a chat still opens at its end.

## Why use it

You read a long answer, switch to another chat and come back an hour later. The chat opens at the lines you were reading, with the same part of them hidden above the view.

## How it works
<!-- learn
id: chat-opens-where-left
title: Chats open where you left them
text: A chat opens at the lines you were reading and new messages don't pull you down while you read above the end.
area: assistant
level: next
kind: tip
since: next
-->

- Each device keeps its own places. The Mac does not tell the iPhone where you were.
- A chat you left at its end opens at its end, if nothing you have not seen arrived. If new messages came, it opens where you stopped, with the new ones below.
- Text counts as seen only while the chat could be seen.
- On the Mac, a window that is closed, minimised, hidden, wholly covered or behind a locked screen shows nothing.
- On the iPhone, the app in the background, another screen over the chat or a full-height sheet (the camera and system pickers too) does the same. A half-height sheet does not.
- A new message does not pull you down while you read above the end. Your own send goes to the end.
- A queued message that goes by itself moves nobody, and an answer you did not start never takes you down.
- **Jump to latest** shows when you read above the end. The iPhone's Workchat and subagent chat have no such button; scroll down.

## Using it
<!-- learn: none -->

1. Open a chat. If your place is older than the messages loaded, Watchtower loads earlier messages, up to 300, to find it.
2. The view goes to your place only if the pages arrive within 3 seconds. A search that has begun goes on after that, and the iPhone keeps the pages for the next opening; the Mac does not.

Scrolling, sending, **Jump to latest** or typing while it loads stops the search. If the first messages arrive after the 3 seconds, no search starts, but a place among those messages still opens. A letter typed before the first messages arrive stops any search too. On the iPhone, the Tune and Watchman chats load nothing older.

## When it's empty or wrong
<!-- learn: none -->

- **The chat opens at its end.** There was no place for it, you left it at the end with nothing new, the place is further back than 300 messages or was not found in 3 seconds. The Mac keeps 200 chats per workspace and the iPhone 200 per tower; when there are more, the place saved longest ago goes first.
- **A chat you only opened keeps its old place.** Leaving it unmoved does not refresh the place, unless the place was not reached and the chat stayed in sight at its end for 15 seconds: then that end becomes the place.
- **Remove the places.** On the Mac, **Settings → System → Reset All Data…** removes them with everything else (see [Privacy](../concepts/privacy.md)). On the iPhone, **Unlink** or **Forget** a tower under **Apps → Towers** removes that tower's places. They hold no message text.

## Related
<!-- learn: none -->

- [Chats](ai-chat.md)
- [Chats on the iPhone](iphone-chat.md)
- [Workchat](workbench/workchat.md)

For developers: docs/features/unified-chat.md
