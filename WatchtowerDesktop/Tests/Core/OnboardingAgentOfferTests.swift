import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore

/// The section offers a tile per harness that runs both a session and
/// Watchtower's own AI (#3388): an agent `ai test` cannot run would get a
/// tile that can only fail.
@MainActor
final class OnboardingAgentOfferTests: XCTestCase {
    private typealias Choice = OnboardingAgentChoice
    private let both = AgentKind(registryID: "sample-both")
    private let sessionOnly = AgentKind(registryID: "sample-session")
    private var saved: AgentRegistry.Snapshot!

    override func setUp() {
        super.setUp()
        saved = AgentRegistry.shared.snapshot
        var snapshot = AgentRegistry.bundled
        for (kind, llm) in [(both, true), (sessionOnly, false)] {
            guard var row = snapshot.rows.first(where: { $0.id == "codex" }) else { return XCTFail("no row to copy") }
            row.id = kind.rawValue
            row.roles.session = true
            row.roles.llm = llm
            row.displayName = "Sample \(kind.rawValue)"
            snapshot.rows.append(row)
        }
        AgentRegistry.shared.replace(snapshot)
    }

    override func tearDown() {
        AgentRegistry.shared.replace(saved)
        super.tearDown()
    }

    func testOnlyAnAgentWithBothRolesIsOffered() {
        XCTAssertTrue(AgentKind.allCases.contains(sessionOnly), "a workbench session still offers it")
        XCTAssertTrue(Choice.offered.contains(both))
        XCTAssertFalse(Choice.offered.contains(sessionOnly))
        XCTAssertEqual(Choice.offered, AgentRegistry.shared.rows.filter { $0.roles.session && $0.roles.llm }.map {
            AgentKind(registryID: $0.id)
        }, "the registry's order")
    }

    /// The selection state waits for and picks among the offered agents only.
    func testTheStateCountsTheOfferedAgentsOnly() {
        XCTAssertEqual(Set(Choice().statuses.keys), Set(Choice.offered))
        var choice = Choice(statuses: Dictionary(uniqueKeysWithValues: Choice.offered.map { ($0, .notInstalled) }))
        XCTAssertFalse(choice.isChecking)
        XCTAssertTrue(choice.noneInstalled)
        choice.applyDefault(configured: sessionOnly.rawValue)
        XCTAssertNotEqual(choice.selected, sessionOnly)
    }

    func testOnlyTheOfferedAgentsAreProbed() async {
        let result = await OnboardingAgentCheck.run(probes(configured: nil))
        XCTAssertEqual(Set(result.statuses.keys), Set(Choice.offered))
        XCTAssertNil(result.otherProvider)
    }

    /// A session-only agent set as the AI provider has no tile, so it reads
    /// like any other provider the section does not offer.
    func testASessionOnlyConfiguredProviderIsAnotherProvider() async {
        let result = await OnboardingAgentCheck.run(probes(configured: sessionOnly.rawValue))
        XCTAssertEqual(result.otherProvider, "Sample sample-session", "the registry row's name, not the raw id")
        XCTAssertNotNil(result.otherProviderFailure)
        XCTAssertNil(result.statuses[sessionOnly])
        let unknown = await OnboardingAgentCheck.run(probes(configured: "no-such-provider"))
        XCTAssertEqual(unknown.otherProvider, "no-such-provider", "no row: the id itself")
    }

    private func probes(configured: String?) -> OnboardingAgentProbes {
        OnboardingAgentProbes(
            configuredProvider: configured, allowed: { _ in true }, locate: { _ in .notFound }, resolve: { $0 },
            help: { _, _ in nil }, test: { _, _ in OnboardingAgentTestResult(ok: false, errorCode: "transport") },
            home: "/Users/acme"
        )
    }
}
