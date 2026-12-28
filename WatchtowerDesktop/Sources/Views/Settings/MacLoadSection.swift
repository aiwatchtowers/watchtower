import DesignKit
import SwiftUI
import WatchtowerCore

/// Settings → General: the switch of the Mac's load, `mac_load.enabled`.
/// Like the other fields it takes effect on Save; the daemon notices the
/// file by itself.
struct MacLoadSection: View {
    static let title = "Show this Mac's load"
    static let caption = "CPU, memory and disk in Usage, the menu bar popup, on the iPhone and on the Stream Deck."

    @Bindable var config: ConfigService

    var body: some View {
        Section(MacLoadPresentation.tabTitle) {
            SettingRow(title: Self.title, caption: Self.caption) {
                Toggle(Self.title, isOn: $config.macLoadEnabled).labelsHidden()
            }
        }
    }
}
