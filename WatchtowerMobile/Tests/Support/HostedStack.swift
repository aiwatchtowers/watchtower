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

    convenience init(_ view: some View, env: AppEnvironment, linking: LinkingViewModel) {
        self.init(view, env: env, linking: linking, size: nil)
    }

    /// The window at `size` instead of the screen's: the column layout picks its mode by width (iPhone Duo spec
    /// §10), so a test sets the Duo's sizes on any simulator.
    convenience init(_ view: some View, env: AppEnvironment, linking: LinkingViewModel, size: CGSize) {
        self.init(view, env: env, linking: linking, size: Optional(size))
    }

    private init(_ view: some View, env: AppEnvironment, linking: LinkingViewModel, size: CGSize?) {
        // A push or pop animates on the wall clock, which `pump`'s turns do not wait for: a slow runner found the
        // stack still mid-transition (CI, #2543's PR). With animations off a transition ends within the turns.
        UIView.setAnimationsEnabled(false)
        let scene = UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first
        let window = scene.map { UIWindow(windowScene: $0) } ?? UIWindow(frame: UIScreen.main.bounds)
        if let size {
            window.frame = CGRect(origin: .zero, size: size)
        } else if let scene {
            window.frame = scene.screen.bounds
        }
        window.rootViewController = UIHostingController(rootView: view.environment(env).environment(linking))
        window.makeKeyAndVisible()
        self.window = window
    }

    /// The window at another size, as a fold changes it; the next `pump` lays the tree out again.
    func resize(to size: CGSize) {
        window.frame = CGRect(origin: .zero, size: size)
        window.layoutIfNeeded()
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

    /// The labels VoiceOver can reach under `root`: no element under one hidden from accessibility.
    static func reachableAccessibilityLabels(in root: UIView) -> [String] {
        accessibilityStrings(in: root, skippingHidden: true) { $0.accessibilityLabel }
    }

    /// The labels of the elements under `root` that carry the selected trait (a list row the detail shows).
    static func selectedAccessibilityLabels(in root: UIView) -> [String] {
        accessibilityStrings(in: root) { $0.accessibilityTraits.contains(.selected) ? $0.accessibilityLabel : nil }
    }

    /// Every accessibility value under `root` (a bar's percent).
    static func accessibilityValues(in root: UIView) -> [String] {
        accessibilityStrings(in: root) { $0.accessibilityValue }
    }

    /// The values of the elements labelled `label` under `root`: not the scroll bar's own percent.
    static func accessibilityValues(in root: UIView, labelled label: String) -> [String] {
        accessibilityStrings(in: root) { $0.accessibilityLabel == label ? $0.accessibilityValue : nil }
    }

    /// The screen frame of the first element labelled `label` under `root`, nil when there is none.
    static func accessibilityFrame(labelled label: String, in root: UIView) -> CGRect? {
        accessibilityStrings(in: root) { element in
            element.accessibilityLabel == label ? NSCoder.string(for: element.accessibilityFrame) : nil
        }.first.map { NSCoder.cgRect(for: $0) }
    }

    /// The screen frame of every labelled element under `root`, with its label.
    static func labelledFrames(in root: UIView) -> [(label: String, frame: CGRect)] {
        let separator = "\u{1F}"
        return accessibilityStrings(in: root) { element in
            element.accessibilityLabel.flatMap { $0.isEmpty ? nil : NSCoder.string(for: element.accessibilityFrame) + separator + $0 }
        }.compactMap { line in
            let parts = line.components(separatedBy: separator)
            return parts.count == 2 ? (parts[1], NSCoder.cgRect(for: parts[0])) : nil
        }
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

    /// The frame of the first element whose accessibility identifier is `identifier`, in screen coordinates.
    static func accessibilityFrame(identified identifier: String, in root: UIView) -> CGRect? {
        identified(identifier, in: root) { NSCoder.string(for: $0.accessibilityFrame) }.first.map { NSCoder.cgRect(for: $0) }
    }

    /// The traits of the first element whose accessibility identifier is `identifier`; nil when none is drawn.
    static func accessibilityTraits(identified identifier: String, in root: UIView) -> UIAccessibilityTraits? {
        identified(identifier, in: root) { String($0.accessibilityTraits.rawValue) }.first
            .flatMap(UInt64.init).map(UIAccessibilityTraits.init(rawValue:))
    }

    private static func identified(_ identifier: String, in root: UIView, _ read: (NSObject) -> String) -> [String] {
        let selector = #selector(getter: UIAccessibilityIdentification.accessibilityIdentifier)
        return accessibilityStrings(in: root) { element in
            guard element.responds(to: selector),
                  element.perform(selector)?.takeUnretainedValue() as? String == identifier else { return nil }
            return read(element)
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

    private static func accessibilityStrings(
        in root: UIView, skippingHidden: Bool = false, _ read: (NSObject) -> String?
    ) -> [String] {
        collect(in: root, skippingHidden: skippingHidden, read).filter { !$0.isEmpty }
    }

    private static func collect<Value>(
        in root: UIView, skippingHidden: Bool = false, _ read: (NSObject) -> Value?
    ) -> [Value] {
        var values: [Value] = []
        var seen = Set<ObjectIdentifier>()
        // Every visited element stays alive until the walk ends: SwiftUI makes its accessibility elements on demand
        // and frees them once the array that handed them out is gone, so a later element can reuse a freed one's
        // address — an `ObjectIdentifier` seen before — and its whole subtree would be skipped.
        var visited: [NSObject] = []
        func walk(_ element: NSObject) {
            guard seen.insert(ObjectIdentifier(element)).inserted else { return }
            if skippingHidden, element.accessibilityElementsHidden || (element as? UIView)?.isHidden == true { return }
            visited.append(element)
            if let value = read(element) {
                values.append(value)
            }
            var listsElements = false
            if let elements = element.accessibilityElements {
                listsElements = true
                elements.compactMap { $0 as? NSObject }.forEach(walk)
            } else {
                let count = element.accessibilityElementCount()
                if count != NSNotFound, count > 0 {
                    listsElements = true
                    (0..<count).compactMap { element.accessibilityElement(at: $0) as? NSObject }.forEach(walk)
                }
            }
            // VoiceOver reads a container's own list, not the subviews behind it: a SwiftUI host leaves an element
            // it hides out of that list, while the platform view drawing it stays a subview.
            if let view = element as? UIView, !(skippingHidden && (listsElements || view.isAccessibilityElement)) {
                view.subviews.forEach(walk)
            }
        }
        walk(root)
        withExtendedLifetime(visited) {}
        return values
    }
}
