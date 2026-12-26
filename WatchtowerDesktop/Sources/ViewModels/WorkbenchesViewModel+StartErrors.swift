import Foundation
import WatchtowerCore

/// The reason an automation's `session()` reports as `launch_failed`
/// (`AutomationSessionCenter`).
extension WorkbenchesViewModel.TargetStartError: LocalizedError {
    var errorDescription: String? {
        switch self {
        case .notOnBoard: "The target is not on any workbench board."
        case .inProgress: "A start for this target is still running."
        case let .failed(message): message
        case let .agentNotFound(agent): AgentChoicePresentation.notInstalledHint(agent)
        case let .unsupportedAgent(raw): TerminalSession.Kind.unsupportedMessage(raw)
        case .cleaningUp: "The session is being cleaned up."
        case .closingElsewhere: "This session is being closed from your iPhone."
        case .closedElsewhere: "This session was closed."
        }
    }
}
