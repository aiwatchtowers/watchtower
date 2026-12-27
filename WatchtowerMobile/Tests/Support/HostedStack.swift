import QuartzCore
import SwiftUI
import UIKit
import XCTest
@testable import WatchtowerMobile

/// A live SwiftUI screen for a test: the view (with the app's environment and link model) as the root of a key window
/// on the test host's scene, at the screen's size. `pump` turns the main run loop without waiting on the clock, so a
/// change the test makes (a path set on `AppNavigation`) reaches UIKit's navigation controller within a bounded number
/// of turns or the test fails. While a stack is alive UIKit's animations are off for the whole process (pushes and
/// pops end within those turns, not on the wall clock): every test that makes one calls `close()` (a `defer` right
/// after it), which turns them back on.
@MainActor
final class HostedStack {
    /// The most run-loop turns `pump` takes.
    static let maxTurns = 20

    let window: UIWindow
    private let animationsWereEnabled = UIView.areAnimationsEnabled

    init(_ view: some View, env: AppEnvironment, linking: LinkingViewModel) {
        // A push or pop animates on the wall clock, which `pump`'s turns do not wait for: a slow runner found the
        // stack still mid-transition (CI, #2543's PR). With animations off a transition ends within the turns.
        UIView.setAnimationsEnabled(false)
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

    /// Turns the run loop and yields, so SwiftUI's own tasks and the test's both run, until `condition` holds.
    /// For the screen only: a change that needs a fetch or the database is waited for on the model first
    /// (`pollBounded`), since these turns do not wait for work off the main actor.
    func settle(_ condition: () -> Bool, file: StaticString = #filePath, line: UInt = #line) async throws {
        for _ in 0..<500 {
            if pump(until: condition) { return }
            await Task.yield()
        }
        XCTFail("condition not met: \(Self.accessibilityLabels(in: window))", file: file, line: line)
        throw CancellationError()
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

    /// Takes the window off the scene and turns UIKit's animations back to what they were.
    func close() {
        window.isHidden = true
        window.rootViewController = nil
        UIView.setAnimationsEnabled(animationsWereEnabled)
    }
}

/// The hosted tree's accessibility strings: which screen a push drew (its identifier) and what it says.
extension HostedStack {
    /// SwiftUI builds its accessibility elements only while an assistive client is on: the automation switch of
    /// the simulator's accessibility library (`_AXSSetAutomationEnabled`), the one UI tests turn on. Without it the
    /// hosted tree exposes no labels.
    static func setAccessibilityAutomation(_ on: Bool) {
        guard let library = dlopen("/usr/lib/libAccessibility.dylib", RTLD_NOW),
              let symbol = dlsym(library, "_AXSSetAutomationEnabled") else {
            XCTFail("libAccessibility's automation switch is not on this simulator")
            return
        }
        typealias SetEnabled = @convention(c) (Int32) -> Void
        unsafeBitCast(symbol, to: SetEnabled.self)(on ? 1 : 0)
    }

    /// Every accessibility label under `root`: its views and the elements each exposes, depth first.
    static func accessibilityLabels(in root: UIView) -> [String] {
        accessibilityStrings(in: root) { $0.accessibilityLabel }
    }

    /// Every accessibility value under `root` (a bar's percent).
    static func accessibilityValues(in root: UIView) -> [String] {
        accessibilityStrings(in: root) { $0.accessibilityValue }
    }

    /// The values of the elements labelled `label` under `root`: not the scroll bar's own percent.
    static func accessibilityValues(in root: UIView, labelled label: String) -> [String] {
        accessibilityStrings(in: root) { $0.accessibilityLabel == label ? $0.accessibilityValue : nil }
    }

    /// The names of VoiceOver's actions on each element labelled `label` under `root`, sorted.
    static func accessibilityActions(in root: UIView, labelled label: String) -> [[String]] {
        accessibilityStrings(in: root) { element in
            element.accessibilityLabel == label
                ? element.accessibilityCustomActions?.map(\.name).sorted().joined(separator: "\n") : nil
        }.map { $0.components(separatedBy: "\n") }
    }

    /// Every accessibility identifier under `root`.
    static func accessibilityIdentifiers(in root: UIView) -> [String] {
        // SwiftUI's elements answer the identification selector without declaring the protocol.
        let selector = #selector(getter: UIAccessibilityIdentification.accessibilityIdentifier)
        return accessibilityStrings(in: root) { element in
            element.responds(to: selector) ? element.perform(selector)?.takeUnretainedValue() as? String : nil
        }
    }

    /// The identifiers of the elements under `root` that are not dimmed (`notEnabled`).
    static func enabledIdentifiers(in root: UIView) -> [String] {
        let selector = #selector(getter: UIAccessibilityIdentification.accessibilityIdentifier)
        return accessibilityStrings(in: root) { element in
            guard element.responds(to: selector), !element.accessibilityTraits.contains(.notEnabled) else { return nil }
            return element.perform(selector)?.takeUnretainedValue() as? String
        }
    }

    /// The screen frames of the elements labelled `label` under `root`.
    static func accessibilityFrames(in root: UIView, labelled label: String) -> [CGRect] {
        collect(in: root) { $0.accessibilityLabel == label ? $0.accessibilityFrame : nil }
    }

    private static func accessibilityStrings(in root: UIView, _ read: (NSObject) -> String?) -> [String] {
        collect(in: root, read).filter { !$0.isEmpty }
    }

    private static func collect<Value>(in root: UIView, _ read: (NSObject) -> Value?) -> [Value] {
        var values: [Value] = []
        var seen = Set<ObjectIdentifier>()
        // Every visited element stays alive until the walk ends: SwiftUI makes its accessibility elements on demand
        // and frees them once the array that handed them out is gone, so a later element can reuse a freed one's
        // address — an `ObjectIdentifier` seen before — and its whole subtree would be skipped.
        var visited: [NSObject] = []
        func walk(_ element: NSObject) {
            guard seen.insert(ObjectIdentifier(element)).inserted else { return }
            visited.append(element)
            if let value = read(element) {
                values.append(value)
            }
            if let elements = element.accessibilityElements {
                elements.compactMap { $0 as? NSObject }.forEach(walk)
            } else {
                let count = element.accessibilityElementCount()
                if count != NSNotFound, count > 0 {
                    (0..<count).compactMap { element.accessibilityElement(at: $0) as? NSObject }.forEach(walk)
                }
            }
            if let view = element as? UIView {
                view.subviews.forEach(walk)
            }
        }
        walk(root)
        withExtendedLifetime(visited) {}
        return values
    }
}
