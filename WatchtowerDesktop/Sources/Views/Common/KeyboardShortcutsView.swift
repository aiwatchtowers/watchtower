import SwiftUI
import WatchtowerCore

/// Help › Keyboard Shortcuts (issue #288): `KeyboardShortcutCatalog`, one
/// section per area, and the automation leader as it is set now (spec
/// §3.2; it can be changed or off, so it is not in the static catalog).
struct KeyboardShortcutsView: View {
    static let sceneID = "keyboard-shortcuts"

    /// The window's scene has no environment; the app-wide state is read directly.
    private var leader: KeyCombo? { AppState.shared.automationKeys?.leaderStatus.combo }

    var body: some View {
        List {
            if let leader {
                Section("Automation Keys") {
                    entryRow(keys: "\(leader.display), then keys",
                             action: "Start an automation by the keys set on its card, from anywhere in macOS")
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
