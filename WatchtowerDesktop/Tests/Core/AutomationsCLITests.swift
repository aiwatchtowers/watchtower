import XCTest
@testable import WatchtowerCore
import WatchtowerTestSupport

final class AutomationsCLITests: XCTestCase {
    private func cli(_ json: String = "{}") -> (AutomationsCLI, FakeCLIRunner) {
        let runner = FakeCLIRunner(stdout: Data(json.utf8))
        return (AutomationsCLI(runner: runner), runner)
    }

    /// The Look step's Dry run: the text on stdin, through the runner's
    /// stdin path (the one `ProcessCLIRunner` registers with
    /// `OwnerConfirmGrants`, so the owner confirmation needs no window).
    func testPreviewSendsTheTextOnStdin() async throws {
        let body = #"{"ok":true,"errors":[],"manifest":{"name":"N","slug":"","trigger_kind":"manual","#
            + #""trigger":"manual","permissions":[],"outputs":["inbox"],"budget_tokens":1,"budget_minutes":1},"#
            + #""dry_run":{"steps":[],"outputs":[{"kind":"inbox","title":"T","body":"b","priority":"low","#
            + #""blocks":null,"key":"k","content_hash":"h"}],"tokens":5,"status":"succeeded","error":""}}"#
        let (cli, runner) = cli(body)
        let result = try await cli.preview(text: "RECIPE", slug: "digest", workbench: 3, builtin: nil)
        XCTAssertEqual(runner.invocations,
                       [["automations", "preview", "--stdin", "--json", "--slug", "digest", "--workbench", "3"]])
        XCTAssertEqual(runner.stdinInputs, [Data("RECIPE".utf8)])
        XCTAssertEqual(result.dryRun?.outputs.first?.key, "k")
        XCTAssertEqual(result.dryRun?.outputs.first?.blocksJSON, "")
        XCTAssertEqual(AutomationsCLI.args(.preview(slug: nil, workbench: nil, builtin: "morning-brief")),
                       ["automations", "preview", "--stdin", "--json", "--builtin", "morning-brief"])
    }

    func testRunArgs() async throws {
        let (cli, runner) = cli(#"{"run_id":12,"coalesced":true,"daemon_running":false}"#)
        let result = try await cli.run(7)
        XCTAssertEqual(runner.invocations, [["automations", "run", "7", "--json"]])
        XCTAssertEqual(result.runID, 12)
        XCTAssertTrue(result.coalesced)
        XCTAssertFalse(result.daemonRunning)
    }

    func testReplyArgs() async throws {
        let (cli, runner) = cli(#"{"run_id":7,"daemon_running":false}"#)
        let result = try await cli.reply(outputID: 5, action: 1, contentHash: "h1")
        XCTAssertEqual(runner.invocations, [["automations", "reply", "--output", "5", "--action", "1",
                                             "--content-hash", "h1", "--json"]])
        XCTAssertEqual(AutomationsCLI.args(.reply(outputID: 5, action: 1, contentHash: "")),
                       ["automations", "reply", "--output", "5", "--action", "1", "--content-hash", "", "--json"],
                       "a card from before the blocks migration passes its empty hash; Go skips the check")
        XCTAssertEqual(result, AutomationsCLI.ReplyResult(runID: 7, daemonRunning: false))
    }

    func testRerunArgs() async throws {
        let (cli, runner) = cli(#"{"run_id":13,"coalesced":false,"daemon_running":true}"#)
        let result = try await cli.run(7, rerunOf: 3)
        XCTAssertEqual(runner.invocations, [["automations", "run", "7", "--rerun-of", "3", "--json"]])
        XCTAssertEqual(AutomationsCLI.args(.run(7, rerunOf: 3)), ["automations", "run", "7", "--rerun-of", "3", "--json"])
        XCTAssertEqual(result.runID, 13)
    }

    func testDryRunArgs() async throws {
        let (cli, runner) = cli(#"{"run_id":3,"status":"succeeded","error":"","input_tokens":10,"output_tokens":4}"#)
        let result = try await cli.dryRun(7)
        XCTAssertEqual(runner.invocations, [["automations", "dry-run", "7", "--json"]])
        XCTAssertEqual(result.runID, 3)
        XCTAssertEqual(result.status, "succeeded")
        XCTAssertEqual(result.inputTokens + result.outputTokens, 14)
    }

    // MARK: - Start form values (`--input`, last, only when given)

    private static let input: [String: StartFormValue] = ["project": .string("OPS"), "days": .number(7)]
    private static let inputJSON = #"{"days":7,"project":"OPS"}"#

    func testRunArgsWithInput() async throws {
        let (cli, runner) = cli(#"{"run_id":12,"coalesced":false,"daemon_running":true}"#)
        _ = try await cli.run(5, input: Self.input)
        XCTAssertEqual(runner.invocations, [["automations", "run", "5", "--json", "--input", Self.inputJSON]])
        XCTAssertEqual(AutomationsCLI.args(.run(5, input: [:])), ["automations", "run", "5", "--json", "--input", "{}"])
    }

    func testRerunArgsWithInput() async throws {
        let (cli, runner) = cli(#"{"run_id":13,"coalesced":false,"daemon_running":true}"#)
        _ = try await cli.run(7, rerunOf: 3, input: Self.input)
        XCTAssertEqual(runner.invocations,
                       [["automations", "run", "7", "--rerun-of", "3", "--json", "--input", Self.inputJSON]])
    }

    func testDryRunArgsWithInput() async throws {
        let (cli, runner) = cli(#"{"run_id":3,"status":"succeeded","error":"","input_tokens":10,"output_tokens":4}"#)
        _ = try await cli.dryRun(7, input: Self.input)
        XCTAssertEqual(runner.invocations, [["automations", "dry-run", "7", "--json", "--input", Self.inputJSON]])
        XCTAssertEqual(runner.origins, [.owner])
    }

    func testPreviewArgsWithInput() async throws {
        let body = #"{"ok":true,"errors":[],"manifest":{"name":"N","slug":"","trigger_kind":"manual","#
            + #""trigger":"manual","permissions":[],"outputs":[],"budget_tokens":1,"budget_minutes":1}}"#
        let (cli, runner) = cli(body)
        _ = try await cli.preview(text: "RECIPE", slug: nil, workbench: nil, builtin: nil, input: Self.input)
        XCTAssertEqual(runner.invocations,
                       [["automations", "preview", "--stdin", "--json", "--input", Self.inputJSON]])
        XCTAssertEqual(runner.stdinInputs, [Data("RECIPE".utf8)])
    }

    func testSaveArgs() async throws {
        let (cli, runner) = cli(#"{"automation_id":4,"path":"/tmp/acme/digest.md","approval_hash":"abc","confirmed":true}"#)
        let result = try await cli.save(text: "RECIPE", path: "/tmp/acme/digest.md", confirmHash: "abc",
                                        expectContentHash: "")
        XCTAssertEqual(runner.invocations, [["automations", "save", "--file", "-", "--path",
                                             "/tmp/acme/digest.md", "--confirm-hash", "abc",
                                             "--expect-content-hash", "", "--json"]])
        XCTAssertEqual(runner.stdinInputs, [Data("RECIPE".utf8)], "the recipe travels on stdin")
        XCTAssertEqual(result.automationID, 4)
        XCTAssertTrue(result.confirmed)
    }

    func testAutoOnArgs() async throws {
        let (cli, runner) = cli()
        try await cli.setAuto(7, tool: "create_jira_issue", on: true, hash: "abc")
        XCTAssertEqual(runner.invocations, [["automations", "auto", "7", "create_jira_issue", "on", "--hash", "abc",
                                             "--json"]])
    }

    func testAutoOffArgs() async throws {
        let (cli, runner) = cli()
        try await cli.setAuto(7, tool: "create_jira_issue", on: false, hash: "abc")
        XCTAssertEqual(runner.invocations, [["automations", "auto", "7", "create_jira_issue", "off", "--json"]])
    }

    func testValidateAgainstArgs() async throws {
        let payload = #"{"ok":true,"errors":[],"slug":"digest","name":"Digest","scope":"personal","#
            + #""approval_hash":"a","content_hash":"c","permissions":["llm:light"],"outputs":["inbox"],"#
            + #""widening":["llm:light"]}"#
        let (cli, runner) = cli(payload)
        let result = try await cli.validate(text: "RECIPE", slug: "draft", against: 7)
        _ = try await cli.validate(text: "RECIPE", slug: "draft", against: nil)
        XCTAssertEqual(runner.invocations, [
            ["automations", "validate", "-", "--slug", "draft", "--against", "7", "--json"],
            ["automations", "validate", "-", "--slug", "draft", "--json"]
        ])
        XCTAssertEqual(runner.stdinInputs, [Data("RECIPE".utf8), Data("RECIPE".utf8)])
        XCTAssertEqual(result.widening, ["llm:light"])
        XCTAssertEqual(result.approvalHash, "a")
    }

    func testValidateWorkbenchArgs() {
        XCTAssertEqual(AutomationsCLI.args(.validate(slug: "a", against: nil, workbench: 3)),
                       ["automations", "validate", "-", "--slug", "a", "--workbench", "3", "--json"])
    }

    func testValidateDecodesChanges() async throws {
        let body = #"{"ok":true,"changes":[{"field":"trigger","old":"a","new":"b"}],"changes_known":true}"#
        let v = try await cli(body).0.validate(text: "x", slug: "x", against: 7)
        XCTAssertEqual(v.changes, [AutomationChange(field: "trigger", old: "a", new: "b")])
        XCTAssertTrue(v.changesKnown)
        let bare = try await cli(#"{"ok":true}"#).0.validate(text: "x", slug: "x", against: nil)
        XCTAssertEqual(bare.changes, [])
        XCTAssertFalse(bare.changesKnown)
    }

    /// `fields`: the hashed non-manifest fields; `{}` on a parse error, absent
    /// from an older CLI — neither shows every field.
    func testValidateDecodesFields() async throws {
        let body = #"{"ok":true,"fields":{"trigger":"schedule: 0 9 * * 1-5","missed":"skip","concurrency":"2","#
            + #""budget":{"tokens":40000,"minutes":5}}}"#
        let v = try await cli(body).0.validate(text: "x", slug: "x", against: nil)
        let fields = try XCTUnwrap(v.fields)
        XCTAssertEqual(fields.trigger, "schedule: 0 9 * * 1-5")
        XCTAssertEqual(fields.missed, "skip")
        XCTAssertEqual(fields.concurrency, "2")
        XCTAssertEqual(fields.budget, .init(tokens: 40000, minutes: 5))
        XCTAssertTrue(v.showsAllFields)

        let empty = try await cli(#"{"ok":false,"fields":{}}"#).0.validate(text: "x", slug: "x", against: nil)
        XCTAssertEqual(empty.fields?.isComplete, false)
        XCTAssertFalse(empty.showsAllFields)
        let bare = try await cli(#"{"ok":true}"#).0.validate(text: "x", slug: "x", against: nil)
        XCTAssertNil(bare.fields)
        XCTAssertFalse(bare.showsAllFields)
    }

    func testRenderTemplateArgsAndDecode() async throws {
        XCTAssertEqual(
            AutomationsCLI.args(.renderTemplate(name: "jira-state-report", workbenchID: nil,
                                                params: ["PROJECT": "PAY", "EMPTY": ""])),
            ["automations", "install-template", "jira-state-report", "--param", "PROJECT=PAY", "--render", "--json"])
        let body = #"{"name":"jira-state-report","scope":"personal","params":{"PROJECT":["PAY"]},"files":["#
            + #"{"slug":"a","text":"t1","validate":{"ok":true,"approval_hash":"h0"}},"#
            + #"{"slug":"b","text":"t2","validate":{"ok":true,"approval_hash":"h1"}}]}"#
        let (cli, runner) = cli(body)
        let r = try await cli.renderTemplate("jira-state-report", workbenchID: 2, params: ["PROJECT": "PAY"])
        XCTAssertEqual(runner.invocations,
                       [["automations", "install-template", "jira-state-report", "--workbench", "2",
                         "--param", "PROJECT=PAY", "--render", "--json"]])
        XCTAssertEqual(r.files.count, 2)
        XCTAssertEqual(r.files[1].validate.approvalHash, "h1")
        XCTAssertEqual(r.params, ["PROJECT": ["PAY"]])
    }

    func testInstallResultDecodesInstalledCopies() async throws {
        let body = #"{"automation_id":9,"path":"/x/a.md","installed":["#
            + #"{"automation_id":9,"slug":"a","path":"/x/a.md","approval_hash":"h1"}]}"#
        let r = try await cli(body).0.installTemplate("a", workbenchID: nil)
        XCTAssertEqual(r.installed.first?.approvalHash, "h1")
        XCTAssertEqual(r.installed.first?.parseError, "")
        let none = try await cli(#"{"automation_id":9,"path":"/x/a.md"}"#).0.installTemplate("a", workbenchID: nil)
        XCTAssertEqual(none.installed, [])
    }

    // MARK: Git verbs

    func testConfirmAlwaysPassesTheTextOnScreen() async throws {
        let (cli, runner) = cli()
        try await cli.confirm(7, hash: "h", contentHash: "c")
        XCTAssertEqual(runner.invocations, [["automations", "confirm", "7", "--hash", "h", "--content-hash", "c"]])
    }

    func testPushArgsAndReport() async throws {
        let (cli, runner) = cli(#"{"busy":false,"results":[{"path":"/w/a.md","workbench_id":3,"op":"write","#
            + #""state":"waiting_network","detail":"offline","generation":2}]}"#)
        let report = try await cli.push(retryNow: false)
        _ = try await cli.push(retryNow: true)
        _ = try await cli.push(path: "/w/a.md")
        XCTAssertEqual(runner.invocations, [
            ["automations", "push", "--json"],
            ["automations", "push", "--retry-now", "--json"],
            ["automations", "push", "--path", "/w/a.md", "--json"]
        ])
        XCTAssertFalse(report.busy)
        XCTAssertEqual(report.results, [PushReport.Result(path: "/w/a.md", workbenchID: 3, op: "write",
                                                          state: .waitingNetwork, detail: "offline", generation: 2)])
        let busy = try await self.cli(#"{"busy":true,"results":[]}"#).0.push(retryNow: false)
        XCTAssertTrue(busy.busy)
    }

    func testMarkNotifiedArgs() async throws {
        let (cli, runner) = cli(#"{"busy":false,"results":[]}"#)
        try await cli.markNotified(path: "/w/a.md", generation: 4)
        XCTAssertEqual(runner.invocations,
                       [["automations", "push", "--notified", "/w/a.md", "--generation", "4", "--json"]])
    }

    func testGitStatusArgs() async throws {
        let (status, statusRunner) = cli(#"{"recipes":[]}"#)
        let none = try await status.gitStatus()
        XCTAssertEqual(none, [])
        XCTAssertEqual(statusRunner.invocations, [["automations", "git-status", "--json"]])
        let (compare, compareRunner) = cli(#"{"main_text":null,"mine_text":"x","main_blob":"","generation":1}"#)
        _ = try await compare.comparison(path: "/w/a.md")
        XCTAssertEqual(compareRunner.invocations, [["automations", "git-status", "--compare", "/w/a.md", "--json"]])
    }

    func testResolveArgs() async throws {
        // Go prints nothing on success.
        let (cli, runner) = cli("")
        try await cli.resolve(path: "/w/a.md", .keepMine(mainBlob: "b1", generation: 3))
        try await cli.resolve(path: "/w/a.md", .takeMain(mainBlob: "", generation: 4))
        try await cli.resolve(path: "/w/a.md", .restore)
        XCTAssertEqual(runner.invocations, [
            ["automations", "push-resolve", "/w/a.md", "--keep", "mine", "--main-blob", "b1", "--generation", "3"],
            ["automations", "push-resolve", "/w/a.md", "--keep", "main", "--main-blob", "", "--generation", "4"],
            ["automations", "push-resolve", "/w/a.md", "--restore"]
        ])
    }

    func testOtherArgs() {
        XCTAssertEqual(AutomationsCLI.args(.show(7)), ["automations", "show", "7", "--json"])
        XCTAssertEqual(AutomationsCLI.args(.confirm(7, hash: "h", contentHash: "c")),
                       ["automations", "confirm", "7", "--hash", "h", "--content-hash", "c"])
        XCTAssertEqual(AutomationsCLI.args(.setEnabled(7, true)), ["automations", "enable", "7"])
        XCTAssertEqual(AutomationsCLI.args(.setEnabled(7, false)), ["automations", "disable", "7"])
        XCTAssertEqual(AutomationsCLI.args(.delete(7)), ["automations", "delete", "7"])
        XCTAssertEqual(AutomationsCLI.args(.delete(7, contentHash: "abc")),
                       ["automations", "delete", "7", "--content-hash", "abc"])
        XCTAssertEqual(AutomationsCLI.args(.cancel(runID: 9)), ["automations", "cancel", "9"])
        XCTAssertEqual(AutomationsCLI.args(.wake), ["automations", "wake"])
        XCTAssertEqual(AutomationsCLI.args(.templates), ["automations", "templates", "--json"])
        XCTAssertEqual(AutomationsCLI.args(.installTemplate(name: "new-mail-summary", workbenchID: nil)),
                       ["automations", "install-template", "new-mail-summary", "--json"])
        XCTAssertEqual(AutomationsCLI.args(.installTemplate(name: "release-buttons", workbenchID: 3)),
                       ["automations", "install-template", "release-buttons", "--workbench", "3", "--json"])
    }

    /// The empty-array payloads of Go's TestAutomationsCLI_JSONEmptyArraysNotNull.
    func testDecodesEmptyStateJSON() async throws {
        let show = #"{"id":2,"slug":"bare","scope":"personal","project_id":0,"path":"/tmp/acme/bare.md","#
            + #""name":"Bare","description":"","script":"return 1","recipe_text":"---","trigger_kind":"manual","#
            + #""trigger_spec":"{\"manual\":true}","permissions":[],"outputs":[],"budget_tokens":50000,"#
            + #""budget_minutes":5,"concurrency":1,"missed_policy":"run_once","pause_timeout_hours":72,"#
            + #""enabled":false,"runnable":false,"needs_confirmation":true,"parse_error":"","content_hash":"c","#
            + #""approval_hash":"a","confirmed_hash":"","widening":[],"grants":[],"changes":[],"#
            + #""changes_known":false,"changed_by":"","changed_at":null,"auto_tools":[]}"#
        let detail = try await cli(show).0.show(2)
        XCTAssertEqual(detail.autoTools, [])
        XCTAssertEqual(detail.permissions, [])
        XCTAssertEqual(detail.outputs, [])
        XCTAssertEqual(detail.widening, [])
        XCTAssertEqual(detail.changes, [])
        XCTAssertNil(detail.changedAt)
        XCTAssertTrue(detail.needsConfirmation)

        let validate = #"{"ok":false,"errors":[],"slug":"","name":"","scope":"","approval_hash":"","#
            + #""content_hash":"","permissions":[],"outputs":[],"widening":[]}"#
        let v = try await cli(validate).0.validate(text: "x", slug: "x", against: nil)
        XCTAssertEqual(v.errors, [])
        XCTAssertEqual(v.permissions, [])

        let templates = try await cli("[]").0.templates()
        XCTAssertEqual(templates, [])
    }

    func testDecodesShowChanges() async throws {
        let show = #"{"id":2,"slug":"s","scope":"workbench","project_id":3,"path":"/p","name":"N","#
            + #""enabled":true,"runnable":false,"needs_confirmation":true,"#
            + #""changes":[{"field":"budget_tokens","old":"50000","new":"120000"}],"changes_known":true,"#
            + #""changed_by":"assistant","changed_at":"2026-10-15T08:30:00Z"}"#
        let detail = try await cli(show).0.show(2)
        XCTAssertEqual(detail.changes, [AutomationChange(field: "budget_tokens", old: "50000", new: "120000")])
        XCTAssertTrue(detail.changesKnown)
        XCTAssertEqual(detail.changedBy, "assistant")
        XCTAssertEqual(detail.changedAt, AutomationDates.parse("2026-10-15T08:30:00Z"))
        XCTAssertEqual(detail.projectID, 3)
        XCTAssertEqual(detail.autoTools, [], "an older CLI without auto_tools decodes as []")
        XCTAssertEqual(detail.llmAutoWrites, [], "an older CLI without llm_auto_writes decodes as []")
        XCTAssertFalse(detail.feedsSourcesToLLM)
    }

    func testDecodesShowAutoTools() async throws {
        let show = #"{"id":2,"slug":"s","scope":"personal","path":"/p","name":"N","enabled":true,"runnable":true,"#
            + #""needs_confirmation":false,"auto_tools":[{"tool":"create_idea","always_asks":false},"#
            + #"{"tool":"bulk_dismiss","always_asks":true}]}"#
        let detail = try await cli(show).0.show(2)
        XCTAssertEqual(detail.autoTools, [AutomationAutoTool(tool: "create_idea", alwaysAsks: false),
                                          AutomationAutoTool(tool: "bulk_dismiss", alwaysAsks: true)])
    }

    func testDecodesShowLLMAutoWrites() async throws {
        let show = #"{"id":2,"slug":"s","scope":"personal","path":"/p","name":"N","enabled":true,"runnable":true,"#
            + #""needs_confirmation":true,"llm_auto_writes":["send_slack_message"],"feeds_sources_to_llm":true,"#
            + #""auto_tools":[{"tool":"send_slack_message","always_asks":false,"external":true}]}"#
        let detail = try await cli(show).0.show(2)
        XCTAssertEqual(detail.llmAutoWrites, ["send_slack_message"])
        XCTAssertTrue(detail.feedsSourcesToLLM)
        XCTAssertEqual(detail.autoTools, [AutomationAutoTool(tool: "send_slack_message", alwaysAsks: false, external: true)])

        let validate = #"{"ok":true,"feeds_sources_to_llm":true}"#
        let v = try await cli(validate).0.validate(text: "x", slug: "x", against: nil)
        XCTAssertTrue(v.feedsSourcesToLLM)
    }

    func testIgnoresUnknownKeys() async throws {
        let run = #"{"run_id":1,"coalesced":false,"daemon_running":true,"future":{"x":[1]}}"#
        let runResult = try await cli(run).0.run(1)
        XCTAssertEqual(runResult.runID, 1)
        let templates = #"[{"name":"new-mail-summary","title":"New mail summary","description":"d","#
            + #""scope":"personal","trigger_text":"Weekdays 09:00","permissions":["gmail:read"],"outputs":["inbox"],"#
            + #""files":["a.md"],"params":[],"installed":false}]"#
        let decoded = try await cli(templates).0.templates()
        XCTAssertEqual(decoded.map(\.name), ["new-mail-summary"])
        XCTAssertEqual(decoded.first?.triggerText, "Weekdays 09:00")
        let install = #"{"automation_id":9,"path":"/tmp/acme/new-mail-summary.md","#
            + #""installed":[{"automation_id":9,"slug":"a","path":"/x/a.md","approval_hash":"h1"}]}"#
        let installed = try await cli(install).0.installTemplate("new-mail-summary", workbenchID: nil)
        XCTAssertEqual(installed.automationID, 9)
    }

    func testNonZeroExitSurfacesStderr() async {
        let runner = FakeCLIRunner(error: CLIRunnerError.nonZeroExit(code: 1, stderr: "automation 7 cannot run: it is disabled"))
        do {
            _ = try await AutomationsCLI(runner: runner).run(7)
            XCTFail("expected an error")
        } catch {
            XCTAssertTrue(error.localizedDescription.contains("automation 7 cannot run: it is disabled"),
                          error.localizedDescription)
        }
    }
    func testSessionLaunchedArgs() async throws {
        let (cli, runner) = cli(#"{"attached":true}"#)
        let attached = try await cli.sessionLaunched(step: 9, session: 4)
        XCTAssertEqual(runner.invocations, [["automations", "session-launched", "--step", "9", "--session", "4", "--json"]])
        XCTAssertTrue(attached)
        let refused = try await self.cli(#"{"attached":false}"#).0.sessionLaunched(step: 9, session: 4)
        XCTAssertFalse(refused)
    }

    func testSessionEndedArgs() async throws {
        let (cli, runner) = cli(#"{"ended":true}"#)
        let ended = try await cli.sessionEnded(step: 9, status: .launchFailed, error: "Codex was not found.")
        XCTAssertTrue(ended)
        let (stopped, stoppedRunner) = self.cli(#"{"ended":false}"#)
        let notWaiting = try await stopped.sessionEnded(step: 9, status: .stopped, error: nil)
        XCTAssertFalse(notWaiting)
        XCTAssertEqual(runner.invocations, [["automations", "session-ended", "--step", "9", "--status", "launch_failed",
                                             "--error", "Codex was not found.", "--json"]])
        XCTAssertEqual(stoppedRunner.invocations, [["automations", "session-ended", "--step", "9", "--status", "stopped",
                                                    "--json"]])
    }

    func testRescanWorkbenchArgs() async throws {
        let (cli, runner) = cli("[]")
        try await cli.rescan(workbenchID: 3)
        XCTAssertEqual(runner.invocations, [["automations", "rescan", "--workbench", "3"]])
    }
}
