import Foundation

/// The Targets tab's **Move to…** sheet as a value: the personal targets the
/// moving one may go under, as a tree, narrowed by a search and by Show
/// closed. The write is Go's (`targets.move`, `TargetsViewModel.move`),
/// which checks the cycle again.
package struct TargetMovePickerModel: Identifiable, Equatable, Sendable {
    /// A personal target the sheet may list (`TargetQueries.fetchMoveCandidates`).
    package struct Candidate: Equatable, Sendable {
        package let id: Int
        package let text: String
        package let parentID: Int?
        package let status: String

        package init(id: Int, text: String, parentID: Int?, status: String) {
            self.id = id
            self.text = text
            self.parentID = parentID
            self.status = status
        }

        /// Done and dismissed: shown, dimmed, only with Show closed.
        package var isClosed: Bool { status == "done" || status == "dismissed" }
    }

    /// One line of the sheet's tree.
    package struct Row: Identifiable, Equatable, Sendable {
        package let id: Int
        package let text: String
        package let depth: Int
        package let isClosed: Bool
        /// The title holds the search text.
        package let isMatch: Bool
        /// The moving target's parent now: listed, not offered.
        package let isCurrentParent: Bool
        /// The row can be picked; false for the current parent and for a
        /// closed folder shown only as the context of an open sub-target
        /// while Show closed is off.
        package let isPickable: Bool
    }

    package let movingID: Int
    /// The search; a new one selects its first pickable match, so typing
    /// and Return picks it (none: no selection). Clearing it keeps the
    /// selection.
    package var query = "" {
        didSet {
            guard query != oldValue,
                  !query.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else { return }
            selection = rows.first { $0.isMatch && $0.isPickable }?.id
        }
    }
    package var showClosed = false
    package var selection: Int?
    private let candidates: [Candidate]

    /// `candidates` are every personal target in the list's order; the
    /// moving one and its sub-targets are left out.
    package init(moving id: Int, candidates: [Candidate]) {
        movingID = id
        self.candidates = candidates
    }

    /// The sheet's identity (`sheet(item:)`): the moving target.
    package var id: Int { movingID }

    /// The sheet's title, the moving target's text in quotes.
    package var title: String {
        let text = candidates.first { $0.id == movingID }?.text ?? ""
        let label = text.count > 60 ? String(text.prefix(60)) + "…" : text
        return "Move \u{201C}\(label)\u{201D} to…"
    }

    /// The tree depth-first, siblings in the candidates' order: a row passes
    /// when it matches the search (title, case-insensitive) and Show closed
    /// allows it; its ancestors stay as context.
    package var rows: [Row] {
        let ids = Set(candidates.map(\.id))
        var children: [Int?: [Candidate]] = [:]
        for c in candidates {
            // A parent outside the list (a workbench target, a gone row)
            // makes a root.
            let parent = c.parentID.flatMap { ids.contains($0) ? $0 : nil }
            children[parent, default: []].append(c)
        }
        let currentParent = candidates.first { $0.id == movingID }?.parentID
        let needle = query.trimmingCharacters(in: .whitespacesAndNewlines)
        var visited: Set<Int> = []
        var out: [Row] = []

        // Appends c's subtree when anything in it shows; returns whether it did.
        func walk(_ c: Candidate, depth: Int) -> Bool {
            guard c.id != movingID, visited.insert(c.id).inserted else { return false }
            let isMatch = !needle.isEmpty && c.text.localizedCaseInsensitiveContains(needle)
            let allowed = showClosed || !c.isClosed
            let passes = allowed && (needle.isEmpty || isMatch)
            let at = out.count
            var below = false
            for child in children[c.id] ?? [] where walk(child, depth: depth + 1) {
                below = true
            }
            guard passes || below else { return false }
            let isCurrent = c.id == currentParent
            out.insert(Row(id: c.id, text: c.text, depth: depth, isClosed: c.isClosed, isMatch: isMatch,
                           isCurrentParent: isCurrent, isPickable: allowed && !isCurrent), at: at)
            return true
        }
        for root in children[nil] ?? [] {
            _ = walk(root, depth: 0)
        }
        return out
    }

    /// What Return (or a double-click) picks: the selection while it is a
    /// listed, pickable row; nil otherwise.
    package func submit() -> Int? {
        guard let selection, rows.contains(where: { $0.id == selection && $0.isPickable }) else { return nil }
        return selection
    }

    /// The arrow keys: the selection steps `offset` pickable rows, clamped;
    /// from no selection it starts at the first (down) or last (up) row.
    package mutating func moveSelection(by offset: Int) {
        let pickable = rows.filter(\.isPickable).map(\.id)
        guard !pickable.isEmpty else { return }
        guard let current = selection, let at = pickable.firstIndex(of: current) else {
            selection = offset >= 0 ? pickable.first : pickable.last
            return
        }
        selection = pickable[min(max(at + offset, 0), pickable.count - 1)]
    }
}
