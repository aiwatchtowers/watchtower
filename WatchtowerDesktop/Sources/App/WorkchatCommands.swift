import AppKit
import SwiftUI
import WatchtowerCore

/// The View menu's Show Terminal / Show Workchat (#711): ⌃` swaps the
/// session on screen between its terminal and its Workchat, in place. One
/// item, titled by the mode it switches to; on only while a workbench page
/// shows a session (the Workbench menu's scene value, `WorkbenchMenuContext`).
struct WorkchatCommands: Commands {
    @FocusedValue(\.workbenchMenu) private var context
    /// Off while the welcome tour covers the main window.
    let appState: AppState

    /// The terminal or Workchat pane ⌃` swaps out (`workchatTogglePane`);
    /// nil without one, while the Go to… palette is open, or when ⌃` would
    /// change nothing on screen.
    private var sessionPane: WorkspacePane? {
        guard let context, !context.paletteOpen, let projectID = context.vm.selectedWorkbenchID else { return nil }
        return context.vm.workchatTogglePane(projectID: projectID)
    }

    /// Why the item is off when Watchman has the session on screen.
    private var heldHelp: String {
        guard let context, !context.paletteOpen, let projectID = context.vm.selectedWorkbenchID else { return "" }
        return context.vm.workchatToggleHelp(projectID: projectID)
    }

    var body: some Commands {
        CommandGroup(after: .toolbar) {
            Button(sessionPane?.isWorkchat == true ? "Show Terminal" : "Show Workchat") {
                guard let context, WorkbenchCommands.pageTakesKeys(NSApp.keyWindow),
                      let projectID = context.vm.selectedWorkbenchID else { return }
                context.vm.toggleWorkchat(projectID: projectID)
            }
            .keyboardShortcut("`", modifiers: .control)
            .disabled(sessionPane == nil || !appState.mainCommandsEnabled)
            .help(heldHelp)
        }
    }
}
