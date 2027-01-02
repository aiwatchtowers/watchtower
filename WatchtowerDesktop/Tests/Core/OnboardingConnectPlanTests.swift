import XCTest
@testable import WatchtowerCore

final class OnboardingConnectPlanTests: XCTestCase {
    /// One Google card for either goal; it carries no scopes, because a
    /// Google connect always asks for mail and calendar both (#740).
    func testCardsFollowTheGoals() {
        XCTAssertEqual(OnboardingConnectPlan.sources(for: [.workCommunication]), [.slack, .google])
        XCTAssertEqual(OnboardingConnectPlan.sources(for: [.meetings]), [.google])
        XCTAssertEqual(OnboardingConnectPlan.sources(for: [.tasksAndJira]), [.jira, .linear])
        XCTAssertEqual(OnboardingConnectPlan.sources(for: [.workCommunication, .meetings, .tasksAndJira, .development]),
                       [.slack, .google, .jira, .linear])
    }

    /// Development alone needs no source; the route skips the step anyway.
    func testDevelopmentOnlyHasNoCards() {
        XCTAssertEqual(OnboardingConnectPlan.sources(for: [.development]), [])
        XCTAssertTrue(OnboardingRoute(goals: [.development]).skips(.connect))
    }

    private func policy(allowing sources: [String]) -> ManagedPolicy {
        var policy = ManagedPolicy()
        policy.managed = true
        policy.allowedSources = sources
        return policy
    }

    /// Quiet start D40: with no goal the owner picks from everything but
    /// what the organization forbids.
    func testNoGoalsOffersEverySource() {
        XCTAssertEqual(OnboardingConnectPlan.sources(for: []), [.slack, .google, .jira, .linear])
        XCTAssertEqual(OnboardingConnectPlan.sources(for: [], policy: policy(allowing: ["google", "linear"])), [.google, .linear])
    }

    func testConnectLineWithNoGoals() {
        XCTAssertEqual(
            OnboardingConnectPlan.line(for: []),
            "Connect what you use. Skip any of them and connect later in the Connections tab.")
        XCTAssertEqual(
            OnboardingConnectPlan.line(for: [.meetings]),
            "Only what your goals need. Skip any of them and connect later in the Connections tab.")
    }

    /// No card to skip: the line says why, whatever the goals.
    func testConnectLineWhenEverySourceIsForbidden() {
        let forbidden = "Your organization turned these sources off. Continue without them."
        XCTAssertEqual(OnboardingConnectPlan.line(for: [], policy: policy(allowing: [])), forbidden)
        XCTAssertEqual(OnboardingConnectPlan.line(for: [.meetings], policy: policy(allowing: ["slack"])), forbidden)
        XCTAssertNotEqual(OnboardingConnectPlan.line(for: [.workCommunication], policy: policy(allowing: ["slack"])), forbidden)
    }

    func testNewlyConnectedSlackAccount() {
        XCTAssertEqual(OnboardingConnectPlan.newlyConnected(before: [], after: [3]), 3)
        XCTAssertEqual(OnboardingConnectPlan.newlyConnected(before: [1], after: [1, 2]), 2)
        XCTAssertNil(OnboardingConnectPlan.newlyConnected(before: [1], after: [1]), "a cancelled sheet starts nothing")
        XCTAssertNil(OnboardingConnectPlan.newlyConnected(before: [], after: []))
    }
}
