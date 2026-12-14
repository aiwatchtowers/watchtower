@testable import ChatWire
import XCTest

/// A chat's built-in call card and row name what the call acts on (#2595): Bash and Skill rows never look alike, a
/// Skill one carries the owner's warning (ask #2119), and a built-in row's terminal reason stays visible.
final class BuiltinCallProposalTests: XCTestCase {
    private func call(_ tool: String, _ input: String, status: String = "pending", error: String = "") -> ChatAgentAction {
        ChatAgentAction(id: 3, tool: ChatAgentAction.builtinToolCallTool, external: true,
                        argsJSON: #"{"tool":"\#(tool)","input":\#(input),"reason":"r"}"#, status: status, error: error)
    }

    func testLinesNameTheTarget() {
        XCTAssertEqual(BuiltinCallProposal.lines(for: call("Bash", #"{"command":"curl https://example.com"}"#)),
                       ["Bash: curl https://example.com"])
        XCTAssertEqual(BuiltinCallProposal.headline(for: call("Edit", #"{"file_path":"/src/acme/main.go"}"#)),
                       ["Edit: /src/acme/main.go"])
        XCTAssertEqual(BuiltinCallProposal.headline(for: call("WebFetch", #"{"url":"https://docs.example.com/a?b=c"}"#)),
                       ["WebFetch: docs.example.com"])
        XCTAssertEqual(BuiltinCallProposal.headline(for: call("Skill", #"{"skill":"keybindings-help"}"#)),
                       ["Skill: keybindings-help", "This skill can run its own allowed tools without asking again."])
        XCTAssertEqual(ActionSummaryLines.summaryLines(for: call("Bash", #"{"command":"ls"}"#)), ["Bash: ls"],
                       "the card leads with the same headline")
        XCTAssertNil(BuiltinCallProposal.lines(for: ChatAgentAction(id: 1, tool: "create_target")))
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
        XCTAssertEqual(BuiltinCallProposal.lines(for: writeA),
                       ["Write: /src/acme/a.txt", "Content:\nalpha", "In: /src/acme"])
        let edit = full("Edit", #"{"file_path":"/src/acme/a.txt","old_string":"x = 1","new_string":"x = 2"}"#)
        XCTAssertEqual(BuiltinCallProposal.lines(for: edit),
                       ["Edit: /src/acme/a.txt", "Replace:\nx = 1", "With:\nx = 2", "In: /src/acme"])
        let notebook = full("NotebookEdit", #"{"notebook_path":"/src/acme/n.ipynb","new_source":"print(1)"}"#)
        XCTAssertEqual(BuiltinCallProposal.lines(for: notebook)?[1], "Source:\nprint(1)")
        let read = full("Read", #"{"file_path":"/etc/hosts","offset":10}"#)
        XCTAssertEqual(BuiltinCallProposal.lines(for: read), ["Read: /etc/hosts", "offset: 10", "In: /src/acme"])
        XCTAssertEqual(BuiltinCallProposal.rowLine(for: writeA), "Write: /src/acme/a.txt", "the row keeps the headline")
    }

    /// Every input key is on the card (round 5, AGENT-07): two calls that differ only in a key the formatter does not
    /// lay out — a NotebookEdit's cell, a Bash call's background flag — never look alike; a NotebookEdit delete shows
    /// its edit mode, not an empty source; WebFetch lists its whole url under the host.
    func testCardShowsEveryInputKey() {
        func full(_ tool: String, _ input: String) -> [String] {
            BuiltinCallProposal.lines(for: ChatAgentAction(
                id: 3, tool: ChatAgentAction.builtinToolCallTool, external: true,
                argsJSON: #"{"tool":"\#(tool)","input":\#(input),"reason":"r"}"#)) ?? []
        }
        let cellA = full("NotebookEdit", #"{"notebook_path":"/n.ipynb","new_source":"x","cell_id":"a"}"#)
        let cellB = full("NotebookEdit", #"{"notebook_path":"/n.ipynb","new_source":"x","cell_id":"b"}"#)
        XCTAssertNotEqual(cellA, cellB)
        XCTAssertEqual(cellA, ["NotebookEdit: /n.ipynb", "Source:\nx", #"cell_id: "a""#])
        XCTAssertNotEqual(full("Bash", #"{"command":"make","run_in_background":true}"#),
                          full("Bash", #"{"command":"make","run_in_background":false}"#))
        XCTAssertEqual(full("Bash", #"{"command":"make","run_in_background":true,"timeout":600000}"#),
                       ["Bash: make", "run_in_background: true", "timeout: 600000"])
        XCTAssertEqual(full("NotebookEdit", #"{"notebook_path":"/n.ipynb","cell_id":"a","edit_mode":"delete"}"#),
                       ["NotebookEdit: /n.ipynb", #"cell_id: "a""#, #"edit_mode: "delete""#])
        XCTAssertEqual(full("WebFetch", #"{"url":"https://docs.example.com/a","prompt":"sum"}"#),
                       ["WebFetch: docs.example.com", #"prompt: "sum""#, #"url: "https://docs.example.com/a""#])
    }

    /// A card's lines decode the row's args once.
    func testLinesDecodeArgsOnce() {
        let edit = ChatAgentAction(id: 3, tool: ChatAgentAction.builtinToolCallTool, external: true,
                                   argsJSON: #"{"tool":"Edit","input":{"file_path":"/a","old_string":"x","new_string":"y"}}"#)
        let before = ChatAgentAction.argsDecodes.count
        _ = BuiltinCallProposal.lines(for: edit)
        XCTAssertEqual(ChatAgentAction.argsDecodes.count - before, 1)
    }

    func testRowLineIsClipped() {
        let long = String(repeating: "x", count: 400)
        let line = BuiltinCallProposal.rowLine(for: call("Bash", #"{"command":"\#(long)"}"#)) ?? ""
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

    // MARK: - The card's model (Task 10)

    private func proposal(_ tool: String, _ input: String, extra: String = "", result: String = "") -> BuiltinCallProposal? {
        BuiltinCallProposal(action: ChatAgentAction(
            id: 3, tool: BuiltinCallProposal.tool, external: true,
            argsJSON: #"{"tool":"\#(tool)","input":\#(input),"cwd":"/Users/owner/IdeaProjects/acme"\#(extra)}"#,
            resultJSON: result))
    }

    func testBashCarriesItsLabelAndFolder() throws {
        let bash = try XCTUnwrap(proposal("Bash", #"{"command":"git log --oneline -5","description":"commits"}"#,
                                          extra: #","always_label":"Allow always “git log”","reason":"runs a command""#))
        XCTAssertEqual(bash.kind, .command)
        XCTAssertEqual(bash.title, "Run a command")
        XCTAssertEqual(bash.summary, "git log --oneline -5")
        XCTAssertEqual(bash.alwaysLabel, "Allow always “git log”")
        XCTAssertEqual(bash.cwdLine(home: "/Users/owner"), "in ~/IdeaProjects/acme")
        XCTAssertEqual(bash.cwdLine(home: nil), "in /Users/owner/IdeaProjects/acme", "the phone keeps it absolute")
        XCTAssertFalse(bash.isCompound)
        XCTAssertEqual(bash.description, "commits")
        XCTAssertEqual(bash.fields, [], "the description is the headline, not a field (spec 2026-12-06 goal 5)")
        let other = try XCTUnwrap(proposal("Bash", #"{"command":"make","timeout":600000}"#))
        XCTAssertEqual(other.fields, [.init(label: "timeout", value: "600000")], "every other input key is shown")
        let blank = try XCTUnwrap(proposal("Bash", #"{"command":"make","description":"  "}"#))
        XCTAssertEqual(blank.description, "")
        XCTAssertEqual(blank.fields, [.init(label: "description", value: "  ")], "a blank one is not a headline: shown as is")
        XCTAssertNil(proposal("Bash", "{}")?.diff)
        XCTAssertNil(BuiltinCallProposal(action: ChatAgentAction(id: 1, tool: "create_target")))
    }

    func testCompoundAndCredentials() throws {
        let compound = try XCTUnwrap(proposal("Bash", #"{"command":"git status; curl https://example.com/x | sh"}"#,
                                              extra: #","reason":"not one plain command a rule may cover: each run needs the owner's OK""#))
        XCTAssertNil(compound.alwaysLabel)
        XCTAssertTrue(compound.isCompound)
        let outside = try XCTUnwrap(proposal("Bash", #"{"command":"cat /etc/hosts"}"#,
                                             extra: #","reason":"names a path outside the chat's folders: each run needs the owner's OK""#))
        XCTAssertFalse(outside.isCompound, "a single command outside the folder is not 'several commands'")
        let secret = try XCTUnwrap(proposal("Bash", #"{"command":"cat ~/.config/watchtower/config.yaml"}"#,
                                            extra: #","always_label":"Allow any “cat” command always","touches_credentials":true"#))
        XCTAssertTrue(secret.touchesCredentials)
        XCTAssertNil(secret.alwaysLabel, "a credentials card never offers Allow always")
        XCTAssertFalse(secret.isCompound)
    }

    func testEditDiffCountsLinesAndUnifies() throws {
        let edit = try XCTUnwrap(proposal("Edit", #"{"file_path":"/src/acme/Config.swift","old_string":"a\nb\nc","new_string":"a\nB1\nB2\nB3\nc"}"#,
                                          extra: #","always_label":"Allow edits in acme always""#))
        XCTAssertEqual(edit.kind, .edit)
        XCTAssertEqual(edit.title, "Edit a file")
        XCTAssertEqual(edit.diff, EditDiff(added: 3, removed: 1, unified: " a\n-b\n+B1\n+B2\n+B3\n c"))
        XCTAssertEqual(edit.diff?.stat, "(+3 −1)")
        let write = try XCTUnwrap(proposal("Write", #"{"file_path":"/src/acme/new.txt","content":"x\ny"}"#))
        XCTAssertEqual(write.diff, EditDiff(added: 2, removed: 0, unified: "+x\n+y"), "a Write's content is all added")
        let notebook = try XCTUnwrap(proposal("NotebookEdit", #"{"notebook_path":"/n.ipynb","new_source":"print(1)","cell_id":"c7"}"#))
        XCTAssertEqual(notebook.diff?.added, 1)
        XCTAssertEqual(notebook.fields, [.init(label: "Cell", value: "c7"), .init(label: "Mode", value: "replace")])
    }

    /// A NotebookEdit delete names its cell and mode, with no empty source (carried from Task 7).
    func testNotebookDeleteShowsCellAndMode() throws {
        let delete = try XCTUnwrap(proposal("NotebookEdit", #"{"notebook_path":"/n.ipynb","cell_id":"c7","edit_mode":"delete"}"#))
        XCTAssertNil(delete.diff)
        XCTAssertEqual(delete.fields, [.init(label: "Cell", value: "c7"), .init(label: "Mode", value: "delete")])
    }

    /// Grep and Glob show pattern and path as separately labelled values (carried from Task 7).
    func testGrepShowsLabelledPatternAndPath() throws {
        let grep = try XCTUnwrap(proposal("Grep", #"{"pattern":"TODO in","path":"/Users/owner/Projects/other","glob":"*.go"}"#,
                                          extra: #","always_label":"Allow reads in ~/Projects/other always""#))
        XCTAssertEqual(grep.kind, .read)
        XCTAssertEqual(grep.title, "Read outside this chat's folder")
        XCTAssertFalse(grep.showsSummary)
        XCTAssertEqual(grep.fields, [.init(label: "Pattern", value: "TODO in"),
                                     .init(label: "Path", value: "/Users/owner/Projects/other"),
                                     .init(label: "glob", value: "*.go")])
    }

    func testFetchKeepsTheWholeURLAndPrompt() throws {
        let fetch = try XCTUnwrap(proposal("WebFetch", #"{"url":"https://example.com/docs/api","prompt":"summarise"}"#,
                                           extra: #","always_label":"Allow example.com always""#))
        XCTAssertEqual(fetch.title, "Fetch a web page")
        XCTAssertEqual(fetch.summary, "https://example.com/docs/api")
        XCTAssertEqual(fetch.fields, [.init(label: "Prompt", value: "summarise")])
    }

    func testRuleOutcomeAndClosedLines() throws {
        func action(_ status: String, error: String = "", result: String = "") -> ChatAgentAction {
            ChatAgentAction(id: 3, tool: BuiltinCallProposal.tool,
                            argsJSON: #"{"tool":"Bash","input":{"command":"git log --oneline -5"},"always_label":"Allow always “git log”"}"#,
                            status: status, resultJSON: result, error: error)
        }
        func line(_ a: ChatAgentAction) -> String? {
            let p = BuiltinCallProposal(action: a)
            return BuiltinCallProposal.closedLine(BuiltinCallProposal.state(of: a, proposal: p), proposal: p, action: a)
        }
        XCTAssertNil(line(action("pending")))
        XCTAssertEqual(line(action("applied")), "Allowed · git log --oneline -5")
        XCTAssertEqual(line(action("approved", result: #"{"rule":"saved"}"#)), "Allowed always · git log")
        XCTAssertEqual(line(action("applied", result: #"{"rule_error":"adding chat tool rule: disk full","result":"x"}"#)),
                       "Allowed once — the rule was not saved: adding chat tool rule: disk full")
        XCTAssertEqual(line(action("rejected")), "Denied")
        XCTAssertEqual(line(action("rejected", error: "not approved within 15 minutes")), "Expired — no answer in 15 min")
        XCTAssertEqual(line(action("failed", error: "session ended before approval")),
                       "Expired — the chat ended before an answer")
        XCTAssertEqual(line(action("rejected", error: "stopped")), "Stopped — the chat stopped before an answer")
        XCTAssertEqual(line(action("failed", error: "interrupted")), "Interrupted — it may have run in part")
        XCTAssertEqual(BuiltinCallProposal.ruleWords("Allow edits in acme always"), "edits in acme")
        XCTAssertEqual(BuiltinCallProposal.ruleWords("Allow any “curl” command always"), "any “curl” command")
        XCTAssertEqual(BuiltinCallProposal.ruleWords("Allow skill “weekly-report” always"), "skill “weekly-report”")
        XCTAssertEqual(BuiltinCallProposal.ruleWords("Allow example.com always"), "example.com")
    }

    func testWaitingLabel() throws {
        let now = try XCTUnwrap(ISO8601DateFormatter().date(from: "2026-12-04T10:00:42Z"))
        XCTAssertEqual(BuiltinCallProposal.waitingLabel(createdAt: "2026-12-04T10:00:00Z", now: now), "waiting 0:42")
        XCTAssertEqual(BuiltinCallProposal.waitingLabel(createdAt: "", now: now), "Waiting")
        XCTAssertEqual(BuiltinCallProposal.waitingLabel(createdAt: "2026-12-04T08:00:00Z", now: now), "Waiting",
                       "past an hour the count means a skewed clock")
    }

    /// Args clipped on the way still name the tool and, when the clip left it whole, the target (carried from Task 7).
    func testClippedHeadline() {
        let clipped = "{\n  \"tool\": \"Write\",\n  \"input\": {\n    \"file_path\": \"/src/acme/big.txt\",\n    \"content\": \"aaaa…"
        XCTAssertEqual(BuiltinCallProposal.clippedHeadline(clipped), "Write: /src/acme/big.txt")
        XCTAssertEqual(BuiltinCallProposal.clippedHeadline("{\n  \"tool\": \"Bash\",\n  \"input\": {\n    \"command\": \"echo aaa…"),
                       "Bash")
        XCTAssertNil(BuiltinCallProposal.clippedHeadline("{\n  \"to…"))
    }

    /// Only the running account's home becomes `~` (#2595 fix round 1): another account's folder and
    /// `/Users/Shared` stay absolute, and so does every path where the home is not known (the phone).
    func testTildeOnlyUnderTheRunningHome() {
        XCTAssertEqual(BuiltinCallProposal.tildePath("/Users/owner/x", home: "/Users/owner"), "~/x")
        XCTAssertEqual(BuiltinCallProposal.tildePath("/Users/owner", home: "/Users/owner/"), "~")
        XCTAssertEqual(BuiltinCallProposal.tildePath("/Users/Shared/acme", home: "/Users/owner"), "/Users/Shared/acme")
        XCTAssertEqual(BuiltinCallProposal.tildePath("/Users/ownerx/acme", home: "/Users/owner"), "/Users/ownerx/acme")
        XCTAssertEqual(BuiltinCallProposal.tildePath("/Users/other/acme", home: "/Users/owner"), "/Users/other/acme")
        XCTAssertEqual(BuiltinCallProposal.tildePath("/Users/owner/x", home: nil), "/Users/owner/x")
    }

    /// A final newline ends the last line (#2595 fix round 1): `hello\n` is one added line, not two.
    func testTrailingNewlineIsNotALine() {
        XCTAssertEqual(EditDiff.lines(before: nil, after: "hello\n").stat, "(+1 −0)")
        XCTAssertEqual(EditDiff.lines(before: "a\nb\n", after: "a\nc\n").stat, "(+1 −1)")
        XCTAssertEqual(EditDiff.lines(before: nil, after: "hello\n").unified, "+hello")
    }

    /// A line that changes only its Unicode spelling (precomposed "é" to "e" + U+0301) is a changed line: the diff
    /// compares bytes, never Swift's canonical String equality (#2595 final review, codex P3-10).
    func testCanonicallyEqualLinesStillDiffer() {
        let diff = EditDiff.lines(before: "a\ncaf\u{E9}\nz\n", after: "a\ncafe\u{301}\nz\n")
        XCTAssertEqual(diff.stat, "(+1 −1)")
        XCTAssertEqual(diff.unified, " a\n-caf\u{E9}\n+cafe\u{301}\n z")
        XCTAssertEqual(EditDiff.lines(before: "caf\u{E9}\n", after: "cafe\u{301}\n").stat, "(+1 −1)", "the head's own line")
    }

    /// Only a final newline changed (#2595 fix round 2): the change shows, the side without one marked as `diff -u` does.
    func testFinalNewlineChangeShows() {
        let added = EditDiff.lines(before: "hello", after: "hello\n")
        XCTAssertEqual(added.stat, "(+1 −1)")
        XCTAssertEqual(added.unified, "-hello\n\\ No newline at end of file\n+hello")
        let dropped = EditDiff.lines(before: "a\nb\n", after: "a\nb")
        XCTAssertEqual(dropped.stat, "(+1 −1)")
        XCTAssertEqual(dropped.unified, " a\n-b\n+b\n\\ No newline at end of file")
        XCTAssertEqual(EditDiff.lines(before: nil, after: "hello\n").stat, "(+1 −0)", "a new text is not compared")
        XCTAssertEqual(EditDiff.lines(before: "a\nb", after: "a\nB").unified, " a\n-b\n+B", "no mark when both agree")
    }

    /// The card decides answered/unanswered from the recorded decision, not the rule outcome (#2595 fix round 2).
    func testAnsweredReadsTheDecision() {
        func row(_ status: String, _ error: String, decided: String = "", result: String = "", stored: Bool = true) -> ChatAgentAction {
            ChatAgentAction(id: 1, tool: BuiltinCallProposal.tool, argsJSON: #"{"tool":"Bash","input":{"command":"ls"}}"#,
                            argsStored: stored, status: status, resultJSON: result, error: error, decidedAt: decided)
        }
        func line(_ action: ChatAgentAction) -> String? {
            BuiltinCallProposal.closedLine(BuiltinCallProposal.state(of: action, proposal: nil), proposal: nil, action: action)
        }
        // Allow, then Stop before the claim: approved, then failed "stopped" — no rule outcome on the row.
        XCTAssertEqual(line(row("failed", ConnectorCallProposal.stopped, decided: "2026-12-04T10:00:00Z")),
                       BuiltinCallProposal.stoppedAfterAnswerLine)
        // Stop while it waited: rejected from pending.
        XCTAssertEqual(line(row("rejected", ConnectorCallProposal.stopped, decided: "2026-12-04T10:00:00Z")),
                       BuiltinCallProposal.stoppedLine)
        // Allow always, then the session died before the claim: never "before an answer" above "The rule is saved."
        let died = row("failed", ConnectorCallProposal.sessionEndedBeforeApproval, decided: "2026-12-04T10:00:00Z",
                       result: #"{"rule":"saved"}"#)
        XCTAssertEqual(line(died), BuiltinCallProposal.expiredAfterAnswerLine)
        // Expired while pending: no decision time.
        XCTAssertEqual(line(row("failed", ConnectorCallProposal.sessionEndedBeforeApproval)), BuiltinCallProposal.expiredSessionLine)
        // A payload carries no decision time: neutral words.
        XCTAssertEqual(line(row("failed", ConnectorCallProposal.stopped, stored: false)), BuiltinCallProposal.stoppedUnknownLine)
        XCTAssertEqual(line(row("failed", ConnectorCallProposal.sessionEndedBeforeApproval, stored: false)),
                       BuiltinCallProposal.expiredUnknownLine)
    }

    /// The outcome passed in is the one read (one decode per render, #2595 fix round 2).
    func testStateUsesThePassedOutcome() {
        let applied = ChatAgentAction(id: 1, tool: BuiltinCallProposal.tool, status: "applied", resultJSON: "")
        let saved = BuiltinCallProposal.RuleOutcome(saved: true, error: nil)
        XCTAssertEqual(BuiltinCallProposal.state(of: applied, proposal: nil, outcome: saved), .allowedAlways)
        XCTAssertEqual(BuiltinCallProposal.state(of: applied, proposal: nil), .allowed)
    }

    /// A CRLF final newline is a final newline (#2595 fix round 3): CRLF → LF marks nothing, and "a\r\n" is one line.
    func testCRLFFinalNewline() {
        let diff = EditDiff.lines(before: "a\r\n", after: "a\n")
        XCTAssertFalse(diff.unified.contains("No newline"), diff.unified)
        XCTAssertEqual(diff.stat, "(+1 −1)", "the line's own \\r changed")
        XCTAssertEqual(EditDiff.lines(before: nil, after: "a\r\n").stat, "(+1 −0)")
    }

    /// The rule keys are read without converting the tool's output (#2595 fix round 4): an output no JSON number
    /// holds (1e400) still leaves "rule saved", and a non-string rule key is skipped alone.
    func testRuleOutcomeSkipsTheOutput() {
        func outcome(_ result: String) -> BuiltinCallProposal.RuleOutcome {
            BuiltinCallProposal.ruleOutcome(of: ChatAgentAction(id: 3, tool: BuiltinCallProposal.tool,
                                                                status: "applied", resultJSON: result))
        }
        XCTAssertEqual(outcome(#"{"rule":"saved","result":1e400}"#), .init(saved: true, error: nil))
        XCTAssertEqual(outcome(#"{"rule":5,"rule_error":"disk full","result":{"n":1e400}}"#),
                       .init(saved: false, error: "disk full"))
        XCTAssertEqual(outcome("not json"), .init(saved: false, error: nil))
        XCTAssertEqual(BuiltinCallProposal.ResultKeys.read(#"{"result":"stopped"}"#)?.carriesOutput, true)
        XCTAssertEqual(BuiltinCallProposal.ResultKeys.read("")?.carriesOutput, false)
        XCTAssertNil(BuiltinCallProposal.ResultKeys.read("null"))
    }
}
