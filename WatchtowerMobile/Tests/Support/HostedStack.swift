import QuartzCore
import SwiftUI
import UIKit
@testable import WatchtowerMobile

/// A live SwiftUI screen for a test: the view (with the app's environment and link model) as the root of a key window
/// on the test host's scene, at the screen's size. `pump` turns the main run loop without waiting on the clock, so a
/// change the test makes (a path set on `AppNavigation`) reaches UIKit's navigation controller within a bounded number
/// of turns or the test fails.
@MainActor
final class HostedStack {
    /// The most run-loop turns `pump` takes.
    static let maxTurns = 20

    let window: UIWindow

    init(_ view: some View, env: AppEnvironment, linking: LinkingViewModel) {
        let scene = UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first
        let window = scene.map { UIWindow(windowScene: $0) } ?? UIWindow(frame: UIScreen.main.bounds)
        if let scene {
            window.frame = scene.screen.bounds
        }
        window.rootViewController = UIHostingController(rootView: view.environment(env).environment(linking))
        window.makeKeyAndVisible()
        self.window = window
    }

    /// Turns the main run loop (committing Core Animation first) until `until` holds, at most `maxTurns` times;
    /// whether it held. No turn waits: each runs what is ready (`before: .distantPast`).
    func pump(until: () -> Bool) -> Bool {
        for _ in 0..<Self.maxTurns {
            if until() { return true }
            CATransaction.flush()
            RunLoop.main.run(mode: .default, before: .distantPast)
        }
        return until()
    }

    /// The first navigation controller in the window's view controllers, breadth first.
    var navigationController: UINavigationController? {
        var queue = window.rootViewController.map { [$0] } ?? []
        while !queue.isEmpty {
            let controller = queue.removeFirst()
            if let navigation = controller as? UINavigationController { return navigation }
            queue += controller.children
        }
        return nil
    }

    /// The stack's depth and whether a push or pop is still animating, for a failure message.
    var navigationState: String {
        let navigation = navigationController
        return "depth \(navigation?.viewControllers.count ?? 0), transition \(navigation?.transitionCoordinator != nil)"
    }

    /// Takes the window off the scene.
    func close() {
        window.isHidden = true
        window.rootViewController = nil
    }
}
