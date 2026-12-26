# iPhone Duo — two columns on the inner display (design, stage B)

Target #3380 (stage B of #3374). Scope A+B was agreed in ask #2836; stage C (#3386) stays in the backlog.

- Mockup: [index.html](index.html) (open it in a browser; 1 px = 1 pt on the Duo). The same mockup is on a private canvas: https://claude.ai/artifact/3QvE7XM3ewHnz5dtvBb8MW
- Rows, chips and cards are drawn from today's views (the tour shots of the inner display); only the layout changes. All data is fake.

## What changes

1. **Inner display, landscape (951 × 669 pt): two columns** in Inbox, Chats and Workbench. A list column of about 340 pt on the left, the opened item on the right. The tapped row stays highlighted; the right side has no back button.
2. **Workbench:** the left column is the workbench screen (Sessions / Board / Automations); "‹" goes back to the list of workbenches inside the left column. A session, a target or an ask opens on the right.
3. **Chat stays readable:** the conversation and its composer are a centred column of at most ~560 pt, not 900 pt wide.
4. **Nothing selected:** the right side shows a one-line hint ("Pick a chat", "Pick a card", "Pick a session"). The first row never opens by itself.
5. **Inner display, portrait (669 pt wide):** one column; the opened item fills the screen and a sidebar button slides the list over it, as on an iPad. The system chooses the tab bar or rail.
6. **Outer display (466 pt) and every other iPhone:** unchanged, one column with a back button. Folding keeps the opened item: the right column becomes the pushed screen; unfolding puts it back on the right.

## Unchanged

Apps stays one column. Onboarding, sheets, the recorder and settings are as they are. The tab bar / rail is the system's (iOS 18 `TabView`); we do not draw our own.

## Notes for the spec

- Implementation idea: `NavigationSplitView` per tab, bound to the existing `AppNavigation` paths so deeplinks keep working; the iPhone compact width collapses it to today's stack.
- Inner portrait was not run on the simulator yet (it needs a Device Hub rotation); it is checked before the spec.
