# Desktop style guide

One page for whoever builds a Desktop screen. The kit in `WatchtowerDesktop/Sources/DesignKit/` is the detail; this page says which part to reach for and why. The kit's names are imported into every app file; on a clash with another module, qualify the kit's name (`DesignKit.Surface`). Design and decisions: `docs/superpowers/specs/2026-10-19-desktop-style-guide-design.md`. New screens only; old screens move onto the kit later.

The reference is the app's own good screens: Workbench, Calendar and AI Chat. A screen built from the kit should look like them without you choosing a number.

## Principles

- **Compact by default.** `.controlSize(.small)`, secondary text `.caption`.
- **Panels, not pop-ups.** Detail opens in a resizable side panel (`PanelSplit`). A sheet is only for a short blocking flow: a confirmation, connecting an account, a one-field form. A popover is only a small picker anchored to its control.
- **One readable column.** Long text and feeds keep a maximum width (Chat: 760 pt; the Inbox's card column: 640 pt, `InboxCardColumn.readableWidth`) and centre in wide windows. Exception: Home fills the window in two aligned columns at 3 : 2 (`HomeGridLayout`, Home with switches, owner asks #1073 and #1074): **Waiting for you** over **Workbench** on the left, **Day** spanning rows 1–2 on the right, then, while something is not set up, one **Not set up** card across both columns (two places side by side, at most 15% of Home's visible height while folded, in the default 800 pt window less its status bar; ask #1721), then row 3 with **Learn Watchtower** on the left and **Watchman** over **Numbers** on the right. Without Watchman's block Numbers takes its place, and the whole row when Learn is hidden too. No tile is stretched to a fixed height: each block takes its content's height, Day takes the left column's and scrolls inside, and only the left column's last block or Numbers takes a difference. One column below 900 pt.
- **Structure from space and fills, not lines.** Spacing and a section header separate sections; a soft card fill separates groups. A hairline separates panes, never rows. No `Divider()` between rows, never two in a row.
- **Actions appear where they apply.** Row actions show on hover. At most one prominent action per screen.
- **Empty, loading and error states** use `FeatureEmptyState`, `TabEmptyState` or `ContentAwareEmptyState` (see `docs/features/first-run.md`). One exception: the Workbench tab's `FirstWorkbenchView`, which follows the list of workbenches, not a module's state. Also shared and part of the kit: `SearchField`, `ResizeHandle`, `WriteErrorBanner`.
- **Text styles and semantic colours only.** `.headline` to `.caption2` with `.weight(...)`, `.monospacedDigit()` for changing numbers; `.primary`/`.secondary`/`.tertiary`, `Color.accentColor`, `Surface.*`. No hex or RGB. Status and priority colours come from `Tone`; never pick `.red` yourself.

## Tokens

Use the token, never the number. The scale is closed: a screen that needs a new step adds a token in the same PR. The tokens below (all but `Surface`, which is macOS-only and stays in `DesignKit/`) live in the Kit's `WatchtowerKit/Sources/WatchtowerDesign/`, one copy that `DesignKit` re-exports and the iPhone app reads too; `TokenTests` there pins every value.

| Token | Values |
|---|---|
| `Spacing` | `tight` 2, `small` 4, `compact` 6, `regular` 8, `cozy` 10, `medium` 12, `large` 16, `page` 20, `wide` 24, `hero` 40 (literal `0` is fine) |
| `Radius` | `mark` 4, `control` 6, `row` 8, `container` 10, `bubble` 16, `pill` 18; chips and badges are `Capsule` |
| `Fill` | `rest` 0.04, `card` 0.06, `hover` 0.07 (primary); `selected` 0.12, `on` 0.20 (accent). `ChipTint`: tone at 0.14 with a 0.5 pt stroke at 0.3 |
| `Stroke` | `hairline` 0.5 pt separator, `selection` 1.5 pt accent |
| `Surface` | `detail`, `window`, `text`, `control` |
| `Tone` | `status(_:)` and `priority(_:)` colour map |
| `SyntaxTint` | the Workchat's IDE-style text colours, foreground only at `opacity` 0.7: `ref` accent, `hash` purple, `path` orange, `command` green, `time` teal; dates and clock times use `time`, `PR #N` / `ask #N` use `ref` |
| `PaneWidth` | split side list `sideListMin` 170, `sideListIdeal` 220, `sideListMax` 360 beside `detailMin` 260; `narrowPage` 420 (a centred status page); `gridCardMin` 240, the least card width in an adaptive grid; `pickerSheet` 440, a picker sheet (a search over a list). A readable text column is `ReadableColumn.maxLineWidth` (760) |
| `ListLayout` | a column list: `rowMinHeight` 28, `lineMinHeight` 22 (a progress line above it), `markColumn` 26, `numberColumn` 84, `dateColumn` 104, `textColumn` 190, `progressBar` 160; a picker sheet's list `pickerListHeight` 300; a tree list indents at most `maxIndentLevels` 6 levels, `Spacing.large` each |
| `IconSize` | `stateDot` 7, `chevron` 8, `header` 14, `composer` 16, `composerLarge` 24, `tile` 26 |
| `StripButton` | the session strip: `width` 108 (every button), `doubleWidth` (two of them and their gap: the armed Watchman button), `iconWidth` 28 and `iconDoubleWidth` (the same pair in a split pane) |
| `Tracking` | `caps` 0.6 (small uppercase labels) |
| `Motion` | `toggle` (`.snappy` 0.15 s), `panel` (`.easeInOut` 0.2 s) |

Shadows exist only on floating buttons (`FloatingButtonLabel`).

## Components

| Component | Replaces | Use it for |
|---|---|---|
| `.buttonStyle(.kitPrimary)` | `.borderedProminent` | the one prominent action of a screen or popover |
| `.kitSecondary` | `.bordered` | ordinary actions: card fill, hover fill. `KitButtonMetrics` is the size table shared by the soft and destructive buttons |
| `.kitQuiet` | `.borderless`, `.plain` text buttons | low-emphasis text actions; `KitQuietButtonStyle(truncates: true)` where a long name may be cut. By convention (no lint rule) new code uses `.kitQuiet` / `.kitSecondary` instead of `.borderless` / `.plain` |
| `.kitDestructive` | red bordered buttons | delete, discard; confirm first |
| `.kitIcon(isOn:)` | icon buttons | header and toolbar icon buttons, toggled or not |
| `ScreenHelpButton` | — | the menu's "?": help with the tab beside it. There is one, in the window's menu column; a tab never adds its own, only its questions in `ScreenHelpTable` |
| `KitSegmentedPicker` | `Picker` with `.segmented` | pick one of 2–5 values in the Workbench header's capsule with exactly one segment on: `KitSegmentedPicker(title: "Range", selection: $range, segments: [KitSegment(value: .day, title: "Day"), KitSegment(value: .week, title: "Week")])`. `title` is the group's VoiceOver label, not drawn |
| `SegmentedToggleStyle` | — | the multi-toggle header style: a capsule of independent `Toggle`s via `.toggleStyle(SegmentedToggleStyle(...))`, managing each hover yourself; a new view toggle uses `KitStripToggle`, which wraps it |
| `KitPaneHeader` | a hand-built title `HStack` on top of a pane | a pane's title row, the Workbench's (`WorkbenchTitleRow`) and the Inbox card pane's: `KitPaneHeader { name } center: { tabs } trailing: { … }`. The center slot sits at a lower layout priority than the leading one, so with `.fixedSize()` tabs and icons inside a narrow pane truncates the name first, never a tab. It sets no button style and draws no divider |
| `KitPaneStrip` | a hand-built caption bar on top of a pane | the slim bar over a pane's working area (the Workbench session strip, the Inbox card pane's status bar): `KitPaneStrip { dot, crumbs } trailing: { toggles, buttons }`, caption text at the small control size. The pane puts a `Divider()` under it |
| `KitStripToggle` | `Toggle` + `SegmentedToggleStyle` + a hover `@State` | one view toggle with its own hover: `KitStripToggle("Board", systemImage: "rectangle.split.3x1", isOn: $board, help: "Show the board")`. A row of them shares one `.segmentCapsule()`; a lone one wraps its own. A single exclusive choice is `KitSegmentedPicker`. `width: StripButton.width` fixes a lone one's width, capsule included |
| `.kitStrip(width:tint:)` | a hand-drawn capsule button or menu | a button or a menu (`.menuStyle(.button)`) beside lone `KitStripToggle`s, at a `StripButton` width; `tint` colours it (the armed Watchman button) |
| `Chip`, `CountBadge`, `OutlineTag` | hand-drawn capsules | status or priority chip; count badge; outlined tag. Four recipes kept apart on purpose (merging would change pixels) |
| `MenuLabel` | default `Menu` chrome | the label of a menu or read-only value in a panel |
| `SectionHeader` | bold `Text` plus `Divider()` | the title of a section, with optional count |
| `.card(selected:fill:)` | `GroupBox`, ad-hoc rounded backgrounds | a group on a soft fill (`Fill.card` by default) with a hairline or selection outline, both in one row-radius shape. A card whose fill depends on its state passes `fill: nil` and keeps its own `background` (the board card) |
| `.kitRow(isSelected:)` | rows separated by dividers | list rows: hover fill, selection fill, row radius. A new recipe, not the side panel's tab row (`panelTab(isSelected:)`) |
| `.textFieldStyle(.kit)` | `.roundedBorder` | text fields. The `.kit` field ignores `controlSize` (always body size) |
| `SettingsSection`, `SettingRow` | `Form`, `LabeledContent`, bare `Toggle` | settings blocks of new windows; toggles become small switches |
| `PanelSplit` (with `PanelSplitWidth`; `PanelResizeHandle` is its drag handle) | sheets and pop-ups for detail | main content plus a resizable side panel, side by side (not the Workbench's overlay panel) |
| `panelSurface()`, `panelListStyle()`, `panelTab(isSelected:)` | stock list chrome | side-panel lists and tabs |
| `PanelAskRow`, `PanelSessionRow` (with `PanelDot` / `PanelDotView`), `PanelFoldButton` (`Views/Shared/PanelRows`) | hand-built list rows and folds | the rows of a panel list, shared by the Workbench sessions panel and the Inbox list: a waiting row (kind symbol, title, meta, next step in its tint, context; its buttons only while selected), a session-style row (dot column, title, details line with a trailing slot) and a "▸ N closed" or "▸ N more threads" fold |
| `detailBackground()` | a bare or window-coloured tab background | the root of a new tab: it sits on the detail surface |
| `.popoverSurface()` | custom popover backgrounds | the body of a popover |
| `FloatingButtonLabel` | one-off shadows | "Jump to latest" style floating buttons |

![colours](shots/catalog-colours.png)
![spacing](shots/catalog-spacing.png)
![typography](shots/catalog-typography.png)

![actions](shots/catalog-actions.png)
![workbench-header](shots/workbench-header.png)
![workbench-panel-parts](shots/workbench-panel-parts.png)
![workbench-board-cards](shots/workbench-board-cards.png)
![sessions-panel](shots/sessions-panel.png)
![chat-rows](shots/chat-rows.png)
![calendar-rows](shots/calendar-rows.png)
![inputs](shots/catalog-inputs.png)
![settings](shots/catalog-settings.png)
![panels](shots/catalog-panels.png)

The design gallery shows every token and component, one page per kind (colours, spacing, radius, strokes, typography, icons, motion, actions, selection, inputs, display, containers, settings, panels, popover). Run `make design-gallery`: it is a separate window and is never part of the app. `make desktop-shots DESKTOP_SHOTS=<dir>` renders the pages as `catalog-<page>` shots. A new kit component adds itself to a catalog page in `Sources/DesignKitCatalog/`.

## Lint rules

New code under `Sources/Views/` and `Sources/App/` (not `DesignKit/`) fails `make lint-swift` on these. There is no inline `swiftlint:disable` for them: `scripts/kit-lint-guard.sh`, run by `make lint-swift` and by CI, fails on any `swiftlint:disable` (including `:next`, `:this`, `:previous`) there that names a `kit_` rule or `all`. Existing code is in the baseline.

| Rule id | Forbids | Why |
|---|---|---|
| `kit_no_form` | `Form { }` | stock grouped forms look foreign; use `SettingsSection` / `SettingRow` |
| `kit_no_groupbox` | `GroupBox` | hard stock chrome; use `.card()` or `SettingsSection` |
| `kit_no_stock_buttons` | `.buttonStyle(.bordered)`, `.borderedProminent` | clumsy next to the app; use the `.kit*` styles |
| `kit_no_segmented_picker` | `.pickerStyle(.segmented)` | use `KitSegmentedPicker` (single choice), or a menu `Picker` |
| `kit_no_rounded_field` | `.textFieldStyle(.roundedBorder)` | use `.textFieldStyle(.kit)` |
| `kit_no_raw_metrics` | numeric literals in `.padding`, `spacing:`, `cornerRadius:`, `.cornerRadius(…)`, `.font(.system(size:))` | eleven paddings and ten radii is how screens drift; use `Spacing`, `Radius`, `IconSize` |
| `kit_no_color_opacity` | `Color.x.opacity(0.n)` fills and tints | use `Fill` and `ChipTint` (the view `.opacity` for dimming is fine) |
| `kit_no_rgb_color` | `Color(red:)`, `Color(hex)`, `NSColor(calibratedRed:)` | semantic system colours adapt to light and dark |
| `kit_no_symbol_pulse` | a repeating `.symbolEffect(…)` (`.pulse` and its like without `value:`, or `.repeating`; one-shot effects and symbol swaps are fine). Covers all of `Sources/`, DesignKit too, and ChatUI | each frame lays out the window on the main thread for as long as it runs; use `PulsingSymbol`, which the render server animates |
| `kit_no_bound_placeholder` | `if text.isEmpty { Text(…).allowsHitTesting(false) }` over a field | dictated text is not in the binding yet, so it is drawn over the placeholder; use `EditorPlaceholder` (ChatUI) |

Lint cannot see layout. Reviewers also check: panels not pop-ups, one prominent action, no row dividers, empty states present.

## See your screen

Every new screen is looked at before it merges.

1. Register it in `DesignShotCatalog` (`WatchtowerDesktop/Tests/DesignShots/`) on fixture data (`acme`, `example.com`, never live data).
2. Run `make desktop-shots DESKTOP_SHOTS=<dir>`. It writes `<name>-light.png` and `<name>-dark.png`.
3. Open both PNGs and look: soft fills, no hard borders, nothing stock-looking, nothing clipped.
4. Attach them to the PR. A new window also goes to the owner as a review ask with its shots before merge.

PNGs can be produced via `make desktop-shots DESKTOP_SHOTS=<dir>`. The lint baseline is regenerated with `scripts/swiftlint-baseline.sh && make lint-swift`, only when absorbing legacy code, never to hide new violations. The script refuses a baseline that gains any violation the old one did not have (it lists them and leaves the file alone); a new rule that deliberately absorbs legacy hits passes `--allow-new <rule-id>` (repeatable) for that rule only.
