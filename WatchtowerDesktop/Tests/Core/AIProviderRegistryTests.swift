import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore

/// The chat's providers are the agent registry's LLM rows (plan Task 10):
/// Swift names none. Spec P1: an id no LLM row has stays readable as
/// itself, never silently Claude; an unset one is the registry's primary
/// provider (`primary_provider`), never the owner's configured
/// `default_provider`.
@MainActor
final class AIProviderRegistryTests: XCTestCase {
    private var saved: AgentRegistry.Snapshot!

    override func setUp() {
        super.setUp()
        saved = AgentRegistry.shared.snapshot
    }

    override func tearDown() {
        AgentRegistry.shared.replace(saved)
        super.tearDown()
    }

    /// The bundled document with `changes` applied (nil removes a key),
    /// decoded over the bundled one as a live `agents --json` answer is.
    private func live(_ changes: [String: Any?]) throws -> AgentRegistry.Snapshot {
        var json = try XCTUnwrap(JSONSerialization.jsonObject(with: AgentRegistry.bundledData) as? [String: Any])
        for (key, value) in changes { json[key] = value }
        return try AgentRegistry.decode(try JSONSerialization.data(withJSONObject: json))
    }

    func testTheProvidersAreTheRegistrysLLMRows() {
        XCTAssertEqual(AIProvider.allCases.map(\.rawValue), AgentFixtures.llmProviders)
        XCTAssertEqual(AIProvider.allCases.map(\.id), AgentFixtures.llmProviders)
        for id in AgentFixtures.llmProviders {
            XCTAssertEqual(AIProvider(rawValue: id)?.rawValue, id)
            XCTAssertTrue(AIProvider.allCases.contains(AIProvider(registryID: id)), id)
        }
    }

    func testAnUnknownIdIsNoProviderButStaysReadable() {
        XCTAssertNil(AIProvider(rawValue: "gemini"))
        XCTAssertNil(AIProvider(rawValue: ""))
        let unknown = AIProvider.fromConfig("gemini")
        XCTAssertEqual(unknown.rawValue, "gemini", "an unknown configured provider is never silently another one")
        XCTAssertFalse(AIProvider.allCases.contains(unknown))
    }

    func testAnUnsetProviderIsTheRegistrysPrimary() {
        XCTAssertEqual(AIProvider.fromConfig(nil).rawValue, AgentFixtures.primaryProvider)
        XCTAssertEqual(AIProvider.fromConfig("").rawValue, AgentFixtures.primaryProvider)
        for id in AgentFixtures.llmProviders {
            XCTAssertEqual(AIProvider.fromConfig(id).rawValue, id)
        }
    }

    func testThePrimaryIsTheRegistrysPrimaryProvider() {
        XCTAssertEqual(AIProvider.primary.rawValue, AgentFixtures.primaryProvider)
    }

    /// The owner configured Codex (`default_provider`), then cleared
    /// `ai.provider`: an unset provider is the registry's primary, never the
    /// stale configured value.
    func testAnUnsetProviderIsThePrimaryNotTheConfiguredDefault() throws {
        AgentRegistry.shared.replace(try live(["default_provider": "codex", "primary_provider": "claude"]))
        XCTAssertEqual(AIProvider.fromConfig(nil).rawValue, "claude")
        XCTAssertEqual(AIProvider.fromConfig("").rawValue, "claude")
        XCTAssertEqual(AIProvider.primary.rawValue, "claude")
    }

    /// A live answer's `primary_provider` wins over the bundled one and over
    /// the first LLM row.
    func testALivePrimaryProviderOverridesTheBundledOne() throws {
        let snapshot = try live(["primary_provider": "codex", "default_provider": "claude"])
        XCTAssertEqual(snapshot.primaryProvider, "codex")
        AgentRegistry.shared.replace(snapshot)
        XCTAssertEqual(AIProvider.primary.rawValue, "codex")
        XCTAssertEqual(AIProvider.fromConfig(nil).rawValue, "codex")
    }

    /// An answer without `primary_provider` takes the bundled one.
    func testAnAnswerWithoutAPrimaryProviderTakesTheBundledOne() throws {
        let snapshot = try live(["primary_provider": nil, "default_provider": "codex"])
        XCTAssertEqual(snapshot.primaryProvider, AgentFixtures.primaryProvider)
        AgentRegistry.shared.replace(snapshot)
        XCTAssertEqual(AIProvider.fromConfig(nil).rawValue, AgentFixtures.primaryProvider)
    }

    /// A `primary_provider` or `default_provider` no LLM row has is never
    /// read: the primary is the first LLM row.
    func testAPrimaryOrDefaultNamingNoLLMRowFallsBackToTheFirstLLMRow() throws {
        AgentRegistry.shared.replace(try live(["primary_provider": "gemini", "default_provider": "gemini"]))
        XCTAssertEqual(AIProvider.primary.rawValue, AgentFixtures.llmProviders.first)
        XCTAssertEqual(AIProvider.fromConfig(nil).rawValue, AgentFixtures.llmProviders.first)
    }

    /// A `primary_provider` naming a row without the LLM role (a session-only
    /// agent) is never the chat's provider: the primary is the first LLM row,
    /// as `primary_agent` reads only a session row.
    func testAPrimaryProviderNamingANonLLMRowFallsBackToTheFirstLLMRow() {
        var snapshot = AgentRegistry.Snapshot.bundled(adding: "sample-agent", displayName: "Sample")
        if let index = snapshot.rows.firstIndex(where: { $0.id == "sample-agent" }) {
            snapshot.rows[index].roles.llm = false
        }
        snapshot.primaryProvider = "sample-agent"
        AgentRegistry.shared.replace(snapshot)
        XCTAssertEqual(AgentRegistry.shared.primaryProvider, AgentFixtures.llmProviders.first)
        XCTAssertEqual(AIProvider.primary.rawValue, AgentFixtures.llmProviders.first)
    }

    /// config.yaml's `ai.provider` as the app reads it (`Constants.aiProviderID`):
    /// unset or empty is the registry's primary provider, as
    /// `AIProvider.fromConfig` reads it, never a literal Claude; a set value,
    /// an unknown one included, is kept.
    func testTheConfiguredProviderIDIsThePrimaryWhenUnset() {
        var snapshot = AgentRegistry.bundled
        snapshot.primaryProvider = "codex"
        AgentRegistry.shared.replace(snapshot)
        let unset: [String?] = [nil, "", "not: [yaml", "sync:\n  poll_interval: 5m\n", "ai:\n  provider: \"\"\n"]
        for text in unset {
            XCTAssertEqual(Constants.aiProviderID(configText: text), "codex", String(describing: text))
        }
        XCTAssertEqual(Constants.aiProviderID(configText: "ai:\n  provider: ollama\n"), "ollama")
        XCTAssertEqual(Constants.aiProviderID(configText: "ai:\n  provider: gemini\n"), "gemini")
    }
}
