import Foundation

/// One start of an automation pressed on the Stream Deck, as the plugin sends
/// it: version 4 of the message (spec 2026-12-27 Stream Deck workbench screens
/// §5). The shown label and the confirmed recipe's hash are signed but never
/// sent, so a press counts only for the label the key showed and the recipe
/// behind it. `automation_examples` in `streamdeck/testdata/answer-mac.json`
/// holds signed examples both sides test.
package struct StreamDeckAutomationMessage: Codable, Equatable, Sendable {
    package let v: Int
    /// The key id, not the key.
    package let key: String
    /// The id in `automations`.
    package let automation: Int64
    /// 1 after the second press of a recipe that asks first, else 0.
    package let confirmed: Int
    package let nonce: String
    /// Unix seconds.
    package let at: Int64
    /// Lowercase hex HMAC-SHA256.
    package let mac: String

    package init(v: Int, key: String, automation: Int64, confirmed: Int, nonce: String, at: Int64, mac: String) {
        self.v = v
        self.key = key
        self.automation = automation
        self.confirmed = confirmed
        self.nonce = nonce
        self.at = at
        self.mac = mac
    }

    /// The message in a notification's object; nil when it is too big, not this
    /// shape or `confirmed` is neither 0 nor 1. It checks neither the version
    /// nor the MAC: read a press through `StreamDeckPress.parse`.
    package static func parse(_ raw: String) -> Self? {
        guard let message: Self = StreamDeckWire.decode(raw), [0, 1].contains(message.confirmed) else { return nil }
        return message
    }

    /// Whether `mac` signs this message together with the shown label
    /// (`Automation.deckLabel`) and the recipe's `confirmed_hash` as the
    /// database holds them. `key` is the 32 decoded bytes. The comparison takes
    /// constant time.
    package func hasValidMAC(key: Data, label: String, confirmedHash: String) -> Bool {
        StreamDeckWire.isValid(
            mac: mac,
            fields: [
                "watchtower-deck-automation", String(v), self.key, String(automation),
                label, confirmedHash, String(confirmed), nonce, String(at)
            ],
            key: key)
    }
}

/// What a Stream Deck key shows of an automation. The plugin follows the same
/// rules; `streamdeck/testdata/automation-keys.json` holds the shared cases.
extension Automation {
    /// The button's label, else the name, else the slug, trimmed; a blank one
    /// counts as missing.
    package var deckLabel: String {
        var button = ""
        if case let .button(label, _) = RecipeFrontmatter.trigger(kind: triggerKind, specJSON: triggerSpecJSON) {
            button = label
        }
        let labels = [button, name, slug].map { $0.trimmingCharacters(in: .whitespacesAndNewlines) }
        return labels.first { !$0.isEmpty } ?? ""
    }

    /// Whether the deck shows it and may start it: runnable, the owner's own,
    /// and not one that runs only at the next sync.
    package var isDeckStartable: Bool { isRunnable && origin == .owner && triggerKind != "sync" }
}
