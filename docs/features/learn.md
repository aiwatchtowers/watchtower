# Learn Watchtower

Home's **Learn Watchtower** block shows up to three feature cards the owner has not seen. The cards are written in the user guide, and what the owner has seen is kept in `learn_seen`. Contract: LEARN-01 ([learn.md](../inventory/learn.md)). Spec: [Home zones](../superpowers/specs/2026-10-19-home-zones-design.md) §9.

## What the owner sees

- The block shows the cards side by side, the number new to the owner and **See all ›**, which opens the list of every card. A card has one button: **Show me** for a `nav:` card, else the label of its action, **Read more** without one (`LearnZoneView.buttonTitle`). The block has no **Got it**.
- When every card is seen, the block hides and **Learn Watchtower** joins the links line, opening the same list. A failed or empty catalog shows neither.
- In the list, an unseen card has its main button and **Got it**; a seen one has **Show again**. Cards new in the running version come first with a **NEW IN X.Y** badge. A card that replaces one the owner saw shows **UPDATED IN X.Y**.
- A card in use says "In use" instead of **Show again**, because the next read would record it again; `LearnCenter.showAgain` ignores it too.

## Cards live in the guide

- A card is a `<!-- learn` block right under the `##` or `###` heading it teaches. Format and rules: [WRITING.md](../guide/WRITING.md) "Learn cards".
- `parse` in `docs/guide/guide.go` moves each block to `Section.Cards` and out of `Section.Text`. So the knowledge index (source `guide`), the chat's guide search and `TestFeaturePagesUnder8KB` never see cards. A block inside a code fence is text. `Hash()` still covers the raw bytes.
- An unclosed block stays in the text, and `internal/learn` reports it (`guide.HasStrayCardOpen`).
- `internal/learn` checks every card (`Load`) and reports all errors at once; `TestGuideCardsValid` fails CI on a bad one. It checks the keys, unique kebab-case ids, areas, levels and kinds, `since` (`X.Y.Z` or `next`), the lengths, and that `changed` comes only with `replaces`.
- **Retired ids are never used again.** An id is retired when a `replaces` names it or when it is in `internal/learn/retired.txt` (lines `<old> <new>`, for a replacing card that was deleted later). The file must be well formed, with each old id once and no loops.
- The JSON `replaces` of a card is its own list expanded back through that file: C replaces B, with `A B` in the file, gives B and A. The Desktop reads it as it is.
- `watchtower guide learn [--json]` (`cmd/guide.go`) needs no config and no database. It prints `cards` and `retired`; empty optional fields are `""` or `[]`. `TestGuideLearnJSONKeys` pins the keys.
- A release replaces every `since: next` with its version and warns about a new `##` section without a card (`.claude/commands/release.md`). The warning never blocks.

## Actions

| Card action | What the button does |
|---|---|
| `nav:<screen>` | `openNavLink`. A hidden screen opens nothing, and the card still counts as seen |
| `connect:<source>` | `openAccountConnection` (`imap` opens email, `confluence` opens Jira's settings) |
| `turnOn:<featureID>` | `turnOnFeatureFromEmptyState`; the id is a registry feature with a switch |
| `chat:<prompt>` | The help chat popup with the prompt filled in; a draft there is kept |
| `hotkey:<name>` | Shows the key, from the `hotkeys` table |
| none | Opens the guide at the card's page and anchor (`GuideLinks`) |

`navScreens` in `internal/learn/vocab.go` is a Go-Swift dual path: the raw values of `SidebarDestination` plus `InboxRoute.aliasHosts`. Keep both sides in step.

## Seen state

- `learn_seen` has `item_id` (the key), `how` (`got_it`, `action` or `in_use`) and `seen_at` (UTC, ISO 8601, seconds).
- Only the Desktop writes it: `LearnQueries.markSeen` with `INSERT OR IGNORE`; **Show again** deletes the row. The main button records `action`.
- A row whose id is no longer in the guide is ignored and stays. So never change a shipped id.

## Order and selection

- `LearnSelector` is pure. Order: new and updated cards, then the areas of the onboarding goals, then the other areas in their fixed order, then level, then cards whose requirement is met, then guide order.
- The block takes one card per area, unless only one area is left. The list shows the new cards first, then a section per area.

## Signals: a card of a feature in use

- A card with `done_when` is recorded `in_use` when its signal is true, and it never shows. An updated card shows anyway: the change is the point.
- **Dual path.** `learn.Signals` (Go, `TestSignalsPinned`) and `LearnSignal` (Swift, `LearnModelTests.testSignalListPinned`) hold the same twelve values.
- From rows, in one read (`LearnQueries.rowSignals`):
  - `meeting.recorded`: a `meeting_transcripts` row.
  - `chat.used`: an owner message in a main chat (`context_type IS NULL`); embedded chats do not count.
  - `workbench.bound`: a `projects` row.
  - `reaction.used`: a `reaction_commands` row with status `dispatched`. The `skipped` rows of the first seed never count.
  - `automation.created`: an `automations` row with origin `owner`.
  - `confluence.connected`: an enabled Confluence row in `ext_sources`.
- From app state:
  - `memory.on`: only after the features loaded.
  - `calendar.connected`, `jira.connected`, `linear.connected`: from `ConnectedSources.fetch`. Never use the sidebar's value, which says "connected" when a read fails: a signal writes a row that stays.
  - `iphone.paired`: linked phones.
  - `dictation.used`: `learn.dictationUsed` in `UserDefaults`, set by `DictationMicController` when a field grows after its mic started macOS dictation.

## Loading

- `LearnCenter` on `AppState` runs `guide learn --json` once per launch through `ProcessCLIRunner`. A failed load or an empty catalog hides the block. The load is one task per launch: a restart waits for it and does not cancel it.
- It computes again when a table in `LearnQueries.observedTables` changes, every 30 s, and when the goals, the disabled features or the linked phones change.

## Version policy

- `LearnVersionPolicy` keeps three values per workspace (the name of the database folder): `learn.lastVersion.<ws>`, `learn.newAfter.<ws>` (the version the update came from) and `learn.newSince.<ws>` (when the update was first seen). The NEW badge lasts 14 days or until the card is seen.
- A fresh install, where onboarding was not finished before this launch, has nothing new. "Finished before" is the local step at init, or the profile `reconcileOnboarding` restores it from.
- The first launch with Learn on an install that was already set up counts as an update from X.(Y-1).0.
- A version that does not parse (a plain `dev`) acts as a fresh install and writes nothing. A `git describe` version, such as `v0.25.0-3-gabc`, counts as its release.

## Where the code is

- Go: `docs/guide/guide.go`, `internal/learn/`, `cmd/guide.go`.
- `WatchtowerCore`: `Models/Learn.swift`, `Services/LearnSelector.swift`, `Services/LearnVersionPolicy.swift`, `Services/LearnInputs.swift` (signals, met requirements, `LearnPrimary`), `Database/Queries/LearnQueries.swift`.
- App: `Services/LearnCenter.swift`, `App/AppState+Learn.swift`.
- Views in `Views/Home/`: `LearnZoneView.swift` (the block), `LinksZoneView.swift` (the link, by `HomeContent.showsLearnLink`), `LearnAllSheet.swift` (the one list sheet both open). `LearnText.styled` renders a card's inline Markdown.

## Limits

- Area sections in the list do not say which area belongs to a goal.
- No signal says that the owner opened an Inbox filter.
