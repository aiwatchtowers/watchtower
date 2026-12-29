import Foundation
import SwiftUI
import WatchtowerCore

/// What Settings › General shows for answering from the Stream Deck (spec
/// 2026-12-25 Stream Deck answers §7). On means `StreamDeckKeyStore` has a key.
@MainActor
@Observable
final class StreamDeckSwitch {
    nonisolated static let installedPluginFolder = FileManager.default.homeDirectoryForCurrentUser.appendingPathComponent(
        "Library/Application Support/com.elgato.StreamDeck/Plugins/com.watchtower.deck.sdPlugin")

    /// The oldest plugin that works with this app. Raise it only when an older
    /// one stops working, not at each plugin version.
    static let minimumPlugin = "0.6.0.0"

    private(set) var isOn: Bool
    /// Stored, not asked on each draw: Observation cannot see the file system.
    private(set) var isInstalled: Bool
    private(set) var pluginIsOld: Bool

    /// Every line that holds; none hides another. The refusal is the sign that
    /// a program asked for the key.
    var error: String? {
        var lines: [String] = []
        if keys.listenerFailed { lines.append("Could not start. Turn this off and on.") }
        if pluginIsOld { lines.append("The Stream Deck plugin is old. Build and install it again.") }
        if let refusal = keys.lastRefusal {
            let time = refusal.at.formatted(date: .abbreviated, time: .shortened)
            lines.append("Watchtower did not give the key to a program at \(time): it is not the Stream Deck plugin "
                + "Watchtower knows. If the deck does not work, update Watchtower and the plugin.")
        }
        return lines.isEmpty ? nil : lines.joined(separator: "\n")
    }

    private let keys: StreamDeckKeyStore
    private let pluginFolder: URL
    private let fileExists: (String) -> Bool
    private let readFile: (String) -> Data?

    init(
        keys: StreamDeckKeyStore,
        pluginFolder: URL = StreamDeckSwitch.installedPluginFolder,
        fileExists: @escaping (String) -> Bool = { FileManager.default.fileExists(atPath: $0) },
        readFile: @escaping (String) -> Data? = { FileManager.default.contents(atPath: $0) }
    ) {
        self.keys = keys
        self.pluginFolder = pluginFolder
        self.fileExists = fileExists
        self.readFile = readFile
        isOn = keys.keyID != nil
        isInstalled = fileExists(pluginFolder.path)
        pluginIsOld = Self.isOld(manifest: readFile(Self.manifestPath(pluginFolder)))
    }

    /// The app's one switch, over the store `StreamDeckAnswerReceiver` reads.
    static let live = StreamDeckSwitch(keys: StreamDeckKeyStore.live)

    /// Without the plugin the switch does nothing, so it shows only to turn it off.
    var isShown: Bool { isOn || isInstalled }

    /// Looks for the plugin and its version, and reads the switch.
    func refresh() {
        isInstalled = fileExists(pluginFolder.path)
        pluginIsOld = Self.isOld(manifest: readFile(Self.manifestPath(pluginFolder)))
        isOn = keys.keyID != nil
    }

    func set(_ on: Bool) {
        if on {
            keys.turnOn()
        } else {
            keys.turnOff()
        }
        isOn = keys.keyID != nil
    }

    private static func manifestPath(_ folder: URL) -> String {
        folder.appendingPathComponent("manifest.json").path
    }

    /// Only a version that reads as numbers can be old: without one there is
    /// nothing to tell the owner to do.
    private static func isOld(manifest: Data?) -> Bool {
        struct Manifest: Decodable {
            let version: String

            enum CodingKeys: String, CodingKey { case version = "Version" }
        }
        guard let manifest, let version = try? JSONDecoder().decode(Manifest.self, from: manifest).version,
              let installed = numbers(version), let minimum = numbers(minimumPlugin) else { return false }
        let count = max(installed.count, minimum.count)
        return padded(installed, to: count).lexicographicallyPrecedes(padded(minimum, to: count))
    }

    /// A part that is not written is zero: `0.6` is `0.6.0.0`.
    private static func padded(_ numbers: [Int], to count: Int) -> [Int] {
        numbers + Array(repeating: 0, count: count - numbers.count)
    }

    private static func numbers(_ version: String) -> [Int]? {
        let parts = version.split(separator: ".", omittingEmptySubsequences: false).map { Int($0) }
        return parts.contains(nil) ? nil : parts.compactMap { $0 }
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
    static let caption = "Works while Watchtower is running and the Mac is unlocked."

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
