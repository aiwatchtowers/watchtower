import Foundation

/// A Clean Up screen row's state chip (spec 2026-10-26-worktree-cleanup-screen
/// §4.1). `kept` and `changedSinceCheck` carry the chip's words.
package enum CleanupRowState: Equatable, Sendable {
    /// `merged`/`pushed` speak of a worktree's or branch's commits; a stale
    /// LaunchServices entry that can go is `staleEntry`.
    case checking, merged, pushed, staleEntry
    /// A leftover that can go: no chip, it is not a worktree's state.
    case leftover
    case kept(String)
    /// An apply-time keep: moved since the check, git refused, …
    case changedSinceCheck(String)
    case removing
    case failed(String)

    /// Rows in the **Can go** group; the rest are **Kept**.
    var canGo: Bool {
        switch self {
        case .checking, .merged, .pushed, .staleEntry, .leftover, .removing: true
        case .kept, .changedSinceCheck, .failed: false
        }
    }
}

/// One row of the Clean Up screen: a worktree with its branch, its bundles'
/// LaunchServices entries and (session scope) its orphan processes, a
/// branch with no worktree, a stale LaunchServices entry (§4.2), or a
/// leftover git does not know (spec 2026-11-28 §1: one row per item).
/// A line identified by an item's key (two leftovers may share a name).
package struct CleanupNamedLine: Identifiable, Equatable, Sendable {
    package var id: String
    package var text: String

    package init(id: String, text: String) {
        self.id = id
        self.text = text
    }
}

package struct CleanupRow: Identifiable, Equatable, Sendable {
    /// The lead item's key (the worktree's, or the branch's).
    package var id: String
    package var kind: SessionCleanupItem.Kind
    package var title: String
    package var subtitle: String
    package var ownerText: String
    /// False when the Owner column has nothing to say ("—").
    package var hasOwner: Bool
    package var origin: SessionCleanupOrigin
    package var sizeText: String
    /// A worktree still being checked or measured: its size is on the way.
    package var sizePending: Bool
    /// Known size of a measured worktree; nil otherwise.
    package var bytes: Int64?
    package var lastCommitAt: Date?
    package var lastCommitText: String
    package var merged: Bool
    package var state: CleanupRowState
    /// "branch kept — checked out elsewhere" when the worktree goes alone.
    package var branchNote: String?
    package var canChoose: Bool
    /// What ticking this row sends with `--item`; empty when it cannot be
    /// chosen.
    package var applyKeys: [String]
}

/// The toolbar's filters (§4.4); nothing saved.
package struct CleanupFilters: Equatable, Sendable {
    /// `leftovers` shows the **Not worktrees** section alone.
    package enum Kind: Equatable, Sendable { case all, worktrees, branches, leftovers }
    package enum Age: Equatable, Sendable {
        case any, days7, days30, days90

        var days: Double? {
            switch self {
            case .any: nil
            case .days7: 7
            case .days30: 30
            case .days90: 90
            }
        }
    }
    package enum Owner: Equatable, Sendable {
        case any, session, subagent, placed, manual, spare

        func matches(_ origin: SessionCleanupOrigin) -> Bool {
            switch self {
            case .any: true
            case .session: origin == .session
            case .subagent: origin == .subagent
            case .placed: origin == .placed
            case .manual: origin == .manual
            case .spare: origin == .spare
            }
        }
    }

    package var search = ""
    package var kind: Kind = .all
    package var age: Age = .any
    package var owner: Owner = .any
    package var mergedOnly = false

    package init() {}
}

package enum CleanupSort: Equatable, Sendable { case size, name, lastCommit }

/// The Clean Up screen's rows, groups, filters, ticking and every text it
/// shows, from a (streamed) plan's items. Pure: `now` is injected.
package struct CleanupScreenModel {
    private typealias Item = SessionCleanupItem
    private typealias Presentation = SessionCleanupPresentation

    private struct Entry {
        var row: CleanupRow
        /// The items ticking the row removes, minus a worktree's bundles and
        /// orphans: what the footer counts.
        var counted: [Item]
        var keptReason: SessionCleanupReason?
        /// The confirmation's name for a leftover: its name, with its
        /// folder when leftovers need one to tell them apart.
        var label = ""
    }

    private let entries: [Entry]
    private let now: Date

    package init(
        items: [SessionCleanupItem],
        checking: Set<String>,
        sizing: Set<String>,
        removing: Set<String> = [],
        now: Date
    ) {
        self.now = now
        let live = items.filter { !$0.done }
        var claimed: Set<String> = []
        var pairs: [String: (branch: Item?, extras: [Item])] = [:]
        for wt in live where wt.kind == .worktree {
            // By key, never by name: on a bench of several folders two
            // repositories may each have the branch (#2003).
            let branch = wt.pairedBranchKey.flatMap { key in
                live.first { $0.kind == .branch && $0.key == key && !claimed.contains($0.key) }
            }
            // Go names the worktree by its base name; the bundles and the
            // orphans name its root, which is the worktree key's.
            let root = wt.worktreeRoot
            let extras = live.filter {
                ($0.kind == .lsreg || $0.kind == .process) && !$0.worktree.isEmpty && $0.worktree == root
            }
            branch.map { claimed.insert($0.key) }
            extras.forEach { claimed.insert($0.key) }
            pairs[wt.key] = (branch, extras)
        }
        let leftovers = live.filter { $0.kind == .leftover }
        let context = BuildContext(
            checking: checking, sizing: sizing, removing: removing, now: now,
            folderLabels: Self.qualifiesLeftovers(leftovers) ? Self.folderLabels(leftovers.map(\.leftoverCheckout)) : [:]
        )
        entries = live.compactMap { item in
            if item.kind == .worktree {
                let pair = pairs[item.key]
                return context.entry(item, branch: pair?.branch, extras: pair?.extras ?? [])
            }
            // A process goes only with its worktree (Go never acts on a
            // `process:` key alone): it is never a row of its own.
            if item.kind == .process || claimed.contains(item.key) { return nil }
            return context.entry(item, branch: nil, extras: [])
        }
    }

    /// Leftovers carry their folder (the repository they lie in) when two
    /// share a name or they come from more than one folder of the bench.
    private static func qualifiesLeftovers(_ leftovers: [Item]) -> Bool {
        let checkouts = Set(leftovers.map(\.leftoverCheckout).filter { !$0.isEmpty })
        return checkouts.count > 1 || Set(leftovers.map(\.name)).count < leftovers.count
    }

    /// Each checkout's label: its folder name, or — when two checkouts
    /// share it — the shortest path suffix that tells it from every other
    /// ("clients/api", "internal/api"). Keyed by the joined path.
    package static func folderLabels(_ checkouts: [[String]]) -> [String: String] {
        let distinct = Array(Set(checkouts.filter { !$0.isEmpty }))
        var labels: [String: String] = [:]
        for checkout in distinct {
            let others = distinct.filter { $0 != checkout }
            var length = 1
            while length < checkout.count,
                  others.contains(where: { Array($0.suffix(length)) == Array(checkout.suffix(length)) }) {
                length += 1
            }
            labels[checkout.joined(separator: "/")] = checkout.suffix(length).joined(separator: "/")
        }
        return labels
    }

    // MARK: Rows

    /// The **Can go** and **Kept** groups: worktrees, branches and entries,
    /// never a leftover (those are `leftoverRows`).
    package func rows(filters: CleanupFilters, sort: CleanupSort, ascending: Bool) -> (canGo: [CleanupRow], kept: [CleanupRow]) {
        let shown = entries.map(\.row).filter { $0.kind != .leftover && matches($0, filters) }.sorted {
            Self.ordered($0, $1, sort: sort, ascending: ascending)
        }
        return (shown.filter(\.state.canGo), shown.filter { !$0.state.canGo })
    }

    // MARK: Leftovers

    /// The plan has a leftover: the **Not worktrees** section and the
    /// **Leftovers** filter show.
    package var hasLeftovers: Bool { entries.contains { $0.row.kind == .leftover } }

    /// The **Not worktrees** section's rows, can-go and kept together, under
    /// the **All** and **Leftovers** filters only. Search matches the name;
    /// the age, owner and merged filters do not apply.
    package func leftoverRows(filters: CleanupFilters, sort: CleanupSort, ascending: Bool) -> [CleanupRow] {
        guard showsLeftoverSection(filters: filters) else { return [] }
        let query = filters.search.trimmingCharacters(in: .whitespaces)
        return entries.map(\.row)
            .filter { $0.kind == .leftover && (query.isEmpty || $0.title.localizedCaseInsensitiveContains(query)) }
            .sorted { Self.ordered($0, $1, sort: sort, ascending: ascending) }
    }

    /// The **Not worktrees** section shows: the plan has a leftover and the
    /// filter is **All** or **Leftovers** (empty, it reads `noLeftoversMatch`).
    package func showsLeftoverSection(filters: CleanupFilters) -> Bool {
        hasLeftovers && (filters.kind == .all || filters.kind == .leftovers)
    }

    /// The **Can go** and **Kept** groups show: every filter but **Leftovers**.
    package static func showsWorktreeGroups(filters: CleanupFilters) -> Bool {
        filters.kind != .leftovers
    }

    /// The filters the screen shows: the **Leftovers** filter falls back to
    /// **All** once a plan has no leftover (its segment is gone).
    package func shownFilters(_ filters: CleanupFilters) -> CleanupFilters {
        guard filters.kind == .leftovers, !hasLeftovers else { return filters }
        var shown = filters
        shown.kind = .all
        return shown
    }

    /// **Select All That Can Go** (and ⌘A) works: not under the
    /// **Leftovers** filter, where it could tick nothing (each leftover is
    /// ticked by itself).
    package static func canSelectAll(filters: CleanupFilters) -> Bool {
        filters.kind != .leftovers
    }

    /// The plan's notes as the screen shows them, Go's words as they are
    /// ("Couldn't read .claude/worktrees: …"), so a scan that could not
    /// read a folder never looks like an ordinary empty list. Go's
    /// subagent-records marker reads in words; blank notes are dropped.
    package static func noteLines(_ notes: [String]) -> [String] {
        notes.compactMap { note in
            if note == SessionCleanupPlan.subagentRecordsUnreadableNote { return subagentRecordsNote }
            let text = note.trimmingCharacters(in: .whitespacesAndNewlines)
            return text.isEmpty ? nil : text
        }
    }

    /// The notes the screen shows above the list: at most
    /// `shownNoteLimit`, then "and N more notes" (all of them in its help),
    /// so many notes never squeeze the list away.
    package static func shownNotes(_ notes: [String]) -> (lines: [String], more: String?) {
        let all = noteLines(notes)
        let rest = all.count - shownNoteLimit
        return (Array(all.prefix(shownNoteLimit)), rest > 0 ? "and \(rest) more \(rest == 1 ? "note" : "notes")" : nil)
    }

    package static let shownNoteLimit = 3

    package static let subagentRecordsNote =
        "Claude Code's subagent records could not be read; nothing was adopted from them."

    /// The screen's line beside its title.
    package static let screenSubtitle = "Nothing goes until you select it and confirm. A worktree or branch with "
        + "unsaved or unpushed work is never removed."

    package static let leftoverSectionTitle = "Not worktrees"
    package static let leftoverSectionSubtitle = "Folders and files git does not know"
    /// The section's line when the filters leave none of its rows.
    package static let noLeftoversMatch = "No leftovers match"
    /// The confirmation's line when a leftover is ticked.
    package static let leftoverWarning = "These are not worktrees; their contents are deleted."

    /// The confirmation's line when a ticked leftover is a former worktree.
    package static let formerWorktreeWarning =
        "Former worktrees have lost their git record; uncommitted changes in them cannot be checked."

    /// The ticked leftovers' names, in plan order, with their folder when
    /// names alone cannot tell them apart: the confirmation lists the first
    /// `confirmationNameLimit`, then "and N more" (`more`), so Cancel and
    /// Remove stay on screen. Each line is identified by its item's key.
    package func tickedLeftovers(for ticks: Set<String>) -> (names: [CleanupNamedLine], more: String?) {
        let all = chosen(ticks).filter { $0.row.kind == .leftover }
            .map { CleanupNamedLine(id: $0.row.id, text: $0.label) }
        let shown = Array(all.prefix(Self.confirmationNameLimit))
        let rest = all.count - shown.count
        return (shown, rest > 0 ? "and \(rest) more" : nil)
    }

    /// The ticked rows that are leftovers and can be chosen.
    package func tickedLeftoverIDs(_ ticks: Set<String>) -> Set<String> {
        Set(chosen(ticks).filter { $0.row.kind == .leftover }.map(\.row.id))
    }

    /// How many ticked leftovers the confirmation names.
    package static let confirmationNameLimit = 8

    /// The confirmation's closing line. Each ticked item is checked again
    /// right before it goes; the unsaved/unpushed guarantee is a worktree's
    /// and a branch's only — a leftover's contents are unknown to git (a
    /// former worktree's uncommitted changes cannot be checked).
    package func confirmationMessage(for ticks: Set<String>) -> String {
        let kinds = Set(chosen(ticks).map(\.row.kind))
        let leftovers = kinds.contains(.leftover)
        let gitItems = !kinds.subtracting([.leftover]).isEmpty
        let interrupted = chosen(ticks).contains {
            $0.row.kind == .leftover && $0.counted.contains { $0.detail == Self.leftoverInterruptedRemoval }
        }
        let message: String
        switch (leftovers, gitItems) {
        case (true, false): message = Self.leftoverOnlyMessage
        case (true, true): message = Self.mixedMessage
        default: return Self.worktreeMessage
        }
        return interrupted ? message + " " + Self.interruptedRemovalLine : message
    }

    package static let worktreeMessage = "Each one is checked again right before it goes: anything with unsaved or "
        + "unpushed work, or that changed since the check, is kept."
    /// What Go re-checks for a leftover: its identity (replaced), its use,
    /// and the one-hour quiet window (L4) — not every change since the
    /// check.
    /// L4 sees only the entry's and its direct children's change times.
    package static let leftoverOnlyMessage = "Each one is checked again right before it goes: one that was replaced, "
        + "is in use, or changed at its top level in the last hour is kept. " + deeperChangeLine
    package static let mixedMessage = "Each one is checked again right before it goes. A worktree or branch with "
        + "unsaved or unpushed work, or that changed since the check, is kept; so is a folder or file that was "
        + "replaced, is in use, or changed at its top level in the last hour. " + deeperChangeLine
    package static let deeperChangeLine = "A change deeper inside a folder is not noticed."
    /// Added when an interrupted removal is ticked: it skips only the
    /// one-hour window (its marker is Watchtower's own write).
    package static let interruptedRemovalLine = "An interrupted removal is finished unless it was replaced or is in use."

    /// The confirmation's warning lines under those names: the
    /// not-worktrees line when a leftover is ticked, then the former
    /// worktrees' line when one of them is; empty otherwise.
    package func leftoverWarnings(for ticks: Set<String>) -> [String] {
        let leftovers = chosen(ticks).filter { $0.row.kind == .leftover }
        guard !leftovers.isEmpty else { return [] }
        let former = leftovers.contains { $0.counted.contains { $0.detail == Self.leftoverFormerWorktree } }
        return [Self.leftoverWarning] + (former ? [Self.formerWorktreeWarning] : [])
    }

    /// The Kept header's counts by reason: "5 unpushed commits · 3 recent
    /// sessions · 1 in use"; "" when nothing is kept. Leftovers have their
    /// own section and are not counted.
    package func keptSummary() -> String {
        let kept = entries.filter { !$0.row.state.canGo && $0.row.kind != .leftover }
        let groups = Self.grouped(kept.map { Self.summaryGroup($0) })
        return groups.map { "\($0.count) \(Self.summaryPhrase($0.key, count: $0.count))" }.joined(separator: " · ")
    }

    /// The empty screen's kept line (mockup G): "Kept: 1 — unpushed
    /// commits", "Kept: 3 — 2 unpushed commits · 1 recent session"; nil
    /// when nothing is kept.
    package func emptyKeptText() -> String? {
        let kept = entries.filter { !$0.row.state.canGo && $0.row.kind != .leftover }
        guard !kept.isEmpty else { return nil }
        let groups = Self.grouped(kept.map { Self.summaryGroup($0) })
        let reasons = groups.count == 1
            ? Self.summaryPhrase(groups[0].key, count: groups[0].count)
            : keptSummary()
        return "Kept: \(kept.count) — \(reasons)"
    }

    /// The empty screen's button that shows the kept rows anyway.
    package static let showKeptTitle = "Show kept"

    /// The session scope's chip (mockup D): "Session: “Login redirect” ✕";
    /// an untitled or unknown session reads "Session N".
    package static func sessionChipText(title: String?, sessionID: Int64) -> String {
        let name = title.flatMap { $0.isEmpty ? nil : $0 } ?? "Session \(sessionID)"
        return "Session: “\(name)” ✕"
    }

    // MARK: Ticking

    /// `ticks` plus every row the filters show that can be chosen — never
    /// a leftover: each is ticked by itself (PROJ-18).
    package func selectAll(filters: CleanupFilters, into ticks: Set<String>) -> Set<String> {
        ticks.union(entries.map(\.row).filter { $0.canChoose && $0.kind != .leftover && matches($0, filters) }.map(\.id))
    }

    /// Ticks (or unticks) every row that can be chosen between `from` and
    /// `to` in `rows`, both ends included; only `to` when `from` is not
    /// shown. A range never reaches a leftover: clicked with ⇧, a leftover
    /// ticks alone.
    package func tickRange(from: String, to: String, in rows: [CleanupRow], on: Bool, ticks: Set<String>) -> Set<String> {
        guard let end = rows.firstIndex(where: { $0.id == to }) else { return ticks }
        let start = rows[end].kind == .leftover ? end : rows.firstIndex { $0.id == from } ?? end
        let ids = rows[min(start, end)...max(start, end)]
            .filter { $0.canChoose && ($0.kind != .leftover || $0.id == to) }
            .map(\.id)
        return on ? ticks.union(ids) : ticks.subtracting(ids)
    }

    /// Drops ticks whose row is gone or now kept; a row being checked
    /// again keeps its tick.
    package func liveTicks(_ ticks: Set<String>) -> Set<String> {
        ticks.intersection(entries.filter(\.row.state.canGo).map(\.row.id))
    }

    /// The keys an apply of `ticks` names, in plan order: the ticked rows
    /// that can be chosen, filters or not (known kinds only).
    package func applyKeys(for ticks: Set<String>) -> [String] {
        chosen(ticks).flatMap(\.row.applyKeys)
    }

    // MARK: Totals

    /// The footer's total: "3 worktrees, 3 branches · ~25 GB",
    /// "Nothing selected".
    package func totalText(for ticks: Set<String>) -> String {
        guard let parts = totalParts(for: ticks) else { return "Nothing selected" }
        return parts.counts + (parts.size.map { " · " + $0 } ?? "")
    }

    /// `totalText`'s two halves — ("3 worktrees, 3 branches", "~25 GB") —
    /// for a footer that sets the counts apart; nil when nothing is chosen.
    package func totalParts(for ticks: Set<String>) -> (counts: String, size: String?)? {
        let chosen = chosen(ticks)
        let counts = Self.countParts(chosen.flatMap(\.counted))
        guard !counts.isEmpty else { return nil }
        return (counts.joined(separator: ", "), Self.sizePart(chosen))
    }

    /// "Remove 3 worktrees and 3 branches (~25 GB)?", "Remove 1 folder
    /// and 1 file (~2.4 GB)?"
    package func confirmationTitle(for ticks: Set<String>) -> String {
        let chosen = chosen(ticks)
        let counts = Self.countParts(chosen.flatMap(\.counted))
        guard let last = counts.last else { return "Nothing selected" }
        let list = counts.count == 1 ? last : counts.dropLast().joined(separator: ", ") + " and " + last
        return "Remove \(list)" + (Self.sizePart(chosen).map { " (\($0))" } ?? "") + "?"
    }

    private func chosen(_ ticks: Set<String>) -> [Entry] {
        entries.filter { $0.row.canChoose && ticks.contains($0.row.id) }
    }

    // MARK: Result and progress

    /// The result bar after an apply: ("Freed ~15 GB · removed 2 worktrees,
    /// 2 branches", "kept 1 — changed since the check"). Only the keys the
    /// apply named (`sent`) that ended kept count as kept: Go returns the
    /// plan-time keeps (unpushed commits, …) with their own reason too, and
    /// those were never the owner's choice.
    package static func resultText(_ plan: SessionCleanupPlan, sent: Set<String>) -> (freed: String, kept: String?) {
        let counted = plan.items.filter { $0.kind == .worktree || $0.kind == .branch || $0.kind == .leftover }
        let removed = countParts(counted.filter(\.done)).joined(separator: ", ")
        let freed: String
        if removed.isEmpty {
            freed = "Nothing removed"
        } else if plan.removedBytes > 0 {
            let bound = plan.removedBytesKnown ? "" : "at least "
            freed = "Freed \(bound)~\(Presentation.byteText(plan.removedBytes)) · removed \(removed)"
        } else {
            freed = "Removed \(removed)"
        }
        let kept = counted.filter {
            $0.action == .keep && sent.contains($0.key)
        }
        guard !kept.isEmpty else { return (freed, nil) }
        let groups = grouped(kept.map { words($0, applied: true) })
        let reasons = groups.count == 1
            ? groups[0].key
            : groups.map { "\($0.count) \($0.key)" }.joined(separator: ", ")
        return (freed, "kept \(kept.count) — \(reasons)")
    }

    /// The progress line under the title. `sessionScope` words the ready
    /// line for one session's scope ("this session left …"). A finished
    /// apply (`.done`) reads as a fresh check: its result is the result
    /// bar's (`resultText`, which needs the keys the apply sent).
    package static func progressText(
        _ stage: CleanupStage,
        worktrees: Int,
        branches: Int,
        sessionScope: Bool,
        now: Date
    ) -> String {
        let counts = [count(worktrees, "worktree", "worktrees"), count(branches, "branch", "branches")]
            .joined(separator: ", ")
        let checked = { (at: Date) in
            "Checked \(ageText(at, now: now)) · " + (sessionScope ? "this session left " : "") + counts
        }
        switch stage {
        case .listing:
            return "Listing worktrees…"
        case let .checking(done, total):
            return "Checking \(done) of \(total) \(total == 1 ? "worktree" : "worktrees")…"
        case let .sizing(done, total):
            return "Measuring sizes \(done) of \(total)…"
        case let .ready(at):
            return checked(at)
        case .applying:
            return "Removing…"
        case .done:
            return checked(now)
        case let .failed(message):
            return "Clean up failed: \(message)"
        }
    }

    /// "just now", "20 min ago", "2 h ago", "9 days ago", "5 weeks ago",
    /// "2 months ago", "1 year ago": the owner and "Checked …" wording.
    package static func ageText(_ date: Date, now: Date) -> String {
        age(date, now: now) { "\($0) h ago" }
    }

    /// The Last commit column: as `ageText`, but hours in full ("1 hour
    /// ago", "3 hours ago").
    package static func lastCommitText(_ date: Date, now: Date) -> String {
        age(date, now: now) { count($0, "hour", "hours") + " ago" }
    }

    private static func age(_ date: Date, now: Date, hours: (Int) -> String) -> String {
        let seconds = max(0, now.timeIntervalSince(date))
        if seconds < 60 { return "just now" }
        if seconds < 3600 { return "\(Int(seconds / 60)) min ago" }
        if seconds < 86400 { return hours(Int(seconds / 3600)) }
        let days = Int(seconds / 86400)
        if days < 14 { return count(days, "day", "days") + " ago" }
        if days < 60 { return "\(days / 7) weeks ago" }
        if days < 365 { return "\(days / 30) months ago" }
        return count(days / 365, "year", "years") + " ago"
    }

    // MARK: Filtering and sorting

    private func matches(_ row: CleanupRow, _ filters: CleanupFilters) -> Bool {
        let query = filters.search.trimmingCharacters(in: .whitespaces)
        if !query.isEmpty,
           !row.title.localizedCaseInsensitiveContains(query),
           !row.subtitle.localizedCaseInsensitiveContains(query) {
            return false
        }
        switch filters.kind {
        case .all: break
        case .worktrees: guard row.kind == .worktree else { return false }
        case .branches: guard row.kind == .branch else { return false }
        case .leftovers: guard row.kind == .leftover else { return false }
        }
        if let days = filters.age.days {
            guard let at = row.lastCommitAt, now.timeIntervalSince(at) > days * 86400 else { return false }
        }
        return filters.owner.matches(row.origin) && (!filters.mergedOnly || row.merged)
    }

    /// The sorted column first (rows without a value last whatever the
    /// direction, and among those the rows still being checked last), then
    /// the name, then the key.
    private static func ordered(_ lhs: CleanupRow, _ rhs: CleanupRow, sort: CleanupSort, ascending: Bool) -> Bool {
        let first: ComparisonResult = switch sort {
        case .size: compare(lhs.bytes, rhs.bytes, ascending: ascending)
        case .lastCommit: compare(lhs.lastCommitAt, rhs.lastCommitAt, ascending: ascending)
        case .name: directed(lhs.title.localizedStandardCompare(rhs.title), ascending: ascending)
        }
        if first != .orderedSame { return first == .orderedAscending }
        let lhsChecking = lhs.state == .checking, rhsChecking = rhs.state == .checking
        if sort != .name, lhsChecking != rhsChecking { return rhsChecking }
        let name = lhs.title.localizedStandardCompare(rhs.title)
        return name == .orderedSame ? lhs.id < rhs.id : name == .orderedAscending
    }

    /// `.orderedAscending` when `lhs` goes first; a missing value goes last.
    private static func compare<T: Comparable>(_ lhs: T?, _ rhs: T?, ascending: Bool) -> ComparisonResult {
        switch (lhs, rhs) {
        case let (lhs?, rhs?):
            let natural: ComparisonResult = lhs == rhs ? .orderedSame : (lhs < rhs ? .orderedAscending : .orderedDescending)
            return directed(natural, ascending: ascending)
        case (nil, nil): return .orderedSame
        case (nil, _): return .orderedDescending
        case (_, nil): return .orderedAscending
        }
    }

    private static func directed(_ result: ComparisonResult, ascending: Bool) -> ComparisonResult {
        guard !ascending else { return result }
        switch result {
        case .orderedAscending: return .orderedDescending
        case .orderedDescending: return .orderedAscending
        case .orderedSame: return .orderedSame
        }
    }

    // MARK: Words

    private static let nouns: [(kind: Item.Kind, one: String, many: String)] = [
        (.worktree, "worktree", "worktrees"),
        (.branch, "branch", "branches"),
        (.process, "process", "processes"),
        (.lsreg, "LaunchServices entry", "LaunchServices entries")
    ]

    /// Counts per noun: worktrees, branches, …, then leftovers as folders
    /// and files.
    private static func countParts(_ items: [Item]) -> [String] {
        let kinds = nouns.compactMap { noun in
            let number = items.filter { $0.kind == noun.kind }.count
            return number == 0 ? nil : count(number, noun.one, noun.many)
        }
        let leftovers = items.filter { $0.kind == .leftover }
        let files = leftovers.filter { $0.detail == leftoverFile }.count
        let folders = leftovers.count - files
        return kinds + [
            folders == 0 ? nil : count(folders, "folder", "folders"),
            files == 0 ? nil : count(files, "file", "files")
        ].compactMap { $0 }
    }

    /// Go's leftover `Detail`s.
    private static let leftoverFile = "file"
    private static let leftoverDir = "dir"
    private static let leftoverLink = "link"
    private static let leftoverFormerWorktree = "former_worktree"
    private static let leftoverInterruptedRemoval = "interrupted_removal"

    private static func count(_ number: Int, _ one: String, _ many: String) -> String {
        "\(number) \(number == 1 ? one : many)"
    }

    /// The ticked worktrees' and leftovers' size: "~25 GB", "~12 GB, some
    /// sizes unknown", "size unknown"; nil when neither is ticked.
    private static func sizePart(_ chosen: [Entry]) -> String? {
        let sized = chosen.filter { $0.row.kind.isSized }
        guard !sized.isEmpty else { return nil }
        let total = sized.reduce(Int64(0)) { $0 + ($1.row.bytes ?? 0) }
        let unknown = sized.contains { $0.row.bytes == nil }
        switch (unknown, total) {
        case (true, 0): return "size unknown"
        case (true, _): return "~\(Presentation.byteText(total)), some sizes unknown"
        default: return "~\(Presentation.byteText(total))"
        }
    }

    /// A reason in this screen's words: the shared phrase, but a moved tip
    /// reads "changed since the check".
    static func words(_ reason: SessionCleanupReason?) -> String {
        guard let reason else { return "kept" }
        if reason == .known(.moved) { return "changed since the check" }
        let text = Presentation.reasonText(reason)
        return text.isEmpty ? "kept" : text
    }

    /// An item's reason in this screen's words. A leftover the apply's
    /// re-check kept (`check_failed` on a result row: replaced, gone,
    /// listed as a worktree now, its parent moved) reads "changed since
    /// the check"; a plan-time `check_failed` keeps "could not be checked".
    static func words(_ item: SessionCleanupItem, applied: Bool) -> String {
        isRecheckedLeftover(item, applied: applied) ? words(.known(.moved)) : words(item.reason)
    }

    /// A leftover kept by the apply's re-check: the changed state.
    private static func isRecheckedLeftover(_ item: SessionCleanupItem, applied: Bool) -> Bool {
        applied && item.kind == .leftover && item.reason == .known(.checkFailed)
    }

    private static func summaryGroup(_ entry: Entry) -> String {
        if case .failed = entry.row.state { return "failed" }
        switch entry.keptReason {
        case .known(.sessionRecent): return "recent session"
        case .known(.processRunning), .known(.sessionInIt), .known(.youAreInIt): return "in use"
        default: return words(entry.keptReason)
        }
    }

    private static func summaryPhrase(_ group: String, count: Int) -> String {
        group == "recent session" && count != 1 ? "recent sessions" : group
    }

    /// Counts per key, most first, ties in first-seen order.
    private static func grouped(_ keys: [String]) -> [(key: String, count: Int)] {
        var groups: [(key: String, count: Int)] = []
        var index: [String: Int] = [:]
        for key in keys {
            if let at = index[key] {
                groups[at].count += 1
            } else {
                index[key] = groups.count
                groups.append((key, 1))
            }
        }
        return groups.enumerated()
            .sorted { ($0.element.count, -$0.offset) > ($1.element.count, -$1.offset) }
            .map(\.element)
    }

    // MARK: Building rows

    private struct BuildContext {
        var checking: Set<String>
        var sizing: Set<String>
        var removing: Set<String>
        var now: Date
        /// Checkout path → label; empty when leftovers need no folder.
        var folderLabels: [String: String]

        private static let applyTimeReasons: Set<SessionCleanupReason.Code> = [
            .moved, .gitRefused, .notInPlan, .notAttempted, .worktreeKept, .bundleExists
        ]

        private static func sendable(_ item: Item) -> Bool { item.isPendingRemoval && item.kind.isKnown }

        /// `extras` are a worktree's bundles' entries and its orphans: sent
        /// with it, never counted.
        func entry(_ lead: Item, branch: Item?, extras: [Item]) -> Entry {
            if lead.kind == .leftover { return leftoverEntry(lead) }
            let state = state(lead)
            let canChoose = (state == .merged || state == .pushed || state == .staleEntry) && Self.sendable(lead)
            let sentBranch = branch.flatMap { Self.sendable($0) ? $0 : nil }
            let keys = [lead.key] + (sentBranch.map { [$0.key] } ?? []) + extras.filter(Self.sendable).map(\.key)
            let lastCommitAt = lead.lastCommitAt ?? branch?.lastCommitAt
            let row = CleanupRow(
                id: lead.key,
                kind: lead.kind,
                title: title(lead),
                subtitle: subtitle(lead),
                ownerText: ownerText(lead),
                hasOwner: ownerText(lead) != Self.noOwner,
                origin: lead.origin,
                sizeText: sizeText(lead),
                sizePending: lead.kind == .worktree && (checking.contains(lead.key) || sizing.contains(lead.key)),
                bytes: lead.kind == .worktree && lead.bytesKnown && !checking.contains(lead.key)
                    && !sizing.contains(lead.key) ? lead.bytes : nil,
                lastCommitAt: lastCommitAt,
                lastCommitText: lastCommitAt.map { CleanupScreenModel.lastCommitText($0, now: now) } ?? "—",
                merged: lead.merged,
                state: state,
                branchNote: branchNote(lead, branch),
                canChoose: canChoose,
                applyKeys: canChoose ? keys : []
            )
            let counted = canChoose ? [lead] + (sentBranch.map { [$0] } ?? []) : []
            return Entry(row: row, counted: counted, keptReason: lead.reason)
        }

        /// A leftover: its own row, its name, `folder`/`file`, its size and
        /// "Changed …" in the date column.
        private func leftoverEntry(_ item: Item) -> Entry {
            let state = state(item)
            let canChoose = state == .leftover && Self.sendable(item)
            let pending = checking.contains(item.key) || sizing.contains(item.key)
            let title = item.name.isEmpty ? item.key : item.name
            let folder = folderLabels[item.leftoverCheckout.joined(separator: "/")] ?? ""
            let row = CleanupRow(
                id: item.key,
                kind: .leftover,
                title: title,
                subtitle: [Self.leftoverTag(item.detail), folder.isEmpty ? "" : "in \(folder)"]
                    .filter { !$0.isEmpty }.joined(separator: " · "),
                ownerText: Self.noOwner,
                hasOwner: false,
                origin: .none,
                sizeText: sizeText(item),
                sizePending: pending,
                bytes: item.bytesKnown && !pending ? item.bytes : nil,
                lastCommitAt: item.modifiedAt,
                lastCommitText: item.modifiedAt.map { "Changed " + CleanupScreenModel.lastCommitText($0, now: now) } ?? "—",
                merged: false,
                state: state,
                branchNote: nil,
                canChoose: canChoose,
                applyKeys: canChoose ? [item.key] : []
            )
            let label = folder.isEmpty ? title : "\(title) (\(folder))"
            return Entry(row: row, counted: canChoose ? [item] : [], keptReason: item.reason, label: label)
        }

        /// The row's tag: "folder", "file", "link", "former worktree",
        /// "interrupted removal"; none for a detail this build does not know
        /// (never Go's words: a result row's detail is the re-check's).
        static func leftoverTag(_ detail: String) -> String {
            switch detail {
            case CleanupScreenModel.leftoverDir: "folder"
            case CleanupScreenModel.leftoverFile: "file"
            case CleanupScreenModel.leftoverLink: "link"
            case CleanupScreenModel.leftoverFormerWorktree: "former worktree"
            case CleanupScreenModel.leftoverInterruptedRemoval: "interrupted removal"
            default: ""
            }
        }

        private func state(_ item: Item) -> CleanupRowState {
            if removing.contains(item.key) { return .removing }
            if checking.contains(item.key) { return .checking }
            if !item.error.isEmpty { return .failed(item.error) }
            guard item.kind.isKnown else { return .kept("Unknown item") }
            switch item.action {
            case .remove:
                if item.kind == .lsreg { return .staleEntry }
                if item.kind == .leftover { return .leftover }
                return item.merged ? .merged : .pushed
            case .keep:
                let chip = Self.capitalized(CleanupScreenModel.words(item, applied: item.settledByApply))
                if case let .known(code)? = item.reason, Self.applyTimeReasons.contains(code) {
                    return .changedSinceCheck(chip)
                }
                if CleanupScreenModel.isRecheckedLeftover(item, applied: item.settledByApply) {
                    // Go's own words for what the re-check found, when the
                    // result row carried them; the summary keeps its group.
                    return .changedSinceCheck(item.recheckWords.isEmpty ? chip : Self.capitalized(item.recheckWords))
                }
                return .kept(chip)
            case .unknown:
                return .kept("Unknown item")
            }
        }

        private static func capitalized(_ text: String) -> String {
            text.prefix(1).uppercased() + text.dropFirst()
        }

        private func title(_ item: Item) -> String {
            switch item.kind {
            case .worktree: (item.name as NSString).lastPathComponent
            case .lsreg: "LaunchServices entry"
            default: item.name.isEmpty ? item.key : item.name
            }
        }

        private func subtitle(_ item: Item) -> String {
            switch item.kind {
            case .worktree: item.branch
            case .branch: "branch only"
            case .lsreg: item.name
            case .process: "process"
            case .leftover: Self.leftoverTag(item.detail)
            case .unknown: ""
            }
        }

        static let noOwner = "—"

        private func ownerText(_ item: Item) -> String {
            guard item.kind == .worktree else { return Self.noOwner }
            if let owner = item.owner, !owner.isUnknown, let id = owner.sessionID {
                guard !owner.title.isEmpty else { return "Session \(id)" }
                let name = "“\(owner.title)”"
                guard let at = TimeFormatting.parseISO(owner.lastActive) else { return name }
                return name + " · active " + CleanupScreenModel.ageText(at, now: now)
            }
            switch item.origin {
            case .subagent: return "Subagent"
            case .placed: return "Session deleted"
            case .manual: return "Made by hand"
            case .spare: return "Spare worktree for new sessions"
            case .session, .none: return Self.noOwner
            }
        }

        private func sizeText(_ item: Item) -> String {
            guard item.kind.isSized else { return "—" }
            if checking.contains(item.key) { return "checking" }
            if sizing.contains(item.key) { return "measuring" }
            return SessionCleanupPresentation.sizeText(bytes: item.bytes, known: item.bytesKnown)
        }

        private func branchNote(_ lead: Item, _ branch: Item?) -> String? {
            guard lead.action == .remove, let branch, !branch.isPendingRemoval else { return nil }
            let why = branch.reason == .known(.checkedOut) ? "checked out elsewhere" : CleanupScreenModel.words(branch.reason)
            return "branch kept — \(why)"
        }
    }
}
