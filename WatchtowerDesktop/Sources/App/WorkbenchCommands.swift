import AppKit
import SwiftUI
import WatchtowerCore

/// What the Workbench menu acts on (issue #288). The Workbench tab
/// publishes it as a scene value, so the menu is on only while that tab is
/// in the key window; on other tabs and windows it is greyed out and its
/// chords stay theirs (⌘K is AI Chat's Search Chats there).
@MainActor
struct WorkbenchMenuContext {
    let vm: WorkbenchesViewModel
    /// The Go to… palette is open: nothing changes the page behind it.
    var paletteOpen = false
    let openGoTo: () -> Void

    /// ⌘T and ⌘1…⌘9 act on a workbench page.
    var canUseSessionKeys: Bool { !paletteOpen && vm.hasWorkbenchPage }
    var canTogglePanel: Bool { !paletteOpen }
    /// ⌘[ (board #743): while the workbench list is off screen.
    var canGoBack: Bool { !paletteOpen && vm.canShowAllWorkbenches }
    var panelToggleTitle: String { vm.panelVisible ? "Hide Sessions Panel" : "Show Sessions Panel" }

    enum BackAction: Equatable {
        case popSubagent, showAllWorkbenches
    }

    /// What ⌘[ does (#711): the focused session chat pane's open subagent
    /// pops first; without one, the page goes back to the workbench list.
    static func backAction(popAvailable: Bool, paletteOpen: Bool, canShowAll: Bool) -> BackAction? {
        guard !paletteOpen else { return nil }
        if popAvailable { return .popSubagent }
        return canShowAll ? .showAllWorkbenches : nil
    }

    func backAction(popAvailable: Bool) -> BackAction? {
        Self.backAction(popAvailable: popAvailable, paletteOpen: paletteOpen, canShowAll: vm.canShowAllWorkbenches)
    }
}

private struct WorkbenchMenuContextKey: FocusedValueKey {
    typealias Value = WorkbenchMenuContext
}

/// What the Workbench menu's panel item acts on while the Inbox is in front
/// (Inbox redesign spec §2 "Keys"): the Inbox publishes it as a scene value,
/// so ⌥⌘S hides or shows its list panel there.
@MainActor
struct InboxMenuContext {
    let vm: ActionStripViewModel

    var panelToggleTitle: String { vm.listPanelHidden ? "Show List Panel" : "Hide List Panel" }
}

private struct InboxMenuContextKey: FocusedValueKey {
    typealias Value = InboxMenuContext
}

/// The one ⌥⌘S item: its title and target follow the page in front — the
/// sessions panel on a workbench, the list panel on the Inbox — and it is
/// disabled elsewhere. One item and one chord, so nothing clashes.
@MainActor
struct PanelToggleItem {
    let title: String
    /// Nil: the item is disabled.
    let toggle: (() -> Void)?

    var isEnabled: Bool { toggle != nil }

    static func current(workbench: WorkbenchMenuContext?, inbox: InboxMenuContext?) -> Self {
        if let workbench {
            let vm = workbench.vm
            return Self(title: workbench.panelToggleTitle,
                        toggle: workbench.canTogglePanel ? { vm.panelVisible.toggle() } : nil)
        }
        if let inbox {
            let vm = inbox.vm
            return Self(title: inbox.panelToggleTitle) { vm.listPanelHidden.toggle() }
        }
        return Self(title: "Show Sessions Panel", toggle: nil)
    }
}

/// Published by the focused session chat pane while a subagent is open in
/// it: pops one level (⌘[ through View → Back, `ItemShortcutCommands`).
private struct SessionChatPopKey: FocusedValueKey {
    typealias Value = () -> Void
}

extension FocusedValues {
    var workbenchMenu: WorkbenchMenuContext? {
        get { self[WorkbenchMenuContextKey.self] }
        set { self[WorkbenchMenuContextKey.self] = newValue }
    }

    var inboxMenu: InboxMenuContext? {
        get { self[InboxMenuContextKey.self] }
        set { self[InboxMenuContextKey.self] = newValue }
    }

    var sessionChatPop: (() -> Void)? {
        get { self[SessionChatPopKey.self] }
        set { self[SessionChatPopKey.self] = newValue }
    }
}

/// The menu bar's Workbench menu (issue #288): the workbench page's chords,
/// so macOS prints each next to its item. The only binding of each chord —
/// the title row keeps its buttons, without shortcuts.
struct WorkbenchCommands: Commands {
    @FocusedValue(\.workbenchMenu) private var context
    @FocusedValue(\.inboxMenu) private var inbox
    let appState: AppState

    /// The page's chords act only while its window itself is key: a sheet
    /// or alert over it, or a panel (Open Quickly, a popover), keeps them —
    /// as the title row's hidden buttons did. Checked when the chord fires:
    /// the menu's enabled state is not re-read on key-window changes.
    static func pageTakesKeys(_ keyWindow: NSWindow?) -> Bool {
        guard let keyWindow else { return false }
        return !keyWindow.isSheet && keyWindow.attachedSheet == nil && !(keyWindow is NSPanel)
    }

    /// ⌘T and ⇧⌘T: on while the Workbench tab shows a workbench page and
    /// the Go to… palette is closed — one rule, so the two never disagree.
    static func sessionKeysEnabled(_ context: WorkbenchMenuContext?) -> Bool {
        context?.canUseSessionKeys == true
    }

    /// ⇧⌘T (spec 2026-11-27 workbench shell session): a plain terminal in
    /// the workbench on screen; nothing without one.
    static func newTerminal(_ context: WorkbenchMenuContext) async {
        await context.vm.newShellOnPage()
    }

    private func onPage(_ action: (WorkbenchMenuContext) -> Void) {
        guard let context, Self.pageTakesKeys(NSApp.keyWindow) else { return }
        action(context)
    }

    var body: some Commands {
        CommandMenu("Workbench") {
            Button("New Session") {
                onPage { context in Task { await context.vm.newSessionOnPage() } }
            }
            .keyboardShortcut("t", modifiers: .command)
            .disabled(!Self.sessionKeysEnabled(context))
            .disabled(!appState.mainCommandsEnabled)
            Button("New Terminal") {
                onPage { context in Task { await Self.newTerminal(context) } }
            }
            .keyboardShortcut("t", modifiers: [.command, .shift])
            .disabled(!Self.sessionKeysEnabled(context))
            .disabled(!appState.mainCommandsEnabled)
            // Inside the Files editor Monaco keeps ⌘K and ⌘[ (the page
            // consumes them before the menu sees them).
            Button("Go to…") { onPage { $0.openGoTo() } }
                .keyboardShortcut("k", modifiers: .command)
                .disabled(context == nil)
                .disabled(!appState.mainCommandsEnabled)
            // The page in front's panel: a workbench's sessions, the Inbox's list.
            let panel = PanelToggleItem.current(workbench: context, inbox: inbox)
            Button(panel.title) {
                guard Self.pageTakesKeys(NSApp.keyWindow) else { return }
                PanelToggleItem.current(workbench: context, inbox: inbox).toggle?()
            }
            .keyboardShortcut("s", modifiers: [.command, .option])
            .disabled(!panel.isEnabled)
            .disabled(!appState.mainCommandsEnabled)
            // ⌘[ (Back) and ⌘1…⌘9 (Go to Item) are the View menu's shared
            // items (`ItemShortcutCommands`, spec 2026-10-26 §4, §5.4).
            Divider()
            // Board #412: the one key that may take the keyboard from the
            // terminal — the owner's explicit chord; the bare A stays the
            // page's (`WorkbenchTitleRowKeys.pressOnPage`). Gated on the key
            // window's workbench, as the Navigate menu is (ruling R36).
            Button("Show Waiting for You") { _ = appState.workbenchesViewModel?.openStackFromKeyboard() }
                .keyboardShortcut("a", modifiers: [.control, .command])
                .disabled(appState.workbenchesViewModel?.canShowWaitingStack(
                    shownID: appState.openQuicklyCenter.keyWorkbench?.id
                ) != true)
                .disabled(!appState.mainCommandsEnabled)
        }
    }
}

/// Help menu additions, after the stock Help search and app help.
struct HelpCommands: Commands {
    let appState: AppState
    @Environment(\.openWindow) private var openWindow

    var body: some Commands {
        CommandGroup(after: .help) {
            // While the welcome tour is up only Welcome to Watchtower stays on.
            let enabled = appState.mainCommandsEnabled
            Button("Ask Watchtower…") { appState.askWatchtower() }
                .keyboardShortcut("/", modifiers: .command)
                .disabled(!enabled)
            Button("Watchtower User Guide") { NSWorkspace.shared.open(GuideLinks.readme) }
                .disabled(!enabled)
            Button(ReportProblemCopy.menu) { appState.reportProblem() }
                .disabled(!enabled)
            Button("Welcome to Watchtower") { appState.openWelcomeTour() }
                .disabled(!appState.canOpenWelcomeTour)
            Button("Keyboard Shortcuts") { openWindow(id: KeyboardShortcutsView.sceneID) }
                .disabled(!enabled)
        }
    }
}
