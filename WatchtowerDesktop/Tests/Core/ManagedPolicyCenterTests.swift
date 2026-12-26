import Foundation
import Observation
import Testing
@testable import WatchtowerCore
import WatchtowerTestSupport

@MainActor
@Suite("ManagedPolicyCenter")
struct ManagedPolicyCenterTests {
    @Test("refresh publishes only a change")
    func refreshPublishesOnlyOnChange() {
        var raw: [String: Any] = ["MobileSync": "off"]
        let center = ManagedPolicyCenter { raw }
        // The policy is observable: count what an observer of it is told.
        final class Count { var value = 0 }
        let changes = Count()
        func observe() {
            withObservationTracking { _ = center.policy } onChange: { changes.value += 1 }
        }
        observe()
        center.refresh()
        observe()
        center.refresh()
        #expect(changes.value == 1)
        #expect(center.policy.mobileSyncMode == "off")
        raw["MobileSync"] = "workbench_only"
        center.refresh()
        #expect(changes.value == 2)
    }

    @Test("a profile removed while running unlocks every key")
    func profileRemovedUnlocks() {
        var raw: [String: Any] = ["AllowedSources": ["slack"], "AllowAutomationShell": false, "RetentionDays": 30]
        let center = ManagedPolicyCenter { raw }
        center.refresh()
        #expect(center.policy.isLocked(.allowedSources))
        #expect(center.policy.isLocked(.retentionDays))
        raw = [:]
        center.refresh()
        #expect(center.policy == .none)
        #expect(ManagedPolicy.Key.allCases.allSatisfy { !center.policy.isLocked($0) })
    }

    @Test("start refreshes at once and on each activation")
    func startRefreshesOnActivation() {
        var reads = 0
        let center = ManagedPolicyCenter { reads += 1; return [:] }
        let notifications = NotificationCenter()
        let activation = Notification.Name("test.activation")
        center.start(activation: activation, center: notifications, queue: nil, interval: 3600)
        #expect(reads == 1)
        notifications.post(name: activation, object: nil)
        #expect(reads == 2)
        center.stop()
        notifications.post(name: activation, object: nil)
        #expect(reads == 2)
    }

    /// A policy naming an LLM agent only the CLI's registry has drops it while
    /// the bundled registry is current; the registry's replace normalizes the
    /// policy again at once, with no activation or timer tick (#2850).
    @Test("a registry replace normalizes the policy again")
    func registryReplaceRenormalizes() {
        let registry = AgentRegistry()
        let raw: [String: Any] = ["AllowedAIProviders": ["claude", "sample-agent"]]
        let center = ManagedPolicyCenter(registry: registry) { raw }
        center.start(activation: Notification.Name("test.activation"), center: NotificationCenter(), queue: nil, interval: 3600)
        defer { center.stop() }
        #expect(center.policy.allowedAIProviders == ["claude"])
        #expect(!center.policy.providerAllowed("sample-agent", registry: registry))
        registry.replace(.bundled(adding: "sample-agent", displayName: "Sample"))
        #expect(center.policy.allowedAIProviders == ["claude", "sample-agent"])
        #expect(center.policy.providerAllowed("sample-agent", registry: registry))
        center.stop()
        registry.replace(AgentRegistry.bundled)
        #expect(center.policy.allowedAIProviders == ["claude", "sample-agent"], "a stopped center reads nothing")
    }
}
