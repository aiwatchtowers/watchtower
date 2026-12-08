import SwiftUI
import WatchtowerCore

/// Help › Keyboard Shortcuts (issue #288): `KeyboardShortcutCatalog`, one
/// section per area, and the automation leader as it is set now (spec
/// §3.2; it can be changed, taken by another app or off, so it is not in
/// the static catalog; off, it is not listed).
struct KeyboardShortcutsView: View {
    static let sceneID = "keyboard-shortcuts"

    @Environment(AppState.self) private var appState: AppState?

    var body: some View {
        List {
            if let status = appState?.automationKeys?.leaderStatus, let leader = status.combo {
                Section("Automation Keys") {
                    entryRow(keys: "\(leader.display), then keys", action: Self.leaderAction(status))
                }
            }
            ForEach(KeyboardShortcutCatalog.areas) { area in
                Section(area.title) {
                    if let note = area.note {
                        Text(note)
                            .font(.caption)
                            .foregroundStyle(.secondary)
                    }
                    ForEach(area.entries) { entry in
                        entryRow(keys: entry.keys, action: entry.action)
                    }
                }
            }
        }
        .textSelection(.enabled)
        .frame(minWidth: 480, minHeight: 400)
    }

    /// The leader line's action; a taken or refused leader says so (it does not work until changed).
    static func leaderAction(_ status: LeaderStatus) -> String {
        let action = "Start an automation by the keys set on its card, from anywhere in macOS"
        switch status {
        case .taken: return action + " — taken by another app now; change it in Settings › General"
        case let .refused(_, error): return action + " — \(error.lowercasedMessage) now; change it in Settings › General"
        case .active, .off: return action
        }
    }

    private func entryRow(keys: String, action: String) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: Spacing.medium) {
            Text(keys)
                .font(.body.monospaced())
                .frame(width: 150, alignment: .leading)
            Text(action)
                .frame(maxWidth: .infinity, alignment: .leading)
        }
        .accessibilityElement(children: .combine)
    }
}
