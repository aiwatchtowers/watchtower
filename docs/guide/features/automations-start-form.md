# Automations: start form and key launcher
A start form asks you for a few values each time you run an automation by hand, and the leader key starts one without touching the mouse. This page covers both. The basics are on [Automations](automations.md).

## Why use it
Some automations need a detail per run: which project, a note, how many days back. A form asks for it instead of making you edit the recipe. The keys start the automations you use most from any app.

## How it works
### The start form
<!-- learn
id: automations-start-form
title: Ask for values on every run
text: Ask the chat that writes a recipe for a start form; **Run now** then asks for the values.
area: automations
level: next
kind: feature
since: 0.35.1
-->

A recipe gets a form from an `inputs:` block in its text. You don't write it yourself. Ask the chat that writes the recipe, for example "I need a start form with a project picker and a note", and the assistant adds the fields. A field is a one-line **text**, a multi-line **textarea**, a **select** (a pick from a list), a **toggle** or a **number** with an optional range. A form has up to 10 fields, and a text value is up to 4 KB.

The form is part of what you confirm, so adding or changing a field asks you to confirm the recipe again. The values you type are not: you can run with different values without a new confirmation.

Every run you start by hand shows the form first: **Run now**, **Dry run**, the Run button in the workbench and the Inbox, the palette, the tray and the keys. If the recipe asks before it runs, the form is that question.

Runs you don't start by hand (a schedule, a sync event) have no one to fill the form, so they use each field's default. For that reason a scheduled, event or Reply-button recipe can't have a required field without a default; the assistant gives it one. A text field is one line; use a textarea for more.

### One form at a time
On the Mac only one form is open. Start another run while it is open and the open form comes forward with **Finish this form first**. Pressing the leader key does the same. Two runs started with values never merge into one, even if the first is still waiting.

### The leader key and key sequences
<!-- learn
id: automations-leader-key
title: Start an automation by keys
text: Set **Keys** on an automation's card, then press **⌥Space** and those keys to run it from any app.
area: automations
level: power
kind: shortcut
since: 0.35.1
action: nav:automations
-->

The leader key, **⌥Space** by default, opens a list of your automations over any app. Press one to three keys that you set on an automation and it starts, as it does from the palette. Each key you press highlights the automations that begin with it. A sequence can be a group: if `d` and `dt` are both bound, `d` alone would be ambiguous, so Watchtower refuses it when you save.

The keys match physical keys, so a Russian layout works the same: the key labeled В is `d`.

## Using it
### Fill the form
1. Start the automation. The form opens with the defaults.
2. Fill the fields. **Run** stays off until every required field has a value.
3. Press **Return** or **Run**. In a multi-line field, press **Command-Return**.
4. **Esc** or **Cancel** closes the form and starts nothing; the values you typed are dropped.

If Watchtower refuses a value, the reason shows under the form and your values stay. Fix it and press **Run** again.

### Rerun with the same values
**Rerun** on a past run opens the form with that run's values. A value that no longer fits the form (the field was removed, the choice is gone, the number is out of range) falls back to the default.

### On the iPhone
The workbench **Automations** tab and Inbox cards open the same form as a sheet. The sheet is the confirmation for a recipe that asks first. If a form is too big to send to the phone, the row says **Run this automation from the Mac** (or **on your tower**). A form the phone can't read blocks **Run**. If your phone is too old for forms and a required field has no default, the run is refused with a message to update Watchtower on the iPhone.

### Set the keys
1. Open the automation's card and find **Keys**.
2. Press **Record**, then press one to three letter or digit keys. **Return**, a 1.5-second pause or the third key ends it; **Esc** cancels.
3. To change the leader, open **Settings › General › Automations › Automation leader key** and press **Record**. **Turn off** disables it.

## When it's empty or wrong
- **"Use ⌘, ⌃ or ⌥ with a key".** A leader needs one of those modifiers.
- **"Used by macOS" or "Used by Watchtower".** That combination is taken by the system or the app; pick another.
- **"Taken by another app — record another".** In Settings, another app holds your leader (some assistants use ⌥Space). Record a different one. Until you do, each card's Keys row says "*your leader* is taken by another app — change the leader in Settings".
- **"The leader key is off".** Turn it on in **Settings**.
- **"No key sequences yet".** No automation has keys. Press ↩ to open **Automations** and set them on a card.
- **The launcher shows an error.** The list could not be read; nothing runs from it. Press the leader again in a moment, or open **Automations**.
- **"Already starts <name>".** Another automation has that sequence.
- **"Use letter and digit keys".** Only letters and digits can be recorded.
- **"<Name> needs its start form: <field>".** A run was started without values and a required field has no default. Run it by hand and fill the form.
- **"The start form changed after this run was queued".** You edited the recipe while the run waited. Run it again.
- **No form appears.** The recipe has no `inputs:`; ask the chat for one.

## Related
- [Automations](automations.md)
- [Recipes and templates](automations-recipes.md)
- [Confirmation, budgets and writes](automations-safety.md)
- [Run workbench automations from iPhone](iphone-workbench.md)

For developers: [docs/features/automations.md](../../features/automations.md)
