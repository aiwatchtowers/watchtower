import SwiftUI
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore

/// The Analytics pane's Statistics stack (board #1120, Plan 2, Task 7) on
/// fixture data: totals, the main thing, a Context card with a baseline bar
/// and growth rows (a sub-percent source, MCP tool names, a folded rest),
/// Skills, Trouble and the other hints.
@MainActor
enum StatisticsShotFixtures {
    static func screen() -> AnyView {
        do {
            let overview = try decode()
            return AnyView(AgentAnalyticsOverviewView(
                state: .overview(overview, staleError: nil), period: .constant(.week),
                actions: AgentAnalyticsActions(turnOn: {}, openSession: { _ in }, openTarget: { _ in },
                                               openFile: { _ in }, openAsks: {}, tune: {},
                                               openHistory: {}, asksWaiting: true)
            ).detailBackground())
        } catch {
            return DesignShotFixtures.failure(error)
        }
    }

    static func decode() throws -> AgentReportOverview {
        try JSONDecoder().decode(AgentReportOverview.self, from: JSONSerialization.data(withJSONObject: json()))
    }

    /// The overview fixture with the Statistics figures, as JSON to patch.
    static func json() throws -> [String: Any] {
        let tests = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent()
            .deletingLastPathComponent()
        let base = tests.appendingPathComponent("Core/Fixtures/agent-report-overview.json")
        var json = try XCTUnwrap(JSONSerialization.jsonObject(with: Data(contentsOf: base)) as? [String: Any])
        json["totals"] = [
            "sessions": 42, "active_ms": 1_357_680_000, "away_ms": 0, "cost_usd": 3042.0, "cost_estimated_calls": 12,
            "tokens": ["input": 9000, "output": 5000, "cache_read": 290_000, "cache_write_5m": 1000, "cache_write_1h": 0]
        ]
        json["subagents"] = [
            "count": 40, "foreground": 10, "background": 30, "peak": 20, "serial": 0,
            "busy_ms": 1, "union_ms": 1, "blocked_ms": 0, "avg_parallel": 2.2
        ]
        let blocks = try XCTUnwrap(JSONSerialization.jsonObject(with: Data(Self.blocks.utf8)) as? [String: Any])
        for (key, value) in blocks where key != "extra_hints" { json[key] = value }
        json["hints"] = try XCTUnwrap(json["hints"] as? [Any]) + XCTUnwrap(blocks["extra_hints"] as? [Any])
        json["spend"] = try JSONSerialization.jsonObject(with: Data(Self.spendJSON.utf8))
        return json
    }

    /// Where the money goes (#3124): the donut and the cache-write columns
    /// over the Statistics figures (the categories add up to the $3042 tile).
    static func spend() -> AnyView {
        do {
            let overview = try decode()
            let spend = try XCTUnwrap(overview.spend)
            return AnyView(AgentAnalyticsSpendView(spend: spend, totalCost: overview.totals.costUSD)
                .padding(Spacing.page)
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
                .detailBackground())
        } catch {
            return DesignShotFixtures.failure(error)
        }
    }

    /// The History screen (#3124 Task 8) on the synthetic history fixture:
    /// every workbench by day with two tuning markers.
    static func historyAll() -> AnyView {
        history { json in json }
    }

    /// The same history for one workbench: no own-AI figure (D12), its
    /// legend toggle off with "only for all workbenches".
    static func historyWorkbench() -> AnyView {
        history(oneWorkbench: true) { json in
            var json = json
            json["workbench"] = 7
            json["buckets"] = (json["buckets"] as? [[String: Any]])?.map { bucket in
                var bucket = bucket
                bucket["own_ai_usd"] = NSNull()
                return bucket
            }
            if var totals = json["totals"] as? [String: Any] {
                totals["own_ai_usd"] = NSNull()
                json["totals"] = totals
            }
            return json
        }
    }

    private static func history(oneWorkbench: Bool = false, patch: ([String: Any]) -> [String: Any]) -> AnyView {
        do {
            let url = URL(fileURLWithPath: #filePath)
                .deletingLastPathComponent()
                .deletingLastPathComponent()
                .appendingPathComponent("Core/Fixtures/agent-history.json")
            let json = try XCTUnwrap(JSONSerialization.jsonObject(with: Data(contentsOf: url)) as? [String: Any])
            let history = try JSONDecoder().decode(AgentHistory.self,
                                                   from: JSONSerialization.data(withJSONObject: patch(withWork(json))))
            return AnyView(AgentAnalyticsHistoryView(
                state: .loaded(history), center: nil, workbench: 7, agent: .constant(.all), onBack: {},
                oneWorkbench: oneWorkbench
            ).detailBackground())
        } catch {
            return DesignShotFixtures.failure(error)
        }
    }

    /// The synthetic sessions' tooling-only spend, 40% moved to Work, so the
    /// shot shows the Work series and a non-zero work share.
    private static func withWork(_ json: [String: Any]) -> [String: Any] {
        var json = json
        json["buckets"] = (json["buckets"] as? [[String: Any]])?.map { bucket in
            guard var cost = bucket["cost"] as? [String: Any], let tooling = cost["tooling"] as? Double,
                  tooling > 0 else { return bucket }
            var bucket = bucket
            cost["work"] = ((cost["work"] as? Double) ?? 0) + tooling * 0.4
            cost["tooling"] = tooling * 0.6
            bucket["cost"] = cost
            return bucket
        }
        return json
    }

    /// What Watchtower itself costs (#3124): this workbench's part, its
    /// 8-week share and the own-AI line.
    static func watchtowerCost() -> AnyView {
        do {
            let watchtower = try XCTUnwrap(decode().spend?.watchtower)
            return AnyView(AgentAnalyticsWatchtowerCostView(watchtower: watchtower)
                .padding(Spacing.page)
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
                .detailBackground())
        } catch {
            return DesignShotFixtures.failure(error)
        }
    }

    /// The Context block switched to Cost (#3124), its Bash row open on the
    /// code-read and tests/builds/git split.
    static func contextCost() -> AnyView {
        do {
            var json = try json()
            json["context"] = try JSONSerialization.jsonObject(with: Data(Self.costContext.utf8))
            let overview = try JSONDecoder().decode(AgentReportOverview.self,
                                                    from: JSONSerialization.data(withJSONObject: json))
            return AnyView(AgentAnalyticsContextView(
                context: overview.context, unmeasured: .none,
                actions: AgentAnalyticsActions(turnOn: {}, openSession: { _ in }, openTarget: { _ in },
                                               openFile: { _ in }, openAsks: {}, tune: {}, asksWaiting: false),
                unit: .cost,
                expandSplit: true
            )
            .padding(Spacing.page)
            .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
            .detailBackground())
        } catch {
            return DesignShotFixtures.failure(error)
        }
    }

    private static let spendJSON = #"""
    {"categories":{"work":1247.0,"instructions":560.0,"tooling":410.0,"output":790.0,"not_measured":35.0},
     "cache_writes":[
       {"reason":"session_start","writes":42,"tokens":3376800,"cost_usd":63.3},
       {"reason":"subagent_start","writes":40,"tokens":1200000,"cost_usd":22.5},
       {"reason":"after_compaction","writes":3,"tokens":450000,"cost_usd":8.4},
       {"reason":"pause_1h","writes":11,"tokens":1650000,"cost_usd":49.5},
       {"reason":"pause_5m","writes":96,"tokens":7680000,"cost_usd":144.0},
       {"reason":"new_content","writes":9820,"tokens":41200000,"cost_usd":772.5}],
     "watchtower":{"tools_usd":112.0,"brief_usd":68.0,"share":0.059,
      "weekly_share":[{"week":"2026-10-19","share":0.031},{"week":"2026-10-26","share":0.038},
        {"week":"2026-11-02","share":0.035},{"week":"2026-11-09","share":0.044},{"week":"2026-11-16","share":0.049},
        {"week":"2026-11-23","share":0.047},{"week":"2026-11-30","share":0.054},{"week":"2026-12-07","share":0.059}],
      "own_ai":{"usd":41.3,"agents_all_usd":9850.0,"share":0.0042,"since":"2026-09-20"}}}
    """#

    private static let costContext = #"""
    {"lead":"Every session starts with 80.4k tokens; a third of that is tool schemas, another third your CLAUDE.md and rules.",
     "facts_sessions":40,"sessions":42,
     "baseline":{"tokens":80400,"parts":[
       {"part":"tools","tokens":28600,"share":0.36,"cost_usd":61.2},
       {"part":"instructions","tokens":25600,"share":0.32,"cost_usd":54.8},
       {"part":"skills","tokens":10100,"share":0.13,"cost_usd":21.6},{"part":"system","tokens":5000,"share":0.06,"cost_usd":10.7},
       {"part":"hooks","tokens":3400,"share":0.04,"cost_usd":7.3}]},
     "subagent_baseline":{"tokens":100,"parts":[]},
     "growth":[
       {"source":"Bash","tokens":45600000,"share":0.46,"cost_usd":402.0,"split":[
         {"kind":"code_read","tokens":31400000,"cost_usd":276.8},{"kind":"other","tokens":14200000,"cost_usd":125.2}]},
       {"source":"reminders","tokens":33700000,"share":0.34,"cost_usd":297.1},
       {"source":"model","tokens":11200000,"share":0.11,"cost_usd":98.7},
       {"source":"Read","tokens":7200000,"share":0.07,"cost_usd":63.5}],
     "top_sources":[],"repeated_reads":[],
     "compactions":{"count":3,"median_pre_tokens":150000,"median_post_tokens":20000,"sessions":2},
     "disk":{"claude_md_bytes":6144,"claude_md_lines":160,"rules_bytes":2048}}
    """#

    private static let blocks = #"""
    {"context":{"lead":"Every session starts with 80.4k tokens; a third of that is tool schemas, another third your CLAUDE.md and rules.",
      "facts_sessions":40,"sessions":42,
      "baseline":{"tokens":80400,"parts":[
        {"part":"tools","tokens":28600,"share":0.36},{"part":"instructions","tokens":25600,"share":0.32},
        {"part":"skills","tokens":10100,"share":0.13},{"part":"system","tokens":5000,"share":0.06},
        {"part":"hooks","tokens":3400,"share":0.04},{"part":"deferred_tools","tokens":3000,"share":0.04},
        {"part":"agents","tokens":2600,"share":0.03},{"part":"mcp","tokens":1500,"share":0.02},
        {"part":"other","tokens":600,"share":0.0}]},
      "subagent_baseline":{"tokens":100,"parts":[]},
      "growth":[
        {"source":"Bash","tokens":45600000,"share":0.46},{"source":"thinking","tokens":12000000,"share":0.12},
        {"source":"notifications","tokens":9000000,"share":0.09},{"source":"unmeasured","tokens":8000000,"share":0.08},
        {"source":"reminders","tokens":4700000,"share":0.05},
        {"source":"model","tokens":11200000,"share":0.11},{"source":"Read","tokens":7200000,"share":0.07},
        {"source":"Agent","tokens":494000,"share":0.005},{"source":"mcp__watchtower-workbench__get_ask","tokens":94800,"share":0.001},
        {"source":"Grep","tokens":400000,"share":0.004},{"source":"mcp__github__get_issue","tokens":300000,"share":0.003},
        {"source":"Edit","tokens":200000,"share":0.002}],
      "top_sources":[{"tool":"Read","target":"a.go","tokens":70000,"calls":4,"sessions":2}],
      "repeated_reads":[{"target":"b.go","reads":5,"session_uuid":"11111111-aaaa-bbbb-cccc-000000000001","tokens":40000}],
      "compactions":{"count":3,"median_pre_tokens":150000,"median_post_tokens":20000,"sessions":2},
      "disk":{"claude_md_bytes":6144,"claude_md_lines":160,"rules_bytes":2048}},
     "skills":{"lead":"The skill list costs 10.1k tokens in every session; 14 of 38 skills were not called in this period.",
      "facts_sessions":40,"listed":38,"used":24,"listing_tokens":10100,
      "rows":[{"name":"brainstorming","invocations":9,"by_trigger":{"slash":9},"cost_usd":12.5,"sessions":6}],
      "never_used":[{"name":"deploy","listing_tokens":260},{"name":"release","listing_tokens":300}]},
     "trouble":{"lead":"63 failed calls and 12 permission denials; most often go test.",
      "classes":[{"class":"exit_code","tool":"Bash","count":41,
        "sessions":[{"session_uuid":"22222222-aaaa-bbbb-cccc-000000000002","count":9}]},
        {"class":"not_found","tool":"mcp__watchtower-workbench__get_ask","count":3,"sessions":[]}],
      "denials":[{"kind":"permission-rule","tool":"Bash","target":"make","count":12}],
      "interrupts":4,"rejections":1,"interrupt_sessions":[],"unfinished_subagents":0,"rate_limited":2,"facts_sessions":40},
     "extra_hints":[
       {"id":"H2","finding":"Permission prompts held cheap commands","action":"Allow them",
        "fix":{"kind":"copy_allow_rules","rules":["Bash(make:*)"]},
        "estimate_ms":3600000,"estimate_usd":0,"estimate_tokens":0,"evidence":[],"more_evidence":0}]}
    """#
}
