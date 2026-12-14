import ChatWire
@testable import WatchtowerInterface
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore

/// Every load hands the connector-call tool names from the registry's
/// `tool_classes`; none when no row maps one (fail closed).
@MainActor
final class AgentRegistryLoaderSetsToolNamesTests: XCTestCase {
    private var inboxNames: Set<String>?
    private var chatNames: Set<String>?

    /// The names are process-wide and only ever grow: a test that sets them
    /// puts back what it found.
    override func setUp() {
        super.setUp()
        inboxNames = InboxListEntry.connectorCallToolNames()
        chatNames = ConnectorCallProposal.connectorCallToolNames()
    }

    override func tearDown() {
        InboxListEntry.resetConnectorCallToolNames()
        ConnectorCallProposal.resetConnectorCallToolNames()
        if let inboxNames { InboxListEntry.setConnectorCallToolNames(inboxNames) }
        if let chatNames { ConnectorCallProposal.setConnectorCallToolNames(chatNames) }
        super.tearDown()
    }

    private func load(_ registry: AgentRegistry) async -> [Set<String>] {
        var handed: [Set<String>] = []
        let loader = AgentRegistryLoader(registry: registry, runner: { nil }, setToolNames: { handed.append($0) }, log: { _ in })
        await loader.load()
        return handed
    }

    func testTheBundledRowsHandTheirNames() async {
        let handed = await load(AgentRegistry())
        XCTAssertEqual(handed, [AgentFixtures.connectorCallToolNames])
    }

    func testNoRowMappingOneHandsNothing() async throws {
        var rows = AgentRegistry.bundled.rows
        for index in rows.indices { rows[index].toolClasses = [:] }
        let handed = await load(AgentRegistry(.init(rows: rows, defaultAgent: AgentRegistry.bundled.defaultAgent)))
        XCTAssertEqual(handed, [], "no names set, not an empty set")
    }

    func testTheProductionSetterReachesTheChatCards() {
        AgentRegistryLoader.setConnectorCallToolNames(AgentFixtures.connectorCallToolNames)
        XCTAssertEqual(ConnectorCallProposal.connectorCallToolNames(), AgentFixtures.connectorCallToolNames)
        XCTAssertEqual(InboxListEntry.connectorCallToolNames(), AgentFixtures.connectorCallToolNames)
    }
}
