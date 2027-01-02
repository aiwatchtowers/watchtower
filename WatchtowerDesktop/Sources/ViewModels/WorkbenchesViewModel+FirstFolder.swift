import Foundation

/// The first workbench (quiet start spec §2.5): while there is none, the tab
/// explains what one is, and only the explanation's own Choose Folder… opens
/// the macOS panel.
extension WorkbenchesViewModel {
    /// Where the owner asks for a workbench.
    enum WorkbenchEntry: CaseIterable {
        /// Open Folder… of the list header and of the switcher.
        case openFolder
        /// Choose Folder… on the explanation.
        case chooseFolderButton
    }

    enum WorkbenchStep: Equatable {
        case explain, openPanel
    }

    /// There is no workbench, and that was read, not assumed.
    var explainsFirstWorkbench: Bool { listWasRead && summaries.isEmpty }

    /// The page of an empty or unread list says why itself, and has the
    /// button: the list beside it repeats neither.
    var pageShowsError: Bool { summaries.isEmpty && selectedStandalone == nil }

    /// The one way from a button to a new workbench's panel.
    func addWorkbench(from entry: WorkbenchEntry, openPanel: () -> Void) {
        if addWorkbench(from: entry) == .openPanel { openPanel() }
    }

    /// What the press does. For `.explain` the explanation is already on screen.
    func addWorkbench(from entry: WorkbenchEntry) -> WorkbenchStep {
        guard summaries.isEmpty, entry != .chooseFolderButton else { return .openPanel }
        showFirstWorkbenchExplanation()
        return .explain
    }

    /// Try of Workbench or of Watchman: a terminal without a workbench would
    /// otherwise cover the explanation. Nothing happens once there is a workbench.
    func showFirstWorkbenchExplanation(forWatchman: Bool = false) {
        guard summaries.isEmpty else { return }
        selectedStandaloneID = nil
        if forWatchman { explainsForWatchman = true }
    }

    /// The Watchman line answers one press of its Try, so it goes with the page.
    func explanationDisappeared() {
        explainsForWatchman = false
    }
}
