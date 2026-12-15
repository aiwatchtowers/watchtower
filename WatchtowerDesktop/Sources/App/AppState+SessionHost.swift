import Foundation
import WatchtowerCore

extension AppState {
    /// Connects the terminals to this build's session host (board #496), started when
    /// none serves the socket. Sessions run only there: when it cannot be reached, a
    /// session's launch tries once more and otherwise shows the reason in its pane.
    func startSessionHost() {
        // In the per-user temp folder, never TMPDIR (#3134, PROJ-20): a CLI
        // inside an agent session has no TMPDIR and must reach this host.
        let socket = SessionHostPaths.hostSocketPath(bundleID: Constants.bundleID)
        terminalCenter.legacySessionHosts = SessionHostPaths
            .legacySocketPaths(bundleID: Constants.bundleID, primary: socket, processTempDir: NSTemporaryDirectory())
            .map { SessionHostClient(socketPath: $0) { nil } }
        terminalCenter.startSessionHost { SessionHostClient(socketPath: socket) { Constants.findCLIPath() } }
    }
}
