import SwiftUI
import WatchtowerKit

/// One session of the With Watchman block (#3675 screen A): the goal, how far it is and how long Watchman has had it.
struct WatchmanListRow: Equatable, Identifiable {
    /// The session's id.
    let id: Int64
    let title: String
    /// Empty while the session is armed without a goal.
    let goal: String
    let criteria: [WatchmanSession.Criterion]
    let tasksMerged: Int
    let tasksTotal: Int
    /// The Mac's words of its state, less the plain "Working" or "Running": "2 asks open" and "not watched" stay.
    let state: [MetaItem]
    /// The folder it runs in and the session it came from, as on an ordinary row; shown while it works too.
    let labels: [MetaItem]
    /// How long Watchman has had it; nil when the tower does not say.
    let time: String?
    private let toneRow: SessionRowModel

    var criteriaMet: Int { criteria.filter { $0.verdict == .met }.count }
    var criteriaTotal: Int { criteria.count }

    /// `asOf`: the Mac's data's time while it is asleep, so the time stops counting.
    init(_ record: WatchmanSession, session: TerminalSessionState, now: Date, asOf: Date?) {
        let row = SessionRowModel(session, now: now, asOf: asOf)
        id = session.id
        title = session.title
        goal = record.goal?.text ?? ""
        criteria = record.goal?.criteria ?? []
        tasksMerged = record.progress?.merged ?? 0
        tasksTotal = record.progress?.tasks ?? 0
        state = Self.stateItems(session, row: row)
        labels = [row.folderLabel, row.fromParent].compactMap { $0 }.map { MetaItem(text: $0, tone: .secondary, role: .info) }
        time = record.since.map { WatchmanPhoneText.duration((asOf ?? now).timeIntervalSince($0)) }
        toneRow = row
    }

    /// A state in the Mac's words. The Mac joins the parts of its caption with " · " into one text ("Working · not
    /// watched · 2 asks open"); a working session's first part is left out when it is the plain word, and nothing else.
    private static func stateItems(_ session: TerminalSessionState, row: SessionRowModel) -> [MetaItem] {
        let items = row.panelMetaItems.enumerated().filter { $0.offset == 0 || $0.element.role == .ask }.map(\.element)
        let words = session.stateCaption.components(separatedBy: " · ")
        guard let caption = items.first, [.working, .running].contains(session.stateKind),
              ["Working", "Running"].contains(words[0]) else { return items }
        return words.dropFirst().map { MetaItem(text: $0, tone: caption.tone, role: caption.role) } + items.dropFirst()
    }

    /// "2 of 5 criteria · 1 of 4 tasks", whichever of them there are.
    var counts: String {
        var parts: [String] = []
        if !criteria.isEmpty { parts.append(WatchmanPhoneText.criteriaOf(met: criteriaMet, total: criteriaTotal)) }
        if tasksTotal > 0 { parts.append(WatchmanPhoneText.tasksOf(merged: tasksMerged, total: tasksTotal)) }
        return parts.joined(separator: " · ")
    }

    /// What VoiceOver reads for the row: everything it draws, the bar's value included.
    var spoken: String {
        var parts = [title, WatchmanPhoneText.withWatchman]
        if !goal.isEmpty { parts.append(goal) }
        parts += (state + labels).map(\.text)
        if !criteria.isEmpty { parts.append(WatchmanPhoneText.criteriaValue(criteria)) }
        if tasksTotal > 0 { parts.append(WatchmanPhoneText.tasksValue(merged: tasksMerged, total: tasksTotal)) }
        if let time { parts.append(time) }
        return parts.joined(separator: ", ")
    }

    /// The state words' tones; a plainly working row draws none.
    var toneUses: [ToneUse] { state.isEmpty ? [] : toneRow.toneUses }
}

/// The With Watchman block's rows on one purple panel; each opens its session, a long press offers what `menu` gives.
struct WatchmanListBlock: View {
    let rows: [WatchmanListRow]
    let menu: (Int64) -> [WorkchatMenuItem]
    let onClose: (Int64) -> Void

    var body: some View {
        WatchmanPanel(padding: PhoneStateRow.plateInsets) {
            VStack(spacing: 0) {
                ForEach(Array(rows.enumerated()), id: \.element.id) { index, row in
                    if index > 0 { CardRowDivider() }
                    NavigationLink(value: SessionRoute(id: row.id)) { WatchmanListRowView(row: row) }
                        .buttonStyle(.plain)
                        .contextMenu { SessionRowMenu(id: row.id, menu: menu, onClose: onClose) }
                }
            }
        }
    }
}

private struct WatchmanListRowView: View {
    let row: WatchmanListRow

    var body: some View {
        HStack(alignment: .top, spacing: Spacing.cozy) {
            WatchmanShield(size: PhoneMetrics.watchmanAvatar)
            VStack(alignment: .leading, spacing: Spacing.small) {
                Text(row.title).font(TypeScale.rowEmphasis).lineLimit(1)
                if !row.goal.isEmpty {
                    Text(row.goal).font(TypeScale.meta).foregroundStyle(.secondary).lineLimit(1)
                }
                if !(row.state + row.labels).isEmpty { MetaLine(items: row.state + row.labels).font(TypeScale.meta) }
                if !row.criteria.isEmpty { WatchmanCriteriaBar(criteria: row.criteria) }
                if !row.counts.isEmpty || row.time != nil {
                    HStack(spacing: Spacing.regular) {
                        Text(row.counts).lineLimit(1)
                        Spacer(minLength: 0)
                        if let time = row.time { Text(time).monospacedDigit().lineLimit(1).layoutPriority(1) }
                    }
                    .font(TypeScale.meta)
                    .foregroundStyle(.secondary)
                }
            }
        }
        .padding(.vertical, Spacing.cozy)
        .frame(maxWidth: .infinity, alignment: .leading)
        .contentShape(Rectangle())
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(row.spoken)
    }
}

/// A session row's long press in the workbench list, With Watchman and state sections alike.
struct SessionRowMenu: View {
    let id: Int64
    let menu: (Int64) -> [WorkchatMenuItem]
    let onClose: (Int64) -> Void

    var body: some View {
        ForEach(menu(id), id: \.self) { item in
            Button(item.title, systemImage: item.systemImage, role: item.isDestructive ? .destructive : nil) {
                if item == .close { onClose(id) }
            }
        }
    }
}
