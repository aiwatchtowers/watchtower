import SwiftUI
import WatchtowerCore

/// The body of a session's Watchman view (`.sessionWatchman`): for now only
/// who has the session; its tabs come with the next task of
/// spec 2026-12-09-watchman-mode.
struct SessionWatchmanView: View {
    var body: some View {
        Label(WatchmanArmingCopy.paneTitle, systemImage: WatchmanStyle.icon)
            .foregroundStyle(.secondary)
            .frame(maxWidth: .infinity, maxHeight: .infinity)
    }
}
