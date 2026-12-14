import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore

/// The plan-usage providers are the agent registry's rows with plan usage
/// (plan Task 10): their order, titles and panel contract come from the
/// rows; Swift names none.
final class PlanUsageProviderRegistryTests: XCTestCase {
    func testTheProvidersAreTheRegistrysPlanUsageRows() throws {
        XCTAssertEqual(PlanUsageProvider.allCases.map(\.rawValue), AgentFixtures.planUsageProviders)
        XCTAssertEqual(PlanUsageProvider.primary.rawValue, AgentFixtures.planUsageProviders.first)
        for id in AgentFixtures.planUsageProviders {
            let fixture = try XCTUnwrap(AgentFixtures.row(id))
            let provider = try XCTUnwrap(PlanUsageProvider(rawValue: id))
            XCTAssertEqual(provider.title, fixture.planTitle, id)
            XCTAssertEqual(provider.displayName, fixture.displayName, id)
            let policy = provider.subscription
            XCTAssertEqual(policy.layout == .grouped ? "grouped" : "compact", fixture.planLayout, id)
            XCTAssertEqual(policy.scopedIdentity, fixture.planStorage == "identity_scoped", id)
            XCTAssertEqual(policy.defaultQuotaBucket, fixture.planDefaultBucket, id)
            XCTAssertEqual(policy.sendsNotifications, fixture.planNotify, id)
            XCTAssertEqual(policy.suppliesSurfaceBreakdown, fixture.planSurfaceBreakdown, id)
        }
    }

    func testARowWithoutPlanUsageOrAnUnknownIdIsNoProvider() {
        for row in AgentFixtures.rows where !row.hasPlanUsage {
            XCTAssertNil(PlanUsageProvider(rawValue: row.id), row.id)
        }
        XCTAssertNil(PlanUsageProvider(rawValue: "gemini"))
    }

    /// The wire keeps the provider's id: an id the registry has no plan row
    /// for fails the decode, as before.
    func testTheWireDecodesOnlyRegistryProviders() throws {
        struct Box: Decodable { let provider: PlanUsageProvider }
        for id in AgentFixtures.planUsageProviders {
            let box = try JSONDecoder().decode(Box.self, from: Data(#"{"provider":"\#(id)"}"#.utf8))
            XCTAssertEqual(box.provider.rawValue, id)
        }
        XCTAssertThrowsError(try JSONDecoder().decode(Box.self, from: Data(#"{"provider":"gemini"}"#.utf8)))
    }

    /// The copy that names a provider takes its row's title and name.
    func testCopyNamesTheProviderFromItsRow() throws {
        let now = Date(timeIntervalSince1970: 1_800_000_000)
        for provider in PlanUsageProvider.allCases {
            let status = PlanUsageStatus(state: "unavailable", reason: "", plan: "", fetchedAt: nil, lastError: "",
                                         limits: [], breakdown: [], provider: provider)
            XCTAssertEqual(PlanUsagePresentation.banner(status, now: now),
                           "Sign in to \(provider.displayName) to see your plan limits.")
            let disabled = PlanUsageStatus(state: "disabled", reason: "", plan: "", fetchedAt: nil, lastError: "",
                                           limits: [], breakdown: [], provider: provider)
            XCTAssertEqual(PlanUsagePresentation.banner(disabled, now: now),
                           "\(provider.title) plan limits are turned off in Features.")
            XCTAssertEqual(PlansScreenCopy.breakdown(provider), "\(provider.title) usage by surface")
        }
        let screen = PlansScreenPresentation(statuses: [:], refreshing: Set(PlanUsageProvider.allCases), now: now)
        XCTAssertEqual(screen.providers.map(\.id), PlanUsageProvider.allCases)
    }
}
