import UIKit
import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The demo hub hydrated for a hosted workbench screen, and a tap on an accessibility element by its label.
@MainActor
enum WorkbenchHostedDemo {
    static func root(_ test: XCTestCase) async throws -> AppRoot {
        let defaults = try test.makeDefaults()
        let env = AppEnvironment(backend: .inMemoryDemo, defaults: defaults)
        let session = try HubSession(
            transport: InMemoryCloudTransport(),
            replicaPath: try test.makeReplicaPath(),
            backend: .inMemoryDemo,
            hubID: DemoSeed.primary.hubID,
            defaults: defaults,
            recordingsDirectory: try test.makeRecordingsDirectory()
        )
        test.addTeardownBlock { @MainActor in session.stop() }
        env.add(session)
        env.activate(DemoSeed.primary.hubID)
        let root = try AppRoot.demo(env, defaults: defaults)
        try await test.poll(
            { env.activeSession.isBootstrapped && env.workbenchReplica.snapshot.heartbeat != nil }, "the demo hydrated")
        return root
    }

    /// Activates the first element labelled `label` in any window of the scene (a menu draws in its own); whether
    /// one was there.
    static func activate(_ label: String) -> Bool {
        let windows = UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.flatMap(\.windows)
        for window in windows where !window.isHidden {
            if let element = element(labelled: label, in: window) {
                return element.accessibilityActivate()
            }
        }
        return false
    }

    /// Every label in every shown window of the scene.
    static func labels() -> [String] {
        let windows = UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.flatMap(\.windows)
        return windows.filter { !$0.isHidden }.flatMap { HostedStack.accessibilityLabels(in: $0) }
    }

    private static func element(labelled label: String, in root: NSObject) -> NSObject? {
        var seen = Set<ObjectIdentifier>()
        var visited: [NSObject] = []
        var found: NSObject?
        func walk(_ element: NSObject) {
            guard found == nil, seen.insert(ObjectIdentifier(element)).inserted else { return }
            visited.append(element)
            if element.accessibilityLabel == label {
                found = element
                return
            }
            if let elements = element.accessibilityElements {
                elements.compactMap { $0 as? NSObject }.forEach(walk)
            } else {
                let count = element.accessibilityElementCount()
                if count != NSNotFound, count > 0 {
                    (0..<count).compactMap { element.accessibilityElement(at: $0) as? NSObject }.forEach(walk)
                }
            }
            (element as? UIView)?.subviews.forEach(walk)
        }
        walk(root)
        withExtendedLifetime(visited) {}
        return found
    }
}
