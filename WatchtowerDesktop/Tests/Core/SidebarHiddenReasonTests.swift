import XCTest
@testable import WatchtowerCore

/// Why a sidebar tab is hidden (the welcome tour's dimmed modules): a
/// failing feature gate before a failing source gate, and policy before
/// Settings.
final class SidebarHiddenReasonTests: XCTestCase {
    private func reason(
        features: [String]?,
        sources: [SidebarSource]?,
        disabled: Set<String> = [],
        policyDisabled: Set<String> = [],
        connected: ConnectedSources = .none
    ) -> SidebarHiddenReason? {
        SidebarVisibility.hiddenReason(
            requiredFeatures: features,
            requiredSources: sources,
            disabledFeatures: disabled,
            policyDisabledFeatures: policyDisabled,
            connected: connected
        )
    }

    func testVisibleHasNoReason() {
        XCTAssertNil(reason(features: nil, sources: nil, disabled: ["memory"]))
        XCTAssertNil(reason(features: ["memory"], sources: [.calendar], connected: ConnectedSources(calendar: true)))
        XCTAssertNil(reason(features: ["a", "b"], sources: nil, disabled: ["a"]), "any enabled feature keeps it")
    }

    func testUnconnectedSourceSaysConnect() {
        // The Calendar tab with no calendar connected.
        let got = reason(features: nil, sources: [.calendar], connected: ConnectedSources(slack: true))
        XCTAssertEqual(got, .notConnected([.calendar]))
        XCTAssertEqual(got?.text, "Shows up once you connect a calendar.")
        XCTAssertEqual(
            SidebarHiddenReason.notConnected([.messages, .jira]).text,
            "Shows up once you connect Slack, mail or Jira."
        )
    }

    /// Short copy: one "or", Slack named once, and a long list (Catch-Up's)
    /// read as any source.
    func testConnectCopyStaysShort() {
        XCTAssertEqual(SidebarHiddenReason.notConnected([.messages, .slackLive]).text, "Shows up once you connect Slack or mail.")
        XCTAssertEqual(SidebarHiddenReason.notConnected([.slackLive]).text, "Shows up once you connect Slack Live.")
        XCTAssertEqual(SidebarHiddenReason.notConnected([.jira, .linear]).text, "Shows up once you connect Jira or Linear.")
        XCTAssertEqual(
            SidebarHiddenReason.notConnected([.messages, .calendar, .jira, .linear, .slackLive]).text,
            "Shows up once you connect any source."
        )
    }

    func testPolicyBeatsSettings() {
        let policy = reason(features: ["memory"], sources: nil, disabled: ["memory"], policyDisabled: ["memory"])
        XCTAssertEqual(policy, .policy)
        XCTAssertEqual(policy?.text, "Turned off by your organization.")
        let settings = reason(features: ["memory"], sources: nil, disabled: ["memory"])
        XCTAssertEqual(settings, .settings)
        XCTAssertEqual(settings?.text, "Turned off in Settings → Features.")
        // Policy only when every failing required feature is the policy's.
        XCTAssertEqual(
            reason(features: ["a", "b"], sources: nil, disabled: ["a", "b"], policyDisabled: ["a"]),
            .settings
        )
        XCTAssertEqual(
            reason(features: ["a", "b"], sources: nil, disabled: ["a", "b"], policyDisabled: ["a", "b"]),
            .policy
        )
    }

    func testFeatureGateBeforeSourceGate() {
        XCTAssertEqual(
            reason(features: ["memory"], sources: [.calendar], disabled: ["memory"]),
            .settings
        )
        XCTAssertEqual(
            reason(features: ["memory"], sources: [.calendar], disabled: ["memory"], policyDisabled: ["memory"]),
            .policy
        )
        XCTAssertEqual(
            reason(features: ["memory"], sources: [.jira, .linear]),
            .notConnected([.jira, .linear]),
            "feature holds: the source gate speaks"
        )
    }
}
