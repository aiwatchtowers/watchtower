@testable import ChatWire
import XCTest

/// A chat's built-in call card and row name what the call acts on (#2595): Bash and Skill rows never look alike, a
/// Skill one carries the owner's warning (ask #2119), and a built-in row's terminal reason stays visible.
final class BuiltinCallSummaryTests: XCTestCase {
    private func call(_ tool: String, _ input: String, status: String = "pending", error: String = "") -> ChatAgentAction {
        ChatAgentAction(id: 3, tool: ChatAgentAction.builtinToolCallTool, external: true,
                        argsJSON: #"{"tool":"\#(tool)","input":\#(input),"reason":"r"}"#, status: status, error: error)
    }

    func testLinesNameTheTarget() {
        XCTAssertEqual(BuiltinCallSummary.lines(for: call("Bash", #"{"command":"curl https://example.com"}"#)),
                       ["Bash: curl https://example.com"])
        XCTAssertEqual(BuiltinCallSummary.lines(for: call("Edit", #"{"file_path":"/src/acme/main.go"}"#)),
                       ["Edit: /src/acme/main.go"])
        XCTAssertEqual(BuiltinCallSummary.lines(for: call("WebFetch", #"{"url":"https://docs.example.com/a?b=c"}"#)),
                       ["WebFetch: docs.example.com"])
        XCTAssertEqual(BuiltinCallSummary.lines(for: call("Skill", #"{"skill":"keybindings-help"}"#)),
                       ["Skill: keybindings-help", "This skill can run its own allowed tools without asking again."])
        XCTAssertEqual(ActionSummaryLines.summaryLines(for: call("Bash", #"{"command":"ls"}"#)), ["Bash: ls"],
                       "the card shows the same lines")
        XCTAssertNil(BuiltinCallSummary.lines(for: ChatAgentAction(id: 1, tool: "create_target")))
    }

    func testRowLineIsClipped() {
        let long = String(repeating: "x", count: 400)
        let line = BuiltinCallSummary.rowLine(for: call("Bash", #"{"command":"\#(long)"}"#)) ?? ""
        XCTAssertEqual(line.count, 161)
        XCTAssertTrue(line.hasSuffix("…"))
    }

    func testBuiltinTerminalErrorIsNotHiddenByTheLabel() {
        let timedOut = call("Bash", #"{"command":"ls"}"#, status: "rejected", error: ConnectorCallProposal.notApprovedInTime)
        let ended = call("Bash", #"{"command":"ls"}"#, status: "failed",
                         error: ConnectorCallProposal.sessionEndedBeforeApproval)
        XCTAssertFalse(ConnectorCallProposal.labelCarriesError(timedOut))
        XCTAssertFalse(ConnectorCallProposal.labelCarriesError(ended))
        let connector = ChatAgentAction(id: 4, tool: ConnectorCallProposal.tool, status: "failed",
                                        error: ConnectorCallProposal.sessionEndedBeforeApproval)
        XCTAssertTrue(ConnectorCallProposal.labelCarriesError(connector))
    }
}
