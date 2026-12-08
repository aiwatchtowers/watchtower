import Foundation
import Observation

/// One bound automation in the key launcher: its quick-run row and its key sequence.
package struct KeyLauncherRow: Equatable, Identifiable, Sendable {
    package let row: QuickRunRow
    package let sequence: String
    package var id: Int64 { row.id }

    package init(row: QuickRunRow, sequence: String) {
        self.row = row
        self.sequence = sequence
    }

    /// The bound rows among `rows` (the quick-run catalog's), sorted by sequence.
    package static func rows(_ rows: [QuickRunRow], sequences: [Int64: String]) -> [Self] {
        rows.compactMap { row in sequences[row.id].map { Self(row: row, sequence: $0) } }
            .sorted { $0.sequence < $1.sequence }
    }

    /// "acme · asks before it runs", "Personal · form", "Personal · disabled — ↩ opens it":
    /// the group, then for a runnable row "form" (a start form opens first — it is
    /// the confirmation, so such a row never asks) or "asks before it runs"
    /// (`confirmsFirst`); for any other row the palette's status hint.
    package var detail: String {
        let group: String = switch row.group {
        case let .workbench(_, name): name
        case .personal: "Personal"
        }
        let hint: String? = switch row.state {
        case .running: "● running"
        case .runnable: row.hasForm ? "form" : row.confirmsFirst ? "asks before it runs" : nil
        case .needsConfirmation, .disabled, .parseError: row.reason.map { "\($0) — ↩ opens it" }
        }
        return [group, hint].compactMap { $0 }.joined(separator: " · ")
    }
}

/// The key launcher (spec §3.2): typed keys highlight the rows whose
/// sequence starts with them; the full sequence of one row activates it
/// (`QuickRunCenter` decides run / open card / open run, as for the
/// palette). Keys arrive as key codes only (D14) — the characters a layout
/// types are never read. Pure: the panel maps keys and acts on `Action`.
@MainActor
@Observable
package final class KeyLauncherModel {
    package enum Action: Equatable {
        case activate(QuickRunRow)
        case close
        case shake
        /// ↩ with no bindings yet: the empty state's **Open Automations**.
        case openAutomations
    }

    package enum RowState: Equatable {
        /// Matches what was typed; the first `litCount` keys of its chips light up.
        case match(litCount: Int)
        case dimmed
    }

    /// The leader the field shows; follows a leader changed while the launcher is up.
    package var leader: KeyCombo
    /// Every bound row, sorted by sequence.
    package private(set) var visible: [KeyLauncherRow]
    /// The rows could not be read: the launcher says so instead of "No key sequences yet".
    package private(set) var loadError: String?
    /// US labels of the keys pressed so far.
    package private(set) var typed = ""
    /// The row ↩ activates; nil until a key or an arrow picks one.
    package private(set) var selection: Int64?
    /// Bumped on each refused key, so the field shakes.
    package private(set) var shakes = 0

    /// With `loadError` no row is listed: nothing a key, an arrow or ↩ could run.
    package init(rows: [KeyLauncherRow], loadError: String? = nil, leader: KeyCombo = .defaultLeader) {
        self.leader = leader
        visible = loadError == nil ? rows.sorted { $0.sequence < $1.sequence } : []
        self.loadError = loadError
    }

    /// The rows read again after the panel came up (it shows the last read
    /// first, so it is key before any database read): what was typed stays
    /// while some row still starts with it, else it is cleared with the row
    /// it picked. A failed read lists no row (the
    /// rows read before are not run on a stale read). A picked row that is
    /// still there stays picked; one that went away gives way to the first
    /// match of what was typed, or to nothing when nothing was typed (an
    /// arrow pick never falls to an unrelated row ↩ would run).
    package func update(rows: [KeyLauncherRow], loadError: String?) {
        visible = loadError == nil ? rows.sorted { $0.sequence < $1.sequence } : []
        self.loadError = loadError
        if !typed.isEmpty, matches.isEmpty { // the pick those keys made goes with them
            typed = ""
            selection = nil
        } else if let selection, !matches.contains(where: { $0.id == selection }) {
            self.selection = typed.isEmpty ? nil : matches.first?.id
        }
    }

    package func state(of row: KeyLauncherRow) -> RowState {
        row.sequence.hasPrefix(typed) ? .match(litCount: typed.count) : .dimmed
    }

    private var matches: [KeyLauncherRow] {
        visible.filter { $0.sequence.hasPrefix(typed) }
    }

    /// A letter or digit key: narrows the rows, or activates the one row it
    /// completes. A key matching nothing (or not a letter or digit) keeps
    /// what was typed and shakes.
    package func press(keyCode: UInt16) -> Action? {
        guard let label = PhysicalKey.label(keyCode: keyCode) else { return shake() }
        let candidate = typed + String(label)
        let hits = visible.filter { $0.sequence.hasPrefix(candidate) }
        guard !hits.isEmpty else { return shake() }
        if let done = hits.first(where: { $0.sequence == candidate }) { return .activate(done.row) }
        typed = candidate
        selection = hits.first?.id
        return nil
    }

    /// ⌫: the last typed key is removed.
    package func backspace() {
        guard !typed.isEmpty else { return }
        typed.removeLast()
        selection = typed.isEmpty ? nil : matches.first?.id
    }

    /// ↑ (-1) / ↓ (+1) among the matching rows; the first ↓ picks the first.
    package func moveSelection(by delta: Int) {
        let ids = matches.map(\.id)
        guard !ids.isEmpty else { return }
        guard let current = selection, let index = ids.firstIndex(of: current) else {
            selection = delta >= 0 ? ids.first : ids.last
            return
        }
        selection = ids[min(max(index + delta, 0), ids.count - 1)]
    }

    /// ↩: the selected row; with no bindings (and no read error) **Open Automations**.
    package func confirm() -> Action? {
        if visible.isEmpty, loadError == nil { return .openAutomations }
        guard let selection, let row = matches.first(where: { $0.id == selection }) else { return nil }
        return .activate(row.row)
    }

    /// Esc, a click outside, the leader again.
    package func cancel() -> Action { .close }

    private func shake() -> Action {
        shakes += 1
        return .shake
    }
}
