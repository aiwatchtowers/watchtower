import XCTest
import AppKit
import GRDB
import SwiftUI
import ViewInspector
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// Records what the Analytics pane's links asked for.
@MainActor
private final class AnalyticsActionLog {
    var turnOns = 0
    var sessions: [String] = []
    var targets: [Int64] = []
    var files: [String] = []
    var askOpens = 0
    var tunes = 0
    var tuneOn = false
    var retries = 0
    var histories = 0
    var asksWaiting = true

    var actions: AgentAnalyticsActions {
        AgentAnalyticsActions(
            turnOn: { self.turnOns += 1 },
            openSession: { self.sessions.append($0) },
            openTarget: { self.targets.append($0) },
            openFile: { self.files.append($0) },
            openAsks: { self.askOpens += 1 },
            tune: { self.tunes += 1 },
            tuneOn: tuneOn,
            retry: { self.retries += 1 },
            openHistory: { self.histories += 1 },
            asksWaiting: asksWaiting
        )
    }
}

/// An older CLI: refuses `--agent` with cobra's usage error.
private final class RefusingAgentRunner: CLIRunnerProtocol, @unchecked Sendable {
    func run(args: [String]) async throws -> Data {
        throw CLIRunnerError.nonZeroExit(code: 1, stderr: "Error: unknown flag: --agent")
    }

    func run(args: [String], timeout: TimeInterval) async throws -> Data { try await run(args: args) }
    func run(args: [String], stdin: Data) async throws -> Data { try await run(args: args) }
}

/// Answers the coach's reads from the fixtures.
private final class CoachFixtureRunner: CLIRunnerProtocol, @unchecked Sendable {
    func run(args: [String]) async throws -> Data {
        switch args.dropFirst().first {
        case "status": return AgentAnalyticsPaneViewTests.coachFixture("coach-status")
        case "proposals": return AgentAnalyticsPaneViewTests.coachFixture("coach-proposals")
        default: return Data(#"{"ok":true}"#.utf8)
        }
    }

    func run(args: [String], timeout: TimeInterval) async throws -> Data { try await run(args: args) }
    func run(args: [String], stdin: Data) async throws -> Data { try await run(args: args) }
}

/// The Analytics pane (#298): what each state shows and where its links
/// go. View inspection over the decoded fixtures, plus the view model's
/// navigation and a light/dark render of the category colours.
@MainActor
final class AgentAnalyticsPaneViewTests: XCTestCase {
    func testCappedHintsSlicing() throws {
        let json = #"{"id":"H1","finding":"t","estimate_ms":0,"estimate_usd":0,"evidence":[]}"#
        let hint = try JSONDecoder().decode(AgentHint.self, from: Data(json.utf8))
        let hints = Array(repeating: hint, count: 8)
        XCTAssertEqual(AgentAnalyticsCappedHints.visible(hints, expanded: false).count, 5)
        XCTAssertEqual(AgentAnalyticsCappedHints.visible(hints, expanded: true).count, 8)
        XCTAssertEqual(AgentAnalyticsCappedHints.visible(Array(hints.prefix(3)), expanded: false).count, 3)
    }

    private typealias OverviewSnapshot = SessionReportCenter.Snapshot<AgentReportOverview>
    private typealias DetailSnapshot = SessionReportCenter.Snapshot<AgentSessionDetail>

    /// A session with nothing imported is an empty state, not a page of zeros.
    func testSessionWithNoImportedDataShowsTheEmptyState() throws {
        let json = Self.fixture("agent-report-session-nodata")
        let detail = try JSONDecoder().decode(AgentSessionDetail.self, from: json)
        let view = AgentSessionAnalyticsView(snapshot: DetailSnapshot(value: detail), onBack: {},
                                             actions: AnalyticsActionLog().actions)
        let shown = try texts(view)
        XCTAssertTrue(shown.contains("No imported data"), "\(shown)")
        XCTAssertFalse(shown.contains("Where the time went"), "\(shown)")
        XCTAssertFalse(shown.contains("Subagents"), "\(shown)")
        XCTAssertFalse(shown.contains { $0.contains("$0") }, "\(shown)")
    }

    /// A failed reload after a no-data answer is shown beside the empty state.
    func testEmptyStateShowsAFailedReload() throws {
        let detail = try JSONDecoder().decode(AgentSessionDetail.self, from: Self.fixture("agent-report-session-nodata"))
        let view = AgentSessionAnalyticsView(snapshot: DetailSnapshot(value: detail, error: "reload failed"), onBack: {},
                                             actions: AnalyticsActionLog().actions)
        let shown = try texts(view)
        XCTAssertTrue(shown.contains("No imported data"), "\(shown)")
        XCTAssertTrue(shown.contains("reload failed"), "\(shown)")
    }

    nonisolated private static func fixture(_ name: String) -> Data {
        let url = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent()
            .appendingPathComponent("Core/Fixtures/\(name).json")
        return (try? Data(contentsOf: url)) ?? Data()
    }

    private static func overview() throws -> AgentReportOverview {
        try JSONDecoder().decode(AgentReportOverview.self, from: fixture("agent-report-overview"))
    }

    private static func detail() throws -> AgentSessionDetail {
        try JSONDecoder().decode(AgentSessionDetail.self, from: fixture("agent-report-session"))
    }

    /// The fixture as a period with no session parsed since the update:
    /// every v2 block has `facts_sessions` 0.
    private static func unmeasuredJSON() throws -> [String: Any] {
        var json = try XCTUnwrap(JSONSerialization.jsonObject(with: fixture("agent-report-overview")) as? [String: Any])
        for key in ["context", "skills", "trouble"] {
            var block = try XCTUnwrap(json[key] as? [String: Any])
            block["facts_sessions"] = 0
            json[key] = block
        }
        return json
    }

    /// The fixture with `enabled` flipped off.
    private static func offOverview() throws -> AgentReportOverview {
        var json = try XCTUnwrap(JSONSerialization.jsonObject(with: fixture("agent-report-overview")) as? [String: Any])
        json["enabled"] = false
        return try JSONDecoder().decode(AgentReportOverview.self, from: JSONSerialization.data(withJSONObject: json))
    }

    /// The fixture with `import` replaced by `state`/`files`, or removed for nil.
    private static func importOverview(state: String?, files: Int = 0) throws -> AgentReportOverview {
        var json = try XCTUnwrap(JSONSerialization.jsonObject(with: fixture("agent-report-overview")) as? [String: Any])
        json["import"] = state.map { ["state": $0, "files_stored": files, "updated_at": "2026-10-18T17:00:00Z"] }
        return try JSONDecoder().decode(AgentReportOverview.self, from: JSONSerialization.data(withJSONObject: json))
    }

    private func overviewView(
        _ state: AgentAnalyticsPaneState, period: AgentAnalyticsCenter.Period = .week, log: AnalyticsActionLog? = nil
    ) -> AgentAnalyticsOverviewView {
        AgentAnalyticsOverviewView(state: state, period: .constant(period), actions: (log ?? AnalyticsActionLog()).actions)
    }

    private func texts(_ view: some View) throws -> [String] {
        try view.inspect().findAll(ViewType.Text.self).map { try $0.string() }
    }

    // MARK: - State

    func testStateFollowsTheSnapshotAndEnabling() throws {
        XCTAssertEqual(AgentAnalyticsPaneState.make(overview: nil, enabling: false), .loading)
        XCTAssertEqual(AgentAnalyticsPaneState.make(overview: OverviewSnapshot(error: "boom"), enabling: false), .failed("boom"))
        let off = try Self.offOverview()
        XCTAssertEqual(AgentAnalyticsPaneState.make(overview: OverviewSnapshot(value: off), enabling: false),
                       .off(enabling: false, error: nil))
        XCTAssertEqual(AgentAnalyticsPaneState.make(overview: OverviewSnapshot(value: off), enabling: true),
                       .off(enabling: true, error: nil))
        XCTAssertEqual(AgentAnalyticsPaneState.make(overview: OverviewSnapshot(value: off, error: "enable failed"), enabling: false),
                       .off(enabling: false, error: "enable failed"))
        let on = try Self.overview()
        XCTAssertEqual(AgentAnalyticsPaneState.make(overview: OverviewSnapshot(value: on, error: "stale"), enabling: false),
                       .overview(on, staleError: "stale"))
    }

    // MARK: - Off

    func testOffShowsTurnOnAndCallsIt() throws {
        let log = AnalyticsActionLog()
        let view = overviewView(.off(enabling: false, error: nil), log: log)
        try view.inspect().find(button: "Turn On").tap()
        XCTAssertEqual(log.turnOns, 1)
        XCTAssertThrowsError(try view.inspect().find(ViewType.ProgressView.self))
    }

    func testEnablingShowsProgressWithoutTurnOn() throws {
        let view = overviewView(.off(enabling: true, error: nil))
        XCTAssertNoThrow(try view.inspect().find(ViewType.ProgressView.self))
        XCTAssertThrowsError(try view.inspect().find(button: "Turn On"))
    }

    func testOffShowsTheEnableError() throws {
        let view = overviewView(.off(enabling: false, error: "agents enable failed"))
        XCTAssertNoThrow(try view.inspect().find(text: "agents enable failed"))
        XCTAssertNoThrow(try view.inspect().find(button: "Turn On"))
    }

    // MARK: - Overview

    func testTilesShowActiveCostSessionsAndParallelism() throws {
        let all = try texts(overviewView(.overview(try Self.overview(), staleError: nil)))
        XCTAssertTrue(all.contains("50m"), "active 3 030 000 ms: \(all)")
        XCTAssertTrue(all.contains("5%"), "cache hit: 400 of 7 410 input tokens")
        XCTAssertTrue(all.contains("$15.50"))
        XCTAssertTrue(all.contains("2"), "sessions")
        XCTAssertTrue(all.contains("1.0") && all.contains("avg · peak 1"), "\(all)")
        XCTAssertTrue(all.contains("1 call with no price"), "\(all)")
    }

    func testTimeBreakdownLegendAndFootnote() throws {
        let all = try texts(overviewView(.overview(try Self.overview(), staleError: nil)))
        // Shares of active time (3 030 000): tools 363 000, model 82 000, background 785 000, you 1 800 000.
        XCTAssertTrue(all.contains("Tools 12%"), "\(all)")
        XCTAssertTrue(all.contains("Model 3%"))
        XCTAssertTrue(all.contains("Background agents 26%"))
        XCTAssertTrue(all.contains("You 59%"))
        XCTAssertTrue(all.contains("build & test 12% · read & search 0% · MCP 0% · other 0%"), "\(all)")
        XCTAssertTrue(all.contains("Tool time includes permission prompts."))
    }

    func testHintsKeepTheirOrderAndEachItsOwnEstimate() throws {
        let ov = try Self.overview()
        let all = try texts(overviewView(.overview(ov, staleError: nil)))
        let findings = all.filter { text in ov.hints.contains { $0.finding == text } }
        XCTAssertEqual(findings, ov.hints.map(\.finding))
        XCTAssertTrue(all.contains("4m"), "H1's time estimate")
        XCTAssertTrue(all.contains("$15.00"), "H6's money estimate")
        XCTAssertFalse(all.contains { $0.localizedCaseInsensitiveContains("total") && $0.contains("sav") },
                       "no summed savings")
    }

    func testHintEvidenceLinksOpenTheTargetAndTheSession() throws {
        let log = AnalyticsActionLog()
        let view = overviewView(.overview(try Self.overview(), staleError: nil), log: log)
        try view.inspect().find(button: "#1 Add widget").tap()
        // The session half: H6's evidence in the fixture is a session item.
        try view.inspect().find(button: "Session $15.00").tap()
        XCTAssertEqual(log.targets, [1])
        XCTAssertEqual(log.sessions, ["11111111-aaaa-bbbb-cccc-000000000001"])
    }

    func testOldFormatSessionsAreCounted() throws {
        let all = try texts(overviewView(.overview(try Self.overview(), staleError: nil)))
        XCTAssertTrue(all.contains("Older sessions — time not analysed: 1"))
    }

    func testSharedTaskRowSaysSoAndOpensTheTarget() throws {
        let log = AnalyticsActionLog()
        let view = overviewView(.overview(try Self.overview(), staleError: nil), log: log)
        let all = try texts(view)
        XCTAssertTrue(all.contains("shared"))
        try view.inspect().find(button: "#2 Fix login").tap()
        XCTAssertEqual(log.targets, [2])
    }

    func testSessionRowOpensItsDetail() throws {
        let log = AnalyticsActionLog()
        let view = overviewView(.overview(try Self.overview(), staleError: nil), log: log)
        try view.inspect().find(button: "11111111").tap()
        XCTAssertEqual(log.sessions, ["11111111-aaaa-bbbb-cccc-000000000001"])
    }

    func testCommandsAndModelsSections() throws {
        let all = try texts(overviewView(.overview(try Self.overview(), staleError: nil)))
        XCTAssertTrue(all.contains("make test"))
        XCTAssertTrue(all.contains("claude-opus-5-5"))
        XCTAssertTrue(all.contains("5%"), "cache read share")
    }

    func testThePeriodLabelComesFromTheReportAndAChangedPickerSaysUpdating() throws {
        let ov = try Self.overview()
        XCTAssertEqual(AgentAnalyticsFormat.period(of: ov), .week)
        let utc = try XCTUnwrap(TimeZone(identifier: "UTC"))
        XCTAssertEqual(AgentAnalyticsFormat.periodLabel(ov, timeZone: utc), "Oct 1 – Oct 8")

        XCTAssertThrowsError(try overviewView(.overview(ov, staleError: nil), period: .week).inspect().find(text: "Updating…"))
        XCTAssertNoThrow(try overviewView(.overview(ov, staleError: nil), period: .month).inspect().find(text: "Updating…"))
    }

    func testAllHistoryPeriod() throws {
        var json = try XCTUnwrap(JSONSerialization.jsonObject(with: Self.fixture("agent-report-overview")) as? [String: Any])
        json["since"] = ""
        let ov = try JSONDecoder().decode(AgentReportOverview.self, from: JSONSerialization.data(withJSONObject: json))
        XCTAssertNil(AgentAnalyticsFormat.period(of: ov))
        let utc = try XCTUnwrap(TimeZone(identifier: "UTC"))
        XCTAssertEqual(AgentAnalyticsFormat.periodLabel(ov, timeZone: utc), "All history to Oct 8")
    }

    func testDurations() {
        XCTAssertEqual(AgentAnalyticsFormat.duration(0), "0s")
        XCTAssertEqual(AgentAnalyticsFormat.duration(45000), "45s")
        XCTAssertEqual(AgentAnalyticsFormat.duration(1_650_000), "27m")
        XCTAssertEqual(AgentAnalyticsFormat.duration(51_600_000), "14h 20m")
        XCTAssertEqual(AgentAnalyticsFormat.duration(111_600_000), "31h")
    }

    // MARK: - v2: main thing, fixes, blocks

    /// The fixture with filled context, skills and trouble blocks and two
    /// more hints (copy rules, open a file).
    private static func filledOverview() throws -> AgentReportOverview {
        var json = try XCTUnwrap(JSONSerialization.jsonObject(with: fixture("agent-report-overview")) as? [String: Any])
        let blocks = #"""
        {"context":{"facts_sessions":2,"sessions":3,
           "baseline":{"tokens":9000,"parts":[{"part":"skills","tokens":900,"share":0.1},
                                              {"part":"instructions","tokens":8100,"share":0.9}]},
           "subagent_baseline":{"tokens":100,"parts":[]},
           "growth":[{"source":"Bash","tokens":50,"share":0.5}],
           "top_sources":[{"tool":"Read","target":"a.go","tokens":70,"calls":4,"sessions":2}],
           "repeated_reads":[{"target":"b.go","reads":5,"session_uuid":"11111111-aaaa-bbbb-cccc-000000000001","tokens":40}],
           "compactions":{"count":1,"median_pre_tokens":800,"median_post_tokens":100,"sessions":1},
           "disk":{"claude_md_bytes":2048,"claude_md_lines":60,"rules_bytes":10}},
         "skills":{"facts_sessions":2,"listed":5,"used":1,"listing_tokens":300,
           "rows":[{"name":"brainstorm","invocations":2,"by_trigger":{"slash":2},"cost_usd":1.5,"sessions":1}],
           "never_used":[{"name":"deploy","listing_tokens":60}]},
         "trouble":{"classes":[{"class":"timeout","tool":"Bash","count":3,
                                "sessions":[{"session_uuid":"22222222-aaaa-bbbb-cccc-000000000002","count":3}]}],
           "denials":[{"kind":"permission-rule","tool":"Bash","target":"make","count":2}],
           "interrupts":4,"rejections":1,"interrupt_sessions":[{"session_uuid":"s2","count":4}],
           "unfinished_subagents":1,"rate_limited":2,"facts_sessions":2},
         "extra_hints":[
           {"id":"H2","finding":"Permission prompts held cheap commands","action":"Allow them",
            "fix":{"kind":"copy_allow_rules","rules":["Bash(make:*)"]},
            "estimate_ms":60000,"estimate_usd":0,"estimate_tokens":0,"evidence":[],"more_evidence":4},
           {"id":"C1","finding":"CLAUDE.md is long","action":"Trim it",
            "fix":{"kind":"open_file","ref":"CLAUDE.md"},
            "estimate_ms":0,"estimate_usd":0,"estimate_tokens":12300,"evidence":[],"more_evidence":0}]}
        """#
        let filled = try XCTUnwrap(JSONSerialization.jsonObject(with: Data(blocks.utf8)) as? [String: Any])
        for key in ["context", "skills", "trouble"] { json[key] = filled[key] }
        json["hints"] = try XCTUnwrap(json["hints"] as? [Any]) + XCTUnwrap(filled["extra_hints"] as? [Any])
        return try JSONDecoder().decode(AgentReportOverview.self, from: JSONSerialization.data(withJSONObject: json))
    }

    /// A fix as the report sends it (the Core models have no public init).
    private static func fix(_ json: String) throws -> AgentHintFix {
        try JSONDecoder().decode(AgentHintFix.self, from: Data(json.utf8))
    }

    func testFixActionMapping() throws {
        XCTAssertNil(AgentHintFixAction.make(nil))
        XCTAssertNil(AgentHintFixAction.make(try Self.fix(#"{"kind":"launch_rockets","ref":"x"}"#)), "unknown kind")
        XCTAssertEqual(AgentHintFixAction.make(try Self.fix(#"{"kind":"open_asks"}"#)), .openAsks)
        XCTAssertEqual(AgentHintFixAction.make(try Self.fix(#"{"kind":"open_session","ref":"u-1"}"#)), .openSession("u-1"))
        XCTAssertNil(AgentHintFixAction.make(try Self.fix(#"{"kind":"open_session"}"#)), "no session to open")
        XCTAssertEqual(AgentHintFixAction.make(try Self.fix(#"{"kind":"open_file","ref":"CLAUDE.md"}"#)), .openFile("CLAUDE.md"))
        XCTAssertNil(AgentHintFixAction.make(try Self.fix(#"{"kind":"open_file","ref":""}"#)), "no file to open")
        let rules = ["Bash(make:*)", #"Bash(go test "./x":*)"#]
        XCTAssertEqual(AgentHintFixAction.make(try Self.fix(#"{"kind":"copy_allow_rules","rules":["Bash(make:*)","Bash(go test \"./x\":*)"]}"#)),
                       .copyRules(rules))
        XCTAssertNil(AgentHintFixAction.make(try Self.fix(#"{"kind":"copy_allow_rules","rules":[]}"#)), "nothing to copy")
        XCTAssertEqual(AgentHintFixAction.copyText(rules), #"""
        "Bash(make:*)",
        "Bash(go test \"./x\":*)"
        """#)
    }

    func testPaneStateShowsNotMeasuredWithoutFacts() throws {
        XCTAssertEqual(AgentAnalyticsBlockState.make(factsSessions: nil, hasFindings: true), .notMeasured)
        XCTAssertEqual(AgentAnalyticsBlockState.make(factsSessions: 0, hasFindings: true), .notMeasured)
        XCTAssertEqual(AgentAnalyticsBlockState.make(factsSessions: 2, hasFindings: false), .nothingFound)
        XCTAssertEqual(AgentAnalyticsBlockState.make(factsSessions: 2, hasFindings: true), .measured)

        // A period with no measured session: every v2 block says so.
        let ov = try JSONDecoder().decode(AgentReportOverview.self,
                                          from: JSONSerialization.data(withJSONObject: try Self.unmeasuredJSON()))
        let all = try texts(overviewView(.overview(ov, staleError: nil)))
        XCTAssertEqual(all.filter { $0 == AgentAnalyticsBlockState.notMeasuredLine }.count, 3, "\(all)")
        XCTAssertEqual(AgentAnalyticsBlockState.notMeasuredLine,
                       "Not measured yet for older sessions — they fill in after the next history scan.")

        // The Go fixture has a measured session: its blocks show rows.
        let measured = try texts(overviewView(.overview(try Self.overview(), staleError: nil)))
        XCTAssertFalse(measured.contains(AgentAnalyticsBlockState.notMeasuredLine), "\(measured)")
    }

    func testTasksMoreCaptionCountsTasks() throws {
        for (more, line) in [(1, "1 more task not shown — they cost less"), (3, "3 more tasks not shown — they cost less")] {
            var json = try XCTUnwrap(JSONSerialization.jsonObject(with: Self.fixture("agent-report-overview")) as? [String: Any])
            json["tasks_more"] = more
            let ov = try JSONDecoder().decode(AgentReportOverview.self, from: JSONSerialization.data(withJSONObject: json))
            let all = try texts(overviewView(.overview(ov, staleError: nil)))
            XCTAssertTrue(all.contains(line), "\(all)")
        }
    }

    func testCacheHitShare() throws {
        func tokens(_ json: String) throws -> AgentTokens {
            try JSONDecoder().decode(AgentTokens.self, from: Data(json.utf8))
        }
        let mixed = try tokens(#"{"input":1010,"output":505,"cache_read":400,"cache_write_5m":50,"cache_write_1h":40}"#)
        XCTAssertEqual(AgentAnalyticsFormat.cacheHit(mixed), "27%", "400 of 1 500, output left out")
        let none = try tokens(#"{"input":0,"output":9,"cache_read":0,"cache_write_5m":0,"cache_write_1h":0}"#)
        XCTAssertEqual(AgentAnalyticsFormat.cacheHit(none), "—", "no input at all")
    }

    func testEnumLabels() {
        let cases: [(String, String, String)] = [
            ("part", "instructions", "CLAUDE.md & rules"), ("part", "deferred_tools", "Deferred tools"),
            ("part", "hooks", "Hooks"), ("part", "brand_new", "brand_new"),
            ("class", "exit_code", "Command failed"), ("class", "isolation_block", "Blocked by worktree isolation"),
            ("class", "429", "Rate limited"), ("class", "brand_new", "brand_new"),
            ("denial", "permission-rule", "Permission rule"), ("denial", "user-rejected", "You declined"),
            ("denial", "automode-blocked", "Blocked in auto mode"), ("denial", "brand_new", "brand_new"),
            ("growth", "reminders", "Other reminders"), ("growth", "owner", "Your turns"),
            ("growth", "model", "Model output"), ("growth", "Read", "Read"),
            ("growth", "thinking", "Kept thinking"), ("growth", "instructions", "Instructions & skills loaded"),
            ("growth", "tool_lists", "Tool & agent lists"), ("growth", "hooks", "Hooks"),
            ("growth", "notifications", "Notifications & messages"), ("growth", "unmeasured", "Not measured")
        ]
        for (kind, raw, want) in cases {
            let got = switch kind {
            case "part": AgentAnalyticsFormat.label(part: raw)
            case "class": AgentAnalyticsFormat.label(errorClass: raw)
            case "growth": AgentAnalyticsFormat.label(growthSource: raw)
            default: AgentAnalyticsFormat.label(denial: raw)
            }
            XCTAssertEqual(got, want, "\(kind) \(raw)")
        }
    }

    func testOpenWaitingForYouIsOffWithoutAnAsk() throws {
        let log = AnalyticsActionLog()
        log.asksWaiting = false
        let view = overviewView(.overview(try Self.overview(), staleError: nil), log: log)
        XCTAssertTrue(try view.inspect().find(button: "Open Waiting for You").isDisabled())
    }

    func testTokenCounts() {
        XCTAssertEqual(AgentAnalyticsFormat.tokens(950), "950")
        XCTAssertEqual(AgentAnalyticsFormat.tokens(12_300), "12.3k")
        XCTAssertEqual(AgentAnalyticsFormat.tokens(2_500_000), "2.5M")
    }

    func testMainThingIsTheFirstHintAndTheRestFollow() throws {
        let ov = try Self.filledOverview()
        let log = AnalyticsActionLog()
        let view = overviewView(.overview(ov, staleError: nil), log: log)
        let all = try texts(view)
        let main = try XCTUnwrap(all.firstIndex(of: "The main thing"))
        let rest = try XCTUnwrap(all.firstIndex(of: "What else would save"))
        XCTAssertEqual(all.firstIndex(of: ov.hints[0].finding).map { $0 > main && $0 < rest }, true, "\(all)")
        for hint in ov.hints.dropFirst() {
            XCTAssertEqual(all.firstIndex(of: hint.finding).map { $0 > rest }, true, hint.id)
            XCTAssertTrue(all.contains(try XCTUnwrap(hint.action)), "the action line shows without a click")
        }
        XCTAssertTrue(all.contains("and 4 more"), "\(all)")
        XCTAssertTrue(all.contains("≈ 12.3k tokens"), "a tokens-only estimate")

        try view.inspect().find(button: "Open Waiting for You").tap()
        XCTAssertEqual(log.askOpens, 1)
        try view.inspect().find(button: "Open Session").tap()
        XCTAssertEqual(log.sessions, ["11111111-aaaa-bbbb-cccc-000000000001"])
        try view.inspect().find(button: "Open CLAUDE.md").tap()
        XCTAssertEqual(log.files, ["CLAUDE.md"])
        XCTAssertNoThrow(try view.inspect().find(button: "Copy Allow Rules"))
    }

    // MARK: - Tune (#1517, spec 2026-11-28 §2.3)

    /// The Tune toggle, found by its tooltip (the toggle's style draws its
    /// label twice).
    private func tuneToggle(_ view: some View) throws -> InspectableView<ViewType.Toggle> {
        try view.inspect().find(ViewType.Toggle.self) { (try? $0.help().string()) == TuningChatTexts.tuneHelp }
    }

    func testTuneReplacesDiscuss() throws {
        let log = AnalyticsActionLog()
        let view = overviewView(.overview(try Self.filledOverview(), staleError: nil), log: log)
        XCTAssertThrowsError(try view.inspect().find(button: "Discuss in Chat"))
        let toggle = try tuneToggle(view)
        XCTAssertEqual(try toggle.labelView().find(ViewType.Label.self).title().text().string(), "Tune")
        XCTAssertFalse(try toggle.isOn())
        try toggle.tap()
        XCTAssertEqual(log.tunes, 1)

        log.tuneOn = true
        let on = overviewView(.overview(try Self.filledOverview(), staleError: nil), log: log)
        XCTAssertTrue(try tuneToggle(on).isOn(), "Tune has the selected look while the panel is open")
    }

    func testTuneHiddenWhileAnalyticsOff() throws {
        let view = overviewView(.off(enabling: false, error: nil))
        XCTAssertThrowsError(try tuneToggle(view))
        XCTAssertThrowsError(try overviewView(.loading).inspect().find(ViewType.Toggle.self))
    }

    func testAgentPickerOnlyWithBothAgents() throws {
        var json = try XCTUnwrap(JSONSerialization.jsonObject(with: Self.fixture("agent-report-overview")) as? [String: Any])
        json["agent_filter"] = nil
        let claudeOnly = try JSONDecoder().decode(AgentReportOverview.self, from: JSONSerialization.data(withJSONObject: json))
        let single = AgentAnalyticsHeaderView(
            overview: claudeOnly, period: .constant(.week), agent: .constant(.all), tuneOn: false,
            showsAgentPicker: AgentAnalyticsFormat.showsAgentPicker(claudeOnly, filter: .all)) {}
        XCTAssertThrowsError(try single.inspect().find(text: "Codex"))

        json["agent_filter"] = ["claude", "codex"]
        let both = try JSONDecoder().decode(AgentReportOverview.self, from: JSONSerialization.data(withJSONObject: json))
        let header = AgentAnalyticsHeaderView(
            overview: both, period: .constant(.week), agent: .constant(.all), tuneOn: false,
            showsAgentPicker: AgentAnalyticsFormat.showsAgentPicker(both, filter: .all)) {}
        let picker = try header.inspect().find { (try? $0.help().string()) == AgentAnalyticsFormat.agentHelp }
        let titles = try picker.findAll(ViewType.Text.self).map { try $0.string() }
        for title in ["All", "Claude Code", "Codex"] {
            XCTAssertTrue(titles.contains(title), "\(title) missing in \(titles)")
        }
    }

    /// A pane of a workbench with the report fixture loaded (analytics on,
    /// or off with `off`), hosted in a window so its lifecycle runs. The
    /// organization allows only Codex, so a Tune's start of the default
    /// Claude Code session is refused at once, with no row written.
    private func hostedPane(
        off: Bool = false, open: Bool
    ) async throws -> (WorkbenchesViewModel, Workbench, () -> Void) {
        let (pool, path) = try TestDatabase.createPool()
        let defaults = try XCTUnwrap(UserDefaults(suiteName: "AgentAnalyticsTune-\(UUID().uuidString)"))
        let projectID = try await pool.write { d in try TestDatabase.insertWorkbench(d, folder: "/tmp/acme") }
        let project = try await pool.read { d in
            try XCTUnwrap(Workbench.fetchOne(d, sql: "SELECT * FROM projects WHERE id = ?", arguments: [projectID]))
        }
        let vm = WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: FakeCLIRunner()), defaults: defaults,
                                      terminalCenter: nil)
        vm.managedPolicy = { ManagedPolicy.normalize(["AllowedAIProviders": ["codex"]]) }
        var json = try XCTUnwrap(JSONSerialization.jsonObject(with: Self.fixture("agent-report-overview")) as? [String: Any])
        json["enabled"] = !off
        let center = AgentAnalyticsCenter(runner: FakeCLIRunner(stdout: try JSONSerialization.data(withJSONObject: json)),
                                          interval: .seconds(3600))
        vm.agentAnalytics = center
        // The fixture is a 7-day report.
        vm.analyticsPeriod[projectID] = .week
        if open { vm.tuningOpen.insert(projectID) }
        let host = NSHostingView(rootView: AgentAnalyticsPaneView(vm: vm, project: project))
        host.frame = NSRect(x: 0, y: 0, width: 1000, height: 600)
        let window = NSWindow(contentRect: host.frame, styleMask: [.borderless], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = host
        return (vm, project, {
            window.close()
            center.stop()
            TestDatabase.cleanup(path: path)
        })
    }

    private func settle() async {
        RunLoop.main.run(until: Date().addingTimeInterval(0.05))
        try? await Task.sleep(for: .milliseconds(150))
        RunLoop.main.run(until: Date().addingTimeInterval(0.05))
    }

    /// Pumps the run loop until `condition` holds (5 s at most).
    private func until(_ condition: () -> Bool, file: StaticString = #filePath, line: UInt = #line) async {
        let deadline = Date().addingTimeInterval(5)
        while !condition(), Date() < deadline {
            RunLoop.main.run(until: Date().addingTimeInterval(0.02))
            try? await Task.sleep(for: .milliseconds(10))
        }
        XCTAssertTrue(condition(), "timed out waiting for the condition", file: file, line: line)
    }

    /// Tune opens the panel on the tuning session's start (here refused:
    /// the panel shows why) and closes it again; the pane stays.
    func testPanelOpensAndClosesWithTune() async throws {
        let (vm, project, cleanup) = try await hostedPane(open: false)
        defer { cleanup() }
        let id = project.id
        await until { vm.agentAnalytics?.overviews[id]?.value != nil }
        let pane = AgentAnalyticsPaneView(vm: vm, project: project)
        XCTAssertThrowsError(try pane.inspect().find(text: TuningChatTexts.title), "closed until Tune")

        try tuneToggle(pane).tap()
        await until { vm.tuningOpen.contains(id) && vm.startingTuning.isEmpty }
        guard case let .failed(message)? = vm.tuningState[id] else {
            return XCTFail("the refused start is the panel's state, got \(String(describing: vm.tuningState[id]))")
        }
        XCTAssertNoThrow(try pane.inspect().find(text: message), "the refusal as it is")
        XCTAssertNoThrow(try pane.inspect().find(button: TuningChatTexts.tryAgain))
        XCTAssertTrue(try tuneToggle(pane).isOn(), "Tune has the selected look while the panel is open")

        try tuneToggle(pane).tap()
        XCTAssertFalse(vm.tuningOpen.contains(id))
        XCTAssertThrowsError(try pane.inspect().find(text: TuningChatTexts.title), "Tune closes the panel")
    }

    /// A second Tune press while the session still starts leaves the panel
    /// open on it; once the start ended Tune closes it again.
    func testTuneWhileStartingKeepsThePanelOpen() async throws {
        let (vm, project, cleanup) = try await hostedPane(open: false)
        defer { cleanup() }
        let id = project.id
        await until { vm.agentAnalytics?.overviews[id]?.value != nil }
        let pane = AgentAnalyticsPaneView(vm: vm, project: project)
        vm.tuningOpen.insert(id)
        vm.startingTuning.insert(id)
        try tuneToggle(pane).tap()
        XCTAssertTrue(vm.tuningOpen.contains(id), "the start is still running")
        try tuneToggle(pane).tap()
        XCTAssertTrue(vm.tuningOpen.contains(id))
        vm.startingTuning.remove(id)
        try tuneToggle(pane).tap()
        XCTAssertFalse(vm.tuningOpen.contains(id))
    }

    func testAnalyticsOffClosesThePanel() async throws {
        let (vm, project, cleanup) = try await hostedPane(off: true, open: true)
        defer { cleanup() }
        await until { vm.tuningOpen.isEmpty }
        await settle()
        XCTAssertTrue(vm.tuningOpen.isEmpty, "analytics off: the panel is not offered")
        XCTAssertNil(vm.tuningState[project.id], "no tuning session is started for a workbench whose analytics is off")
        XCTAssertThrowsError(try AgentAnalyticsPaneView(vm: vm, project: project).inspect().find(text: TuningChatTexts.title))
    }

    func testWorkbenchRemovedClosesThePanel() async throws {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        let defaults = try XCTUnwrap(UserDefaults(suiteName: "TuneRemoved-\(UUID().uuidString)"))
        let vm = WorkbenchesViewModel(dbPool: pool, cli: nil, defaults: defaults)
        let appState = AppState()
        appState.wireWorkbenchRemoved(vm)
        vm.tuningOpen = [3, 4]
        vm.tuningState = [3: .running(9), 4: .running(10)]
        vm.analyticsScroll[3] = CoachSectionsView.acceptedID

        vm.onWorkbenchRemoved?(3)
        XCTAssertEqual(vm.tuningOpen, [4])
        XCTAssertEqual(vm.tuningState, [4: .running(10)])
        XCTAssertNil(vm.analyticsScroll[3])
    }

    /// The Accepted edits rows of a repository edit (spec 2026-11-03 §4.3a):
    /// waiting for its commit, not committed in 30 days, rolled back.
    func testAcceptedEditsRepoRows() throws {
        let coach = CoachCenter(runner: FakeCLIRunner(), interval: .seconds(3600))
        defer { coach.stop() }
        func proposal(_ extra: String, status: String = "accepted", verdict: String = "") throws -> CoachProposal {
            let json = #"{"id":22,"title":"Tests run the whole suite","why":"w","destination":"repo_claude_md","#
                + #""workbench_id":3,"prompt_id":"","kind":"add","metric":"corrections","before":"","after":"x","#
                + #""evidence":[],"sources":1,"status":""# + status + #"","created_at":"2026-11-01T09:00:00Z","#
                + #""decided_at":"2026-11-01T09:00:00Z","verdict":""# + verdict + #"","reverts_id":0,"budget":0,"#
                + #""origin":"chat","conversation_id":12"# + extra + "}"
            return try JSONDecoder().decode(CoachProposal.self, from: Data(json.utf8))
        }
        func row(_ p: CoachProposal) -> CoachAcceptedLogView {
            CoachAcceptedLogView(accepted: [p], open: [], coach: coach) { _ in }
        }
        XCTAssertNoThrow(try row(try proposal(#","written_branch":"main""#)).inspect()
            .find(text: TuningChatTexts.awaitingCommit))
        XCTAssertNoThrow(try row(try proposal("", verdict: "too_little_data")).inspect()
            .find(text: TuningChatTexts.notCommitted))
        XCTAssertNoThrow(try row(try proposal("", status: "rolled_back")).inspect()
            .find(text: TuningChatTexts.rolledBackRepoFile(path: "CLAUDE.md")))
    }

    func testShowInAcceptedEditsScrolls() async throws {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        let defaults = try XCTUnwrap(UserDefaults(suiteName: "TuneScroll-\(UUID().uuidString)"))
        let vm = WorkbenchesViewModel(dbPool: pool, cli: nil, defaults: defaults)
        vm.analyticsSession[3] = "u-1"
        vm.showAnalyticsSection(CoachSectionsView.acceptedID, projectID: 3)
        XCTAssertNil(vm.analyticsSession[3], "an open session detail goes back to the overview")
        XCTAssertEqual(vm.analyticsScroll[3], CoachSectionsView.acceptedID)

        let coach = await loadedCoach()
        defer { coach.stop() }
        var request: String? = CoachSectionsView.acceptedID
        let binding = Binding(get: { request }, set: { request = $0 })
        let view = AgentAnalyticsOverviewView(
            state: .overview(try Self.overview(), staleError: nil), period: .constant(.week),
            actions: AnalyticsActionLog().actions, coach: coach, workbench: 3, scrollRequest: binding)
        let host = NSHostingView(rootView: view)
        host.frame = NSRect(x: 0, y: 0, width: 900, height: 500)
        let window = NSWindow(contentRect: host.frame, styleMask: [.borderless], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = host
        defer { window.close() }
        await settle()
        XCTAssertNil(request, "the overview clears the request once scrolled")
    }

    func testFilledBlocks() throws {
        let log = AnalyticsActionLog()
        let view = overviewView(.overview(try Self.filledOverview(), staleError: nil), log: log)
        let all = try texts(view)
        XCTAssertFalse(all.contains(AgentAnalyticsBlockState.notMeasuredLine))
        for line in ["At session start · 9.0k", "CLAUDE.md & rules", "8.1k · 90%", "Bash", "50", "50%",
                     "Compactions: 1 in 1 session · median 800 → 100 tokens",
                     "CLAUDE.md: 60 lines, 2 KB · rules 10 bytes",
                     "Used 1 of 5 listed skills · the listing costs 300 tokens per session",
                     "brainstorm", "Never used (1)", "deploy",
                     "Interrupts: 4 · rejections: 1", "Unfinished subagents: 1", "Rate limited: 2"] {
            XCTAssertTrue(all.contains(line), "\(line): \(all)")
        }
        XCTAssertTrue(all.contains("b.go — 5 reads, 40 tokens"), "\(all)")
        XCTAssertTrue(all.contains("Timed out · Bash — 3"), "\(all)")
        XCTAssertTrue(all.contains("Permission rule · Bash make — 2"), "\(all)")
        try view.inspect().find(button: "22222222").tap()
        XCTAssertEqual(log.sessions, ["22222222-aaaa-bbbb-cccc-000000000002"], "the class's top session")
    }

    /// Compactions and the files on disk need no new facts: they show even
    /// in a block that is not measured yet.
    func testCompactionsAndDiskShowInAnyState() throws {
        var json = try Self.unmeasuredJSON()
        var context = try XCTUnwrap(json["context"] as? [String: Any])
        context["compactions"] = ["count": 2, "median_pre_tokens": 800, "median_post_tokens": 100, "sessions": 1]
        context["disk"] = ["claude_md_bytes": 2048, "claude_md_lines": 60, "rules_bytes": 0]
        json["context"] = context
        let ov = try JSONDecoder().decode(AgentReportOverview.self, from: JSONSerialization.data(withJSONObject: json))
        let all = try texts(overviewView(.overview(ov, staleError: nil)))
        XCTAssertTrue(all.contains("Compactions: 2 in 1 session · median 800 → 100 tokens"), "\(all)")
        XCTAssertTrue(all.contains("CLAUDE.md: 60 lines, 2 KB"), "\(all)")
        XCTAssertEqual(all.filter { $0 == AgentAnalyticsBlockState.notMeasuredLine }.count, 3)
    }

    func testBlocksWithFactsButNothingFound() throws {
        var json = try Self.unmeasuredJSON()
        let empty: [String: [String: Any]] = [
            "skills": ["rows": [], "never_used": []],
            "trouble": ["classes": [], "denials": [], "interrupts": 0, "rejections": 0,
                        "unfinished_subagents": 0, "rate_limited": 0]
        ]
        for (key, cleared) in empty {
            var block = try XCTUnwrap(json[key] as? [String: Any])
            block.merge(cleared) { $1 }
            block["facts_sessions"] = 2
            json[key] = block
        }
        let ov = try JSONDecoder().decode(AgentReportOverview.self, from: JSONSerialization.data(withJSONObject: json))
        let all = try texts(overviewView(.overview(ov, staleError: nil)))
        XCTAssertEqual(all.filter { $0 == "Nothing to fix here" }.count, 2, "\(all)")
        XCTAssertEqual(all.filter { $0 == AgentAnalyticsBlockState.notMeasuredLine }.count, 1, "context still not measured")
    }

    // MARK: - Session detail

    func testSessionDetailHasOneLanePerSubagentPlusMain() throws {
        let det = try Self.detail()
        let view = AgentSessionAnalyticsView(
            snapshot: DetailSnapshot(value: det), onBack: {}, actions: AnalyticsActionLog().actions)
        let all = try texts(view)
        let lanes = det.lanes.map(AgentSessionTimelineView.laneTitle)
        XCTAssertEqual(lanes, ["Main agent", "general-purpose · background"])
        XCTAssertEqual(all.filter(lanes.contains), lanes)
        XCTAssertTrue(all.contains(det.hints[0].finding))
        XCTAssertTrue(all.contains("Tool time includes permission prompts."))
    }

    func testSessionDetailBackAndLoading() throws {
        var backs = 0
        let loading = AgentSessionAnalyticsView(snapshot: nil, onBack: { backs += 1 }, actions: AnalyticsActionLog().actions)
        XCTAssertNoThrow(try loading.inspect().find(ViewType.ProgressView.self))
        try loading.inspect().find(button: "Back").tap()
        XCTAssertEqual(backs, 1)
        let failed = AgentSessionAnalyticsView(snapshot: DetailSnapshot(error: "no such session"), onBack: {},
                                               actions: AnalyticsActionLog().actions)
        XCTAssertNoThrow(try failed.inspect().find(text: "no such session"))
    }

    func testSegmentDescription() throws {
        let det = try Self.detail()
        XCTAssertEqual(AgentSessionTimelineView.describe(det.lanes[0].segments[5]), "Tools · build & test · make test · 2m")
        XCTAssertEqual(AgentSessionTimelineView.describe(det.lanes[0].segments[0]), "Model · 10s")
    }

    // MARK: - Session report line

    func testReportLineOnlyForAMatchingSession() throws {
        let ov = try Self.overview()
        XCTAssertNil(SessionReportAnalyticsLine.row(in: ov, agentSessionID: "nope"))
        XCTAssertNil(SessionReportAnalyticsLine.row(in: ov, agentSessionID: nil))
        XCTAssertNil(SessionReportAnalyticsLine.row(in: nil, agentSessionID: "11111111-aaaa-bbbb-cccc-000000000001"))
        let row = try XCTUnwrap(SessionReportAnalyticsLine.row(in: ov, agentSessionID: "11111111-aaaa-bbbb-cccc-000000000001"))
        var opened = 0
        let line = SessionReportAnalyticsLine(row: row) { opened += 1 }
        XCTAssertNoThrow(try line.inspect().find(text: "Agent time 50m · $15.00 ·"))
        try line.inspect().find(button: "Analytics").tap()
        XCTAssertEqual(opened, 1)
    }

    func testShowSessionAnalyticsOpensThePaneOnTheSession() async throws {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        let defaults = try XCTUnwrap(UserDefaults(suiteName: "AgentAnalyticsPaneViewTests-\(UUID().uuidString)"))
        let projectID = try await pool.write { d in try TestDatabase.insertWorkbench(d, folder: "/tmp/acme") }
        let vm = WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: FakeCLIRunner()), defaults: defaults,
                                      terminalCenter: nil)
        vm.showSessionAnalytics("u-1", projectID: projectID)
        XCTAssertEqual(vm.analyticsSession[projectID], "u-1")
        XCTAssertTrue(vm.layout(projectID: projectID).visiblePanes.contains(.analytics))
    }

    /// Opening a session's detail and going back keeps the pane shown: the
    /// center is not hidden and the overview does not run again.
    func testSwitchingToADetailAndBackKeepsTheOverviewShown() async throws {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        let defaults = try XCTUnwrap(UserDefaults(suiteName: "AgentAnalyticsPaneViewTests-\(UUID().uuidString)"))
        let projectID = try await pool.write { d in try TestDatabase.insertWorkbench(d, folder: "/tmp/acme") }
        let project = try await pool.read { d in
            try XCTUnwrap(Workbench.fetchOne(d, sql: "SELECT * FROM projects WHERE id = ?", arguments: [projectID]))
        }
        let vm = WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: FakeCLIRunner()), defaults: defaults,
                                      terminalCenter: nil)
        let runner = FakeCLIRunner(stdout: Self.fixture("agent-report-overview"))
        let center = AgentAnalyticsCenter(runner: runner, interval: .seconds(3600))
        defer { center.stop() }
        vm.agentAnalytics = center

        let host = NSHostingView(rootView: AgentAnalyticsPaneView(vm: vm, project: project))
        host.frame = NSRect(x: 0, y: 0, width: 600, height: 400)
        let window = NSWindow(contentRect: host.frame, styleMask: [.borderless], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = host
        defer { window.close() }
        func settle() async {   // lay the view out, then let the center's runs finish
            RunLoop.main.run(until: Date().addingTimeInterval(0.05))
            try? await Task.sleep(for: .milliseconds(100))
        }
        func overviewRuns() -> Int { runner.invocations.filter { !$0.contains("--session") }.count }
        await settle()
        XCTAssertEqual(overviewRuns(), 1)
        XCTAssertTrue(center.isPolling)

        vm.analyticsSession[projectID] = "11111111-aaaa-bbbb-cccc-000000000001"
        await settle()
        XCTAssertTrue(center.isPolling, "the detail does not hide the pane")
        vm.analyticsSession[projectID] = nil
        await settle()
        XCTAssertEqual(overviewRuns(), 1, "back to the overview reruns nothing")
        XCTAssertTrue(center.isPolling)
        XCTAssertEqual(runner.invocations.filter { $0.contains("--session") }.count, 1)
    }

    /// History (#3124) covers the overview: opening it pauses the overview's
    /// and the coach's runs, so a tick makes one CLI call (the history's);
    /// closing it reloads the overview and resumes both.
    func testHistoryPausesTheOverviewAndTheCoachAndReloadsOnReturn() async throws {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        let defaults = try XCTUnwrap(UserDefaults(suiteName: "AgentAnalyticsHistoryPane-\(UUID().uuidString)"))
        let projectID = try await pool.write { d in try TestDatabase.insertWorkbench(d, folder: "/tmp/acme") }
        let project = try await pool.read { d in
            try XCTUnwrap(Workbench.fetchOne(d, sql: "SELECT * FROM projects WHERE id = ?", arguments: [projectID]))
        }
        let vm = WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: FakeCLIRunner()), defaults: defaults,
                                      terminalCenter: nil)
        let runner = FakeCLIRunner(stdout: Self.fixture("agent-report-overview"))
        let center = AgentAnalyticsCenter(runner: runner, interval: .seconds(3600))
        defer { center.stop() }
        center.isTabOnScreen = { true }
        vm.agentAnalytics = center
        vm.analyticsPeriod[projectID] = .week
        let coach = CoachCenter(runner: FakeCLIRunner(stdout: Data(#"{"ok":true,"proposals":[]}"#.utf8)),
                                interval: .seconds(3600))
        defer { coach.stop() }
        vm.coach = coach

        let host = NSHostingView(rootView: AgentAnalyticsPaneView(vm: vm, project: project))
        host.frame = NSRect(x: 0, y: 0, width: 1000, height: 600)
        let window = NSWindow(contentRect: host.frame, styleMask: [.borderless], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = host
        defer { window.close() }
        func overviewRuns() -> Int { runner.invocations.filter { !$0.contains("history") }.count }
        func historyRuns() -> Int { runner.invocations.filter { $0.contains("history") }.count }

        await until { center.isPolling && coach.isPolling }
        XCTAssertTrue(coach.isPolling, "the coach runs beside the overview")
        XCTAssertEqual(overviewRuns(), 1)

        vm.analyticsHistory.insert(projectID)
        await until { historyRuns() == 1 && !center.isPolling && !coach.isPolling }
        XCTAssertEqual(historyRuns(), 1, "History runs its own load once")
        XCTAssertFalse(center.isPolling, "History pauses the overview")
        XCTAssertFalse(coach.isPolling, "History pauses the coach")
        XCTAssertTrue(center.history.isPolling, "History runs its own loop")
        XCTAssertEqual(overviewRuns(), 1)

        vm.analyticsHistory.remove(projectID)
        await until { overviewRuns() == 2 && center.isPolling && coach.isPolling }
        XCTAssertEqual(overviewRuns(), 2, "back from History the overview reloads")
        XCTAssertTrue(coach.isPolling)
        XCTAssertFalse(center.history.isPolling, "History's loop stops with the screen")
    }

    // MARK: - History import (#849)

    func testImportLine() throws {
        func line(_ state: String, _ files: Int, _ locale: String = "en_US") throws -> String? {
            let importState = try XCTUnwrap(Self.importOverview(state: state, files: files).importState)
            return AgentAnalyticsFormat.importLine(importState, locale: Locale(identifier: locale))
        }
        XCTAssertNil(try line("done", 1234))
        XCTAssertEqual(try line("loading", 1234), "Loading history — 1,234 files so far")
        XCTAssertEqual(try line("not_started", 0), "Loading history — 0 files so far")
        XCTAssertEqual(try line("loading", 1234, "de_DE"), "Loading history — 1.234 files so far")
        XCTAssertEqual(try line("waiting_for_move", 0),
                       "History not moved yet — restart the daemon or run watchtower agents scan")
    }

    /// Before the move the pane shows a warning, not a loading line that never moves.
    func testOverviewShowsTheMoveWarning() throws {
        let all = try texts(overviewView(.overview(Self.importOverview(state: "waiting_for_move"), staleError: nil)))
        XCTAssertTrue(all.contains("History not moved yet — restart the daemon or run watchtower agents scan"), "\(all)")
        XCTAssertFalse(all.contains { $0.hasPrefix("Loading history") }, "\(all)")
        let state = try XCTUnwrap(Self.importOverview(state: "waiting_for_move").importState)
        XCTAssertTrue(AgentAnalyticsFormat.isImportWarning(state))
        XCTAssertFalse(AgentAnalyticsFormat.isImportWarning(try XCTUnwrap(Self.importOverview(state: "loading").importState)))
    }

    /// The loading line sits above the overview until the import is done;
    /// an older binary that sends no `import` shows none.
    func testOverviewShowsTheLoadingLineUntilDone() throws {
        func lines(_ overview: AgentReportOverview) throws -> [String] {
            try texts(overviewView(.overview(overview, staleError: nil)))
        }
        XCTAssertTrue(try lines(Self.overview()).contains("Loading history — 2 files so far"))   // the Go fixture
        XCTAssertTrue(try lines(Self.importOverview(state: "loading", files: 1234))
            .contains("Loading history — \(1234.formatted()) files so far"))
        XCTAssertTrue(try lines(Self.importOverview(state: "not_started")).contains("Loading history — 0 files so far"))
        for state in ["done", nil] as [String?] {
            let all = try lines(Self.importOverview(state: state, files: 1234))
            XCTAssertFalse(all.contains { $0.hasPrefix("Loading history") }, "\(String(describing: state)): \(all)")
        }
    }

    // MARK: - Colours

    /// "You" has its own colour, not the orange of the pane's error lines,
    /// and no two categories share one.
    func testOwnerColourIsNotTheErrorOrange() {
        XCTAssertNotEqual(AgentTimeCategory.owner.color, .orange)
        let colours = [AgentTimeCategory.model, .tool, .background, .owner, .away].map(\.color)
        XCTAssertEqual(Set(colours.map(\.description)).count, colours.count)
    }

    /// The time bar draws its colours in both appearances (not the window's
    /// background, not transparent).
    func testTimeBarRendersInLightAndDark() throws {
        let probe = ViewRenderProbe(size: NSSize(width: 200, height: 20))
        let bar = AgentAnalyticsTimeBar(time: try Self.overview().time)
        for name in [NSAppearance.Name.aqua, .darkAqua] {
            let appearance = try XCTUnwrap(NSAppearance(named: name))
            let bitmap = try probe.render(bar, appearance)
            let pixel = try probe.pixel(bitmap, x: 10, y: 10)
            XCTAssertEqual(pixel.alpha, 255, "\(name.rawValue): \(pixel)")
            let background = appearance.name == .darkAqua ? 30 : 236
            XCTAssertFalse(pixel.red == pixel.green && pixel.green == pixel.blue && abs(pixel.red - background) < 20,
                           "\(name.rawValue): \(pixel) looks like the background")
        }
    }

    // MARK: - Agent filter (#1517)

    /// The header reads the filter off the report: a Codex report under the
    /// Codex filter is current and keeps its picker; under All it is the old
    /// answer ("Updating…").
    func testCodexFilterHeader() throws {
        var json = try XCTUnwrap(JSONSerialization.jsonObject(with: Self.fixture("agent-report-overview")) as? [String: Any])
        json["agent"] = "codex"
        json["agent_filter"] = nil
        let codex = try JSONDecoder().decode(AgentReportOverview.self, from: JSONSerialization.data(withJSONObject: json))
        XCTAssertEqual(AgentAnalyticsFormat.agent(of: codex), .kind(.codex))

        func view(_ agent: AgentAnalyticsCenter.Agent) -> AgentAnalyticsOverviewView {
            AgentAnalyticsOverviewView(state: .overview(codex, staleError: nil), period: .constant(.week),
                                       agent: .constant(agent), actions: AnalyticsActionLog().actions)
        }
        // ViewInspector matches a generic view by its name only, so the
        // agent picker is found by its tooltip, not its type.
        func picker(_ view: AgentAnalyticsOverviewView) throws -> InspectableView<ViewType.ClassifiedView> {
            try view.inspect().find { (try? $0.help().string()) == AgentAnalyticsFormat.agentHelp }
        }
        let current = view(.kind(.codex))
        XCTAssertThrowsError(try current.inspect().find(text: "Updating…"))
        XCTAssertNoThrow(try picker(current), "a chosen filter keeps its picker")
        let stale = view(.all)
        XCTAssertNoThrow(try stale.inspect().find(text: "Updating…"))
        XCTAssertThrowsError(try picker(stale), "All with one agent in the period: no picker")

        json["agent"] = "gemini"
        let unknown = try JSONDecoder().decode(AgentReportOverview.self, from: JSONSerialization.data(withJSONObject: json))
        XCTAssertEqual(AgentAnalyticsFormat.agent(of: unknown), .all, "a kind this build does not know reads as All")
    }

    /// AppState wires the center's refusal to the view model: the
    /// workbench's filter entry goes, so the pane shows All.
    func testAgentRefusalResetsTheViewModelFilter() async throws {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        let defaults = try XCTUnwrap(UserDefaults(suiteName: "AgentRefusal-\(UUID().uuidString)"))
        let vm = WorkbenchesViewModel(dbPool: pool, cli: nil, defaults: defaults)
        let appState = AppState()
        appState.replaceAgentAnalytics(cliRunner: RefusingAgentRunner(), workbenches: vm)
        let center = try XCTUnwrap(vm.agentAnalytics)
        defer { center.stop(); vm.coach?.stop() }

        vm.analyticsAgent[3] = .kind(.codex)
        center.show(workbench: 3, period: .week, agent: .kind(.codex))
        let deadline = Date().addingTimeInterval(5)
        while vm.analyticsAgent[3] != nil, Date() < deadline { try await Task.sleep(for: .milliseconds(5)) }
        XCTAssertNil(vm.analyticsAgent[3])
        XCTAssertNotNil(center.overviews[3]?.error)
    }

    /// An older CLI's refusal of `--agent` lands on the report's error line,
    /// which offers Retry.
    func testErrorLineOffersRetry() throws {
        let log = AnalyticsActionLog()
        let stale = AgentAnalyticsOverviewView(
            state: .overview(try Self.overview(), staleError: "Error: unknown flag: --agent"),
            period: .constant(.week), actions: log.actions)
        try stale.inspect().find(button: "Retry").tap()
        let failed = AgentAnalyticsOverviewView(
            state: .failed("Error: unknown flag: --agent"), period: .constant(.week), actions: log.actions)
        try failed.inspect().find(button: "Retry").tap()
        XCTAssertEqual(log.retries, 2)
    }

    // MARK: - Coach sections (#1120)

    nonisolated static func coachFixture(_ name: String) -> Data { fixture(name) }

    private func loadedCoach() async -> CoachCenter {
        let coach = CoachCenter(runner: CoachFixtureRunner(), interval: .seconds(3600))
        coach.show(workbench: 3, period: .week)
        let deadline = Date().addingTimeInterval(5)
        while coach.status[3]?.value == nil || coach.proposals?.value == nil, Date() < deadline {
            try? await Task.sleep(for: .milliseconds(5))
        }
        return coach
    }

    func testCoachSectionsShownWhenOn() async throws {
        let coach = await loadedCoach()
        defer { coach.stop() }
        let view = AgentAnalyticsOverviewView(
            state: .overview(try Self.overview(), staleError: nil), period: .constant(.week),
            actions: AnalyticsActionLog().actions, coach: coach, workbench: 3)
        let all = try texts(view)
        for title in ["How it's going", "Proposed edits", "Accepted edits", "Statistics"] {
            XCTAssertTrue(all.contains(title), "\(title) missing in \(all)")
        }
        XCTAssertTrue(all.contains("Run the linter before finishing"))
        XCTAssertTrue(all.contains("Allow go test"), "the accepted row")
    }

    func testCoachSectionsHiddenWhenOff() async throws {
        let coach = await loadedCoach()
        defer { coach.stop() }
        let view = AgentAnalyticsOverviewView(
            state: .off(enabling: false, error: nil), period: .constant(.week),
            actions: AnalyticsActionLog().actions, coach: coach, workbench: 3)
        let all = try texts(view)
        XCTAssertFalse(all.contains("Proposed edits"))
        XCTAssertFalse(all.contains("How it's going"))
        XCTAssertTrue(all.contains("Turn On"))
    }

    func testAllowRuleCardHasNoEdit() async throws {
        let coach = await loadedCoach()
        defer { coach.stop() }
        let all = try XCTUnwrap(coach.proposals?.value)
        let session = try XCTUnwrap(all.first { $0.destination == "session" })
        let allow = try XCTUnwrap(all.first { $0.destination == "claude_settings_allow" })
        func labels(_ proposal: CoachProposal) throws -> [String] {
            let actions = CoachActions(openAsk: { _ in }, openTerminalSession: { _ in }, scrollToStatistics: {})
            let card = CoachProposalCardView(proposal: proposal, isFirst: true, coach: coach, actions: actions) {}
            return try card.inspect().findAll(ViewType.Button.self).map { try $0.labelView().text().string() }
        }
        // The card lays its verbs out twice inside `ViewThatFits` (one line, or
        // stacked in a narrow panel), so the inspector sees each button per layout.
        XCTAssertTrue(try labels(session).contains("Edit…"))
        XCTAssertFalse(try labels(allow).contains("Edit…"))
        XCTAssertTrue(try labels(allow).contains("Accept"))
    }

    func testCoachTilesAndTones() throws {
        let status = try JSONDecoder().decode(CoachStatus.self, from: Self.fixture("coach-status"))
        let tiles = CoachTiles.make(status)
        XCTAssertEqual(tiles.map(\.title), ["Corrections per task", "Per task", "You in the loop", "Review findings"])
        XCTAssertEqual(tiles[0].value, "2.1")
        XCTAssertEqual(tiles[1].value, "$4.50", "hours unknown: the cost alone")
        XCTAssertEqual(tiles[2].value, "22%")
        XCTAssertEqual(CoachTiles.hours(1.6667), "1h 40m")
    }

    func testPreviousPeriodLabel() throws {
        let json = try Self.unmeasuredJSON()
        var copy = json
        copy["since"] = "2026-10-21T00:00:00Z"
        copy["until"] = "2026-10-28T00:00:00Z"
        let overview = try JSONDecoder().decode(AgentReportOverview.self,
                                                from: JSONSerialization.data(withJSONObject: copy))
        let utc = try XCTUnwrap(TimeZone(identifier: "UTC"))
        XCTAssertEqual(AgentAnalyticsFormat.previousPeriodLabel(overview, timeZone: utc), "Oct 14 – Oct 21")
    }

    func testEvidenceTargetPerKind() {
        func target(_ kind: String, _ ref: String) -> CoachEvidenceTarget {
            let json = Data(#"{"kind":"\#(kind)","ref":"\#(ref)"}"#.utf8)
            guard let item = try? JSONDecoder().decode(CoachEvidence.self, from: json) else { return .text("undecodable") }
            return CoachEvidenceTarget.of(item)
        }
        XCTAssertEqual(target("ask", "ask:581#a"), .ask(581))
        XCTAssertEqual(target("session", "s12"), .terminalSession(12))
        XCTAssertEqual(target("session", "sess-x"), .text("session"))
        XCTAssertEqual(target("hint", "hint:H1@wb3"), .statistics)
        XCTAssertEqual(target("review_round", "round:4"), .text("review round"))
        XCTAssertEqual(target("chat", "c9"), .text("chat"))
        XCTAssertEqual(target("suggestion", "sg:2"), .text("suggestion"))
    }

    // MARK: - Spend (#3124)

    /// An older CLI sends no `spend`: none of the new cards (F9).
    func testNoSpendShowsNoneOfTheNewCards() throws {
        var json = try XCTUnwrap(JSONSerialization.jsonObject(with: Self.fixture("agent-report-overview")) as? [String: Any])
        json["spend"] = nil
        let old = try JSONDecoder().decode(AgentReportOverview.self, from: JSONSerialization.data(withJSONObject: json))
        let view = overviewView(.overview(old, staleError: nil))
        XCTAssertThrowsError(try view.inspect().find(AgentAnalyticsSpendView.self))
        XCTAssertThrowsError(try view.inspect().find(AgentAnalyticsWatchtowerCostView.self))
    }

    func testSpendShowsTheNewCards() throws {
        let view = overviewView(.overview(try Self.overview(), staleError: nil))
        XCTAssertNoThrow(try view.inspect().find(AgentAnalyticsSpendView.self))
        XCTAssertNoThrow(try view.inspect().find(AgentAnalyticsWatchtowerCostView.self))
    }

    func testHistoryButtonOpensHistory() throws {
        let log = AnalyticsActionLog()
        try overviewView(.overview(try Self.overview(), staleError: nil), log: log).inspect().find(button: "History…").tap()
        XCTAssertEqual(log.histories, 1)
    }

    /// The Context block with a Bash growth row split in two, with costs.
    private static func bashContext() throws -> AgentContextReport {
        let json = #"""
        {"facts_sessions":2,"sessions":2,
         "baseline":{"tokens":9000,"parts":[{"part":"instructions","tokens":9000,"share":1,"cost_usd":2.0}]},
         "growth":[{"source":"Bash","tokens":45600000,"share":0.8,"cost_usd":3.25,
                    "split":[{"kind":"code_read","tokens":31400000,"cost_usd":2.25},
                             {"kind":"other","tokens":14200000,"cost_usd":1.0}]},
                   {"source":"Read","tokens":11400000,"share":0.2,"cost_usd":0.75}]}
        """#
        return try JSONDecoder().decode(AgentContextReport.self, from: Data(json.utf8))
    }

    /// The picker's choice, kept where the test can read it back.
    private final class UnitBox {
        var unit = AgentAnalyticsContextView.Unit.tokens
    }

    /// One hosted block: tapping Cost on its own picker flips the Bash row
    /// (and the totals) from tokens to dollars.
    func testContextSwitchFlipsTheBashRowFromTokensToCost() throws {
        let box = UnitBox()
        let view = AgentAnalyticsContextView(
            context: try Self.bashContext(), actions: AnalyticsActionLog().actions,
            unitBinding: Binding(get: { box.unit }, set: { box.unit = $0 })
        )
        let tokens = try texts(view)
        for line in ["Bash", "45.6M", "code read (cat, sed, grep, …)", "31.4M", "tests, builds, git", "14.2M",
                     "At session start · 9.0k", "Growth during sessions · 57.0M"] {
            XCTAssertTrue(tokens.contains(line), "\(line): \(tokens)")
        }
        XCTAssertFalse(tokens.contains("$3.25"), "\(tokens)")
        let picker = try view.inspect().find(KitSegmentedPicker<AgentAnalyticsContextView.Unit>.self)
        try picker.find(ViewType.Toggle.self) { (try? $0.find(text: "Cost")) != nil }.tap()
        XCTAssertEqual(box.unit, .cost)
        let cost = try texts(view)
        for line in ["Bash", "$3.25", "81%", "$2.25", "56%", "$1.00", "25%",
                     "Baseline content cost this period · $2.00", "Growth during sessions · $4.00"] {
            XCTAssertTrue(cost.contains(line), "\(line): \(cost)")
        }
        XCTAssertFalse(cost.contains("45.6M"), "\(cost)")
    }

    /// Rows that all cost $0 (a model with no price) offer no Cost switch:
    /// the block stays in Tokens instead of reading "$0.00".
    func testZeroCostContextOffersNoCostSwitch() throws {
        let context = try JSONDecoder().decode(AgentContextReport.self, from: Data(#"""
        {"facts_sessions":2,"sessions":2,
         "baseline":{"tokens":9000,"parts":[{"part":"instructions","tokens":9000,"share":1,"cost_usd":0}]},
         "growth":[{"source":"Read","tokens":500,"share":1,"cost_usd":0}]}
        """#.utf8))
        XCTAssertFalse(AgentAnalyticsContextView.hasCosts(context))
        let view = AgentAnalyticsContextView(context: context, actions: AnalyticsActionLog().actions)
        XCTAssertThrowsError(try view.inspect().find(KitSegmentedPicker<AgentAnalyticsContextView.Unit>.self))
        let all = try texts(view)
        XCTAssertFalse(all.contains { $0.contains("$0.00") }, "\(all)")
        let priced = AgentAnalyticsContextView(context: try Self.bashContext(), actions: AnalyticsActionLog().actions)
        XCTAssertNoThrow(try priced.inspect().find(KitSegmentedPicker<AgentAnalyticsContextView.Unit>.self),
                         "a priced report keeps the switch")
    }

    /// Cost picked on a priced period, then a refresh brings an all-$0
    /// report: the hidden picker's Cost no longer applies, rows read tokens.
    func testCostPickedEarlierFallsBackToTokensOnAnUnpricedReport() throws {
        let box = UnitBox()
        box.unit = .cost
        let binding = Binding(get: { box.unit }, set: { box.unit = $0 })
        let priced = try texts(AgentAnalyticsContextView(
            context: try Self.bashContext(), actions: AnalyticsActionLog().actions, unitBinding: binding
        ))
        XCTAssertTrue(priced.contains("$3.25"), "\(priced)")
        let zero = try JSONDecoder().decode(AgentContextReport.self, from: Data(#"""
        {"facts_sessions":2,"sessions":2,
         "baseline":{"tokens":9000,"parts":[{"part":"instructions","tokens":9000,"share":1,"cost_usd":0}]},
         "growth":[{"source":"Read","tokens":500,"share":1,"cost_usd":0}]}
        """#.utf8))
        let refreshed = try texts(AgentAnalyticsContextView(
            context: zero, actions: AnalyticsActionLog().actions, unitBinding: binding
        ))
        XCTAssertFalse(refreshed.contains { $0.contains("$0.00") }, "\(refreshed)")
        XCTAssertTrue(refreshed.contains("At session start · 9.0k"), "\(refreshed)")
        XCTAssertTrue(refreshed.contains("Growth during sessions · 500"), "\(refreshed)")
    }

    /// Cost ranks the growth money-first; Tokens keeps the token order.
    func testCostModeRanksGrowthByCost() throws {
        let growth = try JSONDecoder().decode([AgentGrowthRow].self, from: Data(#"""
        [{"source":"Read","tokens":100,"share":0.67,"cost_usd":1.0},
         {"source":"Grep","tokens":50,"share":0.33,"cost_usd":5.0}]
        """#.utf8))
        XCTAssertEqual(AgentAnalyticsContextView.growthLines(growth, unit: .tokens).map(\.id), ["Read", "Grep"])
        XCTAssertEqual(AgentAnalyticsContextView.growthLines(growth, unit: .cost).map(\.id), ["Grep", "Read"])
    }

    /// The Bash split's bars share the scale of every other growth row.
    func testBashSplitBarsUseTheBlockScale() throws {
        let lines = AgentAnalyticsContextView.growthLines(try XCTUnwrap(Self.bashContext().growth), unit: .tokens)
        let bash = try XCTUnwrap(lines.first { $0.id == "Bash" })
        let view = AgentGrowthLineView(line: bash, largest: 99, initiallyOpen: true)
        let rows = try view.inspect().findAll(AgentGrowthRowView.self).map { try $0.actualView() }
        XCTAssertEqual(Set(rows.map(\.name)), ["Bash", "code read (cat, sed, grep, …)", "tests, builds, git"])
        XCTAssertEqual(Set(rows.map(\.largest)), [99])
    }

    /// In Cost the baseline bar's segments are as wide as the legend's
    /// dollar shares.
    func testBaselineBarWidthsFollowTheUnit() {
        let parts = [AgentBaselinePart(key: "tools", label: "Tool schemas", tokens: 900, share: 0.9, costUSD: 1),
                     AgentBaselinePart(key: "system", label: "System prompt", tokens: 100, share: 0.1, costUSD: 3)]
        XCTAssertEqual(AgentBaselineBar(parts: parts, unit: .tokens).share(parts[1]), 0.1, accuracy: 1e-9)
        XCTAssertEqual(AgentBaselineBar(parts: parts, unit: .cost).share(parts[1]), 0.75, accuracy: 1e-9)
    }

    /// Cost mode keeps the parts largest by cost: one 6th by tokens but
    /// 1st by cost stays its own row instead of folding into "N more".
    func testBaselineFoldRanksByTheUnit() throws {
        let parts = try JSONDecoder().decode([AgentPartShare].self, from: Data(#"""
        [{"part":"tools","tokens":600,"share":0.3,"cost_usd":0.1},
         {"part":"system","tokens":500,"share":0.25,"cost_usd":0.1},
         {"part":"claude_md","tokens":400,"share":0.2,"cost_usd":0.1},
         {"part":"skills","tokens":300,"share":0.15,"cost_usd":0.1},
         {"part":"mcp","tokens":150,"share":0.075,"cost_usd":0.1},
         {"part":"memory","tokens":50,"share":0.025,"cost_usd":9.0}]
        """#.utf8))
        let byTokens = AgentBaselinePart.fold(parts, unit: .tokens)
        XCTAssertFalse(byTokens.contains { $0.key == "memory" }, "\(byTokens.map(\.key))")
        XCTAssertEqual(byTokens.last?.label, "1 more")
        let byCost = AgentBaselinePart.fold(parts, unit: .cost)
        XCTAssertEqual(byCost.first?.key, "memory", "\(byCost.map(\.key))")
        XCTAssertEqual(byCost.last?.label, "1 more")
    }

    func testHistoryButtonHiddenWithoutAnAction() throws {
        var actions = AnalyticsActionLog().actions
        actions.openHistory = nil
        let view = AgentAnalyticsOverviewView(state: .overview(try Self.overview(), staleError: nil),
                                              period: .constant(.week), actions: actions)
        XCTAssertThrowsError(try view.inspect().find(button: "History…"))
    }

    /// An older CLI sends no costs: no switch.
    func testContextSwitchHiddenWithoutCosts() throws {
        let actions = AnalyticsActionLog().actions
        let withCost = AgentAnalyticsContextView(context: try Self.bashContext(), actions: actions)
        XCTAssertNoThrow(try withCost.inspect().find(KitSegmentedPicker<AgentAnalyticsContextView.Unit>.self))
        let old = try JSONDecoder().decode(AgentContextReport.self, from: Data(#"""
        {"facts_sessions":2,"sessions":2,"growth":[{"source":"Read","tokens":50,"share":1}]}
        """#.utf8))
        let without = AgentAnalyticsContextView(context: old, actions: actions)
        XCTAssertThrowsError(try without.inspect().find(KitSegmentedPicker<AgentAnalyticsContextView.Unit>.self))
    }
}
