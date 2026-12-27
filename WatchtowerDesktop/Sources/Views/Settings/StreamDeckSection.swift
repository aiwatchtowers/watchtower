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
    /// Stored, not asked on each draw: Observation cannot see the file system.
    private(set) var isInstalled: Bool
    /// A failed write stays until the next switch action; a read error until
    /// the key reads again.
    var error: String? { writeError ?? readError }
    private var writeError: String?
    private var readError: String?

    private let keys: StreamDeckKeyStore
    private let pluginFolder: URL
    private let fileExists: (String) -> Bool
    private let log: (String) -> Void

    init(
        keys: StreamDeckKeyStore,
        log: @escaping (String) -> Void,
        pluginFolder: URL = StreamDeckSwitch.installedPluginFolder,
        fileExists: @escaping (String) -> Bool = { FileManager.default.fileExists(atPath: $0) }
    ) {
        self.keys = keys
        self.pluginFolder = pluginFolder
        self.fileExists = fileExists
        self.log = log
        isOn = keys.keyID != nil
        isInstalled = fileExists(pluginFolder.path)
    }

    /// The app's one switch, over the defaults and the keychain
    /// `StreamDeckAnswerReceiver` reads.
    static let live: StreamDeckSwitch = {
        let log: (String) -> Void = { NSLog("%@", $0) }
        return StreamDeckSwitch(
            keys: StreamDeckKeyStore(defaults: .standard, keychain: LoginKeychain(), log: log), log: log)
    }()

    /// Without the plugin the switch does nothing, so it shows only to turn it off.
    var isShown: Bool { isOn || isInstalled }

    /// Looks for the plugin, reads the switch and, when it is on, tries its
    /// key without a macOS dialog. That replaces a key other programs can read,
    /// or turns the switch off when it cannot, so the switch is read after it.
    func refresh() {
        isInstalled = fileExists(pluginFolder.path)
        defer { isOn = keys.keyID != nil }
        do {
            _ = try keys.key() // reads no Keychain when off
            readError = nil
        } catch StreamDeckKeyError.replaced {
            log("Stream Deck: other programs could read the key, so it was not used")
            readError = nil
        } catch {
            log("Stream Deck: could not read the key: \(error)")
            readError = "Could not read the key from the Keychain. Turn this off and on again."
        }
    }

    func set(_ on: Bool) {
        writeError = nil
        readError = nil
        if on {
            do {
                try keys.turnOn()
            } catch {
                log("Stream Deck: could not save the key: \(error)")
                writeError = "Could not save the key in the Keychain: \(Self.reason(error))"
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
/// installed or the switch is on. It draws nothing while hidden, so the form
/// calls `model.refresh()`, not the section.
struct StreamDeckSection: View {
    let model: StreamDeckSwitch

    var body: some View {
        if model.isShown {
            Section("Stream Deck") {
                StreamDeckContent(isOn: model.isOn, error: model.error, onChange: model.set)
            }
        }
    }
}

/// The section's rows as drawn: the toggle, its caption and, under it, what
/// went wrong with the key.
struct StreamDeckContent: View {
    static let title =
        "Answer asks, approve reviews, allow agents' requests and run automations from the Stream Deck"
    static let caption = "macOS asks once after each start of the Stream Deck software. "
        + "Press Allow, not Always Allow. If you press Always Allow, Watchtower makes a new key and asks again."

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
