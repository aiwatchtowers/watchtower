import SwiftUI
@testable import WatchtowerDesktop

/// The mic's popover when clicks bring no text (spec 2026-12-22-macos-dictation S2,
/// mockup docs/design/mockups/mac-dictation/).
@MainActor
enum DictationShotFixtures {
    static var shots: [DesignShot] {
        [
            DesignShot(name: "dictation-off-popover", size: NSSize(width: 300, height: 0)) {
                AnyView(TurnOnDictationView {})
            }
        ]
    }
}
