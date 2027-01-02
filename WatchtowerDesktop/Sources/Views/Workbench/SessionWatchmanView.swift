import DesignKit
import SwiftUI
import WatchtowerCore

/// The body of a session's Watchman view (`.sessionWatchman`): the line left for the owner in its terminal, if any,
/// over the chat with Watchman and its side panel (`WatchmanSessionView`, spec 2026-12-09-watchman-mode §4). A session
/// with no goal keeps its terminal and Workchat; a view left open over one shows the plain look: who has it and every
/// armed target over it, each with its link.
struct SessionWatchmanView: View {
    let vm: WorkbenchesViewModel
    let projectID: Int64
    let sessionID: Int64

    var body: some View {
        let state = vm.watchman?.armedState(sessionID: sessionID) ?? .unarmed
        VStack(spacing: 0) {
            if let center = vm.terminalCenter, let session = vm.session(sessionID, projectID: projectID) {
                SessionLineHint(center: center, session: session, asks: vm.asks, heldBy: state)
            }
            // Armed with no goal: the plain look at once. Not armed: a session whose goal was reached and given
            // back, whose report stays here; its model shows the plain look itself when it finds no goal.
            if let watchman = vm.watchman, state.goal != nil || state.arming == .none {
                // The pane of a session stays when two goals change places; the view over it is the goal's.
                let model = WatchmanSessionView.model(watchman, session: sessionID)
                WatchmanSessionView(vm: vm, center: watchman, projectID: projectID, sessionID: sessionID, state: state,
                                    model: model)
                    .id(ObjectIdentifier(model))
            } else {
                WatchmanLegacyPane(state: state,
                                   openJournal: vm.watchman?.openJournal.map { open in { open(sessionID) } }) {
                    vm.showTargetOnBoard($0, projectID: projectID)
                }
            }
        }
    }
}
