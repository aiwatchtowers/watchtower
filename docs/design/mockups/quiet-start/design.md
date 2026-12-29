# Quiet start — design

**Mockups:** [index.html](index.html) (seventeen screens, numbered as below; 30 and 31 are numbered apart, because several tasks add screens at once)
**Umbrella branch:** `feature/quiet-start`
**Status:** approved by the owner (ask #3265). Screens 9–12 were added with the spec and are approved together with it. Screen 13 was added by the plan's review and approved with the plan (ask #3274). Screen 14 was added by the brainstorm on the new target (asks #1547, #1556, #1561, #1563) and approved with the spec's revision (ask #1570). The proposed text and the "NOT applied" notice on screen 13 were added for ask #1609 and go to the owner with the spec's revision (ask #1611). No product code before the spec and the plan are approved.

## Why

We watched a person who is not a developer use Watchtower for the first time. The app showed a lot of its own content before it knew anything about them, and they could not tell what was theirs, why a card was there, or what to do next. Creating a target turned one sentence into a long document with a due date nobody asked for. Help existed, but only behind a shortcut.

The app should start quiet: it asks what matters, shows only that, and marks everything else as available.

## Goals

- A new user gets a useful Inbox by saying, in their own words, what matters to them.
- What the owner wrote or must answer takes the screen. What the app suggests by itself takes a small part of it (about 15% at most).
- Every module that is not set up looks the same: what it does, **Try**, **Remove**.
- A target is created exactly as written, unless the owner asks to think it through.
- Help is one visible press away on every tab.

## Non-goals

- New sources, new detectors, a new ranking model.
- Changing the workbench itself, or how Watchman decides.
- A user-facing "erase and start over" command. The owner rejected it (ask #3261).
- Setting the Inbox up from the iPhone.

## Anti-goals

It has failed, even if it works, when:

- an open approval is ever hidden or lost;
- setup feels like a form, or cannot be skipped;
- the Inbox hides something and does not say so;
- the update deletes anything beyond what this document names.

## Screens

### 1–2. Inbox before it is set up

One big field: "What matters to you at work?" Under it, up to three guesses counted from the last 14 days of synced data, without AI: a person the owner answers most, a channel where they are mentioned most, a project with tickets assigned to them. Each guess has **Important** and **Not really**. A guess needs enough data behind it; with none, only the field is shown.

**Set Up Inbox** sends the words and the answers to AI once. It returns a short list of rules in plain language (screen 2). Nothing is saved until **Looks Right**. A wish that cannot become a rule is named, not dropped.

**Just show what waits for me** skips setup: the Inbox opens with no rules, and the question stays reachable from Tune. Both ways count as "set up".

Set Up Inbox is the owner's own press, so it calls the model even when background AI is not allowed (`BGAI-02`). If the call fails or no provider is connected, their text stays in the field with the reason, and the guesses marked **Important** can still be saved as rules without AI.

**From any chat.** When the owner asks a chat to set up or change the Inbox, the answer carries a button **Set Up Inbox**. It opens screen 1 with their words already in the field, or with the current rules if the Inbox is set up. The chat itself changes nothing. The button is an ordinary chat action, so it has no mockup of its own.

### 3. Inbox in daily use

Order: Waiting for you, Today, Folded by your rules, then one line for modules that are not set up.

A rule lifts an item to the top or folds it:

- Rules act only on what reaches the Inbox today: messages to the owner, mentions, thread replies, reactions, assigned tickets and so on. Other channel messages do not start arriving. A wish that would need them is named on screen 2 as not possible yet.
- A folded item is counted under "Folded by your rules" and opens with one press. It does not notify and is not in the badge. It is never deleted.
- When two rules meet, lifting wins. A direct message is folded only by a rule that names its sender, never by a broader one.
- Rules never touch approvals or questions from agents.
- These rules affect the Inbox only. They are a set of their own, shown in Learned Rules under "Inbox". Today's learned rules keep working for digests, tracks and briefings and do not start hiding Inbox items.

The morning brief opens as at most three lines about the owner's own work. Each has a reason and one action. The rest is behind "What else happened".

### 4–5. Modules that are not set up

One shared component in two sizes: a compact row (Home, the Inbox line) and a full tab. It has the module's name, one sentence, **Try** and **Remove**.

- **Try** opens the module's own setup. It never opens a system panel without an explanation first.
- **Remove** hides the module from Home, the sidebar and the Inbox. It is offered only while the module is not set up, so there is nothing running to stop and no data to lose. The sidebar's Hidden list brings it back, and Settings → Features lists every removed module.
- A module is **not set up** when it is off, or still needs something from the owner (a folder, a source, a confirmation), and has never produced anything. After that it is never shown this way again, even when it is empty. On existing installs a module that is on and has output counts as set up.
- Inbox, Home, Targets, Connections and Automations cannot be removed. Automations carry "Waiting for me" and "Needs approval".

**Onboarding changes with it.** Today all four goals are chosen in advance, so nearly every module is on and producing from the first minute. The goals will start unchosen. What the owner picks turns on; the rest waits behind Try. Existing installs keep what they have on.

The first workbench gets the full size: what a workbench is, then **Choose Folder…**, and only then the macOS panel.

### 6. New target

- **Create** (Enter): the first line becomes the title, the rest becomes the Intent. A long first line is cut at a word, and the whole line opens the Intent. No AI, no due date. The new target opens on the right.
- **Brainstorm** (⌘Enter): creates the target the same way first, then its chat asks up to three questions, one at a time, with typed, dictated or ready answers. At the end it proposes the text, and the owner accepts it. A due date appears only if the owner named one.
- **Split into several…** is today's "Extract with AI", renamed.
- The sheet has only names and keys; what each button does is a tooltip.

### 7. Help on every screen

The same "?" in the top row of the menu on the left, on every tab. It opens a small card: "About <tab>", one to three ready questions, a field to ask about the screen, and a link to the guide. A question opens in a chat for help; the work chat is not touched. All screens show the "?" in this place. With no AI tool installed the questions open the guide instead, and the card offers to set AI up. In the Inbox today's "?" for reaction commands goes away; its cheat sheet is one of the Inbox's questions.

### 8. After the update, and on the iPhone

The first launch of the new version deletes everything in the Inbox once and shows screen 1 with a line saying what happened. The owner chose deletion over an archive (ask #3264). There is no undo.

| Deleted | Kept |
|---|---|
| All Inbox items, including messages still waiting for an answer | Targets, workbenches, chats, meetings |
| All Inbox cards, including old briefs | Automations and their settings |
| Owner-made Inbox folders and their routes; those automations post to the main Inbox | Learned rules and the assistant profile |
| | Synced Slack, mail, calendar, Jira data and knowledge |
| | Every open approval and every open question from an agent: they are not Inbox data, the Inbox only shows them |

- **Old items must not come back.** Some detectors look for an existing item to avoid a repeat. The moment of deletion is recorded, and nothing older than it creates an item or a card. Day plans, tracks and ideas from before it stay in their own places and are not drawn in the Inbox.
- **Links to deleted items.** A target made from an Inbox item keeps its text and its link to the original message. An open approval that came from an Inbox item still works.
- **Failure.** The deletion runs in one transaction, once per database, and is recorded. If it fails, the old Inbox stays as it was and the next launch tries again. A new install has nothing to delete and does not see the line.

The iPhone keeps showing approvals and what waits for the owner, with a line "Set up the Inbox on your Mac" until that is done. Notifications work as before on both devices.

### 9–12. Screens added with the spec

The spec review found four places that were described but not drawn. They add no new behaviour.

- **9.** The setup call failed: the reason, Try Again, Save My Guesses.
- **10.** "What matters to you" as one row in Tune.
- **11.** The "Inbox" section in Learned Rules.
- **12.** Removed modules in Settings → Features, with Bring Back.

### 14. After Create, and Brainstorm later

- The new target opens on its Details, with its text as written. **Brainstorm** stands beside the Intent for as long as the target is open.
- On a target that already has a conversation, Brainstorm opens a new chat tab. The old chat goes on as before.
- From a digest, Create stays in the digest and shows "Target created" with **Open**. Brainstorm always goes to the new target's chat.

### 15. Onboarding with nothing chosen

The goals step opens with nothing ticked, and Continue works. Connect then offers every source. If the organization forbids all of them, a line says so in place of the cards. Added for Task 14.

### 30. A module the organization closed

Added by the brainstorm on the module table (ask #1644). A module that is not set up, and that the organization's policy makes impossible to turn on, is not offered on Home or in the Inbox line. Its tab says "Turned off by your organization.", with **Remove** and without **Try**.

### 31. Remove, when other modules depend on this one

Added by the review of Task 11's plan. The three answers of Settings → Features, said for Remove: only this module, this module with its dependants turned off, or Cancel. With no dependants to name and only the line about Jira comments to say, there are two: Remove and Cancel.

## Approaches

**How "what matters" is stored and applied**

1. **Explicit rules the owner can read (chosen).** AI turns words into rules once; applying them is plain code. Predictable, cheap, works offline, and each folded item can say which rule folded it. It cannot express everything ("only when something breaks").
2. AI judges every item against the owner's text. Understands more, but costs a call per item, changes its mind, and cannot explain itself.
3. Edit the recipes of the built-in automations, as Tune does today. No new storage, but one wish is spread over several recipes, and the owner cannot see it in one place.

**How modules show they are not set up**

1. **One shared component fed by one table (chosen).** It extends today's empty-state table, so a new module gets the behaviour by adding a row.
2. Each screen draws its own. Faster to start, and it is how the screens became different.

## Constraints

- Approvals stay on screen always (`APPROVAL-01`), before setup and during the update.
- Follow `docs/design/desktop-style-guide.md`: one prominent button per screen, panels over pop-ups.
- The Mac and the iPhone draw the same feed built in Go; rules are applied there, not in the views.
- Nothing from the owner's text or synced data goes anywhere it does not go today. "On This Mac Only" applies to the setup call too.

## Contracts this changes

Approving this design approves these changes:

- **`TGT-BRIEF-02`**: the assistant is handed the brief on **Brainstorm**, not on Enter. The target is still created first, locally, without AI.
- **Onboarding goals** start unchosen. This reverses an earlier owner decision (#756).
- **`FOLDER-01`**: deleting a folder never deletes what is in it. The one-time deletion after the update is the only exception; the owner's own folder deletion works as before.

Checked and left as they are: `INBOX-05` (the Inbox gets its own rules), `BGAI-02`, `APPROVAL-01`.

If the spec finds another contract that has to change, it comes back to the owner separately.

## Order of work

Four parts that can be built on different computers:

1. **Inbox**: rules, setup, daily view, the fresh start after the update, the iPhone line. The largest; the fresh start goes last.
2. **Modules**: the shared component, Try and Remove, the first workbench, onboarding goals.
3. **New target**: Create and Brainstorm.
4. **Help and the short brief**.

Parts 2, 3 and 4 do not depend on part 1, except the "not set up" line in the Inbox, which needs parts 1 and 2.

## Left to the builder

- Storage of rules and of the "set up" and "removed" marks; the threshold for a guess.
- The exact sentence for each module and the one to three help questions for each tab.
- Animation, spacing and keyboard focus, within the style guide.
- Whether the short brief is a view over today's brief or a new prompt version.
