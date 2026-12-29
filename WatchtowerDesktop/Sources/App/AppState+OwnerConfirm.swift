import AppKit
import GRDB
import WatchtowerCore

/// The process's one owner-confirm server (AGENT-07, board #568).
@MainActor
private enum OwnerConfirmHost {
    static var attempted = false
    static var server: OwnerConfirmServer?
}

/// The process's agent browsers; nil while another app serves them.
@MainActor
enum AgentBrowserHome {
    /// The process tries once, whether that try works or not.
    @MainActor
    final class OnlyTry {
        private var isTaken = false

        /// True the first time alone.
        func take() -> Bool {
            defer { isTaken = true }
            return !isTaken
        }
    }

    static let onlyTry = OnlyTry()
    fileprivate(set) static var host: BrowserHost? {
        didSet { panels.host = host }
    }
    static let panels = BrowserPanelCenter()
}

/// Whether this process serves the owner-confirm socket.
enum OwnerConfirmSocket {
    case untried, served, notServed
}

extension AppState {
    /// The owner-confirm socket, the agent browser's, then the session host —
    /// all before the workbenches: their reattach waits for the session host.
    func startHostServices(dbPool: DatabasePool) {
        ownerConfirmTried(served: startOwnerConfirm(databasePath: dbPool.path))
        startAgentBrowser(dbPool: dbPool)
        startSessionHost()
    }

    /// Serves the agent browser to `watchtower browser`. A second app of the
    /// same workspace runs none: the commands keep reaching the first. Once per
    /// process, from whichever comes first: onboarding, whose connect assistant
    /// has a browser too, or the main window.
    func startAgentBrowser(dbPool: DatabasePool) {
        guard agentBrowserTry.take() else { return }
        if let serveAgentBrowserOverride { return serveAgentBrowserOverride(dbPool) }
        let host = BrowserHost(dbPath: dbPool.path, store: BrowserGrantStore(pool: dbPool))
        do {
            try host.start()
            AgentBrowserHome.host = host
            _ = NotificationCenter.default.addObserver(
                forName: NSApplication.willTerminateNotification, object: nil, queue: .main
            ) { _ in
                MainActor.assumeIsolated { host.stop() }
            }
        } catch BrowserSocketServer.ServerError.alreadyServed {
            BrowserSocketServer.log.notice("agent browser: another Watchtower serves this workspace, this one runs none")
        } catch {
            BrowserSocketServer.log.error("agent browser: not started: \(String(describing: error))")
        }
    }

    /// Serves the workspace's owner-confirm socket (AGENT-07, board #568): an
    /// owner-only CLI gesture run outside the Desktop waits for the owner's
    /// click in `OwnerConfirmWindow`. Without it such a gesture is refused,
    /// so a socket another process already serves is shown to the owner.
    /// Once per process; whether this process serves it.
    func startOwnerConfirm(databasePath: String) -> Bool {
        guard !OwnerConfirmHost.attempted else { return OwnerConfirmHost.server != nil }
        OwnerConfirmHost.attempted = true
        let path = OwnerConfirmServer.socketPath(databasePath: databasePath)
        let server = OwnerConfirmServer(path: path) { OwnerConfirmWindow.present($0) }
        do {
            try server.start()
            OwnerConfirmHost.server = server
            // The socket file goes with the app.
            _ = NotificationCenter.default.addObserver(
                forName: NSApplication.willTerminateNotification, object: nil, queue: .main
            ) { _ in
                MainActor.assumeIsolated { server.stop() }
            }
        } catch OwnerConfirmServer.ServerError.anotherServer {
            OwnerConfirmWindow.notice(
                title: "Another program serves Watchtower's confirmation socket",
                message: "Something other than this app is listening on \(path). Commands such as "
                    + "`watchtower actions approve` run from a terminal will be refused until it stops "
                    + "and Watchtower is reopened. If you did not start another copy of Watchtower, "
                    + "quit the program holding the socket."
            )
        } catch {
            print("[OwnerConfirm] not serving the confirmation socket: \(error)")
        }
        return OwnerConfirmHost.server != nil
    }
}
