import Foundation
import WatchtowerCore

/// The recovery phrase Home card's memory, per install:
/// `home.recoveryPhraseCard.eligibleKeyID` (String) and
/// `home.recoveryPhraseCard.dismissed` (Bool). A missing key, or a value of
/// another type, reads as nil/false (the `GettingReadyStore` pattern).
@MainActor
final class RecoveryPhraseCardStore {
    static let eligibleKeyIDKey = "home.recoveryPhraseCard.eligibleKeyID"
    static let dismissedKey = "home.recoveryPhraseCard.dismissed"

    private let defaults: UserDefaults

    init(defaults: UserDefaults = .standard) {
        self.defaults = defaults
    }

    var memory: RecoveryPhraseCardMemory {
        get {
            RecoveryPhraseCardMemory(
                eligibleKeyID: defaults.object(forKey: Self.eligibleKeyIDKey) as? String,
                dismissed: defaults.object(forKey: Self.dismissedKey) as? Bool ?? false
            )
        }
        set {
            if let keyID = newValue.eligibleKeyID {
                defaults.set(keyID, forKey: Self.eligibleKeyIDKey)
            } else {
                defaults.removeObject(forKey: Self.eligibleKeyIDKey)
            }
            defaults.set(newValue.dismissed, forKey: Self.dismissedKey)
        }
    }
}
