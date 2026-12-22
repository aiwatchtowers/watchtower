import DesignKit
import SwiftUI
@testable import WatchtowerDesktop

/// The "New Voice Idea" window as it opens (#3483). Its controller reaches no system.
@MainActor
enum QuickCaptureShotFixtures {
    static var shots: [DesignShot] {
        [DesignShot(name: "quick-capture", size: NSSize(width: 360, height: 0)) {
            let dictation = MacDictation(isAvailable: { false }, send: { false }, preference: { nil }, openSettings: {})
            return AnyView(QuickCaptureContent(
                mic: DictationMicController(dictation: dictation), tower: { nil }, close: {}, openIdea: { _ in }
            ).background(Surface.window))
        }]
    }
}
