import Foundation
import WatchtowerCore

/// The agent browser beside a session (#3215): where its panel may open by itself, and
/// the ask its sign-in came with.
extension WorkbenchesViewModel {
    /// Only where a new ask opens by itself (`openNewAsk`): the session is on the selected
    /// workbench's screen with room beside its terminal, and in a split the other pane may
    /// be covered. Behind an ask that is there.
    func browserOpening(_ sessionID: Int64, projectID: Int64) -> BrowserPanelModel.Opening {
        guard selectedWorkbenchID == projectID, asks.roomySessions.contains(sessionID),
              layout(projectID: projectID).showsSession(sessionID),
              !drawsDrawerInSplit(projectID: projectID) || mayOpenInSplit(sessionID: sessionID, projectID: projectID) else { return .no }
        let shown = asks.drawerAsk(projectID: projectID)?.sessionID ?? asks.drawerClosedList(projectID: projectID)?.sessionID
        return shown == sessionID ? .behind : .inFront
    }

    /// Done or Cancel in the panel answers the ask the agent waits with, the way its Quick
    /// buttons do. Nil when that ask is settled, also by somebody who was first: that answer
    /// stays. Else why it is still open. `ref` comes from the agent: only an ask of its own
    /// session with the sign-in question is answered.
    func answerSignin(_ ref: String, _ end: BrowserSignin.State, sessionID: Int64, projectID: Int64) async -> String? {
        guard ref.hasPrefix("ask:"), let id = Int64(ref.dropFirst("ask:".count)) else {
            return "it is not a question of this session"
        }
        do {
            guard let ask = try await asks.linkedAsk(askID: id, projectID: projectID), ask.isOpen else { return nil }
            guard ask.sessionID == sessionID, ask.payload.questions.contains(where: { $0.id == Self.signinQuestion }) else {
                return "it does not ask about this sign-in"
            }
            let label = end == .done ? "Done" : "Cancel"
            switch await asks.answer(ask, with: .quick(label: label, questionID: Self.signinQuestion)) {
            case .delivered, .busy, .notOpen: return nil
            case let .invalid(reason), let .failed(reason): return reason
            }
        } catch {
            return error.localizedDescription
        }
    }

    /// The question of a sign-in, as Go files it (`internal/agentbrowser/card.go`).
    private static let signinQuestion = "signin"
}
