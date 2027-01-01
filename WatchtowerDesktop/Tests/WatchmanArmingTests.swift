import DesignKit
import GRDB
import SwiftUI
import ViewInspector
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// Answers `watchman status` with the current status JSON and `watchman
/// arm|disarm` with a scripted reply per call shape (`arm --check`, `arm`,
/// `disarm`); records every call.
private final class ArmingRunner: CLIRunnerProtocol, @unchecked Sendable {
    private let lock = NSLock()
    private var calls: [[String]] = []
    private var statusJSON: String
    private var replies: [String: CLICapturedResult] = [:]
    private var statusError: Error?
    /// When set, the next `--check` waits on it; `checkEntered` opens once
    /// that check is under way.
    private var checkGate: AsyncGate?
    let checkEntered = AsyncGate()
    /// The same for the next arm (not a check).
    private var armGate: AsyncGate?
    let armEntered = AsyncGate()

    /// What the CLI writes, run before a verb returns; gets the verb's args.
    private var write: (@Sendable ([String]) -> Void)?
    func onVerb(_ write: @escaping @Sendable ([String]) -> Void) { lock.withLock { self.write = write } }

    init(status: String) { statusJSON = status }

    var invocations: [[String]] { lock.withLock { calls } }
    /// The arm/disarm calls only, without the status reads.
    var verbs: [[String]] { invocations.filter { $0.dropFirst().first != "status" } }
    func setStatus(_ json: String) { lock.withLock { statusJSON = json; statusError = nil } }
    func failStatus(_ error: Error) { lock.withLock { statusError = error } }
    func holdNextCheck(_ gate: AsyncGate) { lock.withLock { checkGate = gate } }
    func holdNextArm(_ gate: AsyncGate) { lock.withLock { armGate = gate } }

    /// `key`: "check", "arm" or "disarm".
    func reply(_ key: String, _ json: String, exitCode: Int32 = 0, stderr: String = "") {
        lock.withLock { replies[key] = CLICapturedResult(stdout: Data(json.utf8), exitCode: exitCode, stderr: stderr) }
    }

    func run(args: [String]) async throws -> Data {
        try lock.withLock {
            calls.append(args)
            if let statusError { throw statusError }
            return Data(statusJSON.utf8)
        }
    }

    /// Each stdin a verb read (`--instructions-file -`, `--text-file -`),
    /// with the call it went with.
    private var stdins: [(args: [String], text: String)] = []
    var stdinCalls: [(args: [String], text: String)] { lock.withLock { stdins } }

    func capture(args: [String], stdin: Data, timeout: TimeInterval) async throws -> CLICapturedResult {
        lock.withLock { stdins.append((args, String(bytes: stdin, encoding: .utf8) ?? "<not UTF-8>")) }
        return try await capture(args: args, timeout: timeout)
    }

    func capture(args: [String], timeout: TimeInterval) async throws -> CLICapturedResult {
        if args.contains("--check"), let gate = lock.withLock({ () -> AsyncGate? in
            defer { checkGate = nil }
            return checkGate
        }) {
            checkEntered.release()
            await gate.wait()
        }
        if args.dropFirst().first == "arm", !args.contains("--check"), let gate = lock.withLock({ () -> AsyncGate? in
            defer { armGate = nil }
            return armGate
        }) {
            armEntered.release()
            await gate.wait()
        }
        lock.withLock { write }?(args)
        return lock.withLock {
            calls.append(args)
            let key = args.contains("--check") ? "check" : args[1]
            return replies[key] ?? CLICapturedResult(stdout: Data(#"{"ok":true}"#.utf8), exitCode: 0)
        }
    }
}

@MainActor
final class WatchmanArmingTests: XCTestCase {
    private typealias Copy = WatchmanArmingCopy

    private static let unarmed = #"{"ok":true,"workbenches":[],"mode":"off","mode_since":null,"armed":[],"armed_sessions":[],"daemon_running":true}"#
    private static let sessionArmed = #"""
        {"ok":true,"workbenches":[],"mode":"sleep","mode_since":"2026-11-17T01:40:00Z",
         "armed":[{"scope":"session","id":5,"armed_at":"2026-11-17T01:40:00Z"}],
         "armed_sessions":[{"id":5,"target":0,"armed_at":"2026-11-17T01:40:00Z"}],
         "daemon_running":true}
        """#
    private static let firstTimeCheck = #"""
        {"ok":true,"armed":[],"first_time":true,"analytics_turned_on":false,"learning_started":false,
         "estimate":{"decisions":1850,"need_labels":1200,"tokens":1600000},"sessions":[5],"protection_warning":"","hooks_warning":"",
         "sidecar_error":"","error":""}
        """#

    private func center(_ runner: ArmingRunner) async -> WatchmanCenter {
        let center = WatchmanCenter(runner: runner)
        // A session with its goal, in no project: the sheet drafts nothing
        // and asks for no settings (`WatchmanArmSheetTests` has those).
        center.readGoalSnapshot = { scope, _ in
            WatchmanGoalSnapshot(scope: scope, sessionTarget: 9, goal: "Ship it", criteria: ["Tests pass"], revision: 3)
        }
        center.readTrayStandings = { Dictionary(uniqueKeysWithValues: (1...100).map { ($0, .ready(mergesMain: false)) }) }
        await center.load()
        return center
    }

    /// The confirmed hand-over of a session: its goal travels on stdin.
    private static func handOver(_ id: Int64) -> [String] {
        ["watchman", "arm", "--session", String(id), "--hand-over-file", "-", "--json"]
    }

    /// What that stdin holds; the instruction's key only when it is passed.
    private static func handOverBody(instruction: String? = nil) -> NSDictionary {
        var body: [String: Any] = ["target_id": 9, "goal": "Ship it", "criteria": ["Tests pass"], "revision": 3]
        body["instruction"] = instruction
        return body as NSDictionary
    }

    private static func json(_ text: String?) throws -> NSDictionary {
        try XCTUnwrap(JSONSerialization.jsonObject(with: Data(XCTUnwrap(text).utf8)) as? NSDictionary)
    }

    /// A workbench not learned: the sheet shows the estimate, the D21 line
    /// and the parked-while-learning note; its Hand to Watchman calls
    /// `watchman arm` once, which turns analytics and learning on.
    func testFirstArmSheetShowsAnalyticsLineAndStartsLearning() async throws {
        let runner = ArmingRunner(status: Self.unarmed)
        runner.reply("check", Self.firstTimeCheck)
        runner.reply("arm", #"""
            {"ok":true,"armed":[{"scope":"session","id":5,"armed_at":"2026-11-17T01:40:00Z"}],"first_time":true,
             "analytics_turned_on":true,"learning_started":true,"protection_warning":"","hooks_warning":"",
             "sidecar_error":"","error":""}
            """#)
        let center = await center(runner)

        await center.handTo(.session(5), workbench: "acme-api")
        XCTAssertEqual(runner.verbs, [["watchman", "arm", "--session", "5", "--check", "--json"]])
        let sheet = try XCTUnwrap(center.sheet)
        XCTAssertEqual(sheet.scope, .session(5))
        XCTAssertEqual(sheet.content.title, "Hand #5 to Watchman?")
        XCTAssertEqual(sheet.content.mode, .firstTime)
        let lines = sheet.content.lines.map(\.text)
        XCTAssertTrue(lines.contains(Copy.analyticsLine))
        XCTAssertFalse(lines.contains { $0.hasPrefix("Learning from your history") }, "the count is said once")
        XCTAssertTrue(lines.contains("Watchman learns this workbench first (about 1 850 decisions). Questions asked "
            + "meanwhile wait and are decided once it finishes — or answer them yourself."))
        XCTAssertEqual(sheet.content.confirm, "Hand over")

        runner.setStatus(Self.sessionArmed)
        await center.confirmShown()
        XCTAssertNil(center.sheet)
        XCTAssertEqual(runner.verbs.filter { !$0.contains("--check") }, [Self.handOver(5)])
        // An untouched empty field: no instruction.
        XCTAssertEqual(try Self.json(runner.stdinCalls.last?.text), Self.handOverBody())
        XCTAssertEqual(WatchmanArmControl.arming(.session(5), in: center.lastStatus), .armed)
        // The reply's D21 line stays visible under the control.
        XCTAssertEqual(center.armNotices[.session(5)], Copy.analyticsLine)
    }

    func testArmCallsCLIThenReloads() async throws {
        let runner = ArmingRunner(status: Self.unarmed)
        runner.reply("check", #"{"ok":true,"armed":[],"first_time":false,"estimate":null,"protection_warning":"","hooks_warning":""}"#)
        let center = await center(runner)
        XCTAssertEqual(WatchmanArmControl.arming(.session(5), in: center.lastStatus), .unarmed)

        runner.setStatus(Self.sessionArmed)
        await center.handTo(.session(5), workbench: "acme-api", title: "Ship task 3")
        // A learned workbench without warnings: the short sheet, for the instruction.
        let sheet = try XCTUnwrap(center.sheet)
        XCTAssertEqual(sheet.content.mode, .short)
        XCTAssertEqual(sheet.content.title, "Hand to Watchman")
        XCTAssertEqual(sheet.content.subject, "#5 Ship task 3")
        XCTAssertEqual(sheet.content.lines, [])
        XCTAssertEqual([sheet.content.cancel, sheet.content.confirm], ["Cancel", "Hand over"])
        await center.confirmShown()
        XCTAssertNil(center.sheet)
        XCTAssertEqual(Array(runner.invocations.suffix(3)), [
            ["watchman", "arm", "--session", "5", "--check", "--json"],
            Self.handOver(5),
            ["watchman", "status", "--json"]
        ])
        XCTAssertEqual(WatchmanArmControl.arming(.session(5), in: center.lastStatus), .armed)
        XCTAssertEqual(center.lastStatus?.mode, .sleep)

        // Take back: disarm, then the status again.
        runner.setStatus(Self.unarmed)
        await center.disarm(.session(5))
        XCTAssertEqual(Array(runner.invocations.suffix(2)), [
            ["watchman", "disarm", "--session", "5", "--json"],
            ["watchman", "status", "--json"]
        ])
        XCTAssertEqual(WatchmanArmControl.arming(.session(5), in: center.lastStatus), .unarmed)
    }

    func testFirstArmShowsSheetWithEstimateAndWarning() async throws {
        let runner = ArmingRunner(status: Self.unarmed)
        runner.reply("check", #"""
            {"ok":true,"armed":[],"first_time":true,"estimate":{"decisions":620,"need_labels":410,"tokens":500000},
             "protection_warning":"main is not protected on GitHub — an agent's gh pr merge cannot be stopped here",
             "hooks_warning":"Watchman's git guard cannot be installed in /tmp/acme: shared core.worktree/core.bare — the other layers still apply"}
            """#)
        let center = await center(runner)
        await center.handTo(.target(1820), workbench: "acme-web")
        let sheet = try XCTUnwrap(center.sheet)
        XCTAssertEqual(sheet.scope, .target(1820))
        XCTAssertTrue(sheet.content.lines.map(\.text).contains { $0.hasPrefix("Watchman learns this workbench first (about 620 decisions).") })
        XCTAssertEqual(sheet.content.warnings, [
            Copy.protectionWarning,
            "Watchman's git guard cannot be installed in /tmp/acme: shared core.worktree/core.bare — the other layers still apply"
        ])
        XCTAssertEqual(runner.verbs, [["watchman", "arm", "--target", "1820", "--check", "--json"]])

        // Not now writes nothing.
        center.sheet = nil
        XCTAssertEqual(runner.verbs.count, 1)
    }

    private static let unprotected = #"""
        {"ok":true,"armed":[],"first_time":false,"protection_warning":"\#(Copy.protectionWarning)",
         "protection_repos":["/tmp/acme"],"hooks_warning":"guard line"}
        """#

    /// Accept for this repository (#1490) takes the warning off the sheet
    /// and off the control, and keeps what else they say.
    func testAcceptRiskRemovesOnlyTheProtectionLine() async throws {
        let runner = ArmingRunner(status: Self.unarmed)
        runner.reply("check", Self.unprotected)
        runner.reply("arm", Self.unprotected)
        let center = await center(runner)
        let scope = WatchmanArmScope.session(5)
        await center.arm(scope)
        XCTAssertEqual(center.armNotices[scope], Copy.protectionWarning + "\nguard line")
        let risk = try XCTUnwrap(center.protectionRisk(scope))
        XCTAssertEqual(risk.repos, ["/tmp/acme"])

        await center.handTo(.session(6), workbench: "acme-api")
        XCTAssertEqual(center.sheet?.content.protection, risk)
        await center.acceptRisk(risk, scope: .session(6))
        XCTAssertEqual(runner.verbs.last, ["watchman", "accept-unprotected", "--repo", "/tmp/acme", "--json"])
        XCTAssertEqual(center.sheet?.content.warnings, ["guard line"])
        XCTAssertNil(center.sheet?.content.protection)
        XCTAssertEqual(center.armNotices[scope], "guard line")
        XCTAssertNil(center.protectionRisk(scope))
        XCTAssertTrue(center.acceptingRisk.isEmpty)
    }

    /// Accepting two repositories clears a control that warns of one of
    /// them in other words; one repository leaves a warning about both.
    func testAcceptRiskClearsControlsAboutTheAcceptedRepositories() async throws {
        let runner = ArmingRunner(status: Self.unarmed)
        let center = await center(runner)
        runner.reply("arm", #"{"ok":true,"protection_warning":"could not read","protection_repos":["/a"]}"#)
        await center.arm(.session(5))
        runner.reply("arm", #"{"ok":true,"protection_warning":"/a: open\n/b: open","protection_repos":["/a","/b"]}"#)
        await center.arm(.target(9))
        let one = try XCTUnwrap(center.protectionRisk(.session(5)))
        let both = try XCTUnwrap(center.protectionRisk(.target(9)))

        await center.acceptRisk(one, scope: .session(5))
        XCTAssertNil(center.armNotices[.session(5)])
        XCTAssertEqual(center.protectionRisk(.target(9)), both)

        runner.reply("arm", #"{"ok":true,"protection_warning":"could not read","protection_repos":["/a"]}"#)
        await center.arm(.session(5))
        await center.acceptRisk(both, scope: .target(9))
        XCTAssertNil(center.armNotices[.target(9)])
        XCTAssertNil(center.armNotices[.session(5)])
    }

    /// A refused accept keeps the warning and says why beside the button.
    func testAcceptRiskFailureKeepsTheWarning() async throws {
        let runner = ArmingRunner(status: Self.unarmed)
        runner.reply("arm", Self.unprotected)
        runner.reply("accept-unprotected", #"{"ok":false,"error":"not a workbench folder"}"#, exitCode: 1)
        let center = await center(runner)
        let scope = WatchmanArmScope.session(5)
        await center.arm(scope)
        let risk = try XCTUnwrap(center.protectionRisk(scope))
        await center.acceptRisk(risk, scope: scope)
        XCTAssertEqual(center.acceptErrors[scope], Copy.acceptFailed("not a workbench folder"))
        XCTAssertEqual(center.protectionRisk(scope), risk)
    }

    /// A covered session without the Watchman guard hook (final review
    /// A-I1): the check's `hooks_warning` line alone opens the sheet, which
    /// shows it, and the arm's notice keeps it under the control.
    func testMissingGuardHookLineOpensTheSheetAndStaysAsNotice() async throws {
        let line = "/tmp/acme: the Watchman guard hook is not installed — Repair the workbench, then restart the session"
        let runner = ArmingRunner(status: Self.unarmed)
        runner.reply("check", #"{"ok":true,"armed":[],"first_time":false,"protection_warning":"","hooks_warning":"\#(line)"}"#)
        runner.reply("arm", #"{"ok":true,"armed":[],"first_time":false,"protection_warning":"","hooks_warning":"\#(line)"}"#)
        let center = await center(runner)
        await center.handTo(.session(5), workbench: "acme-api")
        let sheet = try XCTUnwrap(center.sheet)
        XCTAssertEqual(sheet.content.warnings, [line])
        center.sheet = nil
        await center.arm(.session(5))
        XCTAssertEqual(center.armNotices[.session(5)], line)
    }

    /// A second arm of a scope while its first runs is ignored (final
    /// review D-3), as a second Take back is.
    func testArmInFlightIgnoresASecondPress() async {
        let runner = ArmingRunner(status: Self.unarmed)
        let center = await center(runner)
        let gate = AsyncGate()
        runner.holdNextArm(gate)
        let first = Task { await center.arm(.session(5)) }
        await runner.armEntered.wait()
        XCTAssertTrue(center.armingHere.contains(.session(5)))
        let second = await center.arm(.session(5))
        XCTAssertNil(second, "the second press arms nothing")
        gate.release()
        _ = await first.value
        XCTAssertEqual(runner.verbs, [["watchman", "arm", "--session", "5", "--json"]])
        XCTAssertFalse(center.armingHere.contains(.session(5)))
    }

    /// A CLI error: the control shows it and the strip stays unarmed.
    func testArmFailureShowsErrorAndKeepsControl() async throws {
        let runner = ArmingRunner(status: Self.unarmed)
        runner.reply("check", #"{"ok":true,"first_time":false}"#)
        runner.reply("arm", #"{"ok":false,"armed":[],"error":"session 5 is not a running workbench agent session"}"#,
                     exitCode: 1)
        let center = await center(runner)
        await center.arm(.session(5))

        let notice = Copy.armFailed("session 5 is not a running workbench agent session")
        XCTAssertEqual(center.armNotices[.session(5)], notice)
        XCTAssertEqual(WatchmanArmControl.arming(.session(5), in: center.lastStatus), .unarmed)
        XCTAssertTrue(center.armingHere.isEmpty)

        let control = WatchmanArmControl(center: center, scope: .session(5), workbench: "acme-api", style: .strip)
        XCTAssertNoThrow(try control.inspect().find(text: notice))
        XCTAssertNoThrow(try control.inspect().find(button: Copy.handTo))
        XCTAssertThrowsError(try control.inspect().find(button: Copy.takeBack))

        // A check that fails says so too, and opens no sheet.
        runner.reply("check", "", exitCode: 1, stderr: "error: opening database: locked")
        await center.handTo(.session(5), workbench: "acme-api")
        XCTAssertEqual(center.armNotices[.session(5)], Copy.armFailed("error: opening database: locked"))
        XCTAssertNil(center.sheet)
    }

    /// The tray's first arm: `arm --all-running --check`, the same sheet
    /// (the tray then opens the main window), arm only on confirm; with
    /// nothing to show it arms at once.
    func testTrayHandAllRunningChecksThenOpensTheSheet() async throws {
        let runner = ArmingRunner(status: Self.unarmed)
        runner.reply("check", Self.firstTimeCheck)
        runner.reply("arm", #"""
            {"ok":true,"armed":[],"first_time":true,"analytics_turned_on":true,"learning_started":true,
             "protection_warning":"","hooks_warning":"","sidecar_error":"","error":""}
            """#)
        let center = await center(runner)
        let opened = await center.handAllRunning()
        XCTAssertTrue(opened, "the tray brings the main window up for the sheet")
        XCTAssertEqual(runner.verbs, [["watchman", "arm", "--all-running", "--check", "--json"]])
        let sheet = try XCTUnwrap(center.sheet)
        XCTAssertEqual(sheet.scope, .allRunning)
        XCTAssertEqual(sheet.content.mode, .tray)
        XCTAssertEqual(sheet.content.title, Copy.shortTitle)
        XCTAssertTrue(sheet.content.lines.map(\.text).contains(Copy.analyticsLine), "a first time shows what turns on")

        XCTAssertEqual(sheet.content.sessions, ["Session 5"], "no title known: the id")
        await center.confirmShown()
        XCTAssertEqual(runner.verbs.last, ["watchman", "arm", "--all-running", "--only", "5", "--json"])
        XCTAssertEqual(runner.verbs.count, 3, "check, the check again on confirm, arm")
        XCTAssertEqual(center.armNotices[.allRunning], Copy.analyticsLine)

        // Learned, no warning: still the sheet (for the instruction), without the lines.
        runner.reply("check", #"{"ok":true,"first_time":false,"sessions":[5]}"#)
        let again = await center.handAllRunning()
        XCTAssertTrue(again)
        XCTAssertEqual(center.sheet?.content.mode, .tray)
        XCTAssertEqual(center.sheet?.content.lines, [])
        await center.confirmShown()
        XCTAssertNil(center.sheet)
        XCTAssertEqual(Array(runner.verbs.suffix(3)), [
            ["watchman", "arm", "--all-running", "--check", "--json"],
            ["watchman", "arm", "--all-running", "--check", "--json"],
            ["watchman", "arm", "--all-running", "--only", "5", "--json"]
        ])

        var fired = false
        let tray = TrayMenuContent(
            isRunning: true, syncProgress: nil, daemonError: nil, cliStoreError: nil, voicesPendingCount: 0,
            updateVersion: nil, updateAction: {}, syncNowAction: {},
            watchman: TrayWatchmanSection(statusLine: "Watchman · Off", notes: [Copy.analyticsLine], busy: false) {
                fired = true
            },
            quickCaptureAction: {}, voicesAction: {}, reviewVoicesAction: {}, trainVoicesAction: {}, openAction: {},
            settingsAction: {})
        try tray.inspect().find(button: Copy.trayHandAll).tap()
        XCTAssertTrue(fired)
        XCTAssertNoThrow(try tray.inspect().find(text: "Watchman · Off"))
        XCTAssertNoThrow(try tray.inspect().find(text: Copy.analyticsLine))
        // D47: no Going to sleep item in phase 2.
        XCTAssertThrowsError(try tray.inspect().find(button: "Going to sleep"))
    }

    /// The real reply's warnings and sidecar note stay under any control;
    /// Take back says when its sidecar was not rewritten.
    func testArmReplyWarningsShowUnderEveryScope() async throws {
        let runner = ArmingRunner(status: Self.unarmed)
        runner.reply("arm", #"""
            {"ok":true,"armed":[],"first_time":false,"protection_warning":"",
             "hooks_warning":"guard cannot be installed in /tmp/acme","sidecar_error":"disk full","error":""}
            """#)
        let center = await center(runner)
        await center.arm(.session(5))
        let notice = ["guard cannot be installed in /tmp/acme", Copy.sidecarNote].joined(separator: "\n")
        XCTAssertEqual(center.armNotices[.session(5)], notice)
        await center.arm(.target(4))
        XCTAssertEqual(center.armNotices[.target(4)], notice)

        runner.reply("disarm", #"{"ok":true,"armed":[],"error":"","sidecar_error":"disk full"}"#)
        await center.disarm(.session(5))
        XCTAssertEqual(center.armNotices[.session(5)], Copy.takeBackSidecarNote)
        runner.reply("disarm", #"{"ok":true,"armed":[],"error":"","sidecar_error":""}"#)
        await center.disarm(.target(4))
        XCTAssertNil(center.armNotices[.target(4)])
    }

    /// Handed over while the daemon is stopped: the armed chip and card say
    /// nothing decides; an unarmed control does not.
    func testDaemonStoppedShowsUnderArmedControls() async throws {
        let stopped = Self.sessionArmed.replacingOccurrences(of: #""daemon_running":true"#, with: #""daemon_running":false"#)
            .replacingOccurrences(of: #""armed":[{"scope":"session","id":5,"#,
                                  with: #""armed":[{"scope":"target","id":4,"armed_at":"2026-11-17T01:40:00Z"},"#
                                      + #"{"scope":"session","id":5,"#)
        let center = await center(ArmingRunner(status: stopped))
        XCTAssertEqual(center.daemon, .stopped)
        typealias Control = WatchmanArmControl
        for scope in [WatchmanArmScope.session(5), .target(4)] {
            let arming = Control.arming(scope, in: center.lastStatus)
            XCTAssertNotEqual(arming, .unarmed)
            XCTAssertEqual(Control.noticeLines(arming: arming, daemon: center.daemon, notice: nil), [Copy.daemonStopped])
        }
        XCTAssertEqual(Control.noticeLines(arming: .unarmed, daemon: .stopped, notice: nil), [])
        XCTAssertEqual(Control.noticeLines(arming: .viaTarget, daemon: .stopped, notice: "x"), [Copy.daemonStopped, "x"])
        XCTAssertEqual(Control.noticeLines(arming: .armed, daemon: .running, notice: nil), [])
    }

    /// A failed first read does not latch: the control shows it with Retry,
    /// and the next read shows the right state.
    func testFailedFirstReadRetriesToTheRightState() async throws {
        let runner = ArmingRunner(status: Self.sessionArmed)
        runner.failStatus(CLIRunnerError.nonZeroExit(code: 1, stderr: "database is locked"))
        let center = WatchmanCenter(runner: runner)
        await center.reread()
        XCTAssertEqual(center.armingReadError, "database is locked")
        let control = WatchmanArmControl(center: center, scope: .session(5), workbench: "acme-api", style: .strip)
        XCTAssertNoThrow(try control.inspect().find(text: Copy.statusReadFailed("database is locked")))
        XCTAssertNoThrow(try control.inspect().find(button: Copy.retry))

        runner.setStatus(Self.sessionArmed)
        await center.reread()
        XCTAssertNil(center.armingReadError)
        XCTAssertEqual(WatchmanArmControl.arming(.session(5), in: center.lastStatus), .armed)
        XCTAssertThrowsError(try control.inspect().find(button: Copy.retry))
    }

    /// An arm made elsewhere (the CLI, another control) shows the next time
    /// a control appears: every appearance rereads, nothing latches.
    func testArmMadeElsewhereShowsAfterTheNextAppear() async {
        let runner = ArmingRunner(status: Self.unarmed)
        let center = WatchmanCenter(runner: runner)
        await center.reread()
        XCTAssertEqual(WatchmanArmControl.arming(.session(5), in: center.lastStatus), .unarmed)
        runner.setStatus(Self.sessionArmed)
        await center.reread()
        XCTAssertEqual(WatchmanArmControl.arming(.session(5), in: center.lastStatus), .armed)
        XCTAssertEqual(runner.invocations.count, 2)
    }

    /// A session under an armed target is the target's, even with its own
    /// row; its Take back removes only that row (round 3).
    func testSessionWithDirectRowUnderArmedTargetIsViaTarget() async throws {
        let both = #"""
            {"ok":true,"workbenches":[],"mode":"sleep","mode_since":"2026-11-17T01:40:00Z",
             "armed":[{"scope":"target","id":4,"armed_at":"2026-11-17T01:40:00Z"},
                      {"scope":"session","id":9,"armed_at":"2026-11-17T02:10:00Z"}],
             "armed_sessions":[{"id":9,"target":4,"armed_at":"2026-11-17T01:40:00Z"}],"daemon_running":true}
            """#
        let center = await center(ArmingRunner(status: both))
        XCTAssertEqual(WatchmanArmControl.arming(.session(9), in: center.lastStatus), .viaTarget)
        let control = WatchmanArmControl(center: center, scope: .session(9), workbench: "acme-api", style: .strip)
        XCTAssertNoThrow(try control.inspect().find(button: Copy.takeBack))
        // Its own instruction is edited here too: the button and the edit sheet.
        XCTAssertNoThrow(try control.inspect().find(button: Copy.instructionButton))
        await center.editInstruction(.session(9))
        XCTAssertEqual(center.sheet?.content.mode, .edit)
        XCTAssertEqual(center.sheet?.scope, .session(9))
        // Its chip's tooltip leads with its own instruction.
        XCTAssertEqual(WatchmanArmControl.chipHelp(viaTarget: "Handed over through #4", instruction: "Ship task 3"),
                       "Ship task 3\nHanded over through #4")
        XCTAssertEqual(WatchmanArmControl.chipHelp(viaTarget: "Handed over through #4", instruction: nil),
                       "Handed over through #4")
    }

    /// "since" is the session's own arming time when the status
    /// carries it, else `mode_since`.
    func testSinceIsTheSessionsOwnArmingTime() throws {
        let status = try WatchmanStatusFixtures.decode(#"""
            {"ok":true,"workbenches":[],"mode":"sleep","mode_since":"2026-11-17T01:40:00Z",
             "armed":[{"scope":"session","id":3,"armed_at":"2026-11-17T01:40:00Z"},
                      {"scope":"session","id":5,"armed_at":"2026-11-17T02:10:00Z"}],
             "armed_sessions":[{"id":3,"target":0,"armed_at":"2026-11-17T01:40:00Z"},
                               {"id":5,"target":0,"armed_at":"2026-11-17T02:10:00Z"},{"id":7,"target":0}]}
            """#)
        XCTAssertEqual(WatchmanArmControl.since(.session(5), in: status), AutomationDates.parse("2026-11-17T02:10:00Z"))
        XCTAssertEqual(WatchmanArmControl.since(.session(7), in: status), AutomationDates.parse("2026-11-17T01:40:00Z"))
    }

    /// The strip chip reads the learning percent while the session's
    /// workbench still learns (tuning spec §3), else since <HH:MM>.
    func testChipReadsLearningWhileTheWorkbenchLearns() throws {
        var utc = Calendar(identifier: .gregorian)
        utc.timeZone = .gmt
        func status(_ learning: String) throws -> WatchmanStatus {
            try WatchmanStatusFixtures.decode(#"""
                {"ok":true,"mode":"sleep","mode_since":"2026-11-17T01:40:00Z",
                 "workbenches":[{"workbench":1,"name":"acme-api","enabled_at":"2026-11-17T01:40:00Z",
                                 "analytics_on":true,"running":false,"learning":\#(learning)}],
                 "armed":[{"scope":"session","id":5,"armed_at":"2026-11-17T01:40:00Z"}],
                 "armed_sessions":[{"id":5,"target":0,"armed_at":"2026-11-17T01:40:00Z"}]}
                """#)
        }
        let learning = try status(#"{"written":777,"estimated":1850,"done":false}"#)
        XCTAssertEqual(WatchmanArmControl.chipText(.session(5), workbench: 1, in: learning, calendar: utc),
                       "Watchman · learning 42%")
        XCTAssertEqual(WatchmanArmControl.chipText(.session(5), workbench: nil, in: learning, calendar: utc),
                       "Watchman · since 01:40", "no workbench given: the plain chip")
        let learned = try status(#"{"written":1850,"estimated":1850,"done":true}"#)
        XCTAssertEqual(WatchmanArmControl.chipText(.session(5), workbench: 1, in: learned, calendar: utc),
                       "Watchman · since 01:40")
    }

    /// Only a handed strip polls its workbench's learning: an unarmed one
    /// reads the status once, and a learned workbench is not followed.
    func testOnlyAHandedStripFollowsLearning() throws {
        func status(_ learning: String) throws -> WatchmanStatus {
            try WatchmanStatusFixtures.decode(#"""
                {"ok":true,"mode":"sleep","mode_since":"2026-11-17T01:40:00Z",
                 "workbenches":[{"workbench":1,"name":"acme-api","enabled_at":"2026-11-17T01:40:00Z",
                                 "analytics_on":true,"running":false,"learning":\#(learning)}],
                 "armed":[{"scope":"session","id":5,"armed_at":"2026-11-17T01:40:00Z"}],
                 "armed_sessions":[{"id":5,"target":0,"armed_at":"2026-11-17T01:40:00Z"}]}
                """#)
        }
        let learning = try status(#"{"written":777,"estimated":1850,"done":false}"#)
        let followed = { (scope: WatchmanArmScope, workbench: Int64?, status: WatchmanStatus?) in
            WatchmanArmControl.followedWorkbench(workbench, arming: WatchmanArmControl.arming(scope, in: status),
                                                 in: status)
        }
        XCTAssertEqual(followed(.session(5), 1, learning), 1, "handed, learning: followed")
        XCTAssertNil(followed(.session(6), 1, learning), "unarmed: never polls")
        XCTAssertNil(followed(.session(5), nil, learning), "no workbench: nothing to follow")
        XCTAssertNil(followed(.session(5), 1, nil), "no status read yet")
        XCTAssertNil(followed(.session(5), 1, try status(#"{"written":1850,"estimated":1850,"done":true}"#)),
                     "learned: nothing to follow")
    }

    /// `arm` exited 0 but its reply could not be read: say the state is
    /// being reread (not that it failed), and reread it.
    func testUnreadableArmReplyRereads() async {
        let runner = ArmingRunner(status: Self.unarmed)
        runner.reply("arm", "not json")
        let center = await center(runner)
        runner.setStatus(Self.sessionArmed)
        await center.arm(.session(5))
        XCTAssertEqual(center.armNotices[.session(5)], Copy.rereading)
        XCTAssertEqual(runner.invocations.last, ["watchman", "status", "--json"])
        XCTAssertEqual(WatchmanArmControl.arming(.session(5), in: center.lastStatus), .armed)

        runner.reply("check", "not json")
        await center.handTo(.session(6), workbench: "acme-api")
        XCTAssertEqual(center.armNotices[.session(6)], Copy.armFailed(Copy.replyUnreadable))
    }

    /// A session starting while the tray's sheet is open is never armed
    /// unseen: confirm checks again, shows the new set, and arms only the
    /// set confirmed.
    func testTraySheetRefreshesWhenTheRunningSetChanges() async throws {
        let runner = ArmingRunner(status: Self.unarmed)
        runner.reply("check", #"{"ok":true,"first_time":true,"sessions":[5],"estimate":null}"#)
        let center = await center(runner)
        _ = await center.handAllRunning()
        XCTAssertEqual(center.sheet?.sessions, [5])

        // Session 6 started meanwhile.
        runner.reply("check", #"{"ok":true,"first_time":true,"sessions":[5,6],"estimate":null}"#)
        await center.confirmShown("finish the plan")
        let refreshed = try XCTUnwrap(center.sheet, "the sheet asks again")
        XCTAssertEqual(refreshed.sessions, [5, 6])
        XCTAssertEqual(refreshed.content.notice, Copy.sessionsChanged)
        XCTAssertEqual(refreshed.instruction, "finish the plan", "the typed text survives the new set")
        XCTAssertFalse(runner.verbs.contains { !$0.contains("--check") }, "nothing armed yet")

        // Confirmed as shown: exactly that set.
        await center.confirmShown()
        XCTAssertNil(center.sheet)
        XCTAssertEqual(runner.verbs.last, ["watchman", "arm", "--all-running", "--only", "5,6", "--json"])
    }

    /// The via-target tooltip names every source that keeps the session.
    func testViaTargetHelpNamesEverySource() throws {
        let status = try WatchmanStatusFixtures.decode(#"""
            {"ok":true,"workbenches":[],"mode":"sleep",
             "armed":[{"scope":"target","id":4},{"scope":"session","id":9}],
             "armed_sessions":[{"id":9,"target":4},{"id":8,"target":4}]}
            """#)
        XCTAssertEqual(WatchmanArmControl.viaTargetHelp(.session(9), in: status), Copy.viaTargetHelp(targets: [4], direct: true))
        XCTAssertEqual(WatchmanArmControl.viaTargetHelp(.session(8), in: status), Copy.viaTargetHelp(targets: [4], direct: false))
    }

    /// Every running session is armed only as an explicit set: an empty
    /// list says there is nothing to hand over, a CLI without the list is
    /// refused, and `arm(.allRunning)` with no set never runs.
    func testAllRunningNeverArmsUnrestricted() async {
        let runner = ArmingRunner(status: Self.unarmed)
        let center = await center(runner)
        runner.reply("check", #"{"ok":true,"first_time":false,"sessions":[]}"#)
        _ = await center.handAllRunning()
        XCTAssertEqual(center.armNotices[.allRunning], Copy.nothingToHandOver)
        runner.reply("check", #"{"ok":true,"first_time":true}"#)
        let opened = await center.handAllRunning()
        XCTAssertFalse(opened)
        XCTAssertNil(center.sheet)
        XCTAssertEqual(center.armNotices[.allRunning], Copy.updateCLI)
        await center.arm(.allRunning)
        XCTAssertEqual(center.armNotices[.allRunning], Copy.nothingToHandOver)
        XCTAssertFalse(runner.verbs.contains { !$0.contains("--check") }, "never an unrestricted arm")
    }

    /// One confirm at a time (the button waits), and a sheet dismissed while
    /// its confirm checks again arms nothing.
    func testConfirmIsSingleAndADismissCancels() async throws {
        let runner = ArmingRunner(status: Self.unarmed)
        runner.reply("check", #"{"ok":true,"first_time":true,"sessions":[5]}"#)
        let center = await center(runner)
        _ = await center.handAllRunning()
        XCTAssertNotNil(center.sheet)

        let gate = AsyncGate()
        runner.holdNextCheck(gate)
        let confirm = Task { await center.confirmShown() }
        await runner.checkEntered.wait()
        XCTAssertTrue(center.confirming)
        await center.confirmShown() // a second press while checking: ignored
        center.sheet = nil          // Not now meanwhile
        gate.release()
        await confirm.value
        XCTAssertFalse(center.confirming)
        XCTAssertEqual(runner.verbs.filter { $0.contains("--check") }.count, 2, "the first check and one recheck")
        XCTAssertFalse(runner.verbs.contains { !$0.contains("--check") }, "nothing armed")
    }

    /// The sheet lists the sessions it hands over by title (ids without one),
    /// and an `--only` id no longer running shows as a warning.
    func testSheetListsSessionsAndDroppedIdsWarn() async throws {
        let runner = ArmingRunner(status: Self.unarmed)
        runner.reply("check", #"{"ok":true,"first_time":true,"sessions":[5,6]}"#)
        let center = await center(runner)
        center.sessionTitle = { $0 == 5 ? "Fix the login redirect" : nil }
        _ = await center.handAllRunning()
        let sheet = try XCTUnwrap(center.sheet)
        XCTAssertEqual(sheet.content.sessions, ["#5 Fix the login redirect", "Session 6"])
        XCTAssertEqual(Copy.sessionsHeader(2), "Hands over 2 sessions:")

        runner.reply("arm", #"{"ok":true,"sessions":[5],"dropped":[6]}"#)
        await center.confirmShown()
        XCTAssertEqual(center.armNotices[.allRunning], Copy.droppedLine([6]))
        XCTAssertEqual(Copy.droppedLine([6, 7]), "Not handed over (no longer running): #6, #7")
    }

    /// A session handed over itself and through its target keeps Take back,
    /// which removes the direct row only; the tooltip says so.
    func testDirectRowUnderTargetKeepsTakeBack() throws {
        let status = try WatchmanStatusFixtures.decode(#"""
            {"ok":true,"workbenches":[],"mode":"sleep",
             "armed":[{"scope":"target","id":4},{"scope":"session","id":9}],
             "armed_sessions":[{"id":9,"target":4},{"id":8,"target":4}]}
            """#)
        XCTAssertEqual(WatchmanArmControl.directUnderTargets(.session(9), in: status), [4])
        XCTAssertEqual(WatchmanArmControl.directUnderTargets(.session(8), in: status), [])
        XCTAssertFalse(Copy.viaTargetHelp(targets: [4], direct: true).contains("this session here"))
        XCTAssertTrue(Copy.viaTargetHelp(targets: [4], direct: true).contains("Take back here removes the direct hand-over"))
        XCTAssertEqual(Copy.takeBackDirectHelp(targets: [4]),
                       "Takes back only this session's own hand-over; #4 still hands it to Watchman")
    }

    /// A sub-session covered through its parent: the tooltip names the parent
    /// and Take back is not here; with its own row too it is, and the menu
    /// says what still covers the session.
    func testSubSessionThroughParentHasNoTakeBack() async throws {
        let center = await center(ArmingRunner(status: #"""
            {"ok":true,"workbenches":[],"mode":"sleep","armed":[{"scope":"session","id":12}],
             "armed_sessions":[{"id":12},{"id":14,"session":12},{"id":15,"session":13,"target":4}],"daemon_running":true}
            """#))
        XCTAssertEqual(WatchmanArmControl.arming(.session(14), in: center.lastStatus), .viaSession)
        XCTAssertEqual(WatchmanArmControl.viaTargetHelp(.session(14), in: center.lastStatus),
                       "Handed over through session 12 — take it back there")
        XCTAssertEqual(WatchmanArmControl.viaTargetHelp(.session(15), in: center.lastStatus),
                       "Handed over through session 13, under #4 — take #4 back on its panel")
        let control = WatchmanArmControl(center: center, scope: .session(14), workbench: "acme", style: .strip)
        XCTAssertThrowsError(try control.inspect().find(button: Copy.takeBack))

        let both = WatchmanArmedState(arming: .direct(since: nil), ownRow: true, through: .init(session: 12))
        XCTAssertEqual(WatchmanArmControl.alsoThrough(both), "Also handed over through session 12: take it back there too")
        XCTAssertEqual(WatchmanArmControl.takeBackHelp(both), Copy.takeBackDirectHelp(session: 12))
        XCTAssertNil(WatchmanArmControl.alsoThrough(.init(arming: .direct(since: nil), ownRow: true)))
    }

    /// The CLI's real `arm --session N --check --json` reply
    /// (`cmd/testdata/watchman_arm_check_session.golden.json`, written by
    /// `TestWatchmanArm_CheckFixture`).
    private static func goCheckReply() throws -> String {
        let url = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // Tests
            .deletingLastPathComponent() // WatchtowerDesktop
            .deletingLastPathComponent() // repo root
            .appendingPathComponent("cmd/testdata/watchman_arm_check_session.golden.json")
        return try String(contentsOf: url, encoding: .utf8)
    }

    /// The strip and the panel never pass `--only` (the CLI refuses it with
    /// --session or --target), though a real check reply lists `sessions`.
    func testStripAndPanelArmWithoutOnly() async throws {
        let real = try Self.goCheckReply()
        let runner = ArmingRunner(status: Self.unarmed)
        runner.reply("check", real)
        let center = await center(runner)

        // First time with a warning: the sheet, then the arm on confirm.
        await center.handTo(.session(1), workbench: "acme")
        XCTAssertEqual(center.sheet?.sessions, [1])
        await center.confirmShown()
        XCTAssertEqual(runner.verbs.last, Self.handOver(1))

        // Learned, no warning: the short sheet, still without --only.
        let learned = real.replacingOccurrences(of: #""first_time": true"#, with: #""first_time": false"#)
            .replacingOccurrences(of: "Could not read main's protection on GitHub — treat it as unprotected", with: "")
        XCTAssertNotEqual(learned, real)
        runner.reply("check", learned)
        await center.handTo(.session(1), workbench: "acme")
        XCTAssertEqual(center.sheet?.content.mode, .short)
        await center.confirmShown()
        XCTAssertNil(center.sheet)
        XCTAssertEqual(runner.verbs.last, Self.handOver(1))
        await center.handTo(.target(4), workbench: "acme")
        await center.confirmShown()
        XCTAssertEqual(runner.verbs.last, ["watchman", "arm", "--target", "4", "--json"])
        XCTAssertFalse(runner.verbs.contains { $0.contains("--only") })
    }

    /// A confirm acts only on the sheet it was pressed on: a newer sheet for
    /// the same scope (same sessions) is not armed by the older press.
    func testConfirmActsOnlyOnItsOwnSheet() async throws {
        let runner = ArmingRunner(status: Self.unarmed)
        runner.reply("check", #"{"ok":true,"first_time":true,"sessions":[5]}"#)
        let center = await center(runner)
        _ = await center.handAllRunning()
        let first = try XCTUnwrap(center.sheet)

        let gate = AsyncGate()
        runner.holdNextCheck(gate)
        let confirm = Task { await center.confirmShown() }
        await runner.checkEntered.wait()
        center.sheet = nil                 // Not now
        _ = await center.handAllRunning()  // the tray again: a new sheet, same set
        let second = try XCTUnwrap(center.sheet)
        XCTAssertNotEqual(first.token, second.token)
        gate.release()
        await confirm.value
        XCTAssertEqual(center.sheet?.token, second.token, "the new sheet stays")
        XCTAssertFalse(runner.verbs.contains { !$0.contains("--check") }, "nothing armed by the old press")
    }

    /// The sheet's session list shows at most six rows; more scroll.
    func testSessionListIsBounded() {
        XCTAssertEqual(WatchmanArmSheet.listHeight(rows: 3), 3 * ListLayout.lineMinHeight)
        XCTAssertEqual(WatchmanArmSheet.listHeight(rows: 40), 6 * ListLayout.lineMinHeight)
    }

    // MARK: - Instructions (tuning spec §2)

    /// `status` with session `id` armed by its own row and its instruction.
    private static func armedWith(_ id: Int64, instructions: String) -> String {
        #"""
        {"ok":true,"workbenches":[],"mode":"sleep","mode_since":"2026-11-17T01:40:00Z",
         "armed":[{"scope":"session","id":\#(id),"armed_at":"2026-11-17T01:40:00Z"}],
         "armed_sessions":[{"id":\#(id),"target":0,"armed_at":"2026-11-17T01:40:00Z","instructions":"\#(instructions)"}],
         "daemon_running":true}
        """#
    }

    private static let learnedCheck = #"{"ok":true,"first_time":false,"sessions":[5]}"#

    /// Hand over with text: `arm --session N --hand-over-file -`, the text
    /// on stdin with the goal; the next sheet pre-fills it.
    func testHandOverWithTextGoesOnStdin() async throws {
        let runner = ArmingRunner(status: Self.unarmed)
        runner.reply("check", Self.learnedCheck)
        let center = await center(runner)
        await center.handTo(.session(5), workbench: "acme-api")
        XCTAssertEqual(center.sheet?.instruction, "", "nothing stored: an empty field")
        runner.setStatus(Self.armedWith(5, instructions: "ship task 3 only"))
        await center.confirmShown("ship task 3 only")
        XCTAssertNil(center.sheet)
        XCTAssertEqual(runner.verbs.last, Self.handOver(5))
        XCTAssertEqual(runner.stdinCalls.count, 1)
        XCTAssertEqual(try Self.json(runner.stdinCalls.last?.text), Self.handOverBody(instruction: "ship task 3 only"))
        XCTAssertEqual(center.instructions[.session(5)], "ship task 3 only")

        // Taken back, handed over again: the stored text pre-fills (D7).
        runner.setStatus(Self.unarmed)
        await center.disarm(.session(5))
        await center.handTo(.session(5), workbench: "acme-api")
        XCTAssertEqual(center.sheet?.instruction, "ship task 3 only")
    }

    /// A single scope's empty field passes the instruction only when the owner
    /// emptied a stored text; an untouched empty field passes none.
    func testEmptyFieldClearsOnlyAStoredText() async throws {
        let runner = ArmingRunner(status: Self.armedWith(5, instructions: "ship task 3 only"))
        runner.reply("check", Self.learnedCheck)
        let center = await center(runner)
        // The database read is what makes the stored text known.
        center.readInstruction = { $0 == .session(5) ? "ship task 3 only" : "" }
        await center.handTo(.session(5), workbench: "acme-api")
        XCTAssertEqual(center.sheet?.instruction, "ship task 3 only")
        XCTAssertEqual(center.sheet?.stored, "ship task 3 only")
        await center.confirmShown("  \n")
        XCTAssertEqual(runner.verbs.last, Self.handOver(5))
        XCTAssertEqual(try Self.json(runner.stdinCalls.last?.text), Self.handOverBody(instruction: ""), "an empty text clears it")

        await center.handTo(.session(6), workbench: "acme-api")
        XCTAssertEqual(center.sheet?.instruction, "")
        await center.confirmShown("")
        XCTAssertEqual(runner.verbs.last, Self.handOver(6))
        XCTAssertEqual(try Self.json(runner.stdinCalls.last?.text), Self.handOverBody())

        typealias Center = WatchmanCenter
        XCTAssertEqual(Center.instructionFlag("x", stored: "", tray: false), "x")
        XCTAssertNil(Center.instructionFlag(" ", stored: "", tray: false))
        XCTAssertEqual(Center.instructionFlag("", stored: "old", tray: false), "")
        XCTAssertNil(Center.instructionFlag("", stored: "old", tray: true))
        XCTAssertEqual(Center.instructionFlag("x", stored: "", tray: true), "x")
        XCTAssertNil(Center.instructionFlag("", stored: nil, tray: false), "an unknown stored text is never cleared")
        XCTAssertEqual(Center.instructionFlag("x", stored: nil, tray: false), "x")
        // Blank as Go trims (#2727): U+200B is text there, so it is sent and
        // never clears a stored instruction; U+3000/NBSP are blanks there.
        XCTAssertEqual(Center.instructionFlag("\u{200B}  ", stored: "old", tray: false), "\u{200B}  ")
        XCTAssertEqual(Center.instructionFlag("\u{200B}", stored: "old", tray: true), "\u{200B}")
        XCTAssertEqual(Center.instructionFlag("\u{3000}\u{A0}", stored: "old", tray: false), "")
        XCTAssertNil(Center.instructionFlag("\u{3000}", stored: "", tray: false))
    }

    /// After a restart the app has seen nothing: the sheets pre-fill from
    /// the database (D7).
    func testPrefillReadsTheDatabaseAfterARestart() async throws {
        let runner = ArmingRunner(status: Self.unarmed)
        runner.reply("check", #"{"ok":true,"first_time":false,"sessions":[]}"#)
        let center = await center(runner)
        XCTAssertNil(center.instructions[.target(4)])
        center.readInstruction = { scope in scope == .target(4) ? "keep the public API" : "" }
        await center.handTo(.target(4), workbench: "acme-api")
        XCTAssertEqual(center.sheet?.instruction, "keep the public API")
        XCTAssertEqual(center.sheet?.stored, "keep the public API")
        // Emptied by the owner: the stored text is cleared, knowingly.
        await center.confirmShown("")
        XCTAssertEqual(runner.verbs.last, ["watchman", "arm", "--target", "4", "--instructions-file", "-", "--json"])
        XCTAssertEqual(runner.stdinCalls.last?.text, "")

        await center.editInstruction(.target(4))
        XCTAssertEqual(center.sheet?.instruction, "keep the public API", "read again, not the cleared memory")
    }

    /// The read fails and the app saw nothing: the field opens empty, and
    /// neither an untouched hand-over nor an empty Save clears the text.
    func testUnreadStoredTextIsNeverCleared() async throws {
        struct Locked: Error {}
        let runner = ArmingRunner(status: Self.unarmed)
        runner.reply("check", Self.learnedCheck)
        let center = await center(runner)
        center.readInstruction = { _ in throw Locked() }
        await center.handTo(.session(5), workbench: "acme-api")
        XCTAssertEqual(center.sheet?.instruction, "")
        XCTAssertNil(center.sheet?.stored)
        await center.confirmShown("")
        XCTAssertEqual(runner.verbs.last, Self.handOver(5))
        XCTAssertEqual(try Self.json(runner.stdinCalls.last?.text), Self.handOverBody(), "no instruction: nothing cleared")

        await center.editInstruction(.target(4))
        XCTAssertNil(center.sheet?.stored)
        await center.confirmShown(" ")
        XCTAssertFalse(runner.verbs.contains { $0.dropFirst().first == "instruct" }, "no empty file sent")
        XCTAssertNotNil(center.sheet, "the sheet stays")
        XCTAssertEqual(center.sheetError, Copy.instructionUnread)

        // A failed read shows what the app saw, but never as known: it may be stale.
        runner.reply("instruct", #"{"ok":true,"scope":"target","ref_id":4,"instructions":"keep the API","error":""}"#)
        await center.confirmShown("keep the API")
        XCTAssertEqual(runner.verbs.last, ["watchman", "instruct", "--target", "4", "--text-file", "-", "--json"])
        await center.editInstruction(.target(4))
        XCTAssertEqual(center.sheet?.instruction, "keep the API")
        XCTAssertNil(center.sheet?.stored)
        let instructs = runner.verbs.filter { $0.dropFirst().first == "instruct" }.count
        await center.confirmShown("")
        XCTAssertEqual(center.sheetError, Copy.instructionUnread, "an emptied cached text is not cleared")
        XCTAssertEqual(runner.verbs.filter { $0.dropFirst().first == "instruct" }.count, instructs)
    }

    /// The cache (a status read) fills the field when the database read
    /// fails, but an emptied field then clears nothing: another writer may
    /// have changed the stored text since.
    func testCachedTextIsNeverClearedOnAFailedRead() async throws {
        struct Locked: Error {}
        let runner = ArmingRunner(status: Self.armedWith(5, instructions: "old text"))
        runner.reply("check", Self.learnedCheck)
        let center = await center(runner)
        center.readInstruction = { _ in throw Locked() }
        await center.handTo(.session(5), workbench: "acme-api")
        XCTAssertEqual(center.sheet?.instruction, "old text")
        XCTAssertNil(center.sheet?.stored)
        await center.confirmShown("")
        XCTAssertEqual(runner.verbs.last, Self.handOver(5))
        XCTAssertEqual(try Self.json(runner.stdinCalls.last?.text), Self.handOverBody(), "no instruction: nothing cleared")
    }

    /// One sheet per open: a second press while the read runs does
    /// nothing; a read that finishes after another sheet opened (or was
    /// opened and cancelled) opens nothing; an open sheet is never replaced.
    func testOneSheetPerOpen() async throws {
        let runner = ArmingRunner(status: Self.unarmed)
        runner.reply("check", #"{"ok":true,"first_time":false,"sessions":[]}"#)
        let center = await center(runner)
        var reads = ReadCounter()
        /// Only the first read of #4 waits on `gate` (once `entered` opens);
        /// every other read answers at once, so a broken guard fails an
        /// assertion instead of hanging on the closed gate.
        func slowTarget(_ entered: AsyncGate, _ gate: AsyncGate) {
            let counter = ReadCounter()
            reads = counter
            center.readInstruction = { scope in
                let first = await counter.add(scope) == 1
                if scope == .target(4), first {
                    entered.release()
                    await gate.wait()
                }
                return "stored"
            }
        }

        // A double tap: one read, one sheet.
        var entered = AsyncGate()
        var gate = AsyncGate()
        slowTarget(entered, gate)
        let first = Task { await center.editInstruction(.target(4)) }
        await entered.wait()
        await center.editInstruction(.target(4))
        let again = await center.handTo(.target(4), workbench: "acme-api")
        XCTAssertFalse(again, "the same scope's sheet is opening")
        gate.release()
        await first.value
        let count = await reads.count(.target(4))
        XCTAssertEqual(count, 1)
        let sheet = try XCTUnwrap(center.sheet)
        XCTAssertEqual(sheet.content.mode, .edit)
        XCTAssertFalse(runner.verbs.contains { $0.contains("--check") })

        // An open sheet is never replaced; the tray only brings it up.
        let tray = await center.handAllRunning()
        XCTAssertTrue(tray)
        XCTAssertEqual(center.sheet?.token, sheet.token)
        center.sheet = nil

        // A slow read for #4 while another sheet opens: that sheet stays.
        entered = AsyncGate()
        gate = AsyncGate()
        slowTarget(entered, gate)
        let slow = Task { await center.editInstruction(.target(4)) }
        await entered.wait()
        await center.editInstruction(.session(5))
        let otherToken = center.sheet?.token
        // The gate opens and the slow task ends before any unwrap: a
        // regression fails an assertion, it never hangs on the closed gate.
        gate.release()
        await slow.value
        let other = try XCTUnwrap(otherToken)
        XCTAssertEqual(center.sheet?.token, other)

        // Cancelled meanwhile: the late read opens nothing.
        center.sheet = nil
        entered = AsyncGate()
        gate = AsyncGate()
        slowTarget(entered, gate)
        let late = Task { await center.editInstruction(.target(4)) }
        await entered.wait()
        await center.editInstruction(.session(5))
        XCTAssertNotNil(center.sheet)
        center.sheet = nil // Cancel
        gate.release()
        await late.value
        XCTAssertNil(center.sheet)

        // A stale open does not block a fresh one: #4's slow read, #5's
        // sheet opened and cancelled, then #4 clicked again reads anew and
        // opens; the old read's late completion changes nothing.
        entered = AsyncGate()
        gate = AsyncGate()
        slowTarget(entered, gate)
        let stale = Task { await center.editInstruction(.target(4)) }
        await entered.wait()
        await center.editInstruction(.session(5))
        center.sheet = nil // Cancel
        await center.editInstruction(.target(4))
        let freshSheet = center.sheet
        let freshReads = await reads.count(.target(4))
        gate.release()
        await stale.value
        let fresh = try XCTUnwrap(freshSheet, "the fresh click opens its sheet")
        XCTAssertEqual(fresh.scope, .target(4))
        XCTAssertEqual(freshReads, 2, "a new read")
        XCTAssertEqual(center.sheet?.token, fresh.token, "the stale completion is ignored")
    }

    /// A read that finishes after another sheet opened leaves the chip's
    /// tooltip alone: only a read whose sheet opens is remembered.
    func testStaleReadLeavesTheTooltip() async throws {
        let runner = ArmingRunner(status: Self.unarmed)
        runner.reply("check", #"{"ok":true,"first_time":false,"sessions":[]}"#)
        let center = await center(runner)
        let entered = AsyncGate()
        let gate = AsyncGate()
        let counter = ReadCounter()
        center.readInstruction = { scope in
            if scope == .target(4), await counter.add(scope) == 1 {
                entered.release()
                await gate.wait()
                return "old text"
            }
            return "new text"
        }
        let stale = Task { await center.editInstruction(.target(4)) }
        await entered.wait()
        await center.editInstruction(.session(5))
        gate.release()
        await stale.value
        XCTAssertEqual(center.sheet?.scope, .session(5))
        XCTAssertNil(center.instructions[.target(4)], "a stale read is not remembered")
        XCTAssertEqual(center.instructions[.session(5)], "new text")

        // The same for a hand-over's read.
        center.sheet = nil
        let entered2 = AsyncGate()
        let gate2 = AsyncGate()
        let counter2 = ReadCounter()
        center.readInstruction = { scope in
            if scope == .target(4), await counter2.add(scope) == 1 {
                entered2.release()
                await gate2.wait()
                return "old text"
            }
            return "new text"
        }
        let staleHand = Task { await center.handTo(.target(4), workbench: "acme-api") }
        await entered2.wait()
        await center.editInstruction(.session(6))
        gate2.release()
        _ = await staleHand.value
        XCTAssertEqual(center.sheet?.scope, .session(6))
        XCTAssertNil(center.instructions[.target(4)], "a stale hand-over read is not remembered")
    }

    /// Save on an empty edit field whose stored text could not be read reads
    /// it again (Retry too): none stored saves the empty text; a stored one
    /// reopens the sheet pre-filled with it and a notice, so it is cleared
    /// only once seen; a read that fails again refuses as before.
    func testUnreadSaveRereadsTheStoredText() async throws {
        struct Locked: Error {}
        let runner = ArmingRunner(status: Self.unarmed)
        let center = await center(runner)
        center.readInstruction = { _ in throw Locked() }
        await center.editInstruction(.target(4), title: "Ship the export")
        XCTAssertNil(center.sheet?.stored)
        await center.confirmShown("")
        XCTAssertEqual(center.sheetError, Copy.instructionUnread, "the read fails again: refused")

        // Retry after the database came back: the stored text shows.
        center.readInstruction = { _ in "keep the public API" }
        let token = try XCTUnwrap(center.sheet?.token)
        await center.confirmShown("")
        XCTAssertFalse(runner.verbs.contains { $0.dropFirst().first == "instruct" }, "nothing saved unseen")
        let reopened = try XCTUnwrap(center.sheet)
        XCTAssertNotEqual(reopened.token, token)
        XCTAssertEqual(reopened.instruction, "keep the public API")
        XCTAssertEqual(reopened.stored, "keep the public API")
        XCTAssertEqual(reopened.content.mode, .edit)
        XCTAssertEqual(reopened.content.notice, Copy.instructionShown)
        XCTAssertNil(center.sheetError)
        XCTAssertEqual(center.instructions[.target(4)], "keep the public API")
        // Now seen: emptied and saved, it clears.
        runner.reply("instruct", #"{"ok":true,"scope":"target","ref_id":4,"instructions":"","error":""}"#)
        await center.confirmShown("")
        XCTAssertEqual(runner.verbs.last, ["watchman", "instruct", "--target", "4", "--text-file", "-", "--json"])
        XCTAssertEqual(runner.stdinCalls.last?.text, "")
        XCTAssertNil(center.sheet)

        // Nothing stored after all: the empty Save goes through.
        center.readInstruction = { _ in throw Locked() }
        await center.editInstruction(.session(5))
        center.readInstruction = { _ in "" }
        runner.reply("instruct", #"{"ok":true,"scope":"session","ref_id":5,"instructions":"","error":""}"#)
        await center.confirmShown("")
        XCTAssertEqual(runner.verbs.last, ["watchman", "instruct", "--session", "5", "--text-file", "-", "--json"])
        XCTAssertNil(center.sheet)
    }

    /// The tray's confirm re-check failing, or finding nothing running,
    /// keeps the sheet and its text with the line.
    func testTrayRecheckFailureKeepsTheSheet() async throws {
        let runner = ArmingRunner(status: Self.unarmed)
        runner.reply("check", #"{"ok":true,"first_time":false,"sessions":[5]}"#)
        let center = await center(runner)
        _ = await center.handAllRunning()
        let token = try XCTUnwrap(center.sheet?.token)
        runner.reply("check", "", exitCode: 1, stderr: "database is locked")
        await center.confirmShown("finish the plan")
        XCTAssertEqual(center.sheet?.token, token)
        XCTAssertEqual(center.sheetError, Copy.saveFailed("database is locked"))

        runner.reply("check", #"{"ok":true,"first_time":false,"sessions":[]}"#)
        await center.confirmShown("finish the plan")
        XCTAssertEqual(center.sheet?.token, token, "the draft stays")
        XCTAssertEqual(center.sheetError, Copy.nothingToHandOver)
        XCTAssertFalse(runner.verbs.contains { !$0.contains("--check") }, "nothing armed")
    }

    /// A confirm while the scope's own arm runs sends nothing and says so.
    func testConfirmDuringARunningArmSaysSo() async throws {
        let runner = ArmingRunner(status: Self.unarmed)
        runner.reply("check", Self.learnedCheck)
        let center = await center(runner)
        await center.handTo(.session(5), workbench: "acme-api")
        let gate = AsyncGate()
        runner.holdNextArm(gate)
        let running = Task { await center.arm(.session(5)) }
        await runner.armEntered.wait()
        await center.confirmShown("x")
        XCTAssertNotNil(center.sheet)
        XCTAssertEqual(center.sheetError, Copy.armInProgress)
        gate.release()
        _ = await running.value
        XCTAssertEqual(runner.stdinCalls.count, 0)
    }

    /// The tray's empty field keeps each session's text (no flag); a text
    /// is set on every confirmed session.
    func testTrayEmptyFieldPassesNoFlag() async throws {
        let runner = ArmingRunner(status: Self.unarmed)
        runner.reply("check", #"{"ok":true,"first_time":false,"sessions":[5,6]}"#)
        let center = await center(runner)
        _ = await center.handAllRunning()
        XCTAssertEqual(center.sheet?.instruction, "", "the tray's field starts empty")
        await center.confirmShown("")
        XCTAssertEqual(runner.verbs.last, ["watchman", "arm", "--all-running", "--only", "5,6", "--json"])
        XCTAssertEqual(runner.stdinCalls.count, 0)

        _ = await center.handAllRunning()
        // Session 6 stopped before the arm: the CLI drops it, and it keeps its own text.
        runner.reply("arm", #"{"ok":true,"sessions":[5],"dropped":[6]}"#)
        await center.confirmShown("finish the plan")
        XCTAssertEqual(runner.verbs.last,
                       ["watchman", "arm", "--all-running", "--only", "5,6", "--instructions-file", "-", "--json"])
        XCTAssertEqual(runner.stdinCalls.map(\.text), ["finish the plan"])
        XCTAssertEqual(center.instructions[.session(5)], "finish the plan")
        XCTAssertNil(center.instructions[.session(6)])
    }

    /// A failed hand-over keeps the sheet (and so its text) with `Could not
    /// save: …`; Retry runs it again.
    func testSaveFailureKeepsTheSheetAndRetryReruns() async throws {
        let runner = ArmingRunner(status: Self.unarmed)
        runner.reply("check", Self.learnedCheck)
        runner.reply("arm", #"{"ok":false,"armed":[],"error":"database is locked"}"#, exitCode: 1)
        let center = await center(runner)
        await center.handTo(.session(5), workbench: "acme-api")
        let token = try XCTUnwrap(center.sheet?.token)
        await center.confirmShown("ship task 3 only")
        XCTAssertEqual(center.sheet?.token, token, "the sheet stays")
        XCTAssertEqual(center.sheetError, Copy.saveFailed("database is locked"))
        XCTAssertEqual(center.sheetError, "Could not save: database is locked")
        XCTAssertNil(center.armNotices[.session(5)], "the line is in the sheet, not under the control")
        XCTAssertFalse(center.confirming)

        // The sheet's Retry confirms again with the text it kept.
        var retried: String?
        let view = WatchmanArmSheet(content: try XCTUnwrap(center.sheet?.content), instruction: "ship task 3 only",
                                    error: center.sheetError, onCancel: {}, onConfirm: { retried = $0 })
        XCTAssertNoThrow(try view.inspect().find(text: "Could not save: database is locked"))
        try view.inspect().find(button: Copy.retry).tap()
        XCTAssertEqual(retried, "ship task 3 only")

        runner.reply("arm", #"{"ok":true,"armed":[],"error":""}"#)
        await center.confirmShown("ship task 3 only")
        XCTAssertNil(center.sheet)
        XCTAssertNil(center.sheetError)
        let sent = Self.handOverBody(instruction: "ship task 3 only")
        XCTAssertEqual(try runner.stdinCalls.map { try Self.json($0.text) }, [sent, sent])
    }

    /// While a confirm runs the sheet's buttons wait and the confirm shows
    /// a spinner; the counter shows past 1800 characters.
    func testSheetBusyAndCounter() throws {
        let content = WatchmanArmSheetContent.edit(subject: "#41 Ship task 3")
        let busy = WatchmanArmSheet(content: content, instruction: "x", busy: true, onCancel: {}, onConfirm: { _ in })
        XCTAssertTrue(try busy.inspect().find(button: Copy.save).isDisabled())
        XCTAssertTrue(try busy.inspect().find(button: Copy.cancel).isDisabled())
        XCTAssertNoThrow(try busy.inspect().find(ViewType.ProgressView.self))
        let idle = WatchmanArmSheet(content: content, instruction: String(repeating: "a", count: 1801),
                                    onCancel: {}, onConfirm: { _ in })
        XCTAssertNoThrow(try idle.inspect().find(text: "1801 / 2000"))
        XCTAssertThrowsError(try idle.inspect().find(ViewType.ProgressView.self))
    }

    /// Instruction… on the armed chip opens the edit sheet pre-filled from
    /// the status; Save runs `watchman instruct`; a target remembers the
    /// stored text for its next sheet.
    func testEditRunsInstruct() async throws {
        let runner = ArmingRunner(status: Self.armedWith(5, instructions: "ship task 3 only"))
        let center = await center(runner)
        await center.editInstruction(.session(5))
        let sheet = try XCTUnwrap(center.sheet)
        XCTAssertEqual(sheet.content.mode, .edit)
        XCTAssertEqual(sheet.content.title, "Instruction for Watchman")
        XCTAssertEqual(sheet.content.confirm, "Save")
        XCTAssertEqual(sheet.content.subject, "Session 5")
        XCTAssertEqual(sheet.instruction, "ship task 3 only")

        runner.reply("instruct", #"{"ok":true,"scope":"session","ref_id":5,"instructions":"ship task 4","error":""}"#)
        runner.setStatus(Self.armedWith(5, instructions: "ship task 4"))
        await center.confirmShown("ship task 4\n")
        XCTAssertNil(center.sheet)
        XCTAssertEqual(runner.verbs.last, ["watchman", "instruct", "--session", "5", "--text-file", "-", "--json"])
        XCTAssertEqual(runner.stdinCalls.last?.text, "ship task 4\n")
        XCTAssertEqual(center.instructions[.session(5)], "ship task 4")

        // A target: no read verb, the reply's text is remembered.
        runner.reply("instruct", #"{"ok":true,"scope":"target","ref_id":4,"instructions":"keep the API","error":""}"#)
        await center.editInstruction(.target(4), title: "Billing plan")
        XCTAssertEqual(center.sheet?.content.subject, "#4 Billing plan")
        XCTAssertEqual(center.sheet?.instruction, "")
        await center.confirmShown("keep the API")
        XCTAssertEqual(runner.verbs.last, ["watchman", "instruct", "--target", "4", "--text-file", "-", "--json"])
        XCTAssertEqual(center.instructions[.target(4)], "keep the API")
        runner.reply("check", #"{"ok":true,"first_time":false,"sessions":[]}"#)
        await center.handTo(.target(4), workbench: "acme-api")
        XCTAssertEqual(center.sheet?.instruction, "keep the API")
        center.sheet = nil

        // A refused save keeps the sheet with its line.
        runner.reply("instruct", #"{"ok":false,"scope":"target","ref_id":4,"instructions":"","error":"there is no target 4"}"#,
                     exitCode: 1)
        await center.editInstruction(.target(4))
        await center.confirmShown("x")
        XCTAssertNotNil(center.sheet)
        XCTAssertEqual(center.sheetError, Copy.saveFailed("there is no target 4"))
        center.sheet = nil
        XCTAssertNil(center.sheetError, "closing the sheet drops its line")
    }

    /// The armed chip's tooltip is the instruction's first line.
    func testInstructionHelpIsTheFirstLine() {
        XCTAssertEqual(Copy.instructionHelp("\n  Ship task 3 only, then finish.\nAsk me first."),
                       "Ship task 3 only, then finish.")
        XCTAssertNil(Copy.instructionHelp(" \n "))
    }

    /// The button passes the token of the sheet it shows: a sheet replaced
    /// before the confirm runs is not confirmed.
    func testConfirmTokenOfAReplacedSheetDoesNothing() async throws {
        let runner = ArmingRunner(status: Self.unarmed)
        runner.reply("check", #"{"ok":true,"first_time":true,"sessions":[5]}"#)
        let center = await center(runner)
        _ = await center.handAllRunning()
        let pressed = try XCTUnwrap(center.sheet).token
        center.sheet = nil                // closed and opened again before the press runs
        _ = await center.handAllRunning()
        XCTAssertNotEqual(center.sheet?.token, pressed)
        let checks = runner.verbs.count
        await center.confirmSheet(token: pressed, instruction: "")
        XCTAssertEqual(runner.verbs.count, checks, "no recheck, no arm")
        XCTAssertNotNil(center.sheet)
    }

    // MARK: - Take back and Undo (spec 2026-12-09-watchman-mode §4)

    /// A center that follows a database with one agent session, armed with
    /// a goal of 1/2. The runner writes the row as the CLI would.
    nonisolated private static let takenAt = "2026-12-09T02:00:00.123456789Z"

    private struct Held {
        let center: WatchmanCenter
        let runner: ArmingRunner
        let pool: DatabasePool
        let time: StepSleep
        let session: Int64
        let target: Int64
    }

    private func held(viaTarget: Bool = false) async throws -> Held {
        let (pool, path) = try TestDatabase.createPool()
        addTeardownBlock { TestDatabase.cleanup(path: path) }
        let (session, target) = try await pool.write { db -> (Int64, Int64) in
            let project = try TestDatabase.insertWorkbench(db, folder: "/tmp/acme")
            let target = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            try TestDatabase.insertWatchmanGoal(db, target: target, verdicts: ["met", "open"])
            let session = try TerminalSessionQueries.create(db, .init(
                projectID: project, kind: .claude, title: "one", folderPath: "/tmp/acme",
                agentSessionID: UUID().uuidString.lowercased())).id
            try TestDatabase.setSessionTarget(db, session: session, target: target)
            try TestDatabase.armWatchman(db, viaTarget ? "target" : "session", viaTarget ? target : session)
            return (session, target)
        }
        let runner = ArmingRunner(status: Self.unarmed)
        runner.onVerb { args in
            try? pool.write { db in
                if args[1] == "disarm" { try Self.disarm(db, session) }
                if args.contains("--undo-take-back") { try TestDatabase.armWatchman(db, "session", session) }
            }
        }
        runner.reply("disarm", #"{"ok":true,"armed":[],"error":"","taken_at":"\#(Self.takenAt)"}"#)
        let time = StepSleep()
        let center = WatchmanCenter(runner: runner) { try await time.sleep($0) }
        center.observeArming(pool: pool)
        await untilObserved { center.armings != nil }
        return Held(center: center, runner: runner, pool: pool, time: time, session: session, target: target)
    }

    nonisolated private static func disarm(_ db: Database, _ session: Int64) throws {
        try db.execute(sql: "DELETE FROM watchman_arming WHERE scope = 'session' AND ref_id = ?", arguments: [session])
    }

    nonisolated private static func disarmTarget(_ db: Database, _ target: Int64) throws {
        try db.execute(sql: "DELETE FROM watchman_arming WHERE scope = 'target' AND ref_id = ?", arguments: [target])
    }

    private func control(_ held: Held) -> WatchmanArmControl {
        WatchmanArmControl(center: held.center, scope: .session(held.session), workbench: "acme", style: .strip)
    }

    func testTakeBackUndoRearms() async throws {
        let h = try await held()
        XCTAssertEqual(h.center.heldSessions, [h.session])
        try await h.center.takeBack(sessionID: h.session)
        XCTAssertEqual(h.center.heldSessions, [])
        XCTAssertEqual(h.center.takeBackToast,
                       WatchmanTakeBackToast(sessionID: h.session, phase: .offered, takenAt: Self.takenAt))
        let bar = WatchmanTakeBackBar(center: h.center)
        XCTAssertNoThrow(try bar.inspect().find(text: "Session is yours"))

        try bar.inspect().find(button: "Undo").tap()
        await untilObserved { h.center.takeBackToast == nil }
        XCTAssertEqual(h.center.heldSessions, [h.session])
        let id = String(h.session)
        XCTAssertEqual(h.runner.verbs, [["watchman", "disarm", "--session", id, "--json"],
                                        ["watchman", "arm", "--undo-take-back", "--taken-at", Self.takenAt,
                                         "--session", id, "--json"]])
        XCTAssertTrue(h.center.armingHere.isEmpty)
    }

    func testUndoRefusalShown() async throws {
        let h = try await held()
        try await h.center.takeBack(sessionID: h.session)
        h.runner.onVerb { _ in }
        h.runner.reply("arm", #"{"ok":false,"armed":[],"error":"Too late to undo"}"#, exitCode: 1)
        do {
            try await h.center.undoTakeBack(sessionID: h.session)
            XCTFail("a refused Undo throws")
        } catch {
            XCTAssertEqual(error.localizedDescription, "Too late to undo")
        }
        XCTAssertEqual(h.center.heldSessions, [], "the session stays the owner's")
        let bar = WatchmanTakeBackBar(center: h.center)
        XCTAssertNoThrow(try bar.inspect().find(text: "Too late to undo"))
        XCTAssertThrowsError(try bar.inspect().find(button: "Undo"))
        await h.time.pass(WatchmanCenter.toastDuration)
        await untilObserved { h.center.takeBackToast == nil }
    }

    /// The Undo's reply is lost but its row is back: it worked.
    func testUndoThatLandedDespiteAnErrorIsDone() async throws {
        let h = try await held()
        try await h.center.takeBack(sessionID: h.session)
        h.runner.reply("arm", "", exitCode: 1, stderr: "killed")
        try await h.center.undoTakeBack(sessionID: h.session)
        XCTAssertEqual(h.center.heldSessions, [h.session])
        XCTAssertNil(h.center.takeBackToast)
    }

    /// Another client handed the session over first: the row is there, but
    /// this Undo was refused, and the bar says so.
    func testUndoRefusedWhileAnotherClientRearmedIsShown() async throws {
        let h = try await held()
        try await h.center.takeBack(sessionID: h.session)
        h.runner.reply("arm", #"{"ok":false,"armed":[],"error":"Already with Watchman"}"#, exitCode: 1)
        do {
            try await h.center.undoTakeBack(sessionID: h.session)
            XCTFail("a refused Undo throws")
        } catch {
            XCTAssertEqual(error.localizedDescription, "Already with Watchman")
        }
        XCTAssertEqual(h.center.heldSessions, [h.session])
        XCTAssertNoThrow(try WatchmanTakeBackBar(center: h.center).inspect().find(text: "Already with Watchman"))
    }

    /// The sessions a check-in had replaced go back with this one, and Undo
    /// hands them over again: the strip names them both times.
    func testTakeBackAndUndoNameTheReplacedSessions() async throws {
        let h = try await held()
        h.runner.reply("disarm", #"{"ok":true,"taken_at":"\#(Self.takenAt)","released":[12,13]}"#)
        try await h.center.takeBack(sessionID: h.session)
        XCTAssertEqual(h.center.armNotice(.session(h.session)), "Released with it: session 12, session 13")
        h.runner.reply("arm", #"{"ok":true,"armed":[],"restored":[12,13]}"#)
        try await h.center.undoTakeBack(sessionID: h.session)
        XCTAssertEqual(h.center.armNotice(.session(h.session)), "Back with Watchman too: session 12, session 13")
    }

    /// Taken back here while the session above still hands it over: it is not
    /// the owner's, so no toast says so.
    func testTakeBackUnderACoveredParentOffersNoToast() async throws {
        let h = try await held()
        let parent = try await h.pool.write { db -> Int64 in
            let project = try XCTUnwrap(try Int64.fetchOne(db, sql: "SELECT project_id FROM targets WHERE id = ?",
                                                           arguments: [h.target]))
            let parent = try TerminalSessionQueries.create(db, .init(
                projectID: project, kind: .claude, title: "main", folderPath: "/tmp/acme",
                agentSessionID: UUID().uuidString.lowercased())).id
            try db.execute(sql: "UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?", arguments: [parent, h.session])
            try TestDatabase.armWatchman(db, "session", parent)
            return parent
        }
        await untilObserved { h.center.armedState(sessionID: h.session).through?.session == parent }
        XCTAssertNoThrow(try control(h).inspect().find(text: Copy.alsoThroughSession(parent)))
        try await h.center.takeBack(sessionID: h.session)
        XCTAssertTrue(h.center.armedState(sessionID: h.session).isArmed)
        XCTAssertNil(h.center.takeBackToast)
        XCTAssertThrowsError(try control(h).inspect().find(button: Copy.takeBack))
    }

    /// Taken back here while another session shows the goal: the button gives way to the line, and the answer stands
    /// beside it until the line goes.
    func testTakeBackUnderAnUmbrellaKeepsItsAnswerBesideTheLine() async throws {
        let h = try await held()
        let umbrella = try await h.pool.write { db -> Int64 in
            let project = try XCTUnwrap(try Int64.fetchOne(db, sql: "SELECT project_id FROM targets WHERE id = ?",
                                                           arguments: [h.target]))
            let task = try TestDatabase.insertWorkbenchTarget(db, projectID: project, parentID: h.target)
            let umbrella = try TerminalSessionQueries.create(db, .init(
                projectID: project, kind: .claude, title: "main", folderPath: "/tmp/acme",
                agentSessionID: UUID().uuidString.lowercased())).id
            try TestDatabase.setSessionTarget(db, session: umbrella, target: h.target)
            try TestDatabase.setSessionTarget(db, session: h.session, target: task)
            try TestDatabase.armWatchman(db, "target", h.target)
            try TestDatabase.armWatchman(db, "session", umbrella)
            return umbrella
        }
        await untilObserved { h.center.armedState(sessionID: h.session).umbrella == umbrella }
        func strip() -> WatchmanArmControl {
            WatchmanArmControl(center: h.center, scope: .session(h.session), workbench: "acme", style: .strip,
                               umbrella: WatchmanUmbrellaLine(words: "With Watchman · “main”") {})
        }
        XCTAssertNoThrow(try strip().inspect().find(button: Copy.takeBack))
        h.runner.reply("disarm", #"{"ok":true,"taken_at":"\#(Self.takenAt)","released":[12]}"#)
        try await h.center.takeBack(sessionID: h.session)
        XCTAssertEqual(h.center.armedState(sessionID: h.session).umbrella, umbrella)
        XCTAssertThrowsError(try strip().inspect().find(button: Copy.takeBack))
        XCTAssertNoThrow(try strip().inspect().find(WithWatchmanLink.self))
        XCTAssertNoThrow(try strip().inspect().find(text: "Released with it: session 12"))

        try await h.pool.write { try Self.disarmTarget($0, h.target) }
        await untilObserved { !h.center.armedState(sessionID: h.session).isArmed }
        XCTAssertNil(h.center.armNotice(.session(h.session)), "no old answer beside the button")
    }

    /// Undo armed the session again but its guard may be missing: the strip
    /// says what the reply warns of, as after any hand-over.
    func testUndoShowsTheRepliesWarnings() async throws {
        let h = try await held()
        try await h.center.takeBack(sessionID: h.session)
        let json = #"{"ok":true,"armed":[],"hooks_warning":"hooks are not installed","sidecar_error":"disk full"}"#
        h.runner.reply("arm", json)
        try await h.center.undoTakeBack(sessionID: h.session)
        XCTAssertNil(h.center.takeBackToast)
        let reply = try JSONDecoder().decode(WatchmanArmReply.self, from: Data(json.utf8))
        let notice = try XCTUnwrap(Copy.armedNotice(reply))
        XCTAssertTrue(notice.contains("hooks are not installed") && notice.contains(Copy.sidecarNote), notice)
        XCTAssertNoThrow(try control(h).inspect().find(text: notice))
    }

    /// The Take back's reply is lost (the CLI was killed) but the row is
    /// gone: it worked, but nothing names the Take back an Undo would put
    /// back, so none is offered (the last one can be another client's).
    func testTakeBackWithoutTakenAtOffersNoUndo() async throws {
        let h = try await held()
        h.runner.reply("disarm", "", exitCode: -1)
        try await h.center.takeBack(sessionID: h.session)
        XCTAssertEqual(h.center.heldSessions, [])
        XCTAssertEqual(h.center.takeBackToast, WatchmanTakeBackToast(sessionID: h.session, phase: .offered))
        XCTAssertNil(h.center.armNotices[.session(h.session)])
        let bar = WatchmanTakeBackBar(center: h.center)
        XCTAssertNoThrow(try bar.inspect().find(text: "Session is yours"))
        XCTAssertThrowsError(try bar.inspect().find(button: "Undo"))
        let calls = h.runner.verbs.count
        try await h.center.undoTakeBack(sessionID: h.session)
        XCTAssertEqual(h.runner.verbs.count, calls)
    }

    /// A finished session whose merge Watchman still has: its own row stays,
    /// so Take back does; its terminal and Workchat are not replaced, and no
    /// Undo is offered (Go refuses it for a finished session).
    func testFinishedSessionKeepsTakeBackAndItsPanes() async throws {
        let h = try await held()
        try await h.pool.write {
            try $0.execute(sql: "UPDATE terminal_sessions SET finished_at = '2026-12-09T03:00:00Z' WHERE id = ?",
                           arguments: [h.session])
        }
        await untilObserved { h.center.heldSessions?.isEmpty == true }
        XCTAssertTrue(h.center.armedState(sessionID: h.session).isArmed)
        XCTAssertNoThrow(try control(h).inspect().find(button: Copy.takeBack))
        try await h.center.takeBack(sessionID: h.session)
        XCTAssertFalse(h.center.armedState(sessionID: h.session).isArmed)
        XCTAssertNil(h.center.takeBackToast)
    }

    /// `held()`, its target armed too, and the session finished.
    private func finishedUnderArmedTarget() async throws -> Held {
        let h = try await held()
        try await h.pool.write { db in
            try TestDatabase.armWatchman(db, "target", h.target)
            try db.execute(sql: "UPDATE terminal_sessions SET finished_at = '2026-12-09T03:00:00Z' WHERE id = ?",
                           arguments: [h.session])
        }
        await untilObserved {
            let state = h.center.armedState(sessionID: h.session)
            return state.isFinished && state.targets == [h.target]
        }
        return h
    }

    /// The armed target still lets Watchman merge for a finished session:
    /// the menu says so before Take back and a notice after it, when the
    /// session itself shows no mark any more.
    func testFinishedSessionUnderAnArmedTargetNamesItBeforeAndAfterTakeBack() async throws {
        let h = try await finishedUnderArmedTarget()
        XCTAssertEqual(h.center.heldSessions, [], "it keeps its terminal")
        XCTAssertNoThrow(try control(h).inspect().find(text: "Also handed over through #\(h.target): take it back on its panel too"))

        try await h.center.takeBack(sessionID: h.session)
        XCTAssertFalse(h.center.armedState(sessionID: h.session).isArmed)
        XCTAssertNil(h.center.takeBackToast, "no Undo for a finished session")
        let notice = "#\(h.target) is still handed over: take it back on its panel too, or Watchman keeps working on it"
        XCTAssertEqual(h.center.armNotice(.session(h.session)), notice)
        XCTAssertNoThrow(try control(h).inspect().find(text: notice))
    }

    /// The same when the reply is lost, or another client took the session
    /// back first: the row is gone and the target still covers it.
    func testFinishedSessionNamesItsTargetWhateverTheReply() async throws {
        let replies = ["", #"{"ok":false,"error":"the session was not handed to Watchman"}"#]
        for reply in replies {
            let h = try await finishedUnderArmedTarget()
            h.runner.reply("disarm", reply, exitCode: 1)
            try await h.center.takeBack(sessionID: h.session)
            XCTAssertEqual(h.center.armNotice(.session(h.session)), Copy.targetsStillArmed([h.target]), reply)
            XCTAssertNil(h.center.takeBackToast, reply)
        }
    }

    /// A parent and its child are both armed: each lets Watchman merge by
    /// itself. The menu and the notice name both; the notice follows the
    /// arming until neither is left, and the command's own line stays.
    func testTheNoticeAfterTakeBackFollowsTheTargetsStillArmed() async throws {
        let h = try await finishedUnderArmedTarget()
        let scope = WatchmanArmScope.session(h.session)
        let parent = try await h.pool.write { db -> Int64 in
            let project = try XCTUnwrap(try Int64.fetchOne(db, sql: "SELECT project_id FROM targets WHERE id = ?",
                                                           arguments: [h.target]))
            let parent = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            try db.execute(sql: "UPDATE targets SET parent_id = ? WHERE id = ?", arguments: [parent, h.target])
            try TestDatabase.armWatchman(db, "target", parent, at: "2026-12-09T04:00:00Z")
            return parent
        }
        await untilObserved { h.center.armedState(sessionID: h.session).targets == [h.target, parent] }
        XCTAssertNoThrow(try control(h).inspect().find(text: Copy.alsoThroughTargets([h.target, parent])))

        h.runner.reply("disarm", #"{"ok":true,"sidecar_error":"disk full","taken_at":"\#(Self.takenAt)"}"#)
        try await h.center.takeBack(sessionID: h.session)
        let both = "\(Copy.targetsStillArmed([h.target, parent]))\n\(Copy.takeBackSidecarNote)"
        XCTAssertEqual(h.center.armNotice(scope), both)
        XCTAssertNoThrow(try control(h).inspect().find(text: both))

        try await h.pool.write { try Self.disarmTarget($0, h.target) }
        let one = "\(Copy.targetsStillArmed([parent]))\n\(Copy.takeBackSidecarNote)"
        await untilObserved { h.center.armNotice(scope) == one }
        try await h.pool.write { try Self.disarmTarget($0, parent) }
        await untilObserved { h.center.armNotice(scope) == Copy.takeBackSidecarNote }
    }

    /// The target was taken back while the session's Take back ran: the
    /// notice does not name it.
    func testATargetTakenBackMeanwhileIsNotNamed() async throws {
        let h = try await finishedUnderArmedTarget()
        let (pool, session, target) = (h.pool, h.session, h.target)
        h.runner.onVerb { _ in
            try? pool.write { db in
                try Self.disarm(db, session)
                try Self.disarmTarget(db, target)
            }
        }
        try await h.center.takeBack(sessionID: h.session)
        XCTAssertNil(h.center.armNotice(.session(h.session)))
    }

    /// The session finished while its Take back ran: its armed target keeps
    /// the merge, so the notice names it and nothing says it is the owner's.
    func testASessionFinishedDuringTakeBackNamesItsTarget() async throws {
        let h = try await held()
        try await h.pool.write { try TestDatabase.armWatchman($0, "target", h.target) }
        await untilObserved { h.center.armedState(sessionID: h.session).targets == [h.target] }
        let (pool, session) = (h.pool, h.session)
        h.runner.onVerb { _ in
            try? pool.write { db in
                try Self.disarm(db, session)
                try db.execute(sql: "UPDATE terminal_sessions SET finished_at = '2026-12-09T03:00:00Z' WHERE id = ?",
                               arguments: [session])
            }
        }
        try await h.center.takeBack(sessionID: h.session)
        XCTAssertEqual(h.center.armNotice(.session(h.session)), Copy.targetsStillArmed([h.target]))
        XCTAssertNil(h.center.takeBackToast)
    }

    /// Take back failed with the row still there: only the failure shows.
    func testFailedTakeBackOfAFinishedSessionSaysOnlyWhy() async throws {
        let h = try await finishedUnderArmedTarget()
        h.runner.onVerb { _ in }
        h.runner.reply("disarm", "", exitCode: 1, stderr: "error: opening database: locked")
        do {
            try await h.center.takeBack(sessionID: h.session)
            XCTFail("a failed Take back throws")
        } catch {
            XCTAssertEqual(h.center.armNotice(.session(h.session)), error.localizedDescription)
        }
        XCTAssertEqual(h.center.armedState(sessionID: h.session).targets, [h.target])
    }

    /// The button counts the goal's tasks, not its criteria; both forms of the mockup's texts are whole.
    func testTheButtonCountsTasks() {
        let now = Date(timeIntervalSince1970: 1_796_000_000)
        let since = now.addingTimeInterval(-10 * 3600)
        XCTAssertEqual(Copy.stripGoal(.init(met: 1, total: 3, merged: 7, tasks: 10), since: since, now: now), "Watchman · 7/10 tasks · 10 h")
        XCTAssertEqual(Copy.stripGoal(.init(met: 1, total: 3), since: since, now: now), "Watchman · 10 h", "no tasks yet")
        XCTAssertEqual(Copy.stripGoal(.init(met: 1, total: 3), since: nil, now: now), "Watchman · on")
        XCTAssertEqual(
            Copy.stripGoal(.init(met: 3, total: 3, merged: 10, tasks: 10, isReached: true), since: since, now: now),
            "Watchman · goal reached")
        XCTAssertEqual(
            Copy.stripGoal(.init(met: 3, total: 3, merged: 10, tasks: 10), since: since, now: now),
            "Watchman · 10/10 tasks · 10 h", "every criterion met is not yet the reached goal")
        XCTAssertEqual(WatchmanArmControl.armedTone("Watchman · goal reached"), Tone.status("green"))
        XCTAssertEqual(WatchmanArmControl.armedTone("Watchman · 10/10 tasks · 10 h"), Tone.status("purple"))
    }

    /// The longest text of each state fits its button, measured with the
    /// button's font: full in a whole pane, without "Watchman · " in a split.
    func testTheLongestLabelOfEachStateFitsTheArmedButton() throws {
        let now = Date(timeIntervalSince1970: 1_796_000_000)
        let ages: [Int] = (0..<60).map { $0 * 60 } + (1..<48).map { $0 * 3600 } + (2..<100).map { $0 * 86_400 }
        var goals: [String] = []
        for merged in [0, 7, 88, 188] {
            for tasks in [10, 88, 188] where merged <= tasks {
                for age in ages {
                    goals.append(Copy.stripGoal(
                        .init(met: 0, total: 3, merged: merged, tasks: tasks), since: now.addingTimeInterval(-Double(age)), now: now))
                }
            }
        }
        let states: [String: [String]] = [
            // A long count leaves its time to the tooltip; the mockup's own text stays whole.
            "goal": goals.map(WatchmanArmControl.withoutTime),
            "goal with its time": ["Watchman · 7/10 tasks · 10 h", "Watchman · goal reached"],
            "learning": (0..<100).map { Copy.stripLearning(percent: $0) },
            "since": (0..<1440).map { Copy.stripArmed(since: now.addingTimeInterval(Double($0) * 60)) }
        ]
        func textWidth(_ text: String) -> CGFloat {
            NSAttributedString(string: text, attributes: [.font: NSFont.systemFont(ofSize: 13, weight: .semibold)]).size().width
        }
        for (state, texts) in states {
            let longest = try XCTUnwrap(texts.max { textWidth($0) < textWidth($1) })
            for (isCompact, room) in [(false, StripButton.doubleWidth), (true, StripButton.iconDoubleWidth)] {
                let label = WatchmanArmControl.armedLabel(longest, isCompact: isCompact) { Image(systemName: WatchmanStyle.icon) }
                    .font(KitStripButtonStyle.font(tinted: true))
                    .lineLimit(1)
                    .fixedSize()
                let width = NSHostingController(rootView: label).sizeThatFits(in: CGSize(width: 4000, height: 100)).width
                XCTAssertLessThanOrEqual(width + 2 * KitStripButtonStyle.padding, room, "\(state), compact \(isCompact): \(longest)")
            }
        }
    }

    /// A label is laid out in its button's room, also one with no time to leave out: its two forms are then equal.
    /// A long count leaves its time, a short one keeps it.
    func testTheArmedLabelIsLaidOutInItsButton() {
        func width(_ text: String) -> CGFloat {
            let label = WatchmanArmControl.armedLabel(text, isCompact: false) { Image(systemName: WatchmanStyle.icon) }
                .font(KitStripButtonStyle.font(tinted: true))
                .lineLimit(1)
            let host = NSHostingView(rootView: label.frame(width: StripButton.doubleWidth - 2 * KitStripButtonStyle.padding))
            host.frame.size = CGSize(width: StripButton.doubleWidth, height: 40)
            host.layoutSubtreeIfNeeded()
            return NSHostingController(rootView: label)
                .sizeThatFits(in: CGSize(width: StripButton.doubleWidth - 2 * KitStripButtonStyle.padding, height: 40)).width
        }
        for text in ["Watchman · since 01:40", "Watchman · 10 h", "Watchman · goal reached", "Watchman · 7/10 tasks · 10 h"] {
            XCTAssertGreaterThan(width(text), 0, text)
        }
        XCTAssertEqual(width("Watchman · 88/188 tasks · 59 min"), width("Watchman · 88/188 tasks"))
        XCTAssertGreaterThan(width("Watchman · 7/10 tasks · 10 h"), width("Watchman · 7/10 tasks"))
    }

    /// The target handed over, with the session on it and two of its sub-sessions on a task: one shows the view.
    private func heldWithSubSessions() async throws -> (held: Held, subs: [Int64]) {
        let h = try await held(viaTarget: true)
        let subs = try await h.pool.write { db -> [Int64] in
            let project = try XCTUnwrap(try Int64.fetchOne(db, sql: "SELECT project_id FROM targets WHERE id = ?",
                                                           arguments: [h.target]))
            let task = try TestDatabase.insertWorkbenchTarget(db, projectID: project, parentID: h.target)
            return try (0..<2).map { _ in
                let sub = try TerminalSessionQueries.create(db, .init(
                    projectID: project, kind: .claude, title: "sub", folderPath: "/tmp/acme",
                    agentSessionID: UUID().uuidString.lowercased())).id
                try TestDatabase.setSessionTarget(db, session: sub, target: task)
                try db.execute(sql: "UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?", arguments: [h.session, sub])
                return sub
            }
        }
        await untilObserved { (subs + [h.session]).allSatisfy { h.center.armedState(sessionID: $0).goal != nil } }
        return (h, subs)
    }

    /// One goal, one Watchman view: the others keep their own modes and are still Watchman's.
    func testSubSessionIsCoveredButShowsItsOwnModes() async throws {
        let (h, subs) = try await heldWithSubSessions()
        XCTAssertEqual(h.center.heldSessions, [h.session])
        XCTAssertNotNil(h.center.heldState(sessionID: h.session))
        for sub in subs {
            let state = h.center.armedState(sessionID: sub)
            XCTAssertTrue(state.isArmed)
            XCTAssertEqual(state.umbrella, h.session)
            XCTAssertEqual(state.goalTarget, h.target)
            XCTAssertNil(h.center.heldState(sessionID: sub))
        }
    }

    /// The umbrella finishes: the next session of the goal takes the view (D7).
    func testHeldMovesToTheNextSessionWhenTheUmbrellaFinishes() async throws {
        let (h, subs) = try await heldWithSubSessions()
        try await h.pool.write {
            try $0.execute(sql: "UPDATE terminal_sessions SET finished_at = '2026-12-09T03:00:00Z' WHERE id = ?",
                           arguments: [h.session])
        }
        await untilObserved { h.center.heldSessions == [subs[0]] }
        XCTAssertFalse(h.center.armedState(sessionID: h.session).isArmed)
        XCTAssertNil(h.center.armedState(sessionID: subs[0]).umbrella)
        XCTAssertEqual(h.center.armedState(sessionID: subs[1]).umbrella, subs[0])
    }

    /// The owner is typing when the view moves to that session: the line in its terminal, the Workchat's draft and the
    /// one in the goal's own chat all stay, and the view says a line waits in the terminal.
    func testDraftsSurviveTheMoveOfTheView() async throws {
        let (h, subs) = try await heldWithSubSessions()
        let sub = subs[0]
        let folder = FileManager.default.temporaryDirectory.appendingPathComponent("wt-move-\(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        addTeardownBlock { try? FileManager.default.removeItem(at: folder) }
        let (project, session) = try await h.pool.write { db -> (Int64, TerminalSession) in
            try db.execute(sql: "UPDATE terminal_sessions SET folder_path = ? WHERE id = ?", arguments: [folder.path, sub])
            let session = try XCTUnwrap(try TerminalSessionQueries.fetch(db, id: sub))
            return (try XCTUnwrap(session.projectID), session)
        }
        let suite = "WatchmanArmingTests-\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        addTeardownBlock { UserDefaults().removePersistentDomain(forName: suite) }
        let process = FakeTerminalSession()
        let terminals = TerminalCenter(
            makeProcess: { process },
            signaller: ProcessGroupSignaller(signal: { _, _ in }, isAlive: { _ in false }, sleep: { _ in })
        )
        terminals.start(session, fresh: true)
        let delivery = SessionLineDelivery(terminalCenter: terminals)
        let control = SessionControl(dbPool: h.pool, terminalCenter: terminals, lineDelivery: delivery) { _ in nil }
        let vm = WorkbenchesViewModel(dbPool: h.pool, cli: nil, defaults: defaults, terminalCenter: terminals,
                                      lineDelivery: delivery, sessionControl: control)
        vm.watchman = h.center
        await vm.loadSessions(projectID: project)
        let pool = h.pool
        let engines = EmbeddedChatCenter { makeSurfaceEngine($0, dbPool: pool, ai: ScriptedAIService(), gate: $1) }
        let chats = WatchmanChats(find: { _ in 1 }, make: { target, conversation in
            WatchmanChat(targetID: target, conversationID: conversation, dbPool: pool, center: engines, writes: .fake(pool),
                         decide: { _, _ in nil }, lockHeld: { _ in false })
        })
        var layout = WorkspaceLayout.default
        layout.show(.session(h.session))
        layout.split(with: .sessionChat(sub))
        vm.setLayout(layout, projectID: project)
        XCTAssertEqual(vm.layout(projectID: project).slots, [.sessionWatchman(h.session), .sessionChat(sub)])
        try XCTUnwrap(vm.workchat(sessionID: sub)).typedDraft = "Keep the old name"
        terminals.pasteHints.insert(sub)
        let inputs = process.inputs
        try await chats.chat(target: h.target).engine.typedDraft = "How far is it?"

        try await h.pool.write { try TestDatabase.armWatchman($0, "session", sub) }
        await untilObserved { h.center.heldSessions == [sub] }

        XCTAssertEqual(vm.layout(projectID: project).slots, [.sessionWatchman(sub)])
        let view = SessionWatchmanView(vm: vm, projectID: project, sessionID: sub)
        let line = OwnerAsksViewModel.sentNote(into: session.kind.agent)
        XCTAssertNoThrow(try view.inspect().find(text: Copy.takeBackFirst(h.center.armedState(sessionID: sub), note: line)))
        XCTAssertEqual(terminals.states[sub], .running)
        XCTAssertEqual(process.inputs, inputs, "nothing is typed over the line")
        XCTAssertEqual(vm.workchat(sessionID: sub)?.draft, "Keep the old name")
        let reopened = try await chats.chat(target: h.target).engine.draft
        XCTAssertEqual(reopened, "How far is it?", "the goal's chat is the same one")
    }

    func testTargetArmedSessionHasNoTakeBack() async throws {
        let h = try await held(viaTarget: true)
        XCTAssertEqual(h.center.heldSessions, [h.session], "it shows its Watchman view")
        let sut = control(h)
        XCTAssertNoThrow(try sut.inspect().find(button: "Journal"))
        XCTAssertThrowsError(try sut.inspect().find(button: Copy.takeBack))
        // Its own row too: Take back drops the row, the target keeps the
        // session, and nothing says it is the owner's.
        try await h.pool.write { try TestDatabase.armWatchman($0, "session", h.session) }
        await untilObserved { h.center.armedState(sessionID: h.session).ownRow }
        XCTAssertNoThrow(try control(h).inspect().find(button: Copy.takeBack))
        try await h.center.takeBack(sessionID: h.session)
        XCTAssertEqual(h.center.heldSessions, [h.session])
        XCTAssertNil(h.center.takeBackToast)
    }

    /// The CLI fails: the pane stays Watchman's and the strip says why.
    func testTakeBackFailureKeepsThePaneAndShowsTheError() async throws {
        let h = try await held()
        h.runner.onVerb { _ in }
        h.runner.reply("disarm", "", exitCode: 1, stderr: "error: opening database: locked")
        do {
            try await h.center.takeBack(sessionID: h.session)
            XCTFail("a failed Take back throws")
        } catch {
            XCTAssertNoThrow(try control(h).inspect().find(text: error.localizedDescription))
        }
        XCTAssertEqual(h.center.heldSessions, [h.session])
        XCTAssertNil(h.center.takeBackToast)
        XCTAssertTrue(h.center.armingHere.isEmpty)
        XCTAssertNoThrow(try control(h).inspect().find(button: Copy.takeBack))
    }

    /// The phone or the daemon deleted the row first: this Take back's
    /// refusal is no error, and there is nothing of ours to undo.
    func testTakeBackLostToAnotherWriterIsQuiet() async throws {
        let h = try await held()
        h.runner.reply("disarm", #"{"ok":false,"error":"session \#(h.session) was not handed to Watchman"}"#, exitCode: 1)
        try await h.center.takeBack(sessionID: h.session)
        XCTAssertEqual(h.center.heldSessions, [])
        XCTAssertNil(h.center.takeBackToast)
        XCTAssertNil(h.center.armNotices[.session(h.session)])
    }

    /// The bar goes after its 8 seconds. After a restart it is not back:
    /// the session is the owner's, with no Undo.
    func testTakeBackBarGoesAfterEightSecondsAndWithARestart() async throws {
        XCTAssertEqual(WatchmanCenter.toastDuration, .seconds(8))
        let h = try await held()
        try await h.center.takeBack(sessionID: h.session)
        let restarted = WatchmanCenter(runner: h.runner) { try await h.time.sleep($0) }
        restarted.observeArming(pool: h.pool)
        await untilObserved { restarted.armings != nil }
        XCTAssertEqual(restarted.heldSessions, [])
        XCTAssertNil(restarted.takeBackToast)

        XCTAssertNotNil(h.center.takeBackToast)
        await h.time.pass(WatchmanCenter.toastDuration)
        await untilObserved { h.center.takeBackToast == nil }
        XCTAssertEqual(h.center.heldSessions, [])
    }

    /// Armed, then reached: the tower stamps the goal and drops the arming rows in one transaction, so the button's
    /// text comes from the goal. A press does what it does for any session nobody holds: the hand-over.
    func testTheButtonReadsGoalReachedAfterTheArmingIsGone() async throws {
        let h = try await held()
        XCTAssertThrowsError(try control(h).inspect().find(button: Copy.stripReachedShort))
        try await h.pool.write { db in
            try TestDatabase.insertHandOverLine(db, session: h.session, goal: h.target)
            try db.execute(sql: "UPDATE watchman_goals SET reached_at = '2026-12-10T16:05:00Z' WHERE target_id = ?", arguments: [h.target])
            try db.execute(sql: "DELETE FROM watchman_arming")
        }
        await untilObserved { h.center.heldSessions?.isEmpty == true }
        XCTAssertFalse(h.center.armedState(sessionID: h.session).isArmed)

        h.center.readGoalSnapshot = { scope, _ in
            WatchmanGoalSnapshot(scope: scope, sessionTarget: 9, goal: "Ship it", criteria: ["Tests pass"], revision: 3)
        }
        h.runner.reply("check", "", exitCode: 1, stderr: "error: opening database: locked")
        let button = try control(h).inspect().find(button: Copy.stripReachedShort)
        XCTAssertEqual(try button.accessibilityLabel().string(), "Watchman · goal reached")
        XCTAssertTrue(try button.help().string().hasPrefix("Watchman · goal reached\n"))
        try button.tap()
        await untilObserved { h.center.armNotices[.session(h.session)] != nil }
        XCTAssertEqual(h.center.armNotices[.session(h.session)], Copy.armFailed("error: opening database: locked"))

        // The goal is open again (the owner edited it): the plain hand-over button.
        try await h.pool.write { try $0.execute(sql: "UPDATE watchman_goals SET reached_at = NULL") }
        await h.time.pass(WatchmanCenter.armingInterval)
        await untilObserved { h.center.reachedSessions.isEmpty }
        XCTAssertNoThrow(try control(h).inspect().find(button: Copy.handTo))
    }

    /// Two sessions under one reached goal, one of them never handed over: only the other's button says it. The answer
    /// comes from the database, so a restarted app gives the same.
    func testGoalReachedOnlyOnASessionWatchmanHad() async throws {
        let (pool, path) = try TestDatabase.createPool()
        addTeardownBlock { TestDatabase.cleanup(path: path) }
        let (had, never) = try await pool.write { db -> (Int64, Int64) in
            let project = try TestDatabase.insertWorkbench(db, folder: "/tmp/acme")
            let target = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            try TestDatabase.insertWatchmanGoal(db, target: target, verdicts: ["met"])
            let sessions = try (0..<2).map { _ in
                let id = try TerminalSessionQueries.create(db, .init(
                    projectID: project, kind: .claude, title: "one", folderPath: "/tmp/acme",
                    agentSessionID: UUID().uuidString.lowercased())).id
                try TestDatabase.setSessionTarget(db, session: id, target: target)
                return id
            }
            try TestDatabase.insertHandOverLine(db, session: sessions[0], goal: target)
            try db.execute(sql: "UPDATE watchman_goals SET reached_at = '2026-12-10T16:05:00Z'")
            return (sessions[0], sessions[1])
        }
        for launch in ["first", "restarted"] {
            let time = StepSleep()
            let center = WatchmanCenter(runner: ArmingRunner(status: Self.unarmed)) { try await time.sleep($0) }
            center.observeArming(pool: pool)
            await untilObserved { center.armings != nil }
            let texts = try [had, never].map { id in
                try WatchmanArmControl(center: center, scope: .session(id), workbench: "acme", style: .strip)
                    .inspect().findAll(ViewType.Button.self).map { try $0.accessibilityLabel().string() }
            }
            XCTAssertEqual(texts, [["Watchman · goal reached"], ["Watchman"]], launch)
            XCTAssertEqual(center.reachedSessions, [had, never], "the panes keep the wider set")
        }
    }

    /// `◈ Goal reached ⌄` whole in one place, in a split's strip its icon.
    func testTheReachedLabelFitsOnePlace() {
        for (isCompact, room) in [(false, StripButton.width), (true, StripButton.iconWidth)] {
            let label = WatchmanArmControl.reachedLabel(isCompact: isCompact) { Image(systemName: WatchmanStyle.icon) }
                .font(KitStripButtonStyle.font(tinted: true))
                .lineLimit(1)
                .fixedSize()
            let width = NSHostingController(rootView: label).sizeThatFits(in: CGSize(width: 4000, height: 100)).width
            XCTAssertLessThanOrEqual(width + 2 * KitStripButtonStyle.padding, room, "compact \(isCompact)")
        }
    }
}

/// How many instruction reads a test's reader served.
private actor ReadCounter {
    private var counts: [WatchmanArmScope: Int] = [:]

    /// Counts a read of `scope`; its number among `scope`'s reads.
    func add(_ scope: WatchmanArmScope) -> Int {
        counts[scope, default: 0] += 1
        return counts[scope] ?? 0
    }

    func count(_ scope: WatchmanArmScope) -> Int { counts[scope] ?? 0 }
}

extension WatchmanCenter {
    /// Hand over (or Save) on the sheet on screen now, with `instruction`
    /// in its field.
    func confirmShown(_ instruction: String = "") async {
        guard let token = sheet?.token else { return }
        await confirmSheet(token: token, instruction: instruction)
    }
}
