import XCTest
@testable import WatchtowerKit

/// The bundled `agent_capabilities.json` names the connector-call tool through `tool_classes` (harness modules); a
/// file that cannot say returns nil, so a reader fails closed.
final class AgentSessionCapabilitiesToolClassesTests: XCTestCase {
    func testBundledFileMapsTheConnectorCallTool() {
        XCTAssertEqual(AgentSessionCapabilities.bundledConnectorCallToolNames, ["claude_ai_connector_call"])
    }

    func testFileWithoutHarnessRowsCannotSay() throws {
        let table = try AgentSessionCapabilities.decode(Data(#"{"kinds": [], "agents": {}}"#.utf8))
        XCTAssertNil(table.toolNames(ofClass: "connector_call"))
    }

    func testConnectorHarnessWithoutTheNameCannotSay() throws {
        let json = #"{"kinds": [], "agents": {}, "harnesses": [{"id": "acme", "caps": {"assistant_connectors": true}}]}"#
        let table = try AgentSessionCapabilities.decode(Data(json.utf8))
        XCTAssertNil(table.toolNames(ofClass: "connector_call"))
    }

    func testNoConnectorHarnessIsAnEmptySet() throws {
        let json = #"{"kinds": [], "agents": {}, "harnesses": [{"id": "acme", "caps": {"assistant_connectors": false}}]}"#
        let table = try AgentSessionCapabilities.decode(Data(json.utf8))
        XCTAssertEqual(table.toolNames(ofClass: "connector_call"), [])
    }
}
