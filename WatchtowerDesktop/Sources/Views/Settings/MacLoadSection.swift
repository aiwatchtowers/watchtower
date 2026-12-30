import DesignKit
import SwiftUI
import WatchtowerCore

/// Settings → General: the switch of the Mac's load, `mac_load.enabled`, and
/// the bottom bar's own. The first is a field like the others: it takes
/// effect on Save, and the daemon notices the file by itself. The second only
/// hides a view of this app: it is applied at once, and means nothing while
/// the saved first one is off.
struct MacLoadSection: View {
    static let title = "Show this Mac's load"
    static let caption = "CPU, memory and disk in Usage, the menu bar popup, on the iPhone and on the Stream Deck."
    static let barTitle = "Show it in the bottom bar"
    static let barCaption = "CPU, RAM and SSD at the bottom of the window, when it is wide enough."

    @Bindable var config: ConfigService
    @AppStorage(MacLoadBarSwitch.key) private var showsInBar = MacLoadBarSwitch.isOnByDefault

    var body: some View {
        Section(MacLoadPresentation.tabTitle) {
            SettingRow(title: Self.title, caption: Self.caption) {
                Toggle(Self.title, isOn: $config.macLoadEnabled).labelsHidden()
            }
            SettingRow(title: Self.barTitle, caption: Self.barCaption) {
                Toggle(Self.barTitle, isOn: $showsInBar).labelsHidden()
            }
            .disabled(!config.savedMacLoadEnabled)
        }
    }
}
