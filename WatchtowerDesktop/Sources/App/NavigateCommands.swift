import SwiftUI

/// The menu bar's Navigate menu (code navigation in the workbench).
///
/// A `Commands` of its own, not inline in `WatchtowerApp.body`: a
/// `CommandMenu` content closure runs while the App body is evaluated, so
/// reading `OpenQuicklyCenter.keyWorkbench` / `keyRoot` and the navigation
/// history there re-ran the whole App body — every scene rebuilt, a root
/// update pushed into every open window — on each key-window switch and
/// code jump.
struct NavigateCommands: Commands {
    let appState: AppState

    // Only while a workbench window is key (spec §10, ruling R36):
    // `keyWorkbench` is the workbench on screen while its window (or
    // its Open Quickly panel) is key. Inside Monaco these chords reach
    // the menu because the page drops its own.
    var body: some Commands {
        CommandMenu("Navigate") {
            let navigation = appState.codeNavigationCenter
            let shown = appState.openQuicklyCenter.keyWorkbench
            let shownRoot = appState.openQuicklyCenter.keyRoot
            Button("Open Quickly…") { appState.openQuicklyCenter.present(scope: .all) }
                .keyboardShortcut("o", modifiers: [.command, .shift])
                .disabled(shown == nil || !appState.mainCommandsEnabled)
            Button("Find in Workbench…") { appState.openQuicklyCenter.present(scope: .text) }
                .keyboardShortcut("f", modifiers: [.command, .shift])
                .disabled(shown == nil || !appState.mainCommandsEnabled)
            Divider()
            Button("Go to Definition") {
                if let shownRoot { Task { await navigation.goToDefinitionAtCursor(root: shownRoot) } }
            }
            .keyboardShortcut("j", modifiers: [.control, .command])
            .disabled(shown == nil || !appState.mainCommandsEnabled)
            Button("Show All Usages") {
                let usages = appState.codeUsagesCenter
                if let shownRoot { Task { await usages.showUsagesAtCursor(root: shownRoot) } }
            }
            .keyboardShortcut("u", modifiers: [.shift, .command])
            .disabled(shown == nil || !appState.mainCommandsEnabled)
            // ⌘I typed in the editor never reaches here: the page
            // consumes it and posts `askAI` itself.
            Button("Ask AI") {
                let questions = appState.codeQuestionCenter
                if let shown { Task { await questions.askAIFromMenu(project: shown) } }
            }
            .keyboardShortcut("i", modifiers: .command)
            .disabled(shown == nil || !appState.mainCommandsEnabled)
            Button("File Symbols…") { if let shownRoot { navigation.showFileSymbols(root: shownRoot) } }
                .keyboardShortcut("6", modifiers: .control)
                .disabled(shown == nil || !appState.mainCommandsEnabled)
            Button("Back") { if let shownRoot { navigation.goBack(root: shownRoot) } }
                .keyboardShortcut(.leftArrow, modifiers: [.control, .command])
                .disabled(!navigation.canGoBack(root: shownRoot) || !appState.mainCommandsEnabled)
            Button("Forward") { if let shownRoot { navigation.goForward(root: shownRoot) } }
                .keyboardShortcut(.rightArrow, modifiers: [.control, .command])
                .disabled(!navigation.canGoForward(root: shownRoot) || !appState.mainCommandsEnabled)
        }
    }
}
