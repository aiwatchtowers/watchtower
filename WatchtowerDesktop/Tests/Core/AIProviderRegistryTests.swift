import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore

/// The chat's providers are the agent registry's LLM rows (plan Task 10):
/// Swift names none. Spec P1: an id no LLM row has stays readable as
/// itself, never silently Claude; an unset one is the registry's default.
final class AIProviderRegistryTests: XCTestCase {
    func testTheProvidersAreTheRegistrysLLMRows() {
        XCTAssertEqual(AIProvider.allCases.map(\.rawValue), AgentFixtures.llmProviders)
        XCTAssertEqual(AIProvider.allCases.map(\.id), AgentFixtures.llmProviders)
        for id in AgentFixtures.llmProviders {
            XCTAssertEqual(AIProvider(rawValue: id)?.rawValue, id)
            XCTAssertTrue(AIProvider(registryID: id).isKnown, id)
        }
    }

    func testAnUnknownIdIsNoProviderButStaysReadable() {
        XCTAssertNil(AIProvider(rawValue: "gemini"))
        XCTAssertNil(AIProvider(rawValue: ""))
        let unknown = AIProvider.fromConfig("gemini")
        XCTAssertEqual(unknown.rawValue, "gemini", "an unknown configured provider is never silently another one")
        XCTAssertFalse(unknown.isKnown)
        XCTAssertFalse(AIProvider.allCases.contains(unknown))
    }

    func testAnUnsetProviderIsTheRegistrysDefault() {
        XCTAssertEqual(AIProvider.fromConfig(nil).rawValue, AgentFixtures.primaryProvider)
        XCTAssertEqual(AIProvider.fromConfig("").rawValue, AgentFixtures.primaryProvider)
        for id in AgentFixtures.llmProviders {
            XCTAssertEqual(AIProvider.fromConfig(id).rawValue, id)
        }
    }

    func testThePrimaryIsTheFirstLLMRow() {
        XCTAssertEqual(AIProvider.primary.rawValue, AgentFixtures.llmProviders.first)
    }
}
