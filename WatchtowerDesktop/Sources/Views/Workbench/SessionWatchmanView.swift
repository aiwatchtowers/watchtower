import SwiftUI
import WatchtowerCore

/// The body of a session's Watchman view (`.sessionWatchman`): for now only
/// who has the session, under the line left for the owner in its terminal,
/// if any; its tabs come with the next task of
/// spec 2026-12-09-watchman-mode.
struct SessionWatchmanView: View {
    let vm: WorkbenchesViewModel
    let projectID: Int64
    let sessionID: Int64

    var body: some View {
        VStack(spacing: 0) {
            if let center = vm.terminalCenter, let session = vm.session(sessionID, projectID: projectID) {
                SessionLineHint(center: center, session: session, asks: vm.asks, withWatchman: true)
            }
            Label(WatchmanArmingCopy.paneTitle, systemImage: WatchmanStyle.icon)
                .foregroundStyle(.secondary)
                .frame(maxWidth: .infinity, maxHeight: .infinity)
        }
    }
}
