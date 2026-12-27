# iPhone chat, Messenger look

**Mockup:** <https://claude.ai/artifact/FniqKtGJ5672ADUobBXcbe> (the same page is `index.html` in this folder).

## Problem

The AI chat on the iPhone draws Copy, Edit, Ask about this and Regenerate under every message, and a provider line, a model pill, a project chip and a text Send button around the field. The owner wants it to look like Messenger, with controls only when a message is pressed.

## What changes

| Today | Proposed |
|---|---|
| Buttons under every message | Nothing. A long press opens a menu: Copy, Ask about this and Regenerate on a reply; Copy and Edit on your message |
| A version switcher under a message | A quiet "Version 2 of 2"; the menu switches versions |
| Your message on dark blue, almost full width | The accent colour with a left inset, as in the session chat |
| The reply as plain text | A grey bubble on the left; wide tables and code scroll inside it |
| Provider line, model pill and project chip over the field | A menu on the chat's title |
| Text Send and Stop buttons | One round button |

## What stays visible

- Retry and Continue in a failed reply, approval cards and question cards.
- The quiet "Worked · N steps" line and the sources of a reply.
- A line about the provider, only when another provider took over, it lacks something the chat needs, or there is an error.

## Trade-offs

- A long press on your message or on code no longer selects a part of it: Copy takes the whole message. For a reply, "Ask about this" still opens the text with selection.
- The current model is one tap away and no longer always on screen.

## Scope

- The main chat on the iPhone, and the Tune and Watchman chats, which share its style. The Mac does not change.
- The menu has the same actions for VoiceOver.
- The feed is drawn upside down internally, so the system menu is tried on a simulator first. If it misbehaves, the app draws its own menu with the same look.

## Plan

1. Try the long-press menu in the feed on a simulator (#3688).
2. Move the message actions into the menu (#3689).
3. Draw the bubbles (#3690).
4. Clean up the field; move the model and the project to the title (#3691).
5. Match the demo chat, update the guide, take screenshots (#3692).

A short spec with the failure cases and the affected tests follows the approval of this design.
