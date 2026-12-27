import Foundation
import WatchtowerKit
import WatchtowerSync

/// The usage part of the demo replica (iPhone usage spec): the hub's `usage-tower` record with the numbers of the hub's
/// own fixture (`internal/hub/slices/sources/testdata/usage_tower.json`), its times moved around `now` so the numbers
/// read fresh: the Mac's plan fetched three minutes ago with the 5-hour window projected to be reached, the second
/// provider not fetched yet, and spend counted since ten days back (the 30-day period says "Counted since").
extension DemoSeed {
    /// The demo Mac's two agents, as the usage record and the chat list name them.
    static let primaryAgent = (id: "claude", label: "Claude")
    static let secondaryAgent = (id: "codex", label: "Codex")

    static func usageRecords(now: Date, calendar: Calendar = .current) throws -> [CloudRecord] {
        try [usageRecord(usageJSON(now: now, calendar: calendar), now: now)]
    }

    /// One `usage-tower` record carrying `json`, as the hub publishes it.
    static func usageRecord(_ json: [String: Any], now: Date) throws -> CloudRecord {
        let payload = try JSONSerialization.data(withJSONObject: json, options: [.sortedKeys])
        return CloudRecordFactory.record(for: SliceRecord(kind: .usage, id: "tower", modifiedAt: now, payload: payload))
    }

    /// The fixture's record with its times moved around `now` (Unix seconds, as the hub writes them).
    static func usageJSON(now: Date, calendar: Calendar = .current) -> [String: Any] {
        let generated = now.addingTimeInterval(-120)
        let stamp: (TimeInterval) -> Int = { JSON.stamp(generated.addingTimeInterval($0)) }
        let dayStart = calendar.startOfDay(for: now)
        let dayEnd = calendar.date(byAdding: .day, value: 1, to: dayStart) ?? dayStart.addingTimeInterval(86_400)
        func period(
            _ name: String,
            start: Int,
            end: Int,
            cost: Double,
            estimate: Bool = false,
            lowerBound: Bool = false,
            tokens: Int,
            calls: Int,
            parts: (Double, Double, Double, Double)
        ) -> [String: Any] {
            [
                "period": name, "start": start, "end": end, "cost_usd": cost, "cost_is_estimate": estimate,
                "cost_is_lower_bound": lowerBound, "tokens": tokens, "calls": calls, "watchtower": parts.0,
                "own_automations": parts.1, "chats": parts.2, "workbenches": parts.3
            ]
        }
        func limit(
            _ key: String, _ label: String, window: Int, percent: Int, primary: Bool, resets: TimeInterval, hit: TimeInterval?
        ) -> [String: Any] {
            [
                "key": key, "label": label, "window_mins": window, "percent": percent, "primary": primary,
                "projection_state": hit == nil ? "safe" : "will_hit", "resets_at": stamp(resets),
                "hit_at": hit.map { stamp($0) } ?? NSNull()
            ]
        }
        return [
            "schema": 1,
            "generated_at": stamp(0),
            "plans_enabled": true,
            "plans": [
                [
                    "provider": primaryAgent.id, "title": primaryAgent.label, "tool": "Claude Code", "state": "ok", "reason": "", "plan": "Max",
                    "fetched_at": stamp(-60), "limits_more": 0,
                    "limits": [
                        limit("session", "5-hour", window: 300, percent: 42, primary: true, resets: 10_740, hit: 8_640),
                        limit("weekly_all", "Weekly", window: 10_080, percent: 61, primary: true, resets: 259_140, hit: nil),
                        limit("weekly_scoped:opus", "Weekly · Opus", window: 10_080, percent: 12, primary: false, resets: 259_140, hit: nil)
                    ]
                ],
                [
                    "provider": secondaryAgent.id, "title": secondaryAgent.label, "tool": secondaryAgent.label,
                    "state": "unavailable", "reason": "not_fetched", "plan": "",
                    "fetched_at": NSNull(), "limits_more": 0, "limits": [Any]()
                ]
            ],
            "spend": [
                "ledger_since": stamp(-885_660),
                "periods": [
                    period("today", start: JSON.stamp(dayStart), end: JSON.stamp(dayEnd), cost: 3.2,
                           tokens: 1_200_000, calls: 214, parts: (1.1, 0.4, 1.2, 0.5)),
                    period("7d", start: stamp(-604_800), end: stamp(0), cost: 12.8, estimate: true,
                           tokens: 4_800_000, calls: 856, parts: (4.4, 1.6, 4.8, 2)),
                    period("30d", start: stamp(-2_592_000), end: stamp(0), cost: 51.2, lowerBound: true,
                           tokens: 19_200_000, calls: 3_424, parts: (17.6, 6.4, 19.2, 8))
                ]
            ],
            "spend_error": ""
        ]
    }
}
