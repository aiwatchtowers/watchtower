import SwiftUI
import WatchtowerCore

/// The tuning panel on the view model: the workbench's tuning session
/// (`tuneSession`) and its Workchat, embedded as Branch review embeds the
/// reviewed session's (`ReviewAgentChatPanel`). A finished
/// `propose_tuning_edit` in the Workchat, or the end of its turn, reloads
/// the coach's proposals.
struct TuningPanelHost: View {
    let vm: WorkbenchesViewModel
    let projectID: Int64

    var body: some View {
        let state = vm.tuningPanelState(projectID: projectID) ?? .starting
        TuningSessionPanel(
            state: state,
            agent: agent,
            hasStoredSession: vm.savedTuningSession(projectID: projectID) != nil,
            onOpenTerminal: { id in Task { await vm.showTerminal(sessionID: id, projectID: projectID) } },
            onNewSession: { Task { await vm.newTuningSession(projectID: projectID) } },
            onTune: { Task { await vm.tuneSession(projectID: projectID) } },
            onRetry: { Task { await vm.retryTuning(projectID: projectID) } },
            workchat: { id in
                SessionChatView(vm: vm, sessionID: id, projectID: projectID, hostPane: .analytics,
                                composerFocus: nil, composerAutoFocus: false)
                    .id(id)
                    // After the pane appeared its feed store exists (the view's own state object).
                    .task(id: id) {
                        guard let store = vm.feedStores[id] else { return }
                        for await live in store.$live.values { vm.tuningFeedChanged(live, sessionID: id) }
                    }
            }
        )
        .task(id: notRunningID(state)) {
            guard let id = notRunningID(state) else { return }
            await vm.checkTuningFinished(projectID: projectID, sessionID: id)
        }
    }

    private func notRunningID(_ state: TuningPanelState) -> Int64? {
        if case let .notRunning(id) = state { return id }
        return nil
    }

    private var agent: String? {
        guard let id = vm.tuningShownSessionID(projectID: projectID) else { return nil }
        return vm.session(id, projectID: projectID)?.kind.agent?.displayName
    }
}
