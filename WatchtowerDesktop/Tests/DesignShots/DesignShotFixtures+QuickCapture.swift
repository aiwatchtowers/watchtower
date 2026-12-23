import DesignKit
import SwiftUI
@testable import WatchtowerDesktop

/// The "New Voice Idea" window as it opens (#3483). Its controller reaches no system.
@MainActor
enum QuickCaptureShotFixtures {
    static var shots: [DesignShot] {
        [DesignShot(name: "quick-capture", size: NSSize(width: 360, height: 0)) {
            let dictation = MacDictation(isAvailable: { false }, send: { false }, preference: { nil }, openSettings: { true })
            let mic = DictationMicController(dictation: dictation)
            return AnyView(QuickCaptureContent(
                viewModel: QuickCaptureViewModel(mic: mic), mic: mic, tower: { nil }, close: {}, openIdea: { _ in }
            ).background(Surface.window))
        }]
    }
}
