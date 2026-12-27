import XCTest
@testable import WatchtowerCore
import WatchtowerTestSupport

/// The Go↔Swift dual path of the capability table (spec 2026-11-05 §3.3):
/// `ai_models_capabilities.json` is written by Go
/// (`go test ./cmd -run TestAIModels_JSONCarriesCapabilities -update`) and
/// decoded here, so a key renamed on either side fails a test.
final class ProviderCapabilitiesTests: XCTestCase {
    private struct Fixture: Decodable {
        struct Row: Decodable {
            let id: String
            let capabilities: ProviderCapabilities
        }
        let providers: [Row]
    }

    private static func fixture() throws -> Fixture {
        let url = URL(fileURLWithPath: #filePath).deletingLastPathComponent()
            .appendingPathComponent("Fixtures/ai_models_capabilities.json")
        return try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: url))
    }

    func testDecodesGoFixture() throws {
        let rows = try Self.fixture().providers
        XCTAssertEqual(rows.map(\.id), ["claude", "codex", "ollama", "opencode", "agy", "copilot"])
        let byID = Dictionary(uniqueKeysWithValues: rows.map { ($0.id, $0.capabilities) })
        let claude = try XCTUnwrap(byID["claude"])
        XCTAssertTrue(claude.images && claude.pdfs && claude.webSearch && claude.assistantConnectors)
        XCTAssertEqual(claude.reservePeer, "codex")
        XCTAssertEqual(claude.readFolder, "tools")
        let codex = try XCTUnwrap(byID["codex"])
        XCTAssertTrue(codex.images)
        XCTAssertFalse(codex.pdfs)
        XCTAssertEqual(codex.reservePeer, "claude")
        XCTAssertEqual(codex.readFolder, "shell_sandbox")
        let ollama = try XCTUnwrap(byID["ollama"])
        XCTAssertFalse(ollama.takesAttachments)
        XCTAssertFalse(ollama.readsFolder)
        XCTAssertTrue(ollama.hasTools)
        XCTAssertEqual(ollama.reservePeer, "")
        let opencode = try XCTUnwrap(byID["opencode"])
        XCTAssertTrue(opencode.images && opencode.hasTools)
        XCTAssertFalse(opencode.pdfs || opencode.webSearch || opencode.quota || opencode.chatGate)
        XCTAssertEqual(opencode.readFolder, "none")
        XCTAssertFalse(opencode.readsFolder)
        XCTAssertEqual(opencode.reservePeer, "")
        XCTAssertEqual(opencode.connect, "none")
        let agy = try XCTUnwrap(byID["agy"])
        XCTAssertTrue(agy.images && agy.hasTools)
        XCTAssertTrue(agy.quota)
        XCTAssertFalse(agy.pdfs || agy.webSearch || agy.chatGate)
        XCTAssertEqual(agy.readFolder, "folder_tools")
        XCTAssertTrue(agy.readsFolder)
        XCTAssertEqual([agy.reservePeer, agy.connect], ["", "none"])
        let copilot = try XCTUnwrap(byID["copilot"])
        XCTAssertTrue(copilot.images && copilot.hasTools)
        XCTAssertFalse(copilot.pdfs || copilot.webSearch || copilot.chatGate)
        XCTAssertEqual(copilot.readFolder, "folder_tools")
        XCTAssertEqual([copilot.reservePeer, copilot.connect], ["", "none"])
        XCTAssertEqual([claude.connect, codex.connect, ollama.connect], ["browser", "words", "none"])
        XCTAssertEqual([claude.chatGate, codex.chatGate, ollama.chatGate], [true, false, false],
                       "only claude runs a read-folder turn with the chat tools (spec 2026-12-03 §1)")
    }

    /// The catalog reads the same rows from `ai models --json`; the reserve
    /// pair is the table's, both ways, and an unknown provider offers nothing.
    @MainActor
    func testCatalogReadsCapabilitiesAndReservePeer() {
        let catalog = AIModelCatalog(providers: ProviderCatalogFixture.providers())
        XCTAssertEqual(catalog.reservePeer(of: "claude"), "codex")
        XCTAssertEqual(catalog.reservePeer(of: "codex"), "claude")
        XCTAssertNil(catalog.reservePeer(of: "ollama"))
        XCTAssertEqual(catalog.capabilities(for: "gemini"), .none)
        XCTAssertNotNil(ProviderCapabilities.none.attachUnavailableReason)
        XCTAssertNil(catalog.capabilities(for: "codex").attachUnavailableReason)
        XCTAssertEqual(catalog.capabilities(for: "codex").pdfUnavailableReason, "PDFs need a provider that reads them.",
                       "Codex takes images, not PDFs")
        XCTAssertNil(catalog.capabilities(for: "claude").pdfUnavailableReason)
        XCTAssertNil(ProviderCapabilities.none.pdfUnavailableReason, "no attachments at all: U1's reason covers PDFs")

        XCTAssertEqual(catalog.fallbackPair(preferred: "claude"), .claudeFirst)
        XCTAssertEqual(catalog.fallbackPair(preferred: "codex"), .codexFirst)
        XCTAssertNil(catalog.fallbackPair(preferred: "ollama"), "no reserve peer, no pair")
        XCTAssertNil(AIModelCatalog().fallbackPair(preferred: "claude"), "a catalog not read knows no pair")
    }

    /// A session_ready names its provider's row; one without (the routing
    /// placeholder) decodes to nil.
    func testSessionReadyCarriesCapabilities() throws {
        let caps = #"{"tools":"watchtower+quick_connections","tool_events":true,"text_stream":"message","usage":"split","#
            + #""cost_reported":false,"images":true,"pdfs":false,"web_search":false,"read_folder":"shell_sandbox","#
            + #""turn_cap":"counted","interrupt":"kill_turn","warm_session":false,"assistant_connectors":false,"#
            + #""reserve_peer":"claude","quota":true}"#
        let line = #"{"type":"session_ready","provider":"codex","model":"m","capabilities":"# + caps + "}"
        guard case let .sessionReady(_, provider, _, _, capabilities)? = ChatEvent.parse(line) else {
            return XCTFail("not a session_ready")
        }
        XCTAssertEqual(provider, "codex")
        XCTAssertEqual(capabilities?.reservePeer, "claude")
        guard case let .sessionReady(_, _, _, _, none)? = ChatEvent.parse(#"{"type":"session_ready","routing_mode":"preferred_reserve"}"#) else {
            return XCTFail("not a session_ready")
        }
        XCTAssertNil(none)
    }

    /// A row from a CLI older than the connect column decodes, and offers no
    /// connect assistant.
    func testRowWithoutConnectDecodesAsNone() throws {
        let row = #"{"tools":"none","tool_events":false,"text_stream":"final","usage":"none","cost_reported":false,"#
            + #""images":false,"pdfs":false,"web_search":false,"read_folder":"none","turn_cap":"none","#
            + #""interrupt":"kill_turn","warm_session":false,"assistant_connectors":false,"reserve_peer":"","quota":false}"#
        let caps = try JSONDecoder().decode(ProviderCapabilities.self, from: Data(row.utf8))
        XCTAssertEqual(caps.connect, "none")
        XCTAssertEqual(caps.connectMode, ConnectCapability.none)
        XCTAssertEqual(caps, .none)
    }

    /// Only the neutral `assistant_connectors` key counts (harness modules
    /// Task 10): the legacy key Go still writes beside it is not read.
    func testAssistantConnectorsReadsOnlyTheNeutralKey() throws {
        let base = #"{"tools":"none","tool_events":false,"text_stream":"final","usage":"none","cost_reported":false,"#
            + #""images":false,"pdfs":false,"web_search":false,"read_folder":"none","turn_cap":"none","#
            + #""interrupt":"kill_turn","warm_session":false,"reserve_peer":"","quota":false,"#
        func decode(_ tail: String) throws -> ProviderCapabilities {
            try JSONDecoder().decode(ProviderCapabilities.self, from: Data((base + tail).utf8))
        }
        XCTAssertTrue(try decode(#""assistant_connectors":true}"#).assistantConnectors)
        XCTAssertFalse(try decode(#""claude_ai_tools":true,"assistant_connectors":false}"#).assistantConnectors)
        XCTAssertFalse(try decode(#""claude_ai_tools":true}"#).assistantConnectors)
    }
}
