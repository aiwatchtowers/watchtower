import Foundation
import WatchtowerCore
import WatchtowerInterface

/// The Mac's load in the app (mac load spec §5): Usage → This Mac and the
/// tray popup's line.
extension AppState {
    /// It asks through a tower client of its own. Each read is made again by
    /// itself every 2 s, so a stopped or slow daemon must not move the state
    /// of the Inbox's client, drop its connection or restart the daemon. A
    /// test run never reaches a daemon.
    func makeMacLoadModel() -> MacLoadModel {
        guard ProcessInfo.processInfo.environment["XCTestConfigurationFilePath"] == nil else {
            return MacLoadModel(get: { nil }, history: { _ in nil })
        }
        let client = TowerClient(
            transport: SocketTransport { Constants.activeWorkspaceDir() },
            clock: ContinuousClock(), restartDaemon: nil, startDaemon: nil
        )
        let model = MacLoadModel(
            get: { await client.readAside(.macLoadGet, params: MacLoadGetRequest()) },
            history: { await client.readAside(.macLoadHistory, params: MacLoadHistoryRequest(period: $0.rawValue)) }
        )
        dropMacLoadWhenSwitchedOff(model)
        return model
    }

    /// Forgets the kept charts when the switch is saved as off, whether or
    /// not a view shows them then.
    func dropMacLoadWhenSwitchedOff(_ model: MacLoadModel) {
        withObservationTracking {
            _ = sharedConfig.savedMacLoadEnabled
        } onChange: {
            Task { @MainActor [weak self, weak model] in
                guard let self, let model else { return }
                if !self.sharedConfig.savedMacLoadEnabled { model.drop() }
                self.dropMacLoadWhenSwitchedOff(model)
            }
        }
    }

    /// Usage → This Mac, or Plans while the switch is off.
    func openMacLoad() {
        let tab = UsageView.Tab.thisMac.shown(macLoad: sharedConfig.savedMacLoadEnabled)
        UserDefaults.standard.set(tab.rawValue, forKey: UsageView.selectedTabKey)
        selectedDestination = .usage
    }

    /// A click on the tray line: the deck key's navigation, in the main window.
    func openMacLoadFromTray(closePopup: () -> Void, showWindow: () -> Void) {
        closePopup()
        showWindow()
        NotificationDelegate.routeNavigation("mac_load", appState: self)
    }
}
