import Foundation
import WatchtowerCore

/// A screen that covers a workbench's workspace area while it is open — the
/// Clean Up screen (board #1107), Project setup (#2731, Agent Settings
/// before it, board #1150) or the workbench's Decisions (board #2640). One
/// at a time per workbench; page state in memory only, never a
/// `WorkspacePane` or a `WorkspaceLayout` value.
enum WorkbenchPageScreen: Equatable {
    case cleanUp
    case projectSetup
    case decisions

    /// The title row's crumb (`<title> ✕`); Project setup has its own strip.
    var title: String {
        switch self {
        case .cleanUp: "Clean Up"
        case .projectSetup: "Project setup"
        case .decisions: "Decisions"
        }
    }
}

/// Project setup's sections, top to bottom (#2731 §4.3).
enum ProjectSetupSection: CaseIterable, Equatable {
    case workflow
    case board
    case worktrees
    case watchman

    var title: String {
        switch self {
        case .workflow: "Workflow"
        case .board: "Board"
        case .worktrees: "Worktrees"
        case .watchman: "Watchman"
        }
    }
}

extension WorkbenchesViewModel {
    /// The screen covering workbench `projectID`'s workspace, if any.
    func pageScreen(projectID: Int64) -> WorkbenchPageScreen? {
        if cleanupScreenOpen(projectID: projectID) { return .cleanUp }
        if projectSetupScreens.contains(projectID) { return .projectSetup }
        if decisionsScreens.contains(projectID) { return .decisions }
        return nil
    }

    /// Whether a screen covers workbench `projectID`'s workspace: no
    /// terminal behind it takes the keyboard, no title-row tab is on.
    func pageCovered(projectID: Int64) -> Bool {
        pageScreen(projectID: projectID) != nil
    }

    /// The ⋯ menus' Project Setup…, the Watchman strip's gear and the
    /// Board's Columns…: the screen covers the workspace, in place of
    /// another page screen; `section` is where it scrolls to.
    func openProjectSetup(projectID: Int64, section: ProjectSetupSection? = nil) {
        closeCleanupScreen(projectID: projectID)
        decisionsScreens.remove(projectID)
        projectSetupScreens.insert(projectID)
        projectSetupSections[projectID] = section
    }

    /// The section Project setup was opened at, once.
    func takeProjectSetupSection(projectID: Int64) -> ProjectSetupSection? {
        projectSetupSections.removeValue(forKey: projectID)
    }

    /// Project setup's ✕ Back to the feed: the screen closes onto the
    /// Watchman tab.
    func backToTheFeed(projectID: Int64) {
        closePageScreen(projectID: projectID)
        var updated = layout(projectID: projectID)
        updated.showWorkbenchView(.console)
        beginSwitch(projectID: projectID)
        setLayout(updated, projectID: projectID)
    }

    /// The sessions panel's Decisions: the workbench-wide list covers the
    /// workspace, in place of another page screen that was open.
    func openDecisionsScreen(projectID: Int64) {
        closeCleanupScreen(projectID: projectID)
        projectSetupScreens.remove(projectID)
        decisionsScreens.insert(projectID)
    }

    /// The crumb's ✕, a title-row segment, a session put on screen: the
    /// workspace shows again as it was.
    func closePageScreen(projectID: Int64) {
        closeCleanupScreen(projectID: projectID)
        projectSetupScreens.remove(projectID)
        projectSetupSections[projectID] = nil
        decisionsScreens.remove(projectID)
    }
}
