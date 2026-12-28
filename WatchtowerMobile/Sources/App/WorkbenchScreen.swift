import Foundation

/// One screen on the Workbench tab's stack (iPhone Duo spec §4). The path is typed so it can be split into the
/// workbench (the list column) and the screens above it (the detail column) and joined again on a fold.
enum WorkbenchScreen: Hashable {
    case workbench(WorkbenchRoute)
    case target(BoardTargetRoute)
    case session(SessionRoute)
    case sessionChat(SessionChatRoute)
    case ask(AskRoute)
    /// The workbench's project setup screen.
    case setup(workbenchID: Int64)

    /// The screen a plain route names; a screen stays itself; nil for a route the Workbench tab does not show.
    init?(_ route: some Hashable) {
        switch route {
        case let screen as Self: self = screen
        case let route as WorkbenchRoute: self = .workbench(route)
        case let route as BoardTargetRoute: self = .target(route)
        case let route as SessionRoute: self = .session(route)
        case let route as SessionChatRoute: self = .sessionChat(route)
        case let route as AskRoute: self = .ask(route)
        default: return nil
        }
    }

    /// Whether the screen is a workbench: the only one the list column holds.
    var isWorkbench: Bool {
        if case .workbench = self { return true }
        return false
    }
}
