import ChatWire
@testable import WatchtowerMobile
import WatchtowerInterface
import WatchtowerKit
import XCTest

/// Harness modules Task 9: the app's init hands the bundled connector-call
/// names to the Inbox rows and the chat cards before anything decodes, so an
/// older tower's approvals (no `tool_class`) are still classified.
final class ConnectorToolNamesBootstrapTests: XCTestCase {
    /// The test host launched the app, so its init already ran.
    func testAppInitFillsBothSets() throws {
        let bundled = try XCTUnwrap(AgentSessionCapabilities.bundledConnectorCallToolNames)
        XCTAssertTrue(bundled.contains("claude_ai_connector_call"))
        XCTAssertEqual(InboxListEntry.connectorCallToolNames().map { bundled.isSubset(of: $0) }, true)
        XCTAssertEqual(ConnectorCallProposal.connectorCallToolNames().map { bundled.isSubset(of: $0) }, true)
    }

    /// A bundle that cannot say (nil) sets nothing; a rerun only adds.
    func testUndecodableBundleSetsNothing() {
        let before = (InboxListEntry.connectorCallToolNames(), ConnectorCallProposal.connectorCallToolNames())
        ConnectorToolNamesBootstrap.run(names: nil)
        XCTAssertEqual(InboxListEntry.connectorCallToolNames(), before.0)
        XCTAssertEqual(ConnectorCallProposal.connectorCallToolNames(), before.1)
        ConnectorToolNamesBootstrap.run()
        XCTAssertEqual(InboxListEntry.connectorCallToolNames(), before.0)
    }
}
