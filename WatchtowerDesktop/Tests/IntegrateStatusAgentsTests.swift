import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// `integrate status --json`'s `agents[]` (#2850): the Desktop reads each
/// agent's part from it, and decodes the older Claude-top-level + `codex{}`
/// shape only when `agents` is absent. Both shapes give the same view state.
final class IntegrateStatusAgentsTests: XCTestCase {
    private func decode(_ json: String) throws -> WorkbenchInstallStatus {
        try JSONDecoder().decode(WorkbenchInstallStatus.self, from: Data(json.utf8))
    }

    /// The fields the page and the session start read off a status.
    private struct ViewState: Equatable {
        let needsRepair: Bool
        let found: [String: Bool]
        let skill: [String: Bool]
        let groupPrompt: [String: Bool]
    }

    private func viewState(_ s: WorkbenchInstallStatus) -> ViewState {
        let ids = AgentRegistry.shared.sessionRows.map(\.id)
        let kinds = ids.map(AgentKind.init(registryID:))
        return ViewState(
            needsRepair: s.needsRepair,
            found: Dictionary(uniqueKeysWithValues: zip(ids, kinds.map(s.agentFound))),
            skill: Dictionary(uniqueKeysWithValues: zip(ids, kinds.map { s.agentParts[$0]?.skill ?? false })),
            groupPrompt: Dictionary(uniqueKeysWithValues: zip(ids, kinds.map(s.skillKnowsGroupPrompt)))
        )
    }

    private let oldTop = #""skill":"unchanged","hook":true,"mcp":true,"claude_found":true,"group_prompt":false"#

    private func oldShape(codex: String) -> String {
        "{\(oldTop),\"codex\":\(codex)}"
    }

    private func newShape(codex: String, agents: String) -> String {
        "{\(oldTop),\"codex\":\(codex),\"agents\":\(agents)}"
    }

    private let claudePart = #"{"id":"claude","found":true,"skill":true,"mcp":true,"group_prompt":false,"state":"ready","summary":"s","#
        + #""repair_argv":["integrate","claude-code","--workbench","7"]}"#

    func testBothShapesGiveTheSameViewState() throws {
        let readyCodex = #"{"found":true,"skill":true,"hooks_trusted":true,"imported_duplicates":false}"#
        let readyPart = #"{"id":"codex","found":true,"skill":true,"mcp":null,"group_prompt":true,"state":"ready","summary":"s","repair_argv":[]}"#
        XCTAssertEqual(viewState(try decode(oldShape(codex: readyCodex))),
                       viewState(try decode(newShape(codex: readyCodex, agents: "[\(claudePart),\(readyPart)]"))))

        let brokenCodex = #"{"found":true,"skill":true,"hooks_trusted":false,"imported_duplicates":false}"#
        let brokenPart = #"{"id":"codex","found":true,"skill":true,"mcp":null,"group_prompt":true,"state":"broken","summary":"s","#
            + #""repair_argv":["integrate","codex","--workbench","7"]}"#
        let old = try decode(oldShape(codex: brokenCodex))
        let new = try decode(newShape(codex: brokenCodex, agents: "[\(claudePart),\(brokenPart)]"))
        XCTAssertTrue(old.needsRepair)
        XCTAssertEqual(viewState(old), viewState(new))
    }

    /// The parts come from `agents[]` when it is there, not the old fields:
    /// a newer CLI's word wins.
    func testAgentsArrayWins() throws {
        let readyCodex = #"{"found":true,"skill":true,"hooks_trusted":true,"imported_duplicates":false}"#
        let gone = #"{"id":"codex","found":false,"skill":false,"mcp":null,"group_prompt":true,"state":"absent","summary":"","repair_argv":[]}"#
        let status = try decode(newShape(codex: readyCodex, agents: "[\(claudePart),\(gone)]"))
        XCTAssertFalse(status.agentFound(AgentKind(registryID: "codex")))
        XCTAssertEqual(status.agents.map(\.id), ["claude", "codex"])
    }

    /// A session agent a newer CLI knows and this build's fixture does not
    /// is still found; a broken one turns Repair on. Its id never becomes
    /// another agent (P1).
    func testAThirdAgentIsFound() throws {
        let third = #"{"id":"acme-agent","found":true,"skill":true,"mcp":null,"group_prompt":false,"state":"broken","#
            + #""summary":"Acme: broken","notice":"redo","repair_argv":["integrate","acme","--workbench","7"],"#
            + #""trust_error":"timeout","future_key":1}"#
        let status = try decode(#"{"skill":"unchanged","hook":true,"mcp":true,"agents":["# + claudePart + "," + third + "]}")
        let acme = AgentKind(registryID: "acme-agent")
        XCTAssertTrue(status.agentFound(acme))
        XCTAssertFalse(status.skillKnowsGroupPrompt(acme))
        XCTAssertTrue(status.needsRepair)
        let part = try XCTUnwrap(status.agents.last)
        XCTAssertEqual(part.state, .broken)
        XCTAssertEqual(part.notice, "redo")
        XCTAssertEqual(part.trustError, "timeout")
        XCTAssertEqual(part.repairArgv, ["integrate", "acme", "--workbench", "7"])
        XCTAssertNil(part.mcp)
        XCTAssertTrue(status.agentFound(AgentKind(registryID: "claude")))
    }

    /// An unknown state from a newer CLI is its own state: never ready, and
    /// no Repair for it by itself.
    func testAnUnknownStateIsNoRepair() throws {
        let odd = #"{"id":"codex","found":true,"skill":true,"mcp":null,"group_prompt":true,"state":"warming_up","summary":"","#
            + #""repair_argv":["integrate","codex","--workbench","7"]}"#
        let status = try decode(#"{"skill":"unchanged","hook":true,"mcp":true,"agents":["# + claudePart + "," + odd + "]}")
        XCTAssertEqual(status.agents.last?.state, .unknown)
        XCTAssertNotEqual(status.agents.last?.state, .ready)
        XCTAssertFalse(status.needsRepair)
    }

    /// An unknown state does not hide what the older fields of the same
    /// status say: a missing skill still turns Repair on for that part.
    func testAnUnknownStateKeepsTheLegacyNeedsRepair() throws {
        let odd = claudePart.replacingOccurrences(of: #""state":"ready""#, with: #""state":"warming_up""#)
        let status = try decode(#"{"skill":"missing","hook":true,"mcp":true,"agents":["# + odd + "]}")
        XCTAssertTrue(status.needsRepair)
        XCTAssertEqual(status.repairParts.map(\.id), ["claude"])
    }

    /// The Codex part in a state this build does not know, whose older
    /// `codex` object calls it broken, still asks for Repair (the shared
    /// `isBroken` rule), never "Set up Codex".
    func testAnUnknownCodexStateKeepsTheLegacyCodexRepair() throws {
        let brokenCodex = #"{"found":true,"skill":true,"hooks_trusted":false,"imported_duplicates":false}"#
        let odd = #"{"id":"codex","found":true,"skill":true,"mcp":null,"group_prompt":true,"state":"warming_up","summary":"","#
            + #""repair_argv":["integrate","codex","--workbench","7"]}"#
        let status = try decode(newShape(codex: brokenCodex, agents: "[\(claudePart),\(odd)]"))
        XCTAssertTrue(status.codexNeedsRepair)
        XCTAssertFalse(status.codexNeedsSetup)

        let readyCodex = #"{"found":true,"skill":true,"hooks_trusted":true,"imported_duplicates":false}"#
        XCTAssertFalse(try decode(newShape(codex: readyCodex, agents: "[\(claudePart),\(odd)]")).codexNeedsRepair)
    }

    /// A broken part without a repair argv (or with one that is not an
    /// `integrate` command) does not turn Repair on; the install help says why.
    func testABrokenPartRepairCannotRunIsNoRepair() throws {
        for argv in ["[]", #"["targets","delete","1"]"#] {
            let third = #"{"id":"acme-agent","found":true,"skill":true,"group_prompt":true,"state":"broken","#
                + #""summary":"Acme: broken","notice":"Acme hooks are off","repair_argv":"# + argv + "}"
            let status = try decode(#"{"skill":"unchanged","hook":true,"mcp":true,"agents":["# + claudePart + "," + third + "]}")
            XCTAssertFalse(status.needsRepair, argv)
            XCTAssertEqual(status.unrepairableParts.map(\.id), ["acme-agent"], argv)
            XCTAssertTrue(status.repairHelp.contains("Repair install cannot run"), status.repairHelp)
            XCTAssertTrue(status.repairHelp.contains("Acme hooks are off"), status.repairHelp)
        }
    }

    /// A part in a state this build does not know whose older fields call it
    /// broken, with no argv Repair may run, is listed as one Repair cannot
    /// fix — the top part's line says why too.
    func testAnUnknownBrokenPartWithoutArgvIsUnrepairable() throws {
        let odd = claudePart.replacingOccurrences(of: #""state":"ready""#, with: #""state":"warming_up""#)
            .replacingOccurrences(of: #"["integrate","claude-code","--workbench","7"]"#, with: "[]")
        let status = try decode(#"{"skill":"missing","hook":true,"mcp":true,"agents":["# + odd + "]}")
        XCTAssertFalse(status.needsRepair)
        XCTAssertEqual(status.unrepairableParts.map(\.id), ["claude"])
        let name = AgentKind(registryID: "claude").displayName
        XCTAssertTrue(status.repairHelp.contains("\(name) needs a fix Repair install cannot run"), status.repairHelp)
    }

    /// Repair never runs an argv that removes the install.
    func testARemovingArgvIsNeverRun() async throws {
        for argv in [#"["integrate","remove","--workbench","7"]"#, #"["integrate","codex","--remove","--workbench","7"]"#] {
            let part = #"{"id":"codex","found":true,"skill":true,"group_prompt":true,"state":"broken","repair_argv":"# + argv + "}"
            let status = try decode(#"{"skill":"unchanged","hook":true,"mcp":true,"agents":["# + claudePart + "," + part + "]}")
            XCTAssertFalse(status.needsRepair, argv)
            XCTAssertEqual(status.unrepairableParts.map(\.id), ["codex"], argv)
            let runner = FakeCLIRunner()
            let parsed = try XCTUnwrap(status.agents.last?.repairArgv)
            do {
                try await WorkbenchCLI(runner: runner).runRepair(argv: parsed)
                XCTFail("a removing argv ran: \(argv)")
            } catch {}
            XCTAssertEqual(runner.invocations, [], argv)
        }
    }

    /// "Set up Codex" and its notice read Codex's `agents[]` row when the
    /// CLI sends one; the older `codex` object only without it.
    func testTheCodexRowDecidesSetUpCodex() throws {
        let bareCodex = #"{"found":true,"skill":false,"hooks_trusted":false,"imported_duplicates":false}"#
        let readyCodex = #"{"found":true,"skill":true,"hooks_trusted":true,"imported_duplicates":false}"#
        let readyRow = #"{"id":"codex","found":true,"skill":true,"group_prompt":true,"state":"ready"}"#
        let bareRow = #"{"id":"codex","found":true,"skill":false,"group_prompt":true,"state":"not_set_up","#
            + #""repair_argv":["integrate","codex","--workbench","7"]}"#

        let rowReady = try decode(newShape(codex: bareCodex, agents: "[\(claudePart),\(readyRow)]"))
        XCTAssertFalse(rowReady.codexNeedsSetup)
        XCTAssertNil(rowReady.codexSetupNotice(failure: nil))

        let rowBare = try decode(newShape(codex: readyCodex, agents: "[\(claudePart),\(bareRow)]"))
        XCTAssertTrue(rowBare.codexNeedsSetup)
        XCTAssertNotNil(rowBare.codexSetupNotice(failure: nil))

        XCTAssertTrue(try decode(oldShape(codex: bareCodex)).codexNeedsSetup, "an older CLI: the codex object")
    }

    /// A Codex row with no step this build may run reads as a state, not a
    /// failed run: a neutral title, the no-step help, and the menu's
    /// disabled Set up Codex names that reason. A real failed run keeps
    /// "Codex setup failed".
    func testACodexRowWithoutAStepIsNotAFailedSetup() throws {
        let bareCodex = #"{"found":true,"skill":false,"hooks_trusted":false,"imported_duplicates":false}"#
        let noStepRow = #"{"id":"codex","found":true,"skill":false,"group_prompt":true,"state":"not_set_up","#
            + #""repair_argv":["integrate","codex","--remove"]}"#
        let status = try decode(newShape(codex: bareCodex, agents: "[\(claudePart),\(noStepRow)]"))
        XCTAssertFalse(status.canSetUpCodex)

        for failure in [nil, status.codexNoStepError] {
            let notice = try XCTUnwrap(status.codexSetupNotice(failure: failure))
            XCTAssertEqual(notice.title, "Codex: not set up", failure ?? "no failure")
            XCTAssertEqual(notice.help, status.codexNoStepError)
            XCTAssertFalse(notice.isWarning, "a state, not a broken install or a failed run")
        }
        let failed = try XCTUnwrap(status.codexSetupNotice(failure: "Setting up Codex failed: timed out"))
        XCTAssertEqual(failed.title, "Codex setup failed")
        XCTAssertEqual(failed.help, "Setting up Codex failed: timed out")
        XCTAssertTrue(failed.isWarning, "a real failed run is the warning")

        XCTAssertEqual(status.codexSetUpHelp, status.codexNoStepError, "the disabled button carries its reason")
        let bareRow = #"{"id":"codex","found":true,"skill":false,"group_prompt":true,"state":"not_set_up","#
            + #""repair_argv":["integrate","codex","--workbench","7"]}"#
        let offered = try decode(newShape(codex: bareCodex, agents: "[\(claudePart),\(bareRow)]"))
        XCTAssertEqual(offered.codexSetUpHelp,
                       "Set this folder up for Codex sessions: the skill for Codex and the trust of Watchtower's hooks")
    }

    /// The install help reads each other agent's summary and notice from
    /// `agents[]`, not the older `codex` object.
    func testRepairHelpReadsTheAgentsRows() throws {
        let staleCodex = #"{"found":true,"skill":true,"hooks_trusted":true,"imported_duplicates":false}"#
        let part = #"{"id":"codex","found":true,"skill":true,"group_prompt":true,"state":"broken","#
            + #""summary":"Codex: skill on · hooks not trusted\nCodex trust check failed: timeout","notice":"Trust the hooks again","#
            + #""trust_error":"timeout","repair_argv":["integrate","codex","--workbench","7"]}"#
        let status = try decode(newShape(codex: staleCodex, agents: "[\(claudePart),\(part)]"))
        XCTAssertTrue(status.repairHelp.contains("Codex trust check failed: timeout"), status.repairHelp)
        XCTAssertTrue(status.repairHelp.contains("Trust the hooks again"), status.repairHelp)
        XCTAssertFalse(status.repairHelp.contains("hooks trusted"), "the stale codex object is not read: \(status.repairHelp)")
    }

    /// The old shape without `codex` (a CLI older than Codex) has one part.
    func testOldShapeWithoutCodexHasOnePart() throws {
        let status = try decode(#"{"skill":"missing","hook":true,"mcp":true}"#)
        XCTAssertEqual(status.agents.count, 1)
        XCTAssertEqual(status.agents.first?.state, .broken)
        XCTAssertFalse(status.agentFound(AgentKind(registryID: "codex")))
    }

    /// The old shape's top level is the registry's primary agent
    /// (`AgentKind.primary`), not whichever session row comes first.
    @MainActor
    func testTheOldTopLevelIsThePrimaryAgent() throws {
        let saved = AgentRegistry.shared.snapshot
        defer { AgentRegistry.shared.replace(saved) }
        var snapshot = AgentRegistry.Snapshot.bundled(adding: "sample-agent", displayName: "Sample")
        snapshot.primaryAgent = "sample-agent"
        AgentRegistry.shared.replace(snapshot)
        XCTAssertNotEqual(AgentRegistry.shared.sessionRows.first?.id, "sample-agent")

        let status = try decode(#"{"skill":"unchanged","hook":true,"mcp":true,"claude_found":true}"#)
        XCTAssertEqual(status.agents.map(\.id), ["sample-agent"])
    }
}
