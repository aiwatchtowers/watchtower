import Observation
import XCTest
@testable import WatchtowerCore
import WatchtowerTestSupport

/// A CLI double answering by subcommand (`args[1]`), recording each call;
/// `hold` parks the named subcommand until `release()`.
private final class PanelRunner: CLIRunnerProtocol, @unchecked Sendable {
    private let lock = NSLock()
    private var answers: [String: Result<Data, CLIRunnerError>] = [:]
    private var recorded: [[String]] = []
    private var heldSubcommand: String?
    private var gate: CheckedContinuation<Void, Never>?
    private var gateOpened = false
    private let signal = StateSignal()

    var invocations: [[String]] { lock.withLock { recorded } }
    var isHolding: Bool { lock.withLock { gate != nil } }

    /// Returns once `condition` holds over this runner's state — its own
    /// signal (every change below calls `signal.changed()`), no clock.
    func until(_ condition: @escaping @Sendable (PanelRunner) -> Bool) async {
        await signal.until { [self] in condition(self) }
    }

    func answer(_ subcommand: String, _ result: Result<Data, CLIRunnerError>) {
        lock.withLock { answers[subcommand] = result }
    }

    func hold(_ subcommand: String) {
        lock.withLock { heldSubcommand = subcommand }
    }

    func release() {
        let waiting: CheckedContinuation<Void, Never>? = lock.withLock {
            gateOpened = true
            defer { gate = nil }
            return gate
        }
        signal.changed()
        waiting?.resume()
    }

    /// The texts that ride stdin (`--text-file -`, `validate -`, #604 S6)
    /// change nothing here.
    func run(args: [String], stdin _: Data) async throws -> Data {
        try await run(args: args)
    }

    func run(args: [String]) async throws -> Data {
        let sub = args.count > 1 ? args[1] : ""
        let (answer, held) = lock.withLock { () -> (Result<Data, CLIRunnerError>?, Bool) in
            recorded.append(args)
            return (answers[sub], heldSubcommand == sub)
        }
        signal.changed()
        if held {
            await withCheckedContinuation { (continuation: CheckedContinuation<Void, Never>) in
                let resumeNow = lock.withLock {
                    if gateOpened { return true }
                    gate = continuation
                    return false
                }
                signal.changed()
                if resumeNow { continuation.resume() }
            }
        }
        return try answer?.get() ?? Data()
    }
}

/// The debounce's wait: suspends until the test fires it (or tears down).
/// Observable, so a test waits for a call with `untilObserved`.
@MainActor
@Observable
private final class PanelSleeper {
    @ObservationIgnored private var waiting: [CheckedContinuation<Void, Never>] = []
    private(set) var calls = 0

    func sleep(_: Duration) async {
        calls += 1
        await withCheckedContinuation { waiting.append($0) }
    }

    func fire() {
        let all = waiting
        waiting = []
        all.forEach { $0.resume() }
    }
}

@MainActor
final class AutomationTemplatePanelModelTests: XCTestCase {
    private var runner: PanelRunner!
    private var sleeper: PanelSleeper!
    private var refreshed: [Int64?] = []

    override func setUp() async throws {
        try await super.setUp()
        runner = PanelRunner()
        sleeper = PanelSleeper()
        refreshed = []
    }

    override func tearDown() async throws {
        runner.release()
        sleeper.fire()
        try await super.tearDown()
    }

    private static func template(params: Bool = true) throws -> AutomationTemplate {
        let paramJSON = params ? #"[{"key":"PROJECT","label":"Jira project key","example":"PAY"}]"# : "[]"
        let json = #"{"name":"jira-state-report","title":"Jira state report","description":"Weekly.","#
            + #""scope":"personal","trigger_text":"Mondays 09:00","permissions":[],"outputs":[],"#
            + #""params":\#(paramJSON)}"#
        return try JSONDecoder().decode(AutomationTemplate.self, from: Data(json.utf8))
    }

    /// `install-template --render --json` with one file per hash.
    private static func renderJSON(_ hashes: [String], project: String = "PAY", ok: Bool = true)
        -> Result<Data, CLIRunnerError> {
        let files = hashes.enumerated().map { i, hash in
            #"{"slug":"r\#(i)","text":"---\nname: R\#(i)\n---\n","#
                + #""validate":{"ok":\#(ok),"approval_hash":"\#(hash)","scope":"personal","#
                + #""content_hash":"\#(AutomationDraftColumnModel.contentHash("---\nname: R\(i)\n---\n"))","#
                + #""fields":{"trigger":"manual","missed":"run_once","concurrency":"1","#
                + #""budget":{"tokens":50000,"minutes":5}}}}"#
        }
        let body = #"{"name":"jira-state-report","scope":"personal","params":{"PROJECT":["\#(project)"]},"#
            + #""files":[\#(files.joined(separator: ","))]}"#
        return .success(Data(body.utf8))
    }

    /// `install-template --json` with copies 11, 12, … holding `hashes`.
    private static func installJSON(_ hashes: [String]) -> Result<Data, CLIRunnerError> {
        let copies = hashes.enumerated().map { i, hash in
            #"{"automation_id":\#(11 + i),"slug":"r\#(i)","path":"/acme/r\#(i).md","approval_hash":"\#(hash)"}"#
        }
        let body = #"{"automation_id":11,"path":"/acme/r0.md","params":{"PROJECT":["PAY"]},"#
            + #""installed":[\#(copies.joined(separator: ","))]}"#
        return .success(Data(body.utf8))
    }

    private func makeModel(params: Bool = true) throws -> AutomationTemplatePanelModel {
        let sleeper: PanelSleeper = sleeper
        return try AutomationTemplatePanelModel(
            template: Self.template(params: params),
            scope: .personal,
            cli: AutomationsCLI(runner: runner),
            refresh: { [weak self] id in self?.refreshed.append(id) },
            sleep: { await sleeper.sleep($0) }
        )
    }

    private var isRender: ([String]) -> Bool { { $0.contains("--render") } }
    private var renders: [[String]] { runner.invocations.filter(isRender) }
    /// Every call but the renders, as `subcommand [id] [--hash h]`.
    private var writes: [String] {
        runner.invocations.filter { !isRender($0) }.map { args in
            switch args[1] {
            case "install-template": "install-template"
            case "confirm": "confirm \(args[2]) --hash \(args[4])"
            default: "\(args[1]) \(args[2])"
            }
        }
    }

    private func renderedModel(_ hashes: [String], params: Bool = true) async throws
        -> AutomationTemplatePanelModel {
        runner.answer("install-template", Self.renderJSON(hashes))
        let model = try makeModel(params: params)
        await model.appear()
        XCTAssertTrue(model.canSave)
        return model
    }

    func testRenderOnAppearAndDebouncedOnParamEdit() async throws {
        runner.answer("install-template", Self.renderJSON(["h1"]))
        let model = try makeModel()
        await model.appear()
        XCTAssertEqual(renders, [["automations", "install-template", "jira-state-report", "--render", "--json"]])
        guard case .rendered = model.state else { return XCTFail("not rendered: \(model.state)") }
        XCTAssertEqual(model.columns.count, 1)
        XCTAssertTrue(model.columns[0].isNew)

        await model.appear()
        XCTAssertEqual(renders.count, 1, "appearing again does not render again")

        model.params["PROJECT"] = "PA"
        model.paramsChanged()
        model.params["PROJECT"] = "PAY"
        model.paramsChanged()
        await untilObserved { self.sleeper.calls == 2 }
        sleeper.fire()
        await runner.until { $0.invocations.filter { $0.contains("--render") }.count == 2 }
        XCTAssertEqual(renders.last, ["automations", "install-template", "jira-state-report",
                                      "--param", "PROJECT=PAY", "--render", "--json"])
        await untilObserved { model.canSave }
        XCTAssertEqual(renders.count, 2)
    }

    func testAuto06_TemplateConfirmsOnlyTheShownHash() async throws {
        let model = try await renderedModel(["h1"])
        runner.answer("install-template", Self.installJSON(["h2"]))
        await model.saveAndTurnOn()
        XCTAssertEqual(writes, ["install-template"], "no confirm, no enable")
        XCTAssertEqual(model.state, .stopped(AutomationTemplatePanelModel.differs, ids: [11]))
        XCTAssertEqual(refreshed, [11])
    }

    func testAuto06_LaterCopyDiffersStopsBeforeIt() async throws {
        let model = try await renderedModel(["a", "b", "c"])
        runner.answer("install-template", Self.installJSON(["a", "x", "c"]))
        await model.saveAndTurnOn()
        XCTAssertEqual(writes, ["install-template", "confirm 11 --hash a", "enable 11"])
        XCTAssertEqual(runner.invocations.first { $0[1] == "confirm" }?.suffix(2),
                       ["--content-hash", AutomationDraftColumnModel.contentHash("---\nname: R0\n---\n")],
                       "the text on screen")
        XCTAssertEqual(model.state, .stopped(AutomationTemplatePanelModel.differs, ids: [11, 12, 13]))
    }

    func testAuto06_NoInstalledCopiesConfirmsNothing() async throws {
        let model = try await renderedModel(["h1"])
        runner.answer("install-template", .success(Data(#"{"automation_id":11,"path":"/acme/r0.md"}"#.utf8)))
        await model.saveAndTurnOn()
        XCTAssertEqual(writes, ["install-template"])
        XCTAssertEqual(model.state, .stopped(AutomationTemplatePanelModel.differs, ids: []))
    }

    func testSaveAndTurnOnInstallsConfirmsAndEnablesEachCopy() async throws {
        let model = try await renderedModel(["a", "b", "c"])
        runner.answer("install-template", Self.installJSON(["a", "b", "c"]))
        await model.saveAndTurnOn()
        XCTAssertEqual(writes, ["install-template",
                                "confirm 11 --hash a", "enable 11",
                                "confirm 12 --hash b", "enable 12",
                                "confirm 13 --hash c", "enable 13"])
        let install = runner.invocations.first { !isRender($0) }
        XCTAssertEqual(install, ["automations", "install-template", "jira-state-report",
                                 "--param", "PROJECT=PAY", "--json"], "installs the rendered params")
        XCTAssertEqual(model.state, .done(firstID: 11))
        XCTAssertEqual(refreshed, [11])
        XCTAssertFalse(model.canAdjustInChat)
        XCTAssertNil(model.adjustText)
    }

    /// Every copy an install made reaches `installed`, a stopped install's too.
    func testInstalledHookGetsEveryCopy() async throws {
        runner.answer("install-template", Self.renderJSON(["a", "b"]))
        var got: [[Int64]] = []
        var startedAfterInstall: [Bool] = []
        let runner: PanelRunner = try XCTUnwrap(self.runner)
        let model = try AutomationTemplatePanelModel(
            template: Self.template(), scope: .personal, cli: AutomationsCLI(runner: runner),
            installStarted: {
                startedAfterInstall.append(runner.invocations.contains {
                    $0.count > 1 && $0[1] == "install-template" && !$0.contains("--render")
                })
                return { got.append($0) }
            }, refresh: { _ in }, sleep: { _ in })
        await model.appear()
        runner.answer("install-template", Self.installJSON(["a", "x"]))
        await model.saveAndTurnOn()
        XCTAssertEqual(model.state, .stopped(AutomationTemplatePanelModel.differs, ids: [11, 12]))
        XCTAssertEqual(got, [[11, 12]])
        XCTAssertEqual(startedAfterInstall, [false], "the hook runs once, before the install: its route is taken then")
    }

    func testConfirmFailureAfterInstallLeavesTheCopy() async throws {
        let model = try await renderedModel(["h1"])
        runner.answer("install-template", Self.installJSON(["h1"]))
        runner.answer("confirm", .failure(.nonZeroExit(code: 1, stderr: "approval hash is stale")))
        await model.saveAndTurnOn()
        XCTAssertEqual(writes, ["install-template", "confirm 11 --hash h1"], "no delete, no enable")
        XCTAssertEqual(model.state, .stopped(AutomationTemplatePanelModel.notConfirmed("approval hash is stale"),
                                             ids: [11]))
        XCTAssertEqual(refreshed, [11])

        await model.saveAndTurnOn()
        model.paramsChanged()
        await model.render()
        XCTAssertEqual(writes, ["install-template", "confirm 11 --hash h1"], "a stopped panel installs nothing more")
        XCTAssertEqual(sleeper.calls, 0)
    }

    func testEnableFailureSaysConfirmedButNotOn() async throws {
        let model = try await renderedModel(["h1"])
        runner.answer("install-template", Self.installJSON(["h1"]))
        runner.answer("enable", .failure(.nonZeroExit(code: 1, stderr: "daemon busy")))
        await model.saveAndTurnOn()
        XCTAssertEqual(writes, ["install-template", "confirm 11 --hash h1", "enable 11"])
        XCTAssertEqual(model.state, .stopped(AutomationTemplatePanelModel.notTurnedOn("daemon busy"), ids: [11]))
    }

    func testInstallFailureIsShownAndRefreshes() async throws {
        let model = try await renderedModel(["h1"])
        runner.answer("install-template", .failure(.nonZeroExit(code: 1, stderr: "no workbench 3")))
        await model.saveAndTurnOn()
        XCTAssertEqual(model.state, .failed(AutomationTemplatePanelModel.notInstalled("no workbench 3")))
        XCTAssertFalse(model.canSave)
        XCTAssertEqual(refreshed, [nil])
    }

    func testCannotSaveWhileParamsChangedSinceRender() async throws {
        let model = try await renderedModel(["h1"])
        model.params["PROJECT"] = "OPS"
        model.paramsChanged()
        XCTAssertFalse(model.canSave, "the shown render is of other params")
        await model.saveAndTurnOn()
        XCTAssertEqual(writes, [])

        model.params["PROJECT"] = ""
        XCTAssertFalse(model.canSave, "a render is pending: the column says Checking…")
        await untilObserved { self.sleeper.calls == 1 }
        sleeper.fire()
        await untilObserved { !model.isRendering }
        XCTAssertTrue(model.canSave, "an emptied field is the CLI's choice, as rendered")
    }

    func testCannotSaveAnInvalidRender() async throws {
        runner.answer("install-template", Self.renderJSON(["h1"], ok: false))
        let model = try makeModel()
        await model.appear()
        XCTAssertFalse(model.canSave)
        XCTAssertEqual(model.columns.first?.status, .invalid)
    }

    func testRenderFailureIsShownAndAppearRetries() async throws {
        runner.answer("install-template", .failure(.nonZeroExit(code: 1, stderr: "no active Jira project")))
        let model = try makeModel()
        await model.appear()
        XCTAssertEqual(model.state, .failed("no active Jira project"))
        runner.answer("install-template", Self.renderJSON(["h1"]))
        await model.appear()
        XCTAssertTrue(model.canSave)
    }

    func testAdjustInChatOnlyForSingleFileTemplates() async throws {
        let single = try await renderedModel(["h1"])
        XCTAssertTrue(single.canAdjustInChat)
        XCTAssertEqual(single.adjustText, "---\nname: R0\n---\n")

        let multi = try await renderedModel(["a", "b"])
        XCTAssertFalse(multi.canAdjustInChat)
        XCTAssertNil(multi.adjustText)
        XCTAssertEqual(multi.columns.count, 2)
    }

    func testInstallSurvivesNavigation() async throws {
        runner.answer("install-template", Self.renderJSON(["h1"]))
        let cli = AutomationsCLI(runner: runner)
        let panels = AutomationTemplatePanels { template, scope in
            AutomationTemplatePanelModel(template: template, scope: scope, cli: cli) { _ in }
        }
        let template = try Self.template()
        var model: AutomationTemplatePanelModel? = panels.panel(for: template, scope: .personal)
        await model?.appear()
        runner.answer("install-template", Self.installJSON(["h1"]))
        runner.hold("install-template")
        Task { [model] in await model?.saveAndTurnOn() }
        await runner.until { $0.isHolding }
        model = nil // the view goes away
        runner.release()
        let kept = panels.panel(for: template, scope: .personal)
        await untilObserved { kept.state == .done(firstID: 11) }
        XCTAssertEqual(writes, ["install-template", "confirm 11 --hash h1", "enable 11"])

        let other = panels.panel(for: template, scope: .workbench(id: 3, name: "acme", folder: "/acme"))
        XCTAssertFalse(other === kept, "a panel per template and scope")
        XCTAssertEqual(AutomationTemplatePanels.key(template: "a", scope: .workbench(id: 3, name: "x", folder: "/x")),
                       "a|workbench:3")
    }

    func testIsRenderingWhileANewerRenderIsPending() async throws {
        let model = try await renderedModel(["h1"])
        XCTAssertFalse(model.isRendering)
        XCTAssertEqual(model.columns.first?.status, .ready)

        model.params["PROJECT"] = "OPS"
        model.paramsChanged()
        XCTAssertTrue(model.isRendering, "a re-render is pending")
        XCTAssertFalse(model.canSave, "nothing is saved while a render is pending")
        XCTAssertEqual(model.columns.first?.status, .checking, "the shown column says Checking…")
        XCTAssertFalse(model.columns.first?.showsAllFields ?? true)

        await untilObserved { self.sleeper.calls == 1 }
        sleeper.fire()
        await untilObserved { !model.isRendering }
        XCTAssertEqual(model.columns.first?.status, .ready)
        XCTAssertTrue(model.canSave)
    }

    /// A render in flight when a param changes is overtaken: its result is
    /// dropped and "Checking…" stays until the newer render lands.
    func testParamEditOvertakesARenderInFlight() async throws {
        let model = try await renderedModel(["h1"])
        runner.hold("install-template")
        let inFlight = Task { await model.render() }
        await runner.until { $0.isHolding }

        model.params["PROJECT"] = "OPS"
        model.paramsChanged()
        runner.release()
        await inFlight.value
        XCTAssertTrue(model.isRendering, "the overtaken render does not clear Checking…")
        XCTAssertFalse(model.canSave)

        await untilObserved { self.sleeper.calls == 1 }
        sleeper.fire()
        await untilObserved { !model.isRendering }
        XCTAssertTrue(model.canSave)
    }

    func testIsRenderingClearsAfterAFailedRender() async throws {
        runner.answer("install-template", .failure(.nonZeroExit(code: 1, stderr: "no active Jira project")))
        let model = try makeModel()
        await model.appear()
        XCTAssertFalse(model.isRendering)
    }

    func testStartingAFinishedTemplateAgainResetsThePanel() async throws {
        runner.answer("install-template", Self.renderJSON(["h1"]))
        let cli = AutomationsCLI(runner: runner)
        let panels = AutomationTemplatePanels { template, scope in
            AutomationTemplatePanelModel(template: template, scope: scope, cli: cli) { _ in }
        }
        let template = try Self.template()
        let first = panels.panel(for: template, scope: .personal)
        XCTAssertTrue(panels.panel(for: template, scope: .personal) === first, "an open panel is kept")
        await first.appear()
        runner.answer("install-template", Self.installJSON(["h1"]))
        await first.saveAndTurnOn()
        XCTAssertEqual(first.state, .done(firstID: 11))

        XCTAssertTrue(panels.panel(for: template, scope: .personal) === first,
                      "the finished panel stays until it is started again")
        let again = panels.start(template, scope: .personal)
        XCTAssertFalse(again === first, "starting a finished template again gives a fresh panel")
        XCTAssertEqual(again.state, .rendering)
        XCTAssertTrue(panels.start(template, scope: .personal) === again, "an unfinished panel is reused")
    }
}
