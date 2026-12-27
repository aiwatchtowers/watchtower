import UIKit
import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The demo hub hydrated for a hosted workbench screen, and a tap on an accessibility element by its label.
@MainActor
enum WorkbenchHostedDemo {
    /// `extra`: records the demo Mac holds besides its seed (sealed by it, before the launch seed).
    static func root(
        _ test: XCTestCase,
        extra: [CloudRecord] = [],
        makeRecorder: ((RecordingUploader) throws -> PhoneRecorderController)? = nil
    ) async throws -> AppRoot {
        try await publishing(test, extra: extra, makeRecorder: makeRecorder).root
    }

    /// `root`, and `publish`: the demo Mac saves `records` later, and the phone's replica takes them in (the
    /// hydrator's fresh pull), as a slice the Mac sent while the screen is up.
    static func publishing(
        _ test: XCTestCase,
        extra: [CloudRecord] = [],
        makeRecorder: ((RecordingUploader) throws -> PhoneRecorderController)? = nil
    ) async throws -> (root: AppRoot, publish: ([CloudRecord]) async throws -> Void) {
        let defaults = try test.makeDefaults()
        let env = AppEnvironment(backend: .inMemoryDemo, defaults: defaults)
        let transport = InMemoryCloudTransport()
        if !extra.isEmpty {
            let sealing = DemoSeed.hubTransport(inner: transport, seq: DemoSeed.hubSeq(defaults: defaults, now: Date()))
            try await sealing.save(extra)
        }
        let session = try HubSession(
            transport: transport,
            replicaPath: try test.makeReplicaPath(),
            backend: .inMemoryDemo,
            hubID: DemoSeed.primary.hubID,
            defaults: defaults,
            recordingsDirectory: try test.makeRecordingsDirectory(),
            makeRecorder: makeRecorder
        )
        test.addTeardownBlock { @MainActor in session.stop() }
        env.add(session)
        env.activate(DemoSeed.primary.hubID)
        let root = try AppRoot.demo(env, defaults: defaults)
        try await test.poll(
            { env.activeSession.isBootstrapped && env.workbenchReplica.snapshot.heartbeat != nil }, "the demo hydrated")
        let publish: ([CloudRecord]) async throws -> Void = { records in
            let sealing = DemoSeed.hubTransport(inner: transport, seq: DemoSeed.hubSeq(defaults: defaults, now: Date()))
            try await sealing.save(records)
            _ = try await session.hydrator.hydrateFresh()
        }
        return (root, publish)
    }

    /// Activates an element labelled `label` in the first window of the scene that has one (a menu draws in its own):
    /// the first of them that takes the activation; whether one did. On iOS 26 a toolbar button is there twice: the
    /// bar's own element, which does not activate, and the SwiftUI button inside it. A window further on is not tried.
    static func activate(_ label: String) -> Bool {
        let windows = UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.flatMap(\.windows)
        for window in windows where !window.isHidden {
            let found = elements(labelled: label, in: window)
            if !found.isEmpty { return found.contains { $0.accessibilityActivate() } }
        }
        return false
    }

    /// Every label in every shown window of the scene.
    static func labels() -> [String] {
        let windows = UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.flatMap(\.windows)
        return windows.filter { !$0.isHidden }.flatMap { HostedStack.accessibilityLabels(in: $0) }
    }

    /// Every element labelled `label` under `root`, depth first, an element before those inside it.
    static func elements(labelled label: String, in root: NSObject) -> [NSObject] {
        var seen = Set<ObjectIdentifier>()
        var visited: [NSObject] = []
        var found: [NSObject] = []
        func walk(_ element: NSObject) {
            guard seen.insert(ObjectIdentifier(element)).inserted else { return }
            visited.append(element)
            if element.accessibilityLabel == label { found.append(element) }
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
