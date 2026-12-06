import Foundation

/// A session ready to check on Home's Workbench block: its title, where it
/// runs, and Check, which opens its Branch review. No PR label (Home switches
/// spec D16): Home reads no target column for it.
package struct HomeReadySession: Equatable, Sendable {
    package let sessionID: Int64
    package let workbenchID: Int64
    package let title: String
    /// "acme · ready to check".
    package let detail: String
    package let link: HomeLink
}

/// One workbench on Home's Workbench block: its activity and the age of its
/// oldest open ask; a click opens its Waiting for You stack.
package struct HomeWorkbenchLine: Equatable, Sendable {
    package let workbenchID: Int64
    package let name: String
    /// "2 running · 1 needs approval · 1 failed · 4 asks · 3 questions,
    /// 1 review"; zero parts left out. Never empty: a workbench with
    /// nothing to say here and no open ask gets no line.
    package let activity: String
    /// "oldest 3 h"; nil with no open ask (or an unreadable stamp).
    package let oldest: String?
    /// The oldest open ask is more than 7 × 24 h old: the age reads amber.
    package let oldestStale: Bool
    package let link: HomeLink
}

/// Home's Workbench block as a summary (Home switches spec §3, G4): the
/// sessions ready to check first, then one line per workbench. Pure: no
/// reads; the clock comes in as `now`.
package struct HomeWorkbenchSummary: Equatable, Sendable {
    package static let readyShown = 3
    package static let linesShown = 5
    private static let staleAfter: TimeInterval = 7 * 24 * 3600
    /// The ask kinds in the order the activity names them.
    private static let kindOrder: [OwnerAskKind] = [.question, .review, .check, .folder]

    /// At most `readyShown`, the oldest state first.
    package let ready: [HomeReadySession]
    /// At most `linesShown`: the workbench with the oldest open ask first,
    /// then the workbenches without an ask by name. A workbench whose only
    /// shown sessions are ready, background or spec review gets none.
    package let lines: [HomeWorkbenchLine]
    /// The lines past `linesShown` ("N more ›").
    package let moreLines: Int
    /// "1 ready · 2 running · 10 asks"; zero parts left out, "" when all are zero.
    package let header: String

    package init(ready: [HomeReadySession] = [], lines: [HomeWorkbenchLine] = [], moreLines: Int = 0, header: String = "") {
        self.ready = ready
        self.lines = lines
        self.moreLines = moreLines
        self.header = header
    }

    /// No session to look at and no open ask: Home shows no block for them.
    package var isEmpty: Bool { ready.isEmpty && lines.isEmpty }

    /// Sessions outside a workbench are left out; `asks` come oldest first
    /// (`OwnerAskQueries.openAsksAllWorkbenches`).
    package static func build(sessions: [SessionAgentStatus], asks: WorkbenchAskRows, now: Date) -> Self {
        let shown = sessions.filter { $0.workbenchID != nil && HomeWorkbenchBuilder.shownKinds.contains($0.state.kind) }
        var names: [Int64: String] = [:]
        for status in shown {
            if let id = status.workbenchID, let name = status.workbenchName { names[id] = names[id] ?? name }
        }
        for row in asks.rows { names[row.ask.projectID] = row.workbenchName }

        let readyAll = shown.filter { $0.state.kind == .readyToCheck }
        let working = shown.filter { $0.state.kind == .working }
        let header = joined([
            count(readyAll.count, "ready", "ready"),
            count(working.count, "running", "running"),
            count(asks.rows.count, "ask", "asks")
        ], " · ")

        let ready = readyAll
            .map { (status: $0, at: AutomationDates.parse($0.at)) }
            .sorted { lhs, rhs in
                switch (lhs.at, rhs.at) {
                case let (l?, r?) where l != r: return l < r
                case (.some, nil): return true
                case (nil, .some): return false
                default: return lhs.status.sessionID < rhs.status.sessionID
                }
            }
            .prefix(readyShown)
            .compactMap { pair -> HomeReadySession? in
                guard let id = pair.status.workbenchID, let link = HomeWorkbenchBuilder.link(for: pair.status) else {
                    return nil
                }
                return HomeReadySession(
                    sessionID: pair.status.sessionID, workbenchID: id, title: pair.status.title,
                    detail: "\(names[id] ?? "") · ready to check", link: link)
            }

        let lines = workbenchLines(shown: shown, asks: asks, names: names, now: now)
        return Self(
            ready: Array(ready), lines: Array(lines.prefix(linesShown)),
            moreLines: max(0, lines.count - linesShown), header: header)
    }

    private static func workbenchLines(
        shown: [SessionAgentStatus], asks: WorkbenchAskRows, names: [Int64: String], now: Date
    ) -> [HomeWorkbenchLine] {
        var asksByID: [Int64: [OwnerAsk]] = [:]
        // The rows come oldest first: a workbench's first row is its oldest ask.
        var firstAskIndex: [Int64: Int] = [:]
        for (index, row) in asks.rows.enumerated() {
            asksByID[row.ask.projectID, default: []].append(row.ask)
            if firstAskIndex[row.ask.projectID] == nil { firstAskIndex[row.ask.projectID] = index }
        }
        var kindsByID: [Int64: [SessionSwitcherPresentation.State.Kind: Int]] = [:]
        var ids = Set(asksByID.keys)
        for status in shown {
            guard let id = status.workbenchID else { continue }
            ids.insert(id)
            kindsByID[id, default: [:]][status.state.kind, default: 0] += 1
        }
        let ordered = ids.sorted { lhs, rhs in
            switch (firstAskIndex[lhs], firstAskIndex[rhs]) {
            case let (l?, r?): return l < r
            case (.some, nil): return true
            case (nil, .some): return false
            case (nil, nil):
                let order = (names[lhs] ?? "").localizedCaseInsensitiveCompare(names[rhs] ?? "")
                return order != .orderedSame ? order == .orderedAscending : lhs < rhs
            }
        }
        return ordered.compactMap { id in
            let open = asksByID[id] ?? []
            let oldestDate = open.first.flatMap { AutomationDates.parse($0.createdAt) }
            let activity = activity(sessions: kindsByID[id] ?? [:], asks: open)
            // Only ready, background or spec review sessions: nothing to say
            // beyond the ready rows, so no bare-name line (spec D17).
            guard !activity.isEmpty || oldestDate != nil else { return nil }
            return HomeWorkbenchLine(
                workbenchID: id, name: names[id] ?? "",
                activity: activity,
                oldest: oldestDate.map { "oldest \(HomeAge.short(from: $0, now: now))" },
                oldestStale: oldestDate.map { now.timeIntervalSince($0) > staleAfter } ?? false,
                link: .workbenchWaiting(projectID: id))
        }
    }

    /// "2 running · 1 needs approval · 1 failed · 4 asks · 3 questions, 1 review".
    private static func activity(sessions: [SessionSwitcherPresentation.State.Kind: Int], asks: [OwnerAsk]) -> String {
        let kinds = joined(kindOrder.map { kind in
            let n = asks.filter { $0.kind == kind }.count
            return count(n, kind.rawValue, kind.rawValue + "s")
        }, ", ")
        return joined([
            count(sessions[.working] ?? 0, "running", "running"),
            // State labels, the same for every count.
            count(sessions[.needsApproval] ?? 0, "needs approval", "needs approval"),
            count(sessions[.failed] ?? 0, "failed", "failed"),
            count(asks.count, "ask", "asks"),
            kinds.isEmpty ? nil : kinds
        ], " · ")
    }

    /// "1 ask", "4 asks"; nil at zero.
    private static func count(_ n: Int, _ one: String, _ many: String) -> String? {
        n == 0 ? nil : "\(n) \(n == 1 ? one : many)"
    }

    private static func joined(_ parts: [String?], _ separator: String) -> String {
        parts.compactMap(\.self).joined(separator: separator)
    }
}
