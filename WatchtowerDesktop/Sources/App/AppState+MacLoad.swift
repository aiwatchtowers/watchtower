import Foundation
import WatchtowerCore
import WatchtowerInterface

extension MacLoadModel {
    /// A model that asks through a tower client of its own. Each read is made
    /// again by itself every 2 s, so a stopped or slow daemon must not move
    /// the state of the Inbox's client, drop its connection or restart the
    /// daemon.
    static func over(_ transport: any TowerTransport, clock: any Clock<Duration> = ContinuousClock()) -> MacLoadModel {
        let client = TowerClient(transport: transport, clock: clock, restartDaemon: nil, startDaemon: nil)
        return MacLoadModel(
            clock: clock,
            get: { await client.readAside(.macLoadGet, params: MacLoadGetRequest()) },
            history: { await client.readAside(.macLoadHistory, params: MacLoadHistoryRequest(period: $0.rawValue)) }
        )
    }
}

/// The Mac's load in the app (mac load spec §5): Usage → This Mac, the tray
/// popup's card and the bottom bar.
extension AppState {
    /// A test run never reaches a daemon.
    func makeMacLoadModel() -> MacLoadModel {
        guard ProcessInfo.processInfo.environment["XCTestConfigurationFilePath"] == nil else {
            return MacLoadModel(get: { nil }, history: { _ in nil })
        }
        let model = MacLoadModel.over(SocketTransport { Constants.activeWorkspaceDir() })
        followMacLoadSwitch(model)
        return model
    }

    /// Tells the model the saved switch, now and after each change of it,
    /// whether or not a view shows the load then.
    func followMacLoadSwitch(_ model: MacLoadModel) {
        let saved = withObservationTracking {
            sharedConfig.savedMacLoadEnabled
        } onChange: {
            Task { @MainActor [weak self, weak model] in
                guard let self, let model else { return }
                self.followMacLoadSwitch(model)
            }
        }
        model.setSaved(on: saved)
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
