import SwiftUI
import ViewInspector
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore

@MainActor
final class AgentAnalyticsHistoryViewTests: XCTestCase {
    private typealias Kind = AgentAnalyticsHistoryView.Kind

    /// One bucket as the CLI writes it.
    private struct Bucket {
        var start = "2026-12-01"
        var sessions = 0
        var work = 0.0
        var tooling = 0.0
        var ownAI: Double? = 0

        var json: String {
            let own = ownAI.map { "\($0)" } ?? "null"
            return """
            {"start":"\(start)","sessions":\(sessions),
             "cost":{"work":\(work),"instructions":0,"tooling":\(tooling),"output":0,"not_measured":0},
             "own_ai_usd":\(own),"cost_per_session":\(sessions > 0 ? (work + tooling) / Double(sessions) : 0)}
            """
        }
    }

    private func history(_ buckets: [Bucket], workbench: Int64? = nil, markers: String = "[]") throws -> AgentHistory {
        let agents = buckets.reduce(0) { $0 + $1.work + $1.tooling }
        let work = buckets.reduce(0) { $0 + $1.work }
        let own = workbench == nil ? "\(buckets.reduce(0) { $0 + ($1.ownAI ?? 0) })" : "null"
        let json = """
        {"by":"day","agent":"all","workbench":\(workbench.map { "\($0)" } ?? "null"),
         "from":"2026-11-17","to":"2026-12-16",
         "buckets":[\(buckets.map(\.json).joined(separator: ","))],
         "totals":{"agents_usd":\(agents),"own_ai_usd":\(own),
                   "avg_per_bucket":\(buckets.isEmpty ? 0 : agents / Double(buckets.count)),
                   "work_share":\(agents > 0 ? work / agents : 0)},
         "markers":\(markers)}
        """
        return try JSONDecoder().decode(AgentHistory.self, from: Data(json.utf8))
    }

    func testEmptyHistoryShowsEmptyState() throws {
        let empty = try history((0..<30).map { _ in Bucket() })
        let view = AgentAnalyticsHistoryContent(history: empty, by: .day, oneWorkbench: false)

        XCTAssertNoThrow(try view.inspect().find(text: AgentAnalyticsHistoryView.emptyTitle))
        XCTAssertThrowsError(try view.inspect().find(text: "Cost per session"))

        let tiles = AgentAnalyticsHistoryView.tiles(empty, shown: Set(Kind.allCases), by: .day)
        XCTAssertEqual(tiles.agents, "$0")
        XCTAssertEqual(tiles.ownAI, "$0")
        XCTAssertEqual(tiles.average, "$0")
        XCTAssertEqual(tiles.workShare, "0%")
        for value in [tiles.agents, tiles.ownAI, tiles.average, tiles.workShare] {
            XCTAssertFalse(value.lowercased().contains("nan"), value)
            XCTAssertFalse(value.lowercased().contains("inf"), value)
        }
    }

    func testHidingATypeRescalesTheChartAndTheTiles() throws {
        let data = try history([
            Bucket(start: "2026-12-01", sessions: 2, work: 3, tooling: 1, ownAI: 0.5),
            Bucket(start: "2026-12-02", sessions: 1, work: 0, tooling: 2, ownAI: 0)
        ])
        let all = Set(Kind.allCases)
        XCTAssertEqual(AgentAnalyticsHistoryView.yMax(data, shown: all), 4.5, accuracy: 1e-9)

        var noWork = all
        noWork.remove(.work)
        // The tallest bar without Work: 1 + 0.5 against 2.
        XCTAssertEqual(AgentAnalyticsHistoryView.yMax(data, shown: noWork), 2, accuracy: 1e-9)

        let tiles = AgentAnalyticsHistoryView.tiles(data, shown: noWork, by: .day)
        XCTAssertEqual(tiles.agents, "$3.00")
        XCTAssertEqual(tiles.workShare, "0%")
        // (3 agents + 0.5 own AI) / 2 days.
        XCTAssertEqual(tiles.average, "$1.75")

        let none = Set<Kind>()
        XCTAssertEqual(AgentAnalyticsHistoryView.yMax(data, shown: none), 0)
        XCTAssertEqual(AgentAnalyticsHistoryView.tiles(data, shown: none, by: .day).ownAI, "—")
    }

    func testOwnAIToggleIsOffForOneWorkbench() throws {
        let one = try history([Bucket(sessions: 1, work: 1, ownAI: nil)], workbench: 7)
        let own = try XCTUnwrap(AgentAnalyticsHistoryView.legend(one, oneWorkbench: true).first { $0.kind == .ownAI })
        XCTAssertFalse(own.isEnabled)
        XCTAssertEqual(own.help, "only for all workbenches")
        XCTAssertEqual(AgentAnalyticsHistoryView.tiles(one, shown: Set(Kind.allCases), by: .day).ownAI, "—")

        let all = try history([Bucket(sessions: 1, work: 1, ownAI: 0.25)])
        let shared = try XCTUnwrap(AgentAnalyticsHistoryView.legend(all, oneWorkbench: false).first { $0.kind == .ownAI })
        XCTAssertTrue(shared.isEnabled)

        let view = AgentAnalyticsHistoryContent(history: one, by: .day, oneWorkbench: true)
        let button = try view.inspect().find(button: Kind.ownAI.title)
        XCTAssertTrue(button.isDisabled())
        XCTAssertNoThrow(try view.inspect().find(text: "only for all workbenches"), "a visible caption, not only help")
    }

    /// "of all AI spend" divides by every agent's spend plus own AI from the
    /// range's totals, whatever the legend hides.
    func testOwnAIShareReadsTheTotalsWhateverIsHidden() throws {
        let data = try history([
            Bucket(start: "2026-12-01", sessions: 2, work: 3, tooling: 1, ownAI: 0.5),
            Bucket(start: "2026-12-02", sessions: 1, work: 0, tooling: 2, ownAI: 0.5)
        ])
        let expected = "\(AgentAnalyticsFormat.share(1.0 / (6 + 1))) of all AI spend"
        let all = Set(Kind.allCases)
        XCTAssertEqual(AgentAnalyticsHistoryView.tiles(data, shown: all, by: .day).ownAIShare, expected)
        var noWork = all
        noWork.remove(.work)
        noWork.remove(.tooling)
        XCTAssertEqual(AgentAnalyticsHistoryView.tiles(data, shown: noWork, by: .day).ownAIShare, expected)
    }

    /// The line breaks where buckets have no priced sessions; the tooltip
    /// lists the shown types and never prints $0.00 for unpriced sessions;
    /// changes in one bucket share one numbered rule.
    func testRunsTooltipAndMarkerGroups() throws {
        let data = try history([
            Bucket(start: "2026-12-01", sessions: 1, work: 1),
            Bucket(start: "2026-12-02", sessions: 1, tooling: 2),
            Bucket(start: "2026-12-03"),
            Bucket(start: "2026-12-04", sessions: 2, work: 2, ownAI: 0.5),
            Bucket(start: "2026-12-05", sessions: 3)
        ], markers: """
        [{"at":"2026-12-02T09:00:00+03:00","kind":"coach","label":"a",
          "before":{"sessions":0,"median_cost":0},"after":{"sessions":0,"median_cost":0},"effect_pct":null},
         {"at":"2026-12-02T18:00:00+03:00","kind":"coach","label":"b",
          "before":{"sessions":0,"median_cost":0},"after":{"sessions":0,"median_cost":0},"effect_pct":null},
         {"at":"2026-12-04T09:00:00+03:00","kind":"coach","label":"c",
          "before":{"sessions":0,"median_cost":0},"after":{"sessions":0,"median_cost":0},"effect_pct":null}]
        """)
        XCTAssertEqual(AgentAnalyticsHistoryView.perSessionRuns(data).map { $0.map(\.start) },
                       [["2026-12-01", "2026-12-02"], ["2026-12-04"]])

        let groups = AgentAnalyticsHistoryView.markerGroups(data)
        XCTAssertEqual(groups.map(\.start), ["2026-12-02", "2026-12-04"])
        XCTAssertEqual(groups.map(\.label), ["1,2", "3"])

        typealias Line = AgentAnalyticsHistoryView.TooltipLine
        let all = Set(Kind.allCases)
        XCTAssertEqual(AgentAnalyticsHistoryView.tooltipLines(data.buckets[3], shown: all), [
            Line(title: "Work", value: "$2.00"),
            Line(title: "Watchtower's own AI", value: "$0.50"),
            Line(title: "Total", value: "$2.50")
        ])
        var noOwn = all
        noOwn.remove(.ownAI)
        XCTAssertEqual(AgentAnalyticsHistoryView.tooltipLines(data.buckets[3], shown: noOwn).last,
                       Line(title: "Total", value: "$2.00"), "the total follows the legend")
        let unpriced = AgentAnalyticsHistoryView.tooltipLines(data.buckets[4], shown: all)
        XCTAssertEqual(unpriced, [Line(title: "Agents", value: "\(AgentAnalyticsSpendView.priceUnknown) (3 sessions)")])
        XCTAssertFalse(unpriced.contains { $0.value.contains("$0") })
        let ownOnly = AgentAnalyticsHistoryView.tooltipLines(data.buckets[4], shown: [.ownAI])
        XCTAssertFalse(ownOnly.contains { $0.title == "Agents" }, "no price warning with every agent type hidden")
        XCTAssertFalse(ownOnly.contains { $0.value.contains("$0") })
    }

    /// Sessions whose calls had no price sum to $0: the screen says the
    /// price is unknown, never "$0.00", and the cost-per-session line skips
    /// them.
    func testUnpricedHistoryNeverShowsZeroDollars() throws {
        let data = try history([
            Bucket(start: "2026-12-01", sessions: 3),
            Bucket(start: "2026-12-02", sessions: 2, work: 4)
        ])
        let unpriced = try history([Bucket(start: "2026-12-01", sessions: 3)])

        let tiles = AgentAnalyticsHistoryView.tiles(unpriced, shown: Set(Kind.allCases), by: .day)
        XCTAssertEqual(tiles.agents, AgentAnalyticsSpendView.priceUnknown)
        XCTAssertNotEqual(tiles.average, "$0.00")
        XCTAssertEqual(AgentAnalyticsHistoryView.perSessionRuns(data).map { $0.map(\.start) }, [["2026-12-02"]])
        XCTAssertTrue(AgentAnalyticsHistoryView.perSessionRuns(unpriced).isEmpty)

        let view = AgentAnalyticsHistoryContent(history: unpriced, by: .day, oneWorkbench: false)
        XCTAssertThrowsError(try view.inspect().find(text: AgentAnalyticsHistoryView.emptyTitle))
        XCTAssertThrowsError(try view.inspect().find(text: "$0.00"))
    }

    func testTuningEffectWording() throws {
        let markers = """
        [{"at":"2026-12-06T10:00:00+03:00","kind":"coach","label":"global: Keep answers short",
          "before":{"sessions":5,"median_cost":2},"after":{"sessions":5,"median_cost":1.5},"effect_pct":-25},
         {"at":"2026-12-15T10:00:00+03:00","kind":"coach","label":"Read files with a line range",
          "before":{"sessions":4,"median_cost":1.5},"after":{"sessions":3,"median_cost":1},"effect_pct":null},
         {"at":"2026-12-16T10:00:00+03:00","kind":"coach","label":"global: Skip the recap",
          "before":{"sessions":6,"median_cost":1},"after":{"sessions":1,"median_cost":1},"effect_pct":null},
         {"at":"2026-12-16T11:00:00+03:00","kind":"coach","label":"global: Drop the preamble",
          "before":{"sessions":6,"median_cost":0},"after":{"sessions":7,"median_cost":1},"effect_pct":null}]
        """
        let data = try history([Bucket(sessions: 1, work: 1)], markers: markers)
        XCTAssertEqual(AgentAnalyticsHistoryView.effect(data.markers[0]), "▼ 25% per session")
        XCTAssertEqual(AgentAnalyticsHistoryView.effect(data.markers[1]), "too early to tell (3 sessions after)")
        XCTAssertEqual(AgentAnalyticsHistoryView.effect(data.markers[2]), "too early to tell (1 session after)")
        XCTAssertEqual(AgentAnalyticsHistoryView.effect(data.markers[3]), "— (before median is $0)",
                       "a zero baseline is not \"too early to tell\"")

        let view = AgentAnalyticsHistoryContent(history: data, by: .day, oneWorkbench: false)
        XCTAssertNoThrow(try view.inspect().find(text: "Did the tuning help?"))
        XCTAssertNoThrow(try view.inspect().find(text: "▼ 25% per session"))
    }
}
