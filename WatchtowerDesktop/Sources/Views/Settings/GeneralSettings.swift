import SwiftUI
import WatchtowerCore

/// General tab — app-wide preferences that belong to no single feature:
/// the assistant language (`digest.language`), the automation leader key,
/// answering from the Stream Deck and showing this Mac's load.
struct GeneralSettings: View {
    @Bindable var config: ConfigService

    var body: some View {
        Form {
            Section("Assistant") {
                AssistantLanguageField(selection: Binding(
                    // Absent key = what the Go pipelines use, not the macOS
                    // default: only onboarding writes that one.
                    get: { config.digestLanguage ?? AssistantLanguageCatalog.fallbackName },
                    set: { config.digestLanguage = $0 }
                ))
                Text(AssistantLanguageText.caption)
                    .font(.caption)
                    .foregroundStyle(.secondary)
            }
            AutomationLeaderKeySection()
            StreamDeckSection(model: .live)
            MacLoadSection(config: config)
        }
        .formStyle(.grouped)
        // On the form, which is there while the Stream Deck section is not:
        // the plugin is installed outside the app.
        .onAppear { StreamDeckSwitch.live.refresh() }
        .onReceive(NotificationCenter.default.publisher(for: NSApplication.didBecomeActiveNotification)) { _ in
            StreamDeckSwitch.live.refresh()
        }
        .padding(.horizontal)
        .padding(.top, 4)
        .safeAreaInset(edge: .bottom) { ConfigSaveBar(config: config) }
    }
}
