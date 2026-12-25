import Foundation
import Security
import SwiftUI
import WatchtowerCore

/// What Settings › General shows for answering from the Stream Deck (spec
/// 2026-12-25 Stream Deck answers §7). On means `StreamDeckKeyStore` has a key.
@MainActor
@Observable
final class StreamDeckSwitch {
    nonisolated static let installedPluginFolder = FileManager.default.homeDirectoryForCurrentUser.appendingPathComponent(
        "Library/Application Support/com.elgato.StreamDeck/Plugins/com.watchtower.deck.sdPlugin")

    private(set) var isOn: Bool
    private(set) var error: String?

    private let keys: StreamDeckKeyStore
    private let pluginFolder: URL
    private let fileExists: (String) -> Bool

    init(
        keys: StreamDeckKeyStore,
        pluginFolder: URL = StreamDeckSwitch.installedPluginFolder,
        fileExists: @escaping (String) -> Bool = { FileManager.default.fileExists(atPath: $0) }
    ) {
        self.keys = keys
        self.pluginFolder = pluginFolder
        self.fileExists = fileExists
        isOn = keys.keyID != nil
    }

    /// Over the defaults and the keychain `StreamDeckAnswerReceiver` reads.
    static func live() -> StreamDeckSwitch {
        StreamDeckSwitch(keys: StreamDeckKeyStore(defaults: .standard, keychain: LoginKeychain()) { NSLog("%@", $0) })
    }

    /// Without the plugin the switch does nothing, so it shows only to turn it off.
    var isShown: Bool { isOn || fileExists(pluginFolder.path) }

    /// Reads the switch and tries its key, without a macOS dialog.
    func refresh() {
        isOn = keys.keyID != nil
        do {
            _ = try keys.key()
            error = nil
        } catch {
            self.error = "Could not read the key from the Keychain. Turn this off and on again."
        }
    }

    func set(_ on: Bool) {
        error = nil
        if on {
            do {
                try keys.turnOn()
            } catch {
                self.error = "Could not save the key in the Keychain: \(Self.reason(error))"
            }
        } else {
            keys.turnOff()
        }
        isOn = keys.keyID != nil
    }

    /// macOS's words for a Keychain status; no key material either way.
    private static func reason(_ error: any Error) -> String {
        guard case let StreamDeckKeyError.keychain(status) = error else { return error.localizedDescription }
        return SecCopyErrorMessageString(status, nil) as String? ?? "error \(status)"
    }
}

/// The "Stream Deck" section of the General form, shown when the plugin is
/// installed or the switch is on.
struct StreamDeckSection: View {
    @State private var model = StreamDeckSwitch.live()

    var body: some View {
        if model.isShown {
            Section("Stream Deck") {
                StreamDeckContent(isOn: model.isOn, error: model.error, onChange: model.set)
            }
            .onAppear(perform: model.refresh)
        }
    }
}

/// The section's rows as drawn: the toggle, its caption and, under it, what
/// went wrong with the key.
struct StreamDeckContent: View {
    static let title = "Answer asks from the Stream Deck"
    static let caption = "macOS asks once after each start of the Stream Deck software. "
        + "Press Allow, not Always Allow. If you pressed Always Allow, turn this off and on again."

    let isOn: Bool
    let error: String?
    let onChange: (Bool) -> Void

    var body: some View {
        Toggle(Self.title, isOn: Binding(get: { isOn }, set: onChange))
        VStack(alignment: .leading, spacing: Spacing.small) {
            Text(Self.caption)
                .foregroundStyle(.secondary)
            if let error {
                Text(error)
                    .foregroundStyle(Tone.warning)
            }
        }
        .font(.caption)
    }
}
