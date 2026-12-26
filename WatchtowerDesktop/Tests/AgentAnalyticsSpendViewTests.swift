import XCTest
import SwiftUI
import ViewInspector
@testable import WatchtowerDesktop
import WatchtowerCore

/// The Analytics pane's spend cards (#3124): where the money goes, the
/// cache written again and what Watchtower itself costs, on synthetic data.
@MainActor
final class AgentAnalyticsSpendViewTests: XCTestCase {
    private static func spend(
        work: Double = 4,
        instructions: Double = 2,
        tooling: Double = 1,
        output: Double = 3,
        notMeasured: Double = 0,
        cacheWrites: String = #"[{"reason":"new_content","writes":40,"tokens":120000,"cost_usd":1.5}]"#,
        toolsUSD: Double = 0.6,
        briefUSD: Double = 0.4,
        share: Double = 0.1,
        ownAI: String = #"{"usd":1.25,"agents_all_usd":15.5,"share":0.0746,"since":"2026-10-01"}"#
    ) throws -> AgentSpend {
        let json = """
        {"categories":{"work":\(work),"instructions":\(instructions),"tooling":\(tooling),"output":\(output),
          "not_measured":\(notMeasured)},
         "cache_writes":\(cacheWrites),
         "watchtower":{"tools_usd":\(toolsUSD),"brief_usd":\(briefUSD),"share":\(share),
           "weekly_share":[{"week":"2026-09-28","share":0.12},{"week":"2026-10-05","share":0.1}],
           "own_ai":\(ownAI)}}
        """
        return try JSONDecoder().decode(AgentSpend.self, from: Data(json.utf8))
    }

    private func texts(_ view: some View) throws -> [String] {
        try view.inspect().findAll(ViewType.Text.self).map { try $0.string() }
    }

    // MARK: - Where the money goes

    func testCategoriesLegendOrderWorkOutputInstructionsTooling() throws {
        let slices = AgentAnalyticsSpendView.slices(try Self.spend().categories)
        XCTAssertEqual(slices.map(\.label), ["Work", "Output", "Instructions", "Tooling"])
        let all = try texts(AgentAnalyticsSpendView(spend: try Self.spend(), totalCost: 10))
        let order = ["Work", "Output", "Instructions", "Tooling"].compactMap { all.firstIndex(of: $0) }
        XCTAssertEqual(order.count, 4, "\(all)")
        XCTAssertEqual(order, order.sorted(), "legend order: \(all)")
        XCTAssertTrue(all.contains("$4.00 · 40%"), "\(all)")
        XCTAssertTrue(all.contains("$10.00"), "the total in the middle: \(all)")
    }

    func testNotMeasuredHiddenAtZero() throws {
        let all = try texts(AgentAnalyticsSpendView(spend: try Self.spend(notMeasured: 0), totalCost: 10))
        XCTAssertFalse(all.contains("Not measured"), "\(all)")
        XCTAssertFalse(AgentAnalyticsSpendView.slices(try Self.spend().categories).contains { $0.key == "not_measured" })
    }

    func testNotMeasuredShownAboveZero() throws {
        let spend = try Self.spend(notMeasured: 0.5)
        XCTAssertEqual(AgentAnalyticsSpendView.slices(spend.categories).last?.label, "Not measured")
        let all = try texts(AgentAnalyticsSpendView(spend: spend, totalCost: 10.5))
        XCTAssertTrue(all.contains("Not measured"), "\(all)")
    }

    // MARK: - Cache written again

    func testCacheColumnsKeepTheSpecOrderAndHidePrefixChangedAtZero() throws {
        let rows = """
        [{"reason":"new_content","writes":40,"tokens":120000,"cost_usd":1.5},
         {"reason":"pause_5m","writes":3,"tokens":9000,"cost_usd":0.2},
         {"reason":"prefix_changed","writes":0,"tokens":0,"cost_usd":0},
         {"reason":"session_start","writes":2,"tokens":40000,"cost_usd":0.5}]
        """
        let columns = AgentAnalyticsSpendView.columns(try Self.spend(cacheWrites: rows).cacheWrites)
        XCTAssertEqual(columns.map(\.reason), ["session_start", "pause_5m", "new_content"])
        XCTAssertEqual(columns.map(\.label), ["Session start", "Pause over 5 min", "New content"])
    }

    func testPrefixChangedShownAboveZero() throws {
        let rows = #"[{"reason":"prefix_changed","writes":2,"tokens":5000,"cost_usd":0.1}]"#
        let columns = AgentAnalyticsSpendView.columns(try Self.spend(cacheWrites: rows).cacheWrites)
        XCTAssertEqual(columns.map(\.label), ["Prefix changed"])
    }

    func testCacheColumnTooltipGivesWritesAndTokens() throws {
        let columns = AgentAnalyticsSpendView.columns(try Self.spend().cacheWrites)
        XCTAssertEqual(columns.first.map(AgentAnalyticsSpendView.tooltip), "40 writes · 120.0k tokens")
        let one = AgentAnalyticsSpendView.Column(reason: "pause_1h", label: "Pause over 1 h", writes: 1, tokens: 900, usd: 0)
        XCTAssertEqual(AgentAnalyticsSpendView.tooltip(one), "1 write · 900 tokens")
    }

    // MARK: - Empty period

    func testZeroSpendShowsEmptyState() throws {
        let spend = try Self.spend(
            work: 0, instructions: 0, tooling: 0, output: 0, notMeasured: 0, cacheWrites: "[]",
            toolsUSD: 0, briefUSD: 0, share: 0,
            ownAI: #"{"usd":0,"agents_all_usd":0,"share":0,"since":"2026-10-01"}"#
        )
        let view = AgentAnalyticsSpendView(spend: spend, totalCost: 0)
        XCTAssertNoThrow(try view.inspect().find(FeatureEmptyState<EmptyView>.self))
        XCTAssertThrowsError(try view.inspect().find(AgentSpendDonut.self), "no chart")
        XCTAssertThrowsError(try view.inspect().find(AgentCacheWriteColumns.self), "no chart")

        let card = try texts(AgentAnalyticsWatchtowerCostView(watchtower: spend.watchtower))
        XCTAssertTrue(card.contains("0% of this workbench's spend"), "\(card)")
        XCTAssertTrue(card.contains { $0.contains("0% of all AI spend") }, "\(card)")
        XCTAssertFalse(card.contains { $0.lowercased().contains("nan") }, "\(card)")
    }

    // MARK: - A model without a price

    private static func totals(cost: Double, unpriced: Int, input: Int64 = 40000) throws -> AgentReportTotals {
        let json = """
        {"sessions":2,"active_ms":0,"away_ms":0,"cost_usd":\(cost),"cost_estimated_calls":\(unpriced),
         "tokens":{"input":\(input),"output":2000,"cache_read":3000,"cache_write_5m":0,"cache_write_1h":0}}
        """
        return try JSONDecoder().decode(AgentReportTotals.self, from: Data(json.utf8))
    }

    func testUnpricedTokensOnlyForAZeroCostOfAModelWithoutAPrice() throws {
        XCTAssertEqual(AgentAnalyticsSpendView.unpricedTokens(try Self.totals(cost: 0, unpriced: 3)), 45000)
        XCTAssertNil(AgentAnalyticsSpendView.unpricedTokens(try Self.totals(cost: 2.5, unpriced: 3)), "partly priced")
        XCTAssertNil(AgentAnalyticsSpendView.unpricedTokens(try Self.totals(cost: 0, unpriced: 0)), "truly free")
    }

    func testUnpricedPeriodShowsTokensAndPriceUnknownNotFreeOrEmpty() throws {
        let spend = try Self.spend(
            work: 0, instructions: 0, tooling: 0, output: 0, notMeasured: 0,
            cacheWrites: #"[{"reason":"new_content","writes":4,"tokens":9000,"cost_usd":0}]"#,
            toolsUSD: 0, briefUSD: 0, share: 0,
            ownAI: #"{"usd":0,"agents_all_usd":0,"share":0,"since":"2026-10-01"}"#
        )
        let view = AgentAnalyticsSpendView(spend: spend, totalCost: 0, unpricedTokens: 45000)
        XCTAssertThrowsError(try view.inspect().find(FeatureEmptyState<EmptyView>.self), "not the no-spend state")
        XCTAssertNoThrow(try view.inspect().find(AgentSpendDonut.self))
        let all = try texts(view)
        XCTAssertTrue(all.contains("45.0k tokens"), "\(all)")
        XCTAssertTrue(all.contains(AgentAnalyticsSpendView.priceUnknown), "\(all)")
        XCTAssertTrue(all.contains("Cache written again"), "\(all)")
        XCTAssertFalse(all.contains { $0.contains("$0.00") }, "no free-looking $0.00: \(all)")
    }

    func testUnpricedCacheColumnsPlotAndLabelTokens() throws {
        let columns = AgentAnalyticsSpendView.columns(try JSONDecoder().decode(
            [AgentCacheWriteRow].self,
            from: Data(#"[{"reason":"new_content","writes":4,"tokens":9000,"cost_usd":0}]"#.utf8)
        ))
        let unpriced = AgentCacheWriteColumns(columns: columns, byTokens: true)
        // The annotations sit inside the Chart, out of the inspector's
        // reach: the label and the accessibility text are checked directly.
        let all = try texts(unpriced)
        XCTAssertFalse(all.contains { $0.contains("$") }, "\(all)")
        XCTAssertEqual(unpriced.label(columns[0]), "9.0k")
        XCTAssertEqual(unpriced.accessibilitySummary, "New content, 4 writes · 9.0k tokens")
        XCTAssertEqual(AgentCacheWriteColumns(columns: columns).label(columns[0]), "9.0k tokens",
                       "a dollar chart labels an unpriced column by its tokens")
    }

    /// A priced period whose every cache write came from a model with no
    /// price: the cache columns read in tokens, never "$0.00".
    func testUnpricedCacheWritesInAPricedPeriodReadInTokens() throws {
        let spend = try Self.spend(cacheWrites: """
        [{"reason":"new_content","writes":4,"tokens":9000,"cost_usd":0},
         {"reason":"pause_5m","writes":1,"tokens":3000,"cost_usd":0}]
        """)
        let view = AgentAnalyticsSpendView(spend: spend, totalCost: 10)
        let columns = try view.inspect().find(AgentCacheWriteColumns.self).actualView()
        XCTAssertTrue(columns.byTokens)
        XCTAssertEqual(columns.columns.map(columns.label), ["3.0k", "9.0k"])
        let all = try texts(view)
        XCTAssertTrue(all.contains("Cache written again"), "\(all)")
        XCTAssertFalse(all.contains { $0.contains("$0.00") }, "\(all)")
        XCTAssertTrue(all.contains("$10.00"), "the priced donut stays in dollars: \(all)")
    }

    /// A dollar chart with one column of no price of its own: that column
    /// says its tokens, never "$0.00"; the priced one keeps its dollars.
    func testUnpricedColumnInADollarChartSaysItsTokens() throws {
        let columns = AgentAnalyticsSpendView.columns(try JSONDecoder().decode(
            [AgentCacheWriteRow].self,
            from: Data(#"""
            [{"reason":"new_content","writes":40,"tokens":120000,"cost_usd":1.5},
             {"reason":"prefix_changed","writes":2,"tokens":9000,"cost_usd":0}]
            """#.utf8)
        ))
        XCTAssertFalse(AgentAnalyticsSpendView.cacheByTokens(columns), "the set is priced")
        let chart = AgentCacheWriteColumns(columns: columns)
        let byReason = Dictionary(uniqueKeysWithValues: columns.map { ($0.reason, $0) })
        XCTAssertEqual(chart.label(try XCTUnwrap(byReason["prefix_changed"])), "9.0k tokens")
        XCTAssertEqual(chart.label(try XCTUnwrap(byReason["new_content"])), "$1.50")
        XCTAssertTrue(chart.accessibilitySummary.contains("Prefix changed, 2 writes · 9.0k tokens"),
                      chart.accessibilitySummary)
        XCTAssertTrue(chart.accessibilitySummary.contains("New content $1.50, 40 writes"), chart.accessibilitySummary)
        XCTAssertFalse(chart.accessibilitySummary.contains("$0.00"), chart.accessibilitySummary)
    }

    // MARK: - What Watchtower itself costs

    func testWatchtowerCardShowsTheWorkbenchPartAndOwnAIApart() throws {
        let all = try texts(AgentAnalyticsWatchtowerCostView(watchtower: try Self.spend().watchtower))
        for line in ["$1.00", "10% of this workbench's spend", "Workbench tools in sessions", "$0.60",
                     "Brief, hooks, skills", "$0.40", "Share over the last 8 weeks",
                     "All of Watchtower: $1.25 · 7% of all AI spend · since Oct 1"] {
            XCTAssertTrue(all.contains(line), "\(line): \(all)")
        }
    }

    /// A workbench period with no price: the card says so instead of
    /// "$0.00" and "0% of this workbench's spend"; the global own-AI line stays.
    func testWatchtowerCardInAnUnpricedPeriodSaysPriceUnknown() throws {
        let spend = try Self.spend(toolsUSD: 0, briefUSD: 0, share: 0)
        let all = try texts(AgentAnalyticsWatchtowerCostView(watchtower: spend.watchtower, unpriced: true))
        XCTAssertTrue(all.contains(AgentAnalyticsSpendView.priceUnknown), "\(all)")
        XCTAssertFalse(all.contains { $0.contains("$0.00") }, "\(all)")
        XCTAssertFalse(all.contains { $0.contains("of this workbench's spend") }, "\(all)")
        XCTAssertTrue(all.contains { $0.hasPrefix("All of Watchtower: $1.25") }, "\(all)")
    }

    /// An older CLI sends no `since`: the own-AI line names the ledger's window.
    func testOwnAILineWithoutSinceSaysTheLedgerWindow() throws {
        let spend = try Self.spend(ownAI: #"{"usd":2,"agents_all_usd":18,"share":0.1}"#)
        let all = try texts(AgentAnalyticsWatchtowerCostView(watchtower: spend.watchtower))
        XCTAssertTrue(all.contains("All of Watchtower: $2.00 · 10% of all AI spend · over the last 89 days"), "\(all)")
    }
}
