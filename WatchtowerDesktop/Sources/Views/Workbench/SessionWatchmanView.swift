import DesignKit
import SwiftUI
import WatchtowerCore

/// The body of a session's Watchman view (`.sessionWatchman`): for now only
/// who has the session, under the line left for the owner in its terminal,
/// if any, and every armed target over it with a link to each; its tabs come
/// with the next task of spec 2026-12-09-watchman-mode.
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
            VStack(spacing: Spacing.regular) {
                Label(WatchmanArmingCopy.paneTitle, systemImage: WatchmanStyle.icon)
                    .foregroundStyle(.secondary)
                if !state.targets.isEmpty {
                    Text(WatchmanArmingCopy.viaTargetHelp(targets: state.targets, direct: state.ownRow))
                        .font(.callout)
                        .foregroundStyle(.secondary)
                        .multilineTextAlignment(.center)
                        .fixedSize(horizontal: false, vertical: true)
                    ForEach(state.targets, id: \.self) { target in
                        Button(WatchmanArmingCopy.openTarget(target)) {
                            vm.showTargetOnBoard(target, projectID: projectID)
                        }
                        .buttonStyle(.link)
                    }
                }
            }
            .padding(Spacing.regular)
            .frame(maxWidth: .infinity, maxHeight: .infinity)
        }
    }
}
