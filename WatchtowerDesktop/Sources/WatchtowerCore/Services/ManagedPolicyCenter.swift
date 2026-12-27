import Foundation
import Observation

/// The app-wide organization policy (#608). `refresh()` re-reads the managed
/// preferences and publishes only a change; `start` refreshes at once, on
/// every app activation and every 60 s (a managed preference change does not
/// reliably reach a running app), and when the agent registry is replaced
/// (the provider allowlist is checked against its LLM rows, #2850). Nothing here writes a setting: a tighter
/// policy only outvotes the owner's stored choices, and removing the profile
/// brings them back (POLICY-03).
@MainActor
@Observable
package final class ManagedPolicyCenter {
    package private(set) var policy: ManagedPolicy = .none

    @ObservationIgnored private let read: () -> [String: Any]
    @ObservationIgnored private var timer: Timer?
    @ObservationIgnored private var observer: (any NSObjectProtocol)?
    @ObservationIgnored private var observedCenter: NotificationCenter?
    @ObservationIgnored private let registry: AgentRegistry
    @ObservationIgnored private var registryObserver: (any NSObjectProtocol)?

    package init(registry: AgentRegistry = .shared, read: @escaping () -> [String: Any]) {
        self.registry = registry
        self.read = read
    }

    package func refresh() {
        let next = ManagedPolicy.normalize(read(), registry: registry)
        if next != policy {
            policy = next
        }
    }

    /// Refreshes now, on each `activation` notification, every `interval`
    /// and on each replace of the registry (posted on the main thread, read
    /// there at once).
    /// `queue` nil delivers the notification on the posting thread (the
    /// main one; tests rely on it being synchronous).
    package func start(
        activation: Notification.Name,
        center: NotificationCenter = .default,
        queue: OperationQueue? = .main,
        interval: TimeInterval = 60
    ) {
        refresh()
        guard timer == nil else { return }
        observedCenter = center
        observer = center.addObserver(forName: activation, object: nil, queue: queue) { [weak self] _ in
            MainActor.assumeIsolated { self?.refresh() }
        }
        registryObserver = NotificationCenter.default.addObserver(
            forName: AgentRegistry.didReplace, object: registry, queue: nil
        ) { [weak self] _ in
            MainActor.assumeIsolated { self?.refresh() }
        }
        timer = Timer.scheduledTimer(withTimeInterval: interval, repeats: true) { [weak self] _ in
            MainActor.assumeIsolated { self?.refresh() }
        }
    }

    package func stop() {
        timer?.invalidate()
        timer = nil
        if let observer { observedCenter?.removeObserver(observer) }
        observer = nil
        observedCenter = nil
        if let registryObserver { NotificationCenter.default.removeObserver(registryObserver) }
        registryObserver = nil
    }
}
