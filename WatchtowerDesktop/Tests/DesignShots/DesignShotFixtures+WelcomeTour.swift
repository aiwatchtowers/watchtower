import AppKit
import SwiftUI
@testable import WatchtowerDesktop
import WatchtowerCore

/// The welcome tour screen (spec 2026-12-10): the toolbar alone, the
/// Explore map as the screen shows it once the page is ready, and the
/// native fallback. A web view may draw nothing in an offscreen render, so
/// the toolbar shot is what always shows the native frame.
@MainActor
enum WelcomeTourShotFixtures {
    static var shots: [DesignShot] {
        [
            DesignShot(name: "welcome-tour-toolbar", size: NSSize(width: 1100, height: 0)) {
                AnyView(WelcomeTourToolbar(mode: .constant(.explore), onDontShowAgain: {}, onStart: {})
                    .background(Surface.window))
            },
            DesignShot(name: "welcome-tour-explore", size: NSSize(width: 1200, height: 760)) {
                AnyView(WelcomeTourScreen(model: model(.ready)).environment(AppState.isolated()))
            },
            DesignShot(name: "welcome-tour-fallback", size: NSSize(width: 1200, height: 760)) {
                AnyView(WelcomeTourScreen(model: model(.error("offscreen"))).environment(AppState.isolated()))
            }
        ]
    }

    private static func model(_ message: WelcomeTourMessage) -> WelcomeTourModel {
        let model = WelcomeTourModel()
        model.handle(message)
        return model
    }
}
