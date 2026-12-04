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
        XCTAssertEqual(BuiltinCallSummary.headline(for: call("Edit", #"{"file_path":"/src/acme/main.go"}"#)),
                       ["Edit: /src/acme/main.go"])
        XCTAssertEqual(BuiltinCallSummary.headline(for: call("WebFetch", #"{"url":"https://docs.example.com/a?b=c"}"#)),
                       ["WebFetch: docs.example.com"])
        XCTAssertEqual(BuiltinCallSummary.headline(for: call("Skill", #"{"skill":"keybindings-help"}"#)),
                       ["Skill: keybindings-help", "This skill can run its own allowed tools without asking again."])
        XCTAssertEqual(ActionSummaryLines.summaryLines(for: call("Bash", #"{"command":"ls"}"#)), ["Bash: ls"],
                       "the card leads with the same headline")
        XCTAssertNil(BuiltinCallSummary.lines(for: ChatAgentAction(id: 1, tool: "create_target")))
    }

    /// The card shows the whole call under the headline (round 4): two Writes or two Edits that differ only in their
    /// payload never look alike, and the folder the call runs in is named.
    func testCardShowsTheWholeCall() {
        func full(_ tool: String, _ input: String) -> ChatAgentAction {
            ChatAgentAction(id: 3, tool: ChatAgentAction.builtinToolCallTool, external: true,
                            argsJSON: #"{"tool":"\#(tool)","input":\#(input),"cwd":"/src/acme","reason":"r"}"#)
        }
        let writeA = full("Write", #"{"file_path":"/src/acme/a.txt","content":"alpha"}"#)
        let writeB = full("Write", #"{"file_path":"/src/acme/a.txt","content":"beta"}"#)
        XCTAssertNotEqual(ActionSummaryLines.summaryLines(for: writeA), ActionSummaryLines.summaryLines(for: writeB))
        XCTAssertEqual(BuiltinCallSummary.lines(for: writeA),
                       ["Write: /src/acme/a.txt", "Content:\nalpha", "In: /src/acme"])
        let edit = full("Edit", #"{"file_path":"/src/acme/a.txt","old_string":"x = 1","new_string":"x = 2"}"#)
        XCTAssertEqual(BuiltinCallSummary.lines(for: edit),
                       ["Edit: /src/acme/a.txt", "Replace:\nx = 1", "With:\nx = 2", "In: /src/acme"])
        let notebook = full("NotebookEdit", #"{"notebook_path":"/src/acme/n.ipynb","new_source":"print(1)"}"#)
        XCTAssertEqual(BuiltinCallSummary.lines(for: notebook)?[1], "Source:\nprint(1)")
        let read = full("Read", #"{"file_path":"/etc/hosts","offset":10}"#)
        XCTAssertEqual(BuiltinCallSummary.lines(for: read)?[1], "Call: \(read.argsJSON)")
        XCTAssertEqual(BuiltinCallSummary.rowLine(for: writeA), "Write: /src/acme/a.txt", "the row keeps the headline")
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
