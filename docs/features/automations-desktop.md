# Automations in the Mac app

The **Automations** tab: the list, the card, the editor panel that saves a recipe, the ways to start a run by hand, the failure notices, and the start form (on the Mac and the iPhone). Overview: [automations.md](automations.md). What the editor chat's tools do: [automations-authoring.md](automations-authoring.md).

Specs: `docs/superpowers/specs/2026-10-21-automations-panel-and-inbox-design.md` §A, `docs/superpowers/specs/2026-10-24-automations-tab-polish-design.md`, `docs/superpowers/specs/2026-12-08-automation-hotkeys-and-start-form-design.md`. Contracts: AUTO-03, AUTO-06, AUTO-09 ([inventory](../inventory/automations.md)). What the owner sees is in the [guide](../guide/README.md).

## Reading

- `AutomationsViewModel` (owned by `AppState`) polls through `AutomationsPollPolicy`: every 2 s while a run is active or watched, 10 s while the tab is visible, else 60 s. It also reads when the tab appears and after every CLI call. It polls because writes from another process do not fire a `ValueObservation`.
- Every change goes through the CLI (`AutomationsCLI`). The app itself writes only draft-cache rows, its own chats and `UserDefaults`.
- Sidebar badge: recipes that need confirmation, plus runs waiting on `approval` or `ask`, plus unseen failures.

## List

- Sections: Built in, Personal, one per workbench (`AutomationListSections`). A folded section keeps its "1 failed · 1 draft" suffix; the folded ids are in `automations.collapsedSections`.
- A row has the name, the one-line summary, and the trigger with its fact. A failed last run puts its error first, so a cut line still shows it. The right edge shows one state: chip, failed, off, last run, next run.
- Chips: Needs confirmation, Paused (auto grants, or a recipe the app turned off), Can't read, Waiting (background AI is paused, [background-ai-consent.md](background-ai-consent.md)), Blocked (organization policy). Waiting comes first, because that is why the recipe does not run.
- **Summary** is a dual path: without `summary:` the line is the description's first sentence, cut to 60 characters on a word. Go `automations.FallbackSummary`, Swift `AutomationRowSummary.fallback`.
- **Draft rows** (`AutomationDraftRows`) stand at the top of their section: every `automation_draft` conversation with a cached draft that decodes, and every new draft the editor holds in memory. The context id is `<draft id>` or `<draft id>-wb<id>`. A draft of a deleted workbench is not listed.
- A recipe deleted here, whose deletion waits to be pushed, keeps a row at the end of its section ([automations-workbench.md](automations-workbench.md#committing-and-pushing-recipes)).

## Panel

The right side is `AutomationsPanel`: `empty`, `card`, `new`, `template`, `editor`, `deletedRecipe`, `compare`. No step of writing a recipe uses a sheet: the draft column is the confirmation. Only Delete…, and "Run …?" of a `confirm: true` recipe from the palette, are dialogs.

- **New.** "What is it for?" picks Personal or a workbench, once: a recipe never moves between scopes. "How do you want to start?" offers **Describe it in words**, **Watch for something** (Personal only) and the templates of that scope (`AutomationNewChoice.starts`). Each scope keeps its own draft.
- **Card.** **Run Now**, **Edit**, **⋯** (Turn Off / Turn On, Dry Run, Delete…), then the dry run, description, **It may**, **Limits per run**, reports and **History**. An unconfirmed recipe shows **Review…**, which opens the editor; Dry Run stays available there because it is the owner's own press. The recipe text is reached from **Edit**. A built-in has its own card ([built-in-automations.md](built-in-automations.md)).
- **Template** (`AutomationTemplatePanelModel`). See [automations-templates.md](automations-templates.md).

### Editor

- **Chat**, **Form** and **Script** edit one draft in `AutomationEditorCenter`. The panel opens on Chat, or on Form when the provider has no tools.
- The draft column has three steps: what it collects, **Look** (the card of the last dry run, [inbox-card-blocks.md](inbox-card-blocks.md)) and when it runs. ⌥⌘0 hides the column; then the header's **Save…** only shows it again.
- **Form** rewrites the frontmatter and leaves the script byte for byte (`RecipeFrontmatter.splice`). It keeps `artifacts`, `inputs` and `instruction_origin` as they were (`FrontmatterKeptKeys`): a key the form does not edit must be added there, or a form save drops it. Comments inside the frontmatter are lost.
- The form stops over a recipe it cannot read, or whose frontmatter was edited in Script (`AutomationFormModel.paused`): otherwise it would splice its old fields over the owner's text.
- **Chat** is `AutomationEditorChatSurface`. Its key is `automation/<id>` for a saved recipe, or a conversation of type `automation_draft`, kept out of the chat history. Each turn sends the current recipe, and the panel's draft when it differs from the newest cached one. After a turn the column reads the newest cached draft.
- When a draft is saved its row goes at once, and once the chat is idle its conversation is re-keyed to the new automation (`DatabaseEmbeddedChatStore.rekeyConversation`), so **Edit** opens the same chat.

### Save (AUTO-06)

- 500 ms after the text stops changing, the draft goes to a private temp file and through `validate`. The column shows every hashed field of exactly those bytes. A parse error, or a CLI that does not return `fields`, turns every button off.
- A press whose text differs from the validated one checks again instead of saving (`testAuto06_SavePressAfterAnUnflushedEditRechecksInsteadOfSaving`).
- `AutomationDraftFooter` picks the buttons. New, or changed while off: **Save and Turn On** and **Save Turned Off**. Changed while on: **Save and Confirm** and **Save Turned Off**. Unchanged and unconfirmed: **Confirm**, or **Confirm and Turn On** with **Confirm Turned Off**.
- The save runs `save --confirm-hash <shown> --expect-content-hash <loaded>`, then `auto <tool> on --hash <saved>` for each ticked **Keep auto for** box (never ticked by default, `testAuto03_KeepAutoBoxesUncheckedByDefault`), then `enable` as its own call. **Save Turned Off** disables first. When `enable` fails after the save, the recipe stays saved and **Turn On** is offered; nothing is rolled back.
- The footer also warns when a change adds an `llm()` step, when `shell()` runs a command whose scripts can change later, and when a recipe feeds its sources to `llm()` while an auto grant writes outside Watchtower (`AutomationLLMWarning`, the same text as Go's `llmAutoWarning`).
- **Sessions it starts** lists every `session()` and `agent()` of the dry run with its prompt, so an instruction hidden there is read before the save. Without a dry run of this exact text it says so.

### A draft opened from a proposal

**Open Draft** on a pending `save_automation` proposal links the draft to it (`AutomationEditorCenter`). The save goes to the proposal's file and expects the hash the proposal pinned; it is refused before anything is written or disabled when the recipe changed since. When it lands, `actions settle-draft` marks the proposal as applied. Discard, Reload and quitting drop the link and the proposal stays pending. See [agent-actions.md](agent-actions.md).

## Starting a run by hand

- **One gate:** `AutomationRunLauncher` takes every manual run (card, palette, tray, leader keys, workbench header, Inbox, editor). It shows the start form first when the recipe has one.
- **Palette:** **Run Automation…**, ⌃⌘R, the same on every tab. ⌘K stays the Workbench and Chat palette. `QuickRunCatalog` lists every recipe; a row runs when `isRunnable` (Go `Runnable()`) holds and no run is active. Any other row is dimmed, says why, and opens the card.
- **Tray:** the **Run automation** submenu shows the same rows. **Stream Deck:** [stream-deck.md](stream-deck.md).
- A `confirm: true` recipe without a form asks "Run …?" first. With a form, the form is the question.
- **Busy rule:** a change (turn on or off, delete, cancel) is exclusive per automation. A press reserves the card before it reads the automation, hands the reservation to the form, and the card is free while only the form is up.

### Key launcher

- The leader key (default ⌥Space, `automations.leaderKey`, `off` to disable) opens `KeyLauncherPanel`, a non-activating panel. `GlobalHotKeyCenter` is the one shared Carbon dispatcher, also for Quick Capture. A combination without ⌘, ⌃ or ⌥, or one that Watchtower or macOS uses, is refused; one that another app holds is shown as taken and tried again at launch and on change.
- A card's Keys row records one to three letter or digit keys as **physical** key codes, so it works in any layout, without the Accessibility permission.
- `automations.keySequences` maps `<db path>|<automation id>` to the sequence. A duplicate, or a prefix of another sequence either way, is refused. Entries go only when the id is gone from the table: a recipe whose file is missing keeps its sequence, inactive, and a new recipe may take it over.

## Notices

- **Finish notice:** runs started from the palette, the tray, the key launcher or the Stream Deck are watched, and a macOS notification says how each ended. A click opens the run. Runs started elsewhere post none.
- **Failure badge** (`AutomationFailureWatch`): an automation counts while its newest ended run that is not a dry run `failed`, ran out of budget or time, or expired, and the owner has not looked at its card since. Looking means the tab is visible and the app is active. Cancelled never counts. A newer good run clears it.
- **Failure notice:** only for background triggers (`schedule`, `catch_up`, `event`, `reply`, `sync`), at most once per automation in 24 h. A failure inside that window, a run ended by a daemon restart (`interrupted`), one older than 24 h, and one that disabled its automation reach only the badge, and never notify late.
- **Disabled notice:** when the daemon turns a runaway recipe off (`DB.DisableRunawayAutomation`), one "<name> was disabled" per `disabled_at`, whatever started the run. It wins over the failure and the finish notice.
- More than two failure or disabled notices in one read become one summary.
- State is in `UserDefaults` (`automations.failures.*`) by database path and automation id, pruned only when the row is gone from the database. A recipe whose file is missing for a moment keeps its state.

## Start form

A recipe may declare `inputs:`. Every manual run then shows a form first, and the script gets the values as `trigger.input`.

- **Schema** (`internal/automations/inputs.go`): at most 10 fields. `key` is `^[a-z][a-z0-9_]{0,31}$`, `label` at most 60 characters, `type` one of `text`, `textarea`, `select`, `toggle`, `number`. `options` (select only) has 1 to 20 entries of at most 80 characters. A string is at most 4 KiB, all values 16 KiB. A toggle defaults to `false` and cannot be `required`. Unknown keys are parse errors. Built-ins cannot have a form.
- **Runs without a person.** On a `schedule`, `event` or `sync` trigger, or with `inbox:reply`, a `required` field needs a `default`, because nobody is there to fill it. A watch recipe's own run takes no values.
- **Hash.** The form is part of `approval_hash` (only when there is one, so other recipes keep their hash) and appears in `changes`. The values never are.
- **Storage.** `automations.inputs_json` holds the parsed form, written only by the indexer. `automation_runs.input_json` holds the values of one run, defaults included; NULL means none were given.
- **One validator,** `automations.ValidateInput`, for the CLI, `preview`, the hub, the tower's `inbox.act` and the executor. At claim time the executor checks the values against the **snapshot's** form: a mismatch ends the run `failed` with `error_kind = 'input'`, before the script and before any token.
- **Coalescing (AUTO-09).** A run with values never joins a queued one; concurrency still limits how many run at once.
- **Rerun** copies the old run's values unless `--input` is given, and refuses when they no longer fit the form. On the Mac a rerun opens the form prefilled: a value stays only when its key is still there and it still fits. `StartFormPrefill` exists in the app and in the Kit; Go, app and Kit tests share `start_form_prefill_cases.json`.
- **On the Mac** the form is `AutomationStartFormPanel`, a floating panel over any app. A refusal from the CLI stays inline with the typed values. One form at a time: a second manual run, or the leader key, brings the open form forward with "Finish this form first".

### iPhone

- The `workbench` slice carries each automation's `inputs`. All forms of one workbench may take 256 KiB of wire bytes (`maxWorkbenchFormBytes`); a runnable automation past that is sent without its form in state `form_on_mac` and runs only on the Mac. A form the phone cannot read blocks Run.
- `StartFormSheet` opens before `automation_run` is sent and is the confirmation for `confirm: true`. An action made offline is validated when the hub applies it.
- For a recipe with a form the hub always stores the validated object, defaults included, even when the phone sent nothing: `input_json` decides coalescing, so it must not be NULL there. When a required value is missing, an old phone gets `MsgStartFormNeededOnPhone`.
- Inbox **Run Now** uses `api.CardAutomation.Inputs` and `api.ActParams.Input` ([tower-interface.md](tower-interface.md)).

## Limits

- A draft edited only in **Form** or **Script** is in memory until it is saved: it has no row after a relaunch.
- Conversations of abandoned drafts stay in `chat_conversations`, with up to five cached drafts each, clipped mail included.
- `changed_by` knows only saves made by the assistant; a plain `automations save` reads like a hand edit.

## Where the code is

`WatchtowerDesktop/Sources/WatchtowerCore/Services/Automations/` (models and presentation, tested in `Tests/Core`), `WatchtowerDesktop/Sources/Views/Automations/` (views), `WatchtowerDesktop/Sources/App/AutomationStartFormPanel.swift` and `KeyLauncherPanel.swift`, `WatchtowerMobile/Sources/Features/StartForm/`.
