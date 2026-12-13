/// The recovery phrase card's per-install memory (O7 (b)): the `key_id` the
/// last onboarding minted and whether the owner answered the card for it.
/// It belongs to one key: a new key from onboarding replaces it.
package struct RecoveryPhraseCardMemory: Equatable, Sendable {
    package var eligibleKeyID: String?
    package var dismissed: Bool

    package init(eligibleKeyID: String? = nil, dismissed: Bool = false) {
        self.eligibleKeyID = eligibleKeyID
        self.dismissed = dismissed
    }

    /// Onboarding finished on this sidecar: a `mac` key other than the
    /// stored one becomes the eligible key, its card not yet answered. The
    /// same key again (a re-run) and any other kind change nothing.
    package mutating func record(_ sidecar: DatabaseKeySidecar?) {
        guard let sidecar, sidecar.kind == .mac, sidecar.keyID != eligibleKeyID else { return }
        eligibleKeyID = sidecar.keyID
        dismissed = false
    }
}

/// Home's one-time card on a new Stage 2 install (spec §8.1 "Home card",
/// O7 (b)): "Create a recovery phrase so you can move it to a new Mac."
package struct RecoveryPhraseHomeCard: Equatable, Sendable {
    package let text = DatabaseKeyCopy.homeCardText
    package let createButton = DatabaseKeyCopy.homeCardCreateButton
    package let notNowButton = DatabaseKeyCopy.homeCardNotNowButton

    package init() {}

    /// The card, or nil. Shown only when onboarding is done, the sidecar is
    /// the `mac` key onboarding minted (`eligibleKeyID`), it was never
    /// restored, there is no recovery file and the owner has not answered
    /// the card for this key.
    package static func make(
        sidecar: DatabaseKeySidecar?,
        recovery: RecoveryFileState,
        onboardingDone: Bool,
        memory: RecoveryPhraseCardMemory
    ) -> Self? {
        guard onboardingDone,
              let sidecar, sidecar.kind == .mac,
              let eligible = memory.eligibleKeyID, sidecar.keyID == eligible,
              sidecar.restoredAt == nil,
              recovery == .absent,
              !memory.dismissed
        else { return nil }
        return Self()
    }
}
